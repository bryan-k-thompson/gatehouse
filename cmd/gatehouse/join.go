package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"gatehouse/internal/core"
	"gatehouse/internal/disk"
	"gatehouse/internal/engine"
)

// station is this computer working for teams: one engine with its own home for each organisation, in one program.
type station struct {
	ctx     context.Context
	dir     string
	mu      sync.Mutex
	members []*member
	failed  chan error
	idle    chan struct{} // an organisation removed this computer
	wg      sync.WaitGroup
}

type member struct {
	*engine.Engine
	home     string
	closeLog func()
	running  bool
}

func (m *member) name() string {
	if n := m.Org().Name; n != "" {
		return clean(n)
	}
	at, _ := m.Joined()
	return at
}

func join(ctx context.Context, args []string) error {
	fs := flags("join", " [ADDRESS CODE] [FOLDER...]", "Lets a team's board give jobs to agents on this computer. The board shows the ADDRESS and CODE.\nEach FOLDER (or the one you are in) is added as a project. You can join several teams; none of them sees the\nothers' projects or jobs. Without an address, it carries on with every team you joined.")
	plain := fs.Bool("allow-http", false, "connect although the address is http: others on the network could then give this computer jobs")
	org := fs.String("org", "", "with several teams: the one that gets the FOLDER or --pass-env")
	yes := fs.Bool("yes", false, "say yes to every offer to fix something")
	q := request{Op: "join"}
	envFlags(fs, &q)
	words, err := parse(fs, args)
	if err == nil {
		err = byAgent()
	}
	if err != nil {
		return err
	}
	q.Org = *org
	if len(words) > 0 && (strings.HasPrefix(words[0], "http://") || strings.HasPrefix(words[0], "https://")) {
		if len(words) < 2 {
			return errors.New("the code is missing. Use: gatehouse join ADDRESS CODE. The board shows both under Machines")
		}
		q.URL, q.Code, words = strings.TrimRight(words[0], "/"), words[1], words[2:]
		u, err := url.Parse(q.URL)
		if err != nil || u.Host == "" {
			return fmt.Errorf("%q is not a web address", q.URL)
		}
		if u.Scheme == "http" && !*plain && u.Hostname() != "localhost" && !net.ParseIP(u.Hostname()).IsLoopback() {
			return errors.New("that address is http, so others on the network could read it and give this computer jobs. Use https, or add --allow-http if you are sure")
		}
	}
	q.Named = len(words) > 0
	a := asker{openTTY(), *yes}
	if err := needGit(ctx, a); err != nil {
		return err
	}
	if q.Paths, err = chooseFolders(ctx, a, words); err != nil {
		return err
	}
	dir, err := teamDir()
	if err != nil {
		return err
	}
	var o opened
	switch err := ask(dir, q, a, &o); {
	case err == nil:
		fmt.Println(o.URL)
		o.print()
		fmt.Println("  The gatehouse join that is already open does the work; this window is free.")
		return nil
	case !errors.Is(err, errNotRunning):
		return err
	}

	s := &station{ctx: ctx, dir: dir, failed: make(chan error, 1), idle: make(chan struct{}, 1)}
	defer s.close()
	if err := s.openAll(); err != nil {
		return err
	}
	stopControl, err := listenControl(dir, s.control)
	if err != nil {
		return err
	}
	defer stopControl()
	if len(s.members) == 0 && q.URL == "" {
		return errors.New("this computer is not connected to a team yet. Use: gatehouse join ADDRESS CODE. The board shows both under Machines")
	}
	if o, err = s.join(ctx, q); err != nil { // before the others run, so that one who removed this computer can be joined again
		return err
	}
	s.mu.Lock()
	all := slices.Clone(s.members)
	s.mu.Unlock()
	for _, m := range all {
		s.run(m)
	}
	for _, m := range all {
		s.greet(m)
	}
	if !s.busy() && ctx.Err() == nil {
		return errNoTeam
	}
	o.print()
	printAgents(ctx)
	fmt.Println("  Keep this window open. Ctrl-C disconnects; gatehouse join connects again and carries on.")
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-s.idle:
			if !s.busy() {
				return errNoTeam
			}
		case err := <-s.failed:
			return err
		}
	}
}

var errNoTeam = errors.New("this computer is not connected to any team now")

func (s *station) busy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.members, func(m *member) bool { return m.running })
}

// openAll opens the home of every organisation joined before.
func (s *station) openAll() error {
	if old := oldTeamHome(s.dir); old != "" {
		m, err := s.open(old)
		if err != nil {
			return err
		}
		if id := m.Org().ID; id == "" { // it has not heard yet which organisation this is; next time
			s.members = append(s.members, m)
		} else {
			m.close()
			if err := moveOldTeamHome(old, s.dir, id); err != nil {
				return err
			}
		}
	}
	for _, home := range teamHomes(s.dir) {
		m, err := s.open(home)
		if err != nil {
			return err
		}
		if _, ok := m.Joined(); !ok {
			m.close() // joining was cut short
			continue
		}
		s.members = append(s.members, m)
	}
	return nil
}

func (s *station) open(home string) (*member, error) {
	if err := disk.MakeDir(home); err != nil {
		return nil, err
	}
	log, closeLog := logTo(home)
	e, err := openEngine(home, true, log, func() []core.Project { return s.elsewhere(home) })
	if err != nil {
		closeLog()
		return nil, err
	}
	return &member{Engine: e, home: home, closeLog: closeLog}, nil
}

// elsewhere lists the projects of every other team, so that no team can add a folder that is in use for another.
func (s *station) elsewhere(home string) (list []core.Project) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.members {
		if m.home != home {
			list = append(list, m.Projects()...)
		}
	}
	return list
}

func (m *member) close() { m.Close(); m.closeLog() }

func (s *station) close() {
	s.wg.Wait()
	for _, m := range s.members {
		m.close()
	}
}

// run keeps one organisation's engine going until this ends or the organisation removes this computer.
func (s *station) run(m *member) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m.running {
		return
	}
	m.running = true
	s.wg.Go(func() {
		err := m.Run(s.ctx)
		s.mu.Lock()
		m.running = false
		s.mu.Unlock()
		switch {
		case errors.Is(err, engine.ErrRemoved):
			at, _ := m.Joined()
			fmt.Printf("This computer is no longer connected to %s: it was removed on the board. Its jobs and their history are kept here.\n"+
				"  To come back: on the board, open Machines, press Add a machine, and run the line it shows. It starts with: gatehouse join %s\n", m.name(), at)
			select {
			case s.idle <- struct{}{}:
			default:
			}
		case err != nil:
			select {
			case s.failed <- err:
			default:
			}
		}
	})
}

// greet says Connected only once that is true.
func (s *station) greet(m *member) {
	at, _ := m.Joined()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end) && s.ctx.Err() == nil; time.Sleep(50 * time.Millisecond) {
		if m.Connected() {
			fmt.Println(connectedTo(m))
			return
		}
		s.mu.Lock()
		running := m.running
		s.mu.Unlock()
		if !running {
			return
		}
	}
	fmt.Printf("%s at %s cannot be reached right now. This keeps trying, and open jobs go on here.\n", m.name(), at)
}

func connectedTo(m *member) string {
	at, _ := m.Joined()
	if n := m.Org().Name; n != "" {
		return "Connected to " + clean(n) + " at " + at
	}
	return "Connected to " + at
}

// join adds an organisation when the request names one, and then the folders to the right organisation.
func (s *station) join(ctx context.Context, q request) (o opened, err error) {
	var m *member
	if q.URL != "" {
		if m, err = s.enter(ctx, q.URL, q.Code); err != nil {
			return o, err
		}
	} else if len(q.Paths)+len(q.Pass)+len(q.Drop) == 0 {
		return opened{URL: "Connected to " + s.names()}, nil
	} else if m, err = s.pick(q); err != nil {
		return o, err
	}
	if m == nil {
		o.URL = "Connected to " + s.names()
		o.Problems = []string{"this folder. This computer works for " + s.names() + ". Say which team gets it: gatehouse join --org NAME FOLDER"}
		return o, nil
	}
	env, err := changeEnv(m.Engine, q)
	if err != nil {
		return o, err
	}
	o = addProjects(ctx, m.Engine, q.Paths)
	o.URL, o.Env = connectedTo(m), env
	return o, nil
}

// pick finds who gets the folders. It is nil when nobody said so and it is not clear; a guess could show one
// organisation what belongs to another.
func (s *station) pick(q request) (*member, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if q.Org != "" {
		for _, m := range s.members {
			if strings.EqualFold(m.Org().Name, q.Org) || m.Org().ID == q.Org {
				return m, nil
			}
		}
		return nil, fmt.Errorf("this computer works for no team called %s, only for %s", clean(q.Org), s.names())
	}
	if len(s.members) == 1 {
		return s.members[0], nil
	}
	if len(q.Pass)+len(q.Drop) > 0 {
		return nil, fmt.Errorf("this computer works for %s. Say which team this is for: gatehouse join --org NAME --pass-env VARIABLE", s.names())
	}
	for _, m := range s.members {
		known := func(path string) bool {
			for _, p := range m.Projects() {
				if sameFolder(p.Path, path) {
					return true
				}
			}
			return false
		}
		if !slices.ContainsFunc(q.Paths, func(p string) bool { return !known(p) }) {
			return m, nil
		}
	}
	if q.Named {
		return nil, fmt.Errorf("this computer works for %s. Say which team gets the folder: gatehouse join --org NAME FOLDER", s.names())
	}
	return nil, nil
}

func (s *station) names() string {
	var names []string
	for _, m := range s.members {
		names = append(names, m.name())
	}
	return strings.Join(names, ", ")
}

// enter joins an organisation, or joins it again, in the home that belongs to it alone.
func (s *station) enter(ctx context.Context, address, code string) (*member, error) {
	org, err := engine.OrgOf(ctx, address, code)
	if err != nil {
		if m := s.saved(address); m != nil && (m.running || !s.busy()) { // most likely the same line as last time, whose code is used up
			fmt.Printf("%s\nThis computer already belongs to %s there, so it carries on with that.\n", clean(err.Error()), m.name())
			s.run(m)
			return m, nil
		}
		return nil, err
	}
	if !goodID.MatchString(org.ID) {
		return nil, fmt.Errorf("%s did not answer like a Gatehouse board", address)
	}
	s.mu.Lock()
	i := slices.IndexFunc(s.members, func(m *member) bool { return m.Org().ID == org.ID })
	s.mu.Unlock()
	var m *member
	if i >= 0 {
		m = s.members[i]
	} else if m, err = s.open(filepath.Join(s.dir, org.ID)); err != nil {
		return nil, err
	}
	if err := m.Join(ctx, address, code); err != nil {
		if i < 0 {
			m.close()
		}
		return nil, err
	}
	if i < 0 {
		s.mu.Lock()
		s.members = append(s.members, m)
		s.mu.Unlock()
	}
	s.run(m)
	return m, nil
}

// saved finds the one organisation joined earlier at an address.
func (s *station) saved(address string) *member {
	s.mu.Lock()
	defer s.mu.Unlock()
	var one *member
	for _, m := range s.members {
		if at, _ := m.Joined(); at == address {
			if one != nil {
				return nil
			}
			one = m
		}
	}
	return one
}

func (s *station) control(ctx context.Context, q request, t *talk) (any, error) {
	switch q.Op {
	case "join":
		o, err := s.join(ctx, q)
		if err == nil && q.URL != "" {
			fmt.Println(o.URL)
		}
		return o, err
	case "status":
		s.mu.Lock()
		defer s.mu.Unlock()
		teams := []report{}
		for _, m := range s.members {
			teams = append(teams, m.report(m.running && m.Connected()))
		}
		return teams, nil
	}
	return nil, fmt.Errorf("this Gatehouse is version %s and does not know %q. Restart it", version, q.Op)
}

func (m *member) report(connected bool) report {
	at, _ := m.Joined()
	r := snapshot(m.Engine, at)
	r.Team, r.Running = m.name(), connected
	return r
}

// teams says what this computer does for every team, from the running gatehouse join or from disk.
func teams() ([]report, error) {
	dir, err := teamDir()
	if err != nil {
		return nil, err
	}
	var out []report
	if err := ask(dir, request{Op: "status"}, asker{}, &out); !errors.Is(err, errNotRunning) {
		return out, err
	}
	homes := teamHomes(dir)
	if old := oldTeamHome(dir); old != "" {
		homes = append(homes, old)
	}
	for _, home := range homes {
		e, err := openEngine(home, true, slog.New(slog.DiscardHandler), nil)
		if err != nil {
			return out, err
		}
		m := &member{Engine: e, home: home, closeLog: func() {}}
		if _, ok := m.Joined(); ok {
			out = append(out, m.report(false))
		}
		m.close()
	}
	return out, nil
}
