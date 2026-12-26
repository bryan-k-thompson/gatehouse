package main

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// openBrowser says whether it could try. It never waits for the browser.
func openBrowser(url string) bool {
	var tries [][]string
	switch runtime.GOOS {
	case "darwin":
		if os.Getenv("SSH_CONNECTION") != "" {
			return false
		}
		tries = [][]string{{"open", url}}
	case "windows":
		tries = [][]string{{"rundll32", "url.dll,FileProtocolHandler", url}}
	default:
		if k, _ := os.ReadFile("/proc/sys/kernel/osrelease"); strings.Contains(strings.ToLower(string(k)), "microsoft") {
			tries = [][]string{{"wslview", url}, {"rundll32.exe", "url.dll,FileProtocolHandler", url}}
		}
		if os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != "" {
			tries = append(tries, []string{"xdg-open", url})
		}
	}
	for _, t := range tries {
		if p, err := exec.LookPath(t[0]); err == nil {
			cmd := exec.Command(p, t[1:]...)
			detach(cmd)
			if cmd.Start() == nil {
				go cmd.Wait()
				return true
			}
		}
	}
	return false
}
