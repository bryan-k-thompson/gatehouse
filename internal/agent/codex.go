package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"gatehouse/internal/core"
)

// codex speaks to `codex app-server`. Codex keeps its commands inside its own sandbox and asks before one leaves it.
type codex struct{}

var codexBrand = brand{
	name: "codex", label: "Codex", bin: "codex",
	install: "npm install -g @openai/codex",
	login:   "codex login",
	usage:   "codex (then type /status)",
	keep:    regexp.MustCompile(`^(OPENAI_.*|CODEX_(HOME|API_KEY|ACCESS_TOKEN))$`),
}

func (codex) Info(ctx context.Context) core.AgentInfo {
	in := codexBrand.look(ctx, func(ctx context.Context, bin string) bool {
		_, err := quick(ctx, bin, codexBrand.keep, "login", "status")
		return err == nil
	})
	if in.Installed {
		in.Sandboxed, in.SandboxFix = codexFence(ctx, findBin(codexBrand.bin))
	}
	return in
}

func (codex) Start(ctx context.Context, s core.AgentSpec) (core.AgentRun, error) {
	if err := checkNames(s); err != nil {
		return nil, err
	}
	bin := findBin(codexBrand.bin)
	if bin == "" {
		return ended(s, codexBrand.missing()), nil
	}
	p, err := startProc(s, bin, []string{"app-server"}, codexBrand.keep)
	if err != nil {
		return nil, fmt.Errorf("could not start Codex: %w", err)
	}
	fenced := false
	if s.Mode == "auto" {
		fenced, _ = codexFence(ctx, bin)
	}
	r := &codexRun{fenced: fenced, base: newBase(s), rpc: newRPC(p, false), items: map[string]toolCall{}, open: map[string]string{}, seen: map[string]codexTokens{}, done: make(chan codexTurn, 8)}
	r.onNotify, r.onAsk, r.onTooLong = r.notice, r.request, func() { r.tooLong(p) }
	go stopWith(ctx, p, r.Stop)
	go r.read()
	go r.work()
	return r, nil
}

type codexRun struct {
	*base
	*rpc
	fenced bool // its sandbox works here
	more   queue
	done   chan codexTurn

	turnMu       sync.Mutex
	thread, turn string

	items map[string]toolCall
	open  map[string]string      // Codex's request id -> our question id
	seen  map[string]codexTokens // what each conversation, ours and its helpers', has used
	why   codexError             // the latest error it reported
}

type codexTokens struct {
	In  int64 `json:"inputTokens"`
	Out int64 `json:"outputTokens"`
}

type codexError struct {
	Message string          `json:"message"`
	Info    json.RawMessage `json:"codexErrorInfo"`
}

type codexTurn struct {
	ID     string      `json:"id"`
	Status string      `json:"status"`
	Error  *codexError `json:"error"`
}

func textInput(t string) []map[string]any {
	return []map[string]any{{"type": "text", "text": t, "text_elements": []any{}}}
}

func (r *codexRun) Send(text string) error {
	r.turnMu.Lock()
	thread, turn := r.thread, r.turn
	r.turnMu.Unlock()
	if turn != "" {
		steer := map[string]any{"threadId": thread, "expectedTurnId": turn, "input": textInput(text)}
		if err := r.call("turn/steer", steer, nil, 5*time.Second); err == nil || err == errSlow {
			return nil
		}
	}
	return r.more.add(text) // between turns: it becomes the next one
}

func (r *codexRun) Stop() {
	r.markStopped()
	r.more.close()
	r.turnMu.Lock()
	thread, turn := r.thread, r.turn
	r.turnMu.Unlock()
	if turn != "" {
		go r.call("turn/interrupt", map[string]any{"threadId": thread, "turnId": turn}, nil, time.Second)
		time.Sleep(300 * time.Millisecond)
	}
	r.p.closeWithin(time.Second)
}

func (r *codexRun) work() {
	res := r.talk()
	r.more.close()
	r.p.closeWithin(3 * time.Second)
	<-r.over
	r.finish(res)
}

// threadParams sets who may do what. A named profile is used so that Gatehouse's own files stay unreadable even to
// commands Codex runs without asking.
func (r *codexRun) threadParams() map[string]any {
	files := map[string]any{":root": "read"}
	policy := "untrusted" // everything but plain reading asks
	switch {
	case r.spec.Mode == "readonly":
		policy = "never"
	case r.fenced:
		// Free inside the sandbox, and every question is about leaving it. When everything asks instead, Codex does not
		// say which questions those are, so none could be answered without a person.
		policy = "on-request"
	}
	// Codex reads files without asking, so those that look like secrets are closed. To open one it has to ask to leave
	// its sandbox. The patterns are for files that come later.
	here := map[string]any{".": "read", "**/.env": "deny", "**/.env.local": "deny", "**/.env.production": "deny", "**/id_rsa": "deny", "**/id_ed25519": "deny"}
	for _, f := range r.gate.secretsIn(r.gate.dir) {
		files[f] = "deny"
	}
	if r.spec.Mode != "readonly" {
		here["."] = "write"
		files[":tmpdir"] = "write"
	}
	files[":workspace_roots"] = here
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		home = homeFile(".codex")
	}
	// Never leave this list empty: with nothing closed, a rule the person once saved ("always allow git push") lets
	// Codex run that command outside its sandbox without a question. With something closed it stays inside.
	for _, d := range append(append(secretPlaces(), filepath.Join(resolve(home, ""), "auth.json")), r.gate.denied...) {
		files[d] = "deny"
	}
	p := map[string]any{
		"cwd": r.spec.Dir, "approvalPolicy": policy,
		"approvalsReviewer": "user", // otherwise another AI may answer in the person's place
		"config": map[string]any{
			"default_permissions": "gatehouse",
			"permissions":         map[string]any{"gatehouse": map[string]any{"filesystem": files, "network": map[string]any{"enabled": false}}},
		},
	}
	if r.spec.Model != "" {
		p["model"] = r.spec.Model
	}
	if r.spec.System != "" {
		p["developerInstructions"] = r.spec.System
	}
	return p
}

func (r *codexRun) talk() core.AgentResult {
	fail := func(err error) core.AgentResult {
		said := err.Error()
		if err == errEnded || err == errSlow {
			said = r.p.errs.String()
		}
		return codexBrand.failure(said)
	}
	hello := map[string]any{"clientInfo": map[string]any{"name": "gatehouse", "title": "Gatehouse", "version": "1"}, "capabilities": nil}
	if err := r.call("initialize", hello, nil, 30*time.Second); err != nil {
		return fail(err)
	}
	r.notify("initialized", nil)
	var acc struct {
		Account json.RawMessage `json:"account"`
		Needed  bool            `json:"requiresOpenaiAuth"`
	}
	if err := r.call("account/read", map[string]any{}, &acc, 30*time.Second); err != nil {
		return fail(err)
	}
	if acc.Needed && (len(acc.Account) == 0 || string(acc.Account) == "null") {
		return codexBrand.signedOut("")
	}
	params, method := r.threadParams(), "thread/start"
	if r.spec.Resume != "" {
		params["threadId"], method = r.spec.Resume, "thread/resume"
	}
	var th struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := r.call(method, params, &th, time.Minute); err != nil {
		return fail(err)
	}
	r.turnMu.Lock()
	r.thread = th.Thread.ID
	r.turnMu.Unlock()
	r.session(th.Thread.ID)

	for texts := []string{r.spec.Prompt}; len(texts) > 0; texts = r.more.take() {
		var started struct {
			Turn codexTurn `json:"turn"`
		}
		turn := map[string]any{"threadId": th.Thread.ID, "input": textInput(plain(strings.Join(texts, "\n\n")))}
		if len(r.spec.Shape) > 0 {
			turn["outputSchema"] = r.spec.Shape
		}
		if err := r.call("turn/start", turn, &started, time.Minute); err != nil {
			return fail(err)
		}
		select {
		case t := <-r.done:
			if t.Status != "completed" {
				if t.Error == nil {
					t.Error = &r.why
				}
				return codexFailure(*t.Error)
			}
		case <-r.over:
			return fail(errEnded)
		}
	}
	return core.AgentResult{OK: true}
}

func codexFailure(e codexError) core.AgentResult {
	switch info := string(e.Info); {
	case strings.Contains(info, "unauthorized"):
		return codexBrand.signedOut(e.Message)
	case strings.Contains(info, "LimitExceeded") || strings.Contains(info, "sessionBudgetExceeded"):
		return codexBrand.limit(firstLine(e.Message))
	}
	return codexBrand.failure(e.Message)
}

func (r *codexRun) turnID() string { r.turnMu.Lock(); defer r.turnMu.Unlock(); return r.turn }

func (r *codexRun) setTurn(id string) { r.turnMu.Lock(); r.turn = id; r.turnMu.Unlock() }

type codexItem struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	Text    string `json:"text"`
	Command string `json:"command"`
	Cwd     string `json:"cwd"`
	Status  string `json:"status"`
	Server  string `json:"server"`
	Tool    string `json:"tool"`
	Query   string `json:"query"`
	Changes []struct {
		Path string `json:"path"`
		Diff string `json:"diff"`
		Kind struct {
			Type string `json:"type"`
			Move string `json:"move_path"`
		} `json:"kind"`
	} `json:"changes"`
}

func (r *codexRun) act(it codexItem) (toolCall, bool) {
	switch it.Type {
	case "commandExecution":
		return toolCall{"command", act{kind: "command", command: it.Command, cwd: it.Cwd, detail: unwrap(it.Command)}}, true
	case "fileChange":
		a := act{kind: "edit"}
		for _, c := range it.Changes {
			a.paths = append(a.paths, c.Path, c.Kind.Move)
			line := r.gate.short(c.Path)
			if c.Kind.Type == "delete" {
				line += " (deleted)"
			}
			if c.Kind.Move != "" {
				line += " moved to " + r.gate.short(c.Kind.Move)
			}
			a.detail += line + "\n" + c.Diff + "\n"
		}
		a.detail = strings.TrimSpace(a.detail)
		return toolCall{"edit", a}, true
	case "mcpToolCall":
		return toolCall{it.Server + "." + it.Tool, act{kind: "other"}}, true
	case "webSearch":
		return toolCall{"search", act{kind: "fetch", detail: "a web search for: " + it.Query}}, true
	}
	return toolCall{}, false
}

func (r *codexRun) notice(method string, params json.RawMessage) {
	var m struct {
		Thread string     `json:"threadId"`
		Item   codexItem  `json:"item"`
		Turn   codexTurn  `json:"turn"`
		Error  codexError `json:"error"`
		Usage  struct {
			Total codexTokens `json:"total"`
			Last  codexTokens `json:"last"`
		} `json:"tokenUsage"`
		RequestID json.RawMessage `json:"requestId"`
	}
	json.Unmarshal(params, &m)
	r.turnMu.Lock()
	ours := m.Thread == "" || r.thread == "" || m.Thread == r.thread
	r.turnMu.Unlock()
	// Codex can start helpers, whose conversations come in the same stream. What they do is shown and counted, but only
	// our own conversation says when the work is over and what the answer is.
	if !ours && (method == "turn/started" || method == "turn/completed" || method == "error" || m.Item.Type == "agentMessage") {
		return
	}
	switch method {
	case "turn/started":
		r.setTurn(m.Turn.ID)
	case "item/started":
		if c, ok := r.act(m.Item); ok {
			r.items[m.Item.ID] = c
			r.did(c, "started")
		}
	case "item/completed":
		if m.Item.Type == "agentMessage" {
			r.text(m.Item.Text)
		} else if c, ok := r.act(m.Item); ok {
			status := "ok"
			if m.Item.Status == "failed" || m.Item.Status == "declined" {
				status = "error"
			}
			delete(r.items, m.Item.ID)
			r.did(c, status)
		}
	case "thread/tokenUsage/updated":
		t := m.Usage.Total
		seen, ok := r.seen[m.Thread]
		if !ok { // a resumed thread's total starts from what it had used before
			seen = codexTokens{t.In - m.Usage.Last.In, t.Out - m.Usage.Last.Out}
		}
		if r.turnID() != "" { // outside a turn it only repeats what was used before
			r.usage(max(0, t.In-seen.In), max(0, t.Out-seen.Out), 0)
		}
		r.seen[m.Thread] = t
	case "error":
		r.why = m.Error
	case "serverRequest/resolved":
		r.forget(r.open[string(m.RequestID)])
	case "turn/completed":
		r.setTurn("")
		r.done <- m.Turn
	}
}

func (r *codexRun) request(id json.RawMessage, method string, params json.RawMessage) {
	var m struct {
		ItemID      string          `json:"itemId"`
		Command     string          `json:"command"`
		Cwd         string          `json:"cwd"`
		Reason      string          `json:"reason"`
		GrantRoot   string          `json:"grantRoot"`
		Permissions json.RawMessage `json:"permissions"`
		Network     *struct {
			Host string `json:"host"`
		} `json:"networkApprovalContext"`
		Questions []struct {
			ID       string `json:"id"`
			Header   string `json:"header"`
			Question string `json:"question"`
			Options  []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
			} `json:"options"`
		} `json:"questions"`
	}
	json.Unmarshal(params, &m)
	decide := func(ok bool, _ string) {
		if ok {
			r.reply(id, map[string]any{"decision": "accept"})
		} else {
			r.reply(id, map[string]any{"decision": "decline"})
		}
	}
	var q string
	switch method {
	case "item/commandExecution/requestApproval":
		a := act{kind: "command", command: m.Command, cwd: m.Cwd, detail: unwrap(m.Command)}
		if m.Network != nil {
			a = act{kind: "fetch", detail: m.Network.Host}
			if m.Command != "" {
				a.detail += "\nasked for by: " + m.Command
			}
		} else if r.fenced || m.Reason != "" {
			a.leaves = true // this one would run outside its sandbox
			if m.Reason != "" {
				a.detail += "\nCodex says: " + m.Reason
			}
		}
		q = r.permit(a, decide)
	case "item/fileChange/requestApproval":
		a := r.items[m.ItemID].act
		a.kind = "edit"
		if m.GrantRoot != "" {
			a.paths = append(a.paths, filepath.Clean(m.GrantRoot))
			a.detail += "\nand to write anywhere in " + m.GrantRoot
		}
		q = r.permit(a, decide)
	case "item/permissions/requestApproval":
		q = r.permit(act{kind: "other", detail: strings.TrimSpace(m.Reason + "\n" + string(m.Permissions))}, func(ok bool, _ string) {
			if ok {
				r.reply(id, map[string]any{"permissions": m.Permissions, "scope": "turn"})
			} else {
				r.reply(id, map[string]any{"permissions": map[string]any{}, "scope": "turn"})
			}
		})
	case "item/tool/requestUserInput":
		var qs []question
		for _, x := range m.Questions {
			one := question{key: x.ID, title: x.Header, text: x.Question}
			for _, o := range x.Options {
				one.add(o.Label, o.Description)
			}
			qs = append(qs, one)
		}
		r.questions(qs, func(answers map[string]string) {
			out := map[string]any{}
			for k, v := range answers {
				out[k] = map[string]any{"answers": []string{v}}
			}
			r.reply(id, map[string]any{"answers": out})
		})
	case "mcpServer/elicitation/request":
		r.reply(id, map[string]any{"action": "decline", "content": nil, "_meta": nil})
	default:
		r.refuse(id)
	}
	if q != "" {
		r.open[string(id)] = q
	}
}
