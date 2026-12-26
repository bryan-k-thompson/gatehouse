package engine

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"gatehouse/internal/core"
)

// The log is runner.db. Every change is one transaction holding the events and what the runner itself needs to
// carry on (the task row), forced to disk before anything acts on it. A task row can never disagree with its events.

const schema = `
CREATE TABLE IF NOT EXISTS events(seq INTEGER PRIMARY KEY, id TEXT NOT NULL UNIQUE, task TEXT NOT NULL, kind TEXT NOT NULL,
  at INTEGER NOT NULL, actor TEXT NOT NULL, data TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS events_task ON events(task, seq);
CREATE INDEX IF NOT EXISTS events_import ON events(kind, seq) WHERE kind='history.import';
CREATE TABLE IF NOT EXISTS tasks(id TEXT PRIMARY KEY, row TEXT NOT NULL) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS projects(id TEXT PRIMARY KEY, row TEXT NOT NULL) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS seen(id TEXT PRIMARY KEY) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS meta(k TEXT PRIMARY KEY, v TEXT NOT NULL) WITHOUT ROWID;`

var (
	system   = core.Actor{Type: "system", ID: "runner"}
	importer = core.Actor{Type: "system", ID: "importer"}
	errSeen  = errors.New("already done")
)

// tx collects what one change writes. Nothing in it exists until the whole transaction is on disk.
type tx struct {
	events   []core.Event
	projects []core.Project
	meta     map[string]string
	atLeast  int64 // the hub already holds events up to here
}

func (x *tx) emit(task string, by core.Actor, kind core.Kind, data any) {
	b, err := json.Marshal(data)
	if err != nil || data == nil {
		b = []byte("{}")
	}
	x.events = append(x.events, core.Event{ID: newID(), Task: task, Kind: kind, At: time.Now().UTC(), Actor: by, Data: shorten(b)})
}

const maxEvent = 512 << 10

// shorten cuts the longest texts and lists in an event until the event is no bigger than maxEvent. Short facts, such
// as a state or a commit, always stay.
func shorten(b []byte) []byte {
	for text, list := 128<<10, 2000; len(b) > maxEvent && list > 1; text, list = max(text/4, 100), list/4 {
		var v any
		d := json.NewDecoder(bytes.NewReader(b))
		d.UseNumber()
		if d.Decode(&v) != nil {
			break
		}
		b, _ = json.Marshal(cut(v, text, list))
	}
	if len(b) > maxEvent {
		return []byte("{}")
	}
	return b
}

func cut(v any, text, list int) any {
	switch v := v.(type) {
	case string:
		if len(v) > text {
			return strings.ToValidUTF8(v[:text], "") + "\n[cut here: it was too long to keep]"
		}
	case []any:
		if more := len(v) - list; more > 0 {
			var n int
			last, words := v[len(v)-1].(string)
			if _, err := fmt.Sscanf(last, "and %d more", &n); err == nil {
				more += n - 1 // it was cut before
			}
			if v = v[:list]; words {
				v = append(v, fmt.Sprintf("and %d more", more))
			}
		}
		for i := range v {
			v[i] = cut(v[i], text, list)
		}
		return v
	case map[string]any:
		for k := range v {
			if l, ok := v[k].([]any); ok && len(l) > list {
				if _, words := l[0].(string); !words {
					v[k+"_more"] = len(l) - list
				}
			}
			v[k] = cut(v[k], text, list)
		}
	}
	return v
}

type change struct {
	task string // "" when it is about no task
	once string // a command that must take effect only one time
	fn   func(t *Task, x *tx) error
	done chan error
}

// commit runs fn on a copy of the task and makes the result durable. When fn fails nothing has changed.
func (e *Engine) commit(task, once string, fn func(t *Task, x *tx) error) error {
	c := change{task, once, fn, make(chan error, 1)}
	select {
	case e.changes <- c:
	case <-e.closed:
		return errClosed
	}
	return <-c.done
}

// writer is the only thing that writes. Changes that arrive together share one trip to the disk.
func (e *Engine) writer() {
	defer close(e.writerDone)
	for {
		var batch []change
		select {
		case c := <-e.changes:
			batch = append(batch, c)
		case <-e.closed:
			return
		}
	more:
		for len(batch) < 200 {
			select {
			case c := <-e.changes:
				batch = append(batch, c)
			default:
				break more
			}
		}
		e.write(batch)
	}
}

func (e *Engine) write(batch []change) {
	results := make([]error, len(batch))
	rows := map[string]*Task{}
	meta := map[string]string{}
	seq := e.lastSeq.Load()
	err := func() error {
		if e.broken.Load() != nil {
			return *e.broken.Load()
		}
		db, err := e.db.Begin()
		if err != nil {
			return err
		}
		defer db.Rollback()
		for i, c := range batch {
			if c.once != "" {
				var n int
				if err := db.QueryRow("SELECT count(*) FROM seen WHERE id=?", c.once).Scan(&n); err != nil {
					return err
				}
				if n > 0 {
					results[i] = errSeen
					continue
				}
			}
			old := rows[c.task]
			if old == nil {
				old = e.task(c.task)
			}
			var t *Task
			var before []byte
			if c.task != "" {
				t = &Task{}
				if old != nil {
					before, _ = json.Marshal(old)
					if err := json.Unmarshal(before, t); err != nil {
						return err
					}
				}
			}
			x := &tx{meta: map[string]string{}}
			if results[i] = c.fn(t, x); results[i] != nil {
				continue
			}
			if c.once != "" {
				if _, err := db.Exec("INSERT INTO seen(id) VALUES(?)", c.once); err != nil {
					return err
				}
			}
			for seq+int64(len(x.events)) < x.atLeast {
				x.emit("", system, core.RunnerHello, e.info())
			}
			for _, ev := range x.events {
				seq++
				actor, _ := json.Marshal(ev.Actor)
				if _, err := db.Exec("INSERT INTO events(seq,id,task,kind,at,actor,data) VALUES(?,?,?,?,?,?,?)",
					seq, ev.ID, ev.Task, string(ev.Kind), ev.At.UnixNano(), string(actor), string(ev.Data)); err != nil {
					return err
				}
			}
			if t != nil {
				after, err := json.Marshal(t)
				if err != nil {
					return err
				}
				if string(after) != string(before) {
					if _, err := db.Exec("INSERT INTO tasks(id,row) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET row=excluded.row", c.task, string(after)); err != nil {
						return err
					}
				}
				rows[c.task] = t
			}
			for _, p := range x.projects {
				b, _ := json.Marshal(p)
				if _, err := db.Exec("INSERT INTO projects(id,row) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET row=excluded.row", p.ID, string(b)); err != nil {
					return err
				}
				e.mu.Lock() // at once, so the next change in this batch sees it
				e.projects[p.ID] = p
				e.mu.Unlock()
			}
			for k, v := range x.meta {
				if _, err := db.Exec("INSERT INTO meta(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v", k, v); err != nil {
					return err
				}
				meta[k] = v
			}
		}
		return db.Commit()
	}()
	hit("saved")
	if err == nil {
		e.mu.Lock()
		for id, t := range rows {
			e.tasks[id] = t
		}
		for k, v := range meta {
			e.meta[k] = v
		}
		e.mu.Unlock()
		e.lastSeq.Store(seq)
		poke(e.newEvents)
	} else if e.broken.Load() == nil {
		// What is on disk is still whole. Carrying on without a log is not an option, so everything stops here.
		err = fmt.Errorf("Gatehouse could not save to %s, so it stopped. Nothing already saved is lost. Free some disk space or fix the folder, then start it again. (%w)", e.home, err)
		e.broken.Store(&err)
		close(e.brokenC)
	}
	for i, c := range batch {
		if err != nil {
			results[i] = err
		}
		c.done <- results[i]
	}
}

// eventsAfter reads the log in order, up to about max bytes of data. It leaves out what is saved but not yet known to
// the rest of the program: an answer to it could come before we are ready for that.
func (e *Engine) eventsAfter(seq int64, n, max int) ([]core.Event, error) {
	rows, err := e.reader.Query("SELECT seq,id,task,kind,at,actor,data FROM events WHERE seq>? AND seq<=? ORDER BY seq LIMIT ?", seq, e.lastSeq.Load(), n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	runner := e.metaValue("runner")
	var out []core.Event
	for size := 0; rows.Next(); {
		ev, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		ev.Runner, ev.Data = runner, shorten(ev.Data)
		if size += len(ev.Data) + 300; size > max && len(out) > 0 {
			break
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func scanEvent(rows *sql.Rows) (ev core.Event, err error) {
	var at int64
	var actor, data string
	if err = rows.Scan(&ev.Seq, &ev.ID, &ev.Task, &ev.Kind, &at, &actor, &data); err == nil {
		ev.At, ev.Data = time.Unix(0, at).UTC(), json.RawMessage(data)
		err = json.Unmarshal([]byte(actor), &ev.Actor)
	}
	return
}

func openDB(path string, more string) (*sql.DB, error) {
	return sql.Open("sqlite", path+"?_pragma=busy_timeout(10000)&_pragma=synchronous(EXTRA)&_pragma=fullfsync(1)&_pragma=checkpoint_fullfsync(1)"+more)
}

func (e *Engine) load() error {
	if _, err := e.db.Exec(schema); err != nil {
		return err
	}
	if err := e.db.QueryRow("SELECT COALESCE(MAX(seq),0) FROM events").Scan(new(int64)); err != nil {
		return err
	}
	var last int64
	e.db.QueryRow("SELECT COALESCE(MAX(seq),0) FROM events").Scan(&last)
	e.lastSeq.Store(last)
	each := func(q string, fn func(k, v string) error) error {
		rows, err := e.db.Query(q)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k, v string
			if err := rows.Scan(&k, &v); err != nil {
				return err
			}
			if err := fn(k, v); err != nil {
				return err
			}
		}
		return rows.Err()
	}
	if err := each("SELECT k,v FROM meta", func(k, v string) error { e.meta[k] = v; return nil }); err != nil {
		return err
	}
	if err := each("SELECT id,row FROM projects", func(k, v string) error {
		var p core.Project
		err := json.Unmarshal([]byte(v), &p)
		e.projects[k] = p
		return err
	}); err != nil {
		return err
	}
	return each("SELECT id,row FROM tasks", func(k, v string) error {
		t := &Task{}
		err := json.Unmarshal([]byte(v), t)
		e.tasks[k] = t
		return err
	})
}

var idText = base32.NewEncoding("0123456789abcdefghjkmnpqrstvwxyz").WithPadding(base32.NoPadding)

// newID sorts by time and is unique.
func newID() string {
	b := make([]byte, 16)
	ms := time.Now().UnixMilli()
	for i := 0; i < 6; i++ {
		b[i] = byte(ms >> (40 - 8*i))
	}
	rand.Read(b[6:])
	return strings.ToLower(idText.EncodeToString(b))
}

func poke(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}
