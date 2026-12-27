package engine

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gatehouse/internal/core"
)

// merge puts an approved change on its base branch, or says why not. Before it touches anything it saves what it is
// about to do; the next life asks git whether it happened (settle).
func (e *Engine) merge(ctx context.Context, t *Task) error {
	p := e.project(t.Spec.Project)
	if t.Merge != nil {
		if err := e.settle(ctx, t, p); err != nil {
			return err
		}
	}
	done, err := e.mergeTurn(ctx, t, p)
	if err != nil {
		return err
	}
	defer done()
	for round := 0; round < 10; round++ {
		if t = e.task(t.Spec.ID); t.State != core.Merging {
			return nil
		}
		if t.Approval == nil {
			return e.ready(ctx, t, "")
		}
		b, err := e.base(ctx, p, t)
		if err == nil && b.hosted {
			if err = e.fetchBase(ctx, p, b); err != nil {
				return e.refuse(ctx, t, "The remote could not be reached: "+sentence(err.Error()))
			}
			b, err = e.base(ctx, p, t)
		}
		if err != nil {
			return err
		}
		if b.hosted && t.PR != "" { // a merge queue may have merged it since the last approval
			if pr, err := e.view(ctx, p, t.PR); err == nil && pr.merged(t.Head) {
				return e.recordHosted(ctx, t, p, b, pr)
			}
		}
		if err := e.leaked(ctx, p, t, b, p.Path, t.Head); err != nil {
			return err
		} else if now := e.task(t.Spec.ID); len(now.Taken) > len(t.Taken) {
			return e.recheck(now, "The branch "+b.name+" gained commits that are in this change too, so everything is checked again.")
		}
		if moved, err := e.moved(ctx, t); err != nil {
			return err
		} else if moved {
			return e.recheck(t, "Files in the task's folder changed after the approval, so everything is checked again.")
		}
		if !e.git.contains(ctx, p.Path, t.Head, b.tip) && (t.Trial == nil || t.Trial.Head != t.Head || t.Trial.Base != b.tip) {
			if stop, err := e.try(ctx, t, p, b); stop || err != nil {
				return err
			}
			continue // the checks took a while, so look at everything again
		}
		if ok, blocks := Decide(e.facts(ctx, p, t, b)); !ok {
			var why []string
			for _, k := range blocks {
				if k.Code == "check_missing" || k.Code == "review_wanted" {
					return e.recheck(t, "The project's checks changed after the approval, so everything is checked again.")
				}
				why = append(why, k.Text)
			}
			return e.refuse(ctx, t, why...)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		what := t.Head
		if t.Trial != nil && t.Trial.Base == b.tip {
			what = t.Trial.Commit
		}
		if err := e.verify(ctx, p, what, b.tip); err != nil {
			return err
		}
		act := e.mergeLocal
		if b.hosted {
			act = e.mergeHosted
		}
		if again, err := act(ctx, t, p, b); err != nil || !again {
			return err
		}
	}
	return e.refuse(ctx, t, "The base branch keeps moving faster than the checks can run. Approve again when it is quieter.")
}

// mergeTurn lets the merges into one project go one after the other, each with its checks: side by side, every merge
// would make the others test all over again. Pull requests are left out, because they can wait on GitHub for hours.
func (e *Engine) mergeTurn(ctx context.Context, t *Task, p core.Project) (done func(), err error) {
	if b, err := e.base(ctx, p, t); err != nil || b.hosted {
		return func() {}, err
	}
	l, _ := repoLocks.LoadOrStore(p.Path+"\x00merge", &sync.Mutex{})
	turn := l.(*sync.Mutex)
	told := false
	for ; !turn.TryLock(); told = true {
		if why := "Waiting for another change to be merged first."; !told && t.Reason != why {
			if err := e.save(t, func(t *Task, x *tx) error { t.move(x, system, core.Merging, why); return nil }); err != nil {
				return nil, err
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	if told {
		err = e.save(t, func(t *Task, x *tx) error { t.move(x, system, core.Merging, ""); return nil })
	}
	if err != nil {
		turn.Unlock()
	}
	return turn.Unlock, err
}

// fetchBase asks the remote for its newest base branch. It lands in a ref of our own (see farRef), so a fetch that is
// killed leaves nothing behind that the person's git would trip over.
func (e *Engine) fetchBase(ctx context.Context, p core.Project, b baseInfo) error {
	l, _ := repoLocks.LoadOrStore(p.Path+"\x00fetch", &sync.Mutex{}) // two at once would trip over each other's locks
	l.(*sync.Mutex).Lock()
	defer l.(*sync.Mutex).Unlock()
	ref := e.farRef(b.name)
	if err := e.unlockKeep(ctx, p, ref); err != nil {
		return err
	}
	_, err := e.git.run(ctx, p.Path, "fetch", "-q", "--no-tags", "--refmap=", "--no-write-fetch-head", "--no-recurse-submodules", "--no-auto-maintenance", "origin", "+refs/heads/"+b.name+":"+ref)
	return err
}

// farRef is where this home keeps what it last fetched of a base branch. No other home writes there.
func (e *Engine) farRef(branch string) string {
	return "refs/gatehouse/from-" + e.homeID + "/" + branch
}

// refuse keeps the change as it is and hands it back to a person.
func (e *Engine) refuse(ctx context.Context, t *Task, why ...string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := e.save(t, func(t *Task, x *tx) error {
		x.emit(t.Spec.ID, system, core.MergeRefused, core.Refusal{Head: t.Head, Why: why})
		t.voidApproval(x, t.Head)
		t.Merge = nil
		return nil
	}); err != nil {
		return err
	}
	return e.ready(ctx, t, e.task(t.Spec.ID).withKept("It was not merged. "+strings.Join(why, " ")))
}

func (e *Engine) recheck(t *Task, why string) error {
	return e.save(t, func(t *Task, x *tx) error {
		x.emit(t.Spec.ID, system, core.MergeRefused, core.Refusal{Head: t.Head, Why: []string{why}})
		t.voidApproval(x, t.Head)
		t.move(x, system, core.Checking, why)
		return nil
	})
}

// try builds the real merge with a base that has moved on and runs the checks on it. stop means the task went
// somewhere else because of what that showed.
func (e *Engine) try(ctx context.Context, t *Task, p core.Project, b baseInfo) (stop bool, err error) {
	commit, conflicts, err := e.combine(ctx, t, p, b)
	if err != nil {
		return true, err
	}
	if len(conflicts) > 0 {
		list := oneLine(strings.Join(conflicts, ", "), 500)
		if t.Tries >= maxTries {
			return true, e.refuse(ctx, t, "The change does not fit with the newest "+b.name+" (both changed "+list+").")
		}
		return true, e.goBack(t, "The change does not fit with the newest "+b.name+", so the agent is fitting it in.",
			fmt.Sprintf("Since you started, %s has moved, and your change conflicts with it in: %s.\nThe newest %s has just been merged into your folder, with the conflicts marked in those files. "+
				"Edit them so that both sides keep working and no conflict marks are left. The merge is committed for you.", b.name, list, b.name))
	}
	trial := &Trial{Head: t.Head, Base: b.tip, Commit: commit, Results: []core.CheckResult{}}
	var unseen []core.CheckResult // red now, and not something the person approved knowing about
	notOurs, err := e.runChecks(ctx, t, commit, required(t, b), func(r core.CheckResult) error {
		trial.Results = append(trial.Results, r)
		if !r.OK && !slices.ContainsFunc(t.Results, func(old core.CheckResult) bool { return old.Name == r.Name && !old.OK }) {
			unseen = append(unseen, r)
		}
		return e.save(t, func(t *Task, x *tx) error { x.emit(t.Spec.ID, system, core.CheckDone, r); return nil })
	})
	if err != nil {
		return true, err
	}
	if err := e.save(t, func(t *Task, _ *tx) error { t.Trial = trial; return nil }); err != nil {
		return true, err
	}
	switch {
	case len(unseen) == 0:
		return false, nil
	case notOurs || t.Tries >= maxTries:
		return true, e.refuse(ctx, t, fmt.Sprintf("Together with the newest %s, the check %q does not pass.", b.name, unseen[0].Name))
	}
	return true, e.goBack(t, "Together with the newest "+b.name+" the checks do not pass, so the agent is fixing that.",
		fmt.Sprintf("Since you started, %s has moved. Your change passes its checks alone, but not together with what is on %s now, which has just been merged into your folder.\n\n%s", b.name, b.name, checkNote(unseen)))
}

// goBack is sendBack for an approved change, so it also says that the merge did not happen.
func (e *Engine) goBack(t *Task, reason, note string) error {
	if err := e.save(t, func(t *Task, x *tx) error {
		x.emit(t.Spec.ID, system, core.MergeRefused, core.Refusal{Head: t.Head, Why: []string{reason}})
		t.Combine = "wanted"
		return nil
	}); err != nil {
		return err
	}
	return e.sendBack(t, reason, note)
}

// mergeBase merges the newest base into the task's own copy, conflicts and all, for the agent to sort out. We do it,
// because many agents may not write to a git folder.
func (e *Engine) mergeBase(ctx context.Context, t *Task, b baseInfo) error {
	if t.Combine == "" {
		return nil
	}
	w, err := e.own(ctx, t)
	if err != nil {
		return err
	}
	defer e.hold(w)()
	clear := func() {
		for _, n := range merging {
			os.Remove(filepath.Join(w.admin, n))
		}
	}
	clear()
	defer clear()
	start := [][]string{{"update-ref", "--no-deref", "HEAD", t.Head}, {"read-tree", "--reset", t.Head}, {"update-index", "-q", "--refresh"}}
	if t.Combine == "begun" { // cut off part way: start again from what was there
		start = append(start[:1], []string{"reset", "-q", "--hard"}, []string{"clean", "-qfd"}) // everything of the agent's is in t.Head
	} else if err := e.save(t, func(t *Task, _ *tx) error { t.Combine = "begun"; return nil }); err != nil {
		return err
	}
	for _, args := range start {
		var ge *gitError // --refresh says so when a file differs
		if _, err := e.git.in(ctx, w, args...); err != nil && (args[0] != "update-index" || !errors.As(err, &ge)) {
			return err
		}
	}
	_, merr := e.git.in(ctx, w, "merge", "-q", "--no-ff", "--no-commit", "--no-autostash", b.tip)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if _, err := os.Stat(filepath.Join(w.admin, "MERGE_HEAD")); err != nil && merr != nil {
		return fmt.Errorf("the newest %s could not be merged into the task's folder: %w", b.name, merr)
	} else if err == nil {
		if err := showMerge(t, w); err != nil {
			return err
		}
	}
	syncTree(w.dir)
	return e.save(t, func(t *Task, _ *tx) error { t.Combine = ""; return nil })
}

// combine merges the head into the base's tip in a private copy.
func (e *Engine) combine(ctx context.Context, t *Task, p core.Project, b baseInfo) (commit string, conflicts []string, err error) {
	w, err := e.addTree(ctx, p, scratch(t, "merge"), "", b.tip)
	if err != nil {
		return "", nil, err
	}
	defer removeTree(w)
	env := append(w.env(), e.git.identity(ctx, p.Path, t.Approver.Name)...)
	_, merr := e.git.call(ctx, w.dir, gitCall{env: env}, "merge", "-q", "--no-ff", "--no-commit", "--no-autostash", t.Head)
	if out, err := e.git.in(ctx, w, "diff", "--name-only", "--diff-filter=U", "-z"); err != nil {
		return "", nil, err
	} else if conflicts = strings.FieldsFunc(out, func(r rune) bool { return r == 0 }); len(conflicts) > 0 {
		return "", conflicts, nil
	}
	if merr != nil {
		return "", nil, fmt.Errorf("the change could not be combined with %s: %w", b.name, merr)
	}
	tree, err := e.git.in(ctx, w, "write-tree")
	if err != nil {
		return "", nil, err
	}
	out, err := e.git.call(ctx, w.dir, gitCall{stdin: mergeMessage(t), env: env}, "commit-tree", tree, "-p", b.tip, "-p", t.Head)
	if commit = strings.TrimSpace(out); err == nil {
		_, err = e.git.in(ctx, w, "update-ref", "--no-deref", "HEAD", commit)
	}
	if err == nil {
		err = e.keep(ctx, p, w, keepRef(t.Spec.ID+".trial"))
	}
	return commit, nil, err
}

func mergeMessage(t *Task) string {
	msg := "Merge: " + oneLine(t.Spec.Title, 200) + "\n\nGatehouse task " + t.Spec.ID + "\n"
	if t.Approver.Name != "" {
		msg += "Approved by " + oneLine(t.Approver.Name, 100) + "\n"
	}
	return msg
}

// ---- Merging on this machine ----

func (e *Engine) mergeLocal(ctx context.Context, t *Task, p core.Project, b baseInfo) (again bool, err error) {
	of := t.Head
	if t.Trial != nil && t.Trial.Head == t.Head && t.Trial.Base == b.tip {
		of = t.Trial.Commit
	}
	commit, err := e.git.call(ctx, p.Path, gitCall{stdin: mergeMessage(t), env: e.git.identity(ctx, p.Path, t.Approver.Name)},
		"commit-tree", of+"^{tree}", "-p", b.tip, "-p", t.Head)
	if err != nil {
		return false, err
	}
	commit = strings.TrimSpace(commit)
	if why, err := e.stands(ctx, t); err != nil {
		return false, err
	} else if why != "" {
		return false, e.refuse(ctx, t, why)
	}
	l := e.repoLock(p)
	l.Lock()
	defer l.Unlock()
	safe := context.WithoutCancel(ctx) // from here a normal shutdown waits for git to finish
	if dir, err := e.mendFolder(safe, p); err != nil {
		return false, e.refuse(ctx, t, halfText(dir, err))
	}
	dir, trouble := e.openIn(ctx, p, b)
	if trouble != "" {
		return false, e.refuse(ctx, t, trouble)
	}
	m := &Merge{Task: t.Spec.ID, Old: b.tip, Commit: commit, Dir: dir}
	if err := e.lookBefore(safe, m); err != nil {
		return false, err
	}
	if err := e.save(t, func(t *Task, _ *tx) error { t.Merge = m; return nil }); err != nil {
		return false, err
	}
	hit("merge.saved")
	why, half := e.advance(safe, p, b.ref, m)
	hit("merge.done")
	if now := e.git.tip(safe, p.Path, b.ref); now == commit || e.git.contains(safe, p.Path, now, commit) {
		e.syncFiles(safe, p, dir, b.tip, commit)
		return false, e.landed(t, commit, b.name, half)
	} else if now != b.tip {
		return true, e.save(t, func(t *Task, _ *tx) error { t.Merge = nil; return nil }) // someone else was first: judge again
	}
	return false, e.refuse(safe, t, strings.TrimSpace(cmp.Or(why, "Git did not move "+b.name+".")+" "+half))
}

func (e *Engine) landed(t *Task, commit, base, half string) error {
	return e.save(t, func(t *Task, x *tx) error {
		t.Merge.Commit = commit
		x.emit(t.Spec.ID, system, core.Merged, core.MergeResult{Head: t.Head, Commit: commit, Base: base, URL: t.PR})
		why := "Merged into " + base + "."
		if t.StopLate {
			why += " The stop came too late: the merge was already under way."
		}
		t.move(x, system, core.Done, t.withKept(strings.TrimSpace(why+" "+half)))
		return nil
	})
}

// openIn finds the folder that has the base branch open, "" when none has. That folder's files must move together
// with the branch, or it would look as if the person had undone the change.
func (e *Engine) openIn(ctx context.Context, p core.Project, b baseInfo) (dir, trouble string) {
	out, err := e.git.run(ctx, p.Path, "worktree", "list", "--porcelain")
	if err != nil {
		return "", sentence(err.Error())
	}
	common, err := e.commonDir(ctx, p)
	if err != nil {
		return "", sentence(err.Error())
	}
	var at string
	var open []string
	for _, l := range strings.Split(out, "\n") {
		if d, ok := strings.CutPrefix(l, "worktree "); ok {
			at = filepath.FromSlash(d)
		} else if l == "branch "+b.ref {
			open = append(open, at)
		}
	}
	admins, _ := filepath.Glob(filepath.Join(common, "worktrees", "*"))
	for _, a := range append(admins, common) {
		for _, f := range []string{"rebase-merge/head-name", "rebase-apply/head-name"} {
			if s, err := os.ReadFile(filepath.Join(a, f)); err == nil && strings.TrimSpace(string(s)) == b.ref {
				return "", "You are in the middle of a git rebase of " + b.name + ". Finish it, then approve again."
			}
		}
	}
	if len(open) == 0 {
		return "", ""
	}
	if len(open) > 1 {
		return "", "The branch " + b.name + " is open in more than one folder (" + strings.Join(open, ", ") + "). Switch one of them to another branch, then approve again."
	}
	if _, err := os.Stat(open[0]); err != nil {
		return "", "The branch " + b.name + " is open in the folder " + open[0] + ", which cannot be reached now. Connect it, then approve again."
	}
	return open[0], ""
}

// lookBefore notes which files of the change are not as git has them, before a merge begins.
func (e *Engine) lookBefore(ctx context.Context, m *Merge) error {
	defer func() { m.At = time.Now() }()
	if m.Dir == "" {
		return nil
	}
	raw, err := e.git.run(ctx, m.Dir, "diff-tree", "-r", "--raw", "--ignore-submodules=none", "--no-renames", "--no-abbrev", "-z", m.Old, m.Commit)
	if err != nil {
		return err
	}
	staged, err := e.git.run(ctx, m.Dir, "diff-index", "--cached", "--name-only", "--ignore-submodules=none", "--no-renames", "-z", "HEAD")
	if err != nil {
		return err
	}
	inIndex := map[string]bool{}
	for name := range strings.SplitSeq(staged, "\x00") {
		inIndex[name] = true
	}
	changes := parseRaw(raw)
	has, kinds := e.blobsOf(ctx, m.Dir, changes), e.kindsIn(ctx, m.Dir)
	m.Before = map[string]string{}
	var doubt []rawChange
	for _, c := range changes {
		if inIndex[c.path] {
			m.Staged = append(m.Staged, c.path)
		}
		is := has[c.path]
		if c.oldMode == "160000" || is == c.oldSHA && (is == "" || kinds.mode(m.file(c.path), c.oldMode) == c.oldMode) {
			continue
		}
		if m.Before[c.path] = is; is != "" && c.oldSHA != "" {
			doubt = append(doubt, c)
		}
	}
	return e.inParts(ctx, m.Dir, doubt, func(part []rawChange) error {
		whole, _ := e.written(ctx, m.Dir, m.Old, oldFiles(part))
		for _, c := range part {
			if b, ok := whole[c.path]; ok && bytes.Equal(b, contentOf(m.file(c.path))) && kinds.mode(m.file(c.path), c.oldMode) == c.oldMode {
				delete(m.Before, c.path) // as git wrote it, though git would not commit it like that
			}
		}
		return nil
	})
}

// advance moves the base branch from m.Old to m.Commit, only if it is still at m.Old. Work in the person's folder that
// is not saved in git is never touched: git refuses when the change needs one of those files, and keeps the rest.
// Once git has begun, nothing it says ends this: only a look at the folder does, which has to be as before or as merged.
// half tells the person about a folder that is neither, "" when all is well.
func (e *Engine) advance(ctx context.Context, p core.Project, ref string, m *Merge) (why, half string) {
	dir := m.Dir
	args := []string{"update-ref", "-m", "gatehouse: merge", ref, m.Commit, m.Old}
	if dir != "" {
		if at, _ := e.git.run(ctx, dir, "symbolic-ref", "-q", "HEAD"); at != ref || e.git.tip(ctx, dir, "HEAD") != m.Old {
			return "The folder " + dir + " was switched to something else at the same moment. Approve again.", ""
		}
		if files := e.inTheWay(ctx, dir, m.Old, m.Commit); len(files) > 0 {
			return "The folder " + dir + " has files of yours where this change adds its own: " + oneLine(strings.Join(files, ", "), 500) + ". Move them away, then approve again. Nothing of yours was touched.", ""
		}
		if why := e.tooFull(ctx, dir, m.Old, m.Commit); why != "" {
			return why, ""
		}
		admin, err := e.git.run(ctx, dir, "rev-parse", "--absolute-git-dir")
		if lock := filepath.Join(filepath.FromSlash(admin), "index.lock"); err == nil && isThere(lock) {
			return "Another git program is busy in " + dir + ", or left the file " + lock + " behind. When it has finished, approve again. Nothing was touched.", ""
		}
		args = []string{"merge", "-q", "--ff-only", "--no-overwrite-ignore", "--no-autostash", "--no-stat", "--no-squash", m.Commit}
	}
	hit("merge.git")
	_, err := e.git.call(ctx, cmp.Or(dir, p.Path), gitCall{limit: time.Hour, alone: true}, args...)
	if err != nil {
		why = whyNot(dir, err)
	}
	if err := e.putRight(ctx, p, ref, m, time.Now(), err == nil); err != nil {
		return why, halfText(dir, err)
	} else if why != "" && dir != "" {
		why += " Nothing of yours was touched: the folder is as it was."
	}
	return why, ""
}

func isThere(file string) bool {
	_, err := os.Lstat(file)
	return err == nil
}

// whyNot puts what git said when it could not update a folder into words.
func whyNot(dir string, err error) string {
	var ge *gitError
	if dir == "" || !errors.As(err, &ge) {
		return sentence(err.Error())
	}
	var files []string
	for _, l := range strings.Split(ge.text, "\n") {
		if f, ok := strings.CutPrefix(l, "\t"); ok {
			files = append(files, f)
		}
	}
	if len(files) > 0 {
		return "The folder " + dir + " has changes of yours that are not saved in git, in files this change also edits: " +
			oneLine(strings.Join(files, ", "), 500) + ". Commit them or put them aside (git stash), then approve again."
	}
	if ge.text == "" {
		return "Git was stopped while it updated the folder " + dir + ". Approve again."
	}
	lines := strings.Split(hidePasswords(ge.text), "\n")
	first := lines[max(0, slices.IndexFunc(lines, func(l string) bool { return !strings.HasPrefix(l, "warning: ") }))]
	why := "Git could not update the folder " + dir + ": " + sentence(oneLine(strings.TrimPrefix(strings.TrimPrefix(first, "error: "), "fatal: "), 300))
	if strings.Contains(ge.text, "unable to write") || strings.Contains(ge.text, "No space left") {
		why += " The disk may be full."
	}
	return why + " Approve again when the cause is gone."
}

// inTheWay lists files the change adds that already exist without git knowing them, ignored ones included.
func (e *Engine) inTheWay(ctx context.Context, dir, old, commit string) (files []string) {
	raw, err := e.git.run(ctx, dir, "diff-tree", "-r", "--raw", "--ignore-submodules=none", "--no-renames", "-z", "--diff-filter=A", old, commit)
	if err != nil {
		return nil // the merge itself will say what is wrong
	}
	for _, c := range parseRaw(raw) {
		parts := strings.Split(c.path, "/")
		for n := range parts {
			at := strings.Join(parts[:n+1], "/")
			st, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(at)))
			if err != nil {
				break
			}
			if n == len(parts)-1 || !st.IsDir() {
				// Fine if git knows it: a file, link or folder of the old version that this change replaces.
				if known, _ := e.git.run(ctx, dir, "ls-files", "--", ":(top,literal)"+at); known == "" {
					files = append(files, at)
				}
				break
			}
		}
	}
	return files
}

// syncFiles forces what the merge wrote, in git and in the person's folder, to disk before the log says it is merged.
func (e *Engine) syncFiles(ctx context.Context, p core.Project, dir, old, commit string) {
	if common, err := e.commonDir(ctx, p); err == nil {
		defer syncTree(common)
	}
	if dir == "" {
		return
	}
	raw, _ := e.git.run(ctx, p.Path, "diff-tree", "-r", "--raw", "--ignore-submodules=none", "--no-renames", "-z", old, commit)
	changes := parseRaw(raw)
	if len(changes) > 200 {
		syncTree(dir)
		return
	}
	for _, c := range changes {
		full := filepath.Join(dir, filepath.FromSlash(c.path))
		for _, x := range []string{full, filepath.Dir(full)} {
			if st, err := os.Lstat(x); err != nil || !st.Mode().IsRegular() && !st.IsDir() {
				continue
			}
			if f, err := os.Open(x); err == nil {
				f.Sync()
				f.Close()
			}
		}
	}
}

// settle works out from git what became of a merge the last life had begun, and leaves the task either merged or
// with nothing begun.
func (e *Engine) settle(ctx context.Context, t *Task, p core.Project) error {
	b, err := e.base(ctx, p, t)
	if err != nil {
		return err
	}
	if t.Merge.Hosted {
		return e.settleHosted(ctx, t, p, b)
	}
	l := e.repoLock(p)
	l.Lock()
	defer l.Unlock()
	ctx = context.WithoutCancel(ctx)
	m := t.Merge
	half := ""
	if err := e.putRight(ctx, p, b.ref, m, e.endOf(m), false); err != nil {
		half = halfText(m.Dir, err)
	}
	if tip := e.git.tip(ctx, p.Path, b.ref); tip == m.Commit || e.git.contains(ctx, p.Path, tip, m.Commit) {
		e.syncFiles(ctx, p, m.Dir, m.Old, m.Commit)
		return e.landed(t, m.Commit, b.name, half)
	}
	return e.save(t, func(t *Task, _ *tx) error { t.Merge = nil; return nil })
}

// halfOf is where a merge is noted that left the person's folder half changed and could not be put right yet.
func halfOf(p core.Project) string { return "half:" + p.ID }

func halfStart(dir string) string {
	return "The folder " + dir + " is still half changed by a merge that git did not finish."
}

func halfText(dir string, err error) string {
	return halfStart(dir) + " Gatehouse keeps trying to put it right, and says so here when that is done. What stops it now: " + sentence(err.Error())
}

// endOf says until when the git of a merge can have been at work that nobody saw the end of.
func (e *Engine) endOf(m *Merge) time.Time {
	if m.At.After(e.born) {
		return time.Now()
	}
	return e.born
}

// putRight makes sure that the folder is as it was before a git of ours moved ref for m, or as merged, and repairs it
// when that git died or failed part way. It was at work from m.At until ended, and done says that it reported success. What cannot be repaired now is noted, and
// mendFolder tries again. The caller holds the repoLock.
func (e *Engine) putRight(ctx context.Context, p core.Project, ref string, m *Merge, ended time.Time, done bool) error {
	if e.metaValue(halfOf(p)) != "" { // the last life had begun with it already
		_, err := e.mendFolder(ctx, p)
		return err
	}
	half := *m
	half.Ref, half.Work, half.Done = ref, []span{{m.At, ended}}, done
	return e.tryRepair(ctx, p, &half)
}

// mendFolder tries again to put right what putRight could not, and says which folder it is about.
func (e *Engine) mendFolder(ctx context.Context, p core.Project) (dir string, err error) {
	note := e.metaValue(halfOf(p))
	if note == "" {
		return "", nil
	}
	var m Merge
	if err := json.Unmarshal([]byte(note), &m); err != nil {
		return p.Path, err
	}
	for i := range m.Work {
		if m.Work[i].To.IsZero() {
			m.Work[i].To = e.born
		}
	}
	if err := e.tryRepair(ctx, p, &m); err != nil {
		return m.Dir, err
	}
	e.tellHalf(p, m.Dir, "")
	return m.Dir, nil
}

// tellHalf brings what the tasks say about a half changed folder up to date. No text means that it is right again.
func (e *Engine) tellHalf(p core.Project, dir, text string) {
	for _, i := range e.Tasks() {
		if i.Project != p.ID || i.State != core.Ready && i.State != core.Done || !strings.Contains(i.Reason, halfStart(dir)) {
			continue
		}
		e.commit(i.ID, "", func(t *Task, x *tx) error {
			before, _, ok := strings.Cut(t.Reason, halfStart(dir))
			if !ok || t.State != i.State {
				return nil
			}
			now := cmp.Or(text, map[bool]string{true: "The folder " + dir + " is as it was again. Approve again.", false: "The folder " + dir + " is right again."}[t.State == core.Ready])
			if now = t.withKept(before + now); t.Reason != now {
				t.Reason = now
				t.tell(x, system, t.Reason)
			}
			return nil
		})
	}
}

// mendFolders does so for every project, for as long as there is something to put right.
func (e *Engine) mendFolders(ctx context.Context) {
	said := map[string]string{}
	for ctx.Err() == nil {
		e.mu.Lock()
		projects := slices.Collect(maps.Values(e.projects))
		e.mu.Unlock()
		for _, p := range projects {
			if e.metaValue(halfOf(p)) == "" {
				continue
			}
			l := e.repoLock(p)
			l.Lock()
			why := ""
			if dir, err := e.mendFolder(context.WithoutCancel(ctx), p); err != nil {
				if why = halfText(dir, err); why != said[p.ID] {
					e.log.Warn(why)
					e.tellHalf(p, dir, why)
				}
			}
			l.Unlock()
			said[p.ID] = why
		}
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
}

// tryRepair repairs the folder of m, or notes what is left.
func (e *Engine) tryRepair(ctx context.Context, p core.Project, m *Merge) (err error) {
	m.Kept = cmp.Or(m.Kept, filepath.Join(e.home, "kept", time.Now().Format("2006-01-02-")+newID()))
	again := true
	for n := 0; again && n < 4; n++ {
		begun := false
		err = e.pickUp(ctx, p, m, func() error {
			begun = true
			if m.Work = append(m.Work, span{From: time.Now()}); len(m.Work) > 12 {
				m.Work = slices.Delete(m.Work, 1, 2)
			}
			note := *m
			note.Done = false // from here a new life has to look at everything again
			b, _ := json.Marshal(note)
			return e.setMeta(halfOf(p), string(b))
		})
		if begun {
			m.Work[len(m.Work)-1].To = time.Now()
		}
		if begun && err == nil {
			e.syncFiles(ctx, p, m.Dir, m.Old, m.Commit)
		}
		var ge *gitError
		again = begun && errors.As(err, &ge) && ge.text == "" // the git that repairs can be killed too
	}
	if isDir(m.Kept) && e.task(m.Task) != nil {
		if err := writeKeptList(m); err != nil {
			e.log.Warn(sentence(err.Error()))
		}
		err = errors.Join(err, e.commit(m.Task, "", func(t *Task, _ *tx) error {
			if !slices.Contains(t.Kept, m.Kept) {
				t.Kept = append(t.Kept, m.Kept)
			}
			return nil
		}))
	}
	note := ""
	if err != nil {
		b, _ := json.Marshal(m)
		note = string(b)
	}
	if e.metaValue(halfOf(p)) != note {
		err = errors.Join(err, e.setMeta(halfOf(p), note))
	}
	return err
}

// pickUp clears our locks and repairs the folder. It calls begin right before it changes a file.
func (e *Engine) pickUp(ctx context.Context, p core.Project, m *Merge, begin func() error) error {
	common, err := e.commonDir(ctx, p)
	if err != nil {
		return err
	}
	locks := []string{filepath.Join(common, filepath.FromSlash(m.Ref)+".lock"), filepath.Join(common, "packed-refs.lock"), filepath.Join(common, "HEAD.lock"),
		filepath.Join(common, "refs", "remotes", "origin", filepath.FromSlash(strings.TrimPrefix(m.Ref, "refs/heads/"))+".lock")}
	if m.Work[0].To.After(e.born) { // other gits of this life may be busy with that one
		locks = slices.Delete(locks, 1, 2)
	}
	index := ""
	if m.Dir != "" {
		admin, err := e.git.run(ctx, m.Dir, "rev-parse", "--absolute-git-dir")
		if err != nil {
			if list, lerr := e.git.run(ctx, p.Path, "worktree", "list", "--porcelain"); lerr == nil && !strings.Contains(list+"\n", "worktree "+filepath.ToSlash(m.Dir)+"\n") {
				return nil // the person has removed that folder
			}
			return err
		}
		index = filepath.Join(filepath.FromSlash(admin), "index.lock")
		locks = append(locks, index, filepath.Join(filepath.FromSlash(admin), "HEAD.lock"), filepath.Join(filepath.FromSlash(admin), "ORIG_HEAD.lock"))
	}
	e.clearLocks(ctx, p, m, locks)
	if m.Dir == "" {
		return nil
	}
	return e.repair(ctx, m, func() error {
		if isThere(index) {
			return fmt.Errorf("another git program is busy there, or left the file %s behind. Wait for it, or remove that file when no git is running", index)
		}
		return begin()
	})
}

// clearLocks removes lock files in the person's project that a git of ours left when it was killed. A lock is taken for
// ours only if all of this holds: it was made while a git of ours that has ended was at work for m, and after a moment
// no git but our own is at work anywhere in the project. A lock that fails one of these stays, and the person is told
// about it when it is in the way.
func (e *Engine) clearLocks(ctx context.Context, p core.Project, m *Merge, locks []string) {
	ours := func(l string) bool {
		st, err := os.Lstat(l)
		return err == nil && m.ours(st.ModTime())
	}
	if !slices.ContainsFunc(locks, ours) {
		return
	}
	out, err := e.git.run(ctx, p.Path, "worktree", "list", "--porcelain")
	if err != nil {
		return
	}
	dirs := []string{p.Path}
	for _, l := range strings.Split(out, "\n") {
		if d, ok := strings.CutPrefix(l, "worktree "); ok {
			dirs = append(dirs, filepath.FromSlash(d))
		}
	}
	mark := runVar + "=" + e.homeID // our own gits that are at work now do not count: they take none of these
	for end := time.Now().Add(time.Minute); time.Now().Before(end); {
		time.Sleep(lockWait)
		if gitRunningIn(dirs, mark) {
			continue
		}
		for _, l := range locks {
			if ours(l) {
				os.Remove(l)
			}
		}
		return
	}
}

var lockWait = 2 * time.Second

// repair finishes or undoes what git left half done in the person's folder. The files go to what the folder's own
// commit has, because the person may have committed or switched since. Nobody can know who wrote a file, so one rule
// decides what is deleted, in replace: only bytes that git holds. All else here can only make it touch fewer files:
// look says once, right after that git ended, which files may be the merge's doing, and one that has changed since
// is left alone.
func (e *Engine) repair(ctx context.Context, m *Merge, begin func() error) error {
	between := func(to string) ([]rawChange, error) {
		raw, err := e.git.run(ctx, m.Dir, "diff-tree", "-r", "--raw", "--ignore-submodules=none", "--no-renames", "--no-abbrev", "-z", m.Old, to)
		return parseRaw(raw), err
	}
	changes, err := between(m.Commit)
	if err != nil {
		return err
	}
	since, err := between("HEAD")
	if err != nil {
		return err
	}
	now := map[string]rawChange{}
	for _, c := range since {
		now[c.path] = c
	}
	out, err := e.git.run(ctx, m.Dir, "ls-files", "-s", "-t", "-z", "--full-name")
	if err != nil {
		return err
	}
	index, unseen := map[string]string{}, map[string]bool{}
	for _, l := range strings.Split(out, "\x00") {
		if meta, name, ok := strings.Cut(l, "\t"); ok {
			f := strings.Fields(meta)
			index[name] = f[1] + " " + f[2]
			unseen[name] = f[0] == "S" // the person has git leave it out of the folder (sparse checkout)
		}
	}
	wants := map[string]wanted{}
	for _, c := range changes {
		w := m.wants(c, now)
		if was, ok := m.Before[c.path]; w.mode == "160000" || ok && was == "" && !w.merged {
			w.file = "" // a submodule, or the person had deleted it
		}
		wants[c.path] = w
	}
	kinds, first := e.kindsIn(ctx, m.Dir), !m.Seen.Equal(e.born)
	if first {
		m.Left = map[string]string{}
		if err := e.giveBackAll(ctx, m, changes); err != nil {
			return err
		}
		if err := e.look(ctx, m, changes, wants, unseen, kinds); err != nil {
			return err
		}
		m.Seen = e.born
	}
	var entries strings.Builder
	var goes, stays []rawChange
	var freed, need int64
	var ids []string
	other := m.Commit // the version that does not belong there
	for _, c := range changes {
		w := wants[c.path]
		if w.merged {
			other = m.Old
		}
		if had := index[c.path]; !m.Done && !w.theirs && had != w.entry() && had == w.before() && !slices.Contains(m.Staged, c.path) {
			entries.WriteString(w.toIndex(c.path))
			index[c.path] = w.entry()
		}
		if !m.same(c.path) || w.theirs {
			delete(m.Left, c.path)
			continue
		}
		if st, err := os.Lstat(m.file(c.path)); err == nil {
			freed += onDisk(st.Size())
		}
		if w.file == "" {
			goes = append(goes, c)
		} else {
			stays = append(stays, c)
			ids = append(ids, w.file)
		}
	}
	// Git goes by the size that its index has for a file. When a file is right, but was of another size before, git
	// would call it changed for good, unless it is told of the file again.
	refresh := func() error {
		e.git.run(ctx, m.Dir, "update-index", "-q", "--refresh")
		out, err := e.git.run(ctx, m.Dir, "diff-files", "--name-only", "--no-ext-diff", "-z")
		if err != nil {
			return err
		}
		differ := map[string]bool{}
		for name := range strings.SplitSeq(out, "\x00") {
			differ[name] = true
		}
		var again strings.Builder
		for _, c := range changes {
			w := wants[c.path]
			if _, his := m.Before[c.path]; differ[c.path] && !his && w.file != "" && index[c.path] == w.entry() && !unseen[c.path] && isThere(m.file(c.path)) {
				again.WriteString(w.toIndex(c.path))
			}
		}
		if again.Len() == 0 {
			return nil
		} else if err := begin(); err != nil {
			return err
		}
		_, err = e.git.call(ctx, m.Dir, gitCall{stdin: again.String()}, "update-index", "-z", "--index-info")
		e.git.run(ctx, m.Dir, "update-index", "-q", "--refresh")
		return err
	}
	if len(goes)+len(stays)+entries.Len() == 0 {
		if m.Done {
			return nil
		}
		return refresh()
	}
	need = int64(len(out)) + 1<<16 // the index is written again too
	for _, n := range e.sizesOf(ctx, m.Dir, ids) {
		need += onDisk(n)
	}
	if free, _, ok := e.room(m.Dir); ok && free+freed < need {
		return fmt.Errorf("the disk is full, and %s more is needed there", inMB(need-freed-free))
	}
	if err := begin(); err != nil {
		return err
	}
	put := func(part []rawChange) error {
		var here, there []gitFile
		for _, c := range part {
			w := wants[c.path]
			here, there = append(here, gitFile{w.file, w.mode, c.path}), append(there, gitFile{w.other, w.otherMode, c.path})
		}
		right, err := e.written(ctx, m.Dir, "HEAD", here)
		wrong, _ := e.written(ctx, m.Dir, other, there)
		for _, f := range here {
			if b, ok := right[f.path]; ok || f.sha == "" {
				err = cmp.Or(err, e.put(m, f, b, wrong[f.path], kinds)) // one says enough
			}
		}
		return err
	}
	failed := e.inParts(ctx, m.Dir, goes, put) // these first: a file can stand where a folder was, or the other way round
	hit("merge.repair")
	if entries.Len() > 0 {
		if _, err := e.git.call(ctx, m.Dir, gitCall{stdin: entries.String()}, "update-index", "-z", "--index-info"); err != nil {
			return cmp.Or(failed, err)
		}
	}
	// Before git 2.41 the folder's own .gitattributes say how the other files are written.
	settings := func(c rawChange) bool { return path.Base(c.path) == ".gitattributes" }
	for _, some := range [][]rawChange{slices.DeleteFunc(slices.Clone(stays), func(c rawChange) bool { return !settings(c) }), slices.DeleteFunc(stays, settings)} {
		failed = cmp.Or(failed, e.inParts(ctx, m.Dir, some, put))
	}
	return cmp.Or(failed, refresh())
}

// look finds the files that the merge may have left wrong. A file is right when its bytes are what git would write for
// the commit, or when git takes it for unchanged. What differs can be the merge's doing only if it is the other version,
// or was taken away or cut short while git was at work. When git reported success, a file that is missing or was
// written later is the person's doing.
func (e *Engine) look(ctx context.Context, m *Merge, changes []rawChange, wants map[string]wanted, unseen map[string]bool, kinds fileKinds) error {
	was := map[string]string{}
	for _, c := range changes {
		was[c.path] = lookOf(m.file(c.path))
	}
	hit("merge.look")
	blobs := e.blobsOf(ctx, m.Dir, changes)
	hit("merge.look")
	var doubt []rawChange
	for _, c := range changes {
		w := wants[c.path]
		if had, ok := m.Before[c.path]; ok && had != "" || unseen[c.path] || w.theirs {
			continue // git does not touch such a file
		}
		if was[c.path] == "" || !plainParent(m.Dir, c.path) {
			if w.file != "" && !m.Done {
				m.Left[c.path] = ""
			}
		} else if w.file == "" || blobs[c.path] != w.file || kinds.mode(m.file(c.path), w.mode) != w.mode {
			doubt = append(doubt, c)
		}
	}
	other := m.Commit
	short := false
	err := e.inParts(ctx, m.Dir, doubt, func(part []rawChange) error {
		var here, there []gitFile
		for _, c := range part {
			w := wants[c.path]
			if w.merged {
				other = m.Old
			}
			here, there = append(here, gitFile{w.file, w.mode, c.path}), append(there, gitFile{w.other, w.otherMode, c.path})
		}
		right, err1 := e.written(ctx, m.Dir, "HEAD", here)
		wrong, err2 := e.written(ctx, m.Dir, other, there)
		hit("merge.look")
		for _, c := range part {
			w, full := wants[c.path], m.file(c.path)
			st, err := os.Lstat(full)
			b := contentOf(full)
			if err != nil {
				continue
			}
			equal := func(id string, whole map[string][]byte) bool {
				v, ok := whole[c.path]
				return id != "" && (blobs[c.path] == id || ok && bytes.Equal(b, v))
			}
			during := st.Mode().IsRegular() && m.Work[0].has(st.ModTime())
			switch mode := kinds.mode(full, w.mode); {
			case equal(w.file, right) && (mode == w.mode || mode != w.otherMode) || m.Done && st.ModTime().After(m.Work[0].To):
			case equal(w.file, right) || equal(w.other, wrong):
				m.Left[c.path] = was[c.path]
			case during && (cutShort(b, right[c.path]) || cutShort(b, wrong[c.path])):
				m.Left[c.path], short = was[c.path], true
			case during && (w.file != "" && right[c.path] == nil || w.other != "" && wrong[c.path] == nil):
				return fmt.Errorf("nobody can tell yet whether git finished %s: %w", full, cmp.Or(err1, err2)) // look again later
			}
		}
		return nil
	})
	hit("merge.look")
	if short { // it can also be a file that the person is saving just now: then it looks different after a moment
		time.Sleep(time.Second)
	}
	return err
}

// put makes a file what it should be, b, or takes it away when none belongs there. wrong is the other version.
func (e *Engine) put(m *Merge, f gitFile, b, wrong []byte, kinds fileKinds) error {
	full, part := m.file(f.path), e.beside(m, f.path, "new")
	git := [][]byte{b, wrong}
	if f.sha == "" {
		if err := e.replace(m, f.path, git, nil); err != nil {
			return err
		}
		for d := path.Dir(f.path); d != "."; d = path.Dir(d) { // as git does; it stops at one that is not empty
			if os.Remove(m.file(d)) != nil {
				break
			}
		}
		return nil
	}
	dropEmpty(full) // git may have taken only the files out of a folder that stood here
	if st, err := os.Lstat(full); err == nil && st.IsDir() {
		return fmt.Errorf("the folder %s is in the way of a file", full)
	} else if !plainParent(m.Dir, f.path) {
		return fmt.Errorf("something stands where %s needs a folder", full)
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o777); err != nil {
		return err
	}
	if f.mode == "120000" && !kinds.noLinks {
		return e.replace(m, f.path, git, func() error { return os.Symlink(string(b), full) })
	}
	defer os.Remove(part)
	write := func() error {
		os.Remove(part)
		return writeNew(part, b, map[bool]os.FileMode{true: 0o777, false: 0o666}[f.mode == "100755"])
	}
	err := write()
	if err != nil && m.Left[f.path] != "" && isOf(full, git) { // on a full disk the wrong version has to go first
		if err := e.replace(m, f.path, git, nil); err != nil {
			return err
		}
		m.Left[f.path] = ""
		err = write()
	}
	if err != nil {
		return err
	}
	return e.replace(m, f.path, git, func() error { return moveNew(part, full) })
}

func writeNew(file string, b []byte, mode os.FileMode) error {
	w, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = w.Write(b)
	return errors.Join(err, w.Sync(), w.Close())
}

// isOf says that a file is exactly one of the versions that git holds.
func isOf(file string, git [][]byte) bool {
	b, err := readAny(file)
	return err == nil && slices.ContainsFunc(git, func(v []byte) bool { return v != nil && bytes.Equal(b, v) })
}

// replace is the only thing that takes away a file in the person's folder. It moves the file aside and reads it there.
// Bytes that git holds are deleted. If somebody has changed the file since look, it goes back. Anything else is kept
// in Gatehouse's home, because it may be the person's: a file cut short looks the same whoever did it.
// place puts the right file there and has to fail when something is there again; nil means that no file belongs there.
func (e *Engine) replace(m *Merge, name string, git [][]byte, place func() error) error {
	full, aside, was := m.file(name), e.beside(m, name, "old"), m.Left[name]
	away := false
	hit("merge.repair")
	if was != "" {
		if err := os.Rename(full, aside); errors.Is(err, fs.ErrNotExist) {
			delete(m.Left, name) // the person has deleted it
			return nil
		} else if err != nil {
			return err
		}
		hit("merge.moved")
		if lookOf(aside) != was {
			delete(m.Left, name)
			return e.giveBack(m, name)
		}
		if away = !isOf(aside, git); away {
			if err := stow(m, name, aside); err != nil {
				return errors.Join(err, e.giveBack(m, name))
			}
			m.Left[name] = ""
			hit("merge.kept")
		}
	}
	if place != nil {
		if err := place(); err != nil && !errors.Is(err, fs.ErrExist) {
			if was != "" && !away {
				err = errors.Join(err, e.giveBack(m, name))
			}
			return err
		}
		hit("merge.placed")
	}
	delete(m.Left, name)
	if was == "" || away {
		return nil
	} else if !isOf(aside, git) { // a program that had it open has written to it in the meantime
		return stow(m, name, aside)
	}
	return os.Remove(aside)
}

// stow moves a file that was moved aside to Gatehouse's home. withKept tells the person.
func stow(m *Merge, name, aside string) error {
	for n := 1; ; n++ { // more than one only if the same file is kept again
		root := filepath.Join(m.Kept, strconv.Itoa(n))
		to := filepath.Join(root, filepath.FromSlash(name))
		if isThere(to) || !plainParent(root, name) {
			continue
		} else if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			return err
		}
		if err := moveNew(aside, to); err == nil {
			syncTree(m.Kept)
			return nil
		} else if !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("%s may be yours, and it could not be kept: %w", m.file(name), err)
		}
	}
}

const keptList = "list.txt" // in each of those folders

// keptIn names the files that stow has moved to dir, by their path below it. The number that it begins with is ours.
func keptIn(dir string) (some, empty []string) {
	filepath.WalkDir(dir, func(file string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || file == filepath.Join(dir, keptList) {
			return nil
		}
		rel, _ := filepath.Rel(dir, file)
		if st, err := d.Info(); err == nil && st.Size() == 0 {
			empty = append(empty, filepath.ToSlash(rel))
		} else {
			some = append(some, filepath.ToSlash(rel))
		}
		return nil
	})
	return some, empty
}

func writeKeptList(m *Merge) error {
	some, empty := keptIn(m.Kept)
	var b strings.Builder
	fmt.Fprintf(&b, "Git was stopped while it changed %s.\nThese files were there then. Each is kept here under a number and its path in the project.\n\n", m.Dir)
	for _, name := range some {
		b.WriteString("cut short or different: " + oneLine(name, 5000) + "\n")
	}
	for _, name := range empty {
		b.WriteString("empty: " + oneLine(name, 5000) + "\n")
	}
	return os.WriteFile(filepath.Join(m.Kept, keptList), []byte(b.String()), 0o600)
}

// withKept adds what the person has to know about files that stow has moved.
func (t *Task) withKept(reason string) string {
	for _, dir := range t.Kept {
		some, empty := keptIn(dir)
		n := len(some) + len(empty)
		if n == 0 || strings.Contains(reason, dir) {
			continue
		}
		var names []string
		for i, name := range append(some, empty...) {
			if i == 3 && n > 4 {
				names = append(names, fmt.Sprintf("and %d more", n-i))
				break
			}
			_, name, _ = strings.Cut(name, "/")
			names = append(names, oneLine(name, 150)+map[bool]string{true: " (it was empty)"}[i >= len(some)])
		}
		files := map[bool]string{true: "1 file", false: fmt.Sprintf("%d files", n)}[n == 1]
		reason = strings.TrimSpace(reason + " Git was stopped while it changed the folder, so Gatehouse put the right version of " + files +
			" there and kept what was there before, in case it is yours, in " + dir + " (" + keptList + " there names every file): " + strings.Join(names, ", ") + ".")
	}
	return reason
}

// giveBack puts a file that was moved aside back. When there is a new one, the earlier is kept.
func (e *Engine) giveBack(m *Merge, name string) error {
	aside := e.beside(m, name, "old")
	err := moveNew(aside, m.file(name))
	if errors.Is(err, fs.ErrExist) {
		return stow(m, name, aside)
	}
	return err
}

// beside names a file in the same folder as name that only we use.
func (e *Engine) beside(m *Merge, name, kind string) string {
	sum := sha256.Sum256([]byte(name))
	return filepath.Join(filepath.Dir(m.file(name)), fmt.Sprintf(".gatehouse-%s-%x.%s", e.homeID, sum[:8], kind))
}

// moveNew moves a file to a place where there is none. It never replaces one, and says that there is one also when
// the file was written to while it was copied.
func moveNew(from, to string) error {
	err := os.Link(from, to)
	if err == nil {
		return os.Remove(from)
	} else if errors.Is(err, fs.ErrExist) {
		return err
	}
	st, err := os.Lstat(from) // another disk, or one without hard links
	if err != nil {
		return err
	}
	b, err := readAny(from)
	if err != nil {
		return err
	} else if st.Mode()&os.ModeSymlink != 0 {
		err = os.Symlink(string(b), to)
	} else if err = writeNew(to, b, st.Mode().Perm()); err != nil && !errors.Is(err, fs.ErrExist) {
		os.Remove(to)
	}
	if err != nil {
		return err
	}
	syncTree(filepath.Dir(to))
	if !bytes.Equal(contentOf(from), b) {
		return fs.ErrExist
	}
	return os.Remove(from)
}

// giveBackAll does so for files that a life that was killed had moved aside.
func (e *Engine) giveBackAll(ctx context.Context, m *Merge, changes []rawChange) error {
	var both []rawChange
	for _, c := range changes {
		os.Remove(e.beside(m, c.path, "new"))
		aside := e.beside(m, c.path, "old")
		if _, err := os.Lstat(aside); err != nil {
			continue
		}
		if err := moveNew(aside, m.file(c.path)); errors.Is(err, fs.ErrExist) {
			both = append(both, c)
		} else if err != nil {
			return err
		}
	}
	return e.inParts(ctx, m.Dir, both, func(part []rawChange) error {
		v1, _ := e.written(ctx, m.Dir, m.Old, oldFiles(part))
		v2, _ := e.written(ctx, m.Dir, m.Commit, newFiles(part))
		for _, c := range part {
			aside := e.beside(m, c.path, "old")
			if isOf(aside, [][]byte{v1[c.path], v2[c.path]}) {
				if err := os.Remove(aside); err != nil {
					return err
				}
			} else if err := stow(m, c.path, aside); err != nil {
				return err
			}
		}
		return nil
	})
}

// dropEmpty removes a folder that has nothing but empty folders in it.
func dropEmpty(dir string) {
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() {
		return
	}
	inside, _ := os.ReadDir(dir)
	for _, d := range inside {
		if !d.IsDir() {
			return
		}
		dropEmpty(filepath.Join(dir, d.Name()))
	}
	os.Remove(dir)
}

// blobsOf is blobOf for many files at once. A file that is reached through a link is not there.
func (e *Engine) blobsOf(ctx context.Context, dir string, changes []rawChange) map[string]string {
	has := map[string]string{}
	var names []string
	for _, c := range changes {
		st, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(c.path)))
		if err != nil || st.IsDir() || !plainParent(dir, c.path) {
			continue
		} else if st.Mode().IsRegular() && !strings.ContainsAny(c.path, "\"\r\n") {
			names = append(names, c.path)
		} else {
			has[c.path] = e.blobOf(ctx, dir, c.path)
		}
	}
	if len(names) == 0 {
		return has
	}
	out, err := e.git.call(ctx, dir, gitCall{stdin: strings.Join(names, "\n") + "\n"}, "hash-object", "--stdin-paths")
	ids := strings.Fields(out)
	for i, name := range names {
		if err == nil && len(ids) == len(names) {
			has[name] = ids[i]
		} else { // one of them cannot be read
			has[name] = e.blobOf(ctx, dir, name)
		}
	}
	return has
}

// ---- Room on the disk ----

// tooFull says so when the folder's disk has no room for the change. Git would find out half way.
func (e *Engine) tooFull(ctx context.Context, dir, old, commit string) string {
	free, total, ok := e.room(dir)
	raw, err := e.git.run(ctx, dir, "diff-tree", "-r", "--raw", "--ignore-submodules=none", "--no-renames", "--no-abbrev", "-z", old, commit)
	if !ok || err != nil {
		return ""
	}
	var ids []string
	changes := parseRaw(raw)
	for _, c := range changes {
		ids = append(ids, c.oldSHA, c.newSHA)
	}
	size := e.sizesOf(ctx, dir, ids)
	need := min(total/50, 32<<20) // for git's own files and for our log
	for _, c := range changes {
		need += max(0, onDisk(size[c.newSHA])-onDisk(size[c.oldSHA]))
	}
	if free >= need {
		return ""
	}
	return fmt.Sprintf("The disk with the folder %s has too little room for this change: %s free, and it needs %s. Free some space, then approve again. Nothing was touched.", dir, inMB(free), inMB(need))
}

func (e *Engine) sizesOf(ctx context.Context, dir string, ids []string) map[string]int64 {
	size := map[string]int64{}
	ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return id == "" })
	if len(ids) == 0 {
		return size
	}
	out, _ := e.git.call(ctx, dir, gitCall{stdin: strings.Join(ids, "\n") + "\n"}, "cat-file", "--batch-check=%(objectname) %(objectsize)")
	for l := range strings.Lines(out) {
		if id, n, ok := strings.Cut(strings.TrimSpace(l), " "); ok {
			size[id], _ = strconv.ParseInt(n, 10, 64)
		}
	}
	return size
}

func onDisk(size int64) int64 { return (size + 4095) &^ 4095 }

func inMB(n int64) string { return fmt.Sprintf("%.1f MB", float64(max(n, 0))/(1<<20)) }

// wanted is what a file of a merge should be for the commit the folder is on, and what it is in the other version.
type wanted struct {
	sha, mode, other, otherMode string
	file                        string // sha, or "" when no file belongs there
	merged                      bool   // the folder is on a commit that has the change
	theirs                      bool   // the person has committed something else there
}

func (w wanted) entry() string  { return strings.TrimSpace(w.mode + " " + w.sha) } // in git's index
func (w wanted) before() string { return strings.TrimSpace(w.otherMode + " " + w.other) }

// toIndex is the line that gives the file to git update-index --index-info.
func (w wanted) toIndex(name string) string {
	if w.sha == "" {
		return "0 " + strings.Repeat("0", len(w.other)) + "\t" + name + "\x00"
	}
	return w.entry() + "\t" + name + "\x00"
}

func (m *Merge) wants(c rawChange, now map[string]rawChange) wanted {
	n, ok := now[c.path]
	switch {
	case !ok || n.newSHA == c.oldSHA && n.newMode == c.oldMode:
		return wanted{c.oldSHA, c.oldMode, c.newSHA, c.newMode, c.oldSHA, false, false}
	case n.newSHA == c.newSHA:
		return wanted{c.newSHA, n.newMode, c.oldSHA, c.oldMode, c.newSHA, true, false}
	}
	return wanted{theirs: true}
}

func (m *Merge) file(name string) string { return filepath.Join(m.Dir, filepath.FromSlash(name)) }

// lookOf tells a file from what it is after anybody has changed it, "" when there is none.
func lookOf(full string) string {
	st, err := os.Lstat(full)
	if err != nil || st.IsDir() {
		return ""
	}
	return fmt.Sprintf("%v %d %x", st.Mode(), st.ModTime().UnixNano(), sha256.Sum256(contentOf(full)))
}

// same says that a file the merge left wrong is still as it was then.
func (m *Merge) same(name string) bool {
	was, ok := m.Left[name]
	return ok && was == lookOf(m.file(name))
}

// fileKinds says what the disk or the person's settings keep git from telling apart.
type fileKinds struct{ noModes, noLinks bool }

func (e *Engine) kindsIn(ctx context.Context, dir string) fileKinds {
	off := func(name string) bool {
		v, _ := e.git.run(ctx, dir, "config", "--type=bool", name)
		return v == "false" || runtime.GOOS == "windows"
	}
	return fileKinds{off("core.fileMode"), off("core.symlinks")}
}

// mode is the mode git would see on a file, or like where that cannot be told.
func (k fileKinds) mode(full, like string) string {
	st, err := os.Lstat(full)
	switch {
	case err != nil:
		return like
	case st.Mode()&os.ModeSymlink != 0:
		return "120000"
	case like == "120000" && k.noLinks || k.noModes:
		return like
	case st.Mode()&0o100 != 0:
		return "100755"
	}
	return "100644"
}

type gitFile struct{ sha, mode, path string }

func oldFiles(changes []rawChange) (files []gitFile) {
	for _, c := range changes {
		files = append(files, gitFile{c.oldSHA, c.oldMode, c.path})
	}
	return files
}

func newFiles(changes []rawChange) (files []gitFile) {
	for _, c := range changes {
		files = append(files, gitFile{c.newSHA, c.newMode, c.path})
	}
	return files
}

// written gives what git would write into dir for files of a commit: with that commit's line endings, encodings and
// filters. Files that git cannot write are left out, and err says why for the first.
func (e *Engine) written(ctx context.Context, dir, commit string, files []gitFile) (whole map[string][]byte, err error) {
	whole = map[string][]byte{}
	files = slices.DeleteFunc(slices.Clone(files), func(f gitFile) bool { return f.sha == "" || f.mode == "160000" })
	env := []string{"GIT_ATTR_SOURCE=" + commit}
	var many []gitFile
	var ask strings.Builder
	end := "end-" + newID() // git's own sizes are those before the filters, so this tells where a file ends
	for _, f := range files {
		if f.mode != "120000" && !strings.ContainsAny(f.path, "\r\n") {
			many = append(many, f)
			ask.WriteString(f.sha + " " + f.path + "\n" + end + "\n")
		}
	}
	if len(many) > 1 {
		out, err := e.git.call(ctx, dir, gitCall{stdin: ask.String(), env: env, limit: time.Hour}, "cat-file", "--batch=%(objecttype)", "--filters")
		if all := strings.Split(out, "\n"+end+" missing\n"); err == nil && len(all) == len(many)+1 {
			for i, f := range many {
				if b, ok := strings.CutPrefix(all[i], "blob\n"); ok {
					whole[f.path] = []byte(b)
				}
			}
		}
	}
	for _, f := range files {
		if _, ok := whole[f.path]; ok {
			continue
		}
		args := []string{"cat-file", "--filters", "--path=" + f.path, f.sha}
		if f.mode == "120000" {
			args = []string{"cat-file", "blob", f.sha}
		}
		out, gerr := e.git.call(ctx, dir, gitCall{env: env, limit: time.Hour}, args...)
		if gerr != nil {
			err = cmp.Or(err, gerr) // one says enough
			continue
		}
		whole[f.path] = []byte(out)
	}
	return whole, err
}

// inParts calls do with some of the files at a time, so that not all of them have to fit in memory.
func (e *Engine) inParts(ctx context.Context, dir string, changes []rawChange, do func([]rawChange) error) (failed error) {
	if len(changes) == 0 {
		return nil
	}
	var ids []string
	for _, c := range changes {
		ids = append(ids, c.oldSHA, c.newSHA)
	}
	sizes := e.sizesOf(ctx, dir, ids)
	from, sum := 0, int64(0)
	for i, c := range changes {
		sum += sizes[c.oldSHA] + sizes[c.newSHA]
		if sum > 64<<20 || i-from == 1000 || i == len(changes)-1 {
			failed = cmp.Or(failed, do(changes[from:i+1]))
			from, sum = i+1, 0
		}
	}
	return failed
}

func contentOf(full string) []byte {
	b, _ := readAny(full)
	return b
}

// readAny reads a file, or where a link points.
func readAny(full string) ([]byte, error) {
	if to, err := os.Readlink(full); err == nil {
		return []byte(to), nil
	}
	return os.ReadFile(full)
}

// plainParent says that the file's folder is really inside dir, not reached through a link.
func plainParent(dir, name string) bool {
	for d := path.Dir(name); d != "."; d = path.Dir(d) {
		if st, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(d))); err == nil && !st.IsDir() {
			return false
		}
	}
	return true
}

// blobOf is the id git would give the file as it is now, "" when there is none.
func (e *Engine) blobOf(ctx context.Context, dir, name string) string {
	full := filepath.Join(dir, filepath.FromSlash(name))
	st, err := os.Lstat(full)
	if err != nil || st.IsDir() {
		return ""
	}
	if st.Mode()&os.ModeSymlink != 0 {
		to, _ := os.Readlink(full)
		out, _ := e.git.call(ctx, dir, gitCall{stdin: to}, "hash-object", "--stdin")
		return strings.TrimSpace(out)
	}
	f, err := os.Open(full)
	if err != nil {
		return "?"
	}
	defer f.Close()
	out, _ := e.git.call(ctx, dir, gitCall{input: f}, "hash-object", "--stdin", "--path="+name)
	return strings.TrimSpace(out)
}

// cutShort says whether b is the whole file with its end missing or with holes of zeros: a write that never finished,
// or that a power cut kept from the disk.
func cutShort(b, whole []byte) bool {
	if whole == nil || len(b) > len(whole) {
		return false
	}
	for i := range b {
		if b[i] != whole[i] && b[i] != 0 {
			return false
		}
	}
	return true
}

// hollow: a folder with nothing in it but folders. Agents leave such ones behind.
func hollow(dir string) bool {
	errFile := errors.New("a file")
	return filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			return errFile
		}
		return err
	}) == nil
}

// ---- Afterwards ----

// caches are ignored files that can always be made again. Any other ignored file might be someone's work.
var caches = []string{"node_modules", ".venv", "venv", "__pycache__", "target", "dist", "build", "out", "bin", "obj", ".next", ".nuxt", ".turbo",
	".cache", ".parcel-cache", ".pytest_cache", ".mypy_cache", ".ruff_cache", ".tox", ".gradle", "coverage", ".coverage", ".nyc_output", ".eggs", "vendor", ".DS_Store"}

// cleanUp removes the copy of a merged task, unless something in it exists nowhere else.
func (e *Engine) cleanUp(ctx context.Context, t *Task) error {
	p := e.project(t.Spec.Project)
	if t.Merge != nil && t.Merge.Hosted && !t.Followed {
		return e.followRemote(ctx, t, p)
	}
	if keep, err := e.unmerged(ctx, t); err != nil {
		return err
	} else if keep != "" {
		return e.save(t, func(t *Task, x *tx) error {
			t.Cleaned = true
			t.move(x, system, core.Done, t.Reason+" The task's folder "+t.Dir+" was kept, because it holds something that was not merged: "+keep+".")
			return nil
		})
	}
	if t.Clearing.IsZero() {
		if err := e.save(t, func(t *Task, _ *tx) error { t.Clearing = time.Now(); return nil }); err != nil {
			return err
		}
		hit("clean.saved")
	} else if common, err := e.commonDir(ctx, p); err == nil {
		e.clearLocks(ctx, p, &Merge{Work: []span{{t.Clearing, e.born}}}, []string{filepath.Join(common, "packed-refs.lock")})
	}
	if err := removeTree(t.tree()); err != nil {
		e.log.Warn(sentence(err.Error()))
	}
	e.dropOwn(t.Spec.ID)
	l := e.repoLock(p)
	l.Lock()
	defer l.Unlock()
	for _, ref := range []string{keepRef(t.Spec.ID), keepRef(t.Spec.ID + ".trial")} {
		for try := 0; try < 20 && e.unlockKeep(ctx, p, ref) == nil && e.git.tip(ctx, p.Path, ref) != ""; try++ {
			if _, err := e.git.run(ctx, p.Path, "update-ref", "-d", ref); err != nil {
				time.Sleep(lockWait / 4) // another git, or one that was killed, has the list of refs locked
			}
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return e.save(t, func(t *Task, _ *tx) error { t.Cleaned = true; return nil })
}

// unmerged names something in the task's folder that is not part of what was merged, "" when there is nothing.
// Once we have begun to remove the folder, files that are missing are our own doing.
func (e *Engine) unmerged(ctx context.Context, t *Task) (string, error) {
	if _, err := os.Stat(t.Dir); err != nil {
		return "", nil
	}
	if at := idIn(t.Admin, "HEAD"); at != t.Head {
		return "newer commits", nil
	}
	w, id, inside, err := e.foldTask(ctx, t, t.Head)
	if err != nil || len(inside) > 0 {
		return oneLine(strings.Join(inside, ", "), 200), err
	}
	changes, err := e.differs(ctx, w, t.Head, id)
	if err != nil {
		return "", err
	}
	for _, c := range changes {
		if c.status != "D" || t.Clearing.IsZero() {
			return oneLine(c.path, 200), nil
		}
	}
	out, err := e.git.in(ctx, w, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	for _, l := range strings.FieldsFunc(out, func(r rune) bool { return r == 0 }) {
		if strings.HasSuffix(l, "/") && hollow(filepath.Join(w.dir, filepath.FromSlash(l))) {
			continue
		}
		if name := path.Base(l); !slices.Contains(caches, name) && !slices.Contains([]string{".pyc", ".log", ".egg-info", ".tsbuildinfo"}, path.Ext(name)) {
			return oneLine(l, 200), nil
		}
	}
	return "", err
}
