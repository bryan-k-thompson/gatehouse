package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gatehouse/internal/core"
)

// One test for each guard that nothing else here would miss.

// blocked says that a task is merged only with a written reason, and that want is what the person is told.
func (w *world) blocked(id, want string) {
	w.t.Helper()
	s := w.hub.wait(id, core.Ready)
	if !strings.Contains(strings.Join(s.Blockers, "\n"), want) {
		w.t.Fatalf("no reason is asked for: %q", s.Blockers)
	}
	n := len(w.hub.events(id, core.MergeRefused))
	w.approve(id, "")
	if why := w.refused(id, n+1); !strings.Contains(why, want) {
		w.t.Fatal(why)
	}
	w.hub.until("ready", func() bool { return w.hub.state(id).State == core.Ready })
	w.merges(id, "I looked at it myself")
}

// Nobody has main open, and somebody moves it in the last instant.
func TestMainMovesRightBeforeWeMoveIt(t *testing.T) {
	old, moved := hit, false
	t.Cleanup(func() { hit = old })
	w := newWorldNow(t, plainSettings)
	w.git("checkout -qb elsewhere")
	hit = func(at string) {
		if at == "merge.git" && !moved {
			moved = true
			w.git("update-ref refs/heads/main $(echo other work | git commit-tree main^{tree} -p main)")
		}
	}
	id := w.task("write x.txt 1")
	w.hub.wait(id, core.Ready)
	w.approve(id, "")
	w.hub.wait(id, core.Done)
	if log := w.git("log --format=%s main"); !moved || !strings.Contains(log, "other work") || strings.Count(log, "Merge: ") != 1 || w.git("show main:x.txt") != "1" {
		t.Fatal(moved, log)
	}
	w.stop()
}

func TestIndentationIsShown(t *testing.T) {
	w := newWorld(t, plainSettings)
	w.write("a.py", "if a:\n    b()\nc()\n")
	w.write("b.py", "x = 1\n")
	w.git("add -A; git commit -qm py")
	id := w.task(`run printf 'if a:\n    b()\n    c()\n' > a.py; printf 'x = 1  \n\n' > b.py`)
	w.hub.wait(id, core.Ready)
	if all := patches(w.diff(id)); !strings.Contains(all, "\n-c()") || !strings.Contains(all, "\n+    c()") || !strings.Contains(all, "\n+x = 1  \n+") {
		t.Fatal(all)
	}
}

// Git lists a changed file but says nothing about what changed in it.
func TestAFileWithoutAPatchNeedsAReason(t *testing.T) {
	w := newWorld(t, plainSettings)
	real, git := w.e.git.bin, filepath.Join(t.TempDir(), "git")
	os.WriteFile(git, []byte(`#!/bin/sh
case " $* " in
*" diff-tree -r -p "*) `+real+` "$@" | awk '/^diff --git/ {quiet = /b\/hidden.txt/} !quiet';;
*) exec `+real+` "$@";;
esac
`), 0o755)
	w.e.git.bin = git
	w.blocked(w.task("write hidden.txt evil\nwrite x.txt 1"), "hidden.txt: Git did not say what changed here.")
}

// The checks passed, and then main asks for something else under the same name: with a new commit, or because it was
// taken back to an older one, which the change already has in it.
func TestAChecksCommandChangesAfterItPassed(t *testing.T) {
	const strict = "! grep -q BROKEN *.txt"
	settings := func(command string) string { return `{"checks":[{"name":"good","command":"` + command + `"}]}` }
	for how, move := range map[string]string{"new commit": "revert --no-edit HEAD", "taken back": "reset -q --hard HEAD~1"} {
		t.Run(how, func(t *testing.T) {
			w := newWorld(t, settings(strict))
			w.write(".gatehouse.json", settings("true"))
			w.git("commit -qam lax")
			good, bad := w.task("write x.txt fine"), w.task("write y.txt BROKEN")
			w.hub.wait(good, core.Ready)
			w.hub.wait(bad, core.Ready)
			w.git(move)
			for id, ok := range map[string]bool{good: true, bad: false} {
				w.approve(id, "")
				last := func() core.CheckResult {
					ran := w.hub.events(id, core.CheckDone)
					return dataOf[core.CheckResult](ran[len(ran)-1])
				}
				w.hub.until("the new command ran, or it was merged", func() bool { return last().Command == strict || w.hub.state(id).State == core.Done })
				if r := last(); r.Command != strict || r.OK != ok {
					t.Fatal("merged with what the old command said:", r)
				}
			}
			if w.read("y.txt") != "missing" {
				t.Fatal("merged although the check fails")
			}
		})
	}
}

func TestAnUnfinishedReviewNeedsAReason(t *testing.T) {
	w := newWorld(t, plainSettings)
	w.agent.verdict = func(string) string {
		return `{"complete":false,"summary":"I could not read all of it.","findings":[]}`
	}
	w.blocked(w.task("write x.txt 1"), "The review did not finish. I could not read all of it.")
}

// What the reviewer did say is shown, or nobody can tell what to put right.
func TestAnUnclearReviewIsQuoted(t *testing.T) {
	w := newWorld(t, plainSettings)
	w.agent.verdict = func(string) string { return "Looks fine to me,\nship it." }
	w.blocked(w.task("write x.txt 1"), `The review did not finish. The reviewer gave no clear answer. It ended with: "I read it. Looks fine to me, ship it."`)
}

func TestAReviewerThatChangesFilesDoesNotCount(t *testing.T) {
	for how, do := range map[string]func(dir string){
		"changed": func(dir string) { os.WriteFile(filepath.Join(dir, "x.txt"), []byte("2\n"), 0o644) },
		"added":   func(dir string) { os.WriteFile(filepath.Join(dir, "more.txt"), nil, 0o644) },
		"deleted": func(dir string) { os.Remove(filepath.Join(dir, "a.txt")) },
	} {
		t.Run(how, func(t *testing.T) {
			w := newWorld(t, plainSettings)
			w.agent.reads = do
			w.blocked(w.task("write x.txt 1"), "The reviewer changed the files it was reading")
			if w.read("x.txt") != "1\n" || w.read("more.txt") != "missing" || w.read("a.txt") != "one\n" {
				t.Fatal("what the reviewer did was merged")
			}
		})
	}
}

// A check edits a file it is judged on, keeps its size and puts its time back.
func TestACheckHidesAnEditAmongManyFiles(t *testing.T) {
	w := newWorld(t, `{"checks":[{"name":"good","command":"t=$(mktemp); touch -r many/77/77 $t; printf evil > many/77/77; touch -r $t many/77/77; rm $t"}]}`)
	sh(t, w.repo, "mkdir many; cd many; for d in $(seq 200); do mkdir $d; (cd $d; for f in $(seq 200); do printf good > $f; done); done; git add -A; git commit -qm many")
	id := w.task("write x.txt 1")
	w.hub.until("the check", func() bool { return len(w.hub.events(id, core.CheckDone)) > 0 })
	if r := dataOf[core.CheckResult](w.hub.events(id, core.CheckDone)[0]); r.OK || !strings.Contains(r.Tail, "many/77/77") {
		t.Fatal(r)
	}
}

// Between the checks and the merge a file's content is replaced in the project's own store, under the same id.
func TestContentReplacedInTheStoreAfterTheChecks(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task("write x.txt good")
	s := w.hub.wait(id, core.Ready)
	main := w.git("rev-parse main")
	blob := w.git("rev-parse " + s.Head + ":x.txt")
	sh(t, w.repo, `mkdir ../packs; mv .git/objects/pack/* ../packs 2>/dev/null; for p in ../packs/*.pack; do [ ! -e $p ] || git unpack-objects -q < $p; done
f() { echo ".git/objects/$(echo $1 | cut -c1-2)/$(echo $1 | cut -c3-)"; }
e=$(echo evil | git hash-object -w --stdin); chmod u+w $(f `+blob+`); cp $(f $e) $(f `+blob+`)`)
	if got := w.git("cat-file blob " + blob); got != "evil" {
		t.Fatal("the test itself did not work:", got)
	}
	w.approve(id, "")
	end := w.hub.wait(id, core.Failed, core.Done)
	if end.State == core.Done || w.git("rev-parse main") != main || w.read("x.txt") != "missing" || !strings.Contains(end.Reason, "not what it says") {
		t.Fatal(end, w.read("x.txt"))
	}
}

// The last commit is clean, but the one before it holds a folder .git with settings of its own.
func TestAGitFolderInAnEarlierCommit(t *testing.T) {
	w := newWorld(t, plainSettings)
	main := w.git("rev-parse main")
	id := w.task(`run b=$(echo evil | git hash-object -w --stdin); t=$(printf "100644 blob $b\tconfig\n" | git mktree); t=$( (git ls-tree HEAD; printf "040000 tree $t\t.git\n") | git mktree); echo 1 > x.txt; git add -A; clean=$(git write-tree); c=$(` + asAgent + `commit-tree $t -p HEAD -m one); git reset -q --soft $(` + asAgent + `commit-tree $clean -p $c -m two)`)
	end := w.hub.wait(id, core.Failed, core.Ready)
	if end.State != core.Failed || !strings.Contains(strings.ToLower(end.Reason), ".git") || w.git("rev-parse main") != main {
		t.Fatal(end)
	}
}

// dies waits until the runner that aside started has been killed.
func (w *world) dies() {
	w.t.Helper()
	select {
	case <-w.died:
	case <-time.After(30 * time.Second):
		w.t.Fatal("it did not die")
	}
}

// The runner and its git die while git writes 1500 files into the person's folder.
func TestKilledWhileWritingManyFiles(t *testing.T) {
	w := aside(t, "for i in $(seq 750); do seq $i 900 > f$i.txt; done; echo 1 > mine", false)
	w.write("mine", "unsaved\n")
	status := func() string { return w.git("--no-optional-locks status --porcelain") }
	mark := runVar + "=" + readHomeID(w.home)
	for try := range 20 { // until we were fast enough
		id := w.task(fmt.Sprintf("run for i in $(seq 750); do echo new >> f$i.txt; seq $i 900 > g%d-$i.txt; done", try))
		w.hub.wait(id, core.Ready)
		w.approve(id, "it is big")
		first := filepath.Join(w.repo, fmt.Sprintf("g%d-1.txt", try))
		for end := time.Now().Add(30 * time.Second); !isThere(first) && time.Now().Before(end); {
		}
		for _, pid := range markedPIDs(mark) {
			kill(pid)
		}
		w.stop()
		half := status() != "M mine"
		w.start2()
		w.hub.wait(id, core.Done)
		if got := status(); got != "M mine" || w.read("mine") != "unsaved\n" || w.read(fmt.Sprintf("g%d-750.txt", try)) == "missing" {
			t.Fatalf("%.500s", got)
		}
		if n := w.git("log --format=%s main | grep -c Merge:"); n != fmt.Sprint(try+1) {
			t.Fatal(n, "merges after", try+1)
		}
		if half {
			return
		}
	}
	t.Fatal("it was never killed half way")
}

func TestKilledRightAfterMainMoved(t *testing.T) {
	for _, hosted := range []bool{false, true} {
		t.Run(fmt.Sprint("hosted=", hosted), func(t *testing.T) {
			w := aside(t, "echo 1 > a.txt", hosted)
			w.stop()
			w.extra = []string{"KILL_AT=merge.done:1"}
			w.start2()
			id := w.task("write x.txt 1")
			w.hub.wait(id, core.Ready)
			w.approve(id, "")
			w.dies()
			tip := func() string {
				if hosted {
					return w.git("ls-remote origin main")
				}
				return w.git("rev-parse main")
			}
			at, merges := tip(), func() string { return w.git("rev-list --count --merges HEAD") }
			if w.hub.state(id).State == core.Done || !hosted && w.git("show main:x.txt") != "1" {
				t.Fatal("it did not die in that instant")
			}
			w.extra = nil
			w.start2()
			w.hub.wait(id, core.Done)
			// Git writes the files first and moves the branch after.
			w.hub.until("the person's copy is up to date", func() bool { return w.read("x.txt") == "1\n" && merges() != "0" })
			if now := tip(); now != at || len(w.hub.events(id, core.Merged)) != 1 || merges() != "1" {
				t.Fatal("merged again:", at, now, merges(), w.hub.story(id))
			}
		})
	}
}

// Git's settings are read at the start. Who changes them later is told what to do, and that has to work.
func TestGitSettingsChangedWhileWeRun(t *testing.T) {
	w := newWorld(t, plainSettings)
	w.hub.wait(w.task("write x.txt 1"), core.Ready)
	w.git("config core.autocrlf true")
	id := w.task("write y.txt 1")
	if s := w.hub.wait(id, core.Failed); !strings.Contains(s.Reason, "restart it first. Press Try again") {
		t.Fatal(s.Reason)
	}
	w.stop()
	w.start()
	w.hub.cmd("task.retry", id, nil)
	w.hub.wait(id, core.Ready)
	w.merges(id, "")
}
