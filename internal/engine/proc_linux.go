package engine

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func procEnv(pid int) []byte {
	b, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
	return b
}

func markedPIDs(mark string) []int {
	return pidsWhere(func(pid int) bool { return hasMark(procEnv(pid), mark) })
}

func gitRunningIn(dirs []string, except string) bool {
	return len(pidsWhere(func(pid int) bool {
		at := "/proc/" + strconv.Itoa(pid)
		if b, _ := os.ReadFile(at + "/comm"); !strings.HasPrefix(string(b), "git") {
			return false
		}
		args, _ := os.ReadFile(at + "/cmdline")
		env := procEnv(pid)
		if strings.Contains(string(env), except) {
			return false
		}
		cwd, err := os.Readlink(at + "/cwd")
		if err != nil {
			return len(args) > 0 // somebody else's git could be anywhere; one that has ended has no command line
		}
		places := []string{cwd}
		words := strings.Split(string(args)+string(env), "\x00")
		for i, w := range words {
			for _, name := range []string{"--git-dir=", "GIT_DIR="} {
				if d, ok := strings.CutPrefix(w, name); ok {
					places = append(places, d)
				}
			}
			if w == "--git-dir" && i+1 < len(words) {
				places = append(places, words[i+1])
			}
		}
		for _, p := range places {
			if !filepath.IsAbs(p) {
				p = filepath.Join(cwd, p)
			}
			if slices.ContainsFunc(dirs, func(d string) bool { return within(p, d) }) {
				return true
			}
		}
		return false
	})) > 0
}

func pidsWhere(match func(int) bool) []int {
	mine := map[int]bool{}
	for p := os.Getpid(); p > 1; p = parentOf(p) {
		mine[p] = true
	}
	d, err := os.Open("/proc")
	if err != nil {
		return nil
	}
	defer d.Close()
	names, _ := d.Readdirnames(-1)
	var out []int
	for _, n := range names {
		if pid, err := strconv.Atoi(n); err == nil && !mine[pid] && match(pid) {
			out = append(out, pid)
		}
	}
	return out
}

func stat(pid int) (state byte, parent int) {
	b, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	i := bytes.LastIndexByte(b, ')')
	f := bytes.Fields(b[i+1:])
	if i < 0 || len(f) < 2 {
		return 0, 0
	}
	parent, _ = strconv.Atoi(string(f[1]))
	return f[0][0], parent
}

func parentOf(pid int) int { _, p := stat(pid); return p }

// contain makes everything our agents start stay below this process, even what they try to detach.
func contain() { unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) }

// reap clears ended processes that were handed to us that way. One seen ended twice in a row, a minute apart,
// is nobody else's to wait for.
func reap(ctx context.Context) {
	seen := map[int]bool{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
		now := map[int]bool{}
		for _, pid := range pidsWhere(func(pid int) bool { s, p := stat(pid); return s == 'Z' && p == os.Getpid() }) {
			if seen[pid] {
				unix.Wait4(pid, nil, unix.WNOHANG, nil)
			} else {
				now[pid] = true
			}
		}
		seen = now
	}
}

// syncTree puts everything written under dir on the disk itself.
func syncTree(dir string) {
	if f, err := os.Open(dir); err == nil {
		unix.Syncfs(int(f.Fd()))
		f.Close()
	}
}

func diskRoom(dir string) (free, total int64, ok bool) {
	var st unix.Statfs_t
	if unix.Statfs(dir, &st) != nil {
		return 0, 0, false
	}
	return int64(st.Bavail) * int64(st.Bsize), int64(st.Blocks) * int64(st.Bsize), true
}
