package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"gatehouse/internal/engine"
)

var errNoProject = errors.New("no project")

const (
	maxFirstFiles = 20000
	maxFirstBytes = 500 << 20
)

func git(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		return "", errors.New(strings.TrimSpace(errs.String() + " " + out.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

// needGit makes sure git is here, offering to install it.
func needGit(ctx context.Context, a asker) error {
	v, err := gitVersion(ctx)
	if err == nil {
		if v[0] < 2 || v[0] == 2 && v[1] < 20 {
			return fmt.Errorf("this computer has git %d.%d, which is too old. Gatehouse needs 2.20 or newer", v[0], v[1])
		}
		return nil
	}
	install := gitInstall()
	if install == nil {
		return errors.New("Gatehouse needs git, and it is not on this computer. Install it from https://git-scm.com and run gatehouse again")
	}
	line := ""
	for _, w := range install {
		if strings.Contains(w, " ") {
			w = "'" + w + "'"
		}
		line = strings.TrimSpace(line + " " + w)
	}
	fmt.Println("Gatehouse needs git, and it is not on this computer.")
	if !a.ok("Install it now with: " + line + " ?") {
		return errors.New("Install git with this, then run gatehouse again:\n  " + line)
	}
	cmd := exec.CommandContext(ctx, install[0], install[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return errors.New("installing git did not work. Install it yourself, then run gatehouse again:\n  " + line)
	}
	findNewGit()
	if _, err := gitVersion(ctx); err != nil {
		return errors.New("git is being installed. When that has finished, open a new terminal and run gatehouse again")
	}
	return nil
}

func gitVersion(ctx context.Context) (v [2]int, err error) {
	if runtime.GOOS == "darwin" {
		// Without Apple's tools, /usr/bin/git only pops up a window, so ask for them first.
		if p, _ := exec.LookPath("git"); p == "/usr/bin/git" && exec.CommandContext(ctx, "xcode-select", "-p").Run() != nil {
			return v, exec.ErrNotFound
		}
	}
	out, err := git(ctx, "", "--version")
	if err != nil {
		return v, err
	}
	f := strings.Fields(strings.TrimPrefix(out, "git version "))
	if len(f) == 0 {
		return v, errors.New("git did not say its version")
	}
	for i, p := range strings.SplitN(f[0], ".", 3) {
		if i < 2 {
			v[i], _ = strconv.Atoi(p)
		}
	}
	return v, nil
}

func gitInstall() []string {
	has := func(p string) bool { _, err := exec.LookPath(p); return err == nil }
	switch runtime.GOOS {
	case "darwin":
		return []string{"xcode-select", "--install"}
	case "windows":
		if has("winget") {
			return []string{"winget", "install", "--id", "Git.Git", "-e", "--source", "winget"}
		}
		return nil
	}
	var cmd []string
	switch {
	case has("apt-get"):
		cmd = []string{"sh", "-c", "apt-get update && apt-get install -y git"}
	case has("dnf"):
		cmd = []string{"dnf", "install", "-y", "git"}
	case has("yum"):
		cmd = []string{"yum", "install", "-y", "git"}
	case has("microdnf"):
		cmd = []string{"microdnf", "install", "-y", "git"}
	case has("tdnf"):
		cmd = []string{"tdnf", "install", "-y", "git"}
	case has("apk"):
		cmd = []string{"apk", "add", "git"}
	case has("pacman"):
		cmd = []string{"pacman", "-Sy", "--noconfirm", "git"}
	case has("zypper"):
		cmd = []string{"zypper", "--non-interactive", "install", "git"}
	case has("xbps-install"):
		cmd = []string{"xbps-install", "-Sy", "git"}
	default:
		return nil
	}
	if os.Geteuid() == 0 {
		return cmd
	}
	for _, up := range []string{"sudo", "doas"} {
		if has(up) {
			return append([]string{up}, cmd...)
		}
	}
	return nil
}

// findNewGit looks where the Windows installer puts git, because this terminal does not know yet.
func findNewGit() {
	if runtime.GOOS != "windows" {
		return
	}
	for _, v := range []string{"ProgramFiles", "LOCALAPPDATA"} {
		for _, sub := range []string{`Git\cmd`, `Programs\Git\cmd`} {
			dir := filepath.Join(os.Getenv(v), sub)
			if _, err := os.Stat(filepath.Join(dir, "git.exe")); err == nil {
				os.Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+dir)
				return
			}
		}
	}
}

// prepare turns a folder into one Gatehouse can work on, asking before it changes anything.
// errNoProject means: nothing is wrong, but this folder is not a project.
func prepare(ctx context.Context, a asker, path string, chosen bool) (string, error) {
	dir, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return "", fmt.Errorf("there is no folder %s", dir)
	}
	top, err := git(ctx, dir, "rev-parse", "--show-toplevel")
	switch {
	case err == nil && top != "":
		dir = filepath.FromSlash(top)
	case err == nil:
		return "", fmt.Errorf("%s has only git's own data, not the files. Use a normal copy of the project", dir)
	case strings.Contains(err.Error(), "dubious ownership"):
		return "", fmt.Errorf("the folder %s belongs to another user, so git will not touch it. If you trust it, run:\n  git config --global --add safe.directory %s", dir, dir)
	case strings.Contains(err.Error(), "not a git repository"):
		if why := notAProject(dir); why != "" {
			if chosen {
				return "", fmt.Errorf("%s is %s, not a project. Choose the folder of one project", dir, why)
			}
			return "", errNoProject
		}
		fmt.Printf("%s does not keep a history of changes yet (it is not a git project).\n", dir)
		if !a.ok("Start one here? Your files stay as they are.") {
			if chosen {
				return "", fmt.Errorf("Gatehouse needs a git project. In %s, run:\n  git init && git add -A && git commit -m \"First version\"", dir)
			}
			return "", errNoProject
		}
		if _, err := git(ctx, dir, "init"); err != nil {
			return "", fmt.Errorf("git could not start a project in %s: %w", dir, err)
		}
		if _, err := git(ctx, dir, "symbolic-ref", "HEAD", "refs/heads/main"); err != nil {
			return "", err
		}
		if err := firstCommit(ctx, dir); err != nil {
			return "", err
		}
	default:
		return "", fmt.Errorf("git could not read %s: %w", dir, err)
	}
	if _, err := git(ctx, dir, "rev-parse", "--verify", "-q", "HEAD"); err != nil {
		fmt.Printf("The project %s has no first commit yet, so there is nothing to work from.\n", filepath.Base(dir))
		if !a.ok("Make one now with the files that are here?") {
			return "", fmt.Errorf("Gatehouse needs a first commit. In %s, run:\n  git add -A && git commit -m \"First version\"", dir)
		}
		if err := firstCommit(ctx, dir); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// notAProject names folders that must never become one project by accident.
func notAProject(dir string) string {
	same := func(p string) bool {
		a, err1 := os.Stat(dir)
		b, err2 := os.Stat(p)
		return p != "" && err1 == nil && err2 == nil && os.SameFile(a, b)
	}
	home, _ := os.UserHomeDir()
	switch {
	case same(home):
		return "your home folder"
	case filepath.Dir(dir) == dir:
		return "the whole disk"
	case same(os.TempDir()):
		return "the folder for temporary files"
	}
	if inside, _ := filepath.Glob(filepath.Join(dir, "*", ".git")); len(inside) > 0 {
		return "a folder with other projects in it (" + filepath.Base(filepath.Dir(inside[0])) + ")"
	}
	for _, d := range []string{"Desktop", "Documents", "Downloads"} {
		if home != "" && same(filepath.Join(home, d)) {
			return "your " + d + " folder"
		}
	}
	return ""
}

func firstCommit(ctx context.Context, dir string) error {
	files, size := 0, int64(0)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if n := d.Name(); n == ".git" || n == "node_modules" || n == ".venv" || n == "venv" {
				return filepath.SkipDir
			}
			return nil
		}
		if i, err := d.Info(); err == nil {
			files, size = files+1, size+i.Size()
		}
		if files > maxFirstFiles || size > maxFirstBytes {
			return errors.New("too big")
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("%s has too many files for Gatehouse to choose what belongs in the first commit. Make it yourself with git, then run gatehouse again", dir)
	}
	// info/exclude is this copy's own ignore list: it changes no file of the project.
	exclude, err := git(ctx, dir, "rev-parse", "--git-path", "info/exclude")
	if err != nil {
		return err
	}
	if !filepath.IsAbs(exclude) {
		exclude = filepath.Join(dir, exclude)
	}
	if err := os.MkdirAll(filepath.Dir(exclude), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(exclude, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = f.WriteString("\n# Left out of the first commit by Gatehouse: private or easy to fetch again.\n" + strings.Join(engine.NeverCommit, "\n") + "\n")
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if _, err := git(ctx, dir, "add", "-A"); err != nil {
		return fmt.Errorf("git could not add the files: %w", err)
	}
	who := []string{}
	if n, _ := git(ctx, dir, "config", "user.name"); n == "" {
		n = accountName()
		who = append(who, "-c", "user.name="+n)
		fmt.Printf("Git does not know your name, so this commit says %q. To change that: git config --global user.name \"Your Name\"\n", n)
	}
	if e, _ := git(ctx, dir, "config", "user.email"); e == "" {
		who = append(who, "-c", "user.email="+strings.ReplaceAll(accountName(), " ", ".")+"@localhost")
	}
	args := append(who, "-c", "commit.gpgsign=false", "commit", "--no-verify", "--allow-empty", "-q", "-m", "First version")
	if _, err := git(ctx, dir, args...); err != nil {
		return fmt.Errorf("git could not make the first commit: %w", err)
	}
	n, _ := git(ctx, dir, "ls-files")
	count := 0
	if n != "" {
		count = strings.Count(n, "\n") + 1
	}
	fmt.Printf("Made the first commit, with %s.\n", plural(count, "file"))
	if left, _ := git(ctx, dir, "ls-files", "--others", "--ignored", "--exclude-from="+exclude, "--directory"); left != "" {
		list := strings.Split(left, "\n")
		list = slices.DeleteFunc(list, func(d string) bool { // git also names the folders that hold only such files
			return slices.ContainsFunc(list, func(f string) bool { return f != d && strings.HasPrefix(f, d) })
		})
		fmt.Printf("Left out (private, or easy to fetch again): %s\n", clean(short(strings.Join(list, ", "), 200)))
	}
	return nil
}

func accountName() string {
	if u, err := user.Current(); err == nil {
		if n := strings.Trim(strings.Split(u.Name, ",")[0], " <>"); n != "" {
			return n
		}
		if _, n, ok := strings.Cut(u.Username, `\`); ok {
			return n
		}
		if u.Username != "" {
			return u.Username
		}
	}
	return "me"
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.Itoa(n) + " " + word + "s"
}

func short(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
