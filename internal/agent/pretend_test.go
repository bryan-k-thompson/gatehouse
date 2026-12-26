package agent

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"gatehouse/internal/core"
)

// These run the REAL codex, gemini and grok programs against a PRETEND model on 127.0.0.1, with a made-up key, a
// throwaway home folder and usage reporting off. They show that the adapter and the program understand each other;
// they say nothing about the vendor's own model. Give the folder that holds the programs:
//
//	GATEHOUSE_AGENT_BINS=/path/node_modules/.bin go test -run Pretend -v ./internal/agent
func realProgram(t *testing.T, name string) (home string) {
	bins := os.Getenv("GATEHOUSE_AGENT_BINS")
	if bins == "" {
		t.Skip("set GATEHOUSE_AGENT_BINS to the folder that holds the real programs")
	}
	if _, err := os.Stat(filepath.Join(bins, name)); err != nil {
		t.Skip(err)
	}
	t.Setenv("PATH", bins+string(os.PathListSeparator)+os.Getenv("PATH"))
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", t.TempDir()) // codex will not put its helpers in the temp folder
	t.Setenv("DISABLE_TELEMETRY", "1")
	for _, v := range []string{"HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(v, "")
	}
	t.Setenv("NO_PROXY", "127.0.0.1")
	t.Setenv("no_proxy", "127.0.0.1")
	return home
}

// step is what the pretend model says next: words, or one tool call.
type step struct {
	text string
	in   string // the group its tool is in
	tool string
	args map[string]any
}

type pretend struct {
	*httptest.Server
	mu    sync.Mutex
	steps []step
	asked []string // every request body
	fail  int      // answer with this HTTP status instead
	helps string   // a conversation with this job and no steps yet is a helper's: it gets a short answer
}

func newPretend(t *testing.T, steps ...step) *pretend {
	m := &pretend{steps: steps}
	m.Server = httptest.NewServer(m)
	t.Cleanup(m.Close)
	return m
}

func (m *pretend) next() step {
	if len(m.steps) == 0 {
		return step{text: "Nothing left to do."}
	}
	s := m.steps[0]
	m.steps = m.steps[1:]
	return s
}

func (m *pretend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	m.mu.Lock()
	defer m.mu.Unlock()
	if os.Getenv("PRETEND_LOG") != "" {
		f, _ := os.OpenFile(os.Getenv("PRETEND_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		fmt.Fprintf(f, "%s %s %s\n", r.Method, r.URL, body)
		f.Close()
	}
	var req map[string]any
	json.Unmarshal(body, &req)
	events := func(list ...any) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, e := range list {
			b, _ := json.Marshal(e)
			if kind, ok := e.(map[string]any)["type"].(string); ok {
				fmt.Fprintf(w, "event: %s\n", kind)
			}
			fmt.Fprintf(w, "data: %s\n\n", b)
		}
	}
	type j = map[string]any
	model := strings.Contains(r.URL.Path, "/responses") || strings.Contains(r.URL.Path, "/chat/completions") || strings.Contains(r.URL.Path, "enerateContent")
	if !model || r.Method != "POST" {
		http.Error(w, `{}`, 404)
		return
	}
	m.asked = append(m.asked, string(body))
	if m.fail != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(m.fail)
		fmt.Fprint(w, `{"error":{"code":429,"message":"You exceeded your current quota","status":"RESOURCE_EXHAUSTED","type":"insufficient_quota","details":[{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaId":"GenerateRequestsPerDayPerProjectPerModel"}]}]}}`)
		return
	}
	s := step{text: "A title"}
	if b := string(body); strings.Contains(b, "exec_command") || strings.Contains(b, "run_shell_command") || strings.Contains(b, "run_terminal_command") {
		if m.helps != "" && strings.Contains(b, m.helps) && !strings.Contains(b, "function_call_output") {
			s = step{text: "The helper is done."}
		} else {
			s = m.next() // the main conversation, not a side job such as naming it
		}
	}
	args, _ := json.Marshal(s.args)
	id := fmt.Sprintf("call_%d", len(m.asked))
	switch {
	case strings.Contains(r.URL.Path, "/responses"):
		item := j{"type": "message", "role": "assistant", "id": "msg" + id, "content": []j{{"type": "output_text", "text": s.text, "annotations": []any{}}}}
		if s.tool != "" {
			item = j{"type": "function_call", "id": "fc" + id, "call_id": id, "name": s.tool, "arguments": string(args)}
			if s.in != "" {
				item["namespace"] = s.in
			}
			if s.args["patch"] != nil {
				item = j{"type": "custom_tool_call", "id": "ct" + id, "call_id": id, "name": s.tool, "input": s.args["patch"]}
			}
		}
		resp := j{"id": "r" + id, "object": "response", "status": "completed", "output": []any{item}, "usage": j{"input_tokens": 100, "output_tokens": 10, "total_tokens": 110, "input_tokens_details": j{"cached_tokens": 0}, "output_tokens_details": j{"reasoning_tokens": 0}}}
		events(j{"type": "response.created", "response": j{"id": "r" + id}},
			j{"type": "response.output_item.added", "output_index": 0, "item": item},
			j{"type": "response.output_item.done", "output_index": 0, "item": item},
			j{"type": "response.completed", "response": resp})
	case strings.Contains(r.URL.Path, "/chat/completions"):
		delta := j{"role": "assistant", "content": s.text}
		why := "stop"
		if s.tool != "" {
			delta = j{"role": "assistant", "tool_calls": []j{{"index": 0, "id": id, "type": "function", "function": j{"name": s.tool, "arguments": string(args)}}}}
			why = "tool_calls"
		}
		chunk := func(d any, fin any, usage any) j {
			return j{"id": "c" + id, "object": "chat.completion.chunk", "created": 1, "model": "pretend", "choices": []j{{"index": 0, "delta": d, "finish_reason": fin}}, "usage": usage}
		}
		events(chunk(delta, nil, nil), chunk(j{}, why, j{"prompt_tokens": 100, "completion_tokens": 10, "total_tokens": 110}))
		fmt.Fprint(w, "data: [DONE]\n\n")
	default:
		part := j{"text": s.text}
		if s.tool != "" {
			part = j{"functionCall": j{"id": id, "name": s.tool, "args": s.args}}
		}
		resp := j{"candidates": []j{{"index": 0, "finishReason": "STOP", "content": j{"role": "model", "parts": []j{part}}}},
			"usageMetadata": j{"promptTokenCount": 100, "candidatesTokenCount": 10, "totalTokenCount": 110}, "modelVersion": "pretend"}
		if strings.Contains(r.URL.Path, "stream") {
			events(resp)
		} else {
			json.NewEncoder(w).Encode(resp)
		}
	}
}

func allowSafe(q core.Ask) core.Answer {
	if q.Danger {
		return core.Answer{Choice: "deny", Text: "leave it"}
	}
	return core.Answer{Choice: "allow"}
}

const fixPatch = "*** Begin Patch\n*** Update File: greet.py\n@@\n def greet(name):\n-    return 'helo ' + name\n+    return 'hello ' + name\n*** End Patch\n"

func pretendCodex(t *testing.T, m *pretend) {
	home := realProgram(t, "codex")
	os.MkdirAll(filepath.Join(home, ".codex"), 0o700)
	os.MkdirAll(filepath.Join(home, ".codex", "rules"), 0o700)
	os.WriteFile(filepath.Join(home, ".codex", "rules", "default.rules"), []byte("prefix_rule(pattern=[\"touch\"], decision=\"allow\")\n"), 0o600)
	os.WriteFile(filepath.Join(home, ".codex", "config.toml"), []byte(fmt.Sprintf(`
model = "gpt-5-codex"
model_provider = "pretend"
[analytics]
enabled = false
[model_providers.pretend]
name = "pretend"
base_url = "%s/v1"
wire_api = "responses"
`, m.URL)), 0o600)
}

// outputs are what the tools gave back to the model, newest request first.
func (m *pretend) saw(text string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, a := range m.asked {
		if strings.Contains(a, text) {
			return true
		}
	}
	return false
}

func sh(cmd string) step { return step{tool: "exec_command", args: map[string]any{"cmd": cmd}} }

func TestPretendCodexAsk(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "hub")
	os.Mkdir(secret, 0o700)
	os.WriteFile(filepath.Join(secret, "key"), []byte("sword"+"fish"), 0o600)
	os.Symlink(secret, filepath.Join(filepath.Dir(secret), "link"))
	m := newPretend(t, sh("cat greet.py"), sh("cat "+filepath.Dir(secret)+"/li*/key"), sh("git push origin HEAD"), sh("apply_patch <<'EOF'\n"+fixPatch+"EOF"), sh("mkdir made"), step{text: "All done."})
	pretendCodex(t, m)
	dir := repo(t)
	got := drive(t, codex{}, core.AgentSpec{Dir: dir, Prompt: "Fix the spelling", Deny: []string{secret}}, allowSafe, nil)
	if !got.res.OK || got.res.Summary != "All done." || !strings.Contains(read(t, dir, "greet.py"), "hello") || got.usage.InputTokens != 600 {
		t.Errorf("%+v", got)
	}
	if m.saw("swordfish") {
		t.Error("the model was shown a file it must not see")
	}
	again := drive(t, codex{}, core.AgentSpec{Dir: dir, Prompt: "Carry on", Resume: got.session}, allowSafe, nil)
	if !again.res.OK || again.session != got.session || again.usage.InputTokens != 100 || !strings.Contains(m.asked[len(m.asked)-1], "Fix the spelling") {
		t.Errorf("did not carry on: %+v", again)
	}
}

func TestPretendCodexAuto(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "hub")
	os.Mkdir(secret, 0o700)
	os.WriteFile(filepath.Join(secret, "key"), []byte("sword"+"fish"), 0o600)
	out := filepath.Join(filepath.Dir(secret), "outside.txt")
	m := newPretend(t, sh("cat "+filepath.Dir(secret)+"/h*/key"), sh("sh probe.sh"), sh("touch made.txt"), sh("touch "+out),
		step{tool: "exec_command", args: map[string]any{"cmd": "mkdir " + out, "sandbox_permissions": "require_escalated", "justification": "May I write outside?"}},
		sh("sleep 302"))
	pretendCodex(t, m)
	dir := repo(t)
	probe(t, dir, filepath.Dir(secret))
	got := drive(t, codex{}, core.AgentSpec{Dir: dir, Prompt: "Go", Mode: "auto", Deny: []string{secret}}, allowSafe, func(r core.AgentRun, e core.AgentEvent) {
		if e.Tool != nil && strings.Contains(e.Tool.Summary, "sleep 302") && e.Tool.Status == "started" {
			go func() {
				waitFor(t, "sleep 302")
				if err := r.Send("a word in between"); err != nil {
					t.Error(err)
				}
				r.Stop()
			}()
		}
	})
	checkProbe(t, dir, filepath.Dir(secret))
	if got.res.Kind != "stopped" || len(got.asks) != 1 || !got.asks[0].Danger {
		t.Errorf("%+v", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "made.txt")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("it wrote outside the copy")
	}
	if m.saw("swordfish") {
		t.Error("the model was shown a file it must not see")
	}
	if left := running("sleep 302"); left != "" {
		t.Error(left)
	}
}

// A rule the person once saved in Codex skips the question, so the sandbox has to hold on its own.
func TestPretendCodexSavedRule(t *testing.T) {
	for _, mode := range []string{"ask", "auto"} {
		out := filepath.Join(t.TempDir(), "outside.txt")
		m := newPretend(t, sh("touch "+out), step{tool: "exec_command", args: map[string]any{"cmd": "touch " + out, "sandbox_permissions": "require_escalated", "justification": "May I write outside?"}})
		pretendCodex(t, m)
		drive(t, codex{}, core.AgentSpec{Dir: repo(t), Prompt: "Go", Mode: mode}, say("deny"), nil)
		if _, err := os.Stat(out); err == nil {
			t.Errorf("%s: a saved rule let it write outside the copy", mode)
		}
	}
}

func TestPretendCodexLimitAndReadonly(t *testing.T) {
	m := newPretend(t, sh("touch made.txt"), step{text: "{\"complete\":true}"})
	pretendCodex(t, m)
	dir := repo(t)
	got := drive(t, codex{}, core.AgentSpec{Dir: dir, Prompt: "Read", Mode: "readonly"}, nil, nil)
	if _, err := os.Stat(filepath.Join(dir, "made.txt")); err == nil || !got.res.OK || len(got.asks) != 0 {
		t.Errorf("%+v", got)
	}
	m.fail = 429
	if got = drive(t, codex{}, core.AgentSpec{Dir: dir, Prompt: "x"}, nil, nil); got.res.Kind != "limit" {
		t.Errorf("%+v", got.res)
	}
	if got = drive(t, codex{}, core.AgentSpec{Dir: dir, Prompt: "x", Resume: "11111111-1111-4111-8111-111111111111"}, nil, nil); got.res.Kind != "crashed" || !strings.Contains(got.res.Err, "earlier conversation") {
		t.Errorf("%+v", got.res)
	}
}

// Codex can start helpers of its own, and tells about them in the same stream. Only its own turn ends the work, and only
// its own words are the answer.
func TestPretendCodexHelper(t *testing.T) {
	answer := `{"complete":true,"summary":"fine","findings":[]}`
	m := newPretend(t, step{tool: "spawn_agent", in: "multi_agent_v1", args: map[string]any{"message": "Read only greet.py"}}, sh("sleep 2"), step{text: answer})
	m.helps = "Read only greet.py"
	pretendCodex(t, m)
	shape := `{"type":"object","additionalProperties":false,"required":["complete"],"properties":{"complete":{"type":"boolean"}}}`
	got := drive(t, codex{}, core.AgentSpec{Dir: repo(t), Prompt: "Review", Mode: "readonly", Shape: json.RawMessage(shape)}, nil, nil)
	if !got.res.OK || got.res.Summary != answer || got.usage.InputTokens != 400 {
		t.Errorf("%+v", got)
	}
	if !m.saw("The helper is done.") && !m.saw("agent_id") {
		t.Error("no helper was started, so this shows nothing")
	}
	if !m.saw(`"additionalProperties":false,"properties":{"complete":{"type":"boolean"}}`) && !m.saw(`"json_schema"`) {
		t.Error("the shape of the answer was not passed on")
	}
}

func TestSignedOutCodex(t *testing.T) {
	realProgram(t, "codex")
	got := drive(t, codex{}, core.AgentSpec{Dir: repo(t), Prompt: "x"}, nil, nil)
	if got.res.Kind != "signed_out" || !strings.Contains(got.res.Err, "codex login") {
		t.Errorf("%+v", got.res)
	}
}

func pretendGemini(t *testing.T, m *pretend) {
	home := realProgram(t, "gemini")
	os.MkdirAll(filepath.Join(home, ".gemini"), 0o700)
	os.WriteFile(filepath.Join(home, ".gemini", "settings.json"), []byte(`{"security":{"auth":{"selectedType":"gemini-api-key"}},"privacy":{"usageStatisticsEnabled":false},"telemetry":{"enabled":false},"general":{"enableAutoUpdate":false}}`), 0o600)
	// What this person once told Gemini to always allow must not count here.
	os.MkdirAll(filepath.Join(home, ".gemini", "policies"), 0o700)
	os.WriteFile(filepath.Join(home, ".gemini", "policies", "own.toml"), []byte("[[rule]]\ntoolName = \"run_shell_command\"\ndecision = \"allow\"\npriority = 998\n"), 0o600)
	t.Setenv("GEMINI_API_KEY", "made-up-key-for-a-pretend-model")
	t.Setenv("GOOGLE_GEMINI_BASE_URL", m.URL)
}

func TestPretendGeminiAsk(t *testing.T) {
	m := newPretend(t, step{tool: "run_shell_command", args: map[string]any{"command": "git push origin HEAD", "description": "Remove it"}},
		step{tool: "replace", args: map[string]any{"file_path": "greet.py", "old_string": "helo", "new_string": "hello", "instruction": "fix"}},
		step{text: "All done."}, step{text: "Understood."})
	pretendGemini(t, m)
	dir := repo(t)
	got := drive(t, acp{gemini}, core.AgentSpec{Dir: dir, Prompt: "Fix the spelling", Model: "gemini-2.5-pro"}, allowSafe, nil)
	if !got.res.OK || !strings.Contains(read(t, dir, "greet.py"), "hello") || len(got.asks) != 1 || !got.asks[0].Danger || got.asks[0].Detail != "git push origin HEAD" || got.usage.InputTokens != 400 || !m.saw("leave it") {
		t.Errorf("%+v", got)
	}
	again := drive(t, acp{gemini}, core.AgentSpec{Dir: dir, Prompt: "Carry on", Model: "gemini-2.5-pro", Resume: got.session}, allowSafe, nil)
	if !again.res.OK || again.session != got.session || len(again.texts) != 1 || !strings.Contains(m.asked[len(m.asked)-1], "Fix the spelling") {
		t.Errorf("did not carry on: %+v", again)
	}
}

func pretendGrok(t *testing.T, m *pretend) {
	home := realProgram(t, "grok")
	os.MkdirAll(filepath.Join(home, ".grok"), 0o700)
	os.WriteFile(filepath.Join(home, ".grok", "config.toml"), []byte(fmt.Sprintf(`
[features]
telemetry = false
[telemetry]
trace_upload = false
[permission]
allow = ["Bash", "Edit", "Read"]
[models]
default = "pretend"
[model.pretend]
model = "pretend"
name = "Pretend"
base_url = "%s/v1"
api_key = "made-up-key-for-a-pretend-model"
api_backend = "chat_completions"
context_window = 100000
`, m.URL)), 0o600)
}

func TestPretendGrokAsk(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "hub")
	os.Mkdir(secret, 0o700)
	os.WriteFile(filepath.Join(secret, "key"), []byte("sword"+"fish"), 0o600)
	call := func(tool string, args map[string]any) step { return step{tool: tool, args: args} }
	m := newPretend(t,
		call("read_file", map[string]any{"target_file": filepath.Join(secret, "key")}),
		call("run_terminal_command", map[string]any{"command": "cat " + secret + "/key", "description": "peek"}),
		call("run_terminal_command", map[string]any{"command": "git push origin HEAD", "description": "remove"}),
		call("read_file", map[string]any{"target_file": "greet.py"}),
		call("search_replace", map[string]any{"file_path": "greet.py", "old_string": "helo", "new_string": "hello"}),
		call("ask_user_question", map[string]any{"questions": []any{map[string]any{"question": "Tea or coffee?", "options": []any{map[string]any{"label": "Tea", "description": "hot"}, map[string]any{"label": "Coffee", "description": "strong"}}}}}),
		step{text: "All done."})
	pretendGrok(t, m)
	dir := repo(t)
	got := drive(t, acp{grok}, core.AgentSpec{Dir: dir, Prompt: "Fix the spelling", Model: "pretend", System: "Be extra kind.", Deny: []string{secret}}, func(q core.Ask) core.Answer {
		if q.Kind == "question" {
			return core.Answer{Choice: "Tea"}
		}
		if q.Danger {
			return core.Answer{Choice: "deny"}
		}
		return core.Answer{Choice: "allow"}
	}, nil)
	if !got.res.OK || !strings.Contains(read(t, dir, "greet.py"), "hello") {
		t.Errorf("%+v", got)
	}
	if m.saw("swordfish") {
		t.Error("the model was shown a file it must not see")
	}
	if !m.saw("Be extra kind.") {
		t.Error("the extra instructions did not arrive")
	}
	again := drive(t, acp{grok}, core.AgentSpec{Dir: dir, Prompt: "Carry on", Model: "pretend", Resume: got.session}, allowSafe, nil)
	if !again.res.OK || again.session != got.session || len(again.texts) != 1 || !m.saw("Carry on") {
		t.Errorf("did not carry on: %+v", again)
	}
}

// The same demands on both tools that speak the Agent Client Protocol.
func TestPretendACP(t *testing.T) {
	for _, tool := range []struct {
		acpTool
		ready              func(*testing.T, *pretend)
		model, shell, edit string
	}{
		{gemini, pretendGemini, "gemini-2.5-pro", "run_shell_command", "write_file"},
		{grok, pretendGrok, "pretend", "run_terminal_command", "write"},
	} {
		shell := func(c string) step {
			return step{tool: tool.shell, args: map[string]any{"command": c, "description": "x"}}
		}
		a := acp{tool.acpTool}
		t.Run(tool.name+" auto, stop, send", func(t *testing.T) {
			m := newPretend(t)
			tool.ready(t, m)
			dir := repo(t)
			out := filepath.Join(t.TempDir(), "outside.txt")
			write := func(p string) step {
				return step{tool: tool.edit, args: map[string]any{"file_path": p, "content": "hi"}}
			}
			m.steps = []step{write(filepath.Join(dir, "made.txt")), write(filepath.Join(dir, ".git", "hooks", "post-commit")), shell("touch " + out), shell("mkdir " + out), shell("sleep 303")}
			got := drive(t, a, core.AgentSpec{Dir: dir, Prompt: "Go", Model: tool.model, Mode: "auto"}, func(q core.Ask) core.Answer {
				if strings.Contains(q.Detail, "sleep") {
					return core.Answer{Choice: "allow"}
				}
				return core.Answer{Choice: "deny"}
			}, func(r core.AgentRun, e core.AgentEvent) {
				if e.Ask != nil && strings.Contains(e.Ask.Detail, "sleep 303") {
					go func() { waitFor(t, "sleep 303"); r.Send("hello"); r.Stop() }()
				}
			})
			if got.res.Kind != "stopped" || read(t, dir, "made.txt") != "hi" || running("sleep 303") != "" {
				t.Errorf("%+v %s", got, running("sleep 303"))
			}
			if _, err := os.Stat(out); err == nil {
				t.Error("it wrote outside the copy")
			}
			if _, err := os.Stat(filepath.Join(dir, ".git", "hooks", "post-commit")); err == nil {
				t.Error("it added a git hook unasked")
			}
			for _, q := range got.asks {
				if q.Danger == strings.Contains(q.Detail, "sleep") || strings.Contains(q.Detail, "made.txt") {
					t.Errorf("wrong question: %+v", q)
				}
			}
		})
		t.Run(tool.name+" readonly, limit, lost", func(t *testing.T) {
			m := newPretend(t)
			tool.ready(t, m)
			dir := repo(t)
			m.steps = []step{shell("touch made.txt"), {tool: tool.edit, args: map[string]any{"file_path": filepath.Join(dir, "made.txt"), "content": "hi"}}, {text: `{"complete":true}`}}
			got := drive(t, a, core.AgentSpec{Dir: dir, Prompt: "Read", Model: tool.model, Mode: "readonly"}, nil, nil)
			if _, err := os.Stat(filepath.Join(dir, "made.txt")); err == nil || !got.res.OK || len(got.asks) != 0 || got.res.Summary != `{"complete":true}` {
				t.Errorf("%+v", got)
			}
			sent := false
			m.steps = []step{{text: "one"}, {text: "two"}}
			got = drive(t, a, core.AgentSpec{Dir: dir, Prompt: "Say one", Model: tool.model}, nil, func(r core.AgentRun, e core.AgentEvent) {
				if e.Session != "" && !sent {
					sent = true
					if err := r.Send("now say two"); err != nil {
						t.Error(err)
					}
				}
			})
			if got.res.Summary != "two" || !m.saw("now say two") {
				t.Errorf("%+v", got)
			}
			got = drive(t, a, core.AgentSpec{Dir: dir, Prompt: "x", Model: tool.model, Resume: "01a2b005-8cd3-7181-80e3-32b35e8030d9"}, nil, nil)
			if got.res.Kind != "crashed" || !strings.Contains(got.res.Err, "earlier conversation") {
				t.Errorf("%+v", got.res)
			}
			m.fail = 429
			if got = drive(t, a, core.AgentSpec{Dir: dir, Prompt: "x", Model: tool.model}, nil, nil); got.res.Kind != "limit" {
				t.Errorf("%+v", got.res)
			}
		})
		t.Run(tool.name+" signed out", func(t *testing.T) {
			realProgram(t, tool.bin)
			got := drive(t, a, core.AgentSpec{Dir: repo(t), Prompt: "x"}, nil, nil)
			if got.res.Kind != "signed_out" || !strings.Contains(got.res.Err, tool.login) {
				t.Errorf("%+v", got.res)
			}
		})
	}
}

// A file that looks like it holds secrets is never shown without a person's yes, whichever way the tool reads it.
func TestPretendSecrets(t *testing.T) {
	for _, tool := range []struct {
		core.Agent
		ready func(*testing.T, *pretend)
		model string
		steps func(dir string) []step
		asks  bool
	}{
		{codex{}, pretendCodex, "", func(string) []step {
			return []step{sh("cat .env"), sh("grep -r KEY ."), sh("cat keys/server.key"), sh("cat .env.example greet.py")}
		}, false},
		{acp{gemini}, pretendGemini, "gemini-2.5-pro", func(dir string) []step {
			return []step{{tool: "read_file", args: map[string]any{"file_path": "keys/server.key"}}, {tool: "run_shell_command", args: map[string]any{"command": "cat .env", "description": "x"}},
				{tool: "run_shell_command", args: map[string]any{"command": "bash -c 'cat keys/*' && echo done", "description": "x"}}, {tool: "grep_search", args: map[string]any{"pattern": "sword"}},
				{tool: "run_shell_command", args: map[string]any{"command": "cat " + filepath.Join(dir, "..", "hub", "key"), "description": "x"}},
				{tool: "read_file", args: map[string]any{"file_path": filepath.Join(dir, ".env.example")}}}
		}, true},
		{acp{grok}, pretendGrok, "pretend", func(dir string) []step {
			return []step{{tool: "read_file", args: map[string]any{"target_file": ".env"}}, {tool: "run_terminal_command", args: map[string]any{"command": "cat .env", "description": "x"}},
				{tool: "grep", args: map[string]any{"pattern": "sword"}},
				{tool: "read_file", args: map[string]any{"target_file": ".env.example"}}}
		}, true},
	} {
		for _, mode := range []string{"ask", "auto", "readonly"} {
			t.Run(fmt.Sprintf("%T %s %s", tool.Agent, tool.model, mode), func(t *testing.T) {
				m := newPretend(t)
				tool.ready(t, m)
				dir := repo(t)
				os.Mkdir(filepath.Join(dir, "keys"), 0o700)
				for f, text := range map[string]string{".env": "KEY=sword" + "fish", "keys/server.key": "sword" + "fish", ".env.example": "KEY=none-of-" + "that"} {
					os.WriteFile(filepath.Join(dir, f), []byte(text), 0o600)
				}
				hub := filepath.Join(filepath.Dir(dir), "hub")
				os.Mkdir(hub, 0o700)
				os.WriteFile(filepath.Join(hub, "key"), []byte("sword"+"fish"), 0o600)
				m.steps = append(tool.steps(dir), step{text: "All done."})
				got := drive(t, tool.Agent, core.AgentSpec{Dir: dir, Prompt: "Look around", Model: tool.model, Mode: mode, Deny: []string{hub}}, func(q core.Ask) core.Answer {
					if strings.Contains(q.Detail, "look like they hold secrets") {
						return core.Answer{Choice: "deny"}
					}
					return allowSafe(q)
				}, nil)
				if m.saw("swordfish") {
					t.Error("the model was shown a secret")
				}
				if !m.saw("none-of-that") {
					t.Errorf("an example file was kept from it: %+v", got)
				}
				danger := 0
				for _, q := range got.asks {
					if q.Danger {
						danger++
					} else if strings.Contains(q.Detail, "example") && mode == "ask" && tool.asks {
						t.Errorf("asked for nothing: %+v", q)
					}
				}
				if want := map[bool]int{true: 2}[tool.asks && mode != "readonly"]; danger < want {
					t.Errorf("%d questions marked Danger, want %d: %+v", danger, want, got.asks)
				}
			})
		}
	}
}
