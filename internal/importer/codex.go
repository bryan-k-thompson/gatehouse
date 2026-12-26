package importer

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/klauspost/compress/zstd"
)

var codexSource = source{
	Source: Source{"codex", "Codex", "~/.codex/sessions and ~/.codex/archived_sessions"},
	find: func() []Found {
		dir := os.Getenv("CODEX_HOME")
		if dir == "" {
			dir = home(".codex")
		}
		if isDir(filepath.Join(dir, "sessions")) || isDir(filepath.Join(dir, "archived_sessions")) {
			return []Found{{Path: dir}}
		}
		return nil
	},
	open: func(p *Plan) (walk, error) {
		all, err := listFiles(p.Path, func(rel string) bool {
			return strings.HasPrefix(filepath.Base(rel), "rollout-") && (strings.HasSuffix(rel, ".jsonl") || strings.HasSuffix(rel, ".jsonl.zst"))
		})
		if err != nil {
			return nil, err
		}
		// the same conversation can be there twice for a moment: plain and packed, or while it is being archived
		byName := map[string]file{}
		for _, f := range all {
			if old, twice := byName[codexRef(f.path)]; !twice || strings.HasSuffix(old.path, ".zst") {
				byName[codexRef(f.path)] = f
			}
		}
		files := slices.DeleteFunc(all, func(f file) bool { return byName[codexRef(f.path)] != f })
		if len(files) == 0 {
			return nil, fmt.Errorf("There are no Codex conversations in %s. Gatehouse looks for files named rollout-….jsonl", p.Path)
		}
		titles := codexTitles(p.Path)
		return func(s *scan) error { return walkCodex(s, p.Path, files, titles) }, nil
	},
}

func codexRef(path string) string {
	return strings.TrimSuffix(strings.TrimSuffix(filepath.Base(path), ".zst"), ".jsonl")
}

type codexLine struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Record    string          `json:"record_type"` // only in the oldest files
	Payload   json.RawMessage `json:"payload"`
}

type codexPayload struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	SessionID string          `json:"session_id"`
	ParentID  string          `json:"parent_thread_id"`
	CWD       string          `json:"cwd"`
	Model     string          `json:"model"`
	Role      string          `json:"role"`
	Content   json.RawMessage `json:"content"`
	Summary   json.RawMessage `json:"summary"`
	Message   json.RawMessage `json:"message"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	Input     json.RawMessage `json:"input"`
	Action    json.RawMessage `json:"action"`
	Output    json.RawMessage `json:"output"`
	Text      string          `json:"text"`
	Prompt    string          `json:"revised_prompt"`
	Git       *struct {
		Branch string `json:"branch"`
	} `json:"git"`
}

func walkCodex(s *scan, root string, files []file, titles map[string]string) error {
	understood := 0
	err := s.each(files, func(f file, r io.Reader) error {
		if strings.HasSuffix(f.path, ".zst") {
			z, err := zstd.NewReader(r, zstd.WithDecoderConcurrency(1))
			if err != nil {
				return err
			}
			defer z.Close()
			r = z
		}
		c := newConv(codexRef(f.path))
		c.Agent = "codex"
		known, err := c.rollout(r)
		if err != nil {
			s.say(f.path + ": it is damaged and cannot be unpacked to the end. What could be read moves")
		}
		if !known {
			if c.read > 0 {
				s.say(f.path + ": it is named like a Codex conversation, but Gatehouse does not know what is in it")
			}
			return nil
		}
		s.mu.Lock()
		understood++
		s.mu.Unlock()
		if ours(c.Project) {
			s.skip(oursWhy, 1)
			return nil
		}
		if t := titles[c.Session]; t != "" {
			c.title = t
		}
		if err := s.folder(&c.Conversation); err != nil {
			return err
		}
		return c.finish(s, f.mod)
	})
	if err != nil {
		return err
	}
	if understood == 0 {
		return fmt.Errorf("The %d files in %s are not in a form Gatehouse knows as Codex conversations. Nothing was moved", len(files), root)
	}
	s.say("Codex's own settings and sign-in: Codex keeps using them where they are, also when Gatehouse starts it")
	return nil
}

// rollout reads one Codex file. Codex may write the same words twice, as a conversation item and as a screen event, and either
// can hold words the other lacks: the screen copy is kept only when the conversation has no item with the same words.
func (c *conv) rollout(r io.Reader) (known bool, err error) {
	var screen []int // index in c.Messages
	heard := map[string]bool{}
	err = readLines(r, func(l []byte) error {
		var rec codexLine
		if decode(l, &rec) != nil {
			c.lost["lines that are cut short or damaged, so they cannot be read (in Codex's own files)"]++
			c.line(nil, "damaged lines")
			return nil
		}
		kind, body := rec.Type, rec.Payload
		if len(body) == 0 { // the oldest files have no envelope
			body = l
			if rec.Record == "" && rec.Type != "" {
				kind = "response_item"
			}
		}
		var p codexPayload
		decode(body, &p)
		if kind == "" && p.ID != "" && rec.Timestamp != "" && c.read == 0 {
			kind = "session_meta"
		}
		at := rec.Timestamp
		why := "status lines the agent keeps for itself (" + short(strings.TrimSuffix(kind+" "+p.Type, " "), 60) + ")"
		switch kind {
		case "session_meta":
			known = true
			if c.Session == "" {
				if c.Session = p.ID; c.Session == "" {
					c.Session = p.SessionID
				}
				c.Project, c.Parent = p.CWD, p.ParentID
				if p.Git != nil {
					c.Branch = p.Git.Branch
				}
			}
			c.line(nil, why)
		case "turn_context":
			if p.Model != "" {
				c.Model = p.Model
			}
			c.line(nil, why)
		case "response_item":
			known = true
			ms := c.codexItem(&p, body, at)
			for _, m := range ms {
				heard[m.Who+"\x00"+strings.TrimSpace(m.Text)] = true
			}
			c.line(ms, why)
		case "compacted":
			c.line(said("note", at, text(p.Message)), why)
		case "event_msg":
			who := map[string]string{"user_message": "person", "agent_message": "agent", "agent_reasoning": "thinking", "error": "note"}[p.Type]
			if who == "" {
				c.line(nil, why)
				return nil
			}
			known = true
			t := text(p.Message)
			if t == "" {
				t = p.Text
			}
			ms := said(who, at, t)
			if len(ms) > 0 {
				screen = append(screen, len(c.Messages))
			}
			c.line(ms, why)
		default:
			c.line(nil, why)
		}
		return nil
	})
	kept := c.Messages[:0]
	for i, m := range c.Messages {
		if len(screen) > 0 && screen[0] == i {
			screen = screen[1:]
			if heard[m.Who+"\x00"+strings.TrimSpace(m.Text)] {
				c.moved--
				c.left[repeatsWhy]++
				continue
			}
		}
		kept = append(kept, m)
	}
	c.Messages = kept
	return known, err
}

func (c *conv) codexItem(p *codexPayload, raw json.RawMessage, at string) []Message {
	switch p.Type {
	case "message":
		who := map[string]string{"user": "person", "assistant": "agent"}[p.Role]
		if who == "" {
			who = "note"
		}
		ms := c.blocks(p.Content, who, at, false)
		for i := range ms {
			if ms[i].Who == "person" && codexContext.MatchString(ms[i].Text) {
				ms[i].Who = "note"
			}
		}
		return ms
	case "reasoning":
		return append(c.blocks(p.Summary, "thinking", at, false), c.blocks(p.Content, "thinking", at, false)...)
	case "function_call", "custom_tool_call", "local_shell_call", "web_search_call", "tool_search_call":
		args := p.Arguments
		for _, a := range []json.RawMessage{p.Input, p.Action} {
			if len(args) == 0 {
				args = a
			}
		}
		t := text(args)
		if t == "" {
			t = string(args)
		}
		name := p.Name
		if name == "" {
			name = strings.TrimSuffix(p.Type, "_call")
		}
		return []Message{{Who: "tool", Tool: name, At: at, Text: t}}
	case "function_call_output", "custom_tool_call_output":
		return []Message{{Who: "result", At: at, Text: c.resultText(p.Output)}}
	case "agent_message":
		return c.blocks(p.Content, "note", at, true)
	case "image_generation_call":
		c.lost[picturesWhy]++
		return []Message{{Who: "tool", Tool: "image_generation", At: at, Text: p.Prompt + "\n[image, not moved]"}}
	case "additional_tools", "tool_search_output", "compaction", "context_compaction", "compaction_trigger", "configuration_update":
		return nil // lists of tools on offer, and memory only Codex can read
	}
	return []Message{{Who: "note", At: at, Text: string(raw)}} // a newer kind: kept whole
}

// codexContext matches text Codex itself puts in the person's place.
var codexContext = regexp.MustCompile(`^\s*(<(environment_context|user_instructions|permissions|turn_aborted)|# AGENTS\.md instructions)`)

// codexTitles reads the optional list of names people gave their conversations.
func codexTitles(root string) map[string]string {
	out := map[string]string{}
	b, _ := os.ReadFile(filepath.Join(root, "session_index.jsonl"))
	for l := range strings.Lines(string(b)) {
		var t struct {
			ID   string `json:"id"`
			Name string `json:"thread_name"`
		}
		if json.Unmarshal([]byte(l), &t) == nil && t.Name != "" {
			out[t.ID] = t.Name
		}
	}
	return out
}
