package agent

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"gatehouse/internal/core"
)

// run gives what a run hands on while do works.
func handedOn(mode string, do func(b *base)) (texts []string, asks []core.Ask, tools []core.ToolData, res core.AgentResult) {
	b := newBase(core.AgentSpec{Mode: mode})
	go func() { do(b); b.finish(core.AgentResult{OK: true}) }()
	for e := range b.Events() {
		switch {
		case e.Ask != nil:
			asks = append(asks, *e.Ask)
		case e.Tool != nil:
			tools = append(tools, *e.Tool)
		case e.Text != "":
			texts = append(texts, e.Text)
		}
	}
	return texts, asks, tools, b.Result()
}

// A program that prints without a pause must not fill the memory: its text comes in several messages, all of it.
func TestLongOutputComesInPieces(t *testing.T) {
	var lines strings.Builder
	for i := range 30000 {
		fmt.Fprintf(&lines, "  line %d with an é\n", i)
	}
	for sep, all := range map[string]string{"\n": strings.TrimRight(lines.String(), "\n"), "": "a" + strings.Repeat("é", 200000)} {
		texts, _, _, res := handedOn("ask", func(b *base) {
			for rest := all; rest != ""; {
				n := min(1000, len(rest))
				b.chunk(rest[:n])
				rest = rest[n:]
			}
		})
		if len(texts) < 5 || strings.Join(texts, sep) != strings.TrimSpace(all) && strings.Join(texts, sep) != all {
			t.Errorf("%d messages, %d of %d bytes", len(texts), len(strings.Join(texts, sep)), len(all))
		}
		for _, m := range texts {
			if len(m) > 64<<10 || !utf8.ValidString(m) {
				t.Fatalf("a message of %d bytes, whole characters: %v", len(m), utf8.ValidString(m))
			}
		}
		if len(res.Summary) > 300<<10 {
			t.Errorf("the last message kept: %d bytes", len(res.Summary))
		}
	}
	texts, _, _, _ := handedOn("ask", func(b *base) { b.chunk(strings.Repeat("y", 5<<20)) })
	if len(texts) != 80 {
		t.Errorf("one large piece came as %d messages", len(texts))
	}
	// A verdict that lies across the place of the cut is still whole for the one who reads the result.
	verdict := `{"complete":true,` + strings.Repeat(" ", 100) + `"findings":[]}`
	if _, _, _, res := handedOn("readonly", func(b *base) { b.chunk(strings.Repeat("z", 64<<10-50) + verdict) }); !strings.HasSuffix(res.Summary, verdict) {
		t.Error("the verdict was cut in two")
	}
}

func TestLongTextIsCut(t *testing.T) {
	const note = "[cut here: it was too long to keep]"
	long := "START" + strings.Repeat("é", 400<<10) + "END"
	for mode, right := range map[string]func(string) bool{
		"ask":      func(s string) bool { return strings.HasPrefix(s, "START") && strings.HasSuffix(s, note) },
		"readonly": func(s string) bool { return strings.HasPrefix(s, note) && strings.HasSuffix(s, "END") },
	} {
		texts, _, _, res := handedOn(mode, func(b *base) { b.text(long) })
		if len(texts) != 1 || !right(texts[0]) || !right(res.Summary) || len(texts[0]) > 257<<10 || !utf8.ValidString(texts[0]) {
			t.Errorf("%s: %d messages, the first of %d bytes", mode, len(texts), len(texts[0]))
		}
		if r := newBase(core.AgentSpec{Mode: mode}); true {
			r.finish(core.AgentResult{OK: true, Summary: long})
			if !right(r.Result().Summary) {
				t.Errorf("%s: a result of %d bytes", mode, len(r.Result().Summary))
			}
		}
	}
}

// What a person is asked is never cut without saying so.
func TestLongQuestion(t *testing.T) {
	_, asks, tools, _ := handedOn("ask", func(b *base) {
		b.permit(act{kind: "command", command: "echo " + strings.Repeat("a", 1<<20), detail: "echo " + strings.Repeat("a", 1<<20)}, func(bool, string) {})
		b.permit(act{kind: "edit", paths: []string{".git/x"}, detail: "short"}, func(bool, string) {})
		b.ask(core.Ask{Kind: "question", Title: strings.Repeat("t", 1<<20), Detail: strings.Repeat("q", 1<<20), Choices: []string{"a", strings.Repeat("b", 1<<20)}}, func(core.Answer) {})
		b.tool(strings.Repeat("n", 1<<20), strings.Repeat("s", 1<<20), "ok")
	})
	if len(asks) != 3 || len(asks[0].Detail) > 70<<10 || !asks[0].Danger || !strings.Contains(asks[0].Detail, "too long to show") || strings.Contains(asks[1].Detail, "too long") {
		t.Fatalf("%d asks, %d bytes", len(asks), len(asks[0].Detail))
	}
	if q := asks[2]; len(q.Detail) > 70<<10 || len(q.Title) > 1000 || len(q.Choices) != 0 || q.Danger || !strings.Contains(q.Detail, "in your own words") {
		t.Errorf("question of %d bytes, %d choices", len(q.Detail), len(q.Choices))
	}
	if len(tools) != 1 || len(tools[0].Name) > 300 || len(tools[0].Summary) > 300 {
		t.Error("a tool's text is too long")
	}
	if a := claudeAct("Write", []byte(`{"file_path":"a","content":"`+strings.Repeat("l\\n", 50000)+`"}`), newGate(core.AgentSpec{})); strings.HasSuffix(a.detail, "...") {
		t.Error("a change is cut without a word")
	}
}

// One line without an end: at most 16 MB of it are held.
func TestLongLines(t *testing.T) {
	const big = "17000000 "
	t.Setenv("GATEHOUSE_COMMAND_AGENT", "own-agent")
	fake(t, "own-agent", "= "+big+"START|END\n< after")
	got := drive(t, command{}, core.AgentSpec{Dir: repo(t), Prompt: "x"}, nil, nil)
	if all := strings.Join(got.texts, ""); !got.res.OK || len(all) != 17000000+len("STARTEND\nafter") || !strings.HasPrefix(all, "STARTx") || !strings.HasSuffix(all, "xEND\nafter") {
		t.Errorf("%d bytes came through: %+v", len(all), got.res.Err)
	}

	fake(t, "own-agent", "= "+big+`{"ask":{"id":"1","detail":"|"}}`+"\n> never")
	if got := drive(t, command{}, core.AgentSpec{Dir: repo(t), Prompt: "x"}, nil, nil); got.res.Kind != "crashed" || !strings.Contains(got.res.Err, "too long") {
		t.Errorf("%+v", got.res)
	}

	fake(t, "claude", "> initialize\n= "+big+`{"type":"user","message":{"content":"|"}}`+"\n< "+claudeInit+"\n< "+claudeDone("ok"))
	if got := drive(t, claude{}, core.AgentSpec{Dir: repo(t), Prompt: "x"}, nil, nil); !got.res.OK || got.res.Summary != "ok" {
		t.Errorf("a long line that needs no answer: %+v", got.res)
	}
	fake(t, "claude", "> initialize\n= "+big+`{"type":"control_request","request_id":"p1","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"|"}}}`+"\n> never")
	if got := drive(t, claude{}, core.AgentSpec{Dir: repo(t), Prompt: "x"}, nil, nil); got.res.Kind != "crashed" || !strings.Contains(got.res.Err, "too long") {
		t.Errorf("%+v", got.res)
	}

	start := "> initialize\n< {\"id\":1,\"result\":{}}\n> account/read\n"
	for line, ends := range map[string]string{
		`{"method":"item/completed","params":{"item":{"id":"i1","text":"|"}}}`:                            "goes on",
		`{"id":7,"method":"item/commandExecution/requestApproval","params":{"command":"|"}}`:              "too long",
		`{"method":"item/commandExecution/requestApproval","params":{"command":"|","itemId":"x"},"id":7}`: "too long",
		`{"id":2,"result":{"text":"|"}}`: "too long",
	} {
		fake(t, "codex", start+"= "+big+line+"\n! goes on\nexit 1")
		got := drive(t, codex{}, core.AgentSpec{Dir: repo(t), Prompt: "x"}, nil, nil)
		if got.res.OK || !strings.Contains(got.res.Err, ends) {
			t.Errorf("%s: %+v", line, got.res)
		}
	}
}

// What is held does not grow with what is printed.
func TestMemoryStaysFlat(t *testing.T) {
	t.Setenv("GATEHOUSE_COMMAND_AGENT", "own-agent")
	line := strings.Repeat("a line of text ", 60)
	for form, script := range map[string]string{
		"short lines":     strings.Repeat("< "+line+"\n", 60000),
		"lines of a MB":   strings.Repeat("= 1000000 |\n", 60),
		"one single line": "= 60000000 |",
	} {
		fake(t, "own-agent", script)
		held := func() int64 {
			var m runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&m)
			return int64(m.HeapAlloc) >> 20
		}
		start, most := held(), int64(0)
		r, err := command{}.Start(context.Background(), core.AgentSpec{Dir: repo(t), Prompt: "x"})
		if err != nil {
			t.Fatal(err)
		}
		n, got := 0, 0
		for e := range r.Events() {
			if got += len(e.Text); n%50 == 0 {
				most = max(most, held()-start)
			}
			n++
		}
		t.Logf("%s: %d MB printed, %d messages, at most %d MB held", form, got>>20, n, most)
		if got < 50<<20 || most > 45 {
			t.Errorf("%s: %d MB printed, %d MB held", form, got>>20, most)
		}
	}
}
