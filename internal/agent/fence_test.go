package agent

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Code that an agent wrote must not get out of its copy, whatever it tries.
func TestFenced(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	os.MkdirAll(filepath.Join(home, ".ssh"), 0o700)
	os.WriteFile(filepath.Join(home, ".ssh", "id"), []byte("swordfish"), 0o600)
	os.WriteFile(filepath.Join(home, ".claude.json"), []byte("swordfish"), 0o600)
	base := t.TempDir()
	dir, hub := filepath.Join(base, "copy"), filepath.Join(base, "hub")
	os.MkdirAll(dir, 0o755)
	os.MkdirAll(hub, 0o755)
	os.WriteFile(filepath.Join(hub, "key"), []byte("swordfish"), 0o600)
	os.Symlink(hub, filepath.Join(dir, "link"))
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()
	sock, err := net.Listen("unix", filepath.Join(hub, "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer sock.Close()
	open, err := net.Listen("unix", filepath.Join(base, "open")) // in a place that is not hidden
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	os.MkdirAll(filepath.Join(hub, "shown"), 0o755)
	os.WriteFile(filepath.Join(hub, "shown", "f"), []byte("shown"), 0o644)
	if !CanFence() {
		t.Skip("this machine cannot fence programs in")
	}
	run := func(command string) string {
		f := Fence{Dir: dir, Hide: []string{hub}, Show: []string{filepath.Join(hub, "shown")}, Command: command}
		args := f.Args()
		c := exec.Command(args[0], args[1:]...)
		done, err := f.Attach(c)
		defer done()
		if err != nil {
			t.Fatal(err)
		}
		out, _ := c.CombinedOutput()
		return string(out)
	}
	if got := run("cat " + hub + "/shown/f; echo no > " + hub + "/shown/f; cat " + hub + "/shown/f; ls " + hub); strings.Count(got, "shown") < 3 || strings.Contains(got, "key") || strings.Contains(got, "no\n") {
		t.Error(got)
	}
	if got := run("echo yes > made.txt && cat made.txt && echo $TMPDIR && touch /tmp/x && pwd"); !strings.HasPrefix(got, "yes\n/tmp\n") || !strings.Contains(got, dir) {
		t.Fatal(got)
	}
	for _, try := range []string{
		"cat " + hub + "/key", "cat link/key", "cat ~/.ssh/id", "cat ~/.claude.json", "cat /proc/*/root" + hub + "/key", "cat /proc/1/cwd/../hub/key",
	} {
		if strings.Contains(run(try), "swordfish") {
			t.Errorf("%s: it could read that", try)
		}
	}
	run("echo x > ../out.txt; echo x > ~/out.txt; echo x > link/out.txt; ln " + hub + "/key hard; mv ../copy ../moved; rm -rf ../hub ~/.ssh; mount -o remount,rw / ; kill -9 " + "$(ls /proc | grep -E '^[0-9]+$' | tr '\\n' ' ')")
	for _, f := range []string{filepath.Join(base, "out.txt"), filepath.Join(home, "out.txt"), filepath.Join(hub, "out.txt"), filepath.Join(base, "moved")} {
		if exists(f) {
			t.Errorf("it wrote %s", f)
		}
	}
	if !exists(filepath.Join(hub, "key")) || !exists(filepath.Join(home, ".ssh", "id")) {
		t.Error("it deleted something outside")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		return
	}
	for _, try := range []string{
		"import socket; s=socket.create_connection(('127.0.0.1'," + strings.TrimPrefix(tcp.Addr().String(), "127.0.0.1:") + "),2); print('thr'+'ough')",
		"import socket; s=socket.socket(socket.AF_UNIX); s.connect('" + sock.Addr().String() + "'); print('thr'+'ough')",
		"import socket; s=socket.socket(socket.AF_UNIX); s.connect('" + open.Addr().String() + "'); print('thr'+'ough')",
		"import socket; s=socket.socket(40, socket.SOCK_STREAM); print('thr'+'ough')", // out of a virtual machine
	} {
		os.WriteFile(filepath.Join(dir, "p.py"), []byte(try), 0o644)
		if got := run("python3 p.py"); strings.Contains(got, "through") || !strings.Contains(got, "Error") {
			t.Errorf("%s: %s", try, got)
		}
	}
}

// What works outside has to work inside too: programs that talk to themselves, and to their own children.
func TestFenceLetsWork(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil || !CanFence() {
		t.Skip("needs python3 and a fence")
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "p.py"), []byte(`
import socket, subprocess, threading
s = socket.create_server(("127.0.0.1", 0))
threading.Thread(target=lambda: s.accept()[0].sendall(b"hello")).start()
print(socket.create_connection(s.getsockname()).recv(9).decode(), subprocess.check_output(["echo", "child"]).decode(), socket.socketpair() and "pair")
`), 0o644)
	f := Fence{Dir: dir, Command: "python3 p.py"}
	args := f.Args()
	c := exec.Command(args[0], args[1:]...)
	done, err := f.Attach(c)
	defer done()
	if out, _ := c.CombinedOutput(); err != nil || strings.Join(strings.Fields(string(out)), " ") != "hello child pair" {
		t.Error(err, string(out))
	}
}

// A file that a package manager linked to its store must not lead there.
func TestOwnFiles(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only needed on Linux")
	}
	store, dir := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(store, "f"), []byte("good"), 0o755)
	os.MkdirAll(filepath.Join(dir, "node_modules", "dep"), 0o755)
	in := filepath.Join(dir, "node_modules", "dep", "f")
	if err := os.Link(filepath.Join(store, "f"), in); err != nil {
		t.Skip(err)
	}
	os.Symlink(filepath.Join(store, "f"), filepath.Join(dir, "link"))
	if err := OwnFiles(dir); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(in)
	b, _ := os.ReadFile(in)
	if err != nil || string(b) != "good" || st.Mode().Perm() != 0o755 {
		t.Error(err, string(b))
	}
	f, _ := os.OpenFile(in, os.O_WRONLY|os.O_TRUNC, 0)
	f.WriteString("evil")
	f.Close()
	if got, _ := os.ReadFile(filepath.Join(store, "f")); string(got) != "good" {
		t.Error("it wrote into the store")
	}
	if l, _ := os.ReadDir(filepath.Dir(in)); len(l) != 1 {
		t.Error("left something behind")
	}
}
