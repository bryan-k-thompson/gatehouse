package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gatehouse/internal/core"
)

func testGate(t *testing.T, mode string) (*gate, string) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "home", "worktrees", "t1")
	os.MkdirAll(filepath.Join(dir, "src"), 0o755)
	os.MkdirAll(filepath.Join(root, "home", "hub"), 0o755)
	os.WriteFile(filepath.Join(root, "home", "runner.db"), nil, 0o600)
	os.WriteFile(filepath.Join(root, "outside.txt"), nil, 0o600)
	os.Symlink(filepath.Join(root, "home", "hub"), filepath.Join(dir, "sneaky"))
	os.Symlink(filepath.Join(root, "outside.txt"), filepath.Join(dir, "exit"))
	s := core.AgentSpec{Dir: dir, Mode: mode, Deny: []string{filepath.Join(root, "home", "runner.db*"), filepath.Join(root, "home", "hub")}}
	return newGate(s), dir
}

func TestJudge(t *testing.T) {
	g, dir := testGate(t, "ask")
	home := filepath.Dir(filepath.Dir(dir))
	edit := func(p string) act { return act{kind: "edit", paths: []string{p}, detail: p} }
	read := func(p string) act { return act{kind: "read", paths: []string{p}} }
	cmd := func(c string) act { return act{kind: "command", command: c, detail: c} }
	want := func(g *gate, a act, v verdict, danger bool) {
		t.Helper()
		if got, _ := g.judge(a); got != v {
			t.Errorf("%s %+v: got %d want %d", g.mode, a, got, v)
		}
		if v == askPerson && g.danger(a) != danger {
			t.Errorf("%s %+v: danger should be %v", g.mode, a, danger)
		}
	}
	want(g, edit("src/a.go"), allow, false)
	want(g, read("src/a.go"), allow, false)
	want(g, read("sneaky/key"), deny, false)
	want(g, read(filepath.Join(home, "runner.db-wal")), deny, false)
	want(g, cmd("cat "+filepath.Join(home, "hub", "k")), deny, false)
	want(g, read("/usr/lib/x.py"), askPerson, false)
	want(g, read("~/.ssh/id"), askPerson, true)
	want(g, cmd("go test ./..."), askPerson, false)
	g.remember(cmd("go test ./..."))
	want(g, cmd("go test ./..."), allow, false)
	want(g, cmd("go test ./... && rm -rf /"), askPerson, true)
	want(g, edit("../b.go"), askPerson, true)
	want(g, edit("exit"), askPerson, true)

	want(g, read(".env"), askPerson, true)
	want(g, read(".env.example"), allow, false)
	want(g, cmd("cat .env"), askPerson, true)
	want(g, cmd("cat "+filepath.Join(home, "hub2")), askPerson, true)
	want(g, edit(".env"), allow, false)

	auto, dir := testGate(t, "auto")
	want(auto, edit("src/a.go"), allow, false)
	want(auto, edit(".git/config"), askPerson, true)
	want(auto, edit(".claude/settings.json"), askPerson, true)
	want(auto, edit("/etc/hosts"), askPerson, true)
	want(auto, cmd("go test ./..."), askPerson, false)
	auto.checks = map[string]bool{"go test ./...": true, "make deploy": true}
	want(auto, cmd("go test ./..."), allow, false)
	want(auto, cmd("bash -lc 'go test ./...'"), allow, false)
	want(auto, cmd("go test ./... -v"), askPerson, false)
	want(auto, act{kind: "command", command: "go test ./...", cwd: "src"}, askPerson, false)
	want(auto, cmd("make deploy"), askPerson, true)
	auto.fence(true)
	want(auto, cmd("sh ./anything.sh"), askPerson, false)
	os.WriteFile(filepath.Join(dir, "anything.sh"), []byte("go build ./... && git status\n"), 0o600)
	want(auto, cmd("sh ./anything.sh"), allow, false)
	want(auto, cmd("git push"), askPerson, true)
	want(auto, act{kind: "command", command: "ls", leaves: true}, askPerson, true)
	want(auto, cmd("cat .env"), askPerson, true)
	want(auto, cmd("env"), askPerson, true)
	want(auto, cmd("grep -rn KEY ."), allow, false)
	os.WriteFile(filepath.Join(dir, ".env"), nil, 0o600)
	want(auto, cmd("grep -rn KEY ."), askPerson, false)
	want(auto, cmd("grep -rn KEY src"), allow, false)
	search := act{kind: "read", paths: []string{"."}, searches: true}
	want(auto, search, askPerson, false)
	auto.checks["cat .env"] = true
	want(auto, cmd("cat .env"), askPerson, true)
	g.fence(true)
	want(g, cmd("sh ./anything.sh"), askPerson, false)

	ro, _ := testGate(t, "readonly")
	want(ro, read("src/a.go"), allow, false)
	want(ro, read("/etc/passwd"), deny, false)
	want(ro, edit("src/a.go"), deny, false)
	want(ro, cmd("ls"), deny, false)
	want(ro, read(".env"), deny, false)
}

// What this task made in the temporary folder it may take away again; what somebody else made there it may not.
func TestTemporary(t *testing.T) {
	g, _ := testGate(t, "auto")
	mine, theirs := filepath.Join("/tmp", "gatehouse-test-mine"), filepath.Join("/tmp", "gatehouse-test-theirs")
	if err := os.WriteFile(theirs, nil, 0o600); err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { os.Remove(theirs) })
	cmd := func(c string) act { return act{kind: "command", command: c} }
	if !g.danger(cmd("rm -r "+mine)) || g.danger(cmd("mkdir "+mine)) {
		t.Error("before it was made")
	}
	g.ran(cmd("mkdir " + mine))
	if g.danger(cmd("rm -r "+mine)) || g.danger(cmd("rm "+mine+"/a")) {
		t.Error("the task may not take away what it made")
	}
	g.ran(cmd("echo x > " + theirs))
	if !g.danger(cmd("rm "+theirs)) || !g.danger(cmd("echo x > "+theirs+"; rm "+theirs)) || !g.danger(cmd("rm -r /tmp")) {
		t.Error("it may take away what somebody else made")
	}
}

func TestLooksSecret(t *testing.T) {
	for p, want := range map[string]bool{
		".env": true, "a/.env.local": true, "prod.env": true, "id_rsa": true, "id_rsa.pub": false, "k/server.key": true, "tls/cert.pem": false, "tls/key.pem": true,
		".env.example": false, "secrets.yml": true, "credentials.json": true, "aws-credentials.json": true, "credentials.py": false, "src/secrets/store.go": false,
		"secrets/db.txt": true, "tokens.json": false, "design-tokens.json": false, "package-lock.json": false, "vite-env.d.ts": false, "docs/env.md": false, "terraform.tfstate": true, "environment.ts": false,
	} {
		if looksSecret(p) != want {
			t.Errorf("%s should be %v", p, want)
		}
	}
}

func TestEnv(t *testing.T) {
	env := []string{"PATH=/bin", "API_TOKEN=abcdefghij", "SHORT_KEY=abc", "DATABASE_URL=postgres://me:p%40ssword1@db/x", "HTTPS_PROXY=http://u:proxypass9@p:1", "CLAUDECODE=1", "GATEHOUSE_HOME=/somewhere/long"}
	if got := strings.Join(CleanEnv(env), " "); got != "PATH=/bin HTTPS_PROXY=http://u:proxypass9@p:1" {
		t.Error(got)
	}
	if got := strings.Join(SecretValues(env), " "); got != "abcdefghij p%40ssword1 p@ssword1 proxypass9" {
		t.Error(got)
	}
}

func TestOnlyReads(t *testing.T) {
	for c, want := range map[string]bool{
		"cat a.go | head -5": true, "git diff HEAD": true, "/bin/bash -lc 'ls -la'": true, "ls 2>/dev/null": true, "ls 2>&1": true, "cd src && ls": true,
		"echo x > a": false, "cat a; make": false, "bash -c 'make'": false, "X=1 ls": false, "ls $(make)": false, "git commit": false, "env ls": false, "sort -o a b": false, "": true,
	} {
		if onlyReads(c) != want {
			t.Errorf("%q should be %v", c, want)
		}
	}
	for in, want := range map[string]string{
		"/bin/bash -lc 'rm x'": "rm x", `bash -lc "echo hi"`: "echo hi", `bash -lc "echo $X"`: `bash -lc "echo $X"`, "ls": "ls", "bash -lc 'a' extra": "bash -lc 'a' extra",
	} {
		if got := unwrap(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

func TestVisible(t *testing.T) {
	if got := visible("ls\u202e\x1b[8m; rm x"); got != `ls\u202e\u001b[8m; rm x` {
		t.Error(got)
	}
}
