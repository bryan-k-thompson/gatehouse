package importer

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"gatehouse/internal/core"
)

// scan is one walk over a source. Its methods may be called from several goroutines.
type scan struct {
	ctx      context.Context
	plan     *Plan
	mu       sync.Mutex
	put      func(core.ImportedItem) error
	failed   error // the first failure ends the walk
	missing  map[string]int
	skipped  map[string]int
	repoMu   sync.Mutex
	repos    map[string]string // folder -> the project it belongs to, "" when it has none
	projects []core.Project
	messages int
	again    bool // the second walk: only conversations are still wanted
}

func newScan(ctx context.Context, p *Plan) *scan {
	return &scan{ctx: ctx, plan: p, missing: map[string]int{}, skipped: map[string]int{}, repos: map[string]string{}}
}

func (s *scan) emit(it core.ImportedItem) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	it.Source = s.plan.Source.Name
	it.Title = short(it.Title, 200)
	it.At = it.At.UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed == nil {
		s.failed = s.put(it)
	}
	return s.failed
}

// item emits something that is not a conversation. Empty fields are left out.
func (s *scan) item(kind, ref, title string, at time.Time, body map[string]any) error {
	if s.again {
		return nil
	}
	for k, v := range body {
		if v == nil || v == "" {
			delete(body, k)
		}
	}
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return s.emit(core.ImportedItem{Type: kind, Ref: ref, Title: title, At: at, Body: b})
}

// miss names something that cannot move; why reads on from the count.
func (s *scan) miss(why string, n int) { s.count(s.missing, why, n) }

// skip names bookkeeping that is left out on purpose.
func (s *scan) skip(why string, n int) { s.count(s.skipped, why, n) }

func (s *scan) count(m map[string]int, why string, n int) {
	if n > 0 {
		s.mu.Lock()
		m[why] += n
		s.mu.Unlock()
	}
}

// say names something that cannot move and has no count.
func (s *scan) say(why string) {
	s.mu.Lock()
	s.missing[why] = 0
	s.mu.Unlock()
}

type file struct {
	path string
	size int64 // -1 for a folder that cannot be opened
	mod  time.Time
}

// each reads files several at a time. A file that cannot be opened is named and the rest carries on. No file is read further
// than the size it had when it was listed, so one still being written to reads the same twice.
func (s *scan) each(files []file, fn func(file, io.Reader) error) error {
	ctx, stop := context.WithCancelCause(s.ctx)
	defer stop(nil)
	work := make(chan file)
	var wg sync.WaitGroup
	for range min(4, runtime.NumCPU()) {
		wg.Go(func() {
			for f := range work {
				if ctx.Err() != nil {
					continue
				}
				r, err := os.Open(f.path)
				if err != nil || f.size < 0 {
					s.say(fmt.Sprintf("%s: Gatehouse cannot read it: %v", f.path, plainErr(cmp.Or(err, os.ErrPermission))))
					continue
				}
				if err := fn(f, io.LimitReader(r, f.size)); err != nil {
					stop(err)
				}
				r.Close()
			}
		})
	}
	for _, f := range files {
		work <- f
	}
	close(work)
	wg.Wait()
	return context.Cause(ctx)
}

func readLines(r io.Reader, fn func([]byte) error) error {
	br := bufio.NewReaderSize(r, 256<<10)
	for {
		l, err := br.ReadBytes('\n')
		if l = bytes.TrimSpace(l); len(l) > 0 {
			if err := fn(l); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// ---- Secrets: names move, values do not, because a whole team can read what is moved in. ----

const hiddenValue = "(a secret, not moved)"

var (
	secretName = regexp.MustCompile(`(?i)(token|secret|passw|api_?-?key|credential|private_?key|authoriz|auth$)`)
	secretLine = regexp.MustCompile(`(?i)([A-Z0-9_]*(?:token|secret|passw|api_?key|credential|private_?key)[A-Z0-9_]*\s*[=:]\s*)("[^"\n]*"|'[^'\n]*'|[^\s"'#;&|]+)`)
	urlLogin   = regexp.MustCompile(`(://)[^/@\s]+@`)
)

const secretWhy = "secret values (keys, tokens, environment values): the names move, the values do not, because your team can see what is moved in. Enter them again"

// clean hides secrets in a setting, whether it is text, a list or a table, and says how many it hid.
func (s *scan) clean(name string, v any) any {
	switch t := v.(type) {
	case string:
		if t == "" {
			return t
		}
		if secretName.MatchString(name) {
			s.miss(secretWhy, 1)
			return hiddenValue
		}
		var inner any
		if (strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[")) && json.Unmarshal([]byte(t), &inner) == nil {
			return s.clean(name, inner)
		}
		n := len(secretLine.FindAllString(t, -1)) + len(urlLogin.FindAllString(t, -1))
		s.miss(secretWhy, n)
		return urlLogin.ReplaceAllString(secretLine.ReplaceAllString(t, "${1}"+hiddenValue), "$1")
	case map[string]any:
		out := map[string]any{}
		for k, x := range t {
			if low := strings.ToLower(k); low == "env" || strings.HasPrefix(low, "environment") {
				x = s.hideAll(x)
			}
			out[k] = s.clean(k, x)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = s.clean(name, x)
		}
		return out
	case []map[string]any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = s.clean(name, x)
		}
		return out
	}
	return v
}

func (s *scan) hideAll(v any) any {
	if m, ok := v.(map[string]any); ok {
		out := map[string]any{}
		for k, x := range m {
			out[k] = s.hideAll(x)
		}
		return out
	}
	s.miss(secretWhy, 1)
	return hiddenValue
}
