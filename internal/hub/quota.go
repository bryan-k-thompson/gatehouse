package hub

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"gatehouse/internal/core"
)

// Limits hold for each organisation, so that one cannot use up the hub for the others. Reaching one only stops new
// things: reading, exporting, answering and approving always work. A zero field means the usual value.
type Limits struct {
	People   int
	Machines int
	Tasks    int   // not finished yet
	Bytes    int64 // on disk
	Imports  int   // items brought over from other tools
	Rate     int   // bytes of news a second from all its machines together; an event counts as eventCost bytes more
}

const (
	eventCost  = 2000
	burst      = 10       // seconds of news that may come at once, as after a night offline
	maxEvent   = 1 << 20  // one event; longer ones are shortened, their machine keeps the whole
	orgReading = 16 << 20 // bytes of news being read at one moment, for one organisation
	hubReading = 24 << 20
	orgShowing = 24 << 20 // bytes in memory for answers on their way out, for one organisation
	hubShowing = 96 << 20
	answerSize = 1500 << 10 // of events or entries in one answer; the next one goes on from there
	answerTime = time.Minute
	longEvent  = 4 << 10 // what an agent says in more than this is read from disk when somebody looks at that task
	keepFirst  = 1 << 20 // of what an agent said and did in one task
	keepLast   = 4 << 20
	keepSpare  = 1 << 20  // gathered before the middle is taken out again
	streamRate = 50 << 20 // bytes a second to all open pages of one organisation; a page that falls behind starts over
)

func (l Limits) filled(local bool) Limits {
	usual := Limits{1000, 1000, 1000, 5 << 30, 200_000, 5 << 20}
	if local {
		usual = Limits{1 << 30, 1 << 30, 1 << 30, 1 << 60, 1 << 30, 1 << 30}
	}
	set := func(v *int, d int) {
		if *v == 0 {
			*v = d
		}
	}
	set(&l.People, usual.People)
	set(&l.Machines, usual.Machines)
	set(&l.Tasks, usual.Tasks)
	set(&l.Imports, usual.Imports)
	set(&l.Rate, usual.Rate)
	if l.Bytes == 0 {
		l.Bytes = usual.Bytes
	}
	return l
}

func limitReached(msg string, args ...any) *Fail { return fail(409, "limit", msg, args...) }

func size(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%d MB", n>>20)
	}
	return fmt.Sprintf("%d KB", n>>10)
}

func (o *org) full() bool { return o.bytes.Load() >= o.h.c.Limits.Bytes }

func (h *Hub) storageFull() *Fail {
	return limitReached("This organisation has used all of its %s of space, so no new tasks can start. An owner can free space in the settings. Nothing is lost, and everything can still be read.", size(h.c.Limits.Bytes))
}

// roomForTask says whether one more task may start.
func (o *org) roomForTask() error {
	if o.full() {
		return o.h.storageFull()
	}
	if n := len(o.list(func(s *snap) bool { return !s.finished() })); n >= o.h.c.Limits.Tasks {
		return limitReached("%d tasks are unfinished here, which is the most there can be. Finish or stop some first.", n)
	}
	return nil
}

func (o *org) measure() {
	var n int64
	if err := o.db.r.QueryRow(`select (c.page_count - f.freelist_count) * s.page_size from pragma_page_count c, pragma_freelist_count f, pragma_page_size s`).Scan(&n); err == nil {
		o.bytes.Store(n)
	}
}

func (c *call) usage() (map[string]any, error) {
	o, l := c.org, c.h.c.Limits
	var people, machines int
	err := c.h.db.r.QueryRowContext(c.r.Context(), `select (select count(*) from members where org=?), (select count(*) from runners where org=?)`, o.id, o.id).Scan(&people, &machines)
	tasks := len(o.list(func(s *snap) bool { return !s.finished() }))
	notices := []string{}
	switch b := o.bytes.Load(); {
	case b >= l.Bytes:
		notices = append(notices, c.h.storageFull().Msg)
	case b >= l.Bytes/10*9:
		notices = append(notices, fmt.Sprintf("%s of %s of space is used. When it is full, no new tasks can start. An owner can free space in the settings.", size(b), size(l.Bytes)))
	}
	if n := o.leftOut.Load(); n > 0 {
		notices = append(notices, fmt.Sprintf("%d imported items did not fit and were left out. The machine that sent them still has them; make room and import again.", n))
	}
	return map[string]any{"bytes": o.bytes.Load(), "bytes_max": l.Bytes, "tasks": tasks, "tasks_max": l.Tasks, "people": people, "people_max": l.People,
		"machines": machines, "machines_max": l.Machines, "imports": o.imports.Load(), "imports_max": l.Imports, "notices": notices}, err
}

// tidy frees space: it takes out what agents said and did, step by step, in tasks that finished long ago. The task as it
// ended, its checks, review, approval and the record all stay.
func (c *call) tidy() (any, error) {
	var in struct{ Days *int }
	if err := c.read(&in); err != nil {
		return nil, err
	}
	if in.Days == nil || *in.Days < 0 {
		return nil, fail(400, "bad_request", "Say after how many days a finished task may be tidied.")
	}
	o := c.org
	before := o.bytes.Load()
	old := o.list(func(s *snap) bool {
		return s.finished() && time.Since(s.UpdatedAt) > time.Duration(*in.Days)*24*time.Hour
	})
	for len(old) > 0 { // a few at a time, so that others here are not kept waiting
		some := old[:min(len(old), 50)]
		old = old[len(some):]
		err := o.write(c.r.Context(), func(t *tx) error {
			for _, s := range some {
				// Kept as worked out first: afterwards the log alone can no longer tell it.
				if err := putTask(t.Tx, t.look(s.ID)); err != nil {
					return err
				}
				// The newest event of each machine stays: it says how far that machine had got.
				if _, err := t.Exec(`delete from events where task=? and kind in (?,?,?) and seq<(select max(seq) from events m where m.runner=events.runner)`,
					s.ID, core.AgentText, core.AgentTool, core.AgentUsage); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	o.measure()
	freed := max(before-o.bytes.Load(), 0)
	return map[string]any{"ok": true, "freed": freed}, c.note("tidied", fmt.Sprintf("freed %s by taking out what agents said in tasks finished more than %d days ago", size(freed), *in.Days))
}

// agentCut stands where the middle of a long talk was taken out.
const agentCut core.Kind = "agent.cut"

type cutData struct {
	Bytes  int64 `json:"bytes"`
	Pieces int64 `json:"pieces"`
}

// cutMiddle keeps the start and the newest part of what an agent said and did in a task. All other events stay.
func (t *tx) cutMiddle(v *task) error {
	rs, err := t.Query(`select pos, kind, length(body), case kind when ? then body end from events where task=? and kind in (?,?,?) and not hidden order by pos`,
		agentCut, v.ID, core.AgentText, core.AgentTool, agentCut)
	if err != nil {
		return err
	}
	defer rs.Close()
	type piece struct{ pos, size int64 }
	var first, rest int64
	var later []piece // what comes after the start, or after the gap there is already
	var gap int64
	var left cutData
	for rs.Next() {
		var p piece
		var kind core.Kind
		var body []byte
		if err := rs.Scan(&p.pos, &kind, &p.size, &body); err != nil {
			return err
		}
		if kind == agentCut {
			var ev core.Event
			_ = json.Unmarshal(body, &ev)
			_ = json.Unmarshal(ev.Data, &left)
			for _, x := range later {
				first += x.size
			}
			gap, later, rest = p.pos, nil, 0
		} else if gap == 0 && len(later) == 0 && first+p.size <= keepFirst {
			first += p.size
		} else {
			later = append(later, p)
			rest += p.size
		}
	}
	if err := rs.Err(); err != nil {
		return err
	}
	var last int64
	for _, p := range later {
		if rest <= keepLast {
			break
		}
		last, rest = p.pos, rest-p.size
		left.Bytes += p.size
		left.Pieces++
	}
	v.said = first + rest
	if last == 0 {
		return nil
	}
	if gap == 0 {
		gap = later[0].pos
	}
	var body []byte
	var ev core.Event
	if err := t.QueryRow(`select body from events where pos=?`, gap).Scan(&body); err != nil {
		return err
	}
	if err := json.Unmarshal(body, &ev); err != nil {
		return err
	}
	ev.Kind, ev.Actor = agentCut, core.Actor{Type: "system", ID: "hub"}
	ev.Data, _ = json.Marshal(left)
	if body, err = json.Marshal(ev); err != nil {
		return err
	}
	if _, err := t.Exec(`update events set kind=?, body=? where pos=?`, agentCut, body, gap); err != nil {
		return err
	}
	_, err = t.Exec(`delete from events where task=? and kind in (?,?) and not hidden and pos>? and pos<=?`, v.ID, core.AgentText, core.AgentTool, gap, last)
	return err
}

// ---- What is on its way to readers takes no more memory than there is room for ----

var tooManyReaders = fail(503, "busy", "Many people are reading long things at once. Please try again in a moment.")

func (o *org) hold(ctx context.Context, n int64) (release func(), err error) {
	n = min(n, orgShowing)
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if o.showing.Acquire(ctx, n) != nil {
		return nil, tooManyReaders
	}
	if o.h.showing.Acquire(ctx, n) != nil {
		o.showing.Release(n)
		return nil, tooManyReaders
	}
	return func() { o.h.showing.Release(n); o.showing.Release(n) }, nil
}

// body reads one event. It is empty when the event was taken out meanwhile.
func (o *org) body(ctx context.Context, pos int64) (b []byte, err error) {
	err = o.db.r.QueryRowContext(ctx, `select body from events where pos=?`, pos).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return b, err
}

// ---- News from machines comes in no faster than one organisation's share ----

// meter is an allowance that fills up steadily. It may be overdrawn once; then the next one waits.
type meter struct {
	mu   sync.Mutex
	left float64
	at   time.Time
}

// spend takes n and says how long to wait before asking for more.
func (m *meter) spend(n, rate int) time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	now, r := time.Now(), float64(rate)
	if m.at.IsZero() {
		m.left = r * burst
	} else {
		m.left = min(r*burst, m.left+r*now.Sub(m.at).Seconds())
	}
	m.at = now
	m.left -= float64(n)
	if m.left >= 0 {
		return 0
	}
	return time.Duration(-m.left / r * float64(time.Second))
}

var slowNews = fail(429, "slow_down", "This organisation's machines are sending more than their share, so this one has to wait a little. Nothing is lost.")

// admit waits for this organisation's turn before a machine's news is even read. The machine keeps what it could not send.
func (m *machine) admit(limit int64) (done func(), err error) {
	if wait := m.org.meter.spend(0, m.h.c.Limits.Rate); wait > 0 {
		if wait > 10*time.Second {
			m.w.Header().Set("Retry-After", "10")
			return nil, slowNews
		}
		select {
		case <-time.After(wait):
		case <-m.r.Context().Done():
			return nil, m.r.Context().Err()
		}
	}
	done, n, err := m.room(limit)
	m.org.meter.spend(int(n), m.h.c.Limits.Rate)
	return done, err
}

// room waits until there is memory for what a machine sends.
func (m *machine) room(limit int64) (done func(), n int64, err error) {
	if n = m.r.ContentLength; n < 0 || n > limit {
		n = limit
	}
	ctx, cancel := context.WithTimeout(m.r.Context(), 20*time.Second)
	defer cancel()
	if m.org.reading.Acquire(ctx, n) != nil {
		return nil, n, slowNews
	}
	if m.h.reading.Acquire(ctx, n) != nil {
		m.org.reading.Release(n)
		return nil, n, slowNews
	}
	return func() { m.h.reading.Release(n); m.org.reading.Release(n) }, n, nil
}

// shorten cuts long texts and lists in one huge event, so that it can be shown at all. What it is about always stays.
func shorten(ev *core.Event) {
	if ev.Kind != core.HistoryImport {
		ev.Data = shortened(ev.Data, maxEvent)
	}
}

func shortened(b json.RawMessage, most int) json.RawMessage {
	for text, items := 64<<10, 4096; len(b) > most && text > 100; text, items = text/4, items/4 {
		var v any
		d := json.NewDecoder(bytes.NewReader(b))
		d.UseNumber()
		if d.Decode(&v) != nil {
			break
		}
		b, _ = json.Marshal(shorter(v, text, items))
	}
	if len(b) > most {
		b, _ = json.Marshal(core.TextData{Text: "[This was too large for the hub. The machine that sent it has all of it.]"})
	}
	return b
}

func shorter(v any, text, items int) any {
	switch v := v.(type) {
	case string:
		if len(v) > text {
			return cut(v, text) + "\n[cut here: the machine that sent this has all of it]"
		}
	case []any:
		if len(v) > items {
			words := make([]string, 0, len(v))
			for _, x := range v {
				if s, ok := x.(string); ok {
					words = append(words, s)
				}
			}
			all := len(words) == len(v)
			if v = v[:items]; all {
				words = few(words, items)
				v = append(v, words[items])
			}
		}
		for i := range v {
			v[i] = shorter(v[i], text, items)
		}
		return v
	case map[string]any:
		for k := range v {
			v[k] = shorter(v[k], text, items)
		}
	}
	return v
}
