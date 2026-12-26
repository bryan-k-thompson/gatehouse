package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gatehouse/internal/core"
)

// aside puts a runner of its own, as a process, on a new project.
func aside(t *testing.T, prepare string, hosted bool, env ...string) (w *world) {
	if runtime.GOOS == "windows" {
		t.Skip("the test's own scripts need a Unix shell")
	}
	t.Parallel()
	w = &world{t: t, home: filepath.Join(t.TempDir(), "home"), repo: filepath.Join(t.TempDir(), "repo"), hub: newHub(t)}
	os.MkdirAll(w.repo, 0o755)
	if slices.Contains(env, "SMALL_DISK=1") {
		if out, err := exec.Command("mount", "-t", "tmpfs", "-o", "size=3m", "tmpfs", w.repo).CombinedOutput(); err != nil {
			t.Skipf("no small disk can be made here: %s", out)
		}
		t.Cleanup(func() { exec.Command("umount", w.repo).Run() })
	}
	w.write(".gatehouse.json", plainSettings)
	sh(t, w.repo, "git init -q -b main .; "+prepare+"; git add -A; git commit -qm first")
	if hosted {
		w.write(".gatehouse.json", `{"merge":"pull_request",`+plainSettings[1:])
		origin := filepath.Join(t.TempDir(), "origin.git")
		w.git("commit -qam hosted; git init -q --bare " + origin + "; git remote add origin " + origin + "; git push -q origin main; git fetch -q")
	}
	w.hub.on = func(ev core.Event) {
		if ev.Kind == core.ProjectAdded {
			w.project = dataOf[core.Project](ev)
		}
	}
	state := t.TempDir()
	w.start2 = func() {
		c := exec.Command(os.Args[0])
		c.Env = append(append(os.Environ(), "ENGINE_TEST_ROLE=engine", "E_HOME="+w.home, "E_HUB="+w.hub.URL, "E_REPO="+w.repo, "FAKE_STATE="+state, "GIT_CONFIG_GLOBAL=/dev/null"), append(env, w.extra...)...)
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		died := make(chan struct{})
		go func() { c.Wait(); close(died) }()
		w.died = died
		w.stop = func() { c.Process.Kill(); <-died }
	}
	w.start2()
	t.Cleanup(func() { w.stop() })
	w.hub.until("project", func() bool { w.hub.mu.Lock(); defer w.hub.mu.Unlock(); return w.project.ID != "" })
	return w
}

// Git alone is killed at some moment while it updates the person's folder, again and again. Gatehouse lives on.
func TestGitAloneDies(t *testing.T) {
	for n := range 6 {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			w := aside(t, "for i in $(seq 400); do seq $i 900 > f$i.txt; done; mkdir -p d/e; echo 1 > d/e/x; echo 1 > swap; echo 1 > gone; echo 1 > run.sh; echo 1 > mine; echo 1 > staged", false,
				"KILL_GIT=8", fmt.Sprint("KILL_GIT_AFTER=", []int{8000, 20000, 60000}[n%3]))
			id := w.task("run for i in $(seq 400); do echo new >> f$i.txt; echo $i > g$i.txt; done; rm -r d; echo 2 > d; rm swap; mkdir swap; echo 2 > swap/x; rm gone; chmod +x run.sh; ln -s f1.txt link")
			w.hub.wait(id, core.Ready)
			w.write("mine", "unsaved\n")
			w.write("staged", "staged\n")
			w.git("add staged")
			w.write("untracked", "mine\n")
			const dirty = "M mine\nM  staged\n?? untracked"
			for try := 1; ; try++ {
				w.hub.until("ready", func() bool { return w.hub.state(id).State == core.Ready })
				w.approve(id, "it is big")
				w.hub.until("an end", func() bool {
					return len(w.hub.events(id, core.MergeRefused)) == try || w.hub.state(id).State == core.Done
				})
				if got := w.git("--no-optional-locks status --porcelain"); got != dirty {
					t.Fatalf("after %d: %.600s\n%s", try, got, w.hub.story(id))
				}
				if _, err := os.Stat(filepath.Join(w.repo, ".git", "index.lock")); err == nil {
					t.Fatal("the lock is still there")
				}
				if w.hub.state(id).State == core.Done {
					break
				}
				if why := w.refused(id, try); !strings.Contains(why, "as it was") {
					t.Fatal(why)
				}
			}
			t.Log(len(w.hub.events(id, core.MergeRefused)), "deaths before it merged")
			if w.read("g7.txt") != "7\n" || w.read("mine") != "unsaved\n" || w.read("untracked") != "mine\n" || w.git("diff --cached --name-only") != "staged" {
				t.Error("wrong content")
			}
		})
	}
}

// Git fails part way by itself: the disk is full, or a file cannot be replaced.
func TestGitFailsPartWay(t *testing.T) {
	mount := func(t *testing.T, args ...string) {
		at := args[len(args)-1]
		if out, err := exec.Command("mount", args...).CombinedOutput(); err != nil {
			t.Skipf("cannot mount here: %s", out)
		}
		t.Cleanup(func() { exec.Command("umount", "-l", at).Run() })
	}
	full := func(t *testing.T) (w *world, open, id string) {
		w = newWorld(t, plainSettings)
		disk := t.TempDir()
		mount(t, "-t", "tmpfs", "-o", "size=4m", "none", disk)
		open = filepath.Join(disk, "open")
		w.git("checkout -qb elsewhere")
		w.git("--version; for i in $(seq 80); do yes $i | head -c 20000 > f$i.txt; done; for i in $(seq 9); do echo $i > gone$i.txt; done; git add -A; git commit -qm files; git branch -f main; git worktree add -q " + open + " main")
		os.WriteFile(filepath.Join(open, "mine"), []byte("mine\n"), 0o644)
		sh(t, open, "echo unsaved >> a.txt; echo 1 > staged; git add staged")
		id = w.task("run for i in $(seq 80); do yes $i | head -c 60000 > f$i.txt; echo $i > g$i.txt; done; rm gone*", func(s *core.TaskSpec) { s.Base = "main" })
		w.hub.wait(id, core.Ready)
		return w, open, id
	}
	const dirty = "M a.txt\nA  staged\n?? mine"
	status := func(t *testing.T, open string) string {
		return sh(t, open, "git --no-optional-locks status --porcelain")
	}
	more := func(t *testing.T, open string) {
		if out, err := exec.Command("mount", "-o", "remount,size=40m", filepath.Dir(open)).CombinedOutput(); err != nil {
			t.Fatal(string(out))
		}
	}
	t.Run("too little room is seen before", func(t *testing.T) {
		w, open, id := full(t)
		w.approve(id, "it is big")
		if why := w.refused(id, 1); !strings.Contains(why, "too little room") || !strings.Contains(why, "Nothing was touched") {
			t.Fatal(why)
		}
		if got := status(t, open); got != dirty {
			t.Fatalf("%.500s", got)
		}
		more(t, open)
		w.hub.until("ready", func() bool { return w.hub.state(id).State == core.Ready })
		w.merges(id, "it is big")
		if got := status(t, open); got != dirty {
			t.Fatalf("%.500s", got)
		}
	})
	t.Run("full disk", func(t *testing.T) {
		w, open, id := full(t)
		w.e.room = func(string) (int64, int64, bool) { return 0, 0, false } // it fills up only while git is at work
		for try := 1; try <= 2; try++ {
			w.approve(id, "it is big")
			if why := w.refused(id, try); !strings.Contains(why, "as it was") || !strings.Contains(why, "The disk may be full") {
				t.Fatal(why)
			}
			if got := status(t, open); got != dirty {
				t.Fatalf("%.500s", got)
			}
			w.hub.until("ready", func() bool { return w.hub.state(id).State == core.Ready })
		}
		more(t, open)
		w.merges(id, "it is big")
		if got := status(t, open); got != dirty {
			t.Fatalf("%.500s", got)
		}
	})
	t.Run("full disk that stays full", func(t *testing.T) {
		w, open, id := full(t)
		w.e.room = func(string) (int64, int64, bool) { return 0, 0, false }
		hog, stop := filepath.Join(filepath.Dir(open), "hog"), make(chan struct{})
		var wg sync.WaitGroup
		wg.Go(func() { // somebody else takes all the room there is, at once
			for {
				select {
				case <-stop:
					return
				default:
				}
				if st, err := os.Stat(filepath.Join(open, "g1.txt")); err == nil && st.Size() > 0 || w.hub.state(id).State == core.Merging {
					f, _ := os.OpenFile(hog, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
					for err := error(nil); err == nil; {
						_, err = f.Write(make([]byte, 4096))
					}
					f.Close()
				}
			}
		})
		w.approve(id, "it is big")
		why := w.refused(id, 1)
		if !strings.Contains(why, "still half changed") || !strings.Contains(why, "keeps trying") {
			close(stop)
			wg.Wait()
			t.Skip("the repair was faster than the other program: ", why)
		}
		w.hub.until("said", func() bool { return strings.Contains(w.hub.state(id).Reason, "keeps trying") })
		time.Sleep(3 * time.Second)
		close(stop)
		wg.Wait()
		os.Remove(hog)
		at := time.Now()
		w.hub.until("said that it is right again", func() bool { return strings.Contains(w.hub.state(id).Reason, "as it was again") })
		t.Log("put right after", time.Since(at))
		if got := status(t, open); got != dirty || strings.Contains(w.hub.state(id).Reason, "half changed") {
			t.Fatalf("%.500s", got)
		}
		more(t, open)
		w.merges(id, "it is big")
		if got := status(t, open); got != dirty {
			t.Fatalf("%.500s", got)
		}
	})
	t.Run("file held", func(t *testing.T) {
		w := newWorld(t, plainSettings)
		w.git("checkout -q main; for i in $(seq 9); do echo $i > f$i.txt; mkdir d$i; echo $i > d$i/x; done; git add -A; git commit -qm files")
		id := w.task("run for i in $(seq 9); do echo new > f$i.txt; echo new > d$i/x; echo new > d$i/y; done")
		w.hub.wait(id, core.Ready)
		held := filepath.Join(w.repo, "d7")
		if os.Getuid() == 0 {
			held = filepath.Join(w.repo, "d7", "x")
			mount(t, "--bind", held, held)
		} else {
			os.Chmod(held, 0o555)
			defer os.Chmod(held, 0o755)
		}
		w.approve(id, "")
		if why := w.refused(id, 1); !strings.Contains(why, "as it was") || !strings.Contains(why, "d7/x") {
			t.Fatal(why)
		}
		if got := w.git("--no-optional-locks status --porcelain"); got != "" {
			t.Fatal(got)
		}
		w.hub.until("ready", func() bool { return w.hub.state(id).State == core.Ready })
		if os.Getuid() == 0 {
			sh(t, "/", "umount "+held)
		} else {
			os.Chmod(held, 0o755)
		}
		w.merges(id, "")
		if got := w.git("status --porcelain"); got != "" {
			t.Fatal(got)
		}
	})
}

// halfMerged leaves the folder as a git that died in a merge of a task would, and gives the merge.
func (w *world) halfMerged() *Merge {
	w.git("checkout -q main; for i in 1 2 3 4 5; do echo old > f$i.txt; done; echo 1 > run.sh; echo 1 > tool; echo 1 > plain; chmod +x plain; git add -A; git commit -qm files")
	m := &Merge{Old: w.git("rev-parse HEAD"), Dir: w.repo, At: time.Now().Add(-time.Second)}
	w.git("checkout -q --detach; for i in 1 2 3 4 5; do echo new version > f$i.txt; echo new > g$i.txt; done; chmod +x run.sh; echo 2 > tool; chmod +x tool; chmod -x plain; git add -A; git commit -qm change")
	m.Commit = w.git("rev-parse HEAD")
	w.git("checkout -q main")
	w.write("f1.txt", "new version\n")
	w.write("f2.txt", "new ver")
	w.write("g1.txt", "new\n")
	os.Remove(filepath.Join(w.repo, "f3.txt"))
	for name, mode := range map[string]os.FileMode{"run.sh": 0o755, "tool": 0o755, "plain": 0o644} { // it had just set these
		os.Chmod(filepath.Join(w.repo, name), mode)
	}
	return m
}

// putRight holds the project's lock, as every caller in the runner does: it looks for folders to repair by itself too.
func (w *world) putRight(p core.Project, ref string, m *Merge, ended time.Time, done bool) error {
	l := w.e.repoLock(p)
	l.Lock()
	defer l.Unlock()
	return w.e.putRight(w.t.Context(), p, ref, m, ended, done)
}

// What cannot be put right at once is put right before the next try, and at the start. The person's files stay.
func TestFolderIsPutRightLater(t *testing.T) {
	for _, how := range []string{"next try", "start"} {
		t.Run(how, func(t *testing.T) {
			w := newWorld(t, plainSettings)
			m := w.halfMerged()
			id := w.task("write z.txt 1")
			w.hub.wait(id, core.Ready)
			lock := filepath.Join(w.repo, ".git", "index.lock")
			os.WriteFile(lock, nil, 0o644)
			long := time.Now().Add(-time.Hour) // it was there before: somebody else's
			os.Chtimes(lock, long, long)
			if err := w.putRight(w.project, "refs/heads/main", m, time.Now(), false); err == nil || !strings.Contains(err.Error(), "index.lock") {
				t.Fatal(err)
			}
			if w.read("f2.txt") != "new ver" {
				t.Fatal("touched while another git may be at work")
			}
			time.Sleep(20 * time.Millisecond)
			w.write("f4.txt", "my own edit\n")
			w.write("g2.txt", "ne") // like a file that was cut short, but written later, by the person
			w.approve(id, "")
			if why := w.refused(id, 1); !strings.Contains(why, "half changed") || !strings.Contains(why, "index.lock") {
				t.Fatal(why)
			}
			if _, err := os.Stat(lock); err != nil {
				t.Fatal("somebody else's lock was removed")
			}
			os.Remove(lock)
			w.hub.until("ready", func() bool { return w.hub.state(id).State == core.Ready })
			if how == "start" {
				w.stop()
				w.start()
				w.hub.until("mended", func() bool { return w.read("f1.txt") == "old\n" && w.e.metaValue(halfOf(w.project)) == "" })
			} else {
				w.merges(id, "")
			}
			if got := w.git("--no-optional-locks status --porcelain"); got != "M f4.txt\n?? g2.txt" || w.read("f4.txt") != "my own edit\n" || w.read("g2.txt") != "ne" || w.read("f2.txt") != "old\n" {
				t.Fatalf("%q", got)
			}
		})
	}
}

func TestLocksOfADeadGitOnly(t *testing.T) {
	w := newWorld(t, plainSettings)
	m := w.halfMerged()
	lock := filepath.Join(w.repo, ".git", "index.lock")
	os.WriteFile(lock, nil, 0o644)
	if err := w.putRight(w.project, "refs/heads/main", m, time.Now(), false); err != nil {
		t.Fatal(err)
	}
	if got := w.git("--no-optional-locks status --porcelain"); got != "" {
		t.Fatal(got)
	}
	if _, err := os.Stat(lock); err == nil {
		t.Fatal("our lock is still there")
	}
	m = &Merge{Old: m.Old, Commit: m.Commit, Dir: w.repo, At: time.Now()}
	w.write("f1.txt", "new version\n")
	ended := time.Now()
	time.Sleep(30 * time.Millisecond)
	os.WriteFile(lock, nil, 0o644) // made after our git had ended
	if err := w.putRight(w.project, "refs/heads/main", m, ended, false); err == nil {
		t.Fatal("it was taken for ours")
	}
	if _, err := os.Stat(lock); err != nil {
		t.Fatal("somebody else's lock was removed")
	}
}

// The hub can know that a task is ready before we have it in memory, and an approval can come at once.
func TestApprovedTheInstantItIsReady(t *testing.T) {
	w := aside(t, "echo 1 > a.txt", false, "SLOW_SAVE=1")
	w.hub.mu.Lock()
	on := w.hub.on
	w.hub.on = func(ev core.Event) {
		on(ev)
		if ev.Kind == core.TaskState && dataOf[core.StateChange](ev).State == core.Ready {
			w.hub.cmdLocked("task.approve", ev.Task, w.hub.sign(ev.Task, dataOf[core.StateChange](ev).Head, ""))
		}
	}
	w.hub.mu.Unlock()
	for i := range 3 {
		id := w.task(fmt.Sprintf("write x%d.txt 1", i))
		w.hub.until("an end", func() bool { return w.hub.state(id).State == core.Done || len(w.hub.events(id, core.MergeRefused)) > 0 })
		if len(w.hub.events(id, core.MergeRefused)) > 0 {
			t.Fatal(w.refused(id, 1))
		}
	}
}

// Every call of one kind that git makes while it updates the person's folder fails in turn, as on a full disk: only
// that one, or all from then on, also those of the gits that repair, until there is room again. For "disk" nothing is
// made up: another program fills a small disk right before each of git's writes, and keeps it full.
// ENGINE_STEPS=all takes every step, otherwise it is every fifth.
func TestEveryStepOfGitFails(t *testing.T) {
	if _, err := exec.LookPath("strace"); err != nil || exec.Command("strace", "-qq", "-o", "/dev/null", "-e", "inject=write:error=ENOSPC:when=9999", "true").Run() != nil {
		t.Skip("strace cannot be used here")
	}
	git, _ := exec.LookPath("git")
	for _, calls := range []string{"write", "openat", "unlink,rmdir,rename", "mkdir,chmod,symlink,ftruncate,fsync", "disk"} {
		for _, held := range []bool{false, true} {
			if calls == "disk" && !held {
				continue
			}
			for _, hosted := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s held=%v hosted=%v", calls, held, hosted), func(t *testing.T) { everyStep(t, git, calls, held, hosted) })
			}
		}
	}
}

func everyStep(t *testing.T, git, calls string, held, hosted bool) {
	ctl := t.TempDir()
	at := func(name string) string { return filepath.Join(ctl, name) }
	write := func(name, text string) { os.WriteFile(at(name), []byte(text), 0o755) }
	plus := map[bool]string{true: "+"}[held]
	disk, env := calls == "disk", []string{"PATH=" + ctl + ":" + os.Getenv("PATH")}
	if disk {
		env, plus = append(env, "SMALL_DISK=1"), "disk"
	}
	write("git", `#!/bin/sh
c=`+ctl+` g=`+git+`
broken() { w=$1; shift; exec strace -f -qq -o $c/trace -e trace=`+calls+` -e inject=`+calls+`:error=ENOSPC:when=$w $g "$@"; }
fill() { cat /dev/zero >> "$(cat $c/disk)/.git/fill" 2>/dev/null; }
case "`+plus+` $* " in
disk*" --ff-only "*)
	read n < $c/n; : > $c/trace
	if [ $n = 1 ]; then echo stopped by > $c/trace; fill; exec $g "$@"; fi
	strace -f -qq -o $c/trace -e trace=write -e inject=write:signal=SIGSTOP:when=$((n-1)) $g "$@" & p=$!
	while kill -0 $p 2>/dev/null; do
		if grep -q "stopped by SIGSTOP" $c/trace; then fill; kill -CONT $(cat /proc/$p/task/$p/children); break; fi
		sleep 0.01
	done
	wait $p; exit $?;;
disk*" --filters"*|disk*" --index-info "*) [ ! -f "$(cat $c/disk)/.git/fill" ] || fill;;
*" --ff-only "*) read n < $c/n; [ -z "`+plus+`" ] || touch $c/full; broken $n`+plus+` "$@";;
*" --filters"*|*" --index-info "*) [ -f $c/full ] && broken 1+ "$@";;
esac
exec $g "$@"
`)
	w := aside(t, "for i in $(seq 9); do echo $i > f$i.txt; done; mkdir -p d/e; echo 1 > d/e/x; echo 1 > swap; echo 1 > run.sh; echo 1 > mine; echo 1 > staged; echo 1 > away",
		hosted, env...)
	write("disk", w.repo)
	stride := 5
	if os.Getenv("ENGINE_STEPS") == "all" {
		stride = 1
	}
	w.write("mine", "unsaved\n")
	w.write("staged", "staged\n")
	w.git("add staged; rm away f9.txt") // f9.txt is in some of the changes too
	w.write("untracked", "mine\n")
	const dirty = "D away\n D f9.txt\n M mine\nM  staged\n?? untracked"
	id, last, failed, said := "", 6, 0, 0
	for n := 1; ; n += stride {
		if id == "" {
			job := fmt.Sprintf("run for i in $(seq %d); do echo %d >> f$i.txt; echo $i > g%d-$i.txt; done; rm -f g%d-*; ", last, n, n, n-stride)
			job += "if [ -d d ]; then rm -r d swap; echo 2 > d; mkdir swap; echo 2 > swap/x; chmod +x run.sh; ln -s f1.txt link; echo 'f[1-6].txt eol=crlf' > .gitattributes; else rm -r d swap link .gitattributes; mkdir -p d/e; echo 1 > d/e/x; echo 1 > swap; chmod -x run.sh; fi"
			id = w.task(job)
		}
		w.hub.until("ready", func() bool { return w.hub.state(id).State == core.Ready })
		write("n", fmt.Sprintln(n))
		os.Remove(at("trace"))
		refused := len(w.hub.events(id, core.MergeRefused))
		w.approve(id, "")
		w.hub.until("an end", func() bool {
			return len(w.hub.events(id, core.MergeRefused)) > refused || w.hub.state(id).State == core.Done
		})
		merged := w.hub.state(id).State == core.Done
		if merged {
			w.hub.until("cleaned up", func() bool { return !strings.Contains(w.git("for-each-ref"), "refs/gatehouse/"+id) })
		}
		why := w.hub.state(id).Reason
		if !merged {
			failed++
			if why = w.refused(id, refused+1); strings.Contains(why, "busy") || !strings.Contains(why, "as it was") && !strings.Contains(why, "keeps trying") {
				t.Fatalf("%d: %s", n, why)
			}
		}
		os.Remove(at("full"))
		os.Remove(filepath.Join(w.repo, ".git", "fill"))
		if strings.Contains(why, "keeps trying") {
			said++
			w.hub.until("right again", func() bool { return regexp.MustCompile(`(as it was|right) again`).MatchString(w.hub.state(id).Reason) })
		}
		if _, err := os.Stat(filepath.Join(w.repo, ".git", "index.lock")); err == nil {
			t.Fatal(n, "the lock is still there")
		}
		trace, _ := os.ReadFile(at("trace"))
		if got := w.git("--no-optional-locks status --porcelain"); got != dirty {
			t.Fatalf("after %d, merged %v (%s):\n%.900s\nf9: %q in HEAD: %s\n%s", n, merged, why, got, w.read("f9.txt"), sh(t, w.repo, "git ls-tree HEAD f9.txt; git log --oneline --stat -3"), trace)
		}
		clone := filepath.Join(t.TempDir(), "clone")
		sh(t, w.repo, "git clone -q . "+clone)
		sum := "sha1sum {}"
		if calls == "openat" { // when git cannot open .gitattributes it goes on without, and calls that unchanged
			sum = `sh -c "tr -d '\r' < {} | sha1sum"`
		}
		all := func(dir string) string {
			return sh(t, dir, `find . \( -name .git -o -name mine -o -name staged -o -name away -o -name untracked -o -name f9.txt \) -prune -o -type l -printf '%p %l\n' -o -type f -printf '%p %m ' -exec `+sum+` \; | sed 's# [ *].*$##' | sort`)
		}
		if got, want := all(w.repo), all(clone); got != want {
			t.Fatalf("after %d, merged %v (%s):\n%s\nits commit has:\n%s\n%s", n, merged, why, got, want, trace)
		}
		os.RemoveAll(clone)
		if hosted {
			w.git("pull -q --ff-only origin main") // it can only have stayed behind
		}
		if merged {
			id = ""
		}
		if !strings.Contains(string(trace), "INJECTED") && !strings.Contains(string(trace), "stopped by") {
			t.Log((n-1)/stride, "steps;", failed, "refusals;", said, "times it was not right at once")
			return
		}
	}
}

// Folders that never look like the commit they are on, because the person set git up that way, are not half changed.
func TestFoldersThatDifferOnPurpose(t *testing.T) {
	for _, hosted := range []bool{false, true} {
		for name, how := range map[string]string{
			"sparse":   "sparse-checkout init --cone && git sparse-checkout set in",
			"no modes": "config core.fileMode false; chmod 755 in/b.txt out/b.txt; chmod 644 in/run.sh",
			"no links": "config core.symlinks false",
		} {
			t.Run(fmt.Sprint(name, " hosted=", hosted), func(t *testing.T) {
				w := aside(t, "mkdir in out; for d in in out; do echo 1 > $d/a.txt; echo 1 > $d/b.txt; echo 1 > $d/run.sh; echo 1 > $d/x; chmod 755 $d/x; ln -s a.txt $d/link; done", hosted)
				w.git(how)
				before := w.git("status --porcelain")
				had := w.git("ls-files -t | grep ^S | wc -l; find . -path ./.git -prune -o -name '*' -print | sort")
				id := w.task("run for d in in out; do echo 2 >> $d/a.txt; echo 2 >> $d/b.txt; chmod 755 $d/a.txt $d/run.sh; chmod 644 $d/x; ln -sf b.txt $d/link; done")
				w.hub.wait(id, core.Ready)
				w.approve(id, "")
				w.hub.wait(id, core.Done)
				w.hub.until("cleaned up", func() bool { return !strings.Contains(w.git("for-each-ref"), "refs/gatehouse/"+id) })
				if why := w.hub.state(id).Reason; why != "Merged into main." {
					t.Fatal(why)
				}
				if got := w.git("status --porcelain"); got != before || w.read("in/a.txt") != "1\n2\n" {
					t.Fatalf("%q, before %q", got, before)
				}
				if now := w.git("ls-files -t | grep ^S | wc -l; find . -path ./.git -prune -o -name '*' -print | sort"); now != had {
					t.Fatalf("files came or went:\n%s\nbefore:\n%s", now, had)
				}
			})
		}
	}
}

// A folder in which git writes files other than they are committed ends up as after a plain git merge, and is then
// left alone: nothing is written again, and what the person does with those files stays.
func TestAsPlainGitLeavesIt(t *testing.T) {
	attributes := func(a string) string {
		return fmt.Sprintf(`; git add -A; git commit -qm one; echo "*.txt %s" > .gitattributes; git add .gitattributes; git commit -qm two; rm *.txt; git checkout -- .`, a)
	}
	const more = `printf 'three\r\n' >> crlf.txt; echo three >> lf.txt; printf 'new\r\n' > new-crlf.txt; echo new > new-lf.txt; rm gone.txt`
	store := t.TempDir()
	filters := func(clean, smudge string) string {
		return "git config filter.f.clean '" + clean + "'; git config filter.f.smudge '" + smudge + "'"
	}
	lfs := filters("f="+store+"/$$; cat > $f; h=$(git hash-object --no-filters $f); mv $f "+store+"/$h; echo ptr $h", `read p h; if [ "$p" = ptr ]; then cat `+store+"/$h; else echo $p $h; cat; fi")
	for name, c := range map[string]struct{ before, job, ready string }{
		"text arrives":    {"true", more + attributes("text"), ""},
		"text there":      {`git add -A; git commit -qm raw; echo "*.txt text" > .gitattributes; git add .gitattributes; git commit -qm settings; echo 2 > other`, "echo 3 >> crlf.txt; echo 3 >> lf.txt", ""},
		"autocrlf true":   {"true", more, "git config core.autocrlf true"},
		"autocrlf input":  {"true", more, "git config core.autocrlf input"},
		"eol=crlf":        {"true", more + attributes("text eol=crlf"), ""},
		"ident":           {"true", more + `; echo '$Id$' >> lf.txt` + attributes("ident"), ""},
		"UTF-16":          {"true", more + attributes("text working-tree-encoding=UTF-16"), ""},
		"like LFS":        {"true", more + attributes("filter=f"), lfs},
		"LFS all along":   {lfs + `; echo "*.txt filter=f" > .gitattributes; git add --renormalize .`, more, ""},
		"unstable clean":  {"true", more + attributes("filter=f"), filters("cat; date +%N", "cat")},
		"unstable smudge": {"true", more + attributes("filter=f"), filters("cat", "cat; date +%N")},
		"unstable both":   {"true", more + attributes("filter=f"), filters("cat; date +%N", "cat; date +%N")},
		"failing":         {"true", more + attributes("filter=f"), filters("false", "false")},
		"required fails":  {"true", more + attributes("filter=f"), filters("false", "false") + "; git config filter.f.required true"},
	} {
		for _, hosted := range []bool{false, true} {
			t.Run(fmt.Sprint(name, " hosted=", hosted), func(t *testing.T) {
				w := aside(t, `printf 'one\r\ntwo\r\n' > crlf.txt; printf 'one\ntwo\n' > lf.txt; printf 'one\r\n' > gone.txt; echo 1 > other; `+c.before, hosted)
				id := w.task("run git config user.name a; git config user.email a@example.com; " + c.job)
				w.hub.wait(id, core.Ready)
				sh(t, w.repo, c.ready)
				look := func(dir string) string {
					// Whether git calls such a file changed, and how often it runs a filter that fails, depends on the time.
					got := sh(t, dir, `git --no-optional-locks status --porcelain 2>/dev/null | grep -v '^ *M .*txt'; for f in $(ls -A | grep -v '^.git$'); do echo $f $(stat -c %a $f) $(od -An -v -tx1 $f | tr -d '\n'); done`)
					if strings.HasPrefix(name, "unstable") {
						got = regexp.MustCompile(`( 3[0-9]){9} 0a`).ReplaceAllString(got, " NUMBER")
					}
					return got
				}
				plain := filepath.Join(t.TempDir(), "plain")
				head := w.hub.state(id).Head
				sh(t, w.repo, "cp -a . "+plain+"; cd "+plain+"; git --no-optional-locks status >/dev/null; git fetch -q "+w.repo+" '+refs/*:refs/theirs/*'")
				before := look(w.repo)
				out, err := exec.Command("sh", "-c", "cd "+plain+"; git merge -q --ff-only "+head).CombinedOutput()
				w.approve(id, "it is fine")
				if err != nil && !hosted {
					w.refused(id, 1)
					if got := look(w.repo); got != before {
						t.Fatalf("not as before:\n%s\nbefore:\n%s", got, before)
					}
					t.Logf("refused, as by plain git: %s", out)
					return
				}
				w.hub.wait(id, core.Done)
				w.hub.until("cleaned up", func() bool { return !strings.Contains(w.git("for-each-ref"), "refs/gatehouse/"+id) })
				if why := w.hub.state(id).Reason; why != "Merged into main." {
					t.Fatal(why)
				}
				want := before
				if err == nil {
					want = look(plain)
				}
				if got := look(w.repo); got != want {
					t.Fatalf("our merge:\n%s\nplain git (%s):\n%s", got, out, want)
				}
				times := func() string { return sh(t, w.repo, "stat -c '%n %i %Y %Z' $(ls -A | grep -v '^.git$')") }
				was := times()
				time.Sleep(5 * time.Second)
				if now := times(); now != was {
					t.Fatalf("written again:\n%s\nbefore:\n%s", now, was)
				}
				if err != nil || c.ready != "" { // the gate takes no more work once such a setting is changed under it
					return
				}
				sh(t, w.repo, "rm crlf.txt; echo mine > lf.txt")
				next := w.task("run echo 5 > other")
				w.hub.wait(next, core.Ready)
				w.approve(next, "")
				w.hub.wait(next, core.Done)
				time.Sleep(3 * time.Second)
				if w.read("crlf.txt") != "missing" || w.read("lf.txt") != "mine\n" {
					t.Fatal("what the person did afterwards was undone")
				}
			})
		}
	}
}

// While a repair waits for room, the person goes on working with the files it is about.
func TestThePersonWorksDuringARepair(t *testing.T) {
	ctl := t.TempDir()
	git, _ := exec.LookPath("git")
	full := filepath.Join(ctl, "full")
	os.WriteFile(full, nil, 0o644)
	// The merge stops half way, and nothing can be repaired as long as there is the file full.
	os.WriteFile(filepath.Join(ctl, "git"), []byte(`#!/bin/sh
case " $* " in
*" --ff-only "*) if [ -f `+full+` ]; then cd "$2" 2>/dev/null || cd "$(echo "$*" | sed 's/.*-C \([^ ]*\).*/\1/')"; rm a.txt b.txt c.txt; printf new > d.txt; echo "error: unable to write file" >&2; exit 1; fi;;
*" --filters"*) [ ! -f `+full+` ] || exit 1;;
esac
exec `+git+` "$@"
`), 0o755)
	w := aside(t, "for f in a b c d e; do echo old > $f.txt; done", false, "PATH="+ctl+":"+os.Getenv("PATH"))
	id := w.task("run for f in a b c d e; do printf 'new\\nlines\\n' > $f.txt; done")
	w.hub.wait(id, core.Ready)
	w.approve(id, "")
	if why := w.refused(id, 1); !strings.Contains(why, "keeps trying") {
		t.Fatal(why)
	}
	w.write("a.txt", "written by hand\n")
	w.write("e.txt", "")
	w.write("d.txt", "mine too\n") // the merge had left this one cut short
	saved := make(chan string)
	go func() { // an editor that empties the file and then writes it, again and again
		n := 0
		for end := time.Now().Add(6 * time.Second); time.Now().Before(end); n++ {
			os.WriteFile(filepath.Join(w.repo, "b.txt"), []byte(fmt.Sprintln("save", n)), 0o644)
			if got := w.read("b.txt"); got != fmt.Sprintln("save", n) {
				saved <- fmt.Sprintf("save %d was lost: %q", n, got)
				return
			}
		}
		saved <- ""
	}()
	time.Sleep(time.Second)
	os.Remove(full)
	if lost := <-saved; lost != "" {
		t.Fatal(lost)
	}
	w.hub.until("right again", func() bool { return strings.Contains(w.hub.state(id).Reason, "as it was again") })
	if a, c, d, e := w.read("a.txt"), w.read("c.txt"), w.read("d.txt"), w.read("e.txt"); a != "written by hand\n" || c != "old\n" || d != "mine too\n" || e != "" {
		t.Fatalf("%q %q %q %q", a, c, d, e)
	}
	os.Remove(filepath.Join(w.repo, "c.txt")) // that one had been put back already
	time.Sleep(5 * time.Second)
	if w.read("c.txt") != "missing" {
		t.Fatal("a file came back")
	}
}

// Whatever the person does to a file between any two steps of a repair stays, also when we are killed right there.
func TestARepairNeverTakesThePersonsWork(t *testing.T) {
	names := []string{"f1.txt", "f2.txt", "f3.txt", "f4.txt", "f5.txt", "g1.txt", "g2.txt", "run.sh", "tool", "plain"}
	const words = "my own words\n"
	acts := map[string]func(full string) (now string, done bool){
		"save": func(full string) (string, bool) { return words, os.WriteFile(full, []byte(words), 0o644) == nil },
		"save by rename": func(full string) (string, bool) {
			os.WriteFile(full+"~", []byte(words), 0o644)
			return words, os.Rename(full+"~", full) == nil
		},
		"empty":  func(full string) (string, bool) { return "", os.WriteFile(full, nil, 0o644) == nil },
		"cut":    func(full string) (string, bool) { return "ne", os.WriteFile(full, []byte("ne"), 0o644) == nil }, // a true beginning of "new"
		"delete": func(full string) (string, bool) { return "missing", os.Remove(full) == nil },
		"create": func(full string) (string, bool) {
			f, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
			if err != nil {
				return "", false
			}
			f.WriteString(words)
			return words, f.Close() == nil
		},
		"save into the open file": nil,
	}
	type died struct{}
	old := hit
	t.Cleanup(func() { hit = old })
	w := newWorldNow(t, plainSettings)
	id := w.task("write other.txt 1")
	w.hub.wait(id, core.Ready)
	l := w.e.repoLock(w.project) // so that the runner itself keeps away
	l.Lock()
	defer l.Unlock()
	root := w.git("rev-parse HEAD")
	steps := 0
	for act, do := range acts {
		for _, step := range []string{"merge.look", "merge.repair", "merge.moved", "merge.kept", "merge.placed", "off"} {
			for _, death := range []string{"", "there", "at the next step"} {
				for n := 1; ; n++ {
					hit = func(string) {}
					w.git("checkout -qf main; git reset -q --hard " + root + "; git clean -fdq")
					os.RemoveAll(filepath.Join(w.home, "kept"))
					m := w.halfMerged()
					m.Task = id
					open := map[string]*os.File{}
					for _, name := range names {
						if f, err := os.OpenFile(filepath.Join(w.repo, name), os.O_RDWR, 0); err == nil {
							open[name] = f
						}
					}
					want := map[string]string{}
					seen, acted := 0, false
					if step == "off" && (do == nil || n > 1 || death == "at the next step") {
						steps++
						break
					}
					works := func() {
						for _, name := range names {
							if do == nil { // only the file that is aside just now: the others are gone or not begun
								if _, err := os.Lstat(w.e.beside(m, name, "old")); err == nil && open[name] != nil {
									open[name].Truncate(0)
									open[name].WriteAt([]byte(words), 0)
									want[name] = words
								}
							} else if now, ok := do(filepath.Join(w.repo, name)); ok {
								want[name] = now
							}
						}
					}
					hit = func(at string) {
						if !strings.HasPrefix(at, "merge.") {
							return
						}
						if acted && death == "at the next step" {
							panic(died{})
						}
						if step == "off" { // we die at the first moved file, and he works on before we are back
							if at == "merge.moved" {
								panic(died{})
							}
							return
						}
						if at != step {
							return
						}
						if seen++; seen != n {
							return
						}
						acted = true
						works()
						if death == "there" {
							panic(died{})
						}
					}
					ended := m.At.Add(time.Second - time.Millisecond)
					if step == "off" && death == "" { // we died together with that git
						works()
						ended = time.Now()
						hit = func(string) {}
					}
					again := func() (killed bool) {
						defer func() {
							if r := recover(); r != nil {
								if _, ok := r.(died); !ok {
									panic(r)
								}
								killed = true
							}
						}()
						if err := w.e.putRight(t.Context(), w.project, "refs/heads/main", m, ended, false); err != nil {
							t.Fatal(err)
						}
						return false
					}
					if again() {
						hit = func(string) {}
						if step == "off" {
							works()
						}
						w.e.born = time.Now()
						again()
					}
					hit = func(string) {}
					if _, err := w.e.mendFolder(t.Context(), w.project); err != nil {
						t.Fatal(err)
					}
					for name, now := range want {
						if now == "missing" && (death != "" || step == "merge.look" || step == "off") {
							continue // that can also be a file the disk never got; it comes back as committed
						}
						kept, may := "", now == "" || now == "ne" || do == nil && step == "merge.placed"
						found, _ := filepath.Glob(filepath.Join(w.home, "kept", "*", "*", name))
						for _, f := range found {
							b, _ := os.ReadFile(f)
							kept += string(b) + "|"
							if may && string(b) == now {
								kept = now
								break
							}
						}
						if may && kept == now && len(found) > 0 && strings.Contains(w.e.task(id).withKept(""), filepath.Dir(filepath.Dir(found[0]))) &&
							strings.Contains(string(contentOf(filepath.Join(found[0], "../..", keptList))), name) {
							continue // nobody can tell who cut it short, so it is kept, and named
						}
						if got := w.read(name); got != now {
							t.Fatalf("%s at %s %d, killed %q: %s is %q, not %q\n%s", act, step, n, death, name, got, now, sh(t, w.repo, "ls -la"))
						}
					}
					if left := sh(t, w.repo, "find . -name '.gatehouse-*' -o -name '*~'"); left != "" {
						t.Fatalf("%s at %s %d, killed %q: left behind: %s", act, step, n, death, left)
					}
					for _, f := range open {
						f.Close()
					}
					if steps++; !acted {
						break
					}
				}
			}
		}
	}
	t.Log(steps, "moments")
}

// A file that git writes in another way than it was there before is not called changed after the repair, or no later
// change to it could be merged.
func TestGitKnowsAFileThatWasPutRight(t *testing.T) {
	for name, settings := range map[string]string{
		"autocrlf":    "git config core.autocrlf true",
		"attributes":  "echo '*.txt eol=crlf' >> .git/info/attributes",
		"smudge":      "git config filter.f.clean 'grep -v extra'; git config filter.f.smudge 'cat; echo extra'; echo '*.txt filter=f' >> .git/info/attributes",
		"same bytes":  "echo '*.txt text eol=crlf' >> .git/info/attributes",
		"no settings": "true",
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, plainSettings)
			m := w.halfMerged()
			m.Task = w.task("write other.txt 1")
			w.hub.wait(m.Task, core.Ready)
			if name == "same bytes" { // what the new version has is also how git would write the old one here
				sh(t, w.repo, "git reset -q --hard; git clean -fdq; printf 'old\r\n' > f4.txt; git add f4.txt; "+asAgent+"commit -qm x; git reset -q --hard HEAD~1; "+settings)
				m.Commit = w.git("rev-parse ORIG_HEAD")
				sh(t, w.repo, "printf 'old\r\n' > f4.txt")
				if err := w.putRight(w.project, "refs/heads/main", m, time.Now(), false); err != nil {
					t.Fatal(err)
				}
				if got := w.git("--no-optional-locks status --porcelain"); got != "" {
					t.Fatal(got)
				}
				return
			}
			sh(t, w.repo, "git checkout -q "+m.Commit+" -- f5.txt; git reset -q; git checkout -q -- f5.txt; "+settings+"; cp f1.txt keep; rm f1.txt; git show "+m.Commit+":f1.txt > x; mv x f1.txt; rm keep")
			if err := w.putRight(w.project, "refs/heads/main", m, time.Now(), false); err != nil {
				t.Fatal(err)
			}
			if got := w.git("--no-optional-locks status --porcelain"); got != "" {
				t.Fatal(got)
			}
			w.git("merge -q --ff-only " + m.Commit)
		})
	}
}

// Also from one disk to another nothing is replaced, and nothing is lost.
func TestMoveNew(t *testing.T) {
	there, err := os.MkdirTemp("/dev/shm", "engine")
	if err != nil {
		t.Skip("no second disk here")
	}
	defer os.RemoveAll(there)
	here := t.TempDir()
	from, to := filepath.Join(here, "a"), filepath.Join(there, "a")
	os.WriteFile(from, []byte("1"), 0o755)
	if err := moveNew(from, to); err != nil || string(contentOf(to)) != "1" || isThere(from) {
		t.Fatal(err)
	}
	if st, _ := os.Stat(to); st.Mode().Perm() != 0o755 {
		t.Fatal(st.Mode())
	}
	os.WriteFile(from, []byte("2"), 0o644)
	if err := moveNew(from, to); !errors.Is(err, fs.ErrExist) || string(contentOf(to)) != "1" || string(contentOf(from)) != "2" {
		t.Fatal(err)
	}
	os.Symlink("nowhere", from+"l")
	if err := moveNew(from+"l", to+"l"); err != nil || string(contentOf(to+"l")) != "nowhere" || isThere(from+"l") {
		t.Fatal(err)
	}
}

// After a full disk many files are cut short. One of the person's must not go under in that.
func TestManyFilesAreKept(t *testing.T) {
	w := newWorld(t, plainSettings)
	w.git("checkout -q -b change; for i in $(seq 500); do echo new $i > n$i.txt; done; echo 'one more line' >> a.txt; git add -A; git commit -qm change")
	m := &Merge{Old: w.git("rev-parse main"), Commit: w.git("rev-parse change"), Dir: w.repo, At: time.Now()}
	w.git("checkout -q main; for i in $(seq 500); do : > n$i.txt; done")
	w.write("a.txt", "on")
	m.Task = w.task("write other.txt 1")
	w.hub.wait(m.Task, core.Ready)
	if err := w.putRight(w.project, "refs/heads/main", m, time.Now(), false); err != nil {
		t.Fatal(err)
	}
	w.approve(m.Task, "")
	said := w.hub.wait(m.Task, core.Done).Reason
	dirs, _ := filepath.Glob(filepath.Join(w.home, "kept", "*"))
	if len(dirs) != 1 || !strings.Contains(said, "501 files") || !strings.Contains(said, " in "+dirs[0]+" ") || !strings.Contains(said, ": a.txt, n1.txt (it was empty), n10.txt (it was empty), and 498 more.") {
		t.Fatal(said, dirs)
	}
	list := string(contentOf(filepath.Join(dirs[0], "list.txt")))
	if strings.Count(list, "\nempty: 1/n") != 500 || !strings.Contains(list, "\ncut short or different: 1/a.txt\n") || string(contentOf(filepath.Join(dirs[0], "1", "a.txt"))) != "on" {
		t.Fatal(list)
	}
	if got := w.git("--no-optional-locks status --porcelain"); got != "" {
		t.Fatal(got)
	}
}
