package agent

import (
	"net/url"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

var (
	reSecretName = regexp.MustCompile(`(?i)TOKEN|SECRET|PASSW|PASSPHRASE|PASS$|_PWD$|CREDENTIAL|KEY$|KEY_ID$|_PAT$|COOKIE|_AUTH(_|$)|AUTH_SOCK|CONNECTION_STRING`)
	reParentTool = regexp.MustCompile(`^(GATEHOUSE_|GIT_CONFIG|CLAUDECODE$|CLAUDE_|CODEX_|GEMINI_|GROK_)`)
	reProxy      = regexp.MustCompile(`(?i)_proxy$`)
)

// CleanEnv is env without Gatehouse's own settings, anything that looks like a password or key, and marks left by an
// agent that Gatehouse was started from. An ordinary build needs nothing of these.
func CleanEnv(env []string) []string { return cleanEnv(env, nil, nil) }

// SecretValues are the values in env that must not be shown: what CleanEnv drops for being a secret, and the
// password inside an address. Values under 8 characters are left out; replacing them would garble ordinary text.
func SecretValues(env []string) []string {
	var out []string
	add := func(v string) {
		if len(v) >= 8 {
			out = append(out, v)
		}
	}
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		if reSecretName.MatchString(name) {
			add(value)
		}
		if clear, written := addressPassword(value); written != "" {
			add(written)
			if clear != written {
				add(clear)
			}
		}
	}
	return out
}

// addressPassword finds the password in an address such as postgres://me:password@host, in clear and as written.
func addressPassword(value string) (clear, written string) {
	u, err := url.Parse(value)
	if err != nil || u.User == nil || u.Scheme == "" {
		return "", ""
	}
	clear, _ = u.User.Password()
	_, rest, _ := strings.Cut(value, "://")
	who, _, _ := strings.Cut(rest, "/")
	if i := strings.LastIndex(who, "@"); i >= 0 {
		_, written, _ = strings.Cut(who[:i], ":")
	}
	return clear, written
}

// cleanEnv also drops the names in hide, but keeps what a brand needs for its own sign-in.
func cleanEnv(env []string, keep *regexp.Regexp, hide []string) []string {
	var out []string
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		if keep != nil && keep.MatchString(name) {
			out = append(out, kv)
			continue
		}
		if slices.ContainsFunc(hide, func(h string) bool { return h == name || runtime.GOOS == "windows" && strings.EqualFold(h, name) }) {
			continue
		}
		if name == "" || reSecretName.MatchString(name) || reParentTool.MatchString(name) {
			continue
		}
		if _, password := addressPassword(value); password != "" && !reProxy.MatchString(name) {
			continue
		}
		out = append(out, kv)
	}
	return out
}
