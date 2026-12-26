package agent

import (
	"path/filepath"
	"regexp"
	"strings"
)

// Danger looks for harm. This looks for the opposite, and decides what runs without a question: every program on the
// line and what it is told to do must be one that is known as ordinary. These ask, although they are not marked:
// whatever is new, remote or a service with a name; a file whose name is only worked out while the line runs; code
// written on the line itself, unless it is Python or Node and can be read; what others left in the temporary folder; and
// a script named for publishing.

// surely reads the line, and the project's scripts it starts, and is true when all of it is known.
func (g *gate) surely(line, cwd string) (sure bool) {
	defer func() {
		if recover() != nil {
			sure = false
		}
	}()
	r := newReading(g, cwd)
	r.sure = true
	return !r.line(line)
}

var (
	// These are judged word by word elsewhere, or only start another program, which is asked about in its turn.
	readWhole = words(`cd pushd source . eval find fd kill pkill killall fuser echo printf print printenv set trap alias npx bunx pnpx corepack start-server-and-test`)
	// What a tool, a package manager or a script of the project may be told.
	everyday = words(`dev serve start run generate gen clean html xml`)
	packages = words(`install i ci add remove rm uninstall update upgrade sync lock require exec dlx x run run-script r t b c test start build pack init rebuild prune dedupe outdated audit why
		clippy nextest tree metadata restore freeze download venv pip env setup package dump-autoload workspace workspaces dependency:tree`)
	tasked = words(`make gmake just task rake invoke gradle gradlew nx turbo lerna`)
	// The tools whose first word is a command and that need a list of their own.
	does = map[string]map[string]bool{
		"go":      words(`build test vet fmt mod run generate list doc env version tool work clean fix`),
		"openssl": words(`rand dgst version x509 req genrsa genpkey pkey rsa verify asn1parse base64 enc`),
		"deno":    words(`run eval test fmt lint check bench doc info task compile`),
		"bazel":   words(`build test query info clean`), "bazelisk": words(`build test query info clean`),
		"terraform": words(`fmt validate`), "tofu": words(`fmt validate`), "helm": words(`lint template`), "kustomize": words(`build`),
	}
	ownContainers = words(`ps images logs build up down start stop restart version info top stats port`)
	farGit        = words(`push fetch pull clone ls-remote remote submodule lfs request-pull maintenance flow archive bundle`)
	reUnseen      = regexp.MustCompile(`\$(\?|[A-Za-z_{])`)
	reShips       = regexp.MustCompile(`(?i)deploy|publish|releas|rollout|roll-out|upload|promot|push|(^|[^a-z])(ship|prod|production|staging|submit|send)([^a-z]|$)`)
	reCodeIn      = regexp.MustCompile(`(?i)\.(py|m?js|cjs|m?ts|tsx|jsx|go|rs|rb|java|kts?|swift|c|h|cc|cpp|hpp|cs|php|lua|sh|bash|zsh|ps1|pl|r|jl|exs?|scala|zig|dart|hs|clj|groovy|gradle|sql)$`)
	reNumber      = regexp.MustCompile(`^[0-9.]+$`)
	reWrites      = regexp.MustCompile(`(?i)\b(insert|update|delete|create|alter|grant|revoke|copy|call|do|into|set|refresh|vacuum)\b|;\s*\S|\n\s*\S|\\[^dlztx]`)
)

func (c *prog) known() bool {
	name := c.name
	if !ordinaryTools[name] && name != "git" && name != "echo" && name != "printf" && far(c.args...) {
		return false
	}
	if c.unseen() {
		return false
	}
	switch {
	case name == "docker" || name == "podman" || name == "nerdctl" || strings.HasSuffix(name, "-compose"):
		for _, a := range c.plain {
			if a != "compose" && !reSource.MatchString(a) {
				return ownContainers[a]
			}
		}
		return false
	case does[name] != nil:
		return does[name][c.sub()] && !(name == "go" && (strings.Contains(c.line(), "@") || c.sub() == "run" && !c.toldKnown(c.plain[1:], false)))
	case ordinaryTools[name], fileTools[name], readWhole[name], shells[name], deletes[name], wraps[name] != nil:
		return true
	case name == "git":
		return safeGit[c.sub()] && (!farGit[c.sub()] || c.sub() == "remote" && len(c.plain) == 1)
	case webGets[name], databases[name]:
		return c.near
	case tasked[name]:
		return c.toldKnown(c.plain, strings.HasSuffix(name, "make"))
	case (name == "cargo" || name == "dotnet") && c.sub() == "run":
		return c.toldKnown(c.plain[1:], false)
	case manages[name] != nil || name == "pip" || name == "pip3":
		return packages[c.sub()] || gentle[c.sub()] || c.script_(c.sub()) || len(c.plain) == 0 && !strings.HasPrefix(name, "pip")
	case scripting[name]:
		return true // what it is told has been looked at in script
	case buildTool(name), c.own:
		return c.toldKnown(c.plain, false)
	}
	return false
}

// unseen: is it given something that is only known when the line runs?
func (c *prog) unseen() bool {
	args := c.args
	switch c.name {
	case "echo", "printf", "test", "[", "kill", "set", "read", "trap", "printenv":
		return false
	case "git":
		if c.sub() == "commit" || c.sub() == "tag" || c.sub() == "stash" {
			return false // a message
		}
	case "grep", "egrep", "fgrep", "rg", "ag", "sed", "awk", "gawk", "mawk", "jq", "yq":
		args = withoutPattern(c.name, args)
	}
	return !shells[c.name] && reUnseen.MatchString(strings.Join(args, " "))
}

// toldKnown: past the files it gets, is the first word one that tools use for ordinary work? With read, the target
// itself has been read.
func (c *prog) toldKnown(plain []string, read bool) bool {
	for _, a := range plain {
		switch {
		case gentle[a] || everyday[a]:
			return true
		case strings.Contains(a, "$"):
			return false
		case reNumber.MatchString(a), reSource.MatchString(a), looksPath(a), strings.HasPrefix(a, "./"), exists(resolve(a, c.cwd)):
		case read && strings.Contains(a, "="):
		case read:
			if text := c.taskText("Makefile", a); text == "" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// script_: is this one of the package manager's own names for a script or tool of the project?
func (c *prog) script_(name string) bool {
	return c.name != "npm" && (c.taskText("package.json", name) != "" || c.package_(name) || buildTool(name))
}

// far: does a word name another computer?
func far(list ...string) bool {
	for _, a := range list {
		if _, v, ok := strings.Cut(a, "="); ok && !strings.Contains(strings.SplitN(a, "=", 2)[0], "://") {
			a = v
		}
		if strings.Contains(a, "://") && !reLocal.MatchString(a) && !strings.HasPrefix(a, "file:") && !strings.HasPrefix(a, "sqlite:") {
			return true
		}
	}
	return false
}

// ownModule: a program or library of the project, called by its full name.
func (r *reading) ownModule(name string) bool {
	path := filepath.FromSlash(strings.ReplaceAll(name, ".", "/"))
	for _, p := range []string{path, path + ".py", filepath.Join("src", path), filepath.Join("src", path+".py")} {
		if exists(filepath.Join(r.cwd, p)) {
			return true
		}
	}
	return false
}
