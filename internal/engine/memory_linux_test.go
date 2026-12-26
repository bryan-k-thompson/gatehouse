package engine

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"testing"
	"time"

	"gatehouse/internal/core"
)

// TestMemory has a program print a lot while the hub is away, and looks how much memory the runner ever used.
// ENGINE_PRINT sets how many megabytes.
func TestMemory(t *testing.T) {
	mb, _ := strconv.Atoi(os.Getenv("ENGINE_PRINT"))
	if mb == 0 {
		mb = 60
	}
	for name, lines := range map[string]string{"short lines": "fold -w 80", "long lines": "fold -w 1000000", "one line": "cat"} {
		t.Run(name, func(t *testing.T) {
			hub := newHub(t)
			hub.on = func(ev core.Event) {
				if ev.Kind == core.AgentText {
					hub.evs[len(hub.evs)-1].Data = nil // or this test needs the memory
				}
			}
			dir := t.TempDir()
			sh(t, dir, "git init -q -b main repo && cd repo && git commit -q --allow-empty -m 1")
			cmd := exec.Command(os.Args[0])
			cmd.Env = append(os.Environ(), "ENGINE_TEST_ROLE=engine", "E_HOME="+dir+"/home", "E_REPO="+dir+"/repo", "E_HUB="+hub.URL, "FAKE_STATE="+dir,
				fmt.Sprintf(`GATEHOUSE_COMMAND_AGENT=sh -c "read a; head -c %dM /dev/zero | tr '\\0' 'x' | %s; echo; echo the end; touch %s/printed"`, mb, lines, dir))
			cmd.Stderr = testLog{t}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer cmd.Wait()
			defer cmd.Process.Kill()
			hub.until("the project", func() bool { return len(hub.events("", core.ProjectAdded)) > 0 })
			s := core.TaskSpec{ID: "t1", Project: dataOf[core.Project](hub.events("", core.ProjectAdded)[0]).ID, Title: "x", Prompt: "x", Agent: "command", Reviewer: "none"}
			hub.cmd("task.start", s.ID, s)
			hub.wait(s.ID, core.Working)
			hub.mu.Lock()
			hub.down = true
			hub.mu.Unlock()
			most := func() int {
				b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/status", cmd.Process.Pid))
				kb, _ := strconv.Atoi(string(regexp.MustCompile(`VmHWM:\s*(\d+)`).FindSubmatch(b)[1]))
				return kb >> 10
			}
			hub.until("all is printed", func() bool { _, err := os.Stat(dir + "/printed"); return err == nil })
			away := most()
			hub.mu.Lock()
			hub.down = false
			hub.mu.Unlock()
			for end := time.Now().Add(3 * time.Minute); hub.state(s.ID).State == core.Working && time.Now().Before(end); {
				time.Sleep(100 * time.Millisecond)
			}
			t.Logf("%d MB printed; memory: %d MB with the hub away, %d MB in all; %d messages", mb, away, most(), len(hub.events(s.ID, core.AgentText)))
			if hub.state(s.ID).State != core.Waiting || most() > 250 {
				t.Error(hub.state(s.ID))
			}
		})
	}
}
