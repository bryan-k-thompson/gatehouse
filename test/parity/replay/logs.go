package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"gatehouse/internal/core"
	"gatehouse/internal/engine"
)

const (
	groupGate  = "gate said yes, from the merge log"
	groupDocs  = "gate said yes to a documentation-only change with no checks"
	groupMoved = "gate said yes, base merged in after the review"
	groupReady = "gate stopped for a person"
	groupHand  = "review finished, asked with no word from a person"
	groupFixed = "review finished and fixes were added after it"
)

var sha = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// gateRow is one line of history/merges.jsonl.
type gateRow struct {
	Event       string          `json:"event"`
	PR          int             `json:"pr"`
	Head        string          `json:"head"`
	Main        string          `json:"main"`
	Mode        string          `json:"mode"`
	ReceiptHead string          `json:"receipt_head"`
	Verdict     string          `json:"verdict"`
	Text        string          `json:"text"`
	Delta       []string        `json:"delta"`
	Waived      string          `json:"waived_range"`
	CI          string          `json:"ci"`
	Batch       json.RawMessage `json:"batch"`
}

// handRow is one line of history/drc.jsonl: a finished review.
type handRow struct {
	Verdict string   `json:"verdict"`
	Head    string   `json:"head"`
	NewHead string   `json:"newhead"`
	Owed    []string `json:"owed_ids"`
}

// Events counts what else the old tool recorded, by whether Gatehouse records the same thing.
type Events struct{ Kept, Left map[string]int }

var kept = map[string]string{
	"Assign": "task given to an agent", "SessionStart": "agent started", "UserPromptSubmit": "message to an agent", "PostToolUse": "agent used a tool",
	"PostToolUseFailure": "agent used a tool", "Notification": "agent waits for a person", "Stop": "agent finished a turn", "SessionEnd": "agent ended", "Close": "task closed",
	"StopFailure": "agent finished a turn",
}

var left = map[string]string{
	"Check": "reminder to report", "Peer": "message between agents", "Note": "note from the lead", "Inbox": "message from another project", "Compact": "context made smaller",
	"PostCompact": "context made smaller", "SubagentStart": "helper agent", "SubagentStop": "helper agent", "Run": "long-running command pane", "Exit": "long-running command pane",
	"Wake": "timed wake-up", "Refused": "command refused by a guard", "ExecutionSettings": "settings snapshot",
}

func readLogs(r *Report, dir, repo string) (*Events, error) {
	ev := &Events{Kept: map[string]int{}, Left: map[string]int{}}
	found, _ := filepath.Glob(filepath.Join(dir, "*", "history"))
	if _, err := os.Stat(filepath.Join(dir, "history")); err == nil {
		found = []string{filepath.Join(dir, "history")}
	} else if repo != "" && len(found) > 1 {
		return nil, errors.New("-repo names one project, so -logs must be that project's folder")
	}
	if len(found) == 0 {
		return nil, errors.New("no history folder there; give the old tool's state folder")
	}
	for _, h := range found {
		at := repo
		if b, err := os.ReadFile(filepath.Join(filepath.Dir(h), "root")); err == nil && at == "" {
			at = strings.TrimSpace(string(b))
		}
		readMerges(r, filepath.Join(h, "merges.jsonl"), at)
		readReviews(r, filepath.Join(h, "drc.jsonl"))
		logs, _ := filepath.Glob(filepath.Join(filepath.Dir(h), "events*.jsonl"))
		for _, l := range logs {
			lines(r, l, func(b []byte) bool {
				var e struct {
					Event string `json:"event"`
				}
				if json.Unmarshal(b, &e) != nil {
					return false
				}
				if k, ok := kept[e.Event]; ok {
					ev.Kept[k]++
				} else if k, ok := left[e.Event]; ok {
					ev.Left[k]++
				} else {
					ev.Left["other"]++
				}
				return true
			})
		}
	}
	return ev, nil
}

// lines calls do for each line and counts those it cannot use. A missing file is an empty one.
func lines(r *Report, path string, do func([]byte) bool) {
	f, err := os.Open(path)
	if err != nil {
		if !os.IsNotExist(err) {
			r.NotCounted["a log file that could not be opened"]++
		}
		return
	}
	defer f.Close()
	in := bufio.NewReader(f)
	for {
		b, err := in.ReadBytes('\n')
		if len(strings.TrimSpace(string(b))) > 0 && !do(b) {
			r.NotCounted["a log line that could not be read"]++
		}
		if err != nil {
			if err != io.EOF {
				r.NotCounted["a log file that could not be read to its end"]++
			}
			return
		}
	}
}

var oneCheck = []core.Check{{Name: "check", Command: "check"}}

func passed(head string) []core.CheckResult {
	return []core.CheckResult{{Name: "check", Command: "check", Head: head, OK: true}}
}

func readMerges(r *Report, path, repo string) {
	var asked []gateRow
	landed := map[string]string{}
	lines(r, path, func(b []byte) bool {
		var g gateRow
		if json.Unmarshal(b, &g) != nil {
			return false
		}
		switch g.Event {
		case "merge-attempt", "ready":
			asked = append(asked, g)
		case "merge-sha":
			landed[key(g)] = g.Main
		}
		return true
	})
	for _, g := range asked {
		c, why := g.toCase(repo, landed[key(g)])
		if why != "" {
			r.NotCounted[why]++
			continue
		}
		r.add(c)
	}
}

func key(g gateRow) string { return fmt.Sprint(g.PR, " ", g.Head) }

func (g gateRow) toCase(repo, main string) (Case, string) {
	if !sha.MatchString(g.Head) || (g.Mode == "receipt" && !sha.MatchString(g.ReceiptHead)) {
		return Case{}, "a merge row with no commit in it"
	}
	c := Case{Group: groupGate, Old: Old{Merge: true}}
	f := &c.Facts
	*f = engine.Facts{Head: g.Head, HeadHasBase: true, Checks: oneCheck, Results: passed(g.Head), ReviewNeeded: true, ReviewFrom: "base", MergeBase: "base",
		Approval: &core.Approval{Head: g.Head, Override: g.Text}}
	if g.Event == "ready" {
		c.Group, c.Old, f.Approval = groupReady, Old{Why: []string{"not_approved"}}, nil
	} else if g.Batch == nil { // a batch ran its checks on all its changes put together with the base
		has, known := hadBase(repo, main, g.Head)
		if !known {
			return Case{}, "a merge whose commits are not in the checkout, so whether it had the newest base is unknown"
		}
		f.HeadHasBase = has
		if !has {
			return Case{}, "a merge from before the old gate asked for the newest base"
		}
	}
	if g.CI == "docs-only" {
		c.Group, f.Results = groupDocs, nil
	}
	if g.Mode != "receipt" {
		return c, ""
	}
	f.Review = &core.ReviewResult{Head: g.ReceiptHead, Complete: true}
	if g.Verdict != "merge-ready" {
		f.Review.Findings = []core.Finding{{Severity: "high", Text: "left open by the review"}}
	}
	if g.Waived != "" {
		f.ReviewFrom = "later than the base"
	}
	if len(g.Delta) > 0 && strings.TrimSpace(g.Text) == "" {
		// Only clean merges of the base came after the review. Gatehouse leaves the change alone and tests that same tree itself.
		c.Group = groupMoved
		f.Head, f.Results, f.Approval = g.ReceiptHead, passed(g.ReceiptHead), &core.Approval{Head: g.ReceiptHead}
	}
	return c, ""
}

// hadBase says whether the base, as it was just before the merge, was already in the change.
func hadBase(repo, main, head string) (has, known bool) {
	if repo == "" || !sha.MatchString(main) {
		return false, false
	}
	err := exec.Command("git", "-C", repo, "merge-base", "--is-ancestor", main+"^1", head).Run()
	var exit *exec.ExitError
	return err == nil, err == nil || (errors.As(err, &exit) && exit.ExitCode() == 1)
}

func readReviews(r *Report, path string) {
	lines(r, path, func(b []byte) bool {
		var h handRow
		if json.Unmarshal(b, &h) != nil {
			return false
		}
		c, ok := h.toCase()
		if !ok {
			r.NotCounted["a review with no verdict or no commit in it"]++
			return true
		}
		r.add(c)
		return true
	})
}

// toCase asks: with this review, everything else in order and no written reason, does the change merge?
func (h handRow) toCase() (Case, bool) {
	if !sha.MatchString(h.Head) || (h.NewHead != "" && !sha.MatchString(h.NewHead)) {
		return Case{}, false
	}
	head := h.Head
	c := Case{Group: groupHand}
	if h.NewHead != "" && !strings.HasPrefix(h.NewHead, head) && !strings.HasPrefix(head, h.NewHead) {
		c.Group, head = groupFixed, h.NewHead
	}
	c.Facts = engine.Facts{Head: head, HeadHasBase: true, Checks: oneCheck, Results: passed(head), ReviewNeeded: true, ReviewFrom: "base", MergeBase: "base",
		Review: &core.ReviewResult{Head: h.Head, Complete: true}, Approval: &core.Approval{Head: head}}
	switch h.Verdict {
	case "merge-ready":
		c.Old.Merge = true
	case "fold-ins-owed":
		c.Old.Merge = len(h.Owed) == 0
		c.Old.Why = []string{"finding_high"}
		if !c.Old.Merge {
			c.Facts.Review.Findings = []core.Finding{{Severity: "high", Text: "left open by the review"}}
		}
	case "blocked":
		c.Old.Why = []string{"review_incomplete"}
		c.Facts.Review.Complete = false
	default:
		return Case{}, false
	}
	return c, true
}

func (e *Events) print(w io.Writer) {
	section(w, "Other things the old tool recorded that Gatehouse records too", e.Kept)
	section(w, "Other things the old tool recorded that Gatehouse does not", e.Left)
	fmt.Fprintln(w, "The old tool did not write its refused merges to a log, so none of them are in these numbers.")
}
