//go:build !windows

package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"gatehouse/internal/core"
)

type times struct {
	mu sync.Mutex
	d  []time.Duration
}

func (t *times) add(d time.Duration) {
	t.mu.Lock()
	t.d = append(t.d, d)
	t.mu.Unlock()
}

func (t *times) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.d) == 0 {
		return "none"
	}
	slices.Sort(t.d)
	at := func(p float64) time.Duration {
		return t.d[int(float64(len(t.d)-1)*p)].Round(100 * time.Microsecond)
	}
	return fmt.Sprintf("n=%d middle=%v p99=%v worst=%v", len(t.d), at(.5), at(.99), at(1))
}

// TestLoad is the "500 live agents at once" measurement. Machines, people and hub share one computer here, so a real
// hub does better. GATEHOUSE_LOAD=500 go test -run TestLoad -v ./internal/hub
func TestLoad(t *testing.T) {
	agents, _ := strconv.Atoi(os.Getenv("GATEHOUSE_LOAD"))
	if agents == 0 {
		t.Skip("set GATEHOUSE_LOAD=500 to measure")
	}
	orgs := 1
	if n, _ := strconv.Atoi(os.Getenv("GATEHOUSE_LOAD_ORGS")); n > 0 {
		orgs = n
	}
	const perSecond, seconds = 2, 20
	http.DefaultTransport.(*http.Transport).MaxIdleConnsPerHost = agents * 3
	w := newWorld(t)
	var owners []*person
	for i := range orgs {
		owners = append(owners, w.signup(fmt.Sprint("p", i)))
	}
	boxes := make([]*box, agents)
	ids := make([]string, agents)
	for i := range agents {
		boxes[i] = owners[i%orgs].box()
		ids[i] = owners[i%orgs].ok("POST", "/api/tasks", map[string]any{"project": "p1", "runner": boxes[i].id, "prompt": "do " + strings.Repeat("something ", 30), "agent": "demo"})["id"].(string)
		boxes[i].send(boxes[i].event(ids[i], core.TaskState, core.StateChange{State: core.Working}))
	}
	t.Log("set up")

	var sending, seeing, thinSeeing, board, pressing times
	var bytesOut, sent atomic.Int64
	ctx, stop := context.WithTimeout(t.Context(), seconds*time.Second)
	defer stop()
	var all sync.WaitGroup
	watch := func(p *person, query string, into *times) {
		res, err := p.c.Do(p.req("GET", "/api/stream?"+query, nil).WithContext(ctx))
		if err != nil {
			t.Error(err)
			return
		}
		defer res.Body.Close()
		buf := make([]byte, 256<<10)
		var line []byte
		for {
			n, err := res.Body.Read(buf)
			bytesOut.Add(int64(n))
			now := time.Now().UnixMicro()
			line = append(line, buf[:n]...)
			for {
				i := bytes.Index(line, []byte("sent-"))
				if i < 0 || len(line) < i+21 {
					break
				}
				at, _ := strconv.ParseInt(string(line[i+5:i+21]), 10, 64)
				into.add(time.Duration(now-at) * time.Microsecond)
				if j := bytes.Index(line[i:], []byte("\n\n")); j >= 0 { // one per message: the event, not the task after it
					line = line[i+j:]
				} else {
					line = line[i+21:]
				}
			}
			if len(line) > 64<<10 {
				line = line[len(line)-64:]
			}
			if err != nil {
				return
			}
		}
	}
	full := 10
	if os.Getenv("GATEHOUSE_LOAD_FULL") == "0" {
		full = 0
	}
	for i := range 10 {
		if i < full {
			all.Go(func() { watch(owners[i%orgs], "", &seeing) })
		}
		all.Go(func() { watch(owners[i%orgs], "focus=", &thinSeeing) })
	}
	for i, b := range boxes {
		all.Go(func() { // the machine's open ear
			for ctx.Err() == nil {
				_, out := b.call(ctx, "GET", "/runner/commands?wait=25", nil)
				var r struct{ Commands []core.Command }
				_ = json.Unmarshal(out, &r)
				var ids []string
				for _, c := range r.Commands {
					ids = append(ids, c.ID)
				}
				if len(ids) > 0 {
					b.call(ctx, "POST", "/runner/ack", map[string]any{"ids": ids})
				}
			}
		})
		all.Go(func() {
			time.Sleep(time.Duration(rand.IntN(1000/perSecond)) * time.Millisecond)
			tick := time.NewTicker(time.Second / perSecond)
			defer tick.Stop()
			for ctx.Err() == nil {
				at := time.Now()
				e := b.event(ids[i], core.AgentText, core.TextData{Text: fmt.Sprintf("sent-%d %s", at.UnixMicro(), strings.Repeat("words ", 40))})
				if s, out := b.call(ctx, "POST", "/runner/events", map[string]any{"events": []core.Event{e}}); s == 200 {
					sending.add(time.Since(at))
					sent.Add(1)
				} else if ctx.Err() == nil {
					t.Errorf("%d %s", s, out)
				}
				select {
				case <-tick.C:
				case <-ctx.Done():
				}
			}
		})
	}
	for i := range 5 {
		all.Go(func() {
			for ctx.Err() == nil {
				at := time.Now()
				if s, _ := owners[i%orgs].raw("GET", "/api/state", nil); s == 200 {
					board.add(time.Since(at))
				}
				at = time.Now()
				if s, _ := owners[i%orgs].raw("POST", "/api/tasks/"+ids[i%orgs]+"/message", map[string]any{"text": "hello"}); s == 200 {
					pressing.add(time.Since(at))
				}
				time.Sleep(200 * time.Millisecond)
			}
		})
	}
	var u0, u1 syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &u0)
	at := time.Now()
	all.Wait()
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &u1)
	cpu := 100 * (u1.Utime.Nano() + u1.Stime.Nano() - u0.Utime.Nano() - u0.Stime.Nano()) / int64(time.Since(at))
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	t.Logf("%d agents in %d organisations, %d events (%.0f a second), cpu %d%% of one core (machines and people included), heap %d MB", agents, orgs, sent.Load(), float64(sent.Load())/seconds, cpu, m.HeapAlloc>>20)
	t.Logf("machine told its event is on disk: %s", &sending)
	t.Logf("event on every open page:          %s", &seeing)
	t.Logf("event on a board (thinned out):    %s", &thinSeeing)
	t.Logf("opening the board:                 %s", &board)
	t.Logf("pressing a button:                 %s", &pressing)
	t.Logf("sent to %d pages: %.2f MB a second", full+10, float64(bytesOut.Load())/seconds/1e6)
}

// TestNeighbour measures how a small team fares while another organisation on the same hub does all it can to be loud:
// machines sending without pause, big pages and exports asked for over and over, a hundred open boards.
// GATEHOUSE_NEIGHBOUR=1 go test -run TestNeighbour -v ./internal/hub
func TestNeighbour(t *testing.T) {
	if os.Getenv("GATEHOUSE_NEIGHBOUR") == "" {
		t.Skip("set GATEHOUSE_NEIGHBOUR=1 to measure")
	}
	http.DefaultTransport.(*http.Transport).MaxIdleConnsPerHost = 1000
	w := newWorld(t)
	loud, small := w.signup("loud"), w.signup("small")
	const machines = 50
	var boxes []*box
	var ids []string
	for range machines {
		b := loud.box()
		boxes = append(boxes, b)
		for range 15 {
			id := loud.ok("POST", "/api/tasks", map[string]any{"project": "p1", "runner": b.id, "prompt": strings.Repeat("something ", 150), "agent": "demo"})["id"].(string)
			ids = append(ids, id)
			b.send(b.event(id, core.TaskState, core.StateChange{State: core.Working}))
		}
	}
	b := small.box()
	id := small.start()
	b.ack(b.only("task.start").ID)
	b.send(b.event(id, core.TaskState, core.StateChange{State: core.Working}))

	measure := func(name string) {
		var sending, seeing, board, pressing times
		live, stop := small.watch("")
		for range 100 {
			at := time.Now()
			mark := fmt.Sprint(at.UnixNano())
			b.send(b.event(id, core.AgentText, core.TextData{Text: mark}))
			sending.add(time.Since(at))
			next(t, live, func(c change) bool { return strings.Contains(string(c.Event.Data), mark) })
			seeing.add(time.Since(at))
			at = time.Now()
			small.ok("GET", "/api/state", nil)
			board.add(time.Since(at))
			at = time.Now()
			small.ok("POST", "/api/tasks/"+id+"/message", map[string]any{"text": "hi"})
			pressing.add(time.Since(at))
			time.Sleep(20 * time.Millisecond)
		}
		stop()
		t.Logf("%-6s event on disk:  %s", name, &sending)
		t.Logf("%-6s event on page:  %s", name, &seeing)
		t.Logf("%-6s open the board: %s", name, &board)
		t.Logf("%-6s press a button: %s", name, &pressing)
	}
	measure("quiet")

	ctx, stop := context.WithCancel(t.Context())
	var all sync.WaitGroup
	var sent, refused, reads atomic.Int64
	for i, b := range boxes {
		all.Go(func() {
			for ctx.Err() == nil {
				var evs []core.Event
				for range 200 {
					evs = append(evs, b.event(ids[i*15], core.AgentText, core.TextData{Text: strings.Repeat("noise ", 50)}))
				}
				if s, _ := b.call(ctx, "POST", "/runner/events", map[string]any{"events": evs}); s == 200 {
					sent.Add(200)
				} else {
					b.seq -= 200
					refused.Add(1)
				}
			}
		})
	}
	for i := range 100 {
		all.Go(func() {
			res, err := loud.c.Do(loud.req("GET", "/api/stream", nil).WithContext(ctx))
			if err == nil {
				_, _ = io.Copy(io.Discard, res.Body)
				res.Body.Close()
			}
		})
		if i < 40 {
			paths := []string{"/api/state", "/api/record", "/api/record.csv", "/api/tasks/" + ids[0]}
			all.Go(func() {
				for ctx.Err() == nil {
					if res, err := loud.c.Do(loud.req("GET", paths[i%len(paths)], nil).WithContext(ctx)); err == nil {
						_, _ = io.Copy(io.Discard, res.Body)
						res.Body.Close()
						reads.Add(1)
					}
				}
			})
		}
	}
	time.Sleep(3 * time.Second)
	at, n := time.Now(), sent.Load()
	r := reads.Load()
	measure("loud")
	took := time.Since(at).Seconds()
	t.Logf("meanwhile the loud one got %.0f events and %.0f pages a second through; %d sendings were told to wait", float64(sent.Load()-n)/took, float64(reads.Load()-r)/took, refused.Load())
	stop()
	all.Wait()
}
