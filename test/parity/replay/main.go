// Command replay feeds recorded decisions of an older merge gate to Gatehouse's gate and counts where they differ.
// It prints counts and kinds only: no names, titles, paths, commits or text from the records.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"

	"gatehouse/internal/engine"
)

// Case is one past decision: what the old gate said, and the facts it had.
type Case struct {
	ID    string       `json:"id"`
	Group string       `json:"group"`
	Old   Old          `json:"old"`
	Facts engine.Facts `json:"facts"`
}

type Old struct {
	Merge bool     `json:"merge"`
	Why   []string `json:"why"`
}

type Report struct {
	Cases, BothMerge, BothRefuse int
	Groups                       map[string]int
	Differences                  map[string]int // the answer or the reasons differ, on purpose
	Unexplained                  map[string]int // the answer or the reasons differ and no rule says why
	UnexplainedIDs               []string
	NotCounted                   map[string]int
}

func newReport() *Report {
	return &Report{Groups: map[string]int{}, Differences: map[string]int{}, Unexplained: map[string]int{}, NotCounted: map[string]int{}}
}

// The deliberate differences. Each one is explained in GUARANTEES.md.
const (
	dNoDocsRoute   = "documentation-only change: the old gate let it in with no checks, Gatehouse still runs them"
	dRedWaivable   = "failed check: a person may accept it in writing, the old gate never let anyone"
	dFixesUnread   = "fixes made after the review: the old gate took them unread, Gatehouse has them read"
	dApprovalStale = "same answer, one more reason: the approval was for an older version"
	dOneReviewWhy  = "same answer, one reason fewer: a review of an older version is only called old, not also partial or unfinished"
)

func (r *Report) add(c Case) {
	merge, blocks := engine.Decide(c.Facts)
	r.Cases++
	r.Groups[c.Group]++
	var codes []string
	waived := c.Facts.Approval != nil && strings.TrimSpace(c.Facts.Approval.Override) != ""
	for _, b := range blocks { // Decide also lists what a written reason already covers; that is not a reason to refuse
		if !b.Waivable || !waived {
			codes = append(codes, b.Code)
		}
	}
	if merge == c.Old.Merge && merge {
		r.BothMerge++
		return
	}
	if merge != c.Old.Merge {
		switch {
		case !merge && !c.Facts.Conflict && c.Group == groupDocs && same(codes, []string{"check_missing"}):
			r.Differences[dNoDocsRoute]++
		case !merge && c.Group == groupFixed && same(codes, []string{"review_stale"}):
			r.Differences[dFixesUnread]++
		case merge && same(c.Old.Why, []string{"check_failed"}):
			r.Differences[dRedWaivable]++
		default:
			r.unexplained(c, fmt.Sprintf("old merge=%v %v, new merge=%v %v", c.Old.Merge, known(c.Old.Why), merge, codes))
		}
		return
	}
	r.BothRefuse++
	old := known(c.Old.Why)
	missing, extra := minus(old, codes), minus(codes, old)
	if slices.Contains(extra, "approval_stale") {
		r.Differences[dApprovalStale]++
		extra = minus(extra, []string{"approval_stale"})
	}
	if c.Group == groupFixed && slices.Contains(extra, "review_stale") {
		r.Differences[dFixesUnread]++
		extra = minus(extra, []string{"review_stale"})
	}
	if rest := minus(missing, []string{"review_partial", "review_incomplete"}); len(rest) < len(missing) && slices.Contains(codes, "review_stale") {
		r.Differences[dOneReviewWhy]++
		missing = rest
	}
	if len(missing)+len(extra) > 0 {
		r.unexplained(c, fmt.Sprintf("both refuse, only old says %v, only new says %v", missing, extra))
	}
}

func (r *Report) unexplained(c Case, what string) {
	r.Unexplained[what]++
	r.UnexplainedIDs = append(r.UnexplainedIDs, c.ID)
}

var codes = []string{"check_missing", "check_failed", "review_missing", "review_incomplete", "review_stale", "review_partial",
	"finding_high", "not_approved", "approval_stale", "base_moved", "conflict", "no_checks"}

// known puts the old gate's reasons in Gatehouse's words, and hides anything else so that no recorded text is printed.
func known(why []string) []string {
	var out []string
	for _, w := range why {
		if w == "check_pending" {
			w = "check_missing"
		} else if !slices.Contains(codes, w) {
			w = "other"
		}
		out = append(out, w)
	}
	return out
}

func minus(a, b []string) []string {
	var out []string
	for _, x := range a {
		if !slices.Contains(b, x) {
			out = append(out, x)
		}
	}
	return out
}

func same(a, b []string) bool { return len(minus(a, b))+len(minus(b, a)) == 0 }

func (r *Report) print(w io.Writer) {
	fmt.Fprintf(w, "Decisions compared: %d\n", r.Cases)
	section(w, "", r.Groups)
	n := 0
	for _, k := range r.Unexplained {
		n += k
	}
	fmt.Fprintf(w, "Both merge: %d\nBoth refuse: %d\nOne merges and the other refuses: %d\n", r.BothMerge, r.BothRefuse, r.Cases-r.BothMerge-r.BothRefuse)
	section(w, "Differences on purpose", r.Differences)
	fmt.Fprintf(w, "Differences nobody has explained: %d\n", n)
	section(w, "", r.Unexplained)
	section(w, "Not counted, because the record does not hold the old answer", r.NotCounted)
}

func section(w io.Writer, title string, m map[string]int) {
	if len(m) == 0 {
		return
	}
	if title != "" {
		fmt.Fprintln(w, title+":")
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if m[keys[i]] != m[keys[j]] {
			return m[keys[i]] > m[keys[j]]
		}
		return keys[i] < keys[j]
	})
	for _, k := range keys {
		fmt.Fprintf(w, "  %6d  %s\n", m[k], k)
	}
}

func readCases(r *Report, in io.Reader) error {
	s := bufio.NewScanner(in)
	s.Buffer(nil, 16<<20)
	for s.Scan() {
		var c Case
		if err := json.Unmarshal(s.Bytes(), &c); err != nil {
			return errors.New("a line of the cases file could not be read")
		}
		r.add(c)
	}
	return s.Err()
}

func main() {
	logs := flag.String("logs", "", "the old tool's state folder, or one project's folder inside it")
	repo := flag.String("repo", "", "the project's git checkout, when the state folder does not say where it is")
	ids := flag.Bool("ids", false, "with a cases file: also list the ids of unexplained differences")
	flag.Parse()
	r := newReport()
	var err error
	switch {
	case *logs != "" && flag.NArg() == 0:
		var ev *Events
		if ev, err = readLogs(r, *logs, *repo); err == nil {
			r.print(os.Stdout)
			ev.print(os.Stdout)
		}
	case *logs == "" && flag.NArg() == 1:
		var f *os.File
		if f, err = os.Open(flag.Arg(0)); err == nil {
			defer f.Close()
			if err = readCases(r, f); err == nil {
				r.print(os.Stdout)
			}
		}
	default:
		err = errors.New("give either -logs FOLDER or one cases file")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "replay:", err)
		os.Exit(2)
	}
	if *ids {
		fmt.Println(r.UnexplainedIDs)
	}
	if len(r.Unexplained) > 0 {
		os.Exit(1)
	}
}
