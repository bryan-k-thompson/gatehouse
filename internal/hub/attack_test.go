package hub

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gatehouse/internal/core"
)

func (p *person) myOrg() string {
	p.w.t.Helper()
	return p.ok("GET", "/api/me", nil)["org"].(map[string]any)["id"].(string)
}

func (p *person) me() string {
	p.w.t.Helper()
	return p.ok("GET", "/api/me", nil)["user"].(map[string]any)["id"].(string)
}

func (p *person) invite(email, role string) string {
	p.w.t.Helper()
	link := p.ok("POST", "/api/invites", map[string]any{"email": email, "role": role})["link"].(string)
	_, token, _ := strings.Cut(link, "token=")
	return token
}

// hire brings a new person into p's organisation.
func (p *person) hire(name, role string) *person {
	p.w.t.Helper()
	n := p.w.person()
	n.ok("POST", "/api/invites/accept", map[string]any{"token": p.invite(name+"@x.test", role), "name": name, "password": "a long password"})
	return n
}

// Everything a person can call, aimed at somebody else's ids, answers exactly as it does for ids that never existed.
func TestOtherOrganisationIsInvisible(t *testing.T) {
	w := newWorld(t)
	ann, eve := w.signup("ann"), w.signup("eve")
	a, e := ann.box(), eve.box()
	id := ann.start()
	a.send(a.event(id, core.TaskState, core.StateChange{State: core.Waiting}), a.event(id, core.AskOpened, core.Ask{ID: "secretask", Kind: "question", Title: "?"}))
	a.send(a.event("", core.HistoryImport, core.ImportedItem{Source: "s", Type: "conversation", Ref: "r", Title: "annsecret", Body: json.RawMessage(`{"messages":[]}`)}))
	ann.invite("new@x.test", "member")
	invite := ann.ok("GET", "/api/members", nil)["invites"].([]any)[0].(map[string]any)["id"].(string)

	try := func(real, fake, method, path string, body string) {
		t.Helper()
		status := func(id string) (int, string) {
			var b any
			if body != "" {
				b = json.RawMessage(strings.ReplaceAll(body, "ID", id))
			}
			s, out := eve.raw(method, strings.ReplaceAll(path, "ID", id), b)
			return s, string(out)
		}
		s1, b1 := status(real)
		s2, b2 := status(fake)
		if s1 != s2 || b1 != b2 || strings.Contains(b1, "ann") || (s1 == 200 && !strings.Contains(path, "record")) {
			t.Errorf("%s %s: real %d %s / made up %d %s", method, path, s1, b1, s2, b2)
		}
	}
	for _, c := range [][3]string{{"GET", "", ""}, {"GET", "/diff", ""}, {"GET", "?before=99", ""}, {"POST", "/message", `{"text":"x"}`}, {"POST", "/stop", ""}, {"POST", "/retry", ""},
		{"POST", "/sendback", `{"text":"x"}`}, {"POST", "/approve", `{"head":"h"}`}} {
		try(id, "nosuchtaskid", c[0], "/api/tasks/ID"+c[1], c[2])
	}
	try("secretask", "nosuchask", "POST", "/api/asks/ID", `{"choice":"x","text":"y"}`)
	try(a.id, "r_nosuch", "DELETE", "/api/runners/ID", "")
	try(a.id, "r_nosuch", "POST", "/api/projects", `{"runner":"ID","path":"/x"}`)
	try(a.id, "r_nosuch", "POST", "/api/tasks", `{"runner":"ID","project":"p1","prompt":"x","agent":"demo"}`)
	try(invite, "i_nosuch", "DELETE", "/api/invites/ID", "")
	try(ann.me(), "u_nosuch", "PATCH", "/api/members/ID", `{"role":"viewer"}`)
	try(ann.me(), "u_nosuch", "DELETE", "/api/members/ID", "")
	try(id, "nosuchtaskid", "GET", "/api/record?task=ID", "")
	if eve.ok("GET", "/api/history?q=annsecret", nil)["total"] != 0.0 {
		t.Error("history leaks")
	}
	try("1", "2", "GET", "/api/history/ID", "")

	org := ann.myOrg()
	for _, path := range []string{"/api/me", "/api/state", "/api/stream", "/api/tasks", "/api/tasks/" + id, "/api/record", "/api/record.csv", "/api/members", "/api/org", "/api/billing", "/api/history", "/api/projects", "/api/runners"} {
		for _, o := range []string{org, "o_nosuch", "../" + org, "' or 1=1 --"} {
			eve.org = o
			eve.no(403, "not_member", "GET", path, nil)
			eve.org = ""
			if path != "/api/me" {
				eve.no(403, "not_member", "GET", path+"?org="+strings.NewReplacer(" ", "%20", "'", "%27").Replace(o), nil)
			}
		}
	}
	eve.org = org
	eve.no(403, "not_member", "PATCH", "/api/org", map[string]any{"name": "pwned"})
	eve.no(403, "not_member", "POST", "/api/runners/code", nil)
	eve.no(403, "not_member", "POST", "/api/tasks", map[string]any{"project": "p1", "prompt": "x", "agent": "demo"})
	eve.org = ""

	// Eve's machine, with a real token, aimed at Ann's things.
	live, _ := ann.watch("")
	start := a.only("task.start")
	if s, _ := e.call(t.Context(), "POST", "/runner/ack", map[string]any{"ids": []string{start.ID}}); s != 200 {
		t.Error("ack", s)
	}
	e.send(e.event(id, core.TaskState, core.StateChange{State: core.Ready, Head: "evil"}), e.event(id, core.AgentText, core.TextData{Text: "evil"}))
	a.only("task.start") // still there
	if v := ann.task(id); v["state"] != "waiting" || v["last_text"] != "" {
		t.Errorf("another organisation's machine changed a task: %v", v)
	}
	forged := a.event(id, core.AgentText, core.TextData{Text: "evil"})
	if s, _ := e.call(t.Context(), "POST", "/runner/events", map[string]any{"events": []core.Event{forged}}); s != 400 {
		t.Errorf("events in another machine's name: %d", s)
	}
	a.seq--
	a.send(a.event(id, core.AgentText, core.TextData{Text: "mine"}))
	c := next(t, live, func(c change) bool { return c.Event.Kind == core.AgentText })
	if c.Task["last_text"] != "mine" {
		t.Errorf("stream carried %v", c)
	}
	if !strings.Contains(fmt.Sprint(eve.ok("GET", "/api/state", nil)["tasks"]), "[]") {
		t.Error("eve has tasks")
	}
}

func TestMachinesOfOneOrganisationKeepToTheirOwnTasks(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	a := ann.box()
	id := ann.start()
	start := a.only("task.start").ID
	b := ann.box()
	b.ack(start)
	if a.only("task.start"); len(b.commands(0)) != 0 {
		t.Error("a machine sees another's commands")
	}
	a.ack(start)
	b.send(b.event(id, core.TaskState, core.StateChange{State: core.Ready, Head: "evil"}))
	if v := ann.task(id); v["state"] != "queued" {
		t.Errorf("state %v", v["state"])
	}
	if n := len(ann.ok("GET", "/api/tasks/"+id, nil)["events"].([]any)); n != 1 {
		t.Errorf("%d events shown", n)
	}
	got := make(chan int, 1)
	go func() {
		s, _ := ann.raw("GET", "/api/tasks/"+id+"/diff", nil)
		got <- s
	}()
	c := a.only("diff.get")
	b.call(t.Context(), "POST", "/runner/reply/"+c.ID, map[string]any{"head": "evil"})
	select {
	case s := <-got:
		t.Fatalf("another machine's answer was taken: %d", s)
	case <-time.After(200 * time.Millisecond):
	}
	a.call(t.Context(), "POST", "/runner/reply/"+c.ID, map[string]any{"error": "no such folder"})
	if s := <-got; s != 422 {
		t.Errorf("status %d", s)
	}
}

func TestRemovedPersonIsOutAtOnce(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	bob := ann.hire("bob", "admin")
	b, a := bob.box(), ann.box()
	code := bob.ok("POST", "/api/runners/code", nil)["code"].(string)
	invite := bob.invite("friend@x.test", "admin")
	id := ann.ok("POST", "/api/tasks", map[string]any{"project": "p1", "runner": a.id, "prompt": "x", "agent": "demo"})["id"].(string)
	live, _ := bob.watch("")
	poll := make(chan int, 1)
	go func() { s, _ := b.call(t.Context(), "GET", "/runner/commands?wait=20", nil); poll <- s }()
	diff := make(chan int, 1)
	a.commands(0)
	go func() { s, _ := bob.raw("GET", "/api/tasks/"+id+"/diff", nil); diff <- s }()
	var d core.Command
	for d.Kind != "diff.get" {
		for _, c := range a.commands(5) {
			if c.Kind == "diff.get" {
				d = c
			} else {
				a.ack(c.ID)
			}
		}
	}

	out := ann.ok("DELETE", "/api/members/"+bob.me(), nil)
	if fmt.Sprint(out["machines"]) != "[box]" {
		t.Errorf("machines %v", out)
	}
	a.call(t.Context(), "POST", "/runner/reply/"+d.ID, map[string]any{"head": "secret"})
	if s := <-diff; s != 403 {
		t.Errorf("diff after removal: %d", s)
	}
	select {
	case s := <-poll:
		if s != 401 {
			t.Errorf("their machine's open call: %d", s)
		}
	case <-time.After(3 * time.Second):
		t.Error("their machine is still listening")
	}
	a.send(a.event(id, core.AgentText, core.TextData{Text: "secret"}))
	for c := range live {
		if c.Event.Kind == core.AgentText {
			t.Error("the open stream went on")
		}
	}
	bob.no(403, "no_org", "GET", "/api/state", nil)
	if s, _ := b.call(t.Context(), "POST", "/runner/events", map[string]any{"events": []any{}}); s != 401 {
		t.Errorf("their machine: %d", s)
	}
	if _, s := w.join(code); s != 403 {
		t.Errorf("their join code: %d", s)
	}
	w.person().no(410, "bad_invite", "GET", "/api/invites/"+invite, nil)
}

func TestRolesHold(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	bob, vic, mia := ann.hire("bob", "admin"), ann.hire("vic", "viewer"), ann.hire("mia", "member")
	a := ann.box()
	id := ann.start()
	a.ready(id, "h")
	for _, c := range [][2]string{{"/api/tasks", `{"project":"p1","prompt":"x","agent":"demo"}`}, {"/api/tasks/" + id + "/approve", `{"head":"h"}`}, {"/api/tasks/" + id + "/stop", ""}, {"/api/asks/x", ""},
		{"/api/runners/code", ""}, {"/api/invites", `{"email":"q@x.test"}`}, {"/api/projects", ""}, {"/api/billing/checkout", ""}} {
		vic.no(403, "role", "POST", c[0], json.RawMessage(either(c[1], "{}")))
	}
	if v := vic.task(id); v["can_approve"] != false {
		t.Error("a viewer is offered Approve")
	}
	mia.no(403, "role", "POST", "/api/runners/code", nil)
	mia.no(403, "role", "PATCH", "/api/org", map[string]any{"other_approver": false})
	bob.no(403, "role", "PATCH", "/api/members/"+bob.me(), map[string]any{"role": "owner"})
	bob.no(403, "role", "PATCH", "/api/members/"+ann.me(), map[string]any{"role": "viewer"})
	bob.no(403, "role", "DELETE", "/api/members/"+ann.me(), nil)
	bob.no(403, "role", "POST", "/api/invites", map[string]any{"email": "bob2@x.test", "role": "owner"})
	mia.no(403, "role", "DELETE", "/api/members/"+vic.me(), nil)
	ann.no(409, "last_owner", "DELETE", "/api/members/"+ann.me(), nil)
	ann.no(409, "last_owner", "PATCH", "/api/members/"+ann.me(), map[string]any{"role": "admin"})
	// An invite is only as good as the person who sent it.
	token := bob.invite("late@x.test", "admin")
	code := bob.ok("POST", "/api/runners/code", nil)["code"].(string)
	ann.ok("PATCH", "/api/members/"+bob.me(), map[string]any{"role": "member"})
	w.person().no(410, "bad_invite", "POST", "/api/invites/accept", map[string]any{"token": token, "name": "l", "password": "a long password"})
	if _, s := w.join(code); s != 403 {
		t.Errorf("a join code from someone who may no longer make one: %d", s)
	}
	// And only for the person it was made for.
	eve := w.signup("eve")
	eve.no(403, "other_person", "POST", "/api/invites/accept", map[string]any{"token": ann.invite("carl@x.test", "member")})
}

func TestApprovalNeedsTheRightPerson(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	bob := ann.hire("bob", "member")
	a := ann.box()
	ann.ok("PATCH", "/api/org", map[string]any{"other_approver": true})
	id := ann.start()
	path := "/api/tasks/" + id + "/approve"
	ann.no(409, "head_moved", "POST", path, map[string]any{"head": "h"})
	a.ready(id, "h", "The check test failed")
	ann.no(403, "own_task", "POST", path, map[string]any{"head": "h", "override": "because"})
	if v := ann.task(id); v["can_override"] != false {
		t.Error("the starter is offered Approve")
	}
	if v := bob.task(id); v["can_override"] != true || v["can_approve"] != false {
		t.Errorf("bob sees %v %v", v["can_override"], v["can_approve"])
	}
	bob.no(409, "blocked", "POST", path, map[string]any{"head": "h", "override": "  "})

	// A machine cannot make up an approval, not even with its own signature.
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	fake := core.Proof{ID: "x", Runner: a.id, Task: id, Head: "h", User: bob.me(), Name: "bob", Method: "session", At: time.Now()}
	a.send(a.event(id, core.Approved, core.Approval{Head: "h", Method: "session", Proof: fake.Sign(key)}), a.event(id, core.Approved, core.Approval{Head: "h"}))
	if v := bob.task(id); v["approval"] != nil {
		t.Errorf("a made-up approval is shown: %v", v["approval"])
	}

	var good, late atomic.Int32
	var all sync.WaitGroup
	for range 10 {
		all.Go(func() {
			s, out := bob.do("POST", path, map[string]any{"head": "h", "override": "flaky test"})
			switch {
			case s == 200:
				good.Add(1)
			case out["code"] == "already_approved":
				late.Add(1)
			}
		})
	}
	all.Wait()
	if good.Load() != 1 || late.Load() != 9 {
		t.Errorf("%d approvals, %d refused", good.Load(), late.Load())
	}
	n := 0
	for _, c := range a.commands(0) {
		if c.Kind == "task.approve" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d approvals were sent", n)
	}
	// The code moves: the old approval is worth nothing.
	a.send(a.event(id, core.TaskState, core.StateChange{State: core.Working}))
	a.ready(id, "h2")
	bob.no(409, "head_moved", "POST", path, map[string]any{"head": "h"})
	bob.ok("POST", path, map[string]any{"head": "h2"})
}

func TestOtherWebsitesAndPrograms(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	a := ann.box()
	id := ann.start()
	a.ready(id, "h")
	path := "/api/tasks/" + id + "/approve"
	send := func(change func(*http.Request)) int {
		r := ann.req("POST", path, map[string]any{"head": "h"})
		change(r)
		res, err := ann.c.Do(r)
		must(t, err)
		res.Body.Close()
		return res.StatusCode
	}
	for name, f := range map[string]func(*http.Request){
		"no header":      func(r *http.Request) { r.Header.Del("X-Gatehouse") },
		"wrong header":   func(r *http.Request) { r.Header.Set("X-Gatehouse", "yes") },
		"longer header":  func(r *http.Request) { r.Header.Set("X-Gatehouse", "11") },
		"empty header":   func(r *http.Request) { r.Header.Set("X-Gatehouse", "") },
		"no origin":      func(r *http.Request) { r.Header.Del("Origin") },
		"null origin":    func(r *http.Request) { r.Header.Set("Origin", "null") },
		"other origin":   func(r *http.Request) { r.Header.Set("Origin", "http://evil.test") },
		"other port":     func(r *http.Request) { r.Header.Set("Origin", "http://127.0.0.1:1") },
		"longer origin":  func(r *http.Request) { r.Header.Set("Origin", w.url+".evil.test") },
		"cross-site":     func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		"other port too": func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") },
	} {
		if s := send(f); s != 403 {
			t.Errorf("%s: %d", name, s)
		}
	}
	for _, host := range []string{"evil.test", "evil.test:80", "localhost" + w.url[strings.LastIndex(w.url, ":"):], "127.0.0.1"} {
		if s := send(func(r *http.Request) { r.Host = host; r.Header.Set("Origin", "http://"+host) }); s != 421 {
			t.Errorf("host %s: %d", host, s)
		}
	}

	// Tokens only open their own doors.
	r := ann.req("POST", path, map[string]any{"head": "h"})
	r.Header.Set("Authorization", "Bearer "+a.token)
	res, err := http.DefaultClient.Do(r)
	must(t, err)
	if res.StatusCode != 401 {
		t.Errorf("a machine's token on a person's call: %d", res.StatusCode)
	}
	for _, cookie := range []string{a.token, "", "x"} {
		r := ann.req("GET", "/api/state", nil)
		r.AddCookie(&http.Cookie{Name: cookieName, Value: cookie})
		if res, _ := http.DefaultClient.Do(r); res.StatusCode != 401 {
			t.Errorf("cookie %q: %d", cookie, res.StatusCode)
		}
	}
	if s, _ := ann.raw("GET", "/runner/commands", nil); s != 401 {
		t.Errorf("a person's cookie on a machine's call: %d", s)
	}

	// A sign-in made before does not carry over, and one planted beside ours is not believed.
	eve := w.person()
	r = eve.req("POST", "/api/login", map[string]any{"email": "ann@x.test", "password": "a long password"})
	r.AddCookie(&http.Cookie{Name: cookieName, Value: "planted"})
	res, err = eve.c.Do(r)
	must(t, err)
	mine := ""
	for _, c := range res.Cookies() {
		if c.Name == cookieName {
			mine = c.Value
			if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
				t.Error("weak cookie")
			}
		}
	}
	if res.StatusCode != 200 || mine == "" || mine == "planted" {
		t.Fatalf("sign-in: %d %q", res.StatusCode, mine)
	}
	r = eve.req("GET", "/api/me", nil)
	r.AddCookie(&http.Cookie{Name: cookieName, Value: "planted"})
	if res, _ = eve.c.Do(r); res.StatusCode != 401 {
		t.Errorf("two cookies: %d", res.StatusCode)
	}
	live, _ := eve.watch("")
	eve.ok("POST", "/api/logout", nil)
	for range live {
	}
	r = w.person().req("GET", "/api/me", nil)
	r.AddCookie(&http.Cookie{Name: cookieName, Value: mine})
	if res, _ = http.DefaultClient.Do(r); res.StatusCode != 401 {
		t.Errorf("signed out, but the cookie still works: %d", res.StatusCode)
	}

	res, err = http.Get(w.url + "/")
	must(t, err)
	for k, want := range map[string]string{"X-Frame-Options": "DENY", "Content-Security-Policy": "frame-ancestors 'none'", "X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer"} {
		if !strings.Contains(res.Header.Get(k), want) {
			t.Errorf("%s is %q", k, res.Header.Get(k))
		}
	}
}

func TestGuessing(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	p := w.person()
	for range 10 {
		p.no(401, "bad_login", "POST", "/api/login", map[string]any{"email": "ann@x.test", "password": "wrong"})
	}
	p.no(429, "slow_down", "POST", "/api/login", map[string]any{"email": "ann@x.test", "password": "a long password"})
	p.no(401, "bad_login", "POST", "/api/login", map[string]any{"email": "nobody@x.test", "password": "wrong"})
	code := ann.ok("POST", "/api/runners/code", nil)["code"].(string)
	for range 10 {
		if _, s := w.join("AAAA-AAAA-AAAA-AAAA"); s != 403 {
			t.Error("status", s)
		}
	}
	if _, s := w.join(code); s != 429 {
		t.Error("join codes can be guessed for ever", s)
	}
}

func TestOnceMeansOnce(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	code := ann.ok("POST", "/api/runners/code", nil)["code"].(string)
	invite := ann.invite("bob@x.test", "member")
	reset, err := w.h.ResetPassword(t.Context(), "ann@x.test")
	must(t, err)
	var joined, accepted, changed atomic.Int32
	var all sync.WaitGroup
	for range 8 {
		all.Go(func() {
			if _, s := w.join(code); s == 200 {
				joined.Add(1)
			}
		})
		all.Go(func() {
			if s, _ := w.person().raw("POST", "/api/invites/accept", map[string]any{"token": invite, "name": "bob", "password": "a long password"}); s == 200 {
				accepted.Add(1)
			}
		})
		all.Go(func() {
			if s, _ := w.person().raw("POST", "/api/reset", map[string]any{"token": reset, "password": "a long password"}); s == 200 {
				changed.Add(1)
			}
		})
	}
	all.Wait()
	if joined.Load() != 1 || accepted.Load() != 1 || changed.Load() != 1 {
		t.Errorf("joined %d, accepted %d, changed %d", joined.Load(), accepted.Load(), changed.Load())
	}
}

type sharedLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *sharedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func TestSecretsAreNotKept(t *testing.T) {
	var log sharedLog
	w := newWorld(t, func(c *Config) {
		c.Log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	ann := w.signup("ann")
	b := ann.box()
	code := ann.ok("POST", "/api/runners/code", nil)["code"].(string)
	invite := ann.invite("bob@x.test", "member")
	machine := "the-secret-of-one-machine-0123456789"
	w.join(ann.code(), machine)
	reset, err := w.h.ResetPassword(t.Context(), "ann@x.test")
	must(t, err)
	r := ann.req("GET", "/api/me", nil)
	cookie := ann.c.Jar.Cookies(r.URL)[0].Value
	ann.raw("POST", "/api/tasks", json.RawMessage(`{"prompt":`))
	secrets := []string{"a long password", b.token, code, strings.ReplaceAll(code, "-", ""), invite, cookie, machine, reset}
	n := 0
	must(t, filepath.Walk(w.dir, func(p string, i os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if i.Mode().Perm()&0o077 != 0 && !i.IsDir() {
			t.Errorf("%s can be read by others: %v", p, i.Mode())
		}
		if i.IsDir() {
			return nil
		}
		n++
		f, err := os.ReadFile(p)
		for _, s := range secrets {
			if bytes.Contains(f, []byte(s)) {
				t.Errorf("%s holds a secret", p)
			}
		}
		return err
	}))
	if n < 2 {
		t.Error("looked at nothing")
	}
	log.mu.Lock()
	defer log.mu.Unlock()
	for _, s := range secrets {
		if strings.Contains(log.b.String(), s) {
			t.Error("a secret is in the log")
		}
	}
}

func TestRecordShowsTampering(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	ann.box()
	for range 3 {
		ann.start()
	}
	org := ann.myOrg()
	intact := func() any { return ann.ok("GET", "/api/record", nil)["intact"] }
	if intact() != true {
		t.Fatal("a fresh record is not intact")
	}
	raw, err := sql.Open("sqlite", filepath.Join(w.dir, "orgs", org+".db"))
	must(t, err)
	defer raw.Close()
	if _, err := raw.Exec(`update record set body='{}' where seq=2`); err == nil {
		t.Error("the record can be changed in place")
	}
	exec := func(q string) {
		t.Helper()
		_, err := raw.Exec(q)
		must(t, err)
	}
	exec(`drop trigger record_keep`)
	exec(`drop trigger record_same`)
	exec(`create table keep as select * from record`)
	for _, q := range []string{`update record set body=replace(body,'started','stopped') where seq=2`, `delete from record where seq=2`, `delete from record where seq=(select max(seq) from record)`, `delete from record`} {
		exec(q)
		if intact() != false {
			t.Errorf("not noticed: %s", q)
		}
		exec(`delete from record`)
		exec(`insert into record select * from keep`)
		if intact() != true {
			t.Fatal("not restored")
		}
	}
	res, err := ann.c.Do(ann.req("GET", "/api/record.csv", nil))
	must(t, err)
	b, _ := io.ReadAll(res.Body)
	if n := strings.Count(string(b), "\n"); n != 5 {
		t.Errorf("%d lines in the CSV:\n%s", n, b)
	}
	if cell("=1+1") != "'=1+1" {
		t.Error("formulas")
	}
}

// A new invite-only hub belongs to whoever has the link from its terminal, and to nobody else.
func TestSetupLink(t *testing.T) {
	w := newWorld(t, func(c *Config) { c.OpenSignup = false })
	eve := w.person()
	form := func(setup string) map[string]any {
		return map[string]any{"name": "ann", "email": "ann@x.test", "password": "a long password", "setup": setup}
	}
	if _, out := eve.do("GET", "/api/me", nil); out["signup"] != "setup" {
		t.Errorf("the page is told %v", out)
	}
	eve.no(403, "setup", "POST", "/api/signup", form("")) // no link was made yet: an empty one must not fit
	old, err := w.h.SetupToken(t.Context())
	must(t, err)
	token, err := w.h.SetupToken(t.Context())
	must(t, err)
	eve.no(403, "setup", "POST", "/api/signup", form(""))
	eve.no(403, "setup", "POST", "/api/signup", form("guess"))
	eve.no(403, "setup", "POST", "/api/signup", form(old))
	w.restart()
	var won atomic.Int32
	var all sync.WaitGroup
	for i := range 5 {
		all.Go(func() {
			f := form(token)
			f["email"] = fmt.Sprintf("p%d@x.test", i)
			if s, _ := w.person().do("POST", "/api/signup", f); s == 200 {
				won.Add(1)
			}
		})
	}
	all.Wait()
	if won.Load() != 1 {
		t.Fatalf("%d people claimed the hub", won.Load())
	}
	eve.no(403, "invite_only", "POST", "/api/signup", form(token))
	if again, err := w.h.SetupToken(t.Context()); again != "" || err != nil {
		t.Errorf("a claimed hub offers another link: %q %v", again, err)
	}
	open := newWorld(t)
	if tok, _ := open.h.SetupToken(t.Context()); tok != "" {
		t.Error("an open hub has nothing to claim")
	}
}

// The moment between checking a person and listing their stream is when a removal could miss it.
func TestRemovedWhileAStreamOpens(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	bob := ann.hire("bob", "member")
	id := bob.me()
	o, release, err := w.h.org(ann.myOrg())
	must(t, err)
	defer release()
	o.mu.Lock() // the stream gets as far as putting itself on the list
	got := make(chan int, 1)
	go func() {
		ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
		defer stop()
		res, err := bob.c.Do(bob.req("GET", "/api/stream", nil).WithContext(ctx))
		if err != nil {
			got <- 0
			return
		}
		res.Body.Close()
		got <- res.StatusCode
	}()
	time.Sleep(300 * time.Millisecond)
	_, err = w.h.db.w.Exec(`delete from members where user=?`, id) // removed, and the kick found nothing yet
	o.mu.Unlock()
	must(t, err)
	if s := <-got; s != 403 {
		t.Errorf("a stream opened for someone just removed: %d", s)
	}
}

// A real approval, held by a machine, counts for its own task and version only.
func TestApprovalsCannotBeMoved(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	a := ann.box()
	one, two := ann.start(), ann.start()
	a.ready(one, "h")
	a.ready(two, "h")
	ann.ok("POST", "/api/tasks/"+one+"/approve", map[string]any{"head": "h"})
	var real core.Approval
	for _, c := range a.commands(1) {
		if c.Kind == "task.approve" {
			must(t, json.Unmarshal(c.Data, &real))
		}
	}
	a.send(a.event(two, core.Approved, real))
	if ann.task(two)["approval"] != nil {
		t.Error("an approval was moved to another task")
	}
	a.ready(one, "h2")
	real.Head = "h2"
	a.send(a.event(one, core.Approved, real))
	if ann.task(one)["approval"] != nil {
		t.Error("an approval was moved to another version")
	}
	a.ready(one, "h")
	a.send(a.event(one, core.Approved, real))
	if ann.task(one)["approval"] == nil {
		t.Error("the real one does not count")
	}
}
