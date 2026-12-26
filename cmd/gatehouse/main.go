// Command gatehouse is the whole product: the board, the runner and the terminal commands.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
)

// Set by the release build.
var (
	version   = "dev"
	commit    = ""
	downloads = "" // where new versions come from; see update.go
	signedBy  = "" // public key that signs releases
)

const usage = `Gatehouse: give coding agents jobs, see that the work is checked, approve it, and it is merged.

  gatehouse                    start here, inside your project's folder: opens the board in your browser
  gatehouse run "fix the bug"  do one job from start to merge without leaving the terminal
  gatehouse status             what is going on right now
  gatehouse doctor             find out what is missing on this computer, and how to fix it

  gatehouse join ADDRESS CODE  let a team's board use this computer
  gatehouse serve              run a board for a team (with it: backup, restore, reset-password)
  gatehouse import             bring over projects and history from another tool

  gatehouse version | update | uninstall

Add --help after any command to see its options.
`

func main() {
	args := os.Args[1:]
	name := "up"
	if len(args) > 0 && (!strings.HasPrefix(args[0], "-") || args[0] == "-h" || args[0] == "--help" || args[0] == "--version") {
		name, args = args[0], args[1:]
	}
	run := map[string]func(context.Context, []string) error{
		"up": up, "serve": serve, "join": join, "run": runJob, "status": status, "import": importFrom, "doctor": doctor,
		"version": showVersion, "--version": showVersion, "update": update, "uninstall": uninstall,
		"backup": backup, "restore": restore, "reset-password": resetPassword,
		"help": help, "-h": help, "--help": help,
	}[name]
	if run == nil {
		fmt.Fprintf(os.Stderr, "There is no command called %q.\n\n%s", clean(name), usage)
		os.Exit(2)
	}
	err := run(stopContext(), args)
	var code exitCode
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
	case errors.As(err, &code):
		os.Exit(int(code))
	default:
		fmt.Fprintln(os.Stderr, clean(err.Error()))
		os.Exit(1)
	}
}

// exitCode ends the program with that code and prints nothing more.
type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("exit %d", int(e)) }

// stopContext ends on the first Ctrl-C or closed terminal, so work is put away tidily. The second one stops at once.
func stopContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		<-sig
		cancel()
		<-sig
		os.Exit(130)
	}()
	return ctx
}

func help(context.Context, []string) error { fmt.Print(usage); return nil }

func showVersion(_ context.Context, args []string) error {
	fs := flags("version", "", "Shows which version this is.")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	fmt.Printf("gatehouse %s (%s/%s", version, runtime.GOOS, runtime.GOARCH)
	if c := builtFrom(); c != "" {
		fmt.Printf(", %s", c)
	}
	fmt.Println(")")
	return nil
}

func builtFrom() string {
	if commit != "" {
		return commit
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" && len(s.Value) >= 12 {
				return s.Value[:12]
			}
		}
	}
	return ""
}

func flags(name, params, about string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(os.Stdout)
	fs.Usage = func() {
		n := 0
		fs.VisitAll(func(*flag.Flag) { n++ })
		if n > 0 {
			params += " [options]"
		}
		fmt.Printf("gatehouse %s%s\n\n%s\n", name, params, about)
		if n > 0 {
			fmt.Println("\nOptions:")
			fs.VisitAll(func(f *flag.Flag) {
				kind, about := flag.UnquoteUsage(f)
				name := "--" + f.Name
				if kind != "" {
					name += " " + strings.ToUpper(kind)
				}
				fmt.Printf("  %-18s %s\n", name, about)
			})
		}
	}
	return fs
}

// parse accepts options before and after the other words.
func parse(fs *flag.FlagSet, args []string) (words []string, err error) {
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, exitCode(2) // the flag package has already said what was wrong
		}
		args = fs.Args()
		if len(args) == 0 {
			return words, nil
		}
		words, args = append(words, args[0]), args[1:]
	}
}

// clean removes everything a terminal would act on, so text from an agent or a project cannot redraw the screen,
// hide what it says or press keys.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n', r == '\t':
			return r
		case r < 0x20, r >= 0x7f && r < 0xa0, r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r == 0x200e, r == 0x200f:
			return -1
		}
		return r
	}, s)
}
