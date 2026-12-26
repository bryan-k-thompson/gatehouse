//go:build !windows

package engine

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
)

func detach(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

func killTree(pid int) error {
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return os.ErrProcessDone
}

func signalMarked(pid int, mark string, force bool) {
	p, err := os.FindProcess(pid) // a stable handle where the system has one, so a reused number is not hit
	if err != nil || !hasMark(procEnv(pid), mark) {
		return
	}
	if force {
		p.Signal(syscall.SIGKILL)
	} else {
		p.Signal(syscall.SIGTERM)
	}
}

func lockFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrLocked
		}
		return nil, err
	}
	return f, nil
}

func shell(ctx context.Context, dir string, env []string, command string) *exec.Cmd {
	return startable(ctx, dir, env, "sh", "-c", command)
}

func signalled(err *exec.ExitError) bool {
	s, ok := err.Sys().(syscall.WaitStatus)
	return ok && s.Signaled()
}
