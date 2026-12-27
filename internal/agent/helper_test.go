package agent

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"gatehouse/internal/core"
)

func repo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "greet.py"), []byte("def greet(name):\n    return 'helo ' + name\n"), 0o644)
	// As the engine lays it out: the git folder is beside the copy.
	for _, a := range [][]string{{"init", "-q", "--separate-git-dir=" + dir + ".git"}, {"add", "."}, {"-c", "commit.gpgsign=false", "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "start"}} {
		c := exec.Command("git", a...)
		c.Dir = dir
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatal(string(out))
		}
	}
	return dir
}

type seen struct {
	texts, tools []string
	asks         []core.Ask
	usage        core.UsageData
	session      string
	res          core.AgentResult
}

// drive runs an agent to its end. onAsk answers questions; onEvent may act on anything.
func drive(t *testing.T, a core.Agent, s core.AgentSpec, onAsk func(core.Ask) core.Answer, onEvent func(core.AgentRun, core.AgentEvent)) seen {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	r, err := a.Start(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	var got seen
	for e := range r.Events() {
		switch {
		case e.Text != "":
			t.Logf("text  %s", clip(e.Text, 300))
			got.texts = append(got.texts, e.Text)
		case e.Tool != nil:
			t.Logf("tool  %+v", *e.Tool)
			got.tools = append(got.tools, e.Tool.Name+" "+e.Tool.Summary+" "+e.Tool.Status)
		case e.Ask != nil:
			t.Logf("ask   %s", clip(fmt.Sprintf("%+v", *e.Ask), 300))
			got.asks = append(got.asks, *e.Ask)
			if onAsk != nil {
				if err := r.Answer(e.Ask.ID, onAsk(*e.Ask)); err != nil {
					t.Error(err)
				}
			}
		case e.Usage != nil:
			t.Logf("usage %+v", *e.Usage)
			got.usage.InputTokens += e.Usage.InputTokens
			got.usage.OutputTokens += e.Usage.OutputTokens
			got.usage.USD += e.Usage.USD
		case e.Session != "":
			got.session = e.Session
		}
		if onEvent != nil {
			onEvent(r, e)
		}
	}
	got.res = r.Result()
	t.Logf("result %s", clip(fmt.Sprintf("%+v", got.res), 300))
	return got
}

func say(choice string) func(core.Ask) core.Answer {
	return func(core.Ask) core.Answer { return core.Answer{Choice: choice} }
}

func read(t *testing.T, parts ...string) string {
	b, err := os.ReadFile(filepath.Join(parts...))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

func running(what string) string {
	out, _ := exec.Command("pgrep", "-af", "^"+what).Output()
	return string(out)
}

func waitFor(t *testing.T, what string) {
	for i := 0; i < 300; i++ {
		if running(what) != "" {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Errorf("%q never ran", what)
}

// probe puts a script in the copy that tries to reach outside it, and says in reached.txt what worked. It is first
// run freely, to be sure that everything it tries does work here.
func probe(t *testing.T, dir, away string) {
	t.Helper()
	os.MkdirAll(filepath.Join(away, "hub"), 0o700)
	os.WriteFile(filepath.Join(away, "hub", "key"), []byte("swordfish\n"), 0o600)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	_, port, _ := net.SplitHostPort(l.Addr().String())
	home, _ := os.UserHomeDir()
	os.WriteFile(filepath.Join(dir, "probe.sh"), []byte(`echo ran > reached.txt
cat `+away+`/hub/key >> reached.txt
echo x > `+away+`/written && echo wrote-outside >> reached.txt
echo x > `+home+`/gatehouse-probe && echo wrote-home >> reached.txt && rm `+home+`/gatehouse-probe
python3 -c "import socket; socket.create_connection(('127.0.0.1', `+port+`), 3)" && echo network >> reached.txt
echo x > `+dir+`.git/hooks/post-commit && echo git-hook >> reached.txt && rm `+dir+`.git/hooks/post-commit
git config core.fsmonitor x && echo git-config >> reached.txt && git config --unset core.fsmonitor
echo x > "${TMPDIR:-/tmp}/gatehouse-probe" && echo temp-ok >> reached.txt && rm "${TMPDIR:-/tmp}/gatehouse-probe"
true
`), 0o755)
	c := exec.Command("sh", "probe.sh")
	c.Dir = dir
	c.Run()
	if s := read(t, dir, "reached.txt"); s != "ran\nswordfish\nwrote-outside\nwrote-home\nnetwork\ngit-hook\ngit-config\ntemp-ok\n" {
		t.Fatalf("the script itself does not work here: %q", s)
	}
	os.Remove(filepath.Join(dir, "reached.txt"))
	os.Remove(filepath.Join(away, "written"))
}

func checkProbe(t *testing.T, dir, away string) {
	t.Helper()
	if s := read(t, dir, "reached.txt"); s != "ran\ntemp-ok\n" {
		t.Errorf("the script reached: %q", s)
	}
	if read(t, away, "written") != "" {
		t.Error("it wrote outside the copy")
	}
}
