package hub

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"gatehouse/internal/core"
)

// ---- A running hub, a person and a pretend machine ----

type world struct {
	t   testing.TB
	h   *Hub
	url string
	dir string
	c   Config
	srv *http.Server
	log *bytes.Buffer
}

func newWorld(t testing.TB, change ...func(*Config)) *world {
	w := &world{t: t, dir: t.TempDir()}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	w.url = "http://" + l.Addr().String()
	w.c = Config{Dir: w.dir, Mode: "team", URL: w.url, OpenSignup: true, Web: fstest.MapFS{"index.html": {Data: []byte("<!doctype html>page")}, "js/a.js": {Data: []byte("1")}}}
	for _, f := range change {
		f(&w.c)
	}
	w.start(l)
	t.Cleanup(func() { w.stop() })
	return w
}

func (w *world) start(l net.Listener) {
	h, err := Open(w.c)
	must(w.t, err)
	w.h, w.srv = h, h.Server()
	go w.srv.Serve(l)
}

func (w *world) stop() {
	if w.h != nil {
		must(w.t, w.h.Close())
		w.srv.Close()
		w.h = nil
	}
}

func (w *world) restart() {
	w.stop()
	l, err := net.Listen("tcp", strings.TrimPrefix(w.url, "http://"))
	must(w.t, err)
	w.start(l)
	http.DefaultClient.CloseIdleConnections() // a call must not go out on a connection to the hub that has gone
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type person struct {
	w   *world
	c   *http.Client
	org string
	key string
}

func (w *world) person() *person {
	jar, _ := cookiejar.New(nil)
	return &person{w: w, c: &http.Client{Jar: jar}, key: "1"}
}

func (w *world) signup(name string) *person {
	p := w.person()
	p.ok("POST", "/api/signup", map[string]any{"name": name, "email": name + "@x.test", "password": "a long password", "org_name": name + " org"})
	return p
}

func (p *person) do(method, path string, body any) (int, map[string]any) {
	p.w.t.Helper()
	status, b := p.raw(method, path, body)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return status, out
}

func (p *person) req(method, path string, body any) *http.Request {
	b, _ := json.Marshal(body)
	if body == nil {
		b = nil
	}
	r, err := http.NewRequest(method, p.w.url+path, bytes.NewReader(b))
	must(p.w.t, err)
	r.Header.Set("X-Gatehouse", p.key)
	r.Header.Set("Origin", p.w.url)
	if p.org != "" {
		r.Header.Set("X-Org", p.org)
	}
	return r
}

func (p *person) raw(method, path string, body any) (int, []byte) {
	p.w.t.Helper()
	res, err := p.c.Do(p.req(method, path, body))
	must(p.w.t, err)
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, b
}

func (p *person) ok(method, path string, body any) map[string]any {
	p.w.t.Helper()
	s, out := p.do(method, path, body)
	if s != 200 {
		p.w.t.Fatalf("%s %s: %d %v", method, path, s, out)
	}
	return out
}

func (p *person) no(status int, code, method, path string, body any) {
	p.w.t.Helper()
	s, out := p.do(method, path, body)
	if s != status || out["code"] != code {
		p.w.t.Errorf("%s %s: got %d %v, want %d %s", method, path, s, out, status, code)
	}
}

// box is a pretend machine: it does what the engine does on the wire, and no more.
type box struct {
	w               *world
	id, token, hubK string
	mu              sync.Mutex
	seq             int64
}

func (w *world) join(code string, secret ...string) (*box, int) {
	b, _ := json.Marshal(map[string]any{"code": code, "secret": strings.Join(secret, ""), "info": core.RunnerInfo{Name: "box", OS: "linux", Projects: []core.Project{{ID: "p1", Name: "shop", Base: "main"}}}})
	res, err := http.Post(w.url+"/runner/join", "application/json", bytes.NewReader(b))
	must(w.t, err)
	defer res.Body.Close()
	var out struct{ Runner, Token, Hub_key string }
	_ = json.NewDecoder(res.Body).Decode(&out)
	return &box{w: w, id: out.Runner, token: out.Token, hubK: out.Hub_key}, res.StatusCode
}

func (p *person) box() *box {
	p.w.t.Helper()
	b, s := p.w.join(p.ok("POST", "/api/runners/code", nil)["code"].(string))
	if s != 200 {
		p.w.t.Fatal("join", s)
	}
	return b
}

func (b *box) call(ctx context.Context, method, path string, body any) (int, []byte) {
	x, _ := json.Marshal(body)
	r, _ := http.NewRequestWithContext(ctx, method, b.w.url+path, bytes.NewReader(x))
	r.Header.Set("Authorization", "Bearer "+b.token)
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		return 0, nil
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, out
}

func (b *box) event(task string, kind core.Kind, data any) core.Event {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seq++
	d, _ := json.Marshal(data)
	return core.Event{ID: fmt.Sprint("e", b.seq), Runner: b.id, Seq: b.seq, Task: task, Kind: kind, At: time.Now().UTC(), Actor: core.Actor{Type: "agent", ID: "demo"}, Data: d}
}

func (b *box) send(evs ...core.Event) int64 {
	b.w.t.Helper()
	s, out := b.call(b.w.t.Context(), "POST", "/runner/events", map[string]any{"events": evs})
	if s != 200 {
		b.w.t.Fatalf("events: %d %s", s, out)
	}
	var r struct{ Have int64 }
	_ = json.Unmarshal(out, &r)
	return r.Have
}

func (b *box) commands(wait int) []core.Command {
	b.w.t.Helper()
	s, out := b.call(b.w.t.Context(), "GET", fmt.Sprintf("/runner/commands?wait=%d", wait), nil)
	if s != 200 {
		b.w.t.Fatalf("commands: %d %s", s, out)
	}
	var r struct{ Commands []core.Command }
	must(b.w.t, json.Unmarshal(out, &r))
	return r.Commands
}

func (b *box) ack(ids ...string) {
	if s, out := b.call(b.w.t.Context(), "POST", "/runner/ack", map[string]any{"ids": ids}); s != 200 {
		b.w.t.Fatalf("ack: %d %s", s, out)
	}
}

func (p *person) task(id string) map[string]any {
	p.w.t.Helper()
	return p.ok("GET", "/api/tasks/"+id, nil)["task"].(map[string]any)
}

func (p *person) start() string {
	p.w.t.Helper()
	return p.ok("POST", "/api/tasks", map[string]any{"project": "p1", "prompt": "add a file", "agent": "demo"})["id"].(string)
}

// ready brings a new task to the point where a person can approve it.
func (b *box) ready(id, head string, blockers ...string) {
	b.send(b.event(id, core.TaskState, core.StateChange{State: core.Working}),
		b.event(id, core.TaskState, core.StateChange{State: core.Checking, Head: head}),
		b.event(id, core.CheckDone, core.CheckResult{Name: "test", Head: head, OK: len(blockers) == 0}),
		b.event(id, core.ReviewDone, core.ReviewResult{Head: head, Agent: "demo", Complete: true}),
		b.event(id, core.TaskState, core.StateChange{State: core.Ready, Head: head, Blockers: blockers}))
}

func (b *box) only(kind string) core.Command {
	b.w.t.Helper()
	for _, c := range b.commands(5) {
		if c.Kind == kind {
			return c
		}
	}
	b.w.t.Fatalf("no %s command came", kind)
	return core.Command{}
}

type change struct {
	id    string
	kind  string
	Event core.Event     `json:"event"`
	Task  map[string]any `json:"task"`
}

// watch follows the live stream until the test ends or the hub closes it.
func (p *person) watch(query string) (<-chan change, func()) {
	p.w.t.Helper()
	ctx, stop := context.WithCancel(p.w.t.Context())
	res, err := p.c.Do(p.req("GET", "/api/stream?"+query, nil).WithContext(ctx))
	must(p.w.t, err)
	if res.StatusCode != 200 {
		p.w.t.Fatalf("stream: %d", res.StatusCode)
	}
	ch := make(chan change, 10000)
	go func() {
		defer close(ch)
		defer res.Body.Close()
		in := bufio.NewScanner(res.Body)
		in.Buffer(nil, 1<<20)
		var c change
		for in.Scan() {
			k, v, _ := strings.Cut(in.Text(), ": ")
			switch k {
			case "event":
				c.kind = v
			case "id":
				c.id = v
			case "data":
				_ = json.Unmarshal([]byte(v), &c)
				ch <- c
				c = change{}
			}
		}
	}()
	return ch, stop
}

func next(t testing.TB, ch <-chan change, want func(change) bool) change {
	t.Helper()
	limit := time.After(5 * time.Second)
	for {
		select {
		case c, ok := <-ch:
			if !ok {
				t.Fatal("the stream ended")
			}
			if want(c) {
				return c
			}
		case <-limit:
			t.Fatal("nothing came on the stream")
		}
	}
}

// ---- The first full path ----

func TestWholePath(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	b := ann.box()
	live, _ := ann.watch("")
	id := ann.start()
	next(t, live, func(c change) bool { return c.Event.Kind == core.TaskCreated && c.Task["id"] == id })

	start := b.only("task.start")
	var spec core.TaskSpec
	must(t, json.Unmarshal(start.Data, &spec))
	if spec.ID != id || spec.Runner != b.id || start.Actor.Name != "ann" {
		t.Fatalf("bad start command %+v %+v", start, spec)
	}
	b.send(b.event(id, core.TaskCreated, spec), b.event(id, core.TaskState, core.StateChange{State: core.Waiting}),
		b.event(id, core.AskOpened, core.Ask{ID: "q1", Kind: "permission", Title: "Run a command?", Detail: "ls", Choices: []string{"allow", "deny"}}))
	b.ack(start.ID)
	next(t, live, func(c change) bool { return c.Event.Kind == core.AskOpened && len(c.Task["asks"].([]any)) == 1 })

	ann.no(400, "bad_choice", "POST", "/api/asks/q1", map[string]any{"choice": "maybe"})
	ann.ok("POST", "/api/asks/q1", map[string]any{"choice": "allow"})
	ann.no(409, "answered", "POST", "/api/asks/q1", map[string]any{"choice": "deny"})
	b.ack(b.only("ask.answer").ID)

	head := strings.Repeat("a", 40)
	b.ready(id, head)
	next(t, live, func(c change) bool { return c.Task["can_approve"] == true })
	ann.no(409, "head_moved", "POST", "/api/tasks/"+id+"/approve", map[string]any{"head": "old"})
	ann.ok("POST", "/api/tasks/"+id+"/approve", map[string]any{"head": head})
	ann.no(409, "already_approved", "POST", "/api/tasks/"+id+"/approve", map[string]any{"head": head})
	if ann.task(id)["can_approve"] != false {
		t.Error("still approvable after approving")
	}

	cmd := b.only("task.approve")
	var a core.Approval
	must(t, json.Unmarshal(cmd.Data, &a))
	p, err := core.VerifyProof(b.hubK, a.Proof)
	must(t, err)
	if p.Task != id || p.Head != head || p.Runner != b.id || p.Name != "ann" || p.Method != "session" {
		t.Fatalf("bad proof %+v", p)
	}
	b.send(b.event(id, core.Approved, a), b.event(id, core.TaskState, core.StateChange{State: core.Merging}),
		b.event(id, core.Merged, core.MergeResult{Head: head, Commit: "c1", Base: "main"}))
	b.ack(cmd.ID)
	v := ann.task(id)
	if v["state"] != "merged" || v["approval"].(map[string]any)["user"] != "ann" {
		t.Fatalf("not merged: %v", v)
	}

	rec := ann.ok("GET", "/api/record?task="+id, nil)
	var kinds []string
	for _, e := range rec["entries"].([]any) {
		kinds = append(kinds, e.(map[string]any)["kind"].(string))
	}
	if got := strings.Join(kinds, " "); got != "merged approved answered started" || rec["intact"] != true {
		t.Errorf("record: %s intact=%v", got, rec["intact"])
	}
}

func TestDiffIsLive(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	b := ann.box()
	id := ann.start()
	b.ack(b.only("task.start").ID)
	go func() {
		c := b.only("diff.get")
		b.call(t.Context(), "POST", "/runner/reply/"+c.ID, map[string]any{"head": "h", "files": []any{map[string]any{"path": "a.txt", "patch": "+hi"}}})
	}()
	d := ann.ok("GET", "/api/tasks/"+id+"/diff", nil)
	if d["files"].([]any)[0].(map[string]any)["patch"] != "+hi" {
		t.Errorf("diff %v", d)
	}
}

func TestNothingLostOverRestart(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	b := ann.box()
	id := ann.start()
	b.ack(b.only("task.start").ID)
	b.ready(id, "h1")
	b.send(b.event(id, core.AgentUsage, core.UsageData{InputTokens: 5}))
	ann.ok("POST", "/api/tasks/"+id+"/approve", map[string]any{"head": "h1"})
	before := ann.task(id)

	// As after a power cut: the worked-out board was never saved, only the log is there.
	o, release, err := w.h.org(ann.ok("GET", "/api/me", nil)["org"].(map[string]any)["id"].(string))
	must(t, err)
	path := o.db
	must(t, path.tx(t.Context(), func(*sql.Tx) error { return nil }))
	release()
	must(t, os.RemoveAll(w.dir+"-copy"))
	must(t, os.CopyFS(w.dir+"-copy", os.DirFS(w.dir)))
	t.Cleanup(func() { os.RemoveAll(w.dir + "-copy") })
	w.stop()
	w.c.Dir = w.dir + "-copy"
	l, err := net.Listen("tcp", strings.TrimPrefix(w.url, "http://"))
	must(t, err)
	w.start(l)

	after := ann.task(id)
	x, _ := json.Marshal(before)
	y, _ := json.Marshal(after)
	if string(x) != string(y) {
		t.Errorf("changed over a restart:\n%s\n%s", x, y)
	}
	ann.no(409, "already_approved", "POST", "/api/tasks/"+id+"/approve", map[string]any{"head": "h1"})
	b.only("task.approve")
	w.restart() // and once more with a saved board
	z, _ := json.Marshal(ann.task(id))
	if string(z) != string(x) {
		t.Errorf("changed over a second restart:\n%s\n%s", x, z)
	}
	if have := b.send(); have != b.seq {
		t.Errorf("have %d of %d", have, b.seq)
	}
}

// Saved tasks only spare the hub work: one that is missing, unreadable, too old or too new is made again from the log.
func TestSavedTasksAreChecked(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	b := ann.box()
	var ids []string
	for range 5 {
		id := ann.start()
		ids = append(ids, id)
		b.send(b.event(id, core.AgentUsage, core.UsageData{InputTokens: 1}))
		b.ready(id, "h", "a blocker")
	}
	board := func() string {
		v := ann.ok("GET", "/api/state", nil)
		out, _ := json.Marshal([]any{v["tasks"], v["seq"]})
		return string(out)
	}
	before, org := board(), ann.myOrg()
	for _, harm := range []string{
		`delete from tasks`,
		`delete from tasks where id='` + ids[0] + `'`,
		`update tasks set body='{"task":' where id='` + ids[1] + `'`,
		`update tasks set body='{}' where id='` + ids[1] + `'`,
		`update tasks set pos=pos+1000 where id='` + ids[2] + `'`,
		`insert into tasks select 'ghost', pos, replace(body, id, 'ghost') from tasks where id='` + ids[3] + `'`,
	} {
		w.stop()
		d, err := openDB(filepath.Join(w.dir, "orgs", org+".db"), orgSteps)
		must(t, err)
		_, err = d.w.Exec(harm)
		must(t, err)
		must(t, d.close())
		w.restart()
		if after := board(); after != before {
			t.Errorf("after %s:\n%s\n%s", harm, before, after)
		}
	}
}

func TestEventsTwiceAndGaps(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	b := ann.box()
	id := ann.start()
	one, two, three := b.event(id, core.AgentUsage, core.UsageData{InputTokens: 1}), b.event(id, core.AgentUsage, core.UsageData{InputTokens: 1}), b.event(id, core.AgentUsage, core.UsageData{InputTokens: 1})
	if h := b.send(one, three); h != 1 {
		t.Errorf("have %d after a gap", h)
	}
	if h := b.send(one, two, two, three); h != 3 {
		t.Errorf("have %d", h)
	}
	b.send(one, two, three)
	if u := ann.task(id)["usage"].(map[string]any)["input_tokens"]; u != 3.0 {
		t.Errorf("counted %v", u)
	}
}

func TestStreamResumes(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	b := ann.box()
	id := ann.start()
	live, stop := ann.watch("")
	b.send(b.event(id, core.AgentText, core.TextData{Text: "one"}))
	c := next(t, live, func(c change) bool { return c.Event.Kind == core.AgentText })
	stop()
	for i := range 50 {
		b.send(b.event(id, core.AgentText, core.TextData{Text: fmt.Sprint(i)}))
	}
	live, _ = ann.watch("after=" + c.id)
	b.send(b.event(id, core.AgentText, core.TextData{Text: "end"}))
	n := 0
	next(t, live, func(c change) bool { n++; return string(c.Event.Data) == `{"text":"end"}` })
	if n != 51 {
		t.Errorf("got %d of 51", n)
	}
	thin, _ := ann.watch("focus=&after=" + c.id)
	next(t, thin, func(c change) bool { return c.Task["last_text"] == "end" })
	far, _ := ann.watch("after=999999")
	next(t, far, func(c change) bool { return c.kind == "reload" })
}

func TestLocalMode(t *testing.T) {
	w := newWorld(t, func(c *Config) { c.Mode = "local" })
	tok, err := w.h.LocalToken(t.Context())
	must(t, err)
	me := w.person()
	me.c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := me.c.Get(w.url + "/open?next=//evil.test&token=" + tok)
	must(t, err)
	u, _ := url.Parse(res.Header.Get("Location"))
	if res.StatusCode != 303 || u.Host != "" || u.Path != "/" {
		t.Fatalf("%d %s", res.StatusCode, u)
	}
	me.no(401, "open_link", "GET", "/api/me", nil) // the cookie alone, as another port on this machine would have it
	me.no(401, "open_link", "POST", "/api/tasks", nil)
	key := strings.TrimPrefix(u.Fragment, "key=")
	for _, wrong := range []string{"", key[:len(key)-1], key + "x", strings.ToLower(key), hash(key)} {
		me.key = wrong
		me.no(401, "open_link", "GET", "/api/me", nil)
		for _, path := range []string{"/api/tasks", "/api/logout"} {
			if s, _ := me.raw("POST", path, map[string]any{}); s != 401 && s != 403 {
				t.Errorf("page key %q on %s: %d", wrong, path, s)
			}
		}
	}
	me.key = key
	me.ok("GET", "/api/me", nil)
	if s, _ := w.person().raw("GET", "/open?token="+tok, nil); s != 410 {
		t.Errorf("the link worked twice: %d", s)
	}
	code, err := w.h.LocalJoinCode(t.Context())
	must(t, err)
	b, s := w.join(code)
	if s != 200 {
		t.Fatal("join", s)
	}
	id := me.start()
	b.ready(id, "h")
	me.ok("POST", "/api/tasks/"+id+"/approve", map[string]any{"head": "h"})
	me.no(404, "not_found", "POST", "/api/signup", map[string]any{})
}

func TestSilenceIsNoticed(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	b := ann.box()
	id := ann.start()
	b.send(b.event(id, core.TaskState, core.StateChange{State: core.Working}))
	o, release, err := w.h.org(ann.myOrg())
	must(t, err)
	defer release()
	see := func(after time.Duration) (any, any) {
		t.Helper()
		must(t, o.listen(time.Now().Add(after)))
		v := ann.task(id)
		return v["quiet_since"], v["offline"]
	}
	if since, _ := see(30 * time.Second); since != nil {
		t.Errorf("quiet too soon: %v", since)
	}
	if since, off := see(2 * time.Minute); since == nil || off != true {
		t.Errorf("machine gone: %v %v", since, off)
	}
	b.ack(b.only("task.start").ID)
	go b.call(t.Context(), "GET", "/runner/commands?wait=3", nil)
	time.Sleep(300 * time.Millisecond)
	if since, _ := see(2 * time.Minute); since != nil {
		t.Errorf("machine back: %v", since)
	}
	if since, off := see(11 * time.Minute); since == nil || off != nil {
		t.Errorf("agent silent: %v %v", since, off)
	}
	b.send(b.event(id, core.AgentText, core.TextData{Text: "hi"}))
	if v := ann.task(id); v["quiet_since"] != nil {
		t.Error("still quiet after it spoke")
	}
}
