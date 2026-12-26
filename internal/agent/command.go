package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode"

	"gatehouse/internal/core"
)

// command runs any program as an agent: one JSON line with the request on its input, plain text and a few
// kinds of JSON line on its output. DESIGN.md, "Settled details", has the exact form. The program is named only
// by the machine it runs on.
type command struct{}

const commandVar = "GATEHOUSE_COMMAND_AGENT"

func commandWords() []string {
	var out []string
	var cur strings.Builder
	var quote rune
	started := false
	for _, r := range os.Getenv(commandVar) {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote == 0 && (r == '"' || r == '\''):
			quote, started = r, true
		case quote == 0 && unicode.IsSpace(r):
			if started {
				out = append(out, cur.String())
				cur.Reset()
				started = false
			}
		default:
			cur.WriteRune(r)
			started = true
		}
	}
	if started {
		out = append(out, cur.String())
	}
	return out
}

func (command) Info(context.Context) core.AgentInfo {
	in := core.AgentInfo{Name: "command", Label: "Your own program"}
	w := commandWords()
	if len(w) > 0 && findBin(w[0]) != "" {
		in.Installed, in.SignedIn = true, true
		return in
	}
	in.Fix = "export " + commandVar + `="your-program --its-options"`
	if os.PathSeparator == '\\' {
		in.Fix = "setx " + commandVar + ` "your-program --its-options"`
	}
	return in
}

func (c command) Start(ctx context.Context, s core.AgentSpec) (core.AgentRun, error) {
	w := commandWords()
	if len(w) == 0 {
		return ended(s, core.AgentResult{Kind: "missing", Err: "No program is set as your own agent on this machine. Set one, then start Gatehouse again: " + c.Info(ctx).Fix}), nil
	}
	bin := findBin(w[0])
	if bin == "" {
		return ended(s, core.AgentResult{Kind: "missing", Err: "The program " + w[0] + " named in " + commandVar + " is not on this machine. Set the right one, then start Gatehouse again: " + c.Info(ctx).Fix}), nil
	}
	p, err := startProc(s, bin, w[1:], nil)
	if err != nil {
		return nil, fmt.Errorf("could not start %s: %w", w[0], err)
	}
	r := &commandRun{base: newBase(s), p: p, name: w[0]}
	go stopWith(ctx, p, r.Stop)
	go r.work()
	return r, nil
}

// stopWith stops the run when ctx ends first.
func stopWith(ctx context.Context, p *proc, stop func()) {
	select {
	case <-ctx.Done():
		stop()
	case <-p.exited:
	}
}

type commandRun struct {
	*base
	p    *proc
	name string
}

func (r *commandRun) Send(text string) error { return ErrNotLive } // the form has no message while it works

func (r *commandRun) Stop() {
	r.markStopped()
	r.p.closeWithin(0)
}

func (b *base) markStopped() { b.mu.Lock(); b.stopped = true; b.mu.Unlock() }

func (r *commandRun) work() {
	prompt := r.spec.Prompt
	if r.spec.System != "" {
		prompt = r.spec.System + "\n\n" + prompt
	}
	r.p.send(map[string]string{"prompt": prompt, "mode": r.spec.Mode, "model": r.spec.Model, "resume": r.spec.Resume})
	lines := make(chan func())
	go func() {
		parts, over := false, false
		r.p.lines(func(l []byte) {
			l = bytes.Clone(l)
			lines <- func() { r.line(l) }
		}, func(part []byte) {
			if !parts && !over {
				if _, over = fields(part[:4<<10])["ask"]; over {
					r.tooLong(r.p)
				}
			}
			if over {
				return
			}
			text := string(part)
			lines <- func() { r.chunk(text) }
			parts = part[len(part)-1] != '\n'
		})
		close(lines)
	}()
	for open := true; open; {
		select {
		case take, ok := <-lines:
			if open = ok; ok {
				take()
			}
		case <-time.After(700 * time.Millisecond): // lines close together are one message
			r.flush()
		}
	}
	if code := r.p.cmd.ProcessState.ExitCode(); code != 0 {
		said := r.p.errs.String()
		if said != "" {
			said = " It said: " + clip(said, 600)
		}
		r.finish(core.AgentResult{Kind: "crashed", Err: fmt.Sprintf("%s ended with error %d.%s Press Retry, or try it by hand: %s", r.name, code, said, os.Getenv(commandVar))})
		return
	}
	r.finish(core.AgentResult{OK: true})
}

func (r *commandRun) line(line []byte) {
	var m struct {
		Ask     *core.Ask       `json:"ask"`
		Tool    *core.ToolData  `json:"tool"`
		Usage   *core.UsageData `json:"usage"`
		Session string          `json:"session"`
	}
	if json.Unmarshal(line, &m) != nil || m.Ask == nil && m.Tool == nil && m.Usage == nil && m.Session == "" {
		r.chunk(string(line))
		return
	}
	r.session(m.Session)
	if m.Tool != nil {
		r.tool(m.Tool.Name, m.Tool.Summary, m.Tool.Status)
	}
	if m.Usage != nil {
		r.usage(m.Usage.InputTokens, m.Usage.OutputTokens, m.Usage.USD)
	}
	if m.Ask != nil {
		r.question(*m.Ask)
	}
}

func (r *commandRun) question(q core.Ask) {
	theirs := q.ID
	reply := func(a core.Answer) { a.Ask = theirs; r.p.send(a) }
	if r.spec.Mode == "readonly" {
		reply(core.Answer{Choice: "deny", Text: "You are only here to read."})
		return
	}
	if q.Kind != "question" {
		q.Kind = "permission"
		q.Choices = []string{"allow", "allow_always", "deny"}
		q.Danger = q.Danger || r.gate.danger(act{kind: "command", command: q.Detail})
	}
	r.ask(q, reply)
}
