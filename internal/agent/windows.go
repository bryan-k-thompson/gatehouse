package agent

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Commands for PowerShell and cmd are read here, in the same way on every computer: \ parts folders, and C:\ is a
// place outside the copy unless the copy is there.

var (
	reWindows = regexp.MustCompile(`(?i)(^|[\s;|&({"'])(get|set|remove|new|copy|move|test|write|out|invoke|start|stop|restart|select|add|clear|rename|expand|compress|join|split|resolve|convert|import|export|convertto|convertfrom|measure|where|foreach|sort|group|format|push|pop|tee|enable|disable|register|unregister|unblock)-(item|itemproperty|content|childitem|location|object|string|path|file|host|output|error|null|webrequest|restmethod|expression|command|process|service|date|random|filehash|json|csv|archive|table|list|variable|executionpolicy|localuser|scheduledtask|module|eventlog|acl|warning|computer|sleep|member|help|guid|netfirewallrule|psdrive|computerinfo|volume|disk|partition)(\s|$|[;|)}])` +
		`|(^|[\s"'=(])[a-z]:\\|(^|[\s"'=(])\.\.?\\[\w.*]|\$env:|%[A-Z_]{4,}%|^\s*(del|erase|rd|rmdir|copy|xcopy|robocopy|move|type|md|ren)\s+[^|]*(\s/[a-z]\b|\w\\)|^\s*(dir|findstr|del|type|copy|move|where)\s+/[a-z]\b|^\s*&\s*[$"'.]|^\s*\[[a-z.]+\]::|^\s*(iex|iwr|irm)\s|^\s*\$\w+\s*=\s`)
	reSwitch = regexp.MustCompile(`^/[A-Za-z?]{1,4}(:.*)?$`)
	reCast   = regexp.MustCompile(`(?i)^\[(math|string|int|int32|long|double|bool|char|datetime|timespan|guid|regex|version|array|ordered|void|pscustomobject|system\.io\.path|system\.guid|system\.math|environment\]::(newline|osversion|processorcount))\b`)
	reLoose  = regexp.MustCompile(`(?i)\$\{?env:(\w+)\}?|%(\w+)%`)
	flow     = words(`if else elseif foreach while do try catch finally function param return throw in switch begin process end filter`)
)

type segment struct {
	words []string
	piped bool
	run   bool // after the call operator &
}

// segments cuts a line into commands. Blocks and brackets count as commands of their own: what is in them runs too.
func segments(line string) (out []segment) {
	var cur segment
	var word strings.Builder
	has := false
	endWord := func() {
		if has {
			cur.words = append(cur.words, word.String())
		}
		word.Reset()
		has = false
	}
	end := func(piped bool) {
		endWord()
		if len(cur.words) > 0 {
			out = append(out, cur)
		}
		cur = segment{piped: piped}
	}
	for i := 0; i < len(line); i++ {
		switch ch := line[i]; ch {
		case '\'', '"':
			has = true
			for i++; i < len(line) && line[i] != ch; i++ {
				word.WriteByte(line[i])
			}
		case '`':
			if i+1 < len(line) {
				i++
				if line[i] != '\n' && line[i] != '\r' {
					word.WriteByte(line[i])
				}
			}
		case ' ', '\t', '\r':
			endWord()
		case ';', '\n', '{', '}', '(', ')':
			end(false)
		case '|':
			end(i+1 >= len(line) || line[i+1] != '|')
		case '&':
			if i+1 < len(line) && line[i+1] == '&' {
				i++
				end(false)
			} else if strings.HasSuffix(word.String(), ">") { // 2>&1
				i++
			} else {
				end(false)
				cur.run = true
			}
		default:
			has = true
			word.WriteByte(ch)
		}
	}
	end(false)
	return out
}

func (r *reading) windows(line string) bool {
	in := input{}
	for _, s := range segments(line) {
		if !s.piped && !(len(s.words) > 0 && (strings.EqualFold(s.words[0], "remove-item") || s.words[0] == "$_")) {
			in = input{}
		}
		if r.windowsCall(s, in) {
			return true
		}
		if len(s.words) > 0 {
			switch strings.ToLower(s.words[0]) {
			case "get-childitem", "gci", "dir", "ls":
				in = input{list: true, sample: r.windowsList(s.words[1:])}
				r.vars["_"] = in.sample
			case "where-object", "?", "select-object", "sort-object", "foreach-object", "%", "where":
			default:
				if strings.HasPrefix(strings.ToLower(s.words[0]), "invoke-") || strings.ToLower(s.words[0]) == "iwr" {
					in = input{}
				}
			}
		}
	}
	return false
}

// windowsList gives one path that stands for what Get-ChildItem lists.
func (r *reading) windowsList(args []string) string {
	root, name := ".", ""
	for i, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}
		if i > 0 && words(`-filter -include`)[strings.ToLower(args[i-1])] {
			name = strings.Trim(a, "*")
		} else if i == 0 || !words(`-exclude -depth -erroraction`)[strings.ToLower(args[i-1])] {
			root = r.windowsWord(a)
		}
	}
	if name == "" {
		return root
	}
	return strings.TrimSuffix(root, "/") + "/found" + name
}

// windowsWord writes a word the way the rest of the rules read it.
func (r *reading) windowsWord(w string) string {
	w = reLoose.ReplaceAllStringFunc(w, func(s string) string {
		switch name := strings.ToUpper(strings.Trim(s[strings.Index(s, ":")+1:], "%{}$")); name {
		case "USERPROFILE", "APPDATA", "LOCALAPPDATA", "HOMEPATH", "HOMEDRIVE", "HOME", "PROGRAMDATA", "SYSTEMROOT", "WINDIR", "SYSTEMDRIVE", "ONEDRIVE", "PUBLIC":
			return "$HOME"
		case "TEMP", "TMP":
			return os.TempDir()
		case "CD":
			return "."
		default:
			return "$" + name
		}
	})
	w = strings.NewReplacer("$PSScriptRoot", ".", "$pwd", ".", "$PWD", ".").Replace(w)
	for name, v := range r.vars {
		if !strings.HasPrefix(name, "_") || name == "_" {
			if w == "$"+name || strings.HasPrefix(w, "$"+name+`\`) || strings.HasPrefix(w, "$"+name+"/") || name == "_" && strings.HasPrefix(w, "$_.") {
				w = v + strings.TrimPrefix(strings.TrimPrefix(w, "$"+name), ".FullName")
			}
		}
	}
	return strings.ReplaceAll(w, `\`, "/")
}

func (r *reading) windowsCall(s segment, in input) bool {
	args := s.words
	for len(args) > 0 && flow[strings.ToLower(args[0])] {
		args = args[1:]
	}
	if len(args) == 0 {
		return false
	}
	first := args[0]
	if first == "" {
		return s.run && !r.told
	}
	switch {
	case strings.HasPrefix(first, "$"):
		if s.run {
			return !r.told
		}
		name, v, set := strings.Cut(first, "=")
		rest := args[1:]
		if !set && len(rest) > 0 && (rest[0] == "=" || rest[0] == "+=") {
			set, rest = true, rest[1:]
		}
		if !set {
			return secretVar(strings.ToUpper(strings.ReplaceAll(first, "$env:", "$"))) && strings.Contains(strings.ToLower(first), "$env:")
		}
		if v != "" {
			rest = append([]string{v}, rest...)
		}
		name = strings.TrimPrefix(name, "$")
		if len(rest) == 1 && !strings.HasPrefix(rest[0], "$") && !strings.Contains(rest[0], "-") {
			r.vars[name] = r.windowsWord(rest[0])
			return false
		}
		delete(r.vars, name)
		return r.windowsCall(segment{words: rest}, in)
	case strings.HasPrefix(first, "["):
		return !reCast.MatchString(first)
	case strings.HasPrefix(first, "-") || strings.HasPrefix(first, "@") || strings.HasPrefix(first, ".") && len(first) > 1 && first[1] != '\\' && first[1] != '/' && first[1] != '.', first[0] >= '0' && first[0] <= '9', first == ",":
		return false // the rest of an expression
	case strings.Contains(first, "=") || len(args) > 1 && args[1] == "=":
		return false
	case !s.run && len(args) == 1 && (strings.Contains(first, " ") || reSource.MatchString(first) && !strings.ContainsAny(first, `/\`)):
		return false // a text
	}
	name := strings.ToLower(filepath.Base(strings.ReplaceAll(first, `\`, "/")))
	var out []string
	for i, a := range args {
		if i > 0 && !shells[strings.TrimSuffix(name, ".exe")] && reSwitch.MatchString(a) && len(args) > 1 {
			continue
		}
		if a == ">" || a == ">>" || strings.HasPrefix(a, "2>") {
			continue
		}
		if shells[strings.TrimSuffix(name, ".exe")] && i > 0 {
			out = append(out, a) // read again later
			continue
		}
		out = append(out, r.windowsWord(a))
	}
	if strings.HasSuffix(strings.ToLower(out[0]), ".ps1") {
		return r.runs(out[0], "powershell") || r.outsideAny(out[1:])
	}
	return r.call(out, in)
}
