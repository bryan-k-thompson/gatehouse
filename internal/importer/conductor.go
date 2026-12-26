package importer

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

var conductorSource = source{
	Source: Source{"conductor", "Conductor", "~/Library/Application Support/com.conductor.app/conductor.db"},
	find: func() []Found {
		return fileFound(home("Library", "Application Support", "com.conductor.app", "conductor.db"))
	},
	open: func(p *Plan) (walk, error) {
		if isDir(p.Path) {
			p.Path = filepath.Join(p.Path, "conductor.db")
		}
		if strings.HasSuffix(strings.ToLower(p.Path), ".zip") {
			return nil, fmt.Errorf("%s looks like Conductor's \"Export data\" archive. Its layout is not published and Gatehouse has never seen one, so it will not guess. Use Conductor's own database on your Mac instead: %s. For a cloud workspace, choose \"Transfer to local\" in Conductor first", p.Path, "~/Library/Application Support/com.conductor.app/conductor.db")
		}
		db, err := openCopy(p, p.Path)
		if err != nil {
			return nil, err
		}
		talk := db.has("session_messages", "session_id", "content") || db.has("session_events", "session_id", "content", "session_index", "event_type")
		if !db.has("repos", "id", "root_path") || !db.has("workspaces", "repository_id") || !db.has("sessions", "id", "workspace_id") || !talk {
			return nil, fmt.Errorf("%s is a database, but not laid out like any Conductor version Gatehouse knows (it was built for 0.94). Tables found: %s. Nothing was moved. Please send this message to Gatehouse so the new layout can be added", p.Path, db.tableNames())
		}
		p.Version = "Conductor database"
		if v := db.number(p.ctx, `SELECT max(version) FROM _sqlx_migrations`); v > 0 {
			p.Version += fmt.Sprintf(", layout %d", v)
		}
		return func(s *scan) error { return (&conductor{s, db}).walk() }, nil
	},
}

func fileFound(path string) []Found {
	if i, err := os.Stat(path); err != nil || i.IsDir() {
		return nil
	}
	return []Found{{Path: path}}
}

type conductor struct {
	*scan
	db *store
}

func (c *conductor) walk() error {
	repos, places := map[string]row{}, map[string]string{} // repo id -> row, main folder
	list, err := c.db.all(c.ctx, "repos", "")
	if err != nil {
		return err
	}
	for _, r := range list {
		id, root := r.str("id"), r.str("root_path")
		if main := filepath.Join(root, ".main"); r.str("storage_version") == "1" && isDir(main) {
			root = main
		}
		repos[id], places[id] = r, root
		if err := c.repo(r, root); err != nil {
			return err
		}
	}
	if err := c.settings(); err != nil {
		return err
	}

	spaces := map[string]row{} // either id -> workspace
	list, err = c.db.all(c.ctx, "workspaces", "")
	if err != nil {
		return err
	}
	comments := map[string][]any{}
	err = c.db.each(c.ctx, "diff_comments", "", nil, func(r row) error {
		w := r.str("workspace_id")
		comments[w] = append(comments[w], keep(r, "file_path", "line_number", "body", "author", "state", "is_resolved"))
		return nil
	})
	if err != nil {
		return err
	}
	cloud := 0
	for _, r := range list {
		id := r.str("local_id", "id")
		spaces[r.str("id")], spaces[id] = r, r
		if h := r.str("hosting_server_url"); h != "" && h != "/" {
			cloud++
		}
		if err := c.workspace(id, r, repos[r.str("repository_id")], places[r.str("repository_id")], comments[id]); err != nil {
			return err
		}
	}
	c.miss("cloud workspaces: only what Conductor has already copied to this Mac moves. In Conductor, choose \"Transfer to local\" on each, then run this again", cloud)
	if c.db.has("sessions", "is_hidden") {
		c.skip("chats that were deleted in Conductor", c.db.number(c.ctx, `SELECT count(*) FROM sessions WHERE is_hidden = 1`))
	}
	c.miss("files attached to chats (pictures and others): they stay in Conductor's folder", c.db.number(c.ctx, `SELECT count(*) FROM attachments`))
	c.miss("messages that were waiting to be sent: they stay in Conductor", c.db.number(c.ctx, `SELECT count(*) FROM session_messages_outbox`))
	c.say("Conductor's saved restore points: they stay in each project's own git folder, untouched")

	list, err = c.db.all(c.ctx, "sessions", "")
	if err != nil {
		return err
	}
	for _, r := range list {
		if r.yes("is_hidden") {
			continue
		}
		w := spaces[r.str("workspace_id")]
		if err := c.chat(r, w, places[w.str("repository_id")]); err != nil {
			return err
		}
	}
	return nil
}

func keep(r row, cols ...string) map[string]any {
	out := map[string]any{}
	for _, k := range cols {
		if v := r.str(k); v != "" {
			out[k] = v
		}
	}
	return out
}

func (c *conductor) repo(r row, root string) error {
	name := r.str("name")
	main, err := c.project(root, name)
	if err != nil {
		return err
	}
	if main == "" {
		c.say(fmt.Sprintf("Project %s: its folder %s is not a git project on this machine any more. Its settings and history move, but it is not set up as a project", name, root))
		if err := c.item("project", r.str("id"), name, timeOr(r.str("created_at"), time.Time{}), map[string]any{"path": root, "base": r.str("default_branch"), "remote": urlLogin.ReplaceAllString(r.str("remote_url"), "$1"), "gone": true}); err != nil {
			return err
		}
	}
	saved := map[string]any{}
	for k, v := range r {
		if strings.HasSuffix(k, "_script") || strings.HasPrefix(k, "custom_prompt_") || k == "file_include_globs" || k == "conductor_config" || k == "run_script_mode" {
			saved[k] = c.clean(k, v)
		}
	}
	if _, mode := saved["run_script_mode"]; len(saved) > 1 || len(saved) == 1 && !mode { // every project has a mode, also without scripts
		if err := c.setting("repo/"+r.str("id"), name+": scripts and instructions", root, "Conductor app", saved, r.str("updated_at")); err != nil {
			return err
		}
	}
	return c.repoFiles(r.str("id"), root, name)
}

func (s *scan) setting(ref, title, project, from string, value any, at string) error {
	return s.item("setting", ref, title, timeOr(at, time.Time{}), map[string]any{"project": project, "from": from, "value": value})
}

const scriptsWhy = "sets of start-up, run and clean-up scripts: they move so you can read and copy them, but Gatehouse does not run them. It runs checks: put those in .gatehouse.json"

// repoFiles reads the settings a team keeps in the project itself.
func (c *conductor) repoFiles(id, root, name string) error {
	if root == "" {
		return nil
	}
	for _, f := range []string{"conductor.json", ".conductor/settings.toml", ".conductor/settings.local.toml"} {
		if err := c.settingFile(filepath.Join(root, f), "repo/"+id+"/"+f, name+": "+f, root); err != nil {
			return err
		}
	}
	return nil
}

func (s *scan) settingFile(path, ref, title, project string) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrInvalid) {
		return nil
	}
	if err != nil {
		s.say(fmt.Sprintf("Settings in %s: %v", path, plainErr(err)))
		return nil
	}
	v := map[string]any{}
	if strings.HasSuffix(path, ".toml") {
		err = toml.Unmarshal(b, &v)
	} else {
		err = json.Unmarshal(b, &v)
	}
	if err != nil {
		s.say(fmt.Sprintf("Settings in %s: the file has a mistake in it and cannot be read", path))
		return nil
	}
	if v["scripts"] != nil {
		s.miss(scriptsWhy, 1)
	}
	return s.setting(ref, title, project, path, s.clean("", v), "")
}

func (c *conductor) settings() error {
	err := c.db.each(c.ctx, "settings", "", nil, func(r row) error {
		if r.str("deprecated_at") != "" {
			c.skip("settings Conductor itself no longer uses", 1)
			return nil
		}
		k := r.str("key")
		return c.setting("app/"+k, k, "", "Conductor app", c.clean(k, r.str("value")), r.str("updated_at"))
	})
	if err != nil {
		return err
	}
	err = c.db.each(c.ctx, "env_vars", "", nil, func(r row) error {
		k := r.str("key")
		return c.setting(strings.Join([]string{"env", r.str("scope"), r.str("context"), k}, "/"), "Environment value "+k, "", "Conductor app", c.hideAll(r.str("value")), "")
	})
	if err != nil {
		return err
	}
	path := home(".conductor", "settings.toml")
	return c.settingFile(path, "file/~/.conductor/settings.toml", "Your own Conductor settings", "")
}

func (c *conductor) workspace(id string, r, repo row, root string, comments []any) error {
	dir := r.str("workspace_path")
	if name := r.str("directory_name"); dir == "" && name != "" && repo != nil {
		dir = filepath.Join(repo.str("root_path"), name)
		if repo.str("storage_version") != "1" || !isDir(dir) {
			dir = home("conductor", "workspaces", repo.str("name"), name)
		}
	}
	body := keep(r, "branch", "intended_target_branch", "pr_title", "pr_description", "notes", "description", "archive_commit")
	body["project"], body["state"] = root, r.str("manual_status", "derived_status")
	body["archived"] = r.str("state") == "archived" || r.yes("DEPRECATED_archived")
	if len(comments) > 0 {
		body["comments"] = comments
	}
	c.worktree(dir, body)
	title := r.str("workspace_name", "pr_title", "branch", "directory_name")
	if title == "" {
		title = "Workspace " + id
	}
	return c.item("task", id, title, timeOr(r.str("created_at"), time.Time{}), body)
}

// chat reads one conversation. Older ones are in session_messages, newer ones in session_events, and some are in both because
// Conductor began the second while they ran: then the events after the last message are added, without repeats.
func (c *conductor) chat(r, w row, root string) error {
	id := r.str("id")
	v := newConv(id)
	v.title = r.str("title")
	if v.title == "Untitled" {
		v.title = ""
	}
	v.at = timeOr(r.str("created_at"), time.Time{})
	v.Agent, v.Model, v.Session = r.str("agent_type"), r.str("model"), r.str("claude_session_id")
	v.Project, v.Branch, v.Task = root, w.str("branch"), w.str("local_id", "id")

	var last time.Time
	heard := map[string]bool{}
	if c.db.has("session_messages", "session_id", "content") {
		order, sends := "rowid", false
		if c.db.has("session_messages", "sent_at", "created_at") {
			order = "julianday(ifnull(sent_at, created_at)), rowid"
			sends = c.db.number(c.ctx, `SELECT count(sent_at) FROM session_messages WHERE session_id = ?`, r["id"]) > 0
		}
		err := c.db.each(c.ctx, "session_messages", "WHERE session_id = ? ORDER BY "+order, []any{r["id"]}, func(m row) error {
			at := m.str("sent_at", "created_at")
			if t, ok := parseTime(at); ok && t.After(last) {
				last = t
			}
			n := len(v.Messages)
			waiting := sends && m.str("role") == "user" && m.str("sent_at") == ""
			v.conductorRow(m, at, waiting)
			for _, x := range v.Messages[n:] {
				heard[x.Who+"\x00"+x.Text] = true
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	if c.db.has("session_events", "session_id", "content", "session_index", "event_type") {
		sent := map[string]bool{}
		err := c.db.each(c.ctx, "session_events", "WHERE session_id = ? AND event_type = 'userMessage'", []any{r["id"]}, func(e row) error {
			var x conductorEvent
			if json.Unmarshal([]byte(e.str("content")), &x) == nil && x.State == "sent" {
				sent[x.ID] = true
			}
			return nil
		})
		if err != nil {
			return err
		}
		err = c.db.each(c.ctx, "session_events", "WHERE session_id = ? ORDER BY session_index", []any{r["id"]}, func(e row) error {
			at := e.str("received_at")
			if t, ok := parseTime(at); ok && !last.IsZero() && t.Before(last) {
				v.line(nil, repeatsWhy)
				return nil
			}
			v.conductorEvent(e, at, sent, heard)
			return nil
		})
		if err != nil {
			return err
		}
	}
	return v.finish(c.scan, v.at)
}

func (v *conv) conductorRow(m row, at string, waiting bool) {
	content := m.str("content", "full_message")
	who := map[string]string{"user": "person", "assistant": "agent"}[m.str("role")]
	if who == "" {
		who = "note"
	}
	if waiting {
		if t := strings.TrimSpace(content); t != "" {
			v.line([]Message{{Who: "note", At: at, Text: "Written but never sent: " + t}}, "")
			return
		}
	}
	var rec claudeRecord
	if strings.HasPrefix(content, "{") && json.Valid([]byte(content)) {
		decode([]byte(content), &rec)
		v.payload([]byte(content), &rec, at)
		return
	}
	v.line(said(who, at, content), "")
}

// payload adds one record as the agent wrote it, whichever agent that was.
func (v *conv) payload(raw []byte, rec *claudeRecord, at string) {
	var ev codexEvent
	switch {
	case rec.known():
		v.claude(rec, at)
	case json.Unmarshal(raw, &ev) == nil && ev.known():
		v.codex(&ev, at)
	default:
		v.line([]Message{{Who: "output", At: at, Text: string(raw)}}, "")
	}
}

type conductorEvent struct {
	ID      string          `json:"id"`
	Message json.RawMessage `json:"message"`
	State   string          `json:"state"`
	Payload json.RawMessage `json:"rawPayload"`
}

func (v *conv) conductorEvent(e row, at string, sent, heard map[string]bool) {
	content := e.str("content")
	var x conductorEvent
	if json.Unmarshal([]byte(content), &x) != nil {
		v.line([]Message{{Who: "output", At: at, Text: content}}, "")
		return
	}
	n, moved := len(v.Messages), v.moved
	switch kind := e.str("event_type"); {
	case kind == "userMessage" && x.State != "sent" && sent[x.ID]:
		v.line(nil, repeatsWhy)
	case kind == "userMessage" && x.State != "sent":
		v.line(said("note", at, "Written but never sent: "+text(x.Message)), "")
	case kind == "userMessage":
		v.line(v.blocks(x.Message, "person", at, false), "")
	case len(x.Payload) > 0:
		var wrapped struct {
			Event json.RawMessage `json:"event"`
		}
		raw := x.Payload
		if json.Unmarshal(raw, &wrapped) == nil && len(wrapped.Event) > 0 {
			raw = wrapped.Event
		}
		var rec claudeRecord
		json.Unmarshal(raw, &rec)
		v.payload(raw, &rec, at)
	default:
		v.line(nil, "status lines Conductor keeps for itself ("+short(kind, 40)+")")
	}
	if v.moved == moved {
		return
	}
	for _, m := range v.Messages[n:] {
		if !heard[m.Who+"\x00"+m.Text] {
			return
		}
	}
	v.Messages = v.Messages[:n] // every word of it came with session_messages already
	v.moved--
	v.left[repeatsWhy]++
}
