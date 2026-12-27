package engine

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"gatehouse/internal/core"
)

// Task is what the runner needs to carry on with a task after a crash. It is saved together with every event.
type Task struct {
	Spec     core.TaskSpec
	State    core.State
	Reason   string   `json:",omitempty"`
	Blockers []string `json:",omitempty"` // on ready: what approving has to answer for
	Notes    []string `json:",omitempty"`
	Head     string   `json:",omitempty"` // the commit being judged
	Gen      int      // goes up when a person interrupts, so a step that was under way cannot save over it

	Branch, Dir, Admin, Fork string    `json:",omitempty"` // the task's own copy, and the commit it started from
	PutAway                  time.Time `json:",omitzero"`  // set while its folder is being cleared after a long time
	Since                    time.Time `json:",omitzero"`  // when it got into the state it is in
	StopLate                 bool      `json:",omitempty"`
	Boot                     string    `json:",omitempty"` // the life of Gatehouse that made the copy, until it is sure to be on the disk itself: a power cut before that spoils it

	Combine  string `json:",omitempty"` // "wanted": the newest base has to be merged into the copy before the agent's next turn; "begun"
	BaseSeen string `json:",omitempty"` // the base's tip when it was last seen to be free of this task's work

	Made  []string `json:",omitempty"` // the commits we made for the agent, of what it left uncommitted
	Taken []string `json:",omitempty"` // the commits that the base gained while the agent had them too

	Session string   `json:",omitempty"` // the agent's own session
	Say     []string `json:",omitempty"` // what the agent still has to be told; the first Told of them went to a live agent
	Told    int      `json:",omitempty"`
	InTurn  bool     `json:",omitempty"`
	Turns   int      `json:",omitempty"`
	Crashes int      `json:",omitempty"`
	Asks    []AskRow `json:",omitempty"`
	Tries   int      `json:",omitempty"` // times it went back to the agent by itself

	Results    []core.CheckResult `json:",omitempty"`
	Review     *core.ReviewResult `json:",omitempty"`
	ReviewFrom string             `json:",omitempty"`
	Open       []core.Finding     `json:",omitempty"` // serious findings the next review has to look for again
	Trial      *Trial             `json:",omitempty"`
	Approval   *core.Approval     `json:",omitempty"`
	Approver   core.Actor         `json:",omitzero"`
	Merge      *Merge             `json:",omitempty"`
	Follow     *Merge             `json:",omitempty"` // bringing the person's own base branch up to date after a pull request, under way
	Followed   bool               `json:",omitempty"`
	Kept       []string           `json:",omitempty"` // folders with files of the person's folder that merges cut short, or perhaps the person
	PR         string             `json:",omitempty"` // the pull request's address
	HostBad    []string           `json:",omitempty"` // the pull request's checks that a person has been told are red
	Clearing   time.Time          `json:",omitzero"`  // its copy may be half removed since then
	Cleaned    bool               `json:",omitempty"`

	Hunt *Hunt `json:",omitempty"`
}

type AskRow struct {
	core.Ask
	Answer *core.Answer `json:",omitempty"`
	Lost   bool         `json:",omitempty"` // the agent that asked is gone; the next one may ask the same again
	Told   bool         `json:",omitempty"` // the next one was given this answer as it started
}

// Trial is the real merge commit of a head with a newer base, and what the checks said about it.
type Trial struct {
	Head, Base, Commit string
	Results            []core.CheckResult
}

// Merge is saved before anything is merged, so the next life can work out from git what happened.
type Merge struct {
	Task        string
	Old, Commit string
	Dir         string `json:",omitempty"` // the folder that has the base branch open, if any
	Hosted      bool   `json:",omitempty"` // through a pull request
	At          time.Time

	Before map[string]string `json:",omitempty"` // files of the change that the person had already altered or deleted, and what they were: an id, "" for none
	Staged []string          `json:",omitempty"` // those that were staged

	// The note about a folder that has to be put right:
	Ref  string            `json:",omitempty"` // the branch
	Work []span            `json:",omitempty"` // when gits of ours were at work on it; the first is the merge
	Kept string            `json:",omitempty"` // the folder for files that may be the person's
	Done bool              `json:",omitempty"` // git said that it went well
	Seen time.Time         `json:",omitzero"`  // the life in which Left was made
	Left map[string]string `json:",omitempty"` // files the merge left wrong, and what they looked like then
}

// span is a stretch of time. One without an end is still going on, or was when an earlier life was cut off.
type span struct {
	From time.Time
	To   time.Time `json:",omitzero"`
}

func (s span) has(at time.Time) bool { // the 10 ms are for file systems whose clock ticks slowly
	return !at.Before(s.From.Add(-10*time.Millisecond)) && !at.After(s.To)
}

func (m *Merge) ours(at time.Time) bool {
	return slices.ContainsFunc(m.Work, func(s span) bool { return s.has(at) })
}

func (t *Task) tree() tree { return tree{t.Dir, t.Admin} }

// busy says whether the runner has something to do for this task.
func (t *Task) busy() bool {
	switch t.State {
	case core.Queued, core.Working, core.Checking, core.Review, core.Merging:
		return true
	case core.Waiting:
		return t.InTurn
	case core.Done:
		return !t.Cleaned
	case core.Failed, core.Stopped:
		return !t.PutAway.IsZero()
	}
	return false
}

func (t *Task) move(x *tx, by core.Actor, s core.State, reason string) {
	t.State, t.Reason, t.Blockers, t.Notes, t.Since, t.PutAway = s, reason, nil, nil, time.Now(), time.Time{}
	t.tell(x, by, reason)
}

// tell repeats the state with a reason that need not be the state's own.
func (t *Task) tell(x *tx, by core.Actor, reason string) {
	x.emit(t.Spec.ID, by, core.TaskState, core.StateChange{State: t.State, Reason: reason, Head: t.Head, Blockers: t.Blockers, Notes: t.Notes})
}

func (t *Task) voidApproval(x *tx, newHead string) {
	if t.Approval != nil {
		x.emit(t.Spec.ID, system, core.ApprovalVoid, core.VoidData{OldHead: t.Approval.Head, NewHead: newHead})
		t.Approval, t.Approver = nil, core.Actor{}
	}
}

func (t *Task) setHead(x *tx, head string) {
	if t.Head != head {
		t.voidApproval(x, head)
		t.Head, t.Results, t.Review, t.ReviewFrom, t.Trial, t.HostBad = head, nil, nil, "", nil, nil
	}
}

type TaskInfo struct {
	ID, Title, Project string
	State              core.State
	Reason, Head       string
}

// Tasks lists every task, oldest first.
func (e *Engine) Tasks() []TaskInfo {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]TaskInfo, 0, len(e.tasks))
	for id, t := range e.tasks {
		out = append(out, TaskInfo{id, t.Spec.Title, t.Spec.Project, t.State, t.Reason, t.Head})
	}
	slices.SortFunc(out, func(a, b TaskInfo) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// ---- One driver per task that has something to do ----

type driver struct {
	stop  context.CancelFunc // ends the step under way; the driver then looks at the task again
	wake  chan struct{}      // something new for the agent that is running
	again bool
}

var errMoved = errors.New("the task moved on")

// wake makes sure a driver is looking at the task.
func (e *Engine) wake(id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if d := e.drivers[id]; d != nil {
		d.again = true
		poke(d.wake)
		return
	}
	if e.running == nil || e.tasks[id] == nil {
		return
	}
	ctx, d := e.running, &driver{wake: make(chan struct{}, 1), stop: func() {}}
	e.drivers[id] = d
	e.wg.Go(func() { e.drive(ctx, id, d) })
}

// interrupt ends whatever step is under way. Whatever the reason, it is saved before this is called.
func (e *Engine) interrupt(id string) {
	e.mu.Lock()
	if d := e.drivers[id]; d != nil {
		d.stop()
	}
	e.mu.Unlock()
	e.wake(id)
}

func (e *Engine) drive(ctx context.Context, id string, d *driver) {
	for {
		step, cancel := context.WithCancel(ctx)
		e.mu.Lock()
		d.stop, d.again = cancel, false
		t := e.tasks[id]
		e.mu.Unlock()
		err := e.step(step, t, d)
		interrupted := step.Err() != nil
		cancel()
		if err != nil && !interrupted && !errors.Is(err, errMoved) && e.broken.Load() == nil {
			e.log.Warn("A task stopped.", "task", id, "error", err)
			e.save(t, func(t *Task, x *tx) error {
				t.InTurn = false
				t.move(x, system, core.Failed, sentence(err.Error())+" Press Try again when that is put right.")
				return nil
			})
		}
		e.mu.Lock()
		if ctx.Err() != nil || e.broken.Load() != nil || (!e.tasks[id].busy() && !d.again) {
			delete(e.drivers, id)
			e.mu.Unlock()
			return
		}
		e.mu.Unlock()
	}
}

// save commits a step's outcome, unless a person changed the task's course while the step ran.
func (e *Engine) save(t *Task, fn func(t *Task, x *tx) error) error {
	return e.commit(t.Spec.ID, "", func(now *Task, x *tx) error {
		if now.Gen != t.Gen || now.State != t.State && !(live(now.State) && live(t.State)) {
			return errMoved
		}
		return fn(now, x)
	})
}

func live(s core.State) bool { return s == core.Working || s == core.Waiting }

func (e *Engine) step(ctx context.Context, t *Task, d *driver) error {
	if t.Admin != "" {
		unlock(t.tree())
	}
	switch {
	case !t.busy():
		return nil
	case !t.PutAway.IsZero():
		return e.putAway(ctx, t)
	case t.State == core.Queued:
		return e.prepare(ctx, t)
	case live(t.State) && t.Spec.Hunt != nil:
		return e.hunt(ctx, t)
	case live(t.State):
		if err := e.mend(ctx, t); err != nil {
			return err
		}
		return e.turn(ctx, e.task(t.Spec.ID), d)
	case t.State == core.Checking:
		if err := e.mend(ctx, t); err != nil {
			return err
		}
		return e.check(ctx, e.task(t.Spec.ID))
	case t.State == core.Review:
		return e.review(ctx, t)
	case t.State == core.Merging:
		return e.merge(ctx, t)
	}
	return e.cleanUp(ctx, t)
}

// prepare gives the task its own copy of the project.
func (e *Engine) prepare(ctx context.Context, t *Task) error {
	if err := e.takeSlot(ctx, t); err != nil {
		return err
	}
	defer e.freeSlot()
	if t.Spec.Hunt != nil {
		return e.prepareHunt(ctx, t)
	}
	if t.Dir != "" {
		return e.save(t, func(t *Task, x *tx) error { t.move(x, system, core.Working, ""); return nil })
	}
	p := e.project(t.Spec.Project)
	b, err := e.base(ctx, p, t)
	if err != nil {
		return err
	}
	if b.hosted { // the newest base is on the remote; without it, the last one we saw has to do
		quick, cancel := context.WithTimeout(ctx, 20*time.Second)
		if err := e.fetchBase(quick, p, b); err != nil {
			e.log.Warn("The remote could not be reached, so a task starts from an older "+b.name+".", "task", t.Spec.ID, "error", err)
		}
		cancel()
		if b, err = e.base(ctx, p, t); err != nil {
			return err
		}
	}
	branch := branchName(t.Spec.ID, t.Spec.Title)
	w, err := e.addTree(ctx, p, t.Spec.ID, branch, b.tip, b.name, b.tip)
	if err != nil {
		return err
	}
	e.newOwn(t.Spec.ID, w)
	if err := e.pin(ctx, p, t.Spec.ID, b.tip); err != nil {
		return err
	}
	if err := e.save(t, func(t *Task, x *tx) error {
		t.Branch, t.Dir, t.Admin, t.Fork, t.BaseSeen, t.Boot = branch, w.dir, w.admin, b.tip, b.tip, e.life
		t.move(x, system, core.Working, "")
		return nil
	}); err != nil {
		return err
	}
	e.syncLater(t.Spec.ID, w)
	return nil
}

// pin makes the project hold on to a commit for as long as the task lives.
func (e *Engine) pin(ctx context.Context, p core.Project, id, commit string) error {
	if err := e.unlockKeep(ctx, p, keepRef(id)); err != nil {
		return err
	}
	_, err := e.git.run(ctx, p.Path, "update-ref", keepRef(id), commit)
	return err
}

func (e *Engine) syncLater(id string, w tree) {
	e.wg.Go(func() {
		syncTree(w.dir)
		e.commit(id, "", func(t *Task, _ *tx) error { t.Boot = ""; return nil })
	})
}

// mend makes the copy again when a power cut may have spoiled it while it was brand new, or when it was put away.
func (e *Engine) mend(ctx context.Context, t *Task) error {
	if t.Boot == "" || t.Boot == e.life {
		return nil
	}
	p := e.project(t.Spec.Project)
	at := e.git.tip(ctx, p.Path, keepRef(t.Spec.ID))
	if at == "" {
		at = t.Fork
	}
	w, err := e.addTree(ctx, p, t.Spec.ID, t.Branch, at)
	if err != nil {
		return err
	}
	e.newOwn(t.Spec.ID, w)
	syncTree(w.dir)
	return e.save(t, func(t *Task, _ *tx) error { t.Dir, t.Admin, t.Boot, t.Session = w.dir, w.admin, "", ""; return nil })
}

const (
	keepFor = 14 * 24 * time.Hour
	putAway = "put away" // in Boot: the folder is gone on purpose, and mend brings it back
)

// forget looks now and then for tasks that failed or were stopped long ago and still take up room.
func (e *Engine) forget(ctx context.Context) {
	for {
		for _, i := range e.Tasks() {
			t := e.task(i.ID)
			if (t.State == core.Failed || t.State == core.Stopped) && t.Dir != "" && t.Boot != putAway && t.Merge == nil && time.Since(t.Since) > keepFor && !t.Since.IsZero() {
				if e.save(t, func(t *Task, _ *tx) error { t.PutAway = time.Now(); return nil }) == nil {
					e.wake(i.ID)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(6 * time.Hour):
		}
	}
}

// putAway clears the folder of such a task. Its work stays in the project as a commit, so it can still carry on.
func (e *Engine) putAway(ctx context.Context, t *Task) error {
	done := func(why string) error {
		return e.save(t, func(t *Task, x *tx) error {
			t.PutAway, t.Since = time.Time{}, time.Now()
			if why != "" {
				t.Reason = strings.TrimSpace(t.Reason + " " + why)
				t.tell(x, system, t.Reason)
			}
			return nil
		})
	}
	if t.Boot != putAway {
		head, fix, err := e.snapshot(ctx, t)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil || fix != "" {
			return done("") // it cannot be kept as a commit, so the folder stays
		}
		now := *t
		now.Head = head
		if keep, err := e.unmerged(ctx, &now); err != nil || keep != "" {
			return done("")
		}
		if err := e.save(t, func(t *Task, _ *tx) error { t.Boot = putAway; return nil }); err != nil {
			return err
		}
	}
	if err := removeTree(t.tree()); err != nil {
		return done("")
	}
	e.dropOwn(t.Spec.ID)
	return done("Its folder was cleared to save room. The work is kept, and Try again brings it back.")
}

// A slot is room for one working agent. An agent that waits for a person gives its slot up.
func (e *Engine) takeSlot(ctx context.Context, t *Task) error {
	defer context.AfterFunc(ctx, func() { e.mu.Lock(); e.slotFree.Broadcast(); e.mu.Unlock() })()
	why := "Waiting for its turn: as many agents are working as this machine is set to run at once."
	e.mu.Lock()
	full := e.busy >= e.cfg.MaxAgents
	e.mu.Unlock()
	if full && t.State == core.Queued && t.Reason != why {
		if err := e.save(t, func(t *Task, x *tx) error { t.move(x, system, core.Queued, why); return nil }); err != nil {
			return err
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for e.busy >= e.cfg.MaxAgents && ctx.Err() == nil {
		e.slotFree.Wait()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	e.busy++
	return nil
}

func (e *Engine) freeSlot() {
	e.mu.Lock()
	e.busy--
	e.slotFree.Broadcast()
	e.mu.Unlock()
}

// sentence makes a message from elsewhere read like one.
func sentence(s string) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) == 0 {
		return ""
	}
	r[0] = []rune(strings.ToUpper(string(r[0])))[0]
	if strings.ContainsRune(".!?)", r[len(r)-1]) {
		return string(r)
	}
	return string(r) + "."
}

func unmarshal(b []byte, v any) error {
	if len(b) == 0 {
		return errors.New("empty")
	}
	return json.Unmarshal(b, v)
}
