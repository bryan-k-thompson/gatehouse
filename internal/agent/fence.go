package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Fenced gives the command line that runs a shell command in dir with no network, no way to write outside dir, and
// nothing in sight of the places in hide or of the person's secrets. It is for code that an agent wrote and that
// Gatehouse starts by itself. ok is false where this machine cannot do that; only Linux has been shown to.
func Fenced(dir string, hide []string, command string) (args []string, ok bool) {
	if !fenceHolds() {
		return nil, false
	}
	return fenced(dir, hide, command), true
}

func fenced(dir string, hide []string, command string) []string {
	args := []string{"bwrap", "--die-with-parent", "--new-session", "--unshare-all", "--cap-drop", "ALL", "--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc", "--tmpfs", "/tmp"}
	// Sockets are not network to the kernel: through one of these a program could ask another to do its work outside.
	for _, d := range []string{"/run", "/mnt/wslg", homeFile(".docker/run")} {
		if isFolder(d) {
			args = append(args, "--tmpfs", resolve(d, ""))
		}
	}
	for _, p := range append((&gate{denied: hide}).closed(), otherSecrets()...) {
		p = resolve(p, "")
		switch {
		case isFolder(p):
			args = append(args, "--tmpfs", p)
		case exists(p):
			args = append(args, "--ro-bind", "/dev/null", p)
		}
	}
	dir = resolve(dir, "")
	return append(args, "--bind", dir, dir, "--chdir", dir,
		"--setenv", "TMPDIR", "/tmp", "--setenv", "XDG_CACHE_HOME", "/tmp/cache", "--setenv", "GOCACHE", "/tmp/cache/go", "--setenv", "GOPROXY", "off",
		"--setenv", "PYTHONDONTWRITEBYTECODE", "1", "--unsetenv", "SSH_AUTH_SOCK", "--unsetenv", "WSL_INTEROP", "sh", "-c", command)
}

// otherSecrets are the agents' own sign-ins, which are no business of a project's code.
func otherSecrets() (out []string) {
	for _, p := range []string{".claude", ".claude.json", ".codex", ".gemini", ".grok", ".config/claude"} {
		if f := homeFile(filepath.FromSlash(p)); exists(f) {
			out = append(out, f)
		}
	}
	return out
}

func isFolder(p string) bool { st, err := os.Stat(p); return err == nil && st.IsDir() }

// fenceHolds tries it once: a fence that lets something through counts as none.
var fenceHolds = sync.OnceValue(func() bool {
	if runtime.GOOS != "linux" || !bwrapWorks() {
		return false
	}
	base, err := os.MkdirTemp("", "gatehouse-fence-")
	if err != nil {
		return false
	}
	defer os.RemoveAll(base)
	dir := filepath.Join(base, "in")
	if os.Mkdir(dir, 0o700) != nil || os.WriteFile(filepath.Join(base, "secret"), []byte("seen"), 0o600) != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	args := fenced(dir, []string{filepath.Join(base, "secret")}, "echo in > in.txt; echo out > ../out.txt; cat ../secret; grep : /proc/net/dev | grep -v ' lo:' && echo net-is-there; true")
	out, err := exec.CommandContext(ctx, args[0], args[1:]...).Output()
	_, in := os.Stat(filepath.Join(dir, "in.txt"))
	return err == nil && in == nil && !exists(filepath.Join(base, "out.txt")) && !strings.Contains(string(out), "seen") && !strings.Contains(string(out), "net-is-there")
})
