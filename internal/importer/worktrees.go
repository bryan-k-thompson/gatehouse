package importer

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var worktreeSource = source{
	Source: Source{"worktrees", "A folder of git worktrees", "no usual place: give the folder"},
	find:   func() []Found { return nil },
	open: func(p *Plan) (walk, error) {
		var trees []string

		err := filepath.WalkDir(p.Path, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if path == p.Path {
					return fmt.Errorf("Gatehouse cannot read %s: %w", path, plainErr(err))
				}
				return fs.SkipDir
			}
			if !d.IsDir() {
				return nil
			}
			if _, err := os.Stat(filepath.Join(path, ".git")); err == nil {
				trees = append(trees, path)
				return fs.SkipDir
			}
			rel, _ := filepath.Rel(p.Path, path)
			if strings.Count(filepath.ToSlash(rel), "/") >= 3 || (d.Name() == "node_modules") {

				return fs.SkipDir
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if len(trees) == 0 {
			return nil, fmt.Errorf("There are no git worktrees or git projects in %s (Gatehouse looked four folders deep)", p.Path)
		}
		return func(s *scan) error { return s.trees(trees) }, nil
	},
}

func (s *scan) trees(trees []string) error {
	for _, dir := range trees {
		root, err := s.project(dir, "")
		if err != nil {
			return err
		}
		if root == "" {
			s.say(dir + ": git cannot open it (its project was moved or deleted, or it belongs to another user), so it does not move")
			continue
		}
		if root == dir || s.again {
			continue
		}
		body := map[string]any{"project": root, "state": "unfinished"}
		s.worktree(dir, body)
		branch, _ := git(s.ctx, dir, "symbolic-ref", "--short", "HEAD")
		at := time.Time{}
		if last, err := git(s.ctx, dir, "log", "-1", "--format=%cI%x00%s"); err == nil {
			when, what, _ := strings.Cut(last, "\x00")
			at, body["last_commit"] = timeOr(when, at), what
		}
		body["branch"] = branch
		title := branch
		if title == "" {
			title = filepath.Base(dir)
		}
		if n, err := git(s.ctx, dir, "rev-list", "--count", "HEAD", "^refs/heads/"+baseBranch(s.ctx, root)); err == nil {
			body["commits_ahead"] = n
		}
		if err := s.item("task", dir, title, at, body); err != nil {
			return err
		}
	}
	s.say("Conversations: a folder of worktrees holds none. If Claude Code or Codex ran in them, run: gatehouse import claude, or gatehouse import codex")
	return nil
}
