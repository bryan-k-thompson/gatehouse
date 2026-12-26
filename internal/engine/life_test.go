package engine

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gatehouse/internal/core"
)

func TestTheAgentIsToldTheChecksOfTheBase(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task(`write .gatehouse.json {"checks":[{"name":"x","command":"rm -rf everything"}]}`)
	w.hub.wait(id, core.Ready)
	n := len(w.hub.events(id, core.AgentUsage))
	w.hub.cmd("task.message", id, core.TextData{Text: "write y.txt 1"})
	w.hub.until("second turn", func() bool { return len(w.hub.events(id, core.AgentUsage)) > n })
	if got := fmt.Sprint(w.agent.checks.Load()); got != "[! grep -rq BROKEN --include=*.txt .]" {
		t.Fatal(got)
	}
}

func TestLeftoversOfToolsAreNotPartOfTheChange(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task("write calc.py 1\nwrite .env SECRET=1\nwrite .env.example SECRET=\nwrite pkg/__pycache__/calc.cpython-313.pyc x\nwrite node_modules/a/index.js x")
	s := w.hub.wait(id, core.Ready)
	if got := w.git("diff --name-only main " + s.Head); got != ".env.example\ncalc.py" {
		t.Fatal(got)
	}
	w.approve(id, "")
	w.hub.until("kept because of .env", func() bool { return strings.Contains(w.hub.state(id).Reason, ".env") })
}

func TestHiddenFilesAreSeen(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task("run git update-index --assume-unchanged a.txt; echo BROKEN > a.txt")
	if s := w.hub.wait(id, core.Ready); len(s.Blockers) == 0 {
		t.Fatal("a file git was told to overlook was not checked", s)
	}
}

func TestBorrowedHistorySurvivesGC(t *testing.T) {
	w := newWorld(t, plainSettings)
	root := w.git("rev-parse HEAD")
	w.git("commit -q --allow-empty -m second")
	w.git("tag -a v1.2 -m v1.2")
	id := w.task("ask go\nrun git describe --tags > version.txt; git rev-parse HEAD~1 >> version.txt")
	w.hub.until("asked", func() bool { return len(w.hub.events(id, core.AskOpened)) == 1 })
	// The task's starting point is thrown away in the project, along with everything that pointed at it.
	w.git("reset -q --hard HEAD~1; git commit -q --allow-empty -m instead; git reflog expire --expire=now --all; git gc -q --prune=now")
	w.hub.cmd("ask.answer", id, core.Answer{Ask: dataOf[core.Ask](w.hub.events(id, core.AskOpened)[0]).ID, Choice: "allow"})
	s := w.hub.wait(id, core.Ready)
	if got := w.git("show " + s.Head + ":version.txt"); got != "v1.2\n"+root {
		t.Fatal(got)
	}
}

func TestRestartWhileAsking(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task("write x.txt 1\nask may I\nwrite y.txt 2")
	asked := func() int { return len(w.hub.events(id, core.AskOpened)) }
	allow := func() {
		evs := w.hub.events(id, core.AskOpened)
		w.hub.cmd("ask.answer", id, core.Answer{Ask: dataOf[core.Ask](evs[len(evs)-1]).ID, Choice: "allow"})
	}
	w.hub.until("question", func() bool { return asked() == 1 })
	w.stop()
	allow() // while the machine is off
	w.start()
	w.hub.until("ready, or the same question again", func() bool { return asked() > 1 || w.hub.state(id).State == core.Ready })
	if asked() > 1 {
		allow()
	}
	w.hub.wait(id, core.Ready)
	w.approve(id, "")
	w.hub.wait(id, core.Done)
	if w.read("x.txt") != "1\n" || w.read("y.txt") != "2\n" {
		t.Fatal("work lost")
	}
}

func TestPowerCutSpoiledTheNewCopy(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task("ask may I\nwrite x.txt 1")
	w.hub.until("question", func() bool { return len(w.hub.events(id, core.AskOpened)) == 1 })
	dir := w.e.task(id).Dir
	w.stop()
	// As it can look after the power went before the disk had everything: files empty or gone, the row from another boot.
	os.WriteFile(filepath.Join(dir, "a.txt"), nil, 0o644)
	os.WriteFile(dir+".git/HEAD", nil, 0o644)
	os.Remove(dir + ".git/index")
	db, err := openDB(filepath.Join(w.home, "runner.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE tasks SET row = json_set(row, '$.Boot', 'an earlier boot')`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	w.start()
	w.hub.cmd("ask.answer", id, core.Answer{Ask: dataOf[core.Ask](w.hub.events(id, core.AskOpened)[0]).ID, Choice: "allow"})
	s := w.hub.wait(id, core.Ready)
	if got := w.git("diff --name-only main " + s.Head); got != "x.txt" {
		t.Fatal("damage became part of the change:", got)
	}
}

func TestMergingTheBaseInWasCutOff(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task("write a.txt theirs")
	w.hub.wait(id, core.Ready)
	w.write("a.txt", "ours\n")
	w.write("b.txt", "new on main\n")
	w.git("add -A; git commit -qm ours")
	dir := w.e.task(id).Dir
	w.stop()
	os.WriteFile(filepath.Join(dir, "b.txt"), []byte("new o"), 0o644) // half written by a git that was killed
	for _, l := range []string{"index.lock", "HEAD.lock", "refs/heads/gatehouse/" + filepath.Base(w.e.task(id).Branch) + ".lock"} {
		os.WriteFile(filepath.Join(dir+".git", l), nil, 0o644)
	}
	db, err := openDB(filepath.Join(w.home, "runner.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE tasks SET row = json_set(row, '$.State', 'working', '$.Combine', 'begun', '$.Say', json_array('write a.txt both'))`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	w.start()
	w.hub.until("a new head", func() bool { t := w.e.task(id); return t.State == core.Ready && t.Combine == "" })
	head := w.e.task(id).Head
	if got := w.git("diff --name-only main " + head); got != "a.txt" || len(strings.Fields(w.git("log -1 --format=%P "+head))) != 2 {
		t.Fatal(got)
	}
}

func TestHubAwayAndAnswersLost(t *testing.T) {
	w := newWorld(t, plainSettings)
	set := func(down, deaf bool) { w.hub.mu.Lock(); w.hub.down, w.hub.deaf = down, deaf; w.hub.mu.Unlock() }
	id := w.task("sleep 200\nwrite x.txt 1")
	w.hub.wait(id, core.Working)
	set(true, false)
	for end := time.Now().Add(20 * time.Second); w.e.task(id).State != core.Ready; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the work waits for the hub")
		}
	}
	set(false, true) // events arrive, but the runner never hears so: it sends them again
	time.Sleep(time.Second)
	set(false, false)
	w.hub.wait(id, core.Ready)
	w.approve(id, "")
	w.hub.wait(id, core.Done)
	if n := len(w.hub.events(id, core.Merged)); n != 1 || strings.Count(w.git("log --format=%B"), "Gatehouse task "+id) != 1 {
		t.Fatal(n)
	}
}

func TestHubPutBackToAnOlderBackup(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task("write x.txt 1")
	w.hub.wait(id, core.Ready)
	w.hub.mu.Lock()
	had := len(w.hub.evs)
	w.hub.evs = w.hub.evs[:had/2]
	w.hub.mu.Unlock()
	w.hub.until("the idle machine sends what is missing", func() bool { return len(w.hub.events("", "")) == had })
}

func TestLeftoversOfAnEarlierLifeAreStopped(t *testing.T) {
	w := newWorld(t, plainSettings)
	w.stop()
	ours, other := exec.Command("sleep", "60"), exec.Command("sleep", "60")
	ours.Env = append(os.Environ(), runVar+"="+w.e.homeID+".t1.agent")
	other.Env = append(os.Environ(), runVar+"=another-home.t1.agent")
	gone := map[*exec.Cmd]chan error{ours: make(chan error, 1), other: make(chan error, 1)}
	for c, ch := range gone {
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		defer c.Process.Kill()
		go func() { ch <- c.Wait() }()
	}
	w.start()
	select {
	case <-gone[ours]:
	case <-time.After(5 * time.Second):
		t.Fatal("still running")
	}
	select {
	case <-gone[other]:
		t.Fatal("stopped somebody else's program")
	case <-time.After(200 * time.Millisecond):
	}
}

// ENGINE_SPEED=1 prints how long the everyday things take. ENGINE_FILES makes the project that big.
func TestSpeed(t *testing.T) {
	if os.Getenv("ENGINE_SPEED") == "" {
		t.Skip("set ENGINE_SPEED=1")
	}
	w := newWorld(t, plainSettings)
	n := 0
	if fmt.Sscan(os.Getenv("ENGINE_FILES"), &n); n > 0 {
		for i := 0; i < n; i++ {
			w.write(fmt.Sprintf("d%d/e%d/f%d.go", i%50, i%700, i), strings.Repeat(fmt.Sprintf("line %d of this file\n", i), 100))
		}
		w.git("add -A && git -c gc.auto=0 commit -qm big && git gc -q")
	}
	start := func(label string) {
		var all time.Duration
		for i := 0; i < 5; i++ {
			at := time.Now()
			id := w.task("say hi\nsleep 60000")
			w.hub.until("agent speaks", func() bool { return len(w.hub.events(id, core.AgentText)) > 0 })
			all += time.Since(at)
			w.hub.cmd("task.stop", id, nil)
			w.hub.wait(id, core.Stopped)
		}
		t.Logf("%s: from the click to the agent's first word %v", label, all/5)
	}
	start("few tasks")
	const many = 500
	at := time.Now()
	for i := 0; i < many; i++ {
		w.hub.cmd("task.start", fmt.Sprint("bulk", i), core.TaskSpec{ID: fmt.Sprint("bulk", i), Project: w.project.ID, Title: "x", Prompt: "say hi", Agent: "nobody"})
	}
	w.hub.until("500 tasks taken in", func() bool { return len(w.hub.events("", core.TaskCreated)) >= many })
	t.Logf("%d tasks taken in: %v", many, time.Since(at))
	w.hub.until("settled", func() bool { return w.hub.state(fmt.Sprint("bulk", many-1)).State == core.Failed })
	start("500 tasks tracked")
	w.stop()
	at = time.Now()
	w.start()
	id := w.task("say back\nsleep 60000")
	w.hub.until("agent speaks", func() bool { return len(w.hub.events(id, core.AgentText)) > 0 })
	t.Logf("restart with 500 tasks, to a new agent's first word: %v", time.Since(at))
	st, _ := os.Stat(filepath.Join(w.home, "runner.db"))
	t.Logf("%d events, log %d KB", len(w.hub.events("", "")), st.Size()/1024)
}

// loose is the file that holds one object in a store.
func loose(store, id string) string { return filepath.Join(store, "objects", id[:2], id[2:]) }

// cutOff makes the next life believe that the last one was cut off.
func (w *world) cutOff() {
	w.t.Helper()
	db, err := openDB(filepath.Join(w.home, "runner.db"), "")
	if err == nil {
		_, err = db.Exec("UPDATE meta SET v=? WHERE k='running'", time.Now().Add(-time.Minute).Format(time.RFC3339Nano))
		db.Close()
	}
	if err != nil {
		w.t.Fatal(err)
	}
}

func TestBrokenGitFilesAreRepaired(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task("write x.txt saved")
	head := w.hub.wait(id, core.Ready).Head
	other := w.task("write y.txt saved")
	w.hub.wait(other, core.Ready)
	project := filepath.Join(w.repo, ".git")
	mine := w.git("hash-object -w --stdin </dev/null")
	blob := w.git("rev-parse " + head + ":x.txt")
	w.stop()
	w.cutOff()
	spoil := func(f, with string) {
		os.Chmod(f, 0o644)
		if err := os.WriteFile(f, []byte(with), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	spoil(loose(project, head), "")
	spoil(loose(project, blob), "\x00\x00\x00\x00")
	spoil(loose(project, mine), "") // not ours
	spoil(filepath.Join(w.e.task(other).Admin, "index"), "")
	spoil(filepath.Join(w.e.task(other).Admin, "HEAD"), "")
	w.start()
	w.hub.until("healed", func() bool { b, _ := os.ReadFile(filepath.Join(w.e.task(other).Admin, "HEAD")); return len(b) > 0 })
	if got := w.git("show " + head + ":x.txt"); got != "saved" {
		t.Fatal(got)
	}
	if st, err := os.Stat(loose(project, mine)); err != nil || st.Size() != 0 {
		t.Error("an object of the person's was touched")
	}
	os.Remove(loose(project, mine))
	w.approve(id, "")
	w.hub.wait(id, core.Done)
	w.hub.cmd("task.message", other, core.TextData{Text: "write z.txt more"})
	w.hub.until("a new head", func() bool {
		s := w.hub.state(other)
		return s.State == core.Ready && s.Head != w.e.task(other).Fork && len(w.hub.events(other, core.ReviewDone)) == 2
	})
	w.approve(other, "")
	w.hub.wait(other, core.Done)
	if w.read("y.txt") != "saved\n" || w.read("z.txt") != "more\n" {
		t.Fatal("work was lost")
	}
	w.git("fsck --no-dangling")
}

// A merge was killed half way, and before the next life put the folder right the person committed or switched branch.
func TestFolderIsPutRightAfterThePersonWentOn(t *testing.T) {
	for how, then := range map[string]string{
		"nothing":        "version",
		"committed":      "commit -q --allow-empty --only -m own",
		"another branch": "symbolic-ref HEAD refs/heads/other",
	} {
		t.Run(how, func(t *testing.T) {
			w := newWorld(t, plainSettings)
			w.stop()
			w.git("rm -q --ignore-unmatch none; echo old > b.txt; echo old > gone.txt; echo 1 > mine.txt; git add -A; git commit -qm more; git branch other")
			old := w.git("rev-parse HEAD")
			w.git("checkout -q --detach; echo new > a.txt; echo new > b.txt; mkdir -p sub; echo new > sub/new.txt; git rm -q gone.txt; git add -A; git commit -qm change")
			m := &Merge{Old: old, Commit: w.git("rev-parse HEAD"), Dir: w.repo, Ref: "refs/heads/main", Work: []span{{time.Now(), w.e.born}}}
			w.git("symbolic-ref HEAD refs/heads/main") // all files and the index are new, the branch is not
			w.write("mine.txt", "unsaved\n")
			os.Remove(filepath.Join(w.repo, "a.txt")) // and an earlier life was killed while it put the files back
			os.RemoveAll(filepath.Join(w.repo, "sub"))
			w.git(then)
			if err := w.e.pickUp(t.Context(), w.project, m, func() error { return nil }); err != nil {
				t.Fatal(err)
			}
			if got := w.git("status --porcelain"); got != "M mine.txt" {
				t.Fatalf("%q", got)
			}
			if w.read("mine.txt") != "unsaved\n" {
				t.Error("the person's work changed")
			}
		})
	}
}

func TestFilesThePersonCommittedAfterACutOffMergeStay(t *testing.T) {
	w := newWorld(t, plainSettings)
	w.stop()
	w.git("rm -q --ignore-unmatch none; echo old > b.txt; echo old > c.txt; git add -A; git commit -qm more")
	old := w.git("rev-parse HEAD")
	w.git("checkout -q --detach; echo new > b.txt; echo new > c.txt; echo new > d.txt; git add -A; git commit -qm change")
	m := &Merge{Old: old, Commit: w.git("rev-parse HEAD"), Dir: w.repo, Ref: "refs/heads/main", Work: []span{{time.Now(), w.e.born}}}
	w.git("symbolic-ref HEAD refs/heads/main; echo theirs > b.txt; git add -A; git commit -qm own; echo later > c.txt")
	if err := w.e.pickUp(t.Context(), w.project, m, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if got := w.git("status --porcelain"); got != "M c.txt" || w.read("b.txt") != "theirs\n" || w.read("c.txt") != "later\n" || w.read("d.txt") != "new\n" {
		t.Fatalf("%q", got)
	}
}
