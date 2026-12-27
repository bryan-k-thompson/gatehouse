package hub

import (
	"encoding/json"
	"strings"
	"testing"

	"gatehouse/internal/core"
)

func TestHunt(t *testing.T) {
	w := newWorld(t)
	p := w.signup("ann")
	b := p.box()
	for _, bad := range []any{map[string]any{"minutes": 1}, map[string]any{"minutes": 5000}, map[string]any{"minutes": 30, "usd": -1}} {
		p.no(400, "bad_request", "POST", "/api/tasks", map[string]any{"project": "p1", "prompt": "look", "agent": "demo", "hunt": bad})
	}
	id := p.ok("POST", "/api/tasks", map[string]any{"project": "p1", "title": "Bug hunt", "agent": "demo", "mode": "auto", "hunt": map[string]any{"minutes": 30, "usd": 2.5},
		"from": map[string]any{"hunt": "x", "bug": "y"}, "evidence": map[string]any{"command": "true"}})["id"].(string)
	cmd := b.only("task.start")
	var s core.TaskSpec
	must(t, json.Unmarshal(cmd.Data, &s))
	if s.Mode != "hunt" || s.Hunt == nil || s.Hunt.USD != 2.5 || s.From != nil || s.Evidence != nil {
		t.Fatalf("%+v", s)
	}
	b.ack(cmd.ID)
	bug := core.Bug{ID: "B1", Title: "refunds lose a cent", File: "pay.py", Line: 7, Severity: "high", Text: strings.Repeat("long ", 400), State: core.BugNew}
	b.send(b.event(id, core.TaskState, core.StateChange{State: core.Working}),
		b.event(id, core.HuntArea, core.Area{ID: "results", Name: "Wrong results", State: "looking"}),
		b.event(id, core.HuntBug, bug), b.event(id, core.HuntBug, core.Bug{ID: "B2", Title: "maybe", State: core.BugNew}))
	p.no(409, "wrong_state", "POST", "/api/tasks/"+id+"/fix", map[string]any{"bugs": []string{"B1"}})
	bug.State, bug.Why = core.BugProven, "I ran it."
	bug.Evidence = &core.Evidence{Command: "python3 gatehouse-proof/B1/t.py", Shows: "BUG: 0.09", Files: []core.EvidenceFile{{Path: "gatehouse-proof/B1/t.py", Text: "print('BUG: 0.09')"}}}
	b.send(b.event(id, core.HuntArea, core.Area{ID: "results", Name: "Wrong results", State: "done", Rounds: 1, Finds: 2}), b.event(id, core.HuntBug, bug),
		b.event(id, core.HuntBug, core.Bug{ID: "B2", Title: "maybe", State: core.BugLikely, Text: "x"}),
		b.event(id, core.TaskState, core.StateChange{State: core.Found, Reason: "1 bug proven, and 1 more likely."}))
	look := func() {
		t.Helper()
		v := p.task(id)
		h := v["hunt"].(map[string]any)
		areas, bugs := h["areas"].([]any), h["bugs"].([]any)
		if v["state"] != "found" || h["minutes"] != 30.0 || len(areas) != 1 || areas[0].(map[string]any)["rounds"] != 1.0 || len(bugs) != 2 || bugs[0].(map[string]any)["state"] != "proven" {
			t.Fatal(v)
		}
		if j, _ := json.Marshal(v); strings.Contains(string(j), "long long") || strings.Contains(string(j), "gatehouse-proof") {
			t.Error("the board carries all there is about each bug")
		}
	}
	look()
	w.restart()
	look()
	full := p.ok("GET", "/api/tasks/"+id+"/bugs", nil)["bugs"].([]any)
	if len(full) != 2 || !strings.Contains(full[0].(map[string]any)["text"].(string), "long long") || full[0].(map[string]any)["evidence"] == nil {
		t.Fatal(full)
	}
	for _, press := range []string{"message", "sendback", "stop"} {
		p.no(409, "wrong_state", "POST", "/api/tasks/"+id+"/"+press, map[string]any{"text": "more"})
	}

	p.ok("POST", "/api/tasks/"+id+"/retry", map[string]any{})
	if c := b.only("task.retry"); c.Task != id {
		t.Error(c)
	}

	// Somebody from another organisation sees and starts nothing.
	other := w.signup("eve")
	other.no(404, "not_found", "GET", "/api/tasks/"+id+"/bugs", nil)
	other.no(404, "not_found", "POST", "/api/tasks/"+id+"/fix", map[string]any{"bugs": []string{"B1"}})

	made := p.ok("POST", "/api/tasks/"+id+"/fix", map[string]any{"bugs": []string{"B1", "B2"}, "mode": "auto"})["tasks"].([]any)
	if len(made) != 2 || made[0].(map[string]any)["from"].(map[string]any)["bug"] != "B1" {
		t.Fatal(made)
	}
	var specs []core.TaskSpec
	for _, c := range b.commands(0) {
		if c.Kind == "task.start" {
			var s core.TaskSpec
			must(t, json.Unmarshal(c.Data, &s))
			specs = append(specs, s)
		}
	}
	if len(specs) != 2 || specs[0].Evidence == nil || specs[0].Evidence.Command != bug.Evidence.Command || specs[0].Mode != "auto" || specs[1].Evidence != nil ||
		!strings.Contains(specs[0].Prompt, "pay.py, line 7") || !strings.Contains(specs[0].Prompt, "print('BUG: 0.09')") || specs[0].Hunt != nil {
		t.Fatalf("%+v", specs)
	}
	p.no(409, "wrong_state", "POST", "/api/tasks/"+id+"/fix", map[string]any{"bugs": []string{"B1"}})
	p.no(400, "bad_request", "POST", "/api/tasks/"+id+"/fix", map[string]any{"bugs": []string{}})
	b.send(b.event(specs[0].ID, core.TaskState, core.StateChange{State: core.Stopped}))
	p.ok("POST", "/api/tasks/"+id+"/fix", map[string]any{"bugs": []string{"B1"}})
	p.no(404, "not_found", "POST", "/api/tasks/"+specs[0].ID+"/fix", map[string]any{"bugs": []string{"B1"}})
}
