package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"golang.org/x/term"
)

// tty is the person's own keyboard and screen. It is opened directly, so piping "yes" into the program answers nothing.
type tty struct {
	in  *os.File
	out *os.File
	r   *bufio.Reader
}

func openTTY() *tty {
	in, out, err := consoleFiles()
	if err != nil || !term.IsTerminal(int(in.Fd())) {
		return nil
	}
	return &tty{in, out, bufio.NewReader(in)}
}

// line asks and returns what was typed. Keys pressed before the question was shown are thrown away.
func (t *tty) line(question string) (string, bool) {
	flushInput(t.in)
	t.r.Reset(t.in)
	fmt.Fprint(t.out, question)
	s, err := t.r.ReadString('\n')
	return strings.TrimSpace(clean(s)), err == nil
}

func (t *tty) yes(question string) bool {
	s, ok := t.line(question + " [y/N] ")
	s = strings.ToLower(s)
	return ok && (s == "y" || s == "yes")
}

// asker answers the "shall I fix this?" questions: with the person when there is one, or yes to all with --yes.
type asker struct {
	t   *tty
	yes bool
}

func (a asker) ok(question string) bool {
	if a.yes {
		fmt.Println(question, "yes")
		return true
	}
	return a.t != nil && a.t.yes(question)
}
