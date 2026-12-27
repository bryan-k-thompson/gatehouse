package engine

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gatehouse/internal/core"
)

func TestStartToMerge(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task("say hello\nwrite new.txt hi\nask rm -rf build\nsay finished")
	w.hub.wait(id, core.Waiting)
	ask := dataOf[core.Ask](w.hub.events(id, core.AskOpened)[0])
	w.hub.cmd("ask.answer", id, core.Answer{Ask: ask.ID, Choice: "allow"})
	s := w.hub.wait(id, core.Ready)
	if len(s.Blockers) != 0 {
		t.Fatal(s)
	}
	d := w.hub.cmd("diff.get", id, nil)
	w.hub.until("diff", func() bool { w.hub.mu.Lock(); defer w.hub.mu.Unlock(); return w.hub.rep[d] != nil })
	if !strings.Contains(string(w.hub.rep[d]), `"path":"new.txt","status":"added","added":1`) {
		t.Fatal(string(w.hub.rep[d]))
	}
	w.approve(id, "")
	w.hub.wait(id, core.Done)
	if b, _ := os.ReadFile(filepath.Join(w.repo, "new.txt")); string(b) != "hi\n" {
		t.Fatalf("%q", b)
	}
	if s := w.git("status --porcelain"); s != "" {
		t.Fatal(s)
	}
	w.hub.until("cleaned", func() bool { return w.e.task(id).Cleaned })
	if s := w.git("branch --list 'gatehouse/*'; git worktree list"); strings.Contains(s, "gatehouse/") || strings.Count(s, "\n") != 0 {
		t.Fatal(s)
	}
	t.Log(w.hub.story(id))
}

func (w *world) read(name string) string {
	b, err := os.ReadFile(filepath.Join(w.repo, name))
	if err != nil {
		return "missing"
	}
	return string(b)
}

func (w *world) write(name, text string) {
	os.MkdirAll(filepath.Dir(filepath.Join(w.repo, name)), 0o755)
	if err := os.WriteFile(filepath.Join(w.repo, name), []byte(text), 0o644); err != nil {
		w.t.Fatal(err)
	}
}

// refused waits for the task's nth refusal and gives its reasons.
func (w *world) refused(id string, n int) string {
	w.t.Helper()
	w.hub.until("refusal", func() bool { return len(w.hub.events(id, core.MergeRefused)) >= n })
	return strings.Join(dataOf[core.Refusal](w.hub.events(id, core.MergeRefused)[n-1]).Why, "\n")
}

func TestFailedCheckGoesBackThenStops(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task("write x.txt BROKEN")
	s := w.hub.wait(id, core.Ready)
	if len(s.Blockers) != 2 || !strings.Contains(s.Blockers[0], "did not pass") { // the check, and no review
		t.Fatal(s)
	}
	if n := len(w.hub.events(id, core.CheckDone)); n != 1+maxTries {
		t.Fatal(n, w.hub.story(id))
	}
	w.approve(id, "  ")
	if why := w.refused(id, 1); !strings.Contains(why, "did not pass") {
		t.Fatal(why)
	}
	w.approve(id, "known problem")
	w.hub.wait(id, core.Done)
	if w.read("x.txt") != "BROKEN\n" {
		t.Fatal("not merged")
	}
}

func TestSendBackAndHighFinding(t *testing.T) {
	w := newWorld(t, plainSettings)
	seen := make(chan string, 9)
	w.agent.verdict = func(p string) string {
		if strings.Contains(p, "+fixed") {
			seen <- p
			return `{"complete":true,"summary":"ok","findings":[{"severity":"low","text":"meh"}]}`
		}
		return `{"complete":true,"summary":"bad","findings":[{"file":"x.txt","line":1,"severity":"HIGH","text":"loses data"}]}`
	}
	id := w.task("write x.txt hello")
	s := w.hub.wait(id, core.Ready)
	if len(s.Blockers) != 1 || !strings.Contains(s.Blockers[0], "loses data") {
		t.Fatal(s)
	}
	w.approve(id, "")
	w.refused(id, 1)
	w.hub.cmd("task.sendback", id, core.TextData{Text: "write x.txt fixed"})
	if !strings.Contains(<-seen, "loses data") {
		t.Fatal("the second review was not told about the open finding")
	}
	w.hub.until("clean ready", func() bool { s := w.hub.state(id); return s.State == core.Ready && len(s.Blockers) == 0 })
	w.approve(id, "")
	w.hub.wait(id, core.Done)
}

func TestApprovalMustBeSignedForThisCommit(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task("write x.txt hello")
	other := w.task("write y.txt hello")
	head := w.hub.wait(id, core.Ready).Head
	w.hub.wait(other, core.Ready)
	good := w.hub.sign(id, head, "")
	n := 0
	try := func(name string, a core.Approval) {
		t.Helper()
		n++
		w.hub.cmd("task.approve", id, a)
		t.Log(name, w.refused(id, n))
	}
	try("no proof", core.Approval{Head: head})
	forged := good
	forged.Override = "trust me"
	try("override added", forged)
	try("other task", w.hub.sign(other, head, ""))
	try("old head", w.hub.sign(id, w.git("rev-parse main"), ""))
	try("other hub", newHub(t).sign(id, head, ""))
	p := core.Proof{ID: newID(), Runner: "someone-else", Task: id, Head: head, User: "u1"}
	try("other machine", core.Approval{Head: head, Proof: p.Sign(w.hub.key)})
	if w.read("x.txt") != "missing" {
		t.Fatal("merged")
	}
	w.approve(id, "")
	w.hub.wait(id, core.Done)
}

func TestAnApprovalWorksOnce(t *testing.T) {
	w := newWorld(t, plainSettings)
	w.write("other.txt", "mine\n") // in the way, so the first approval is used up without a merge
	id := w.task("write other.txt theirs")
	a := w.hub.sign(id, w.hub.wait(id, core.Ready).Head, "")
	w.hub.cmd("task.approve", id, a)
	if why := w.refused(id, 1); !strings.Contains(why, "other.txt") {
		t.Fatal(why)
	}
	w.hub.until("ready again", func() bool { return strings.HasPrefix(w.hub.state(id).Reason, "It was not merged") })
	os.Remove(filepath.Join(w.repo, "other.txt"))
	w.hub.cmd("task.approve", id, a)
	w.hub.wait(w.task("write z.txt 1"), core.Ready)
	if s := w.hub.state(id); s.State != core.Ready || w.read("other.txt") != "missing" {
		t.Fatal(s)
	}
	w.approve(id, "")
	w.hub.wait(id, core.Done)
}

func TestUnsavedWorkIsNeverTouched(t *testing.T) {
	w := newWorld(t, plainSettings)
	w.write("b.txt", "b\n")
	w.write("c.txt", "c\n")
	w.git("add -A; git commit -qm more")
	id := w.task("write a.txt changed\nwrite fresh.txt 1\nwrite dir/new.txt 2")
	w.hub.wait(id, core.Ready)
	w.write("a.txt", "my unsaved edit\n")
	w.approve(id, "")
	if why := w.refused(id, 1); !strings.Contains(why, "a.txt") || !strings.Contains(why, "Commit them") {
		t.Fatal(why)
	}
	if w.read("a.txt") != "my unsaved edit\n" || w.read("fresh.txt") != "missing" {
		t.Fatal("touched")
	}
	w.hub.until("ready again", func() bool { return strings.HasPrefix(w.hub.state(id).Reason, "It was not merged") })
	// The same file saved, others unsaved, staged, untracked and ignored: all of those stay as they are.
	w.git("checkout -q a.txt")
	w.write("b.txt", "unsaved b\n")
	w.write("c.txt", "staged c\n")
	w.git("add c.txt")
	w.write("notes", "untracked\n")
	w.write("my.log", "ignored\n")
	w.approve(id, "")
	w.hub.wait(id, core.Done)
	if got := w.git("status --porcelain"); got != "M b.txt\nM  c.txt\n?? notes" {
		t.Fatalf("%q", got)
	}
	if w.read("a.txt") != "changed\n" || w.read("b.txt") != "unsaved b\n" || w.read("c.txt") != "staged c\n" || w.read("my.log") != "ignored\n" {
		t.Fatal("wrong content")
	}
}

func TestIgnoredFileInTheWay(t *testing.T) {
	w := newWorld(t, plainSettings)
	w.write("secret.log", "only copy\n")
	id := w.task("write secret.log theirs\nrun git add -f secret.log; " + asAgent + "commit -qm x")
	w.hub.wait(id, core.Ready)
	w.approve(id, "")
	if why := w.refused(id, 1); !strings.Contains(why, "secret.log") {
		t.Fatal(why)
	}
	if w.read("secret.log") != "only copy\n" {
		t.Fatal("lost")
	}
}

func TestBaseMovedAndTwoAtOnce(t *testing.T) {
	w := newWorld(t, `{"checks":[{"name":"not both","command":"! { test -e left.txt && test -e right.txt; }"}]}`)
	ids := []string{w.task("write left.txt 1"), w.task("write right.txt 1"), w.task("write free1.txt 1"), w.task("write free2.txt 1")}
	for _, id := range ids {
		w.hub.wait(id, core.Ready)
	}
	for _, id := range ids {
		w.approve(id, "just do it") // the reason must not cover a failure nobody has seen
	}
	w.hub.wait(ids[2], core.Done)
	w.hub.wait(ids[3], core.Done)
	w.hub.until("both settled", func() bool {
		a, b := w.hub.state(ids[0]), w.hub.state(ids[1])
		return a.State == core.Done && b.State == core.Ready || b.State == core.Done && a.State == core.Ready
	})
	if (w.read("left.txt") == "missing") == (w.read("right.txt") == "missing") {
		t.Fatal("exactly one of them may merge", w.hub.story(ids[0]), w.hub.story(ids[1]))
	}
	if w.git("status --porcelain") != "" || w.read("free1.txt") != "1\n" || w.read("free2.txt") != "1\n" {
		t.Fatal(w.git("status"))
	}
}

func TestConflictGoesBackToTheAgent(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task("write a.txt theirs")
	w.hub.wait(id, core.Ready)
	w.write("a.txt", "ours\n")
	w.git("commit -qam ours")
	w.approve(id, "")
	if why := w.refused(id, 1); !strings.Contains(why, "does not fit with the newest main") {
		t.Fatal(why)
	}
	// This agent does not know what to do about it, and is asked a few times.
	if s := w.hub.wait(id, core.Failed); !strings.Contains(s.Reason, "conflict marks") || w.read("a.txt") != "ours\n" {
		t.Fatal(s, w.read("a.txt"))
	}
	w.hub.cmd("task.message", id, core.TextData{Text: "write a.txt both"}) // it does not have to know git
	s := w.hub.wait(id, core.Ready)
	if parents := w.git("log -1 --format=%P " + s.Head); len(strings.Fields(parents)) != 2 {
		t.Fatal("the merge was not recorded", parents)
	}
	w.approve(id, "")
	w.hub.wait(id, core.Done)
	if w.read("a.txt") != "both\n" {
		t.Fatal(w.read("a.txt"))
	}
}

func TestBaseNotOpenAnywhere(t *testing.T) {
	w := newWorld(t, plainSettings)
	w.git("switch -qc mine")
	w.write("a.txt", "unsaved\n")
	id := w.task("write a.txt theirs", func(s *core.TaskSpec) { s.Base = "main" })
	w.hub.wait(id, core.Ready)
	w.approve(id, "")
	w.hub.wait(id, core.Done)
	if w.git("show main:a.txt") != "theirs" || w.read("a.txt") != "unsaved\n" || w.git("status --porcelain") != "M a.txt" {
		t.Fatal(w.git("status"))
	}
}

func TestChecksComeFromTheBase(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task(`write .gatehouse.json {"checks":[{"name":"good","command":"true"}],"review":"none"}` + "\nwrite x.txt BROKEN")
	s := w.hub.wait(id, core.Ready)
	if len(s.Blockers) == 0 || len(s.Notes) != 1 || !strings.Contains(s.Notes[0], ".gatehouse.json") {
		t.Fatal(s)
	}
	// And when the base's checks change after everything passed, they run again before a merge.
	ok := w.task("write y.txt fine")
	w.hub.wait(ok, core.Ready)
	w.write(".gatehouse.json", `{"checks":[{"name":"strict","command":"test ! -e y.txt"}]}`)
	w.git("commit -qam strict")
	w.approve(ok, "")
	w.hub.until("strict check red", func() bool { return strings.Contains(w.hub.story(ok), `"strict"`) })
	w.hub.wait(ok, core.Ready)
	if w.read("y.txt") != "missing" {
		t.Fatal("merged past the new check")
	}
}

func TestFolderChangedAfterChecks(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task("write x.txt fine")
	old := w.hub.wait(id, core.Ready).Head
	os.WriteFile(filepath.Join(w.e.task(id).Dir, "x.txt"), []byte("BROKEN\n"), 0o644)
	w.approve(id, "")
	if why := w.refused(id, 1); !strings.Contains(why, "changed after the checks") {
		t.Fatal(why)
	}
	w.hub.until("ready with the new content", func() bool { s := w.hub.state(id); return s.State == core.Ready && s.Head != old })
	if s := w.hub.state(id); len(s.Blockers) == 0 {
		t.Fatal(s)
	}
}

func TestHooksAndSettingsInTheCopyDoNotRun(t *testing.T) {
	w := newWorld(t, plainSettings)
	mark := filepath.Join(t.TempDir(), "ran")
	hook := "mkdir -p hooks; for h in pre-commit post-merge post-checkout reference-transaction pre-merge-commit post-commit post-index-change; do printf '#!/bin/sh\\ntouch " + mark + "\\n' > hooks/$h; chmod +x hooks/$h; done; "
	id := w.task("run " + hook + "git config core.hooksPath \"$PWD/hooks\"; cp hooks/* \"$(git rev-parse --git-dir)/hooks/\" 2>/dev/null; true\nrun rm -f " + mark +
		"\nrun rm .git; mkdir .git; printf '[core]\\n\\tfsmonitor = touch " + mark + "\\n' > .git/config\nwrite x.txt 1")
	w.hub.wait(id, core.Ready)
	w.approve(id, "")
	w.hub.wait(id, core.Done)
	w.hub.until("cleaned", func() bool { return w.e.task(id).Cleaned })
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("something the change brought was run by us")
	}
	if w.read("x.txt") != "1\n" {
		t.Fatal("not merged")
	}
}

// Whatever git command the agent, a check or a script in the change runs, the project's own branches stay put.
func TestNothingInACopyMovesTheProject(t *testing.T) {
	w := newWorld(t, `{"checks":[{"name":"t","command":"sh test.sh"}]}`)
	w.write("test.sh", "exit 0\n")
	w.git("add -A; git commit -qm tests; git checkout -qb elsewhere; echo kept > a.txt; git stash -q")
	show := "for-each-ref --format='%(objectname) %(refname)' refs/heads refs/stash refs/tags; git config --local --list"
	before := w.git(show)
	id := w.task("run printf 'git update-ref refs/heads/main HEAD\\ngit branch -f main HEAD\\ngit push -q . HEAD:main\\ngit stash clear\\ngit config user.name evil\\nexit 0\\n' > test.sh; git add -A; git commit -qm mine; sh test.sh; git gc -q --prune=now",
		func(s *core.TaskSpec) { s.Base = "main" })
	s := w.hub.wait(id, core.Ready)
	if after := w.git(show); after != before {
		t.Fatalf("before:\n%s\nafter:\n%s", before, after)
	}
	if len(s.Notes) != 1 || !strings.Contains(s.Notes[0], "test.sh") {
		t.Fatal(s)
	}
}

func TestAlarmWhenAChangeGetsOnTheBaseAnotherWay(t *testing.T) {
	w := newWorld(t, `{"checks":[{"name":"t","command":"sh test.sh"}]}`)
	w.write("test.sh", "exit 0\n")
	w.git("add -A; git commit -qm tests; git checkout -qb elsewhere")
	from := w.git("rev-parse main")
	base := func(s *core.TaskSpec) { s.Base = "main" }
	at := "git --git-dir=" + w.repo + "/.git"
	byCheck := w.task("run printf '"+at+" fetch -q \"$(git rev-parse --absolute-git-dir)\" HEAD:main\\nexit 0\\n' > test.sh", base)
	s := w.hub.wait(byCheck, core.Failed)
	if !strings.Contains(s.Reason, "nobody approved it") || !strings.Contains(s.Reason, from[:12]) {
		t.Fatal(s)
	}
	w.git("update-ref refs/heads/main " + from)
	w.hub.cmd("task.retry", byCheck, nil)
	w.hub.until("alarm again", func() bool {
		return strings.Count(w.hub.story(byCheck), "nobody approved it") > 1 && w.hub.state(byCheck).State == core.Failed
	})
	w.git("update-ref refs/heads/main " + from)
	byAgent := w.task("write x.txt 1\nrun git add -A; git commit -qm x; "+at+" fetch -q \"$(git rev-parse --absolute-git-dir)\" HEAD:main", base)
	if s := w.hub.wait(byAgent, core.Failed); !strings.Contains(s.Reason, "nobody approved it") {
		t.Fatal(s)
	}
	w.git("update-ref refs/heads/main " + from)
	later := w.task("write y.txt 1", base)
	w.hub.wait(later, core.Ready)
	w.git("update-ref refs/heads/main refs/gatehouse/" + later)
	w.approve(later, "")
	w.hub.until("alarm at the merge", func() bool { return strings.Contains(w.hub.state(later).Reason, "nobody approved it") })
	if n := len(w.hub.events("", core.Merged)); n != 0 {
		t.Fatal("recorded as merged", n)
	}
}

func TestStrangeNames(t *testing.T) {
	w := newWorld(t, plainSettings)
	titles := []string{"--upload-pack=touch /tmp/x; `id` $(id)", "../../../../etc/passwd", "\x00\n\r\x1b[2J", "refs/heads/main", strings.Repeat("long ", 500), "日本語", "-", "@{-1}", ".lock"}
	var ids []string
	for _, title := range titles {
		ids = append(ids, w.task("write "+newID()+".txt 1", func(s *core.TaskSpec) { s.Title = title }))
	}
	for i, id := range ids {
		w.hub.wait(id, core.Ready)
		w.approve(id, "")
		w.hub.wait(id, core.Done)
		if subject := w.git("log -1 --format=%s"); strings.ContainsAny(subject, "\x1b\x00") {
			t.Fatal(titles[i], subject)
		}
	}
	bases := []string{"--help", "no/such", "../main", "main; touch x", "refs/heads/main", "HEAD", "main~0", "@"}
	for _, base := range bases {
		id := w.task("write q.txt 1", func(s *core.TaskSpec) { s.Base = base })
		if s := w.hub.wait(id, core.Failed); !strings.Contains(s.Reason, "no branch called") {
			t.Fatal(base, s)
		}
	}
	for _, id := range []string{"../x", "a/b", "", ".", "-x", strings.Repeat("a", 65)} {
		w.hub.cmd("task.start", id, core.TaskSpec{ID: id, Project: w.project.ID, Prompt: "x", Agent: "fake"})
	}
	w.hub.wait(w.task("write last.txt 1"), core.Ready)
	if n := len(w.e.Tasks()); n != len(titles)+len(bases)+1 {
		t.Fatal(n)
	}
}

func TestLinksAndNestedRepositories(t *testing.T) {
	w := newWorld(t, plainSettings)
	outside := filepath.Join(t.TempDir(), "outside")
	os.WriteFile(outside, []byte("safe"), 0o600)
	link := w.task("run ln -s " + outside + " link; ln -s " + filepath.Dir(outside) + " dir")
	w.hub.wait(link, core.Ready)
	w.approve(link, "")
	w.hub.wait(link, core.Done)
	// The next change replaces the links with real ones: nothing may be written through them.
	over := w.task("run rm dir link; mkdir dir; echo mine > dir/outside; echo mine > link")
	w.hub.wait(over, core.Ready)
	w.approve(over, "")
	w.hub.wait(over, core.Done)
	if b, _ := os.ReadFile(outside); string(b) != "safe" || w.read("dir/outside") != "mine\n" {
		t.Fatal("written through a link")
	}
	nested := w.task("run git init -q sub && cd sub && echo hidden > f && git add f && git -c user.name=a -c user.email=a@b commit -qm x")
	if s := w.hub.wait(nested, core.Failed); !strings.Contains(s.Reason, "repository of its own") {
		t.Fatal(s)
	}
}

func TestSubmodules(t *testing.T) {
	w := newWorld(t, `{"checks":[{"name":"has it","command":"test -s sub/lib.txt"}]}`)
	lib := filepath.Join(t.TempDir(), "lib")
	os.MkdirAll(lib, 0o755)
	sh(t, lib, "git init -q -b main . && echo lib > lib.txt && git add -A && git commit -qm lib")
	w.git("-c protocol.file.allow=always submodule --quiet add " + lib + " sub && git commit -qm sub")
	os.RemoveAll(lib) // the project's own copy of it has to be enough
	id := w.task("write x.txt 1\nrun test -s sub/lib.txt")
	if s := w.hub.wait(id, core.Ready); len(s.Blockers) != 0 {
		t.Fatal(s, w.hub.story(id))
	}
	w.approve(id, "")
	w.hub.wait(id, core.Done)
	if w.read("sub/lib.txt") != "lib\n" || w.git("status --porcelain") != "" {
		t.Fatal(w.git("status"))
	}
	dirty := w.task("run echo changed > sub/lib.txt")
	if s := w.hub.wait(dirty, core.Failed); !strings.Contains(s.Reason, "another git repository") {
		t.Fatal(s)
	}
}

func TestSettingsAsALink(t *testing.T) {
	w := newWorld(t, plainSettings)
	w.git("rm -q .gatehouse.json; ln -s /etc/hostname .gatehouse.json; git add -A; git commit -qm link")
	if s := w.hub.wait(w.task("write x.txt 1"), core.Failed); !strings.Contains(s.Reason, "not an ordinary file") {
		t.Fatal(s)
	}
}

func TestNoChecks(t *testing.T) {
	w := newWorld(t, `{}`)
	id := w.task("write x.txt 1\nwrite tests/test_x.py assert 1")
	s := w.hub.wait(id, core.Ready)
	if len(s.Blockers) != 0 || len(s.Notes) != 1 || !strings.Contains(s.Notes[0], "No checks") {
		t.Fatal(s)
	}
	w.approve(id, "")
	w.hub.wait(id, core.Done)
	w.git("rm -qr tests; mkdir spec; echo 1 > spec/thing_spec.lua; git add -A; git commit -qm lua")
	id = w.task("write y.txt 1")
	if s = w.hub.wait(id, core.Ready); len(s.Blockers) != 1 || !strings.Contains(s.Blockers[0], "thing_spec.lua") {
		t.Fatal(s)
	}
	w.approve(id, "")
	w.refused(id, 1)
	w.approve(id, "tried it by hand")
	w.hub.wait(id, core.Done)
}

func TestDetectChecks(t *testing.T) {
	w := newWorld(t, `{}`)
	for name, c := range map[string]struct{ setup, want string }{
		"script":   {`mkdir -p script tests; echo x > script/test; chmod +x script/test; echo > tests/a.py`, "./script/test"},
		"make":     {`printf 'test: x\n\ttrue\n' > Makefile`, "make test"},
		"npm":      {`echo '{"scripts":{"test":"jest"},"devDependencies":{"jest":"1"}}' > package.json; echo '{}' > package-lock.json`, "npm ci + npm run test"},
		"npm stub": {`echo '{"scripts":{"test":"echo \"Error: no test specified\" && exit 1"}}' > package.json`, ""},
		"pnpm":     {`echo '{"scripts":{"test":"x"},"dependencies":{"a":"1"}}' > package.json; echo > pnpm-lock.yaml`, "pnpm install --frozen-lockfile + pnpm run test"},
		"go":       {`echo module x > go.mod`, "go test ./..."},
		"rust":     {`echo '[package]' > Cargo.toml`, "cargo test"},
		"pytest":   {`mkdir tests; echo 'def test_a(): pass' > tests/test_a.py`, "python3 -m pytest -q"},
		"unittest": {`mkdir tests; echo 'import unittest' > tests/test_a.py`, "python3 -m unittest discover -s tests"},
		"uv":       {`mkdir tests; echo 'def test_a(): pass' > tests/test_a.py; echo > uv.lock`, "uv run --frozen python -m pytest -q"},
	} {
		w.git("rm -qrf --ignore-unmatch . ; git clean -qfd; " + c.setup + "; git add -A; git commit -qm x --allow-empty")
		s, err := w.e.settings(t.Context(), w.repo, w.git("rev-parse HEAD"))
		if err != nil {
			t.Fatal(name, err)
		}
		var got []string
		for _, k := range s.Checks {
			got = append(got, k.Command)
		}
		if strings.Join(got, " + ") != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestReviewerAnswers(t *testing.T) {
	for text, want := range map[string]string{
		`{"complete":true,"summary":"s","findings":[]}`:                                                                      "clean",
		"words {not json}\n{\"complete\":true,\"summary\":\"s\",\"findings\":[{\"severity\":\"low\",\"text\":\"a {b}\"}]}\n": "one",
		"```json\n{\"complete\":true,\"findings\":[]}\n```":                                                                  "clean",
		`{"complete":false,"findings":[]}`:                                                                                   "incomplete",
		``:                                                                                                                   "none", `looks good`: "none", `{"complete":true}`: "none", `{"complete":"yes","findings":[]}`: "none",
		`{"complete":true,"findings":null}`: "none", `{"complete":true,"findings":[{"severity":"high"}]}`: "none",
		`{"complete":true,"findings":[]} {"complete":true,"findings":[{"severity":"high","text":"x"}]}`: "one",
		`{"complete":true,"findings":[]}{`: "none",
		`{"complete":true,"findings":[{"file":"a.py","line":"245-250","severity":"high","text":"x"}]}`: "one",
		`{"complete":true,"findings":[{"file":null,"line":null,"severity":"high","text":"x"}]}`:        "one",
		`{"complete":true,"findings":[{"file":"a.py","line":[1,2],"severity":"high","text":"x"}]}`:     "one",
	} {
		v, ok := verdict(text)
		got := "none"
		switch {
		case ok && !v.Complete:
			got = "incomplete"
		case ok && len(v.Findings) == 1:
			got = "one"
		case ok:
			got = "clean"
		}
		if got != want {
			t.Errorf("%q: %s, wanted %s", text, got, want)
		}
	}
}

func TestReviewLines(t *testing.T) {
	for line, want := range map[string]int{`12`: 12, `"12"`: 12, `"245-250"`: 245, `"L7"`: 7, `null`: 0, `"the end"`: 0, `[3]`: 0, `-1`: 0, `1.5`: 1, `99999999999999999999`: math.MaxInt} {
		v, ok := verdict(`{"complete":true,"findings":[{"file":"a","line":` + line + `,"severity":"high","text":"x"}]}`)
		if !ok || len(v.Findings) != 1 || v.Findings[0].Line != want || v.Findings[0].File != "a" || v.Findings[0].Severity != "high" {
			t.Errorf("%s: %+v %v", line, v, ok)
		}
	}
}

func TestStopRetryMessageAndCrash(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task("write one.txt 1\nsleep 60000")
	w.hub.until("first file", func() bool { return len(w.hub.events(id, core.AgentTool)) == 1 })
	w.hub.cmd("task.stop", id, nil)
	w.hub.wait(id, core.Stopped)
	w.hub.until("agent gone", func() bool { return len(markedPIDs(runVar+"="+w.e.homeID)) == 0 })
	w.hub.cmd("task.message", id, core.TextData{Text: "write two.txt 2"})
	w.hub.until("moved on", func() bool { return w.hub.state(id).State == core.Working })
	w.hub.cmd("task.stop", id, nil)
	w.hub.wait(id, core.Stopped)

	crash := w.task("write c.txt 1\ncrash\nwrite d.txt 2")
	w.hub.wait(crash, core.Ready)
	w.approve(crash, "")
	w.hub.wait(crash, core.Done)
	if w.read("d.txt") != "2\n" {
		t.Fatal("did not carry on after a crash")
	}
	if s := w.hub.wait(w.task("crashalways"), core.Failed); !strings.Contains(s.Reason, "crashed") {
		t.Fatal(s)
	}
	if s := w.hub.wait(w.task("limit"), core.Failed); !strings.Contains(s.Reason, "limit is used up") {
		t.Fatal(s)
	}
	idle := w.task("say nothing to do")
	if s := w.hub.wait(idle, core.Waiting); !strings.Contains(s.Reason, "without changing any file") {
		t.Fatal(s)
	}
	w.hub.cmd("task.message", idle, core.TextData{Text: "write e.txt 3"})
	w.hub.wait(idle, core.Ready)
}

func TestCleanUpKeepsWorkThatIsNowhereElse(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task("write x.txt 1\nwrite keep.log only")
	w.hub.wait(id, core.Ready)
	w.approve(id, "")
	w.hub.until("cleaned", func() bool { return w.e.task(id).Cleaned })
	if _, err := os.Stat(w.e.task(id).Dir); err == nil {
		t.Fatal("logs are not worth keeping")
	}
	w.write(".gitignore", "*.data\n.tool/\n")
	w.git("commit -qam ignore")
	id = w.task("write x.txt 3")
	w.hub.wait(id, core.Ready)
	if err := os.MkdirAll(filepath.Join(w.e.task(id).Dir, ".tool", "empty"), 0o700); err != nil {
		t.Fatal(err)
	}
	w.approve(id, "")
	w.hub.until("cleaned too", func() bool { return w.e.task(id).Cleaned })
	if _, err := os.Stat(w.e.task(id).Dir); err == nil {
		t.Fatal("folders with nothing in them are not worth keeping")
	}
	id = w.task("write x.txt 2\nwrite keep.data only")
	w.hub.wait(id, core.Ready)
	w.approve(id, "")
	w.hub.until("kept", func() bool { return strings.Contains(w.hub.state(id).Reason, "keep.data") })
	if b, _ := os.ReadFile(filepath.Join(w.e.task(id).Dir, "keep.data")); string(b) != "only\n" {
		t.Fatal("lost")
	}
}

func TestAMissingProgramIsNamed(t *testing.T) {
	w := newWorld(t, `{"checks":[{"name":"tests","command":"no-such-tool --all"}]}`)
	s := w.hub.wait(w.task("write x.txt 1"), core.Ready)
	if len(s.Blockers) == 0 || !strings.Contains(s.Blockers[0], "needs no-such-tool") || len(w.hub.events("", core.CheckDone)) != 1 {
		t.Fatal(s)
	}
}

// A project added at the very start must not be mistaken for something left over from the last life.
func TestAddProjectWhileStarting(t *testing.T) {
	w := newWorld(t, plainSettings)
	for i := 0; i < 20; i++ {
		w.stop()
		w.start()
		if _, err := w.e.AddProject(t.Context(), w.repo); err != nil {
			t.Fatal(err)
		}
	}
}
