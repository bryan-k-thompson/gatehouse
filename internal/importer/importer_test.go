package importer

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gatehouse/internal/core"

	"github.com/klauspost/compress/zstd"
)

// memSink stores items the way the real log does: as JSON inside an event.
type memSink struct {
	events   [][]byte
	projects []core.Project
	failAt   int // fail the nth call, once
	calls    int
	spoil    string // damage this item's text on the way in
}

func (m *memSink) AppendImport(_ context.Context, ps []core.Project, items []core.ImportedItem) error {
	if m.calls++; m.calls == m.failAt {
		return errors.New("the disk is full")
	}
	for _, p := range ps {
		if !slices.ContainsFunc(m.projects, func(q core.Project) bool { return q.Path == p.Path }) {
			m.projects = append(m.projects, p)
		}
	}
	for _, it := range items {
		if it.Ref == m.spoil {
			it.Body = bytes.Replace(it.Body, []byte("a"), []byte("b"), 1)
		}
		d, err := json.Marshal(it)
		if err != nil {
			return err
		}
		e, err := json.Marshal(core.Event{Kind: core.HistoryImport, Data: d})
		if err != nil {
			return err
		}
		if len(e) > 1<<20 {
			return fmt.Errorf("event of %d bytes for %s", len(e), it.Ref)
		}
		m.events = append(m.events, e)
	}
	return nil
}

func (m *memSink) EachImported(_ context.Context, source string, fn func(core.ImportedItem) error) error {
	for _, e := range m.events {
		var ev core.Event
		var it core.ImportedItem
		if err := json.Unmarshal(e, &ev); err != nil {
			return err
		}
		if err := json.Unmarshal(ev.Data, &it); err != nil {
			return err
		}
		if it.Source == source {
			if err := fn(it); err != nil {
				return err
			}
		}
	}
	return nil
}

func (m *memSink) items(t *testing.T, source string) map[string]core.ImportedItem {
	out := map[string]core.ImportedItem{}
	m.EachImported(t.Context(), source, func(it core.ImportedItem) error { out[it.Type+" "+it.Ref] = it; return nil })
	return out
}

// moveIn runs the whole thing twice, checks the second run writes nothing, and checks the source did not change by a byte.
func moveIn(t *testing.T, source, path string) (*Plan, *memSink) {
	t.Helper()
	before := treeState(t, path)
	plan, err := Scan(t.Context(), source, path)
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Close()
	sink := &memSink{}
	rep, err := Apply(t.Context(), plan, sink, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	plan.Print(&out)
	rep.Print(&out)
	t.Log("\n" + out.String())
	if !rep.OK {
		t.Fatal("report says not everything arrived")
	}
	again, err := Scan(t.Context(), source, path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	n := len(sink.events)
	rep, err = Apply(t.Context(), again, sink, nil)
	if err != nil || !rep.OK || rep.Written != 0 || len(sink.events) != n {
		t.Fatalf("second run: err %v, wrote %d", err, rep.Written)
	}
	if after := treeState(t, path); after != before {
		t.Fatalf("the source changed:\n%s\n%s", before, after)
	}
	return plan, sink
}

func treeState(t *testing.T, path string) string {
	var out strings.Builder
	if i, err := os.Stat(path); err == nil && !i.IsDir() {
		path = filepath.Dir(path)
	}
	filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		if i, _ := d.Info(); i != nil && i.Mode().IsRegular() {
			b, _ := os.ReadFile(p)
			fmt.Fprintf(&out, "%s %d %x\n", p, i.ModTime().UnixNano(), sha256.Sum256(b))
		}
		return nil
	})
	return out.String()
}

func messages(t *testing.T, it core.ImportedItem) []Message {
	t.Helper()
	var c Conversation
	if err := json.Unmarshal(it.Body, &c); err != nil {
		t.Fatalf("%s: %v", it.Ref, err)
	}
	return c.Messages
}

func says(ms []Message) string {
	var out []string
	for _, m := range ms {
		s := m.Who + ": " + m.Text
		if m.Tool != "" {
			s = m.Who + "[" + m.Tool + "]: " + m.Text
		}
		if m.Helper {
			s = "helper " + s
		}
		out = append(out, s)
	}
	return strings.Join(out, "\n")
}

func want(t *testing.T, got, want string) {
	t.Helper()
	if got != want {
		t.Fatalf("got:\n%s\n\nwant:\n%s", got, want)
	}
}

func contains(t *testing.T, list []string, part string) {
	t.Helper()
	if !strings.Contains(strings.Join(list, "\n"), part) {
		t.Fatalf("nothing says %q in:\n%s", part, strings.Join(list, "\n"))
	}
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func gitRepo(t *testing.T, dir string) string {
	t.Helper()
	os.MkdirAll(dir, 0o755)
	run(t, dir, "init", "-q", "-b", "main")
	run(t, dir, "commit", "-q", "--allow-empty", "-m", "first")
	return dir
}

func run(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=A", "-c", "user.email=a@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %s", args, b)
	}
}

func newDB(t *testing.T, path string, wal bool, stmts ...string) *sql.DB {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o700)
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	if wal {
		stmts = append([]string{"PRAGMA journal_mode=WAL", "PRAGMA wal_autocheckpoint=0"}, stmts...)
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%v in %s", err, s)
		}
	}
	return db
}

func exe(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("%v in %s", err, q)
	}
}

// ---- Claude Code ----

const claudeTalk = `{"type":"queue-operation","operation":"enqueue","sessionId":"s1","timestamp":"2026-12-01T10:00:00Z"}
{"type":"user","sessionId":"s1","cwd":"REPO","gitBranch":"fix-1","timestamp":"2026-12-01T10:00:01.5Z","message":{"role":"user","content":"Fix <b>login</b> & \"logout\"\nplease"}}
{"type":"assistant","sessionId":"s1","timestamp":"2026-12-01T10:00:02Z","message":{"model":"claude-x","content":[{"type":"thinking","thinking":"hmm","signature":"zz"},{"type":"text","text":"On it"},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}}]}}
{"type":"user","sessionId":"s1","timestamp":"2026-12-01T10:00:03Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"a.py"},{"type":"image","source":{"data":"AAAA"}}]}]},"toolUseResult":{"stdout":"a.py"}}
{"type":"attachment","sessionId":"s1","timestamp":"2026-12-01T10:00:04Z","attachment":{"type":"queued_command","prompt":"and the tests"}}
{"type":"attachment","sessionId":"s1","timestamp":"2026-12-01T10:00:04Z","attachment":{"type":"queued_command","prompt":"from a program","origin":{"kind":"task-notification"}}}
{"type":"user","isMeta":true,"sessionId":"s1","timestamp":"2026-12-01T10:00:05Z","message":{"role":"user","content":"a reminder"}}
{"type":"custom-title","customTitle":"Login work","sessionId":"s1"}
{"type":"brand-new-kind","sessionId":"s1"}
{"type":"assistant","sessionId":"s1","message":{"content":[{"type":"tex`

func claudeFixture(t *testing.T) string {
	dir := filepath.Join(t.TempDir(), "projects")
	write(t, dir+"/-r/s1.jsonl", strings.ReplaceAll(claudeTalk, "REPO", "/nowhere/repo"))
	write(t, dir+"/-r/s1/subagents/agent-a.jsonl", `{"type":"user","isSidechain":true,"sessionId":"s1","cwd":"/nowhere/repo","timestamp":"2026-12-01T10:00:02Z","message":{"role":"user","content":"look around"}}`+"\n")
	write(t, dir+"/-r/s1/tool-results/b1.txt", "a very long output")
	write(t, dir+"/-r/other.jsonl", `{"hello":"world"}`+"\n")
	os.Symlink("/nowhere", dir+"/-r/link.jsonl")
	return dir
}

func TestClaude(t *testing.T) {
	plan, sink := moveIn(t, "claude", claudeFixture(t))
	got := sink.items(t, "claude")
	it := got["conversation -r/s1"]
	want(t, it.Title, "Login work")
	want(t, it.At.String(), "2026-12-01 10:00:01.5 +0000 UTC")
	want(t, says(messages(t, it)), "person: Fix <b>login</b> & \"logout\"\nplease\nthinking: hmm\nagent: On it\ntool[Bash]: {\"command\":\"ls\"}\nresult: a.py\n[image, not moved]\nperson: and the tests\nnote: from a program\nnote: a reminder\nresult[saved output b1.txt]: a very long output")
	var c Conversation
	json.Unmarshal(got["conversation -r/s1/subagents/agent-a"].Body, &c)
	want(t, c.Parent, "-r/s1")
	contains(t, plan.Missing, "1 pictures and other attached files")
	contains(t, plan.Missing, "other.jsonl: it ends in .jsonl but is not")
	contains(t, plan.Missing, "1 lines that are cut short")
	contains(t, plan.Missing, "2 conversations whose folder is no longer")
	contains(t, plan.Skipped, "brand-new-kind")
}

func TestClaudeGrowsAndCarriesOn(t *testing.T) {
	dir := claudeFixture(t)
	sink := &memSink{}
	for i, wantNew := range []int{2, 1} {
		if i == 1 {
			f, _ := os.OpenFile(dir+"/-r/s1/subagents/agent-a.jsonl", os.O_APPEND|os.O_WRONLY, 0)
			f.WriteString(`{"type":"assistant","sessionId":"s1","timestamp":"2026-12-01T11:00:00Z","message":{"content":[{"type":"text","text":"found"}]}}` + "\n")
			f.Close()
		}
		p, err := Scan(t.Context(), "claude", dir)
		if err != nil {
			t.Fatal(err)
		}
		// written to while the import runs: only what was there at the start counts
		f, _ := os.OpenFile(dir+"/-r/s1.jsonl", os.O_APPEND|os.O_WRONLY, 0)
		if i == 1 {
			f.WriteString("more")
		}
		f.Close()
		r, err := Apply(t.Context(), p, sink, nil)
		if err != nil || !r.OK || r.Written != wantNew {
			t.Fatalf("run %d: %v, %+v", i, err, r)
		}
	}
	want(t, says(messages(t, sink.items(t, "claude")["conversation -r/s1/subagents/agent-a"])), "main: look around\nagent: found")
}

func TestLongConversationIsWholeInPieces(t *testing.T) {
	dir := t.TempDir()
	long := strings.Repeat("é<\"\n\x01🙂", 300_000)
	var file strings.Builder
	for _, s := range []string{"start", long, "end"} {
		b, _ := json.Marshal(map[string]any{"type": "user", "sessionId": "s", "timestamp": "2026-01-01T00:00:00Z", "message": map[string]any{"content": s}})
		file.Write(append(b, '\n'))
	}
	write(t, dir+"/p/s.jsonl", file.String())
	_, sink := moveIn(t, "claude", dir) // the sink refuses an event over 1 MB
	got := sink.items(t, "claude")
	var all []Message
	for i := 1; ; i++ {
		ref := "p/s"
		if i > 1 {
			ref = fmt.Sprintf("p/s#part%d", i)
		}
		it, ok := got["conversation "+ref]
		if !ok {
			break
		}
		all = append(all, messages(t, it)...)
	}
	var text strings.Builder
	for _, m := range all {
		text.WriteString(m.Text)
	}
	if len(got) < 5 || text.String() != "start"+long+"end" {
		t.Fatalf("%d pieces, text is not the same", len(got))
	}
}

func TestStoppedHalfwayAndDamaged(t *testing.T) {
	dir := t.TempDir()
	for i := range 250 {
		write(t, fmt.Sprintf("%s/p/s%03d.jsonl", dir, i), fmt.Sprintf(`{"type":"user","sessionId":"s","message":{"content":"a %d"}}`, i))
	}
	p, err := Scan(t.Context(), "claude", dir)
	if err != nil {
		t.Fatal(err)
	}
	sink := &memSink{failAt: 2, spoil: "p/s249"}
	if _, err := Apply(t.Context(), p, sink, nil); err == nil || !strings.Contains(err.Error(), "carries on") {
		t.Fatal(err)
	}
	r, err := Apply(t.Context(), p, sink, nil)
	if err != nil || r.OK || r.Already != 100 && r.Already != 99 {
		t.Fatalf("a damaged item must fail the check: %v %v %d", err, r.OK, r.Already)
	}
	sink.spoil = ""
	if r, err = Apply(t.Context(), p, sink, nil); err != nil || !r.OK || r.Written != 1 {
		t.Fatalf("the last run repairs it: %v %+v", err, r.Written)
	}
}

// ---- Codex ----

const codexTalk = `{"timestamp":"2026-12-01T09:00:00Z","type":"session_meta","payload":{"id":"th-1","cwd":"/nowhere/app","git":{"branch":"dev"}}}
{"timestamp":"2026-12-01T09:00:00Z","type":"turn_context","payload":{"model":"gpt-x"}}
{"timestamp":"2026-12-01T09:00:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>x</environment_context>"}]}}
{"timestamp":"2026-12-01T09:00:02Z","type":"event_msg","payload":{"type":"user_message","message":"Add a check"}}
{"timestamp":"2026-12-01T09:00:02Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Add a check"}]}}
{"timestamp":"2026-12-01T09:00:03Z","type":"response_item","payload":{"type":"reasoning","summary":[{"type":"summary_text","text":"think"}],"encrypted_content":"zz"}}
{"timestamp":"2026-12-01T09:00:03Z","type":"event_msg","payload":{"type":"agent_message","message":"only on screen"}}
{"timestamp":"2026-12-01T09:00:04Z","type":"response_item","payload":{"type":"function_call","name":"shell","arguments":"{\"cmd\":\"ls\"}","call_id":"c"}}
{"timestamp":"2026-12-01T09:00:05Z","type":"response_item","payload":{"type":"function_call_output","call_id":"c","output":[{"type":"input_text","text":"a.go"}]}}
{"timestamp":"2026-12-01T09:00:06Z","type":"event_msg","payload":{"type":"token_count"}}
{"timestamp":"2026-12-01T09:00:06Z","type":"response_item","payload":{"type":"compaction","encrypted_content":"zz"}}
{"timestamp":"2026-12-01T09:00:06Z","type":"response_item","payload":{"type":"brand_new","x":1}}
{"timestamp":"2026-12-01T09:00:07Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Done"}]}}
`

func TestCodex(t *testing.T) {
	dir := t.TempDir()
	name := "/rollout-2026-12-01T09-00-00-th-1.jsonl"
	z, _ := zstd.NewWriter(nil)
	write(t, dir+"/sessions/2026/12/01"+name, codexTalk)
	write(t, dir+"/archived_sessions"+name+".zst", "not read: the plain one wins")
	write(t, dir+"/sessions/2026/11/01/rollout-old.jsonl.zst", string(z.EncodeAll([]byte(codexTalk), nil)))
	write(t, dir+"/sessions/2025/06/01/rollout-first.jsonl", `{"id":"th-0","timestamp":"2025-06-01T00:00:00Z","instructions":null}
{"record_type":"state"}
{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}
{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}
`)
	write(t, dir+"/session_index.jsonl", `{"id":"th-1","thread_name":"The check"}`)
	_, sink := moveIn(t, "codex", dir)
	got := sink.items(t, "codex")
	talk := "note: <environment_context>x</environment_context>\nperson: Add a check\nthinking: think\nagent: only on screen\ntool[shell]: {\"cmd\":\"ls\"}\nresult: a.go\nnote: {\"type\":\"brand_new\",\"x\":1}\nagent: Done"
	for _, ref := range []string{"rollout-2026-12-01T09-00-00-th-1", "rollout-old"} {
		want(t, says(messages(t, got["conversation "+ref])), talk)
		want(t, got["conversation "+ref].Title, "The check")
	}
	want(t, says(messages(t, got["conversation rollout-first"])), "person: hi\nagent: hello")
}

// ---- Conductor ----

// Only the columns the reader uses, plus one it has never heard of. Set CONDUCTOR_SCHEMA to a file with a full schema to run
// the same test on that.
const conductorSchema = `
CREATE TABLE repos (id TEXT PRIMARY KEY, name TEXT, root_path TEXT, remote_url TEXT, default_branch TEXT, setup_script TEXT, storage_version INTEGER DEFAULT 1, custom_prompt_general TEXT, created_at TEXT);
CREATE TABLE workspaces (local_id TEXT PRIMARY KEY, id TEXT, repository_id TEXT, directory_name TEXT, workspace_path TEXT, branch TEXT, state TEXT, derived_status TEXT, pr_title TEXT, workspace_name TEXT, hosting_server_url TEXT, notes TEXT, from_the_future TEXT);
CREATE TABLE sessions (id TEXT PRIMARY KEY, workspace_id TEXT, agent_type, claude_session_id TEXT, model TEXT, title TEXT DEFAULT 'Untitled', is_hidden INTEGER DEFAULT 0, created_at TEXT NOT NULL DEFAULT '2026-11-01 10:00:00');
CREATE TABLE session_messages (id TEXT PRIMARY KEY, session_id TEXT, role TEXT, content TEXT, created_at TEXT NOT NULL DEFAULT '2026-11-01 10:00:00', sent_at TEXT);
CREATE TABLE session_events (session_id TEXT, session_index INTEGER, event_id TEXT, event_type TEXT, content TEXT, received_at TEXT);
CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE env_vars (key TEXT, scope TEXT, context TEXT, value TEXT);
CREATE TABLE attachments (id TEXT PRIMARY KEY);
CREATE TABLE diff_comments (id TEXT PRIMARY KEY, workspace_id TEXT, file_path TEXT, line_number INTEGER, body TEXT, created_at INTEGER NOT NULL);`

func conductorFixture(t *testing.T) (path, repo string, db *sql.DB) {
	repo = gitRepo(t, t.TempDir()+"/app")
	write(t, repo+"/conductor.json", `{"scripts":{"setup":"npm i","run":"npm start"},"runScriptMode":"concurrent"}`)
	write(t, repo+"/.conductor/settings.toml", "[scripts]\nsetup = \"npm ci\"\n[environment_variables]\nMODE = \"fast\"\n")
	tree := t.TempDir() + "/tokyo"
	run(t, repo, "worktree", "add", "-q", "-b", "feat/login", tree)
	write(t, tree+"/new.txt", "not committed")
	schema := conductorSchema
	if f := os.Getenv("CONDUCTOR_SCHEMA"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		schema = string(b)
	}
	path = t.TempDir() + "/conductor.db"
	db = newDB(t, path, true, schema)
	exe(t, db, `INSERT INTO repos (id,name,root_path,default_branch,setup_script,storage_version,created_at) VALUES ('r1','app',?,'main','export API_TOKEN=abc123; make',2,'2026-10-01 00:00:00'),('r2','gone','/nowhere/x','main',NULL,2,'2026-10-01 00:00:00')`, repo)
	exe(t, db, `INSERT INTO workspaces (local_id,id,repository_id,workspace_path,branch,state,derived_status,pr_title) VALUES ('w1','c1','r1',?,'feat/login','active','in-progress','Login')`, tree)
	exe(t, db, `INSERT INTO workspaces (local_id,id,repository_id,directory_name,branch,state,hosting_server_url) VALUES ('w2','c2','r2','oslo','old','archived','https://cloud.example')`)
	exe(t, db, `INSERT INTO sessions (id,workspace_id,agent_type,claude_session_id,title,is_hidden,created_at) VALUES ('s1','w1','claude','cs1','Untitled',0,'2026-11-01 10:00:00'),('s2','w1','codex',NULL,'Newer',0,'2026-11-01 10:00:00'),('s3','w1','claude',NULL,'Deleted',1,'2026-11-01 10:00:00'),('s4','w1','claude',NULL,'Both',0,'2026-11-01 10:00:00')`)
	msg := func(id, s, role, content string, sent any) {
		exe(t, db, `INSERT INTO session_messages (id,session_id,role,content,sent_at) VALUES (?,?,?,?,?)`, id, s, role, content, sent)
	}
	msg("m1", "s1", "user", "Read the notes", "2026-11-01T10:00:00.000Z")
	msg("m2", "s1", "assistant", `{"type":"system","subtype":"init","session_id":"cs1"}`, "2026-11-01T10:00:01.000Z")
	msg("m3", "s1", "assistant", `{"type":"assistant","session_id":"cs1","parent_tool_use_id":null,"message":{"model":"m","content":[{"type":"tool_use","name":"Read","input":{"f":1}}]}}`, "2026-11-01T10:00:02.000Z")
	msg("m4", "s1", "assistant", `{"type":"assistant","session_id":"cs1","parent_tool_use_id":"t","message":{"content":[{"type":"text","text":"sub"}]}}`, "2026-11-01T10:00:03.000Z")
	msg("m5", "s1", "assistant", `{"type":"user","session_id":"cs1","message":{"content":[{"type":"tool_result","content":"pelican"}]}}`, "2026-11-01T10:00:04.000Z")
	msg("m6", "s1", "assistant", `{"type":"result","session_id":"cs1","result":"pelican"}`, "2026-11-01T10:00:05.000Z")
	msg("m7", "s1", "assistant", `{"something":"new"}`, "2026-11-01T10:00:06.000Z")
	msg("m8", "s1", "user", "later", nil)
	exe(t, db, `UPDATE session_messages SET created_at = '2026-11-01 11:00:00' WHERE id = 'm8'`)
	msg("m9", "s4", "user", "Fix it", "2026-11-01T10:00:00.000Z")
	n := 0
	ev := func(s, kind, content, at string) {
		n++
		exe(t, db, `INSERT INTO session_events (session_id,session_index,event_id,event_type,content,received_at) VALUES (?,?,?,?,?,?)`, s, n, fmt.Sprint("e", n), kind, content, at)
	}
	ev("s2", "sessionHarness", `{"type":"sessionHarness","harness":"codex"}`, "2026-11-01T10:00:00.000Z")
	ev("s2", "userMessage", `{"id":"u1","message":"Add it","state":"queued"}`, "2026-11-01T10:00:00.000Z")
	ev("s2", "userMessage", `{"id":"u1","message":"Add it","state":"sent"}`, "2026-11-01T10:00:00.000Z")
	ev("s2", "agent", `{"rawPayload":{"event":{"type":"thread.started","thread_id":"th9"},"thread_id":"th9"}}`, "2026-11-01T10:00:01.000Z")
	ev("s2", "agent", `{"rawPayload":{"event":{"type":"item.completed","item":{"type":"agent_message","text":"Added"}}}}`, "2026-11-01T10:00:02.000Z")
	ev("s2", "agent", `not json`, "2026-11-01T10:00:03.000Z")
	ev("s4", "userMessage", `{"id":"u2","message":"Fix it","state":"sent"}`, "2026-11-01T10:00:00.100Z")
	ev("s4", "agent", `{"rawPayload":{"type":"assistant","session_id":"cs4","message":{"content":[{"type":"text","text":"Fixed"}]}}}`, "2026-11-01T10:00:09.000Z")
	exe(t, db, `INSERT INTO settings (key,value) VALUES ('theme','dark'),('openai_api_key','sk-1'),('providers','{"env":{"A":"b"},"mode":"x"}')`)
	exe(t, db, `INSERT INTO env_vars (key,scope,context,value) VALUES ('DB_URL','repo','r1','postgres://me:pw@h/db')`)
	exe(t, db, `INSERT INTO attachments (id) VALUES ('a1')`)
	exe(t, db, `INSERT INTO diff_comments (id,workspace_id,file_path,line_number,body,created_at) VALUES ('d1','w1','a.go',3,'why?',1)`)
	return path, repo, db
}

func TestConductor(t *testing.T) {
	path, repo, db := conductorFixture(t)
	defer db.Close()         // open all through the test, as when Conductor is running
	os.Remove(path + "-shm") // rewritten by every reader, so it says nothing about us
	plan, sink := moveIn(t, "conductor", path)
	got := sink.items(t, "conductor")
	want(t, says(messages(t, got["conversation s1"])), "person: Read the notes\ntool[Read]: {\"f\":1}\nhelper agent: sub\nresult: pelican\noutput: {\"something\":\"new\"}\nnote: Written but never sent: later")
	want(t, says(messages(t, got["conversation s2"])), "person: Add it\nagent: Added\noutput: not json")
	want(t, says(messages(t, got["conversation s4"])), "person: Fix it\nagent: Fixed")
	want(t, got["conversation s1"].Title, "Read the notes")
	if _, there := got["conversation s3"]; there {
		t.Fatal("a chat deleted in Conductor came back")
	}
	if len(sink.projects) != 1 || sink.projects[0].Path != repo {
		t.Fatalf("projects: %+v", sink.projects)
	}
	all := fmt.Sprint(string(bytes.Join(sink.events, nil)))
	for _, secret := range []string{"abc123", "sk-1", "me:pw", `"b"`, "fast"} {
		if strings.Contains(all, secret) {
			t.Errorf("secret %s was moved", secret)
		}
	}
	for _, kept := range []string{"npm ci", "npm start", "dark", "why?", "DB_URL"} {
		if !strings.Contains(all, kept) {
			t.Errorf("%s did not move", kept)
		}
	}
	contains(t, plan.Missing, "Unsaved work in ")
	contains(t, plan.Missing, "1 cloud workspaces")
	contains(t, plan.Missing, "Project gone")
	contains(t, plan.Skipped, "1 chats that were deleted")
	want(t, fmt.Sprint(plan.Counts), "map[conversation:3 project:2 setting:7 task:2]")
}

func TestUnknownLayoutsStop(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", t.TempDir())
	newDB(t, dir+"/a.db", false, "CREATE TABLE chats (id TEXT)").Close()
	write(t, dir+"/b.db", "hello")
	write(t, dir+"/export.zip", "PK")
	write(t, dir+"/logs/x.jsonl", `{"a":1}`)
	write(t, dir+"/logs/rollout-x.jsonl", `{"a":1}`)
	for _, c := range []struct{ source, path, says string }{
		{"conductor", "/a.db", "Tables found: chats"},
		{"conductor", "/b.db", "not a database"},
		{"conductor", "/export.zip", "will not guess"},
		{"conductor", "/missing.db", "nothing at that path"},
		{"vibe-kanban", "/a.db", "Tables found: chats"},
		{"vibe-kanban", "/export.zip", "cannot be opened as a zip"},
		{"claude", "/logs", "not in a form Gatehouse knows"},
		{"codex", "/logs", "not in a form Gatehouse knows"},
		{"cockpit", "", "holds nothing from a cockpit"},
		{"worktrees", "", "no git worktrees"},
		{"slack", "", "It knows: conductor"},
	} {
		_, err := Scan(t.Context(), c.source, dir+c.path)
		if err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s %s: %v", c.source, c.path, err)
		}
	}
	if left, _ := filepath.Glob(os.TempDir() + "/gatehouse-import-*"); len(left) > 0 {
		t.Errorf("private copies left behind: %v", left)
	}
}

// ---- Vibe Kanban ----

func id16(n byte) []byte { return append(bytes.Repeat([]byte{0xAB}, 15), n) }

func uuidOf(n byte) string {
	h := hex.EncodeToString(id16(n))
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

const vibeNew = `
CREATE TABLE projects (id BLOB PRIMARY KEY, name TEXT NOT NULL);
CREATE TABLE repos (id BLOB PRIMARY KEY, path TEXT NOT NULL UNIQUE, name TEXT NOT NULL, display_name TEXT NOT NULL, setup_script TEXT);
CREATE TABLE project_repos (id BLOB PRIMARY KEY, project_id BLOB NOT NULL, repo_id BLOB NOT NULL);
CREATE TABLE tasks (id BLOB PRIMARY KEY, project_id BLOB NOT NULL, title TEXT NOT NULL, description TEXT, status TEXT NOT NULL DEFAULT 'todo', created_at TEXT NOT NULL DEFAULT '2026-03-01 08:00:00.123');
CREATE TABLE workspaces (id BLOB PRIMARY KEY, task_id BLOB, container_ref TEXT, branch TEXT NOT NULL, archived INTEGER NOT NULL DEFAULT 0, name TEXT, created_at TEXT NOT NULL DEFAULT '2026-03-01 08:00:00.123');
CREATE TABLE workspace_repos (id BLOB PRIMARY KEY, workspace_id BLOB NOT NULL, repo_id BLOB NOT NULL, target_branch TEXT NOT NULL);
CREATE TABLE sessions (id BLOB PRIMARY KEY, workspace_id BLOB NOT NULL, executor TEXT, name TEXT, created_at TEXT NOT NULL DEFAULT '2026-03-01 08:00:00.123');
CREATE TABLE execution_processes (id BLOB PRIMARY KEY, session_id BLOB NOT NULL, run_reason TEXT NOT NULL, executor_action TEXT NOT NULL DEFAULT '{}', status TEXT NOT NULL DEFAULT 'completed', started_at TEXT NOT NULL, created_at TEXT NOT NULL);
CREATE TABLE coding_agent_turns (id BLOB PRIMARY KEY, execution_process_id BLOB NOT NULL, agent_session_id TEXT, prompt TEXT, summary TEXT);
CREATE TABLE execution_process_logs (execution_id BLOB NOT NULL, logs TEXT NOT NULL, byte_size INTEGER NOT NULL, inserted_at TEXT);
CREATE TABLE tags (id BLOB PRIMARY KEY, tag_name TEXT NOT NULL, content TEXT NOT NULL);
CREATE TABLE attachments (id BLOB PRIMARY KEY, file_path TEXT NOT NULL, original_name TEXT NOT NULL, hash TEXT NOT NULL);
CREATE TABLE pull_requests (id TEXT PRIMARY KEY, workspace_id BLOB, pr_url TEXT NOT NULL, pr_number INTEGER NOT NULL, target_branch_name TEXT NOT NULL);`

func TestVibeKanban(t *testing.T) {
	repo := gitRepo(t, t.TempDir()+"/shop")
	dir := t.TempDir()
	schema := vibeNew
	if f := os.Getenv("VIBE_SCHEMA"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		schema = string(b)
	}
	db := newDB(t, dir+"/db.v2.sqlite", false, schema)
	exe(t, db, `INSERT INTO projects (id,name) VALUES (?,'Shop')`, id16(1))
	exe(t, db, `INSERT INTO repos (id,path,name,display_name,setup_script) VALUES (?,?,'shop','Shop','npm i')`, id16(2), repo)
	exe(t, db, `INSERT INTO project_repos (id,project_id,repo_id) VALUES (?,?,?)`, id16(3), id16(1), id16(2))
	exe(t, db, `INSERT INTO tasks (id,project_id,title,description,status) VALUES (?,?,'Cart','Make a cart','inreview')`, id16(4), id16(1))
	exe(t, db, `INSERT INTO workspaces (id,task_id,container_ref,branch,name) VALUES (?,?,'/nowhere/wt','vk/cart',NULL),(?,NULL,NULL,'vk/loose','Loose one')`, id16(5), id16(4), id16(6))
	exe(t, db, `INSERT INTO workspace_repos (id,workspace_id,repo_id,target_branch) VALUES (?,?,?,'main')`, id16(7), id16(5), id16(2))
	exe(t, db, `INSERT INTO sessions (id,workspace_id,executor) VALUES (?,?,'CLAUDE_CODE'),(?,?,'CODEX')`, id16(8), id16(5), id16(9), id16(6))
	runs := func(id, session byte, reason, action, at string) {
		exe(t, db, `INSERT INTO execution_processes (id,session_id,run_reason,executor_action,started_at,created_at) VALUES (?,?,?,?,?,?)`, id16(id), id16(session), reason, action, at, at)
	}
	runs(10, 8, "setupscript", `{"typ":{"type":"ScriptRequest","script":"npm i"}}`, "2026-03-01 08:00:01")
	runs(11, 8, "codingagent", `{"typ":{"type":"CodingAgentInitialRequest","prompt":"Make a cart"}}`, "2026-03-01 08:00:02")
	runs(12, 9, "codingagent", `{"typ":{"type":"CodingAgentInitialRequest","prompt":"Loose work"}}`, "2026-03-01 08:00:03")
	exe(t, db, `INSERT INTO coding_agent_turns (id,execution_process_id,agent_session_id,prompt,summary) VALUES (?,?,'cs','Make a cart','ok'),(?,?,'th','Loose work','Closing words')`, id16(13), id16(11), id16(14), id16(12))
	exe(t, db, `INSERT INTO execution_process_logs (execution_id,logs,byte_size) VALUES (?,?,1)`, id16(10), `{"Stdout":"added 3 "}`+"\n"+`{"Stdout":"packages\n"}`+"\n"+`"Finished"`)
	exe(t, db, `INSERT INTO tags (id,tag_name,content) VALUES (?,'style','Be brief')`, id16(15))
	exe(t, db, `INSERT INTO pull_requests (id,workspace_id,pr_url,pr_number,target_branch_name) VALUES ('p',?,'https://h/1',1,'main')`, id16(5))
	db.Close()
	// the newer place for output; one agent record is split over two lines, as pipes do
	rec, _ := json.Marshal(`{"type":"assistant","session_id":"cs","message":{"content":[{"type":"text","text":"Cart made"}]}}` + "\nplain words\n")
	half := len(rec) / 2
	write(t, fmt.Sprintf("%s/sessions/ab/%s/processes/%s.jsonl", dir, uuidOf(8), uuidOf(11)), `{"Stdout":`+string(rec[:half])+"\"}\n"+`{"Stdout":"`+string(rec[half:])+"}\n")
	write(t, dir+"/config.json", `{"config_version":"v8","theme":"DARK","github":{"pat":"","oauth_token":"gho_1"}}`)
	write(t, dir+"/credentials.json", `{"x":"never-read"}`)

	plan, sink := moveIn(t, "vibe-kanban", dir)
	got := sink.items(t, "vibe-kanban")
	want(t, says(messages(t, got["conversation "+uuidOf(8)])), "tool[setupscript]: npm i\noutput: added 3 packages\nperson: Make a cart\nagent: Cart made\noutput: plain words")
	want(t, says(messages(t, got["conversation "+uuidOf(9)])), "person: Loose work\nagent: Closing words")
	want(t, got["conversation "+uuidOf(8)].Title, "Cart")
	want(t, got["task workspace/"+uuidOf(6)].Title, "Loose one")
	all := string(bytes.Join(sink.events, nil))
	if strings.Contains(all, "gho_1") || strings.Contains(all, "never-read") || !strings.Contains(all, "Be brief") || !strings.Contains(all, "https://h/1") {
		t.Fatal("wrong things moved")
	}
	contains(t, plan.Missing, "1 runs whose output Vibe Kanban did not keep")
	want(t, fmt.Sprint(plan.Counts), "map[conversation:2 project:1 setting:3 task:2]")
}

func TestVibeKanbanFirstVersions(t *testing.T) {
	repo := gitRepo(t, t.TempDir()+"/shop")
	dir := t.TempDir()
	db := newDB(t, dir+"/db.sqlite", false, `
CREATE TABLE projects (id BLOB PRIMARY KEY, name TEXT NOT NULL, git_repo_path TEXT NOT NULL, setup_script TEXT);
CREATE TABLE tasks (id BLOB PRIMARY KEY, project_id BLOB NOT NULL, title TEXT NOT NULL, description TEXT, status TEXT);
CREATE TABLE task_attempts (id BLOB PRIMARY KEY, task_id BLOB NOT NULL, container_ref TEXT, branch TEXT, executor TEXT, created_at TEXT);
CREATE TABLE execution_processes (id BLOB PRIMARY KEY, task_attempt_id BLOB NOT NULL, run_reason TEXT, executor_action TEXT, started_at TEXT, created_at TEXT);
CREATE TABLE executor_sessions (id BLOB PRIMARY KEY, task_attempt_id BLOB, execution_process_id BLOB NOT NULL, session_id TEXT, prompt TEXT, summary TEXT);`)
	exe(t, db, `INSERT INTO projects VALUES (?,'Shop',?,'make')`, id16(1), repo)
	exe(t, db, `INSERT INTO tasks VALUES (?,?,'Cart','d','done')`, id16(2), id16(1))
	exe(t, db, `INSERT INTO task_attempts VALUES (?,?,'/x','vk/1','claude-code','2025-08-10 00:00:00')`, id16(3), id16(2))
	exe(t, db, `INSERT INTO execution_processes VALUES (?,?,'codingagent','{}','2025-08-10 00:00:00','2025-08-10 00:00:00')`, id16(4), id16(3))
	exe(t, db, `INSERT INTO executor_sessions VALUES (?,?,?,'cs','Do it','Did it')`, id16(5), id16(3), id16(4))
	db.Close()
	_, sink := moveIn(t, "vibe-kanban", dir)
	it := sink.items(t, "vibe-kanban")["conversation "+uuidOf(3)]
	want(t, says(messages(t, it)), "person: Do it\nagent: Did it")
	want(t, it.Title, "Cart")
	if len(sink.projects) != 1 {
		t.Fatal(sink.projects)
	}
}

func TestVibeKanbanExport(t *testing.T) {
	path := t.TempDir() + "/vibe-kanban-export-2026-05-01.zip"
	f, _ := os.Create(path)
	z := zip.NewWriter(f)
	for name, text := range map[string]string{
		"issues.csv":             "Issue ID,Title,Description,Status,Priority,Project,Assignee(s),Creator,Created,Updated,Start Date,Due Date,Completed,Parent Issue\nVK-1,\"Cart, new\",\"line 1\nline 2\",Todo,High,Shop,,A,2026-03-01T00:00:00+00:00,2026-03-01T00:00:00+00:00,,,,\n",
		"projects.csv":           "Name,Created,Updated\nShop,2026-03-01T00:00:00+00:00,2026-03-01T00:00:00+00:00\n",
		"users.csv":              "Email,Name\na@example.com,A\n",
		"attachments.csv":        "Issue ID,Filename,Content Type,Size (bytes),File Path in ZIP\nVK-1,a.png,image/png,3,attachments/VK-1/a.png\n",
		"attachments/VK-1/a.png": "png",
	} {
		w, _ := z.Create(name)
		io.WriteString(w, text)
	}
	z.Close()
	f.Close()
	plan, sink := moveIn(t, "vibe-kanban", path)
	it := sink.items(t, "vibe-kanban")["task export/VK-1"]
	want(t, it.Title, "Cart, new")
	if !strings.Contains(string(it.Body), `line 1\nline 2`) || !strings.Contains(string(it.Body), "attachments/VK-1/a.png") {
		t.Fatal(string(it.Body))
	}
	contains(t, plan.Missing, "1 files attached to issues")
	contains(t, plan.Missing, "Conversations: the export does not hold them")
}

// ---- Cockpit and worktrees ----

func TestCockpit(t *testing.T) {
	repo := gitRepo(t, t.TempDir()+"/site")
	write(t, repo+"/.claude/cockpit.json", `{"session":"site","desks":[{"name":"ops"}],"api_token":"t0p"}`)
	db := newDB(t, repo+"/data/status.db", false, `CREATE TABLE sessions (id INTEGER PRIMARY KEY, project TEXT, session_date TEXT, title TEXT, key_decisions TEXT, dedup_hash TEXT)`,
		`CREATE TABLE session_tags (id INTEGER PRIMARY KEY, session_id INTEGER, tag TEXT)`,
		`INSERT INTO sessions VALUES (1,'site','2026-12-01','Chose blue','Blue it is','zz')`, `INSERT INTO session_tags VALUES (1,1,'design')`)
	db.Close()
	state := t.TempDir() + "/my-cockpit"
	write(t, state+"/site/root", repo+"\n")
	write(t, state+"/site/todo.json", `{"next":4,"items":[{"id":3,"state":"hold","text":"Ship it","ts":"2026-12-02T00:00:00Z","rank":2}],"done":[{"id":1,"text":"Start","done":"2026-12-01T00:00:00Z","by":"lead"}]}`)
	write(t, state+"/site/handoffs/handoff-20261201T101500Z.md", "# Blue week\n\nNext: ship.")
	write(t, state+"/site/history/merges.jsonl", `{"ts":"2026-12-01T00:00:00Z","pr":7}`+"\n")
	write(t, state+"/site/events.jsonl", `{"ts":"2026-12-01T00:00:00Z","event":"Stop"}`+"\n")
	write(t, state+"/site/peer-key", "never-read")
	plan, sink := moveIn(t, "cockpit", state)
	got := sink.items(t, "cockpit")
	want(t, got["conversation site/handoff-20261201T101500Z"].Title, "Handoff: Blue week")
	want(t, got["conversation site/handoff-20261201T101500Z"].At.String(), "2026-12-01 10:15:00 +0000 UTC")
	want(t, got["task site/todo/3"].Title, "Ship it")
	want(t, got["task status/site/1"].Title, "Chose blue")
	want(t, fmt.Sprint(plan.Counts), "map[conversation:3 project:1 setting:1 task:3]")
	all := string(bytes.Join(sink.events, nil))
	if strings.Contains(all, "never-read") || strings.Contains(all, "t0p") || !strings.Contains(all, "design") {
		t.Fatal("wrong things moved")
	}
	t.Setenv("COCKPIT_STATE_DIR", state)
	if p, err := Scan(t.Context(), "cockpit", repo); err != nil || p.Counts["task"] != 3 {
		t.Fatalf("by project folder: %v", err)
	} else {
		p.Close()
	}
}

func TestWorktrees(t *testing.T) {
	repo := gitRepo(t, t.TempDir()+"/api")
	run(t, repo, "remote", "add", "origin", "https://me:pw@example.com/api.git")
	dir := t.TempDir()
	run(t, repo, "worktree", "add", "-q", "-b", "one", dir+"/api/one")
	run(t, dir+"/api/one", "commit", "-q", "--allow-empty", "-m", "More work")
	write(t, dir+"/api/one/x.txt", "x")
	write(t, dir+"/api/broken/.git", "gitdir: /nowhere")
	plan, sink := moveIn(t, "worktrees", dir)
	it := sink.items(t, "worktrees")["task "+dir+"/api/one"]
	want(t, it.Title, "one")
	for _, s := range []string{`"commits_ahead":"1"`, `"unsaved_files":1`, `"last_commit":"More work"`} {
		if !strings.Contains(string(it.Body), s) {
			t.Fatalf("no %s in %s", s, it.Body)
		}
	}
	contains(t, plan.Missing, "broken: git cannot open it")
	want(t, sink.projects[0].Remote, "https://example.com/api.git")
}

func TestWhatCannotBeOpenedIsNamed(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can open everything")
	}
	dir := claudeFixture(t)
	os.Mkdir(dir+"/shut", 0)
	write(t, dir+"/-r/shut.jsonl", "x")
	os.Chmod(dir+"/-r/shut.jsonl", 0)
	defer os.Chmod(dir+"/-r/shut.jsonl", 0o600)
	p, err := Scan(t.Context(), "claude", dir)
	if err != nil || p.Counts["conversation"] != 2 {
		t.Fatal(err, p)
	}
	contains(t, p.Missing, "/shut: Gatehouse cannot read it")
	contains(t, p.Missing, "shut.jsonl: Gatehouse cannot read it: this account is not allowed")
}
