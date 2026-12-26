package engine

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"gatehouse/internal/core"
)

// An agent can do anything to the git folder of its copy: settings, hooks, attributes, replaced objects, an index that
// hides files. So nothing that decides about a change uses that folder. Each task has a second repository of our own,
// which the agent is not told about. From the agent's we read only which commit it is at, and copy objects over, whose
// ids are worked out again on the way. The agent's files are read into ours with our own settings and index.
// It can be made again at any time, so after a crash it is simply thrown away.

// own is that repository, with the task's folder as its files.
func (e *Engine) own(ctx context.Context, t *Task) (tree, error) {
	w := tree{t.Dir, e.ownAt(t.Spec.ID)}
	if !isDir(t.Dir) {
		return w, fmt.Errorf("the task's folder %s is gone", t.Dir)
	}
	e.owning.Lock()
	defer e.owning.Unlock()
	ready := filepath.Join(w.admin, "ready")
	if _, err := os.Stat(ready); err == nil {
		return w, nil
	}
	if err := e.newGate(ctx, e.project(t.Spec.Project), w.admin, t.Fork); err != nil {
		return w, err
	}
	if err := os.Rename(w.admin+".index", filepath.Join(w.admin, "index")); err != nil {
		if _, err := e.git.in(ctx, w, "read-tree", cmp.Or(t.Head, t.Fork)); err != nil {
			return w, err
		}
	}
	return w, os.WriteFile(ready, nil, 0o600)
}

func (e *Engine) newGate(ctx context.Context, p core.Project, admin, commit string) error {
	common, err := e.commonDir(ctx, p)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(admin); err != nil {
		return err
	}
	if _, err := e.git.run(ctx, e.home, "init", "-q", "--bare", "--template=", "--object-format="+kindOf(commit), admin); err != nil {
		return err
	}
	return e.furnish(ctx, p, admin, common)
}

// newOwn keeps what git knows about the files of a copy that no agent has been in yet: it saves reading them all again.
func (e *Engine) newOwn(id string, w tree) {
	e.dropOwn(id)
	copyIndex(filepath.Join(w.admin, "index"), e.ownAt(id)+".index")
}

func (e *Engine) ownAt(id string) string { return filepath.Join(e.home, "gates", id+".git") }

func (e *Engine) dropOwn(id string) {
	e.owning.Lock()
	defer e.owning.Unlock()
	os.RemoveAll(e.ownAt(id))
	os.Remove(e.ownAt(id) + ".index")
}

// hold keeps others from the index of a task's repository of ours, and clears what a git that was stopped left there.
func (e *Engine) hold(w tree) (release func()) {
	l, _ := e.gates.LoadOrStore(w.admin, &sync.Mutex{})
	l.(*sync.Mutex).Lock()
	unlock(w)
	return l.(*sync.Mutex).Unlock
}

// gate is our own repository for a whole project, without files. What people are shown, what is reviewed and what
// the gate judges is read here, out of the objects that will be merged, and no setting of anybody's changes the picture.
func (e *Engine) gate(ctx context.Context, p core.Project, commit string) (tree, error) {
	admin := filepath.Join(e.home, "gates", "project-"+p.ID+".git")
	e.owning.Lock()
	defer e.owning.Unlock()
	if _, ready := e.gates.Load(admin); !ready {
		if err := e.newGate(ctx, p, admin, commit); err != nil {
			return tree{}, err
		}
		e.gates.Store(admin, &sync.Mutex{})
	}
	return tree{admin, admin}, nil
}

// copyIndex keeps the time of the file, by which git knows which entries it cannot trust.
func copyIndex(from, to string) error {
	st, err := os.Stat(from)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(from)
	if err == nil {
		err = os.WriteFile(to, b, 0o600)
	}
	if err == nil {
		err = os.Chtimes(to, st.ModTime(), st.ModTime())
	}
	return err
}

// isDir does not follow a link, which an agent could have put in the folder's place.
func isDir(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.IsDir()
}

// readPlain reads a small file of the agent's, "" when it is anything else than a file.
func readPlain(path string) string {
	if st, err := os.Lstat(path); err != nil || !st.Mode().IsRegular() || st.Size() > 64<<20 {
		return ""
	}
	b, _ := os.ReadFile(path)
	return string(b)
}

var commitID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// idIn reads a commit's id from a git folder without running git in it: HEAD, or another file of that kind.
func idIn(admin, name string) string {
	for range 5 {
		text := strings.TrimSpace(readPlain(filepath.Join(admin, filepath.FromSlash(name))))
		ref, isRef := strings.CutPrefix(text, "ref: ")
		if !isRef {
			if text == "" && strings.HasPrefix(name, "refs/") {
				for l := range strings.Lines(readPlain(filepath.Join(admin, "packed-refs"))) {
					if id, n, ok := strings.Cut(strings.TrimSpace(l), " "); ok && n == name {
						text = id
					}
				}
			}
			if commitID.MatchString(text) {
				return text
			}
			return ""
		}
		if name = strings.TrimSpace(ref); !strings.HasPrefix(name, "refs/") || !filepath.IsLocal(filepath.FromSlash(name)) {
			return ""
		}
	}
	return ""
}

// borrow lets one git command also read the objects in other stores.
func borrow(stores ...string) string {
	var out []string
	for _, s := range stores {
		out = append(out, `"`+strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(filepath.ToSlash(s))+`"`)
	}
	return "GIT_ALTERNATE_OBJECT_DIRECTORIES=" + strings.Join(out, string(os.PathListSeparator))
}

// take copies a commit, with all that is new in it, from the agent's objects into our repository. Only whole and
// true objects arrive: git works out each id from the content.
func (e *Engine) take(ctx context.Context, t *Task, w tree, commit string) error {
	if !commitID.MatchString(commit) {
		return errors.New("it is not at any commit")
	}
	have := []string{t.Fork}
	for _, c := range []string{t.Head, t.BaseSeen} {
		if c != "" {
			have = append(have, c)
		}
	}
	if slices.Contains(have, commit) {
		return nil
	}
	whole := func() bool {
		_, err := e.git.in(ctx, w, append([]string{"rev-list", "--objects", "--quiet", commit, "--not"}, have...)...)
		return err == nil
	}
	if whole() {
		return nil
	}
	pr, pw := io.Pipe()
	packed := make(chan error, 1)
	go func() {
		_, err := e.git.call(ctx, w.dir, gitCall{env: append(w.env(), borrow(filepath.Join(t.Admin, "objects"))),
			stdin: commit + "\n^" + strings.Join(have, "\n^") + "\n", out: pw}, "pack-objects", "--revs", "--stdout", "-q", "--delta-base-offset")
		pw.CloseWithError(err)
		packed <- err
	}()
	_, err := e.git.call(ctx, w.dir, gitCall{env: w.env(), input: pr}, "index-pack", "--stdin", "--strict")
	pr.CloseWithError(errors.New("stopped"))
	if perr := <-packed; perr != nil {
		err = perr
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil && !whole() {
		err = errors.New("something in them is missing or damaged")
	}
	return err
}

// fold gives the tree a folder makes as it is now. It starts from the files of a commit and uses the given index of
// ours. inside names repositories within the folder that hold changes of their own, which no tree can show.
func (e *Engine) fold(ctx context.Context, w tree, index string, stores []string, from string, add ...string) (id string, inside []string, err error) {
	env := append(w.env(), "GIT_INDEX_FILE="+index)
	if len(stores) > 0 {
		env = append(env, borrow(stores...))
	}
	git := func(stdin string, args ...string) (string, error) {
		return e.git.call(ctx, w.dir, gitCall{env: env, stdin: stdin}, args...)
	}
	if _, err := git("", "read-tree", "--reset", from); err != nil {
		return "", nil, err
	}
	out, err := git("", "ls-files", "-s", "-z")
	if err != nil {
		return "", nil, err
	}
	args := append(add[:len(add):len(add)], "--", ".")
	var entries strings.Builder
	for l := range strings.SplitSeq(out, "\x00") {
		meta, name, _ := strings.Cut(l, "\t")
		if !strings.HasPrefix(meta, "160000 ") {
			continue
		}
		dir := filepath.Join(w.dir, filepath.FromSlash(name))
		if !plainParent(w.dir, name) || !isDir(dir) { // gone; a file in its place is found below
			fmt.Fprintf(&entries, "0 %s\t%s\x00", strings.Repeat("0", len(from)), name)
			continue
		}
		args = append(args, ":(top,exclude,literal)"+name)
		admin := subAdmin(dir)
		if admin == "" {
			if files, err := os.ReadDir(dir); err != nil || len(files) > 0 {
				inside = append(inside, name)
			}
			continue
		}
		at := idIn(admin, "HEAD")
		if at == "" {
			inside = append(inside, name)
			continue
		}
		if at != strings.Fields(meta)[1] {
			fmt.Fprintf(&entries, "160000 %s\t%s\x00", at, name)
		}
		more := append([]string{filepath.Join(admin, "objects")}, stores...)
		sub := filepath.Join(e.home, "index-"+newID())
		is, deeper, err := e.fold(ctx, tree{dir, w.admin}, sub, more, at, add...)
		os.Remove(sub)
		want := ""
		if err == nil {
			want, err = e.git.call(ctx, w.dir, gitCall{env: append(w.env(), borrow(more...))}, "rev-parse", at+"^{tree}")
		}
		if err != nil || len(deeper) > 0 || is != strings.TrimSpace(want) {
			inside = append(inside, name)
		}
	}
	if entries.Len() > 0 {
		if _, err := git(entries.String(), "update-index", "-z", "--index-info"); err != nil {
			return "", nil, err
		}
	}
	if _, err := git("", args...); err != nil {
		return "", nil, err
	}
	if err := e.asTheyAre(ctx, w, git, from); err != nil {
		return "", nil, err
	}
	id, err = git("", "write-tree")
	return strings.TrimSpace(id), inside, err
}

// asTheyAre takes files out of the index again that differ from the commit only because git would write them another
// way today, such as with other line endings. Nobody changed those.
func (e *Engine) asTheyAre(ctx context.Context, w tree, git func(stdin string, args ...string) (string, error), from string) error {
	raw, err := git("", "diff-index", "--cached", "--raw", "--no-renames", "--no-abbrev", "--ignore-submodules=none", "-z", from)
	if err != nil {
		return err
	}
	var entries strings.Builder
	for _, c := range parseRaw(raw) {
		if c.status == "M" && c.oldSHA != c.newSHA && strings.HasPrefix(c.oldMode, "100") && plainParent(w.dir, c.path) &&
			fileID(filepath.Join(w.dir, filepath.FromSlash(c.path)), len(from)) == c.oldSHA {
			fmt.Fprintf(&entries, "%s %s\t%s\x00", c.newMode, c.oldSHA, c.path)
		}
	}
	if entries.Len() > 0 {
		_, err = git(entries.String(), "update-index", "-z", "--index-info")
	}
	return err
}

// fileID is git's name for exactly these bytes.
func fileID(file string, size int) string {
	st, err := os.Lstat(file)
	if err != nil || !st.Mode().IsRegular() {
		return ""
	}
	f, err := os.Open(file)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := gitHash(size)
	fmt.Fprintf(h, "blob %d\x00", st.Size())
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

func gitHash(size int) hash.Hash {
	if size == 64 {
		return sha256.New()
	}
	return sha1.New()
}

// subAdmin is the git folder of a repository inside a copy, "" when it has none.
func subAdmin(dir string) string {
	f := filepath.Join(dir, ".git")
	if isDir(f) {
		return f
	}
	at, ok := strings.CutPrefix(strings.TrimSpace(readPlain(f)), "gitdir: ")
	if at = filepath.FromSlash(at); !ok {
		return ""
	}
	if !filepath.IsAbs(at) {
		at = filepath.Join(dir, at)
	}
	return at
}

// foldTask is fold for all of the task's own folder.
func (e *Engine) foldTask(ctx context.Context, t *Task, from string) (w tree, id string, inside []string, err error) {
	if w, err = e.own(ctx, t); err == nil {
		defer e.hold(w)()
		id, inside, err = e.fold(ctx, w, filepath.Join(w.admin, "index"), nil, from, "add", "-A")
	}
	return
}

func (g gitTool) treeOf(ctx context.Context, w tree, commit string) (string, error) {
	return g.in(ctx, w, "rev-parse", "--verify", commit+"^{tree}")
}

func (e *Engine) differs(ctx context.Context, w tree, from, to string) ([]rawChange, error) {
	out, err := e.git.in(ctx, w, "diff-tree", "-r", "--raw", "--no-renames", "--no-abbrev", "--ignore-submodules=none", "-z", from, to)
	return parseRaw(out), err
}

// scratch names a short-lived copy so that nothing that ran before can know where it will be.
func scratch(t *Task, kind string) string { return t.Spec.ID + "." + kind + "-" + newID() }

// seal remembers a fresh copy of a commit as it is, to tell later whether its files are still those.
type seal struct {
	e             *Engine
	w             tree
	index, commit string
}

func (e *Engine) seal(ctx context.Context, p core.Project, w tree, commit string) (*seal, error) {
	g, err := e.gate(ctx, p, commit)
	s := &seal{e, tree{w.dir, g.admin}, filepath.Join(e.home, "index-"+newID()), commit}
	if err == nil {
		err = copyIndex(filepath.Join(w.admin, "index"), s.index)
	}
	return s, err
}

func (s *seal) drop() { os.Remove(s.index) }

// broken lists the files that are not the commit's any more. With others, it also lists files that were added, as
// git ls-files does with those options.
func (s *seal) broken(ctx context.Context, others ...string) ([]string, error) {
	id, names, err := s.e.fold(ctx, s.w, s.index, nil, s.commit, "add", "-u")
	if err != nil {
		return nil, err
	}
	changes, err := s.e.differs(ctx, s.w, s.commit, id)
	for _, c := range changes {
		names = append(names, c.path)
	}
	if len(others) > 0 && err == nil {
		var out string
		out, err = s.e.git.call(ctx, s.w.dir, gitCall{env: append(s.w.env(), "GIT_INDEX_FILE="+s.index)}, append([]string{"ls-files", "-z"}, others...)...)
		names = append(names, strings.FieldsFunc(out, func(r rune) bool { return r == 0 })...)
	}
	return names, err
}

// ---- Telling the agent's git what we did ----

// adminOf opens the agent's git folder for writing. No link in it can lead us anywhere else.
func adminOf(t *Task) (*os.Root, error) {
	if !isDir(t.Admin) {
		return nil, fmt.Errorf("the git folder of the task's copy, %s, is gone", t.Admin)
	}
	return os.OpenRoot(t.Admin)
}

func putIn(r *os.Root, name string, b []byte) error {
	name = filepath.FromSlash(name)
	if dir := filepath.Dir(name); dir != "." {
		if err := r.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	tmp := name + ".gatehouse"
	r.Remove(tmp)
	f, err := r.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err = errors.Join(err, f.Sync(), f.Close()); err == nil {
		err = r.Rename(tmp, name)
	}
	return err
}

// merging are the files in which git keeps what is being merged.
var merging = []string{"MERGE_HEAD", "MERGE_MSG", "MERGE_MODE", "AUTO_MERGE", "CHERRY_PICK_HEAD", "REVERT_HEAD"}

// show puts the agent's branch at a commit that the project already holds, with our index.
func show(t *Task, w tree, head string) error {
	r, err := adminOf(t)
	if err != nil {
		return err
	}
	defer r.Close()
	index, err := os.ReadFile(filepath.Join(w.admin, "index"))
	if err != nil {
		return err
	}
	branch := "refs/heads/" + t.Branch
	if putIn(r, branch, []byte(head+"\n")) != nil { // something stands in the way
		r.RemoveAll("refs/heads")
		err = putIn(r, branch, []byte(head+"\n"))
	}
	for _, n := range merging {
		r.Remove(n)
	}
	return errors.Join(err, putIn(r, "HEAD", []byte("ref: "+branch+"\n")), putIn(r, "index", index))
}

// showMerge hands a merge that we began in the task's folder over to the agent's git, conflicts and all.
func showMerge(t *Task, w tree) error {
	r, err := adminOf(t)
	if err != nil {
		return err
	}
	defer r.Close()
	copyIn := func(name string) error {
		b, err := os.ReadFile(filepath.Join(w.admin, name))
		if err == nil {
			err = putIn(r, name, b)
		}
		return err
	}
	if err := filepath.WalkDir(filepath.Join(w.admin, "objects"), func(at string, d fs.DirEntry, err error) error {
		name, rerr := filepath.Rel(w.admin, at)
		if err != nil || rerr != nil || !d.Type().IsRegular() || strings.HasPrefix(filepath.ToSlash(name), "objects/info/") {
			return errors.Join(err, rerr)
		}
		if _, err := r.Lstat(name); err == nil {
			return nil
		}
		return copyIn(name)
	}); err != nil {
		return err
	}
	return errors.Join(copyIn("index"), copyIn("MERGE_MSG"), copyIn("MERGE_HEAD"))
}

// ---- Whose commit it is ----

// These lines of git's log of a copy tell of a commit that was made there, and not only moved to.
var madeLine = regexp.MustCompile(`^(commit( \([a-z]+\))?: |cherry-pick: |revert: |am: |(rebase|pull)\b.* \((pick|squash|fixup|reword|edit|continue|merge)\): |(merge|pull)\b.*: Merge made )`)

// madeIn lists the commits that were made in the task's copy: by us, or by git as its log there tells. whole says that
// nothing is missing from that log.
func madeIn(t *Task) (made map[string]bool, whole bool) {
	known := map[string]bool{t.Fork: true, t.Head: true, strings.Repeat("0", len(t.Fork)): true} // where the branch was put without git's log
	made = map[string]bool{}
	for _, id := range t.Made {
		made[id], known[id] = true, true
	}
	at := ""
	whole = true
	for l := range strings.Lines(readPlain(filepath.Join(t.Admin, "logs", "HEAD"))) {
		ids, what, _ := strings.Cut(strings.TrimSpace(l), "\t")
		f := strings.Fields(ids)
		if len(f) < 2 {
			whole = false
			continue
		}
		whole = whole && (f[0] == at || known[f[0]])
		if at = f[1]; madeLine.MatchString(what) && !strings.Contains(strings.ToLower(what), "fast-forward") {
			made[at] = true
		}
	}
	now := idIn(t.Admin, "HEAD")
	return made, whole && now != "" && (now == at || known[now])
}

// takenIn says whether the copy shows signs that it took these commits over from elsewhere: git fetched them, or its
// log is whole and they do not lie in the copy's own store. None of them is in what madeIn lists.
func (e *Engine) takenIn(ctx context.Context, p core.Project, t *Task, commits []string, since string, whole bool) (bool, error) {
	args := []string{"rev-list", "^" + since}
	for l := range strings.Lines(readPlain(filepath.Join(t.Admin, "FETCH_HEAD"))) {
		if id, _, _ := strings.Cut(l, "\t"); commitID.MatchString(id) && e.git.tip(ctx, p.Path, id) != "" {
			args = append(args, id)
		}
	}
	if len(args) > 2 {
		out, err := e.git.run(ctx, p.Path, args...)
		if err != nil {
			return false, err
		}
		if commits = without(commits, strings.Fields(out)); len(commits) == 0 {
			return true, nil
		}
	}
	if !whole {
		return false, nil
	}
	stored, err := e.storedIn(ctx, filepath.Join(t.Admin, "objects"), commits)
	return len(stored) == 0, err
}

// storedIn picks the objects that lie in one store itself, and not in one that it borrows from.
func (e *Engine) storedIn(ctx context.Context, store string, ids []string) (found []string, err error) {
	packed := map[string]bool{}
	packs, _ := os.ReadDir(filepath.Join(store, "pack"))
	for _, d := range packs {
		if !strings.HasSuffix(d.Name(), ".idx") || !d.Type().IsRegular() {
			continue
		}
		f, err := os.Open(filepath.Join(store, "pack", d.Name()))
		if err != nil {
			continue
		}
		out, err := e.git.call(ctx, e.home, gitCall{input: f}, "show-index", "--object-format="+kindOf(ids[0]))
		f.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		} else if err != nil {
			continue // no list that git can read
		}
		for l := range strings.Lines(out) {
			if w := strings.Fields(l); len(w) > 1 {
				packed[w[1]] = true
			}
		}
	}
	for _, id := range ids {
		if _, err := os.Lstat(filepath.Join(store, id[:2], id[2:])); err == nil || packed[id] {
			found = append(found, id)
		}
	}
	return found, nil
}

// ---- True objects ----

// verify reads every object that commit adds to old, as the project's git reads it, and works out its id again. Git
// itself does not look when it reads.
func (e *Engine) verify(ctx context.Context, p core.Project, commit string, old ...string) error {
	args := []string{"rev-list", "--objects", "--no-object-names", commit}
	for _, c := range old {
		if c != "" {
			args = append(args, "^"+c)
		}
	}
	ids, err := e.git.run(ctx, p.Path, append(args, "--")...)
	if err != nil || ids == "" {
		return err
	}
	pr, pw := io.Pipe()
	read := make(chan error, 1)
	go func() {
		err := trueObjects(pr)
		pr.CloseWithError(err)
		read <- err
	}()
	_, err = e.git.call(ctx, p.Path, gitCall{stdin: ids + "\n", out: pw}, "cat-file", "--batch")
	pw.CloseWithError(err)
	if bad := <-read; bad != nil && ctx.Err() == nil {
		return fmt.Errorf("git's store in %s holds something that is not what it says it is: %w", p.Path, bad)
	}
	return err
}

func trueObjects(r io.Reader) error {
	in := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := in.ReadString('\n')
		if err == io.EOF && line == "" {
			return nil
		} else if err != nil {
			return err
		}
		var id, kind string
		var size int64
		if n, _ := fmt.Sscanf(line, "%s %s %d", &id, &kind, &size); n != 3 {
			return errors.New(oneLine(line, 200))
		}
		h := gitHash(len(id))
		fmt.Fprintf(h, "%s %d\x00", kind, size)
		if _, err := io.CopyN(h, in, size); err != nil {
			return err
		}
		if hex.EncodeToString(h.Sum(nil)) != id {
			return errors.New(kind + " " + id)
		}
		if _, err := in.Discard(1); err != nil {
			return err
		}
	}
}
