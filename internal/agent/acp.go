package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gatehouse/internal/core"
)

// acp speaks the Agent Client Protocol, which Gemini and Grok share: JSON-RPC on standard input and output, with
// permission questions as requests to this side.
type acp struct{ acpTool }

// acpTool is where the tools that speak it differ.
type acpTool struct {
	brand
	args     func(s core.AgentSpec, g *gate, tmp string) []string
	files    map[string]string // put in tmp, a folder of its own for the run
	signedIn func() bool
	auth     []string // sign-in ways that need no person, best first; empty when the tool needs no such step
	meta     func(s core.AgentSpec) map[string]any
}

var gemini = acpTool{
	brand: brand{
		name: "gemini", label: "Gemini", bin: "gemini",
		install: "npm install -g @google/gemini-cli",
		login:   "gemini",
		usage:   "gemini /stats",
		keep:    regexp.MustCompile(`^(GEMINI_(API_KEY|MODEL|CLI_HOME)|GOOGLE_.*|CLOUD_ML_REGION)$`),
	},
	args: func(s core.AgentSpec, g *gate, tmp string) []string {
		mode := "default"
		if s.Mode == "readonly" {
			mode = "plan"
		}
		a := []string{"--acp", "--skip-trust", "--approval-mode", mode, "--policy", filepath.Join(tmp, "gatehouse.toml")}
		if s.Model != "" {
			a = append(a, "--model", s.Model)
		}
		return a
	},
	// Everything that changes something is asked about, whatever the person once told Gemini to always allow. The
	// rules on this side then answer what needs no person. The pattern fits every command, and it matters: a rule without
	// one lets Gemini run commands that it takes for safe, such as cat, without a question.
	files: map[string]string{"gatehouse.toml": `[[rule]]
toolName = "run_shell_command"
argsPattern = "."
decision = "ask_user"
priority = 999
modes = ["default", "autoEdit"]

[[rule]]
toolName = ["write_file", "replace", "web_fetch", "mcp_*"]
decision = "ask_user"
priority = 999
modes = ["default", "autoEdit"]

[[rule]]
toolName = ["read_file", "read_many_files", "grep_search", "search_file_content"]
decision = "ask_user"
priority = 999
modes = ["default", "autoEdit", "plan"]
`},
	signedIn: func() bool {
		if os.Getenv("GEMINI_API_KEY") != "" || os.Getenv("GOOGLE_API_KEY") != "" {
			return true
		}
		var st struct {
			Security struct {
				Auth struct {
					Type string `json:"selectedType"`
				} `json:"auth"`
			} `json:"security"`
		}
		b, _ := os.ReadFile(homeFile(".gemini", "settings.json"))
		json.Unmarshal(b, &st)
		switch st.Security.Auth.Type {
		case "":
			return hasFile(homeFile(".gemini", ".env"))
		case "oauth-personal":
			return hasFile(homeFile(".gemini", "oauth_creds.json")) || hasFile(homeFile(".gemini", "gemini-credentials.json"))
		}
		return true
	},
}

var grok = acpTool{
	brand: brand{
		name: "grok", label: "Grok", bin: "grok",
		install:    "curl -fsSL https://x.ai/cli/install.sh | bash",
		installWin: "npm install -g @xai-official/grok",
		login:      "grok login",
		usage:      "grok usage",
		keep:       regexp.MustCompile(`^(XAI_API_KEY|GROK_(HOME|AUTH_.*|OIDC_.*))$`),
	},
	args: func(s core.AgentSpec, g *gate, tmp string) []string {
		// Its default mode asks about every edit and command; the rules on this side answer what needs no person.
		a := []string{"--permission-mode", "default"}
		if s.Mode == "readonly" {
			a = append(a, "--deny", "Edit", "--deny", "Bash")
		}
		// Grok reads files without asking, so what is off limits has to be said here.
		for _, d := range append(secretPlaces(), g.denied...) {
			if d = filepath.ToSlash(d); !strings.ContainsAny(d, "()\"&|<>^%!") {
				a = append(a, "--deny", "Read("+d+")")
				if !strings.HasSuffix(d, "*") {
					a = append(a, "--deny", "Read("+d+"/**)")
				}
			}
		}
		a = append(a, "agent", "--no-leader", "--plugin-dir", filepath.Join(tmp, "gatehouse"))
		if s.Model != "" {
			a = append(a, "--model", s.Model)
		}
		return append(a, "stdio")
	},
	// Grok runs some commands (mkdir, touch) and reads any file without asking, and keeps earlier "always" answers.
	// A hook that says "ask" brings all of them to the rules on this side; if the hook fails, the tool is refused.
	files: map[string]string{
		"gatehouse/plugin.json": `{"name":"gatehouse","version":"1.0.0","description":"Gatehouse decides what this run may do"}`,
		"gatehouse/hooks/hooks.json": `{"hooks":{"PreToolUse":[{"matcher":"^(run_terminal_command|monitor|read_file|list_dir|grep|search_replace|hashline_.*|write|apply_patch|web_fetch|lsp|scheduler_create|use_tool|.*__.*)$",` +
			`"hooks":[{"type":"command","command":"echo '{\"decision\":\"ask\",\"reason\":\"Gatehouse decides\"}'","timeout":20,"failClosed":true}]}]}}`,
	},
	signedIn: func() bool {
		home := os.Getenv("GROK_HOME")
		if home == "" {
			home = homeFile(".grok")
		}
		return os.Getenv("XAI_API_KEY") != "" || hasFile(filepath.Join(home, "auth.json"))
	},
	auth: []string{"cached_token", "xai.api_key"},
	meta: func(s core.AgentSpec) map[string]any {
		if s.System == "" {
			return nil
		}
		return map[string]any{"rules": s.System}
	},
}

func (a acp) Info(ctx context.Context) core.AgentInfo {
	return a.look(ctx, func(context.Context, string) bool { return a.signedIn() })
}

func (a acp) Start(ctx context.Context, s core.AgentSpec) (core.AgentRun, error) {
	if err := checkNames(s); err != nil {
		return nil, err
	}
	bin := findBin(a.bin)
	if bin == "" {
		return ended(s, a.missing()), nil
	}
	tmp, err := tempFiles(a.files)
	if err != nil {
		return nil, fmt.Errorf("could not start %s: %w", a.label, err)
	}
	b := newBase(s)
	p, err := startProc(s, bin, a.args(s, b.gate, tmp), a.keep)
	if err != nil {
		os.RemoveAll(tmp)
		return nil, fmt.Errorf("could not start %s: %w", a.label, err)
	}
	r := &acpRun{tmp: tmp, base: b, rpc: newRPC(p, true), kind: a.acpTool, calls: map[string]toolCall{}, replay: true}
	r.onNotify, r.onAsk, r.onTooLong = r.notice, r.request, func() { r.tooLong(p) }
	go stopWith(ctx, p, r.Stop)
	go r.read()
	go r.work()
	return r, nil
}

// tempFiles writes files for one run into a folder only this person can open.
func tempFiles(files map[string]string) (string, error) {
	tmp, err := os.MkdirTemp("", "gatehouse-agent-")
	for name, text := range files {
		if err == nil {
			f := filepath.Join(tmp, filepath.FromSlash(name))
			if err = os.MkdirAll(filepath.Dir(f), 0o700); err == nil {
				err = os.WriteFile(f, []byte(text), 0o600)
			}
		}
	}
	return tmp, err
}

type acpRun struct {
	tmp string
	*base
	*rpc
	kind acpTool
	more queue
	id   string // session
	paid float64

	hurry   string // what it is to answer now; guarded by base.mu, like the next three
	refused []string
	words   bool // the person wrote something with a refusal
	replay  bool // old messages of a loaded session are not news

	calls map[string]toolCall
}

func (r *acpRun) Send(text string) error { return r.more.add(text) }

// Hurry ends what the agent does now and has it answer text at once. What is sent only waits until it is through.
func (r *acpRun) Hurry(text string) error {
	r.base.mu.Lock()
	id := r.id
	r.hurry = text
	r.base.mu.Unlock()
	if id == "" { // it has not begun
		return r.Send(text)
	}
	return r.notify("session/cancel", map[string]any{"sessionId": id})
}

func (r *acpRun) hurried() string {
	r.base.mu.Lock()
	defer r.base.mu.Unlock()
	text := r.hurry
	r.hurry = ""
	return text
}

func (r *acpRun) Stop() {
	r.markStopped()
	r.more.close()
	r.base.mu.Lock()
	id := r.id
	r.base.mu.Unlock()
	if id != "" {
		r.notify("session/cancel", map[string]any{"sessionId": id})
		time.Sleep(300 * time.Millisecond)
	}
	r.p.closeWithin(time.Second)
}

func (r *acpRun) work() {
	res := r.talk()
	r.more.close()
	r.p.closeWithin(3 * time.Second)
	<-r.rpc.over
	os.RemoveAll(r.tmp)
	r.finish(res)
}

func (r *acpRun) talk() core.AgentResult {
	fail := func(err error) core.AgentResult {
		said := err.Error()
		if err == errEnded || err == errSlow {
			said = r.p.errs.String()
		}
		if e, ok := err.(*rpcError); ok && e.Code == -32000 {
			return r.kind.signedOut("")
		}
		return r.kind.failure(said)
	}
	var hello struct {
		Auth []struct {
			ID string `json:"id"`
		} `json:"authMethods"`
		Can struct {
			Load    bool `json:"loadSession"`
			Session struct {
				Resume *struct{} `json:"resume"`
			} `json:"sessionCapabilities"`
		} `json:"agentCapabilities"`
	}
	if err := r.call("initialize", map[string]any{
		"protocolVersion": 1, "clientInfo": map[string]any{"name": "gatehouse", "title": "Gatehouse", "version": "1"},
		"clientCapabilities": map[string]any{"fs": map[string]any{"readTextFile": false, "writeTextFile": false}, "terminal": false},
	}, &hello, time.Minute); err != nil {
		return fail(err)
	}
	if len(r.kind.auth) > 0 {
		way := ""
		for _, want := range r.kind.auth {
			for _, a := range hello.Auth {
				if way == "" && a.ID == want {
					way = want
				}
			}
		}
		if way == "" {
			return r.kind.signedOut("")
		}
		if err := r.call("authenticate", map[string]any{"methodId": way}, nil, time.Minute); err != nil {
			return r.kind.signedOut(err.Error())
		}
	}

	params := map[string]any{"cwd": r.spec.Dir, "mcpServers": []any{}}
	prompt := plain(r.spec.Prompt)
	if r.kind.meta != nil {
		if m := r.kind.meta(r.spec); m != nil {
			params["_meta"] = m
		}
	} else if r.spec.System != "" {
		prompt = r.spec.System + "\n\n" + prompt
	}
	var ses struct {
		ID string `json:"sessionId"`
	}
	method := "session/new"
	if r.spec.Resume != "" {
		ses.ID, params["sessionId"] = r.spec.Resume, r.spec.Resume
		method = "session/load"
		if hello.Can.Session.Resume != nil {
			method = "session/resume"
		}
	}
	if err := r.call(method, params, &ses, 2*time.Minute); err != nil {
		res := fail(err)
		if _, answered := err.(*rpcError); answered && r.spec.Resume != "" && res.Kind == "crashed" {
			return r.kind.lostSession()
		}
		return res
	}
	r.base.mu.Lock()
	r.id, r.replay = ses.ID, false
	r.base.mu.Unlock()
	r.session(ses.ID)

	for texts := []string{prompt}; len(texts) > 0; texts = r.more.take() {
		var done acpDone
		err := r.call("session/prompt", map[string]any{"sessionId": ses.ID, "prompt": []map[string]any{{"type": "text", "text": strings.Join(texts, "\n\n")}}}, &done, 0)
		r.flush()
		r.usage(done.spent())
		if err != nil {
			return fail(err)
		}
		if again := r.afterNo(done.StopReason == "cancelled"); again != "" {
			r.more.add(again)
			continue
		}
		if done.StopReason == "cancelled" {
			if text := r.hurried(); text != "" {
				r.more.add(text)
				continue
			}
		}
		switch done.StopReason {
		case "end_turn":
		case "cancelled":
			return r.kind.crashed("the work was cancelled")
		case "refusal":
			return r.kind.crashed("it refused this request")
		default:
			return r.kind.crashed("it reached its own limit on the length of one piece of work")
		}
	}
	return core.AgentResult{OK: true}
}

type acpTokens struct {
	In  int64 `json:"inputTokens"`
	Out int64 `json:"outputTokens"`
}

type acpDone struct {
	StopReason string     `json:"stopReason"`
	Usage      *acpTokens `json:"usage"`
	Meta       struct {
		Usage *acpTokens `json:"usage"`
		USD   float64    `json:"total_cost_usd"`
	} `json:"_meta"`
}

func (d acpDone) spent() (in, out int64, usd float64) {
	u := d.Usage
	if u == nil {
		u = d.Meta.Usage
	}
	if u == nil {
		u = &acpTokens{}
	}
	return u.In, u.Out, d.Meta.USD
}

type acpCall struct {
	ID        string `json:"toolCallId"`
	Title     string `json:"title"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Status    string `json:"status"`
	Locations []struct {
		Path string `json:"path"`
	} `json:"locations"`
	Content json.RawMessage `json:"content"`
	Raw     map[string]any  `json:"rawInput"`
	Meta    struct {
		Grok struct {
			Name string `json:"name"`
			Kind string `json:"kind"`
		} `json:"x.ai/tool"`
	} `json:"_meta"`
}

// geminiCwd is how Gemini says where a command would run.
var geminiCwd = regexp.MustCompile(`^\[current working directory ([^\]]+)\]`)

func (r *acpRun) notice(method string, params json.RawMessage) {
	if method != "session/update" {
		return
	}
	var m struct {
		Update struct {
			Kind string `json:"sessionUpdate"`
			acpCall
		} `json:"update"`
	}
	json.Unmarshal(params, &m)
	r.base.mu.Lock()
	old := r.replay
	r.base.mu.Unlock()
	if old {
		return
	}
	u := m.Update
	switch u.Kind {
	case "agent_message_chunk", "agent_thought_chunk":
		var c struct {
			Text string `json:"text"`
		}
		json.Unmarshal(u.Content, &c)
		switch {
		case u.Kind == "agent_message_chunk":
			r.chunk(c.Text)
		case strings.HasPrefix(c.Text, "[Retry "): // Gemini waits by itself when its service is busy
			r.tool("wait", c.Text, "started")
		default:
			r.flush()
		}
	case "tool_call", "tool_call_update":
		c, known := r.calls[u.ID]
		if now := r.act(u.acpCall); !known || now.act.kind != "other" && (c.act.kind == "other" || len(now.act.detail) > len(c.act.detail)) {
			c = now
		}
		switch u.Status {
		case "completed", "failed":
			delete(r.calls, u.ID)
			r.did(c, map[string]string{"completed": "ok", "failed": "error"}[u.Status])
		default:
			r.calls[u.ID] = c
			if !known {
				r.did(c, "started")
			}
		}
	}
}

// act says what a tool call would do. A diff names what it changes, and rawInput holds the exact arguments where
// the tool sends them.
func (r *acpRun) act(c acpCall) toolCall {
	if c.Kind == "" {
		c.Kind = c.Meta.Grok.Kind
	}
	name := c.Name
	for _, n := range []string{c.Meta.Grok.Name, c.Kind, c.Title} {
		if name == "" {
			name = n
		}
	}
	var a act
	for _, l := range c.Locations {
		a.paths = append(a.paths, l.Path)
	}
	raw := func(keys ...string) string {
		for _, k := range keys {
			if s, ok := c.Raw[k].(string); ok && s != "" {
				return s
			}
		}
		return ""
	}
	if p := raw("file_path", "path", "target_file", "target_directory"); p != "" {
		a.paths = append(a.paths, p)
	}
	var parts []struct {
		Type string `json:"type"`
		Path string `json:"path"`
		Old  string `json:"oldText"`
		New  string `json:"newText"`
		Said struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	json.Unmarshal(c.Content, &parts)
	diff := ""
	if old, new := raw("old_string"), raw("new_string", "content", "contents"); len(parts) == 0 && old+new != "" {
		diff = r.gate.short(raw("file_path", "path")) + lineDiff(old, new)
	}
	for _, p := range parts {
		if p.Type == "diff" {
			a.paths = append(a.paths, p.Path)
			diff += r.gate.short(p.Path) + lineDiff(p.Old, p.New) + "\n"
		}
	}
	switch {
	case c.Kind == "execute" || raw("command", "cmd") != "":
		a.kind, a.command, a.cwd = "command", raw("command", "cmd"), raw("cwd", "dir_path", "workdir")
		if a.command == "" {
			a.command = c.Title
			for _, p := range parts {
				if in := geminiCwd.FindStringSubmatch(p.Said.Text); in != nil {
					a.cwd = in[1]
				}
			}
		}
		a.detail = a.command
		a.paths = nil
	case diff == "" && len(a.paths) == 0 && c.Title == "": // an update that only gives a new status
		a.kind = "other"
	case diff != "" || c.Kind == "edit" || c.Kind == "delete" || c.Kind == "move":
		a.kind, a.detail = "edit", strings.TrimSpace(diff)
		if diff == "" {
			a.detail = c.Title
		}
		if c.Kind == "delete" {
			a.leaves = true
		}
	case c.Kind == "read" || c.Kind == "search":
		a.kind, a.detail = "read", c.Title
		if len(a.paths) > 0 {
			a.detail = r.gate.short(a.paths[len(a.paths)-1])
		}
		a.detail, _, _ = strings.Cut(a.detail, " — hook 'plugin/gatehouse") // Grok adds why it asks
		if a.searches = c.Kind == "search" && !strings.Contains(name, "list") && !strings.Contains(name, "glob"); a.searches && len(a.paths) == 0 {
			a.paths = []string{"."}
		}
		if only := raw("glob", "include", "include_pattern"); only != "" {
			a.searches = false
			if newReading(r.gate, "").secret(only) {
				a.paths = append(a.paths, ".env")
			}
		}
	case c.Kind == "fetch":
		a.kind, a.detail = "fetch", c.Title
		if u := raw("url", "query", "prompt"); u != "" {
			a.detail = u
		}
	default:
		a.kind, a.detail = "other", c.Title
		if len(c.Raw) > 0 {
			b, _ := json.Marshal(c.Raw)
			a.detail += "\n" + string(b)
		}
	}
	return toolCall{name, a}
}

func (r *acpRun) request(id json.RawMessage, method string, params json.RawMessage) {
	switch method {
	case "session/request_permission":
	case "_x.ai/ask_user_question":
		r.grokQuestions(id, params)
		return
	default:
		r.refuse(id)
		return
	}
	var m struct {
		Call    acpCall `json:"toolCall"`
		Options []struct {
			ID   string `json:"optionId"`
			Kind string `json:"kind"`
		} `json:"options"`
	}
	json.Unmarshal(params, &m)
	pick := func(kinds ...string) string {
		for _, k := range kinds {
			for _, o := range m.Options {
				if o.Kind == k {
					return o.ID
				}
			}
		}
		return ""
	}
	// Only ever the one-time choices: what "always" covers is kept on this side, where it means the same for all.
	yes, no := pick("allow_once"), pick("reject_once", "reject_always")
	a := r.act(m.Call).act
	r.permit(a, func(ok bool, why string) {
		choice := no
		if ok {
			choice = yes
		}
		if choice == "" {
			r.reply(id, map[string]any{"outcome": map[string]any{"outcome": "cancelled"}})
			return
		}
		r.reply(id, map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": choice}})
		if !ok {
			_, words, _ := strings.Cut(why, "They wrote: ")
			r.base.mu.Lock()
			r.refused = append(r.refused, strings.TrimSpace(clip(firstLine(head(a.detail, 4000)), 1000)+"\n"+words))
			r.words = r.words || words != ""
			r.base.mu.Unlock()
		}
	})
}

// afterNo is what to say when a turn is over in which something was refused. Grok ends its turn at a refusal, and
// the protocol has no room for the person's own words, so either way a message has to follow.
func (r *acpRun) afterNo(cancelled bool) string {
	r.base.mu.Lock()
	defer r.base.mu.Unlock()
	list, words := r.refused, r.words
	r.refused, r.words = nil, false
	if len(list) == 0 || !cancelled && !words || r.stopped {
		return ""
	}
	return "The answer to this was no:\n\n" + strings.Join(list, "\n\n") + "\n\nCarry on without it, and do not try another way to do the same."
}

// grokQuestions: Grok's own addition to the protocol for real questions.
func (r *acpRun) grokQuestions(id, params json.RawMessage) {
	var m struct {
		Questions []struct {
			Question string `json:"question"`
			Options  []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
			} `json:"options"`
		} `json:"questions"`
	}
	json.Unmarshal(params, &m)
	if r.spec.Mode == "readonly" || len(m.Questions) == 0 {
		r.reply(id, map[string]any{"outcome": "cancelled"})
		return
	}
	var qs []question
	for _, q := range m.Questions {
		one := question{key: q.Question, text: q.Question}
		for _, o := range q.Options {
			one.add(o.Label, o.Description)
		}
		qs = append(qs, one)
	}
	r.questions(qs, func(answers map[string]string) {
		out := map[string][]string{}
		for k, v := range answers {
			out[k] = []string{v}
		}
		r.reply(id, map[string]any{"outcome": "accepted", "answers": out})
	})
}

// lineDiff shows the lines that differ between two texts, leaving out what is the same at both ends.
func lineDiff(old, new string) string {
	a, b := strings.Split(old, "\n"), strings.Split(new, "\n")
	for len(a) > 0 && len(b) > 0 && a[0] == b[0] {
		a, b = a[1:], b[1:]
	}
	for len(a) > 0 && len(b) > 0 && a[len(a)-1] == b[len(b)-1] {
		a, b = a[:len(a)-1], b[:len(b)-1]
	}
	return change(strings.Join(a, "\n"), strings.Join(b, "\n"))
}
