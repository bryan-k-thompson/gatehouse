package hub

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"gatehouse/internal/core"
)

func (h *Hub) routesTasks() {
	h.handle("GET /api/state", viewer, (*call).state)
	h.handleWaiting("GET /api/stream", viewer, (*call).stream)
	h.handle("GET /api/tasks", viewer, (*call).taskList)
	h.handle("POST /api/tasks", member, (*call).taskNew)
	h.handle("GET /api/tasks/{id}", viewer, (*call).taskGet)
	h.handle("GET /api/tasks/{id}/bugs", viewer, (*call).taskBugs)
	h.handle("POST /api/tasks/{id}/fix", member, (*call).fix)
	h.handleWaiting("GET /api/tasks/{id}/diff", viewer, (*call).taskDiff)
	h.handle("POST /api/tasks/{id}/approve", member, (*call).approve)
	h.handle("POST /api/asks/{id}", member, (*call).answer)
	for name, a := range actions {
		h.handle("POST /api/tasks/{id}/"+name, member, func(c *call) (any, error) { return c.act(name, a) })
	}
	h.handle("GET /api/projects", viewer, (*call).projects)
	h.handleWaiting("POST /api/projects", admin, (*call).projectAdd)
	h.handle("GET /api/history", viewer, (*call).history)
	h.handle("GET /api/history/{id}", viewer, (*call).historyItem)
}

const (
	finishedShown = 300
	maxText       = 200_000
)

// board writes tasks as JSON, newest first, reusing what the streams already made.
func (c *call) board(out io.Writer, list []*snap) error {
	sep := []byte("[")
	for _, s := range list {
		if _, err := out.Write(sep); err != nil {
			return err
		}
		if _, err := out.Write(s.json(c.lookAt(&s.task))); err != nil {
			return err
		}
		sep = []byte(",")
	}
	if len(list) == 0 {
		_, _ = out.Write(sep)
	}
	_, err := out.Write([]byte("]"))
	return err
}

// boardAnswer writes a list of tasks and, after it, what else there is to say.
func (c *call) boardAnswer(list []*snap, rest map[string]any) (any, error) {
	b, err := json.Marshal(rest)
	if err != nil {
		return nil, err
	}
	return raw{kind: "application/json", body: func(w io.Writer) error {
		_, _ = io.WriteString(w, `{"tasks":`)
		if err := c.board(w, list); err != nil {
			return err
		}
		_, err := fmt.Fprintf(w, ",%s", b[1:])
		return err
	}}, nil
}

func (o *org) list(keep func(*snap) bool) []*snap {
	o.mu.Lock()
	out := make([]*snap, 0, len(o.tasks))
	for _, s := range o.tasks {
		if keep(s) {
			out = append(out, s)
		}
	}
	o.mu.Unlock()
	slices.SortFunc(out, func(a, b *snap) int {
		if n := b.UpdatedAt.Compare(a.UpdatedAt); n != 0 {
			return n
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

func (c *call) state() (any, error) {
	o := c.org
	o.mu.Lock()
	pos := o.pos // read first: anything newer than this comes again through the stream
	o.mu.Unlock()
	all := o.list(func(*snap) bool { return true })
	n, older := 0, false
	shown := slices.DeleteFunc(all, func(s *snap) bool {
		if !s.finished() {
			return false
		}
		n++
		older = older || n > finishedShown
		return n > finishedShown
	})
	machines, projects := o.machines()
	return c.boardAnswer(shown, map[string]any{"projects": projects, "runners": machines, "seq": pos, "older": older})
}

// taskList pages through everything, finished work included.
func (c *call) taskList() (any, error) {
	q := c.r.URL.Query()
	before, err := time.Parse(time.RFC3339Nano, q.Get("before"))
	if err != nil {
		before = time.Now().Add(time.Hour)
	}
	words := strings.ToLower(q.Get("q"))
	all := c.org.list(func(s *snap) bool {
		return s.UpdatedAt.Before(before) && (words == "" || strings.Contains(strings.ToLower(s.Title), words))
	})
	more := len(all) > 100
	if more {
		all = all[:100]
	}
	return c.boardAnswer(all, map[string]any{"more": more})
}

func (o *org) task(id string) *snap {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.tasks[id]
}

func (c *call) taskGet() (any, error) {
	id := c.r.PathValue("id")
	s := c.org.task(id)
	if s == nil {
		return nil, errNotFound
	}
	// The newest page by default, or the one before a place. With after: the ones that follow a place, oldest first, so
	// that nobody who keeps asking misses any. The task was looked up first, so its events are never behind it.
	ctx, q := c.r.Context(), c.r.URL.Query()
	where, order, at := `pos<?`, `desc`, int64(1<<62)
	if n, err := strconv.ParseInt(q.Get("before"), 10, 64); err == nil && n > 0 {
		at = n
	}
	forward := q.Has("after")
	var first, last int64
	if forward {
		n, err := strconv.ParseInt(q.Get("after"), 10, 64)
		if err != nil || n < 0 {
			return nil, fail(400, "bad_request", "The place to go on from must be a number.")
		}
		where, order, at, last = `pos>?`, `asc`, n, n
	}
	const page = 1000
	var places []int64
	var size, largest int64
	more := false
	err := rows(ctx, c.org.db.r, func(rs *sql.Rows) error {
		var pos, n int64
		if err := rs.Scan(&pos, &n); err != nil {
			return err
		}
		if more = more || len(places) == page || (len(places) > 0 && size+n > answerSize); !more {
			places, size, largest = append(places, pos), size+n, max(largest, n)
		}
		return nil
	}, `select pos, length(body) from events where task=? and `+where+` and not hidden order by pos `+order+` limit ?`, id, at, page+1)
	if err != nil {
		return nil, err
	}
	later := more
	if !forward {
		slices.Reverse(places)
		if err := c.org.db.r.QueryRowContext(ctx, `select exists(select 1 from events where task=? and pos>=? and not hidden)`, id, at).Scan(&later); err != nil {
			return nil, err
		}
	}
	if len(places) > 0 {
		first, last = places[0], places[len(places)-1]
	}
	v := s.as(c.lookAt(&s.task))
	if v.PromptCut {
		if err := c.fullPrompt(v); err != nil {
			return nil, err
		}
	}
	head, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	release, err := c.org.hold(ctx, 2*largest+int64(len(head)))
	if err != nil {
		return nil, err
	}
	return raw{kind: "application/json", release: release, body: func(w io.Writer) error {
		_, _ = fmt.Fprintf(w, `{"task":%s,"events":[`, head)
		sep := ""
		for _, pos := range places {
			b, err := c.org.body(ctx, pos)
			if err != nil {
				return err
			}
			if b == nil {
				continue // taken out just now
			}
			_, _ = io.WriteString(w, sep)
			if _, err := w.Write(b); err != nil {
				return err
			}
			sep = ","
		}
		_, err := fmt.Fprintf(w, `],"first":%d,"last":%d,"more":%v,"later":%v}`, first, last, more, later)
		return err
	}}, nil
}

func (c *call) fullPrompt(v *task) error {
	var body []byte
	var ev core.Event
	var s core.TaskSpec
	err := c.org.db.r.QueryRowContext(c.r.Context(), `select body from events where task=? and kind=? and not hidden order by pos limit 1`, v.ID, core.TaskCreated).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err == nil && json.Unmarshal(body, &ev) == nil && json.Unmarshal(ev.Data, &s) == nil {
		v.Prompt, v.PromptCut = s.Prompt, false
	}
	return err
}

func (c *call) taskNew() (any, error) {
	var s core.TaskSpec
	if err := c.read(&s); err != nil {
		return nil, err
	}
	s.Prompt = strings.TrimSpace(strings.ToValidUTF8(s.Prompt, ""))
	s.Title = clean(s.Title, 120)
	if s.Prompt == "" {
		s.Prompt = s.Title
	}
	if s.Prompt == "" {
		return nil, fail(400, "no_prompt", "Say what the agent should do.")
	}
	if len(s.Prompt) > maxText {
		return nil, fail(413, "too_large", "That is too long. Put long text in a file in the project and point the agent to it.")
	}
	if s.Title == "" {
		first, _, _ := strings.Cut(s.Prompt, "\n")
		s.Title = clean(first, 80)
	}
	if s.Agent == "" {
		return nil, fail(400, "no_agent", "Choose which agent should do it.")
	}
	for _, v := range []string{s.Agent, s.Model, s.Base, s.Reviewer, s.Project, s.Runner} {
		if len(v) > 200 || clean(v, 200) != v {
			return nil, fail(400, "bad_request", "One of the choices has a character in it that is not allowed.")
		}
	}
	if s.Mode != "" && s.Mode != "ask" && s.Mode != "auto" {
		return nil, fail(400, "bad_request", "The mode must be ask or auto.")
	}
	s.From, s.Evidence = nil, nil // these come from a hunt: see fix
	if s.Hunt != nil {
		if s.Hunt.Minutes < 5 || s.Hunt.Minutes > 8*60 || !(s.Hunt.USD >= 0 && s.Hunt.USD <= 10_000) {
			return nil, fail(400, "bad_request", "A hunt takes between 5 minutes and 8 hours.")
		}
		s.Mode = "hunt"
	}
	v, err := c.launch(s, "started this task with "+s.Agent)
	if err != nil {
		return nil, err
	}
	return v.as(c.lookAt(&v.task)), nil
}

// launch gives a new task to its machine.
func (c *call) launch(s core.TaskSpec, said string) (*snap, error) {
	st, err := c.billing(c.r.Context())
	if err != nil {
		return nil, err
	}
	if !st.CanStart {
		return nil, fail(402, "plan", "%s", either(st.Notice, "New tasks are paused on this plan."))
	}
	if err := c.org.roomForTask(); err != nil {
		return nil, err
	}
	r, err := c.org.runnerFor(s.Project, s.Runner)
	if err != nil {
		return nil, err
	}
	s.Runner = r.ID
	s.ID = strings.ToLower(newID("")[:12])
	data, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	err = c.org.write(c.r.Context(), func(t *tx) error {
		if err := t.hubEvent(s.ID, core.TaskCreated, c.user, s); err != nil {
			return err
		}
		if err := t.send(r.ID, c.command("task.start", s.ID, data)); err != nil {
			return err
		}
		return t.record(c.actor(), "started", t.look(s.ID), said, "")
	})
	if err != nil {
		return nil, err
	}
	return c.org.task(s.ID), nil
}

// bugs reads what a hunt found, with everything there is about each.
func (c *call) bugs(id string) ([]core.Bug, error) {
	rs, err := c.org.db.r.QueryContext(c.r.Context(), `select body from events where task=? and kind=? and not hidden order by pos`, id, core.HuntBug)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []core.Bug{}
	for rs.Next() {
		var body []byte
		var ev core.Event
		var b core.Bug
		if err := rs.Scan(&body); err != nil {
			return nil, err
		}
		if json.Unmarshal(body, &ev) == nil && json.Unmarshal(ev.Data, &b) == nil && b.ID != "" {
			out = put(out, b, func(x core.Bug) bool { return x.ID == b.ID })
		}
	}
	return out, rs.Err()
}

func (c *call) taskBugs() (any, error) {
	id := c.r.PathValue("id")
	if c.org.task(id) == nil {
		return nil, errNotFound
	}
	bugs, err := c.bugs(id)
	return map[string]any{"bugs": bugs}, err
}

// fix starts a task for each of the bugs, which may only merge when the bug's own test comes out well.
func (c *call) fix() (any, error) {
	var in struct {
		Bugs []string `json:"bugs"`
		Mode string   `json:"mode"`
	}
	if err := c.read(&in); err != nil {
		return nil, err
	}
	v := c.org.task(c.r.PathValue("id"))
	if v == nil || v.Hunt == nil {
		return nil, errNotFound
	}
	if in.Mode != "auto" {
		in.Mode = "ask"
	}
	if len(in.Bugs) == 0 || len(in.Bugs) > 20 {
		return nil, fail(400, "bad_request", "Choose between 1 and 20 bugs at a time.")
	}
	bugs, err := c.bugs(v.ID)
	if err != nil {
		return nil, err
	}
	c.org.fixing.Lock() // two people who press at once get one task between them
	defer c.org.fixing.Unlock()
	under := map[string]bool{}
	for _, s := range c.org.list(func(s *snap) bool { return s.From != nil && s.From.Hunt == v.ID && s.State != core.Stopped }) {
		under[s.From.Bug] = true
	}
	var specs []core.TaskSpec
	for _, id := range in.Bugs {
		i := slices.IndexFunc(bugs, func(b core.Bug) bool { return b.ID == id })
		if i < 0 || bugs[i].State == core.BugNew {
			return nil, fail(409, "wrong_state", "That bug has not been checked yet.")
		}
		if under[id] {
			return nil, fail(409, "wrong_state", "Somebody already started a fix for that bug. Stop that one first to start another.")
		}
		under[id] = true
		b := bugs[i]
		s := core.TaskSpec{Project: v.Project, Runner: v.Runner, Title: clean("Fix: "+b.Title, 120), Prompt: fixPrompt(b), Agent: v.Agent, Model: v.Model, Mode: in.Mode, Base: v.Base,
			From: &core.BugRef{Hunt: v.ID, Bug: b.ID}}
		if b.State == core.BugProven {
			s.Evidence = b.Evidence
		}
		specs = append(specs, s)
	}
	out := []*task{}
	for _, s := range specs {
		n, err := c.launch(s, "started a fix for a bug that a hunt found")
		if err != nil {
			if len(out) > 0 {
				break // the rest can be started later
			}
			return nil, err
		}
		out = append(out, n.as(c.lookAt(&n.task)))
	}
	return map[string]any{"tasks": out}, nil
}

func fixPrompt(b core.Bug) string {
	var s strings.Builder
	where := b.File
	if b.Line > 0 {
		where = fmt.Sprintf("%s, line %d", b.File, b.Line)
	}
	fmt.Fprintf(&s, "Repair this bug: %s\n\n", b.Title)
	if where != "" {
		fmt.Fprintf(&s, "Where: %s\n\n", where)
	}
	fmt.Fprintf(&s, "What happens:\n%s\n", b.Text)
	if b.Why != "" {
		fmt.Fprintf(&s, "\nWhat the agent that checked it says:\n%s\n", b.Why)
	}
	if e := b.Evidence; e != nil && b.State == core.BugProven {
		fmt.Fprintf(&s, "\nThis test fails because of it, with the words %q. It is not in your folder. Gatehouse runs it on your change, and the change can only be merged when it passes. Run with: %s\n", e.Shows, e.Command)
		for _, f := range e.Files {
			fmt.Fprintf(&s, "\n--- %s\n%s\n", f.Path, f.Text)
		}
	}
	s.WriteString("\nFind the real cause and repair that, not only this one case. Look whether the same mistake is made elsewhere. Add a test for it to the project's own tests, in their style, if the project has any. " +
		"Change nothing else. If you find that it is not a bug after all, change nothing and say why.")
	return cut(s.String(), maxText)
}

func (c *call) command(kind, task string, data []byte) core.Command {
	return core.Command{ID: newID("c_"), Kind: kind, Task: task, Actor: c.actor(), Data: data}
}

// ---- What a person can press ----

type action struct {
	kind   string
	text   bool // carries words
	states []core.State
	said   string
}

var actions = map[string]action{
	"message": {"task.message", true, []core.State{core.Queued, core.Working, core.Waiting, core.Checking, core.Review, core.Ready, core.Failed, core.Stopped},
		"wrote to the agent"},
	// The machine decides whether a stop during a merge was in time, and its news says which.
	"stop": {"task.stop", false, []core.State{core.Queued, core.Working, core.Waiting, core.Checking, core.Review, core.Ready, core.Merging, core.Failed},
		"asked to stop the task"},
	"retry":    {"task.retry", false, []core.State{core.Ready, core.Failed, core.Stopped, core.Found}, "tried again"},
	"sendback": {"task.sendback", true, []core.State{core.Waiting, core.Ready, core.Failed, core.Stopped}, "sent the work back"},
}

// refusal says truly why something cannot be done to a task as it is now.
func refusal(name string, s core.State) string {
	switch {
	case s == core.Done:
		return "This task is already merged. Start a new task instead."
	case s == core.Stopped && name == "stop":
		return "This task is already stopped."
	case s == core.Found:
		return "This hunt has ended. Let it go on, or start another one."
	case s == core.Merging:
		return "This task is being merged right now. Stop it first, or wait until the merge has ended."
	case name == "retry":
		return "This task is still going, so there is nothing to try again yet."
	}
	return "This task is not waiting for you, so it cannot be sent back yet."
}

func (c *call) act(name string, a action) (any, error) {
	var in core.TextData
	if err := c.read(&in); err != nil {
		return nil, err
	}
	var data []byte
	said := a.said
	if a.text {
		in.Text = strings.TrimSpace(strings.ToValidUTF8(in.Text, ""))
		if in.Text == "" {
			return nil, fail(400, "no_text", "Write something first.")
		}
		if len(in.Text) > maxText {
			return nil, fail(413, "too_large", "That is too long to send in one go.")
		}
		data, _ = json.Marshal(in)
		said += ": " + clean(in.Text, 500)
	}
	return c.press(c.r.PathValue("id"), func(t *tx, v *task) (core.Command, error) {
		if !slices.Contains(a.states, v.State) {
			return core.Command{}, fail(409, "wrong_state", "%s", refusal(name, v.State))
		}
		if a.text && v.Hunt != nil {
			return core.Command{}, fail(409, "wrong_state", "A hunt takes no messages. Start another one, and say there what it should look at.")
		}
		if _, err := t.takeBack(`task=?`, v.ID); err != nil {
			return core.Command{}, err
		}
		if name == "stop" { // "allow" must not run anything after it
			if _, err := t.Exec(`delete from commands where task=? and json_extract(cast(body as text),'$.kind')='ask.answer'`, v.ID); err != nil {
				return core.Command{}, err
			}
		}
		return c.command(a.kind, v.ID, data), t.record(c.actor(), name, v, said, "")
	})
}

type approval struct {
	id, task string
	cleared  bool
}

// takeBack withdraws approvals: from here on no machine gets leave to merge with them.
func (t *tx) takeBack(where string, args ...any) (out []approval, err error) {
	rs, err := t.Query(`delete from approvals where `+where+` returning id, task, cleared`, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	for rs.Next() {
		var a approval
		if err := rs.Scan(&a.id, &a.task, &a.cleared); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	if err := rs.Err(); err != nil {
		return nil, err
	}
	for _, a := range out {
		if _, err := t.Exec(`delete from commands where id=?`, a.id); err != nil {
			return nil, err
		}
		if v := t.edit(a.task); v != nil && !a.cleared { // one that was cleared may be merged already: its machine will say
			v.pressed = ""
			t.touched(a.task)
			if err := putTask(t.Tx, v); err != nil { // the log does not hold this change
				return nil, err
			}
		}
	}
	return out, nil
}

// press records what a person did to a task and leaves the command for its machine, both or neither.
func (c *call) press(id string, fn func(*tx, *task) (core.Command, error)) (any, error) {
	online := false
	err := c.org.write(c.r.Context(), func(t *tx) error {
		v := t.look(id)
		if v == nil {
			return errNotFound
		}
		on, known := c.org.online(v.Runner)
		if !known {
			return fail(409, "machine_gone", "The machine this task lives on was disconnected from this organisation. Join it again with a new code, and the task goes on where it was.")
		}
		cmd, err := fn(t, v)
		if err != nil {
			return err
		}
		online = on
		return t.send(v.Runner, cmd)
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "online": online}, nil
}

func (c *call) answer() (any, error) {
	var in core.Answer
	if err := c.read(&in); err != nil {
		return nil, err
	}
	in.Ask = c.r.PathValue("id")
	in.Text = strings.ToValidUTF8(in.Text, "")
	if len(in.Text) > maxText || len(in.Choice) > maxText {
		return nil, fail(413, "too_large", "That is too long to send in one go.")
	}
	var at []string
	for _, s := range c.org.list(func(s *snap) bool {
		return slices.ContainsFunc(s.Asks, func(a core.Ask) bool { return a.ID == in.Ask })
	}) {
		at = append(at, s.ID)
	}
	if len(at) != 1 {
		return nil, fail(409, "answered", "This question was already answered, or the agent no longer needs an answer.")
	}
	return c.press(at[0], func(t *tx, v *task) (core.Command, error) {
		i := slices.IndexFunc(v.Asks, func(a core.Ask) bool { return a.ID == in.Ask })
		if i < 0 { // someone else was a moment quicker
			return core.Command{}, fail(409, "answered", "This question was already answered, or the agent no longer needs an answer.")
		}
		ask := v.Asks[i]
		if in.Choice == "" && in.Text == "" {
			return core.Command{}, fail(400, "no_text", "Choose or write an answer first.")
		}
		if len(ask.Choices) > 0 && !slices.Contains(ask.Choices, in.Choice) && (ask.Kind == "permission" || in.Text == "") {
			return core.Command{}, fail(400, "bad_choice", "That is not one of the answers: %s.", strings.Join(ask.Choices, ", "))
		}
		data, _ := json.Marshal(in)
		if err := t.hubEvent(v.ID, core.AskAnswered, c.user, in); err != nil {
			return core.Command{}, err
		}
		said := `answered "` + clean(either(in.Text, in.Choice), 300) + `" to: ` + clean(ask.Title+" "+ask.Detail, 500)
		return c.command("ask.answer", v.ID, data), t.record(c.actor(), "answered", v, said, "")
	})
}

// approve is the one press everything else exists for: a signed-in person, one exact commit, one signature.
func (c *call) approve() (any, error) {
	var in struct {
		Head, Override string
		Passkey        json.RawMessage
	}
	if err := c.read(&in); err != nil {
		return nil, err
	}
	in.Override = strings.TrimSpace(strings.ToValidUTF8(in.Override, ""))
	if len(in.Override) > 4000 {
		return nil, fail(413, "too_large", "Please give a shorter reason.")
	}
	id := c.r.PathValue("id")
	if c.org.task(id) == nil {
		return nil, errNotFound
	}
	method := "session"
	if len(in.Passkey) > 0 && string(in.Passkey) != "null" {
		if err := c.checkKey(c.approvalPurpose(id, in.Head, in.Override), in.Passkey); err != nil {
			return nil, err
		}
		method = "passkey"
	} else if c.mem.PasskeyApprovals {
		return nil, fail(403, "passkey_needed", "%s asks for a passkey when approving. Use your fingerprint, face or security key.", c.mem.Name)
	}
	return c.press(id, func(t *tx, v *task) (core.Command, error) {
		if err := c.mayApprove(v, in.Head, in.Override); err != nil {
			return core.Command{}, err
		}
		p := core.Proof{ID: newID("a_"), Runner: v.Runner, Task: v.ID, Head: v.Head, Override: in.Override, User: c.user.ID, Name: c.user.Name,
			Method: method, At: time.Now().UTC()}
		a := core.Approval{Head: p.Head, Override: p.Override, Method: method, Proof: p.Sign(c.org.key)}
		data, err := json.Marshal(a)
		if err != nil {
			return core.Command{}, err
		}
		if _, err := t.takeBack(`task=?`, id); err != nil {
			return core.Command{}, err
		}
		if _, err := t.Exec(`insert into approvals(id, runner, task, head, user, name) values(?,?,?,?,?,?)`, p.ID, p.Runner, p.Task, p.Head, p.User, p.Name); err != nil {
			return core.Command{}, err
		}
		t.edit(id).pressed = v.Head
		t.touched(id)
		kind, said := "approved", "approved this exact version"
		if in.Override != "" {
			kind, said = "overrode", "approved this exact version with a reason: "+in.Override
		}
		if len(v.Blockers) > 0 {
			said += " (despite: " + strings.Join(v.Blockers, "; ") + ")"
		}
		if len(v.Notes) > 0 {
			said += " (knowing: " + strings.Join(v.Notes, "; ") + ")"
		}
		if method == "passkey" {
			said += ", using a passkey"
		}
		cmd := c.command("task.approve", v.ID, data)
		cmd.ID = p.ID
		return cmd, t.record(c.actor(), kind, v, said, a.Proof)
	})
}

func (c *call) mayApprove(v *task, head, override string) error {
	switch {
	case v.State == core.Done || v.State == core.Merging || (v.pressed != "" && v.pressed == v.Head):
		return fail(409, "already_approved", "This was already approved.")
	case head == "" || head != v.Head:
		return fail(409, "head_moved", "The code changed since you looked at it. Look at the new version, then approve that one.")
	case v.State != core.Ready:
		return fail(409, "not_ready", "This is not ready to approve yet.")
	case c.mem.OtherApprover && v.CreatedBy == c.user.ID:
		return fail(403, "own_task", "You started this task, so someone else has to approve it.")
	case len(v.Blockers) > 0 && override == "":
		return fail(409, "blocked", "This can only be approved with a written reason: %s", strings.Join(v.Blockers, "; "))
	}
	return nil
}

// ---- Live questions to a machine ----

type liveCall struct {
	runner string
	answer chan []byte
}

// ask puts a question to a machine and waits. It is never stored: if either side goes away, the person just asks again.
func (c *call) ask(ctx context.Context, runnerID string, cmd core.Command, stored bool) ([]byte, error) {
	o := c.org
	l := &liveCall{runner: runnerID, answer: make(chan []byte, 1)}
	o.mu.Lock()
	r := o.runners[runnerID]
	if r == nil || !o.isOnlineLocked(r) {
		o.mu.Unlock()
		return nil, fail(503, "offline", "The machine with this code is not connected right now. Start Gatehouse there and try again.")
	}
	o.live[cmd.ID] = l
	if !stored {
		r.liveCmds = append(r.liveCmds, cmd)
		poke(r.wake)
	}
	name := r.Name
	o.mu.Unlock()
	defer func() {
		o.mu.Lock()
		delete(o.live, cmd.ID)
		if r := o.runners[runnerID]; r != nil {
			r.liveCmds = slices.DeleteFunc(r.liveCmds, func(x core.Command) bool { return x.ID == cmd.ID })
		}
		o.mu.Unlock()
	}()
	if stored {
		if err := o.write(ctx, func(t *tx) error { return t.send(runnerID, cmd) }); err != nil {
			return nil, err
		}
	}
	select {
	case b := <-l.answer:
		if err := c.still(ctx); err != nil { // they may have been removed while the machine was thinking
			return nil, err
		}
		var e struct{ Error string }
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			return nil, fail(422, "machine_said_no", "%s", cut(e.Error, 2000))
		}
		return b, nil
	case <-time.After(20 * time.Second):
		return nil, fail(504, "slow_machine", "%s did not answer in time. Please try again.", name)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type diffFile struct {
	Path    string `json:"path"`
	OldPath string `json:"old_path"`
	Status  string `json:"status"`
	Added   int    `json:"added"`
	Removed int    `json:"removed"`
	Patch   string `json:"patch"`
	Unseen  string `json:"unseen,omitempty"` // why it cannot be shown
}

func (c *call) taskDiff() (any, error) {
	s := c.org.task(c.r.PathValue("id"))
	if s == nil {
		return nil, errNotFound
	}
	b, err := c.ask(c.r.Context(), s.Runner, c.command("diff.get", s.ID, nil), false)
	if err != nil {
		return nil, err
	}
	d := struct {
		Head      string     `json:"head"`
		Base      string     `json:"base"`
		Files     []diffFile `json:"files"`
		Truncated bool       `json:"truncated"`
	}{Files: []diffFile{}}
	release, err := c.org.hold(c.r.Context(), 3*int64(len(b)))
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &d); err != nil {
		release()
		return nil, fail(502, "machine_said_no", "The machine's answer could not be read. Please try again.")
	}
	return raw{kind: "application/json", release: release, body: func(w io.Writer) error { return json.NewEncoder(w).Encode(d) }}, nil
}

// ---- Projects ----

type projectView struct {
	core.Project
	Runner     string `json:"runner"`
	RunnerName string `json:"runner_name"`
	Online     bool   `json:"online"`
}

func (c *call) projects() (any, error) {
	_, p := c.org.machines()
	return map[string]any{"projects": p}, nil
}

func (c *call) projectAdd() (any, error) {
	var in struct{ Runner, Path string }
	if err := c.read(&in); err != nil {
		return nil, err
	}
	if in.Path == "" || len(in.Path) > 4096 {
		return nil, fail(400, "no_path", "Give the folder of the project on that machine.")
	}
	r, err := c.org.runnerFor("", in.Runner)
	if err != nil {
		return nil, err
	}
	data, _ := json.Marshal(map[string]string{"path": in.Path})
	b, err := c.ask(c.r.Context(), r.ID, c.command("project.add", "", data), true)
	if err != nil {
		return nil, err
	}
	var p core.Project
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fail(502, "machine_said_no", "The machine's answer could not be read. Please try again.")
	}
	return projectView{p, r.ID, r.Name, true}, c.note("project", "added the project "+clean(p.Name, 200)+" on "+r.Name)
}

// ---- Imported history ----

type historyView struct {
	ID      int64           `json:"id"`
	Source  string          `json:"source"`
	Type    string          `json:"type"`
	Ref     string          `json:"ref"`
	Title   string          `json:"title"`
	At      time.Time       `json:"at"`
	Snippet string          `json:"snippet,omitempty"`
	Body    json.RawMessage `json:"body,omitempty"`
}

func (t *tx) remember(ev core.Event) error {
	var i core.ImportedItem
	if json.Unmarshal(ev.Data, &i) != nil {
		return nil
	}
	var known int
	if err := t.QueryRow(`select count(*) from history where source=? and type=? and ref=?`, i.Source, i.Type, i.Ref).Scan(&known); err != nil {
		return err
	}
	if known == 0 && (t.o.imports.Load() >= int64(t.o.h.c.Limits.Imports) || t.o.full()) {
		t.o.leftOut.Add(1)
		return nil
	}
	if len(i.Body) == 0 {
		i.Body = json.RawMessage("null")
	}
	var id int64
	err := t.QueryRow(`insert into history(source,type,ref,title,at,body) values(?,?,?,?,?,?) on conflict do update set title=excluded.title, at=excluded.at, body=excluded.body returning id`,
		i.Source, i.Type, i.Ref, clean(i.Title, 300), i.At.UnixMilli(), []byte(i.Body)).Scan(&id)
	if err != nil {
		return err
	}
	if known == 0 {
		t.o.imports.Add(1)
	}
	_, err = t.Exec(`insert or replace into history_words(rowid, title, body) values(?,?,?)`, id, i.Title, plainText(i.Body))
	return err
}

// plainText pulls the words out of an imported item, so that searching finds text and not JSON.
func plainText(b json.RawMessage) string {
	var v any
	if json.Unmarshal(b, &v) != nil {
		return ""
	}
	var out strings.Builder
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			out.WriteString(v)
			out.WriteByte('\n')
		case []any:
			for _, x := range v {
				walk(x)
			}
		case map[string]any:
			for _, x := range v {
				walk(x)
			}
		}
	}
	walk(v)
	return out.String()
}

func (c *call) history() (any, error) {
	q := c.r.URL.Query()
	var words []string
	for _, w := range strings.Fields(q.Get("q")) {
		words = append(words, `"`+strings.ReplaceAll(w, `"`, `""`)+`"*`)
	}
	skip, _ := strconv.Atoi(q.Get("before"))
	skip = max(skip, 0)
	const page = 50
	from, args := `from history h where 1=1`, []any{}
	if len(words) > 0 {
		from = `from history_words join history h on h.id=history_words.rowid where history_words match ?`
		args = append(args, strings.Join(words, " "))
	}
	if v := q.Get("type"); v != "" {
		from += ` and h.type=?`
		args = append(args, v)
	}
	var total int
	if err := c.org.db.r.QueryRowContext(c.r.Context(), `select count(*) `+from, args...).Scan(&total); err != nil {
		return nil, err
	}
	// The text around the first word is looked up only for what is shown: some of these are megabytes long.
	about := `''`
	if len(words) > 0 {
		about = `(select substr(w.body, max(1, instr(lower(w.body), ?)-60), 240) from history_words w where w.rowid=id)`
		args = append([]any{strings.ToLower(strings.Fields(q.Get("q"))[0])}, args...)
	}
	items := []historyView{}
	err := rows(c.r.Context(), c.org.db.r, func(rs *sql.Rows) error {
		var v historyView
		var at int64
		err := rs.Scan(&v.ID, &v.Source, &v.Type, &v.Ref, &v.Title, &at, &v.Snippet)
		v.At, v.Snippet = time.UnixMilli(at).UTC(), clean(v.Snippet, 300)
		items = append(items, v)
		return err
	}, `select id, substr(source,1,300), substr(type,1,300), substr(ref,1,300), title, at, `+about+` from (select h.id, h.source, h.type, h.ref, h.title, h.at `+from+`
		order by h.at desc, h.id desc limit ? offset ?) order by at desc, id desc`, append(args, page, skip)...)
	if err != nil {
		return nil, err
	}
	var next any
	if skip+len(items) < total {
		next = skip + len(items)
	}
	return map[string]any{"items": items, "total": total, "next": next, "left_out": c.org.leftOut.Load()}, nil
}

func (c *call) historyItem() (any, error) {
	ctx, id := c.r.Context(), c.r.PathValue("id")
	var size int64
	err := c.org.db.r.QueryRowContext(ctx, `select length(body) from history where id=?`, id).Scan(&size)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	release, err := c.org.hold(ctx, 5*size)
	if err != nil {
		return nil, err
	}
	var v historyView
	var at int64
	var body []byte
	err = c.org.db.r.QueryRowContext(ctx, `select id, source, type, ref, title, at, body from history where id=?`, id).
		Scan(&v.ID, &v.Source, &v.Type, &v.Ref, &v.Title, &at, &body)
	if err != nil {
		release()
		return nil, err
	}
	v.At, v.Body = time.UnixMilli(at).UTC(), shortened(body, answerSize)
	return raw{kind: "application/json", release: release, body: func(w io.Writer) error { return json.NewEncoder(w).Encode(v) }}, nil
}
