package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"gatehouse/internal/disk"
)

// Where releases live, under the download address (the same shape as a GitHub "releases" page):
//
//	latest/download/version.txt
//	download/v1.2.3/gatehouse_1.2.3_linux_amd64.tar.gz, checksums.txt, checksums.txt.sig

func update(ctx context.Context, args []string) error {
	fs := flags("update", "", "Replaces this program with the newest version, after checking the download.")
	check := fs.Bool("check", false, "only say whether there is a newer version")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	base := downloads
	if u := os.Getenv("GATEHOUSE_DOWNLOAD_URL"); u != "" {
		base = u
	}
	if base == "" {
		return errors.New("this copy was built by hand, so it does not know where new versions come from. Update it the way you installed it")
	}
	base = strings.TrimRight(base, "/")
	b, err := fetch(ctx, base+"/latest/download/version.txt", 100)
	if err != nil {
		return err
	}
	latest := strings.TrimPrefix(strings.TrimSpace(string(b)), "v")
	if !newer(latest, version) {
		fmt.Printf("You have the newest version, %s.\n", version)
		return nil
	}
	fmt.Printf("Version %s is out; you have %s.\n", clean(latest), version)
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		return err
	}
	if with := installedBy(exe); with != "" {
		fmt.Println("Update it with:", with)
		return nil
	}
	if *check {
		fmt.Println("Update with: gatehouse update")
		return nil
	}

	name := fmt.Sprintf("gatehouse_%s_%s_%s.tar.gz", latest, runtime.GOOS, runtime.GOARCH)
	if runtime.GOOS == "windows" {
		name = strings.TrimSuffix(name, ".tar.gz") + ".zip"
	}
	dir := base + "/download/v" + latest + "/"
	sums, err := fetch(ctx, dir+"checksums.txt", 1<<20)
	if err != nil {
		return err
	}
	if signedBy != "" {
		sig, err := fetch(ctx, dir+"checksums.txt.sig", 1000)
		if err != nil {
			return err
		}
		if !signatureOK(signedBy, sums, sig) {
			return errors.New("the new version is not signed by the people who made this one, so it was not installed")
		}
	}
	archive, err := fetch(ctx, dir+name, 200<<20)
	if err != nil {
		return err
	}
	if sum := sha256.Sum256(archive); wantSum(sums, name) != hex.EncodeToString(sum[:]) {
		return errors.New("the download is damaged or was changed on the way, so it was not installed. Try again")
	}
	bin, err := unpack(archive, name)
	if err != nil {
		return err
	}
	if err := replace(ctx, exe, bin, latest); err != nil {
		return err
	}
	fmt.Printf("Now on version %s. If Gatehouse is running, stop it with Ctrl-C and start it again; its work carries on.\n", latest)
	return nil
}

func fetch(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Timeout: 10 * time.Minute}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not download the update. Check the internet connection: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("could not download the update: %s answered %s", url, resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = fmt.Errorf("%s is larger than it should be", url)
	}
	return b, err
}

func signatureOK(key string, text, sig []byte) bool {
	k, err1 := base64.StdEncoding.DecodeString(key)
	s, err2 := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sig)))
	return err1 == nil && err2 == nil && len(k) == ed25519.PublicKeySize && ed25519.Verify(k, text, s)
}

func wantSum(sums []byte, name string) string {
	for line := range strings.Lines(string(sums)) {
		if f := strings.Fields(line); len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			return strings.ToLower(f[0])
		}
	}
	return "missing"
}

// newer compares 1.2.3 with 1.2.4-rc1 style versions. A build without a number is older than any release.
func newer(a, b string) bool {
	split := func(v string) (n [3]int, pre string, ok bool) {
		v, pre, _ = strings.Cut(strings.TrimPrefix(v, "v"), "-")
		parts := strings.Split(v, ".")
		if len(parts) != 3 {
			return n, "", false
		}
		for i, p := range parts {
			var err error
			if n[i], err = strconv.Atoi(p); err != nil {
				return n, "", false
			}
		}
		return n, pre, true
	}
	x, xp, ok := split(a)
	if !ok {
		return false
	}
	y, yp, ok := split(b)
	if !ok {
		return true
	}
	for i := range x {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return yp != "" && (xp == "" || xp > yp)
}

func unpack(archive []byte, name string) ([]byte, error) {
	want := "gatehouse"
	if strings.HasSuffix(name, ".zip") {
		z, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
		if err != nil {
			return nil, err
		}
		f, err := z.Open(want + ".exe")
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return io.ReadAll(f)
	}
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	for t := tar.NewReader(gz); ; {
		h, err := t.Next()
		if err != nil {
			return nil, fmt.Errorf("the download does not hold the program: %w", err)
		}
		if h.Name == want {
			return io.ReadAll(t)
		}
	}
}

// replace swaps the program in one step, and only after the new one has shown it starts here.
func replace(ctx context.Context, exe string, bin []byte, want string) error {
	fresh := exe + ".new"
	if runtime.GOOS == "windows" {
		fresh = strings.TrimSuffix(exe, ".exe") + ".new.exe"
	}
	defer os.Remove(fresh)
	if err := disk.WriteFile(fresh, bin, 0o755); err != nil {
		return fmt.Errorf("could not write next to %s. Update it the way you installed it: %w", exe, err)
	}
	out, err := exec.CommandContext(ctx, fresh, "version").Output()
	if err != nil || !strings.HasPrefix(string(out), "gatehouse "+want+" ") {
		return errors.New("the new version does not start on this computer, so the old one was kept")
	}
	if runtime.GOOS == "windows" { // a running program can be renamed there, not replaced
		old := exe + ".old"
		_ = os.Remove(old)
		if err := os.Rename(exe, old); err != nil {
			return err
		}
		if err := os.Rename(fresh, exe); err != nil {
			return errors.Join(err, os.Rename(old, exe))
		}
		return nil
	}
	return errors.Join(os.Rename(fresh, exe), disk.SyncDir(filepath.Dir(exe)))
}

func installedBy(exe string) string {
	p := strings.ToLower(filepath.ToSlash(exe))
	switch {
	case strings.Contains(p, "/cellar/"):
		return "brew upgrade gatehouse"
	case strings.Contains(p, "/winget/"):
		return "winget upgrade gatehouse"
	}
	return ""
}

func uninstall(_ context.Context, args []string) error {
	fs := flags("uninstall", "", "Removes the program. Your projects are never touched. It asks before it deletes the history of tasks.")
	yes := fs.Bool("yes", false, "do not ask before removing the program; the history is kept")
	purge := fs.Bool("delete-history", false, "also delete the history and unfinished work, without asking")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	dir, err := root()
	if err != nil {
		return err
	}
	for _, h := range []string{dir, filepath.Join(dir, "up"), filepath.Join(dir, "join"), filepath.Join(dir, "serve")} {
		if err := ask(h, request{Op: "status"}, asker{}, nil); !errors.Is(err, errNotRunning) {
			return errors.New("Gatehouse is running. Stop it first with Ctrl-C in its window")
		}
	}
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		return err
	}
	a := asker{openTTY(), *yes}
	if with := installedBy(exe); with != "" {
		fmt.Println("Remove the program with:", strings.Replace(with, "upgrade", "uninstall", 1))
	} else {
		if !a.ok("Remove " + exe + "?") {
			return errors.New("nothing was removed")
		}
		if err := removeSelf(exe); err != nil {
			return fmt.Errorf("could not remove %s: %w", exe, err)
		}
		removePathLines()
		fmt.Println("Removed", exe)
	}
	if _, err := os.Stat(filepath.Join(dir, "first-use")); err != nil {
		return nil // never used, or not our folder: leave it alone
	}
	if *purge || a.t != nil && !*yes && a.t.yes("Also delete the history of all tasks and any unfinished work, in "+dir+"?") {
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
		fmt.Println("Deleted", dir)
		return nil
	}
	fmt.Println("Kept the history in", dir)
	return nil
}

const pathMark = "# added by the Gatehouse installer"

// removePathLines undoes what install.sh wrote. install.ps1 changes a Windows setting instead; see removeSelf there.
func removePathLines() {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	for _, name := range []string{".profile", ".bash_profile", ".bashrc", ".zshrc", ".zprofile", ".config/fish/config.fish"} {
		p := filepath.Join(home, name)
		b, err := os.ReadFile(p)
		if err != nil || !strings.Contains(string(b), pathMark) {
			continue
		}
		var keep strings.Builder
		for line := range strings.Lines(string(b)) {
			if !strings.Contains(line, pathMark) {
				keep.WriteString(line)
			}
		}
		if p, err = filepath.EvalSymlinks(p); err != nil {
			continue
		}
		if st, err := os.Stat(p); err == nil {
			_ = disk.WriteFile(p, []byte(keep.String()), st.Mode().Perm())
		}
	}
}
