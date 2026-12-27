package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"gatehouse/internal/agent"
	"gatehouse/internal/core"
)

const settingsFile = ".gatehouse.json"

// Settings is a project's committed .gatehouse.json, or what we worked out without one.
type Settings struct {
	Checks   []core.Check `json:"checks"`
	Base     string       `json:"base"`
	Merge    string       `json:"merge"`
	Review   string       `json:"review"`
	Untested string       `json:"-"` // a sign of tests, when we found no way to run them
}

// settings reads the project's settings out of a commit, never from a folder someone may be editing.
func (e *Engine) settings(ctx context.Context, repo, commit string) (Settings, error) {
	s := Settings{Merge: "local", Review: "auto"}
	entry, err := e.git.run(ctx, repo, "ls-tree", commit, "--", settingsFile)
	if err != nil {
		return s, err
	}
	if entry != "" {
		bad := func(format string, a ...any) error {
			return fmt.Errorf("the project's %s cannot be used: %s. Fix it on the base branch", settingsFile, fmt.Sprintf(format, a...))
		}
		if !strings.HasPrefix(entry, "100") {
			return s, bad("it is not an ordinary file")
		}
		text, err := e.git.run(ctx, repo, "cat-file", "blob", commit+":"+settingsFile)
		if err != nil {
			return s, err
		}
		if err := json.Unmarshal([]byte(text), &s); err != nil {
			return s, bad("%v", err)
		}
		if s.Merge != "local" && s.Merge != "pull_request" {
			return s, bad(`"merge" must be "local" or "pull_request"`)
		}
		if s.Review != "auto" && s.Review != "none" {
			return s, bad(`"review" must be "auto" or "none"`)
		}
		names := map[string]bool{}
		for i := range s.Checks {
			c := &s.Checks[i]
			if c.Name == "" {
				c.Name = oneLine(c.Command, 60)
			}
			if strings.TrimSpace(c.Command) == "" || names[c.Name] || c.Timeout < 0 {
				return s, bad("check %d needs a command and a name of its own", i+1)
			}
			names[c.Name] = true
		}
		if s.Checks != nil {
			return s, nil
		}
	}
	s.Checks, s.Untested, err = e.detect(ctx, repo, commit)
	return s, err
}

var looksLikeTest = regexp.MustCompile(`(?i)/(test_[^/]*|[^/]*([._-](test|spec)|tests?))\.(py|js|jsx|ts|tsx|mjs|cjs|go|rs|rb|php|java|kt|cs|c|cc|cpp|swift|ex|exs|sh|bats|pl|lua|scala|dart|hs)$|` +
	`/(tests?|spec|specs|__tests__)/[^/]+\.(py|js|jsx|ts|tsx|mjs|cjs|rs|rb|php|java|kt|cs|c|cc|cpp|swift|ex|exs|sh|bats|pl|lua|scala|dart|hs)$|` +
	`/((jest|vitest|playwright|karma|cypress)\.conf(ig)?\.[a-z]+|phpunit\.xml(\.dist)?|\.rspec|pytest\.ini|tox\.ini)$`)

var makeTest = regexp.MustCompile(`(?m)^test\s*:([^=]|$)`)

// detect finds how a project is already tested, from the files in one commit.
func (e *Engine) detect(ctx context.Context, repo, commit string) (checks []core.Check, untested string, err error) {
	out, err := e.git.run(ctx, repo, "ls-tree", "-r", "-z", "--format=%(objectmode) %(path)", commit)
	if err != nil { // git before 2.36
		if out, err = e.git.run(ctx, repo, "ls-tree", "-r", "-z", commit); err != nil {
			return nil, "", err
		}
	}
	mode := map[string]string{}
	var pyTests []string
	for _, l := range strings.Split(out, "\x00") {
		meta, name, ok := strings.Cut(l, "\t")
		if !ok {
			meta, name, _ = strings.Cut(l, " ")
		}
		if len(meta) >= 6 && name != "" {
			mode[name] = meta[:6]
			if untested == "" && looksLikeTest.MatchString("/"+name) {
				untested = name
			}
			if b := path.Base(name); strings.HasSuffix(b, ".py") && (strings.HasPrefix(b, "test_") || strings.HasSuffix(b, "_test.py")) && len(pyTests) < 20 {
				pyTests = append(pyTests, name)
			}
		}
	}
	has := func(n string) bool { return strings.HasPrefix(mode[n], "100") }
	read := func(n string) string {
		if !has(n) {
			return ""
		}
		s, _ := e.git.run(ctx, repo, "cat-file", "blob", commit+":"+n)
		return s
	}
	checks = []core.Check{}
	add := func(name, command string) { checks = append(checks, core.Check{Name: name, Command: command}) }

	if runtime.GOOS != "windows" {
		for _, s := range []string{"bin/test-all", "script/test", "scripts/test"} {
			if mode[s] == "100755" {
				add("tests", "./"+s)
				return checks, "", nil
			}
		}
	}
	if makeTest.MatchString(read("Makefile")) {
		add("tests", "make test")
		return checks, "", nil
	}
	if text := read("package.json"); text != "" {
		var pkg struct {
			Scripts                       map[string]string
			Dependencies, DevDependencies map[string]any
		}
		json.Unmarshal([]byte(text), &pkg)
		if t := pkg.Scripts["test"]; t != "" && !strings.Contains(t, "no test specified") {
			tool, install := "npm", "npm ci"
			switch {
			case has("pnpm-lock.yaml"):
				tool, install = "pnpm", "pnpm install --frozen-lockfile"
			case has("yarn.lock"):
				tool, install = "yarn", "yarn install --frozen-lockfile"
			case has("bun.lock"), has("bun.lockb"):
				tool, install = "bun", "bun install --frozen-lockfile"
			case !has("package-lock.json") && !has("npm-shrinkwrap.json"):
				install = "npm install --no-audit --no-fund"
			}
			if len(pkg.Dependencies)+len(pkg.DevDependencies) > 0 || has("package-lock.json") {
				add("install", install)
			}
			add("tests", tool+" run test")
		}
	}
	if has("go.mod") {
		add("go test", "go test ./...")
	}
	if has("Cargo.toml") {
		add("cargo test", "cargo test")
	}
	if len(pyTests) > 0 {
		add("python tests", e.pythonTests(repo, has, read, pyTests))
	}
	for _, x := range [][2]string{{"gradlew", "./gradlew test"}, {"pom.xml", "mvn -q test"}} {
		if has(x[0]) && len(checks) == 0 {
			add("tests", x[1])
		}
	}
	if has("Gemfile") && has(".rspec") {
		add("rspec", "bundle exec rspec")
	}
	if len(checks) > 0 {
		untested = ""
	}
	return checks, untested, nil
}

func (e *Engine) pythonTests(repo string, has func(string) bool, read func(string) string, tests []string) string {
	python := "python3"
	if _, err := exec.LookPath(python); err != nil || runtime.GOOS == "windows" {
		if _, err := exec.LookPath("python"); err == nil {
			python = "python"
		}
	}
	unittest, dir := true, path.Dir(tests[0])
	for _, t := range tests {
		s := read(t)
		if strings.Contains(s, "pytest") || !strings.Contains(s, "unittest") {
			unittest = false
		}
		if path.Dir(t) != dir {
			dir = "."
		}
	}
	for _, f := range []string{"pyproject.toml", "setup.cfg", "tox.ini", "pytest.ini", "requirements.txt", "requirements-dev.txt"} {
		if strings.Contains(read(f), "pytest") {
			unittest = false
		}
	}
	args := "-m pytest -q"
	if unittest {
		args = "-m unittest discover"
		if dir != "." {
			args += " -s " + dir
		}
		if !regexp.MustCompile(`^[\w./-]+$`).MatchString(dir) {
			args = "-m pytest -q"
		}
	}
	switch {
	case has("uv.lock"):
		return "uv run --frozen python " + args
	case has("poetry.lock"):
		return "poetry run python " + args
	}
	// The person's own virtual environment has the packages; a fresh copy of the project does not.
	for _, v := range []string{".venv", "venv"} {
		bin := filepath.Join(v, "bin", "python")
		if runtime.GOOS == "windows" {
			if _, err := os.Stat(filepath.Join(repo, v, "Scripts", "python.exe")); err == nil {
				return `"%GATEHOUSE_PROJECT%\` + v + `\Scripts\python.exe" ` + args
			}
		} else if _, err := os.Stat(filepath.Join(repo, bin)); err == nil {
			return `"$GATEHOUSE_PROJECT/` + bin + `" ` + args
		}
	}
	return python + " " + args
}

// ---- Running them ----

const checkTimeout = 30 * time.Minute

// runChecks runs every check, in order, in one fresh copy of exactly this commit, and reports each as it ends.
// notOurs is a check that could not run here at all: the machine's problem, not the change's.
func (e *Engine) runChecks(ctx context.Context, t *Task, commit string, checks []core.Check, each func(core.CheckResult) error) (notOurs bool, err error) {
	if len(checks) == 0 {
		return false, nil
	}
	select {
	case e.checkSlots <- struct{}{}:
		defer func() { <-e.checkSlots }()
	case <-ctx.Done():
		return false, ctx.Err()
	}
	p := e.project(t.Spec.Project)
	w, err := e.addTree(ctx, p, scratch(t, "check"), "", commit)
	if err != nil {
		return false, err
	}
	defer removeTree(w)
	s, err := e.seal(ctx, p, w, commit)
	if err != nil {
		return false, err
	}
	defer s.drop()
	if names, err := s.broken(ctx, "--others"); err != nil {
		return false, err
	} else if len(names) > 0 {
		subs, _ := e.git.run(ctx, p.Path, "ls-tree", "-r", commit, "--", names[0])
		if strings.HasPrefix(subs, "160000 ") {
			return false, fmt.Errorf("the submodule %s could not be brought to the commit the change asks for. Fetch it in the project (git -C %s fetch), or have the agent put it back (git submodule update %s)", names[0], names[0], names[0])
		}
		return false, fmt.Errorf("something on this machine changed the files in %s before the checks could run: %s. If git's settings were changed since Gatehouse was started, restart it first", w.dir, oneLine(strings.Join(names, ", "), 300))
	}
	mark := e.mark(t.Spec.ID + ".check")
	defer killMarked(mark, 0)
	env, held, secrets := e.checkEnv(os.Environ())
	env = append(env, mark, "CI=true", "GATEHOUSE_PROJECT="+p.Path)
	for _, c := range checks {
		var r core.CheckResult
		if x := t.Spec.Evidence; x != nil && c.Name == evidenceName && c.Command == x.Command {
			if r, err = e.runEvidence(ctx, p, t, commit, x, checks); err != nil {
				return false, err
			}
			if !r.OK && r.NotRun == "" {
				r.Tail += "\n\nThis test shows the bug that was to be repaired. Its files are:\n" + evidenceText(x)
			}
		} else {
			r = runCheck(ctx, w.dir, env, c, commit, secrets)
		}
		if !r.OK {
			if names := e.mentioned(ctx, p, commit, held); names != "" {
				r.Tail += "\n\nThe project's files mention " + names + ", which this machine has but keeps from checks because it may be private. " +
					"The machine's owner can allow a name with --pass-env."
			}
		}
		killMarked(mark, 0)
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		// A check speaks for the commit only if it ran on exactly those files.
		names, err := s.broken(ctx)
		if ctx.Err() != nil {
			return false, ctx.Err()
		} else if err != nil {
			return false, err
		} else if len(names) > 0 {
			r.OK, r.Tail = false, strings.TrimSpace(r.Tail+"\n\nThis result does not count, because these files were changed while the check ran: "+oneLine(strings.Join(names, ", "), 500)+
				". If the check itself writes them, commit them as it leaves them, or have it write elsewhere.")
		}
		notOurs = notOurs || r.NotRun != ""
		if err := each(r); err != nil {
			return false, err
		}
		if !r.OK && len(checks) > 1 && c.Name == "install" {
			for _, rest := range checks[1:] {
				if err := each(core.CheckResult{Name: rest.Name, Command: rest.Command, Head: commit, Tail: "Not run, because installing the project's packages failed."}); err != nil {
					return false, err
				}
			}
			return notOurs, nil
		}
	}
	return notOurs, nil
}

func runCheck(ctx context.Context, dir string, env []string, c core.Check, commit string, secrets []string) core.CheckResult {
	return runProgram(ctx, dir, env, c, commit, secrets, agent.Fence{})
}

// runProgram runs a check, in the fence if there is one.
func runProgram(ctx context.Context, dir string, env []string, c core.Check, commit string, secrets []string, fence agent.Fence) (r core.CheckResult) {
	r = core.CheckResult{Name: c.Name, Command: c.Command, Head: commit}
	limit := checkTimeout
	if c.Timeout > 0 {
		limit = time.Duration(c.Timeout) * time.Second
	}
	inner, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	out := &tail{max: 8 << 10, secrets: secrets}
	cmd := shell(inner, dir, env, c.Command)
	if fence.Dir != "" {
		args := fence.Args()
		cmd = startable(inner, dir, env, args[0], args[1:]...)
		done, err := fence.Attach(cmd)
		defer done()
		if err != nil {
			r.NotRun = sentence(err.Error())
			return r
		}
	}
	cmd.Stdout, cmd.Stderr = out, out
	start := time.Now()
	err := cmd.Run()
	r.Seconds = time.Since(start).Round(time.Millisecond).Seconds()
	r.OK = err == nil
	r.Tail = out.String()
	var exit *exec.ExitError
	switch {
	case err == nil, errors.Is(err, exec.ErrWaitDelay): // it ended well but left something holding its output
		r.OK = true
	case inner.Err() == context.DeadlineExceeded:
		r.Tail += fmt.Sprintf("\nStopped: it was still running after %s.", limit)
	case !errors.As(err, &exit):
		r.NotRun = sentence(err.Error())
	case signalled(exit):
		r.NotRun = "Something on the machine stopped it before it finished."
	case exit.ExitCode() == 127 || exit.ExitCode() == 9009: // the shell's words for "there is no such program"
		r.NotRun = "A program it needs is not installed here."
		if m := notFound.FindStringSubmatch(r.Tail); m != nil {
			r.NotRun = "It needs " + m[1] + m[2] + ", which is not installed here."
		}
		r.NotRun += " Install it and press Try again, or name another command in " + settingsFile + "."
	}
	r.Tail = strings.TrimSpace(r.Tail)
	return r
}

var notFound = regexp.MustCompile(`(?m)(?:^|[\s:'])([\w./+-]+)'?: (?:command )?not found|^'([^']+)' is not recognized`)

// tail keeps the last part of what a program prints.
type tail struct {
	mu   sync.Mutex
	b    []byte
	max  int
	more bool

	secrets []string // hidden from what is shown, because that goes to the hub
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if keep := t.max + 4<<10; len(t.b) > 2*keep { // a little more than is shown, so no secret is cut in two before it is hidden
		t.b, t.more = slices.Clone(t.b[len(t.b)-keep:]), true
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	b := t.b
	for _, v := range t.secrets {
		b = bytes.ReplaceAll(b, []byte(v), []byte("[hidden]"))
	}
	if len(b) > t.max {
		b, t.more = b[len(b)-t.max:], true
	}
	s := strings.ToValidUTF8(string(b), "")
	if t.more {
		if _, rest, ok := strings.Cut(s, "\n"); ok {
			s = rest
		}
	}
	return ansi.ReplaceAllString(s, "")
}

var ansi = regexp.MustCompile("\x1b\\[[0-9;?]*[A-Za-z]|\x1b\\][^\x07\x1b]*(\x07|\x1b\\\\)|[\x00-\x08\x0b-\x1f\x7f]")

// checkChanges names what in the change could alter what a check means. The command comes from the base branch,
// but a script it runs comes from the change, so the person approving should look.
func (e *Engine) checkChanges(ctx context.Context, repo, from, head string, checks []core.Check) string {
	raw, err := e.git.run(ctx, repo, "diff-tree", "-r", "--raw", "--ignore-submodules=none", "--no-renames", "-z", from, head)
	if err != nil {
		return ""
	}
	var hit []string
	for _, c := range parseRaw(raw) {
		base := path.Base(c.path)
		found := c.path == settingsFile || strings.HasPrefix(c.path, ".github/workflows/")
		switch base {
		case "Makefile", "pytest.ini", "tox.ini", "conftest.py":
			found = true
		case "package.json":
			found = e.testScript(ctx, repo, from, c.path) != e.testScript(ctx, repo, head, c.path)
		}
		for _, k := range checks {
			for _, word := range strings.Fields(k.Command) {
				found = found || strings.TrimPrefix(word, "./") == c.path
			}
		}
		if found && len(hit) < 5 {
			hit = append(hit, c.path)
		}
	}
	if hit == nil {
		return ""
	}
	return "This change edits files that decide what the checks do (" + oneLine(strings.Join(hit, ", "), 300) + "), so read those yourself."
}

func (e *Engine) testScript(ctx context.Context, repo, commit, file string) string {
	text, _ := e.git.run(ctx, repo, "cat-file", "blob", commit+":"+file)
	var pkg struct{ Scripts map[string]string }
	unmarshal([]byte(text), &pkg)
	return pkg.Scripts["pretest"] + "\n" + pkg.Scripts["test"] + "\n" + pkg.Scripts["posttest"]
}
