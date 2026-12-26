package importer

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

var claudeSource = source{
	Source: Source{"claude", "Claude Code", "~/.claude/projects"},
	find: func() []Found {
		dir := os.Getenv("CLAUDE_CONFIG_DIR")
		if dir == "" {
			dir = home(".claude")
		}
		return dirFound(filepath.Join(dir, "projects"))
	},
	open: func(p *Plan) (walk, error) {
		if isDir(filepath.Join(p.Path, "projects")) {
			p.Path = filepath.Join(p.Path, "projects")
		}
		files, err := listFiles(p.Path, func(rel string) bool { return strings.HasSuffix(rel, ".jsonl") })
		if err != nil {
			return nil, err
		}
		if len(files) == 0 {
			return nil, fmt.Errorf("There are no Claude Code conversations in %s. Gatehouse looks for files that end in .jsonl", p.Path)
		}
		outputs, err := listFiles(p.Path, func(rel string) bool { return strings.Contains(rel, "/tool-results/") })
		if err != nil {
			return nil, err
		}
		return func(s *scan) error { return walkClaude(s, p.Path, files, outputs) }, nil
	},
}

func dirFound(dir string) []Found {
	if !isDir(dir) {
		return nil
	}
	return []Found{{Path: dir}}
}

// listFiles finds files under dir. It does not follow links out of it.
func listFiles(dir string, want func(rel string) bool) ([]file, error) {
	var out []file
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == dir {
				return fmt.Errorf("Gatehouse cannot read %s: %w", path, plainErr(err))
			}
			out = append(out, file{path: path, size: -1})
			return nil
		}
		rel, _ := filepath.Rel(dir, path)
		if !d.Type().IsRegular() || !want(filepath.ToSlash(rel)) {
			return nil
		}
		i, err := d.Info()
		if err != nil {
			return nil // gone since the folder was listed
		}
		out = append(out, file{path, i.Size(), i.ModTime()})
		return nil
	})
	// biggest first, so one long file does not run alone at the end
	slices.SortFunc(out, func(a, b file) int { return int(b.size - a.size) })
	return out, err
}

func walkClaude(s *scan, root string, files, outputs []file) error {
	saved := map[string][]file{}
	for _, f := range outputs {
		dir := filepath.Dir(filepath.Dir(f.path))
		saved[dir] = append(saved[dir], f)
	}
	for _, fs := range saved {
		slices.SortFunc(fs, func(a, b file) int { return strings.Compare(a.path, b.path) })
	}
	understood := 0
	err := s.each(files, func(f file, r io.Reader) error {
		rel, _ := filepath.Rel(root, f.path)
		ref := strings.TrimSuffix(filepath.ToSlash(rel), ".jsonl")
		c := newConv(ref)
		c.Agent = "claude"
		if parent, _, is := strings.Cut(ref, "/subagents/"); is {
			c.Parent = parent
		}
		known := false
		err := readLines(r, func(l []byte) error {
			var rec claudeRecord
			if decode(l, &rec) != nil {
				if !json.Valid(l) {
					c.lost["lines that are cut short or damaged, so they cannot be read (in Claude Code's own files)"]++
					c.line(nil, "damaged lines")
					return nil
				}
			}
			known = known || rec.known()
			c.claude(&rec, "")
			return nil
		})
		if err != nil {
			return err
		}
		if !known {
			if c.read > 0 {
				s.say(f.path + ": it ends in .jsonl but is not a Claude Code conversation")
			}
			return nil
		}
		s.mu.Lock()
		understood++
		s.mu.Unlock()
		if ours(c.Project) {
			s.skip(oursWhy, 1)
			return nil
		}
		c.savedOutput(saved[strings.TrimSuffix(f.path, ".jsonl")])
		if err := s.folder(&c.Conversation); err != nil {
			return err
		}
		return c.finish(s, f.mod)
	})
	if err != nil {
		return err
	}
	if understood == 0 {
		return fmt.Errorf("The %d files in %s are not in a form Gatehouse knows as Claude Code conversations. Nothing was moved", len(files), root)
	}
	s.say("Claude Code's own settings, sign-in and memory files: Claude Code keeps using them where they are, also when Gatehouse starts it")
	return nil
}

// savedOutput adds long step output that Claude Code keeps in files beside the conversation.
func (c *conv) savedOutput(files []file) {
	for _, f := range files {
		b, err := os.ReadFile(f.path)
		if err != nil {
			c.lost["step results saved in files that cannot be read"]++
			continue
		}
		b = b[:min(int64(len(b)), f.size)]
		if !utf8.Valid(b) {
			c.lost["step results saved as files that are not text"]++
			continue
		}
		c.line([]Message{{Who: "result", Tool: "saved output " + filepath.Base(f.path), Text: string(b)}}, "")
	}
}

const oursWhy = "conversations Gatehouse itself started: they are on its own tasks already"

// ours says whether a folder is one of Gatehouse's own task folders.
func ours(dir string) bool {
	if h := os.Getenv("GATEHOUSE_HOME"); h != "" && within(dir, filepath.Join(h, "worktrees")) {
		return true
	}
	return strings.Contains(filepath.ToSlash(dir), "/gatehouse/worktrees/")
}

const goneWhy = "conversations whose folder is no longer on this machine: the conversation moves, but no project is set up for it"

// folder adds the project a conversation ran in.
func (s *scan) folder(c *Conversation) error {
	if c.Project == "" {
		return nil
	}
	if !isDir(c.Project) {
		s.miss(goneWhy, 1)
		return nil
	}
	if within(c.Project, os.TempDir()) {
		return nil
	}
	_, err := s.project(c.Project, "")
	return err
}

func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
