package engine

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gatehouse/internal/agent"
	"gatehouse/internal/core"
)

func kill(pid int) {
	if p, err := os.FindProcess(pid); err == nil {
		p.Kill()
	}
}

// The runner as a process of its own, so that it can be killed for real.
func engineMain() {
	lockWait = 200 * time.Millisecond
	if at, n, ok := strings.Cut(os.Getenv("KILL_AT"), ":"); ok {
		var left atomic.Int64
		k, _ := strconv.Atoi(n)
		left.Store(int64(k))
		hit = func(name string) {
			if name == at && left.Add(-1) == 0 {
				die := func() {
					for _, pid := range markedPIDs(runVar + "=" + os.Getenv("KILL_ALL")) {
						kill(pid)
					}
					kill(os.Getpid())
				}
				if us, _ := strconv.Atoi(os.Getenv("KILL_AFTER")); us > 0 { // some way into what comes next, such as git's own work
					time.AfterFunc(time.Duration(us)*time.Microsecond, die)
				} else {
					die()
				}
			}
		}
	}
	if n, _ := strconv.Atoi(os.Getenv("KILL_GIT")); n > 0 { // git alone dies, this many times, while it updates the person's folder
		next, us := hit, 0
		if us, _ = strconv.Atoi(os.Getenv("KILL_GIT_AFTER")); us == 0 {
			us = 15000
		}
		var left atomic.Int64
		left.Store(int64(n))
		hit = func(name string) {
			if next(name); name == "merge.git" && left.Add(-1) >= 0 {
				time.AfterFunc(time.Duration(rand.IntN(us))*time.Microsecond, func() {
					for _, pid := range markedPIDs(runVar + "=" + readHomeID(os.Getenv("E_HOME"))) {
						if b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)); bytes.Contains(b, []byte("--ff-only")) {
							kill(pid)
						}
					}
				})
			}
		}
	}
	if os.Getenv("SLOW_SAVE") != "" { // between the log and what we hold in memory
		hit = func(name string) {
			if name == "saved" {
				time.Sleep(40 * time.Millisecond)
			}
		}
	}
	die := func(err error) {
		if err != nil {
			fmt.Fprintln(os.Stderr, "ENGINE:", err)
			os.Exit(3)
		}
	}
	e, err := Open(Config{Home: os.Getenv("E_HOME"), Name: "box", Agents: map[string]core.Agent{"fake": &fakeAgent{state: os.Getenv("FAKE_STATE")}, "command": agent.All()["command"]},
		Log: slog.New(slog.NewTextHandler(os.Stderr, nil))})
	die(err)
	e.poll = 20 * time.Millisecond
	if _, ok := e.Joined(); !ok {
		die(e.Join(context.Background(), os.Getenv("E_HUB"), "x"))
	}
	die(e.setMeta("hub_url", os.Getenv("E_HUB"))) // the same hub can have another address after a restart
	_, err = e.AddProject(context.Background(), os.Getenv("E_REPO"))
	die(err)
	die(e.Run(context.Background()))
}

// TestKill starts the runner, kills it at a random moment, and does that over and over while a few tasks are on
// their way from start to merge. Then it lets it finish and checks that nothing was lost, done twice, or done
// without the gate. ENGINE_KILLS sets how many kills in all; ENGINE_SEED repeats one world.
func TestKill(t *testing.T) {
	kills, _ := strconv.Atoi(os.Getenv("ENGINE_KILLS"))
	if kills == 0 {
		kills = 60
	}
	seed, _ := strconv.ParseUint(os.Getenv("ENGINE_SEED"), 10, 64)
	var done atomic.Int64
	for n := 0; n < 3; n++ {
		t.Run(fmt.Sprint("lane", n), func(t *testing.T) {
			t.Parallel()
			for i := 0; !t.Failed() && (seed != 0 && i == 0 || seed == 0 && done.Load() < int64(kills)); i++ {
				s := seed
				if s == 0 {
					s = rand.Uint64()
				}
				if n := int64(killWorld(t, s)); done.Add(n)/1000 != (done.Load()-n)/1000 {
					t.Logf("%d kills so far", done.Load())
				}
			}
		})
	}
	t.Cleanup(func() { t.Logf("%d kills", done.Load()) })
}

func killWorld(t *testing.T, seed uint64) (kills int) {
	r := rand.New(rand.NewPCG(seed, 1))
	root, err := os.MkdirTemp("", "gh-kill")
	if err != nil {
		t.Fatal(err)
	}
	repo, home, state := filepath.Join(root, "repo"), filepath.Join(root, "home"), filepath.Join(root, "state")
	for _, d := range []string{repo, state} {
		os.MkdirAll(d, 0o755)
	}
	hub := newHub(t)
	defer hub.Close()
	w := &world{t: t, home: home, repo: repo, hub: hub}
	hosted := r.IntN(3) == 0
	settings := plainSettings
	if hosted {
		settings = `{"merge":"pull_request",` + plainSettings[1:]
	}
	os.WriteFile(filepath.Join(repo, ".gatehouse.json"), []byte(settings), 0o644)
	big := strings.Repeat("a line of the old version\n", 2000)
	for i := 0; i < 90; i++ {
		os.WriteFile(filepath.Join(repo, fmt.Sprintf("many%d-%d.txt", i%3, i/3)), []byte(big), 0o644)
	}
	for i := 0; i < 12; i++ {
		os.WriteFile(filepath.Join(repo, fmt.Sprintf("old%d.txt", i)), []byte(big), 0o644)
	}
	sh(t, repo, `git init -q -b main . && echo one > a.txt && echo 1 > mine.txt && echo 1 > staged.txt && echo '*.log' > .gitignore && git add -A && git commit -qm first`)
	if origin := filepath.Join(root, "origin.git"); hosted {
		w.git("init -q --bare " + origin + " && git remote add origin " + origin + " && git push -q origin main && git fetch -q")
	}
	const dirty = "M mine.txt\nM  staged.txt\n?? new-of-mine"
	w.write("mine.txt", "unsaved work\n")
	w.write("staged.txt", "staged work\n")
	w.git("add staged.txt")
	w.write("new-of-mine", "untracked work\n")
	w.write("my.log", "ignored work\n")

	hub.claim = func(merge string) string { // now and then an approval is taken back at the last moment
		return map[bool]string{true: "no"}[merge != "" && rand.IntN(6) == 0]
	}
	approved := map[string]string{}
	hub.on = func(ev core.Event) {
		switch ev.Kind {
		case core.Approved:
			p, _ := core.VerifyProof(core.HubKey(hub.key.Public().(ed25519.PublicKey)), dataOf[core.Approval](ev).Proof)
			approved[ev.Task] = p.ID
		case core.Merged:
			if !slices.Contains(hub.cleared, approved[ev.Task]) {
				hub.bad = append(hub.bad, ev.Task+" was merged on an approval that did not stand")
			}
		case core.AskOpened:
			hub.cmdLocked("ask.answer", ev.Task, core.Answer{Ask: dataOf[core.Ask](ev).ID, Choice: "allow"})
		case core.TaskState:
			if s := dataOf[core.StateChange](ev); s.State == core.Ready {
				hub.cmdLocked("task.approve", ev.Task, hub.sign(ev.Task, s.Head, ""))
			} else if s.State == core.Failed {
				hub.cmdLocked("task.retry", ev.Task, nil)
			}
		case core.ProjectAdded:
			w.project = dataOf[core.Project](ev)
			close(hub.wake)
			hub.wake = make(chan struct{})
		}
	}
	var logs bytes.Buffer
	run := func(extra ...string) *exec.Cmd {
		c := exec.Command(os.Args[0])
		c.Env = append(append(os.Environ(), "ENGINE_TEST_ROLE=engine", "E_HOME="+home, "E_HUB="+hub.URL, "E_REPO="+repo, "FAKE_STATE="+state,
			"GIT_CONFIG_GLOBAL=/dev/null"), extra...)
		c.Stderr = &logs
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		return c
	}
	failed := func(format string, a ...any) {
		t.Helper()
		os.WriteFile(filepath.Join(root, "log"), logs.Bytes(), 0o644)
		t.Fatalf("ENGINE_SEED=%d (kept in %s)\n%s\n%s", seed, root, fmt.Sprintf(format, a...), hub.story(""))
	}

	first := run()
	hub.until("project", func() bool { hub.mu.Lock(); defer hub.mu.Unlock(); return w.project.ID != "" })
	want := map[string]string{}
	var ids []string
	for i := 0; i < 3; i++ {
		var script strings.Builder
		for f := 0; f < 4; f++ {
			name, text := fmt.Sprintf("dir%d/new%d-%d.txt", f, i, f), fmt.Sprintf("task %d file %d %d", i, f, r.Uint32())
			if f == 0 {
				name = fmt.Sprintf("old%d.txt", i)
			}
			want[name] = text + "\n"
			fmt.Fprintf(&script, "write %s %s\n", name, text)
			switch r.IntN(6) {
			case 0:
				fmt.Fprintf(&script, "ask step %d\n", f)
			case 1:
				fmt.Fprintf(&script, "sleep %d\n", r.IntN(60))
			case 2:
				script.WriteString("run git add -A && git commit -qm part\n")
			}
		}
		fmt.Fprintf(&script, "run for f in many%d-*.txt; do grep -q new $f || { echo new > part.tmp; cat $f >> part.tmp; mv part.tmp $f; }; done; rm -f part.tmp\n", i)
		for f := 0; f < 30; f++ {
			want[fmt.Sprintf("many%d-%d.txt", i, f)] = "new\n" + big
		}
		fmt.Fprintf(&script, "delete old%d.txt", 6+i)
		want[fmt.Sprintf("old%d.txt", 6+i)] = "missing"
		ids = append(ids, w.task(script.String()))
	}
	allDone := func() bool {
		for _, id := range ids {
			if len(hub.events(id, core.Merged)) == 0 {
				return false
			}
		}
		return true
	}
	c, at := first, ""
	for !allDone() && kills < 400 {
		time.Sleep(time.Duration(60+r.ExpFloat64()*float64(r.IntN(500))) * time.Millisecond)
		c.Process.Kill()
		c.Wait()
		kills++
		if r.IntN(2) == 0 { // and everything it had started, git included, as when the machine goes down
			for _, pid := range markedPIDs(runVar + "=" + readHomeID(home)) {
				kill(pid)
			}
		}
		var extra []string
		last := at
		if at = ""; r.IntN(3) > 0 {
			at = []string{"saved", "saved", "saved", "merge.saved", "merge.done", "clean.saved", "merge.git", "merge.git", "merge.git"}[r.IntN(9)]
			if last == "merge.git" && r.IntN(2) == 0 { // the folder is being put right after that
				at = []string{"merge.repair", "merge.moved", "merge.placed"}[r.IntN(3)]
			}
			n := 1
			if at == "saved" {
				n += r.IntN(25)
			} else if at == "merge.repair" || at == "merge.moved" || at == "merge.placed" {
				n += r.IntN(30)
			}
			extra = append(extra, fmt.Sprintf("KILL_AT=%s:%d", at, n))
			all, after := []string{"none", readHomeID(home)}[r.IntN(2)], r.IntN(12000)*r.IntN(2)
			if at == "merge.git" { // git itself has to die half way through the person's files
				all, after = readHomeID(home), r.IntN(8000)
			}
			extra = append(extra, "KILL_ALL="+all, fmt.Sprintf("KILL_AFTER=%d", after))
		}
		if r.IntN(3) == 0 { // and git alone dies, while the runner lives on
			extra = append(extra, "KILL_GIT=2", fmt.Sprintf("KILL_GIT_AFTER=%d", 1000+r.IntN(20000)))
		}
		if (r.IntN(12) == 0 || (last == "merge.repair" || last == "merge.moved" || last == "merge.placed") && r.IntN(2) == 0) && !hosted { // the person works too
			for try := 0; try < 20; try++ {
				if exec.Command("git", "-C", repo, "-c", "user.name=o", "-c", "user.email=o@x", "commit", "-q", "--allow-empty", "--only", "-m", "own work").Run() == nil {
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
		}
		c = run(extra...)
	}
	c.Process.Kill()
	c.Wait()
	c = run()
	defer func() { c.Process.Kill(); c.Wait() }()
	for end := time.Now().Add(60 * time.Second); !allDone() || strings.Contains(w.git("for-each-ref"), "refs/gatehouse/task"); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			failed("the tasks never finished: %s", w.git("for-each-ref"))
		}
	}
	time.Sleep(50 * time.Millisecond)
	c.Process.Kill()
	c.Wait()

	if hosted && strings.Contains(logs.String(), "Git was stopped while it updated the folder") {
		if got := w.git("status --porcelain"); got != dirty { // nothing merges here: the person's copy only stays behind
			failed("the person's folder: %q", got)
		}
		w.git("pull -q --ff-only origin main")
	}
	for name, text := range want {
		if got := w.read(name); got != text {
			failed("%s is %.60q, not %q", name, got, text)
		}
	}
	if got := w.git("status --porcelain"); got != dirty {
		failed("the person's folder: %q", got)
	}
	if w.read("mine.txt") != "unsaved work\n" || w.read("staged.txt") != "staged work\n" || w.read("new-of-mine") != "untracked work\n" || w.read("my.log") != "ignored work\n" {
		failed("the person's unsaved work changed")
	}
	log := w.git("log --format=%B")
	for _, id := range ids {
		mark := "Gatehouse task " + id
		if hosted {
			mark = "Merged " + branchName(id, "Job")
		}
		if n := strings.Count(log, mark); n != 1 {
			failed("%s is in the history %d times", id, n)
		}
		merged := hub.events(id, core.Merged)
		if len(merged) != 1 {
			failed("%s was recorded as merged %d times", id, len(merged))
		}
		m := dataOf[core.MergeResult](merged[0])
		approved, checked, reviewed := false, false, false
		for _, ev := range hub.events(id, "") {
			if ev.Seq > merged[0].Seq {
				break
			}
			switch ev.Kind {
			case core.Approved:
				approved = dataOf[core.Approval](ev).Head == m.Head
			case core.CheckDone:
				r := dataOf[core.CheckResult](ev)
				checked = checked || r.Head == m.Head && r.OK
			case core.ReviewDone:
				reviewed = reviewed || dataOf[core.ReviewResult](ev).Head == m.Head
			}
		}
		if !approved || !checked || !reviewed {
			failed("%s merged without approval %v, check %v or review %v", id, approved, checked, reviewed)
		}
		w.git("merge-base --is-ancestor " + m.Commit + " main")
	}
	w.git("fsck --no-dangling --no-progress")
	if left := len(markedPIDs(runVar + "=" + readHomeID(home))); left > 0 {
		for _, pid := range markedPIDs(runVar + "=" + readHomeID(home)) {
			kill(pid)
		}
	}
	e, err := Open(Config{Home: home})
	if err != nil {
		failed("the log cannot be opened: %v", err)
	}
	evs, _ := e.eventsAfter(0, 1<<30, 1<<30)
	have := hub.events("", "")
	for i := range have {
		if i >= len(evs) || evs[i].ID != have[i].ID || evs[i].Seq != int64(i+1) {
			failed("the log and the hub differ at event %d", i+1)
		}
	}
	var ok string
	e.db.QueryRow("PRAGMA integrity_check").Scan(&ok)
	if e.Close(); ok != "ok" {
		failed("the log is damaged: %s", ok)
	}
	if len(hub.bad) > 0 {
		failed("%v", hub.bad)
	}
	os.RemoveAll(root)
	return kills
}

// readHomeID looks into the log without disturbing it.
func readHomeID(home string) string {
	db, err := openDB(filepath.Join(home, "runner.db"), "&_pragma=query_only(1)")
	if err != nil {
		return "none"
	}
	defer db.Close()
	id := "none"
	db.QueryRow("SELECT v FROM meta WHERE k='home'").Scan(&id)
	return id
}
