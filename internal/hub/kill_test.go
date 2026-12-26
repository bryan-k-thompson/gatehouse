package hub

import (
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"gatehouse/internal/core"
)

func TestMain(m *testing.M) {
	if dir := os.Getenv("GATEHOUSE_TEST_HUB"); dir != "" { // this program again, as a hub to be killed
		url := os.Getenv("GATEHOUSE_TEST_URL")
		l, err := net.Listen("tcp", strings.TrimPrefix(url, "http://"))
		if err == nil {
			var h *Hub
			if h, err = Open(Config{Dir: dir, Mode: "team", URL: url, OpenSignup: true}); err == nil {
				end := make(chan os.Signal, 1)
				signal.Notify(end, syscall.SIGTERM)
				go func() { <-end; h.Close(); os.Exit(0) }()
				err = h.Server().Serve(l)
			}
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// TestKilledAtAnyMoment kills the hub without warning while machines send, again and again. Whatever a machine was told
// is on disk must be there afterwards, counted once. GATEHOUSE_KILLS=200 for a long run.
func TestKilledAtAnyMoment(t *testing.T) {
	kills, _ := strconv.Atoi(os.Getenv("GATEHOUSE_KILLS"))
	if kills == 0 {
		kills = 8
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	w := &world{t: t, dir: t.TempDir(), url: "http://" + l.Addr().String()}
	l.Close()
	var hub *exec.Cmd
	start := func() {
		hub = exec.Command(os.Args[0])
		hub.Env = append(os.Environ(), "GATEHOUSE_TEST_HUB="+w.dir, "GATEHOUSE_TEST_URL="+w.url)
		must(t, hub.Start())
		for range 500 {
			if res, err := http.Get(w.url + "/healthz"); err == nil {
				res.Body.Close()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("the hub did not start")
	}
	start()
	defer func() { hub.Process.Kill(); hub.Wait() }()
	ann := w.signup("ann")
	const machines = 6
	var boxes [machines]*box
	var ids [machines]string
	var logs [machines][]core.Event
	var told [machines]int64
	for i := range machines {
		boxes[i] = ann.box()
		ids[i] = ann.ok("POST", "/api/tasks", map[string]any{"project": "p1", "runner": boxes[i].id, "prompt": "x", "agent": "demo"})["id"].(string)
	}
	total := 0
	for range kills {
		dead := make(chan struct{})
		var all sync.WaitGroup
		for i, b := range boxes {
			all.Go(func() {
				for {
					select {
					case <-dead:
						return
					default:
					}
					for range 1 + rand.IntN(5) {
						logs[i] = append(logs[i], b.event(ids[i], core.AgentUsage, core.UsageData{InputTokens: 1}))
					}
					from := max(0, told[i]-3) // now and then something it already has
					s, out := b.call(t.Context(), "POST", "/runner/events", map[string]any{"events": logs[i][from:min(int(from)+500, len(logs[i]))]})
					if s == 200 {
						fmt.Sscanf(string(out), `{"have":%d}`, &told[i])
					}
				}
			})
		}
		time.Sleep(time.Duration(20+rand.IntN(250)) * time.Millisecond)
		must(t, hub.Process.Kill())
		hub.Wait()
		close(dead)
		all.Wait()
		start()
		for i, b := range boxes {
			have := b.send()
			if have < told[i] {
				t.Fatalf("machine %d was told %d is safe, but the hub has %d", i, told[i], have)
			}
			if n := ann.task(ids[i])["usage"].(map[string]any)["input_tokens"].(float64); int64(n) != have {
				t.Fatalf("the task counts %v events of %d", n, have)
			}
			told[i] = have
		}
		if ann.ok("GET", "/api/record", nil)["intact"] != true {
			t.Fatal("the record does not hold together after a kill")
		}
	}
	for i := range boxes {
		total += int(told[i])
	}
	t.Logf("%d kills, %d events, none lost or counted twice", kills, total)
}
