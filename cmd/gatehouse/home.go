package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"gatehouse/internal/disk"
)

// root is where Gatehouse keeps everything on this computer.
func root() (string, error) {
	if h := os.Getenv("GATEHOUSE_HOME"); h != "" {
		return filepath.Abs(h)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", errors.New("this account has no home folder. Set GATEHOUSE_HOME to a folder Gatehouse may use")
	}
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "gatehouse"), nil
	case "windows":
		if d := os.Getenv("LOCALAPPDATA"); d != "" {
			return filepath.Join(d, "gatehouse"), nil
		}
		return filepath.Join(home, "AppData", "Local", "gatehouse"), nil
	}
	if d := os.Getenv("XDG_STATE_HOME"); filepath.IsAbs(d) {
		return filepath.Join(d, "gatehouse"), nil
	}
	return filepath.Join(home, ".local", "state", "gatehouse"), nil
}

// homeFor keeps a personal board and a team's board apart. Whichever comes first has the folder itself; the other gets
// one inside it. What this computer does for teams is in join/, see teamDir.
func homeFor(use string) (string, error) {
	dir, err := root()
	if err != nil {
		return "", err
	}
	if err := disk.MakeDir(dir); err != nil {
		return "", fmt.Errorf("Gatehouse cannot make its folder %s: %w", dir, err)
	}
	first := filepath.Join(dir, "first-use")
	b, err := os.ReadFile(first)
	was := strings.TrimSpace(string(b))
	switch {
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return "", err
	case was == "up", was == "serve", was == "join":
	default: // a new folder, or a power cut took the mark: then what is in the folder tells whose it is
		if was = owner(dir); was == "" {
			was = use
		}
		mark := disk.WriteFile
		if err != nil {
			mark = disk.Create
		}
		if err := mark(first, []byte(was), 0o600); errors.Is(err, fs.ErrExist) {
			return homeFor(use) // another program was first
		} else if err != nil {
			return "", fmt.Errorf("Gatehouse cannot write in its folder %s: %w", dir, err)
		}
	}
	if was == use {
		return dir, nil
	}
	dir = filepath.Join(dir, use)
	return dir, disk.MakeDir(dir)
}

// owner tells what a folder without a readable mark was used for: only a personal board has both halves in one place.
func owner(dir string) string {
	switch {
	case exists(filepath.Join(dir, "runner.db")):
		return "up"
	case exists(filepath.Join(dir, "hub", "control.db")):
		return "serve"
	}
	return ""
}

// teamDir holds one home for each organisation this computer works for, named after its id. Nothing from one is ever
// stored beside, or sent to, another.
func teamDir() (string, error) {
	dir, err := root()
	if err != nil {
		return "", err
	}
	dir = filepath.Join(dir, "join")
	if err := disk.MakeDir(dir); err != nil {
		return "", fmt.Errorf("Gatehouse cannot make its folder %s: %w", dir, err)
	}
	return dir, nil
}

var goodID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)

func teamHomes(dir string) (homes []string) {
	found, _ := filepath.Glob(filepath.Join(dir, "*", "runner.db"))
	for _, f := range found {
		homes = append(homes, filepath.Dir(f))
	}
	return homes
}

// oldTeamHome finds the single home that the first versions had for whichever team came last.
func oldTeamHome(dir string) string {
	if exists(filepath.Join(dir, "runner.db")) {
		return dir
	}
	up := filepath.Dir(dir)
	if was, _ := os.ReadFile(filepath.Join(up, "first-use")); strings.TrimSpace(string(was)) == "join" && exists(filepath.Join(up, "runner.db")) {
		return up
	}
	return ""
}

// moveOldTeamHome puts it where it belongs now.
func moveOldTeamHome(old, dir, id string) error {
	to := filepath.Join(dir, id)
	if !goodID.MatchString(id) || exists(filepath.Join(to, "runner.db")) {
		return nil
	}
	list, err := os.ReadDir(old)
	if err != nil {
		return err
	}
	if err := disk.MakeDir(to); err != nil {
		return err
	}
	for _, f := range list {
		switch n := f.Name(); {
		case n == "runner.db", n == id, exists(filepath.Join(old, n, "runner.db")), n == "join", n == "up", n == "serve", n == "first-use":
		default:
			if err := os.Rename(filepath.Join(old, n), filepath.Join(to, n)); err != nil {
				return err
			}
		}
	}
	// Last, because this is what makes a folder a home: a move that was cut short goes on the next time.
	if err := os.Rename(filepath.Join(old, "runner.db"), filepath.Join(to, "runner.db")); err != nil {
		return err
	}
	if old != dir {
		return os.Remove(filepath.Join(old, "first-use"))
	}
	return nil
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }
