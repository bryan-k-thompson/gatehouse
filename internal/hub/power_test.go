//go:build linux

package hub

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"gatehouse/internal/core"
)

// A power cut is worse than a kill: whatever was written but not yet synced may be on the disk, or not, or in part, in
// any combination. TestPowerCut records every write, sync and answer of a real hub at work, then cuts after each of them,
// builds disks such a cut could leave, starts a hub on each and compares it with what had been answered before the cut.
// GATEHOUSE_CUTS=all tries every place; otherwise a spread of them.

// ---- A disk that forgets ----

type change1 struct {
	off  int64 // -1: cut to size
	size int64
	data []byte
	done bool // finished, so that a sync which starts now covers it
}

type inode struct {
	kept    []byte // synced
	pending []*change1
}

type name struct {
	path string
	to   *inode // nil: removed
	dir  bool
}

type cutDisk struct {
	kept    map[string]name // names that are synced; a name counts only if its folder does
	pending []name
	now     map[string]name
}

func newDisk(root string) *cutDisk {
	d := &cutDisk{kept: map[string]name{}, now: map[string]name{}}
	d.kept[root] = name{path: root, dir: true}
	d.now[root] = d.kept[root]
	return d
}

func (d *cutDisk) set(n name) {
	d.pending = append(d.pending, n)
	if n.to == nil && !n.dir {
		delete(d.now, n.path)
	} else {
		d.now[n.path] = n
	}
}

func (c *change1) on(b []byte, torn *rand.Rand) []byte {
	if c.off < 0 {
		if int64(len(b)) > c.size {
			return b[:c.size:c.size]
		}
		return append(b, make([]byte, c.size-int64(len(b)))...)
	}
	if grow := c.off + int64(len(c.data)) - int64(len(b)); grow > 0 {
		b = append(b, make([]byte, grow)...)
	}
	const sector = 512
	for i := 0; i < len(c.data); {
		n := min(len(c.data)-i, sector-int(c.off+int64(i))%sector)
		if torn == nil || torn.IntN(2) == 0 {
			copy(b[c.off+int64(i):], c.data[i:i+n])
		}
		i += n
	}
	return b
}

// fsync keeps what was finished when it started. Files and names are kept apart: syncing a file does not keep its name.
func (d *cutDisk) fsync(path string, upto int, names int) {
	if n := d.now[path]; n.dir {
		var rest []name
		for i, p := range d.pending {
			if i >= names || filepath.Dir(p.path) != path {
				rest = append(rest, p)
			} else if p.to == nil && !p.dir {
				delete(d.kept, p.path)
			} else {
				d.kept[p.path] = p
			}
		}
		d.pending = rest
	} else if n.to != nil {
		var rest []*change1
		for i, c := range n.to.pending {
			if i < upto && c.done {
				n.to.kept = c.on(n.to.kept, nil)
			} else {
				rest = append(rest, c)
			}
		}
		n.to.pending = rest
	}
}

func (d *cutDisk) unsynced() bool {
	if len(d.pending) > 0 {
		return true
	}
	for _, n := range d.now {
		if n.to != nil && len(n.to.pending) > 0 {
			return true
		}
	}
	return false
}

type image map[string][]byte // a folder has nil

// cut gives what may be on the disk when the power goes now. r nil: nothing that was not synced, or everything (all).
func (d *cutDisk) cut(r *rand.Rand, all bool) image {
	keep := func() bool { return all || (r != nil && r.IntN(2) == 0) }
	names := maps.Clone(d.kept)
	lost := map[string]bool{} // of one name, changes are kept in order
	for _, n := range d.pending {
		if lost[n.path] || !keep() {
			lost[n.path] = true
		} else if n.to == nil && !n.dir {
			delete(names, n.path)
		} else {
			names[n.path] = n
		}
	}
	out := image{}
	seen := map[*inode][]byte{}
	for _, path := range slices.Sorted(maps.Keys(names)) {
		n := names[path]
		if _, ok := names[filepath.Dir(path)]; !ok && len(out) > 0 {
			delete(names, path)
			continue
		}
		if n.dir {
			out[path] = nil
			continue
		}
		b, ok := seen[n.to]
		if !ok {
			b = append([]byte{}, n.to.kept...)
			for _, c := range n.to.pending {
				if keep() {
					torn := r
					if all || r.IntN(4) > 0 {
						torn = nil
					}
					b = c.on(b, torn)
				}
			}
			seen[n.to] = b
		}
		out[path] = b
	}
	return out
}

// ---- What the hub had said by then ----

type promises struct {
	have     map[string]int64  // by machine token
	shown    map[int64]string  // number -> event id
	tasks    map[string]string // task -> what must be true of it
	people   int
	machines []string
}

func (p promises) clone() promises {
	p.have, p.shown, p.tasks, p.machines = maps.Clone(p.have), maps.Clone(p.shown), maps.Clone(p.tasks), slices.Clone(p.machines)
	return p
}

type conn struct {
	in, out    []byte
	ask, token string
}

var (
	request = regexp.MustCompile(`(?s)((?:GET|POST|PATCH|DELETE) \S+) HTTP/1\.1\r\n(.*?)\r\n\r\n`)
	bearer  = regexp.MustCompile(`Authorization: Bearer (\w+)`)
)

// heard takes in what a client sent, in whatever pieces the hub read it.
func (c *conn) heard(b []byte) {
	c.in = append(c.in, b...)
	if m := request.FindSubmatchIndex(c.in); m != nil {
		c.ask, c.token, c.out = string(c.in[m[2]:m[3]]), "", nil
		if t := bearer.FindSubmatch(c.in[m[4]:m[5]]); t != nil {
			c.token = string(t[1])
		}
		c.in = append([]byte{}, c.in[m[1]:]...)
	}
}

// said works out what an answer, as far as it was sent, promises.
func (c *conn) said(b []byte, p *promises) {
	c.out = append(c.out, b...)
	res, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(c.out)), nil)
	if err != nil || res.StatusCode != 200 {
		return
	}
	body, err := io.ReadAll(res.Body)
	if strings.HasPrefix(c.ask, "GET /api/stream") {
		parts := strings.Split(string(body), "\n\n")
		for _, m := range parts[:len(parts)-1] {
			var id int64
			var v change
			_, data, _ := strings.Cut(m, "data: ")
			if _, s, ok := strings.Cut(m, "\nid: "); ok {
				fmt.Sscan(s, &id)
			}
			if id > 0 && json.Unmarshal([]byte(data), &v) == nil {
				p.shown[id] = v.Event.ID
			}
		}
		return
	}
	if err != nil { // not all of it yet
		return
	}
	var v struct {
		Have              int64
		ID, Runner, Token string
	}
	_ = json.Unmarshal(body, &v)
	switch {
	case strings.HasPrefix(c.ask, "POST /runner/events"):
		p.have[c.token] = max(p.have[c.token], v.Have)
	case strings.HasPrefix(c.ask, "POST /runner/join"):
		p.machines = append(p.machines, v.Token)
	case c.ask == "POST /api/signup":
		p.people++
	case c.ask == "POST /api/tasks":
		p.tasks[v.ID] = "there"
	case strings.HasSuffix(c.ask, "/approve"):
		p.tasks[strings.Split(c.ask, "/")[3]] = "approved"
	}
}

// ---- Reading the recording ----

var (
	startOf = regexp.MustCompile(`^(\d+) +(\w+)\((.*)$`)
	restOf  = regexp.MustCompile(`^(\d+) +<\.\.\. (\w+) resumed>(.*)$`)
	fdArg   = regexp.MustCompile(`^(\d+)<([^>]*(?:->[^>]*)?)>`)
	result  = regexp.MustCompile(`\) += (-?\d+)[^"]*$`)
)

// text takes the first quoted string out of a line of the recording.
func text(t testing.TB, s string) ([]byte, string) {
	i := strings.IndexByte(s, '"')
	if i < 0 {
		return nil, s
	}
	var out []byte
	for i++; s[i] != '"'; i++ {
		if s[i] != '\\' {
			out = append(out, s[i])
			continue
		}
		i++
		if k := strings.IndexByte(`ntrfv"\`, s[i]); k >= 0 {
			out = append(out, "\n\t\r\f\v\"\\"[k])
			continue
		}
		n, d := 0, 0
		for ; d < 3 && s[i+d] >= '0' && s[i+d] <= '7'; d++ {
			n = n*8 + int(s[i+d]-'0')
		}
		if d == 0 {
			t.Fatalf("cannot read the recording at %q", s[i:min(i+20, len(s))])
		}
		out = append(out, byte(n))
		i += d - 1
	}
	if strings.HasPrefix(s[i+1:], "...") {
		t.Fatal("the recording is cut short")
	}
	return out, s[i+1:]
}

type call1 struct {
	args        string
	change      *change1
	upto, names int
}

// replay goes through the recording and calls at after each step: with the disk and the promises as they are then.
func replay(t testing.TB, log, root string, at func(what string, d *cutDisk, p *promises)) {
	f, err := os.Open(log)
	must(t, err)
	defer f.Close()
	d := newDisk(root)
	p := &promises{have: map[string]int64{}, shown: map[int64]string{}, tasks: map[string]string{}}
	conns := map[string]*conn{}
	open := map[string]*call1{}
	in := bufio.NewReaderSize(f, 1<<20)
	ours := func(path string) bool {
		return (path == root || strings.HasPrefix(path, root+"/")) && !strings.HasSuffix(path, "-shm") // that one is only memory
	}
	for {
		line, err := in.ReadString('\n')
		if err == io.EOF {
			return
		}
		must(t, err)
		line = strings.TrimSuffix(line, "\n")
		var pid, call, args string
		starts, ends := false, false
		if m := startOf.FindStringSubmatch(line); m != nil {
			pid, call, args, starts = m[1], m[2], m[3], true
			ends = !strings.HasSuffix(args, "<unfinished ...>")
		} else if m := restOf.FindStringSubmatch(line); m != nil {
			pid, call, ends = m[1], m[2], true
			if c := open[pid]; c != nil {
				args = strings.TrimSuffix(c.args, "<unfinished ...>") + m[3]
			}
		} else {
			continue
		}
		failed := false
		if ends {
			r := result.FindStringSubmatch(args)
			failed = r == nil || strings.HasPrefix(r[1], "-")
		}
		var fd, path string
		if m := fdArg.FindStringSubmatch(args); m != nil {
			fd, path = m[1], m[2]
		}
		socket := strings.HasPrefix(path, "TCP")
		if starts {
			c := &call1{args: args}
			open[pid] = c
			switch {
			case call == "pwrite64" && ours(path):
				b, rest := text(t, args)
				var n, off int64
				fmt.Sscanf(rest, ", %d, %d", &n, &off)
				if int64(len(b)) != n {
					t.Fatalf("a write of %d bytes was recorded as %d", n, len(b))
				}
				c.change = &change1{off: off, data: b}
			case call == "ftruncate" && ours(path):
				var n int64
				_, rest, _ := strings.Cut(args, ">, ")
				fmt.Sscan(strings.TrimRight(strings.SplitN(rest, ")", 2)[0], " "), &n)
				c.change = &change1{off: -1, size: n}
			case (call == "fsync" || call == "fdatasync") && ours(path):
				if n := d.now[path]; n.to != nil {
					c.upto = len(n.to.pending)
					for i, x := range n.to.pending {
						if !x.done {
							c.upto = i // later ones wait for the next sync: harsher than need be, never kinder
							break
						}
					}
				}
				c.names = len(d.pending)
			case call == "write" && socket:
				if b, _ := text(t, args); conns[fd] != nil {
					conns[fd].said(b, p)
					at("answer", d, p)
				}
			case call == "write" && ours(path), call == "pwritev" && ours(path), call == "fallocate" && ours(path):
				t.Fatalf("the hub writes in a way this test does not know: %s", line[:min(len(line), 200)])
			}
			if c.change != nil {
				n := d.now[path]
				if n.to == nil {
					t.Fatalf("a write to a file nobody made: %s", path)
				}
				n.to.pending = append(n.to.pending, c.change)
				at(call+" "+strings.TrimPrefix(filepath.Ext(path), "."), d, p)
			}
		}
		if !ends {
			continue
		}
		c := open[pid]
		delete(open, pid)
		if c != nil && c.change != nil {
			if failed {
				t.Fatalf("a write failed: %s", line[:min(len(line), 200)])
			}
			c.change.done = true
		}
		if failed {
			continue
		}
		switch call {
		case "read":
			if socket {
				b, _ := text(t, args)
				if conns[fd] == nil {
					conns[fd] = &conn{}
				}
				conns[fd].heard(b)
			}
		case "close":
			delete(conns, fd)
		case "open", "openat":
			b, _ := text(t, args)
			if s := string(b); ours(s) && strings.Contains(args, "O_CREAT") {
				if _, there := d.now[s]; !there {
					d.set(name{path: s, to: &inode{}})
					at(call, d, p)
				}
			}
		case "mkdir", "mkdirat":
			if b, _ := text(t, args); ours(string(b)) {
				d.set(name{path: string(b), dir: true})
				at(call, d, p)
			}
		case "unlink", "unlinkat":
			if b, _ := text(t, args); ours(string(b)) {
				d.set(name{path: string(b)})
				at(call, d, p)
			}
		case "rename", "renameat", "renameat2":
			t.Fatal("the hub renames in a way this test does not know")
		case "fsync", "fdatasync":
			if ours(path) && c != nil {
				d.fsync(path, c.upto, c.names)
				at(call+" "+either(strings.TrimPrefix(filepath.Ext(path), "."), "folder"), d, p)
			}
		}
	}
}

// ---- One day at a hub ----

func record(t *testing.T, root, log string) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	w := &world{t: t, dir: root + "/home/hub", url: "http://" + l.Addr().String()}
	l.Close()
	var trace *exec.Cmd
	start := func(log string) {
		trace = exec.Command("strace", "-f", "-yy", "-s", "4194304", "-o", log,
			"-e", "trace=open,openat,mkdir,mkdirat,pwrite64,pwritev,write,read,close,ftruncate,fallocate,fsync,fdatasync,unlink,unlinkat,rename,renameat,renameat2",
			os.Args[0])
		trace.Env = append(os.Environ(), "GATEHOUSE_TEST_HUB="+w.dir, "GATEHOUSE_TEST_URL="+w.url)
		trace.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		must(t, trace.Start())
		for range 1000 {
			if res, err := http.Get(w.url + "/healthz"); err == nil {
				res.Body.Close()
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("the hub did not start")
	}
	end := func(s syscall.Signal) {
		_ = syscall.Kill(-trace.Process.Pid, s)
		_ = trace.Wait()
	}
	start(log + ".1")
	defer func() { end(syscall.SIGKILL) }()
	ann := w.signup("ann")
	_, stop := ann.watch("")
	a, b := ann.box(), ann.box()
	busy := func(rounds int) {
		var all sync.WaitGroup
		for _, m := range []*box{a, b} {
			id := ann.ok("POST", "/api/tasks", map[string]any{"project": "p1", "runner": m.id, "prompt": "x", "agent": "demo"})["id"].(string)
			all.Go(func() {
				for i := range rounds {
					m.send(m.event(id, core.AgentUsage, core.UsageData{InputTokens: 1}), m.event(id, core.AgentText, core.TextData{Text: strings.Repeat("words ", i%5*200)}))
				}
				m.ready(id, "h")
				if s, _ := ann.do("POST", "/api/tasks/"+id+"/approve", map[string]any{"head": "h"}); s != 200 {
					t.Error("approve", s)
				}
				if m == a {
					m.send(m.event(id, core.TaskState, core.StateChange{State: core.Merging, Head: "h"}), m.event(id, core.Merged, core.MergeResult{Base: "main", Commit: "c"}))
				}
			})
		}
		all.Wait()
	}
	long := ann.ok("POST", "/api/tasks", map[string]any{"project": "p1", "runner": a.id, "prompt": "x", "agent": "demo"})["id"].(string)
	work := func() {
		a.send(a.event(long, core.TaskState, core.StateChange{State: core.Working}), a.event(long, core.AgentUsage, core.UsageData{InputTokens: 1}))
	}
	busy(12)
	work() // saved when the hub stops, and behind the log as soon as it goes on
	stop()
	end(syscall.SIGTERM) // ends well: the log files are worked in and removed
	start(log + ".2")
	_, stop = ann.watch("")
	work()
	busy(70) // enough to work the log file in while running
	stop()
	time.Sleep(100 * time.Millisecond)
	end(syscall.SIGKILL)
	x, err := os.ReadFile(log + ".1")
	must(t, err)
	y, err := os.ReadFile(log + ".2")
	must(t, err)
	must(t, os.WriteFile(log, append(x, y...), 0o600))
}

func TestPowerCut(t *testing.T) {
	if _, err := exec.LookPath("strace"); err != nil {
		t.Skip("needs strace")
	}
	base := t.TempDir()
	root, log := base+"/disk", base+"/log"
	must(t, os.Mkdir(root, 0o700))
	record(t, root, log)
	if t.Failed() {
		return
	}
	steps := 0
	replay(t, log, root, func(string, *cutDisk, *promises) { steps++ })
	every, seeds := 1, 4
	if os.Getenv("GATEHOUSE_CUTS") != "all" {
		every, seeds = max(1, steps/250), 1
	}
	ram := base
	if d, err := os.MkdirTemp("/dev/shm", "gatehouse-cuts-"); err == nil {
		ram = d
		t.Cleanup(func() { os.RemoveAll(d) })
	}
	type job struct {
		why  string
		disk image
		told promises
	}
	jobs := make(chan job)
	var all sync.WaitGroup
	var bad, images atomic.Int64
	for i := range 3 {
		all.Go(func() {
			for j := range jobs {
				images.Add(1)
				dir := filepath.Join(ram, strconv.Itoa(i))
				if err := check(dir, root, j.disk, j.told); err != nil && bad.Add(1) <= 10 {
					t.Errorf("%s: %v", j.why, err)
				}
				_ = os.RemoveAll(dir)
			}
		})
	}
	n, cuts := 0, 0
	kinds := map[string]int{}
	var told promises
	replay(t, log, root, func(what string, d *cutDisk, p *promises) {
		n++
		told = *p
		if n%every != 0 || bad.Load() > 10 {
			return
		}
		cuts++
		kinds[what]++
		said := p.clone()
		jobs <- job{fmt.Sprintf("cut %d of %d, after %s, nothing unsynced kept", n, steps, what), d.cut(nil, false), said}
		if !d.unsynced() {
			return
		}
		jobs <- job{fmt.Sprintf("cut %d of %d, after %s, everything kept", n, steps, what), d.cut(nil, true), said}
		for s := range seeds {
			r := rand.New(rand.NewPCG(uint64(n), uint64(s)))
			jobs <- job{fmt.Sprintf("cut %d of %d, after %s, mix %d", n, steps, what, s), d.cut(r, false), said}
		}
	})
	close(jobs)
	all.Wait()
	t.Logf("%d steps, cut after %d of them %v: %d disks, %d bad", steps, cuts, kinds, images.Load(), bad.Load())
	t.Logf("by the end promised: %d numbers shown, %d machines, %v events, tasks %v", len(told.shown), len(told.machines), told.have, told.tasks)
	if len(told.shown) < 100 || len(told.machines) != 2 || len(told.tasks) != 5 || told.people != 1 {
		t.Error("the recording was not understood")
	}
}

// check starts a hub on one disk and holds it to what was promised.
func check(dir, root string, files image, p promises) (err error) {
	for _, path := range slices.Sorted(maps.Keys(files)) {
		to := dir + strings.TrimPrefix(path, root)
		if files[path] == nil {
			err = os.MkdirAll(to, 0o700)
		} else {
			err = os.WriteFile(to, files[path], 0o600)
			if err == nil && strings.HasSuffix(path, ".db") {
				err = os.WriteFile(to+"-shm", bytes.Repeat([]byte{0xa5}, 32<<10), 0o600)
			}
		}
		if err != nil {
			return err
		}
	}
	h, err := Open(Config{Dir: dir + "/home/hub", Mode: "team", URL: "http://127.0.0.1:1", OpenSignup: true})
	if err != nil {
		return fmt.Errorf("the hub does not start: %w", err)
	}
	defer h.Close()
	var people int
	if err := h.db.r.QueryRow(`select count(*) from users u join members m on m.user=u.id`).Scan(&people); err != nil || people < p.people {
		return fmt.Errorf("%d people of %d: %v", people, p.people, err)
	}
	if people == 0 {
		return nil
	}
	var id string
	if err := h.db.r.QueryRow(`select id from orgs`).Scan(&id); err != nil {
		return err
	}
	o, release, err := h.org(id)
	if err != nil {
		return fmt.Errorf("the organisation does not open: %w", err)
	}
	defer release()
	for _, token := range p.machines {
		var runner string
		if err := h.db.r.QueryRow(`select id from runners where hash=?`, hash(token)).Scan(&runner); err != nil {
			return fmt.Errorf("a machine is gone: %w", err)
		}
		if r := o.runners[runner]; r == nil || r.have < p.have[token] {
			return fmt.Errorf("a machine was told %d is safe: %+v", p.have[token], r)
		}
	}
	for pos, ev := range p.shown {
		var body []byte
		var e core.Event
		if err := o.db.r.QueryRow(`select body from events where pos=?`, pos).Scan(&body); err != nil {
			return fmt.Errorf("event %d was shown and is gone: %w", pos, err)
		}
		if json.Unmarshal(body, &e) != nil || e.ID != ev {
			return fmt.Errorf("number %d was event %s and is now %s", pos, ev, e.ID)
		}
	}
	for task, want := range p.tasks {
		v := o.tasks[task]
		if v == nil {
			return fmt.Errorf("task %s is gone", task)
		}
		if want == "approved" && v.pressed == "" && v.State != core.Merging && v.State != core.Done {
			return fmt.Errorf("the approval of %s is gone: %s", task, v.State)
		}
	}
	if ok, err := o.intact(h.ctx); err != nil || !ok {
		return fmt.Errorf("the record does not hold: %v", err)
	}
	// Saved tasks and tasks made from the whole log are the same.
	was, _ := json.Marshal(sorted(o))
	if _, err := o.db.w.Exec(`delete from tasks`); err != nil {
		return err
	}
	again := &org{id: id, h: h, hub: o.hub, db: o.db}
	if err := again.load(h.ctx); err != nil {
		return err
	}
	if is, _ := json.Marshal(sorted(again)); !bytes.Equal(was, is) {
		return fmt.Errorf("the board differs from the log:\n%s\n%s", was, is)
	}
	// And work goes on.
	if err := o.write(h.ctx, func(t *tx) error { return t.record(core.Actor{ID: "x"}, "x", nil, "x", "") }); err != nil {
		return err
	}
	for _, d := range []*db{h.db, o.db} {
		var well string
		if err := d.w.QueryRow(`pragma quick_check`).Scan(&well); err != nil || well != "ok" {
			return fmt.Errorf("a damaged file: %s %v", well, err)
		}
	}
	return nil
}

func sorted(o *org) (out []saved) {
	for _, id := range slices.Sorted(maps.Keys(o.tasks)) {
		s := o.tasks[id]
		out = append(out, saved{&s.task, s.pressed, false, 0})
	}
	return out
}
