// Package engine is the runner: the half of Gatehouse on the machine that has the code. It starts agents, keeps
// the log, runs checks and is the only thing that merges. See DESIGN.md.
package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gatehouse/internal/core"
	"gatehouse/internal/disk"
)

var (
	ErrLocked  = errors.New("Gatehouse is already running on this machine")
	ErrRemoved = errors.New("this machine was disconnected from the hub. Join it again to carry on there") // Run returns it
	errClosed  = errors.New("Gatehouse is shutting down")
)

type Config struct {
	Home      string // where everything is kept; made if missing
	Root      string // Gatehouse's whole folder on this machine, closed to agents; Home when empty
	Name      string // this machine's name as people see it
	Version   string
	Agents    map[string]core.Agent
	BasicEnv  bool                  // other people decide what runs here: checks get only BasicEnvNames and what PassEnv allows
	Elsewhere func() []core.Project // the projects of other teams on this machine: none of their folders can be added here
	Log       *slog.Logger
	MaxAgents int           // how many agents work at once; 0 picks one for this machine
	Breather  time.Duration // before an agent of a hunt that broke down is asked again; 0 is the usual
}

type Engine struct {
	room         func(dir string) (free, total int64, ok bool) // on the disk with that folder
	home, homeID string
	life         string    // new each time
	crashed      time.Time // when the last life began, if it was cut off and its damage has not been looked at yet
	cfg          Config
	log          *slog.Logger
	lock         *os.File
	db, reader   *sql.DB
	changes      chan change
	closed       chan struct{}
	writerDone   chan struct{}
	broken       atomic.Pointer[error]
	brokenC      chan struct{}
	lastSeq      atomic.Int64
	newEvents    chan struct{}
	born         time.Time // when this life began, after everything of the last one had been stopped

	mu       sync.Mutex       // guards everything below
	tasks    map[string]*Task // rows are replaced, never edited in place
	projects map[string]core.Project
	meta     map[string]string
	drivers  map[string]*driver
	busy     int
	agents   []core.AgentInfo
	running  context.Context
	wg       sync.WaitGroup

	slotFree    *sync.Cond
	checkSlots  chan struct{}
	huntSlots   chan struct{} // see chase.ask
	agentsKnown chan struct{}
	knownOnce   sync.Once
	joining     sync.Mutex // held while a join replaces the token
	passing     sync.Mutex // one change to the passed names at a time
	owning      sync.Mutex // held while one of our own repositories is made or removed
	gates       sync.Map   // their folders -> *sync.Mutex, for the index
	connected   atomic.Bool
	linkChanged chan struct{} // closed when the hub or its address changes
	git         gitTool
	poll        time.Duration // how often a pull request is looked at
}

// hit marks a moment at which tests cut the power. It does nothing otherwise.
var hit = func(string) {}

func Open(c Config) (*Engine, error) {
	home, err := filepath.Abs(c.Home)
	if err != nil {
		return nil, err
	}
	for _, d := range []string{"worktrees", "gates"} {
		if err := disk.MakeDir(filepath.Join(home, d)); err != nil {
			return nil, fmt.Errorf("Gatehouse cannot use its folder %s: %w", home, err)
		}
	}
	os.Chmod(home, 0o700)
	if home, err = filepath.EvalSymlinks(home); err != nil {
		return nil, err
	}
	if c.Log == nil {
		c.Log = slog.New(slog.DiscardHandler)
	}
	if c.MaxAgents <= 0 {
		c.MaxAgents = min(max(4, 2*runtime.NumCPU()), 32)
	}
	e := &Engine{room: diskRoom,
		home: home, cfg: c, log: c.Log,
		changes: make(chan change), closed: make(chan struct{}), writerDone: make(chan struct{}), brokenC: make(chan struct{}),
		newEvents: make(chan struct{}, 1), agentsKnown: make(chan struct{}), huntSlots: make(chan struct{}, max(1, c.MaxAgents*3/4)), linkChanged: make(chan struct{}),
		tasks: map[string]*Task{}, projects: map[string]core.Project{}, meta: map[string]string{}, drivers: map[string]*driver{},
		poll:       10 * time.Second,
		checkSlots: make(chan struct{}, max(1, runtime.NumCPU()/2)),
	}
	e.slotFree = sync.NewCond(&e.mu)
	// A child that was just being started when the last life ended can hold the lock a moment longer.
	for try := 0; ; try++ {
		if e.lock, err = lockFile(filepath.Join(home, "runner.lock")); err == nil {
			break
		} else if try == 10 || !errors.Is(err, ErrLocked) {
			return nil, err
		}
		time.Sleep(30 * time.Millisecond)
	}
	path := filepath.Join(home, "runner.db")
	if f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600); err == nil {
		f.Close()
	}
	if e.db, err = openDB(path, "&_pragma=journal_mode(WAL)&_txlock=immediate"); err == nil {
		e.db.SetMaxOpenConns(1)
		if e.reader, err = openDB(path, "&_pragma=query_only(1)"); err == nil {
			err = e.load()
		}
	}
	if err != nil {
		e.lock.Close()
		return nil, fmt.Errorf("the log %s cannot be read: %w", path, err)
	}
	go e.writer()
	if e.homeID = e.meta["home"]; e.homeID == "" {
		e.homeID = newID()
		if err := e.setMeta("home", e.homeID); err != nil {
			e.Close()
			return nil, err
		}
		if err := disk.SyncDir(home); err != nil {
			e.Close()
			return nil, err
		}
	}
	// We hold the lock, so whatever carries our mark now is left over from a life that ended badly.
	if n := killMarked(runVar+"="+e.homeID, time.Second); n > 0 {
		e.log.Info("Stopped what was still running from last time.", "processes", n)
	}
	e.born, e.life = time.Now(), newID()
	e.crashed, _ = time.Parse(time.RFC3339Nano, e.metaValue("running"))
	if err := e.setMeta("running", e.born.Format(time.RFC3339Nano)); err != nil {
		e.Close()
		return nil, err
	}
	e.git = findGit(e.mark("git"))
	if err := e.settleIn(); err != nil {
		e.Close()
		return nil, err
	}
	return e, nil
}

// settleIn corrects the stored paths when the home was moved while it was closed.
func (e *Engine) settleIn() error {
	old := e.metaValue("dir")
	if old == e.home {
		return nil
	}
	for _, info := range e.Tasks() {
		id := info.ID
		t := e.task(id)
		if old == "" || t.Dir == "" || !within(t.Dir, old) {
			continue
		}
		w := e.treeAt(filepath.Base(t.Dir))
		if isDir(w.dir) {
			if err := disk.WriteFile(filepath.Join(w.dir, ".git"), []byte("gitdir: "+filepath.ToSlash(w.admin)+"\n"), 0o644); err != nil {
				return err
			}
		}
		if err := e.commit(id, "", func(t *Task, _ *tx) error {
			t.Dir, t.Admin, t.Session = w.dir, w.admin, "" // agents keep their sessions by folder
			return nil
		}); err != nil {
			return err
		}
	}
	return e.setMeta("dir", e.home)
}

// Close ends the engine. Call it after Run has returned.
func (e *Engine) Close() error {
	since := ""
	if !e.crashed.IsZero() { // never healed: leave that to the next life
		since = e.crashed.Format(time.RFC3339Nano)
	}
	e.setMeta("running", since)
	close(e.closed)
	<-e.writerDone
	return errors.Join(e.reader.Close(), e.db.Close(), e.lock.Close())
}

// Run recovers what the last life left behind, then works until ctx ends. Everything it leaves can be carried on.
func (e *Engine) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	contain()
	e.mu.Lock()
	e.running = ctx
	var active []string
	for id, t := range e.tasks {
		if t.busy() {
			active = append(active, id)
		}
	}
	e.mu.Unlock()
	e.clearScratch()
	if !e.crashed.IsZero() {
		if e.heal(ctx); ctx.Err() == nil {
			e.crashed = time.Time{}
		}
	}
	sort.Strings(active)
	for _, id := range active {
		e.wake(id)
	}
	e.wg.Go(func() { e.mendFolders(ctx) })
	e.wg.Go(func() { e.hello(ctx) })
	removed := make(chan struct{})
	e.wg.Go(func() {
		if e.link(ctx) != nil {
			close(removed)
		}
	})
	e.wg.Go(func() { e.forget(ctx) })
	e.wg.Go(func() { reap(ctx) })
	var err error
	select {
	case <-ctx.Done():
	case <-removed:
		err = ErrRemoved
	case <-e.brokenC:
		err = *e.broken.Load()
	}
	cancel()
	e.mu.Lock()
	e.running = nil
	e.slotFree.Broadcast()
	e.mu.Unlock()
	e.wg.Wait()
	return err
}

func (e *Engine) task(id string) *Task {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.tasks[id]
}

func (e *Engine) project(id string) core.Project {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.projects[id]
}

func (e *Engine) metaValue(k string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.meta[k]
}

func (e *Engine) setMeta(kv ...string) error {
	return e.commit("", "", func(_ *Task, x *tx) error {
		for i := 0; i < len(kv); i += 2 {
			x.meta[kv[i]] = kv[i+1]
		}
		return nil
	})
}

func (e *Engine) repoLock(p core.Project) *sync.Mutex {
	l, _ := repoLocks.LoadOrStore(p.Path, &sync.Mutex{})
	return l.(*sync.Mutex)
}

var repoLocks sync.Map // project folder -> *sync.Mutex, for all engines in this process

// ---- Projects ----

func (e *Engine) Projects() []core.Project {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]core.Project, 0, len(e.projects))
	for _, p := range e.projects {
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b core.Project) int { return strings.Compare(a.Name+a.ID, b.Name+b.ID) })
	return out
}

// AddProject registers the git project that holds path. Adding one twice gives the same project.
func (e *Engine) AddProject(ctx context.Context, path string) (core.Project, error) {
	return e.addProject(ctx, path, system, "")
}

func (e *Engine) addProject(ctx context.Context, path string, by core.Actor, once string) (core.Project, error) {
	p, err := e.inspect(ctx, path)
	if err != nil {
		return p, err
	}
	adding.Lock() // so that two teams cannot both be first
	defer adding.Unlock()
	if e.cfg.Elsewhere != nil && !slices.ContainsFunc(e.Projects(), func(old core.Project) bool { return old.Path == p.Path }) {
		mine, err := e.commonDir(ctx, p)
		if err != nil {
			return p, err
		}
		for _, o := range e.cfg.Elsewhere() {
			theirs, _ := e.commonDir(ctx, o)
			if inside(p.Path, o.Path) || inside(o.Path, p.Path) || sameFile(mine, theirs) {
				return p, errors.New("this folder, or one inside or around it, is in use for another team on this machine. Each team needs a folder of its own")
			}
		}
	}
	err = e.commit("", once, func(_ *Task, x *tx) error {
		for _, old := range e.Projects() {
			if old.Path == p.Path {
				p = old
				return nil
			}
		}
		p.ID = newID()
		x.projects = append(x.projects, p)
		x.emit("", by, core.ProjectAdded, p)
		return nil
	})
	if err == nil {
		e.emitHello()
	}
	return p, err
}

var adding sync.Mutex

// inside says whether path is dir or lies in it, whatever the folders are called on the way there.
func inside(path, dir string) bool {
	for at := path; ; at = filepath.Dir(at) {
		if at == dir || sameFile(at, dir) {
			return true
		}
		if at == filepath.Dir(at) {
			return false
		}
	}
}

func sameFile(a, b string) bool {
	x, err := os.Stat(a)
	y, err2 := os.Stat(b)
	return err == nil && err2 == nil && os.SameFile(x, y)
}

// inspect works out everything about a project from its folder.
func (e *Engine) inspect(ctx context.Context, path string) (core.Project, error) {
	var p core.Project
	if e.git.bin == "" {
		return p, errors.New("Gatehouse needs git, and it is not installed on this machine. Install git, then try again.")
	}
	abs, err := filepath.Abs(path)
	if err == nil {
		abs, err = filepath.EvalSymlinks(abs)
	}
	if st, serr := os.Stat(abs); err != nil || serr != nil || !st.IsDir() {
		return p, fmt.Errorf("there is no folder %s on this machine", path)
	}
	top, err := e.git.run(ctx, abs, "rev-parse", "--show-toplevel")
	if err != nil || top == "" {
		return p, fmt.Errorf("%s is not a git project. Gatehouse needs git to give each task its own copy. (git said: %v)", path, err)
	}
	if p.Path, err = filepath.EvalSymlinks(filepath.FromSlash(top)); err != nil {
		return p, err
	}
	if inside(p.Path, e.home) || e.cfg.Root != "" && inside(p.Path, e.cfg.Root) {
		return p, errors.New("that folder belongs to Gatehouse itself; choose the project's own folder")
	}
	if _, err := e.git.run(ctx, p.Path, "rev-parse", "--verify", "-q", "HEAD^{commit}"); err != nil {
		return p, fmt.Errorf("%s has no commits yet. Make a first commit, then add it again.", p.Path)
	}
	p.Name = filepath.Base(p.Path)
	p.Remote, _ = e.git.run(ctx, p.Path, "remote", "get-url", "origin")
	p.Remote = hidePassword(p.Remote)
	current, _ := e.git.run(ctx, p.Path, "symbolic-ref", "-q", "--short", "HEAD")
	def, _ := e.git.run(ctx, p.Path, "symbolic-ref", "-q", "--short", "refs/remotes/origin/HEAD")
	for _, b := range []string{strings.TrimPrefix(def, "origin/"), "main", "master", current} {
		if b != "" && e.git.tip(ctx, p.Path, "refs/heads/"+b) != "" {
			p.Base = b
			break
		}
	}
	if p.Base == "" {
		return p, fmt.Errorf("%s is not on a branch. Switch to the branch you merge into, then add it again.", p.Path)
	}
	s, err := e.settings(ctx, p.Path, e.git.tip(ctx, p.Path, "refs/heads/"+p.Base))
	if err != nil {
		return p, err
	}
	if s.Base != "" && s.Base != p.Base && e.git.tip(ctx, p.Path, "refs/heads/"+s.Base) != "" {
		p.Base = s.Base
		if s, err = e.settings(ctx, p.Path, e.git.tip(ctx, p.Path, "refs/heads/"+p.Base)); err != nil {
			return p, err
		}
	}
	p.Merge, p.Checks = s.Merge, s.Checks
	return p, nil
}

func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// hidePassword drops user:token@ from an address before it is stored or shown.
func hidePassword(url string) string {
	scheme, rest, ok := strings.Cut(url, "://")
	if !ok || strings.HasPrefix(scheme, "ssh") {
		return url
	}
	host, path, _ := strings.Cut(rest, "/")
	if i := strings.LastIndexByte(host, '@'); i >= 0 {
		host = host[i+1:]
	}
	return scheme + "://" + host + "/" + path
}

// ---- What this machine is ----

func (e *Engine) info() core.RunnerInfo {
	e.mu.Lock()
	agents, id := e.agents, e.meta["runner"]
	e.mu.Unlock()
	return core.RunnerInfo{ID: id, Name: e.cfg.Name, OS: runtime.GOOS, Arch: runtime.GOARCH, Version: e.cfg.Version, Agents: agents, Projects: e.Projects()}
}

func (e *Engine) emitHello() {
	if err := e.commit("", "", func(_ *Task, x *tx) error { x.emit("", system, core.RunnerHello, e.info()); return nil }); err != nil {
		e.log.Warn(err.Error())
	}
}

// hello finds out which agents this machine has, and says so again when that changes.
func (e *Engine) hello(ctx context.Context) {
	for first := true; ; first = false {
		var wg sync.WaitGroup
		infos := make([]core.AgentInfo, 0, len(e.cfg.Agents))
		var mu sync.Mutex
		for name, a := range e.cfg.Agents {
			wg.Go(func() {
				c, cancel := context.WithTimeout(ctx, 30*time.Second)
				defer cancel()
				i := a.Info(c)
				i.Name = name
				mu.Lock()
				infos = append(infos, i)
				mu.Unlock()
			})
		}
		wg.Wait()
		if ctx.Err() != nil {
			return
		}
		slices.SortFunc(infos, func(a, b core.AgentInfo) int { return strings.Compare(a.Name, b.Name) })
		e.mu.Lock()
		same := slices.Equal(infos, e.agents)
		e.agents = infos
		e.mu.Unlock()
		if first {
			e.knownOnce.Do(func() { close(e.agentsKnown) })
		}
		if first || !same {
			e.emitHello()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Minute):
		}
	}
}

// ---- Bringing things in ----

// AppendImport stores imported items, and projects whose folder is not known yet, in one step.
func (e *Engine) AppendImport(_ context.Context, projects []core.Project, items []core.ImportedItem) error {
	return e.commit("", "", func(_ *Task, x *tx) error {
		have := map[string]bool{}
		for _, p := range e.Projects() {
			have[p.Path] = true
		}
		for _, p := range projects {
			if have[p.Path] {
				continue
			}
			have[p.Path] = true
			if p.ID == "" {
				p.ID = newID()
			}
			x.projects = append(x.projects, p)
			x.emit("", importer, core.ProjectAdded, p)
		}
		for _, it := range items {
			x.emit("", importer, core.HistoryImport, it)
		}
		return nil
	})
}

// EachImported gives every imported item of one source, oldest first.
func (e *Engine) EachImported(ctx context.Context, source string, fn func(core.ImportedItem) error) error {
	rows, err := e.reader.QueryContext(ctx, "SELECT data FROM events WHERE kind='history.import' ORDER BY seq")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return err
		}
		var it core.ImportedItem
		if err := unmarshal(data, &it); err != nil {
			return err
		}
		if it.Source == source {
			if err := fn(it); err != nil {
				return err
			}
		}
	}
	return rows.Err()
}
