package hub

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gatehouse/internal/core"
)

func (p *person) login(name string) {
	p.w.t.Helper()
	p.ok("POST", "/api/login", map[string]any{"email": name + "@x.test", "password": "a long password"})
}

// moveTo starts the same hub, at the same address, from another folder.
func (w *world) moveTo(dir string) {
	w.stop()
	w.dir, w.c.Dir = dir, dir
	w.restart()
}

func TestBackupWhileRunning(t *testing.T) {
	w := newWorld(t)
	ann := w.signup("ann")
	w.signup("idle") // an organisation nobody has opened
	b := ann.box()
	id := ann.start()
	b.ready(id, "h")
	ann.ok("POST", "/api/tasks/"+id+"/approve", map[string]any{"head": "h"})
	spare := ann.ok("POST", "/api/runners/code", nil)["code"].(string)

	reset, err := w.h.ResetPassword(t.Context(), "ann@x.test")
	must(t, err)

	var log []core.Event
	stop := make(chan struct{})
	var busy sync.WaitGroup
	busy.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
				e := b.event(id, core.AgentUsage, core.UsageData{InputTokens: 1})
				log = append(log, e)
				b.send(e)
			}
		}
	})
	time.Sleep(100 * time.Millisecond)
	var file bytes.Buffer
	info, err := Backup(t.Context(), w.dir, &file)
	must(t, err)
	if info.Orgs != 1 {
		t.Errorf("%d organisations", info.Orgs)
	}
	time.Sleep(100 * time.Millisecond)
	close(stop)
	busy.Wait()
	usage := func() float64 { return ann.task(id)["usage"].(map[string]any)["input_tokens"].(float64) }
	want := usage()
	seq := func() float64 { return ann.ok("GET", "/api/state", nil)["seq"].(float64) }
	shown := seq()

	if _, err := Restore(t.Context(), bytes.NewReader(file.Bytes()), w.dir); err == nil {
		t.Error("restored over a hub that was there")
	}
	fresh := filepath.Join(t.TempDir(), "hub")
	_, err = Restore(t.Context(), bytes.NewReader(file.Bytes()), fresh)
	must(t, err)
	if left, _ := filepath.Glob(filepath.Join(fresh, "restore-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	w.moveTo(fresh)
	ann.no(401, "signed_out", "GET", "/api/me", nil)
	if _, s := w.join(spare); s != 403 {
		t.Errorf("an old join code works again: %d", s)
	}
	ann.no(410, "bad_reset", "GET", "/api/reset/"+reset, nil)
	ann.login("ann")
	if n := seq(); n <= shown {
		t.Errorf("numbers are given out again after a restore: %v, was at %v", n, shown)
	}
	have := b.send()
	if have >= b.seq || have < 5 {
		t.Errorf("the backup has %d of %d", have, b.seq)
	}
	for _, e := range log { // what the engine does: send again from where the hub is
		if e.Seq > have {
			b.send(e)
		}
	}
	if got := usage(); got != want {
		t.Errorf("after catching up %v, before %v", got, want)
	}
	for _, c := range b.commands(1) {
		if c.Kind == "task.approve" {
			t.Error("an approval came back with the backup, though it may have been taken back since")
		}
	}
	for range 2 {
		rec := ann.ok("GET", "/api/record", nil)
		if text, _ := json.Marshal(rec["entries"]); rec["intact"] != true || strings.Count(string(text), "was put back from a backup") != 1 {
			t.Errorf("record intact=%v: %s", rec["intact"], text)
		}
		w.restart()
	}

	// Anything wrong with the file, and nothing is put in place.
	bad := func(why string, b []byte) {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "hub")
		if _, err := Restore(t.Context(), bytes.NewReader(b), dir); err == nil {
			t.Errorf("restored from a file that was %s", why)
		}
		if files, _ := filepath.Glob(filepath.Join(dir, "*")); len(files) != 0 {
			t.Errorf("%s left %v", why, files)
		}
	}
	bad("empty", nil)
	bad("cut off", file.Bytes()[:file.Len()*2/3])
	bad("changed", repack(t, file.Bytes(), func(name string, b []byte) (string, []byte) {
		if name == "control.db" {
			b[len(b)-10]++
		}
		return name, b
	}))
	bad("pointing elsewhere", repack(t, file.Bytes(), func(name string, b []byte) (string, []byte) {
		if name == "control.db" {
			name = "../control.db"
		}
		return name, b
	}))
}

func repack(t *testing.T, in []byte, change func(string, []byte) (string, []byte)) []byte {
	gz, err := gzip.NewReader(bytes.NewReader(in))
	must(t, err)
	var out bytes.Buffer
	z := gzip.NewWriter(&out)
	w, r := tar.NewWriter(z), tar.NewReader(gz)
	for {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		must(t, err)
		b, _ := io.ReadAll(r)
		h.Name, b = change(h.Name, b)
		must(t, w.WriteHeader(h))
		_, err = w.Write(b)
		must(t, err)
	}
	w.Close()
	z.Close()
	return out.Bytes()
}

// The first released layout, made by the code of that day, still opens with everything in it.
func TestOldFilesAreUpgraded(t *testing.T) {
	dir := t.TempDir()
	f, err := os.Open("testdata/hub-v0.tar.gz")
	must(t, err)
	defer f.Close()
	gz, err := gzip.NewReader(f)
	must(t, err)
	r := tar.NewReader(gz)
	for {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		must(t, err)
		if to := filepath.Join(dir, h.Name); h.Typeflag == tar.TypeDir {
			must(t, os.MkdirAll(to, 0o700))
		} else {
			b, _ := io.ReadAll(r)
			must(t, os.WriteFile(to, b, 0o600))
		}
	}
	var facts struct {
		Runner, Token, Hub_key, Merged, Open, Asks string
		Seq                                        int64
	}
	b, err := os.ReadFile(filepath.Join(dir, "facts.json"))
	must(t, err)
	must(t, json.Unmarshal(b, &facts))
	w := newWorld(t, func(c *Config) { c.Dir = dir })
	w.dir = dir
	for range 2 {
		ann := w.person()
		ann.login("ann")
		if v := ann.task(facts.Merged); v["state"] != "merged" || v["approval"].(map[string]any)["user"] != "ann" {
			t.Errorf("merged task: %v", v)
		}
		if v := ann.task(facts.Open); v["can_override"] != true {
			t.Errorf("open task: %v", v)
		}
		if h := ann.ok("GET", "/api/history?q=pelican", nil); h["total"] != 1.0 {
			t.Error("history is gone")
		}
		if ann.ok("GET", "/api/record", nil)["intact"] != true {
			t.Error("the record does not hold")
		}
		old := &box{w: w, id: facts.Runner, token: facts.Token, hubK: facts.Hub_key, seq: facts.Seq}
		if have := old.send(); have != facts.Seq {
			t.Errorf("have %d of %d", have, facts.Seq)
		}
		w.restart()
	}
	ann := w.person()
	ann.login("ann")
	ann.ok("POST", "/api/asks/q1", map[string]any{"text": "green"})
}

func TestLayoutSteps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	one := []string{`create table a(n int); insert into a values(1)`}
	d, err := openDB(path, one)
	must(t, err)
	d.close()
	// A step that fails half-way leaves the file as it was, and the next start tries again.
	if _, err := openDB(path, append(one, `insert into a values(2); insert into nosuch values(1)`)); err == nil {
		t.Error("a broken step went unnoticed")
	}
	two := append(one, `insert into a values(3)`)
	for range 2 {
		d, err = openDB(path, two)
		must(t, err)
		var sum int
		must(t, d.r.QueryRow(`select sum(n) from a`).Scan(&sum))
		if sum != 4 {
			t.Errorf("sum %d", sum)
		}
		d.close()
	}
	if _, err := openDB(path, one); err == nil || !strings.Contains(err.Error(), "newer Gatehouse") {
		t.Errorf("an older program opened newer files: %v", err)
	}
}
