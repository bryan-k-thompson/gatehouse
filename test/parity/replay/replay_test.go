package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gatehouse/internal/engine"
)

func sum(m map[string]int) (n int) {
	for _, k := range m {
		n += k
	}
	return
}

func TestCases(t *testing.T) {
	f, err := os.Open("testdata/cases.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r := newReport()
	if err := readCases(r, f); err != nil {
		t.Fatal(err)
	}
	if r.Cases != 4 || r.BothMerge != 1 || r.BothRefuse != 3 || len(r.Unexplained) != 0 || r.Differences[dApprovalStale] != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestAWrongAnswerIsReported(t *testing.T) {
	r := newReport()
	r.add(Case{ID: "x", Old: Old{Merge: true}, Facts: engine.Facts{Head: "a"}})
	r.add(Case{ID: "y", Old: Old{Why: []string{"a private reason"}}, Facts: engine.Facts{Head: "a"}})
	if len(r.UnexplainedIDs) != 2 {
		t.Fatalf("%+v", r)
	}
	var b bytes.Buffer
	r.print(&b)
	if strings.Contains(b.String(), "private") {
		t.Fatal("recorded text was printed")
	}
}

func TestLogs(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	git := func(a ...string) string {
		c := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t"}, a...)...)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s", a, out)
		}
		return strings.TrimSpace(string(out))
	}
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	git("init", "-q", "-b", "main")
	git("commit", "-q", "--allow-empty", "-m", "base")
	git("checkout", "-q", "-b", "work")
	git("commit", "-q", "--allow-empty", "-m", "secret title")
	head := git("rev-parse", "HEAD")
	git("checkout", "-q", "main")
	git("merge", "-q", "--no-ff", "-m", "merge", "work")
	main := git("rev-parse", "HEAD")

	state := filepath.Join(dir, "state", "one")
	if err := os.MkdirAll(filepath.Join(state, "history"), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name string, l ...string) {
		text := strings.NewReplacer("HEAD", head, "MAIN", main).Replace(strings.Join(l, "\n") + "\n")
		if err := os.WriteFile(filepath.Join(state, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	other := strings.Repeat("c", 40)
	write("root", repo)
	write("history/merges.jsonl",
		`{"event":"merge-attempt","lane":"secret","pr":1,"head":"HEAD","mode":"receipt","receipt_head":"HEAD","verdict":"merge-ready","ci":"test"}`,
		`{"event":"merged","pr":1,"head":"HEAD"}`,
		`{"event":"merge-sha","pr":1,"head":"HEAD","main":"MAIN"}`,
		`{"event":"merge-attempt","pr":1,"head":"HEAD","mode":"skip-review","text":"secret reason","ci":"test"}`,
		`{"event":"merge-attempt","pr":1,"head":"HEAD","mode":"receipt","receipt_head":"HEAD","verdict":"fold-ins-owed","text":"looked at it","ci":"test"}`,
		`{"event":"merge-attempt","pr":1,"head":"HEAD","mode":"receipt","receipt_head":"`+other+`","delta":["x"],"verdict":"merge-ready","ci":"test"}`,
		`{"event":"merge-attempt","pr":1,"head":"HEAD","mode":"receipt","receipt_head":"HEAD","verdict":"merge-ready","ci":"docs-only"}`,
		`{"event":"ready","pr":2,"head":"HEAD","mode":"receipt","receipt_head":"HEAD","verdict":"merge-ready","ci":"test"}`,
		`{"event":"merge-attempt","pr":9,"head":"HEAD","mode":"skip-review","text":"x"}`,
		`{"event":"merge-att`)
	write("history/drc.jsonl",
		`{"verdict":"merge-ready","head":"1111111","newhead":""}`,
		`{"verdict":"merge-ready","head":"1111111","newhead":"2222222"}`,
		`{"verdict":"fold-ins-owed","head":"1111111","owed_ids":["Q1"]}`,
		`{"verdict":"blocked","head":"1111111","newhead":"2222222"}`,
		`{"verdict":"","head":""}`)
	write("events.jsonl", `{"event":"Assign","text":"secret"}`, `{"event":"Peer"}`, `{"event":"secret-event"}`)

	r := newReport()
	ev, err := readLogs(r, filepath.Join(dir, "state"), "")
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	r.print(&b)
	ev.print(&b)
	if strings.Contains(b.String(), "secret") || strings.Contains(b.String(), dir) || strings.Contains(b.String(), head[:7]) {
		t.Fatalf("private text in the output:\n%s", &b)
	}
	if r.Cases != 10 || r.BothMerge != 5 || r.BothRefuse != 3 || len(r.Unexplained) != 0 {
		t.Fatalf("%+v\n%s", r, &b)
	}
	if r.Differences[dNoDocsRoute] != 1 || r.Differences[dFixesUnread] != 2 || sum(r.NotCounted) != 3 {
		t.Fatalf("%+v", r)
	}
	if sum(ev.Kept) != 1 || ev.Left["other"] != 1 {
		t.Fatalf("%+v", ev)
	}
}
