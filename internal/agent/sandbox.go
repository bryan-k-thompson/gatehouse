package agent

import (
	"context"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// claudeFence says whether Claude Code's own sandbox can work here, and if not, the command that would make it so.
// It is part of macOS; on Linux it needs two small programs.
func claudeFence() (ok bool, fix string) {
	switch runtime.GOOS {
	case "darwin":
		return true, ""
	case "linux":
		_, err := exec.LookPath("socat")
		if err == nil && bwrapWorks() {
			return true, ""
		}
		return false, linuxInstall("bubblewrap socat")
	}
	return false, ""
}

// codexFence tries the sandbox that comes with Codex. The one for Windows has not been proven, so there it counts as none.
func codexFence(ctx context.Context, bin string) (ok bool, fix string) {
	if runtime.GOOS == "windows" {
		return false, ""
	}
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	if _, err := quick(ctx, bin, codexBrand.keep, "sandbox", "--", "true"); err == nil {
		return true, ""
	}
	return false, linuxInstall("bubblewrap")
}

// bwrapWorks tries it: some systems have the program but forbid what it does.
func bwrapWorks() bool {
	c := exec.Command("bwrap", "--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc", "--unshare-all", "true")
	c.WaitDelay = 100 * time.Millisecond
	if c.Start() != nil {
		return false
	}
	t := time.AfterFunc(time.Second, func() { c.Process.Kill() })
	defer t.Stop()
	return c.Wait() == nil
}

// linuxInstall is empty when bwrap is there already: then the system forbids it, and installing does not help.
func linuxInstall(packages string) string {
	_, bwrap := exec.LookPath("bwrap")
	_, socat := exec.LookPath("socat")
	if bwrap == nil && (socat == nil || !strings.Contains(packages, "socat")) {
		return ""
	}
	for _, m := range [][2]string{{"apt-get", "sudo apt-get install -y "}, {"dnf", "sudo dnf install -y "}, {"pacman", "sudo pacman -S --noconfirm "}, {"zypper", "sudo zypper install -y "}, {"apk", "sudo apk add "}} {
		if _, err := exec.LookPath(m[0]); err == nil {
			return m[1] + packages
		}
	}
	return ""
}

// closed lists what a sandbox must keep unreadable. Names with a * are worked out now.
func (g *gate) closed() []string {
	var out []string
	for _, d := range append(secretPlaces(), g.denied...) {
		if !strings.HasSuffix(d, "*") {
			out = append(out, d)
			continue
		}
		found, _ := filepath.Glob(d)
		out = append(out, found...)
	}
	return out
}

// claudeSettings turns on Claude Code's sandbox for its commands. A command may ask to leave it, which is a question
// for the person like any other that reaches outside.
func (g *gate) claudeSettings() map[string]any {
	return map[string]any{"sandbox": map[string]any{
		"enabled": true, "failIfUnavailable": true, "autoAllowBashIfSandboxed": false, "allowUnsandboxedCommands": true,
		"filesystem": map[string]any{"denyRead": g.closed()},
	}}
}

// claudeFenced is what Claude Code says its settings are, all files together. Another settings file can add holes to
// the sandbox; with any of these, commands ask as if there were none.
type claudeFenced struct {
	Sandbox struct {
		Enabled    bool     `json:"enabled"`
		Excluded   []string `json:"excludedCommands"`
		Limits     string   `json:"limits"`
		Weak       bool     `json:"enableWeakerNestedSandbox"`
		WeakNet    bool     `json:"enableWeakerNetworkIsolation"`
		Events     bool     `json:"allowAppleEvents"`
		Filesystem struct {
			AllowWrite []string `json:"allowWrite"`
			AllowRead  []string `json:"allowRead"`
			Allow      []any    `json:"allow"`
			Disabled   bool     `json:"disabled"`
		} `json:"filesystem"`
		Network struct {
			Sockets    []string `json:"allowUnixSockets"`
			AllSockets bool     `json:"allowAllUnixSockets"`
			Mach       []string `json:"allowMachLookup"`
		} `json:"network"`
	} `json:"sandbox"`
	Permissions struct {
		Allow []string `json:"allow"`
		Dirs  []string `json:"additionalDirectories"`
	} `json:"permissions"`
}

func (c claudeFenced) holds() bool {
	s := c.Sandbox
	holes := len(s.Excluded) + len(s.Filesystem.AllowWrite) + len(s.Filesystem.AllowRead) + len(s.Filesystem.Allow) + len(s.Network.Sockets) + len(s.Network.Mach) + len(c.Permissions.Dirs)
	for _, rule := range c.Permissions.Allow {
		if strings.HasPrefix(rule, "Edit") || strings.HasPrefix(rule, "Write") || strings.HasPrefix(rule, "Read(") {
			holes++
		}
	}
	return s.Enabled && holes == 0 && !s.Filesystem.Disabled && !s.Network.AllSockets && !s.Weak && !s.WeakNet && !s.Events && (s.Limits == "" || s.Limits == "all")
}
