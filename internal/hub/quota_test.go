package hub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gatehouse/internal/core"
)

func TestLimitsStopOnlyNewThings(t *testing.T) {
	w := newWorld(t, func(c *Config) { c.Limits = Limits{People: 2, Machines: 1, Tasks: 2, Imports: 3} })
	ann := w.signup("ann")
	late := ann.invite("late@x.test", "viewer")
	ann.hire("bob", "member")
	b := ann.box()
	if _, s := w.join(ann.ok("POST", "/api/runners/code", nil)["code"].(string)); s != 409 {
		t.Errorf("a second machine: %d", s)
	}
	w.person().no(409, "limit", "POST", "/api/invites/accept", map[string]any{"token": late, "name": "l", "password": "a long password"})
	ann.no(409, "limit", "POST", "/api/invites", map[string]any{"email": "more@x.test"})
	_, two := ann.start(), ann.start()
	ann.no(409, "limit", "POST", "/api/tasks", map[string]any{"project": "p1", "prompt": "x", "agent": "demo"})
	b.send(b.event(two, core.TaskState, core.StateChange{State: core.Stopped}))
	ann.start()
	for i := range 5 {
		b.send(b.event("", core.HistoryImport, core.ImportedItem{Source: "s", Type: "conversation", Ref: fmt.Sprint(i % 4), Title: "t"}))
	}
	if h := ann.ok("GET", "/api/history", nil); h["total"] != 3.0 || h["left_out"] != 1.0 {
		t.Errorf("imports: %v left out %v", h["total"], h["left_out"])
	}
}

// Full: nothing new starts, and everything that exists can still be read, approved and taken away.
func TestFullStorage(t *testing.T) {
	w := newWorld(t, func(c *Config) { c.Limits = Limits{Bytes: 400 << 10} })
	ann := w.signup("ann")
	b := ann.box()
	id, old := ann.start(), ann.start()
	b.ready(id, "h")
	b.send(b.event(old, core.AgentUsage, core.UsageData{InputTokens: 7}), b.event(old, core.TaskState, core.StateChange{State: core.Stopped, Reason: "done"}))
	o, release, err := w.h.org(ann.myOrg())
	must(t, err)
	defer release()
	status := 200
	for i := 0; status == 200 && i < 100; i++ {
		b.send(b.event(old, core.AgentText, core.TextData{Text: strings.Repeat("words ", 2000)}))
		o.measure()
		e := b.event(old, core.AgentText, core.TextData{Text: "more"})
		status, _ = b.call(t.Context(), "POST", "/runner/events", map[string]any{"events": []core.Event{e}})
		if status != 200 {
			b.seq-- // the machine keeps it
		}
	}
	if status != 507 {
		t.Fatalf("storage never fills: %d", status)
	}
	ann.no(409, "limit", "POST", "/api/tasks", map[string]any{"project": "p1", "prompt": "x", "agent": "demo"})
	if n := ann.ok("GET", "/api/org", nil)["usage"].(map[string]any)["notices"].([]any); len(n) != 1 {
		t.Errorf("notices %v", n)
	}
	for _, path := range []string{"/api/state", "/api/tasks/" + old, "/api/record", "/api/record.csv", "/api/history", "/api/members"} {
		if s, _ := ann.raw("GET", path, nil); s != 200 {
			t.Errorf("%s: %d", path, s)
		}
	}
	ann.ok("POST", "/api/tasks/"+id+"/approve", map[string]any{"head": "h"})

	if freed := ann.ok("POST", "/api/org/tidy", map[string]any{"days": 0})["freed"].(float64); freed < 100<<10 {
		t.Errorf("freed only %v", freed)
	}
	before, _ := json.Marshal(ann.task(old))
	if have := b.send(b.event(id, core.TaskState, core.StateChange{State: core.Merging})); have != b.seq {
		t.Errorf("after tidying the hub has %d of %d", have, b.seq)
	}
	w.restart()
	after, _ := json.Marshal(ann.task(old))
	if string(before) != string(after) {
		t.Errorf("tidying changed the task:\n%s\n%s", before, after)
	}
	if have := b.send(); have != b.seq {
		t.Errorf("after a restart the hub has %d of %d", have, b.seq)
	}
	ann.start()
}

// Tidying takes events out of the log, so what they added up to must be safe before that, also when power goes right after.
func TestTidyThenPowerCut(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	b := ann.box()
	id := ann.start()
	b.send(b.event(id, core.AgentUsage, core.UsageData{InputTokens: 7}), b.event(id, core.TaskState, core.StateChange{State: core.Stopped}),
		b.event(id, core.AgentText, core.TextData{Text: "bye"}))
	before, _ := json.Marshal(ann.task(id))
	ann.ok("POST", "/api/org/tidy", map[string]any{"days": 0})
	if n := len(ann.ok("GET", "/api/tasks/"+id, nil)["events"].([]any)); n != 3 { // created, stopped, and the machine's newest
		t.Errorf("%d events left", n)
	}
	var file bytes.Buffer // the files as they are at this moment, with nothing written on the way out
	_, err := Backup(t.Context(), w.dir, &file)
	must(t, err)
	fresh := filepath.Join(t.TempDir(), "hub")
	_, err = Restore(t.Context(), &file, fresh)
	must(t, err)
	w.moveTo(fresh)
	ann.login("ann")
	if after, _ := json.Marshal(ann.task(id)); string(before) != string(after) {
		t.Errorf("changed:\n%s\n%s", before, after)
	}
	if have := b.send(); have != b.seq {
		t.Errorf("have %d of %d", have, b.seq)
	}
}

func TestHugeEventsAreShortened(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	b := ann.box()
	id := ann.start()
	b.send(b.event(id, core.AgentText, core.TextData{Text: strings.Repeat("y", 3<<20)}))
	_, body := ann.raw("GET", "/api/tasks/"+id, nil)
	if len(body) > 200<<10 || !strings.Contains(string(body), "cut here") {
		t.Errorf("%d bytes", len(body))
	}
	long := ann.ok("POST", "/api/tasks", map[string]any{"project": "p1", "prompt": strings.Repeat("z", 5000), "agent": "demo"})["id"].(string)
	if v := ann.task(long); len(v["prompt"].(string)) != 5000 || v["prompt_cut"] != nil {
		t.Errorf("the whole prompt is gone: %d", len(v["prompt"].(string)))
	}
	if s := ann.ok("GET", "/api/state", nil); len(fmt.Sprint(s)) > 20<<10 {
		t.Error("the board carries the whole prompt")
	}
}

func TestNewsHasASpeedLimit(t *testing.T) {
	w := newWorld(t, func(c *Config) { c.Limits = Limits{Rate: 100_000} })
	ann, bob := w.signup("ann"), w.signup("bob")
	a, b := ann.box(), bob.box()
	at := time.Now()
	slowed := false
	for time.Since(at) < 10*time.Second && !slowed {
		var evs []core.Event
		for range 500 {
			evs = append(evs, a.event("", core.AgentText, core.TextData{Text: "x"}))
		}
		s, _ := a.call(t.Context(), "POST", "/runner/events", map[string]any{"events": evs})
		if slowed = s == http.StatusTooManyRequests; slowed {
			a.seq -= 500
		} else if s != 200 {
			t.Fatal(s)
		}
	}
	if !slowed {
		t.Error("one organisation may send without end")
	}
	at = time.Now()
	b.send(b.event("", core.AgentText, core.TextData{Text: "x"}))
	if d := time.Since(at); d > time.Second {
		t.Errorf("its neighbour waited %v", d)
	}
}
