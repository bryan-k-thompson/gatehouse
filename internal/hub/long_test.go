package hub

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"gatehouse/internal/core"
)

func (p *person) get(path string) ([]byte, map[string]any) {
	p.w.t.Helper()
	s, b := p.raw("GET", path, nil)
	if s != 200 || len(b) > 2<<20 {
		p.w.t.Fatalf("%s: %d, %d KB", path, s, len(b)>>10)
	}
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return b, out
}

func TestLongListsComeInParts(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	b := ann.box()
	id := ann.start()
	o, release, err := w.h.org(ann.myOrg())
	must(t, err)
	defer release()
	const n = 120
	must(t, o.write(t.Context(), func(x *tx) error {
		for i := range n {
			if err := x.record(core.Actor{Type: "user", ID: "u"}, "test", nil, fmt.Sprintf("entry-%d %s", i, strings.Repeat("x", 50_000)), ""); err != nil {
				return err
			}
		}
		return nil
	}))
	seen := map[float64]bool{}
	for path := "/api/record?q=entry-"; ; {
		_, out := ann.get(path)
		for _, e := range out["entries"].([]any) {
			seen[e.(map[string]any)["id"].(float64)] = true
		}
		if out["next"] == nil {
			break
		}
		path = fmt.Sprintf("/api/record?q=entry-&before=%.0f", out["next"])
	}
	if len(seen) != n {
		t.Errorf("%d of %d entries", len(seen), n)
	}
	_, sheet := ann.raw("GET", "/api/record.csv", nil)
	lines, err := csv.NewReader(bytes.NewReader(sheet)).ReadAll()
	if err != nil || bytes.Count(sheet, []byte("entry-")) != n || len(lines) < n+1 {
		t.Errorf("the export has %d lines: %v", len(lines), err)
	}

	// Something large brought over from another tool.
	body, _ := json.Marshal(map[string]any{"messages": []any{map[string]any{"text": strings.Repeat("ferry ", 600_000)}}})
	b.send(b.event("", core.HistoryImport, core.ImportedItem{Source: "s", Type: "conversation", Ref: "r", Title: "large", Body: body}))
	_, list := ann.get("/api/history?q=ferry")
	item, _ := ann.get(fmt.Sprintf("/api/history/%.0f", list["items"].([]any)[0].(map[string]any)["id"]))
	if !bytes.Contains(item, []byte("cut here")) {
		t.Error("cut without a word")
	}

	// Much for a machine to do.
	const most = 30
	for i := range most {
		ann.ok("POST", "/api/tasks/"+id+"/message", map[string]any{"text": fmt.Sprint(i, strings.Repeat(" y", 90_000))})
	}
	next := 0
	for calls := 0; next < most; calls++ {
		got := b.commands(0)
		if raw, _ := json.Marshal(got); len(raw) > 2<<20 || calls > most {
			t.Fatalf("%d KB of commands at once", len(raw)>>10)
		}
		for _, c := range got {
			if c.Kind == "task.message" {
				if !bytes.HasPrefix(c.Data, fmt.Appendf(nil, `{"text":"%d y`, next)) {
					t.Fatalf("out of order: %.40s, not %d", c.Data, next)
				}
				next++
			}
			b.ack(c.ID)
		}
	}
}

func TestStreamAfterLongTalk(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	b := ann.box()
	id := ann.start()
	b.send(b.event(id, core.TaskState, core.StateChange{State: core.Working}))
	long := strings.Repeat("words ", 5000)
	say := func() float64 {
		at := ann.ok("GET", "/api/state", nil)["seq"].(float64)
		b.send(b.event(id, core.AgentText, core.TextData{Text: "short"}), b.event(id, core.AgentText, core.TextData{Text: long}), b.event(id, core.CheckDone, core.CheckResult{Name: "c"}))
		return at
	}
	hear := func(ch <-chan change, how string, whole, tasks bool) {
		t.Helper()
		for i, kind := range []core.Kind{core.AgentText, core.AgentText, core.CheckDone} {
			c := next(t, ch, func(c change) bool { return c.kind == "change" && c.Event.Task == id })
			if c.Event.Kind != kind || c.Event.ID == "" {
				t.Fatalf("%s: %d is %s", how, i, c.Event.Kind)
			}
			if i == 1 && (len(c.Event.Data) > 1000) != whole {
				t.Errorf("%s: %d bytes of the long text", how, len(c.Event.Data))
			}
			if (c.Task != nil) != (tasks || i == 2) {
				t.Errorf("%s: %d has a task: %v", how, i, c.Task != nil)
			}
		}
	}
	for query, whole := range map[string]bool{"": true, "focus=" + id: true, "focus=other": false} {
		at := say()
		ch, stop := ann.watch(fmt.Sprintf("%s&after=%.0f", query, at))
		hear(ch, "missed, "+query, whole, false)
		if strings.HasSuffix(query, "other") {
			stop()
			continue // the rest is held back a while on purpose
		}
		say()
		hear(ch, "live, "+query, whole, true)
		stop()
	}

	// Too far behind to be told everything.
	at := say()
	for range 60 {
		say()
	}
	ch, stop := ann.watch(fmt.Sprintf("after=%.0f", at))
	defer stop()
	if c := next(t, ch, func(change) bool { return true }); c.kind != "reload" {
		t.Error("got", c.kind)
	}
}

// More at once than a page is told: the ones that show that task start over, the others go on.
func TestLiveStreamTooFarBehind(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	b := ann.box()
	id := ann.start()
	all, _ := ann.watch("")
	this, _ := ann.watch("focus=" + id)
	other, _ := ann.watch("focus=other")
	var evs []core.Event
	for range 40 {
		evs = append(evs, b.event(id, core.AgentText, core.TextData{Text: strings.Repeat("w", 60_000)}))
	}
	b.send(append(evs, b.event(id, core.CheckDone, core.CheckResult{Name: "after it"}))...)
	for name, ch := range map[string]<-chan change{"all": all, "this": this} {
		if c := next(t, ch, func(c change) bool { return true }); c.kind != "reload" {
			t.Errorf("%s got %s %s", name, c.kind, c.Event.Kind)
		}
	}
	next(t, other, func(c change) bool { return c.Event.Kind == core.CheckDone })
}

// What was taken out of the middle is said once, and the board made again from the log is the same.
func TestMiddleOfLongTalkIsTakenOut(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	b := ann.box()
	id := ann.start()
	b.send(b.event(id, core.TaskState, core.StateChange{State: core.Working}))
	n := 0
	talk := func(mb int) {
		for range mb * 4 {
			var evs []core.Event
			for range 8 {
				n++
				evs = append(evs, b.event(id, core.AgentText, core.TextData{Text: fmt.Sprintf("piece-%d %s", n, strings.Repeat("z", 32<<10))}))
			}
			evs = append(evs, b.event(id, core.AgentUsage, core.UsageData{OutputTokens: 1}), b.event(id, core.AgentTool, core.ToolData{Name: "x", Summary: "did"}))
			b.send(evs...)
		}
	}
	kept := func() (cuts, pieces int, left cutData) {
		o, release, err := w.h.org(ann.myOrg())
		must(t, err)
		defer release()
		must(t, rows(context.Background(), o.db.r, func(rs *sql.Rows) error {
			var kind core.Kind
			var body []byte
			err := rs.Scan(&kind, &body)
			var ev core.Event
			_ = json.Unmarshal(body, &ev)
			if kind == agentCut {
				cuts++
				_ = json.Unmarshal(ev.Data, &left)
			} else {
				pieces++
			}
			return err
		}, `select kind, body from events where task=? and kind in ('agent.text','agent.tool','agent.cut')`, id))
		return cuts, pieces, left
	}
	talk(4)
	if cuts, _, _ := kept(); cuts != 0 {
		t.Error("cut though there was little")
	}
	for range 3 {
		talk(5)
		cuts, pieces, left := kept()
		if said := n + n/8; cuts != 1 || int(left.Pieces)+pieces != said || left.Bytes < 1<<20 {
			t.Errorf("%d cuts, %d pieces and %d left out, %d said", cuts, pieces, left.Pieces, said)
		}
		if have := b.send(); have != b.seq {
			t.Errorf("have %d of %d", have, b.seq)
		}
		before, _ := json.Marshal(ann.task(id))
		o, release, err := w.h.org(ann.myOrg())
		must(t, err)
		_, err = o.db.w.Exec(`delete from tasks`)
		must(t, err)
		release()
		w.restart()
		if after, _ := json.Marshal(ann.task(id)); !bytes.Equal(before, after) {
			t.Errorf("made again from the log it differs:\n%s\n%s", before, after)
		}
	}
}
