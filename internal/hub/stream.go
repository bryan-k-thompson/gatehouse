package hub

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"gatehouse/internal/core"
)

// sub is one open live stream.
type sub struct {
	user, sess string
	wake       chan struct{}
	ctx        context.Context
	end        context.CancelFunc
}

var runnersChanged = &msg{kind: "runner.changed", ev: []byte(`{"kind":"runner.changed"}`)}

// kick ends the open streams that match: rights are checked when a stream opens, so changing them closes it.
func (o *org) kick(match func(*sub) bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for s := range o.subs {
		if match(s) {
			s.end()
		}
	}
}

func (h *Hub) kick(orgID string, match func(*sub) bool) {
	h.mu.Lock()
	var hit []*org
	for id, o := range h.orgs {
		if (orgID == "" || id == orgID) && o.refs > 0 {
			hit = append(hit, o)
		}
	}
	h.mu.Unlock()
	for _, o := range hit {
		o.kick(match)
	}
}

func chatty(k core.Kind) bool {
	return k == core.AgentText || k == core.AgentTool || k == core.AgentUsage
}

const (
	maxStreams = 100  // for one person
	catchUp    = 3000 // events a returning page is sent; more than that and it should start over
	settle     = 40 * time.Millisecond
	calm       = time.Second // how often a task nobody has open may repeat itself, when few are busy
	perCalm    = 50          // how many such repeats one page gets in that time, however many are busy
)

func (c *call) lookAt(t *task) look {
	return look{can: roles[c.mem.Role] >= member, own: c.mem.OtherApprover && t.CreatedBy == c.user.ID}
}

func (c *call) stream() (any, error) {
	o, q := c.org, c.r.URL.Query()
	from := c.r.Header.Get("Last-Event-ID")
	if from == "" {
		from = q.Get("after")
	}
	after, _ := strconv.ParseInt(from, 10, 64)
	focus, thin := q.Get("focus"), q.Has("focus")

	ctx, end := context.WithCancel(c.r.Context())
	defer end()
	s := &sub{user: c.user.ID, sess: c.sess.Hash, wake: make(chan struct{}, 1), ctx: ctx, end: end}
	o.mu.Lock()
	if from == "" {
		after = o.pos
	}
	pos := o.pos
	seen := o.ringEnd // everything after this comes from the ring, everything up to it from disk
	mine := 0
	for x := range o.subs {
		if x.user == s.user {
			mine++
		}
	}
	if mine < maxStreams {
		o.subs[s] = struct{}{}
	}
	o.mu.Unlock()
	if mine >= maxStreams {
		return nil, fail(429, "too_many", "You have Gatehouse open in too many places at once. Close some tabs.")
	}
	defer func() {
		o.mu.Lock()
		delete(o.subs, s)
		o.mu.Unlock()
	}()
	// Checked again now that a removal would find this stream: nobody slips in between.
	if err := c.still(ctx); err != nil {
		return nil, err
	}

	w := c.w
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	whole := func(m *msg) bool { return !m.long || !thin || m.id == focus }
	weight := func(m *msg) int {
		if whole(m) {
			return m.size
		}
		return len(m.ev)
	}
	write := func(parts ...[]byte) error {
		_ = rc.SetWriteDeadline(time.Now().Add(20 * time.Second))
		for _, p := range parts {
			if _, err := w.Write(p); err != nil {
				return err
			}
		}
		return nil
	}
	put := func(m *msg, id int64, withTask bool) error {
		ev := m.ev
		if m.long && whole(m) {
			release, err := o.hold(ctx, 2*int64(m.size))
			if err != nil {
				return err
			}
			defer release()
			if b, err := o.body(ctx, m.pos); err != nil {
				return err
			} else if b != nil {
				ev = b
			}
		}
		head, task := "event: change\n", []byte("null")
		if id > 0 {
			head += fmt.Sprintf("id: %d\n", id)
		}
		if v := m.task; withTask {
			if v == nil {
				v = o.task(m.id)
			}
			if v != nil {
				task = v.json(c.lookAt(&v.task))
			}
		}
		return write([]byte(head+`data: {"event":`), ev, []byte(`,"task":`), task, []byte("}\n\n"))
	}
	reload := func() (any, error) {
		if write([]byte("event: reload\ndata: {}\n\n")) == nil {
			_ = rc.Flush()
		}
		return done{}, nil
	}

	// First what was missed. After a restart from a backup the page can even be ahead of us: then it starts over too.
	if after > pos || pos-after > catchUp {
		return reload()
	}
	missed, err := o.eventsBetween(ctx, after, pos)
	if err != nil {
		return done{}, nil
	}
	size, latest := 0, map[string]*msg{}
	for _, m := range missed {
		size += weight(m)
		latest[m.id] = m
	}
	for id := range latest {
		if v := o.task(id); v != nil {
			size += len(v.json(c.lookAt(&v.task)))
		}
	}
	if size > answerSize {
		return reload()
	}
	if write([]byte(": ready\n\n")) != nil {
		return done{}, nil
	}
	for _, m := range missed {
		b, err := o.body(ctx, m.pos)
		if err == nil && b == nil {
			continue // taken out just now
		}
		if m.ev = b; m.long && !whole(m) {
			var ev core.Event
			_ = json.Unmarshal(b, &ev)
			m.ev = brief(ev)
		}
		if err != nil || put(m, m.pos, latest[m.id] == m) != nil {
			return done{}, nil
		}
		m.ev = nil
	}
	if rc.Flush() != nil {
		return done{}, nil
	}

	type held struct {
		m    *msg
		sent time.Time
	}
	quiet := map[string]*held{} // newest unsent chatty message of each task not in focus
	last := pos                 // everything up to here was sent or is held
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	drain := time.NewTicker(calm / 4)
	defer drain.Stop()
	if !thin {
		drain.Stop()
	}
	for {
		select {
		case <-ctx.Done():
			if c.r.Context().Err() == nil {
				return reload()
			}
			return done{}, nil
		case <-ping.C:
			if err := c.still(ctx); err != nil { // sign-in or membership may have run out meanwhile
				return reload()
			}
			if write([]byte("event: ping\ndata: {}\n\n")) != nil || rc.Flush() != nil {
				return done{}, nil
			}
			continue
		case <-drain.C:
		case <-s.wake:
			// Let a burst gather, so that it costs one write.
			select {
			case <-time.After(settle):
			case <-ctx.Done():
				continue
			}
		}
		o.mu.Lock()
		n := o.ringEnd - seen
		if n > int64(len(o.ring)) {
			o.mu.Unlock()
			return reload()
		}
		fresh := slices.Clone(o.ring[int64(len(o.ring))-n:])
		seen = o.ringEnd
		o.mu.Unlock()

		var now []*msg
		for _, m := range fresh {
			last = max(last, m.pos)
			if !thin || m.id == "" || m.id == focus {
				now = append(now, m)
				continue
			}
			h := quiet[m.id]
			if h == nil {
				h = &held{}
				quiet[m.id] = h
			}
			if chatty(m.kind) {
				h.m = m
			} else {
				now = append(now, m)
				h.m = nil // this one shows the task as it is now
			}
		}
		t := time.Now()
		rest := calm * time.Duration(1+len(quiet)/perCalm)
		safe := last // a page that comes back with this id misses nothing, held messages included
		for id, h := range quiet {
			switch {
			case h.m != nil && t.Sub(h.sent) >= rest:
				now = append(now, h.m)
				h.m, h.sent = nil, t
			case h.m != nil:
				safe = min(safe, h.m.pos-1)
			case t.Sub(h.sent) > 2*rest:
				delete(quiet, id)
			}
		}
		size := 0
		for _, m := range now {
			size += weight(m)
		}
		if size > answerSize { // too far behind
			return reload()
		}
		for i, m := range now {
			id := m.pos
			if thin {
				id = 0
				if i == len(now)-1 {
					id = safe
				}
			}
			if put(m, id, true) != nil {
				return done{}, nil
			}
		}
		busy := o.pouring.spend(size, streamRate)
		if len(now) > 0 && rc.Flush() != nil {
			return done{}, nil
		}
		if busy > 0 {
			select {
			case <-time.After(min(busy, 5*time.Second)):
			case <-ctx.Done():
			}
		}
	}
}

// still answers whether the person is still signed in and still has the same role here.
func (c *call) still(ctx context.Context) error {
	var n int
	err := c.h.db.r.QueryRowContext(ctx, `select count(*) from sessions s join members m on m.user=s.user where s.hash=? and s.seen>? and m.org=? and m.role=?`,
		c.sess.Hash, time.Now().Add(-sessionLife).Unix(), c.mem.Org, c.mem.Role).Scan(&n)
	if err != nil {
		return err
	}
	if n == 0 {
		return errNotMember
	}
	return nil
}

// eventsBetween lists what a page missed, without the events themselves.
func (o *org) eventsBetween(ctx context.Context, after, upto int64) (out []*msg, err error) {
	if after == upto {
		return nil, nil
	}
	err = rows(ctx, o.db.r, func(rs *sql.Rows) error {
		m := &msg{}
		err := rs.Scan(&m.pos, &m.kind, &m.id, &m.size)
		m.long = tooLong(m.kind, m.size)
		out = append(out, m)
		return err
	}, `select pos, kind, task, length(body) from events where pos>? and pos<=? and not hidden order by pos`, after, upto)
	return out, err
}
