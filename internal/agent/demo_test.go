package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"gatehouse/internal/core"
)

func TestDemo(t *testing.T) {
	dir := repo(t)
	got := drive(t, demo{}, core.AgentSpec{Dir: dir, Prompt: "Say hello"}, say("allow"), nil)
	note := read(t, dir, demoFile)
	if !got.res.OK || len(got.asks) != 1 || got.session == "" || !strings.Contains(note, "Say hello") || !strings.Contains(note, "Files tracked: 1") {
		t.Errorf("%+v\n%s", got, note)
	}
	got = drive(t, demo{}, core.AgentSpec{Dir: dir, Prompt: "Again", Resume: got.session}, say("deny"), nil)
	if note = read(t, dir, demoFile); !got.res.OK || !strings.Contains(note, "Again") || strings.Count(note, "tracked") != 1 {
		t.Errorf("%+v\n%s", got, note)
	}
	got = drive(t, demo{}, core.AgentSpec{Dir: dir, Prompt: "[demo:fail] x"}, nil, nil)
	if got.res.OK || got.res.Kind != "crashed" {
		t.Errorf("%+v", got.res)
	}
	got = drive(t, demo{}, core.AgentSpec{Dir: dir, Prompt: "x"}, nil, func(r core.AgentRun, e core.AgentEvent) {
		if e.Ask != nil {
			r.Stop()
		}
	})
	if got.res.Kind != "stopped" {
		t.Errorf("%+v", got.res)
	}
	for prompt, n := range map[string]int{"read": 0, "[demo:finding]": 1} {
		got = drive(t, demo{}, core.AgentSpec{Dir: dir, Prompt: prompt, Mode: "readonly"}, nil, nil)
		var v core.ReviewResult
		if err := json.Unmarshal([]byte(got.res.Summary), &v); err != nil || !v.Complete || len(v.Findings) != n {
			t.Errorf("%v %+v", err, v)
		}
	}
}
