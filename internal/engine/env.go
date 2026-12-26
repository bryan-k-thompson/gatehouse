package engine

import (
	"context"
	"fmt"
	"os"
	"path"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"gatehouse/internal/agent"
	"gatehouse/internal/core"
)

// basicEnv is what builds need and nobody minds sharing. Upper and lower case count as the same.
var basicEnv = strings.Fields(`
	PATH HOME USER LOGNAME SHELL TERM COLORTERM TZ LANG LANGUAGE LC_* TMPDIR TEMP TMP
	XDG_CACHE_HOME XDG_CONFIG_HOME XDG_DATA_HOME XDG_STATE_HOME
	HTTP_PROXY HTTPS_PROXY ALL_PROXY NO_PROXY
	SSL_CERT_FILE SSL_CERT_DIR NODE_EXTRA_CA_CERTS REQUESTS_CA_BUNDLE CURL_CA_BUNDLE GIT_SSL_CAINFO PIP_CERT CARGO_HTTP_CAINFO
	JAVA_HOME MAVEN_HOME M2_HOME GRADLE_HOME GRADLE_USER_HOME ANDROID_HOME ANDROID_SDK_ROOT ANDROID_NDK_HOME SDKMAN_DIR
	GOPATH GOROOT GOBIN GOCACHE GOMODCACHE GOTOOLCHAIN CARGO_HOME RUSTUP_HOME RUSTUP_TOOLCHAIN
	NVM_DIR NVM_BIN FNM_DIR VOLTA_HOME PNPM_HOME BUN_INSTALL DENO_DIR DENO_INSTALL
	PYENV_ROOT VIRTUAL_ENV CONDA_PREFIX CONDA_EXE POETRY_HOME RBENV_ROOT GEM_HOME GEM_PATH ASDF_DIR ASDF_DATA_DIR MISE_DATA_DIR
	DOTNET_ROOT NIX_PATH NIX_PROFILES NIX_SSL_CERT_FILE LD_LIBRARY_PATH PKG_CONFIG_PATH
	SYSTEMROOT SYSTEMDRIVE WINDIR COMSPEC PATHEXT USERPROFILE USERNAME HOMEDRIVE HOMEPATH APPDATA LOCALAPPDATA PROGRAMDATA
	PROGRAMFILES PROGRAMFILES(X86) PROGRAMW6432 COMMONPROGRAMFILES COMMONPROGRAMFILES(X86) COMMONPROGRAMW6432
	OS NUMBER_OF_PROCESSORS PROCESSOR_*`)

// BasicEnvNames are the variables that checks get when Config.BasicEnv is set. A * stands for any ending.
func BasicEnvNames() []string { return slices.Clone(basicEnv) }

func isBasic(name string) bool {
	return slices.ContainsFunc(basicEnv, func(p string) bool { ok, _ := path.Match(p, strings.ToUpper(name)); return ok })
}

var (
	envName = regexp.MustCompile(`^[A-Za-z_]\w*$`)
	// These would point a check at Gatehouse itself or at another repository than its own copy.
	neverPass = regexp.MustCompile(`(?i)^(GATEHOUSE_\w*|GIT_(DIR|WORK_TREE|INDEX_FILE|COMMON_DIR|OBJECT_DIRECTORY|ALTERNATE_OBJECT_DIRECTORIES|NAMESPACE|CONFIG\w*))$`)
)

// PassEnv lets checks have these variables too, from the next check on. Only the names are kept.
func (e *Engine) PassEnv(names ...string) error {
	for _, n := range names {
		if !envName.MatchString(n) {
			return fmt.Errorf("%q is not the name of an environment variable. Give only the name, without a value.", n)
		}
		if neverPass.MatchString(n) {
			return fmt.Errorf("%s cannot be passed on: it would turn a check away from its own copy of the project.", n)
		}
	}
	return e.changePassed(func(now []string) []string { return append(now, names...) })
}

// DropEnv takes names back that PassEnv allowed.
func (e *Engine) DropEnv(names ...string) error {
	return e.changePassed(func(now []string) []string {
		return slices.DeleteFunc(now, func(n string) bool { return slices.ContainsFunc(names, func(d string) bool { return sameName(d, n) }) })
	})
}

// PassedEnv are the names that PassEnv allowed.
func (e *Engine) PassedEnv() []string { return strings.Fields(e.metaValue("pass_env")) }

func sameName(a, b string) bool {
	return a == b || runtime.GOOS == "windows" && strings.EqualFold(a, b)
}

func (e *Engine) changePassed(change func([]string) []string) error {
	e.passing.Lock()
	defer e.passing.Unlock()
	now := change(e.PassedEnv())
	slices.Sort(now)
	return e.setMeta("pass_env", strings.Join(slices.Compact(now), " "))
}

// checkEnv splits the environment into what a check gets and the names it does not get, and lists the values that
// must not be shown. A check comes from the repository, whose writers need not be the owner of these variables.
func (e *Engine) checkEnv(all []string) (env, held, secrets []string) {
	clean := map[string]bool{}
	for _, kv := range agent.CleanEnv(all) {
		clean[kv] = true
	}
	passed := e.PassedEnv()
	secrets = agent.SecretValues(all)
	for _, kv := range all {
		name, value, _ := strings.Cut(kv, "=")
		switch {
		case name == "" || neverPass.MatchString(name):
		case slices.ContainsFunc(passed, func(p string) bool { return sameName(p, name) }):
			env = append(env, kv)
			if len(value) >= 8 {
				secrets = append(secrets, value)
			}
		case clean[kv] && (!e.cfg.BasicEnv || isBasic(name)):
			env = append(env, kv)
		default:
			held = append(held, name)
		}
	}
	// The longest first, so that one value inside another does not leave the rest of it readable.
	slices.SortFunc(secrets, func(a, b string) int { return len(b) - len(a) })
	return env, held, secrets
}

// keptBack names what agents must not get: on a machine that serves a team, what checks do not get either.
func (e *Engine) keptBack() []string {
	all := os.Environ()
	var names []string
	if e.cfg.BasicEnv {
		_, names, _ = e.checkEnv(all)
	}
	for _, kv := range all {
		if name, _, _ := strings.Cut(kv, "="); neverPass.MatchString(name) {
			names = append(names, name)
		}
	}
	return names
}

// mentioned names those of the variables that the project's files speak of.
func (e *Engine) mentioned(ctx context.Context, p core.Project, commit string, names []string) string {
	args := []string{"grep", "-h", "-o", "-I", "-w", "-F"}
	for _, n := range names {
		if len(n) > 3 && envName.MatchString(n) {
			args = append(args, "-e", n)
		}
	}
	if !slices.Contains(args, "-e") {
		return ""
	}
	out, _ := e.git.run(ctx, p.Path, append(args, commit)...) // finding nothing is an error to git
	found := strings.Fields(out)
	slices.Sort(found)
	return oneLine(strings.Join(slices.Compact(found), ", "), 300)
}
