package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// The control socket lets a second `gatehouse` command talk to the one that is running. It hands out sign-ins, so it
// answers only processes that were not started by one of our agents. docs/security.md says what this does not stop.

const runMark = "GATEHOUSE_RUN=" // the engine sets this for everything it starts

type request struct {
	Op     string   `json:"op"` // open | status | import | join | reset
	Paths  []string `json:"paths,omitempty"`
	Source string   `json:"source,omitempty"`
	URL    string   `json:"url,omitempty"`
	Code   string   `json:"code,omitempty"`
	Org    string   `json:"org,omitempty"`
	Pass   []string `json:"pass,omitempty"` // names of environment variables for the checks
	Drop   []string `json:"drop,omitempty"`
	Named  bool     `json:"named,omitempty"` // the person named the paths, they are not just where they stood
}

type reply struct {
	Say    string          `json:"say,omitempty"` // print this line and keep listening
	Ask    string          `json:"ask,omitempty"` // ask the person, send back {"yes":bool}
	Err    string          `json:"err,omitempty"`
	Done   bool            `json:"done,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
}

type talk struct {
	r *bufio.Reader
	c net.Conn
}

func (t *talk) send(v any) error {
	b, err := json.Marshal(v)
	if err == nil {
		_, err = t.c.Write(append(b, '\n'))
	}
	return err
}

func (t *talk) read(v any) error {
	line, err := t.r.ReadSlice('\n')
	if err != nil {
		return err
	}
	return json.Unmarshal(line, v)
}

// socketPath is home/control.sock, unless that is longer than systems allow; then home/control.path says where it is.
func socketPath(home string) string {
	if b, err := os.ReadFile(filepath.Join(home, "control.path")); err == nil && len(b) > 0 {
		return string(b)
	}
	return filepath.Join(home, "control.sock")
}

func newSocketPath(home string) (string, error) {
	if p := filepath.Join(home, "control.sock"); len(p) < 100 {
		return p, nil
	}
	dir, err := os.MkdirTemp("", "gatehouse-")
	if err != nil {
		return "", err
	}
	p := filepath.Join(dir, "control.sock")
	return p, os.WriteFile(filepath.Join(home, "control.path"), []byte(p), 0o600)
}

// listenControl may only be called while holding the engine's lock: whatever socket is there is left over.
func listenControl(home string, handle func(ctx context.Context, q request, t *talk) (any, error)) (stop func(), err error) {
	old := socketPath(home)
	_ = os.Remove(old)
	if dir := filepath.Dir(old); strings.HasPrefix(filepath.Base(dir), "gatehouse-") && dir != filepath.Clean(home) {
		_ = os.Remove(dir) // made by newSocketPath before a crash; stays if anything else is in it
	}
	_ = os.Remove(filepath.Join(home, "control.path"))
	p, err := newSocketPath(home)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("unix", p)
	if err != nil {
		return nil, fmt.Errorf("Gatehouse could not open its own line in %s, so other gatehouse commands will not find it: %w", home, err)
	}
	_ = os.Chmod(p, 0o600)
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer c.Close()
				defer context.AfterFunc(ctx, func() { c.Close() })()
				t := &talk{bufio.NewReaderSize(c, 1<<20), c}
				agent := fromAgent(peerPID(c.(*net.UnixConn))) // before anything else, while the caller is surely still there
				var q request
				if t.read(&q) != nil {
					return
				}
				if agent {
					_ = t.send(reply{Err: "This command was started by an agent. Only a person may open the board or answer for one."})
					return
				}
				v, err := handle(ctx, q, t)
				if err != nil {
					_ = t.send(reply{Err: err.Error()})
					return
				}
				b, _ := json.Marshal(v)
				_ = t.send(reply{Done: true, Result: b})
			}()
		}
	}()
	return func() { ln.Close(); cancel(); wg.Wait() }, nil
}

// fromAgent says whether a process, or anything that started it, was started by this runner. Unknown counts as yes.
func fromAgent(pid int) bool {
	if pid <= 0 {
		return true
	}
	me := os.Getpid()
	if pid == me {
		return false
	}
	for range 64 {
		if pid == me || startedByRunner(pid) {
			return true
		}
		if pid = parentPID(pid); pid <= 1 {
			return false
		}
	}
	return true
}

// byAgent stops an agent from starting a board or jobs of its own, where nobody would see them.
func byAgent() error {
	if os.Getenv(strings.TrimSuffix(runMark, "=")) != "" {
		return errors.New("This command was started by an agent. Only a person may start Gatehouse or give it jobs.")
	}
	return nil
}

var errNotRunning = errors.New("Gatehouse is not running")

// ask sends one request to the running gatehouse.
func ask(home string, q request, a asker, out any) error {
	c, err := net.DialTimeout("unix", socketPath(home), 2*time.Second)
	if err != nil {
		return errNotRunning
	}
	defer c.Close()
	t := &talk{bufio.NewReaderSize(c, 4<<20), c}
	if err := t.send(q); err != nil {
		return err
	}
	for {
		var r reply
		if err := t.read(&r); err != nil {
			return errors.New("Gatehouse stopped before it answered. Start it again with: gatehouse")
		}
		switch {
		case r.Err != "":
			return errors.New(r.Err)
		case r.Say != "":
			fmt.Println(clean(r.Say))
		case r.Ask != "":
			if err := t.send(map[string]bool{"yes": a.ok(clean(r.Ask))}); err != nil {
				return err
			}
		case r.Done:
			if out == nil {
				return nil
			}
			return json.Unmarshal(r.Result, out)
		}
	}
}
