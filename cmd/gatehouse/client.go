package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"time"

	"gatehouse/internal/core"
)

// client signs in and works exactly like the page does.
type client struct {
	http   http.Client
	origin string
	key    string
}

// signIn uses up a one-time address from `gatehouse up`.
func signIn(ctx context.Context, open string) (*client, error) {
	u, err := url.Parse(open)
	if err != nil {
		return nil, err
	}
	jar, _ := cookiejar.New(nil)
	c := &client{origin: u.Scheme + "://" + u.Host, http: http.Client{Jar: jar, Timeout: time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	req, err := http.NewRequestWithContext(ctx, "GET", open, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	resp.Body.Close()
	to, err := resp.Location()
	if err != nil {
		return nil, errors.New("the board did not accept the sign-in. Run gatehouse again")
	}
	f, _ := url.ParseQuery(to.Fragment)
	if c.key = f.Get("key"); c.key == "" {
		return nil, errors.New("the board did not accept the sign-in. Run gatehouse again")
	}
	return c, nil
}

type apiError struct {
	Status int    `json:"-"`
	Msg    string `json:"error"`
	Code   string `json:"code"`
}

func (e *apiError) Error() string { return e.Msg }

func (c *client) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.origin+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("X-Gatehouse", c.key)
	req.Header.Set("Origin", c.origin)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("the board does not answer: %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		e := &apiError{Status: resp.StatusCode}
		if json.Unmarshal(b, e) != nil || e.Msg == "" {
			e.Msg = fmt.Sprintf("the board answered with %s", resp.Status)
		}
		return e
	}
	if out == nil || len(bytes.TrimSpace(b)) == 0 {
		return nil
	}
	return json.Unmarshal(b, out)
}

// taskView is the part of the board's TaskView the terminal shows.
type taskView struct {
	ID         string             `json:"id"`
	Title      string             `json:"title"`
	State      core.State         `json:"state"`
	Reason     string             `json:"reason"`
	Head       string             `json:"head"`
	Agent      string             `json:"agent"`
	Asks       []core.Ask         `json:"asks"`
	Checks     []core.CheckResult `json:"checks"`
	Review     *core.ReviewResult `json:"review"`
	CanApprove bool               `json:"can_approve"`
	CanForce   bool               `json:"can_override"`
	Blockers   []string           `json:"blockers"`
	Notes      []string           `json:"notes"`
	Merge      *core.MergeResult  `json:"merge"`
}

type diffView struct {
	Files []struct {
		Path    string `json:"path"`
		OldPath string `json:"old_path"`
		Status  string `json:"status"`
		Added   int    `json:"added"`
		Removed int    `json:"removed"`
		Patch   string `json:"patch"`
	} `json:"files"`
	Truncated bool `json:"truncated"`
}

func (d diffView) String() string {
	var b strings.Builder
	for _, f := range d.Files {
		fmt.Fprintf(&b, "  %s  +%d -%d\n", f.Path, f.Added, f.Removed)
	}
	if d.Truncated {
		b.WriteString("  (the change is too long to show in full here; the board has all of it)\n")
	}
	return b.String()
}
