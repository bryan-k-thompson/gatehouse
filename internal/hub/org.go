package hub

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"gatehouse/internal/core"

	"golang.org/x/sync/semaphore"
)

var orgSteps = []string{`
create table if not exists events(pos integer primary key, runner text not null, seq int not null, task text not null, kind text not null, body blob not null,
  hidden int not null default 0, unique(runner, seq));
create index if not exists events_task on events(task, pos) where task != '';
create table if not exists tasks(id text primary key, pos int not null, body blob not null);
create table if not exists runners(id text primary key, info blob not null);
create table if not exists commands(n integer primary key autoincrement, id text not null unique, runner text not null, task text not null, body blob not null);
create index if not exists commands_runner on commands(runner, n);
create table if not exists meta(k text primary key, v int not null);
create table if not exists record(seq integer primary key, task text not null, body blob not null, hash text not null);
create index if not exists record_task on record(task, seq);
create trigger if not exists record_keep before delete on record begin select raise(abort, 'the record is never changed'); end;
create trigger if not exists record_same before update on record begin select raise(abort, 'the record is never changed'); end;
create table if not exists history(id integer primary key, source text not null, type text not null, ref text not null, title text not null, at int not null, body blob not null, unique(source, type, ref));
create virtual table if not exists history_words using fts5(title, body);
`, `
-- approvals that count, by the id in their proof. cleared: its machine was told that it may merge.
create table approvals(id text primary key, runner text not null, task text not null, head text not null, user text not null, name text not null, cleared int not null default 0);
create index approvals_task on approvals(task);
`}

// hubRunner marks events the hub itself wrote because a person pressed something.
const hubRunner = "hub"

// org is one organisation's open file and the board worked out from it. All writes go through one goroutine, which
// commits whatever is waiting in one go: with many machines sending at once, that is what keeps it quick.
type org struct {
	fixing sync.Mutex // held while fixes for a hunt's bugs are started
	id     string
	h      *Hub
	once   sync.Once
	err    error
	refs   int // guarded by Hub.mu, with used
	used   time.Time

	ready  atomic.Bool // open and not closed
	opened time.Time

	bytes   atomic.Int64 // used on disk
	imports atomic.Int64
	leftOut atomic.Int64 // imported items that did not fit
	meter   meter
	reading *semaphore.Weighted
	showing *semaphore.Weighted
	working *semaphore.Weighted
	pouring meter // what all its open streams together may send

	db   *db
	key  ed25519.PrivateKey
	hub  string // public key as given to machines
	jobs chan *job
	quit chan struct{}
	done chan struct{}

	mu      sync.Mutex // guards everything below; held only for moments
	tasks   map[string]*snap
	runners map[string]*runner
	pos     int64
	ring    []*msg // the newest changes, for the live streams
	ringEnd int64  // how many were ever put in the ring
	ringMem int
	subs    map[*sub]struct{}
	live    map[string]*liveCall

	// Only the writer goroutine touches these.
	stale  map[string]*snap // not yet saved since their last change
	recSeq int64
	recTip string
}

type runner struct {
	core.RunnerInfo
	have     int64
	polls    int
	seen     time.Time
	online   bool
	wake     chan struct{}
	liveCmds []core.Command
	joinedBy string
	joinedAt time.Time
}

type msg struct {
	pos  int64 // 0: not in the log, nothing to resume from
	kind core.Kind
	ev   []byte
	size int   // of the whole event
	long bool  // ev leaves out what the agent said, because it is long; the log has it
	task *snap // as it was then; while an agent only talks, as it is when somebody looks
	id   string
}

type job struct {
	fn   func(*tx) error
	done chan error
}

// tx is one group of changes. Changes to tasks are made on copies and shown only after they are on disk.
type tx struct {
	*sql.Tx
	o       *org
	base    *tx // the group commit this job is part of
	tasks   map[string]*task
	have    map[string]int64
	infos   map[string]core.RunnerInfo
	msgs    []*msg
	wake    map[string]bool
	pos     int64
	recSeq  int64
	recTip  string
	notices []notice
}

func encodeSeed(k ed25519.PrivateKey) string { return base64.RawURLEncoding.EncodeToString(k.Seed()) }

func (o *org) open() error {
	ctx := context.Background()
	var seed string
	var recSeq int64
	var recTip string
	err := o.h.db.r.QueryRow(`select sign_key, rec_seq, rec_hash from orgs where id=?`, o.id).Scan(&seed, &recSeq, &recTip)
	if err != nil {
		return err
	}
	b, err := base64.RawURLEncoding.DecodeString(seed)
	if err != nil || len(b) != ed25519.SeedSize {
		return errors.New("this organisation's signing key is damaged")
	}
	o.key = ed25519.NewKeyFromSeed(b)
	o.hub = core.HubKey(o.key.Public().(ed25519.PublicKey))
	if o.db, err = openDB(filepath.Join(o.h.c.Dir, "orgs", o.id+".db"), orgSteps); err != nil {
		return err
	}
	if err := o.load(ctx); err != nil {
		o.db.close()
		o.db = nil
		return err
	}
	o.jobs, o.quit, o.done = make(chan *job, 256), make(chan struct{}), make(chan struct{})
	o.reading, o.showing = semaphore.NewWeighted(orgReading), semaphore.NewWeighted(orgShowing)
	o.working = semaphore.NewWeighted(int64(max(2, runtime.GOMAXPROCS(0)/2)))
	o.measure()
	go o.writer()
	o.opened = time.Now()
	o.ready.Store(true)
	return o.noteRestore(ctx)
}

func (o *org) load(ctx context.Context) error {
	o.tasks, o.runners, o.subs, o.live, o.stale = map[string]*snap{}, map[string]*runner{}, map[*sub]struct{}{}, map[string]*liveCall{}, map[string]*snap{}
	infos := map[string]core.RunnerInfo{}
	err := rows(ctx, o.db.w, func(rs *sql.Rows) error {
		var id string
		var body []byte
		if err := rs.Scan(&id, &body); err != nil {
			return err
		}
		var i core.RunnerInfo
		err := json.Unmarshal(body, &i)
		infos[id] = i
		return err
	}, `select id, info from runners`)
	if err != nil {
		return err
	}
	err = rows(ctx, o.h.db.r, func(rs *sql.Rows) error {
		var id, by, name string
		var joined int64
		if err := rs.Scan(&id, &by, &name, &joined); err != nil {
			return err
		}
		r := &runner{RunnerInfo: infos[id], wake: make(chan struct{}, 1), joinedBy: by, joinedAt: time.Unix(joined, 0)}
		r.ID, r.Name = id, name
		o.runners[id] = r
		return o.db.w.QueryRow(`select coalesce(max(seq),0) from events where runner=?`, id).Scan(&r.have)
	}, `select r.id, u.id, r.name, r.joined from runners r left join users u on u.id=r.by where r.org=?`, o.id)
	if err != nil {
		return err
	}
	if err := o.loadTasks(ctx); err != nil {
		return err
	}
	replay := &tx{o: o, tasks: map[string]*task{}}
	// A press the machine has not told us about yet is not in the log.
	err = rows(ctx, o.db.w, func(rs *sql.Rows) error {
		var id, head string
		if err := rs.Scan(&id, &head); err != nil {
			return err
		}
		if t := replay.edit(id); t != nil && t.State == core.Ready && t.Head == head {
			t.pressed = head
		}
		return nil
	}, `select task, head from approvals`)
	if err != nil {
		return err
	}
	for id, t := range replay.tasks {
		o.tasks[id] = &snap{task: *t}
		o.stale[id] = o.tasks[id]
	}
	if err := o.db.w.QueryRow(`select max(coalesce((select max(pos) from events),0), coalesce((select v from meta where k='number'),0))`).Scan(&o.pos); err != nil {
		return err
	}
	err = o.db.w.QueryRow(`select seq, hash from record order by seq desc limit 1`).Scan(&o.recSeq, &o.recTip)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var n int64
	if err := o.db.w.QueryRow(`select count(*) from history`).Scan(&n); err != nil {
		return err
	}
	o.imports.Store(n)
	return nil
}

// loadTasks works the tasks out from the log. The saved ones only shorten that: each is compared with the newest event
// about it, brought up to date when it is behind, and made again from its first event when it is missing or cannot be right.
func (o *org) loadTasks(ctx context.Context) error {
	err := rows(ctx, o.db.w, func(rs *sql.Rows) error {
		var id string
		var pos int64
		var body []byte
		if err := rs.Scan(&id, &pos, &body); err != nil {
			return err
		}
		var s saved
		if json.Unmarshal(body, &s) != nil || s.Task == nil || s.Task.ID != id || s.Task.State == "" {
			return nil
		}
		s.Task.trim()
		s.Task.pos, s.Task.pressed, s.Task.knocked, s.Task.said, s.Task.heard = pos, s.Pressed, s.Knocked, s.Said, s.Task.UpdatedAt
		o.tasks[id] = &snap{task: *s.Task}
		return nil
	}, `select id, pos, body from tasks`)
	if err != nil {
		return err
	}
	newest := map[string]int64{}
	err = rows(ctx, o.db.w, func(rs *sql.Rows) error {
		var id string
		var pos int64
		err := rs.Scan(&id, &pos)
		newest[id] = pos
		return err
	}, `with recursive ids(id) as (select min(task) from events where task!='' union all
		select (select min(task) from events where task!='' and task>ids.id) from ids where ids.id is not null)
		select id, (select max(pos) from events where task!='' and task=ids.id) from ids where id is not null`)
	if err != nil {
		return err
	}
	for id, s := range o.tasks {
		if s.pos > newest[id] {
			delete(o.tasks, id)
			if _, err := o.db.w.ExecContext(ctx, `delete from tasks where id=?`, id); err != nil {
				return err
			}
		}
	}
	replay := &tx{o: o, tasks: map[string]*task{}}
	for id, last := range newest {
		var from int64
		if s := o.tasks[id]; s != nil {
			from = s.pos
		}
		if from == last {
			continue
		}
		err := rows(ctx, o.db.w, func(rs *sql.Rows) error {
			var pos int64
			var body []byte
			if err := rs.Scan(&pos, &body); err != nil {
				return err
			}
			var ev core.Event
			if err := json.Unmarshal(body, &ev); err != nil {
				return err
			}
			replay.work(ev, pos)
			return nil
		}, `select pos, body from events where task!='' and task=? and pos>? order by pos`, id, from)
		if err != nil {
			return err
		}
	}
	for id, t := range replay.tasks {
		t.heard = t.UpdatedAt
		o.tasks[id] = &snap{task: *t}
		o.stale[id] = o.tasks[id]
	}
	return nil
}

// runner gives what a machine last said about itself.
func (o *org) runner(id string) (core.RunnerInfo, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	r := o.runners[id]
	if r == nil {
		return core.RunnerInfo{}, false
	}
	return r.RunnerInfo, true
}

func (o *org) close() {
	o.once.Do(func() { o.err = errClosing })
	if !o.ready.CompareAndSwap(true, false) {
		return
	}
	o.mu.Lock()
	for s := range o.subs {
		s.end()
	}
	o.mu.Unlock()
	close(o.quit)
	<-o.done
	o.db.close()
}

var errClosing = fail(503, "closing", "The hub is restarting. Please try again in a moment.")

// write runs fn in the writer goroutine and returns once its changes are on disk, or none of them are.
func (o *org) write(ctx context.Context, fn func(*tx) error) error {
	j := &job{fn, make(chan error, 1)}
	select {
	case o.jobs <- j:
	case <-o.done:
		return errClosing
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-j.done:
		return err
	case <-o.done:
		select {
		case err := <-j.done:
			return err
		default:
			return errClosing
		}
	}
}

func (o *org) writer() {
	defer close(o.done)
	save := time.NewTicker(20 * time.Second)
	defer save.Stop()
	for {
		var batch []*job
		select {
		case j := <-o.jobs:
			batch = append(batch, j)
		case <-save.C:
			o.save()
			o.measure()
			continue
		case <-o.quit:
			o.save()
			return
		}
		for more := true; more && len(batch) < 256; {
			select {
			case j := <-o.jobs:
				batch = append(batch, j)
			default:
				more = false
			}
		}
		o.commit(batch)
		if len(o.stale) > 2000 {
			o.save()
		}
	}
}

func (o *org) commit(batch []*job) {
	errs := make([]error, len(batch))
	all := &tx{o: o, tasks: map[string]*task{}, have: map[string]int64{}, infos: map[string]core.RunnerInfo{}, wake: map[string]bool{},
		pos: o.pos, recSeq: o.recSeq, recTip: o.recTip}
	err := o.db.tx(context.Background(), func(t *sql.Tx) error {
		all.Tx = t
		for i, j := range batch {
			if _, err := t.Exec(`savepoint job`); err != nil {
				return err
			}
			one := &tx{Tx: t, o: o, base: all, tasks: map[string]*task{}, have: map[string]int64{}, infos: map[string]core.RunnerInfo{}, wake: map[string]bool{},
				pos: all.pos, recSeq: all.recSeq, recTip: all.recTip}
			if errs[i] = j.fn(one); errs[i] != nil {
				if _, err := t.Exec(`rollback to job; release job`); err != nil {
					return err
				}
				continue
			}
			if _, err := t.Exec(`release job`); err != nil {
				return err
			}
			maps.Copy(all.tasks, one.tasks)
			maps.Copy(all.have, one.have)
			maps.Copy(all.infos, one.infos)
			maps.Copy(all.wake, one.wake)
			all.msgs, all.notices = append(all.msgs, one.msgs...), append(all.notices, one.notices...)
			all.pos, all.recSeq, all.recTip = one.pos, one.recSeq, one.recTip
		}
		return nil
	})
	if err == nil {
		if all.recSeq != o.recSeq {
			// A second place that knows where the record had got to, so that cutting off its end is noticed too.
			if _, err := o.h.db.w.Exec(`update orgs set rec_seq=?, rec_hash=? where id=?`, all.recSeq, all.recTip, o.id); err != nil {
				o.h.c.Log.Error("noting the record's end", "err", err)
			}
		}
		o.show(all)
	}
	for i, j := range batch {
		if errs[i] == nil {
			errs[i] = err
		}
		j.done <- errs[i]
	}
	if err == nil {
		for _, n := range all.notices {
			o.h.push.queue(n)
		}
	}
}

// show puts committed changes in front of readers, all at once.
func (o *org) show(t *tx) {
	o.recSeq, o.recTip = t.recSeq, t.recTip
	o.mu.Lock()
	defer o.mu.Unlock()
	o.pos = t.pos
	for id, v := range t.tasks {
		s := &snap{task: *v}
		o.tasks[id], o.stale[id] = s, s
	}
	for id, n := range t.have {
		if r := o.runners[id]; r != nil {
			r.have = n
		}
	}
	for id, i := range t.infos {
		if r := o.runners[id]; r != nil {
			r.RunnerInfo = i
		}
	}
	for id := range t.wake {
		if r := o.runners[id]; r != nil {
			poke(r.wake)
		}
	}
	if len(t.infos) > 0 {
		t.msgs = append(t.msgs, runnersChanged)
	}
	for _, m := range t.msgs {
		if m.id != "" && !chatty(m.kind) {
			c := *m
			c.task = o.tasks[m.id]
			m = &c
		}
		o.push(m)
	}
	o.nudge()
}

const (
	ringSize = 4096
	ringMax  = 4 << 20 // bytes of events, so that one busy organisation cannot fill the hub's memory
)

// push adds a change for the open streams. Call with mu held, then nudge.
func (o *org) push(m *msg) {
	o.ring = append(o.ring, m)
	o.ringEnd++
	o.ringMem += len(m.ev)
	if len(o.ring) <= 2*ringSize && o.ringMem <= 2*ringMax {
		return
	}
	from, mem := len(o.ring), 0
	for from > 0 && len(o.ring)-from < ringSize && mem+len(o.ring[from-1].ev) <= ringMax {
		from--
		mem += len(o.ring[from].ev)
	}
	o.ring, o.ringMem = slices.Clone(o.ring[from:]), mem
}

// nudge tells every open stream to look. Call with mu held.
func (o *org) nudge() {
	for s := range o.subs {
		poke(s.wake)
	}
}

func poke(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// save writes the worked-out tasks, so that opening this organisation again need not replay the whole log. Losing it is
// harmless: each task remembers the last event it holds.
func (o *org) save() {
	if len(o.stale) == 0 {
		return
	}
	err := o.db.tx(context.Background(), func(t *sql.Tx) error {
		for _, s := range o.stale {
			if err := putTask(t, &s.task); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		o.h.c.Log.Error("saving the board", "err", err)
		return
	}
	clear(o.stale)
}

func putTask(t *sql.Tx, s *task) error {
	b, err := json.Marshal(saved{s, s.pressed, s.knocked, s.said})
	if err != nil {
		return err
	}
	_, err = t.Exec(`insert into tasks values(?,?,?) on conflict(id) do update set pos=excluded.pos, body=excluded.body where excluded.pos>=pos`, s.ID, s.pos, b)
	return err
}

const restoreGap = 1_000_000_000

// noteRestore writes into the record that everything after a certain moment is gone, once for each restore.
func (o *org) noteRestore(ctx context.Context) error {
	var from int64
	err := o.h.db.r.QueryRowContext(ctx, `select cast(v as int) from meta where k='restored'`).Scan(&from)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return o.write(ctx, func(t *tx) error {
		r, err := t.Exec(`insert into meta values('restored',?) on conflict(k) do update set v=excluded.v where v!=excluded.v`, from)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return nil
		}
		// Numbers given out after the backup was made are gone, but pages have seen them: they are not used again.
		t.pos += restoreGap
		if _, err := t.Exec(`insert into meta values('number',?) on conflict(k) do update set v=excluded.v`, t.pos); err != nil {
			return err
		}
		// Somebody may have taken an approval back after the backup was made.
		if err := t.cancel("the hub went back to an earlier copy of its data", `true`); err != nil {
			return err
		}
		return t.record(core.Actor{Type: "system", ID: "hub", Name: "The hub"}, "restored", nil,
			"was put back from a backup made on "+time.Unix(from, 0).UTC().Format("2 January 2006 at 15:04 UTC")+"; what people did after that is not in this record", "")
	})
}

// ---- Inside one group of changes ----

func (t *tx) look(id string) *task {
	for x := t; x != nil; x = x.base {
		if v := x.tasks[id]; v != nil {
			return v
		}
	}
	if s := t.o.tasks[id]; s != nil { // only the writer changes the map, so reading it here needs no lock
		return &s.task
	}
	return nil
}

func (t *tx) edit(id string) *task {
	if v := t.tasks[id]; v != nil {
		return v
	}
	v := t.look(id)
	if v == nil {
		return nil
	}
	c := *v
	t.tasks[id] = &c
	return &c
}

// work puts one event into its task and says whether people should see it. A machine can only touch its own tasks.
func (t *tx) work(ev core.Event, pos int64) (shown bool) {
	v := t.edit(ev.Task)
	if v == nil {
		if ev.Kind != core.TaskCreated {
			return false
		}
		v = &task{}
		t.tasks[ev.Task] = v
	} else {
		if v.pos >= pos || (ev.Runner != hubRunner && ev.Runner != v.Runner) {
			return false
		}
		if ev.Kind == core.TaskCreated {
			return false
		}
	}
	shown = true
	if ev.Kind == core.AskAnswered { // the hub showed the answer already when the person pressed it
		var a core.Answer
		_ = json.Unmarshal(ev.Data, &a)
		shown = slices.ContainsFunc(v.Asks, func(x core.Ask) bool { return x.ID == a.Ask })
	}
	v.apply(ev, func(p string) (core.Proof, error) { return core.VerifyProof(t.o.hub, p) })
	if v.ID == "" { // a task.created that could not be read
		delete(t.tasks, ev.Task)
		return false
	}
	if r, ok := t.o.runner(v.Runner); ok && ev.Kind == core.TaskCreated {
		v.RunnerName = r.Name
		if i := slices.IndexFunc(r.Projects, func(p core.Project) bool { return p.ID == v.Project }); i >= 0 {
			v.ProjectName = r.Projects[i].Name
			if v.Base == "" {
				v.Base = r.Projects[i].Base
			}
		}
	}
	v.pos = pos
	return shown
}

// event writes one event to disk and works it in.
func (t *tx) event(ev core.Event) error {
	t.pos++
	shown := true
	if ev.Task != "" {
		shown = t.work(ev, t.pos)
		if v := t.tasks[ev.Task]; v != nil && ev.Runner == v.Runner {
			v.heard = time.Now()
		}
	}
	stored := ev
	if ev.Kind == core.HistoryImport {
		stored.Data = nil // kept once, in history
		shown = false
	}
	body, err := json.Marshal(stored)
	if err != nil {
		return err
	}
	if _, err := t.Exec(`insert into events values(?,?,?,?,?,?,?)`, t.pos, ev.Runner, ev.Seq, ev.Task, string(ev.Kind), body, !shown); err != nil {
		return err
	}
	if !shown {
		return nil
	}
	m := &msg{pos: t.pos, kind: ev.Kind, ev: body, id: ev.Task, size: len(body), long: tooLong(ev.Kind, len(body))}
	if m.long {
		m.ev = brief(stored)
	}
	t.msgs = append(t.msgs, m)
	if v := t.tasks[ev.Task]; v != nil && v.said > keepFirst+keepLast+keepSpare {
		return t.cutMiddle(v)
	}
	return nil
}

// brief is an event without what it says.
func brief(ev core.Event) []byte {
	ev.Data = nil
	b, _ := json.Marshal(ev)
	return b
}

func tooLong(k core.Kind, size int) bool { return chatty(k) && size > longEvent }

// hubEvent is something a person did here, written before their machine even hears of it.
func (t *tx) hubEvent(taskID string, kind core.Kind, who user, data any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return t.event(core.Event{ID: newID("e_"), Runner: hubRunner, Seq: t.pos + 1, Task: taskID, Kind: kind, At: time.Now().UTC(),
		Actor: core.Actor{Type: "user", ID: who.ID, Name: who.Name}, Data: b})
}

// send leaves a command for a machine until it says it has it.
func (t *tx) send(runnerID string, c core.Command) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	t.wake[runnerID] = true
	_, err = t.Exec(`insert into commands(id, runner, task, body) values(?,?,?,?)`, c.ID, runnerID, c.Task, b)
	return err
}

// touched makes streams show a task again though nothing was logged.
func (t *tx) touched(id string) {
	t.msgs = append(t.msgs, &msg{kind: "task.changed", ev: []byte(`{"kind":"task.changed","task":"` + id + `"}`), id: id})
}

// ---- The record ----

type entry struct {
	Seq       int64     `json:"id"`
	At        time.Time `json:"at"`
	Actor     string    `json:"actor"`
	ActorID   string    `json:"actor_id"`
	Kind      string    `json:"kind"`
	Task      string    `json:"task,omitempty"`
	TaskTitle string    `json:"title,omitempty"`
	Text      string    `json:"text"`
	Head      string    `json:"head,omitempty"`
	Proof     string    `json:"proof,omitempty"`
	Prev      string    `json:"prev"` // hash of the entry before, so none can be changed or taken out unnoticed
	Hash      string    `json:"hash,omitempty"`
}

func chain(body []byte) string {
	s := sha256.Sum256(body)
	return hex.EncodeToString(s[:])
}

func (t *tx) record(who core.Actor, kind string, about *task, text, proof string) error {
	t.recSeq++
	e := entry{Seq: t.recSeq, At: time.Now().UTC(), Actor: who.Name, ActorID: who.ID, Kind: kind, Text: text, Proof: proof, Prev: t.recTip}
	if about != nil {
		e.Task, e.TaskTitle, e.Head = about.ID, about.Title, about.Head
	}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	t.recTip = chain(b)
	_, err = t.Exec(`insert into record values(?,?,?,?)`, e.Seq, e.Task, b, t.recTip)
	return err
}
