package importer

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

var cockpitSource = source{
	Source: Source{"cockpit", "Cockpit (tabs in a terminal)", "its state folder (~/.local/state/…-cockpit), and the .claude/cockpit.json and data/status.db of each project it names"},
	find:   findCockpits,
	open:   openCockpit,
}

func findCockpits() []Found {
	if d := os.Getenv("COCKPIT_STATE_DIR"); d != "" {
		return dirFound(d)
	}
	state := os.Getenv("XDG_STATE_HOME")
	if state == "" {
		state = home(".local", "state")
	}
	var out []Found
	dirs, _ := filepath.Glob(filepath.Join(state, "*-cockpit"))
	for _, d := range dirs {
		if len(cockpits(d)) > 0 {
			out = append(out, Found{Path: d})
		}
	}
	return out
}

// cockpitHome is one cockpit: the folder it keeps its state in and the project it runs.
type cockpitHome struct{ name, folder, root string }

// cockpits finds the state folders under dir, or dir itself when it is one.
func cockpits(dir string) (out []cockpitHome) {
	add := func(folder string) bool {
		for _, mark := range []string{"root", "events.jsonl", "todo.json", "handoffs"} {
			if _, err := os.Stat(filepath.Join(folder, mark)); err == nil {
				root, _ := os.ReadFile(filepath.Join(folder, "root"))
				out = append(out, cockpitHome{filepath.Base(folder), folder, strings.TrimSpace(string(root))})
				return true
			}
		}
		return false
	}
	if add(dir) {
		return out
	}
	list, _ := os.ReadDir(dir)
	for _, d := range list {
		if d.IsDir() && !strings.HasPrefix(d.Name(), ".") {
			add(filepath.Join(dir, d.Name()))
		}
	}
	return out
}

func openCockpit(p *Plan) (walk, error) {
	homes := cockpits(p.Path)
	base := p.Path
	if len(homes) == 0 { // a project folder: take the cockpit that runs it, if its state is here
		for _, f := range findCockpits() {
			for _, h := range cockpits(f.Path) {
				if h.root == p.Path {
					homes, base = append(homes, h), f.Path
				}
			}
		}
		if len(homes) == 0 {
			homes = []cockpitHome{{name: filepath.Base(p.Path), root: p.Path}}
		}
	}
	dbs := map[string]*store{} // path of a status database -> our copy
	paths := []string{os.Getenv("STATUS_DB_PATH")}
	for _, h := range homes {
		if h.root != "" {
			paths = append(paths, filepath.Join(h.root, "data", "status.db"))
		}
	}
	for _, f := range paths {
		if f == "" || fileFound(f) == nil || dbs[f] != nil {
			continue
		}
		db, err := openCopy(p, f)
		if err != nil {
			return nil, err
		}
		if !db.has("sessions", "id", "title") {
			return nil, fmt.Errorf("%s is a database, but not a status database Gatehouse knows. Tables found: %s. Nothing was moved", f, db.tableNames())
		}
		dbs[f] = db
	}
	any := len(dbs) > 0
	for _, h := range homes {
		any = any || h.folder != "" || fileFound(filepath.Join(h.root, ".claude", "cockpit.json")) != nil
	}
	if !any {
		return nil, fmt.Errorf("%s holds nothing from a cockpit. Gatehouse looks for a state folder with todo.json, handoffs or events.jsonl in it, or a project with .claude/cockpit.json or data/status.db", p.Path)
	}
	logs := map[string][]file{}
	for _, h := range homes {
		if h.folder == "" {
			continue
		}
		fs, err := listFiles(h.folder, func(rel string) bool {
			return cockpitLog.MatchString(rel)
		})
		if err != nil {
			return nil, err
		}
		logs[h.folder] = fs
	}
	return func(s *scan) error {
		for _, h := range homes {
			if err := s.cockpit(h, logs[h.folder]); err != nil {
				return err
			}
		}
		queues, _ := filepath.Glob(filepath.Join(base, ".queues", "*", "todo.json"))
		for _, q := range queues {
			if err := s.todos(q, "queue/"+filepath.Base(filepath.Dir(q)), ""); err != nil {
				return err
			}
		}
		for path, db := range dbs {
			if err := s.statusDB(db, filepath.Base(filepath.Dir(filepath.Dir(path)))); err != nil {
				return err
			}
		}
		s.say("Conversations: they are in the agents' own history. Run: gatehouse import claude, and gatehouse import codex")
		s.say("Keys, sign-ins, phone links and the scheduled jobs of the cockpit: set them up again in Gatehouse")
		return nil
	}, nil
}

// Only these files are read: the event log, also when it was rotated, and the ledgers in history/.
var cockpitLog = regexp.MustCompile(`^(events[^/]*\.jsonl|history/[^/]+\.jsonl)$`)

func (s *scan) cockpit(h cockpitHome, logs []file) error {
	root, err := s.project(h.root, "")
	if err != nil {
		return err
	}
	if h.root != "" && root == "" {
		s.say(fmt.Sprintf("Cockpit %s: its project %s is not a git project on this machine any more. Its history moves", h.name, h.root))
	}
	if h.root != "" {
		f := filepath.Join(h.root, ".claude", "cockpit.json")
		if err := s.settingFile(f, h.name+"/cockpit.json", h.name+": cockpit settings", h.root); err != nil {
			return err
		}
	}
	if h.folder == "" {
		return nil
	}
	if err := s.todos(filepath.Join(h.folder, "todo.json"), h.name, h.root); err != nil {
		return err
	}
	notes, _ := filepath.Glob(filepath.Join(h.folder, "handoffs", "handoff-*.md"))
	for _, n := range notes {
		b, err := os.ReadFile(n)
		if err != nil {
			return fmt.Errorf("Gatehouse cannot read %s: %w", n, plainErr(err))
		}
		name := strings.TrimSuffix(filepath.Base(n), ".md")
		c := newConv(h.name + "/" + name)
		c.Project = h.root
		c.title = "Handoff: " + strings.TrimSpace(strings.TrimLeft(firstLine(string(b)), "# "))
		if day := strings.TrimPrefix(name, "handoff-"); len(day) >= 16 {
			c.at, _ = time.Parse("20060102T150405Z", day[:16])
		}
		c.line(said("note", c.at.Format(time.RFC3339), string(b)), "")
		if err := c.finish(s, c.at); err != nil {
			return err
		}
	}
	return s.each(logs, func(f file, r io.Reader) error {
		rel, _ := filepath.Rel(h.folder, f.path)
		c := newConv(h.name + "/" + filepath.ToSlash(rel))
		c.Project, c.title = h.root, "Cockpit log "+h.name+"/"+filepath.ToSlash(rel)
		err := readLines(r, func(l []byte) error {
			var e struct {
				TS string `json:"ts"`
			}
			json.Unmarshal(l, &e)
			c.line([]Message{{Who: "note", At: e.TS, Text: string(l)}}, "")
			return nil
		})
		if err != nil {
			return err
		}
		return c.finish(s, f.mod)
	})
}

// todos reads a todo list: open items, items on hold, and the last ones done.
func (s *scan) todos(path, ref, project string) error {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("Gatehouse cannot read %s: %w", path, plainErr(err))
	}
	var list struct {
		Items []map[string]any `json:"items"`
		Done  []map[string]any `json:"done"`
	}
	if err := json.Unmarshal(b, &list); err != nil || (list.Items == nil && list.Done == nil && len(b) > 40) {
		s.say(path + ": it is not a todo list Gatehouse knows, so it does not move")
		return nil
	}
	add := func(it map[string]any, kind, state string) error {
		text, _ := it["text"].(string)
		id := fmt.Sprint(it["id"])
		at := time.Time{}
		if ts, _ := it["ts"].(string); ts != "" {
			at = timeOr(ts, at)
		}
		body := map[string]any{"project": project, "text": text, "state": state}
		for k, v := range it {
			if !slices.Contains([]string{"text", "id", "ts", "state"}, k) {
				body[k] = v
			}
		}
		ref := ref + "/" + kind + "/" + id
		if kind == "done" {
			ref += "/" + fmt.Sprint(it["done"])
		}
		return s.item("task", ref, firstLine(text), at, body)
	}
	for _, it := range list.Items {
		state, _ := it["state"].(string)
		if err := add(it, "todo", state); err != nil {
			return err
		}
	}
	for _, it := range list.Done {
		if err := add(it, "done", "done"); err != nil {
			return err
		}
	}
	return nil
}

func (s *scan) statusDB(db *store, name string) error {
	extra := map[string]map[string][]any{"session_refs": {}, "session_tags": {}}
	for table, by := range extra {
		err := db.each(s.ctx, table, "ORDER BY id", nil, func(r row) error {
			id := r.str("session_id")
			by[id] = append(by[id], keep(r, "ref_type", "ref_value", "owner_repo", "tag"))
			return nil
		})
		if err != nil {
			return err
		}
	}
	return db.each(s.ctx, "sessions", "", nil, func(r row) error {
		id := r.str("id")
		body := map[string]any{"state": "done"}
		for k := range r {
			if k != "id" && k != "title" && k != "dedup_hash" {
				body[k] = r.str(k)
			}
		}
		for table, by := range extra {
			if len(by[id]) > 0 {
				body[strings.TrimPrefix(table, "session_")] = by[id]
			}
		}
		return s.item("task", "status/"+name+"/"+id, r.str("title"), timeOr(r.str("session_date", "created_at"), time.Time{}), body)
	})
}
