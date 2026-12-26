package engine

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW}
}

func killTree(pid int) error {
	return exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid)).Run()
}

// Windows ends everything we started together with us (see contain), so there are no orphans to look for.
func markedPIDs(string) []int            { return nil }
func signalMarked(int, string, bool)     {}
func reap(context.Context)               {}
func syncTree(string)                    {}
func signalled(err *exec.ExitError) bool { return false }

// gitRunningIn cannot tell where a git is at work here, so any git counts.
func gitRunningIn([]string, string) bool {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return true
	}
	defer windows.CloseHandle(snap)
	p := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &p); err == nil; err = windows.Process32Next(snap, &p) {
		if strings.HasPrefix(strings.ToLower(windows.UTF16ToString(p.ExeFile[:])), "git") {
			return true
		}
	}
	return false
}

var (
	job     windows.Handle // kept open for as long as we live
	jobOnce sync.Once
)

// contain puts this process in a job that Windows closes, with every process in it, when we end for any reason.
func contain() { jobOnce.Do(joinJob) }

func joinJob() {
	j, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK
	windows.SetInformationJobObject(j, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	if windows.AssignProcessToJobObject(j, windows.CurrentProcess()) == nil {
		job = j
	} else {
		windows.CloseHandle(j)
	}
}

func lockFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	err = windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, new(windows.Overlapped))
	if err != nil {
		f.Close()
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return nil, ErrLocked
		}
		return nil, err
	}
	return f, nil
}

// shell hands cmd the command exactly as written; the usual argument quoting would break it.
func shell(ctx context.Context, dir string, env []string, command string) *exec.Cmd {
	cmd := startable(ctx, dir, env, "cmd")
	cmd.SysProcAttr.CmdLine = `cmd /d /s /c "` + command + `"`
	return cmd
}

func diskRoom(dir string) (free, total int64, ok bool) {
	var mine, all, left uint64
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil || windows.GetDiskFreeSpaceEx(name, &mine, &all, &left) != nil {
		return 0, 0, false
	}
	return int64(mine), int64(all), true
}
