//go:build !windows

package agent

import (
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type tree struct{}

func (tree) prepare(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }
func (tree) started(*exec.Cmd)   {}

func (tree) kill(p *proc) {
	find := func() []int { return family(p.cmd.Process.Pid, p.mark, p.exited) }
	signalAll(find(), syscall.SIGTERM)
	for i := 0; i < 20 && len(find()) > 0; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	// Again until none are left: one may have started another while being stopped.
	for i := 0; i < 20; i++ {
		left := find()
		if len(left) == 0 {
			return
		}
		signalAll(left, syscall.SIGKILL)
		time.Sleep(50 * time.Millisecond)
	}
}

func signalAll(pids []int, s syscall.Signal) {
	for _, p := range pids {
		syscall.Kill(p, s)
	}
}

type procInfo struct {
	pid, ppid, pgid int
	marked          bool
}

// family finds every live process that belongs to a run: started by it, in its group, or carrying its mark.
func family(root int, mark string, exited <-chan struct{}) []int {
	all := processes(runMark + "=" + mark)
	in := map[int]bool{}
	select {
	case <-exited: // its number may belong to another program by now
	default:
		in[root] = true
	}
	for grew := true; grew; {
		grew = false
		for _, p := range all {
			if !in[p.pid] && (p.marked || p.pgid == root || in[p.ppid] && p.ppid > 1) {
				in[p.pid], grew = true, true
			}
		}
	}
	var out []int
	for _, p := range all {
		if in[p.pid] && p.pid > 1 && p.pid != os.Getpid() {
			out = append(out, p.pid)
		}
	}
	return out
}

func processes(mark string) []procInfo {
	if runtime.GOOS == "linux" {
		return linuxProcesses(mark)
	}
	b, _ := exec.Command("ps", "-axwwE", "-o", "pid=,ppid=,pgid=,stat=,command=").Output()
	var out []procInfo
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) >= 4 && !strings.HasPrefix(f[3], "Z") {
			out = append(out, procInfo{atoi(f[0]), atoi(f[1]), atoi(f[2]), strings.Contains(line, mark)})
		}
	}
	return out
}

func linuxProcesses(mark string) []procInfo {
	dirs, _ := os.ReadDir("/proc")
	var out []procInfo
	for _, d := range dirs {
		pid, err := strconv.Atoi(d.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile("/proc/" + d.Name() + "/stat")
		if err != nil {
			continue
		}
		// "pid (name) state ppid pgrp ...": the name may hold spaces and brackets.
		f := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
		if len(f) < 3 || f[0] == "Z" || f[0] == "X" {
			continue
		}
		env, _ := os.ReadFile("/proc/" + d.Name() + "/environ")
		out = append(out, procInfo{pid, atoi(f[1]), atoi(f[2]), strings.Contains("\x00"+string(env), "\x00"+mark+"\x00")})
	}
	return out
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }
