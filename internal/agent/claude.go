package agent

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"gatehouse/internal/core"
)

// claude speaks Claude Code's stream-json on standard input and output. Permission questions arrive as
// can_use_tool requests. A PreToolUse hook answered here also sees every other tool call first, so a rule in the
// project's or the person's own settings cannot let something dangerous through unasked.
type claude struct{}

var claudeBrand = brand{
	name: "claude", label: "Claude", bin: "claude",
	install:    "curl -fsSL https://claude.ai/install.sh | bash",
	installWin: `powershell -c "irm https://claude.ai/install.ps1 | iex"`,
	login:      "claude auth login",
	usage:      "claude /usage",
	keep:       regexp.MustCompile(`^(ANTHROPIC_.*|CLAUDE_CONFIG_DIR|CLAUDE_CODE_(OAUTH_TOKEN|USE_(BEDROCK|VERTEX|FOUNDRY)|SKIP_.*_AUTH|MAX_OUTPUT_TOKENS|GIT_BASH_PATH))$`),
}

// cloudKeys are kept only for people who use Claude through their own cloud account.
var cloudKeys = regexp.MustCompile(`^(AWS_.*|GOOGLE_APPLICATION_CREDENTIALS|CLOUD_ML_REGION|AZURE_.*)$`)

func (claude) keep() *regexp.Regexp {
	if os.Getenv("CLAUDE_CODE_USE_BEDROCK")+os.Getenv("CLAUDE_CODE_USE_VERTEX")+os.Getenv("CLAUDE_CODE_USE_FOUNDRY") != "" {
		return regexp.MustCompile(claudeBrand.keep.String() + "|" + cloudKeys.String())
	}
	return claudeBrand.keep
}

func (c claude) Info(ctx context.Context) core.AgentInfo {
	in := claudeBrand.look(ctx, func(ctx context.Context, bin string) bool {
		out, _ := quick(ctx, bin, c.keep(), "auth", "status")
		var st struct {
			LoggedIn bool `json:"loggedIn"`
		}
		json.Unmarshal([]byte(out), &st)
		return st.LoggedIn
	})
	in.Sandboxed, in.SandboxFix = claudeFence()
	return in
}

func (c claude) Start(ctx context.Context, s core.AgentSpec) (core.AgentRun, error) {
	if err := checkNames(s); err != nil {
		return nil, err
	}
	bin := findBin(claudeBrand.bin)
	if bin == "" {
		return ended(s, claudeBrand.missing()), nil
	}
	args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--replay-user-messages", "--permission-prompt-tool", "stdio"}
	switch s.Mode {
	case "readonly":
		// The change being read must not steer its reader: none of the project's or person's settings apply.
		args = append(args, "--safe-mode", "--strict-mcp-config", "--tools", "Read,Grep,Glob", "--permission-mode", "default")
	case "auto":
		args = append(args, "--permission-mode", "acceptEdits")
	default:
		args = append(args, "--permission-mode", "default")
	}
	if s.Mode != "readonly" {
		args = append(args, "--disallowedTools", "EnterPlanMode,ExitPlanMode,EnterWorktree,ExitWorktree")
	}
	if s.Model != "" {
		args = append(args, "--model", s.Model)
	}
	if s.Resume != "" {
		args = append(args, "--resume", s.Resume)
	}
	b, fenced := newBase(s), false
	if s.Mode == "auto" {
		if fenced, _ = claudeFence(); fenced {
			conf, _ := json.Marshal(b.gate.claudeSettings())
			args = append(args, "--settings", string(conf))
		}
	}
	p, err := startProc(s, bin, args, c.keep())
	if err != nil {
		return nil, fmt.Errorf("could not start Claude: %w", err)
	}
	r := &claudeRun{base: b, p: p, fenced: fenced, pending: map[string]bool{}, open: map[string]string{}, tools: map[string]toolCall{}}
	if s.Resume != "" {
		r.usdSeen = -1
	}
	go stopWith(ctx, p, r.Stop)
	go r.work()
	return r, nil
}

// meterEvery is how often Claude is asked what it has cost so far, when somebody set a limit. It says so by itself only
// at the end.
var meterEvery = 15 * time.Second

var reCost = regexp.MustCompile(`cost:\s*\$([0-9]+(?:\.[0-9]+)?)`)

type claudeRun struct {
	*base
	p      *proc
	fenced bool // started with its sandbox on

	sendMu  sync.Mutex
	pending map[string]bool // messages Claude has not picked up yet
	closing bool

	open  map[string]string // Claude's request id -> our question id
	tools map[string]toolCall

	said    string // Claude's own words about an error
	errKind string
	resetAt int64
	result  *claudeResult
	usdSeen float64 // reported or paid before this run; below 0 when not known
}

type claudeResult struct {
	Subtype string   `json:"subtype"`
	IsError bool     `json:"is_error"`
	Result  string   `json:"result"`
	Errors  []string `json:"errors"`
	USD     float64  `json:"total_cost_usd"`
	Usage   struct {
		In       int64 `json:"input_tokens"`
		Made     int64 `json:"cache_creation_input_tokens"`
		Read     int64 `json:"cache_read_input_tokens"`
		Produced int64 `json:"output_tokens"`
	} `json:"usage"`
}

type claudeMsg struct {
	Type      string          `json:"type"`
	Subtype   string          `json:"subtype"`
	SessionID string          `json:"session_id"`
	UUID      string          `json:"uuid"`
	Parent    *string         `json:"parent_tool_use_id"`
	Error     string          `json:"error"`
	RequestID string          `json:"request_id"`
	Request   json.RawMessage `json:"request"`
	Message   struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Response struct {
		RequestID string `json:"request_id"`
		Response  struct {
			Text      string       `json:"text"`
			Effective claudeFenced `json:"effective"`
		} `json:"response"`
	} `json:"response"`
	RateLimit struct {
		Status   string `json:"status"`
		ResetsAt int64  `json:"resetsAt"`
	} `json:"rate_limit_info"`
}

type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
}

func (r *claudeRun) Send(text string) error {
	r.sendMu.Lock()
	defer r.sendMu.Unlock()
	if r.closing || !r.isLive() {
		return ErrNotLive
	}
	id := newUUID() // never one used before: Claude drops a message it thinks it has seen
	err := r.p.send(map[string]any{"type": "user", "uuid": id, "parent_tool_use_id": nil,
		"message": map[string]any{"role": "user", "content": plain(text)}})
	if err == nil {
		r.pending[id] = true
	}
	return err
}

func (r *claudeRun) Stop() {
	r.markStopped()
	r.p.send(map[string]any{"type": "control_request", "request_id": "stop", "request": map[string]any{"subtype": "interrupt", "cancel_queued": true}})
	r.p.closeWithin(2 * time.Second)
}

func (r *claudeRun) work() {
	hook := []map[string]any{{"hookCallbackIds": []string{"gate"}, "timeout": 60, "onFailure": "block"}}
	init := map[string]any{"subtype": "initialize", "hooks": map[string]any{"PreToolUse": hook}}
	if r.spec.System != "" {
		init["appendSystemPrompt"] = r.spec.System
	}
	go func() {
		r.p.send(map[string]any{"type": "control_request", "request_id": "init", "request": init})
		if r.fenced {
			r.p.send(map[string]any{"type": "control_request", "request_id": "settings", "request": map[string]any{"subtype": "get_settings"}})
		}
		if r.spec.Resume != "" {
			// A resumed conversation's running cost starts from what it had cost before.
			r.p.send(map[string]any{"type": "control_request", "request_id": "cost", "request": map[string]any{"subtype": "get_session_cost"}})
		}
		r.Send(r.spec.Prompt)
		for r.spec.Meter {
			time.Sleep(meterEvery)
			if !r.isLive() || r.p.send(map[string]any{"type": "control_request", "request_id": "cost-now", "request": map[string]any{"subtype": "get_session_cost"}}) != nil {
				return
			}
		}
	}()
	r.p.messages(r.line, func(first, _ []byte) {
		switch string(fields(first)["type"]) {
		case `"assistant"`, `"user"`, `"system"`, `"stream_event"`, `"control_response"`: // can be missed
		default:
			r.tooLong(r.p)
		}
	})
	r.end()
}

func (r *claudeRun) line(raw []byte) {
	var m claudeMsg
	if json.Unmarshal(raw, &m) != nil {
		return
	}
	switch m.Type {
	case "system":
		if m.Subtype == "init" {
			r.session(m.SessionID)
		}
	case "assistant":
		if m.Error != "" {
			r.errKind = m.Error
		}
		for _, b := range blocks(m.Message.Content) {
			switch b.Type {
			case "text":
				if m.Error != "" {
					r.said = b.Text
				} else if m.Parent == nil {
					r.text(b.Text)
				}
			case "tool_use":
				c := toolCall{b.Name, claudeAct(b.Name, b.Input, r.gate)}
				r.tools[b.ID] = c
				r.did(c, "started")
			}
		}
	case "user":
		r.sendMu.Lock()
		delete(r.pending, m.UUID)
		r.sendMu.Unlock()
		for _, b := range blocks(m.Message.Content) {
			if c, ok := r.tools[b.ToolUseID]; ok && b.Type == "tool_result" {
				delete(r.tools, b.ToolUseID)
				status := "ok"
				if b.IsError {
					status = "error"
				}
				r.did(c, status)
			}
		}
	case "rate_limit_event":
		if m.RateLimit.Status == "rejected" {
			r.errKind, r.resetAt = "rate_limit", m.RateLimit.ResetsAt
		}
	case "control_request":
		r.request(m)
	case "control_response":
		if m.Response.RequestID == "settings" {
			r.gate.fence(m.Response.Response.Effective.holds())
		}
		if m.Response.RequestID == "cost" || m.Response.RequestID == "cost-now" {
			if c := reCost.FindStringSubmatch(m.Response.Response.Text); c != nil {
				usd, _ := strconv.ParseFloat(c[1], 64)
				if m.Response.RequestID == "cost" {
					r.usdSeen = usd
				} else if r.usdSeen >= 0 && usd > r.usdSeen && r.result == nil {
					r.usage(0, 0, usd-r.usdSeen)
					r.usdSeen = usd
				}
			}
		}
	case "control_cancel_request":
		if id, ok := r.open[m.RequestID]; ok {
			r.forget(id)
			delete(r.open, m.RequestID)
		}
	case "result":
		var res claudeResult
		json.Unmarshal(raw, &res)
		r.result = &res
		u := res.Usage
		usd := 0.0
		if r.usdSeen >= 0 {
			usd = max(0, res.USD-r.usdSeen) // it is a running total
		}
		r.usage(u.In+u.Made+u.Read, u.Produced, usd)
		r.usdSeen = max(r.usdSeen, res.USD)
		r.sendMu.Lock()
		if len(r.pending) == 0 || res.IsError {
			r.closing = true
			go r.p.closeWithin(10 * time.Second)
		}
		r.sendMu.Unlock()
	}
}

func newUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// blocks reads a message's content, which is either plain text or a list.
func blocks(raw json.RawMessage) []block {
	var bs []block
	json.Unmarshal(raw, &bs)
	return bs
}

func (r *claudeRun) respond(id string, response any) {
	r.p.send(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": id, "response": response}})
}

func (r *claudeRun) request(m claudeMsg) {
	var q struct {
		Subtype  string          `json:"subtype"`
		ToolName string          `json:"tool_name"`
		Input    json.RawMessage `json:"input"` // the tool's input, or for a hook an object that holds it
	}
	json.Unmarshal(m.Request, &q)
	switch q.Subtype {
	case "hook_callback":
		var h struct {
			ToolName string          `json:"tool_name"`
			Input    json.RawMessage `json:"tool_input"`
		}
		json.Unmarshal(q.Input, &h)
		r.respond(m.RequestID, r.beforeTool(h.ToolName, h.Input))
	case "can_use_tool":
		if q.ToolName == "AskUserQuestion" && r.spec.Mode != "readonly" {
			r.claudeQuestions(m.RequestID, q.Input)
			return
		}
		id := r.permit(claudeAct(q.ToolName, q.Input, r.gate), func(ok bool, why string) {
			if ok {
				r.respond(m.RequestID, map[string]any{"behavior": "allow", "updatedInput": q.Input})
			} else {
				r.respond(m.RequestID, map[string]any{"behavior": "deny", "message": why})
			}
		})
		if id != "" {
			r.open[m.RequestID] = id
		}
	default:
		r.p.send(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "error", "request_id": m.RequestID, "error": "not supported"}})
	}
}

// beforeTool answers the hook: refuse what is off limits, make sure what is dangerous is asked about, and leave
// the rest to Claude's own permission mode.
func (r *claudeRun) beforeTool(tool string, input json.RawMessage) any {
	say := func(decision, why string) any {
		return map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "PreToolUse", "permissionDecision": decision, "permissionDecisionReason": why}}
	}
	a := claudeAct(tool, input, r.gate)
	if a.kind == "other" && r.spec.Mode != "readonly" {
		return map[string]any{}
	}
	v, why := r.gate.judge(a)
	switch {
	case v == deny:
		return say("deny", why)
	case v == allow:
		return say("allow", "")
	case a.kind == "read" && claudeOwn(r.gate, a):
		return map[string]any{}
	case r.gate.danger(a) || a.kind == "read":
		return say("ask", "This needs a person's answer.")
	}
	return map[string]any{}
}

// claudeOwn: Claude keeps long tool output and its skills in its own folders and reads them back.
func claudeOwn(g *gate, a act) bool {
	conf := os.Getenv("CLAUDE_CONFIG_DIR")
	if conf == "" {
		conf = homeFile(".claude")
	}
	own := []string{filepath.Join(conf, "projects"), filepath.Join(conf, "skills"), filepath.Join(conf, "plugins")}
	for _, p := range g.resolved(a) {
		ok := false
		for _, o := range own {
			ok = ok || within(p, resolve(o, ""))
		}
		if tmp := filepath.Join(resolve(os.TempDir(), ""), "claude"); strings.HasPrefix(p, tmp) {
			ok = true
		}
		if !ok {
			return false
		}
	}
	return true
}

// claudeAct says what a tool call would do.
func claudeAct(tool string, input json.RawMessage, g *gate) act {
	var in struct {
		Command  string `json:"command"`
		Says     string `json:"description"`
		File     string `json:"file_path"`
		Notebook string `json:"notebook_path"`
		Path     string `json:"path"`
		Pattern  string `json:"pattern"`
		Old      string `json:"old_string"`
		New      string `json:"new_string"`
		Content  string `json:"content"`
		Source   string `json:"new_source"`
		URL      string `json:"url"`
		Query    string `json:"query"`
		Glob     string `json:"glob"`
		Type     string `json:"type"`
		Output   string `json:"output_mode"`
		Leaves   bool   `json:"dangerouslyDisableSandbox"`
	}
	json.Unmarshal(input, &in)
	switch tool {
	case "Bash", "PowerShell":
		return act{kind: "command", command: in.Command, detail: in.Command, leaves: in.Leaves, says: in.Says}
	case "Write", "Edit", "MultiEdit", "NotebookEdit":
		p := in.File + in.Notebook
		return act{kind: "edit", paths: []string{p}, detail: g.short(p) + change(in.Old, in.New+in.Content+in.Source)}
	case "Read", "Glob", "Grep", "LS", "NotebookRead":
		p := in.File + in.Notebook + in.Path
		if p == "" {
			p = "."
		}
		a := act{kind: "read", paths: []string{p}, detail: g.short(p)}
		if tool == "Glob" && (filepath.IsAbs(in.Pattern) || strings.Contains(in.Pattern, "..")) {
			base, _, _ := strings.Cut(in.Pattern, "*")
			a.paths = append(a.paths, base)
		}
		if tool == "Grep" && in.Output == "content" { // the others only name files
			a.searches = in.Glob == "" && in.Type == ""
			if newReading(g, "").secret(in.Glob) {
				a.paths = append(a.paths, ".env")
			}
		}
		if in.Pattern != "" {
			a.detail += "  (looking for " + in.Pattern + ")"
		}
		return a
	case "WebFetch":
		return act{kind: "fetch", detail: in.URL}
	case "WebSearch":
		return act{kind: "fetch", detail: "Search the web for: " + in.Query}
	}
	if in.Command != "" {
		return act{kind: "command", command: in.Command, detail: in.Command, leaves: in.Leaves, says: in.Says}
	}
	return act{kind: "other", detail: tool + " " + string(input)}
}

func (g *gate) short(p string) string {
	if rel, err := filepath.Rel(g.dir, resolve(p, g.dir)); err == nil && g.inside(resolve(p, g.dir)) {
		return rel
	}
	return p
}

// change shows what an edit takes out and puts in.
func change(old, new string) string {
	var b strings.Builder
	for _, part := range []struct{ mark, text string }{{"- ", old}, {"+ ", new}} {
		if part.text != "" {
			for _, l := range strings.Split(strings.TrimRight(part.text, "\n"), "\n") {
				b.WriteString("\n" + part.mark + l)
			}
		}
	}
	return b.String()
}

// claudeQuestions passes on Claude's own questions.
func (r *claudeRun) claudeQuestions(req string, input json.RawMessage) {
	var in map[string]any
	var qs struct {
		Questions []struct {
			Question string `json:"question"`
			Header   string `json:"header"`
			Options  []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
			} `json:"options"`
		} `json:"questions"`
	}
	json.Unmarshal(input, &in)
	json.Unmarshal(input, &qs)
	var list []question
	for _, q := range qs.Questions {
		one := question{key: q.Question, title: q.Header, text: q.Question}
		for _, o := range q.Options {
			one.add(o.Label, o.Description)
		}
		list = append(list, one)
	}
	r.questions(list, func(answers map[string]string) {
		in["answers"] = answers
		r.respond(req, map[string]any{"behavior": "allow", "updatedInput": in})
	})
}

func (r *claudeRun) end() {
	res := r.result
	if res != nil && !res.IsError && res.Subtype == "success" {
		r.finish(core.AgentResult{OK: true, Summary: res.Result})
		return
	}
	said := r.said
	if res != nil {
		said = strings.TrimSpace(said + "\n" + res.Result + "\n" + strings.Join(res.Errors, "\n"))
	}
	if said == "" {
		said = r.p.errs.String()
	}
	switch r.errKind {
	case "authentication_failed", "oauth_org_not_allowed", "cloud_credential_error":
		r.finish(claudeBrand.signedOut(said))
	case "rate_limit", "billing_error":
		when := ""
		if r.resetAt > 0 {
			when = "it resets " + time.Unix(r.resetAt, 0).Format("Mon 15:04")
		}
		r.finish(claudeBrand.limit(when))
	default:
		r.finish(claudeBrand.failure(said))
	}
}
