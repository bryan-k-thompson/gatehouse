package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gatehouse/internal/core"
)

const (
	exitFailed = 1
	exitWaits  = 3 // a person has to answer or approve
)

func runJob(ctx context.Context, args []string) error {
	fs := flags("run", ` "WHAT TO DO"`, `Does one job in the project you are in: starts an agent, shows what it does, asks you its questions, and
asks you to approve before anything is merged.

In a script there is nobody to ask, so it stops with code 3 when it needs a person; open the board with gatehouse
to answer or approve. Other codes: 0 merged, 1 failed.`)
	name := fs.String("agent", "", "which agent: claude, codex, gemini, grok or demo (default: the first one that is ready)")
	model := fs.String("model", "", "which model the agent should use (default: the agent's own choice)")
	auto := fs.Bool("auto", false, "let the agent run ordinary commands without asking each time")
	base := fs.String("base", "", "branch to merge into (default: the project's main branch)")
	yes := fs.Bool("yes", false, "say yes to every offer to fix something before the job starts; it never approves")
	words, err := parse(fs, args)
	if err == nil {
		err = byAgent()
	}
	if err != nil {
		return err
	}
	prompt := strings.TrimSpace(strings.Join(words, " "))
	if prompt == "" {
		return errors.New(`say what to do, for example: gatehouse run "add a test for the login page"`)
	}
	home, err := homeFor("up")
	if err != nil {
		return err
	}
	person := openTTY()
	a := asker{person, *yes}
	if err := needGit(ctx, a); err != nil {
		return err
	}
	dir, err := prepare(ctx, a, ".", true)
	if err != nil {
		return err
	}

	var o opened
	own := false
	if err := ask(home, request{Op: "open", Paths: []string{dir}}, a, &o); errors.Is(err, errNotRunning) {
		b, err := startBoard(home, 0)
		if err != nil {
			return err
		}
		defer b.stop()
		own = true
		if o, err = b.open(ctx, request{Paths: []string{dir}}); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if len(o.Problems) > 0 {
		return errors.New(o.Problems[0])
	}
	c, err := signIn(ctx, o.URL)
	if err != nil {
		return err
	}
	defer c.call(context.Background(), "POST", "/api/logout", struct{}{}, nil)

	project, err := c.findProject(ctx, dir)
	if err != nil {
		return err
	}
	if *name == "" {
		*name = "demo"
		for _, i := range agents(ctx) {
			if usable(i) && i.Name != "command" {
				*name = i.Name
				break
			}
		}
	}
	mode := "ask"
	if *auto {
		mode = "auto"
	}
	title, _, _ := strings.Cut(prompt, "\n")
	var t taskView
	if err := c.call(ctx, "POST", "/api/tasks", core.TaskSpec{Project: project, Title: short(title, 80), Prompt: prompt, Agent: *name,
		Model: *model, Mode: mode, Base: *base}, &t); err != nil {
		return err
	}
	fmt.Printf("Started: %s (%s)\n", clean(title), *name)
	err = follow(ctx, c, person, t.ID)
	if ctx.Err() != nil {
		fmt.Println()
		if own {
			fmt.Println("Stopped for now. The job carries on the next time you run gatehouse.")
		} else {
			fmt.Println("The job goes on. Follow it on the board: gatehouse")
		}
		return exitCode(130)
	}
	return err
}

func (c *client) findProject(ctx context.Context, dir string) (string, error) {
	// The board hears about a new project from the runner a moment after it was added.
	for range 100 {
		var board struct{ Projects []core.Project }
		if err := c.call(ctx, "GET", "/api/state", nil, &board); err != nil {
			return "", err
		}
		for _, p := range board.Projects {
			if sameFolder(p.Path, dir) {
				return p.ID, nil
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return "", errors.New("the project did not appear on the board. Try again, and if it still fails run: gatehouse doctor")
}

func sameFolder(a, b string) bool {
	x, err1 := os.Stat(a)
	y, err2 := os.Stat(b)
	return filepath.Clean(a) == filepath.Clean(b) || err1 == nil && err2 == nil && os.SameFile(x, y)
}

// follow shows a task until it ends, putting every question to the person at the terminal.
func follow(ctx context.Context, c *client, person *tty, id string) error {
	last, handled := int64(0), map[string]bool{}
	for {
		var got struct {
			Task   taskView
			Events []core.Event
			Last   int64
			More   bool
		}
		if err := c.call(ctx, "GET", fmt.Sprintf("/api/tasks/%s?after=%d", id, last), nil, &got); err != nil {
			return err
		}
		for _, e := range got.Events {
			show(e)
		}
		last = max(last, got.Last)
		if got.More {
			continue
		}
		t := got.Task
		switch t.State {
		case core.Done:
			if t.Merge != nil && t.Merge.URL != "" {
				fmt.Println("Merged:", clean(t.Merge.URL))
			} else if t.Merge != nil {
				fmt.Printf("Merged into %s as %s.\n", clean(t.Merge.Base), short8(t.Merge.Commit))
			}
			return nil
		case core.Found:
			fmt.Println("The hunt has ended:", clean(t.Reason), "Open the board to read what it found.")
			return nil
		case core.Stopped:
			fmt.Println("The job was stopped.")
			return exitCode(exitFailed)
		case core.Failed:
			fmt.Println("The job failed:", clean(t.Reason))
			if person == nil || !person.yes("Try again?") {
				return exitCode(exitFailed)
			}
			if err := c.call(ctx, "POST", "/api/tasks/"+id+"/retry", struct{}{}, nil); err != nil {
				return err
			}
			if err := c.leaves(ctx, id, core.Failed); err != nil {
				return err
			}
			continue
		case core.Waiting:
			for _, q := range t.Asks {
				if handled[q.ID] {
					continue
				}
				if person == nil {
					fmt.Printf("The agent asks: %s %s\nA person has to answer. Open the board with: gatehouse\n", clean(q.Title), clean(q.Detail))
					return exitCode(exitWaits)
				}
				a, ok := question(person, q)
				if !ok {
					return exitCode(exitWaits)
				}
				if err := c.call(ctx, "POST", "/api/asks/"+q.ID, a, nil); err != nil {
					fmt.Println(clean(err.Error()))
				}
				handled[q.ID] = true
			}
		case core.Ready:
			if key := "ready " + t.Head + t.Reason; !handled[key] {
				if err := decide(ctx, c, person, t); err != nil {
					return err
				}
				if err := c.leaves(ctx, id, core.Ready); err != nil {
					return err
				}
				continue
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// leaves waits a moment for the runner to act, so the same question is not asked twice.
func (c *client) leaves(ctx context.Context, id string, s core.State) error {
	for range 50 {
		var got struct{ Task taskView }
		if err := c.call(ctx, "GET", "/api/tasks/"+id, nil, &got); err != nil || got.Task.State != s {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return nil
}

func question(p *tty, q core.Ask) (core.Answer, bool) {
	fmt.Fprintf(p.out, "\n%s\n", clean(q.Title))
	if q.Detail != "" {
		fmt.Fprintf(p.out, "  %s\n", strings.ReplaceAll(clean(q.Detail), "\n", "\n  "))
	}
	if q.Says != "" {
		fmt.Fprintf(p.out, "  The agent says it is for: %s\n", clean(q.Says))
	}
	if q.Danger {
		fmt.Fprintln(p.out, "  Careful: this deletes, sends or reaches outside the agent's own copy.")
	}
	if q.Kind == "permission" {
		for {
			s, ok := p.line("[y] yes  [a] always for this job  [n] no: ")
			if !ok {
				return core.Answer{}, false
			}
			if choice := map[string]string{"y": "allow", "yes": "allow", "a": "allow_always", "n": "deny", "no": "deny"}[strings.ToLower(s)]; choice != "" {
				return core.Answer{Ask: q.ID, Choice: choice}, true
			}
		}
	}
	for i, c := range q.Choices {
		fmt.Fprintf(p.out, "  %d. %s\n", i+1, clean(c))
	}
	hint := "Your answer: "
	if len(q.Choices) > 0 {
		hint = "A number, or your own answer: "
	}
	for {
		s, ok := p.line(hint)
		if !ok {
			return core.Answer{}, false
		}
		var n int
		if _, err := fmt.Sscanf(s, "%d", &n); err == nil && fmt.Sprint(n) == s && n >= 1 && n <= len(q.Choices) {
			return core.Answer{Ask: q.ID, Choice: q.Choices[n-1]}, true
		}
		if s != "" {
			return core.Answer{Ask: q.ID, Text: s}, true
		}
	}
}

// decide shows the finished change and asks the person at the terminal what to do with it.
func decide(ctx context.Context, c *client, p *tty, t taskView) error {
	fmt.Printf("\nReady for you: %s, at commit %s\n", clean(t.Title), short8(t.Head))
	var d diffView
	if err := c.call(ctx, "GET", "/api/tasks/"+t.ID+"/diff", nil, &d); err != nil {
		fmt.Println("  The change cannot be shown right now:", clean(err.Error()))
	} else {
		fmt.Print(clean(d.String()))
	}
	for _, n := range t.Notes {
		fmt.Println(" ", clean(n))
	}
	for _, b := range t.Blockers {
		fmt.Println("  Not yet:", clean(b))
	}
	if why := notAPerson(p); why != "" {
		fmt.Println(why, "Open the board with: gatehouse")
		return exitCode(exitWaits)
	}
	for {
		approve := ""
		switch {
		case t.CanApprove && len(t.Checks) == 0:
			approve = "[y] approve without checks and merge  "
		case t.CanApprove:
			approve = "[y] approve and merge  "
		case t.CanForce:
			approve = "[y] approve anyway, with a reason  "
		}
		s, ok := p.line(approve + "[d] show the change  [n] send it back with a note  [q] leave it for later: ")
		if !ok {
			return exitCode(exitWaits)
		}
		switch strings.ToLower(s) {
		case "y", "yes":
			if approve == "" {
				continue
			}
			body := map[string]string{"head": t.Head}
			if !t.CanApprove {
				why, ok := p.line("Why is it all right to merge this? It goes in the record: ")
				if !ok || why == "" {
					continue
				}
				body["override"] = why
			}
			err := c.call(ctx, "POST", "/api/tasks/"+t.ID+"/approve", body, nil)
			var refused *apiError
			if errors.As(err, &refused) {
				fmt.Println(clean(refused.Msg))
				return nil
			}
			return err
		case "d":
			for _, f := range d.Files {
				fmt.Fprintf(p.out, "\n%s\n%s\n", clean(f.Path), clean(f.Patch))
			}
		case "n", "no":
			note, ok := p.line("What should change? ")
			if !ok || note == "" {
				continue
			}
			return c.call(ctx, "POST", "/api/tasks/"+t.ID+"/sendback", core.TextData{Text: note}, nil)
		case "q":
			fmt.Println("Left for later. It is on the board: gatehouse")
			return exitCode(exitWaits)
		}
	}
}

// notAPerson says why this terminal may not approve. An agent can still get around it: see docs/security.md.
func notAPerson(p *tty) string {
	if p == nil {
		return "Only a person at a terminal can approve, and this is a script."
	}
	for _, v := range []string{"CLAUDECODE", "CODEX_SANDBOX", "GEMINI_CLI", "GROK_CLI", "AGENT", "AI_AGENT"} {
		if os.Getenv(v) != "" {
			return "This terminal belongs to a coding agent, so it cannot approve."
		}
	}
	return ""
}

func show(e core.Event) {
	switch e.Kind {
	case core.AgentText:
		var d core.TextData
		if json.Unmarshal(e.Data, &d) == nil && strings.TrimSpace(d.Text) != "" {
			fmt.Println(clean(strings.TrimSpace(d.Text)))
		}
	case core.AgentTool:
		var d core.ToolData
		if json.Unmarshal(e.Data, &d) == nil && d.Status != "started" {
			mark := ""
			if d.Status == "error" {
				mark = " (did not work)"
			}
			fmt.Printf("  - %s%s\n", clean(d.Summary), mark)
		}
	case core.TaskState:
		var d core.StateChange
		if json.Unmarshal(e.Data, &d) != nil {
			return
		}
		switch d.State {
		case core.Checking:
			fmt.Println("Running the project's checks")
		case core.Review:
			fmt.Println("A second agent reads the change")
		case core.Merging:
			fmt.Println("Merging")
		}
	case core.CheckDone:
		var d core.CheckResult
		if json.Unmarshal(e.Data, &d) == nil {
			word := "passed"
			if d.NotRun != "" {
				fmt.Printf("  %s could not run here: %s\n", clean(d.Name), clean(d.NotRun))
				return
			}
			if !d.OK {
				word = "FAILED"
			}
			fmt.Printf("  %s %s (%.1fs)\n", clean(d.Name), word, d.Seconds)
			if !d.OK {
				fmt.Println("    " + strings.ReplaceAll(clean(strings.TrimSpace(d.Tail)), "\n", "\n    "))
			}
		}
	case core.ReviewDone:
		var d core.ReviewResult
		if json.Unmarshal(e.Data, &d) != nil {
			return
		}
		if !d.Complete {
			fmt.Println("  The review did not finish")
		} else if len(d.Findings) == 0 {
			fmt.Println("  The review found nothing wrong")
		}
		for _, f := range d.Findings {
			where := ""
			if f.File != "" {
				where = fmt.Sprintf(" %s:%d", f.File, f.Line)
			}
			fmt.Printf("  %s:%s %s\n", clean(f.Severity), clean(where), clean(f.Text))
		}
	case core.MergeRefused:
		var d core.Refusal
		if json.Unmarshal(e.Data, &d) == nil {
			fmt.Println("Not merged:", clean(strings.Join(d.Why, "; ")))
		}
	}
}

func short8(s string) string { return s[:min(len(s), 8)] }
