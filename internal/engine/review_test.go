package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gatehouse/internal/core"
)

// Found by a reviewer who had not seen the code before.

func (w *world) diff(id string) (d diffReply) {
	w.t.Helper()
	c := w.hub.cmd("diff.get", id, nil)
	w.hub.until("diff", func() bool { w.hub.mu.Lock(); defer w.hub.mu.Unlock(); return w.hub.rep[c] != nil })
	w.hub.mu.Lock()
	defer w.hub.mu.Unlock()
	json.Unmarshal(w.hub.rep[c], &d)
	return d
}

func TestEveryFileIsShownOrBlocks(t *testing.T) {
	w := newWorld(t, plainSettings)
	w.write("moved.txt", strings.Repeat("same\n", 50))
	w.write("mode.sh", "x\n")
	w.git("add -A; git commit -qm more")
	id := w.task("run rm a.txt && ln -s nowhere a.txt\nwrite b.txt HARMLESS\nwrite z.txt EVIL\nrun git mv moved.txt moved2.txt; chmod +x mode.sh; " +
		"printf 'x\\n' > 'odd \"name\\ \u00e9 b.txt'; printf 'y\\n' > \"$(printf 'tab\\there')\"; head -c 3000000 /dev/zero | tr '\\0' 'x' > big.txt; head -c 99 /dev/zero > zero.bin; : > empty")
	s := w.hub.wait(id, core.Ready)
	got := map[string]diffFile{}
	for _, f := range w.diff(id).Files {
		got[f.Path] = f
	}
	for name, want := range map[string]string{"a.txt": "+nowhere", "b.txt": "+HARMLESS", "z.txt": "+EVIL", "moved2.txt": "rename to", "mode.sh": "new mode 100755",
		"odd \"name\\ \u00e9 b.txt": "+x", "tab\there": "+y", "empty": "new file"} {
		if f := got[name]; f.Unseen != "" || !strings.Contains(f.Patch, want) {
			t.Errorf("%q: %+v", name, f)
		}
	}
	for _, name := range []string{"big.txt", "zero.bin"} {
		if f := got[name]; f.Unseen == "" || f.Patch != "" && name == "big.txt" || !strings.Contains(strings.Join(s.Blockers, "\n"), name) {
			t.Errorf("%s: %.200v, blockers %v", name, f, s.Blockers)
		}
	}
	if len(got) != 10 || len(s.Blockers) != 2 {
		t.Error(len(got), s.Blockers)
	}
	w.approve(id, "")
	if why := w.refused(id, 1); !strings.Contains(why, "zero.bin") {
		t.Fatal(why)
	}
	w.approve(id, "looked at both")
	w.hub.wait(id, core.Done)
}

func TestNoEventIsTooBig(t *testing.T) {
	w := newWorld(t, plainSettings)
	w.e.commit("", "", func(_ *Task, x *tx) error {
		x.emit("", system, core.HistoryImport, map[string]any{"text": strings.Repeat("<é", 5<<20), "n": 12345678901234567, "list": []string{"kept"}})
		return nil
	})
	w.stop() // and one that is already in the log from before there was a limit
	db, err := openDB(filepath.Join(w.home, "runner.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	big, _ := json.Marshal(core.TextData{Text: strings.Repeat("z", 9<<20)})
	if _, err := db.Exec("INSERT INTO events SELECT max(seq)+1,'old-one','','agent.text',1,'{}',? FROM events", string(big)); err != nil {
		t.Fatal(err)
	}
	db.Close()
	w.start()
	w.hub.wait(w.task("write x.txt 1"), core.Ready)
	for _, ev := range w.hub.events("", "") {
		if len(ev.Data) > maxEvent {
			t.Error(ev.Kind, len(ev.Data))
		}
	}
	if s := string(w.hub.events("", core.HistoryImport)[0].Data); !strings.Contains(s, "12345678901234567") || !strings.Contains(s, "kept") || !strings.Contains(s, "cut here") {
		t.Errorf("%.300s", s)
	}
}

// asker asks one thing, and after a restart another.
type asker struct {
	n   int
	got chan string
}

func (a *asker) Info(context.Context) core.AgentInfo {
	return core.AgentInfo{Installed: true, SignedIn: true}
}
func (a *asker) Start(ctx context.Context, _ core.AgentSpec) (core.AgentRun, error) {
	a.n++
	r := &askerRun{ev: make(chan core.AgentEvent, 2), got: a.got}
	r.ev <- core.AgentEvent{Ask: &core.Ask{ID: "q", Kind: "permission", Title: "Run?", Detail: fmt.Sprint("command ", a.n)}}
	context.AfterFunc(ctx, func() { close(r.ev) })
	return r, nil
}

type askerRun struct {
	ev  chan core.AgentEvent
	got chan string
}

func (r *askerRun) Events() <-chan core.AgentEvent       { return r.ev }
func (r *askerRun) Answer(_ string, a core.Answer) error { r.got <- a.Choice; return nil }
func (r *askerRun) Send(string) error                    { return nil }
func (r *askerRun) Stop()                                {}
func (r *askerRun) Result() core.AgentResult             { return core.AgentResult{Kind: "stopped"} }

func TestQuestionOfAnAgentThatIsGone(t *testing.T) {
	w := newWorld(t, plainSettings)
	a := &asker{got: make(chan string, 9)}
	w.more = map[string]core.Agent{"asker": a}
	w.stop()
	w.start()
	id := w.task("x", func(s *core.TaskSpec) { s.Agent = "asker" })
	w.hub.wait(id, core.Waiting)
	w.stop()
	w.start()
	w.hub.until("second question", func() bool { return len(w.hub.events(id, core.AskOpened)) == 2 })
	w.hub.cmd("ask.answer", id, core.Answer{Ask: dataOf[core.Ask](w.hub.events(id, core.AskOpened)[1]).ID, Choice: "allow"})
	if g := <-a.got; g != "allow" {
		t.Fatal(g)
	}
	w.hub.until("works again", func() bool { return w.hub.state(id).State == core.Working })
}

func TestPullRequestProjectStartsFromTheNewestBase(t *testing.T) {
	w, origin := hostedWorld(t)
	other := filepath.Join(t.TempDir(), "other")
	sh(t, origin, "git clone -q -b main . "+other+" && cd "+other+" && echo theirs > y.txt && git add -A && git commit -qm theirs && git push -q origin main")
	id := w.task("write x.txt hello")
	w.hub.wait(id, core.Ready)
	if tip := sh(t, origin, "git rev-parse main"); w.e.task(id).Fork != tip {
		t.Error("started from an old main")
	}
}

func TestMergedThenTheDiskWasAway(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task("write x.txt hello\nwrite keep.data 1\nrun echo '*.data' > .gitignore")
	w.hub.wait(id, core.Ready)
	before := w.git("rev-parse main")
	w.approve(id, "")
	w.hub.wait(id, core.Done)
	w.hub.until("kept", func() bool { return w.e.task(id).Cleaned })
	a := dataOf[core.Approval](w.hub.events(id, core.Approved)[0])
	after := w.git("rev-parse main")
	w.stop()
	os.Rename(w.repo, w.repo+"-away")
	e, err := Open(Config{Home: w.home})
	if err != nil {
		t.Fatal(err)
	}
	// The row as it was between the merge and the note that it happened.
	e.commit(id, "", func(t *Task, _ *tx) error {
		t.State, t.Cleaned, t.Clearing = core.Merging, false, time.Time{}
		t.Approval, t.Approver = &a, ann
		t.Merge = &Merge{Old: before, Commit: after, Dir: w.repo, At: time.Now()}
		return nil
	})
	e.Close()
	w.start()
	w.hub.until("failed", func() bool { return w.e.task(id).State == core.Failed })
	os.Rename(w.repo+"-away", w.repo)
	w.hub.cmd("task.retry", id, nil)
	w.hub.until("done", func() bool { return w.e.task(id).State == core.Done })
	if n := strings.Count(w.git("log --format=%B"), "Gatehouse task "+id); n != 1 {
		t.Fatal(n)
	}
}

func TestOneOrganisationPerHome(t *testing.T) {
	w := newWorld(t, plainSettings)
	other := newHub(t)
	other.org = "org2"
	if err := w.e.Join(t.Context(), other.URL, "x"); err == nil || !strings.Contains(err.Error(), "belongs to The org1") {
		t.Fatal(err)
	}
	if len(other.events("", "")) != 0 || other.runners != 0 || w.e.Org() != (Org{"org1", "The org1"}) {
		t.Fatal("something was sent")
	}
	if o, err := OrgOf(t.Context(), other.URL, "x"); err != nil || o.ID != "org2" {
		t.Fatal(o, err)
	}
}

func TestRemovedAndJoinedAgain(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task("write x.txt 1")
	w.hub.wait(id, core.Ready)
	w.hub.until("connected", w.e.Connected)
	w.stop()
	w.hub.mu.Lock()
	w.hub.token = "taken away"
	w.hub.mu.Unlock()
	e, err := Open(Config{Home: w.home, Agents: map[string]core.Agent{"fake": w.agent}})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	e.poll = 20 * time.Millisecond
	for range 2 {
		if err := e.Run(t.Context()); err != ErrRemoved || e.Connected() {
			t.Fatal(err)
		}
	}
	if err := e.Join(t.Context(), w.hub.URL, "x"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error)
	go func() { ended <- e.Run(ctx) }()
	w.approve(id, "")
	w.hub.wait(id, core.Done)
	if err := e.Join(t.Context(), w.hub.URL, "x"); err != nil { // while it runs: the old token stops working under it
		t.Fatal(err)
	}
	w.hub.wait(w.task("write y.txt 1"), core.Ready)
	if w.hub.runners != 1 {
		t.Error("it came back as another machine")
	}
	cancel()
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
}

func TestHomeWasMoved(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task("write x.txt 1\nask may I\nrun git log -1 --format=%s > y.txt")
	w.hub.until("question", func() bool { return len(w.hub.events(id, core.AskOpened)) == 1 })
	w.stop()
	was := w.home
	w.home += "-moved"
	if err := os.Rename(was, w.home); err != nil {
		t.Fatal(err)
	}
	w.start()
	w.hub.cmd("ask.answer", id, core.Answer{Ask: dataOf[core.Ask](w.hub.events(id, core.AskOpened)[0]).ID, Choice: "allow"})
	s := w.hub.wait(id, core.Ready)
	if got := w.git("show " + s.Head + ":y.txt"); got != "first" || !within(w.e.task(id).Dir, w.home) {
		t.Fatal(got)
	}
	w.approve(id, "")
	w.hub.wait(id, core.Done)
	if _, err := os.Stat(was); err == nil {
		t.Fatal("something still uses the old folder")
	}
}

func TestTwoHomesOneProjectOneProcess(t *testing.T) {
	a := newWorld(t, plainSettings)
	b := &world{t: t, home: filepath.Join(t.TempDir(), "home"), repo: a.repo, hub: newHub(t), agent: &fakeAgent{state: t.TempDir()}}
	b.hub.org = "org2"
	b.start()
	var err error
	if b.project, err = b.e.AddProject(t.Context(), b.repo); err != nil {
		t.Fatal(err)
	}
	var ids [2][]string
	for i := range 3 {
		ids[0] = append(ids[0], a.task(fmt.Sprintf("write a%d.txt 1", i)))
		ids[1] = append(ids[1], b.task(fmt.Sprintf("write b%d.txt 1", i)))
	}
	for i, w := range []*world{a, b} {
		for _, id := range ids[i] {
			w.hub.wait(id, core.Ready)
		}
	}
	for i := range 3 {
		a.approve(ids[0][i], "")
		b.approve(ids[1][i], "")
	}
	for i, w := range []*world{a, b} {
		for _, id := range ids[i] {
			w.hub.wait(id, core.Done)
		}
	}
	if a.read("a2.txt") != "1\n" || a.read("b2.txt") != "1\n" || a.git("status --porcelain") != "" {
		t.Fatal(a.git("status"))
	}
	b.stop() // ends only its own
	a.hub.wait(a.task("write last.txt 1"), core.Ready)
}

func TestOldStoppedTasksArePutAway(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task("write x.txt 1\nsleep 2000")
	w.hub.until("first file", func() bool { return len(w.hub.events(id, core.AgentTool)) == 1 })
	w.hub.cmd("task.stop", id, nil)
	w.hub.wait(id, core.Stopped)
	private := w.task("write .env only\nsleep 60000")
	w.hub.until("its file", func() bool { return len(w.hub.events(private, core.AgentTool)) == 1 })
	w.hub.cmd("task.stop", private, nil)
	w.hub.wait(private, core.Stopped)
	w.hub.until("both idle", func() bool { w.e.mu.Lock(); defer w.e.mu.Unlock(); return len(w.e.drivers) == 0 })
	for _, i := range []string{id, private} {
		w.e.commit(i, "", func(t *Task, _ *tx) error { t.Since = t.Since.Add(-keepFor); return nil })
	}
	dir := w.e.task(id).Dir
	w.stop()
	w.start()
	w.hub.until("put away", func() bool { return strings.Contains(w.hub.state(id).Reason, "cleared") })
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("the folder is still there")
	}
	if b, _ := os.ReadFile(filepath.Join(w.e.task(private).Dir, ".env")); string(b) != "only\n" {
		t.Fatal("a file that is nowhere else was lost")
	}
	if d := w.diff(id); len(d.Files) != 1 {
		t.Error("its change cannot be shown any more", d)
	}
	w.hub.cmd("task.message", id, core.TextData{Text: "write y.txt 2"})
	s := w.hub.wait(id, core.Ready)
	if got := w.git("diff --name-only main " + s.Head); got != "x.txt\ny.txt" {
		t.Fatal(got)
	}
}

func TestAgentsAreKeptOutOfGatehousesFolder(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	for _, f := range []string{"runner.db", "hub/control.db", "serve/hub/x", "join/org2/runner.db", "join/org1/runner.db", "join/org1/worktrees/t1/a", "join/org1/worktrees/t1.git/HEAD"} {
		os.MkdirAll(filepath.Dir(filepath.Join(root, f)), 0o755)
		os.WriteFile(filepath.Join(root, f), nil, 0o644)
	}
	e := &Engine{home: filepath.Join(root, "join/org1"), cfg: Config{Root: root}}
	var got []string
	for _, p := range e.offLimits(e.treeAt("t1")) {
		if _, err := os.Stat(p); err == nil {
			rel, _ := filepath.Rel(root, p)
			got = append(got, filepath.ToSlash(rel))
		}
	}
	slices.Sort(got)
	if want := []string{"hub", "join/org1/runner.db", "join/org2", "runner.db", "serve"}; !slices.Equal(got, want) {
		t.Fatal(got)
	}
}

func TestPrivateFilesAreNamedNotMerged(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task("write x.txt 1\nwrite conf/server.key secret\nwrite node_modules/a/test.pem x\nwrite .env.example A=")
	s := w.hub.wait(id, core.Ready)
	if got := w.git("diff --name-only main " + s.Head); got != ".env.example\nx.txt" {
		t.Fatal(got)
	}
	if len(s.Notes) != 1 || !strings.Contains(s.Notes[0], "conf/server.key") || strings.Contains(s.Notes[0], "test.pem") {
		t.Fatal(s.Notes)
	}
}

func TestChecksSeeNoSecretsAndSendNone(t *testing.T) {
	t.Setenv("STRIPE_KEY", "sk_live_example")
	t.Setenv("DATABASE_URL", "postgres://u:hunter2example@db/x")
	t.Setenv("HARMLESS_LOOKING", "private-anyway")
	t.Setenv("ALLOWED_KEY", "passed-on-purpose")
	check := `{"checks":[{"name":"env","command":"env | cut -d= -f1 | sort | tr '\\n' ' '; echo; echo $ALLOWED_KEY $HARMLESS_LOOKING; echo found sk_live_\"\"example and hunter2\"\"example in a file; exit 1"}]}`
	for _, basic := range []bool{false, true} {
		w := newWorld(t, check)
		w.write("app.py", "os.environ['STRIPE_KEY'], os.environ['HARMLESS_LOOKING'], os.environ['NOT_SET']\n")
		w.git("add -A; git commit -qm app")
		w.stop()
		w.basic = basic
		w.start()
		for _, bad := range []string{"GATEHOUSE_HOME", "GIT_DIR", "A=b", ""} {
			if w.e.PassEnv(bad) == nil {
				t.Errorf("%q was accepted", bad)
			}
		}
		if err := errors.Join(w.e.PassEnv("ALLOWED_KEY", "STRIPE_KEY"), w.e.PassEnv("ALLOWED_KEY"), w.e.DropEnv("STRIPE_KEY")); err != nil {
			t.Fatal(err)
		}
		w.stop()
		w.start()
		if p := w.e.PassedEnv(); !slices.Equal(p, []string{"ALLOWED_KEY"}) {
			t.Fatal(p)
		}
		id := w.task("write x.txt 1")
		w.hub.wait(id, core.Ready)
		tail := dataOf[core.CheckResult](w.hub.events(id, core.CheckDone)[0]).Tail
		for _, bad := range []string{"sk_live_example", "hunter2example", "passed-on-purpose", "DATABASE_URL", "NOT_SET"} {
			if strings.Contains(w.hub.story(""), bad) {
				t.Error(basic, "the hub got", bad)
			}
		}
		for want, yes := range map[string]bool{" PATH ": true, " HOME ": true, "ALLOWED_KEY ": true, "found [hidden] and [hidden]": true, "\n[hidden]": true,
			"private-anyway": !basic, "mention STRIPE_KEY,": !basic, "mention HARMLESS_LOOKING, STRIPE_KEY,": basic} {
			if strings.Contains(" "+tail, want) != yes {
				t.Error(basic, want, !yes, tail)
			}
		}
	}
}

func TestOnlyOurOwnDeadLocksAreCleared(t *testing.T) {
	w := newWorld(t, plainSettings)
	p := w.project
	lock := filepath.Join(w.repo, ".git/index.lock")
	try := func(what string, made time.Duration, gone bool) {
		t.Helper()
		os.WriteFile(lock, nil, 0o644)
		at := w.e.born.Add(made)
		os.Chtimes(lock, at, at)
		w.e.clearLocks(t.Context(), p, &Merge{Work: []span{{w.e.born.Add(-time.Minute), w.e.born}}}, []string{lock})
		if _, err := os.Stat(lock); (err != nil) != gone {
			t.Error(what, err)
		}
	}
	w.e.born = time.Now().Add(-time.Minute)
	try("made before we began anything", -2*time.Minute, false)
	try("made in this life", time.Second, false)
	try("left by our killed git", -30*time.Second, true)
	busy := exec.Command("git", "hash-object", "--stdin") // of this life, so it has no part in an older lock
	busy.Dir, busy.Env = w.repo, append(os.Environ(), w.e.mark("git"))
	hold, _ := busy.StdinPipe()
	if err := busy.Start(); err != nil {
		t.Fatal(err)
	}
	try("left by our killed git, while another of ours is at work", -30*time.Second, true)
	hold.Close()
	busy.Wait()
	other := filepath.Join(t.TempDir(), "other")
	w.git("worktree add -q " + other)
	for what, c := range map[string]*exec.Cmd{
		"in the folder":       {Dir: w.repo},
		"in another worktree": {Dir: other},
		"from elsewhere":      {Dir: "/", Env: []string{"GIT_DIR=" + w.repo + "/.git"}},
	} {
		c.Path, _ = exec.LookPath("git")
		c.Args = []string{"git", "hash-object", "--stdin"} // waits for its input
		in, _ := c.StdinPipe()
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
		if !gitRunningIn([]string{w.repo, other}, "nobody=") {
			t.Error("a git", what, "was not noticed")
		}
		time.AfterFunc(time.Second, func() { os.Chtimes(lock, time.Now(), time.Now()); in.Close() }) // it ends, its lock is still its own
		try("held by a git "+what, -30*time.Second, false)
		c.Wait()
	}
}

// A machine that was frozen acts on what it had already been sent. Whatever was taken back meanwhile must not count.
func TestAnApprovalThatWasTakenBack(t *testing.T) {
	for _, hosted := range []bool{false, true} {
		t.Run(fmt.Sprint("hosted=", hosted), func(t *testing.T) {
			var w *world
			main := func() string { return w.git("rev-parse main") }
			if hosted {
				var origin string
				w, origin = hostedWorld(t)
				main = func() string { return sh(t, origin, "git rev-parse main") }
			} else {
				w = newWorld(t, plainSettings)
			}
			claims := func(f func(merge string) string) {
				w.hub.mu.Lock()
				w.hub.claim = f
				w.hub.mu.Unlock()
			}
			was := main()
			id := w.task("write x.txt 1")
			w.hub.wait(id, core.Ready)

			// Taken back between its delivery and the moment the machine looks at it.
			asked := make(chan bool, 9)
			claims(func(string) string { w.hub.cmds = nil; asked <- true; return "" })
			w.approve(id, "")
			select {
			case <-asked:
			case <-time.After(10 * time.Second):
				t.Fatal("it did not ask\n", w.hub.story(id))
			}
			claims(nil)
			w.hub.wait(w.task("write y.txt 1"), core.Ready)
			if len(w.hub.events(id, core.Approved)) > 0 || main() != was {
				t.Fatal(w.hub.story(id))
			}

			// Taken back after that, but before the merge.
			claims(func(merge string) string { return "no" })
			w.approve(id, "")
			if why := w.refused(id, 1); !strings.Contains(why, "taken back") || main() != was {
				t.Fatal(why, w.hub.story(id))
			}
			w.hub.until("ready again", func() bool { return strings.HasPrefix(w.hub.state(id).Reason, "It was not merged") })

			// The hub cannot be asked: wait, and let a person stop it.
			claims(func(merge string) string {
				if merge != "" {
					return "down"
				}
				return ""
			})
			w.approve(id, "")
			w.hub.until("it says what it waits for", func() bool { return strings.Contains(w.hub.state(id).Reason, "Waiting for the board to confirm") })
			w.hub.cmd("task.stop", id, nil)
			w.hub.wait(id, core.Stopped)
			claims(nil)
			w.hub.cmd("task.retry", id, nil)
			w.hub.wait(id, core.Ready)
			if main() != was {
				t.Fatal(w.hub.story(id))
			}
			w.approve(id, "")
			w.hub.wait(id, core.Done)
			if len(w.hub.cleared) != 1 {
				t.Fatal(w.hub.cleared)
			}
		})
	}
}

// The machine was taken off the board while it was merging. Joining again does not bring the approval back.
func TestApprovalOfAMachineThatWasRemoved(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task("write x.txt 1")
	w.hub.wait(id, core.Ready)
	w.stop()
	e, err := Open(Config{Home: w.home, Agents: map[string]core.Agent{"fake": w.agent}})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	w.hub.mu.Lock()
	w.hub.claim = func(merge string) string { return map[bool]string{true: "removed"}[merge != ""] }
	w.hub.mu.Unlock()
	w.approve(id, "")
	if err := e.Run(t.Context()); err != ErrRemoved {
		t.Fatal(err)
	}
	w.hub.mu.Lock()
	w.hub.claim = func(string) string { return "no" }
	w.hub.mu.Unlock()
	if err := e.Join(t.Context(), w.hub.URL, "x"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error)
	go func() { ended <- e.Run(ctx) }()
	w.hub.until("void", func() bool { return e.task(id).State == core.Ready && e.task(id).Approval == nil })
	cancel()
	<-ended
	if w.read("x.txt") != "missing" {
		t.Fatal("merged")
	}
}

// A change cannot hide its own files with git's settings, and what cannot be shown needs a written reason.
func TestAttributesHideNothing(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task(`run printf '* -diff\n*.py binary\n*.sh diff=none\n' > .gitattributes; echo EVIL > a.txt; echo EVIL > b.py; echo EVIL > c.sh; printf 'x\0y' > d.py; head -c 40000 /dev/urandom | tr -d '\0' > e.bin; head -c 34000000 /dev/zero | tr '\0' 'x' > 'huge [1].txt'`)
	s := w.hub.wait(id, core.Ready)
	for _, f := range w.diff(id).Files {
		if hidden := f.Path == "d.py" || f.Path == "e.bin" || f.Path == "huge [1].txt"; hidden != (f.Unseen != "") || !hidden && (f.Added == 0 || !strings.Contains(f.Patch, "\n+")) {
			t.Errorf("%.300v", f)
		}
	}
	if all := strings.Join(s.Blockers, "\n"); len(s.Blockers) != 3 || !strings.Contains(all, "huge [1].txt: "+isHuge) || !strings.Contains(all, "d.py: "+notText) || !strings.Contains(all, "e.bin") {
		t.Error(s.Blockers)
	}
	w.approve(id, "")
	w.refused(id, 1)
	w.approve(id, "I looked")
	w.hub.wait(id, core.Done)
}

// Thousands of files that cannot be shown must not cost the task its state.
func TestThousandsOfFilesThatCannotBeShown(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task(`run mkdir -p deep; i=0; while [ $i -lt 6000 ]; do printf 'x\0%s' $i > deep/a-file-with-quite-a-long-name-so-that-the-list-gets-long-$i.bin; i=$((i+1)); done`)
	s := w.hub.wait(id, core.Ready)
	if all := strings.Join(s.Blockers, "\n"); len(s.Blockers) > 30 || s.Head == "" || !strings.Contains(all, "-1000.bin") || !strings.Contains(all, "5980 more") {
		t.Fatal(len(s.Blockers), s)
	}
	if d := w.diff(id); len(d.Files) != 6000 {
		t.Error(len(d.Files))
	}
	w.approve(id, "")
	w.refused(id, 1)
	w.hub.cmd("task.stop", id, nil)
	w.hub.wait(id, core.Stopped)
	w.hub.cmd("task.retry", id, nil)
	w.hub.wait(id, core.Ready)
	w.hub.cmd("task.sendback", id, core.TextData{Text: "write n.txt 1"})
	w.hub.until("sent back", func() bool { return w.hub.state(id).Head != s.Head && w.hub.state(id).State == core.Ready })
	w.approve(id, "seen")
	w.hub.wait(id, core.Done)
}

func TestShorten(t *testing.T) {
	many := func(n int, s string) (out []string) {
		for i := range n {
			out = append(out, fmt.Sprint(i, s))
		}
		return
	}
	list := make([]core.Finding, 20000)
	for i := range list {
		list[i] = core.Finding{File: "f", Text: strings.Repeat("<", 100)}
	}
	for _, v := range []any{
		core.StateChange{State: core.Ready, Head: "abc", Reason: strings.Repeat("r", 1<<20), Blockers: many(50000, strings.Repeat("é", 50)), Notes: many(300, strings.Repeat("\x01", 9000))},
		core.StateChange{State: core.Ready, Head: "abc", Blockers: many(2_000_000, "")},
		map[string]any{"state": "ready", "head": "abc", "findings": list},
	} {
		b, _ := json.Marshal(v)
		var got core.StateChange
		b = shorten(b)
		if err := json.Unmarshal(b, &got); err != nil || len(b) > maxEvent || got.State != core.Ready || got.Head != "abc" {
			t.Errorf("%d %v %.200s", len(b), err, b)
		}
		if !strings.Contains(string(b), "more") {
			t.Errorf("no count: %.200s", b)
		}
	}
}

func TestAFolderOfAnotherTeam(t *testing.T) {
	other := filepath.Join(t.TempDir(), "theirs")
	os.MkdirAll(other, 0o755)
	sh(t, other, "git init -q -b main . && mkdir -p inside && git -C inside init -q -b main && echo 1 > f && git add f && git commit -qm 1 && git worktree add -q ../linked && cd inside && echo 1 > f && git add f && git commit -qm 1")
	around := filepath.Dir(other)
	sh(t, around, "git init -q -b main . && echo 1 > g && git add g && git commit -qm 1 && ln -s theirs/inside link && mkdir free && git -C free init -q -b main && git -C free commit -q --allow-empty -m 1")
	x := newWorld(t, plainSettings)
	x.stop()
	x.taken = func() []core.Project { return []core.Project{{Path: other}} }
	x.start()
	for _, dir := range []string{other, filepath.Join(other, "inside"), around, filepath.Join(around, "link"), filepath.Join(around, "linked")} {
		if _, err := x.e.AddProject(t.Context(), dir); err == nil || !strings.Contains(err.Error(), "another team") || strings.Contains(err.Error(), "theirs") && !strings.Contains(dir, "theirs") {
			t.Error(dir, err)
		}
	}
	for _, dir := range []string{filepath.Join(around, "free"), x.repo} {
		if _, err := x.e.AddProject(t.Context(), dir); err != nil {
			t.Error(err)
		}
	}
}
