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
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	switch os.Getenv("CLI_TEST_HELPER") {
	case "server":
		controlHelper()
		return
	case "client":
		err := ask(os.Getenv("CLI_TEST_HOME"), request{Op: "open"}, asker{}, nil)
		fmt.Println("client:", err)
		return
	}
	os.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	os.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	os.Exit(m.Run())
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareNewFolder(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	write(t, dir+"/main.txt", "hello")
	write(t, dir+"/.env", "KEY=secret")
	write(t, dir+"/sub/node_modules/x/index.js", "x")
	if _, err := prepare(ctx, asker{}, dir, false); err != errNoProject {
		t.Fatal("nobody agreed, so nothing may happen:", err)
	}
	if _, err := os.Stat(dir + "/.git"); err == nil {
		t.Fatal("made a git project without a yes")
	}
	got, err := prepare(ctx, asker{yes: true}, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if !sameFolder(got, dir) {
		t.Fatal(got)
	}
	files, _ := git(ctx, dir, "ls-files")
	if files != "main.txt" {
		t.Fatalf("first commit holds %q", files)
	}
	if b, _ := git(ctx, dir, "symbolic-ref", "--short", "HEAD"); b != "main" {
		t.Fatal(b)
	}
	if n, _ := git(ctx, dir, "config", "user.name"); n != "" {
		t.Fatal("git settings were changed")
	}
	if _, err := prepare(ctx, asker{}, dir+"/sub", false); err != nil {
		t.Fatal("inside a ready project there is nothing to ask:", err)
	}
}

func TestPrepareNoCommitsAndEmpty(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	if _, err := git(ctx, dir, "init"); err != nil {
		t.Fatal(err)
	}
	if _, err := prepare(ctx, asker{}, dir, false); err == nil || !strings.Contains(err.Error(), "git commit") {
		t.Fatal(err)
	}
	if _, err := prepare(ctx, asker{yes: true}, dir, false); err != nil {
		t.Fatal(err)
	}
	if _, err := git(ctx, dir, "rev-parse", "HEAD"); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareRefusesWideFolders(t *testing.T) {
	ctx, home := context.Background(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.MkdirAll(home+"/code/one/.git", 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{home, home + "/code", os.TempDir()} {
		if _, err := prepare(ctx, asker{yes: true}, dir, true); err == nil || !strings.Contains(err.Error(), "not a project") {
			t.Errorf("%s: %v", dir, err)
		}
		if _, err := prepare(ctx, asker{yes: true}, dir, false); err != errNoProject {
			t.Errorf("%s: %v", dir, err)
		}
	}
}

func TestHomesStayApart(t *testing.T) {
	dir := t.TempDir() + "/state"
	t.Setenv("GATEHOUSE_HOME", dir)
	for _, c := range []struct{ use, want string }{{"up", dir}, {"serve", dir + "/serve"}, {"up", dir}} {
		if got, err := homeFor(c.use); err != nil || got != filepath.FromSlash(c.want) {
			t.Errorf("%s: %s %v", c.use, got, err)
		}
	}
	if st, _ := os.Stat(dir); runtime.GOOS != "windows" && st.Mode().Perm() != 0o700 {
		t.Error(st.Mode())
	}
}

// A power cut can take the mark, or what is in it. The board must still be found, not a new empty one made beside it.
func TestHomeFoundWithoutItsMark(t *testing.T) {
	for _, damage := range []func(string) error{os.Remove, func(p string) error { return os.Truncate(p, 0) }, func(p string) error { return os.WriteFile(p, []byte{0, 0}, 0o600) }} {
		for _, use := range []string{"up", "serve"} {
			dir := t.TempDir() + "/state"
			t.Setenv("GATEHOUSE_HOME", dir)
			home, err := homeFor(use)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(home+"/hub", 0o700); err != nil {
				t.Fatal(err)
			}
			files := []string{"/hub/control.db"}
			if use == "up" {
				files = append(files, "/runner.db")
			}
			for _, f := range files {
				if err := os.WriteFile(home+f, []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := damage(dir + "/first-use"); err != nil {
				t.Fatal(err)
			}
			other := map[string]string{"up": "serve", "serve": "up"}[use]
			if got, err := homeFor(other); err != nil || got != filepath.Join(home, other) {
				t.Errorf("%s took the folder of %s: %s %v", other, use, got, err)
			}
			if got, err := homeFor(use); err != nil || got != home {
				t.Errorf("%s: %s, not %s %v", use, got, home, err)
			}
		}
	}
}

func TestClean(t *testing.T) {
	if got := clean("a\x1b[2Jb\rc\u202ed\u009b1\ne\tf\x7f"); got != "a[2Jbcd1\ne\tf" {
		t.Fatalf("%q", got)
	}
}

func TestParseOptionsAnywhere(t *testing.T) {
	fs := flags("x", "", "")
	p := fs.Int("port", 0, "")
	words, err := parse(fs, []string{"a", "--port", "5", "b"})
	if err != nil || *p != 5 || strings.Join(words, ",") != "a,b" {
		t.Fatal(words, *p, err)
	}
}

// ---- Control socket ----

func controlHelper() {
	home := os.Getenv("CLI_TEST_HOME")
	becomeReaper()
	stop, err := listenControl(home, func(context.Context, request, *talk) (any, error) { return opened{URL: "secret"}, nil })
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	defer stop()
	self, _ := os.Executable()
	run := func(name string, args ...string) {
		c := exec.Command(name, args...)
		c.Env = []string{"CLI_TEST_HELPER=client", "CLI_TEST_HOME=" + home, "PATH=" + os.Getenv("PATH")}
		out, err := c.CombinedOutput()
		fmt.Printf("agent %s -> %s %v\n", filepath.Base(name), strings.TrimSpace(string(out)), err)
	}
	run(self)
	if runtime.GOOS == "linux" {
		// An agent that detaches: its parent is gone and it has its own session.
		f := home + "/out"
		run("sh", "-c", "(setsid '"+self+"' >'"+f+"' 2>&1 &) ; sleep 1; cat '"+f+"'")
	}
	fmt.Println("ready")
	_, _ = io.ReadAll(os.Stdin)
}

func TestControlRefusesAgents(t *testing.T) {
	home := t.TempDir()
	self, _ := os.Executable()
	c := exec.Command(self)
	c.Env = append(os.Environ(), "CLI_TEST_HELPER=server", "CLI_TEST_HOME="+home)
	in, _ := c.StdinPipe()
	out, _ := c.StdoutPipe()
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer c.Wait()
	defer in.Close()
	var said string
	buf := make([]byte, 4096)
	for !strings.Contains(said, "ready") {
		n, err := out.Read(buf)
		said += string(buf[:n])
		if err != nil {
			t.Fatal(said)
		}
	}
	for line := range strings.Lines(said) {
		if strings.HasPrefix(line, "agent") && !strings.Contains(line, "Only a person") {
			t.Errorf("an agent was let in: %s", line)
		}
	}
	var o opened
	if err := ask(home, request{Op: "open"}, asker{}, &o); err != nil || o.URL != "secret" {
		t.Fatalf("a person was refused: %v", err)
	}
	t.Setenv("GATEHOUSE_RUN", "x") // the engine's mark, as a grandchild that lost its parents still has
	cmd := exec.Command(self)
	cmd.Env = append(os.Environ(), "CLI_TEST_HELPER=client", "CLI_TEST_HOME="+home)
	if b, _ := cmd.CombinedOutput(); runtime.GOOS != "windows" && !strings.Contains(string(b), "Only a person") {
		t.Errorf("a marked process was let in: %s", b)
	}
}

func TestControlLongPath(t *testing.T) {
	home := filepath.Join(t.TempDir(), strings.Repeat("long", 30))
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	stop, err := listenControl(home, func(context.Context, request, *talk) (any, error) { return 1, nil })
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(filepath.Dir(socketPath(home)))
	defer stop()
	if err := ask(home, request{}, asker{}, nil); err != nil {
		t.Fatal(err)
	}

	// The next start after a crash clears what was left in the system's temporary folder.
	old := filepath.Dir(socketPath(home))
	stop()
	if _, err := os.Stat(old); err != nil {
		t.Fatal(err) // as after a crash
	}
	next, err := listenControl(home, func(context.Context, request, *talk) (any, error) { return 1, nil })
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(filepath.Dir(socketPath(home)))
	defer next()
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("%s is still there: %v", old, err)
	}
	if err := ask(home, request{}, asker{}, nil); err != nil {
		t.Fatal(err)
	}
}

// ---- Update ----

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"1.2.3", "1.2.2", true}, {"1.10.0", "1.9.9", true}, {"1.2.3", "1.2.3", false}, {"1.2.2", "1.2.3", false},
		{"1.2.3", "1.2.3-rc1", true}, {"1.2.3-rc1", "1.2.3", false}, {"1.0.0", "dev", true}, {"junk", "1.0.0", false}} {
		if newer(c.a, c.b) != c.want {
			t.Errorf("newer(%s, %s)", c.a, c.b)
		}
	}
}

func TestUpdateChecksBeforeReplacing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script as the program")
	}
	pub, key, _ := ed25519.GenerateKey(nil)
	name := fmt.Sprintf("gatehouse_9.9.9_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	pack := func(script string) []byte {
		var b bytes.Buffer
		gz := gzip.NewWriter(&b)
		w := tar.NewWriter(gz)
		_ = w.WriteHeader(&tar.Header{Name: "gatehouse", Mode: 0o755, Size: int64(len(script))})
		_, _ = w.Write([]byte(script))
		w.Close()
		gz.Close()
		return b.Bytes()
	}
	good := "#!/bin/sh\necho 'gatehouse 9.9.9 (test)'\n"
	files := map[string][]byte{}
	release := func(script string) {
		a := pack(script)
		sum := sha256.Sum256(a)
		sums := []byte(hex.EncodeToString(sum[:]) + "  " + name + "\n")
		files["/latest/download/version.txt"] = []byte("9.9.9\n")
		files["/download/v9.9.9/"+name] = a
		files["/download/v9.9.9/checksums.txt"] = sums
		files["/download/v9.9.9/checksums.txt.sig"] = []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(key, sums)))
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, ok := files[r.URL.Path]; ok {
			_, _ = w.Write(b)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	src := t.TempDir()
	exe := filepath.Join(src, "gatehouse")
	build := exec.Command("go", "build", "-o", exe, "-ldflags", "-X main.version=1.0.0 -X main.downloads="+srv.URL+" -X main.signedBy="+base64.StdEncoding.EncodeToString(pub), ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	run := func() string { out, _ := exec.Command(exe, "update").CombinedOutput(); return string(out) }
	still := func(why string) {
		t.Helper()
		if out := run(); !strings.Contains(out, why) {
			t.Errorf("want %q, got %s", why, out)
		}
		if out, _ := exec.Command(exe, "version").Output(); !strings.HasPrefix(string(out), "gatehouse 1.0.0") {
			t.Fatalf("the program was changed: %s", out)
		}
	}
	release(good)
	files["/download/v9.9.9/"+name] = pack("#!/bin/sh\necho evil\n")
	still("damaged or was changed")
	release(good)
	files["/download/v9.9.9/checksums.txt"] = append(files["/download/v9.9.9/checksums.txt"], '\n')
	still("not signed")
	release("#!/bin/sh\nexit 1\n")
	still("does not start")
	release(good)
	if out := run(); !strings.Contains(out, "Now on version 9.9.9") {
		t.Fatal(out)
	}
	if out, _ := exec.Command(exe, "version").Output(); string(out) != "gatehouse 9.9.9 (test)\n" {
		t.Fatal(string(out))
	}
}

func TestUnpackZip(t *testing.T) {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, _ := z.Create("gatehouse.exe")
	_, _ = w.Write([]byte("MZ"))
	z.Close()
	if got, err := unpack(b.Bytes(), "x.zip"); err != nil || string(got) != "MZ" {
		t.Fatal(got, err)
	}
}

func TestRemovePathLines(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	write(t, home+"/.profile", "one\n\nexport PATH=x "+pathMark+"\ntwo\n")
	removePathLines()
	if b, _ := os.ReadFile(home + "/.profile"); string(b) != "one\n\ntwo\n" {
		t.Fatalf("%q", b)
	}
}
