package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gatehouse/internal/core"
)

// demo is a scripted agent. It needs no account, network or other program, makes one small true change, and
// asks one permission question, so a newcomer can take a task from start to merge in seconds.
//
// Words in the prompt steer it for tests: [demo:slow] [demo:fail] [demo:bad-check] [demo:finding] [demo:no-ask].
type demo struct{}

const demoFile = "PROJECT-NOTES.md"

func (demo) Info(context.Context) core.AgentInfo {
	return core.AgentInfo{Name: "demo", Label: "Demo (no account needed)", Installed: true, SignedIn: true, Version: "1"}
}

func (demo) Start(ctx context.Context, s core.AgentSpec) (core.AgentRun, error) {
	if st, err := os.Stat(s.Dir); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("the project copy %s is not there", s.Dir)
	}
	r := &demoRun{base: newBase(s)}
	r.ctx, r.cancel = context.WithCancel(ctx)
	go r.work()
	return r, nil
}

type demoRun struct {
	*base
	ctx    context.Context
	cancel context.CancelFunc
	said   []string // messages sent while it worked
}

func (r *demoRun) Send(text string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.live {
		return ErrNotLive
	}
	r.said = append(r.said, text)
	return nil
}

func (r *demoRun) Stop() { r.cancel() }

func (r *demoRun) wants(word string) bool { return strings.Contains(r.spec.Prompt, "[demo:"+word+"]") }

// pause waits a moment and says whether to carry on.
func (r *demoRun) pause(d time.Duration) bool {
	select {
	case <-r.ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

func (r *demoRun) stop() {
	r.mu.Lock()
	r.stopped = true
	r.mu.Unlock()
	r.finish(core.AgentResult{})
}

func (r *demoRun) work() {
	defer r.cancel()
	id := r.spec.Resume
	if id == "" {
		id = fmt.Sprintf("demo-%d", time.Now().UnixNano())
	}
	r.session(id)
	if s := string(r.spec.Shape); strings.Contains(s, `"finds"`) || strings.Contains(s, `"verdicts"`) {
		r.hunt()
		return
	}
	if r.spec.Mode == "readonly" {
		r.review()
		return
	}
	step := 250 * time.Millisecond
	r.text("I am the demo agent. I will look around this project and write a short note about it.")
	if r.wants("slow") {
		for i := 1; i <= 15; i++ {
			if !r.pause(time.Second) {
				r.stop()
				return
			}
			r.tool("think", fmt.Sprintf("Taking my time, step %d of 15", i), "ok")
		}
	}
	if !r.pause(step) {
		r.stop()
		return
	}
	if r.wants("fail") {
		r.finish(core.AgentResult{Kind: "crashed", Err: "The demo agent failed because the request asked it to. Press Retry, or remove [demo:fail] from the request."})
		return
	}

	facts := ""
	if r.wants("no-ask") {
		facts = r.count()
	} else {
		answer := make(chan core.Answer, 1)
		r.ask(core.Ask{Kind: "permission", Title: "Run a command?", Detail: "git ls-files", Choices: []string{"allow", "allow_always", "deny"}}, func(a core.Answer) { answer <- a })
		select {
		case <-r.ctx.Done():
			r.stop()
			return
		case a := <-answer:
			if a.Choice == "allow" || a.Choice == "allow_always" {
				facts = r.count()
			} else {
				r.text("You said no, so I did not run it. I will leave the file count out of the note.")
			}
		}
	}
	if !r.pause(step) {
		r.stop()
		return
	}
	if err := r.write(facts); err != nil {
		r.finish(core.AgentResult{Kind: "crashed", Err: "The demo agent could not write " + demoFile + ": " + err.Error()})
		return
	}
	if !r.pause(step) {
		r.stop()
		return
	}
	last := "Done. I added a note to " + demoFile + "."
	r.text(last)
	r.finish(core.AgentResult{OK: true, Summary: last})
}

// count lists the project's files and says what they are.
func (r *demoRun) count() string {
	r.tool("command", "Ran git ls-files", "started")
	c := exec.CommandContext(r.ctx, "git", "ls-files")
	c.Dir = r.spec.Dir
	c.Env = cleanEnv(os.Environ(), nil, r.spec.Hide)
	out, err := c.Output()
	if err != nil {
		r.tool("command", "git ls-files did not work here", "error")
		return ""
	}
	files := strings.Fields(string(out))
	kinds := map[string]int{}
	for _, f := range files {
		if e := filepath.Ext(f); e != "" {
			kinds[e]++
		}
	}
	names := make([]string, 0, len(kinds))
	for k := range kinds {
		names = append(names, k)
	}
	sort.Slice(names, func(i, j int) bool {
		return kinds[names[i]] > kinds[names[j]] || kinds[names[i]] == kinds[names[j]] && names[i] < names[j]
	})
	r.tool("command", fmt.Sprintf("Ran git ls-files: %d files", len(files)), "ok")
	s := fmt.Sprintf("Files tracked: %d", len(files))
	if len(names) > 0 {
		s += ", most often " + names[0]
	}
	return s + "."
}

func (r *demoRun) write(facts string) error {
	path := filepath.Join(r.spec.Dir, demoFile)
	if st, err := os.Lstat(path); err == nil && !st.Mode().IsRegular() {
		return fmt.Errorf("it is not an ordinary file")
	}
	old, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	text := string(old)
	if text == "" {
		text = "# Project notes\n"
	}
	r.mu.Lock()
	said := append([]string(nil), r.said...)
	r.mu.Unlock()
	entry := "\n- Asked for: " + clip(firstLine(r.spec.Prompt), 200) + "\n"
	for _, m := range said {
		entry += "  - Then: " + clip(firstLine(m), 200) + "\n"
	}
	if facts != "" {
		entry += "  - " + facts + "\n"
	}
	if r.wants("bad-check") {
		entry += "  - BROKEN\n"
		if err := r.breakChecks(); err != nil {
			return err
		}
	}
	// Carrying on after a restart: the note may already be there.
	if r.spec.Resume == "" || !strings.HasSuffix(text, entry) {
		if err := os.WriteFile(path, []byte(text+entry), 0o644); err != nil {
			return err
		}
	}
	r.tool("edit", "Changed "+demoFile, "ok")
	return nil
}

// breakChecks makes the usual checks of a Go, Node or Python project fail.
func (r *demoRun) breakChecks() error {
	for marker, f := range map[string][2]string{
		"go.mod":         {"demo_broken.go", "this file is broken on purpose\n"},
		"package.json":   {"package.json", "broken on purpose\n"},
		"pyproject.toml": {"test_demo_broken.py", "def test_demo():\n    assert False, 'broken on purpose'\n"},
	} {
		if hasFile(filepath.Join(r.spec.Dir, marker)) {
			if err := os.WriteFile(filepath.Join(r.spec.Dir, f[0]), []byte(f[1]), 0o644); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *demoRun) review() {
	if !r.pause(250 * time.Millisecond) {
		r.stop()
		return
	}
	v := core.ReviewResult{Complete: true, Summary: "I read the change. It adds a short note and nothing else.", Findings: []core.Finding{}}
	note, _ := os.ReadFile(filepath.Join(r.spec.Dir, demoFile))
	if r.wants("finding") || strings.Contains(string(note), "[demo:finding]") {
		v.Summary = "I found one serious problem."
		v.Findings = append(v.Findings, core.Finding{File: demoFile, Line: 1, Severity: "high", Text: "This finding is here because the request asked the demo agent for one."})
	}
	b, _ := json.Marshal(struct {
		Complete bool           `json:"complete"`
		Summary  string         `json:"summary"`
		Findings []core.Finding `json:"findings"`
	}{v.Complete, v.Summary, v.Findings})
	r.text(string(b))
	r.finish(core.AgentResult{OK: true, Summary: string(b)})
}

// hunt plays both sides of a bug hunt. The bug it finds is not a real one, and it says so.
func (r *demoRun) hunt() {
	if !r.pause(500 * time.Millisecond) {
		r.stop()
		return
	}
	last := `{"finds":[],"more":false}`
	if strings.Contains(string(r.spec.Shape), `"verdicts"`) {
		last = `{"verdicts":[{"id":"B1","verdict":"true","severity":"low","title":"Example: this is what a bug looks like","why":"The demo agent only pretends to check. Pick a real agent to hunt for real bugs.","files":[],"command":null,"shows":null}]}`
	} else if r.tool("read", "Looked at the project", "ok"); strings.Contains(r.spec.Prompt, "gives a wrong answer") {
		last = `{"finds":[{"title":"Example: this is what a bug looks like","file":"README.md","line":1,"severity":"low","text":"The demo agent made this up, to show what a hunt brings. A real agent says here what goes wrong, and when."}],"more":false}`
	}
	r.text(last)
	r.finish(core.AgentResult{OK: true, Summary: last})
}
