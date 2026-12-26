package engine

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Every process the runner starts carries GATEHOUSE_RUN=<home id>.<what for>. After a crash that is how the next
// life finds what the last one left running, however deep it is, without ever touching anyone else's processes.
const runVar = "GATEHOUSE_RUN"

func (e *Engine) mark(what string) string { return runVar + "=" + e.homeID + "." + what }

// killMarked ends every process whose mark starts with the given one and waits until they are gone.
func killMarked(mark string, grace time.Duration) int {
	stopped := map[int]bool{}
	force := time.Now().Add(grace)
	for end := force.Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		pids := markedPIDs(mark)
		if len(pids) == 0 {
			break
		}
		for _, pid := range pids {
			if !stopped[pid] || time.Now().After(force) {
				signalMarked(pid, mark, grace <= 0 || time.Now().After(force))
			}
			stopped[pid] = true
		}
	}
	return len(stopped)
}

func hasMark(env []byte, mark string) bool {
	for _, kv := range strings.Split(string(env), "\x00") {
		if kv == mark || strings.HasPrefix(kv, mark+".") {
			return true
		}
	}
	return false
}

// startable gives a command its own session (no terminal, own process group) and ends the whole group with ctx.
func startable(ctx context.Context, dir string, env []string, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env = dir, env
	detach(cmd)
	cmd.Cancel = func() error { return killTree(cmd.Process.Pid) }
	cmd.WaitDelay = 2 * time.Second
	return cmd
}

// cleanEnv is this process's environment without the names drop picks.
func cleanEnv(drop func(name string) bool, extra ...string) []string {
	var out []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if !drop(strings.ToUpper(name)) {
			out = append(out, kv)
		}
	}
	return append(out, extra...)
}
