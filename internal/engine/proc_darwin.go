package engine

import (
	"context"
	"os"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

// procEnv is the raw argument area of one of the person's own processes, which holds its environment too.
func procEnv(pid int) []byte {
	b, _ := unix.SysctlRaw("kern.procargs2", pid)
	return b
}

func ownProcs() []unix.KinfoProc {
	ps, _ := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Getuid())
	return ps
}

func markedPIDs(mark string) []int {
	parent := map[int]int{}
	ps := ownProcs()
	for _, p := range ps {
		parent[int(p.Proc.P_pid)] = int(p.Eproc.Ppid)
	}
	mine := map[int]bool{}
	for p := os.Getpid(); p > 1 && !mine[p]; p = parent[p] {
		mine[p] = true
	}
	var out []int
	for pid := range parent {
		if !mine[pid] && hasMark(procEnv(pid), mark) {
			out = append(out, pid)
		}
	}
	return out
}

// gitRunningIn cannot see folders here, so any git of the person's counts.
func gitRunningIn(_ []string, except string) bool {
	our := markedPIDs(except)
	for _, p := range ownProcs() {
		if !slices.Contains(our, int(p.Proc.P_pid)) && strings.HasPrefix(unix.ByteSliceToString(p.Proc.P_comm[:]), "git") {
			return true
		}
	}
	return false
}

func contain() {}

func reap(context.Context) {}

// syncTree asks for everything to be written, and then waits for the disk itself.
func syncTree(dir string) {
	unix.Sync()
	if f, err := os.Open(dir); err == nil {
		f.Sync()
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
