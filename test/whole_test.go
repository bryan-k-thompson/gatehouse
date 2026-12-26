//go:build linux

// Package test drives the real program from outside, the way people and scripts do.
package test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

var program string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "gh-whole-")
	if err != nil {
		panic(err)
	}
	program = filepath.Join(dir, "gatehouse")
	build := exec.Command("go", "build", "-trimpath", "-o", program, "../cmd/gatehouse")
	build.Stderr = os.Stderr
	if build.Run() != nil {
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type machine struct {
	*testing.T
	home, project string
	env           []string
}

func newMachine(t *testing.T) *machine {
	t.Helper()
	m := &machine{T: t, home: t.TempDir(), project: t.TempDir()}
	// Nothing of the person or agent running this test: no real agents, no settings.
	m.env = []string{"HOME=" + m.home, "GATEHOUSE_HOME=" + m.home + "/state", "PATH=/usr/local/bin:/usr/bin:/bin", "TERM=xterm", "GIT_CONFIG_SYSTEM=/dev/null"}
	if err := os.WriteFile(m.project+"/README.md", []byte("# Hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return m
}

func (m *machine) cmd(args ...string) *exec.Cmd {
	c := exec.Command(program, args...)
	c.Dir, c.Env = m.project, m.env
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // no terminal, whatever runs this test
	return c
}

func (m *machine) out(args ...string) (string, int) {
	c := m.cmd(args...)
	b, _ := c.CombinedOutput()
	return string(b), c.ProcessState.ExitCode()
}

func (m *machine) git(args ...string) string {
	m.Helper()
	c := exec.Command("git", args...)
	c.Dir, c.Env = m.project, m.env
	b, err := c.CombinedOutput()
	if err != nil {
		m.Fatalf("git %v: %v %s", args, err, b)
	}
	return strings.TrimSpace(string(b))
}

type running struct {
	*exec.Cmd
	mu   sync.Mutex
	said bytes.Buffer
}

func (r *running) Write(b []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.said.Write(b)
}
func (r *running) text() string { r.mu.Lock(); defer r.mu.Unlock(); return r.said.String() }

// start runs a command that stays, and waits until it says something that fits.
func (m *machine) start(want string, args ...string) (*running, string) {
	m.Helper()
	r := &running{Cmd: m.cmd(args...)}
	r.Stdout, r.Stderr = r, r
	if err := r.Start(); err != nil {
		m.Fatal(err)
	}
	m.Cleanup(func() { r.stop() })
	re := regexp.MustCompile(want)
	return r, eventually(m.T, fmt.Sprintf("%v to say %s", args, want), func() string { return re.FindString(r.text()) }, r.text)
}

func (r *running) stop() {
	if r.ProcessState == nil {
		_ = r.Process.Signal(syscall.SIGINT)
		_ = r.Wait()
	}
}

func eventually(t *testing.T, what string, try func() string, more func() string) string {
	t.Helper()
	for end := time.Now().Add(60 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if s := try(); s != "" {
			return s
		}
	}
	t.Fatalf("waited too long for %s\n%s", what, more())
	return ""
}

const openURL = `http://127\.0\.0\.1:\d+/open\?token=\S+`

// page is a browser without the pictures.
type page struct {
	*testing.T
	http http.Client
	base string
	key  string
}

func newPage(t *testing.T, base, key string) *page {
	jar, _ := cookiejar.New(nil)
	return &page{t, http.Client{Jar: jar, Timeout: 40 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, base, key}
}

func open(t *testing.T, address string) *page {
	t.Helper()
	u, _ := url.Parse(address)
	p := newPage(t, u.Scheme+"://"+u.Host, "")
	r, err := p.http.Get(address)
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	to, err := r.Location()
	if err != nil {
		t.Fatalf("%s: %s", address, r.Status)
	}
	f, _ := url.ParseQuery(to.Fragment)
	p.key = f.Get("key")
	return p
}

func (p *page) call(method, path string, in any) (map[string]any, int) {
	p.Helper()
	b, _ := json.Marshal(in)
	req, _ := http.NewRequest(method, p.base+path, bytes.NewReader(b))
	req.Header.Set("X-Gatehouse", p.key)
	req.Header.Set("Origin", p.base)
	req.Header.Set("Content-Type", "application/json")
	r, err := p.http.Do(req)
	if err != nil {
		return map[string]any{"error": err.Error()}, 0
	}
	defer r.Body.Close()
	raw, _ := io.ReadAll(r.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return out, r.StatusCode
}

func (p *page) must(method, path string, in any) map[string]any {
	p.Helper()
	out, code := p.call(method, path, in)
	if code < 200 || code > 299 {
		p.Fatalf("%s %s: %d %v", method, path, code, out)
	}
	return out
}

func (p *page) begin(prompt, agent string) string {
	p.Helper()
	var project string
	eventually(p.T, "the project", func() string {
		if ps, _ := p.must("GET", "/api/state", nil)["projects"].([]any); len(ps) > 0 {
			project = ps[0].(map[string]any)["id"].(string)
		}
		return project
	}, func() string { return "" })
	return p.must("POST", "/api/tasks", map[string]any{"project": project, "title": prompt, "prompt": prompt, "agent": agent})["id"].(string)
}

func (p *page) task(id string) map[string]any {
	out, _ := p.call("GET", "/api/tasks/"+id, nil)
	t, _ := out["task"].(map[string]any)
	return t
}

func (p *page) until(id, state string) map[string]any {
	p.Helper()
	var t map[string]any
	eventually(p.T, id+" to be "+state, func() string {
		t = p.task(id)
		s, _ := t["state"].(string)
		if s == "failed" && state != "failed" {
			p.Fatalf("failed: %v", t["reason"])
		}
		if s == state {
			return s
		}
		return ""
	}, func() string { return fmt.Sprint(t) })
	return t
}

func (p *page) allow(id string) {
	p.Helper()
	ask := p.until(id, "waiting")["asks"].([]any)[0].(map[string]any)["id"].(string)
	p.must("POST", "/api/asks/"+ask, map[string]any{"choice": "allow"})
}

func (p *page) approve(id string) map[string]any {
	p.Helper()
	t := p.until(id, "ready")
	body := map[string]any{"head": t["head"]}
	if t["can_approve"] != true {
		body["override"] = "this is a test"
	}
	p.must("POST", "/api/tasks/"+id+"/approve", body)
	return p.until(id, "merged")
}

func TestFolderToMergeAndPowerCuts(t *testing.T) {
	m := newMachine(t)
	r, address := m.start(openURL, "up", "--yes", "--no-open")
	p := open(t, address)
	if _, err := newPage(t, p.base, "1").http.Get(address); err != nil {
		t.Fatal(err)
	}
	if resp, _ := newPage(t, p.base, "").http.Get(address); resp.StatusCode < 400 {
		t.Error("the address worked twice")
	}
	id := p.begin("[demo:slow] one", "demo")
	p.until(id, "waiting")
	for i := range 4 { // the power goes, again and again
		_ = r.Process.Kill()
		_ = r.Wait()
		r, address = m.start(openURL, "up", "--no-open")
		p = open(t, address)
		if i == 0 {
			p.allow(id)
		}
		time.Sleep(time.Duration(i*150) * time.Millisecond)
	}
	done := p.approve(id)
	if head := m.git("rev-parse", "HEAD"); head != done["merge"].(map[string]any)["commit"] {
		t.Fatal(head, done["merge"])
	}
	if s := m.git("status", "--porcelain"); s != "" {
		t.Fatal(s)
	}
	if out, _ := m.out("status", "--all"); !strings.Contains(out, "is running") || !strings.Contains(out, "merged") {
		t.Fatal(out)
	}
	if out, code := m.out("up", "--no-open"); code != 0 || !strings.Contains(out, "already running") || !regexp.MustCompile(openURL).MatchString(out) {
		t.Fatal(out)
	}
	r.stop()
	if out, _ := m.out("status", "--all"); !strings.Contains(out, "not running") || !strings.Contains(out, "merged") {
		t.Fatal(out)
	}
}

// person runs a command on a terminal and answers when it says what is waited for.
func (m *machine) person(args []string, answers ...string) (string, int) {
	m.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		m.Skip("no terminals here:", err)
	}
	defer master.Close()
	n, err1 := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	err2 := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0)
	tty, err3 := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err1 != nil || err2 != nil || err3 != nil {
		m.Fatal(err1, err2, err3)
	}
	r := &running{Cmd: exec.Command(program, args...)}
	r.Dir, r.Env, r.Stdin, r.Stdout, r.Stderr = m.project, m.env, tty, tty, tty
	r.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := r.Start(); err != nil {
		m.Fatal(err)
	}
	tty.Close()
	go func() { _, _ = io.Copy(r, master) }()
	at := 0
	for i := 0; i < len(answers); i += 2 {
		eventually(m.T, answers[i], func() string {
			s := r.text()
			if j := strings.Index(s[at:], answers[i]); j >= 0 {
				at += j + len(answers[i])
				return "yes"
			}
			return ""
		}, r.text)
		time.Sleep(100 * time.Millisecond) // it throws away what was typed before it asked
		_, _ = master.WriteString(answers[i+1] + "\n")
	}
	_ = r.Wait()
	return r.text(), r.ProcessState.ExitCode()
}

func TestTerminalOnly(t *testing.T) {
	m := newMachine(t)
	out, code := m.person([]string{"run", "say hello"}, "Start one here?", "y", "[n] no: ", "y", "later: ", "n", "What should change?", "say it louder", "[n] no: ", "y", "later: ", "q")
	if code != 3 || !strings.Contains(out, "Left for later") {
		t.Fatal(code, out)
	}
	out, code = m.person([]string{"run", "[demo:no-ask] say bye"}, "[y]", "y")
	if strings.Contains(out, "Why is it all right") {
		t.Fatal("a project without checks should not need a reason", out)
	}
	if code != 0 || !strings.Contains(out, "Merged into main") {
		t.Fatal(code, out)
	}
	if head := m.git("log", "-1", "--format=%s"); !strings.Contains(head, "say bye") {
		t.Fatal(head)
	}
}

func TestNobodyApprovesFromAScriptOrAnAgent(t *testing.T) {
	m := newMachine(t)
	m.git("init", "-q")
	m.git("add", "-A")
	m.git("-c", "user.name=x", "-c", "user.email=x@example.com", "commit", "-qm", "first")
	before := m.git("rev-parse", "HEAD")

	c := m.cmd("run", "[demo:no-ask] say hello")
	c.Stdin = strings.NewReader("y\ny\ny\n")
	b, _ := c.CombinedOutput()
	if c.ProcessState.ExitCode() != 3 || !strings.Contains(string(b), "Only a person") {
		t.Fatalf("%d %s", c.ProcessState.ExitCode(), b)
	}
	m.env = append(m.env, "CLAUDECODE=1")
	if out, code := m.person([]string{"run", "[demo:no-ask] say hello"}); code != 3 || !strings.Contains(out, "belongs to a coding agent") {
		t.Fatal(code, out)
	}
	m.env = m.env[:len(m.env)-1]

	// An agent that tries to sign in, plainly and after cutting itself loose.
	script := m.home + "/agent.sh"
	os.WriteFile(script, []byte(`#!/bin/sh
read line
GATEHOUSE_HOME=`+m.home+`/state `+program+` status 2>&1 | sed 's/^/plain: /'
`+program+` up --no-open 2>&1 | sed 's/^/own: /'
(setsid env -i HOME=$HOME PATH=$PATH GATEHOUSE_HOME=`+m.home+`/state `+program+` up --no-open >`+m.home+`/loose 2>&1 &)
sleep 1
sed 's/^/loose: /' `+m.home+`/loose
echo x >agent.txt
`), 0o755)
	m.env = append(m.env, "GATEHOUSE_COMMAND_AGENT="+script)
	_, address := m.start(openURL, "up", "--no-open")
	p := open(t, address)
	id := p.begin("get in", "command")
	p.until(id, "ready")
	said := mustJSON(p.must("GET", "/api/tasks/"+id, nil))
	if strings.Contains(said, "open?token=") {
		t.Fatal("an agent was given a sign-in: ", said)
	}
	for _, try := range []string{"plain: This command was started by an agent", "own: This command was started by an agent", "loose: This command was started by an agent"} {
		if !strings.Contains(said, try) {
			t.Fatalf("not in what the agent said, so this proves nothing: %s\n%s", try, said)
		}
	}
	if now := m.git("rev-parse", "HEAD"); now != before {
		t.Fatal("something was merged")
	}
}

func mustJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestTeam(t *testing.T) {
	server, laptop := newMachine(t), newMachine(t)
	run, link := server.start(`http://\S+/setup\?token=\S+`, "serve", "--port", "0", "--signup", "invite")
	base := link[:strings.Index(link, "/setup")]
	token := link[strings.Index(link, "=")+1:]
	p := newPage(t, base, "1")
	me := map[string]any{"name": "Ann", "email": "ann@example.com", "password": "correct horse battery", "org_name": "Team"}
	if _, code := p.call("POST", "/api/signup", me); code < 400 {
		t.Fatal("signed up without the link")
	}
	me["setup"] = token
	p.must("POST", "/api/signup", me)
	code := p.must("POST", "/api/runners/code", map[string]any{})["code"].(string)
	if out, c := laptop.out("join", "http://gatehouse.example.com", code); c == 0 || !strings.Contains(out, "https") {
		t.Fatal(out)
	}
	joined, _ := laptop.start("Connected to", "join", base, code, "--yes")
	id := p.begin("say hello", "demo")
	p.allow(id)

	// The laptop goes away and comes back; then the server does.
	joined.stop()
	joined, _ = laptop.start("Connected to", "join")
	p.until(id, "ready")
	backup := t.TempDir() + "/b.tar.gz"
	if out, c := server.out("backup", backup); c != 0 {
		t.Fatal(out)
	}
	run.stop()
	port := base[strings.LastIndex(base, ":")+1:]
	run, _ = server.start("Board: http", "serve", "--port", port, "--signup", "invite")
	p.approve(id)
	if s := laptop.git("log", "-1", "--format=%s"); !strings.Contains(s, "say hello") {
		t.Fatal(s)
	}

	// The server is lost and comes back from the backup, made before the merge.
	run.stop()
	fresh := newMachine(t)
	if out, c := fresh.out("restore", backup); c != 0 {
		t.Fatal(out)
	}
	if out, c := fresh.out("restore", backup); c == 0 {
		t.Fatal("restored over a board: ", out)
	}
	fresh.start("Board: http", "serve", "--port", port, "--signup", "invite")
	p = newPage(t, base, "1")
	p.must("POST", "/api/login", map[string]any{"email": "ann@example.com", "password": "correct horse battery"})
	p.until(id, "merged")
	_ = joined
}

func (m *machine) team(name, base string) *page {
	m.Helper()
	p := newPage(m.T, base, "1")
	p.must("POST", "/api/signup", map[string]any{"name": name, "email": name + "@example.com", "password": "correct horse battery", "org_name": name})
	return p
}

func (p *page) code() string {
	p.Helper()
	return p.must("POST", "/api/runners/code", map[string]any{})["code"].(string)
}

func (m *machine) newProject(name string) {
	m.Helper()
	m.project = filepath.Join(m.TempDir(), name)
	if err := os.Mkdir(m.project, 0o755); err != nil {
		m.Fatal(err)
	}
	if err := os.WriteFile(m.project+"/README.md", []byte(name), 0o644); err != nil {
		m.Fatal(err)
	}
}

func TestOneLaptopTwoTeams(t *testing.T) {
	server, laptop := newMachine(t), newMachine(t)
	_, line := server.start(`Board: http://\S+`, "serve", "--port", "0")
	base := strings.TrimPrefix(line, "Board: ")
	acme, bolt := server.team("acme", base), server.team("bolt", base)

	laptop.newProject("acme-secret")
	secret := laptop.project
	first, _ := laptop.start("Connected to acme", "join", base, acme.code(), "--yes")
	id := acme.begin("[demo:no-ask] ACME plan", "demo")
	acme.until(id, "ready")

	// The second team from a second window, while the first one runs.
	laptop.newProject("bolt-work")
	if out, c := laptop.out("join", base, bolt.code(), "--yes"); c != 0 || !strings.Contains(out, "Connected to bolt") {
		t.Fatal(c, out)
	}
	bid := bolt.begin("[demo:no-ask] BOLT plan", "demo")
	bolt.until(bid, "ready")
	apart := func() {
		t.Helper()
		if s := mustJSON(bolt.must("GET", "/api/state", nil)); strings.Contains(strings.ToLower(s), "acme") {
			t.Fatal("bolt sees acme's: ", s)
		}
		if s := mustJSON(acme.must("GET", "/api/state", nil)); strings.Contains(strings.ToLower(s), "bolt") {
			t.Fatal("acme sees bolt's: ", s)
		}
		if _, c := bolt.call("GET", "/api/tasks/"+id, nil); c < 400 {
			t.Fatal("bolt can open acme's job")
		}
	}
	apart()

	// Nobody at the one can take a folder of the other's, not from the board and not here.
	r := bolt.task(bid)["runner"].(string)
	for _, dir := range []string{secret, filepath.Dir(secret)} {
		if d, c := bolt.call("POST", "/api/projects", map[string]string{"runner": r, "path": dir}); c < 400 {
			t.Fatal("bolt has acme's folder: ", mustJSON(d))
		} else if s := mustJSON(d); dir == secret && !strings.Contains(s, "another team") {
			t.Fatal(s)
		}
	}
	if out, _ := laptop.out("join", "--yes", "--org", "bolt", secret); !strings.Contains(out, "another team") {
		t.Fatal(out)
	}
	apart()

	// Where a folder goes is never a guess.
	laptop.newProject("whose")
	if out, _ := laptop.out("join", "--yes"); !strings.Contains(out, "Not added") {
		t.Fatal(out)
	}
	if out, c := laptop.out("join", "--yes", laptop.project); c == 0 || !strings.Contains(out, "--org") {
		t.Fatal(out)
	}
	if out, c := laptop.out("join", "--yes", "--org", "bolt", laptop.project); c != 0 || !strings.Contains(out, "Project: whose") {
		t.Fatal(out)
	}

	// After a restart one command carries on with both.
	first.stop()
	if out, _ := laptop.out("status"); !strings.Contains(out, "Not connected to acme") || !strings.Contains(out, "BOLT plan") {
		t.Fatal(out)
	}
	both, _ := laptop.start("(?s)Connected to .*Connected to ", "join", "--yes")
	acme.approve(id)
	bolt.approve(bid)
	apart()

	// Joining the same team again keeps the machine and its jobs.
	open := acme.begin("[demo:no-ask] another", "demo")
	acme.until(open, "ready")
	n := len(acme.must("GET", "/api/state", nil)["runners"].([]any))
	if out, c := laptop.out("join", base, acme.code(), "--yes"); c != 0 {
		t.Fatal(out)
	}
	if m := len(acme.must("GET", "/api/state", nil)["runners"].([]any)); m != n {
		t.Fatalf("%d machines, were %d", m, n)
	}
	acme.approve(open)
	both.stop()
}

func TestChecksGetVariablesByName(t *testing.T) {
	server, laptop := newMachine(t), newMachine(t)
	_, line := server.start(`Board: http://\S+`, "serve", "--port", "0")
	base := strings.TrimPrefix(line, "Board: ")
	p := server.team("acme", base)
	laptop.env = append(laptop.env, "PLAIN_ONE=visible-plain", "MY_TOKEN=visible-token")
	laptop.git("init", "-q")
	os.WriteFile(laptop.project+"/check.sh", []byte("echo saw:${PLAIN_ONE:+plain}:${MY_TOKEN:+token}:\necho $MY_TOKEN\nexit 1\n"), 0o644)
	os.WriteFile(laptop.project+"/.gatehouse.json", []byte(`{"checks":[{"name":"env","command":"sh check.sh"}]}`), 0o644)
	laptop.git("add", "-A")
	laptop.git("-c", "user.name=x", "-c", "user.email=x@example.com", "commit", "-qm", "first")
	saw := func(p *page, want string) {
		t.Helper()
		id, got := p.begin("[demo:no-ask] look", "demo"), ""
		eventually(t, "the check to run", func() string {
			d, _ := p.call("GET", "/api/tasks/"+id, nil)
			got = mustJSON(d)
			return regexp.MustCompile(`saw:\w*:\w*:`).FindString(got)
		}, func() string { return got })
		if !strings.Contains(got, want) {
			t.Fatalf("not %s: %s", want, got)
		}
		if strings.Contains(got, "visible-token") {
			t.Fatal("a secret went to the board")
		}
	}
	script := laptop.home + "/agent.sh"
	os.WriteFile(script, []byte("#!/bin/sh\nread line\necho agent:${PLAIN_ONE:+plain}:${MY_TOKEN:+token}:\necho x >>new.txt\n"), 0o755)
	laptop.env = append(laptop.env, "GATEHOUSE_COMMAND_AGENT="+script)
	agentSaw := func(want string) {
		t.Helper()
		id, got := p.begin("look", "command"), ""
		eventually(t, "the agent to say "+want, func() string {
			d, _ := p.call("GET", "/api/tasks/"+id, nil)
			got = mustJSON(d)
			return regexp.MustCompile(`agent:\w*:\w*:`).FindString(got)
		}, func() string { return got })
		if !strings.Contains(got, want) {
			t.Fatalf("not %s: %s", want, got)
		}
	}
	r, _ := laptop.start("Connected to acme", "join", base, p.code(), "--yes")
	saw(p, "saw:::")
	agentSaw("agent:::")
	if out, c := laptop.out("join", "--pass-env", "MY_TOKEN", "--pass-env", "PLAIN_ONE"); c != 0 || !strings.Contains(out, "by name: MY_TOKEN, PLAIN_ONE") {
		t.Fatal(out)
	}
	saw(p, "saw:plain:token:")
	agentSaw("agent:plain::") // never what looks secret
	if out, c := laptop.out("join", "--pass-env", "MY_TOKEN=x"); c == 0 || !strings.Contains(out, "without a value") {
		t.Fatal(out)
	}
	r.stop()
	if out, _ := laptop.out("doctor"); !strings.Contains(out, "acme at "+base) || !strings.Contains(out, "by name: MY_TOKEN, PLAIN_ONE") {
		t.Fatal(out)
	}
	laptop.start("by name: PLAIN_ONE\n", "join", "--no-pass-env", "MY_TOKEN")
	saw(p, "saw:plain::")

	// On one's own board only what looks private is held back, and naming it there says nothing about the team's.
	_, address := laptop.start(openURL, "up", "--no-open")
	own := open(t, address)
	saw(own, "saw:plain::")
	if out, c := laptop.out("up", "--no-open", "--pass-env", "MY_TOKEN"); c != 0 || !strings.Contains(out, "by name: MY_TOKEN\n") {
		t.Fatal(out)
	}
	saw(own, "saw:plain:token:")
	saw(p, "saw:plain::")
}

func TestRemovedMachine(t *testing.T) {
	server, laptop := newMachine(t), newMachine(t)
	_, line := server.start(`Board: http://\S+`, "serve", "--port", "0")
	base := strings.TrimPrefix(line, "Board: ")
	p := server.team("acme", base)
	r, _ := laptop.start("Connected to acme", "join", base, p.code(), "--yes")
	id := p.begin("[demo:no-ask] work", "demo")
	p.until(id, "ready")
	p.must("DELETE", "/api/runners/"+p.task(id)["runner"].(string), nil)
	eventually(t, "the terminal to say it was removed", func() string {
		if s := r.text(); strings.Contains(s, "no longer connected to acme") && strings.Contains(s, "gatehouse join "+base) {
			return s
		}
		return ""
	}, r.text)
	_ = r.Wait()
	if c := r.ProcessState.ExitCode(); c != 1 {
		t.Fatal(c)
	}
	if out, c := laptop.out("join", "--yes"); c != 1 || strings.Contains(out, "Connected to") || !strings.Contains(out, "no longer connected to acme") {
		t.Fatal(c, out)
	}
	code := p.code()
	r, _ = laptop.start("Connected to acme", "join", base, code, "--yes")
	p.approve(id)
	r.stop()
	laptop.start("(?s)already belongs to acme.*Connected to acme", "join", base, code, "--yes") // the same line again
}

// The first versions had one home for all teams, in the folder itself.
func TestOldTeamHomeMoves(t *testing.T) {
	server, laptop := newMachine(t), newMachine(t)
	_, line := server.start(`Board: http://\S+`, "serve", "--port", "0")
	base := strings.TrimPrefix(line, "Board: ")
	p := server.team("acme", base)
	r, _ := laptop.start("Connected to acme", "join", base, p.code(), "--yes")
	id := p.begin("[demo:no-ask] work", "demo")
	p.until(id, "ready")
	r.stop()
	state := laptop.home + "/state"
	homes, _ := filepath.Glob(state + "/join/*/runner.db")
	if len(homes) != 1 {
		t.Fatal(homes)
	}
	home := filepath.Dir(homes[0])
	files, _ := os.ReadDir(home)
	for _, f := range files {
		if err := os.Rename(filepath.Join(home, f.Name()), filepath.Join(state, f.Name())); err != nil {
			t.Fatal(err)
		}
	}
	os.RemoveAll(state + "/join")
	os.WriteFile(state+"/first-use", []byte("join"), 0o600)

	laptop.start("Connected to acme", "join", "--yes")
	p.approve(id)
	if _, err := os.Stat(homes[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(state + "/runner.db"); err == nil {
		t.Fatal("the old one is still there")
	}
}

func TestLongJobInTheTerminal(t *testing.T) {
	m := newMachine(t)
	script := m.home + "/agent.sh"
	os.WriteFile(script, []byte(`#!/bin/sh
read line
i=0
while [ $i -lt 2500 ]; do i=$((i+1)); echo "{\"tool\":{\"name\":\"x\",\"summary\":\"line-$i-\",\"status\":\"ok\"}}"; [ $((i%250)) = 0 ] && sleep 0.3; done
echo x >new.txt
echo LASTWORDS
`), 0o755)
	m.env = append(m.env, "GATEHOUSE_COMMAND_AGENT="+script)
	out, code := m.out("run", "--yes", "--agent", "command", "go")
	for i := 1; i <= 2500; i++ {
		if n := strings.Count(out, fmt.Sprintf("line-%d-", i)); n != 1 {
			t.Fatalf("line %d was shown %d times", i, n)
		}
	}
	if code != 3 || !strings.Contains(out, "LASTWORDS") || !strings.Contains(out, "Ready for you") {
		t.Fatal(code, out[max(0, len(out)-600):])
	}
}

func TestResetPassword(t *testing.T) {
	server := newMachine(t)
	if out, c := server.out("reset-password", "acme@example.com"); c != 1 || !strings.Contains(out, "not running") {
		t.Fatal(out)
	}
	_, line := server.start(`Board: http://\S+`, "serve", "--port", "0")
	base := strings.TrimPrefix(line, "Board: ")
	old := server.team("acme", base)
	if out, c := server.out("reset-password", "nobody@example.com"); c != 1 || strings.Contains(out, "token") {
		t.Fatal(out)
	}
	out, c := server.out("reset-password", "acme@example.com")
	token := regexp.MustCompile(regexp.QuoteMeta(base) + `/reset\?token=(\S+)`).FindStringSubmatch(out)
	if c != 0 || token == nil {
		t.Fatal(out)
	}
	p := newPage(t, base, "1")
	in := map[string]any{"token": token[1], "password": "a whole new password"}
	p.must("POST", "/api/reset", in)
	if _, c := p.call("POST", "/api/reset", in); c < 400 {
		t.Fatal("the link worked twice")
	}
	if _, c := old.call("GET", "/api/state", nil); c != 401 {
		t.Fatal("the old browser is still signed in: ", c)
	}
	fresh := newPage(t, base, "1")
	if _, c := fresh.call("POST", "/api/login", map[string]any{"email": "acme@example.com", "password": "correct horse battery"}); c < 400 {
		t.Fatal("the old password still works")
	}
	fresh.must("POST", "/api/login", map[string]any{"email": "acme@example.com", "password": "a whole new password"})
}

func TestPlainWords(t *testing.T) {
	m := newMachine(t)
	for _, c := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"nonsense"}, 2, "There is no command"},
		{[]string{"run"}, 1, "say what to do"},
		{[]string{"run", "x"}, 1, "git init"},
		{[]string{"join"}, 1, "not connected to a team yet"},
		{[]string{"join", "https://x.example"}, 1, "code is missing"},
		{[]string{"serve", "--listen", "0.0.0.0"}, 1, "--url"},
		{[]string{"serve", "--signup", "maybe"}, 1, "open or invite"},
		{[]string{"restore"}, 1, "say which file"},
		{[]string{"backup"}, 1, "no team board"},
		{[]string{"update"}, 1, "built by hand"},
		{[]string{"doctor"}, 0, "demo agent"},
		{[]string{"status"}, 0, "No open tasks"},
		{[]string{"up", "/nowhere"}, 1, "there is no folder"},
		{[]string{"version"}, 0, "gatehouse dev"},
		{[]string{"--help"}, 0, "gatehouse run"},
	} {
		if out, code := m.out(c.args...); code != c.code || !strings.Contains(out, c.want) {
			t.Errorf("%v: %d %s", c.args, code, out)
		}
	}
	m.env = append(m.env, "GATEHOUSE_STRIPE_KEY=x")
	if out, code := m.out("serve"); code != 1 || !strings.Contains(out, "all three") {
		t.Error(code, out)
	}
	m.env[2] = "PATH=" + filepath.Dir(program) // no git
	if out, code := m.out("up", "--no-open"); code != 1 || !strings.Contains(out, "needs git") {
		t.Error(code, out)
	}
}
