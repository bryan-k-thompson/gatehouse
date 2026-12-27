package hub

import (
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

	"gatehouse/internal/core"
)

// task is one task worked out from its events. Copies are cheap; a stored one never changes (see tx.edit).
type task struct {
	ID          string             `json:"id"`
	Title       string             `json:"title"`
	Prompt      string             `json:"prompt"`
	PromptCut   bool               `json:"prompt_cut,omitempty"`
	Project     string             `json:"project"`
	ProjectName string             `json:"project_name"`
	Runner      string             `json:"runner"`
	RunnerName  string             `json:"runner_name"`
	Agent       string             `json:"agent"`
	Model       string             `json:"model"`
	Mode        string             `json:"mode"` // ask | auto
	Base        string             `json:"base"`
	State       core.State         `json:"state"`
	Reason      string             `json:"reason"`
	Head        string             `json:"head"`
	Asks        []core.Ask         `json:"asks"`
	Checks      []core.CheckResult `json:"checks"`
	Review      *core.ReviewResult `json:"review"`
	Approval    *approvalView      `json:"approval"`
	CanApprove  bool               `json:"can_approve"`
	CanOverride bool               `json:"can_override"`
	Blockers    []string           `json:"blockers"`
	Notes       []string           `json:"notes"` // worth knowing before approving, but needs no reason
	Usage       core.UsageData     `json:"usage"`
	LastText    string             `json:"last_text"`
	Tries       int                `json:"tries"`
	Merge       *core.MergeResult  `json:"merge"`
	CreatedBy   string             `json:"created_by"` // a person's id
	StarterName string             `json:"starter_name"`
	CreatedAt   time.Time          `json:"created_at"`
	UpdatedAt   time.Time          `json:"updated_at"`
	QuietSince  *time.Time         `json:"quiet_since"`       // nothing heard for too long: see org.listen
	Offline     bool               `json:"offline,omitempty"` // and it is the machine that is silent
	Hunt        *huntView          `json:"hunt,omitempty"`
	From        *core.BugRef       `json:"from,omitempty"`

	pressed string    // head somebody approved, sent to the machine, no answer yet
	pos     int64     // last event worked in
	heard   time.Time // when we last got news of it, by our own clock
	said    int64     // bytes kept of what the agent said and did
	knocked bool      // people were told about the silence once already
}

type approvalView struct {
	User     string    `json:"user"`
	UserID   string    `json:"user_id"`
	At       time.Time `json:"at"`
	Head     string    `json:"head"`
	Override string    `json:"override,omitempty"`
	Method   string    `json:"method"`
}

// huntView is what a hunt has so far. Of each bug it has only what a list shows. The log has the rest: see call.bugs.
type huntView struct {
	core.HuntSpec
	Areas []core.Area `json:"areas"`
	Bugs  []core.Bug  `json:"bugs"`
}

func (t *task) finished() bool {
	return t.State == core.Found || t.State == core.Done || t.State == core.Failed || t.State == core.Stopped
}

// apply works one event in. It must give the same result however often the log is replayed.
// signed checks an approval against this organisation's key.
func (t *task) apply(ev core.Event, signed func(string) (core.Proof, error)) {
	get := func(v any) bool { return json.Unmarshal(ev.Data, v) == nil }
	if ev.Kind == core.AgentText || ev.Kind == core.AgentTool {
		t.said += int64(len(ev.Data)) + 200
	}
	switch ev.Kind {
	case core.TaskCreated:
		var s core.TaskSpec
		if !get(&s) || t.ID != "" {
			return
		}
		*t = task{ID: ev.Task, Title: clean(s.Title, 200), Prompt: s.Prompt, Project: s.Project, Runner: ev.Runner, Agent: s.Agent, Model: s.Model, Mode: s.Mode,
			Base: s.Base, State: core.Queued, Asks: []core.Ask{}, Checks: []core.CheckResult{}, Blockers: []string{}, Notes: []string{},
			CreatedBy: ev.Actor.ID, StarterName: ev.Actor.Name, CreatedAt: ev.At, From: s.From}
		if s.Hunt != nil {
			t.Hunt = &huntView{HuntSpec: *s.Hunt, Areas: []core.Area{}, Bugs: []core.Bug{}}
		}
		if ev.Runner == hubRunner {
			t.Runner = s.Runner
		}
	case core.TaskState:
		var s core.StateChange
		if !get(&s) || !slices.Contains(states, s.State) {
			s = core.StateChange{State: core.Failed, Reason: "The machine's last news about this task could not be read. Press Try again."}
		}
		if s.State == core.Working && t.State != core.Working && t.State != core.Waiting {
			t.Tries++
		}
		if s.State != t.State {
			t.knocked = false
		}
		t.State, t.Reason = s.State, s.Reason
		if s.Head != "" && s.Head != t.Head {
			t.Head = s.Head
			t.Checks = slices.DeleteFunc(slices.Clone(t.Checks), func(c core.CheckResult) bool { return c.Head != t.Head })
			if t.Review != nil && t.Review.Head != t.Head {
				t.Review = nil
			}
			if t.Approval != nil && t.Approval.Head != t.Head {
				t.Approval = nil
			}
		}
		t.Blockers, t.Notes = []string{}, []string{}
		if s.State == core.Ready {
			t.Blockers, t.Notes = few(s.Blockers, boardList), few(s.Notes, boardList)
		}
		if s.State != core.Working && s.State != core.Waiting {
			t.Asks = []core.Ask{}
		}
		if s.State != core.Merging {
			t.pressed = ""
		}
	case core.HuntArea:
		var a core.Area
		if t.Hunt != nil && get(&a) && a.ID != "" {
			a = core.Area{ID: clean(a.ID, 40), Name: clean(a.Name, 100), State: clean(a.State, 20), Rounds: a.Rounds, Finds: a.Finds, Note: clean(a.Note, 300)}
			h := *t.Hunt
			h.Areas = put(h.Areas, a, func(x core.Area) bool { return x.ID == a.ID })
			t.Hunt = &h
		}
	case core.HuntBug:
		var b core.Bug
		if t.Hunt != nil && get(&b) && b.ID != "" {
			b = core.Bug{ID: clean(b.ID, 20), Title: clean(b.Title, 200), File: clean(b.File, 300), Line: b.Line, Severity: clean(b.Severity, 10), Area: clean(b.Area, 40), State: clean(b.State, 10)}
			h := *t.Hunt
			h.Bugs = put(h.Bugs, b, func(x core.Bug) bool { return x.ID == b.ID })
			t.Hunt = &h
		}
	case core.AgentText:
		var s core.TextData
		if get(&s) && s.Text != "" {
			t.LastText = cut(s.Text, 600)
		}
	case core.AgentUsage:
		var u core.UsageData
		if get(&u) {
			t.Usage.InputTokens += u.InputTokens
			t.Usage.OutputTokens += u.OutputTokens
			t.Usage.USD += u.USD
		}
	case core.AskOpened:
		var a core.Ask
		if get(&a) && a.ID != "" {
			t.Asks = append(slices.DeleteFunc(slices.Clone(t.Asks), func(x core.Ask) bool { return x.ID == a.ID }), a)
		}
	case core.AskAnswered:
		var a core.Answer
		if get(&a) {
			t.Asks = slices.DeleteFunc(slices.Clone(t.Asks), func(x core.Ask) bool { return x.ID == a.Ask })
		}
	case core.CheckDone:
		var c core.CheckResult
		if get(&c) && c.Head == t.Head {
			t.Checks = append(slices.DeleteFunc(slices.Clone(t.Checks), func(x core.CheckResult) bool { return x.Name == c.Name }), c)
		}
	case core.ReviewDone:
		var r core.ReviewResult
		if get(&r) && r.Head == t.Head {
			if r.Findings == nil {
				r.Findings = []core.Finding{}
			}
			t.Review = &r
		}
	case core.Approved:
		var a core.Approval
		if !get(&a) {
			return
		}
		// A machine's word is not enough to say that a person approved.
		if p, err := signed(a.Proof); err == nil && p.Task == t.ID && p.Runner == t.Runner && p.Head == t.Head {
			t.Approval = &approvalView{User: p.Name, UserID: p.User, At: p.At, Head: p.Head, Override: p.Override, Method: p.Method}
			t.pressed = p.Head
		}
	case core.ApprovalVoid:
		t.Approval, t.pressed = nil, ""
	case core.MergeRefused:
		t.pressed = ""
		t.Approval = nil
	case core.Merged:
		var m core.MergeResult
		if get(&m) {
			t.Merge, t.State, t.pressed, t.Blockers = &m, core.Done, "", []string{}
		}
	}
	t.UpdatedAt = ev.At
	t.trim()
	t.QuietSince, t.Offline = nil, false
}

var states = []core.State{core.Queued, core.Working, core.Waiting, core.Checking, core.Review, core.Ready, core.Merging, core.Done, core.Found, core.Failed, core.Stopped}

const huntList = 200 // areas or bugs kept of one hunt

// put adds v to a copy of the list, in place of the one it renews.
func put[T any](l []T, v T, same func(T) bool) []T {
	l = slices.Clone(l)
	if i := slices.IndexFunc(l, same); i >= 0 {
		l[i] = v
	} else if len(l) < huntList {
		l = append(l, v)
	}
	return l
}

// few keeps the first of a long list and says how many more there were, also when it was cut before.
func few(list []string, most int) []string {
	n := len(list) - most
	if n <= 0 {
		return append([]string{}, list...)
	}
	var before int
	if k, _ := fmt.Sscanf(list[len(list)-1], "and %d more", &before); k == 1 {
		n += before - 1
	}
	return append(slices.Clone(list[:most]), fmt.Sprintf("and %d more", n))
}

const (
	boardList = 200
	boardCut  = 2000
	tailCut   = 16 << 10
	maxAsks   = 20
)

// trim keeps a task small enough to hold thousands in memory. The log has the rest.
func (t *task) trim() {
	if len(t.Prompt) > boardCut {
		t.Prompt, t.PromptCut = cut(t.Prompt, boardCut), true
	}
	for i, c := range t.Checks {
		if len(c.Tail) > tailCut { // only ever a check that was just added, in a slice of our own
			t.Checks[i].Tail = "..." + c.Tail[len(c.Tail)-tailCut+3:]
		}
	}
	if n := len(t.Asks); n > maxAsks {
		t.Asks = t.Asks[n-maxAsks:]
	}
}

// look is how one kind of viewer sees a task. can: their role may approve. own: they started it and may not approve it.
type look struct{ can, own bool }

func (t *task) as(l look) *task {
	v := *t
	open := t.State == core.Ready && t.Head != "" && t.pressed == ""
	v.CanApprove = open && l.can && !l.own && len(t.Blockers) == 0
	v.CanOverride = open && l.can && !l.own && len(t.Blockers) > 0
	if open && l.can && l.own {
		v.Blockers = append(slices.Clone(t.Blockers), "You started this task, so someone else has to approve it.")
	}
	return &v
}

// short is what the board needs: long text is cut.
func (t *task) short() *task {
	v := *t
	v.Checks = slices.Clone(v.Checks)
	for i, c := range v.Checks {
		if len(c.Tail) > boardCut {
			v.Checks[i].Tail = "..." + c.Tail[len(c.Tail)-boardCut:]
		}
	}
	return &v
}

// snap is a stored task with its JSON made once for each kind of viewer, however many people watch.
type snap struct {
	task
	enc [4]struct {
		once sync.Once
		b    []byte
	}
}

func (s *snap) json(l look) []byte {
	i := 0
	if l.can {
		i = 1
	}
	if l.own {
		i += 2
	}
	e := &s.enc[i]
	e.once.Do(func() { e.b, _ = json.Marshal(s.as(l).short()) })
	return e.b
}

// saved is how a task is kept on disk, with the parts the page does not see.
type saved struct {
	Task    *task  `json:"task"`
	Pressed string `json:"pressed,omitempty"`
	Knocked bool   `json:"knocked,omitempty"`
	Said    int64  `json:"said,omitempty"`
}
