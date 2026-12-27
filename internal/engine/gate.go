package engine

import (
	"fmt"
	"strings"
	"unicode"

	"gatehouse/internal/core"
)

// Facts is everything the gate looks at. The caller gathers them fresh; Decide only judges.
type Facts struct {
	Head, BaseTip string
	HeadHasBase   bool // the base's current tip is in the head, or the checks ran on the head merged with it
	Conflict      bool
	Checks        []core.Check       // required, read from the base branch
	Unseen        []string           // files a person cannot be shown, each with the reason
	Others        []string           // commits of others that merging this marks as merged, in words
	Gained        string             // commits the base got while the task ran, and that the agent has too, in words
	Untested      string             // a file that looks like a test, when there are no Checks to run it
	Results       []core.CheckResult // any head; only those for Head count
	ReviewNeeded  bool
	NoReviewer    bool // the task was started without one
	Review        *core.ReviewResult
	ReviewFrom    string // the review read ReviewFrom..Review.Head
	MergeBase     string
	Approval      *core.Approval // its signature is already verified
}

const noAgent = "none" // in a review: there was none, because it was turned off

type Block struct {
	Code, Text string
	Waivable   bool // a person may go ahead by writing a reason
}

// Decide says whether the change may merge, with every reason it may not.
func Decide(f Facts) (bool, []Block) {
	var out []Block
	add := func(code string, waivable bool, format string, a ...any) {
		out = append(out, Block{code, fmt.Sprintf(format, a...), waivable})
	}
	if f.Untested != "" { // the test of a bug that the change repairs says nothing about the rest
		add("no_checks", true, "This project has tests (%s), but Gatehouse could not tell how to run them, so nothing has tested the change. Name the command in %s.", oneLine(f.Untested, 200), settingsFile)
	}
	for _, c := range f.Checks {
		var r *core.CheckResult
		for i := range f.Results {
			if f.Results[i].Head == f.Head && f.Results[i].Name == c.Name && f.Results[i].Command == c.Command {
				r = &f.Results[i]
			}
		}
		if r == nil {
			add("check_missing", false, "The check %q has not finished on this version.", c.Name)
		} else if r.NotRun != "" {
			add("check_failed", true, "The check %q could not run on this machine. %s", c.Name, r.NotRun)
		} else if !r.OK {
			add("check_failed", true, "The check %q did not pass.", c.Name)
		}
	}
	if f.ReviewNeeded {
		r := f.Review
		switch {
		case r == nil:
			add("review_missing", true, "A second agent has not read this change.")
		case r.Agent == noAgent && f.NoReviewer:
			add("not_reviewed", true, "This change is not reviewed: the task was started without a reviewer, and the project asks for one.")
		case r.Agent == noAgent:
			add("review_wanted", false, "The project asks for a review now, and this change has had none.")
		case r.Head != f.Head:
			add("review_stale", true, "The review is for an older version of the change.")
		case !r.Complete:
			add("review_incomplete", true, "The review did not finish. %s", oneLine(r.Summary, 300))
		case f.ReviewFrom != f.MergeBase:
			add("review_partial", true, "The review did not cover the whole change.")
		}
		if r != nil {
			for _, x := range serious(r.Findings) {
				add("finding_high", true, "The review found a serious problem: %s", place(x)+oneLine(x.Text, 300))
			}
		}
	}
	for i, u := range f.Unseen {
		if left := len(f.Unseen) - i; i >= 20 && left > 1 {
			add("not_shown", true, "And %d more files cannot be shown to you. The list of changed files names each of them.", left)
			break
		}
		add("not_shown", true, "Part of the change cannot be shown to you, so look at it yourself: %s", u)
	}
	for _, o := range f.Others {
		add("marks_merged", true, "This also marks %s as merged. If their files are not in this change, git will leave them out later without a word.", o)
	}
	if f.Gained != "" {
		add("base_gained", true, "%s", f.Gained)
	}
	if f.Conflict {
		add("conflict", false, "The change does not fit with the newest version of the base branch.")
	}
	if !f.HeadHasBase {
		add("base_moved", false, "The base branch has moved and the checks have not run with its newest version.")
	}
	waived := false
	switch {
	case f.Approval == nil:
		add("not_approved", false, "Nobody has approved this version.")
	case f.Approval.Head != f.Head:
		add("approval_stale", false, "The approval is for an older version of the change.")
	default:
		waived = strings.TrimSpace(f.Approval.Override) != ""
	}
	for _, b := range out {
		if !b.Waivable || !waived {
			return false, out
		}
	}
	return true, out
}

// serious picks the findings that stop a merge. A severity we do not know counts as high.
func serious(fs []core.Finding) []core.Finding {
	var out []core.Finding
	for _, f := range fs {
		if s := strings.ToLower(strings.TrimSpace(f.Severity)); s != "medium" && s != "low" {
			out = append(out, f)
		}
	}
	return out
}

func place(f core.Finding) string {
	if f.File == "" {
		return ""
	}
	if f.Line > 0 {
		return fmt.Sprintf("%s line %d: ", oneLine(f.File, 200), f.Line)
	}
	return oneLine(f.File, 200) + ": "
}

// oneLine makes text from elsewhere safe to put in a sentence.
func oneLine(s string, max int) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }), " ")
	if r := []rune(s); len(r) > max {
		s = string(r[:max]) + "..."
	}
	return s
}
