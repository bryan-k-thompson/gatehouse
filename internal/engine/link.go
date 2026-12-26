package engine

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	mrand "math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gatehouse/internal/core"
)

// The link to the hub: events go out in order from wherever the hub says it is, commands come in and are
// acknowledged only once their effect is on disk. Either side may repeat itself without harm.

const (
	eventsPerCall = 500
	bytesPerCall  = 4 << 20
)

var (
	hubClient = &http.Client{
		Timeout:       90 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, // the token goes to no one else
	}
)

// Joined says which hub this machine belongs to.
func (e *Engine) Joined() (hubURL string, ok bool) {
	u := e.metaValue("hub_url")
	return u, u != "" && e.metaValue("token") != ""
}

// SetHubURL changes where the same hub is found, such as another local port.
func (e *Engine) SetHubURL(u string) {
	if err := e.setMeta("hub_url", strings.TrimRight(u, "/")); err != nil {
		e.log.Warn(err.Error())
	}
	e.relink()
}

type Org struct {
	ID   string `json:"org"`
	Name string `json:"org_name"`
}

// Org is the organisation this home belongs to. Everything in the home is theirs alone.
func (e *Engine) Org() Org { return Org{e.metaValue("org"), e.metaValue("org_name")} }

// Connected says whether the hub answered the last time it was asked.
func (e *Engine) Connected() bool { return e.connected.Load() }

func hubAddress(s string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(s), "/"))
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("%q is not a hub address. It looks like https://hub.example.com", oneLine(s, 200))
	}
	return u, nil
}

// OrgOf asks a hub which organisation a one-time code is for. The code can still be used afterwards.
func OrgOf(ctx context.Context, hubURL, code string) (o Org, err error) {
	u, err := hubAddress(hubURL)
	if err != nil {
		return o, err
	}
	if err := call(ctx, link{url: u.String()}, "POST", "/runner/join", map[string]any{"code": strings.TrimSpace(code), "peek": true}, &o); err != nil {
		return o, fmt.Errorf("could not join %s: %w", u.Host, err)
	}
	if !goodID.MatchString(o.ID) {
		return o, fmt.Errorf("could not join %s: its answer was not that of a Gatehouse hub", u.Host)
	}
	return o, nil
}

// Join connects this machine to a hub with a one-time code and remembers the hub's key. From then on only that
// hub's signature counts as an approval. The whole history is sent to a hub that is new to this machine.
func (e *Engine) Join(ctx context.Context, hubURL, code string) error {
	u, err := hubAddress(hubURL)
	if err != nil {
		return err
	}
	org, err := OrgOf(ctx, hubURL, code)
	if err != nil {
		return err
	}
	e.joining.Lock()
	defer e.joining.Unlock()
	if mine := e.Org(); mine.ID != "" && mine.ID != org.ID || mine.ID == "" && e.metaValue("runner") != "" {
		return fmt.Errorf("this folder of Gatehouse belongs to %s, so it cannot join %s. Each organisation has a folder of its own",
			cmp.Or(mine.Name, mine.ID, "another organisation"), cmp.Or(org.Name, org.ID))
	}
	secret := e.metaValue("secret")
	if secret == "" { // on disk before the hub sees it, or an answer that gets lost would leave a second machine behind
		b := make([]byte, 32)
		rand.Read(b)
		secret = base64.RawURLEncoding.EncodeToString(b)
		if err := e.setMeta("secret", secret); err != nil {
			return err
		}
	}
	var r struct {
		Runner string
		Token  string
		HubKey string `json:"hub_key"`
	}
	if err := call(ctx, link{url: u.String()}, "POST", "/runner/join", map[string]any{"code": strings.TrimSpace(code), "info": e.info(), "secret": secret}, &r); err != nil {
		return fmt.Errorf("could not join %s: %w", u.Host, err)
	}
	if r.Runner == "" || r.Token == "" || r.HubKey == "" {
		return fmt.Errorf("could not join %s: its answer was not that of a Gatehouse hub", u.Host)
	}
	if err := e.setMeta("hub_url", u.String(), "runner", r.Runner, "token", r.Token, "hub_key", r.HubKey, "org", org.ID, "org_name", org.Name); err != nil {
		return err
	}
	e.relink()
	return nil
}

type link struct{ url, token string }

func (e *Engine) hub() link {
	e.mu.Lock()
	defer e.mu.Unlock()
	return link{e.meta["hub_url"], e.meta["token"]}
}

// relink makes both directions start over with the hub as it is known now.
func (e *Engine) relink() {
	e.mu.Lock()
	defer e.mu.Unlock()
	close(e.linkChanged)
	e.linkChanged = make(chan struct{})
}

func (e *Engine) link(ctx context.Context) error {
	defer e.connected.Store(false)
	for ctx.Err() == nil {
		e.mu.Lock()
		changed := e.linkChanged
		e.mu.Unlock()
		round, cancel := context.WithCancel(ctx)
		var removed atomic.Bool
		if h := e.hub(); h.url != "" && h.token != "" {
			var wg sync.WaitGroup
			for _, run := range []func(context.Context, link) error{e.sendEvents, e.takeCommands} {
				wg.Go(func() {
					if errors.Is(e.keepUp(round, h, run), ErrRemoved) {
						removed.Store(true)
						cancel()
					}
				})
			}
			go func() {
				select {
				case <-changed:
					cancel()
				case <-round.Done():
				}
			}()
			wg.Wait()
			e.joining.Lock()
			now := e.hub()
			e.joining.Unlock()
			if removed.Load() && now.token == h.token { // and not just joined again with a new token
				cancel()
				e.log.Error(sentence(ErrRemoved.Error()))
				return ErrRemoved
			}
		}
		cancel()
		select {
		case <-changed:
		case <-ctx.Done():
		}
	}
	return nil
}

// keepUp repeats run, waiting longer after each failure in a row.
func (e *Engine) keepUp(ctx context.Context, h link, run func(context.Context, link) error) error {
	const first, longest = 250 * time.Millisecond, 20 * time.Second
	wait, told := first, false
	for {
		start := time.Now()
		err := run(ctx, h)
		if ctx.Err() != nil || errors.Is(err, ErrRemoved) {
			return err
		}
		e.connected.Store(false)
		if time.Since(start) > time.Minute {
			wait, told = first, false
		}
		if !told && wait > 2*time.Second {
			e.log.Warn("The hub cannot be reached. Work goes on here and is sent when it is back.", "why", err)
			told = true
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait/2 + mrand.N(wait)):
		}
		wait = min(wait*2, longest)
	}
}

func (e *Engine) sendEvents(ctx context.Context, h link) error {
	var r struct {
		Have int64
		Org
	}
	send := func(evs []core.Event) error {
		err := call(ctx, h, "POST", "/runner/events", map[string]any{"events": evs}, &r)
		if err == nil && r.ID != "" && e.metaValue("org") == "" { // a home from before each had its organisation written down
			err = e.setMeta("org", r.ID, "org_name", r.Name)
		}
		if err == nil {
			e.connected.Store(true)
		}
		return err
	}
	if err := send([]core.Event{}); err != nil {
		return err
	}
	if r.Have > e.lastSeq.Load() { // our disk is older than what the hub already has: number on from there
		if err := e.commit("", "", func(_ *Task, x *tx) error { x.atLeast = r.Have; return nil }); err != nil {
			return err
		}
	}
	for {
		have := r.Have
		evs, err := e.eventsAfter(have, eventsPerCall, bytesPerCall)
		if err != nil {
			return err
		}
		if len(evs) == 0 {
			select {
			case <-e.newEvents:
				continue
			case <-time.After(2 * e.poll): // the hub may have been put back to an older backup
			case <-ctx.Done():
				return ctx.Err()
			}
			if err := send([]core.Event{}); err != nil {
				return err
			}
			continue
		}
		if err := send(evs); err != nil {
			return err
		}
		if r.Have <= have {
			return errors.New("the hub did not take the new events")
		}
	}
}

func (e *Engine) takeCommands(ctx context.Context, h link) error {
	for {
		var r struct{ Commands []core.Command }
		if err := call(ctx, h, "GET", "/runner/commands?wait=25", nil, &r); err != nil {
			return err
		}
		var done []string
		stand := map[string]bool{}
		if len(r.Commands) > 0 { // what came in may be old: this machine can have been asleep since
			var ids []string
			for _, c := range r.Commands {
				ids = append(ids, c.ID)
			}
			var s struct{ Stand []string }
			if err := call(ctx, h, "POST", "/runner/claim", map[string]any{"ids": ids}, &s); err != nil {
				return err
			}
			for _, id := range s.Stand {
				stand[id] = true
			}
		}
		for _, c := range r.Commands {
			if !stand[c.ID] { // taken back meanwhile
				done = append(done, c.ID)
				continue
			}
			if c.Kind == "diff.get" { // someone is looking at a page that waits for this
				e.wg.Go(func() {
					reply, no, _ := e.do(ctx, c)
					e.reply(ctx, h, c.ID, reply, no)
				})
				continue
			}
			reply, no, err := e.do(ctx, c)
			if err != nil {
				return err
			}
			if reply != nil || no != nil {
				e.reply(ctx, h, c.ID, reply, no)
			}
			done = append(done, c.ID)
		}
		if len(done) > 0 {
			if err := call(ctx, h, "POST", "/runner/ack", map[string]any{"ids": done}, nil); err != nil {
				return err
			}
		}
	}
}

// stands asks the hub, right before the step that cannot be undone, whether the approval of this task still counts.
// While the hub cannot be asked nothing is merged. why is empty when it stands.
func (e *Engine) stands(ctx context.Context, t *Task) (why string, err error) {
	p, err := core.VerifyProof(e.metaValue("hub_key"), t.Approval.Proof)
	if err != nil {
		return sentence(err.Error()), nil
	}
	for wait := 250 * time.Millisecond; ; wait = min(2*wait, 10*time.Second) {
		var r struct{ Stand []string }
		err := errors.New("not joined")
		if h := e.hub(); h.url != "" && h.token != "" {
			quick, cancel := context.WithTimeout(ctx, 20*time.Second)
			err = call(quick, h, "POST", "/runner/claim", map[string]string{"merge": p.ID}, &r)
			cancel()
		}
		switch {
		case ctx.Err() != nil:
			return "", ctx.Err()
		case errors.Is(err, ErrRemoved):
			return "This machine was disconnected from the board, so the approval does not count any more.", nil
		case err == nil && slices.Contains(r.Stand, p.ID):
			return "", nil
		case err == nil:
			return "The approval was taken back before the merge.", nil
		}
		if err := e.save(t, func(t *Task, x *tx) error {
			if why := "Waiting for the board to confirm the approval."; t.Reason != why {
				t.move(x, system, core.Merging, why)
			}
			return nil
		}); err != nil {
			return "", err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(wait):
		}
	}
}

func (e *Engine) reply(ctx context.Context, h link, id string, reply any, no error) {
	if no != nil {
		reply = map[string]string{"error": sentence(no.Error())}
	}
	if err := call(ctx, h, "POST", "/runner/reply/"+url.PathEscape(id), reply, nil); err != nil && ctx.Err() == nil {
		e.log.Info("An answer did not reach the hub.", "why", err)
	}
}

func call(ctx context.Context, h link, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, h.url+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if h.token != "" {
		req.Header.Set("Authorization", "Bearer "+h.token)
	}
	res, err := hubClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if err != nil {
		return err
	}
	if res.StatusCode == http.StatusUnauthorized && h.token != "" {
		return ErrRemoved
	}
	if res.StatusCode/100 != 2 {
		var said struct{ Error string }
		json.Unmarshal(b, &said)
		if said.Error == "" {
			said.Error = fmt.Sprintf("the hub answered %d", res.StatusCode)
		}
		return errors.New(oneLine(said.Error, 300))
	}
	if out == nil {
		return nil
	}
	return unmarshal(b, out)
}
