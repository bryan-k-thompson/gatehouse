package agent

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"

	"gatehouse/internal/core"
)

// How much of an agent's output is held or handed on at once. A program can print without end.
const (
	pieceLimit  = 64 << 10  // of a message that is still being written; the rest comes as the next message
	textLimit   = 256 << 10 // of one whole message
	detailLimit = 64 << 10  // of what a person is asked about
	lineLimit   = 16 << 20  // of one line of output
	cutNote     = "[cut here: it was too long to keep]"
)

// head is at most the first n bytes of s, without half a character at the end. It does not keep s itself in memory.
func head(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for i := 0; i < 3 && n > 0 && !utf8.RuneStart(s[n]); i++ {
		n--
	}
	return strings.Clone(s[:n])
}

// short cuts a message that is too long. A reviewer's verdict stands at the end, so there the end is kept.
func (b *base) short(t string) string {
	if len(t) <= textLimit {
		return t
	}
	if b.spec.Mode != "readonly" {
		return head(t, textLimit) + "\n" + cutNote
	}
	i := len(t) - textLimit
	for j := 0; j < 3 && !utf8.RuneStart(t[i]); j++ {
		i++
	}
	return cutNote + "\n" + t[i:]
}

// piece takes a message's next part from s: up to the last line end that fits, or else as many characters as fit.
func piece(s string) (part, rest string) {
	part = head(s, pieceLimit)
	if i := strings.LastIndexByte(part, '\n'); i > 0 {
		return strings.Clone(part[:i]), s[i+1:]
	}
	return part, s[len(part):]
}

// showable makes a question fit to be shown. What does not fit is said, never left out in silence.
func showable(q core.Ask) core.Ask {
	q.Title = clip(visible(head(q.Title, 2000)), 300)
	q.Short, q.Says = oneLine(q.Short), oneLine(q.Says)
	size := 0
	for _, c := range q.Choices {
		size += len(c)
	}
	note := ""
	if size > pieceLimit/4 {
		q.Choices, note = nil, "\n[Its list of choices is too long to show. Answer in your own words.]"
	}
	whole := len(q.Detail)
	if q.Detail = visible(head(q.Detail, detailLimit)); whole > detailLimit {
		note = "\n[This is too long to show in full. Only the beginning is shown here.]" + note
		q.Danger = q.Danger || q.Kind == "permission"
	}
	q.Detail += note
	return q
}

// tooLong ends a run whose agent sent a line that must be answered but is too long to read: it would wait for ever.
func (b *base) tooLong(p *proc) {
	b.mu.Lock()
	b.broken = "The agent sent a message over 16 MB that needs an answer, which is too long to read. Press Retry to carry on, and ask for smaller steps."
	b.mu.Unlock()
	p.kill()
}

// messages is lines for programs that send one JSON message a line. Of a line that is too long, lost gets the first
// and the last few KB once it is over.
func (p *proc) messages(f func([]byte), lost func(first, last []byte)) {
	const some = 4 << 10
	var first, last []byte
	p.lines(f, func(part []byte) {
		if first == nil {
			first = bytes.Clone(part[:some])
		}
		last = append(last, part[max(0, len(part)-some):]...)
		last = bytes.Clone(last[max(0, len(last)-some):])
		if part[len(part)-1] == '\n' {
			lost(first, last)
			first, last = nil, nil
		}
	})
}

// fields are the top-level fields of a JSON message that are whole in its first part.
func fields(first []byte) map[string]json.RawMessage {
	m := map[string]json.RawMessage{}
	d := json.NewDecoder(bytes.NewReader(first))
	if t, _ := d.Token(); t != json.Delim('{') {
		return m
	}
	for {
		k, err := d.Token()
		name, ok := k.(string)
		if err != nil || !ok {
			return m
		}
		m[name] = nil // begun
		var v json.RawMessage
		if d.Decode(&v) != nil {
			return m
		}
		m[name] = v
	}
}

var reLastID = regexp.MustCompile(`,\s*"id"\s*:\s*("[^"{}]*"|[0-9]+)\s*\}\s*$`)

// lost handles a message that was too long to read. News can be missed; a question or an answer cannot.
func (c *rpc) lost(first, last []byte) {
	m := fields(first)
	id := m["id"]
	if g := reLastID.FindSubmatch(last); id == nil && g != nil {
		id = g[1]
	}
	switch {
	case m["method"] != nil && id == nil:
	case m["method"] == nil && id != nil:
		c.answered(rpcMsg{ID: id, Error: &rpcError{Message: "its answer was too long to read"}})
	default:
		c.onTooLong()
	}
}
