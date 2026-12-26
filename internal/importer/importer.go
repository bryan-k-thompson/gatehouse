// Package importer moves projects, settings and history in from other tools. It only ever reads their files.
//
// Every source is walked by one function that is run twice: Scan walks it to count and fingerprint each item, Apply walks it
// again to write what is new. Apply then reads everything back from Gatehouse's own log and compares fingerprints.
package importer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gatehouse/internal/core"
)

// Source is one tool people can move in from.
type Source struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	Where string `json:"where"` // where it looks when no path is given
}

// Found is something on this machine that can be moved in.
type Found struct {
	Source Source `json:"source"`
	Path   string `json:"path"`
	Note   string `json:"note,omitempty"`
}

type source struct {
	Source
	find func() []Found            // what is here, without opening anything big
	open func(*Plan) (walk, error) // checks the format; stops with a plain message if it is not one it knows
}

type walk func(*scan) error

// Sources lists every tool that can be moved in from.
func Sources() []Source {
	var out []Source
	for _, s := range sources() {
		out = append(out, s.Source)
	}
	return out
}

func sources() []source {
	return []source{conductorSource, vibeSource, claudeSource, codexSource, cockpitSource, worktreeSource}
}

// Detect says which tools have something on this machine.
func Detect(ctx context.Context) []Found {
	var out []Found
	for _, s := range sources() {
		for _, f := range s.find() {
			f.Source = s.Source
			out = append(out, f)
		}
	}
	return out
}

// Sink is Gatehouse's own durable log.
type Sink interface {
	// AppendImport stores projects and items in one durable step.
	AppendImport(ctx context.Context, projects []core.Project, items []core.ImportedItem) error
	// EachImported gives back every stored item of one source, oldest first.
	EachImported(ctx context.Context, source string, fn func(core.ImportedItem) error) error
}

// Plan is what a source holds: what will move and what will not. Nothing has been written yet.
type Plan struct {
	Source   Source         `json:"source"`
	Path     string         `json:"path"`
	Version  string         `json:"version,omitempty"`
	Counts   map[string]int `json:"counts"` // project, setting, conversation, task
	Messages int            `json:"messages"`
	Bytes    int64          `json:"bytes"` // of items, as they will be stored
	Projects []core.Project `json:"projects"`
	Missing  []string       `json:"missing"` // what cannot move, and why
	Skipped  []string       `json:"skipped"` // bookkeeping that holds nothing a person or agent said

	ctx   context.Context
	walk  walk
	items map[string]*planned
	small []core.ImportedItem // everything but conversations, kept as first read
	repos map[string]string
	close func()
}

type planned struct {
	kind, ref, title string
	hash             [32]byte
}

// Close removes the private copy of the other tool's database, if one was made.
func (p *Plan) Close() {
	if p.close != nil {
		p.close()
		p.close = nil
	}
}

// Scan reads everything the source holds and says what will move. path "" means the usual place.
func Scan(ctx context.Context, name, path string) (*Plan, error) {
	for _, s := range sources() {
		if s.Name != name {
			continue
		}
		if path == "" {
			found := s.find()
			if len(found) == 0 {
				return nil, fmt.Errorf("Nothing from %s was found on this machine. Gatehouse looked in %s. If it is somewhere else, give the path: gatehouse import %s PATH", s.Label, s.Where, s.Name)
			}
			path = found[0].Path
		}
		path, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		if _, err := os.Stat(path); err != nil {
			return nil, fmt.Errorf("Gatehouse cannot open %s: %w", path, plainErr(err))
		}
		p := &Plan{Source: s.Source, Path: path, Counts: map[string]int{}, ctx: ctx, items: map[string]*planned{}}
		if p.walk, err = s.open(p); err == nil {
			err = p.scan()
		}
		if err != nil {
			p.Close()
			return nil, err
		}
		return p, nil
	}
	return nil, fmt.Errorf("Gatehouse cannot move in from %q. It knows: %s", name, strings.Join(names(), ", "))
}

func names() (out []string) {
	for _, s := range Sources() {
		out = append(out, s.Name)
	}
	return out
}

func plainErr(err error) error {
	switch {
	case errors.Is(err, os.ErrNotExist):
		return errors.New("there is nothing at that path")
	case errors.Is(err, os.ErrPermission):
		return errors.New("this account is not allowed to read it")
	}
	return err
}

func (p *Plan) scan() error {
	s := newScan(p.ctx, p)
	s.put = func(it core.ImportedItem) error {
		k := itemKey(it)
		if _, twice := p.items[k]; twice {
			return fmt.Errorf("two items of type %s in %s share the id %s, so Gatehouse cannot tell them apart. Nothing was moved", it.Type, p.Source.Label, it.Ref)
		}
		p.items[k] = &planned{it.Type, it.Ref, it.Title, fingerprint(it, it.Body)}
		if !strings.Contains(it.Ref, partMark) {
			p.Counts[it.Type]++
		}
		p.Bytes += int64(len(it.Body))
		if it.Type != "conversation" {
			p.small = append(p.small, it)
		}
		return nil
	}
	if err := p.walk(s); err != nil {
		return err
	}
	p.Messages, p.Projects, p.repos = s.messages, s.projects, s.repos
	p.Missing, p.Skipped = sentences(s.missing), sentences(s.skipped)
	sort.Slice(p.Projects, func(i, j int) bool { return p.Projects[i].Path < p.Projects[j].Path })
	return p.ctx.Err()
}

// sentences puts each count in front of its reason.
func sentences(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for why, n := range m {
		if n > 0 {
			why = comma(n) + " " + why
		}
		out = append(out, why)
	}
	sort.Strings(out)
	return out
}

func comma(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// ---- Fingerprints ----

const partMark = "#part"

func itemKey(it core.ImportedItem) string { return it.Type + "\x00" + it.Ref }

// Hash is the item's fingerprint. It does not change when the item is stored as JSON and read back.
func Hash(it core.ImportedItem) [32]byte {
	var compact, body bytes.Buffer
	if json.Compact(&compact, it.Body) != nil {
		return fingerprint(it, it.Body)
	}
	json.HTMLEscape(&body, compact.Bytes())
	return fingerprint(it, body.Bytes())
}

// fingerprint is Hash for a body that is already in its final form, as every body made here is.
func fingerprint(it core.ImportedItem, body []byte) [32]byte {
	h := sha256.New()
	for _, s := range []string{it.Source, it.Type, it.Ref, it.Title, it.At.UTC().Format(time.RFC3339Nano)} {
		fmt.Fprintf(h, "%d:%s", len(s), s)
	}
	h.Write(body)
	return [32]byte(h.Sum(nil))
}

// ---- Writing and checking ----

// Check is the result for one item.
type Check struct {
	Type  string `json:"type"`
	Ref   string `json:"ref"`
	Title string `json:"title"`
	Hash  string `json:"hash"`
	OK    bool   `json:"ok"`
	Why   string `json:"why,omitempty"`
}

// Report says what arrived, item by item.
type Report struct {
	Source  Source   `json:"source"`
	OK      bool     `json:"ok"`
	Written int      `json:"written"` // new or changed this time
	Already int      `json:"already"` // were here from an earlier run
	Items   []Check  `json:"items"`
	Missing []string `json:"missing"`
	Skipped []string `json:"skipped"`
}

const (
	batchItems = 100
	batchBytes = 4 << 20
)

// Apply writes the plan's items, reads everything back and compares. It is safe to run again after any interruption.
func Apply(ctx context.Context, p *Plan, sink Sink, progress func(done, total int)) (*Report, error) {
	if progress == nil {
		progress = func(int, int) {}
	}
	stored, err := p.readBack(ctx, sink)
	if err != nil {
		return nil, err
	}
	r := &Report{Source: p.Source, Missing: p.Missing, Skipped: p.Skipped}
	need := map[string]bool{}
	for k, it := range p.items {
		if stored[k] == it.hash {
			r.Already++
		} else {
			need[k] = true
		}
	}
	projects := p.Projects
	var batch []core.ImportedItem
	size := 0
	flush := func() error {
		if len(batch) == 0 && len(projects) == 0 {
			return nil
		}
		if err := sink.AppendImport(ctx, projects, batch); err != nil {
			return fmt.Errorf("Gatehouse could not save what it was moving in: %w. Run the same command again: it carries on where it stopped", err)
		}
		r.Written += len(batch)
		projects, batch, size = nil, nil, 0
		progress(r.Already+r.Written, len(p.items))
		return nil
	}
	put := func(it core.ImportedItem) error {
		k := itemKey(it)
		if !need[k] {
			return nil
		}
		delete(need, k)
		batch, size = append(batch, it), size+len(it.Body)
		if len(batch) >= batchItems || size >= batchBytes {
			return flush()
		}
		return nil
	}
	for _, it := range p.small {
		if err := put(it); err != nil {
			return nil, err
		}
	}
	if len(need) > 0 {
		s := newScan(ctx, p)
		s.repos, s.again = p.repos, true
		s.put = put
		if err := p.walk(s); err != nil {
			return nil, err
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	if r.Written > 0 {
		if stored, err = p.readBack(ctx, sink); err != nil {
			return nil, err
		}
	}
	r.OK = true
	for k, it := range p.items {
		c := Check{Type: it.kind, Ref: it.ref, Title: it.title, Hash: fmt.Sprintf("%x", it.hash)}
		got, here := stored[k]
		switch {
		case !here:
			c.Why = "it did not arrive"
		case got != it.hash:
			c.Why = "what arrived is not what was read at the start: it changed while it was being moved"
		default:
			c.OK = true
		}
		r.OK = r.OK && c.OK
		r.Items = append(r.Items, c)
	}
	sort.Slice(r.Items, func(i, j int) bool {
		a, b := r.Items[i], r.Items[j]
		return a.Type+"\x00"+a.Ref < b.Type+"\x00"+b.Ref
	})
	return r, nil
}

func (p *Plan) readBack(ctx context.Context, sink Sink) (map[string][32]byte, error) {
	out := map[string][32]byte{}
	err := sink.EachImported(ctx, p.Source.Name, func(it core.ImportedItem) error {
		k := itemKey(it)
		out[k] = fingerprint(it, it.Body)
		if want := p.items[k]; want != nil && out[k] != want.hash {
			out[k] = Hash(it) // the log may space its JSON differently
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("Gatehouse could not read its own history back: %w", err)
	}
	return out, nil
}

// ---- Printing ----

var kinds = []string{"project", "setting", "conversation", "task"}

func many(n int, kind string) string {
	if n == 1 {
		return "1 " + kind
	}
	return comma(n) + " " + kind + "s"
}

// Print shows what will move and what will not.
func (p *Plan) Print(w io.Writer) {
	fmt.Fprintf(w, "%s: %s\n", p.Source.Label, p.Path)
	if p.Version != "" {
		fmt.Fprintf(w, "Format: %s\n", p.Version)
	}
	fmt.Fprintln(w, "\nWill move:")
	for _, k := range kinds {
		note := ""
		if k == "conversation" && p.Messages > 0 {
			note = fmt.Sprintf("  (%s messages and steps)", comma(p.Messages))
		}
		fmt.Fprintf(w, "  %s%s\n", many(p.Counts[k], k), note)
	}
	fmt.Fprintf(w, "  %.1f MB in all. The files of %s stay as they are.\n", float64(p.Bytes)/1e6, p.Source.Label)
	printLeft(w, p.Missing, p.Skipped)
}

// Print shows what arrived.
func (r *Report) Print(w io.Writer) {
	found, ok, parts := map[string]int{}, map[string]int{}, 0
	var bad []Check
	for _, c := range r.Items {
		piece := strings.Contains(c.Ref, partMark)
		if piece {
			parts++
		} else {
			found[c.Type]++
		}
		if !c.OK {
			bad = append(bad, c)
		} else if !piece {
			ok[c.Type]++
		}
	}
	fmt.Fprintf(w, "Moved in from %s, then read back to check:\n", r.Source.Label)
	for _, k := range kinds {
		fmt.Fprintf(w, "  %s of %s arrived with the same content\n", comma(ok[k]), many(found[k], k))
	}
	if parts > 0 {
		fmt.Fprintf(w, "  Long conversations are stored in pieces: %s extra pieces, checked too.\n", comma(parts))
	}
	if r.Already > 0 {
		fmt.Fprintf(w, "  %s were already here from an earlier run.\n", comma(r.Already))
	}
	for _, c := range bad {
		fmt.Fprintf(w, "  PROBLEM: %s \"%s\" (%s): %s\n", c.Type, c.Title, c.Ref, c.Why)
	}
	printLeft(w, r.Missing, r.Skipped)
	if r.OK {
		fmt.Fprintln(w, "\nEverything listed as moving is here.")
	} else {
		fmt.Fprintln(w, "\nNot everything arrived. Run the same command again: it adds only what is missing.")
	}
}

func printLeft(w io.Writer, missing, skipped []string) {
	if len(missing) > 0 {
		fmt.Fprintln(w, "\nWill not move:")
		for _, m := range missing {
			fmt.Fprintf(w, "  - %s\n", m)
		}
	}
	if len(skipped) > 0 {
		fmt.Fprintln(w, "\nLeft out on purpose (nothing anyone wrote):")
		for _, m := range skipped {
			fmt.Fprintf(w, "  - %s\n", m)
		}
	}
}
