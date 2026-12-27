package engine

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gatehouse/internal/core"
)

func TestMain(m *testing.M) {
	switch os.Getenv("ENGINE_TEST_ROLE") {
	case "agent":
		fakeAgentMain()
	case "engine":
		engineMain()
	case "gh":
		fakeGH()
	default:
		lockWait = 200 * time.Millisecond
		bin, err := os.MkdirTemp("", "gh-bin")
		if err == nil {
			err = os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\nENGINE_TEST_ROLE=gh exec '"+os.Args[0]+"' \"$@\"\n"), 0o755)
		}
		if err != nil {
			panic(err)
		}
		os.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		code := m.Run()
		os.RemoveAll(bin)
		os.Exit(code)
	}
}

// ---- A scripted agent: a real process that does what the prompt's lines say ----
//
// write FILE TEXT | append FILE TEXT | delete FILE | run SHELL | ask TEXT | question TEXT | say TEXT | sleep MS
// commit | crash | limit | review JSON. It remembers how far it got, so it can be resumed.

func fakeAgentMain() {
	dir, session := os.Getenv("FAKE_DIR"), os.Getenv("FAKE_SESSION")
	in := bufio.NewReader(os.Stdin)
	out := func(v any) {
		b, _ := json.Marshal(v)
		fmt.Println(string(b))
	}
	var start struct{ Prompt string }
	line, _ := in.ReadBytes('\n')
	json.Unmarshal(line, &start)
	if session == "" {
		session = newID()
	}
	out(core.AgentEvent{Session: session})
	progress := filepath.Join(os.Getenv("FAKE_STATE"), session)
	b, _ := os.ReadFile(progress)
	log := string(b)
	n, last := 0, ""
	for _, l := range strings.Split(start.Prompt, "\n") {
		verb, rest, _ := strings.Cut(strings.TrimSpace(l), " ")
		file, text, _ := strings.Cut(rest, " ")
		n++
		key := fmt.Sprintf("%s\x00\n", l)
		if verb != "crash" && verb != "review" && strings.Contains(log, key) {
			continue
		}
		switch verb {
		case "write":
			os.MkdirAll(filepath.Dir(filepath.Join(dir, file)), 0o755)
			os.WriteFile(filepath.Join(dir, file), []byte(text+"\n"), 0o644)
			out(core.AgentEvent{Tool: &core.ToolData{Name: "write", Summary: "Wrote " + file, Status: "ok"}})
		case "append":
			f, _ := os.OpenFile(filepath.Join(dir, file), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
			fmt.Fprintln(f, text)
			f.Close()
		case "delete":
			os.Remove(filepath.Join(dir, file))
		case "run":
			c := exec.Command("sh", "-c", rest)
			c.Dir = dir
			if b, err := c.CombinedOutput(); err != nil {
				out(core.AgentEvent{Text: "run failed: " + string(b)})
			}
		case "ask", "question":
			kind := map[string]string{"ask": "permission", "question": "question"}[verb]
			out(core.AgentEvent{Ask: &core.Ask{ID: "q", Kind: kind, Title: "May I?", Detail: rest, Choices: []string{"allow", "deny"}}})
			var a core.Answer
			line, err := in.ReadBytes('\n')
			if err != nil {
				os.Exit(1)
			}
			json.Unmarshal(line, &a)
			out(core.AgentEvent{Text: "answer " + a.Choice + " " + a.Text})
		case "say":
			last = rest
			out(core.AgentEvent{Text: rest})
		case "sleep":
			var ms int
			fmt.Sscan(rest, &ms)
			time.Sleep(time.Duration(ms) * time.Millisecond)
		case "crash":
			if !strings.Contains(log, key) {
				appendTo(progress, key)
				os.Exit(1)
			}
		case "crashalways":
			os.Exit(1)
		case "limit":
			os.Exit(7)
		}
		if verb == "write" || verb == "append" || verb == "delete" || verb == "run" || verb == "ask" || verb == "question" {
			appendTo(progress, key)
			log += key
		}
	}
	if last == "" {
		last = "done"
	}
	out(core.AgentEvent{Usage: &core.UsageData{InputTokens: 10, OutputTokens: 5, USD: 0.01}})
	os.Stdout.WriteString("END " + last + "\n")
}

func appendTo(file, text string) {
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		f.WriteString(text)
		f.Close()
	}
}

type fakeAgent struct {
	state   string
	checks  atomic.Value               // what the last agent was told the checks are
	verdict func(prompt string) string // the reviewer's answer
	reads   func(dir string)           // what the reviewer does in the files it is given
	hunts   func(s core.AgentSpec) (string, core.AgentResult)
}

func (f *fakeAgent) Info(context.Context) core.AgentInfo {
	return core.AgentInfo{Label: "Fake", Installed: true, SignedIn: true, Sandboxed: f.hunts != nil}
}

type fakeRun struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	events chan core.AgentEvent
	res    core.AgentResult
}

func (f *fakeAgent) Start(ctx context.Context, s core.AgentSpec) (core.AgentRun, error) {
	if f.hunts != nil && (strings.HasPrefix(s.Prompt, "You look for bugs") || strings.HasPrefix(s.Prompt, "Other agents looked")) {
		r := &fakeRun{events: make(chan core.AgentEvent, 1)}
		r.events <- core.AgentEvent{Usage: &core.UsageData{InputTokens: 10, OutputTokens: 5, USD: 0.01}}
		go func() {
			defer close(r.events)
			said := make(chan core.AgentResult, 1)
			go func() {
				last, res := f.hunts(s)
				res.Summary = last
				said <- res
			}()
			select {
			case r.res = <-said:
			case <-ctx.Done():
				r.res = core.AgentResult{Kind: "stopped"}
			}
		}()
		return r, nil
	}
	if s.Mode == "readonly" {
		r := &fakeRun{events: make(chan core.AgentEvent)}
		v := `{"complete":true,"summary":"fine","findings":[]}`
		if f.reads != nil {
			f.reads(s.Dir)
		}
		if f.verdict != nil {
			v = f.verdict(s.Prompt)
		}
		r.res = core.AgentResult{OK: true, Summary: "I read it.\n" + v}
		close(r.events)
		return r, nil
	}
	f.checks.Store(s.Checks)
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(append(os.Environ(), "ENGINE_TEST_ROLE=agent", "FAKE_DIR="+s.Dir, "FAKE_SESSION="+s.Resume, "FAKE_STATE="+f.state), s.Env...)
	cmd.Dir = s.Dir
	detach(cmd)
	in, _ := cmd.StdinPipe()
	outp, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	b, _ := json.Marshal(map[string]string{"Prompt": s.Prompt})
	in.Write(append(b, '\n'))
	r := &fakeRun{cmd: cmd, in: in, events: make(chan core.AgentEvent)}
	context.AfterFunc(ctx, r.Stop)
	go func() {
		defer close(r.events)
		sc := bufio.NewScanner(outp)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			if t, ok := strings.CutPrefix(sc.Text(), "END "); ok {
				r.res = core.AgentResult{OK: true, Summary: t}
				continue
			}
			var ev core.AgentEvent
			if json.Unmarshal(sc.Bytes(), &ev) == nil {
				r.events <- ev
			}
		}
		if err := cmd.Wait(); err != nil {
			r.res = core.AgentResult{Err: "the agent crashed", Kind: "crashed"}
			if cmd.ProcessState.ExitCode() == 7 {
				r.res = core.AgentResult{Err: "the plan's limit is used up", Kind: "limit"}
			}
		}
	}()
	return r, nil
}

func (r *fakeRun) Events() <-chan core.AgentEvent { return r.events }
func (r *fakeRun) Answer(_ string, a core.Answer) error {
	b, _ := json.Marshal(a)
	_, err := r.in.Write(append(b, '\n'))
	return err
}
func (r *fakeRun) Send(string) error { return io.ErrClosedPipe }
func (r *fakeRun) Stop() {
	if r.cmd != nil {
		killTree(r.cmd.Process.Pid)
	}
}
func (r *fakeRun) Result() core.AgentResult { return r.res }

// ---- A hub that keeps to the contract and checks that the runner does ----

type fakeHub struct {
	*httptest.Server
	t                  testing.TB
	key                ed25519.PrivateKey
	mu                 sync.Mutex
	down               bool // answers nothing but errors
	org, token, secret string
	runners            int
	deaf               bool // does the work, but the answer is lost
	evs                []core.Event
	cmds               []core.Command
	wake               chan struct{}
	rep                map[string]json.RawMessage
	bad                []string
	n                  int
	on                 func(core.Event)          // called with mu held
	changed            func()                    // the same, after every change
	claim              func(merge string) string // the same, before a claim is answered; "no", "down" or "removed" is the answer to one about a merge
	cleared            []string
}

func newHub(t testing.TB) *fakeHub {
	_, key, _ := ed25519.GenerateKey(nil)
	h := &fakeHub{t: t, key: key, org: "org1", wake: make(chan struct{}), rep: map[string]json.RawMessage{}}
	h.Server = httptest.NewServer(h)
	t.Cleanup(h.Close)
	return h
}

func (h *fakeHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reply := func(v any) { json.NewEncoder(w).Encode(v) }
	h.mu.Lock()
	down, deaf, known := h.down, h.deaf, r.URL.Path == "/runner/join" || r.Header.Get("Authorization") == "Bearer "+h.token
	h.mu.Unlock()
	if deaf {
		defer w.WriteHeader(502)
		reply = func(any) {}
	} else if down {
		w.WriteHeader(502)
		return
	} else if !known {
		w.WriteHeader(401)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.changed != nil {
		answer := reply
		reply = func(v any) { h.changed(); answer(v) }
	}
	switch {
	case r.URL.Path == "/runner/join":
		var in struct {
			Peek   bool
			Secret string
		}
		json.NewDecoder(r.Body).Decode(&in)
		org := map[string]string{"org": h.org, "org_name": "The " + h.org}
		if in.Peek {
			reply(org)
			return
		}
		if in.Secret != h.secret {
			h.runners++
			h.secret = in.Secret
		}
		h.token = newID()
		org["runner"], org["token"], org["hub_key"] = fmt.Sprint("r", h.runners), h.token, core.HubKey(h.key.Public().(ed25519.PublicKey))
		reply(org)
	case r.URL.Path == "/runner/events":
		var in struct{ Events []core.Event }
		json.NewDecoder(r.Body).Decode(&in)
		for _, ev := range in.Events {
			switch {
			case ev.Seq <= int64(len(h.evs)):
				if h.evs[ev.Seq-1].ID != ev.ID {
					h.bad = append(h.bad, fmt.Sprintf("event %d changed from %s to %s", ev.Seq, h.evs[ev.Seq-1].ID, ev.ID))
				}
			case ev.Seq == int64(len(h.evs))+1 && ev.Runner == "r1":
				h.evs = append(h.evs, ev)
				if h.on != nil {
					h.on(ev)
				}
			default:
				h.bad = append(h.bad, fmt.Sprintf("event %d after %d", ev.Seq, len(h.evs)))
			}
		}
		reply(map[string]int{"have": len(h.evs)})
	case r.URL.Path == "/runner/commands":
		if len(h.cmds) == 0 {
			wake := h.wake
			h.mu.Unlock()
			select {
			case <-wake:
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
			h.mu.Lock()
		}
		reply(map[string]any{"commands": h.cmds})
	case r.URL.Path == "/runner/claim":
		var in struct {
			IDs   []string
			Merge string
		}
		json.NewDecoder(r.Body).Decode(&in)
		say := ""
		if h.claim != nil {
			say = h.claim(in.Merge)
		}
		stand := []string{}
		for _, c := range h.cmds {
			if slices.Contains(in.IDs, c.ID) {
				stand = append(stand, c.ID)
			}
		}
		switch {
		case say == "down":
			w.WriteHeader(502)
			return
		case say == "removed":
			h.token = "taken away"
			w.WriteHeader(401)
			return
		case in.Merge != "" && say == "":
			stand = append(stand, in.Merge)
			h.cleared = append(h.cleared, in.Merge)
		}
		reply(map[string]any{"stand": stand})
	case r.URL.Path == "/runner/ack":
		var in struct{ IDs []string }
		json.NewDecoder(r.Body).Decode(&in)
		for _, id := range in.IDs {
			h.drop(id)
		}
		reply(map[string]bool{"ok": true})
	case strings.HasPrefix(r.URL.Path, "/runner/reply/"):
		b, _ := io.ReadAll(r.Body)
		id := strings.TrimPrefix(r.URL.Path, "/runner/reply/")
		h.rep[id] = b
		h.drop(id)
	}
}

func (h *fakeHub) drop(id string) {
	for i, c := range h.cmds {
		if c.ID == id {
			h.cmds = append(h.cmds[:i:i], h.cmds[i+1:]...)
			return
		}
	}
}

var ann = core.Actor{Type: "user", ID: "u1", Name: "Ann"}

// cmd queues a command; it needs mu when called from on.
func (h *fakeHub) cmdLocked(kind, task string, data any) string {
	h.n++
	b, _ := json.Marshal(data)
	c := core.Command{ID: fmt.Sprintf("c%d", h.n), Kind: kind, Task: task, Actor: ann, Data: b}
	h.cmds = append(h.cmds, c)
	if h.changed != nil {
		h.changed()
	}
	close(h.wake)
	h.wake = make(chan struct{})
	return c.ID
}

func (h *fakeHub) cmd(kind, task string, data any) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cmdLocked(kind, task, data)
}

func (h *fakeHub) sign(task, head, override string) core.Approval {
	p := core.Proof{ID: newID(), Runner: "r1", Task: task, Head: head, Override: override, User: "u1", Name: "Ann", Method: "session", At: time.Now()}
	return core.Approval{Head: head, Override: override, Method: "session", Proof: p.Sign(h.key)}
}

func (h *fakeHub) events(task string, kind core.Kind) (out []core.Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, ev := range h.evs {
		if (task == "" || ev.Task == task) && (kind == "" || ev.Kind == kind) {
			out = append(out, ev)
		}
	}
	return
}

func dataOf[T any](ev core.Event) (v T) { json.Unmarshal(ev.Data, &v); return }

func (h *fakeHub) state(task string) (s core.StateChange) {
	if evs := h.events(task, core.TaskState); len(evs) > 0 {
		s = dataOf[core.StateChange](evs[len(evs)-1])
	}
	return
}

// wait until the task is in one of the states.
func (h *fakeHub) wait(task string, states ...core.State) core.StateChange {
	h.t.Helper()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		s := h.state(task)
		for _, want := range states {
			if s.State == want {
				return s
			}
		}
	}
	h.t.Fatalf("task %s: still %+v, wanted %v\n%s", task, h.state(task), states, h.story(task))
	return core.StateChange{}
}

func (h *fakeHub) until(what string, ok func() bool) {
	h.t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	h.t.Fatalf("never happened: %s\n%s", what, h.story(""))
}

func (h *fakeHub) story(task string) string {
	var b strings.Builder
	for _, ev := range h.events(task, "") {
		fmt.Fprintf(&b, "%d %s %s %s\n", ev.Seq, ev.Task, ev.Kind, ev.Data)
	}
	return b.String()
}

// ---- Putting it together ----

type world struct {
	t       testing.TB
	home    string
	repo    string
	hub     *fakeHub
	agent   *fakeAgent
	more    map[string]core.Agent
	basic   bool
	taken   func() []core.Project
	e       *Engine
	stop    func()
	start2  func()
	extra   []string        // set for the runner of aside when it starts again
	died    <-chan struct{} // that runner is gone
	project core.Project
	n       int
}

func sh(t testing.TB, dir, script string) string {
	t.Helper()
	c := exec.Command("sh", "-c", script)
	c.Dir = dir
	c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=Owner", "GIT_AUTHOR_EMAIL=o@example.com", "GIT_COMMITTER_NAME=Owner", "GIT_COMMITTER_EMAIL=o@example.com")
	b, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", script, err, b)
	}
	return strings.TrimSpace(string(b))
}

const plainSettings = `{"checks":[{"name":"good","command":"! grep -rq BROKEN --include=*.txt ."}]}`

func newWorld(t testing.TB, settings string) *world {
	if tt, ok := t.(*testing.T); ok && os.Getenv("STRIPE_KEY") == "" { // a test that sets the environment runs alone
		tt.Parallel()
	}
	return newWorldNow(t, settings)
}

func newWorldNow(t testing.TB, settings string) *world {
	w := &world{t: t, home: filepath.Join(t.TempDir(), "home"), repo: filepath.Join(t.TempDir(), "repo"), hub: newHub(t)}
	state := t.TempDir()
	w.agent = &fakeAgent{state: state}
	os.MkdirAll(w.repo, 0o755)
	os.WriteFile(filepath.Join(w.repo, ".gatehouse.json"), []byte(settings), 0o644)
	sh(t, w.repo, `git init -q -b main . && echo one > a.txt && echo '*.log' > .gitignore && git add -A && git commit -qm first`)
	w.start()
	var err error
	if w.project, err = w.e.AddProject(context.Background(), w.repo); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *world) start() {
	w.t.Helper()
	agents := map[string]core.Agent{"fake": w.agent}
	maps.Copy(agents, w.more)
	e, err := Open(Config{Home: w.home, Name: "box", Version: "test", Agents: agents, Breather: time.Millisecond, BasicEnv: w.basic, Elsewhere: w.taken,
		Log: slog.New(slog.NewTextHandler(testLog{w.t}, nil))})
	if err != nil {
		w.t.Fatal(err)
	}
	e.poll = 20 * time.Millisecond
	w.e = e
	if _, ok := e.Joined(); !ok {
		if err := e.Join(context.Background(), w.hub.URL, "code"); err != nil {
			w.t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error)
	go func() { ended <- e.Run(ctx) }()
	once := sync.Once{}
	w.stop = func() {
		once.Do(func() {
			cancel()
			if err := <-ended; err != nil {
				w.t.Error(err)
			}
			e.Close()
		})
	}
	w.t.Cleanup(func() {
		w.stop()
		if len(w.hub.bad) > 0 {
			w.t.Error(w.hub.bad)
		}
	})
}

type testLog struct{ t testing.TB }

func (l testLog) Write(b []byte) (int, error) {
	if testing.Verbose() {
		fmt.Fprint(os.Stderr, string(b))
	}
	return len(b), nil
}

func (w *world) task(prompt string, change ...func(*core.TaskSpec)) string {
	w.n++
	s := core.TaskSpec{ID: fmt.Sprintf("task%d-%s", w.n, newID()[18:]), Project: w.project.ID, Title: fmt.Sprintf("Job %d", w.n), Prompt: prompt, Agent: "fake"}
	for _, c := range change {
		c(&s)
	}
	w.hub.cmd("task.start", s.ID, s)
	return s.ID
}

func (w *world) approve(id, override string) {
	w.hub.cmd("task.approve", id, w.hub.sign(id, w.hub.state(id).Head, override))
}

func (w *world) git(args string) string { w.t.Helper(); return sh(w.t, w.repo, "git "+args) }
