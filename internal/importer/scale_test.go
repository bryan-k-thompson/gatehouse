//go:build scale

// Real or big sources against the real log. Not part of the usual tests:
//
//	IMPORT=claude:/path go test -tags scale -run TestMoveIn -v ./internal/importer
//	SIZE_DIR=/big/disk go test -tags scale -run TestSize -v -timeout 60m ./internal/importer
package importer_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"gatehouse/internal/engine"
	"gatehouse/internal/importer"
)

func moveIn(t *testing.T, source, path, home string) {
	e, err := engine.Open(engine.Config{Home: home})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	for _, run := range []string{"first", "second"} {
		var peak uint64
		stop := make(chan bool)
		go func() {
			for {
				select {
				case <-stop:
					return
				case <-time.After(200 * time.Millisecond):
					var m runtime.MemStats
					runtime.ReadMemStats(&m)
					peak = max(peak, m.HeapAlloc)
				}
			}
		}()
		start := time.Now()
		p, err := importer.Scan(t.Context(), source, path)
		if err != nil {
			t.Fatal(err)
		}
		scanned := time.Since(start)
		r, err := importer.Apply(t.Context(), p, e, nil)
		if err != nil {
			t.Fatal(err)
		}
		all := time.Since(start)
		p.Close()
		close(stop)
		var out bytes.Buffer
		if run == "first" {
			p.Print(&out)
			r.Print(&out)
		}
		db, _ := os.Stat(home + "/runner.db")
		t.Logf("%s run: preview %.1fs, write and check %.1fs, peak heap %d MB, wrote %d of %d items, log %d MB, ok %v\n%s", run,
			scanned.Seconds(), (all - scanned).Seconds(), peak>>20, r.Written, len(r.Items), db.Size()>>20, r.OK, out.String())
		if !r.OK || run == "second" && r.Written > 0 {
			t.Fatal("not everything arrived, or the second run wrote again")
		}
	}
}

func TestMoveIn(t *testing.T) {
	source, path, _ := strings.Cut(os.Getenv("IMPORT"), ":")
	moveIn(t, source, path, t.TempDir())
}

const conversations, target = 10_000, 5_000_000_000

// words makes text that looks like code and talk, and does not repeat.
func words(r *rand.Rand, n int) string {
	list := strings.Fields("the check <div> failed \"because\" func return import path/to/file.go && error: 42 passed \\n ünïcode → value = map[string]int{} // note")
	var b strings.Builder
	for b.Len() < n {
		b.WriteString(list[r.IntN(len(list))])
		b.WriteByte(" \n\t   "[r.IntN(6)])
		fmt.Fprintf(&b, "%x ", r.Uint32())
	}
	return b.String()
}

// talk calls add with records of about size bytes in all.
func talk(r *rand.Rand, size int, add func([]byte)) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(r.IntN(1e6)) * time.Second)
	for n := 0; size > 0; n++ {
		at = at.Add(3 * time.Second)
		rec := map[string]any{"sessionId": "s", "cwd": "/nowhere", "timestamp": at.Format(time.RFC3339Nano), "uuid": fmt.Sprint(r.Uint64())}
		switch n % 3 {
		case 0:
			rec["type"], rec["message"] = "user", map[string]any{"role": "user", "content": words(r, 200)}
		case 1:
			rec["type"], rec["message"] = "assistant", map[string]any{"model": "m", "content": []any{map[string]any{"type": "text", "text": words(r, 800)}, map[string]any{"type": "tool_use", "name": "Bash", "input": map[string]any{"command": words(r, 100)}}}}
		default:
			rec["type"], rec["message"] = "user", map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "content": words(r, 1000+r.IntN(20_000))}}}
		}
		b, _ := json.Marshal(rec)
		add(b)
		size -= len(b)
	}
}

func size(i int) int {
	if i == 0 {
		return 300_000_000 // one very long conversation
	}
	return (target - 300_000_000) / conversations * (1 + i%10*2) / 10
}

func TestSize(t *testing.T) {
	dir := os.Getenv("SIZE_DIR")
	r := rand.New(rand.NewPCG(1, 2))
	if _, err := os.Stat(dir + "/projects"); err != nil {
		for i := range conversations {
			path := fmt.Sprintf("%s/projects/p%d/s%d.jsonl", dir, i%50, i)
			os.MkdirAll(filepath.Dir(path), 0o700)
			var b bytes.Buffer
			talk(r, size(i), func(l []byte) { b.Write(l); b.WriteByte('\n') })
			if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Run("claude", func(t *testing.T) { moveIn(t, "claude", dir+"/projects", filepath.Join(dir, "home-claude")) })
}

func TestSizeConductor(t *testing.T) {
	dir := os.Getenv("SIZE_DIR")
	path := dir + "/conductor.db"
	r := rand.New(rand.NewPCG(1, 2))
	if _, err := os.Stat(path); err != nil {
		schema, err := os.ReadFile(os.Getenv("CONDUCTOR_SCHEMA"))
		if err != nil {
			t.Fatal(err)
		}
		db, _ := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=synchronous(0)")
		db.SetMaxOpenConns(1)
		if _, err := db.Exec(string(schema)); err != nil {
			t.Fatal(err)
		}
		db.Exec(`INSERT INTO repos (id,name,root_path) VALUES ('r','r','/nowhere')`)
		db.Exec(`INSERT INTO workspaces (local_id,repository_id,branch) VALUES ('w','r','b')`)
		for i := range conversations {
			tx, _ := db.Begin()
			tx.Exec(`INSERT INTO sessions (id,workspace_id,agent_type) VALUES (?,'w','claude')`, fmt.Sprint(i))
			n := 0
			talk(r, size(i), func(l []byte) {
				n++
				if _, err := tx.Exec(`INSERT INTO session_messages (id,session_id,role,content,sent_at) VALUES (?,?,'assistant',?,datetime('now'))`, fmt.Sprint(i, "-", n), fmt.Sprint(i), string(l)); err != nil {
					t.Fatal(err)
				}
			})
			tx.Commit()
		}
		db.Close()
	}
	moveIn(t, "conductor", path, filepath.Join(dir, "home-conductor"))
}
