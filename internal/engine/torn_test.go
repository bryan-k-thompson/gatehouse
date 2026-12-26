//go:build linux

package engine

import (
	"bufio"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gatehouse/internal/core"
)

// TestTornWrites records every write of a run from start to merge, git's and the agents' included. Then it makes the
// disk as a power cut could have left it at some moment, with what was not yet forced to disk missing, and starts
// Gatehouse on it. ENGINE_TORN sets how many such moments to try; it needs strace and a root user.
func TestTornWrites(t *testing.T) {
	points, _ := strconv.Atoi(os.Getenv("ENGINE_TORN"))
	if points == 0 {
		t.Skip("set ENGINE_TORN to the number of power cuts to try")
	}
	for _, hosted := range []bool{false, true} {
		t.Run(fmt.Sprint("hosted=", hosted), func(t *testing.T) { tornWorld(t, hosted, points/2) })
	}
}

const tornTasks = 3

type hubMoment struct {
	at                 float64
	evs, cmds          int
	pending            []core.Command
	org, token, secret string
	runners, n         int
}

func tornWorld(t *testing.T, hosted bool, points int) {
	top, err := os.MkdirTemp("", "gh-torn")
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(top, "root") // everything the machine under test has on its disk, always at this path
	repo, origin := filepath.Join(root, "repo"), filepath.Join(root, "origin.git")
	os.MkdirAll(repo, 0o755)
	hub := newHub(t)
	w := &world{t: t, home: filepath.Join(root, "a", "home"), repo: repo, hub: hub}
	settings := plainSettings
	if hosted {
		settings = `{"merge":"pull_request",` + plainSettings[1:]
	}
	w.write(".gatehouse.json", settings)
	for i := range tornTasks {
		w.write(fmt.Sprintf("old%d.txt", i), strings.Repeat("a line of the old version\n", 3000))
	}
	w.git("init -q -b main . && echo 1 > mine.txt && git add -A && git commit -qm first")
	if hosted {
		w.git("init -q --bare " + origin + " && git remote add origin " + origin + " && git push -q origin main && git fetch -q")
	}
	w.write("mine.txt", "unsaved work\n")

	var moments []hubMoment
	note := func() { // with mu held
		moments = append(moments, hubMoment{at: float64(time.Now().UnixMicro()) / 1e6, evs: len(hub.evs), pending: slices.Clone(hub.cmds),
			org: hub.org, token: hub.token, secret: hub.secret, runners: hub.runners, n: hub.n})
	}
	prompts := map[string]core.TaskSpec{}
	for i := range tornTasks {
		id := fmt.Sprintf("task%d-torn%d", i, i)
		prompts[id] = core.TaskSpec{ID: id, Title: fmt.Sprint("Job ", i), Agent: "fake",
			Prompt: fmt.Sprintf("write new%d.txt text %d\nrun git add -A && git commit -qm part\nrun mkdir -p d%d && for n in 1 2 3; do echo $n > d%d/$n; done\n"+
				"run grep -q more old%d.txt || echo more >> old%d.txt", i, i, i, i, i, i)}
	}
	drive := func(h *fakeHub) {
		h.on = func(ev core.Event) {
			switch ev.Kind {
			case core.TaskState:
				if s := dataOf[core.StateChange](ev); s.State == core.Ready {
					h.cmdLocked("task.approve", ev.Task, h.sign(ev.Task, s.Head, ""))
				} else if s.State == core.Failed {
					h.cmdLocked("task.retry", ev.Task, nil)
				}
			case core.ProjectAdded:
				if h.n > 0 {
					return
				}
				for id, s := range prompts {
					s.Project = dataOf[core.Project](ev).ID
					h.cmdLocked("task.start", id, s)
				}
			}
		}
	}
	drive(hub)
	hub.changed = note
	engine := func(h *fakeHub, state string, before ...string) *exec.Cmd {
		args := append(before, os.Args[0])
		c := exec.Command(args[0], args[1:]...)
		c.Env = append(os.Environ(), "ENGINE_TEST_ROLE=engine", "E_HOME="+w.home, "E_HUB="+h.URL, "E_REPO="+repo, "FAKE_STATE="+state, "GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_AUTHOR_NAME=Agent", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=Agent", "GIT_COMMITTER_EMAIL=a@example.com")
		return c
	}
	merged := func(h *fakeHub) bool { return len(h.events("", core.Merged)) >= tornTasks }

	base := readDisk(t, root)
	trace := filepath.Join(top, "trace")
	c := engine(hub, t.TempDir(), "strace", "-f", "-ttt", "-y", "-xx", "-s", "100000000", "--seccomp-bpf", "-o", trace, "-e", "trace="+traced)
	c.Stderr = os.Stderr
	if !testing.Verbose() {
		c.Stderr = nil
	}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(3 * time.Minute); !merged(hub) || strings.Contains(w.git("for-each-ref"), "refs/gatehouse/task"); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			c.Process.Kill()
			t.Fatal("the recorded run did not finish\n", hub.story(""))
		}
	}
	time.Sleep(200 * time.Millisecond)
	for _, pid := range markedPIDs("E_HUB=" + hub.URL) {
		kill(pid)
	}
	c.Wait()
	ops := readTrace(t, trace, root)
	seed, _ := strconv.ParseUint(os.Getenv("ENGINE_SEED"), 10, 64)
	if seed == 0 {
		seed = rand.Uint64()
	}
	r := rand.New(rand.NewPCG(seed, 2))
	t.Logf("%d changes to the disk recorded; seed %d", len(ops), seed)

	type cut struct {
		at   int
		mode string
		dir  string
	}
	var at []int
	for range points {
		at = append(at, r.IntN(len(ops)))
	}
	slices.Sort(at)
	cuts := make(chan cut)
	var tried atomic.Int64
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			for c := range cuts {
				h := newHub(t)
				h.key = hub.key
				i, _ := slices.BinarySearchFunc(moments, ops[c.at].at, func(m hubMoment, at float64) int { return map[bool]int{true: -1, false: 1}[m.at <= at] })
				if i > 0 {
					m := moments[i-1]
					h.evs, h.cmds, h.org, h.token, h.secret, h.runners, h.n = slices.Clone(hub.evs[:m.evs]), slices.Clone(m.pending), m.org, m.token, m.secret, m.runners, m.n
				}
				drive(h)
				if why := tornLife(t, h, engine, merged, root, c.dir, hosted, prompts); why != "" {
					t.Errorf("power cut after change %d of %d (%s), disk kept in %s\nlast change: %s\n%s", c.at, len(ops), c.mode, c.dir, ops[c.at].text, why)
				} else {
					os.RemoveAll(c.dir)
				}
				h.Close()
				tried.Add(1)
			}
		})
	}
	disk := base
	done := 0
	for n, i := range at {
		for ; done <= i; done++ {
			disk.apply(ops[done])
		}
		mode := []string{"names late", "names early", "torn"}[r.IntN(3)]
		dir := filepath.Join(top, fmt.Sprint("cut", n))
		disk.finishOutside(ops, i).write(t, root, dir, mode, r)
		if t.Failed() {
			break
		}
		cuts <- cut{i, mode, dir}
	}
	close(cuts)
	wg.Wait()
	t.Logf("%d power cuts", tried.Load())
	if !t.Failed() {
		os.RemoveAll(top)
	}
}

// tornLife starts the runner on such a disk, put at its usual place for that process only, and judges how it ends.
func tornLife(t *testing.T, h *fakeHub, engine func(*fakeHub, string, ...string) *exec.Cmd, merged func(*fakeHub) bool, root, dir string, hosted bool, tasks map[string]core.TaskSpec) string {
	c := engine(h, t.TempDir(), "unshare", "-m", "-p", "-f", "--mount-proc", "--kill-child", "sh", "-c", `mount --bind "$1" "$2" && exec "$3"`, "sh", dir, root)
	log, _ := os.Create(dir + ".log")
	defer log.Close()
	c.Stdout, c.Stderr = log, log
	if err := c.Start(); err != nil {
		return err.Error()
	}
	repo := filepath.Join(dir, "repo")
	git := func(args ...string) string {
		b, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput()
		if err != nil {
			return fmt.Sprintf("git %v: %v %s", args, err, b)
		}
		return strings.TrimSpace(string(b))
	}
	stop := func() {
		for _, pid := range markedPIDs("E_HUB=" + h.URL) {
			kill(pid)
		}
		c.Wait()
	}
	for end := time.Now().Add(40 * time.Second); !merged(h) || strings.Contains(git("for-each-ref"), "refs/gatehouse/task"); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			stop()
			return "it never finished: " + git("for-each-ref") + "\n" + h.story("")
		}
	}
	stop()
	history := git("log", "--format=%B", "main")
	for id, s := range tasks {
		i := s.Title[len(s.Title)-1:]
		mark := "Gatehouse task " + id
		if hosted {
			mark = "Merged " + branchName(id, "Job")
		}
		if n := strings.Count(history, mark); n != 1 {
			return fmt.Sprintf("%s is in the history %d times\n%s", id, n, h.story(""))
		}
		for name, want := range map[string]string{"new" + i + ".txt": "text " + i, "d" + i + "/3": "3", "old" + i + ".txt": strings.Repeat("a line of the old version\n", 3000) + "more"} {
			if got := git("show", "main:"+name); got != want {
				return fmt.Sprintf("%s is %.80q (%d bytes)\n%s", name, got, len(got), h.story(id))
			}
			if b, _ := os.ReadFile(filepath.Join(repo, name)); strings.TrimSpace(string(b)) != want {
				return fmt.Sprintf("the person's %s is %.80q", name, b)
			}
		}
	}
	if got := git("status", "--porcelain"); got != "M mine.txt" {
		return "the person's folder: " + got
	}
	if b, _ := os.ReadFile(filepath.Join(repo, "mine.txt")); string(b) != "unsaved work\n" {
		return "the person's unsaved work changed"
	}
	if got := git("fsck", "--no-dangling", "--no-progress"); got != "" {
		return "fsck: " + got
	}
	if len(h.bad) > 0 {
		return strings.Join(h.bad, "\n")
	}
	return ""
}

// ---- What was recorded ----

const traced = "openat,open,creat,write,pwrite64,writev,pwritev,lseek,ftruncate,fallocate,rename,renameat,renameat2,link,linkat,unlink,unlinkat,mkdir,mkdirat,rmdir," +
	"symlink,symlinkat,chmod,fchmod,fchmodat,fsync,fdatasync,syncfs,sync,copy_file_range,sendfile,splice,chdir,fchdir,clone,clone3,fork,vfork"

type diskOp struct {
	pids     []string // the process, its parent, and so on
	at       float64
	text     string // for people
	call     string
	path, to string
	fd       int
	off      int64
	data     []byte
	mode     uint32
	excl     bool // O_TRUNC for openat
	append   bool
}

var (
	reCall = regexp.MustCompile(`^(\d+) +([\d.]+) (?:<\.\.\. (\w+) resumed>|(\w+)\()(.*)$`)
	reRet  = regexp.MustCompile(`\)\s+= (-?\d+|0x[0-9a-f]+)(?:<((?:\\x[0-9a-f]{2})*)>)?`)
	reAt   = regexp.MustCompile(`^(?:AT_FDCWD|(\d+))(?:<([^>]*)>)?(?:\(deleted\))?$`)
)

func unhex(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '\\' && i+3 < len(s) {
			n, _ := strconv.ParseUint(s[i+2:i+4], 16, 8)
			b.WriteByte(byte(n))
			i += 4
		} else {
			b.WriteByte(s[i])
			i++
		}
	}
	return b.String()
}

// splitArgs cuts at the commas; quoted text is hexadecimal, so it holds none.
func splitArgs(s string) (out []string) {
	depth, from := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '[', '{':
			depth++
		case ']', '}':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, strings.TrimSpace(s[from:i]))
				from = i + 1
			}
		}
	}
	return append(out, strings.TrimSpace(s[from:]))
}

func readTrace(t *testing.T, file, root string) (ops []diskOp) {
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	type line struct {
		pid  string
		at   float64
		call string
		args []string
		ret  int64
		rfd  string
	}
	var lines []line
	parent := map[string]string{}
	begun := map[string]string{}
	in := bufio.NewReaderSize(f, 1<<20)
	for {
		s, err := in.ReadString('\n')
		if err != nil {
			break
		}
		m := reCall.FindStringSubmatch(strings.TrimRight(s, "\n"))
		if m == nil {
			continue // a signal, or an end
		}
		pid, call, rest := m[1], m[3]+m[4], m[5]
		if cut, ok := strings.CutSuffix(rest, "<unfinished ...>"); ok {
			begun[pid] = cut
			continue
		}
		if m[3] != "" {
			rest = begun[pid] + rest
		}
		i := strings.LastIndex(rest, ") ")
		if i < 0 {
			continue
		}
		r := reRet.FindStringSubmatch(rest[i:])
		if r == nil || strings.HasPrefix(r[1], "-") {
			continue
		}
		at, _ := strconv.ParseFloat(m[2], 64)
		ret, _ := strconv.ParseInt(r[1], 0, 64)
		if call == "clone" || call == "clone3" || call == "fork" || call == "vfork" {
			parent[r[1]] = pid
			continue
		}
		lines = append(lines, line{pid, at, call, splitArgs(rest[:i]), ret, unhex(r[2])})
	}
	cwd := map[string]string{}
	where := func(pid string) string {
		for ; pid != ""; pid = parent[pid] {
			if d, ok := cwd[pid]; ok {
				return d
			}
		}
		return "/"
	}
	flat := func(p string) string { return strings.TrimSuffix(p, " (deleted)") }
	for _, l := range lines {
		// fd reads "5<path>", or the folder that a name is relative to.
		fd := func(i int) (int, string) {
			m := reAt.FindStringSubmatch(l.args[i])
			if m == nil {
				return -1, ""
			}
			n, _ := strconv.Atoi(m[1])
			p := unhex(m[2])
			if strings.HasPrefix(l.args[i], "AT_FDCWD") && p != "" {
				cwd[l.pid] = p
			}
			return n, flat(p)
		}
		name := func(i int, dir string) string {
			p := unhex(strings.Trim(l.args[i], `"`))
			if dir == "" {
				dir = where(l.pid)
			}
			if !filepath.IsAbs(p) {
				p = filepath.Join(dir, p)
			}
			return filepath.Clean(p)
		}
		atName := func(i int) string { _, d := fd(i); return name(i+1, d) }
		op := diskOp{at: l.at, call: l.call}
		num := func(i int) int64 { n, _ := strconv.ParseInt(l.args[i], 0, 64); return n }
		switch l.call {
		case "chdir":
			cwd[l.pid] = name(0, "")
			continue
		case "fchdir":
			_, cwd[l.pid] = fd(0)
			continue
		case "open", "openat", "creat":
			flags, mode := "O_CREAT|O_TRUNC", ""
			if l.call == "openat" {
				op.path, flags = atName(0), l.args[2]
				if len(l.args) > 3 {
					mode = l.args[3]
				}
			} else if op.path = name(0, ""); l.call == "open" {
				flags = l.args[1]
				if len(l.args) > 2 {
					mode = l.args[2]
				}
			}
			if !strings.Contains(flags, "O_WRONLY") && !strings.Contains(flags, "O_RDWR") && !strings.Contains(flags, "O_CREAT") {
				continue
			}
			m, _ := strconv.ParseUint(mode, 8, 32)
			op.call, op.fd, op.mode, op.excl, op.append = "open", int(l.ret), uint32(m), strings.Contains(flags, "O_TRUNC"), strings.Contains(flags, "O_APPEND")
			if op.path = flat(l.rfd); !strings.Contains(flags, "O_CREAT") {
				op.mode = 0
			}
		case "write", "pwrite64":
			op.fd, op.path = fd(0)
			op.data = []byte(unhex(strings.Trim(l.args[1], `"`)))[:l.ret]
			op.off = -1
			if l.call == "pwrite64" {
				op.off = num(3)
			}
			op.call = "write"
		case "lseek":
			op.fd, op.path = fd(0)
			op.off = l.ret
		case "ftruncate":
			op.fd, op.path = fd(0)
			op.off = num(1)
		case "fallocate":
			if op.fd, op.path = fd(0); within(op.path, root) && !strings.HasSuffix(op.path, "-shm") {
				t.Fatal("fallocate is not understood: ", l.args)
			}
			continue
		case "writev", "pwritev", "copy_file_range", "sendfile", "splice":
			for i := range l.args {
				if _, p := fd(i); i < 3 && within(p, root) {
					t.Fatalf("%s is not understood: %.200v", l.call, l.args)
				}
			}
			continue
		case "rename", "link":
			op.path, op.to = name(0, ""), name(1, "")
		case "renameat", "renameat2", "linkat":
			op.path, op.to = atName(0), atName(2)
			op.call = map[bool]string{true: "link", false: "rename"}[l.call == "linkat"]
		case "symlink":
			op.data, op.path = []byte(unhex(strings.Trim(l.args[0], `"`))), name(1, "")
		case "symlinkat":
			op.data, op.path = []byte(unhex(strings.Trim(l.args[0], `"`))), atName(1)
			op.call = "symlink"
		case "unlink", "rmdir":
			op.path, op.call = name(0, ""), "unlink"
		case "unlinkat":
			op.path, op.call = atName(0), "unlink"
		case "mkdir":
			op.path = name(0, "")
		case "mkdirat":
			op.path, op.call = atName(0), "mkdir"
		case "chmod":
			op.path, op.mode = name(0, ""), uint32(num(1))
		case "fchmod":
			op.fd, op.path = fd(0)
			op.mode, op.call = uint32(num(1)), "chmod"
		case "fchmodat":
			op.path, op.mode, op.call = atName(0), uint32(num(2)), "chmod"
		case "fsync", "fdatasync":
			op.fd, op.path = fd(0)
			op.call = "fsync"
		case "syncfs", "sync":
			op.path = root
			op.call = "syncfs"
		}
		if !within(op.path, root) && !(op.to != "" && within(op.to, root)) {
			continue
		}
		op.text = fmt.Sprintf("%s %s %s %s %d+%d", l.pid, l.call, op.path, op.to, op.off, len(op.data))
		for pid := l.pid; pid != ""; pid = parent[pid] {
			op.pids = append(op.pids, pid)
		}
		ops = append(ops, op)
	}
	return ops
}

// ---- A disk that knows what was forced onto it ----

type file struct {
	mode    fs.FileMode
	now     []byte
	synced  []byte
	pending []diskOp // writes and cuts since the last fsync
	off     map[int]int64
	append  map[int]bool
	last    int // the descriptor it was last opened as; a shell copies that to another number
}

type diskModel struct {
	names    map[string]*file // as programs see them
	onDisk   map[string]*file // as of the last fsync of anything: file systems keep changes to names in order
	external string           // stands for another machine, which has no power cut
}

func readDisk(t *testing.T, root string) *diskModel {
	d := &diskModel{names: map[string]*file{}, external: filepath.Join(root, "origin.git")}
	err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		st, err := e.Info()
		if err != nil {
			return err
		}
		f := &file{mode: st.Mode()}
		if f.mode.IsRegular() {
			f.synced, err = os.ReadFile(p)
			f.now = slices.Clone(f.synced)
		}
		d.names[p] = f
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	d.onDisk = maps.Clone(d.names)
	return d
}

// finishOutside is the disk with everything done that the other machine was in the middle of: it goes on by itself.
func (d *diskModel) finishOutside(ops []diskOp, at int) *diskModel {
	busy := map[string]bool{}
	outside := func(op diskOp) bool {
		return within(op.path, d.external) && (op.to == "" || within(op.to, d.external))
	}
	for _, op := range ops[:at+1] {
		busy[op.pids[0]] = busy[op.pids[0]] || outside(op)
	}
	c := &diskModel{names: map[string]*file{}, onDisk: maps.Clone(d.onDisk), external: d.external}
	for p, f := range d.names {
		if within(p, d.external) {
			n := *f
			n.now, n.synced, n.pending = slices.Clone(f.now), slices.Clone(f.synced), slices.Clone(f.pending)
			n.off, n.append = maps.Clone(f.off), maps.Clone(f.append)
			f = &n
		}
		c.names[p] = f
	}
	for _, op := range ops[at+1:] {
		if outside(op) && slices.ContainsFunc(op.pids, func(p string) bool { return busy[p] }) {
			forced := c.onDisk
			c.apply(op)
			c.onDisk = forced
		}
	}
	return c
}

func put(b []byte, op diskOp) []byte {
	end := op.off + int64(len(op.data))
	if op.call == "ftruncate" {
		if op.off <= int64(len(b)) {
			return b[:op.off]
		}
		end = op.off
	}
	if n := end - int64(len(b)); n > 0 {
		b = append(b, make([]byte, n)...)
	}
	copy(b[op.off:], op.data)
	return b
}

func (f *file) sync() {
	for _, p := range f.pending {
		f.synced = put(f.synced, p)
	}
	f.pending = nil
}

func (d *diskModel) apply(op diskOp) {
	f := d.names[op.path]
	change := func(op diskOp) {
		f.now = put(f.now, op)
		f.pending = append(f.pending, op)
	}
	switch op.call {
	case "open":
		if f == nil {
			f = &file{mode: fs.FileMode(op.mode &^ 0o022)}
			d.names[op.path] = f
		}
		if op.excl && len(f.now) > 0 {
			change(diskOp{call: "ftruncate"})
		}
		if f.off == nil {
			f.off, f.append = map[int]int64{}, map[int]bool{}
		}
		f.off[op.fd], f.append[op.fd], f.last = 0, op.append, op.fd
	case "mkdir":
		d.names[op.path] = &file{mode: fs.ModeDir | 0o755}
	case "symlink":
		d.names[op.path] = &file{mode: fs.ModeSymlink, now: op.data, synced: op.data}
	case "link":
		if f == nil {
			panic("a file nobody made: " + op.text)
		}
		d.names[op.to] = f
	case "unlink":
		delete(d.names, op.path)
	case "rename":
		for p, f := range d.names {
			if rest, ok := strings.CutPrefix(p, op.path+"/"); ok {
				delete(d.names, p)
				d.names[op.to+"/"+rest] = f
			}
		}
		delete(d.names, op.path)
		d.names[op.to] = f
	case "syncfs":
		for _, f := range d.names {
			f.sync()
		}
		d.onDisk = maps.Clone(d.names)
	}
	if f == nil {
		return
	}
	switch op.call {
	case "write":
		if op.off < 0 {
			if _, known := f.off[op.fd]; !known && f.off != nil {
				f.off[op.fd], f.append[op.fd] = f.off[f.last], f.append[f.last]
			}
			if op.off = f.off[op.fd]; f.append[op.fd] {
				op.off = int64(len(f.now))
			}
			f.off[op.fd] = op.off + int64(len(op.data))
		}
		change(op)
	case "ftruncate":
		change(op)
	case "lseek":
		f.off[op.fd] = op.off
	case "chmod":
		f.mode = f.mode.Type() | fs.FileMode(op.mode&0o777)
	case "fsync":
		f.sync()
		d.onDisk = maps.Clone(d.names)
	}
}

// write makes the folder dir hold what root would after a power cut now: "names early" has every new name, but with
// only the forced content; "names late" has the names as of the last fsync; "torn" has some of the unforced writes.
func (d *diskModel) write(t *testing.T, root, dir, mode string, r *rand.Rand) {
	all := maps.Clone(d.names)
	if mode == "names late" {
		all = maps.Clone(d.onDisk)
		for p, f := range d.names {
			if within(p, d.external) {
				all[p] = f
			}
		}
	}
	for _, p := range slices.Sorted(maps.Keys(all)) {
		f, to := all[p], dir+strings.TrimPrefix(p, root)
		b := slices.Clone(f.synced)
		for _, op := range f.pending {
			if within(p, d.external) || mode == "names early" && op.call == "ftruncate" || mode == "torn" && r.IntN(2) == 0 {
				b = put(b, op)
			}
		}
		var err error
		switch {
		case !within(p, root) || strings.HasSuffix(p, "-shm"): // SQLite makes that one again
		case f.mode.IsDir():
			err = os.MkdirAll(to, 0o755)
		case f.mode&fs.ModeSymlink != 0:
			err = os.Symlink(string(f.now), to)
		default:
			if err = os.WriteFile(to, b, 0o600); err == nil {
				err = os.Chmod(to, f.mode.Perm())
			}
		}
		if err != nil {
			t.Error(err)
			return
		}
	}
}
