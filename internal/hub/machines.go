package hub

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"gatehouse/internal/core"
)

func (h *Hub) routesRunner() {
	h.handle("GET /api/runners", viewer, func(c *call) (any, error) {
		m, _ := c.org.machines()
		return map[string]any{"runners": m}, nil
	})
	h.handle("POST /api/runners/code", admin, (*call).runnerCode)
	h.handle("DELETE /api/runners/{id}", admin, (*call).runnerRemove)

	h.mux.HandleFunc("POST /runner/join", h.runnerJoin)
	h.machine("POST /runner/events", (*machine).events)
	h.machine("GET /runner/commands", (*machine).commands)
	h.machine("POST /runner/claim", (*machine).claim)
	h.machine("POST /runner/ack", (*machine).ack)
	h.machine("POST /runner/reply/{id}", (*machine).reply)
}

// ---- What people see of machines ----

type runnerView struct {
	core.RunnerInfo
	Online   bool       `json:"online"`
	LastSeen *time.Time `json:"last_seen"`
	JoinedAt time.Time  `json:"joined_at"`
}

const offlineAfter = 12 * time.Second

func (o *org) isOnlineLocked(r *runner) bool {
	return r.polls > 0 || time.Since(r.seen) < offlineAfter
}

func (o *org) online(id string) (on, known bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	r := o.runners[id]
	return r != nil && o.isOnlineLocked(r), r != nil
}

func (o *org) machines() ([]runnerView, []projectView) {
	o.mu.Lock()
	defer o.mu.Unlock()
	ms, ps := []runnerView{}, []projectView{}
	for _, r := range o.runners {
		v := runnerView{RunnerInfo: r.RunnerInfo, Online: o.isOnlineLocked(r), JoinedAt: r.joinedAt.UTC()}
		if !r.seen.IsZero() {
			t := r.seen.UTC()
			v.LastSeen = &t
		}
		if v.Agents == nil {
			v.Agents = []core.AgentInfo{}
		}
		if v.Projects == nil {
			v.Projects = []core.Project{}
		}
		for _, p := range r.Projects {
			ps = append(ps, projectView{p, r.ID, r.Name, v.Online})
		}
		ms = append(ms, v)
	}
	slices.SortFunc(ms, func(a, b runnerView) int { return strings.Compare(a.Name+a.ID, b.Name+b.ID) })
	slices.SortFunc(ps, func(a, b projectView) int { return strings.Compare(a.Name+a.Runner, b.Name+b.Runner) })
	return ms, ps
}

// noticeOffline tells open pages about machines that went quiet.
func (o *org) noticeOffline() {
	o.mu.Lock()
	defer o.mu.Unlock()
	changed := false
	for _, r := range o.runners {
		if on := o.isOnlineLocked(r); on != r.online {
			r.online, changed = on, true
		}
	}
	if changed {
		o.push(runnersChanged)
		o.nudge()
	}
}

const (
	agentQuiet   = 10 * time.Minute
	machineQuiet = time.Minute
)

// listen marks tasks that should be moving but have gone silent, and knocks once for each.
func (o *org) listen(now time.Time) error {
	type silence struct {
		since   *time.Time
		offline bool
	}
	found := map[string]silence{}
	o.mu.Lock()
	for id, s := range o.tasks {
		var q silence
		switch s.State {
		case core.Working, core.Checking, core.Review, core.Merging:
			seen := o.opened // a hub that just started gives machines a moment to come back
			r := o.runners[s.Runner]
			if r != nil && r.seen.After(seen) {
				seen = r.seen
			}
			if (r == nil || r.polls == 0) && now.Sub(seen) > machineQuiet {
				if r == nil || r.seen.IsZero() {
					seen = s.heard
				}
				q = silence{&seen, true}
			} else if s.State == core.Working && now.Sub(s.heard) > agentQuiet {
				q = silence{&s.heard, false}
			}
		}
		if (q.since == nil) != (s.QuietSince == nil) || q.offline != s.Offline {
			found[id] = q
		}
	}
	o.mu.Unlock()
	if len(found) == 0 {
		return nil
	}
	return o.write(context.Background(), func(t *tx) error {
		for id, q := range found {
			v := t.edit(id)
			if q.since != nil && now.Sub(v.heard) < machineQuiet { // it spoke while we were looking
				continue
			}
			v.QuietSince, v.Offline = nil, q.offline
			if q.since != nil {
				at := q.since.UTC()
				v.QuietSince = &at
				if !v.knocked {
					v.knocked = true
					n := notice{Org: o.id, Task: id, Tag: id, Title: "An agent has gone quiet", Body: v.Title + "\nNothing has been heard from it for 10 minutes. Have a look."}
					if q.offline {
						n.Title, n.Body = "A machine is out of touch", v.Title+"\n"+either(v.RunnerName, "Its machine")+" has not been heard from. Is it switched on?"
					}
					t.notices = append(t.notices, n)
				}
			}
			t.touched(id)
		}
		return nil
	})
}

// runnerFor picks the machine for a project: the one asked for, else one that has it, connected ones first.
func (o *org) runnerFor(project, want string) (core.RunnerInfo, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	var best *runner
	for _, r := range o.runners {
		has := project == "" || slices.ContainsFunc(r.Projects, func(p core.Project) bool { return p.ID == project })
		if (want != "" && r.ID != want) || !has {
			continue
		}
		on, bestOn := o.isOnlineLocked(r), best != nil && o.isOnlineLocked(best)
		if best == nil || (on && !bestOn) || (on == bestOn && r.ID < best.ID) {
			best = r
		}
	}
	if best == nil {
		if project == "" {
			return core.RunnerInfo{}, fail(404, "no_machine", "That machine is not connected to this organisation.")
		}
		return core.RunnerInfo{}, fail(404, "no_project", "No machine here has that project. Add it first.")
	}
	return best.RunnerInfo, nil
}

func newCode(tx *sql.Tx, org, by string) (string, error) {
	s := rand.Text()[:16]
	code := s[:4] + "-" + s[4:8] + "-" + s[8:12] + "-" + s[12:]
	_, err := tx.Exec(`insert into codes values(?,?,?,?)`, hash(s), org, by, now()+600)
	return code, err
}

func (c *call) runnerCode() (any, error) {
	var code string
	err := c.h.db.tx(c.r.Context(), func(tx *sql.Tx) (err error) {
		code, err = newCode(tx, c.mem.Org, c.user.ID)
		return err
	})
	return map[string]any{"code": code, "url": c.h.origin, "expires_at": time.Now().Add(10 * time.Minute).UTC(), "command": "gatehouse join " + c.h.origin + " " + code}, err
}

func (c *call) runnerRemove() (any, error) {
	res, err := c.h.db.w.ExecContext(c.r.Context(), `delete from runners where id=? and org=?`, c.r.PathValue("id"), c.mem.Org)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, errNotFound
	}
	name := c.org.dropRunner(c.r.PathValue("id"))
	return map[string]any{"ok": true}, c.note("machine", "disconnected the machine "+name)
}

// dropRunner disconnects a machine whose token is already gone. Its tasks and what waits for it stay, in case it is
// joined again; approvals do not, because a person should look again by then.
func (o *org) dropRunner(id string) (name string) {
	_ = o.write(context.Background(), func(t *tx) error {
		if err := t.forget(id); err != nil {
			return err
		}
		_, err := t.Exec(`delete from runners where id=?`, id)
		return err
	})
	o.mu.Lock()
	defer o.mu.Unlock()
	if r := o.runners[id]; r != nil {
		name = r.Name
		var n int
		if o.h.db.r.QueryRow(`select count(*) from runners where id=?`, id).Scan(&n) == nil && n > 0 {
			return name // it was joined again while we were at it
		}
		delete(o.runners, id)
		poke(r.wake)
		o.push(runnersChanged)
		o.nudge()
	}
	return name
}

// forget cancels the approvals of a machine that was disconnected.
func (t *tx) forget(runner string) error {
	return t.cancel("the machine was disconnected before the merge", `runner=?`, runner)
}

func (t *tx) cancel(why, where string, args ...any) error {
	list, err := t.takeBack(where, args...)
	if err != nil {
		return err
	}
	for _, a := range list {
		said := "cancelled the approval because " + why
		if a.cleared {
			said = "cannot say whether this was merged: the machine already had leave to merge it, so it may still be merged"
		}
		if err := t.record(core.Actor{Type: "system", ID: "hub", Name: "The hub"}, "void", t.look(a.task), said, ""); err != nil {
			return err
		}
	}
	return nil
}

// ---- What machines call. A machine's token opens these and nothing else; a person's cookie opens none of them. ----

type machine struct {
	h    *Hub
	w    http.ResponseWriter
	r    *http.Request
	id   string
	hash string
	org  *org
	run  *runner
}

var (
	runnerRemoved = fail(401, "runner_removed", "This machine is no longer connected to the hub. Ask an admin for a new join code, then run `gatehouse join` again.")
	badCode       = fail(403, "bad_code", "That join code is wrong, was already used, or is older than 10 minutes. Ask for a new one.")
)

func (h *Hub) machine(pattern string, fn func(*machine) (any, error)) {
	h.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		m := &machine{h: h, w: w, r: r}
		release, err := m.enter()
		var out any
		if err == nil {
			defer release()
			out, err = fn(m)
		}
		h.reply(w, r, out, err)
	})
}

func (m *machine) enter() (func(), error) {
	token, ok := strings.CutPrefix(m.r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		return nil, runnerRemoved
	}
	m.hash = hash(token)
	var orgID string
	err := m.h.db.r.QueryRowContext(m.r.Context(), `select id, org from runners where hash=?`, m.hash).Scan(&m.id, &orgID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, runnerRemoved
	}
	if err != nil {
		return nil, err
	}
	o, release, err := m.h.org(orgID)
	if err != nil {
		return nil, err
	}
	o.mu.Lock()
	m.org, m.run = o, o.runners[m.id]
	if m.run != nil {
		m.run.seen = time.Now()
	}
	o.mu.Unlock()
	if m.run == nil {
		release()
		return nil, runnerRemoved
	}
	return release, nil
}

// still answers whether the machine is still connected; asked again after every wait.
func (m *machine) still() error {
	var n int
	if err := m.h.db.r.QueryRowContext(m.r.Context(), `select count(*) from runners where hash=?`, m.hash).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return runnerRemoved
	}
	return nil
}

func (m *machine) read(limit int64, into any) error {
	_ = http.NewResponseController(m.w).SetReadDeadline(time.Now().Add(60 * time.Second))
	in := bytes.NewBuffer(make([]byte, 0, min(max(m.r.ContentLength, 0), limit)+bytes.MinRead)) // the right size at once
	_, err := in.ReadFrom(http.MaxBytesReader(m.w, m.r.Body, limit))
	b := in.Bytes()
	if err != nil {
		return fail(413, "too_large", "That is more than %d MB in one go. Send less at a time.", limit>>20)
	}
	_ = http.NewResponseController(m.w).SetReadDeadline(time.Time{})
	if raw, ok := into.(*[]byte); ok {
		*raw = b
	} else if err := json.Unmarshal(b, into); err != nil {
		return fail(400, "bad_request", "The hub could not read that. Is this machine's Gatehouse up to date?")
	}
	return m.still()
}

func (h *Hub) runnerJoin(w http.ResponseWriter, r *http.Request) {
	out, err := h.join(w, r)
	h.reply(w, r, out, err)
}

var errPeeked = errors.New("only looking") // undoes the taking of the code

func (h *Hub) join(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Header.Get("Origin") != "" {
		return nil, fail(403, "origin", "Machines join from the terminal, not from a web page.")
	}
	var in struct {
		Code   string
		Peek   bool // only say whose code this is
		Info   core.RunnerInfo
		Secret string // the machine's own, made for this organisation: with it, it is known again
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(30 * time.Second))
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil || json.Unmarshal(b, &in) != nil {
		return nil, fail(400, "bad_request", "The hub could not read that.")
	}
	if n := len(in.Secret); n != 0 && (n < 32 || n > 200) {
		return nil, fail(400, "bad_request", "The machine's secret must have 32 to 200 characters.")
	}
	key := "join " + h.ip(r)
	if !h.limits.take(key, 10, 10*time.Minute) {
		return nil, tooMany
	}
	code := strings.Map(func(c rune) rune {
		if c == '-' || c == ' ' {
			return -1
		}
		return c
	}, strings.ToUpper(in.Code))
	id, token := newID("r_"), rand.Text()+rand.Text()
	name := either(clean(in.Info.Name, 80), "A machine")
	var orgID, orgName string
	var by user
	again, gone := false, false
	err = h.db.tx(r.Context(), func(tx *sql.Tx) error {
		var role string
		// The person who made the code must still be allowed to.
		err := tx.QueryRow(`delete from codes where hash=? and expires>? returning org, by`, hash(code), now()).Scan(&orgID, &by.ID)
		if err == nil {
			err = tx.QueryRow(`select u.name, m.role, o.name from members m join users u on u.id=m.user join orgs o on o.id=m.org where m.org=? and m.user=?`, orgID, by.ID).
				Scan(&by.Name, &role, &orgName)
		}
		if errors.Is(err, sql.ErrNoRows) || (err == nil && roles[role] < admin) {
			return badCode
		}
		if err == nil && in.Peek {
			err = errPeeked
		}
		if err != nil {
			return err
		}
		if in.Secret != "" {
			err := tx.QueryRow(`select runner from machines where org=? and secret=?`, orgID, hash(in.Secret)).Scan(&id)
			if again = err == nil; !again {
				if !errors.Is(err, sql.ErrNoRows) {
					return err
				}
				if _, err := tx.Exec(`insert into machines values(?,?,?)`, orgID, hash(in.Secret), id); err != nil {
					return err
				}
			}
		}
		var n int
		if err := tx.QueryRow(`select count(*) from runners where org=? and id!=?`, orgID, id).Scan(&n); err != nil {
			return err
		}
		var there int
		if err := tx.QueryRow(`select count(*) from runners where id=?`, id).Scan(&there); err != nil {
			return err
		}
		gone = again && there == 0
		if n >= h.c.Limits.Machines {
			return limitReached("This organisation already has %d machines, which is the most it can have. Remove one it no longer uses first.", n)
		}
		_, err = tx.Exec(`insert into runners values(?,?,?,?,?,?) on conflict(id) do update set hash=excluded.hash, by=excluded.by, name=excluded.name, joined=excluded.joined`,
			id, orgID, hash(token), by.ID, name, now())
		return err
	})
	if err == errPeeked {
		h.limits.giveBack(key)
		return map[string]any{"org": orgID, "org_name": orgName}, nil
	}
	if err != nil {
		return nil, err
	}
	h.limits.giveBack(key)
	o, release, err := h.org(orgID)
	if err != nil {
		return nil, err
	}
	defer release()
	o.mu.Lock()
	if old := o.runners[id]; old != nil {
		poke(old.wake) // a call still open with the old token finds that out now
	}
	o.runners[id] = &runner{RunnerInfo: core.RunnerInfo{ID: id, Name: name}, seen: time.Now(), wake: make(chan struct{}, 1), joinedBy: by.ID, joinedAt: time.Now()}
	o.mu.Unlock()
	err = o.write(r.Context(), func(t *tx) error {
		var have int64
		if err := t.QueryRow(`select coalesce(max(seq),0) from events where runner=?`, id).Scan(&have); err != nil {
			return err
		}
		t.have[id] = have
		if gone { // done when it was removed, unless the power went just then
			if err := t.forget(id); err != nil {
				return err
			}
		}
		if err := t.info(id, name, in.Info); err != nil {
			return err
		}
		said := "connected the machine "
		if again {
			said = "connected this machine again, with its earlier tasks: "
		}
		return t.record(core.Actor{Type: "user", ID: by.ID, Name: by.Name}, "machine", nil, said+name, "")
	})
	return map[string]any{"runner": id, "token": token, "hub_key": o.hub, "org": orgID, "org_name": orgName}, err
}

// info keeps what a machine says about itself. Its id and name are the hub's.
func (t *tx) info(id, name string, i core.RunnerInfo) error {
	i.ID, i.Name = id, name
	b, err := json.Marshal(i)
	if err != nil {
		return err
	}
	t.infos[id] = i
	_, err = t.Exec(`insert into runners values(?,?) on conflict(id) do update set info=excluded.info`, id, b)
	return err
}

const maxEvents = 1000

// events takes news from a machine. It answers only after the news is on disk, with the last one it has.
func (m *machine) events() (any, error) {
	var in struct{ Events []core.Event }
	const most = 8 << 20
	done, err := m.admit(most)
	if err != nil {
		return nil, err
	}
	defer done()
	if err := m.read(most, &in); err != nil {
		return nil, err
	}
	m.org.meter.spend(len(in.Events)*eventCost, m.h.c.Limits.Rate)
	if len(in.Events) > maxEvents {
		return nil, fail(413, "too_large", "Send at most %d events at a time.", maxEvents)
	}
	have := func() int64 {
		m.org.mu.Lock()
		defer m.org.mu.Unlock()
		return m.run.have
	}
	fresh := false
	for _, e := range in.Events {
		if e.Runner != m.id {
			return nil, fail(400, "wrong_runner", "Event %d is marked as coming from another machine.", e.Seq)
		}
		fresh = fresh || e.Seq > have()
	}
	if fresh && m.org.bytes.Load() > m.h.c.Limits.Bytes/10*11 {
		return nil, fail(507, "limit", "This organisation has no space left on the hub. The machine keeps its news and sends it once an owner has made room.")
	}
	if fresh {
		if err := m.org.write(m.r.Context(), func(t *tx) error { return m.take(t, in.Events) }); err != nil {
			return nil, err
		}
	}
	out := map[string]any{"have": have()}
	if len(in.Events) == 0 { // a machine saying hello may not know yet whose it is
		var name string
		if err := m.h.db.r.QueryRowContext(m.r.Context(), `select name from orgs where id=?`, m.org.id).Scan(&name); err != nil {
			return nil, err
		}
		out["org"], out["org_name"] = m.org.id, name
	}
	return out, nil
}

func (m *machine) take(t *tx, events []core.Event) error {
	have := m.run.have
	if n, ok := t.base.have[m.id]; ok {
		have = n
	}
	for _, ev := range events {
		if ev.Seq <= have {
			continue
		}
		if ev.Seq != have+1 {
			break
		}
		have++
		if err := m.takeOne(t, ev); err != nil {
			return err
		}
	}
	t.have[m.id] = have
	return nil
}

func plainID(s string) bool {
	return len(s) <= 64 && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_") == ""
}

func (m *machine) takeOne(t *tx, ev core.Event) error {
	if ev.At.IsZero() || ev.At.After(time.Now().Add(time.Minute)) {
		ev.At = time.Now().UTC() // a clock that runs ahead must not keep a task on top of the board
	}
	shorten(&ev)
	if !plainID(ev.Task) || len(ev.Kind) > 64 {
		ev.Task, ev.Kind = "", "unknown"
	}
	switch ev.Kind {
	case core.TaskCreated:
		if t.look(ev.Task) == nil {
			// Started on the machine itself: it counts as started by the person who connected that machine.
			var name string
			_ = m.h.db.r.QueryRow(`select name from users where id=?`, m.run.joinedBy).Scan(&name)
			ev.Actor = core.Actor{Type: "user", ID: m.run.joinedBy, Name: name}
		}
	case core.RunnerHello:
		var i core.RunnerInfo
		if json.Unmarshal(ev.Data, &i) == nil {
			if err := t.info(m.id, m.run.Name, i); err != nil {
				return err
			}
		}
	case core.ProjectAdded:
		var p core.Project
		if json.Unmarshal(ev.Data, &p) == nil && p.ID != "" {
			i, ok := t.infos[m.id]
			if !ok {
				if i, ok = t.base.infos[m.id]; !ok {
					i = m.run.RunnerInfo
				}
			}
			i.Projects = append(slices.DeleteFunc(slices.Clone(i.Projects), func(x core.Project) bool { return x.ID == p.ID }), p)
			if err := t.info(m.id, m.run.Name, i); err != nil {
				return err
			}
		}
	case core.HistoryImport:
		if err := t.remember(ev); err != nil {
			return err
		}
	}
	var before core.State
	pressed := false
	if v := t.look(ev.Task); v != nil {
		before, pressed = v.State, v.pressed != ""
	}
	if err := t.event(ev); err != nil {
		return err
	}
	after := t.look(ev.Task)
	if after == nil || after.Runner != m.id || ev.Task == "" {
		return nil
	}
	if pressed && after.pressed == "" { // refused, or the task moved on
		if _, err := t.takeBack(`task=?`, ev.Task); err != nil {
			return err
		}
	}
	t.notices = append(t.notices, worthAKnock(m.org.id, ev, before, after)...)
	machine := core.Actor{Type: "system", ID: m.id, Name: m.run.Name}
	switch ev.Kind {
	case core.Merged:
		text := "merged it"
		if after.Merge != nil {
			text = "merged it into " + clean(after.Merge.Base, 200) + " as " + clean(after.Merge.Commit, 64)
			if after.Merge.URL != "" {
				text += " (" + clean(after.Merge.URL, 300) + ")"
			}
		}
		return t.record(machine, "merged", after, text, "")
	case core.MergeRefused:
		var r core.Refusal
		_ = json.Unmarshal(ev.Data, &r)
		return t.record(machine, "refused", after, "did not merge it: "+clean(strings.Join(r.Why, "; "), 1000), "")
	case core.ApprovalVoid:
		var d core.VoidData
		said := "cancelled the approval"
		if json.Unmarshal(ev.Data, &d) == nil && d.OldHead != d.NewHead {
			said += " because the code changed after it"
		}
		return t.record(machine, "void", after, said, "")
	}
	return nil
}

func (m *machine) commands() (any, error) {
	wait, _ := strconv.Atoi(m.r.URL.Query().Get("wait"))
	deadline := time.After(time.Duration(min(max(wait, 0), 60)) * time.Second)
	o := m.org
	o.mu.Lock()
	m.run.polls++
	if !m.run.online {
		m.run.online = true
		o.push(runnersChanged)
		o.nudge()
	}
	o.mu.Unlock()
	defer func() {
		o.mu.Lock()
		m.run.polls--
		m.run.seen = time.Now()
		o.mu.Unlock()
	}()
	for {
		cmds, size := []core.Command{}, 0
		err := rows(m.r.Context(), o.db.r, func(rs *sql.Rows) error {
			var b []byte
			var c core.Command
			if err := rs.Scan(&b); err != nil {
				return err
			}
			if size += len(b); size > answerSize && len(cmds) > 0 {
				return nil // these come the next time
			}
			err := json.Unmarshal(b, &c)
			cmds = append(cmds, c)
			return err
		}, `select body from commands where runner=? order by n limit 100`, m.id)
		if err != nil {
			return nil, err
		}
		o.mu.Lock()
		cmds = append(cmds, m.run.liveCmds...)
		m.run.liveCmds = nil
		o.mu.Unlock()
		if err := m.still(); err != nil {
			return nil, err
		}
		if len(cmds) > 0 {
			return map[string]any{"commands": cmds}, nil
		}
		select {
		case <-m.run.wake:
		case <-deadline:
			return map[string]any{"commands": cmds}, nil
		case <-m.r.Context().Done():
			return nil, m.r.Context().Err()
		case <-o.quit:
			return nil, errClosing
		}
	}
}

// claim answers which commands still stand: a machine that was frozen may hold some that were taken back since. With
// merge, it is asked right before a merge about the approval behind it, and what stands then may be merged.
func (m *machine) claim() (any, error) {
	var in struct {
		IDs   []string
		Merge string
	}
	if err := m.read(1<<20, &in); err != nil {
		return nil, err
	}
	stand := []string{}
	for _, id := range in.IDs {
		var n int
		if err := m.org.db.r.QueryRowContext(m.r.Context(), `select count(*) from commands where id=? and runner=?`, id, m.id).Scan(&n); err != nil {
			return nil, err
		}
		m.org.mu.Lock()
		l := m.org.live[id] // somebody waits for the answer; these are never stored
		m.org.mu.Unlock()
		if n > 0 || l != nil && l.runner == m.id {
			stand = append(stand, id)
		}
	}
	if in.Merge != "" {
		ok := false
		if err := m.org.write(m.r.Context(), func(t *tx) (err error) { ok, err = m.clear(t, in.Merge); return err }); err != nil {
			return nil, err
		}
		if ok {
			stand = append(stand, in.Merge)
		}
	}
	return map[string]any{"stand": stand}, m.still()
}

// clear gives leave to merge. It and every withdrawal go through the one writer, so whichever is first decides.
func (m *machine) clear(t *tx, id string) (bool, error) {
	var user, name, role string
	err := t.QueryRow(`select user, name from approvals where id=? and runner=?`, id, m.id).Scan(&user, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err == nil {
		err = m.still()
	}
	if err != nil {
		return false, err
	}
	err = m.h.db.r.QueryRowContext(m.r.Context(), `select role from members where org=? and user=?`, m.org.id, user).Scan(&role)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if roles[role] < member {
		if _, err := t.Exec(`update approvals set cleared=0 where id=?`, id); err != nil { // it asks again, so nothing was merged
			return false, err
		}
		return false, t.cancel(name+" may no longer approve here", `id=?`, id)
	}
	_, err = t.Exec(`update approvals set cleared=1 where id=?`, id)
	return err == nil, err
}

func (m *machine) ack() (any, error) {
	var in struct{ IDs []string }
	if err := m.read(1<<20, &in); err != nil {
		return nil, err
	}
	err := m.org.write(m.r.Context(), func(t *tx) error {
		for _, id := range in.IDs {
			if _, err := t.Exec(`delete from commands where id=? and runner=?`, id, m.id); err != nil {
				return err
			}
		}
		return nil
	})
	return map[string]any{"ok": true}, err
}

func (m *machine) reply() (any, error) {
	m.org.mu.Lock()
	l := m.org.live[m.r.PathValue("id")]
	m.org.mu.Unlock()
	if l == nil || l.runner != m.id {
		return map[string]any{"ok": true}, nil // nobody waits any more
	}
	const most = 8 << 20
	done, _, err := m.room(most)
	if err != nil {
		return nil, err
	}
	defer done()
	var b []byte
	if err := m.read(most, &b); err != nil {
		return nil, err
	}
	if !json.Valid(b) {
		return nil, fail(400, "bad_request", "The hub could not read that.")
	}
	select {
	case l.answer <- b:
	default:
	}
	return map[string]any{"ok": true}, nil
}
