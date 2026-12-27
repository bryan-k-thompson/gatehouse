package hub

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"gatehouse/internal/core"

	webpush "github.com/SherClockHolmes/webpush-go"
)

func (h *Hub) routesPush() {
	h.handle("GET /api/push/key", signed, func(c *call) (any, error) { return map[string]string{"key": c.h.push.public}, nil })
	h.handle("POST /api/push/subscribe", signed, (*call).pushOn)
	h.handle("DELETE /api/push/subscribe", signed, (*call).pushOff)
}

// notice is one knock on the phones of an organisation's people.
type notice struct {
	Org   string `json:"org"`
	Title string `json:"title"`
	Body  string `json:"body"`
	Task  string `json:"task"`
	Tag   string `json:"tag"`
}

// pusher sends to the push service each browser chose itself. The text is encrypted for that browser, so the service in
// the middle cannot read it.
type pusher struct {
	h       *Hub
	public  string
	private string
	client  *http.Client
	ch      chan notice
}

func newPusher(h *Hub) (*pusher, error) {
	keys, err := h.db.meta("vapid", func() (string, error) {
		private, public, err := webpush.GenerateVAPIDKeys()
		return private + " " + public, err
	})
	if err != nil {
		return nil, err
	}
	p := &pusher{h: h, ch: make(chan notice, 1000)}
	p.private, p.public, _ = strings.Cut(keys, " ")
	// The address comes from a person's browser, so it must not be a way to make the hub call its own network.
	dial := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, addr string, _ syscall.RawConn) error {
		a, err := netip.ParseAddrPort(addr)
		if err != nil || !public(a.Addr()) {
			return errors.New("not a public address")
		}
		return nil
	}}
	p.client = &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{DialContext: dial.DialContext, TLSHandshakeTimeout: 10 * time.Second, MaxIdleConns: 20},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if h.c.pushClient != nil {
		p.client = h.c.pushClient
	}
	for range 4 {
		h.bg.Go(p.run)
	}
	return p, nil
}

var reserved = func() (out []netip.Prefix) {
	for _, s := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "198.18.0.0/15", "240.0.0.0/4", "64:ff9b::/96", "64:ff9b:1::/48", "2002::/16", "2001::/32"} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

func public(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}
	for _, p := range reserved {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

func (c *call) pushOn() (any, error) {
	var s webpush.Subscription
	if err := c.read(&s); err != nil {
		return nil, err
	}
	u, err := url.Parse(s.Endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || len(s.Endpoint) > 2000 || len(s.Keys.Auth) > 100 || len(s.Keys.P256dh) > 200 {
		return nil, fail(400, "bad_push", "This browser's notification address could not be used.")
	}
	b, _ := json.Marshal(s)
	return map[string]any{"ok": true}, c.h.db.tx(c.r.Context(), func(tx *sql.Tx) error {
		// One browser belongs to whoever signed in on it last.
		if _, err := tx.Exec(`insert into push values(?,?,?) on conflict(endpoint) do update set user=excluded.user, sub=excluded.sub`, s.Endpoint, c.user.ID, string(b)); err != nil {
			return err
		}
		_, err := tx.Exec(`delete from push where user=? and rowid not in (select rowid from push where user=? order by rowid desc limit 20)`, c.user.ID, c.user.ID)
		return err
	})
}

func (c *call) pushOff() (any, error) {
	var in struct{ Endpoint string }
	if err := c.read(&in); err != nil {
		return nil, err
	}
	_, err := c.h.db.w.ExecContext(c.r.Context(), `delete from push where endpoint=? and user=?`, in.Endpoint, c.user.ID)
	return map[string]any{"ok": true}, err
}

func (p *pusher) queue(n notice) {
	select {
	case p.ch <- n:
	default: // a missed knock is better than a hub that waits; the board still shows it
	}
}

func (p *pusher) run() {
	for {
		select {
		case <-p.h.ctx.Done():
			return
		case n := <-p.ch:
			if err := p.send(n); err != nil && p.h.ctx.Err() == nil {
				p.h.c.Log.Error("sending notifications", "err", err)
			}
		}
	}
}

func (p *pusher) send(n notice) error {
	ctx, cancel := context.WithTimeout(p.h.ctx, time.Minute)
	defer cancel()
	// Who is in the organisation is read now, not when the phone was registered.
	var subs []string
	err := rows(ctx, p.h.db.r, func(rs *sql.Rows) error {
		var s string
		err := rs.Scan(&s)
		subs = append(subs, s)
		return err
	}, `select p.sub from push p join members m on m.user=p.user where m.org=? and m.role!='viewer'`, n.Org)
	if err != nil {
		return err
	}
	body, err := json.Marshal(n)
	if err != nil {
		return err
	}
	for _, s := range subs {
		var sub webpush.Subscription
		if json.Unmarshal([]byte(s), &sub) != nil {
			continue
		}
		u, _ := url.Parse(p.h.origin)
		res, err := webpush.SendNotificationWithContext(ctx, body, &sub, &webpush.Options{HTTPClient: p.client, Subscriber: "https://" + u.Hostname(), TTL: 24 * 3600,
			Urgency: webpush.UrgencyHigh, VAPIDPublicKey: p.public, VAPIDPrivateKey: p.private})
		if err != nil {
			continue // that phone's service is away; the next knock may get through
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
		res.Body.Close()
		if res.StatusCode == http.StatusGone || res.StatusCode == http.StatusNotFound {
			if _, err := p.h.db.w.ExecContext(ctx, `delete from push where endpoint=?`, sub.Endpoint); err != nil {
				return err
			}
		}
	}
	return nil
}

// worthAKnock picks the few moments that need a person.
func worthAKnock(org string, ev core.Event, before core.State, after *task) []notice {
	if time.Since(ev.At) > 30*time.Minute { // old news from a machine that was away
		return nil
	}
	n := notice{Org: org, Task: after.ID, Tag: after.ID, Body: after.Title}
	switch ev.Kind {
	case core.AskOpened:
		var a core.Ask
		if json.Unmarshal(ev.Data, &a) != nil {
			return nil
		}
		n.Title = either(clean(a.Title, 100), "The agent has a question")
		n.Body += "\n" + clean(a.Detail, 300)
	case core.TaskState:
		if before == after.State {
			return nil
		}
		switch after.State {
		case core.Ready:
			n.Title = "Ready for you to approve"
		case core.Found:
			n.Title = "The bug hunt has ended"
			n.Body += "\n" + clean(after.Reason, 300)
		case core.Failed:
			n.Title = "This task needs help"
			n.Body += "\n" + clean(after.Reason, 300)
		default:
			return nil
		}
	default:
		return nil
	}
	return []notice{n}
}
