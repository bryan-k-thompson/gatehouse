package agent

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

var (
	languages = map[string]string{"python": "Python", "node": "Node", "perl": "Perl", "ruby": "Ruby", "php": "PHP", "bash": "shell", "sh": "shell", "zsh": "shell"}
	reDull    = regexp.MustCompile(`^\s*($|import\b|from\s+\S+\s+import\b|const\b.*\brequire\(|use\b|require\b|#!|set\s+-|["']{3}|['"]use strict)`)
)

func oneLine(s string) string {
	return clip(firstLine(visible(head(strings.TrimSpace(s), 2000))), 200)
}

// short tells an act apart from others in one line. For most the first line does. A program typed on the line begins
// the same every time, so there it is what the agent says it is for, or its first line that says something.
func (a act) short() string {
	first := firstLine(a.detail)
	if a.kind != "command" {
		return first
	}
	lang, text := typedProgram(a.command)
	if lang == "" {
		if says := oneLine(a.says); says != "" && strings.Contains(strings.TrimSpace(a.detail), "\n") {
			return clip(first, 90) + " … (" + says + ")"
		}
		return first
	}
	lines, telling := strings.Split(strings.Trim(text, "\n"), "\n"), oneLine(a.says)
	for _, l := range lines {
		if telling == "" && !reDull.MatchString(l) {
			telling = strings.TrimSpace(strings.TrimLeft(l, "#/ \t"))
		}
	}
	size := ""
	if len(lines) > 1 {
		size = fmt.Sprintf(" (%d lines)", len(lines))
	}
	if telling == "" {
		telling = strings.TrimSpace(lines[0])
	}
	return "a " + lang + " script" + size + ": " + telling
}

// typedProgram finds the first program written out on a command line: its language and its text.
func typedProgram(line string) (lang, text string) {
	if len(line) > detailLimit {
		return "", ""
	}
	f, err := syntax.NewParser().Parse(strings.NewReader(line), "")
	if err != nil {
		return "", ""
	}
	syntax.Walk(f, func(n syntax.Node) bool {
		s, ok := n.(*syntax.Stmt)
		if !ok || lang != "" {
			return lang == ""
		}
		c, ok := s.Cmd.(*syntax.CallExpr)
		if !ok {
			return true
		}
		for i, w := range c.Args {
			name := strings.TrimRight(strings.TrimSuffix(filepath.Base(literal(w)), ".exe"), "0123456789.")
			l := languages[name]
			if l == "" {
				continue
			}
			for j, a := range c.Args[i+1:] {
				switch word := literal(a); {
				case (word == "-c" && (l == "Python" || l == "shell") || word == "-e" && l != "Python" && l != "shell" || word == "-r" && l == "PHP") && i+j+2 < len(c.Args):
					if body := literal(c.Args[i+j+2]); body != "" && (l != "shell" || strings.Contains(body, "\n")) {
						lang, text = l, body
					}
					return false
				case word == "" || !strings.HasPrefix(word, "-"):
					return false // a file of its own
				}
				if literal(a) == "-" {
					break
				}
			}
			for _, d := range s.Redirs {
				if d.Op == syntax.Hdoc || d.Op == syntax.DashHdoc {
					lang, text = l, literal(d.Hdoc)
				}
			}
			return false
		}
		return true
	})
	if strings.TrimSpace(text) == "" {
		return "", ""
	}
	return lang, text
}
