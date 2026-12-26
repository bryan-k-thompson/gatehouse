// Package agent starts coding agents of any brand and speaks to each in its own machine-readable way,
// so the rest of Gatehouse sees one kind of run: text, tools, questions, cost, result.
package agent

import (
	"errors"
	"fmt"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"unicode"

	"gatehouse/internal/core"
)

// ErrNotLive is returned by Send and Answer when the run has ended.
var ErrNotLive = errors.New("the agent has already finished")

// All returns every agent Gatehouse knows, by name.
func All() map[string]core.Agent {
	return map[string]core.Agent{
		"claude":  claude{},
		"codex":   codex{},
		"gemini":  acp{gemini},
		"grok":    acp{grok},
		"command": command{},
		"demo":    demo{},
	}
}

// brand is what the messages and the first look at the machine need to know about a tool.
type brand struct {
	name, label, bin    string
	install, installWin string // one command each
	login               string
	usage               string // how a person sees when their limit resets
	keep                *regexp.Regexp
}

func (b brand) installCmd() string {
	if runtime.GOOS == "windows" && b.installWin != "" {
		return b.installWin
	}
	return b.install
}

func (b brand) missing() core.AgentResult {
	return core.AgentResult{Kind: "missing", Err: fmt.Sprintf("%s is not installed on this machine. Install it with: %s", b.label, b.installCmd())}
}

func (b brand) signedOut(said string) core.AgentResult {
	if said = clip(firstLine(said), 200); said != "" {
		said = ` It said: "` + said + `".`
	}
	return core.AgentResult{Kind: "signed_out", Err: fmt.Sprintf("%s is not signed in on this machine.%s Sign in with: %s", b.label, said, b.login)}
}

func (b brand) limit(detail string) core.AgentResult {
	msg := b.label + " has used up its limit"
	if detail != "" {
		msg += " (" + detail + ")"
	}
	return core.AgentResult{Kind: "limit", Err: msg + ". Try again when it resets, or give the task to another agent. To see when that is: " + b.usage}
}

func (b brand) crashed(detail string) core.AgentResult {
	msg := b.label + " stopped unexpectedly."
	if detail = strings.TrimSpace(detail); detail != "" {
		msg += " It said: " + clip(detail, 600)
	}
	return core.AgentResult{Kind: "crashed", Err: msg + " Press Retry to carry on. If it happens again, update it with: " + b.installCmd()}
}

func (b brand) lostSession() core.AgentResult {
	return core.AgentResult{Kind: "crashed", Err: b.label + " no longer has the earlier conversation, so it cannot carry on from there. Start the task again."}
}

var (
	reSignedOut = regexp.MustCompile(`(?i)not logged in|not signed in|please run /login|unauthori[sz]ed|invalid api key|api key is missing|api key not valid|authentication required|authentication_error|sign in again|token.{0,20}expired|\b401\b`)
	reLimit     = regexp.MustCompile(`(?i)usage limit|rate.?limit|quota|out of credits|credit balance|insufficient.{0,12}(credit|balance|funds)|resource_exhausted|spend limit|billing|hit your limit|\b(402|429)\b`)
	reNoSession = regexp.MustCompile(`(?i)no conversation found|session not found|no rollout found|thread not found|unknown session|session .{0,60}(does not exist|not found)|error resuming session|invalid session identifier`)
)

// failure turns whatever a tool said into the message a person sees.
func (b brand) failure(said string) core.AgentResult {
	switch {
	case reNoSession.MatchString(said):
		return b.lostSession()
	case reSignedOut.MatchString(said):
		return b.signedOut(said)
	case reLimit.MatchString(said):
		return b.limit(clip(firstLine(said), 200))
	}
	return b.crashed(said)
}

// ---- What every run shares ----

type base struct {
	spec   core.AgentSpec
	gate   *gate
	events chan core.AgentEvent

	mu      sync.Mutex
	asks    map[string]func(core.Answer)
	nextAsk int
	live    bool
	stopped bool
	last    string // the agent's latest whole message
	buf     strings.Builder
	goesOn  bool   // part of the message in buf has been handed on already
	broken  string // why the run could not go on
	res     core.AgentResult

	emitMu sync.RWMutex
	shut   bool
}

func newBase(s core.AgentSpec) *base {
	return &base{spec: s, gate: newGate(s), events: make(chan core.AgentEvent, 64), asks: map[string]func(core.Answer){}, live: true}
}

func (b *base) Events() <-chan core.AgentEvent { return b.events }
func (b *base) Result() core.AgentResult       { b.mu.Lock(); defer b.mu.Unlock(); return b.res }

func (b *base) Answer(id string, a core.Answer) error {
	b.mu.Lock()
	reply, ok := b.asks[id]
	delete(b.asks, id)
	b.mu.Unlock()
	if !ok {
		return ErrNotLive
	}
	reply(a)
	return nil
}

// emit hands an event to whoever reads Events; after the run has ended it does nothing.
func (b *base) emit(e core.AgentEvent) {
	b.emitMu.RLock()
	defer b.emitMu.RUnlock()
	if !b.shut {
		b.events <- e
	}
}

func (b *base) isLive() bool    { b.mu.Lock(); defer b.mu.Unlock(); return b.live }
func (b *base) isStopped() bool { b.mu.Lock(); defer b.mu.Unlock(); return b.stopped }

func (b *base) text(t string) {
	b.flush()
	b.say(strings.TrimSpace(t))
}

func (b *base) say(t string) {
	if t == "" {
		return
	}
	t = b.short(t)
	b.mu.Lock()
	b.last = t
	b.mu.Unlock()
	b.emit(core.AgentEvent{Text: t})
}

// chunk gathers streamed pieces; flush sends them as one message. A message that grows too long comes in several.
func (b *base) chunk(t string) {
	b.mu.Lock()
	b.buf.WriteString(t)
	var parts []string
	if b.buf.Len() > pieceLimit {
		rest := b.buf.String()
		b.buf.Reset()
		for len(rest) > pieceLimit {
			var part string
			end := len(rest)
			part, rest = piece(rest)
			parts = append(parts, part)
			b.goOn(part, end-len(rest) > len(part))
		}
		b.buf.WriteString(rest)
	}
	b.mu.Unlock()
	for _, p := range parts {
		b.emit(core.AgentEvent{Text: p})
	}
}

// goOn adds a part to the latest message. The caller holds mu.
func (b *base) goOn(part string, line bool) {
	if !b.goesOn {
		b.last, b.goesOn = "", true
	}
	if line {
		part += "\n"
	}
	if b.spec.Mode == "readonly" || len(b.last) <= textLimit {
		b.last = b.short(strings.TrimPrefix(b.last, cutNote+"\n") + part)
	}
}

func (b *base) flush() {
	b.mu.Lock()
	t := b.buf.String()
	b.buf.Reset()
	if b.goesOn {
		t = strings.TrimRightFunc(t, unicode.IsSpace)
		b.goOn(t, false)
		b.last, b.goesOn = strings.TrimSpace(b.last), false
		b.mu.Unlock()
		if t != "" {
			b.emit(core.AgentEvent{Text: t})
		}
		return
	}
	b.mu.Unlock()
	b.say(strings.TrimSpace(t))
}

func (b *base) tool(name, summary, status string) {
	b.flush()
	b.emit(core.AgentEvent{Tool: &core.ToolData{Name: clip(head(name, 1000), 100), Summary: clip(firstLine(visible(head(strings.TrimSpace(summary), 2000))), 200), Status: clip(head(status, 1000), 20)}})
}

func (b *base) usage(in, out int64, usd float64) {
	if in > 0 || out > 0 || usd > 0 {
		b.emit(core.AgentEvent{Usage: &core.UsageData{InputTokens: in, OutputTokens: out, USD: usd}})
	}
}

func (b *base) session(id string) {
	if id != "" && len(id) < 1000 {
		b.emit(core.AgentEvent{Session: id})
	}
}

// ask puts a question to a person and calls reply with the answer. The id is unique within the run.
func (b *base) ask(q core.Ask, reply func(core.Answer)) (id string) {
	b.flush()
	q = showable(q)
	b.mu.Lock()
	b.nextAsk++
	id = fmt.Sprintf("q%d", b.nextAsk)
	b.asks[id] = reply
	b.mu.Unlock()
	q.ID = id
	b.emit(core.AgentEvent{Ask: &q})
	return id
}

// permit decides an act by the rules, or asks a person. reply gets the decision and any words for the agent.
func (b *base) permit(a act, reply func(ok bool, why string)) (id string) {
	switch v, why := b.gate.judge(a); v {
	case allow:
		b.gate.ran(a)
		reply(true, "")
	case deny:
		b.tool("blocked", "Blocked: "+a.detail, "error")
		reply(false, why)
	default:
		detail := a.detail
		if a.cwd != "" && resolve(a.cwd, b.gate.dir) != b.gate.dir {
			detail += "\n(in the folder " + b.gate.short(a.cwd) + ")"
		}
		if b.gate.sweepsRead(a) || a.kind == "command" && b.gate.sweeps(a.command, a.cwd) {
			detail += "\n(this search also goes through files that look like they hold secrets)"
		}
		q := core.Ask{Kind: "permission", Title: a.title(), Detail: detail, Danger: b.gate.danger(a), Choices: []string{"allow", "allow_always", "deny"}}
		if q.Danger {
			a.says = "" // nothing it says about itself may take the edge off
		}
		q.Says = a.says
		if s := a.short(); s != firstLine(a.detail) {
			q.Short = s
		}
		return b.ask(q, func(ans core.Answer) {
			switch ans.Choice {
			case "allow_always":
				b.gate.remember(a)
				b.gate.ran(a)
				reply(true, "")
			case "allow":
				b.gate.ran(a)
				reply(true, "")
			default:
				why := "The person said no."
				if ans.Text != "" {
					why += " They wrote: " + ans.Text
				}
				reply(false, why)
			}
		})
	}
	return ""
}

// question is one real question from an agent, not a permission.
type question struct {
	key, title, text string
	choices          []string
}

func (q *question) add(label, description string) {
	q.choices = append(q.choices, label)
	if description != "" {
		q.text += "\n- " + label + ": " + description
	}
}

// questions asks a list one at a time, then hands over all the answers.
func (b *base) questions(qs []question, done func(map[string]string)) {
	answers := map[string]string{}
	var next func(i int)
	next = func(i int) {
		if i == len(qs) {
			done(answers)
			return
		}
		q := qs[i]
		if q.title == "" {
			q.title = "A question"
		}
		b.ask(core.Ask{Kind: "question", Title: q.title, Detail: q.text, Choices: q.choices}, func(a core.Answer) {
			answers[q.key] = a.Choice
			if a.Text != "" {
				answers[q.key] = a.Text
			}
			go next(i + 1)
		})
	}
	next(0)
}

func (b *base) forget(id string) { b.mu.Lock(); delete(b.asks, id); b.mu.Unlock() }

// finish records the result and closes Events. Call it once, after the process has ended.
func (b *base) finish(r core.AgentResult) {
	b.flush()
	b.mu.Lock()
	b.live = false
	b.asks = map[string]func(core.Answer){}
	if b.stopped && !r.OK {
		r = core.AgentResult{Kind: "stopped", Err: "Stopped before it finished. Press Retry to carry on."}
	} else if b.broken != "" {
		r = core.AgentResult{Kind: "crashed", Err: b.broken}
	}
	if r.Summary == "" {
		r.Summary = b.last
	}
	r.Summary = b.short(r.Summary)
	b.res = r
	b.mu.Unlock()
	b.emitMu.Lock()
	b.shut = true
	close(b.events)
	b.emitMu.Unlock()
}

// ended is the run of an agent that could not start; its result says why.
func ended(s core.AgentSpec, r core.AgentResult) core.AgentRun {
	b := newBase(s)
	b.finish(r)
	return &idle{b}
}

type idle struct{ *base }

func (idle) Send(string) error { return ErrNotLive }
func (idle) Stop()             {}

// ---- Small text helpers ----

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}

// visible spells out characters that could hide what a command really does: terminal codes, and marks that
// reverse or hide text.
func visible(s string) string {
	var out strings.Builder
	for _, r := range s {
		switch {
		case r == '\n' || r == '\t':
			out.WriteRune(r)
		case r < 32 || r >= 0x7f && r < 0xa0 || r == 0xad || r >= 0x200b && r <= 0x200f || r >= 0x2028 && r <= 0x202e || r >= 0x2060 && r <= 0x206f || r == 0xfeff || r >= 0xe0000 && r < 0xe1000:
			fmt.Fprintf(&out, "\\u%04x", r)
		default:
			out.WriteRune(r)
		}
	}
	return out.String()
}

// plain stops a request that begins with / or $ from being taken as one of the tool's own commands.
func plain(prompt string) string {
	if t := strings.TrimSpace(prompt); strings.HasPrefix(t, "/") || strings.HasPrefix(t, "$") {
		return "The request:\n" + prompt
	}
	return prompt
}

var reArg = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@\[\]-]*$`)

// checkNames refuses a model or session name that could be read as something else on a command line.
func checkNames(s core.AgentSpec) error {
	for what, v := range map[string]string{"model": s.Model, "session": s.Resume} {
		if v != "" && !reArg.MatchString(v) {
			return fmt.Errorf("the %s name %q has characters that are not allowed", what, clip(v, 60))
		}
	}
	return nil
}
