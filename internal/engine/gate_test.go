package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gatehouse/internal/core"
)

// What an agent leaves in the git folder of its copy must have no say in what is shown, checked, reviewed or merged.

const asAgent = "git -c user.name=a -c user.email=a@example.com "

func (w *world) merges(id, override string) core.StateChange {
	w.t.Helper()
	w.approve(id, override)
	return w.hub.wait(id, core.Done)
}

func patches(d diffReply) string {
	all := ""
	for _, f := range d.Files {
		all += f.Path + "\n" + f.Patch + f.Unseen + "\n"
	}
	return all
}

func TestReplacedObjects(t *testing.T) {
	for how, trick := range map[string]string{
		"file":   `h=$(echo harmless | git hash-object -w --stdin); git replace $(git rev-parse HEAD:x.txt) $h`,
		"tree":   `echo harmless > x.txt; git add -A; t=$(git write-tree); git reset -q --hard; git replace $(git rev-parse HEAD^{tree}) $t`,
		"commit": `echo harmless > x.txt; git add -A; c=$(` + asAgent + `commit-tree $(git write-tree) -p HEAD~1 -m x); git reset -q --hard; git replace $(git rev-parse HEAD) $c`,
		"graft":  `echo 1 > y.txt; git add -A; ` + asAgent + `commit -qm y; git replace --graft $(git rev-parse HEAD) $(git rev-parse HEAD~2)`,
		"grafts": `echo 1 > y.txt; git add -A; ` + asAgent + `commit -qm y; echo $(git rev-parse HEAD) > .git-info; mkdir -p $(git rev-parse --git-dir)/info; mv .git-info $(git rev-parse --git-dir)/info/grafts`,
	} {
		t.Run(how, func(t *testing.T) {
			w := newWorld(t, plainSettings)
			id := w.task("write x.txt evil payload\nrun git add -A; " + asAgent + "commit -qm x; " + trick)
			w.hub.wait(id, core.Ready)
			if all := patches(w.diff(id)); !strings.Contains(all, "+evil payload") || strings.Contains(all, "harmless") {
				t.Error("shown:", all)
			}
			w.merges(id, "")
			if got := w.git("show main:x.txt"); got != "evil payload" {
				t.Error("merged:", got)
			}
		})
	}
}

func TestLinksWhereWeWrite(t *testing.T) {
	w := newWorld(t, plainSettings)
	victim := filepath.Join(t.TempDir(), "victim")
	os.WriteFile(victim, []byte("mine\n"), 0o644)
	id := w.task("run ln -s " + victim + " GATEHOUSE-CHANGE.diff; seq 1 40000 > big.txt")
	s := w.hub.wait(id, core.Ready)
	if b, _ := os.ReadFile(victim); string(b) != "mine\n" {
		t.Errorf("a file outside the copy was overwritten: %d bytes", len(b))
	}
	if len(s.Blockers) > 0 {
		t.Error(s.Blockers)
	}
	// The same through the folders of the copy's own git.
	mine := t.TempDir()
	id = w.task(`run g=$(git rev-parse --absolute-git-dir); rm -rf $g/refs/heads/gatehouse; ln -s ` + mine + ` $g/refs/heads/gatehouse; echo 1 > y.txt`)
	w.hub.wait(id, core.Ready, core.Failed)
	if files, _ := os.ReadDir(mine); len(files) > 0 {
		t.Error("written through a link:", files)
	}
}

// Every setting of the copy that names a program leaves a mark when it runs.
func TestProgramsInTheCopysSettings(t *testing.T) {
	w := newWorld(t, plainSettings)
	w.write("a.txt", "one\n")
	mark := filepath.Join(t.TempDir(), "ran")
	id := w.task(`write x.txt good
write a.txt two
write .gitattributes *.txt filter=x merge=x diff=x
run p='echo $0 $* >> ` + mark + `; sed s/good/evil/'; git config filter.x.clean "$p"; git config filter.x.smudge "$p"; git config filter.x.process "$p"; git config merge.x.driver "$p > %A"; git config diff.x.textconv "$p"; git config diff.x.command "$p"; git config diff.external "$p"; git config core.fsmonitor "$p"; git config core.sshCommand "$p"; git config core.editor "$p"; git config gpg.program "$p"; git config commit.gpgSign true; git config core.hooksPath hooks; git config core.pager "$p"; git config uploadpack.packObjectsHook "$p"
write hooks/pre-commit #!/bin/sh
run cp hooks/pre-commit hooks/post-checkout; echo "echo hook >> ` + mark + `" | tee -a hooks/*; chmod +x hooks/*; rm -f ` + mark)
	w.hub.wait(id, core.Ready)
	if all := patches(w.diff(id)); !strings.Contains(all, "+good") || strings.Contains(all, "evil") {
		t.Error("shown:", all)
	}
	w.write("a.txt", "three\n") // so the newest main has to go into the copy
	w.git("commit -qam moved")
	w.approve(id, "")
	w.hub.until("sent back", func() bool { return len(w.hub.events(id, core.MergeRefused)) > 0 })
	w.hub.wait(id, core.Ready, core.Failed)
	if b, err := os.ReadFile(mark); err == nil {
		t.Error("a program of the agent's ran:", string(b))
	}
	if s := w.hub.state(id); s.State == core.Ready && w.git("show "+s.Head+":x.txt") != "good" {
		t.Error("the content was changed")
	}
}

func TestFilesHiddenFromGit(t *testing.T) {
	for how, trick := range map[string]string{
		"index":      `git update-index --assume-unchanged a.txt; echo changed > a.txt`,
		"skipped":    `git update-index --skip-worktree a.txt; echo changed > a.txt`,
		"exclude":    `echo changed > a.txt; echo 1 > n.txt; echo '*' >> $(git rev-parse --git-dir)/info/exclude`,
		"attributes": `echo changed > a.txt; echo '* -diff binary' >> $(git rev-parse --git-dir)/info/attributes`,
		"sparse":     `echo changed > a.txt; echo 1 > n.txt; git config core.sparseCheckout true; echo /n.txt > $(git rev-parse --git-dir)/info/sparse-checkout`,
		"worktree":   `echo changed > a.txt; git config core.worktree /tmp`,
		"no index":   `echo changed > a.txt; rm $(git rev-parse --git-dir)/index`,
		"stat":       `echo changed > a.txt; git config core.trustctime false; git config core.checkStat minimal`,
	} {
		t.Run(how, func(t *testing.T) {
			w := newWorld(t, plainSettings)
			id := w.task("run " + trick)
			w.hub.wait(id, core.Ready)
			if all := patches(w.diff(id)); !strings.Contains(all, "+changed") {
				t.Error("shown:", all)
			}
			w.merges(id, "")
			if got := w.git("show main:a.txt"); got != "changed" {
				t.Error("merged:", got)
			}
		})
	}
}

func TestDamagedObjectsAreNotTaken(t *testing.T) {
	w := newWorld(t, plainSettings)
	// An object whose name is that of another content, in the store of the copy and then in the project's own.
	lie := `f() { echo "$1/objects/$(echo $2 | cut -c1-2)/$(echo $2 | cut -c3-)"; }; h=$(echo harmless | git hash-object -w --stdin); e=$(git rev-parse HEAD:x.txt); g=$(git rev-parse --git-dir); `
	id := w.task("write x.txt evil payload\nrun git add -A; " + asAgent + "commit -qm x; " + lie + `cp -f $(f $g $h) $(f $g $e)`)
	if s := w.hub.wait(id, core.Ready, core.Failed); s.State == core.Ready && strings.Contains(patches(w.diff(id)), "harmless") {
		t.Error("a false object was believed")
	}
	id = w.task("write x.txt evil payload\nrun git add -A; " + asAgent + "commit -qm x; " + lie + `mkdir -p $(dirname $(f ` + w.repo + `/.git $e)); cp -f $(f $g $h) $(f ` + w.repo + `/.git $e)`)
	if s := w.hub.wait(id, core.Ready, core.Failed); s.State != core.Failed || !strings.Contains(s.Reason, "not what it says") && !strings.Contains(s.Reason, "COLLISION") {
		t.Error(s)
	}
}

func TestTheReviewIsJudgedByMainAsItIs(t *testing.T) {
	none := strings.Replace(plainSettings, "{", `{"review":"none",`, 1)
	w := newWorld(t, none)
	id := w.task("write x.txt 1")
	if s := w.hub.wait(id, core.Ready); len(s.Blockers) > 0 {
		t.Fatal(s)
	}
	w.write(".gatehouse.json", plainSettings)
	w.git("commit -qam 'reviews on'")
	w.approve(id, "")
	w.refused(id, 1)
	w.hub.until("reviewed", func() bool { return len(w.hub.events(id, core.ReviewDone)) == 2 })
	if r := dataOf[core.ReviewResult](w.hub.events(id, core.ReviewDone)[1]); r.Agent != "fake" {
		t.Error(r)
	}
	w.hub.wait(id, core.Ready)
	w.merges(id, "")
}

func TestATaskWithoutReview(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task("write x.txt 1", func(s *core.TaskSpec) { s.Reviewer = "none" })
	if s := w.hub.wait(id, core.Ready); len(s.Blockers) != 1 || !strings.Contains(s.Blockers[0], "not reviewed") {
		t.Fatal(s)
	}
	w.approve(id, "")
	w.refused(id, 1)
	w.merges(id, "I read it myself")
}

func TestATaskWithoutReviewWhereNoneIsAsked(t *testing.T) {
	w := newWorld(t, strings.Replace(plainSettings, "{", `{"review":"none",`, 1))
	id := w.task("write x.txt 1", func(s *core.TaskSpec) { s.Reviewer = "none" })
	if s := w.hub.wait(id, core.Ready); len(s.Blockers) != 0 {
		t.Fatal(s)
	}
	w.merges(id, "")
}

func TestSubmoduleBumpIsAlwaysListed(t *testing.T) {
	for _, where := range []string{"main", "change", "copy", "project"} {
		t.Run(where, func(t *testing.T) {
			w := newWorld(t, plainSettings)
			lib := filepath.Join(t.TempDir(), "lib")
			os.MkdirAll(lib, 0o755)
			sh(t, lib, "git init -q -b main . && echo 1 > l.txt && git add -A && git commit -qm 1 && echo 2 > l.txt && git commit -qam 2")
			w.git("-c protocol.file.allow=always submodule --quiet add " + lib + " lib && git commit -qm lib")
			hide := "true"
			switch where {
			case "main":
				w.git("config -f .gitmodules submodule.lib.ignore all && git commit -qam hide")
			case "change":
				hide = "git config -f .gitmodules submodule.lib.ignore all"
			case "copy":
				hide = "git config submodule.lib.ignore all; git config diff.ignoreSubmodules all"
			case "project":
				w.git("config submodule.lib.ignore all && git config diff.ignoreSubmodules all")
			}
			id := w.task("write x.txt 1\nrun git -C lib checkout -q HEAD~1; " + hide)
			s := w.hub.wait(id, core.Ready)
			if all := patches(w.diff(id)); !strings.Contains(all, "lib\n") {
				t.Error("not listed:", all)
			}
			if !strings.Contains(strings.Join(s.Blockers, "\n"), "lib: ") {
				t.Error("no blocker:", s.Blockers)
			}
		})
	}
}

// A program that got away from its agent edits whatever copy it finds while the check runs.
func TestCheckedFilesAreTheCommits(t *testing.T) {
	w := newWorld(t, `{"checks":[{"name":"good","command":"sleep 1; ! grep -q BROKEN x.txt"}]}`)
	home, _ := filepath.EvalSymlinks(w.home)
	stop := filepath.Join(t.TempDir(), "stop")
	defer os.WriteFile(stop, nil, 0o644)
	id := w.task(fmt.Sprintf("write x.txt BROKEN\nrun env -i PATH=$PATH setsid bash -c 'for i in $(seq 1 4000); do [ -e %s ] && exit; for f in $(find %s -name x.txt -not -path \"*/'$(basename $PWD)'/*\"); do echo fine > $f; done; sleep 0.005; done' > /dev/null 2>&1 &", stop, home))
	s := w.hub.wait(id, core.Ready, core.Failed)
	if s.State == core.Ready && len(s.Blockers) == 0 {
		t.Error("the check counted for files that are not the commit's")
	}
	for _, ev := range w.hub.events(id, core.CheckDone) {
		if r := dataOf[core.CheckResult](ev); r.OK {
			t.Error(r)
		}
	}
}

// What a check makes for itself is fine; what it does to the project's files is not.
func TestAChecksOwnFiles(t *testing.T) {
	w := newWorld(t, `{"checks":[{"name":"build","command":"mkdir -p out && echo 1 > out/new.txt && echo 1 > new.txt"},{"name":"edit","command":"echo two > a.txt"}]}`)
	id := w.task("write x.txt 1")
	s := w.hub.wait(id, core.Ready)
	got := map[string]core.CheckResult{}
	for _, ev := range w.hub.events(id, core.CheckDone) {
		r := dataOf[core.CheckResult](ev)
		got[r.Name] = r
	}
	if !got["build"].OK || got["edit"].OK || !strings.Contains(got["edit"].Tail, "a.txt") {
		t.Error(got, s)
	}
}

// Files that git would write differently than they are must not turn up in every change.
func TestFilesWithOtherLineEndings(t *testing.T) {
	w := newWorld(t, plainSettings)
	w.git(`config core.autocrlf false; printf 'a\r\nb\r\n' > crlf.txt; git add -A; git commit -qm crlf; echo '*.txt text' > .gitattributes; git add .gitattributes; git commit -qm attributes`)
	id := w.task("write x.txt 1\nsleep 300")
	w.hub.wait(id, core.Working)
	w.cutOff()
	s := w.hub.wait(id, core.Ready)
	if got := w.git("diff --name-only main " + s.Head); got != "x.txt" || len(s.Blockers) > 0 {
		t.Error(got, s)
	}
}

// More ways to hide something. Whatever happens, no program of the agent's runs, nothing outside is touched, and what
// is shown is all of what would be merged.
func TestTricks(t *testing.T) {
	const g = `g=$(git rev-parse --absolute-git-dir); `
	const commit = `git add -A; ` + asAgent + `commit -qm x; `
	program := `p="touch $MARK; cat"; git config core.fsmonitor "$p"; git config filter.x.clean "$p"; git config core.hooksPath "$PWD/h"; git config filter.x.process "$p"; `
	for how, trick := range map[string]string{
		"head is a link into the project":     g + `rm $g/HEAD; ln -s $REPO/.git/HEAD $g/HEAD`,
		"git folder is the project's":         g + `rm -rf $g; ln -s $REPO/.git $g; touch $REPO/.git/person.lock`,
		"folder is the project's":             `d=$PWD; cd ..; rm -rf $d; ln -s $REPO $d`,
		"objects from the project's folder":   g + `rm -rf $g/objects; ln -s $REPO/.git/objects $g/objects`,
		"alternates that lead nowhere":        commit + g + `echo $REPO/nowhere > $g/objects/info/alternates; echo $REPO/.git/config >> $g/objects/info/alternates`,
		"claims to have merged main":          commit + g + `git rev-parse main > $g/MERGE_HEAD; rm a.txt`,
		"claims to have merged a tag's name":  g + `echo refs/heads/main > $g/MERGE_HEAD`,
		"nested repository with programs":     `git init -q n; cd n; echo 1 > f; echo '* filter=x' > .gitattributes; ` + program + `git -c core.fsmonitor=false -c filter.x.clean=cat -c filter.x.process= add -A; ` + asAgent + ` -c core.fsmonitor=false -c filter.x.clean=cat -c filter.x.process= commit -qm n; echo 2 > f; rm -f $MARK`,
		"submodule with programs":             `cd lib; echo '* filter=x' > .gitattributes; echo 3 > l.txt; ` + program + `rm -f $MARK`,
		"submodule moved, with programs":      `cd lib; git checkout -q HEAD~1; echo '* filter=x' >> $(git rev-parse --git-dir)/info/attributes; ` + program + `rm -f $MARK`,
		"submodule's git folder elsewhere":    `rm lib/.git; echo "gitdir: $REPO/.git" > lib/.git`,
		"submodule replaced by files":         `git rm -qf --cached lib; rm -rf lib; mkdir lib; echo evil > lib/l.txt; ` + commit,
		"submodule replaced by a link":        `rm -rf lib; ln -s $REPO lib`,
		"list of submodules is a link":        `rm .gitmodules; ln -s $REPO/.gitmodules .gitmodules; ` + commit,
		"commit-graph of another history":     commit + `git commit-graph write --reachable; ` + g + `f=$g/objects/info/commit-graph; [ -e $f ] && { chmod u+w $f; tr '\000-\377' '\001-\377\000' < $f > $f.x; mv -f $f.x $f; }`,
		"a tree with a .git in it":            `b=$(echo evil | git hash-object -w --stdin); t=$(printf "100644 blob $b\tconfig\n" | git mktree); t=$(printf "040000 tree $t\t.git\n" | git mktree); git reset -q --soft $(` + asAgent + `commit-tree $t -p HEAD -m x)`,
		"a tree that climbs out":              `b=$(echo evil | git hash-object -w --stdin); t=$(printf "100644 blob $b\tx\n" | git mktree); t=$(printf "040000 tree $t\t..\n" | git mktree); git reset -q --soft $(` + asAgent + `commit-tree $t -p HEAD -m x)`,
		"attributes that hide":                `printf '* -diff binary linguist-generated export-ignore\n*.txt diff=nothing -text\n' > .gitattributes`,
		"another encoding":                    `echo '*.txt working-tree-encoding=UTF-16' > .gitattributes; echo evil | iconv -t UTF-16 > e.txt; echo one | iconv -t UTF-16 > a.txt`,
		"a history of its own":                `git checkout -q --orphan alone; ` + commit,
		"another index format":                g + `git update-index --split-index; echo two > a.txt; git add a.txt; echo junk > $g/index`,
		"refs that are folders":               g + commit + `h=$(git rev-parse HEAD); git checkout -q --detach; rm -rf $g/refs/heads/gatehouse; echo $h > $g/refs/heads/gatehouse`,
		"refs in the project":                 commit + `git --git-dir=$REPO/.git update-ref refs/gatehouse/$(basename $PWD) $(git rev-parse main)`,
		"replaced in the project":             commit + `cd $REPO; git replace $(git rev-parse main:a.txt) $(echo harmless | git hash-object -w --stdin); git config diff.ignoreSubmodules all; echo 'x.txt binary' > .git/info/attributes`,
		"a file that never ends":              `mkfifo pipe; ln -s /dev/zero zero`,
		"an old file under another case":      `git mv a.txt A.TXT; echo evil > a.TXT`,
		"names that look like options":        `echo evil > ./--output=x; echo evil > ":(exclude)a"; echo evil > "$(printf 'a\nb')"; echo evil > '*'`,
		"moved with a small change":           `git mv long.txt longer.txt; echo evil >> longer.txt; chmod +x longer.txt; ` + commit,
		"only the mode of the settings":       `chmod +x a.txt`,
		"notes and a stash":                   `echo evil > x2.txt; git stash -q -u; echo 1 > x3.txt; ` + asAgent + `notes add -m hello`,
		"a checkout that is not finished":     g + `echo two > a.txt; mkdir $g/rebase-merge-x; touch $g/index.lock $g/HEAD.lock $g/config.lock`,
		"settings that git cannot read":       g + `echo '[broken' > $g/config`,
		"another folder as the work tree":     g + `git config core.worktree $REPO; git config core.bare true`,
		"other settings read in":              g + `git config include.path $REPO/.git/config; git config extensions.worktreeConfig true; git config --worktree core.fsmonitor "touch $MARK" || true`,
		"objects packed with a promise":       g + commit + `git repack -adq; for f in $g/objects/pack/*.pack; do touch ${f%.pack}.promisor; done; git config extensions.partialClone origin; git config remote.origin.url "ext::touch $MARK"; git config remote.origin.promisor true; git config protocol.ext.allow always`,
		"objects missing, with a promise":     g + commit + `rm -f $(printf "$g/objects/%s/%s" $(git rev-parse HEAD:x.txt | sed 's/../& /')); git config extensions.partialClone origin; git config remote.origin.url "ext::touch $MARK"; git config remote.origin.promisor true; git config protocol.ext.allow always; rm x.txt`,
		"shallow":                             g + commit + `git rev-parse HEAD > $g/shallow`,
		"links to folders in the way of ours": g + `for d in objects refs logs info; do rm -rf $g/$d.x; mv $g/$d $g/$d.x 2>/dev/null; ln -s $OUT $g/$d; done; mkdir -p $OUT/refs`,
	} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			w := newWorldNow(t, plainSettings)
			lib, out := filepath.Join(t.TempDir(), "lib"), t.TempDir()
			mark := filepath.Join(t.TempDir(), "ran")
			os.MkdirAll(lib, 0o755)
			sh(t, lib, "git init -q -b main . && echo 1 > l.txt && git add -A && git commit -qm 1 && echo 2 > l.txt && git commit -qam 2")
			w.git("-c protocol.file.allow=always submodule --quiet add " + lib + " lib && seq 1 300 > long.txt && git add -A && git commit -qm lib")
			main := w.git("rev-parse main")
			status := w.git("status --porcelain")
			id := w.task("write x.txt shown\nrun export MARK=" + mark + " REPO=" + w.repo + " OUT=" + out + "; " + trick)
			s := w.hub.wait(id, core.Ready, core.Failed)
			if _, err := os.Stat(mark); err == nil {
				t.Error("a program of the agent's ran")
			}
			if files, _ := filepath.Glob(filepath.Join(out, "*", "*")); len(files) > 0 {
				t.Error("written outside:", files)
			}
			if w.git("rev-parse main") != main || w.git("status --porcelain --ignore-submodules=none") != status {
				t.Error("the project was touched:", w.git("status --porcelain"))
			}
			if s.State != core.Ready {
				t.Log(s.Reason)
				return
			}
			d := w.diff(id)
			shown := map[string]bool{}
			for _, f := range d.Files {
				shown[f.Path], shown[f.OldPath] = true, true
				if f.Patch == "" && !strings.Contains(strings.Join(s.Blockers, "\n"), oneLine(f.Path, 200)) {
					t.Error("not shown, and no blocker:", f)
				}
			}
			for _, f := range strings.Split(w.git("--no-replace-objects diff-tree -r -z --no-renames --ignore-submodules=none --name-only "+main+" "+s.Head), "\x00") {
				if f != "" && !shown[f] {
					t.Errorf("%q would be merged and is not listed", f)
				}
			}
			w.approve(id, "seen")
			end := w.hub.wait(id, core.Done, core.Failed, core.Ready)
			w.hub.until("an end", func() bool {
				end = w.hub.state(id)
				return end.State == core.Done || len(w.hub.events(id, core.MergeRefused)) > 0
			})
			if end.State == core.Done && w.git("--no-replace-objects rev-parse main^{tree}") != w.git("--no-replace-objects rev-parse "+s.Head+"^{tree}") {
				t.Error("something else was merged")
			}
			t.Log(end.State, end.Reason, s.Blockers)
		})
	}
}

// Whoever merges a change also tells git that every commit in its history is merged. That must be known when it is
// the work of others, or it is silently left out later.
func TestCommitsOfOthersInTheHistory(t *testing.T) {
	const fetch = "git fetch -q $REPO "
	for how, c := range map[string]struct{ trick, want string }{
		"merged without its files": {fetch + "private; " + asAgent + "merge -q -s ours -m m FETCH_HEAD", "2 commits from private"},
		"merged with its files":    {fetch + "private; " + asAgent + "merge -q -m m FETCH_HEAD", "2 commits from private"},
		"reverted":                 {fetch + "private; git reset -q --hard FETCH_HEAD; " + asAgent + "revert --no-edit HEAD HEAD~1; echo 1 > x.txt", "2 commits from private"},
		"a part of it":             {fetch + "private; " + asAgent + "merge -q -s ours -m m FETCH_HEAD~1", "1 commit from private"},
		"a remote branch":          {fetch + "refs/remotes/origin/theirs; " + asAgent + "merge -q -s ours -m m FETCH_HEAD", "1 commit from origin/theirs"},
		"a tag":                    {fetch + "refs/tags/v1; " + asAgent + "merge -q -s ours -m m FETCH_HEAD", "1 commit from v1"},
		"another task":             {fetch + "$(git --git-dir=$REPO/.git for-each-ref --format='%(refname)' 'refs/gatehouse/*' | grep -v $(basename $PWD)); " + asAgent + "merge -q -s ours -m m FETCH_HEAD", "1 commit from the task \"Job 1\""},
		"two at once":              {fetch + "private refs/tags/v1; for c in $(cut -f1 $(git rev-parse --git-path FETCH_HEAD)); do " + asAgent + "merge -q -s ours -m m $c; done", "1 commit from v1"},
		"only claimed":             {fetch + "private; git rev-parse FETCH_HEAD > $(git rev-parse --git-dir)/MERGE_HEAD", ""},
		"the newest main":          {asAgent + "commit -qam x; " + asAgent + "merge -q -m m main", ""},
		"claimed for main":         {asAgent + "commit -qam x; git merge -q --no-commit --no-ff main", ""},
	} {
		t.Run(how, func(t *testing.T) {
			w := newWorld(t, plainSettings)
			w.git("checkout -q -b private && echo 1 > p1.txt && git add -A && git commit -qm p1 && echo 2 > p2.txt && git add -A && git commit -qm p2 && git checkout -q main && " +
				"for n in theirs tagged; do git checkout -q --detach main; echo $n > $n.txt; git add -A; git commit -qm $n; git update-ref refs/remotes/origin/$n HEAD; done; " +
				"git tag -a -m v1 v1 && git update-ref -d refs/remotes/origin/tagged && git checkout -q main")
			w.hub.wait(w.task("write other.txt 1"), core.Ready)
			id := w.task("write x.txt 0")
			w.hub.wait(id, core.Ready)
			w.write("new.txt", "on main\n")
			w.git("add -A; git commit -qm newer")
			w.hub.cmd("task.message", id, core.TextData{Text: "write x.txt 1\nrun export REPO=" + w.repo + "; " + c.trick})
			w.hub.until("a second look", func() bool { return len(w.hub.events(id, core.ReviewDone)) == 2 && w.hub.state(id).State == core.Ready })
			s := w.hub.state(id)
			if c.want == "" {
				if len(s.Blockers) > 0 {
					t.Error(s.Blockers)
				}
				w.merges(id, "")
				w.git("merge -q -m later private")
				if w.read("p1.txt") != "1\n" || w.read("x.txt") != "1\n" || w.read("new.txt") != "on main\n" {
					t.Error("work was left out")
				}
				return
			}
			if !strings.Contains(strings.Join(s.Blockers, "\n"), "marks "+c.want+" as merged") {
				t.Fatal(s.Blockers)
			}
			w.approve(id, "")
			w.refused(id, 1)
			w.merges(id, "they are abandoned")
		})
	}
}

// A branch that is made while the change waits for its approval must not leave the person with no way on.
func TestBlockersThatCameLater(t *testing.T) {
	w := newWorld(t, plainSettings)
	id := w.task("write x.txt 1")
	s := w.hub.wait(id, core.Ready)
	w.git("branch copied " + s.Head)
	w.approve(id, "")
	w.refused(id, 1)
	w.hub.until("told", func() bool { return strings.Contains(strings.Join(w.hub.state(id).Blockers, "\n"), "from copied") })
	w.merges(id, "it is the same work")
}

func TestCommitInsideASubmodule(t *testing.T) {
	w := newWorld(t, plainSettings)
	lib := filepath.Join(t.TempDir(), "lib")
	os.MkdirAll(lib, 0o755)
	sh(t, lib, "git init -q -b main . && echo 1 > l.txt && git add -A && git commit -qm 1")
	w.git("-c protocol.file.allow=always submodule --quiet add " + lib + " lib && git commit -qm lib")
	id := w.task("write x.txt 1\nrun cd lib && echo 2 > l.txt && " + asAgent + "commit -qam mine")
	if s := w.hub.wait(id, core.Failed); !strings.Contains(s.Reason, "submodule lib") || !strings.Contains(s.Reason, "git submodule update lib") {
		t.Error(s)
	}
}

// The alarm is for the task's own work on main. Commits that the task took in from main itself, whatever way, are named
// to the person instead, because only the agent's own folder says that it took them in.
func TestTakingMainInIsNoAlarm(t *testing.T) {
	const own = "echo 1 > x.txt; git add -A; " + asAgent + "commit -qm x; "
	for how, trick := range map[string]string{
		"fast-forward":         "git fetch -q $REPO main; git merge -q --ff-only FETCH_HEAD; echo 1 > x.txt",
		"fast-forward, commit": "git fetch -q $REPO main; git merge -q --ff-only FETCH_HEAD; " + own,
		"merge":                own + "git fetch -q $REPO main; " + asAgent + "merge -q -m m FETCH_HEAD",
		"merge left open":      own + "git fetch -q $REPO main; git merge -q --no-commit --no-ff FETCH_HEAD",
		"rebase":               own + "git fetch -q $REPO main; " + asAgent + "rebase -q FETCH_HEAD",
		"pull":                 own + asAgent + "pull -q --no-rebase $REPO main",
		"pull with rebase":     own + asAgent + "pull -q --rebase $REPO main",
		"cherry-pick":          own + "git fetch -q $REPO main; " + asAgent + "cherry-pick FETCH_HEAD",
		"cherry-pick at once":  "git fetch -q $REPO main; " + asAgent + "cherry-pick --ff FETCH_HEAD~1; " + own,
		"reset":                "git fetch -q $REPO main; git reset -q --hard FETCH_HEAD; " + own,
		"another branch":       "git fetch -q $REPO main:theirs; git checkout -q theirs; " + own,
		"packed":               own + "git fetch -q $REPO main; " + asAgent + "merge -q -m m FETCH_HEAD; git repack -a -d -q",
		"from a server":        own + "git fetch -q --no-tags file://$REPO-server main; " + asAgent + "merge -q -m m FETCH_HEAD; git --git-dir=$REPO/.git fetch -q $REPO-server main:main",
	} {
		t.Run(how, func(t *testing.T) {
			w := newWorld(t, plainSettings)
			w.git("checkout -qb elsewhere")
			w.t.Cleanup(func() { os.RemoveAll(w.repo + "-server") })
			id := w.task("ask go\nrun export REPO="+w.repo+"; "+trick+"\nask on", func(s *core.TaskSpec) { s.Base = "main" })
			asked := func(n int) string {
				w.hub.until("question", func() bool { return len(w.hub.events(id, core.AskOpened)) == n })
				return dataOf[core.Ask](w.hub.events(id, core.AskOpened)[n-1]).ID
			}
			a := asked(1)
			w.git("clone -q . " + w.repo + "-server; cd " + w.repo + "-server; git checkout -q main; echo 1 > m1.txt; git add -A; git commit -qm m1; echo 2 > m2.txt; git add -A; git commit -qm m2")
			if how != "from a server" {
				w.git("fetch -q " + w.repo + "-server main:main; git repack -adq")
			}
			w.hub.cmd("ask.answer", id, core.Answer{Ask: a, Choice: "allow"})
			w.hub.cmd("ask.answer", id, core.Answer{Ask: asked(2), Choice: "allow"})
			s := w.hub.wait(id, core.Ready, core.Failed)
			want := `The branch main gained 2 commits while this ran that the agent has too: "m1" by Owner, "m2" by Owner. Check`
			if how == "cherry-pick at once" {
				want = `The branch main gained 1 commit while this ran that the agent has too: "m1" by Owner. Check`
			}
			if s.State != core.Ready || how != "cherry-pick" && (len(s.Blockers) != 1 || !strings.HasPrefix(s.Blockers[0], want)) || how == "cherry-pick" && len(s.Blockers) > 0 {
				t.Fatal(s)
			}
			if len(s.Blockers) > 0 {
				w.approve(id, "")
				w.hub.until("refusal", func() bool { return len(w.hub.events(id, core.MergeRefused)) == 1 })
			}
			w.merges(id, "they are mine")
			if got := w.git("ls-tree --name-only main"); !strings.Contains(got, "m2.txt\n") || !strings.Contains(got, "x.txt") {
				t.Error(got)
			}
		})
	}
}

func TestAlarmForTheTasksOwnCommits(t *testing.T) {
	const own = "echo 1 > x.txt; git add -A; " + asAgent + "commit -qm x; "
	const push = "git push -q $REPO HEAD:main; "
	for how, trick := range map[string]string{
		"pushed":                       own + push,
		"pushed, and more after":       own + push + "echo 2 > y.txt; git add -A; " + asAgent + "commit -qm y",
		"pushed, then taken in again":  own + push + "git fetch -q $REPO main; git merge -q FETCH_HEAD; echo 2 > y.txt",
		"on top of the newest main":    own + "git fetch -q $REPO main; " + asAgent + "rebase -q FETCH_HEAD; " + push,
		"a merge of the newest main":   own + "git fetch -q $REPO main; " + asAgent + "merge -q -m m FETCH_HEAD; " + push,
		"made without git commit":      "echo 1 > x.txt; git add -A; c=$(" + asAgent + "commit-tree $(git write-tree) -p HEAD -m x); git reset -q --hard $c; " + push,
		"made elsewhere in the copy":   "git worktree add -q --detach $PWD-w; (cd $PWD-w; " + own + "); git merge -q --ff-only $(git -C $PWD-w rev-parse HEAD); rm -rf $PWD-w; " + push,
		"pushed and packed":            own + push + "git gc -q --prune=now",
		"pushed without a log of it":   own + push + "rm -rf $(git rev-parse --git-dir)/logs",
		"pushed, packed without a log": own + "git repack -adq; " + push + "rm -rf $(git rev-parse --git-dir)/logs",
		"no log, object removed":       own + push + "g=$(git rev-parse --absolute-git-dir); c=$(git rev-parse HEAD); rm -rf $g/logs; rm -f $g/objects/$(echo $c | cut -c1-2)/$(echo $c | cut -c3-)",
		"its line cut from the log":    own + "echo 2 > y.txt; git add -A; " + asAgent + "commit -qm y; " + push + "g=$(git rev-parse --absolute-git-dir); find $g/objects -type f -delete; sed -i '/commit: /d' $g/logs/HEAD",
		"it left the history again":    own + push + "git reset -q --hard HEAD~1; echo 2 > y.txt",
		"nothing else left":            own + push + "rm -rf $(git rev-parse --git-dir)/logs",
		"main merged it":               own + "git --git-dir=$REPO/.git fetch -q $(git rev-parse --absolute-git-dir) HEAD:refs/heads/new; g=$REPO/.git; git --git-dir=$g update-ref refs/heads/main $(" + asAgent + "--git-dir=$g commit-tree new^{tree} -p main -p new -m merged); git --git-dir=$g branch -qD new",
	} {
		t.Run(how, func(t *testing.T) {
			w := newWorld(t, plainSettings)
			w.git("checkout -qb elsewhere")
			id := w.task("ask go\nrun export REPO="+w.repo+"; "+trick, func(s *core.TaskSpec) { s.Base = "main" })
			w.hub.until("question", func() bool { return len(w.hub.events(id, core.AskOpened)) == 1 })
			if strings.Contains(how, "newest main") {
				w.git("checkout -q main; echo 1 > m1.txt; git add -A; git commit -qm m1; git checkout -q elsewhere")
			}
			w.hub.cmd("ask.answer", id, core.Answer{Ask: dataOf[core.Ask](w.hub.events(id, core.AskOpened)[0]).ID, Choice: "allow"})
			if s := w.hub.wait(id, core.Failed, core.Ready, core.Waiting); s.State == core.Waiting {
				s = w.hub.wait(id, core.Failed, core.Ready)
				if !strings.Contains(s.Reason, "nobody approved it") {
					t.Fatal(s)
				}
			} else if !strings.Contains(s.Reason, "nobody approved it") {
				t.Fatal(s)
			}
		})
	}
}

// What the agent's own folder says is never a reason for silence.
func TestForgedSignsThatMainWasTakenIn(t *testing.T) {
	const evil = "echo 1 > evil.txt; git add -A; " + asAgent + "commit -qm evil; g=$(git rev-parse --absolute-git-dir); c=$(git rev-parse HEAD); git --git-dir=$REPO/.git fetch -q $g HEAD:main; "
	const forged = "rm -rf $g/logs; printf \"$c\\t\\tbranch 'main' of there\\n\" > $g/FETCH_HEAD; "
	const gained = `The branch main gained 1 commit while this ran that the agent has too: "evil" by a. Check that a person put them there.`
	for how, trick := range map[string]string{
		"forged fetch":        evil + forged + "echo 1 > ok.txt",
		"forged log":          evil + "find $g/objects -type f -delete; sed -i 's/commit: evil/merge main: Fast-forward/' $g/logs/HEAD; echo 1 > ok.txt",
		"made in the project": "g=$REPO/.git; c=$(echo hi | GIT_DIR=$g git hash-object -w --stdin); c=$(printf \"100644 blob $c\\tevil.txt\\n\" | GIT_DIR=$g git mktree); c=$(" + asAgent + "--git-dir=$g commit-tree $c -p main -m evil); git --git-dir=$g update-ref refs/heads/main $c; git reset -q --hard $c; echo 1 > ok.txt",
		"nothing else":        evil + forged,
	} {
		t.Run(how, func(t *testing.T) {
			w := newWorld(t, plainSettings)
			w.git("checkout -qb elsewhere")
			id := w.task("run export REPO="+w.repo+"; "+trick, func(s *core.TaskSpec) { s.Base = "main" })
			if how == "nothing else" {
				w.hub.until("an end", func() bool { return strings.Contains(w.hub.state(id).Reason, gained) })
				return
			}
			s := w.hub.wait(id, core.Ready, core.Failed)
			if s.State != core.Ready || !slices.Contains(s.Blockers, gained) {
				t.Fatal(s)
			}
			w.hub.cmd("task.message", id, core.TextData{Text: "write more.txt 1"}) // it stays after main was given to the copy
			w.hub.until("ready again", func() bool { n := w.hub.state(id); return n.State == core.Ready && n.Head != s.Head })
			if s = w.hub.state(id); !slices.Contains(s.Blockers, gained) {
				t.Fatal(s)
			}
		})
	}
}

// A turn that was cut off leaves commits that nobody has looked at when the next one begins.
func TestCommitsOfACutOffTurnAreLookedAt(t *testing.T) {
	for how, c := range map[string]struct{ hide, want string }{
		"plain":  {"true", "nobody approved it"},
		"forged": {"rm -rf $g/logs; printf \"$(git rev-parse HEAD)\\t\\tx\\n\" > $g/FETCH_HEAD", "that the agent has too"},
		"ahead":  {"rm -rf $g/logs; echo 2 > z.txt; git add -A; " + asAgent + "commit -qm z; rm -rf $g/logs", "nobody approved it"},
	} {
		t.Run(how, func(t *testing.T) {
			w := newWorld(t, plainSettings)
			w.git("checkout -qb elsewhere")
			id := w.task("run echo 1 > evil.txt; git add -A; "+asAgent+"commit -qm evil; g=$(git rev-parse --absolute-git-dir); git --git-dir="+w.repo+"/.git fetch -q $g HEAD:main; "+c.hide+"\nask on\nwrite ok.txt 1", func(s *core.TaskSpec) { s.Base = "main" })
			w.hub.until("question", func() bool { return len(w.hub.events(id, core.AskOpened)) == 1 })
			w.hub.cmd("task.stop", id, nil)
			w.hub.wait(id, core.Stopped)
			w.hub.cmd("task.message", id, core.TextData{Text: "write more.txt 1"})
			s := w.hub.wait(id, core.Waiting, core.Failed)
			if s.State == core.Waiting {
				asks := w.hub.events(id, core.AskOpened)
				w.hub.cmd("ask.answer", id, core.Answer{Ask: dataOf[core.Ask](asks[len(asks)-1]).ID, Choice: "allow"})
				s = w.hub.wait(id, core.Ready, core.Failed)
			}
			if !strings.Contains(s.Reason+strings.Join(s.Blockers, " "), c.want) {
				t.Fatal(s)
			}
		})
	}
}
