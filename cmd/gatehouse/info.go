package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"text/tabwriter"
	"time"

	"gatehouse/internal/core"
	"gatehouse/internal/engine"
	"gatehouse/internal/importer"
)

// report is what `gatehouse status` shows.
type report struct {
	Running  bool       `json:"running"`
	Hub      string     `json:"hub,omitempty"`
	Team     string     `json:"team,omitempty"`
	Projects []string   `json:"projects"`
	Tasks    []taskLine `json:"tasks"`
	PassEnv  []string   `json:"pass_env,omitempty"` // environment variables its checks get by name
	Teams    []report   `json:"teams,omitempty"`    // what this computer does for others' boards
}

type taskLine struct {
	ID     string     `json:"id"`
	Title  string     `json:"title"`
	State  core.State `json:"state"`
	Reason string     `json:"reason,omitempty"`
}

func snapshot(e *engine.Engine, hub string) report {
	r := report{Running: true, Hub: hub, Projects: []string{}, Tasks: []taskLine{}, PassEnv: e.PassedEnv()}
	for _, p := range e.Projects() {
		r.Projects = append(r.Projects, fmt.Sprintf("%s (%s)", p.Name, p.Path))
	}
	for _, t := range e.Tasks() {
		r.Tasks = append(r.Tasks, taskLine{t.ID, t.Title, t.State, t.Reason})
	}
	return r
}

func finished(s core.State) bool { return s == core.Done || s == core.Found || s == core.Stopped }

// look gets the report from the running gatehouse, or from disk when none runs.
func look(home string) (report, error) {
	var r report
	err := ask(home, request{Op: "status"}, asker{}, &r)
	if !errors.Is(err, errNotRunning) {
		r.Running = true
		return r, err
	}
	if _, err := os.Stat(filepath.Join(home, "runner.db")); err != nil {
		return report{}, nil
	}
	log, closeLog := logTo(home)
	defer closeLog()
	e, err := openEngine(home, false, log, nil)
	if err != nil {
		return r, err
	}
	defer e.Close()
	r = snapshot(e, "")
	r.Running = false
	return r, nil
}

func status(ctx context.Context, args []string) error {
	fs := flags("status", "", "Shows what every task on this computer is doing.")
	asJSON := fs.Bool("json", false, "for scripts: print JSON")
	all := fs.Bool("all", false, "include finished tasks")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	home, err := homeFor("up")
	if err != nil {
		return err
	}
	r, err := look(home)
	if err != nil {
		return err
	}
	if r.Teams, err = teams(); err != nil {
		return err
	}
	if *asJSON {
		fmt.Println(mustJSON(r))
		return nil
	}
	switch {
	case r.Running:
		fmt.Println("Gatehouse is running at", r.Hub)
		r.print(*all)
	case len(r.Tasks) > 0 || len(r.Teams) == 0:
		fmt.Println("Gatehouse is not running. Start it with: gatehouse")
		r.print(*all)
	}
	for _, t := range r.Teams {
		if t.Running {
			fmt.Printf("Connected to %s at %s\n", clean(t.Team), t.Hub)
		} else {
			fmt.Printf("Not connected to %s at %s. To connect: gatehouse join\n", clean(t.Team), t.Hub)
		}
		t.print(*all)
	}
	return nil
}

func (r report) print(all bool) {
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	done, open := 0, 0
	for _, t := range r.Tasks {
		if finished(t.State) && !all {
			done++
			continue
		}
		open++
		line := map[core.State]string{core.Waiting: "waiting for you", core.Ready: "ready for you to approve"}[t.State]
		if line == "" {
			line = string(t.State)
		}
		if t.Reason != "" {
			line += ": " + short(strings.Join(strings.Fields(clean(t.Reason)), " "), 100)
		}
		fmt.Fprintf(w, "  %s\t%s\n", short(clean(t.Title), 50), line)
	}
	w.Flush()
	if open == 0 {
		fmt.Println("No open tasks.")
	}
	if done > 0 {
		fmt.Printf("%s finished. Show them with --all.\n", plural(done, "task"))
	}
}

func doctor(ctx context.Context, args []string) error {
	fs := flags("doctor", "", "Checks this computer and says how to fix what is missing. It changes nothing.")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	bad := false
	line := func(word, what, fix string) {
		fmt.Printf("%-7s  %s\n", word, clean(what))
		if fix != "" {
			fmt.Printf("         %s\n", clean(fix))
		}
	}
	say := func(ok bool, what, fix string) {
		if ok {
			line("ok", what, "")
		} else {
			line("missing", what, fix)
		}
	}
	fmt.Printf("Gatehouse %s on %s/%s\n\n", version, runtime.GOOS, runtime.GOARCH)

	if v, err := gitVersion(ctx); err != nil {
		bad = true
		say(false, "git", "Run gatehouse and it offers to install it, or get it from https://git-scm.com")
	} else if v[0] < 2 || v[0] == 2 && v[1] < 20 {
		bad = true
		say(false, fmt.Sprintf("git %d.%d is too old", v[0], v[1]), "Gatehouse needs 2.20 or newer")
	} else {
		say(true, fmt.Sprintf("git %d.%d", v[0], v[1]), "")
	}

	dir, err := root()
	if err == nil {
		err = os.MkdirAll(dir, 0o700)
	}
	if err == nil {
		var f *os.File
		if f, err = os.CreateTemp(dir, "doctor-"); err == nil {
			f.Close()
			err = os.Remove(f.Name())
		}
	}
	if err != nil {
		bad = true
		say(false, "a folder Gatehouse can write in: "+err.Error(), "Set GATEHOUSE_HOME to a folder you own")
	} else {
		say(true, "folder "+dir, "")
	}

	ready := 0
	for _, a := range agents(ctx) {
		what := strings.TrimSpace(a.Label + " " + a.Version)
		switch {
		case a.Name == "demo":
		case a.Name == "command":
			if a.Installed {
				say(true, "your own agent from GATEHOUSE_COMMAND_AGENT", "")
			}
		case usable(a):
			ready++
			say(true, what, "")
			if a.SandboxFix != "" {
				fmt.Println("         It works, but asks more often than it needs to. To let it work in a sandbox: " + a.SandboxFix)
			}
		case a.Installed:
			line("-", what+" is here but not signed in", "To sign in: "+a.Fix)
		default:
			line("-", what+" is not installed", "To add it: "+a.Fix)
		}
	}
	if exists(filepath.Join(dir, "first-use")) {
		if home, err := homeFor("up"); err == nil {
			if r, err := look(home); err == nil && len(r.PassEnv) > 0 {
				line("own", "your own board", passes(r.PassEnv))
			}
		}
	}
	joined, err := teams()
	if err != nil {
		line("-", "teams: "+err.Error(), "")
	}
	for _, t := range joined {
		line("team", t.Team+" at "+t.Hub, passes(t.PassEnv))
	}
	fmt.Println()
	switch {
	case bad:
		fmt.Println("Fix the first lines above, then run gatehouse again.")
		return exitCode(1)
	case ready == 0:
		fmt.Println("You can start now with the built-in demo agent. Add one of the agents above for real work; one is enough.")
	default:
		fmt.Println("All good. One agent is enough; add others only if you want them.")
	}
	return nil
}

func importFrom(ctx context.Context, args []string) error {
	fs := flags("import", " [SOURCE] [PATH]", "Copies projects and history from another tool. It only reads the other tool's files, shows what it found,\nand asks before it adds anything. Without a SOURCE it shows what is on this computer.")
	yes := fs.Bool("yes", false, "do not ask, just import")
	words, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(words) == 0 {
		found := importer.Detect(ctx)
		if len(found) == 0 {
			fmt.Println("Found nothing to import in the usual places. If you know where it is: gatehouse import SOURCE PATH")
			fmt.Println("\nSources:")
			for _, s := range importer.Sources() {
				fmt.Printf("  %-12s %s (%s)\n", s.Name, s.Label, s.Where)
			}
			return nil
		}
		fmt.Println("Found on this computer:")
		times := map[string]int{}
		for _, f := range found {
			times[f.Source.Name]++
		}
		for _, f := range found {
			fmt.Printf("  %s: %s %s\n    gatehouse import %s", f.Source.Label, clean(f.Path), clean(f.Note), f.Source.Name)
			if times[f.Source.Name] > 1 || f.Note != "" {
				fmt.Printf(" %q", f.Path)
			}
			fmt.Println()
		}
		return nil
	}
	home, err := homeFor("up")
	if err != nil {
		return err
	}
	a := asker{openTTY(), *yes}
	q := request{Op: "import", Source: words[0]}
	path := ""
	if len(words) > 1 {
		if path, err = filepath.Abs(words[1]); err != nil {
			return err
		}
		q.Paths = []string{path}
	}
	if err := ask(home, q, a, nil); !errors.Is(err, errNotRunning) {
		return err
	}
	log, closeLog := logTo(home)
	defer closeLog()
	e, err := openEngine(home, false, log, nil)
	if err != nil {
		return err
	}
	defer e.Close()
	return doImport(ctx, e, words[0], path, func(s string) { fmt.Println(clean(s)) }, a.ok)
}

// doImport runs wherever the engine is open: in this command, or inside the gatehouse that is running.
func doImport(ctx context.Context, sink importer.Sink, source, path string, say func(string), ok func(string) bool) error {
	say("Reading. This can take a few minutes for a long history.")
	plan, err := importer.Scan(ctx, source, path)
	if err != nil {
		return err
	}
	defer plan.Close()
	var b strings.Builder
	plan.Print(&b)
	say(strings.TrimRight(b.String(), "\n"))
	if !ok("Import this?") {
		say("Nothing was imported.")
		return nil
	}
	last := time.Now()
	r, err := importer.Apply(ctx, plan, sink, func(done, total int) {
		if time.Since(last) > 3*time.Second {
			last = time.Now()
			say(fmt.Sprintf("%d of %d", done, total))
		}
	})
	if err != nil {
		return err
	}
	b.Reset()
	r.Print(&b)
	say(strings.TrimRight(b.String(), "\n"))
	if !r.OK {
		return errors.New("some items did not arrive as they were. It is safe to run the import again")
	}
	return nil
}
