package agent

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"gatehouse/internal/core"
)

var (
	reVersion = regexp.MustCompile(`\d+\.\d+[0-9A-Za-z.+-]*`)
	versions  sync.Map // program path and date -> version
)

// look answers Info for an installed tool. signedIn is asked only when the program is there.
func (b brand) look(ctx context.Context, signedIn func(ctx context.Context, bin string) bool) core.AgentInfo {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	in := core.AgentInfo{Name: b.name, Label: b.label}
	bin := findBin(b.bin)
	if bin == "" {
		in.Fix = b.installCmd()
		return in
	}
	in.Installed = true
	v := make(chan string, 1)
	go func() { v <- version(ctx, bin) }()
	if in.SignedIn = signedIn(ctx, bin); !in.SignedIn {
		in.Fix = b.login
	}
	in.Version = <-v
	return in
}

func version(ctx context.Context, bin string) string {
	real, err := filepath.EvalSymlinks(bin)
	if err != nil {
		real = bin
	}
	key := real
	if st, err := os.Stat(real); err == nil {
		key += st.ModTime().String()
	}
	if v, ok := versions.Load(key); ok {
		return v.(string)
	}
	// A program installed with npm says its version in a file next to it, which is faster than starting it.
	for dir, i := filepath.Dir(real), 0; i < 3; dir, i = filepath.Dir(dir), i+1 {
		var pkg struct {
			Version string         `json:"version"`
			Bin     map[string]any `json:"bin"`
		}
		if b, err := os.ReadFile(filepath.Join(dir, "package.json")); err == nil && json.Unmarshal(b, &pkg) == nil && pkg.Version != "" && pkg.Bin != nil {
			versions.Store(key, pkg.Version)
			return pkg.Version
		}
	}
	out, _ := quick(ctx, bin, nil, "--version")
	ver := reVersion.FindString(out)
	if ver != "" {
		versions.Store(key, ver)
	}
	return ver
}

// quick runs a short, free command and returns what it printed.
func quick(ctx context.Context, bin string, keep *regexp.Regexp, args ...string) (string, error) {
	c := exec.CommandContext(ctx, bin, args...)
	c.Env = cleanEnv(os.Environ(), keep, nil)
	c.WaitDelay = 200 * time.Millisecond
	b, err := c.CombinedOutput()
	return string(b), err
}

func homeFile(parts ...string) string {
	home, _ := os.UserHomeDir()
	return filepath.Join(append([]string{home}, parts...)...)
}

func hasFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Size() > 2
}
