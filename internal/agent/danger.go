package agent

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// What "Danger" means. This is the one full definition; everything else in this package only carries it out.
//
// An act is Danger when it does one of these:
//
//  1. It deletes, writes or reads outside the task's own copy. Three places are excepted: installed programs,
//     libraries and their documentation may be read; the temporary folder may be written to and read; and something in the temporary folder
//     may be deleted when this task or this same command line made it.
//  2. It reads, prints, copies or commits a file that looks like it holds secrets (.env, private keys, credential
//     files), or prints environment variables, even inside the copy. So does a tool that shows them: a password
//     manager, a look inside a container, the outputs and state of an infrastructure tool. Such an act never runs
//     without a person's yes.
//  3. It changes something elsewhere or sends something away: push, publish, deploy, upload, log in, or any command
//     to a remote service that does more than look.
//  4. It destroys data that git does not hold: a volume of a local container, a project tool, script or target named reset,
//     drop, flush, wipe, nuke, destroy or tear down, or the same in SQL. A database, container or environment that is plainly for tests is excepted.
//  5. It changes this computer: a global or system-wide install, services, settings of git or of an agent, programs
//     the task did not start.
//  6. It empties the whole copy, or breaks what git needs to bring things back.
//  7. It hides what it does: runs text that was downloaded, decoded or put together while running, runs a package
//     nobody named before, or cannot be read by the rules here.
//
// All else is ordinary: work inside the copy, which is a git repository of its own (so branch, stash, fetch, rebase,
// reset and clean are ordinary too), building and testing, installing what the project needs, looking at remote
// services, downloading into the copy, dry runs where the tool honours them, and local containers.
//
// Crying wolf would teach people to click through, so a rule must name one of the seven. When it is not clear
// whether one of them applies, it does.

func (g *gate) danger(a act) bool {
	if a.leaves || a.cwd != "" && !g.inside(resolve(a.cwd, g.dir)) {
		return true
	}
	paths := g.resolved(a)
	switch a.kind {
	case "command":
		if len(a.command) > detailLimit { // nobody can read it before saying yes
			return true
		}
		return g.dangerousCommand(a.command, a.cwd)
	case "edit":
		for _, p := range paths {
			if !g.inside(p) && !g.temporary(p) || g.controls(p) {
				return true
			}
		}
		return len(paths) == 0
	case "read":
		for _, p := range paths {
			if !g.inside(p) && !g.temporary(p) && !reSystem.MatchString(filepath.ToSlash(p)) || looksSecret(p) {
				return true
			}
		}
		return false
	}
	return true
}

// ---- Places ----

var (
	// Files that can make git or an agent run something later.
	reControl = regexp.MustCompile(`(?i)/(\.git|\.claude|\.codex|\.gemini|\.grok)(/|$)|/(\.mcp\.json|\.envrc|\.gitmodules)$`)
	// Installed programs, libraries and documentation, which hold nothing private. Settings that lie among them do.
	reSystem  = regexp.MustCompile(`(?i)^(/(usr/(local/)?)?(s?bin|lib\w*|include|share|src|libexec)(/|$)|/usr/local/(go|cellar|opt)/|/opt/(homebrew|hostedtoolcache|local)/(.*/)?(s?bin|lib\w*|include|share|src|cellar|x64)/|/nix/store/|/System/Library/|/Library/Developer/|/etc/(os-release|debian_version|lsb-release)$|/proc/(cpuinfo|meminfo|version|loadavg|uptime)$|/dev/(null|zero|u?random)$|[a-z]:/Program Files)`)
	reProgram = regexp.MustCompile(`^/opt/.*bin/`)
)

func (g *gate) controls(p string) bool {
	rel, err := filepath.Rel(g.dir, p)
	return err == nil && reControl.MatchString("/"+filepath.ToSlash(rel))
}

// temporary is true for a place in the computer's temporary folder. When the copy itself lives there, its
// surroundings do not count.
func (g *gate) temporary(p string) bool {
	for _, root := range []string{os.TempDir(), "/tmp", "/var/tmp", "/private/tmp"} {
		root = resolve(root, "")
		rel, err := filepath.Rel(root, p)
		if err != nil || !within(p, root) {
			continue
		}
		if rel == "." {
			return true // the folder itself; see erasing for taking it away
		}
		first, _, _ := strings.Cut(rel, string(filepath.Separator))
		return !within(g.dir, filepath.Join(root, first))
	}
	return false
}

// ownTemp is true for something in the temporary folder that this task made earlier.
func (g *gate) ownTemp(p string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for m := range g.made {
		if within(p, m) {
			return true
		}
	}
	return false
}

// ran notes what an act that was let through makes in the temporary folder, so that the task may delete it later.
func (g *gate) ran(a act) {
	made := map[string]bool{}
	if a.kind == "command" && len(a.command) <= detailLimit {
		r := newReading(g, a.cwd)
		func() {
			defer func() { recover() }()
			r.line(a.command)
		}()
		made = r.files.made
	} else if a.kind == "edit" {
		for _, p := range g.resolved(a) {
			if g.temporary(p) && !exists(p) {
				made[p] = true
			}
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for p := range made {
		g.made[p] = true
	}
}

// ---- Secrets ----

var (
	reSecretFile = regexp.MustCompile(`(?i)^(` +
		`\.env(\..+)?|.+\.env|\.envrc|` +
		`id_(rsa|dsa|ecdsa|ed25519)[^.]*|.+\.(pem|key|p12|pfx|p8|jks|keystore|ppk|kdbx|tfstate|tfvars|htpasswd)|` +
		`\.(netrc|npmrc|pypirc|git-credentials|htpasswd|pgpass|my\.cnf|dockercfg|s3cfg|boto|vault-token)|_netrc|kubeconfig|` +
		`credentials|(.*[._-])?(credentials?|secrets?|passwords?|passwd|service[-_]?account|client[-_]secret|token|adminsdk|key[-_]?file|root[-_]?key|(access|auth|refresh|bearer)[-_]?tokens?|(api|access|account|private|secret|signing|deploy|encryption|master|gcp|gcloud|google|aws|azure|firebase|sa|ssh|service)[-_]?keys?)([._-].*)?(\.(json|ya?ml|toml|ini|cfg|conf|properties|xml|txt|csv|enc|exs|env|key|b64|gpg|asc|age))|` +
		`(access|auth|refresh|bearer|api|private|ssh|deploy)[-_]?(tokens?|keys?)|\.?vault[-_]?pass(word)?(\.txt)?|.+\.(ovpn|keytab|agekey|kdb|jwks?|asc|gpg|rdp)|` +
		// Settings of tools that keep a password or token in them.
		`(\.?pip\.conf|\.yarnrc\.yml|nuget\.config|auth\.json|\.?terraformrc|terraform\.rc|wp-config\.php|database\.yml|local\.settings\.json|my\.cnf|\.mylogin\.cnf|pgpass\.conf|\.(wget|curl|sentrycli|mongo|mongosh|gem|boto|nuget)rc|sentry\.properties|\.?rclone\.conf|\.dev\.vars|\.flaskenv|hosts\.yml|\.(bash|zsh|psql|mysql|python|node_repl)_history|azureprofile\.json|accesstokens\.json|msal_token_cache.*)|` +
		`\.secrets?|secrets?|passwd|shadow)$`)
	reNoSecret  = regexp.MustCompile(`(?i)(example|sample|template|\.dist|defaults?|schema|\.d\.ts|\.pub|[-_.]lock\..*)$|^(.*[-_.])?(ca|cert|certs|chain|fullchain|public|pub)\.pem$|^\.env\.(ts|js|py|go|rb|rs|md)$|^design[-_.]?tokens?|^\.(key|pem)$`)
	reSecretDir = regexp.MustCompile(`(?i)/(\.ssh|\.aws|\.gnupg|\.azure|\.kube|\.docker|gcloud|\.m2/settings[^/]*)/|/\.docker/config\.json$|/\.m2/settings.*\.xml$|/config/master\.key$|/\.?secrets?/[^/]+\.(json|ya?ml|toml|ini|env|txt|conf|enc|properties)$|/run/secrets/|/etc/shadow|/proc/[^/]+/environ$`)
	reSourceDir = regexp.MustCompile(`(?i)(^|/)(src|internal|pkg|lib|app|apps|packages|components|modules|services|cmd)/(.*/)?secrets?$`)
	reSecretURL = regexp.MustCompile(`(DATABASE|DB|REDIS|MONGO\w*|AMQP|SENTRY)_(URL|URI|DSN)$`)
	rePieces    = regexp.MustCompile(`[=,:@;]`)
	reTestPlace = regexp.MustCompile(`(?i)/(tests?|testdata|fixtures?|examples?|specs?|__tests__|mocks?|node_modules|vendor|\.venv|venv)/`)
)

// looksSecret judges by name alone: what is inside is exactly what must not be read to find out.
func looksSecret(p string) bool {
	p = filepath.ToSlash(p)
	base := p[strings.LastIndex(p, "/")+1:]
	if base == "" || reNoSecret.MatchString(base) || reSourceDir.MatchString(p) {
		return false
	}
	return reSecretFile.MatchString(base) || reSecretDir.MatchString("/"+strings.TrimPrefix(p, "/"))
}

// secretsIn lists files of the copy that look secret, for searches that go through a whole folder. Test material
// is left out: keys made for tests are everywhere and open to all.
func (g *gate) secretsIn(dir string) (found []string) {
	left := 20000
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if left--; left < 0 || err != nil {
			return filepath.SkipDir
		}
		slashed := filepath.ToSlash(strings.TrimPrefix(p, g.dir))
		if d.IsDir() {
			if d.Name() == ".git" || reTestPlace.MatchString(slashed+"/") {
				return filepath.SkipDir
			}
			return nil
		}
		if looksSecret(slashed) {
			found = append(found, p)
		}
		return nil
	})
	return found
}
