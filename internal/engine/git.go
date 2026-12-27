package engine

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gatehouse/internal/core"
)

// gitTool runs git the same careful way every time: never a hook (they could come from the change), never a
// prompt, never background housekeeping, and everything it writes forced to disk.
type gitTool struct {
	bin   string
	flags []string
	env   []string
}

func findGit(mark string) gitTool {
	bin, err := exec.LookPath("git")
	if err != nil {
		return gitTool{}
	}
	g := gitTool{bin: bin, env: cleanEnv(func(n string) bool {
		return strings.HasPrefix(n, "GATEHOUSE_") || strings.HasPrefix(n, "GIT_") && !strings.HasPrefix(n, "GIT_SSH") && !strings.HasPrefix(n, "GIT_SSL")
	}, "GIT_TERMINAL_PROMPT=0", "LC_ALL=C", "GIT_NO_REPLACE_OBJECTS=1", "GIT_GRAFT_FILE=/dev/null", mark)}
	flags := []string{"core.hooksPath=/dev/null", "core.fsmonitor=false", "core.quotePath=false", "core.fsync=all", "core.fsyncMethod=fsync", // "batch" leaves empty objects behind after a power cut on Linux

		"protocol.ext.allow=never", "submodule.recurse=false", "gc.auto=0", "maintenance.auto=false", "commit.gpgSign=false",
		"rerere.enabled=false", "advice.detachedHead=false", "advice.graftFileDeprecated=false", "checkout.workers=0", "core.trustctime=true", "core.checkStat=default", "init.defaultRefFormat=files",
		"core.commitGraph=false"} // a commit-graph can say something else than the commits do
	if out, err := exec.Command(bin, "version").Output(); err == nil {
		if m := regexp.MustCompile(`(\d+)\.(\d+)`).FindStringSubmatch(string(out)); m != nil {
			if major, _ := strconv.Atoi(m[1]); major == 2 {
				if minor, _ := strconv.Atoi(m[2]); minor < 36 {
					flags = append(flags, "core.fsyncObjectFiles=true")
				}
			}
		}
	}
	for _, f := range flags {
		g.flags = append(g.flags, "-c", f)
	}
	return g
}

type gitError struct {
	args []string
	code int
	text string
}

func (e *gitError) Error() string {
	if e.text == "" {
		return "git " + e.args[0] + " failed"
	}
	return oneLine(hidePasswords(e.text), 600)
}

var urlPassword = regexp.MustCompile(`(https?://)[^/@\s]+@`)

func hidePasswords(s string) string { return urlPassword.ReplaceAllString(s, "$1") }

type gitCall struct {
	alone bool // without helpers that could go on writing files when it dies
	stdin string
	input io.Reader
	env   []string
	limit time.Duration
	out   io.Writer // gets what git prints, instead of the caller
}

func (g gitTool) call(ctx context.Context, dir string, c gitCall, args ...string) (string, error) {
	if c.limit == 0 {
		c.limit = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, c.limit)
	defer cancel()
	flags := g.flags[:len(g.flags):len(g.flags)]
	if c.alone {
		flags = append(flags, "-c", "checkout.workers=1")
	}
	cmd := startable(ctx, dir, append(g.env[:len(g.env):len(g.env)], c.env...), g.bin, append(flags, args...)...)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if c.out != nil {
		cmd.Stdout = c.out
	}
	cmd.Stdin = c.input
	if c.stdin != "" {
		cmd.Stdin = strings.NewReader(c.stdin)
	}
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return "", fmt.Errorf("git %s took too long and was stopped", args[0])
	} else if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return out.String(), &gitError{args, exit.ExitCode(), strings.TrimSpace(errs.String())}
		}
		return "", err
	}
	return out.String(), nil
}

func (g gitTool) run(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := g.call(ctx, dir, gitCall{}, args...)
	return strings.TrimRight(out, "\r\n"), err
}

// tip is the commit a full ref name points at, or "".
func (g gitTool) tip(ctx context.Context, dir, ref string) string {
	out, err := g.run(ctx, dir, "rev-parse", "--verify", "-q", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return ""
	}
	return out
}

func (g gitTool) contains(ctx context.Context, dir, newer, older string) bool {
	_, err := g.run(ctx, dir, "merge-base", "--is-ancestor", older, newer)
	return err == nil
}

// identity fills in who commits when the person has not told git, without writing to their settings.
func (g gitTool) identity(ctx context.Context, dir, name string) []string {
	have, _ := g.run(ctx, dir, "config", "user.name")
	mail, _ := g.run(ctx, dir, "config", "user.email")
	if have == "" {
		have = name
	}
	if have = strings.Trim(oneLine(have, 100), "<> .,"); have == "" {
		have = "Gatehouse"
	}
	if mail == "" {
		mail = "gatehouse@localhost"
	}
	return []string{"GIT_AUTHOR_NAME=" + have, "GIT_AUTHOR_EMAIL=" + mail, "GIT_COMMITTER_NAME=" + have, "GIT_COMMITTER_EMAIL=" + mail}
}

// ---- The task's own copy ----

// tree is a private copy of the project: a repository of its own that borrows the project's objects. Nothing done
// with git inside it reaches the project's branches, settings, hooks or stash. Its git folder lies beside the
// files, and we always name it ourselves. Once an agent has been in it, we use git there no more (see own.go).
type tree struct{ dir, admin string }

func (t tree) env() []string { return []string{"GIT_DIR=" + t.admin, "GIT_WORK_TREE=" + t.dir} }

func (g gitTool) in(ctx context.Context, t tree, args ...string) (string, error) {
	out, err := g.call(ctx, t.dir, gitCall{env: t.env()}, args...)
	return strings.TrimRight(out, "\r\n"), err
}

// commonDir is the project's git folder, shared by all the person's own copies.
func (e *Engine) commonDir(ctx context.Context, p core.Project) (string, error) {
	common, err := e.git.run(ctx, p.Path, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", fmt.Errorf("the project folder %s cannot be used: %w", p.Path, err)
	}
	if common = filepath.FromSlash(common); !filepath.IsAbs(common) {
		common = filepath.Join(p.Path, common)
	}
	return common, nil
}

func (e *Engine) treeAt(name string) tree {
	d := filepath.Join(e.home, "worktrees", name)
	return tree{d, d + ".git"}
}

// keepRef is where the project itself holds on to a task's work, out of sight of its branches. It also keeps
// `git gc` in the project from removing objects the task's copy borrows.
func keepRef(id string) string { return "refs/gatehouse/" + id }

// inherited are the project's own settings that change what a copy's files and commits look like.
const inherited = `^(user\.|core\.(autocrlf|eol|safecrlf|longpaths)$|filter\.|submodule\.)`

// furnish gives a new repository of ours what it needs of the project: its objects, and those settings.
func (e *Engine) furnish(ctx context.Context, p core.Project, admin, common string) error {
	var err error
	put := func(name, text string) {
		f := filepath.Join(admin, filepath.FromSlash(name))
		if werr := os.MkdirAll(filepath.Dir(f), 0o700); werr == nil {
			err = errors.Join(err, os.WriteFile(f, []byte(text), 0o600))
		}
	}
	put("objects/info/alternates", filepath.ToSlash(filepath.Join(common, "objects"))+"\n")
	for _, f := range []string{"shallow", "info/exclude", "info/attributes"} {
		b, _ := os.ReadFile(filepath.Join(common, filepath.FromSlash(f)))
		if f == "info/exclude" {
			b = append(b, "\n"+strings.Join(NeverCommit, "\n")+"\n"...)
		}
		if len(b) > 0 {
			put(f, string(b))
		}
	}
	own := "[core]\n\tfsync = all\n\tfsyncMethod = fsync\n[gc]\n\tauto = 0\n" // for the git commands of the agent
	if theirs, _ := e.git.run(ctx, p.Path, "config", "--local", "-z", "--get-regexp", inherited); theirs != "" {
		for _, kv := range strings.Split(strings.TrimRight(theirs, "\x00"), "\x00") {
			k, v, _ := strings.Cut(kv, "\n")
			own += configLine(k, v)
		}
	}
	f, ferr := os.OpenFile(filepath.Join(admin, "config"), os.O_APPEND|os.O_WRONLY, 0o600)
	if ferr == nil {
		_, ferr = f.WriteString(own)
		ferr = errors.Join(ferr, f.Close())
	}
	return errors.Join(err, ferr)
}

func kindOf(commit string) string {
	if len(commit) == 64 {
		return "sha256"
	}
	return "sha1"
}

// NeverCommit is what Gatehouse leaves out when it commits files for someone, in the form .gitignore has: things a
// tool makes again by itself, and things that look private. The project's own .gitignore has the last word.
var NeverCommit = append([]string{"node_modules/", ".venv/", "venv/", "__pycache__/", "*.pyc", ".pytest_cache/", ".mypy_cache/", ".ruff_cache/", ".DS_Store"}, private...)

var private = []string{".env", ".env.*", "!.env.example", "!.env.sample", "!.env.template", "!.env.dist", "*.pem", "*.key", "*.p12", "*.pfx", "id_rsa*", "id_ed25519*", "id_ecdsa*"}

// leftOut names files in the copy that are not part of the change because they look private.
func (e *Engine) leftOut(ctx context.Context, w tree) string {
	args := []string{"ls-files", "--others", "--ignored", "-z"}
	for _, p := range private {
		args = append(args, "--exclude="+p)
	}
	out, _ := e.git.in(ctx, w, args...)
	var files []string
	for _, f := range strings.FieldsFunc(out, func(r rune) bool { return r == 0 }) {
		// A certificate inside somebody's package is not news.
		if !slices.ContainsFunc(strings.Split(path.Dir(f), "/"), func(d string) bool { return slices.Contains(caches, d) }) {
			files = append(files, f)
		}
	}
	return oneLine(strings.Join(files, ", "), 300)
}

// addTree makes a copy at commit. branch "" means no branch. main, when given, is the base branch's name and tip,
// so that the agent can merge from it. What a crash left half made is replaced.
func (e *Engine) addTree(ctx context.Context, p core.Project, name, branch, commit string, main ...string) (t tree, err error) {
	t = e.treeAt(name)
	bad := func(err error) (tree, error) {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return t, fmt.Errorf("could not make a copy of %s: %w", p.Path, err)
	}
	common, err := e.commonDir(ctx, p)
	if err != nil {
		return t, err
	}
	for n := 2; ; n++ { // on Windows a program left behind can hold on to the old copy; then this one goes beside it
		err := removeTree(t)
		if err == nil {
			break
		} else if n > 9 {
			return t, err
		}
		t = e.treeAt(fmt.Sprintf("%s~%d", name, n))
	}
	if _, err := e.git.run(ctx, e.home, "init", "-q", "--template=", "--object-format="+kindOf(commit), "--separate-git-dir="+t.admin, t.dir); err != nil {
		return bad(err)
	}
	// Some projects work out their version from tags. Written as one file, thousands of them cost nothing.
	tags, _ := e.git.run(ctx, p.Path, "for-each-ref", "refs/tags", "--format=%(objectname) %(refname)%(if)%(*objectname)%(then)%0a^%(*objectname)%(end)")
	err = e.furnish(ctx, p, t.admin, common)
	if tags != "" && err == nil {
		err = os.WriteFile(filepath.Join(t.admin, "packed-refs"), []byte("# pack-refs with: peeled fully-peeled sorted \n"+tags+"\n"), 0o600)
	}
	if err != nil {
		return bad(err)
	}
	refs := ""
	if len(main) == 2 {
		refs = "update refs/heads/" + main[0] + " " + main[1] + "\n"
	}
	if branch != "" {
		refs += "update refs/heads/" + branch + " " + commit + "\n"
	}
	if refs != "" {
		if _, err := e.git.call(ctx, t.dir, gitCall{env: t.env(), stdin: refs}, "update-ref", "--stdin"); err != nil {
			return bad(err)
		}
	}
	head := []string{"update-ref", "--no-deref", "HEAD", commit}
	if branch != "" {
		head = []string{"symbolic-ref", "HEAD", "refs/heads/" + branch}
	}
	for _, args := range [][]string{head, {"reset", "-q", "--hard"}} {
		if _, err := e.git.in(ctx, t, args...); err != nil {
			return bad(err)
		}
	}
	e.addSubmodules(ctx, p, t, common)
	return t, ctx.Err()
}

func configLine(key, value string) string {
	section, name := key, ""
	if i := strings.LastIndexByte(key, '.'); i >= 0 {
		section, name = key[:i], key[i+1:]
	}
	quote := strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "\n", "\\n", "\t", "\\t").Replace
	if top, sub, ok := strings.Cut(section, "."); ok {
		section = top + ` "` + strings.NewReplacer("\\", "\\\\", "\"", "\\\"").Replace(sub) + `"`
	}
	return "[" + section + "]\n\t" + name + " = \"" + quote(value) + "\"\n"
}

// addSubmodules fills in the project's submodules, from the person's own copies of them where there are any.
func (e *Engine) addSubmodules(ctx context.Context, p core.Project, t tree, common string) {
	if st, err := os.Lstat(filepath.Join(t.dir, ".gitmodules")); err != nil || !st.Mode().IsRegular() {
		return
	}
	names, _ := e.git.run(ctx, t.dir, "config", "--file", filepath.Join(t.dir, ".gitmodules"), "--name-only", "--get-regexp", `^submodule\..*\.url$`)
	var args []string
	local := true
	for _, k := range strings.Fields(names) {
		name := strings.TrimSuffix(strings.TrimPrefix(k, "submodule."), ".url")
		mine := filepath.Join(common, "modules", filepath.FromSlash(name))
		if st, err := os.Stat(filepath.Join(mine, "objects")); err == nil && st.IsDir() && within(mine, common) {
			args = append(args, "-c", k+"="+mine)
		} else {
			local = false
		}
	}
	if local {
		args = append(args, "-c", "protocol.file.allow=always")
	}
	if _, err := e.git.in(ctx, t, append(args, "submodule", "update", "--init", "--recursive", "--quiet")...); err != nil && ctx.Err() == nil {
		e.log.Warn("Some of the project's submodules could not be fetched, so the task's copy is missing them.", "project", p.Name, "error", err)
	}
}

// keep brings what the copy's HEAD holds into the project's own store, forced to disk, and pins it there.
func (e *Engine) keep(ctx context.Context, p core.Project, w tree, ref string) error {
	l := e.repoLock(p)
	l.Lock()
	defer l.Unlock()
	if err := e.unlockKeep(ctx, p, ref); err != nil {
		return err
	}
	_, err := e.git.run(ctx, p.Path, "fetch", "-q", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", "--no-auto-maintenance", "--upload-pack=git upload-pack", w.admin, "+HEAD:"+ref)
	if err != nil {
		return fmt.Errorf("the task's work could not be saved into the project: %w", err)
	}
	common, err := e.commonDir(ctx, p)
	syncTree(common) // git forces the files to disk, but not their names
	return err
}

// unlockKeep removes a lock on one of our own refs that a killed git left. Nobody else ever writes those.
func (e *Engine) unlockKeep(ctx context.Context, p core.Project, ref string) error {
	common, err := e.commonDir(ctx, p)
	if err == nil {
		os.Remove(filepath.Join(common, filepath.FromSlash(ref)+".lock"))
	}
	return err
}

// removeTree deletes a private copy. The files go first: while the git folder is there, what is left can be judged.
func removeTree(t tree) error {
	for _, d := range []string{t.dir, t.admin} {
		if err := os.RemoveAll(d); err != nil {
			filepath.WalkDir(d, func(p string, de fs.DirEntry, err error) error {
				if de != nil && de.IsDir() {
					os.Chmod(p, 0o700)
				}
				return nil
			})
			if err = os.RemoveAll(d); err != nil {
				return fmt.Errorf("could not clear the old copy %s: %w", d, err)
			}
		}
	}
	return nil
}

// unlock removes what a killed git left locked in a task's own copy. Nobody else has any business there.
func unlock(w tree) {
	if !isDir(w.admin) {
		return
	}
	locks, _ := os.ReadDir(w.admin)
	for _, l := range locks {
		if strings.HasSuffix(l.Name(), ".lock") {
			os.Remove(filepath.Join(w.admin, l.Name()))
		}
	}
	filepath.WalkDir(filepath.Join(w.admin, "refs"), func(p string, _ fs.DirEntry, _ error) error {
		if strings.HasSuffix(p, ".lock") {
			os.Remove(p)
		}
		return nil
	})
}

// clearScratch removes the short-lived copies (checks, review, merge) a crash left behind.
func (e *Engine) clearScratch() {
	for _, kind := range []string{".check", ".review", ".merge", ".hunt", ".prove"} {
		found, _ := filepath.Glob(filepath.Join(e.home, "worktrees", "*"+kind+"*"))
		for _, d := range found {
			removeTree(tree{d, d})
		}
	}
	old, _ := filepath.Glob(filepath.Join(e.home, "index-*"))
	for _, f := range old {
		os.Remove(f)
	}
}

// ---- What a turn left behind ----

// snapshot turns the state of the task's copy into one commit on its branch. fix says, for the agent, what stops
// the folder from being exactly that commit.
func (e *Engine) snapshot(ctx context.Context, t *Task) (head, fix string, err error) {
	p := e.project(t.Spec.Project)
	if !isDir(t.Dir) {
		return "", "", fmt.Errorf("the task's folder %s is gone", t.Dir)
	}
	for _, d := range []string{"rebase-merge", "rebase-apply"} {
		if isDir(filepath.Join(t.Admin, d)) {
			return "", "A git rebase in your folder is not finished. Finish it (git rebase --continue) or undo it (git rebase --abort).", nil
		}
	}
	at := idIn(t.Admin, "HEAD")
	if at == "" {
		return "", "", errors.New("the task's folder has lost its git history")
	}
	w, err := e.own(ctx, t)
	if err != nil {
		return "", "", err
	}
	b, err := e.base(ctx, p, t)
	if err != nil {
		return "", "", err
	}
	parents := []string{at}
	for l := range strings.Lines(readPlain(filepath.Join(t.Admin, "MERGE_HEAD"))) {
		// Only the base may count as merged. What came from elsewhere is simply part of the change.
		if l = strings.TrimSpace(l); commitID.MatchString(l) && e.git.contains(ctx, p.Path, b.tip, l) {
			parents = append(parents, l)
		}
	}
	args := []string{"commit-tree"}
	more := false // than one parent
	for i, c := range parents {
		if err := e.take(ctx, t, w, c); err != nil {
			if ctx.Err() != nil {
				return "", "", ctx.Err()
			}
			return "", "What you committed cannot be used (" + err.Error() + "). Go back to a commit that is whole (git reset), then commit your work again.", nil
		}
		if i > 0 {
			if _, err := e.git.in(ctx, w, "merge-base", "--is-ancestor", c, at); err == nil {
				continue // it was committed already
			}
			more = true
		}
		args = append(args, "-p", c)
	}
	syncTree(w.dir) // before the commit, so that no power cut can leave the commit and files that look like later edits
	_, id, inside, err := e.foldTask(ctx, t, at)
	if ctx.Err() != nil {
		return "", "", ctx.Err()
	} else if err != nil {
		return "", "Your files could not be added to git: " + err.Error(), nil
	}
	if len(inside) > 0 {
		return "", "These changes are inside another git repository in your folder, so they are not part of your change: " + oneLine(strings.Join(inside, ", "), 500) + ". Undo them, or make the change without touching it.", nil
	}
	if left, err := e.marked(ctx, t, w, at, id); err != nil {
		return "", "", err
	} else if len(left) > 0 {
		return "", "These files still have conflict marks (<<<<<<<) from a merge: " + oneLine(strings.Join(left, ", "), 500) + ". Edit them so that both sides keep working.", nil
	}
	changes, err := e.differs(ctx, w, t.Fork, id)
	if err != nil {
		return "", "", err
	}
	for _, c := range changes {
		if c.newMode == "160000" && c.oldMode != "160000" {
			known, _ := e.git.in(ctx, w, "config", "--blob", id+":.gitmodules", "--get-regexp", `\.path$`)
			if !strings.Contains(known+"\n", " "+c.path+"\n") {
				return "", "The folder " + c.path + " is a git repository of its own, so its files are not part of your change. Delete its .git folder, or delete it.", nil
			}
		}
		if c.newMode == "160000" && e.lacks(ctx, p, w, id, c) {
			return "", fmt.Sprintf("The submodule %s is at the commit %s, which the project's own copy of it does not have. Commits made inside a submodule are not part of your change, so nobody else would get them. "+
				"Put it back with: git submodule update %s. If that commit is already on the submodule's server, it first has to be fetched in the project itself: git -C %s fetch.", c.path, c.newSHA[:12], c.path, c.path), nil
		}
	}
	head = at
	if was, err := e.git.treeOf(ctx, w, at); err != nil {
		return "", "", err
	} else if was != id || more {
		msg := oneLine(t.Spec.Title, 200)
		if msg == "" {
			msg = "Work on a Gatehouse task"
		}
		out, err := e.git.call(ctx, w.dir, gitCall{stdin: msg + "\n", env: append(w.env(), e.git.identity(ctx, p.Path, "")...)}, append(args, id)...)
		if err != nil {
			return "", "", fmt.Errorf("the work could not be committed: %w", err)
		}
		head = strings.TrimSpace(out)
		if err := e.save(t, func(t *Task, _ *tx) error { t.Made = append(slices.Clone(t.Made), head); return nil }); err != nil {
			return "", "", err
		}
	}
	if _, err := e.git.in(ctx, w, "update-ref", "--no-deref", "HEAD", head); err != nil {
		return "", "", err
	}
	if err := e.keep(ctx, p, w, keepRef(t.Spec.ID)); err != nil {
		return "", "", err
	}
	if err := e.verify(ctx, p, head, t.Fork, t.BaseSeen); err != nil {
		return "", "", err
	}
	// Whatever branch the agent ended on, its work belongs on the task's branch.
	if err := show(t, w, head); err != nil {
		return "", "", err
	}
	return head, "", nil
}

// lacks says that the project has its own copy of a submodule, and that a commit is not in it.
func (e *Engine) lacks(ctx context.Context, p core.Project, w tree, id string, c rawChange) bool {
	common, err := e.commonDir(ctx, p)
	if err != nil {
		return false
	}
	known, _ := e.git.in(ctx, w, "config", "--blob", id+":.gitmodules", "-z", "--get-regexp", `\.path$`)
	for _, kv := range strings.Split(known, "\x00") {
		if k, v, _ := strings.Cut(kv, "\n"); v == c.path {
			mine := filepath.Join(common, "modules", filepath.FromSlash(strings.TrimSuffix(strings.TrimPrefix(k, "submodule."), ".path")))
			return within(mine, common) && isDir(filepath.Join(mine, "objects")) && e.git.tip(ctx, mine, c.newSHA) == ""
		}
	}
	return false
}

// marked picks the files of a change that still hold both sides of a conflict, when the agent was merging something.
func (e *Engine) marked(ctx context.Context, t *Task, w tree, from, id string) (left []string, err error) {
	merging := false
	for _, n := range []string{"MERGE_HEAD", "AUTO_MERGE", "CHERRY_PICK_HEAD", "REVERT_HEAD"} {
		_, err := os.Lstat(filepath.Join(t.Admin, n))
		merging = merging || err == nil
	}
	if !merging {
		return nil, nil
	}
	changes, err := e.differs(ctx, w, from, id)
	if err != nil || len(changes) == 0 {
		return nil, err
	}
	out, err := e.git.in(ctx, w, "grep", "-z", "-l", "-a", "--no-recurse-submodules", "--all-match", "-e", "^<<<<<<< ", "-e", "^=======", "-e", "^>>>>>>> ", id)
	var none *gitError
	if errors.As(err, &none) && none.code == 1 {
		return nil, nil
	}
	found := strings.Split(out, "\x00")
	for _, c := range changes {
		if slices.Contains(found, id+":"+c.path) {
			left = append(left, c.path)
		}
	}
	return left, err
}

type rawChange struct {
	oldMode, newMode, oldSHA, newSHA, status string
	path, oldPath                            string
}

// parseRaw reads `git diff --raw -z`. The mode and id of a side that has no file are "".
func parseRaw(s string) (out []rawChange) {
	f := strings.Split(s, "\x00")
	for i := 0; i+1 < len(f); {
		h := strings.Fields(strings.TrimPrefix(f[i], ":"))
		if len(h) != 5 {
			i++
			continue
		}
		for j := range h[:4] {
			if strings.Trim(h[j], "0") == "" {
				h[j] = ""
			}
		}
		c := rawChange{h[0], h[1], h[2], h[3], h[4][:1], f[i+1], ""}
		i += 2
		if (c.status == "R" || c.status == "C") && i < len(f) {
			c.oldPath, c.path = c.path, f[i]
			i++
		}
		out = append(out, c)
	}
	return out
}

var slugDrop = regexp.MustCompile(`[^a-z0-9]+`)

// branchName has only letters, digits and dashes from the title, so no title can make a strange ref.
func branchName(id, title string) string {
	slug := strings.Trim(slugDrop.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if len(slug) > 40 {
		slug = strings.Trim(slug[:40], "-")
	}
	short := slugDrop.ReplaceAllString(strings.ToLower(id), "")
	if len(short) > 10 {
		short = short[len(short)-10:]
	}
	if slug == "" {
		return "gatehouse/" + short
	}
	return "gatehouse/" + short + "-" + slug
}

// ---- Showing a change ----

type diffFile struct {
	Path    string `json:"path"`
	OldPath string `json:"old_path,omitempty"`
	Status  string `json:"status"` // added | changed | deleted | renamed
	Added   int    `json:"added"`
	Removed int    `json:"removed"`
	Patch   string `json:"patch"`
	Unseen  string `json:"unseen,omitempty"` // plain words: why the patch does not show everything that changed
}

type diffReply struct {
	Head      string     `json:"head"`
	Base      string     `json:"base"`
	Files     []diffFile `json:"files"`
	Truncated bool       `json:"truncated"`
}

const maxDiff = 2 << 20

// diff shows what the task would merge: exactly its head, or the folder as it is now while the agent works.
func (e *Engine) diff(ctx context.Context, id string) (*diffReply, error) {
	t := e.task(id)
	if t == nil {
		return nil, errors.New("this machine does not have that task")
	}
	if t.Dir == "" {
		return &diffReply{Files: []diffFile{}}, nil
	}
	p := e.project(t.Spec.Project)
	w, err := e.gate(ctx, p, t.Fork)
	if err != nil {
		return nil, err
	}
	from, to := t.Fork, t.Head
	if t.Merge != nil && t.State == core.Done && t.Merge.Old != "" {
		from = t.Merge.Old
	}
	if t.State == core.Working || t.State == core.Waiting || t.State == core.Failed || t.State == core.Stopped {
		if mine, live, err := e.liveTree(ctx, t); err == nil {
			w, to = mine, live
		}
	}
	if t.Boot == putAway {
		to = e.git.tip(ctx, p.Path, keepRef(id))
	}
	if to == "" {
		return &diffReply{Base: from, Files: []diffFile{}}, nil
	}
	if b, err := e.base(ctx, p, t); err == nil && t.State != core.Done {
		from = b.tip
	}
	if t.Head != "" {
		if mb, err := e.git.run(ctx, p.Path, "merge-base", from, t.Head); err == nil {
			from = mb
		}
	} else {
		from = t.Fork
	}
	out, err := e.changed(ctx, w, t.Head, from, to, maxDiff)
	if err != nil {
		return nil, err
	}
	for i, size := 0, 0; i < len(out.Files); i++ {
		f := out.Files[i]
		f.Patch = ""
		b, _ := json.Marshal(f)
		if size += len(b); size > maxDiff {
			out.Files = append(out.Files[:i], diffFile{Path: fmt.Sprintf("and %d more", len(out.Files)-i), Status: "changed", Unseen: "There are too many files to list."})
			out.Truncated = true
		}
	}
	return out, nil
}

const (
	notText = "This is not text."
	tooBig  = "It is too big to show."
	hugest  = 32 << 20 // bytes in a file that is still compared
	isHuge  = "The file is over 32 MB, which is too big to show."
)

// changed lists every file that differs between two commits or trees, each with its patch or the reason it has none.
// All patches together take up to max bytes. Git is told to treat every file as text and to look at every submodule,
// so no setting in the project or in the change can hide one; what is not text is found here.
func (e *Engine) changed(ctx context.Context, w tree, head, from, to string, max int) (*diffReply, error) {
	at := func(c gitCall, args ...string) (string, error) {
		c.env = w.env()
		return e.git.call(ctx, w.dir, c, args...)
	}
	raw, err := at(gitCall{}, "diff-tree", "-r", "--raw", "-z", "-M", "--no-abbrev", "--no-ext-diff", "--ignore-submodules=none", from, to, "--")
	if err != nil {
		return nil, err
	}
	kinds := parseRaw(raw)
	var ids strings.Builder
	for _, k := range kinds {
		fmt.Fprintf(&ids, "%s\n%s\n", cmp.Or(k.oldSHA, "none"), cmp.Or(k.newSHA, "none"))
	}
	sizes, err := at(gitCall{input: strings.NewReader(ids.String())}, "cat-file", "--batch-check=%(objectsize)")
	if err != nil {
		return nil, err
	}
	size := strings.Split(sizes, "\n")
	huge := func(i int) bool {
		for _, s := range size[min(2*i, len(size)):min(2*i+2, len(size))] {
			if n, _ := strconv.Atoi(s); n > hugest {
				return true
			}
		}
		return false
	}
	args := []string{"diff-tree", "-r", "-p", "-M", "-a", "--no-color", "--no-ext-diff", "--no-textconv", "--ignore-submodules=none", "--submodule=short", "--src-prefix=a/", "--dst-prefix=b/", from, to, "--"}
	for i, k := range kinds {
		if huge(i) && len(args) < 200 {
			args = append(args, ":(top,exclude,literal)"+k.path, ":(top,exclude,literal)"+cmp.Or(k.oldPath, k.path))
		}
	}
	pr, pw := io.Pipe()
	read := make(chan map[string][]patch)
	go func() { read <- readPatches(pr, max) }()
	_, err = at(gitCall{out: pw}, args...)
	pw.Close()
	patches := <-read
	if err != nil {
		return nil, err
	}
	out := &diffReply{Head: head, Base: from, Files: []diffFile{}}
	for i, k := range kinds {
		f := diffFile{Path: k.path, OldPath: k.oldPath, Status: cmp.Or(map[string]string{"A": "added", "D": "deleted", "R": "renamed"}[k.status], "changed")}
		mine, want := patches["diff --git "+quotePath("a/"+cmp.Or(f.OldPath, f.Path))+" "+quotePath("b/"+f.Path)], 1
		if k.status == "T" { // a file that became a link, or the other way: git shows one going and one coming
			want = 2
		}
		for _, p := range mine {
			f.Patch, f.Added, f.Removed, f.Unseen = f.Patch+p.text, f.Added+p.added, f.Removed+p.removed, cmp.Or(f.Unseen, p.unseen)
		}
		switch {
		case huge(i):
			f.Patch, f.Unseen = "", isHuge
		case len(mine) != want:
			f.Patch, f.Unseen = "", "Git did not say what changed here."
		case k.oldMode == "160000" || k.newMode == "160000":
			f.Unseen = "This points to another repository, and what changed there is not shown."
		case strings.Contains(f.Patch, "\n+version https://git-lfs.github.com/spec/"):
			f.Unseen = "The project holds only a pointer to this file (Git LFS), so what is in it is not shown."
		}
		out.Truncated = out.Truncated || f.Unseen == tooBig
		out.Files = append(out.Files, f)
	}
	return out, nil
}

type patch struct {
	text           string
	added, removed int
	unseen         string
}

// readPatches takes git's patches as they come, each under its first line, which names the file. It never holds much
// more than max bytes, however large the change is. Lines of content never start with "d", so the marker is certain.
func readPatches(r io.Reader, max int) map[string][]patch {
	out := map[string][]patch{}
	in := bufio.NewReaderSize(r, 64<<10)
	var name string
	var now patch
	var text []byte
	var zero, big, body bool
	odd, size, left := 0, 0, max
	finish := func() {
		if name == "" {
			return
		}
		shown, _ := json.Marshal(strings.ToValidUTF8(string(text), "?"))
		switch {
		case now.unseen != "":
		case zero || odd*10 > size:
			now.unseen = notText
		case big || len(shown) > left:
			now.unseen = tooBig
		default:
			left -= len(shown)
			now.text = strings.ToValidUTF8(string(text), "?")
		}
		out[name] = append(out[name], now)
	}
	for start := true; ; {
		part, err := in.ReadSlice('\n')
		if start && len(part) > 0 {
			switch {
			case bytes.HasPrefix(part, []byte("diff --git ")):
				finish()
				name, now, text = strings.TrimSuffix(string(part), "\n"), patch{}, nil
				zero, big, body, odd, size = false, false, false, 0, 0
			case bytes.HasPrefix(part, []byte("@@")):
				body = true
			case body && part[0] == '+':
				now.added++
			case body && part[0] == '-':
				now.removed++
			case !body && bytes.HasPrefix(part, []byte("Binary files ")):
				now.unseen = notText
			}
		}
		if body && !zero {
			zero = bytes.IndexByte(part, 0) >= 0
			odd, size = odd+oddBytes(part), size+len(part)
		}
		if big = big || zero || len(text)+len(part) > left; big {
			text = nil
		} else {
			text = append(text, part...)
		}
		if err != nil && err != bufio.ErrBufferFull {
			finish()
			return out
		}
		start = err == nil
	}
}

// oddBytes counts what does not belong in a text: broken UTF-8, and control characters with no use there.
func oddBytes(b []byte) (n int) {
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		if r == utf8.RuneError && size == 1 || r < ' ' && !strings.ContainsRune("\t\n\v\f\r\b\x1b", r) {
			n++
		}
		b = b[size:]
	}
	return n
}

// quotePath writes a name the way git does in a patch when core.quotePath is off.
func quotePath(s string) string {
	var b strings.Builder
	plain := true
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '"' || c == '\\':
			b.WriteString("\\" + string(rune(c)))
			plain = false
		case c >= 7 && c <= 13:
			b.WriteString("\\" + "abtnvfr"[c-7:c-6])
			plain = false
		case c < 0x20 || c == 0x7f:
			fmt.Fprintf(&b, "\\%03o", c)
			plain = false
		default:
			b.WriteByte(c)
		}
	}
	if plain {
		return s
	}
	return `"` + b.String() + `"`
}

// liveTree is the folder as it is now, as a tree in our own repository of the task.
func (e *Engine) liveTree(ctx context.Context, t *Task) (w tree, id string, err error) {
	at := idIn(t.Admin, "HEAD")
	if w, err = e.own(ctx, t); err != nil {
		return w, "", err
	}
	if err = e.take(ctx, t, w, at); err != nil {
		return w, "", err
	}
	index := filepath.Join(e.home, "index-"+newID())
	defer os.Remove(index)
	defer os.Remove(index + ".lock")
	if err = copyIndex(filepath.Join(w.admin, "index"), index); err == nil {
		id, _, err = e.fold(ctx, w, index, nil, at, "add", "-A")
	}
	return w, id, err
}
