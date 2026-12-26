// The race detector needs several times the memory itself, so this is left out there.

//go:build !race

package hub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"gatehouse/internal/core"
)

// TestHubAlone is no test: it is the hub of TestTalkativeAgent, in a process of its own so that its memory can be seen.
func TestHubAlone(t *testing.T) {
	dir, at := os.Getenv("GATEHOUSE_HUB_DIR"), os.Getenv("GATEHOUSE_HUB_AT")
	if dir == "" {
		t.Skip("only for TestTalkativeAgent")
	}
	l, err := net.Listen("tcp", at)
	must(t, err)
	h, err := Open(Config{Dir: dir, Mode: "team", URL: "http://" + at, OpenSignup: true, Limits: Limits{Rate: 1 << 30},
		Web: fstest.MapFS{"index.html": {Data: []byte("x")}}, Log: slog.New(slog.NewTextHandler(os.Stderr, nil))})
	must(t, err)
	_ = h.Server().Serve(l)
}

func hubAlone(t *testing.T) (w *world, most func() int) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	at := l.Addr().String()
	l.Close()
	c := exec.Command(os.Args[0], "-test.run=^TestHubAlone$")
	c.Env = append(os.Environ(), "GATEHOUSE_HUB_DIR="+t.TempDir(), "GATEHOUSE_HUB_AT="+at)
	c.Stderr = os.Stderr
	must(t, c.Start())
	t.Cleanup(func() { _ = c.Process.Kill(); _ = c.Wait() })
	w = &world{t: t, url: "http://" + at}
	for range 200 {
		if r, err := http.Get(w.url + "/healthz"); err == nil {
			r.Body.Close()
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	return w, func() int {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", c.Process.Pid))
		must(t, err)
		kb, _ := strconv.Atoi(string(regexp.MustCompile(`VmHWM:\s*(\d+)`).FindSubmatch(b)[1]))
		return kb >> 10
	}
}

const answerMax = 2 << 20

func TestTalkativeAgent(t *testing.T) {
	const mb = 120
	w, most := hubAlone(t)
	ann := w.signup("ann")
	b := ann.box()
	id := ann.start()
	b.ack(b.only("task.start").ID)
	b.send(b.event(id, core.TaskState, core.StateChange{State: core.Working}), b.event(id, core.AgentText, core.TextData{Text: "the very first words"}))
	begin := ann.ok("GET", "/api/state", nil)["seq"].(float64)

	// Pages are open meanwhile: on everything, on this task, and on another; one hardly reads.
	watch := func(query string, pause time.Duration) *http.Response {
		r, err := ann.c.Do(ann.req("GET", "/api/stream?"+query, nil))
		must(t, err)
		go func() {
			buf := make([]byte, 32<<10)
			for {
				if _, err := r.Body.Read(buf); err != nil {
					return
				}
				time.Sleep(pause)
			}
		}()
		return r
	}
	for _, q := range []string{"", "focus=" + id, "focus=other"} {
		defer watch(q, 0).Body.Close()
	}
	defer watch("focus="+id, time.Second).Body.Close()

	line := strings.Repeat(`compiling "a/b.c" ... ok`+"\n", 64<<10/24)
	for sent := 0; sent < mb<<20; {
		var evs []core.Event
		for range 50 {
			evs = append(evs, b.event(id, core.AgentText, core.TextData{Text: fmt.Sprint(b.seq, line)}))
			sent += len(line)
		}
		if sent > mb<<19 && sent < mb<<19+50*len(line)+1 {
			evs = append(evs, b.event(id, core.CheckDone, core.CheckResult{Name: "in the middle", OK: true}),
				b.event(id, core.UserMessage, core.TextData{Text: "a person said this"}))
		}
		b.send(evs...)
	}
	b.send(b.event(id, core.AgentText, core.TextData{Text: "the very last words"}))
	t.Logf("%d MB printed, 4 pages open: the hub used %d MB at most", mb, most())

	read := func(path string) []byte {
		r, err := ann.c.Do(ann.req("GET", path, nil))
		must(t, err)
		defer r.Body.Close()
		out, err := io.ReadAll(r.Body)
		must(t, err)
		if r.StatusCode != 200 || len(out) > answerMax {
			t.Errorf("%s: %d, %d KB", path, r.StatusCode, len(out)>>10)
		}
		return out
	}
	all := func(n int, path string) {
		var each sync.WaitGroup
		for range n {
			each.Go(func() { read(path) })
		}
		each.Wait()
		t.Logf("%d times %s: %d MB at most", n, strings.ReplaceAll(path, id, "ID"), most())
	}
	all(6, "/api/tasks/"+id)
	all(6, "/api/tasks/"+id+"?after=0")
	all(6, "/api/state")
	all(60, "/api/tasks/"+id)

	// Everything that is kept, page by page, and what is missing is said.
	type page struct {
		Events      []core.Event
		First, Last int64
		More, Later bool
	}
	var got []core.Event
	pages := 0
	for before := int64(1 << 50); ; pages++ {
		var p page
		must(t, json.Unmarshal(read(fmt.Sprintf("/api/tasks/%s?before=%d", id, before)), &p))
		if p.Later != (pages > 0) || len(p.Events) == 0 {
			t.Fatalf("page %d: later %v, %d events", pages, p.Later, len(p.Events))
		}
		got, before = append(p.Events, got...), p.First
		if !p.More {
			break
		}
	}
	var forward []core.Event
	for after := int64(0); ; {
		var p page
		must(t, json.Unmarshal(read(fmt.Sprintf("/api/tasks/%s?after=%d", id, after)), &p))
		forward, after = append(forward, p.Events...), p.Last
		if p.More != p.Later {
			t.Error("more and later differ")
		}
		if !p.More {
			break
		}
	}
	x, _ := json.Marshal(got)
	y, _ := json.Marshal(forward)
	if !bytes.Equal(x, y) {
		t.Errorf("backwards %d events, forwards %d", len(got), len(forward))
	}
	kept, pieces, cuts := 0, 0, 0
	var gap struct{ Bytes, Pieces int }
	for i, e := range got {
		switch e.Kind {
		case core.AgentText:
			var d core.TextData
			must(t, json.Unmarshal(e.Data, &d))
			kept += len(d.Text)
			pieces++
		case "agent.cut":
			cuts++
			must(t, json.Unmarshal(e.Data, &gap))
			if i < 5 || i > len(got)-5 {
				t.Error("the gap is at one end:", i)
			}
		}
	}
	if cuts != 1 || gap.Pieces+pieces != int(b.seq)-3 || gap.Bytes+kept < mb<<20 || kept > 7<<20 || kept < 4<<20 {
		t.Errorf("%d gaps, %+v; kept %d pieces, %d KB; sent %d events", cuts, gap, pieces, kept>>10, b.seq)
	}
	for _, words := range []string{"the very first words", "the very last words", "a person said this", "in the middle"} {
		if !bytes.Contains(x, []byte(words)) {
			t.Error("lost:", words)
		}
	}

	// Back after a while: far behind is told to start over, and nothing is built up for it.
	for range 6 {
		r, err := ann.c.Do(ann.req("GET", fmt.Sprintf("/api/stream?after=%.0f", begin), nil))
		must(t, err)
		first := make([]byte, 200)
		n, _ := io.ReadAtLeast(r.Body, first, 20)
		if !strings.Contains(string(first[:n]), "reload") {
			t.Errorf("told %q", first[:n])
		}
		r.Body.Close()
	}
	t.Logf("%d pages; %d MB at most", pages+1, most())
	if n := most(); n >= 200 {
		t.Errorf("the hub used %d MB", n)
	}
}
