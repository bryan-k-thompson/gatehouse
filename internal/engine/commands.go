package engine

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"

	"gatehouse/internal/core"
)

var goodID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// do carries out one command. When it returns without an error the effect is on disk, and doing it again changes
// nothing. reply is for the commands someone is waiting on; answer is an error meant for that person.
func (e *Engine) do(ctx context.Context, c core.Command) (reply any, answer, err error) {
	once := "command:" + c.ID
	switch c.Kind {
	case "diff.get":
		d, err := e.diff(ctx, c.Task)
		return d, err, nil
	case "project.add":
		var d struct{ Path string }
		if err := unmarshal(c.Data, &d); err != nil || d.Path == "" {
			return nil, errors.New("Which folder? Give the project's full path on that machine."), nil
		}
		p, err := e.addProject(ctx, d.Path, c.Actor, once)
		if errors.Is(err, errSeen) {
			err = nil
		}
		return p, err, nil
	case "task.start":
		return nil, nil, e.create(c, once)
	}
	if e.task(c.Task) == nil {
		return nil, nil, nil // not ours, or older than this log: there is nothing to do and nobody to tell
	}
	if c.Kind == "task.approve" {
		return nil, nil, e.approve(ctx, c)
	}
	interrupt := false
	err = e.commit(c.Task, once, func(t *Task, x *tx) error {
		interrupt = e.change(t, x, c)
		return nil
	})
	if errors.Is(err, errSeen) {
		return nil, nil, nil
	}
	if err == nil && interrupt {
		e.interrupt(c.Task)
	} else if err == nil {
		e.wake(c.Task)
	}
	return nil, nil, err
}

// change applies a person's command to a task and says whether what is under way has to end for it.
func (e *Engine) change(t *Task, x *tx, c core.Command) (interrupt bool) {
	no := func(why string) bool {
		t.tell(x, system, why)
		return false
	}
	switch c.Kind {
	case "task.message", "task.sendback":
		var d core.TextData
		if err := unmarshal(c.Data, &d); err != nil || strings.TrimSpace(d.Text) == "" {
			return no("The message was empty, so nothing was sent.")
		}
		x.emit(c.Task, c.Actor, core.UserMessage, d)
		if t.State == core.Done {
			return no("This task is already merged. Start a new task for more work.")
		}
		if t.Spec.Hunt != nil {
			return no("A hunt takes no messages. Start another one, and say there what it should look at.")
		}
		if t.Merge != nil {
			return no("The merge is already under way, so the agent did not get this message.")
		}
		t.Say = append(t.Say, d.Text)
		if t.State == core.Queued || t.InTurn && live(t.State) {
			return false // it hears this as soon as it can
		}
		t.Gen++
		t.Tries, t.Crashes = 0, 0
		t.voidApproval(x, t.Head)
		t.move(x, c.Actor, again(t), "")
		return true
	case "task.stop":
		if t.State == core.Done || t.State == core.Stopped || t.State == core.Found {
			return false
		}
		if t.Merge != nil {
			t.StopLate = true
			return no("It is too late to stop: the merge is already under way.")
		}
		t.Gen++
		t.InTurn = false // what it was told stays in Say for when it starts again
		t.closeAsks(x)
		t.voidApproval(x, t.Head)
		t.move(x, c.Actor, core.Stopped, "Stopped. Its work so far is kept; press Try again to carry on.")
		return true
	case "task.retry":
		if t.Spec.Hunt != nil && (t.State == core.Failed || t.State == core.Stopped || t.State == core.Found) {
			t.goOn(x)
			t.Tries, t.Crashes = 0, 0
			t.move(x, c.Actor, core.Queued, "")
			t.Gen++
			return true
		}
		switch t.State {
		case core.Failed, core.Stopped:
			t.Tries, t.Crashes = 0, 0
			if t.Merge != nil { // it may have happened; that has to be known first
				t.move(x, c.Actor, core.Merging, "")
			} else if len(t.Say) == 0 && t.Head != "" { // its last turn ended well; what went wrong came after
				t.move(x, c.Actor, core.Checking, "")
			} else {
				t.move(x, c.Actor, again(t), "")
			}
		case core.Ready:
			t.move(x, c.Actor, core.Checking, "")
		default:
			return no("There is nothing to retry: the task has not stopped.")
		}
		t.Gen++
		return true
	case "ask.answer":
		var a core.Answer
		if err := unmarshal(c.Data, &a); err != nil {
			return no("The answer could not be read. Please answer again.")
		}
		open := 0
		for i := range t.Asks {
			r := &t.Asks[i]
			if r.ID == a.Ask && r.Answer == nil {
				r.Answer = &a
				x.emit(c.Task, c.Actor, core.AskAnswered, a)
			}
			if r.Answer == nil {
				open++
			}
		}
		if open == 0 && t.State == core.Waiting && t.InTurn {
			t.move(x, c.Actor, core.Working, "")
		}
	default:
		e.log.Warn("The hub asked for something this version does not know. Update Gatehouse on this machine.", "kind", c.Kind)
	}
	return false
}

// again is where a task goes when its agent has to work once more.
func again(t *Task) core.State {
	if t.Dir == "" {
		return core.Queued
	}
	return core.Working
}

func (e *Engine) create(c core.Command, once string) error {
	var s core.TaskSpec
	if err := unmarshal(c.Data, &s); err != nil || !goodID.MatchString(s.ID) {
		e.log.Warn("The hub sent a task that cannot be read, so it was left out.")
		return nil
	}
	if s.Mode == "" {
		s.Mode = "ask"
	}
	err := e.commit(s.ID, once, func(t *Task, x *tx) error {
		if t.Spec.ID != "" {
			return errSeen
		}
		t.Spec = s
		x.emit(s.ID, c.Actor, core.TaskCreated, s)
		if strings.TrimSpace(s.Prompt) == "" {
			t.Spec.Prompt = s.Title
		}
		t.Say = []string{t.Spec.Prompt}
		why := ""
		switch {
		case e.project(s.Project).ID == "":
			why = "This machine does not have that project. Add the project's folder, then start the task again."
		case strings.TrimSpace(t.Spec.Prompt) == "":
			why = "The task does not say what to do. Start it again with a description."
		case s.Mode != "ask" && s.Mode != "auto" && s.Mode != "hunt" || (s.Mode == "hunt") != (s.Hunt != nil):
			why = "The task has a mode this version does not know. Start it again in the usual mode."
		case e.cfg.Agents[s.Agent] == nil:
			why = "This machine has no agent called " + oneLine(s.Agent, 40) + ". Pick another agent and start the task again."
		}
		if why != "" {
			t.move(x, system, core.Failed, why)
		} else {
			t.move(x, system, core.Queued, "")
		}
		return nil
	})
	if errors.Is(err, errSeen) {
		return nil
	}
	if err == nil {
		e.wake(s.ID)
	}
	return err
}

// moved says whether the task's folder is no longer exactly the commit that was judged.
func (e *Engine) moved(ctx context.Context, t *Task) (bool, error) {
	if idIn(t.Admin, "HEAD") != t.Head {
		return true, nil
	}
	w, id, inside, err := e.foldTask(ctx, t, t.Head)
	if err != nil {
		return false, err
	}
	was, err := e.git.treeOf(ctx, w, t.Head)
	return id != was || len(inside) > 0, err
}

// approve takes a person's approval, if the hub this machine joined really signed it for exactly this commit.
func (e *Engine) approve(ctx context.Context, c core.Command) error {
	var a core.Approval
	unmarshal(c.Data, &a)
	proof, bad := core.VerifyProof(e.metaValue("hub_key"), a.Proof)
	once := "command:" + c.ID
	if bad == nil {
		once = "proof:" + proof.ID // a signature works one time, whoever sends it again
	}
	t := e.task(c.Task)
	var blocks []Block
	var trouble error
	stale := ""
	if bad == nil && t.State == core.Ready {
		p := e.project(t.Spec.Project)
		var b baseInfo
		if b, trouble = e.base(ctx, p, t); trouble == nil {
			e.leaked(ctx, p, t, b, p.Path, t.Head) // an alarm sounds when it merges
			f := e.facts(ctx, p, t, b)
			f.HeadHasBase, f.Approval = true, &core.Approval{Head: proof.Head, Override: proof.Override}
			if ok, all := Decide(f); !ok {
				blocks = all
			}
			if slices.ContainsFunc(blocks, func(b Block) bool { return b.Code == "check_missing" || b.Code == "review_wanted" }) {
				stale = "The project's checks changed, so the new ones run first."
			}
			var moved bool
			if moved, trouble = e.moved(ctx, t); moved {
				stale = "Files in the task's folder changed after the checks ran, so everything is checked again."
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	err := e.commit(c.Task, once, func(now *Task, x *tx) error {
		var why []string
		switch {
		case bad != nil:
			why = []string{sentence(bad.Error())}
		case proof.Runner != e.metaValue("runner") || proof.Task != c.Task || proof.Override != a.Override || proof.Head != a.Head:
			why = []string{"This approval was signed for something else."}
		case now.State == core.Merging || now.State == core.Done:
			return nil // pressed twice
		case now.State != core.Ready || t.State != core.Ready || now.Gen != t.Gen:
			why = []string{"The task is not ready to be approved."}
		case proof.Head != now.Head:
			why = []string{"The change is not the one you looked at any more. Look at it again, then approve."}
		case trouble != nil:
			why = []string{sentence(trouble.Error())}
		case stale != "":
			why = []string{stale}
			now.Gen++
			x.emit(c.Task, system, core.MergeRefused, core.Refusal{Head: a.Head, Why: why})
			now.move(x, system, core.Checking, why[0])
			return nil
		default:
			for _, b := range blocks {
				why = append(why, b.Text)
			}
			if fresh := slices.DeleteFunc(slices.Clone(why), func(s string) bool { return slices.Contains(now.Blockers, s) }); len(fresh) > 0 {
				now.Blockers = append(slices.Clone(now.Blockers), fresh...) // the person has to see them to answer for them
				now.tell(x, system, now.Reason)
			}
		}
		if why != nil {
			x.emit(c.Task, system, core.MergeRefused, core.Refusal{Head: a.Head, Why: why})
			return nil
		}
		now.Gen++
		now.Approval = &core.Approval{Head: proof.Head, Override: strings.TrimSpace(proof.Override), Method: proof.Method, Proof: a.Proof}
		now.Approver = core.Actor{Type: "user", ID: proof.User, Name: proof.Name}
		x.emit(c.Task, now.Approver, core.Approved, now.Approval)
		now.move(x, system, core.Merging, "")
		return nil
	})
	if errors.Is(err, errSeen) {
		return nil
	}
	if err == nil {
		e.wake(c.Task)
	}
	return err
}
