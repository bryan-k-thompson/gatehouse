package engine

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gatehouse/internal/core"
)

// fakeGH stands in for GitHub's command line. The bare repository "origin" is the server: pull/N holds a pull
// request, and it is merged when the commit in pull/N.merge is on the base, so a kill can never leave it half merged.
// Settings a test can put there: rollup (JSON), allow (merge|squash|rebase), lose (merge, then fail to say so),
// other (the pull request shows another head).
func fakeGH() {
	fail := func(a ...any) { fmt.Fprintln(os.Stderr, a...); os.Exit(1) }
	git := func(dir string, args ...string) string {
		c := exec.Command("git", append([]string{"-C", dir}, args...)...)
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=GitHub", "GIT_AUTHOR_EMAIL=g@example.com", "GIT_COMMITTER_NAME=GitHub", "GIT_COMMITTER_EMAIL=g@example.com")
		b, _ := c.Output()
		return strings.TrimSpace(string(b))
	}
	origin := git(".", "remote", "get-url", "origin")
	read := func(name string) string { b, _ := os.ReadFile(filepath.Join(origin, name)); return string(b) }
	type pr struct{ N, Head, Base string }
	load := func(url string) (p pr) {
		if json.Unmarshal([]byte(read("pull/"+url[strings.LastIndex(url, "/")+1:])), &p) != nil {
			fail("no pull requests found")
		}
		return
	}
	merged := func(p pr) string {
		m, head, _ := strings.Cut(read("pull/"+p.N+".merge"), " ")
		if m != "" && exec.Command("git", "-C", origin, "merge-base", "--is-ancestor", m, p.Base).Run() == nil {
			return m + " " + head
		}
		return ""
	}
	flag := func(name string) string {
		for _, a := range os.Args {
			if v, ok := strings.CutPrefix(a, "--"+name+"="); ok {
				return v
			}
		}
		return ""
	}
	const url = "https://example.test/pull/"
	out := json.NewEncoder(os.Stdout)
	switch os.Args[2] {
	case "list":
		open := []map[string]any{}
		files, _ := filepath.Glob(filepath.Join(origin, "pull", "*[0-9]"))
		for _, f := range files {
			if p := load(f); p.Head == flag("head") && p.Base == flag("base") && merged(p) == "" {
				open = append(open, map[string]any{"url": url + p.N, "isCrossRepository": false})
			}
		}
		out.Encode(open)
	case "create":
		io.Copy(io.Discard, os.Stdin)
		os.MkdirAll(filepath.Join(origin, "pull"), 0o755)
		for n := 1; ; n++ {
			p := pr{fmt.Sprint(n), flag("head"), flag("base")}
			b, _ := json.Marshal(p)
			if f, err := os.OpenFile(filepath.Join(origin, "pull", p.N), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644); err == nil {
				f.Write(b)
				f.Close()
				fmt.Println(url + p.N)
				return
			}
		}
	case "view":
		p := load(os.Args[3])
		v := map[string]any{"url": url + p.N, "state": "OPEN", "headRefOid": git(origin, "rev-parse", p.Head), "mergeable": "MERGEABLE", "isCrossRepository": false}
		if m, head, ok := strings.Cut(merged(p), " "); ok {
			v["state"], v["headRefOid"], v["mergeCommit"] = "MERGED", head, map[string]string{"oid": m}
		} else if exec.Command("git", "-C", origin, "merge-tree", "--write-tree", p.Base, p.Head).Run() != nil {
			v["mergeable"] = "CONFLICTING"
		}
		if read("other") != "" {
			v["headRefOid"] = strings.Repeat("1", 40)
		}
		if r := read("rollup"); r != "" {
			v["statusCheckRollup"] = json.RawMessage(r)
		}
		out.Encode(v)
	case "merge":
		p := load(os.Args[3])
		if a := read("allow"); a != "" && os.Args[4] != "--"+a {
			fail("GraphQL: Merge method " + os.Args[4] + " is not allowed on this repository")
		}
		head, base := git(origin, "rev-parse", p.Head), git(origin, "rev-parse", p.Base)
		if head != flag("match-head-commit") {
			fail("Head branch was modified. Review and try the merge again.")
		}
		if read("queue") != "" {
			return
		}
		args := []string{"commit-tree", strings.Fields(git(origin, "merge-tree", "--write-tree", base, head))[0], "-m", "Merged " + p.Head, "-p", base}
		if os.Args[4] == "--merge" {
			args = append(args, "-p", head)
		}
		m := git(origin, args...)
		os.WriteFile(filepath.Join(origin, "pull", p.N+".merge"), []byte(m+" "+head), 0o644)
		if err := exec.Command("git", "-C", origin, "update-ref", "refs/heads/"+p.Base, m, base).Run(); err != nil {
			fail("Base branch was modified. Review and try the merge again.")
		}
		if read("lose") != "" {
			fail("error connecting to api.github.com")
		}
	}
}

// hostedWorld is a project that merges through pull requests, and the folder of its server.
func hostedWorld(t *testing.T) (*world, string) {
	w := newWorld(t, `{"merge":"pull_request","checks":[{"name":"good","command":"! grep -rq BROKEN --include=*.txt ."}]}`)
	origin := filepath.Join(t.TempDir(), "origin.git")
	w.git("init -q --bare " + origin + " && git remote add origin " + origin + " && git push -q origin main && git fetch -q")
	return w, origin
}

func TestPullRequestMerge(t *testing.T) {
	w, origin := hostedWorld(t)
	w.write("mine", "unsaved\n")
	id := w.task("write x.txt hello")
	w.hub.wait(id, core.Ready)
	ours := filepath.Join(w.repo, ".git", w.e.farRef("main")+".lock") // as our fetch leaves it when it is killed
	theirs := filepath.Join(w.repo, ".git/refs/remotes/origin/main.lock")
	for _, l := range []string{ours, theirs} {
		os.WriteFile(l, nil, 0o644)
		os.Chtimes(l, time.Now().Add(-time.Hour), time.Now().Add(-time.Hour))
	}
	w.approve(id, "")
	w.hub.wait(id, core.Done)
	m := dataOf[core.MergeResult](w.hub.events(id, core.Merged)[0])
	if m.Commit != sh(t, origin, "git rev-parse main") {
		t.Fatal(m)
	}
	w.hub.until("own copy follows", func() bool { return w.read("x.txt") == "hello\n" })
	w.hub.until("followed", func() bool { return w.e.task(id).Followed })
	if _, err := os.Stat(theirs); err != nil || w.read("mine") != "unsaved\n" {
		t.Fatal("touched")
	}
	os.Remove(theirs)
	id = w.task("write y.txt hello")
	w.hub.wait(id, core.Ready)
	w.approve(id, "")
	w.hub.wait(id, core.Done)
	w.hub.until("followed", func() bool { return w.e.task(id).Followed })
	if s := w.git("status -sb"); s != "## main...origin/main\n?? mine" && s != "## main\n?? mine" {
		t.Fatal(s)
	}
}

func TestPullRequestSquashAndLostAnswer(t *testing.T) {
	w, origin := hostedWorld(t)
	os.WriteFile(filepath.Join(origin, "allow"), []byte("squash"), 0o644)
	os.WriteFile(filepath.Join(origin, "lose"), []byte("1"), 0o644)
	id := w.task("write x.txt hello")
	w.hub.wait(id, core.Ready)
	w.approve(id, "")
	w.hub.wait(id, core.Done)
	if sh(t, origin, "git show main:x.txt") != "hello" || len(w.hub.events(id, core.MergeRefused)) != 0 {
		t.Fatal(w.hub.story(id))
	}
}

func TestPullRequestMergeQueue(t *testing.T) {
	w, origin := hostedWorld(t)
	os.WriteFile(filepath.Join(origin, "queue"), []byte("1"), 0o644)
	id := w.task("write x.txt hello")
	head := w.hub.wait(id, core.Ready).Head
	w.approve(id, "")
	if why := w.refused(id, 1); !strings.Contains(why, "merge queue") {
		t.Fatal(why)
	}
	w.hub.until("ready again", func() bool { return w.hub.state(id).State == core.Ready })
	sh(t, origin, `m=$(git commit-tree "`+head+`^{tree}" -p main -p `+head+` -m queued) && printf '%s `+head+`' $m > pull/1.merge && git update-ref refs/heads/main $m`)
	w.approve(id, "")
	w.hub.wait(id, core.Done)
}

func TestPullRequestRefusals(t *testing.T) {
	w, origin := hostedWorld(t)
	set := func(name, v string) { os.WriteFile(filepath.Join(origin, name), []byte(v), 0o644) }
	id := w.task("write x.txt hello")
	w.hub.wait(id, core.Ready)
	before := sh(t, origin, "git rev-parse main")
	n := 0
	refused := func(override, want string) {
		t.Helper()
		n++
		w.approve(id, override)
		if why := w.refused(id, n); !strings.Contains(why, want) {
			t.Fatal(why)
		}
		w.hub.until("ready again", func() bool { return w.hub.state(id).State == core.Ready })
		if sh(t, origin, "git rev-parse main") != before {
			t.Fatal("merged")
		}
	}
	set("other", "1")
	refused("", "other commits than the ones you approved")
	os.Remove(filepath.Join(origin, "other"))
	set("rollup", `[{"name":"ci","status":"COMPLETED","conclusion":"FAILURE"},{"context":"lint","state":"SUCCESS"}]`)
	refused("whatever it is", "own checks: ci did not pass") // nobody had seen this one
	refused("", "own checks: ci did not pass")
	if s := w.hub.state(id); len(s.Blockers) != 1 || !strings.Contains(s.Blockers[0], "ci did not pass") {
		t.Fatal(s)
	}
	set("rollup", `[{"name":"ci","status":"COMPLETED","conclusion":"SUCCESS"},{"name":"docs","status":"COMPLETED","conclusion":"SKIPPED"}]`)
	w.approve(id, "")
	w.hub.wait(id, core.Done)
}

func TestPullRequestBaseMoved(t *testing.T) {
	w, origin := hostedWorld(t)
	id := w.task("write x.txt hello")
	head := w.hub.wait(id, core.Ready).Head
	other := filepath.Join(t.TempDir(), "other")
	sh(t, origin, "git clone -q -b main . "+other+" && cd "+other+" && echo BROKEN > y.txt && git add -A && git commit -qm theirs && git push -q origin main")
	w.approve(id, "just merge it")
	w.hub.until("the checks saw the moved base", func() bool {
		return slices.ContainsFunc(w.hub.events(id, core.CheckDone), func(ev core.Event) bool { return !dataOf[core.CheckResult](ev).OK })
	})
	w.hub.wait(id, core.Ready)
	if exec.Command("git", "-C", origin, "merge-base", "--is-ancestor", head, "main").Run() == nil {
		t.Fatal("merged on top of a base nobody had checked it with")
	}
}
