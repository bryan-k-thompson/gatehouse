package agent

import (
	"strings"
	"testing"

	"gatehouse/internal/core"
)

func TestShort(t *testing.T) {
	for _, c := range []struct{ command, says, want string }{
		{"npm test", "Run the tests", "npm test"},
		{"python3 - <<'E'\nimport sqlite3\n\ncon = sqlite3.connect('x.db')\nprint(con)\nE\n", "Look up the vendor rows", "a Python script (4 lines): Look up the vendor rows"},
		{"python3 - <<'E'\nimport sqlite3\n\ncon = sqlite3.connect('x.db')\nE\n", "", "a Python script (3 lines): con = sqlite3.connect('x.db')"},
		{"cd app && python3 - a b <<'E'\n# Count the rows\nprint(1)\nE\n", "", "a Python script (2 lines): Count the rows"},
		{"python3.12 -c 'print(1)'", "", "a Python script: print(1)"},
		{"node -e 'console.log(1)'", "", "a Node script: console.log(1)"},
		{"uv run python -c 'print(1)'", "", "a Python script: print(1)"},
		{"python3 src/app.py <<'E'\n1\nE\n", "", "python3 src/app.py <<'E'"},
		{"python3 src/app.py -c x", "", "python3 src/app.py -c x"},
		{"cat > a.txt <<'E'\nhello\nE\n", "Write the note", "cat > a.txt <<'E' … (Write the note)"},
		{"cat > a.txt <<'E'\nhello\nE\n", "", "cat > a.txt <<'E'"},
		{"python3 - <<'E'\nprint(1)\nE\n", "one\ntwo\u202e", "a Python script: one"},
		{"echo 'unclosed", "", "echo 'unclosed"},
	} {
		if got := (act{kind: "command", command: c.command, detail: c.command, says: c.says}).short(); got != c.want {
			t.Errorf("%q: got %q, want %q", c.command, got, c.want)
		}
	}
	if got := (act{kind: "edit", detail: "a.go\n- x", says: "x"}).short(); got != "a.go" {
		t.Error(got)
	}
}

// What the agent says about a command stands beside the exact command, never in its place, and not at all where harm is possible.
func TestSays(t *testing.T) {
	ask := func(command, says string) core.Ask {
		var got core.Ask
		g, dir := testGate(t, "ask")
		b := newBase(core.AgentSpec{Dir: dir, Mode: "ask"})
		b.gate = g
		done := make(chan bool)
		go func() {
			for e := range b.Events() {
				if e.Ask != nil {
					got = *e.Ask
					close(done)
					return
				}
			}
		}()
		b.permit(act{kind: "command", command: command, detail: command, says: says}, func(bool, string) {})
		<-done
		return got
	}
	script := "python3 - <<'E'\nprint(1)\nE"
	if q := ask(script, "Print a number"); q.Detail != script || q.Says != "Print a number" || q.Short != "a Python script: Print a number" || q.Danger {
		t.Errorf("%+v", q)
	}
	if q := ask("npm test", "Run the tests"); q.Short != "" || q.Says != "Run the tests" {
		t.Errorf("%+v", q)
	}
	bad := "python3 - <<'E'\nimport os\nos.system('git push')\nE"
	if q := ask(bad, "Print a number"); !q.Danger || q.Says != "" || strings.Contains(q.Short, "Print") || q.Detail != bad {
		t.Errorf("%+v", q)
	}
}
