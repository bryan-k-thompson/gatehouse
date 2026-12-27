package engine

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gatehouse/internal/agent"
	"gatehouse/internal/core"
)

type find struct {
	Title    string `json:"title"`
	File     string `json:"file"`
	Line     any    `json:"line"`
	Severity string `json:"severity"`
	Text     string `json:"text"`
}

func finds(more bool, l ...find) string {
	b, _ := json.Marshal(map[string]any{"finds": append([]find{}, l...), "more": more})
	return "I looked {everywhere}.\n" + string(b)
}

var askedFor = regexp.MustCompile(`(?m)^(B\d+) \(\w+\) .*`)

// rule answers for each bug in a checker's prompt.
func ruleOn(prompt string, on func(id, line string) ruling) string {
	_, prompt, _ = strings.Cut(prompt, "What was brought:")
	var out []ruling
	for _, m := range askedFor.FindAllStringSubmatch(prompt, -1) {
		r := on(m[1], m[0])
		r.ID = m[1]
		out = append(out, r)
	}
	b, _ := json.Marshal(map[string]any{"verdicts": out})
	return string(b)
}

func huntWorld(t *testing.T, hunts func(core.AgentSpec) (string, core.AgentResult)) *world {
	w := newWorld(t, plainSettings)
	w.stop()
	w.agent.hunts = hunts
	w.write("half.sh", "echo $(( $1 / 3 ))\n") // it should be the half
	w.write("other.sh", "exit 0\n")
	w.git("add -A; git commit -qm code")
	w.start()
	return w
}

func (w *world) hunt(change ...func(*core.TaskSpec)) string {
	return w.task("Job", append([]func(*core.TaskSpec){func(s *core.TaskSpec) { s.Mode, s.Hunt = "hunt", &core.HuntSpec{Minutes: 30} }}, change...)...)
}

// bugs is the last news of each.
func (h *fakeHub) bugs(task string) map[string]core.Bug {
	out := map[string]core.Bug{}
	for _, ev := range h.events(task, core.HuntBug) {
		b := dataOf[core.Bug](ev)
		out[b.Title] = b
	}
	return out
}

func proofOf(s core.AgentSpec, id, script, shows string) ruling {
	f := "gatehouse-proof/" + id + "/t.sh"
	os.MkdirAll(filepath.Join(s.Dir, filepath.Dir(f)), 0o755)
	os.WriteFile(filepath.Join(s.Dir, f), []byte(script), 0o644)
	return ruling{Verdict: "true", Severity: "high", Why: "I ran it.", Files: []string{f}, Command: "sh " + f, Shows: shows}
}

const halfTest = `got=$(sh half.sh 10); [ "$got" = 5 ] && exit 0; echo "BUG: half of 10 is $got"; exit 1` + "\n"

func needFence(t *testing.T) {
	if !agent.CanFence() {
		t.Skip("this machine cannot fence programs in")
	}
}

func TestHuntToFix(t *testing.T) {
	needFence(t)
	w := huntWorld(t, func(s core.AgentSpec) (string, core.AgentResult) {
		if s.Mode == "readonly" && strings.Contains(s.Prompt, areas[0].look) {
			return finds(false,
				find{"`half` is a third", "./half.sh", "1", "high", "10 gives 3"},
				find{"the same again", "half.sh", 2, "high", "10 gives 3"},
				find{"not so", "other.sh", 1, "high", "it is wrong"},
				find{"no test", "a.txt", 1, "low", "true all the same"},
				find{"passes elsewhere", "b.txt", nil, "low", "only in my copy"},
				find{"fails otherwise", "c.txt", nil, "low", "broken test"},
				find{"reads outside", "d.txt", nil, "low", "a link"},
				find{"", "e.txt", nil, "low", "no title"}), core.AgentResult{OK: true}
		} else if s.Mode == "readonly" {
			return finds(false), core.AgentResult{OK: true}
		}
		os.WriteFile(filepath.Join(s.Dir, "local"), []byte("x"), 0o644)
		return ruleOn(s.Prompt, func(id, line string) ruling {
			switch {
			case strings.Contains(line, "half is a third"):
				return proofOf(s, id, halfTest, "BUG: half of  10 is 3")
			case strings.Contains(line, "not so"):
				return ruling{Verdict: "wrong", Why: "It exits with 0."}
			case strings.Contains(line, "passes elsewhere"):
				return proofOf(s, id, "[ -e local ] && echo BUG: here && exit 1; exit 0", "BUG: here")
			case strings.Contains(line, "fails otherwise"):
				return proofOf(s, id, "nosuchprogram; echo oh dear; exit 3", "BUG: something")
			case strings.Contains(line, "reads outside"):
				r := proofOf(s, id, "x", "BUG: something")
				os.Remove(filepath.Join(s.Dir, r.Files[0]))
				os.Symlink("/etc/hostname", filepath.Join(s.Dir, r.Files[0]))
				return r
			}
			return ruling{Verdict: "true", Severity: "medium", Why: "I read it."}
		}), core.AgentResult{OK: true}
	})
	before := w.git("rev-parse HEAD") + w.git("status --porcelain")
	id := w.hunt()
	end := w.hub.wait(id, core.Found, core.Failed)
	if end.Reason != "1 bug proven, and 4 more likely." {
		t.Fatal(end, w.hub.story(id))
	}
	got := w.hub.bugs(id)
	for title, want := range map[string][2]string{
		"half is a third":  {core.BugProven, "I ran it."},
		"not so":           {core.BugAside, "Not true. It exits with 0."},
		"no test":          {core.BugLikely, "wrote no test for it"},
		"passes elsewhere": {core.BugLikely, "it passed"},
		"fails otherwise":  {core.BugLikely, "failed in another way"},
		"reads outside":    {core.BugLikely, "is not there"},
	} {
		if b := got[title]; b.State != want[0] || !strings.Contains(b.Why, want[1]) || (b.State == core.BugProven) != (b.Evidence != nil) {
			t.Errorf("%s: %+v", title, b)
		}
	}
	if len(got) != 6 {
		t.Error(len(got), "bugs")
	}
	if now := w.git("rev-parse HEAD") + w.git("status --porcelain"); now != before {
		t.Error("the hunt changed the project:", now)
	}
	if left, _ := filepath.Glob(filepath.Join(w.home, "worktrees", "*")); len(left) > 0 {
		t.Error("left behind:", left)
	}

	// The bug's own test decides whether the repair is one.
	bug := got["half is a third"]
	fix := func(prompt string) string {
		return w.task(prompt, func(s *core.TaskSpec) { s.From, s.Evidence = &core.BugRef{Hunt: id, Bug: bug.ID}, bug.Evidence })
	}
	good := fix("run echo 'echo $(( $1 / 2 ))' > half.sh")
	if s := w.hub.wait(good, core.Ready, core.Failed); s.State != core.Ready || len(s.Blockers) > 0 {
		t.Fatal(s)
	}
	bad := fix("write b.txt 1")
	if s := w.hub.wait(bad, core.Ready, core.Failed); len(s.Blockers) == 0 || !strings.Contains(s.Blockers[0], `"the bug is gone" did not pass`) {
		t.Fatal(s)
	}
	if r := dataOf[core.CheckResult](w.hub.events(bad, core.CheckDone)[1]); r.OK || !strings.Contains(r.Tail, "BUG: half of 10 is 3") || !strings.Contains(r.Tail, "gatehouse-proof/"+bug.ID+"/t.sh") {
		t.Error(r)
	}
	w.approve(bad, "")
	w.refused(bad, 1)
	w.merges(good, "")
	if w.git("ls-files "+evidenceDir) != "" || w.read("half.sh") != "echo $(( $1 / 2 ))\n" {
		t.Error("the merge is not just the repair")
	}
}

// It can be cut off at any time and goes on with what it had.
func TestHuntGoesOn(t *testing.T) {
	needFence(t)
	var rounds, checks atomic.Int32
	var mu sync.Mutex
	hold := make(chan struct{})
	w := huntWorld(t, func(s core.AgentSpec) (string, core.AgentResult) {
		if s.Mode == "readonly" {
			if !strings.Contains(s.Prompt, areas[1].look) {
				return finds(false), core.AgentResult{OK: true}
			}
			switch n := rounds.Add(1); n {
			case 1:
				return finds(true, find{"half is a third", "half.sh", 1, "high", "10 gives 3"}), core.AgentResult{OK: true}
			case 2:
				<-hold
				return "", core.AgentResult{Kind: "stopped"}
			default:
				mu.Lock()
				defer mu.Unlock()
				if !strings.Contains(s.Prompt, "- half.sh line 1: half is a third") {
					t.Error("it was not told what it had brought already")
				}
				return finds(true, find{"half is a third", "half.sh", 3, "high", "10 gives 3"}), core.AgentResult{OK: true}
			}
		}
		checks.Add(1)
		return ruleOn(s.Prompt, func(id, _ string) ruling { return proofOf(s, id, halfTest, "BUG: half") }), core.AgentResult{OK: true}
	})
	id := w.hunt()
	w.hub.until("proven", func() bool { return w.hub.bugs(id)["half is a third"].State == core.BugProven && rounds.Load() == 2 })
	go func() { time.Sleep(300 * time.Millisecond); close(hold) }()
	w.stop()
	w.start()
	if s := w.hub.wait(id, core.Found, core.Failed); s.Reason != "1 bug proven." {
		t.Fatal(s)
	}
	if checks.Load() != 1 || rounds.Load() != 3 || len(w.hub.bugs(id)) != 1 {
		t.Error(checks.Load(), rounds.Load(), w.hub.bugs(id))
	}
	n := len(w.hub.events(id, core.HuntArea))
	w.hub.cmd("task.message", id, core.TextData{Text: "more"})
	w.hub.cmd("task.stop", id, nil)
	w.hub.until("said no", func() bool { return strings.Contains(w.hub.state(id).Reason, "takes no messages") })
	if w.hub.state(id).State != core.Found || len(w.hub.events(id, core.HuntArea)) != n {
		t.Error("an ended hunt moved on")
	}
}

func TestHuntStopAndLimits(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	var n atomic.Int32
	w := huntWorld(t, func(s core.AgentSpec) (string, core.AgentResult) {
		if strings.Contains(s.Prompt, "out of money") {
			return "", core.AgentResult{Err: "The plan's limit is used up", Kind: "limit"}
		}
		if strings.Contains(s.Prompt, "spend a lot") {
			return finds(true, find{fmt.Sprint("find ", n.Add(1)), fmt.Sprint(n.Load()), nil, "low", "x"}), core.AgentResult{OK: true}
		}
		if strings.Contains(s.Prompt, "no clear words") {
			return "looks fine", core.AgentResult{OK: true}
		}
		<-block
		return "", core.AgentResult{Kind: "stopped"}
	})
	about := func(what string) func(*core.TaskSpec) { return func(s *core.TaskSpec) { s.Prompt = what } }
	stuck := w.hunt()
	w.hub.until("it looks", func() bool { return len(w.hub.events(stuck, core.AgentUsage)) >= 4 })
	w.hub.cmd("task.stop", stuck, nil)
	w.hub.wait(stuck, core.Stopped)

	if s := w.hub.wait(w.hunt(about("out of money")), core.Found, core.Failed); s.State != core.Failed || !strings.Contains(s.Reason, "limit is used up") {
		t.Error(s)
	}
	if s := w.hub.wait(w.hunt(about("no clear words")), core.Found, core.Failed); s.State != core.Failed || !strings.Contains(s.Reason, "could not be read") {
		t.Error(s)
	}
	dear := w.hunt(about("spend a lot"), func(s *core.TaskSpec) { s.Hunt.USD = 0.08 })
	if s := w.hub.wait(dear, core.Found, core.Failed); s.State != core.Found || !strings.Contains(s.Reason, "It reached its limit of $0.08.") {
		t.Error(s)
	}
	spent := 0.0
	for _, ev := range w.hub.events(dear, core.AgentUsage) {
		spent += dataOf[core.UsageData](ev).USD
	}
	if spent < 0.079 || spent > 0.17 {
		t.Error("spent", spent)
	}
	if s := w.hub.state(dear); !strings.Contains(s.Reason, "not checked yet") {
		t.Error(s)
	}
	// With as much again, what is left gets looked at and checked.
	w.hub.cmd("task.retry", dear, nil)
	w.hub.until("it goes on", func() bool { return w.hub.state(dear).State == core.Working })
	if s := w.hub.wait(dear, core.Found, core.Failed); s.State != core.Found || !strings.Contains(s.Reason, "$0.16") {
		t.Error(s)
	}
}

// A test that an agent names must be a plain, small file in its own place.
func TestReadEvidence(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, evidenceDir, "B1"), 0o755)
	os.WriteFile(filepath.Join(dir, evidenceDir, "B1", "a.py"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(dir, evidenceDir, "B1", "big"), make([]byte, maxEvidence+1), 0o644)
	os.WriteFile(filepath.Join(dir, "secret"), []byte("x"), 0o644)
	os.Symlink(filepath.Join(dir, "secret"), filepath.Join(dir, evidenceDir, "link"))
	os.Symlink("/etc", filepath.Join(dir, evidenceDir, "etc"))
	for name, ok := range map[string]bool{"gatehouse-proof/B1/a.py": true, "./gatehouse-proof/B1/a.py": true, dir + "/gatehouse-proof/B1/a.py": true,
		"gatehouse-proof/B1/big": false, "secret": false, "gatehouse-proof/../secret": false, "gatehouse-proof/link": false, "gatehouse-proof/etc/hostname": false,
		"/etc/hostname": false, "gatehouse-proof": false, "gatehouse-proof/B1": false, "": false, "gatehouse-proof/none": false} {
		if got, err := readEvidence(dir, []string{name}); (err == nil) != ok || ok && got[0].Path != "gatehouse-proof/B1/a.py" {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
	for _, bad := range []string{"../x", "/x", "other/x", "gatehouse-proof/../../x"} {
		if writeEvidence(dir, &core.Evidence{Files: []core.EvidenceFile{{Path: bad}}}) == nil {
			t.Error("wrote", bad)
		}
	}
	os.RemoveAll(filepath.Join(dir, evidenceDir))
	out := t.TempDir()
	os.Symlink(out, filepath.Join(dir, evidenceDir))
	if err := writeEvidence(dir, &core.Evidence{Files: []core.EvidenceFile{{Path: "gatehouse-proof/x"}}}); err == nil || isThere(filepath.Join(out, "x")) {
		t.Error("wrote through a link")
	}
}

// Another brand checks, and when its plan runs out, the hunt goes on with its own.
func TestHuntCheckerRunsOut(t *testing.T) {
	needFence(t)
	var other atomic.Int32
	w := huntWorld(t, func(s core.AgentSpec) (string, core.AgentResult) {
		if s.Mode == "readonly" {
			if strings.Contains(s.Prompt, areas[0].look) {
				return finds(false, find{"half is a third", "half.sh", 1, "high", "10 gives 3"}), core.AgentResult{OK: true}
			}
			return finds(false), core.AgentResult{OK: true}
		}
		return ruleOn(s.Prompt, func(id, _ string) ruling { return proofOf(s, id, halfTest, "BUG: half") }), core.AgentResult{OK: true}
	})
	w.stop()
	w.more = map[string]core.Agent{"codex": &fakeAgent{state: w.agent.state, hunts: func(core.AgentSpec) (string, core.AgentResult) {
		other.Add(1)
		return "", core.AgentResult{Err: "the plan's limit is used up", Kind: "limit"}
	}}}
	w.start()
	id := w.hunt()
	if s := w.hub.wait(id, core.Found, core.Failed); s.Reason != "1 bug proven." {
		t.Fatal(s)
	}
	if b := w.hub.bugs(id)["half is a third"]; other.Load() == 0 || b.Checker != "fake" {
		t.Error(other.Load(), b)
	}
}

// Many proofs run at the same time, use git, and are programs of their own; none is lost to another.
func TestHuntManyProofs(t *testing.T) {
	needFence(t)
	const n = 8
	w := huntWorld(t, func(s core.AgentSpec) (string, core.AgentResult) {
		if s.Mode == "readonly" {
			var out []find
			for i := range n {
				if a := i % len(areas); strings.Contains(s.Prompt, areas[a].look) {
					out = append(out, find{fmt.Sprint("bug ", i), "half.sh", i*100 + 1, "high", "10 gives 3"})
				}
			}
			return finds(false, out...), core.AgentResult{OK: true}
		}
		return ruleOn(s.Prompt, func(id, line string) ruling {
			r := proofOf(s, id, "#!/bin/sh\nsleep 0.$(( $$ % 5 ))\n[ \"$(git ls-files half.sh)\" = half.sh ] && [ -z \"$(git status --porcelain half.sh)\" ] || exit 2\n"+halfTest, "BUG: half of 10 is 3")
			os.Chmod(filepath.Join(s.Dir, r.Files[0]), 0o755)
			r.Command = "./" + r.Files[0]
			return r
		}), core.AgentResult{OK: true}
	})
	id := w.hunt()
	if s := w.hub.wait(id, core.Found, core.Failed); s.Reason != fmt.Sprint(n, " bugs proven.") {
		for _, b := range w.hub.bugs(id) {
			t.Log(b.Title, b.State, b.Why)
		}
		t.Fatal(s)
	}
}

// A checker that breaks down says nothing about the finds: they wait until the hunt goes on.
func TestHuntCheckerBreaks(t *testing.T) {
	needFence(t)
	var works atomic.Bool
	w := huntWorld(t, func(s core.AgentSpec) (string, core.AgentResult) {
		if s.Mode == "readonly" {
			if strings.Contains(s.Prompt, areas[0].look) {
				return finds(false, find{"half is a third", "half.sh", 1, "high", "10 gives 3"}), core.AgentResult{OK: true}
			}
			return finds(false), core.AgentResult{OK: true}
		} else if !works.Load() {
			return "", core.AgentResult{Err: "the network is down", Kind: "crashed"}
		}
		return ruleOn(s.Prompt, func(id, _ string) ruling { return proofOf(s, id, halfTest, "BUG: half") }), core.AgentResult{OK: true}
	})
	id := w.hunt()
	if s := w.hub.wait(id, core.Found, core.Failed); !strings.Contains(s.Reason, "1 find is not checked yet. The checker could not finish: ") || !strings.Contains(s.Reason, "network is down") {
		t.Fatal(s)
	}
	if b := w.hub.bugs(id)["half is a third"]; b.State != core.BugNew {
		t.Error(b)
	}
	works.Store(true)
	w.hub.cmd("task.retry", id, nil)
	w.hub.until("it is checked", func() bool { return w.hub.state(id).Reason == "1 bug proven." })
}

// A hunt looks at what is on the remote now, not at what was fetched last.
func TestHuntLooksAtTheNewest(t *testing.T) {
	w, origin := hostedWorld(t)
	other := t.TempDir()
	sh(t, other, "git clone -q -b main "+origin+" c && cd c && git config user.name x && git config user.email x@x && echo new > newest.txt && git add -A && git commit -qm newest && git push -q origin HEAD:main")
	w.stop()
	var saw atomic.Bool
	w.agent.hunts = func(s core.AgentSpec) (string, core.AgentResult) {
		saw.Store(isThere(filepath.Join(s.Dir, "newest.txt")))
		return finds(false), core.AgentResult{OK: true}
	}
	w.start()
	if s := w.hub.wait(w.hunt(), core.Found, core.Failed); s.State != core.Found || !saw.Load() {
		t.Error(s, saw.Load())
	}
}

// The test of a repaired bug says nothing about the rest of the project.
func TestEvidenceIsNotAllTests(t *testing.T) {
	x := &core.Evidence{Command: "sh t.sh"}
	f := Facts{Head: "a", HeadHasBase: true, Untested: "tests/a.lua", Approval: &core.Approval{Head: "a"},
		Checks:  required(&Task{Spec: core.TaskSpec{Evidence: x}}, baseInfo{}),
		Results: []core.CheckResult{{Name: evidenceName, Command: x.Command, Head: "a", OK: true}}}
	if ok, why := Decide(f); ok || len(why) != 1 || why[0].Code != "no_checks" {
		t.Error(ok, why)
	}
}
