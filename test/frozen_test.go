//go:build linux

package test

import (
	"net"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

var lastPort atomic.Int32

// ownPort is for a board that restarts: with --port 0 every board takes the first free usual port, so another test's
// board could take this one's place in between. These are below the ports that systems hand out by themselves.
func ownPort(t *testing.T) string {
	for range 500 {
		port := strconv.Itoa(20000 + (os.Getpid()*50+int(lastPort.Add(1)))%10000)
		if ln, err := net.Listen("tcp", "127.0.0.1:"+port); err == nil {
			ln.Close()
			return port
		}
	}
	t.Fatal("no free port")
	return ""
}

func TestFrozenMachine(t *testing.T) {
	type world struct {
		*testing.T
		server, laptop *machine
		run, r         *running
		p              *page
		base, id       string
	}
	freeze := func(w *world) { _ = syscall.Kill(-w.r.Process.Pid, syscall.SIGSTOP) }
	thaw := func(w *world) { _ = syscall.Kill(-w.r.Process.Pid, syscall.SIGCONT) }
	remove := func(w *world) { w.p.must("DELETE", "/api/runners/"+w.p.task(w.id)["runner"].(string), nil) }
	press := func(what string) func(*world) {
		return func(w *world) {
			w.p.must("POST", "/api/tasks/"+w.id+"/"+what, map[string]any{"text": "do it differently [demo:no-ask]"})
		}
	}
	reboot := func(w *world) {
		w.run.stop()
		w.run, _ = w.server.start("Board: http", "serve", "--port", w.base[strings.LastIndex(w.base, ":")+1:])
	}
	kill := func(w *world) {
		_ = syscall.Kill(-w.r.Process.Pid, syscall.SIGKILL)
		_ = w.r.Wait()
		w.r = nil
	}
	for _, c := range []struct {
		name   string
		do     []func(*world)
		merges bool
	}{
		{"nothing", nil, true},
		{"hub restarted", []func(*world){reboot}, true},
		{"stop", []func(*world){press("stop")}, false},
		{"stop, hub restarted", []func(*world){press("stop"), reboot}, false},
		{"sendback", []func(*world){press("sendback")}, false}, // only when it is not merging yet
		{"removed", []func(*world){remove}, false},
		{"removed, hub restarted", []func(*world){remove, reboot}, false},
		{"stop, machine killed", []func(*world){press("stop"), kill}, false},
		{"removed, killed, joined again", []func(*world){remove, kill}, false},
		{"removed, thawed, joined again", []func(*world){remove, thaw, func(w *world) { _ = w.r.Wait(); w.r = nil }}, false},
	} {
		for _, when := range []string{"approval in its buffer", "merge being checked"} {
			if c.name == "sendback" && when != "approval in its buffer" {
				continue // the hub refuses that
			}
			t.Run(c.name+", "+when, func(t *testing.T) {
				t.Parallel()
				w := &world{T: t, server: newMachine(t), laptop: newMachine(t)}
				_ = os.WriteFile(w.laptop.project+"/Makefile", []byte("test:\n\t@sleep 2\n"), 0o644)
				var line string
				w.run, line = w.server.start(`Board: http://\S+`, "serve", "--port", ownPort(t))
				w.base = strings.TrimPrefix(line, "Board: ")
				w.p = w.server.team("acme", w.base)
				w.r, _ = w.laptop.start("Connected to acme", "join", w.base, w.p.code(), "--yes")
				w.id = w.p.begin("[demo:no-ask] work", "demo")
				t.Cleanup(func() { // before the usual clean-up, which would wait for a frozen process for ever
					if w.r != nil {
						thaw(w)
					}
				})
				v := w.p.until(w.id, "ready")
				if len(v["checks"].([]any)) == 0 {
					t.Fatal("the slow check is not used")
				}
				approve := func() {
					body := map[string]any{"head": v["head"]}
					if v["can_approve"] != true {
						body["override"] = "this is a test"
					}
					w.p.must("POST", "/api/tasks/"+w.id+"/approve", body)
				}
				if when == "merge being checked" {
					_ = os.WriteFile(w.laptop.project+"/other.txt", []byte("x\n"), 0o644)
					w.laptop.git("add", "other.txt")
					w.laptop.git("-c", "user.name=a", "-c", "user.email=a@example.com", "commit", "-qm", "moved on")
					approve()
					w.p.until(w.id, "merging")
					time.Sleep(700 * time.Millisecond)
					freeze(w)
				} else {
					freeze(w)
					approve()
					time.Sleep(300 * time.Millisecond)
				}
				at := w.laptop.git("rev-parse", "HEAD")
				for _, f := range c.do {
					f(w)
				}
				if w.r != nil {
					thaw(w)
				} else if strings.HasPrefix(c.name, "removed") {
					w.r, _ = w.laptop.start("Connected to acme", "join", w.base, w.p.code(), "--yes")
				} else {
					w.r, _ = w.laptop.start("Connected to acme", "join")
				}
				if c.merges {
					w.p.until(w.id, "merged")
					return
				}
				for end := time.Now().Add(12 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
					if now := w.laptop.git("rev-parse", "HEAD"); now != at {
						t.Fatalf("MERGED after it was taken back: %s; %v", w.laptop.git("log", "--oneline", "-3"), w.p.task(w.id))
					}
				}
				v = w.p.task(w.id)
				t.Logf("%v, can approve %v: %v", v["state"], v["can_approve"], v["reason"])
				if s := v["state"]; s == "merging" && !strings.HasPrefix(c.name, "removed, hub") && c.name != "removed" {
					t.Errorf("stuck in merging")
				}
			})
		}
	}
}

func TestManyFiles(t *testing.T) {
	m := newMachine(t)
	script := m.home + "/many.sh"
	_ = os.WriteFile(script, []byte("read x\nd="+strings.Repeat("long-folder-name/", 12)+"\nmkdir -p $d\ni=0\nwhile [ $i -lt 5000 ]; do printf 'a\\000b' > $d/file-$i.bin; i=$((i+1)); done\necho made them\n"), 0o755)
	m.env = append(m.env, "GATEHOUSE_COMMAND_AGENT=sh "+script)
	_, address := m.start(openURL, "up", "--yes", "--no-open")
	p := open(t, address)
	id := p.begin("many files", "command")
	v := p.until(id, "ready")
	b := v["blockers"].([]any)
	t.Logf("%d blockers, the last: %.200v; head %v", len(b), b[len(b)-1], v["head"])
	p.approve(id)
}
