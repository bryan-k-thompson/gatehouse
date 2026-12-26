package agent

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"gatehouse/internal/core"
)

// runMark is set in every agent's environment, and so in everything it starts. It is how the whole tree is
// found again, even parts that moved to another process group.
const runMark = "GATEHOUSE_RUN"

// proc is one agent program and everything it starts.
type proc struct {
	cmd  *exec.Cmd
	out  *os.File
	errs tail
	mark string
	tree tree

	inMu sync.Mutex
	in   io.WriteCloser

	exited   chan struct{} // the program itself has ended
	gone     chan struct{} // and so has everything it started
	killOnce sync.Once
}

func startProc(s core.AgentSpec, bin string, args []string, keep *regexp.Regexp) (*proc, error) {
	if ext := strings.ToLower(filepath.Ext(bin)); ext == ".cmd" || ext == ".bat" {
		for _, a := range args {
			if strings.ContainsAny(a, "\"&|<>^%!\r\n") {
				return nil, fmt.Errorf("cannot start %s: %q has characters Windows would misread", filepath.Base(bin), clip(a, 60))
			}
		}
	}
	p := &proc{exited: make(chan struct{}), gone: make(chan struct{})}
	env := append(cleanEnv(os.Environ(), keep, s.Hide), s.Env...)
	for _, kv := range s.Env {
		if v, ok := strings.CutPrefix(kv, runMark+"="); ok {
			p.mark = v
		}
	}
	if p.mark == "" {
		b := make([]byte, 12)
		rand.Read(b)
		p.mark = hex.EncodeToString(b)
		env = append(env, runMark+"="+p.mark)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	p.cmd = exec.Command(bin, args...)
	p.cmd.Dir, p.cmd.Env = s.Dir, env
	p.cmd.Stdout, p.cmd.Stderr = outW, errW
	p.in, err = p.cmd.StdinPipe()
	if err == nil {
		p.tree.prepare(p.cmd)
		err = p.cmd.Start()
	}
	outW.Close()
	errW.Close()
	if err != nil {
		outR.Close()
		errR.Close()
		return nil, err
	}
	p.tree.started(p.cmd)
	p.out = outR
	go func() { io.Copy(&p.errs, errR); errR.Close() }()
	go func() {
		p.cmd.Wait()
		close(p.exited)
		p.kill() // whatever it left running
		close(p.gone)
		// Anything still holding the pipe is beyond reach; do not wait for it forever.
		time.AfterFunc(3*time.Second, func() { outR.Close() })
	}()
	return p, nil
}

// lines calls f for each line the program prints, until it and everything it started has ended. A line that is too
// long to hold goes to long instead, in parts; the last one ends the line.
func (p *proc) lines(f, long func([]byte)) {
	r := bufio.NewReaderSize(p.out, pieceLimit)
	var line []byte
	parts := false
	for {
		b, err := r.ReadSlice('\n')
		if !parts {
			line = append(line, b...)
			b = line
			parts = len(line) > lineLimit
		}
		ended := err != bufio.ErrBufferFull
		switch {
		case len(b) == 0:
		case parts:
			long(b)
		case ended:
			f(line)
		}
		if parts || cap(line) > 1<<20 && ended {
			line = nil
		} else if ended {
			line = line[:0]
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		parts = false
		if err != nil {
			<-p.gone
			return
		}
	}
}

func (p *proc) send(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	p.inMu.Lock()
	defer p.inMu.Unlock()
	if p.in == nil {
		return ErrNotLive
	}
	if _, err = p.in.Write(append(b, '\n')); err != nil {
		return errors.Join(ErrNotLive, err)
	}
	return nil
}

func (p *proc) closeIn() {
	p.inMu.Lock()
	if p.in != nil {
		p.in.Close()
		p.in = nil
	}
	p.inMu.Unlock()
}

// wind down: let the program end by itself, then make it.
func (p *proc) closeWithin(d time.Duration) {
	go p.closeIn() // a full pipe must not hold up the stop
	select {
	case <-p.exited:
	case <-time.After(d):
	}
	p.kill()
}

func (p *proc) kill() { p.killOnce.Do(func() { p.tree.kill(p) }) }

// tail keeps the last few KB of what a program wrote to its error output.
type tail struct {
	mu sync.Mutex
	b  []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.b = append(t.b, p...); len(t.b) > 8<<10 {
		t.b = append([]byte(nil), t.b[len(t.b)-4<<10:]...)
	}
	return len(p), nil
}

var reAnsi = regexp.MustCompile("\x1b\\[[0-9;?]*[A-Za-z]")

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(reAnsi.ReplaceAllString(string(t.b), ""))
}

// findBin looks on PATH, then where installers put things: Gatehouse may have been started from a desktop or
// at boot, with a shorter PATH than the person's terminal.
func findBin(name string) string {
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	home, _ := os.UserHomeDir()
	dirs := []string{filepath.Join(home, ".local", "bin"), filepath.Join(home, "."+name, "bin"), "/opt/homebrew/bin", "/usr/local/bin", filepath.Join(home, ".npm-global", "bin"), filepath.Join(home, ".bun", "bin")}
	exts := []string{""}
	if runtime.GOOS == "windows" {
		dirs = append(dirs, filepath.Join(os.Getenv("APPDATA"), "npm"))
		exts = []string{".exe", ".cmd"}
	}
	for _, d := range dirs {
		for _, e := range exts {
			if p, err := exec.LookPath(filepath.Join(d, name+e)); err == nil {
				return p
			}
		}
	}
	return ""
}
