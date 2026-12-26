package importer

import (
	"archive/zip"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

var vibeSource = source{
	Source: Source{"vibe-kanban", "Vibe Kanban", "its data folder (db.v2.sqlite), and ~/Downloads for vibe-kanban-export-….zip"},
	find: func() []Found {
		dir := vibeFolder()
		out := fileFound(filepath.Join(dir, "db.v2.sqlite"))
		if out == nil {
			out = fileFound(filepath.Join(dir, "db.sqlite"))
		}
		zips, _ := filepath.Glob(home("Downloads", "vibe-kanban-export-*.zip"))
		slices.Sort(zips)
		if len(zips) > 0 {
			out = append(out, Found{Path: zips[len(zips)-1], Note: "the board you exported from Vibe Kanban's website"})
		}
		return out
	},
	open: func(p *Plan) (walk, error) {
		if isDir(p.Path) {
			if f := fileFound(filepath.Join(p.Path, "db.v2.sqlite")); f != nil {
				p.Path = f[0].Path
			} else {
				p.Path = filepath.Join(p.Path, "db.sqlite")
			}
		}
		if strings.HasSuffix(strings.ToLower(p.Path), ".zip") {
			return openVibeExport(p)
		}
		db, err := openCopy(p, p.Path)
		if err != nil {
			return nil, err
		}
		v := &vibe{db: db, dir: filepath.Dir(p.Path)}
		v.spaces = db.first("workspaces", "task_attempts")
		v.turns = db.first("coding_agent_turns", "executor_sessions")
		v.runOf = "session_id"
		if !db.has("execution_processes", "session_id") {
			v.runOf = "task_attempt_id"
		}
		if v.spaces == "" || !db.has("projects", "id", "name") || !db.has("tasks", "id", "title") || !db.has("execution_processes", "id", v.runOf, "executor_action") {
			return nil, fmt.Errorf("%s is a database, but not laid out like any Vibe Kanban version Gatehouse knows (August 2025 to version 0.1.48). Tables found: %s. Nothing was moved. Please send this message to Gatehouse so this layout can be added", p.Path, db.tableNames())
		}
		p.Version = "Vibe Kanban database"
		if n := db.number(p.ctx, `SELECT max(version) FROM _sqlx_migrations`); n > 0 {
			p.Version += fmt.Sprintf(", layout %d", n)
		}
		return func(s *scan) error { w := *v; w.scan = s; return w.walk() }, nil
	},
}

func vibeFolder() string {
	switch runtime.GOOS {
	case "darwin":
		return home("Library", "Application Support", "ai.bloop.vibe-kanban")
	case "windows":
		return filepath.Join(os.Getenv("APPDATA"), "bloop", "vibe-kanban", "data")
	}
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "vibe-kanban")
	}
	return home(".local", "share", "vibe-kanban")
}

type vibe struct {
	*scan
	db            *store
	dir           string
	spaces, turns string // what this version calls these tables
	runOf         string // the column that says whose run it is
}

func (v *vibe) walk() error {
	repoPath := map[string]string{} // repo id -> folder
	err := v.db.each(v.ctx, "repos", "", nil, func(r row) error {
		repoPath[r.str("id")] = r.str("path")
		return v.repo(r.str("id"), r.str("display_name", "name"), r.str("path"), r)
	})
	if err != nil {
		return err
	}
	type board struct{ name, path string }
	boards := map[string]board{}
	folders := map[string]string{} // project id -> its first repo
	err = v.db.each(v.ctx, "project_repos", "", nil, func(r row) error {
		if id := r.str("project_id"); folders[id] == "" {
			folders[id] = repoPath[r.str("repo_id")]
		}
		return nil
	})
	if err != nil {
		return err
	}
	err = v.db.each(v.ctx, "projects", "", nil, func(r row) error {
		b := board{r.str("name"), folders[r.str("id")]}
		if p := r.str("git_repo_path"); p != "" && b.path == "" {
			b.path = p
			if err := v.repo(r.str("id"), b.name, p, r); err != nil {
				return err
			}
		}
		boards[r.str("id")] = b
		return nil
	})
	if err != nil {
		return err
	}
	if err := v.settings(); err != nil {
		return err
	}

	pulls := map[string][]any{}
	for _, t := range []string{"merges", "pull_requests"} {
		err := v.db.each(v.ctx, t, "", nil, func(r row) error {
			w := r.str("workspace_id", "task_attempt_id")
			pulls[w] = append(pulls[w], keep(r, "merge_type", "merge_commit", "pr_number", "pr_url", "pr_status", "target_branch_name", "merged_at", "pr_merged_at"))
			return nil
		})
		if err != nil {
			return err
		}
	}
	type space struct {
		task, branch, folder, title string
		row
	}
	spaces := map[string]*space{}
	copies := map[string][]any{} // task id -> its working copies
	list, err := v.db.all(v.ctx, v.spaces, "ORDER BY created_at")
	if err != nil {
		return err
	}
	tasks := map[string]string{} // task id -> title
	err = v.db.each(v.ctx, "tasks", "", nil, func(r row) error { tasks[r.str("id")] = r.str("title"); return nil })
	if err != nil {
		return err
	}
	inRepo := map[string]string{} // workspace -> its first repo
	err = v.db.each(v.ctx, "workspace_repos", "", nil, func(r row) error {
		if w := r.str("workspace_id"); inRepo[w] == "" {
			inRepo[w] = repoPath[r.str("repo_id")]
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, r := range list {
		id := r.str("id")
		sp := &space{task: r.str("task_id"), branch: r.str("branch"), title: r.str("name"), folder: inRepo[id], row: r}
		spaces[id] = sp
		body := keep(r, "branch", "name")
		body["archived"] = r.yes("archived")
		if len(pulls[id]) > 0 {
			body["merges"] = pulls[id]
		}
		v.worktree(r.str("container_ref", "worktree_path"), body)
		if _, has := tasks[sp.task]; has {
			copies[sp.task] = append(copies[sp.task], body)
			continue
		}
		// newer versions keep the board on the website, so a workspace can have no task here
		sp.task = "workspace/" + id
		if sp.title == "" {
			sp.title = sp.branch
		}
		body["project"] = sp.folder
		if err := v.item("task", sp.task, sp.title, timeOr(r.str("created_at"), time.Time{}), body); err != nil {
			return err
		}
	}
	err = v.db.each(v.ctx, "tasks", "", nil, func(r row) error {
		b := boards[r.str("project_id")]
		body := map[string]any{"project": b.path, "board": b.name, "text": r.str("description"), "state": r.str("status")}
		if c := copies[r.str("id")]; len(c) > 0 {
			body["workspaces"] = c
		}
		return v.item("task", r.str("id"), r.str("title"), timeOr(r.str("created_at"), time.Time{}), body)
	})
	if err != nil {
		return err
	}
	if len(tasks) == 0 && len(list) > 0 {
		v.say("The board itself (issues and comments): this version kept it on Vibe Kanban's website, not on this machine. If you exported it before the website closed, run: gatehouse import vibe-kanban PATH-TO-THE-ZIP")
	}

	// conversations: one for each session, or for each attempt in versions without sessions
	talk := func(id any, ref string, sp *space, r row) error {
		if sp == nil {
			sp = &space{}
		}
		c := newConv(ref)
		c.title, c.Agent = r.str("name"), agentName(r.str("executor"))
		if c.title == "" {
			c.title = tasks[sp.task]
		}
		c.Branch, c.Task, c.Project = sp.branch, sp.task, sp.folder
		c.at = timeOr(r.str("created_at"), time.Time{})
		return v.talk(c, id)
	}
	for _, sp := range spaces {
		if sp.folder == "" {
			if t, err := v.db.all(v.ctx, "tasks", "WHERE id = ?", sp.row["task_id"]); err == nil && len(t) > 0 {
				sp.folder = boards[t[0].str("project_id")].path
			}
		}
	}
	if v.runOf == "session_id" {
		sessions, err := v.db.all(v.ctx, "sessions", "")
		if err != nil {
			return err
		}
		for _, r := range sessions {
			if err := talk(r["id"], r.str("id"), spaces[r.str("workspace_id")], r); err != nil {
				return err
			}
		}
	} else {
		for _, r := range list {
			if err := talk(r["id"], r.str("id"), spaces[r.str("id")], r); err != nil {
				return err
			}
		}
	}

	v.miss("pictures and files attached to tasks: they stay in Vibe Kanban's folder", v.db.number(v.ctx, `SELECT count(*) FROM "`+v.db.first("attachments", "images")+`"`))
	v.miss("unfinished drafts: they stay in Vibe Kanban", v.db.number(v.ctx, `SELECT count(*) FROM scratch`))
	if fileFound(filepath.Join(v.dir, "credentials.json")) != nil {
		v.say("Your Vibe Kanban sign-in: Gatehouse does not read it and does not need it")
	}
	return nil
}

func agentName(s string) string {
	s = strings.ToLower(s)
	s = strings.Trim(s, `"`)
	if s == "claude_code" || s == "claude-code" {
		return "claude"
	}
	return s
}

func (v *vibe) repo(id, name, dir string, r row) error {
	main, err := v.project(dir, name)
	if err != nil {
		return err
	}
	if main == "" {
		v.say(fmt.Sprintf("Project %s: its folder %s is not a git project on this machine any more. Its settings and history move, but it is not set up as a project", name, dir))
		if err := v.item("project", id, name, timeOr(r.str("created_at"), time.Time{}), map[string]any{"path": dir, "gone": true}); err != nil {
			return err
		}
	}
	value := map[string]any{}
	scripts := 0
	for k, x := range r {
		if strings.HasSuffix(k, "_script") || k == "copy_files" || k == "default_target_branch" || strings.HasSuffix(k, "working_dir") {
			value[k] = v.clean(k, x)
			if _, text := x.(string); text && strings.HasSuffix(k, "_script") {
				scripts = 1
			}
		}
	}
	v.miss(scriptsWhy, scripts)
	if len(value) == 0 {
		return nil
	}
	return v.setting("repo/"+id, name+": scripts", dir, "Vibe Kanban", value, r.str("updated_at"))
}

func (v *vibe) settings() error {
	for _, f := range []string{"config.json", "profiles.json"} {
		if err := v.settingFile(filepath.Join(v.dir, f), f, "Vibe Kanban "+f, ""); err != nil {
			return err
		}
	}
	err := v.db.each(v.ctx, "tags", "", nil, func(r row) error {
		n := r.str("tag_name")
		return v.setting("tag/"+r.str("id"), "Saved text @"+n, "", "Vibe Kanban", map[string]any{"name": n, "text": v.clean("", r.str("content"))}, r.str("updated_at"))
	})
	if err != nil {
		return err
	}
	return v.db.each(v.ctx, "task_templates", "", nil, func(r row) error {
		return v.setting("template/"+r.str("id"), "Task template "+r.str("template_name", "title"), "", "Vibe Kanban", keep(r, "template_name", "title", "description"), r.str("updated_at"))
	})
}

// talk puts the runs of one session in order: what the person asked, then what the agent printed.
func (v *vibe) talk(c *conv, id any) error {
	runs, err := v.db.all(v.ctx, "execution_processes", "WHERE "+v.runOf+" = ? ORDER BY created_at, rowid", id)
	if err != nil {
		return err
	}
	for _, r := range runs {
		at, run := r.str("started_at", "created_at"), r.str("id")
		var action struct {
			Typ struct {
				Prompt, Script string
			} `json:"typ"`
		}
		json.Unmarshal([]byte(r.str("executor_action")), &action)
		var turn row
		if v.turns != "" {
			t, err := v.db.all(v.ctx, v.turns, "WHERE execution_process_id = ?", r["id"])
			if err != nil {
				return err
			}
			if len(t) > 0 {
				turn = t[0]
			}
		}
		if s := turn.str("agent_session_id"); s != "" {
			c.Session = s
		} else if s := turn.str("session_id"); s != "" {
			c.Session = s
		}
		if r.str("run_reason") == "codingagent" {
			ask := turn.str("prompt")
			if ask == "" {
				ask = action.Typ.Prompt
			}
			c.line(said("person", at, ask), "")
		} else {
			c.line([]Message{{Who: "tool", Tool: r.str("run_reason"), At: at, Text: action.Typ.Script}}, "")
		}
		log, err := v.log(r["id"], c.ref, run)
		if err != nil {
			return err
		}
		if log == nil {
			if t := turn.str("summary"); t != "" {
				c.line(said("agent", at, t), "")
			}
			c.lost["runs whose output Vibe Kanban did not keep: only what was asked and the closing words move"]++
			continue
		}
		err = c.vibeLog(log, at)
		log.Close()
		if err != nil {
			return err
		}
	}
	return c.finish(v.scan, c.at)
}

// log opens the output of one run: a file in newer versions, a table in older ones, nil when there is none.
func (v *vibe) log(id any, session, run string) (io.ReadCloser, error) {
	if len(session) > 2 {
		f, err := os.Open(filepath.Join(v.dir, "sessions", session[:2], session, "processes", run+".jsonl"))
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("Gatehouse cannot read the output of a run: %w", err)
		}
	}
	if !v.db.has("execution_process_logs", "execution_id", "logs") {
		return nil, nil
	}
	rows, err := v.db.all(v.ctx, "execution_process_logs", "WHERE execution_id = ? ORDER BY rowid", id)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	var all strings.Builder
	for _, r := range rows {
		all.WriteString(r.str("logs"))
		all.WriteByte('\n')
	}
	return io.NopCloser(strings.NewReader(all.String())), nil
}

// vibeLog reads the output of one run. Each line holds a piece of what the agent printed; put together they are the agent's own
// records. What is not a known record is kept as it was printed.
func (c *conv) vibeLog(log io.Reader, at string) error {
	var out, plain strings.Builder
	flush := func() {
		if t := strings.TrimSpace(plain.String()); t != "" {
			c.Messages = append(c.Messages, Message{Who: "output", At: at, Text: t})
		}
		plain.Reset()
	}
	printed := func(l string) {
		c.read++
		var rec claudeRecord
		var ev codexEvent
		if strings.HasPrefix(l, "{") && json.Valid([]byte(l)) {
			json.Unmarshal([]byte(l), &rec)
			json.Unmarshal([]byte(l), &ev)
		}
		if rec.known() || ev.known() {
			flush()
			c.read--
			c.payload([]byte(l), &rec, at)
			return
		}
		c.moved++
		plain.WriteString(l + "\n")
	}
	take := func(s string) {
		out.WriteString(s)
		if !strings.Contains(s, "\n") {
			return
		}
		whole := out.String()
		cut := strings.LastIndexByte(whole, '\n')
		out.Reset()
		out.WriteString(whole[cut+1:])
		for l := range strings.Lines(whole[:cut]) {
			if l = strings.TrimSpace(l); l != "" {
				printed(l)
			}
		}
	}
	err := readLines(log, func(l []byte) error {
		var m struct{ Stdout, Stderr, SessionId *string }
		if json.Unmarshal(l, &m) != nil && !json.Valid(l) {
			c.lost["damaged lines in saved output"]++
			c.line(nil, "damaged lines")
			return nil
		}
		switch {
		case m.Stdout != nil:
			take(*m.Stdout)
		case m.Stderr != nil:
			c.read++
			c.moved++
			plain.WriteString(*m.Stderr)
		case m.SessionId != nil:
			c.Session = *m.SessionId
			c.line(nil, "status lines Vibe Kanban keeps for itself")
		case strings.Contains(string(l), "JsonPatch"):
			c.line(nil, repeatsWhy)
		default:
			c.line(nil, "status lines Vibe Kanban keeps for itself")
		}
		return nil
	})
	take("\n")
	flush()
	return err
}

// ---- The export from Vibe Kanban's website: a zip of CSV files ----

func openVibeExport(p *Plan) (walk, error) {
	z, err := zip.OpenReader(p.Path)
	if err != nil {
		return nil, fmt.Errorf("%s cannot be opened as a zip file: %w", p.Path, err)
	}
	p.close = func() { z.Close() }
	issues, err := readCSV(&z.Reader, "issues.csv")
	if err != nil {
		return nil, err
	}
	if len(issues) == 0 || !has(issues[0], "Issue ID", "Title") {
		var names []string
		for _, f := range z.File {
			names = append(names, f.Name)
		}
		return nil, fmt.Errorf("%s does not look like a Vibe Kanban export: it needs an issues.csv with the columns \"Issue ID\" and \"Title\". It holds: %s. Nothing was moved", p.Path, short(strings.Join(names, ", "), 400))
	}
	p.Version = "Vibe Kanban website export"
	return func(s *scan) error {
		projects, err := readCSV(&z.Reader, "projects.csv")
		if err != nil {
			return err
		}
		for i := 1; i < len(projects); i++ {
			r := record(projects[0], projects[i])
			if err := s.item("project", "export/"+r["Name"], r["Name"], timeOr(r["Created"], time.Time{}), map[string]any{"board_only": true}); err != nil {
				return err
			}
		}
		if len(projects) > 1 {
			s.miss("projects in the export have no folder in them: they move as names on the tasks. Add the folder with: gatehouse import vibe-kanban, or on the Projects page", len(projects)-1)
		}
		pics := map[string][]string{}
		attached, err := readCSV(&z.Reader, "attachments.csv")
		if err != nil {
			return err
		}
		for i := 1; i < len(attached); i++ {
			r := record(attached[0], attached[i])
			pics[r["Issue ID"]] = append(pics[r["Issue ID"]], r["File Path in ZIP"])
		}
		s.miss("files attached to issues: they stay in the zip, and each task names its own", max(len(attached)-1, 0))
		for i := 1; i < len(issues); i++ {
			r := record(issues[0], issues[i])
			body := map[string]any{"board": r["Project"], "text": r["Description"], "state": r["Status"], "priority": r["Priority"], "parent": r["Parent Issue"], "people": r["Assignee(s)"], "due": r["Due Date"]}
			if a := pics[r["Issue ID"]]; len(a) > 0 {
				body["attachments"] = a
			}
			if err := s.item("task", "export/"+r["Issue ID"], r["Title"], timeOr(r["Created"], time.Time{}), body); err != nil {
				return err
			}
		}
		for _, f := range z.File {
			switch path.Base(f.Name) {
			case "tags.csv", "relationships.csv", "pull_requests.csv", "comments.csv":
				rows, err := readCSV(&z.Reader, f.Name)
				if err != nil {
					return err
				}
				for i := 1; i < len(rows); i++ {
					if err := s.item("setting", fmt.Sprintf("export/%s/%d", f.Name, i), "Export "+f.Name+", row "+fmt.Sprint(i), time.Time{}, map[string]any{"from": f.Name, "value": record(rows[0], rows[i])}); err != nil {
						return err
					}
				}
			case "users.csv":
				s.say("The list of people in the export: invite them on the Members page")
			}
		}
		s.say("Conversations: the export does not hold them. They are in Vibe Kanban's own folder on the machine it ran on: gatehouse import vibe-kanban")
		return nil
	}, nil
}

func readCSV(z *zip.Reader, name string) ([][]string, error) {
	f, err := z.Open(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.FieldsPerRecord = -1
	rows, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("%s in the export is damaged: %w. Nothing was moved", name, err)
	}
	return rows, nil
}

func record(head, vals []string) map[string]string {
	out := map[string]string{}
	for i, v := range vals {
		if i < len(head) {
			out[strings.TrimPrefix(head[i], "\ufeff")] = v
		}
	}
	return out
}

func has(list []string, want ...string) bool {
	for _, w := range want {
		if !slices.ContainsFunc(list, func(s string) bool { return strings.TrimPrefix(s, "\ufeff") == w }) {
			return false
		}
	}
	return true
}
