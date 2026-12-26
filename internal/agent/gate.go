package agent

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"gatehouse/internal/core"
)

// act is one thing an agent wants to do, in the same words for every brand.
type act struct {
	kind     string   // command | edit | read | fetch | other
	command  string   // the exact command line, for kind command
	paths    []string // what it reads or writes
	cwd      string
	detail   string // shown to the person as is
	searches bool   // a read that looks inside every file of a folder
	leaves   bool   // the agent says it needs to leave its sandbox for this
	says     string // the agent's own words about what it is for
}

func (a act) title() string {
	switch a.kind {
	case "command":
		return "Run a command?"
	case "edit":
		return "Change a file?"
	case "read":
		return "Read a file?"
	case "fetch":
		return "Open a web address?"
	}
	return "Use a tool?"
}

// toolCall is a tool an agent is using, kept until its outcome is known.
type toolCall struct {
	name string
	act  act
}

var doing = map[string][3]string{ // started, ok, error
	"command": {"Running ", "Ran ", "Did not work: "},
	"edit":    {"Changing ", "Changed ", "Could not change "},
	"read":    {"Reading ", "Read ", "Could not read "},
	"fetch":   {"Opening ", "Opened ", "Could not open "},
}

func (b *base) did(c toolCall, status string) {
	i := map[string]int{"started": 0, "ok": 1, "error": 2}[status]
	verbs, ok := doing[c.act.kind]
	if !ok {
		b.tool(c.name, [3]string{"Using ", "Used ", "Did not work: "}[i]+c.name, status)
		return
	}
	b.tool(c.name, verbs[i]+c.act.short(), status)
}

type verdict int

const (
	askPerson verdict = iota
	allow
	deny
)

// gate holds the rules for one run. They are the same for every brand; an adapter only translates.
type gate struct {
	dir, mode string
	denied    []string
	checks    map[string]bool // the project's own check commands, as on its base branch

	mu     sync.Mutex
	always map[string]bool
	made   map[string]bool // what this task made in the temporary folder
	fenced bool            // the tool runs its commands in a real sandbox
}

func newGate(s core.AgentSpec) *gate {
	g := &gate{dir: resolve(s.Dir, ""), mode: s.Mode, always: map[string]bool{}, made: map[string]bool{}, checks: map[string]bool{}}
	for _, c := range s.Checks {
		g.checks[c] = true
	}
	for _, d := range s.Deny {
		if d != "" {
			g.denied = append(g.denied, resolve(d, ""))
		}
	}
	return g
}

func (g *gate) judge(a act) (verdict, string) {
	paths := g.resolved(a)
	for _, p := range paths {
		if g.isDenied(p) {
			return deny, "That file belongs to Gatehouse and is off limits. Carry on without it."
		}
	}
	if a.kind == "command" && g.namesDenied(a.command) {
		return deny, "That command touches Gatehouse's own files, which are off limits. Carry on without it."
	}
	danger := g.danger(a)
	if g.mode == "readonly" {
		switch {
		case a.kind != "read" || !g.allInside(paths):
			return deny, "You are only here to read this project. You cannot change files, run commands or look outside it."
		case danger:
			return deny, "That file looks like it holds secrets. Carry on without it."
		case g.sweepsRead(a):
			return deny, "That search would go through files that look like they hold secrets. Search a smaller folder or name the kind of file."
		}
		return allow, ""
	}
	g.mu.Lock()
	known, fenced := g.always[g.key(a)], g.fenced
	g.mu.Unlock()
	switch a.kind {
	case "edit":
		if !danger && g.allOwn(paths) {
			return allow, ""
		}
	case "read":
		if known || !danger && g.allOwn(paths) && !g.sweepsRead(a) {
			return allow, ""
		}
	case "command":
		auto := g.mode == "auto"
		if known || !danger && !g.sweeps(a.command, a.cwd) && (auto && g.isCheck(a) || (onlyReads(a.command) || auto && fenced) && g.surely(a.command, a.cwd)) {
			return allow, ""
		}
	default:
		if known {
			return allow, ""
		}
	}
	return askPerson, ""
}

// allOwn: inside the copy, or new in the temporary folder.
func (g *gate) allOwn(paths []string) bool {
	for _, p := range paths {
		if !g.inside(p) && !(g.temporary(p) && (g.ownTemp(p) || !exists(p))) {
			return false
		}
	}
	return true
}

func (g *gate) sweepsRead(a act) bool {
	for _, p := range g.resolved(a) {
		if a.searches && isDir(p) && len(g.secretsIn(p)) > 0 {
			return true
		}
	}
	return false
}

// namesDenied: does the command name a file of Gatehouse's own? The whole name must be there: /a/hub is not in /a/hub2.
func (g *gate) namesDenied(line string) bool {
	for _, d := range g.denied {
		d, any := strings.CutSuffix(d, "*")
		for rest := line; ; {
			i := strings.Index(rest, d)
			if i < 0 {
				break
			}
			rest = rest[i+len(d):]
			if any || rest == "" || !strings.ContainsAny(rest[:1], "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-.") {
				return true
			}
		}
	}
	return false
}

// isCheck: Gatehouse runs these same commands on the agent's work by itself afterwards.
func (g *gate) isCheck(a act) bool {
	return g.checks[unwrap(a.command)] && (a.cwd == "" || resolve(a.cwd, g.dir) == g.dir)
}

// fence says that commands run in a real sandbox: writes only in the copy and temporary folders, no network, and
// Gatehouse's own files and the usual places of passwords closed.
func (g *gate) fence(on bool) {
	g.mu.Lock()
	g.fenced = on
	g.mu.Unlock()
}

func (g *gate) remember(a act) {
	g.mu.Lock()
	g.always[g.key(a)] = true
	g.mu.Unlock()
}

// key: "always" covers this exact command or address, or all ordinary edits inside the copy.
func (g *gate) key(a act) string {
	if a.kind == "edit" && !g.danger(a) {
		return "edit"
	}
	if a.searches && !g.danger(a) {
		return "search\x00" + strings.Join(g.resolved(a), "\x00")
	}
	return a.kind + "\x00" + a.cwd + "\x00" + a.command + "\x00" + a.detail
}

// ---- Paths ----

func (g *gate) resolved(a act) []string {
	base := a.cwd
	if base == "" {
		base = g.dir
	}
	var out []string
	for _, p := range a.paths {
		if p != "" {
			out = append(out, resolve(p, base))
		}
	}
	return out
}

func (g *gate) inside(p string) bool { return within(p, g.dir) }

func (g *gate) allInside(ps []string) bool {
	for _, p := range ps {
		if !g.inside(p) {
			return false
		}
	}
	return true
}

func (g *gate) isDenied(p string) bool {
	for _, d := range g.denied {
		if prefix, star := strings.CutSuffix(d, "*"); star && strings.HasPrefix(fold(p), fold(prefix)) || within(p, d) {
			return true
		}
	}
	return false
}

// secretPlaces are the usual homes of keys and passwords that exist here. Codex and Grok read files without
// asking, so for them these are closed instead.
func secretPlaces() []string {
	var out []string
	for _, p := range []string{".ssh", ".aws", ".azure", ".gnupg", ".kube", ".netrc", ".npmrc", ".pypirc", ".git-credentials", ".docker/config.json", ".config/gh", ".config/gcloud"} {
		if f := homeFile(filepath.FromSlash(p)); exists(f) {
			out = append(out, resolve(f, ""))
		}
	}
	return out
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func within(p, dir string) bool {
	p, dir = fold(p), fold(dir)
	return p == dir || strings.HasPrefix(p, strings.TrimRight(dir, `/\`)+string(filepath.Separator))
}

func fold(p string) string {
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return strings.ToLower(p)
	}
	return p
}

// resolve gives the real place a path leads to: ~ and .. worked out, links followed as far as the path exists.
func resolve(p, cwd string) string {
	if home, err := os.UserHomeDir(); err == nil && (p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`)) {
		p = home + p[1:]
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(cwd, p)
	}
	p = filepath.Clean(p)
	rest := ""
	for q := p; ; {
		if real, err := filepath.EvalSymlinks(q); err == nil {
			return filepath.Join(real, rest)
		}
		up := filepath.Dir(q)
		if up == q {
			return p
		}
		rest, q = filepath.Join(filepath.Base(q), rest), up
	}
}
