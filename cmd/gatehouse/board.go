package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"gatehouse/internal/agent"
	"gatehouse/internal/billing"
	"gatehouse/internal/core"
	"gatehouse/internal/engine"
	"gatehouse/internal/hub"
	"gatehouse/web"
)

const usualPort = 4717

func up(ctx context.Context, args []string) error {
	fs := flags("up", " [FOLDER...]", "Opens your board in the browser. Each FOLDER (or the one you are in) is added as a project.\nIf Gatehouse is already running, this adds the project there and opens the board again.")
	port := fs.Int("port", 0, "use this port (default 4717, or the next free one)")
	noOpen := fs.Bool("no-open", false, "do not open the browser, only print the address")
	yes := fs.Bool("yes", false, "say yes to every offer to fix something")
	q := request{Op: "open"}
	envFlags(fs, &q)
	words, err := parse(fs, args)
	if err == nil {
		err = byAgent()
	}
	if err != nil {
		return err
	}
	home, err := homeFor("up")
	if err != nil {
		return err
	}
	a := asker{openTTY(), *yes}
	if err := needGit(ctx, a); err != nil {
		return err
	}
	folders, err := chooseFolders(ctx, a, words)
	if err != nil {
		return err
	}

	q.Paths = folders
	var o opened
	switch err := ask(home, q, a, &o); {
	case err == nil:
		o.print()
		fmt.Printf("Gatehouse is already running. Board: %s\n", o.URL)
		if !*noOpen {
			openBrowser(o.URL)
		}
		return nil
	case !errors.Is(err, errNotRunning):
		return err
	}

	b, err := startBoard(home, *port)
	if err != nil {
		return err
	}
	defer b.stop()
	if o, err = b.open(ctx, q); err != nil {
		return err
	}
	fmt.Println("Gatehouse", version)
	o.print()
	printAgents(ctx)
	fmt.Printf("\n  Board: %s\n", o.URL)
	opensSelf := !*noOpen && openBrowser(o.URL)
	if !opensSelf {
		fmt.Println("  Open that address in your browser. It signs you in once; run gatehouse again for a new one.")
		if os.Getenv("SSH_CONNECTION") != "" {
			fmt.Printf("  This is a remote computer. On your own one, first run: ssh -L %[1]d:127.0.0.1:%[1]d THIS-COMPUTER\n", b.port)
		}
	}
	fmt.Println("  Keep this window open. Ctrl-C stops Gatehouse; unfinished work carries on next time.")
	return b.wait(ctx)
}

// chooseFolders gets the named folders ready, or the current one when none is named.
func chooseFolders(ctx context.Context, a asker, words []string) ([]string, error) {
	chosen := len(words) > 0
	if !chosen {
		words = []string{"."}
	}
	var folders []string
	for _, w := range words {
		dir, err := prepare(ctx, a, w, chosen)
		if errors.Is(err, errNoProject) {
			fmt.Println("This folder is not a project, so none was added. To add one, run gatehouse inside its folder.")
			continue
		}
		if err != nil {
			return nil, err
		}
		folders = append(folders, dir)
	}
	return folders, nil
}

// opened is what `open` on the control socket answers.
type opened struct {
	URL      string   `json:"url"`
	Projects []string `json:"projects"`
	Problems []string `json:"problems"`
	Env      string   `json:"env,omitempty"` // what changed about the checks' environment
}

func (o opened) print() {
	for _, p := range o.Projects {
		fmt.Println("  Project:", clean(p))
	}
	for _, p := range o.Problems {
		fmt.Println("  Not added:", clean(p))
	}
	if o.Env != "" {
		fmt.Println("  " + clean(o.Env))
	}
}

func envFlags(fs *flag.FlagSet, q *request) {
	add := func(to *[]string) func(string) error {
		return func(name string) error { *to = append(*to, name); return nil }
	}
	fs.Func("pass-env", "let checks have the environment variable `NAME`, also when it looks private; remembered, and can be repeated", add(&q.Pass))
	fs.Func("no-pass-env", "take a `NAME` back", add(&q.Drop))
}

func changeEnv(e *engine.Engine, q request) (string, error) {
	if len(q.Pass)+len(q.Drop) == 0 {
		return "", nil
	}
	if err := errors.Join(e.DropEnv(q.Drop...), e.PassEnv(q.Pass...)); err != nil {
		return "", err
	}
	return passes(e.PassedEnv()), nil
}

func passes(names []string) string {
	if len(names) == 0 {
		return "No environment variables are passed to checks by name."
	}
	return "Passed to checks by name: " + strings.Join(names, ", ")
}

func addProjects(ctx context.Context, e *engine.Engine, folders []string) (o opened) {
	for _, f := range folders {
		p, err := e.AddProject(ctx, f)
		if err != nil {
			o.Problems = append(o.Problems, fmt.Sprintf("%s: %v", f, err))
			continue
		}
		line := fmt.Sprintf("%s (%s)", p.Name, p.Path)
		var names []string
		for _, c := range p.Checks {
			names = append(names, c.Name)
		}
		if len(names) > 0 {
			line += ", checks: " + strings.Join(names, ", ")
		} else {
			line += ", no checks found"
		}
		o.Projects = append(o.Projects, line)
	}
	return o
}

// ---- One person's board: hub and runner in one program, talking over HTTP like any other pair. ----

type board struct {
	home, url string
	port      int
	hub       *hub.Hub
	eng       *engine.Engine
	failed    chan error
	stop      func()
}

func startBoard(home string, port int) (b *board, err error) {
	var undo []func()
	stop := func() {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
		undo = nil
	}
	defer func() {
		if err != nil {
			stop()
		}
	}()

	log, closeLog := logTo(home)
	undo = append(undo, closeLog)
	b = &board{home: home, failed: make(chan error, 2), stop: stop}
	if b.eng, err = openEngine(home, false, log, nil); err != nil {
		return nil, err
	}
	undo = append(undo, func() { b.eng.Close() })
	ln, err := listen("127.0.0.1", port)
	if err != nil {
		return nil, err
	}
	b.port = ln.Addr().(*net.TCPAddr).Port
	b.url = fmt.Sprintf("http://127.0.0.1:%d", b.port)
	if b.hub, err = hub.Open(hub.Config{Dir: filepath.Join(home, "hub"), Mode: "local", URL: b.url, Web: web.FS,
		Billing: billing.New(billing.Config{}), Version: version, Log: log}); err != nil {
		ln.Close()
		return nil, err
	}
	undo = append(undo, serveOn(b.hub, ln, b.failed))

	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	undo = append(undo, func() { cancel(); running.Wait() })
	if _, joined := b.eng.Joined(); joined {
		b.eng.SetHubURL(b.url)
	} else {
		code, err := b.hub.LocalJoinCode(ctx)
		if err != nil {
			return nil, err
		}
		if err := b.eng.Join(ctx, b.url, code); err != nil {
			return nil, err
		}
	}
	running.Go(func() {
		if err := b.eng.Run(ctx); err != nil {
			b.failed <- err
		}
	})

	stopControl, err := listenControl(home, b.control)
	if err != nil {
		return nil, err
	}
	undo = append(undo, stopControl)
	return b, nil
}

func (b *board) open(ctx context.Context, q request) (opened, error) {
	env, err := changeEnv(b.eng, q)
	if err != nil {
		return opened{}, err
	}
	o := addProjects(ctx, b.eng, q.Paths)
	o.Env = env
	token, err := b.hub.LocalToken(ctx)
	o.URL = b.url + "/open?token=" + url.QueryEscape(token)
	return o, err
}

func (b *board) control(ctx context.Context, q request, t *talk) (any, error) {
	if q.Op == "open" {
		return b.open(ctx, q)
	}
	return engineControl(ctx, b.eng, b.url, q, t)
}

// wait returns when the person stops Gatehouse or a part of it cannot go on.
func (b *board) wait(ctx context.Context) error {
	select {
	case <-ctx.Done():
		fmt.Println("\nStopping. Unfinished work carries on the next time you run gatehouse.")
		return nil
	case err := <-b.failed:
		return err
	}
}

func engineControl(ctx context.Context, e *engine.Engine, hubURL string, q request, t *talk) (any, error) {
	switch q.Op {
	case "status":
		return snapshot(e, hubURL), nil
	case "import":
		path := ""
		if len(q.Paths) > 0 {
			path = q.Paths[0]
		}
		return nil, doImport(ctx, e, q.Source, path, func(s string) { _ = t.send(reply{Say: s}) }, func(s string) bool {
			var yes struct{ Yes bool }
			return t.send(reply{Ask: s}) == nil && t.read(&yes) == nil && yes.Yes
		})
	}
	return nil, fmt.Errorf("this Gatehouse is version %s and does not know %q. Restart it", version, q.Op)
}

// openEngine opens a home. For a team, other people decide what runs here, so checks get a basic environment only.
func openEngine(home string, team bool, log *slog.Logger, elsewhere func() []core.Project) (*engine.Engine, error) {
	name, _ := os.Hostname()
	all, err := root()
	if err != nil {
		return nil, err
	}
	e, err := engine.Open(engine.Config{Home: home, Root: all, BasicEnv: team, Name: name, Version: version, Agents: agent.All(), Log: log, Elsewhere: elsewhere})
	if errors.Is(err, engine.ErrLocked) {
		return nil, errors.New("Gatehouse is already running on this computer but does not answer. Close its window, or wait a few seconds, and try again")
	}
	return e, err
}

func serveOn(h *hub.Hub, ln net.Listener, failed chan<- error) (stop func()) {
	srv := h.Server()
	go func() {
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			failed <- fmt.Errorf("the board stopped: %w", err)
		}
	}()
	return func() {
		h.Close() // first, because it ends the long-lived streams
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if srv.Shutdown(ctx) != nil {
			srv.Close()
		}
	}
}

func listen(host string, port int) (net.Listener, error) {
	if port != 0 {
		ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
		if err != nil {
			return nil, fmt.Errorf("port %d cannot be used, probably because another program has it. Choose another with --port", port)
		}
		return ln, nil
	}
	for p := usualPort; p < usualPort+20; p++ {
		if ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(p))); err == nil {
			return ln, nil
		}
	}
	return net.Listen("tcp", net.JoinHostPort(host, "0"))
}

func logTo(home string) (*slog.Logger, func()) {
	p := filepath.Join(home, "gatehouse.log")
	if st, err := os.Stat(p); err == nil && st.Size() > 5<<20 {
		_ = os.Rename(p, p+".old")
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return slog.New(slog.DiscardHandler), func() {}
	}
	return slog.New(slog.NewTextHandler(f, nil)), func() { f.Close() }
}

// ---- A team's board ----

func serve(ctx context.Context, args []string) error {
	fs := flags("serve", "", "Runs a board for a team. People sign in with a browser; their computers connect with gatehouse join.\nIt never runs anyone's code. docs/self-host.md shows a full setup.")
	port := fs.Int("port", 0, "use this port (default 4717, or the next free one)")
	addr := fs.String("listen", "127.0.0.1", "network address to answer on; 0.0.0.0 for every network, HOST:PORT also works")
	public := fs.String("url", "", "the address people type, e.g. https://gatehouse.example.com")
	signup := fs.String("signup", "open", "who may make an account: open, or invite (only you, with the link it prints, and people you invite)")
	maxGB := fs.Int64("max-gb", 0, "how much one organisation may store, in GB (default 5)")
	proxy := fs.Bool("trust-proxy", false, "this runs behind your own web server, which sets X-Forwarded-For")
	fs.Bool("no-open", false, "accepted for symmetry with up; serve never opens a browser")
	words, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(words) > 0 {
		return fmt.Errorf("serve takes no folder: it never works on code. To add a computer that does, use gatehouse join")
	}
	if *signup != "open" && *signup != "invite" {
		return errors.New("--signup is either open or invite")
	}
	host := *addr
	if h, p, err := net.SplitHostPort(host); err == nil {
		n, err := strconv.Atoi(p)
		if err != nil || *port != 0 && *port != n {
			return errors.New("the port in --listen is not a number, or not the same as --port")
		}
		host, *port = h, n
	}
	host = strings.Trim(host, "[]")
	ip := net.ParseIP(host)
	private := ip.IsLoopback() || host == "localhost"
	if !private && *public == "" {
		return errors.New("say which address people will type in their browser, for example: --url https://gatehouse.example.com")
	}
	pay, err := billing.FromEnv(os.Getenv)
	if err != nil {
		return err
	}
	home, err := homeFor("serve")
	if err != nil {
		return err
	}
	if err := ask(home, request{Op: "status"}, asker{}, nil); !errors.Is(err, errNotRunning) {
		return errors.New("a board is already running from this folder. Stop it first, or set GATEHOUSE_HOME to another folder")
	}
	ln, err := listen(host, *port)
	if err != nil {
		return err
	}
	address := strings.TrimRight(*public, "/")
	if address == "" {
		address = "http://" + net.JoinHostPort(host, strconv.Itoa(ln.Addr().(*net.TCPAddr).Port))
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	h, err := hub.Open(hub.Config{Dir: filepath.Join(home, "hub"), Mode: "team", URL: address, OpenSignup: *signup == "open", TrustProxy: *proxy,
		Limits: hub.Limits{Bytes: *maxGB << 30}, Web: web.FS, Billing: pay, Version: version, Log: log})
	if err != nil {
		ln.Close()
		return err
	}
	failed := make(chan error, 1)
	defer serveOn(h, ln, failed)()
	stopControl, err := listenControl(home, func(ctx context.Context, q request, _ *talk) (any, error) {
		if q.Op != "reset" {
			return report{Hub: address}, nil
		}
		token, err := h.ResetPassword(ctx, q.Source)
		return opened{URL: address + "/reset?token=" + url.QueryEscape(token)}, err
	})
	if err != nil {
		return err
	}
	defer stopControl()

	fmt.Println("Board:", address)
	setup, err := h.SetupToken(ctx)
	if err != nil {
		return err
	}
	if setup != "" {
		fmt.Printf("Open this link to make the first account. It works once, and only this link can claim this board:\n  %s/setup?token=%s\n", address, url.QueryEscape(setup))
	}
	if strings.HasPrefix(address, "http://") && !private {
		fmt.Println("Warning: this address is http, so passwords can be read on the network. Put it behind https before real use.")
	}
	if pay.Enabled() {
		fmt.Println("Payments are ON: cards will be charged.")
		go func() {
			if err := pay.Verify(ctx); err != nil {
				log.Error("payments: " + err.Error())
			}
		}()
	}
	select {
	case <-ctx.Done():
		return nil
	case err := <-failed:
		return err
	}
}

// resetPassword only works where the board runs: whoever can open its folder could change the password anyway.
func resetPassword(_ context.Context, args []string) error {
	fs := flags("reset-password", " EMAIL", "For a team's board: makes a link with which this person sets a new password. Run it on the computer where\ngatehouse serve is running.")
	words, err := parse(fs, args)
	if err == nil {
		err = byAgent()
	}
	if err != nil {
		return err
	}
	if len(words) != 1 {
		return errors.New("say whose password: gatehouse reset-password EMAIL")
	}
	home, err := homeFor("serve")
	if err != nil {
		return err
	}
	var o opened
	if err := ask(home, request{Op: "reset", Source: words[0]}, asker{}, &o); errors.Is(err, errNotRunning) {
		return errors.New("the board is not running here. Start it with gatehouse serve, then run this in a second window")
	} else if err != nil {
		return err
	}
	fmt.Printf("Send this link to %s. It works once, for one hour, and replaces any earlier one:\n  %s\n", clean(words[0]), o.URL)
	fmt.Println("Using it signs out every browser of that person. Passkeys are not removed; look through them after signing in.")
	return nil
}

// ---- Shared by several commands ----

// agents asks every agent about itself at the same time, known brands first.
func agents(ctx context.Context) []core.AgentInfo {
	all := agent.All()
	names := []string{"claude", "codex", "gemini", "grok", "command", "demo"}
	out := make([]core.AgentInfo, len(names))
	var wg sync.WaitGroup
	for i, n := range names {
		wg.Go(func() { out[i] = all[n].Info(ctx) })
	}
	wg.Wait()
	return out
}

func usable(a core.AgentInfo) bool { return a.Installed && a.SignedIn }

func printAgents(ctx context.Context) {
	var ready, fix []string
	for _, a := range agents(ctx) {
		switch {
		case a.Name == "demo":
		case usable(a):
			ready = append(ready, a.Label)
		case a.Installed:
			fix = append(fix, fmt.Sprintf("%s is not signed in. Run: %s", a.Label, a.Fix))
		}
	}
	if len(ready) > 0 {
		fmt.Println("  Agents:", strings.Join(ready, ", "))
	}
	for _, f := range fix {
		fmt.Println("  " + f)
	}
	if len(ready) == 0 {
		fmt.Println("  No coding agent is ready yet. The built-in demo agent is, so you can try a first job right away.")
		if len(fix) == 0 {
			fmt.Println("  To see how to add a real one: gatehouse doctor")
		}
	}
}

func mustJSON(v any) string { b, _ := json.Marshal(v); return string(b) }
