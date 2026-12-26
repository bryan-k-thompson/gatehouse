package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gatehouse/internal/core"
)

const maxCrashes = 2

// turn runs the agent once: from its first word until it stops by itself, or is stopped.
func (e *Engine) turn(ctx context.Context, t *Task, d *driver) error {
	if err := e.takeSlot(ctx, t); err != nil {
		return err
	}
	slot := true
	defer func() {
		if slot {
			e.freeSlot()
		}
	}()
	if t = e.task(t.Spec.ID); !live(t.State) {
		return nil
	}
	agent := e.cfg.Agents[t.Spec.Agent]
	if agent == nil {
		return fmt.Errorf("this machine has no agent called %s", oneLine(t.Spec.Agent, 40))
	}
	if _, err := os.Stat(t.Dir); err != nil {
		return fmt.Errorf("the task's folder %s is gone, so the agent cannot carry on. Its last saved work is still in the project: git log %s", t.Dir, keepRef(t.Spec.ID))
	}
	b, err := e.showBase(ctx, t)
	if err != nil {
		return err
	}
	if err := e.mergeBase(ctx, t, b); err != nil {
		return err
	}
	var checks []string
	for _, c := range b.s.Checks {
		checks = append(checks, c.Command)
	}
	prompt, sent := e.prompt(t), len(t.Say)
	if err := e.save(t, func(t *Task, x *tx) error {
		t.InTurn, t.Told = true, sent
		t.Turns++
		for i := range t.Asks {
			t.Asks[i].Lost = true
			t.Asks[i].Told = t.Asks[i].Answer != nil
		}
		if t.State == core.Waiting { // what it was waiting for ended with the last process; it will ask again
			t.move(x, system, core.Working, "Carrying on after a restart.")
		}
		return nil
	}); err != nil {
		return err
	}
	resumed, mark := t.Session, e.mark(t.Spec.ID+".agent")
	run, err := agent.Start(ctx, core.AgentSpec{
		Dir: t.Dir, Prompt: prompt, Model: t.Spec.Model, Mode: t.Spec.Mode, Resume: resumed, Env: []string{mark}, Hide: e.keptBack(), Deny: e.offLimits(t.tree()), Checks: checks,
		System: fmt.Sprintf("You work in your own private copy of the project, %s, on the branch %s. Change files only there. Commit if you like; "+
			"anything left uncommitted is committed for you, except files that git ignores. Do not push, merge into other branches, switch branches or touch other copies of the project: "+
			"when you stop, the project's checks run, another agent reads your change, and a person decides whether it is merged.", t.Dir, t.Branch),
	})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	l := &liveRun{e: e, id: t.Spec.ID, run: run, wake: d.wake, asks: map[string]string{}, done: make(chan struct{})}
	delivered := make(chan struct{})
	go func() { defer close(delivered); l.deliver() }()
	defer context.AfterFunc(ctx, run.Stop)()

	who := core.Actor{Type: "agent", ID: t.Spec.Agent}
	heard, open := false, true
	var saveErr error
	for open {
		var batch []core.AgentEvent
		batch, open = nextBatch(ctx, run.Events(), mark)
		if len(batch) == 0 || saveErr != nil {
			continue
		}
		heard = true
		if saveErr = l.save(t, who, batch); saveErr != nil {
			run.Stop() // the person changed course, or the disk is full: this agent has nobody to work for
			continue
		}
		if waiting := e.task(t.Spec.ID).State == core.Waiting; waiting == slot {
			if slot = !waiting; waiting {
				e.freeSlot()
			} else {
				e.mu.Lock()
				e.busy++ // it goes on at once, even if that is one more than usual
				e.mu.Unlock()
			}
		}
		poke(d.wake)
	}
	close(l.done)
	<-delivered
	killMarked(mark, 500*time.Millisecond)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if saveErr != nil {
		return saveErr
	}
	return e.endTurn(ctx, t, run.Result(), resumed != "" && !heard)
}

// showBase puts the newest base branch into the task's copy, so the agent can merge it in.
func (e *Engine) showBase(ctx context.Context, t *Task) (baseInfo, error) {
	p := e.project(t.Spec.Project)
	b, err := e.base(ctx, p, t)
	if err != nil {
		return b, err
	}
	seen, dir, heads := b.tip, p.Path, []string{t.Head}
	if t.Head == "" {
		heads = nil
	}
	if at := idIn(t.Admin, "HEAD"); seen != t.BaseSeen && at != "" && at != t.Head && at != t.Fork && !slices.Contains(t.Made, at) {
		w, err := e.own(ctx, t) // the last turn was cut off, so nobody has looked at these commits yet
		if err == nil {
			err = e.take(ctx, t, w, at)
		}
		if ctx.Err() != nil {
			return b, ctx.Err()
		} else if err == nil {
			dir, heads = w.admin, append(heads, at)
		} else {
			seen = t.BaseSeen // so that the end of this turn looks at all of it
		}
	}
	if err := e.leaked(ctx, p, t, b, dir, heads...); err != nil {
		return b, err
	}
	ref := "refs/heads/" + b.name
	r, err := adminOf(t)
	if err != nil {
		return b, err
	}
	defer r.Close()
	if on := strings.TrimSpace(readPlain(filepath.Join(t.Admin, "HEAD"))); on != "ref: "+ref {
		if err := putIn(r, ref, []byte(b.tip+"\n")); err != nil {
			return b, err
		}
	}
	return b, e.save(t, func(t *Task, _ *tx) error { t.BaseSeen = seen; return nil })
}

// leaked looks at what the base branch gained since we last gave it to the task. A commit made in the task's copy sets
// off the alarm: the agent, or a script in the change, moved the project's own branch around the gate. Commits that the
// task has too, but seems to have taken over from the base, are noted for the person who approves: only the agent's own
// folder says so, and that can be forged. dir is a repository that has the heads.
func (e *Engine) leaked(ctx context.Context, p core.Project, t *Task, b baseInfo, dir string, heads ...string) error {
	if b.tip == t.BaseSeen {
		return nil
	}
	since := t.BaseSeen
	if e.git.tip(ctx, p.Path, since) == "" { // the branch was put back and git has cleared that commit away
		since = t.Fork
	}
	var err error
	list := func(args ...string) []string {
		var s string
		if err == nil {
			s, err = e.git.run(ctx, dir, append([]string{"rev-list", "^" + since}, args...)...)
		}
		return strings.Fields(s)
	}
	gained := list(b.tip)
	var both []string
	if len(heads) > 0 {
		both = without(list(heads...), list(append(heads, "^"+b.tip)...))
	}
	if err != nil || len(gained) == 0 {
		return err
	}
	made, whole := madeIn(e.task(t.Spec.ID)) // with what this step has just made
	alarm := slices.ContainsFunc(gained, func(id string) bool { return made[id] })
	if !alarm && len(both) > 0 {
		var from bool
		if from, err = e.takenIn(ctx, p, t, both, since, whole); err != nil {
			return err
		}
		alarm = !from
	}
	if alarm {
		return fmt.Errorf("this change is already on %s, but nobody approved it: something moved the branch without Gatehouse. "+
			"Before that, %s was at %s. Look at what happened (git reflog %s) and put the branch back if you do not want the change", b.name, b.name, t.BaseSeen[:12], b.name)
	}
	if both = without(both, e.task(t.Spec.ID).Taken); len(both) == 0 {
		return nil
	}
	return e.save(t, func(t *Task, _ *tx) error { t.Taken = append(slices.Clone(t.Taken), both...); return nil })
}

// gained names the commits that the base got while the task ran and that are in this head too, "" when there are none.
func (e *Engine) gained(ctx context.Context, p core.Project, t *Task, b baseInfo, head string) (string, error) {
	taken := e.task(t.Spec.ID).Taken
	if len(taken) == 0 {
		return "", nil
	}
	all, err := e.git.run(ctx, p.Path, "rev-list", "--topo-order", "--reverse", head, "^"+t.Fork)
	var news string
	if err == nil {
		news, err = e.git.run(ctx, p.Path, "rev-list", head, "^"+t.Fork, "^"+b.tip)
	}
	if err != nil {
		return "", err
	}
	both := without(strings.Fields(all), strings.Fields(news))
	both = slices.DeleteFunc(both, func(id string) bool { return !slices.Contains(taken, id) })
	if len(both) == 0 {
		return "", nil
	}
	var names []string
	for _, id := range both[:min(len(both), 5)] {
		out, err := e.git.run(ctx, p.Path, "show", "-s", "--no-show-signature", "--format=%an%x00%s", id)
		if err != nil {
			return "", err
		}
		who, title, _ := strings.Cut(out, "\x00")
		names = append(names, fmt.Sprintf("%q by %s", oneLine(title, 100), oneLine(who, 60)))
	}
	if n := len(both) - len(names); n > 0 {
		names = append(names, fmt.Sprintf("and %d more", n))
	}
	commits := "commits"
	if len(both) == 1 {
		commits = "commit"
	}
	return fmt.Sprintf("The branch %s gained %d %s while this ran that the agent has too: %s. Check that a person put them there.",
		b.name, len(both), commits, strings.Join(names, ", ")), nil
}

// nextBatch takes what the agent has said so far, so a fast talker costs one trip to the disk, not many. After a
// stop it gives a broken agent a while to end and then no longer waits.
func nextBatch(ctx context.Context, events <-chan core.AgentEvent, mark string) (batch []core.AgentEvent, open bool) {
	select {
	case ev, ok := <-events:
		if !ok {
			return nil, false
		}
		batch = append(batch, clip(ev))
	case <-ctx.Done():
		select {
		case _, ok := <-events:
			return nil, ok
		case <-time.After(15 * time.Second):
			killMarked(mark, 0)
			return nil, false
		}
	}
	for size := len(batch[0].Text); len(batch) < 100 && size < batchText; size += len(batch[len(batch)-1].Text) {
		select {
		case ev, ok := <-events:
			if !ok {
				return batch, false
			}
			batch = append(batch, clip(ev))
		default:
			return batch, true
		}
	}
	return batch, true
}

const batchText = 1 << 20 // bytes of an agent's words that are held at one time

func clip(ev core.AgentEvent) core.AgentEvent {
	ev.Text = cut(ev.Text, batchText/4, 0).(string)
	return ev
}

// prompt puts together what the agent is told at the start of a turn.
func (e *Engine) prompt(t *Task) string {
	parts := append([]string(nil), t.Say...)
	for _, a := range t.Asks {
		if a.Answer != nil {
			parts = append(parts, a.answered())
		}
	}
	say := strings.Join(parts, "\n\n")
	switch {
	case t.InTurn && t.Session != "":
		p := "You were interrupted by a restart of this machine or of the program that runs you. Carry on from where you stopped; do not start again. " +
			"First check that your last edits are really in the files."
		if say != "" {
			p += " In case you had not seen it yet, this is what you were last told:\n\n" + say
		}
		return p
	case t.Session != "" && say == "":
		return "Carry on from where you stopped."
	case t.Session != "" || t.Turns == 0:
		return say
	}
	p := t.Spec.Prompt + "\n\nSome of this may already be done: look at git log, git status and the files in your folder before you start."
	if say != "" && say != t.Spec.Prompt {
		p += "\n\nThis is what you were last told:\n\n" + say
	}
	return p
}

func (a AskRow) answered() string {
	s := fmt.Sprintf("You asked: %s %s\nThe person answered: %s", a.Title, a.Detail, a.Answer.Choice)
	if a.Answer.Text != "" {
		s += " " + a.Answer.Text
	}
	return s
}

// liveRun is the agent that is running now.
type liveRun struct {
	e    *Engine
	id   string
	run  core.AgentRun
	wake chan struct{}
	asks map[string]string // our lasting id -> the agent's own id; guarded by e.mu
	done chan struct{}
}

// save writes a batch of what the agent did.
func (l *liveRun) save(t *Task, who core.Actor, batch []core.AgentEvent) error {
	bound := map[string]string{}
	err := l.e.save(t, func(t *Task, x *tx) error {
		for _, ev := range batch {
			if ev.Session != "" {
				t.Session = ev.Session
			}
			if ev.Text != "" {
				x.emit(l.id, who, core.AgentText, core.TextData{Text: ev.Text})
			}
			if ev.Tool != nil {
				x.emit(l.id, who, core.AgentTool, ev.Tool)
			}
			if ev.Usage != nil {
				x.emit(l.id, who, core.AgentUsage, ev.Usage)
			}
			if ev.Ask == nil {
				continue
			}
			row := lostAsk(t, *ev.Ask)
			if row == nil {
				t.expireLost(x) // it went another way this time, so it will not ask those again
				a := *ev.Ask
				a.ID = newID()
				t.Asks = append(t.Asks, AskRow{Ask: a})
				row = &t.Asks[len(t.Asks)-1]
				x.emit(l.id, who, core.AskOpened, a)
			}
			row.Lost = false
			bound[row.ID] = ev.Ask.ID
			if row.Answer == nil && t.State == core.Working {
				t.move(x, who, core.Waiting, "The agent has a question for you.")
			}
		}
		return nil
	})
	if err == nil {
		l.e.mu.Lock()
		for k, v := range bound {
			l.asks[k] = v
		}
		l.e.mu.Unlock()
	}
	return err
}

// expireLost closes the open questions of an agent that is gone.
func (t *Task) expireLost(x *tx) {
	t.Asks = slices.DeleteFunc(t.Asks, func(a AskRow) bool {
		if gone := a.Lost && a.Answer == nil; !gone {
			return false
		}
		x.emit(t.Spec.ID, system, core.AskAnswered, core.Answer{Ask: a.ID, Choice: "expired"})
		return true
	})
}

// lostAsk finds the same question from before a restart. It may have been answered since: the answer still holds,
// because it was given for exactly these words.
func lostAsk(t *Task, a core.Ask) *AskRow {
	for i := range t.Asks {
		if o := &t.Asks[i]; o.Lost && o.Kind == a.Kind && o.Title == a.Title && o.Detail == a.Detail {
			return o
		}
	}
	return nil
}

// deliver passes answers and messages to the agent, each only after it is on disk. It has its own goroutine so
// that a slow agent can never hold up what it is saying itself.
func (l *liveRun) deliver() {
	for {
		select {
		case <-l.done:
			return
		case <-l.wake:
		}
		for l.deliverOne() {
		}
	}
}

func (l *liveRun) deliverOne() bool {
	t := l.e.task(l.id)
	if !t.InTurn || !live(t.State) {
		return false
	}
	for _, a := range t.Asks {
		l.e.mu.Lock()
		theirs := l.asks[a.ID]
		if a.Answer != nil {
			delete(l.asks, a.ID)
		}
		l.e.mu.Unlock()
		if a.Answer == nil || theirs == "" {
			continue
		}
		answer := *a.Answer
		answer.Ask = theirs
		if err := l.run.Answer(theirs, answer); err != nil {
			l.e.save(t, func(t *Task, _ *tx) error { t.Say = append(t.Say, a.answered()); return nil })
		}
		return true
	}
	if t.Told >= len(t.Say) || l.run.Send(t.Say[t.Told]) != nil {
		return false // nothing more, or it has to wait for the next turn
	}
	return l.e.save(t, func(t *Task, _ *tx) error { t.Told++; return nil }) == nil
}

// closeAsks ends every question, because the agent that asked is gone for good.
func (t *Task) closeAsks(x *tx) {
	for _, a := range t.Asks {
		if a.Answer == nil {
			x.emit(t.Spec.ID, system, core.AskAnswered, core.Answer{Ask: a.ID, Choice: "expired"})
		} else if a.Lost && !a.Told && a.Kind == "question" { // answered, but this agent never heard it
			t.Say = append(t.Say, a.answered())
		}
	}
	t.Asks = nil
}

// endTurn decides what happens after the agent stopped by itself.
func (e *Engine) endTurn(ctx context.Context, t *Task, res core.AgentResult, neverStarted bool) error {
	if !res.OK {
		return e.save(t, func(t *Task, x *tx) error {
			if t.Crashes++; res.Kind == "crashed" && t.Crashes <= maxCrashes {
				if neverStarted || t.Crashes == maxCrashes {
					t.Session = "" // its conversation is gone, so it starts afresh with everything it needs to know
				}
				if t.State == core.Waiting {
					t.move(x, system, core.Working, "The agent stopped unexpectedly and was started again.")
				}
				return nil
			}
			t.closeAsks(x)
			t.InTurn = false
			why := sentence(res.Err)
			if why == "" {
				why = "The agent stopped without saying why. Press Try again to start it again."
			}
			t.move(x, system, core.Failed, why)
			return nil
		})
	}
	now := e.task(t.Spec.ID)
	if now.Gen != t.Gen {
		return errMoved
	}
	head, fix, nothing := "", "", false
	if now.Told >= len(now.Say) {
		var err error
		if head, fix, err = e.snapshot(ctx, now); err != nil {
			return err
		}
	}
	baseName, gained := "", ""
	if head != "" {
		p := e.project(t.Spec.Project)
		b, err := e.base(ctx, p, t)
		if err != nil {
			return err
		}
		if err := e.leaked(ctx, p, now, b, p.Path, head); err != nil {
			return err
		}
		if gained, err = e.gained(ctx, p, now, b, head); err != nil {
			return err
		}
		from, err := e.git.run(ctx, p.Path, "merge-base", b.tip, head)
		if err != nil {
			return fmt.Errorf("the change no longer shares any history with %s", b.name)
		}
		_, err = e.git.run(ctx, p.Path, "diff-tree", "--quiet", "--ignore-submodules=none", from, head)
		nothing, baseName = err == nil, b.name
	}
	return e.save(t, func(t *Task, x *tx) error {
		t.InTurn, t.Say, t.Told, t.Crashes = false, t.Say[t.Told:], 0, 0
		t.closeAsks(x)
		if head != "" {
			t.setHead(x, head)
		}
		switch {
		case fix != "" && t.Tries >= maxTries:
			t.move(x, system, core.Failed, "The agent left its work in a state that cannot be judged. "+fix)
			t.Say = append(t.Say, fix)
		case fix != "":
			t.Tries++
			t.Say = append(t.Say, fix)
			t.move(x, system, core.Working, "The agent has to tidy up its work first.")
		case len(t.Say) > 0: // someone wrote while it was finishing
			if t.State == core.Waiting {
				t.move(x, system, core.Working, "")
			}
		case nothing && gained != "":
			t.move(x, system, core.Waiting, "The agent has no change of its own. "+gained+" Then reply to carry on, or stop the task.")
		case nothing && head != t.Fork:
			t.move(x, system, core.Waiting, "There is nothing to merge: the agent's files are the same as on "+baseName+". Reply to carry on, or stop the task.")
		case nothing:
			t.move(x, system, core.Waiting, "The agent finished without changing any file. Reply to carry on, or stop the task.")
		default:
			t.move(x, system, core.Checking, "")
		}
		return nil
	})
}
