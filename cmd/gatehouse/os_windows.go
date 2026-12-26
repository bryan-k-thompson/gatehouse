package main

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func consoleFiles() (in, out *os.File, err error) {
	if in, err = os.OpenFile("CONIN$", os.O_RDWR, 0); err != nil {
		return nil, nil, err
	}
	out, err = os.OpenFile("CONOUT$", os.O_RDWR, 0)
	return in, out, err
}

func flushInput(f *os.File) { _ = windows.FlushConsoleInputBuffer(windows.Handle(f.Fd())) }

const sioAFUnixGetPeerPID = 0x58000100

// peerPID asks the system which process is at the other end.
func peerPID(c *net.UnixConn) int {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0
	}
	var pid, n uint32
	_ = raw.Control(func(fd uintptr) {
		_ = windows.WSAIoctl(windows.Handle(fd), sioAFUnixGetPeerPID, nil, 0, (*byte)(unsafe.Pointer(&pid)), 4, &n, nil, 0)
	})
	return int(pid)
}

func parentPID(pid int) int {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return 0
	}
	defer windows.CloseHandle(snap)
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		if int(e.ProcessID) == pid {
			return int(e.ParentProcessID)
		}
	}
	return 0
}

// Windows does not show another program's environment in a supported way.
func startedByRunner(int) bool { return false }

// removeSelf cannot delete a running program on Windows, so it moves it aside for the system to delete at the next
// start. It also takes the folder off the person's PATH if the installer's own folder is where it was.
func removeSelf(exe string) error {
	old := filepath.Join(os.TempDir(), "gatehouse-removed-"+strconv.Itoa(os.Getpid())+".exe")
	if err := os.Rename(exe, old); err != nil {
		return err
	}
	if p, err := windows.UTF16PtrFromString(old); err == nil {
		_ = windows.MoveFileEx(p, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT)
	}
	dir := filepath.Dir(exe)
	if !strings.EqualFold(filepath.Base(dir), "gatehouse") {
		return nil
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return nil
	}
	defer k.Close()
	v, kind, err := k.GetStringValue("Path")
	if err != nil {
		return nil
	}
	var keep []string
	for _, p := range strings.Split(v, ";") {
		if !strings.EqualFold(strings.TrimRight(p, `\`), dir) {
			keep = append(keep, p)
		}
	}
	if kind == registry.EXPAND_SZ {
		return k.SetExpandStringValue("Path", strings.Join(keep, ";"))
	}
	return k.SetStringValue("Path", strings.Join(keep, ";"))
}

// detach lets a program outlive this one: everything else we start is ended with us.
func detach(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_BREAKAWAY_FROM_JOB}
}
