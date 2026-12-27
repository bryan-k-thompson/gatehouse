package agent

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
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
	run := func(command string) string {
		args, ok := Fenced(dir, []string{hub}, command)
		if !ok {
			t.Skip("this machine cannot fence programs in")
		}
		c := exec.Command(args[0], args[1:]...)
		out, _ := c.CombinedOutput()
		return string(out)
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
	} {
		os.WriteFile(filepath.Join(dir, "p.py"), []byte(try), 0o644)
		if got := run("python3 p.py"); strings.Contains(got, "through") || !strings.Contains(got, "Error") {
			t.Errorf("%s: %s", try, got)
		}
	}
}
