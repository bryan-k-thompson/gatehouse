package hub

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"gatehouse/internal/core"
)

// stands asks what a machine asks before it acts on commands it was given.
func (b *box) stands(ids ...string) []string { return b.claim(map[string]any{"ids": ids}) }

// mayMerge asks what a machine asks right before a merge.
func (b *box) mayMerge(approval string) bool {
	return slices.Contains(b.claim(map[string]any{"merge": approval}), approval)
}

func (b *box) claim(body map[string]any) []string {
	b.w.t.Helper()
	s, out := b.call(b.w.t.Context(), "POST", "/runner/claim", body)
	if s == 401 {
		return nil
	}
	if s != 200 {
		b.w.t.Fatalf("claim: %d %s", s, out)
	}
	var r struct{ Stand []string }
	must(b.w.t, json.Unmarshal(out, &r))
	return r.Stand
}

// A machine that froze with an approval in its hands wakes up after the approval was taken back. It must not merge.
func TestTakenBackApprovalNeverMerges(t *testing.T) {
	secret := strings.Repeat("s", 43)
	press := func(what string) func(*person, *box, string) {
		return func(p *person, b *box, id string) {
			p.ok("POST", "/api/tasks/"+id+"/"+what, map[string]any{"text": "x"})
		}
	}
	remove := func(p *person, b *box, _ string) { p.ok("DELETE", "/api/runners/"+b.id, nil) }
	for what, takeBack := range map[string]func(*person, *box, string){
		"stop": press("stop"), "sendback": press("sendback"), "message": press("message"), "retry": press("retry"),
		"removed": remove,
		"removed and joined again": func(p *person, b *box, id string) {
			remove(p, b, id)
			again, s := p.w.join(p.code(), secret)
			if s != 200 || again.id != b.id {
				t.Fatal("not the same machine")
			}
			b.token = again.token
		},
	} {
		for _, acked := range []bool{false, true} { // still in the buffer, or taken in and waiting to merge
			for _, restart := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s acked=%v restart=%v", what, acked, restart), func(t *testing.T) {
					w := newWorld(t)
					ann := w.signup("ann")
					b, _ := w.join(ann.code(), secret)
					id := ann.start()
					b.ready(id, "h")
					b.ack(b.only("task.start").ID)
					ann.ok("POST", "/api/tasks/"+id+"/approve", map[string]any{"head": "h"})
					c := b.only("task.approve")
					if !slices.Contains(b.stands(c.ID), c.ID) {
						t.Fatal("an approval nobody took back does not stand")
					}
					if acked {
						b.ack(c.ID)
					}
					takeBack(ann, b, id)
					if restart {
						w.restart()
					}
					if len(b.stands(c.ID)) != 0 || b.mayMerge(c.ID) {
						t.Error("it still stands")
					}
					if v := ann.task(id); v["can_approve"] != true {
						t.Error("it cannot be approved again")
					}
				})
			}
		}
	}
}

func TestStandingApproval(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	bob := ann.hire("bob", "member")
	a, other := ann.box(), ann.box()
	start := func() string {
		id := ann.ok("POST", "/api/tasks", map[string]any{"project": "p1", "runner": a.id, "prompt": "x", "agent": "demo"})["id"].(string)
		a.ready(id, "h")
		return id
	}
	approve := func(p *person, id string) string {
		t.Helper()
		p.ok("POST", "/api/tasks/"+id+"/approve", map[string]any{"head": "h"})
		c := a.only("task.approve")
		var x core.Approval
		must(t, json.Unmarshal(c.Data, &x))
		if p, err := core.VerifyProof(a.hubK, x.Proof); err != nil || p.ID != c.ID {
			t.Fatal("the approval and its command have two ids", err)
		}
		a.ack(c.ID)
		return c.ID
	}
	id := start()
	first := approve(ann, id)
	if other.mayMerge(first) || len(other.stands(first)) != 0 || a.mayMerge("a_nosuch") {
		t.Error("another machine's or no approval at all stands")
	}
	for range 2 { // asked again after a crash
		if !a.mayMerge(first) {
			t.Fatal("does not stand")
		}
		w.restart()
	}
	if ann.task(id)["can_approve"] != false {
		t.Error("the board forgot the approval")
	}

	// The older of two, and one whose task moved on.
	a.send(a.event(id, core.MergeRefused, core.Refusal{Head: "h", Why: []string{"not now"}}), a.event(id, core.TaskState, core.StateChange{State: core.Ready, Head: "h"}))
	newer := approve(ann, id)
	if a.mayMerge(first) || !a.mayMerge(newer) {
		t.Error("the older approval counts, or the newer does not")
	}
	a.send(a.event(id, core.TaskState, core.StateChange{State: core.Working}))
	if a.mayMerge(newer) {
		t.Error("an approval outlived the version it was for")
	}

	// Whoever approved has to be here still.
	id = start()
	bobs := approve(bob, id)
	ann.ok("DELETE", "/api/members/"+bob.me(), nil)
	if a.mayMerge(bobs) {
		t.Error("the approval of somebody who was removed stands")
	}
	if !ann.said("cancelled the approval because bob") {
		t.Error("not in the record")
	}

	// Cleared to merge, then disconnected: nobody can say that it was cancelled.
	id = start()
	if !a.mayMerge(approve(ann, id)) {
		t.Fatal("does not stand")
	}
	ann.ok("DELETE", "/api/runners/"+a.id, nil)
	if ann.said("cancelled the approval because the machine") || !ann.said("may still be merged") {
		t.Error("the record says something that is not known")
	}
}

// Requests somebody waits for are never stored, and stand for as long as somebody waits.
func TestLiveRequestStands(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	b, other := ann.box(), ann.box()
	id := ann.ok("POST", "/api/tasks", map[string]any{"project": "p1", "runner": b.id, "prompt": "x", "agent": "demo"})["id"].(string)
	b.ack(b.only("task.start").ID)
	seen := make(chan int, 1)
	go func() {
		s, _ := ann.do("GET", "/api/tasks/"+id+"/diff", nil)
		seen <- s
	}()
	c := b.only("diff.get")
	if len(b.stands(c.ID)) != 1 || len(other.stands(c.ID)) != 0 {
		t.Error("the request does not stand, or it does for another machine")
	}
	b.call(t.Context(), "POST", "/runner/reply/"+c.ID, map[string]any{"files": []any{}})
	if s := <-seen; s != 200 {
		t.Error("the change was not shown:", s)
	}
	if len(b.stands(c.ID)) != 0 {
		t.Error("it stands though nobody waits any more")
	}
}

// An answer that the machine has not heard yet does not outlive a stop: "allow" must not run a command after it.
func TestStopTakesBackAnswers(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	b := ann.box()
	for what, stays := range map[string]int{"stop": 0, "sendback": 1} { // sent back, the agent still waits for its answer
		id := ann.start()
		b.ack(b.only("task.start").ID)
		b.send(b.event(id, core.TaskState, core.StateChange{State: core.Waiting}), b.event(id, core.AskOpened, core.Ask{ID: "q" + what, Kind: "permission", Title: "Run?", Choices: []string{"allow", "deny"}}))
		ann.ok("POST", "/api/asks/q"+what, map[string]any{"choice": "allow"})
		c := b.only("ask.answer")
		if len(b.stands(c.ID)) != 1 {
			t.Error("the answer does not stand")
		}
		ann.ok("POST", "/api/tasks/"+id+"/"+what, map[string]any{"text": "x"})
		if n := len(b.stands(c.ID)); n != stays {
			t.Errorf("%s: %d answers stand", what, n)
		}
		b.ack(c.ID, b.only("task."+what).ID)
	}
}

func TestLargeAndUnreadableNews(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	b := ann.box()
	id := ann.start()
	many := make([]string, 5000)
	for i := range many {
		many[i] = fmt.Sprint(strings.Repeat("folder/", 40), i)
	}
	b.ready(id, "h", many...)
	v := ann.task(id)
	list, _ := v["blockers"].([]any)
	if v["state"] != "ready" || v["head"] != "h" || v["can_override"] != true || len(list) < 10 {
		t.Fatalf("lost: state %v, head %v, %d blockers", v["state"], v["head"], len(list))
	}
	if last := list[len(list)-1].(string); !strings.Contains(last, fmt.Sprint(5000-len(list)+1)) {
		t.Errorf("%d shown, and then: %s", len(list), last)
	}
	for _, data := range []any{nil, map[string]any{}, map[string]any{"state": ""}, map[string]any{"state": "dancing"}, []int{1}} {
		b.send(b.event(id, core.TaskState, core.StateChange{State: core.Ready, Head: "h"}))
		b.send(b.event(id, core.TaskState, data))
		if v := ann.task(id); v["state"] != "failed" || !strings.Contains(v["reason"].(string), "Try again") {
			t.Errorf("%v: %v %v", data, v["state"], v["reason"])
		}
	}
	ann.ok("POST", "/api/tasks/"+id+"/retry", nil)
}
