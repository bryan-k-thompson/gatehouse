package importer

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gatehouse/internal/core"
)

// git runs a read-only git command that takes no locks and starts none of the project's own hooks.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, stop := context.WithTimeout(ctx, 20*time.Second)
	defer stop()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir, "-c", "core.fsmonitor=false", "-c", "core.hooksPath=" + os.DevNull}, args...)...)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	return strings.TrimSpace(out.String()), err
}

func isDir(p string) bool {
	i, err := os.Stat(p)
	return err == nil && i.IsDir()
}

// project finds the git project a folder belongs to, adds it once, and gives its main folder ("" when there is none).
func (s *scan) project(dir, name string) (string, error) {
	if dir == "" {
		return "", nil
	}
	s.repoMu.Lock()
	defer s.repoMu.Unlock()
	if root, seen := s.repos[dir]; seen || s.again {
		return root, nil
	}
	root := mainFolder(s.ctx, dir)
	s.repos[dir] = root
	if root == "" || slices.ContainsFunc(s.projects, func(p core.Project) bool { return p.Path == root }) {
		return root, nil
	}
	if name == "" {
		name = filepath.Base(root)
	}
	p := core.Project{Name: name, Path: root, Base: baseBranch(s.ctx, root), Merge: "local"}
	if url, err := git(s.ctx, root, "remote", "get-url", "origin"); err == nil {
		p.Remote = urlLogin.ReplaceAllString(url, "$1")
	}
	s.projects = append(s.projects, p)
	return root, s.item("project", root, p.Name, time.Time{}, map[string]any{"path": root, "base": p.Base, "remote": p.Remote})
}

// mainFolder is the project's own checkout, also when dir is one of its worktrees.
func mainFolder(ctx context.Context, dir string) string {
	if !isDir(dir) {
		return ""
	}
	common, err := git(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return ""
	}
	if filepath.Base(common) == ".git" {
		return filepath.Dir(common)
	}
	if bare, _ := git(ctx, common, "rev-parse", "--is-bare-repository"); bare == "true" {
		return "" // no checkout of its own to work from
	}
	root, _ := git(ctx, dir, "rev-parse", "--show-toplevel")
	return root
}

func baseBranch(ctx context.Context, root string) string {
	if b, err := git(ctx, root, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); err == nil {
		return strings.TrimPrefix(b, "origin/")
	}
	for _, b := range []string{"main", "master"} {
		if _, err := git(ctx, root, "rev-parse", "--verify", "--quiet", "refs/heads/"+b); err == nil {
			return b
		}
	}
	b, _ := git(ctx, root, "symbolic-ref", "--short", "HEAD")
	return b
}

// worktree describes one worktree as it is on disk now, and names unsaved work.
func (s *scan) worktree(dir string, body map[string]any) {
	if s.again || dir == "" {
		return
	}
	body["worktree"] = dir
	if !isDir(dir) {
		body["worktree_gone"] = true
		return
	}
	if head, err := git(s.ctx, dir, "rev-parse", "--verify", "--quiet", "HEAD"); err == nil {
		body["head"] = head
	}
	if st, err := git(s.ctx, dir, "status", "--porcelain"); err == nil && st != "" {
		n := strings.Count(st, "\n") + 1
		body["unsaved_files"] = n
		s.say(fmt.Sprintf("Unsaved work in %s (%d files): it stays in that folder. Commit it there, then start a task from its branch", dir, n))
	}
}

func home(parts ...string) string {
	h, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(append([]string{h}, parts...)...)
}
