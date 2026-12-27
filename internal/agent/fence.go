package agent

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Fence runs a shell command in Dir with no network, no way to write outside Dir, and nothing in sight of the places in
// Hide or of the person's secrets. It is for code that an agent wrote and that Gatehouse starts by itself.
//
// Files in Dir must not be hard links to files elsewhere: writing to one would write there too. See OwnFiles.
type Fence struct {
	Dir     string
	Hide    []string
	Show    []string // may be read though it lies in a hidden place
	Command string
}

// CanFence says whether this machine can do that; only Linux has been shown to.
func CanFence() bool { return fenceHolds() }

// Args is the command line. The command needs Attach too.
func (f Fence) Args() []string {
	dir := f.Dir
	args := []string{"bwrap", "--seccomp", "3", "--die-with-parent", "--new-session", "--unshare-all", "--cap-drop", "ALL", "--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc", "--tmpfs", "/tmp"}
	// Through a socket in the file system a program could ask another to do its work outside. The filter keeps it from
	// opening one; these are where they usually are.
	for _, d := range []string{"/run", "/mnt/wslg", "/mnt/wsl", homeFile(".docker/run"), homeFile(".docker/desktop")} {
		if isFolder(d) {
			args = append(args, "--tmpfs", resolve(d, ""))
		}
	}
	for _, p := range append((&gate{denied: f.Hide}).closed(), otherSecrets()...) {
		p = resolve(p, "")
		switch {
		case isFolder(p):
			args = append(args, "--tmpfs", p)
		case exists(p):
			args = append(args, "--ro-bind", "/dev/null", p)
		}
	}
	for _, p := range f.Show {
		if p = resolve(p, ""); exists(p) {
			args = append(args, "--ro-bind", p, p)
		}
	}
	dir = resolve(dir, "")
	return append(args, "--bind", dir, dir, "--chdir", dir,
		"--setenv", "TMPDIR", "/tmp", "--setenv", "XDG_CACHE_HOME", "/tmp/cache", "--setenv", "GOCACHE", "/tmp/cache/go", "--setenv", "GOPROXY", "off",
		"--setenv", "PYTHONDONTWRITEBYTECODE", "1", "--unsetenv", "SSH_AUTH_SOCK", "--unsetenv", "WSL_INTEROP", "sh", "-c", f.Command)
}

// Attach gives cmd, which runs Args, the filter for system calls. done has to be called after it was started, or was not.
func (f Fence) Attach(cmd *exec.Cmd) (done func(), err error) {
	r, w, err := os.Pipe()
	if err != nil {
		return func() {}, err
	}
	_, err = w.Write(callFilter(runtime.GOARCH)) // far smaller than what a pipe holds
	w.Close()
	cmd.ExtraFiles = []*os.File{r}
	return func() { r.Close() }, err
}

// callFilter lets a program open internet sockets, of which it then has none that lead anywhere, and no others: not
// those in the file system, nor those that lead out of a virtual machine. nil where the numbers are not known.
func callFilter(arch string) []byte {
	const (
		load, equal, atLeast, end = 0x20, 0x15, 0x35, 0x06
		allow, deny               = 0x7fff0000, 0x00050000 | 13 // "permission denied"
		inet, inet6, netlink      = 2, 10, 16
		ioUring                   = 425 // could open sockets without the call for it
	)
	var machine, socket uint32
	switch arch {
	case "amd64":
		machine, socket = 0xc000003e, 41
	case "arm64":
		machine, socket = 0xc00000b7, 198
	default:
		return nil
	}
	type step struct {
		Code     uint16
		Yes, No  uint8
		Constant uint32
	}
	var out bytes.Buffer
	binary.Write(&out, binary.LittleEndian, []step{
		{load, 0, 0, 4}, // the machine the call is meant for
		{equal, 0, 9, machine},
		{load, 0, 0, 0}, // the call
		{atLeast, 7, 0, 0x40000000},
		{equal, 6, 0, ioUring},
		{equal, 0, 4, socket},
		{load, 0, 0, 16}, // its first argument
		{equal, 2, 0, inet},
		{equal, 1, 0, inet6},
		{equal, 0, 1, netlink},
		{end, 0, 0, allow},
		{end, 0, 0, deny},
	})
	return out.Bytes()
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

var fence struct {
	sync.Mutex
	holds bool
}

// fenceHolds tries it: a fence that lets something through counts as none. Only a yes is remembered, for a no may have
// come from a machine that was busy.
func fenceHolds() bool {
	fence.Lock()
	defer fence.Unlock()
	for try := 0; try < 2 && !fence.holds; try++ {
		fence.holds = tryFence()
	}
	return fence.holds
}

func tryFence() bool {
	if _, err := exec.LookPath("bwrap"); err != nil || runtime.GOOS != "linux" || callFilter(runtime.GOARCH) == nil {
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
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	f := Fence{Dir: dir, Hide: []string{filepath.Join(base, "secret")}, Command: "echo in > in.txt; echo out > ../out.txt; cat ../secret; grep : /proc/net/dev | grep -v ' lo:' && echo net-is-there; grep '^Seccomp:' /proc/self/status"}
	args := f.Args()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	done, err := f.Attach(cmd)
	defer done()
	if err != nil {
		return false
	}
	out, err := cmd.Output()
	_, in := os.Stat(filepath.Join(dir, "in.txt"))
	return err == nil && in == nil && !exists(filepath.Join(base, "out.txt")) && !strings.Contains(string(out), "seen") && !strings.Contains(string(out), "net-is-there") && strings.Contains(string(out), "Seccomp:\t2")
}
