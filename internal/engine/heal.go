package engine

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"gatehouse/internal/core"
)

// heal repairs what a power cut can leave of git's files. Everything we and git write is forced to disk in an order
// that should leave nothing broken, but an agent's own git, an old git or a careless disk may not have done so.
// It looks only at what was written since the life that was cut off began.
func (e *Engine) heal(ctx context.Context) {
	var copies []*Task
	for _, i := range e.Tasks() {
		if t := e.task(i.ID); t.Admin != "" && t.Boot == "" && !t.Cleaned {
			copies = append(copies, t)
		}
	}
	e.mu.Lock()
	projects := make([]core.Project, 0, len(e.projects))
	for _, p := range e.projects {
		projects = append(projects, p)
	}
	e.mu.Unlock()
	for _, p := range projects {
		e.healProject(ctx, p, copies)
	}
	for _, t := range copies { // they hold nothing that is not elsewhere too, and are made again when needed
		e.dropOwn(t.Spec.ID)
	}
	slots := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for _, t := range copies {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			if err := e.healCopy(ctx, t); err != nil && ctx.Err() == nil {
				e.log.Warn("A task's copy was damaged when the machine stopped, and could not be repaired.", "task", t.Spec.ID, "error", err)
			}
		})
	}
	wg.Wait()
}

var looseName = regexp.MustCompile(`^[0-9a-f]{2}[/\\][0-9a-f]{38,62}$`)

// brokenObjects lists git's single-object files under a store that are empty or do not begin like one, by object name.
func brokenObjects(store string, since time.Time) map[string]string {
	bad := map[string]string{}
	dirs, _ := filepath.Glob(filepath.Join(store, "[0-9a-f][0-9a-f]"))
	for _, d := range dirs {
		if st, err := os.Lstat(d); err != nil || !st.IsDir() || st.ModTime().Before(since.Add(-time.Minute)) {
			continue
		}
		files, _ := os.ReadDir(d)
		for _, f := range files {
			full := filepath.Join(d, f.Name())
			rel, _ := filepath.Rel(store, full)
			st, err := f.Info()
			if err != nil || !st.Mode().IsRegular() || !looseName.MatchString(rel) || st.ModTime().Before(since.Add(-time.Minute)) {
				continue
			}
			if h, err := os.Open(full); err == nil {
				first := make([]byte, 1)
				if n, _ := h.Read(first); n == 0 || first[0] != 0x78 { // every such file begins with zlib's mark
					bad[filepath.Base(d)+f.Name()] = full
				}
				h.Close()
			}
		}
	}
	return bad
}

// healProject puts objects right in the person's own repository, but only those that a task's copy still has whole:
// they are our work. What the person made is named, not touched.
func (e *Engine) healProject(ctx context.Context, p core.Project, copies []*Task) {
	common, err := e.commonDir(ctx, p)
	if err != nil {
		return
	}
	for id, file := range brokenObjects(filepath.Join(common, "objects"), e.crashed) {
		fixed := false
		for _, t := range copies {
			if t.Spec.Project != p.ID {
				continue
			}
			w := tree{t.Dir, e.ownAt(t.Spec.ID)} // it may be damaged too, but what has the right id is right
			env := append(w.env(), borrow(filepath.Join(t.Admin, "objects")))
			kind, err := e.git.call(ctx, w.dir, gitCall{env: env}, "cat-file", "-t", id)
			if err != nil {
				continue
			}
			kind = strings.TrimSpace(kind)
			whole, err := e.git.call(ctx, w.dir, gitCall{env: env}, "cat-file", kind, id)
			if is := gitHash(len(id)); err == nil {
				fmt.Fprintf(is, "%s %d\x00%s", kind, len(whole), whole)
				if hex.EncodeToString(is.Sum(nil)) != id || os.Remove(file) != nil {
					continue
				}
				_, err = e.git.call(ctx, p.Path, gitCall{input: strings.NewReader(whole)}, "hash-object", "-w", "--literally", "-t", kind, "--stdin")
				fixed = err == nil
				break
			}
		}
		if !fixed {
			e.log.Warn("Git's store in the project has a file that was damaged when the machine stopped.", "file", file)
		}
	}
}

// healCopy makes git work again in a task's own copy. Its files stay as they are; commits of the agent that did not
// reach the disk become unsaved changes again.
func (e *Engine) healCopy(ctx context.Context, t *Task) error {
	w := t.tree()
	touched := false
	for _, n := range []string{"index", "HEAD", "logs/HEAD", "refs/heads", "refs/heads/gatehouse", "objects"} {
		st, err := os.Stat(filepath.Join(w.admin, filepath.FromSlash(n)))
		touched = touched || err == nil && !st.ModTime().Before(e.crashed.Add(-time.Minute))
	}
	if _, err := os.Stat(w.dir); err != nil || !touched {
		return nil
	}
	unlock(w)
	bad := brokenObjects(filepath.Join(w.admin, "objects"), e.crashed)
	for _, f := range bad {
		os.Remove(f)
	}
	r, err := adminOf(t)
	if err != nil {
		return err
	}
	defer r.Close()
	if len(strings.TrimSpace(readPlain(filepath.Join(w.admin, "MERGE_HEAD")))) < 40 {
		r.Remove("MERGE_HEAD")
	}
	at := idIn(w.admin, "HEAD")
	mine, err := e.own(ctx, t)
	if err != nil {
		return err
	}
	if len(bad) == 0 && at != "" && wholeIndex(readPlain(filepath.Join(w.admin, "index")), len(t.Fork)) && e.take(ctx, t, mine, at) == nil {
		return nil
	}
	if at = e.git.tip(ctx, e.project(t.Spec.Project).Path, keepRef(t.Spec.ID)); at == "" {
		at = t.Fork
	}
	filepath.WalkDir(filepath.Join(w.admin, "refs"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() && len(strings.TrimSpace(readPlain(p))) < 40 {
			os.Remove(p)
		}
		return nil
	})
	defer e.hold(mine)()
	if _, err := e.git.in(ctx, mine, "read-tree", "--reset", at); err != nil {
		return err
	}
	e.git.in(ctx, mine, "update-index", "-q", "--refresh")
	err = show(t, mine, at)
	syncTree(w.dir)
	e.log.Info("A task's copy was damaged when the machine stopped, and was repaired.", "task", t.Spec.ID)
	return err
}

// wholeIndex checks the sum at the end of git's index. Some settings leave the sum out, as zeros.
func wholeIndex(b string, size int) bool {
	n := len(b) - size/2
	if n < 12 || b[:4] != "DIRC" {
		return false
	}
	h := gitHash(size)
	io.WriteString(h, b[:n])
	return b[n:] == string(h.Sum(nil)) || strings.Trim(b[n:], "\x00") == ""
}
