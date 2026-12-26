package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"gatehouse/internal/core"
)

func (p *person) code() string { return p.ok("POST", "/api/runners/code", nil)["code"].(string) }

func TestJoiningAgainKeepsTheMachine(t *testing.T) {
	w := newWorld(t)
	ann, eve := w.signup("ann"), w.signup("eve")
	secret := strings.Repeat("s", 43)
	join := func(p *person, secret ...string) *box {
		t.Helper()
		b, s := w.join(p.code(), secret...)
		if s != 200 {
			t.Fatal("join", s)
		}
		return b
	}
	b := join(ann, secret)
	id, open := ann.start(), ann.start()
	b.ready(id, "h")
	b.ack(b.only("task.start").ID)

	// Still connected: same machine, and the old token is worth nothing.
	again := join(ann, secret)
	if again.id != b.id || again.token == b.token {
		t.Fatal("not the same machine, or the same token")
	}
	if s, _ := b.call(t.Context(), "POST", "/runner/events", map[string]any{}); s != 401 {
		t.Errorf("the old token still works: %d", s)
	}
	again.seq = b.seq
	if have := again.send(); have != b.seq {
		t.Errorf("have %d, sent %d", have, b.seq)
	}
	if n := len(ann.ok("GET", "/api/runners", nil)["runners"].([]any)); n != 1 {
		t.Errorf("%d machines on the board", n)
	}

	// Removed: a code alone or the secret alone bring back nothing.
	ann.ok("POST", "/api/tasks/"+id+"/approve", map[string]any{"head": "h"})
	ann.ok("DELETE", "/api/runners/"+b.id, nil)
	ann.no(409, "machine_gone", "POST", "/api/tasks/"+id+"/approve", map[string]any{"head": "h"})
	if _, s := w.join("AAAA-AAAA-AAAA-AAAA", secret); s != 403 {
		t.Errorf("joined with no code: %d", s)
	}
	for _, other := range []*box{join(ann), join(ann, strings.Repeat("x", 43)), join(ann, b.id+strings.Repeat("s", 43-len(b.id))), join(eve, secret)} {
		if other.id == b.id {
			t.Error("took over a machine without its secret, or from another organisation")
		}
	}
	if _, s := w.join(ann.code(), "short"); s != 400 {
		t.Errorf("a weak secret: %d", s)
	}
	back := join(ann, secret)
	back.seq = b.seq
	if back.id != b.id {
		t.Fatal("a new machine")
	}
	if v := ann.task(id); v["can_approve"] != true {
		t.Errorf("the approval of before the machine was removed still counts: %v", v)
	}
	// What waited goes on, but no approval from before.
	var kinds []string
	for _, c := range back.commands(0) {
		kinds = append(kinds, c.Kind+" "+c.Task)
	}
	if fmt.Sprint(kinds) != "[task.start "+open+"]" {
		t.Errorf("waiting: %v", kinds)
	}
	ann.ok("POST", "/api/tasks/"+id+"/approve", map[string]any{"head": "h"})
	back.only("task.approve")
	back.ready(open, "h2")
	w.restart()
	ann.ok("POST", "/api/tasks/"+open+"/approve", map[string]any{"head": "h2"})
	if v := ann.task(id); v["can_approve"] == true {
		t.Error("the new approval was forgotten")
	}

	// A removal that is still tidying up when the machine is back already leaves it alone.
	o, release, err := w.h.org(ann.myOrg())
	must(t, err)
	defer release()
	o.dropRunner(back.id)
	back.send()
}

func TestPeekUsesNothingUp(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	code := ann.code()
	for range 3 {
		s, out := (&box{w: w}).call(context.Background(), "POST", "/runner/join", map[string]any{"code": code, "peek": true})
		if s != 200 || !strings.Contains(string(out), ann.myOrg()) || !strings.Contains(string(out), "ann org") || strings.Contains(string(out), "token") {
			t.Fatalf("%d %s", s, out)
		}
	}
	b, s := w.join(code)
	if s != 200 {
		t.Fatal("the code was used up by looking")
	}
	if s, _ := (&box{w: w}).call(context.Background(), "POST", "/runner/join", map[string]any{"code": code, "peek": true}); s != 403 {
		t.Errorf("a used code: %d", s)
	}
	_, out := b.call(t.Context(), "POST", "/runner/events", map[string]any{"events": []core.Event{}})
	if !strings.Contains(string(out), ann.myOrg()) {
		t.Errorf("hello: %s", out)
	}
}

func TestStopWins(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	b := ann.box()
	id := ann.start()
	b.ready(id, "h")
	b.ack(b.only("task.start").ID)
	// The machine has not heard of the approval yet: it never will.
	ann.ok("POST", "/api/tasks/"+id+"/approve", map[string]any{"head": "h"})
	ann.ok("POST", "/api/tasks/"+id+"/stop", nil)
	if c := b.commands(0); len(c) != 1 || c[0].Kind != "task.stop" {
		t.Errorf("waiting: %v", c)
	}
	w.restart()
	if v := ann.task(id); v["can_approve"] != true {
		t.Errorf("the approval came back: %v", v)
	}
	b.send(b.event(id, core.TaskState, core.StateChange{State: core.Merging, Head: "h"}))
	ann.ok("POST", "/api/tasks/"+id+"/stop", nil)
	for _, name := range []string{"message", "retry", "sendback"} {
		if s, out := ann.do("POST", "/api/tasks/"+id+"/"+name, map[string]any{"text": "x"}); s != 409 || !strings.Contains(out["error"].(string), "being merged right now") {
			t.Errorf("%s: %d %v", name, s, out)
		}
	}
	b.send(b.event(id, core.Merged, core.MergeResult{Base: "main", Commit: "c"}))
	for _, name := range []string{"message", "stop", "retry", "sendback"} {
		if s, out := ann.do("POST", "/api/tasks/"+id+"/"+name, map[string]any{"text": "x"}); s != 409 || !strings.Contains(out["error"].(string), "already merged") {
			t.Errorf("%s: %d %v", name, s, out)
		}
	}
}

func TestFollowALongTask(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	b := ann.box()
	id := ann.start()
	const lines = 2300
	send := func(from, to int) {
		var evs []core.Event
		for i := from; i < to; i++ {
			evs = append(evs, b.event(id, core.AgentText, core.TextData{Text: fmt.Sprint("line ", i)}))
		}
		for len(evs) > 0 {
			n := min(len(evs), 500)
			b.send(evs[:n]...)
			evs = evs[n:]
		}
	}
	send(0, lines)
	seen, after, more := 0, 0.0, true
	read := func() {
		t.Helper()
		for more = true; more; {
			out := ann.ok("GET", fmt.Sprintf("/api/tasks/%s?after=%d", id, int64(after)), nil)
			for _, e := range out["events"].([]any) {
				d, _ := json.Marshal(e.(map[string]any)["data"])
				if e.(map[string]any)["kind"] != "agent.text" {
					continue
				}
				if want := fmt.Sprintf("line %d\"", seen); !strings.Contains(string(d), want) {
					t.Fatalf("got %s, want %s", d, want)
				}
				seen++
			}
			after, more = out["last"].(float64), out["more"].(bool)
		}
	}
	read()
	send(lines, lines+3)
	read()
	read()
	if seen != lines+3 {
		t.Errorf("saw %d of %d lines", seen, lines+3)
	}
	out := ann.ok("GET", "/api/tasks/"+id, nil)
	if n := len(out["events"].([]any)); n != 1000 || out["last"] != after || out["more"] != true {
		t.Errorf("newest page: %d events, last %v, more %v", n, out["last"], out["more"])
	}
	ann.no(400, "bad_request", "GET", "/api/tasks/"+id+"?after=x", nil)
}
