package importer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"gatehouse/internal/core"
)

// Message is one thing said or done in a conversation, whichever tool it came from.
type Message struct {
	Who    string `json:"who"`              // person | agent | main (the main agent asking this helper) | thinking | tool (a step it took) | result (what came back) | note (added by a program or another agent) | output (kept as it was printed)
	At     string `json:"at,omitempty"`     // RFC 3339
	Text   string `json:"text"`             // for a step, exactly what the agent asked for
	Tool   string `json:"tool,omitempty"`   // name of the step
	Helper bool   `json:"helper,omitempty"` // said by a helper the main agent started
	More   bool   `json:"more,omitempty"`   // the next message carries on this one
}

// Conversation is the Body of an ImportedItem of type conversation. A long one is stored in pieces: the first has the plain Ref,
// the next ones Ref + "#part2", "#part3" and so on.
type Conversation struct {
	Project  string    `json:"project,omitempty"` // folder it ran in
	Agent    string    `json:"agent,omitempty"`
	Model    string    `json:"model,omitempty"`
	Branch   string    `json:"branch,omitempty"`
	Session  string    `json:"session,omitempty"` // the agent's own id, to carry on
	Parent   string    `json:"parent,omitempty"`  // Ref of the conversation that started this helper
	Task     string    `json:"task,omitempty"`    // Ref of the task it belongs to
	Part     int       `json:"part"`
	Parts    int       `json:"parts"`
	Messages []Message `json:"messages"`
}

const (
	pieceBytes = 700 << 10 // an event stays under 1 MB
	textBytes  = 400 << 10
)

// conv collects one conversation and keeps count, so that every line read is either moved or named.
type conv struct {
	Conversation
	ref, title  string
	at          time.Time
	left        map[string]int // bookkeeping lines
	lost        map[string]int // things with content that cannot move
	read, moved int
}

func newConv(ref string) *conv {
	return &conv{ref: ref, left: map[string]int{}, lost: map[string]int{}}
}

// line records what became of one line or row of the source.
func (c *conv) line(ms []Message, why string) {
	c.read++
	if len(ms) > 0 {
		c.moved++
		c.Messages = append(c.Messages, ms...)
		return
	}
	if why == "" {
		why = "empty messages"
	}
	c.left[why]++
}

// finish emits the conversation, in pieces when it is long.
func (c *conv) finish(s *scan, fallback time.Time) error {
	left := 0
	for why, n := range c.left {
		left += n
		s.skip(why, n)
	}
	if c.read != c.moved+left {
		return fmt.Errorf("Gatehouse lost count in conversation %s: %d lines read, %d accounted for. Please report this. Nothing more was moved", c.ref, c.read, c.moved+left)
	}
	for why, n := range c.lost {
		s.miss(why, n)
	}
	if len(c.Messages) == 0 {
		s.skip("conversations with nothing said in them", 1)
		return nil
	}
	for i := range c.Messages {
		t, ok := parseTime(c.Messages[i].At)
		if !ok {
			continue
		}
		c.Messages[i].At = t.Format(time.RFC3339Nano)
		if c.at.IsZero() {
			c.at = t
		}
	}
	if c.at.IsZero() {
		c.at = fallback
	}
	for _, m := range c.Messages {
		if c.title == "" && (m.Who == "person" || m.Who == "main") && !m.Helper {
			c.title = firstLine(m.Text)
		}
	}
	if c.title == "" {
		c.title = "Untitled conversation"
	}
	s.mu.Lock()
	s.messages += len(c.Messages)
	s.mu.Unlock()

	pieces, err := c.pieces()
	if err != nil {
		return err
	}
	head := c.Conversation
	head.Messages, head.Parts = nil, len(pieces)
	for i, p := range pieces {
		head.Part = i + 1
		b, err := json.Marshal(head)
		if err != nil {
			return err
		}
		b = append(bytes.TrimSuffix(b, []byte("null}")), '[')
		b = append(append(b, p...), ']', '}')
		ref, title := c.ref, c.title
		if i > 0 {
			ref, title = fmt.Sprintf("%s%s%d", c.ref, partMark, i+1), fmt.Sprintf("%s (part %d)", short(c.title, 180), i+1)
		}
		if err := s.emit(core.ImportedItem{Type: "conversation", Ref: ref, Title: title, At: c.at, Body: b}); err != nil {
			return err
		}
	}
	return nil
}

// pieces are the messages as JSON, comma separated, each piece small enough for one event.
func (c *conv) pieces() ([][]byte, error) {
	var out [][]byte
	var piece bytes.Buffer
	for _, m := range c.Messages {
		for rest := m.Text; ; {
			m.Text, rest = cut(rest, textBytes)
			m.More = rest != ""
			b, err := json.Marshal(m)
			if err != nil {
				return nil, err
			}
			if piece.Len() > 0 && piece.Len()+len(b) > pieceBytes {
				out = append(out, bytes.Clone(piece.Bytes()))
				piece.Reset()
			}
			if piece.Len() > 0 {
				piece.WriteByte(',')
			}
			piece.Write(b)
			if !m.More {
				break
			}
		}
	}
	return append(out, piece.Bytes()), nil
}

// cut splits s so the first half takes at most about n bytes once it is JSON, without breaking a character.
func cut(s string, n int) (string, string) {
	if len(s)*6 <= n {
		return s, ""
	}
	size := 0
	for i := 0; i < len(s); {
		r, w := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == '"' || r == '\\' || r == '\n' || r == '\t' || r == '\r':
			size += 2
		case r < 0x20 || r == '<' || r == '>' || r == '&' || r == 0x2028 || r == 0x2029 || (r == utf8.RuneError && w == 1):
			size += 6
		default:
			size += w
		}
		if size > n {
			return s[:i], s[i:]
		}
		i += w
	}
	return s, ""
}

func firstLine(s string) string {
	for l := range strings.Lines(s) {
		if l = strings.TrimSpace(l); l != "" {
			return short(l, 120)
		}
	}
	return ""
}

func short(s string, n int) string {
	if len(s) > 8*n {
		s = s[:8*n]
	}
	r := []rune(strings.ToValidUTF8(strings.Join(strings.Fields(s), " "), ""))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n-1]) + "…"
}

var layouts = []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999", "2006-01-02 15:04:05.999999999Z07:00", "2006-01-02T15:04:05.999999999", "2006-01-02"}

// parseTime reads the ways these tools write a time. One without a zone is UTC.
func parseTime(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	for _, l := range layouts {
		if t, err := time.Parse(l, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func timeOr(s string, or time.Time) time.Time {
	if t, ok := parseTime(s); ok {
		return t
	}
	return or
}
