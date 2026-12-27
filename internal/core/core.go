// Package core holds the types every part of Gatehouse shares. It has no logic beyond small helpers.
// Change it only by agreement: the engine, hub, agents, web page and importer all build on it.
package core

import (
	"context"
	"encoding/json"
	"time"
)

// ---- Events: the only source of truth. Everything shown anywhere is worked out from these. ----

// Event is one durable fact. (Runner, Seq) is unique and Seq has no gaps, so a hub can tell what it has.
type Event struct {
	ID     string          `json:"id"` // sortable by time, unique
	Runner string          `json:"runner"`
	Seq    int64           `json:"seq"`
	Task   string          `json:"task,omitempty"`
	Kind   Kind            `json:"kind"`
	At     time.Time       `json:"at"`
	Actor  Actor           `json:"actor"`
	Data   json.RawMessage `json:"data,omitempty"`
}

// Actor says who did it. Only an Actor of type user, set by the hub from a signed-in session, can approve.
type Actor struct {
	Type string `json:"type"` // user | agent | system
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

type Kind string

const (
	TaskCreated   Kind = "task.created"   // TaskSpec
	TaskState     Kind = "task.state"     // StateChange
	AgentText     Kind = "agent.text"     // TextData
	AgentTool     Kind = "agent.tool"     // ToolData
	AgentUsage    Kind = "agent.usage"    // UsageData
	AskOpened     Kind = "ask.opened"     // Ask
	AskAnswered   Kind = "ask.answered"   // Answer
	UserMessage   Kind = "user.message"   // TextData
	CheckDone     Kind = "check.done"     // CheckResult
	ReviewDone    Kind = "review.done"    // ReviewResult
	Approved      Kind = "gate.approved"  // Approval
	ApprovalVoid  Kind = "gate.void"      // VoidData: the code moved after approval
	Merged        Kind = "gate.merged"    // MergeResult
	MergeRefused  Kind = "gate.refused"   // Refusal
	ProjectAdded  Kind = "project.added"  // Project
	RunnerHello   Kind = "runner.hello"   // RunnerInfo
	HistoryImport Kind = "history.import" // ImportedItem
	HuntArea      Kind = "hunt.area"      // Area, whole, each time it changes
	HuntBug       Kind = "hunt.bug"       // Bug, whole, each time it changes
)

// ---- Tasks ----

type State string

const (
	Queued   State = "queued"
	Working  State = "working"  // the agent is running
	Waiting  State = "waiting"  // the agent asked a person something
	Checking State = "checking" // the project's own checks are running
	Review   State = "review"   // a second agent is reading the change
	Ready    State = "ready"    // a person can approve it
	Merging  State = "merging"
	Done     State = "merged"
	Failed   State = "failed"  // Reason says why and what to do
	Stopped  State = "stopped" // a person stopped it
	Found    State = "found"   // a hunt has ended and its list is there to be read
)

type TaskSpec struct {
	ID       string `json:"id"`
	Project  string `json:"project"`
	Title    string `json:"title"`
	Prompt   string `json:"prompt"`
	Agent    string `json:"agent"`              // claude | codex | gemini | grok | demo | command
	Model    string `json:"model,omitempty"`    // empty = the agent's own default
	Runner   string `json:"runner,omitempty"`   // empty = whichever has the project
	Base     string `json:"base,omitempty"`     // branch to merge into; empty = the project's default
	Mode     string `json:"mode,omitempty"`     // ask (default): asks before every command that does more than read; edits in its own copy never ask | auto: see AgentInfo.Sandboxed
	Reviewer string `json:"reviewer,omitempty"` // agent name, "" = automatic, "none" = off; in a hunt, who checks the finds

	// Hunts have a mode of their own, "hunt", so that a machine too old to know them says no instead of starting work.
	Hunt     *HuntSpec `json:"hunt,omitempty"`     // this task looks for bugs and changes nothing
	From     *BugRef   `json:"from,omitempty"`     // the bug of a hunt that this task mends
	Evidence *Evidence `json:"evidence,omitempty"` // it must come out well before the change may merge
}

// ---- Hunts ----

// HuntSpec says when a hunt has to end. The prompt, when there is one, says what to look at most.
type HuntSpec struct {
	Minutes int     `json:"minutes"`       // of work; time in which Gatehouse was not running does not count
	USD     float64 `json:"usd,omitempty"` // 0 = no limit. Only agents that say what they cost count towards it
}

type BugRef struct {
	Hunt string `json:"hunt"`
	Bug  string `json:"bug"`
}

// Area is one way of looking at the whole project, with an agent of its own.
type Area struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	State  string `json:"state"`  // waiting | looking | done | cut (it ended early; Note says why)
	Rounds int    `json:"rounds"` // finished ones
	Finds  int    `json:"finds"`
	Note   string `json:"note,omitempty"`
}

const (
	BugNew    = "new"    // nobody has checked it yet
	BugProven = "proven" // Gatehouse ran the proof itself and saw it go wrong
	BugLikely = "likely" // another agent agrees, but there is no proof that Gatehouse could run
	BugAside  = "aside"  // wrong, meant to be so, too small to matter, or not checked in time; Why says which
)

type Bug struct {
	ID       string    `json:"id"` // B1, B2, ... within its hunt
	Title    string    `json:"title"`
	File     string    `json:"file,omitempty"`
	Line     int       `json:"line,omitempty"`
	Severity string    `json:"severity,omitempty"` // high | medium | low
	Text     string    `json:"text,omitempty"`     // what goes wrong, and when
	Area     string    `json:"area,omitempty"`
	State    string    `json:"state"`
	Why      string    `json:"why,omitempty"`     // what the checker found
	Checker  string    `json:"checker,omitempty"` // the agent that checked it
	Evidence *Evidence `json:"evidence,omitempty"`
}

// Evidence is a small test that fails while the bug is there and passes when it is gone. It runs in a copy of the
// project, without network and without a way to write anywhere else.
type Evidence struct {
	Files   []EvidenceFile `json:"files"`
	Command string         `json:"command"`
	Shows   string         `json:"shows"`          // words in its output that show it is this bug, and not some other trouble
	Tail    string         `json:"tail,omitempty"` // the end of its output when Gatehouse ran it
}

type EvidenceFile struct {
	Path string `json:"path"`
	Text string `json:"text"`
	Runs bool   `json:"runs,omitempty"` // it is started as a program
}

type StateChange struct {
	State  State  `json:"state"`
	Reason string `json:"reason,omitempty"` // plain words, shown to people as is
	Head   string `json:"head,omitempty"`   // commit the task is at
	// Blockers, on ready: every reason approving needs a written override. The gate is the only judge.
	Blockers []string `json:"blockers,omitempty"`
	// Notes, on ready: what a person should know that needs no written reason, e.g. that nothing tested the change.
	Notes []string `json:"notes,omitempty"`
}

type TextData struct {
	Text string `json:"text"`
}

type ToolData struct {
	Name    string `json:"name"`
	Summary string `json:"summary"` // one line, e.g. "Edited src/app.py"
	Status  string `json:"status"`  // started | ok | error
}

type UsageData struct {
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	USD          float64 `json:"usd"` // 0 when the agent does not say
}

// Ask is a question only a person can answer: a permission, or a real question.
type Ask struct {
	ID      string   `json:"id"`
	Kind    string   `json:"kind"`             // permission | question
	Title   string   `json:"title"`            // "Run a command?"
	Detail  string   `json:"detail"`           // the exact command or question
	Choices []string `json:"choices"`          // permission: allow, allow_always, deny
	Danger  bool     `json:"danger,omitempty"` // deletes, pushes, spends or reaches outside the project copy
	Short   string   `json:"short,omitempty"`  // one line that tells it apart, where the first line of detail does not
	Says    string   `json:"says,omitempty"`   // the agent's own words about what it is for; never proof of what it does
}

type Answer struct {
	Ask    string `json:"ask"`
	Choice string `json:"choice"`
	Text   string `json:"text,omitempty"`
}

// ---- The gate ----

type CheckResult struct {
	Name    string  `json:"name"`
	Command string  `json:"command"`
	Head    string  `json:"head"` // the exact commit it ran on
	OK      bool    `json:"ok"`
	Seconds float64 `json:"seconds"`
	Tail    string  `json:"tail,omitempty"`    // last lines of output
	NotRun  string  `json:"not_run,omitempty"` // plain words: why it could not run on this machine at all (then OK is false)
}

type Finding struct {
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Severity string `json:"severity"` // high | medium | low
	Text     string `json:"text"`
}

type ReviewResult struct {
	Head     string    `json:"head"`
	Agent    string    `json:"agent"`
	Complete bool      `json:"complete"` // false is never a pass
	Findings []Finding `json:"findings"`
	Summary  string    `json:"summary,omitempty"`
}

// Approval is bound to one exact commit. If the task's head moves, it is void.
type Approval struct {
	Head     string `json:"head"`
	Override string `json:"override,omitempty"` // the person's reason for approving with a failed check or high finding
	Method   string `json:"method"`             // session | passkey
	Proof    string `json:"proof,omitempty"`    // hub signature over (task, head, user, at); the runner verifies it
}

type VoidData struct {
	OldHead string `json:"old_head"`
	NewHead string `json:"new_head"`
}

type MergeResult struct {
	Head   string `json:"head"`
	Commit string `json:"commit"` // the merge commit on Base
	Base   string `json:"base"`
	URL    string `json:"url,omitempty"` // pull request, when merged through a host
}

type Refusal struct {
	Head string   `json:"head"`
	Why  []string `json:"why"` // every reason, plain words
}

// ---- Projects and machines ----

type Project struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	Path   string  `json:"path"` // on the runner
	Base   string  `json:"base"` // default branch
	Remote string  `json:"remote,omitempty"`
	Merge  string  `json:"merge"` // local | pull_request
	Checks []Check `json:"checks"`
}

// Check is a command the project already uses. Read from the BASE branch, never from the change being judged.
type Check struct {
	Name    string `json:"name"`
	Command string `json:"command"`
	Timeout int    `json:"timeout_seconds,omitempty"`
}

type RunnerInfo struct {
	ID       string      `json:"id"`
	Name     string      `json:"name"`
	OS       string      `json:"os"`
	Arch     string      `json:"arch"`
	Version  string      `json:"version"`
	Agents   []AgentInfo `json:"agents"`
	Projects []Project   `json:"projects"`
}

type ImportedItem struct {
	Source string          `json:"source"` // which tool it came from
	Type   string          `json:"type"`   // project | setting | conversation | task
	Ref    string          `json:"ref"`    // its id over there
	Title  string          `json:"title"`
	At     time.Time       `json:"at"`
	Body   json.RawMessage `json:"body,omitempty"`
}

// ---- Commands: hub -> runner. Durable on the hub until the runner acknowledges. Safe to deliver twice. ----

type Command struct {
	ID    string          `json:"id"`
	Kind  string          `json:"kind"` // task.start | task.message | task.stop | task.sendback | task.retry | ask.answer | task.approve | project.add | diff.get
	Task  string          `json:"task,omitempty"`
	Actor Actor           `json:"actor"`
	Data  json.RawMessage `json:"data,omitempty"`
}

// ---- Agents ----

type AgentInfo struct {
	Name      string `json:"name"`  // claude
	Label     string `json:"label"` // Claude
	Installed bool   `json:"installed"`
	SignedIn  bool   `json:"signed_in"` // best guess without spending money
	Version   string `json:"version,omitempty"`
	Fix       string `json:"fix,omitempty"` // the one command that makes it ready
	// Sandboxed: this machine can fence in the agent's commands, so in auto mode ordinary ones run without asking.
	Sandboxed  bool   `json:"sandboxed"`
	SandboxFix string `json:"sandbox_fix,omitempty"` // the one command that would make it so, when there is one
}

type AgentSpec struct {
	Dir    string // the task's own copy of the project
	Prompt string
	Model  string
	Mode   string   // ask | auto | readonly
	Resume string   // the agent's own session id, to carry on after a restart
	Env    []string // extra; the adapter starts from a cleaned environment
	System string   // extra instructions
	Deny   []string // paths the agent must not read, such as Gatehouse's own folder
	Hide   []string // names of variables the agent must not get, except those its own sign-in needs
	// Meter: say what it costs along the way, for a limit that must hold, and not only at the end.
	Meter  bool
	Shape  json.RawMessage // a JSON schema for the last answer, for agents that can hold themselves to one
	Checks []string        // check commands exactly as on the base branch; in auto these run without asking
}

// AgentEvent is one of: Text, Tool, Ask, Usage, Session.
type AgentEvent struct {
	Text    string
	Tool    *ToolData
	Ask     *Ask
	Usage   *UsageData
	Session string // the agent's session id, for Resume
}

type AgentResult struct {
	OK      bool
	Summary string // the agent's last words
	Err     string // plain words: what went wrong and what to do
	Kind    string // "" | signed_out | limit | missing | crashed | stopped
}

type Agent interface {
	Info(ctx context.Context) AgentInfo
	Start(ctx context.Context, s AgentSpec) (AgentRun, error)
}

type AgentRun interface {
	Events() <-chan AgentEvent // closed when the run ends
	Answer(ask string, a Answer) error
	Send(text string) error // a message while it works; ErrNotLive when it has ended
	Stop()
	Result() AgentResult // valid after Events closes
}
