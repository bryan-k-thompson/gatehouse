package importer

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"strings"
)

// How the agents themselves write a conversation down. Other tools store these same records, so every source uses this file.

const (
	picturesWhy = "pictures and other attached files inside conversations: only text moves. The place each one had is marked"
	repeatsWhy  = "lines that repeat something already moved (partial and closing copies)"
)

// ---- Claude Code: one JSON record a line, in its own files and in what it prints for programs ----

type claudeRecord struct {
	Type          string          `json:"type"`
	SessionID     string          `json:"sessionId"`
	StreamSession string          `json:"session_id"`
	CWD           string          `json:"cwd"`
	Branch        string          `json:"gitBranch"`
	Timestamp     string          `json:"timestamp"`
	Meta          bool            `json:"isMeta"`
	Compact       bool            `json:"isCompactSummary"`
	Side          bool            `json:"isSidechain"`
	Origin        *claudeOrigin   `json:"origin"`
	ParentTool    string          `json:"parent_tool_use_id"`
	Summary       string          `json:"summary"`
	CustomTitle   string          `json:"customTitle"`
	AITitle       string          `json:"aiTitle"`
	Content       json.RawMessage `json:"content"`
	Message       *struct {
		Model   string          `json:"model"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Attachment *struct {
		Type   string          `json:"type"`
		Prompt json.RawMessage `json:"prompt"`
		Meta   bool            `json:"isMeta"`
		Origin *claudeOrigin   `json:"origin"`
	} `json:"attachment"`
}

type claudeOrigin struct {
	Kind string `json:"kind"`
}

// asker says who is speaking in the person's place. Only a person's own words may be shown as a person's: programs, other
// agents and the main agent write there too.
func (r *claudeRecord) asker(meta bool, from *claudeOrigin) string {
	switch {
	case meta || from != nil && from.Kind != "" && from.Kind != "human":
		return "note"
	case r.Side || r.ParentTool != "":
		return "main"
	}
	return "person"
}

func (r *claudeRecord) session() string {
	if r.SessionID != "" {
		return r.SessionID
	}
	return r.StreamSession
}

// known says whether this is a Claude Code record at all.
func (r *claudeRecord) known() bool {
	return r.Type != "" && (r.session() != "" || r.Message != nil || r.Type == "summary")
}

type claudeBlock struct {
	Type     string          `json:"type"`
	Text     string          `json:"text"`
	Thinking string          `json:"thinking"`
	Name     string          `json:"name"`
	Input    json.RawMessage `json:"input"`
	Content  json.RawMessage `json:"content"`
}

// claude adds one record to the conversation. at is used when the record has no time of its own.
func (c *conv) claude(r *claudeRecord, at string) {
	if r.Timestamp != "" {
		at = r.Timestamp
	}
	if c.Session == "" {
		c.Session = r.session()
	}
	if c.Project == "" {
		c.Project = r.CWD
	}
	if r.Branch != "" && r.Branch != "HEAD" {
		c.Branch = r.Branch
	}
	switch r.Type {
	case "user", "assistant":
		if r.Message == nil {
			c.line(nil, "")
			return
		}
		if m := r.Message.Model; m != "" && m != "<synthetic>" {
			c.Model = m
		}
		who := "agent"
		if r.Type == "user" {
			who = r.asker(r.Meta || r.Compact, r.Origin)
		}
		ms, why := c.blocks(r.Message.Content, who, at, r.ParentTool != ""), ""
		if len(ms) == 0 && strings.Contains(string(r.Message.Content), "thinking") {
			why = "thoughts the agent's maker keeps hidden (there is no text in the file)"
		}
		c.line(ms, why)
	case "system":
		if t := text(r.Content); t != "" {
			c.line([]Message{{Who: "note", At: at, Text: t}}, "")
			return
		}
		c.line(nil, "status lines the agent keeps for itself (system)")
	case "attachment":
		if r.Attachment != nil && r.Attachment.Type == "queued_command" {
			c.line(c.blocks(r.Attachment.Prompt, r.asker(r.Attachment.Meta, r.Attachment.Origin), at, false), "")
			return
		}
		c.line(nil, "status lines the agent keeps for itself (attachment)")
	case "summary", "custom-title", "ai-title":
		if r.CustomTitle != "" {
			c.title = r.CustomTitle
		} else if t := r.AITitle + r.Summary; t != "" && c.title == "" {
			c.title = t
		}
		c.line(nil, "title lines (used as the conversation's title)")
	case "stream_event", "result":
		c.line(nil, repeatsWhy)
	default:
		c.line(nil, "status lines the agent keeps for itself ("+short(r.Type, 40)+")")
	}
}

// blocks turns a message's content, plain text or a list of parts, into messages.
func (c *conv) blocks(raw json.RawMessage, who, at string, helper bool) []Message {
	switch {
	case len(raw) == 0 || string(raw) == "null":
		return nil
	case raw[0] == '"':
		var s string
		decode(raw, &s)
		if strings.TrimSpace(s) == "" {
			return nil
		}
		return []Message{{Who: who, At: at, Text: s, Helper: helper}}
	case raw[0] != '[':
		return []Message{{Who: "output", At: at, Text: string(raw), Helper: helper}} // a shape not seen before: kept whole
	}
	var out []Message
	var parts []claudeBlock
	if decode(raw, &parts) != nil {
		return []Message{{Who: "output", At: at, Text: string(raw), Helper: helper}}
	}
	for i, b := range parts {
		m := Message{Who: who, At: at, Helper: helper}
		switch b.Type {
		case "text", "input_text", "output_text", "summary_text", "reasoning_text":
			m.Text = b.Text
		case "thinking":
			m.Who, m.Text = "thinking", b.Thinking
		case "redacted_thinking", "encrypted_content":
			continue
		case "tool_use", "server_tool_use", "mcp_tool_use":
			m.Who, m.Tool, m.Text = "tool", b.Name, string(b.Input)
		case "tool_result", "web_search_tool_result", "web_fetch_tool_result", "mcp_tool_result":
			m.Who, m.Text = "result", c.resultText(b.Content)
		case "image", "document", "input_image", "audio", "input_audio":
			c.lost[picturesWhy]++
			m.Text = "[" + strings.TrimPrefix(b.Type, "input_") + ", not moved]"
		default: // a kind not seen before: kept whole
			var whole []json.RawMessage
			decode(raw, &whole)
			m.Who, m.Text = "note", string(whole[i])
		}
		if m.Text != "" || m.Who == "result" {
			out = append(out, m)
		}
	}
	return out
}

func (c *conv) resultText(raw json.RawMessage) string {
	var out []string
	for _, m := range c.blocks(raw, "result", "", false) {
		out = append(out, m.Text)
	}
	return strings.Join(out, "\n")
}

// text is the plain text of a JSON string, or "".
func text(raw json.RawMessage) (s string) {
	decode(raw, &s)
	return strings.TrimSpace(s)
}

// decode reads JSON quickly, and again patiently when a field has a type we did not expect: the other fields still count.
func decode(b []byte, v any) error {
	if jsonv2.Unmarshal(b, v, jsontext.AllowInvalidUTF8(true), jsontext.AllowDuplicateNames(true)) == nil {
		return nil
	}
	return json.Unmarshal(b, v)
}

// ---- Codex: what `codex exec --json` and its SDK print ----

type codexEvent struct {
	Type     string          `json:"type"`
	ThreadID string          `json:"thread_id"`
	Item     json.RawMessage `json:"item"`
	Message  string          `json:"message"`
	Error    *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func (e *codexEvent) known() bool {
	head, _, _ := strings.Cut(e.Type, ".")
	return e.Type == "error" || head == "thread" || head == "turn" || (head == "item" && len(e.Item) > 0)
}

func (c *conv) codex(e *codexEvent, at string) {
	if e.ThreadID != "" && c.Session == "" {
		c.Session = e.ThreadID
	}
	why := "status lines the agent keeps for itself (" + short(e.Type, 40) + ")"
	switch {
	case e.Type == "item.started" || e.Type == "item.updated":
		c.line(nil, repeatsWhy)
	case e.Type == "error" && e.Message != "":
		c.line([]Message{{Who: "note", At: at, Text: e.Message}}, "")
	case e.Error != nil && e.Error.Message != "":
		c.line([]Message{{Who: "note", At: at, Text: e.Error.Message}}, "")
	case e.Type != "item.completed":
		c.line(nil, why)
	default:
		var it struct {
			Type, Text, Message, Command, Query string
			Output                              string `json:"aggregated_output"`
		}
		json.Unmarshal(e.Item, &it)
		switch it.Type {
		case "agent_message":
			c.line(said("agent", at, it.Text), "")
		case "reasoning":
			c.line(said("thinking", at, it.Text), "")
		case "error":
			c.line(said("note", at, it.Message), "")
		case "command_execution":
			c.line([]Message{{Who: "tool", Tool: "command", At: at, Text: it.Command}, {Who: "result", At: at, Text: it.Output}}, "")
		case "web_search":
			c.line([]Message{{Who: "tool", Tool: "web_search", At: at, Text: it.Query}}, "")
		default: // file_change, mcp_tool_call, todo_list and newer kinds: whole, as written
			c.line([]Message{{Who: "tool", Tool: it.Type, At: at, Text: string(e.Item)}}, "")
		}
	}
}

func said(who, at, s string) []Message {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return []Message{{Who: who, At: at, Text: s}}
}
