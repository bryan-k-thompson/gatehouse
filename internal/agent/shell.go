package agent

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// dangerousCommand reads the line as a shell would. What it cannot read counts as dangerous.
func (g *gate) dangerousCommand(line, cwd string) (bad bool) {
	defer func() {
		if recover() != nil { // a mistake in these rules must not end the run, nor let the command through
			bad = true
		}
	}()
	return newReading(g, cwd).line(line)
}

func newReading(g *gate, cwd string) *reading {
	if cwd == "" {
		cwd = g.dir
	}
	return &reading{g: g, cwd: resolve(cwd, g.dir), vars: map[string]string{}, funcs: map[string]*syntax.Stmt{}, files: &files{wrote: map[string]*string{}, made: map[string]bool{}}}
}

// reading follows one command line: where it is, what its variables hold, and which files it has made.
type reading struct {
	g         *gate
	cwd, prev string
	venv      bool // inside the project's own Python environment
	told      bool // reading a script of the project, not what the agent typed: only what is plainly dangerous counts
	sure      bool // everything must be known as ordinary, scripts of the project too (see known.go)
	maybe     bool // in a part that may not run
	depth     int
	vars      map[string]string
	funcs     map[string]*syntax.Stmt
	files     *files
}

type files struct {
	wrote map[string]*string // files written on this line; nil when the text is not known
	edits []string           // what was put into build files by editing them in place
	made  map[string]bool    // new places in the temporary folder
	murky bool               // something was downloaded or decoded on this line
}

// input is what a command gets to read: its text when that is known, and a sample when it is a list of paths.
type input struct {
	text        string
	given, list bool
	typed       bool // written out on the line itself, with nothing in it that the shell fills in
	sample      string
}

func (r *reading) line(line string) bool {
	if r.depth++; r.depth > 8 {
		return true
	}
	defer func() { r.depth-- }()
	if reWindows.MatchString(line) && !strings.Contains(line, "<<") {
		return r.sure || r.windows(line) // no sandbox there, so nothing to be sure about
	}
	f, err := syntax.NewParser().Parse(strings.NewReader(line), "")
	if err != nil {
		return !r.told
	}
	return r.all(f.Stmts)
}

// asTyped: is there nothing in it that the shell fills in?
func asTyped(w *syntax.Word) bool {
	if w == nil {
		return false
	}
	for _, p := range w.Parts {
		if _, ok := p.(*syntax.Lit); !ok {
			return false
		}
	}
	return true
}

// sub is a shell of its own: what it sets or where it goes does not change this one.
func (r *reading) sub() *reading {
	c := *r
	c.vars = map[string]string{}
	for k, v := range r.vars {
		c.vars[k] = v
	}
	return &c
}

func (r *reading) all(list []*syntax.Stmt) bool {
	for _, s := range list {
		if r.stmt(s, input{}) {
			return true
		}
	}
	return false
}

func (r *reading) apart(list ...*syntax.Stmt) bool { return r.sub().all(list) }

// perhaps reads a part that may not run.
func (r *reading) perhaps(list ...*syntax.Stmt) bool {
	was := r.maybe
	r.maybe = true
	bad := r.all(list)
	r.maybe = was
	return bad
}

func (r *reading) stmt(s *syntax.Stmt, in input) bool {
	var to []string // files this command writes
	for _, d := range s.Redirs {
		switch d.Op {
		case syntax.Hdoc, syntax.DashHdoc:
			in = input{text: r.lit(d.Hdoc), given: true, typed: asTyped(d.Hdoc)}
			if r.inside(d.Hdoc) {
				return true
			}
		case syntax.WordHdoc:
			in = input{text: r.lit(d.Word), given: true}
		case syntax.DplOut, syntax.DplIn: // 2>&1
		default:
			f := r.lit(d.Word)
			if r.outside(f) || d.Op == syntax.RdrIn && (r.secret(f) || r.sure && reUnseen.MatchString(f)) || d.Op != syntax.RdrIn && strings.HasPrefix(f, "$") && !r.told {
				return true
			}
			if d.Op == syntax.RdrIn {
				if text, ok := r.text(f); ok {
					in = input{text: text, given: true}
				} else {
					in = input{}
				}
			} else if d.N == nil || d.N.Value == "1" {
				to = append(to, f)
			}
		}
		if r.inside(d.Word) {
			return true
		}
	}
	bad := r.command(s.Cmd, in)
	for _, f := range to {
		text, known := r.says(s, in)
		if c, ok := s.Cmd.(*syntax.CallExpr); ok && !known && !r.files.murky && len(c.Args) > 0 && words(`jq sed awk`)[r.lit(c.Args[0])] {
			for _, w := range c.Args {
				text += r.lit(w) + "\n" // all that it can add to what was there
			}
			known = true
		}
		r.writes(f, text, known)
	}
	return bad
}

func (r *reading) command(c syntax.Command, in input) bool {
	switch c := c.(type) {
	case nil:
		return false
	case *syntax.CallExpr:
		if r.sets(c.Assigns) {
			return true
		}
		var args []string
		for _, w := range c.Args {
			if r.inside(w) {
				return true
			}
			args = append(args, r.words(w)...)
		}
		return r.call(args, in)
	case *syntax.BinaryCmd:
		if c.Op == syntax.Pipe || c.Op == syntax.PipeAll {
			if r.sub().stmt(c.X, in) {
				return true
			}
			text, known := r.says(c.X, in)
			next := input{text: text, given: known}
			next.sample, next.list = r.lists(c.X)
			return r.sub().stmt(c.Y, next)
		}
		return r.stmt(c.X, input{}) || r.perhaps(c.Y)
	case *syntax.Subshell:
		return r.apart(c.Stmts...)
	case *syntax.Block:
		return r.all(c.Stmts)
	case *syntax.IfClause:
		for ; c != nil; c = c.Else {
			if r.all(c.Cond) || r.perhaps(c.Then...) {
				return true
			}
		}
		return false
	case *syntax.WhileClause:
		for _, s := range c.Cond {
			if r.stmt(s, in) {
				return true
			}
		}
		return r.perhaps(c.Do...)
	case *syntax.ForClause:
		return r.loop(c)
	case *syntax.CaseClause:
		for _, i := range c.Items {
			if r.perhaps(i.Stmts...) {
				return true
			}
		}
		return r.inside(c.Word)
	case *syntax.FuncDecl:
		r.funcs[c.Name.Value] = c.Body
		return false
	case *syntax.TimeClause:
		return c.Stmt != nil && r.stmt(c.Stmt, in)
	case *syntax.DeclClause:
		names := 0
		for _, a := range c.Args {
			if a.Name != nil || a.Value != nil && !strings.HasPrefix(r.lit(a.Value), "-") {
				names++
			}
			if a.Value != nil && strings.HasPrefix(r.lit(a.Value), "-") && strings.ContainsAny(r.lit(a.Value), "fF") {
				names++ // functions
			}
		}
		return names == 0 || r.inside(c) || r.sets(c.Args) // without a name it prints them all
	case *syntax.TestClause, *syntax.ArithmCmd, *syntax.LetClause:
		return r.inside(c)
	}
	return true
}

func (r *reading) loop(c *syntax.ForClause) bool {
	it, ok := c.Loop.(*syntax.WordIter)
	if !ok || r.inside(c.Loop) {
		return r.inside(c.Loop) || r.perhaps(c.Do...)
	}
	var items []string
	for _, w := range it.Items {
		items = append(items, r.words(w)...)
	}
	if len(items) == 0 || len(items) > 40 {
		items = []string{"$" + it.Name.Value}
	}
	for _, v := range items {
		r.vars[it.Name.Value] = v
		if r.all(c.Do) {
			return true
		}
	}
	return false
}

// sets keeps the values of variables. It is true when one is set that changes which program runs.
func (r *reading) sets(list []*syntax.Assign) bool {
	for _, a := range list {
		if r.inside(a) {
			return true
		}
		if a.Name == nil || a.Value == nil {
			if a.Name != nil && !a.Naked {
				r.vars[a.Name.Value] = ""
			}
			continue
		}
		v := r.lit(a.Value)
		if r.steers(a.Name.Value, v) || r.sure && far(v) {
			return true
		}
		r.set(a.Name.Value, v)
	}
	return false
}

func (r *reading) set(name, v string) {
	if old, ok := r.vars[name]; ok && r.maybe && old != v {
		v = "$" + name // one of the two
	}
	r.vars[name] = v
}

var (
	reSteers    = regexp.MustCompile(`^(LD_.*|DYLD_.*|GIT_.*|BASH_ENV|ENV|PYTHONSTARTUP|NODE_OPTIONS|PERL5OPT|RUBYOPT|PROMPT_COMMAND|DOCKER_HOST)$`)
	reGitNames  = regexp.MustCompile(`^GIT_((AUTHOR|COMMITTER)_(NAME|EMAIL|DATE)|TERMINAL_PROMPT|TRACE.*|OPTIONAL_LOCKS|CEILING_DIRECTORIES|DISCOVERY.*|LFS_SKIP_SMUDGE)$`)
	rePlainWord = regexp.MustCompile(`^(cat|true|false|:|less|more|never|always|auto|[0-9]*)$`)
	reLetters   = regexp.MustCompile(`^\w*$`)
	reLoads     = regexp.MustCompile(`(^|\s)(-r|--require|--import|--loader|--experimental-loader|--eval|-e)\b`)
)

func (r *reading) steers(name, v string) bool {
	switch {
	case name == "PATH" || strings.HasSuffix(name, "LIBRARY_PATH"):
		for _, d := range strings.Split(v, ":") {
			if d != "$PATH" && d != "$"+name && r.outside(d) && !reSystem.MatchString(d+"/") && !reProgram.MatchString(d+"/") {
				return true
			}
		}
		return false
	case name == "NODE_OPTIONS":
		return reLoads.MatchString(v)
	case name == "ENV":
		return !reLetters.MatchString(v)
	case strings.HasPrefix(name, "GIT_") && !strings.Contains(name, "SSH"):
		return !reGitNames.MatchString(name) && !rePlainWord.MatchString(v)
	}
	return reSteers.MatchString(name)
}

// inside reads the commands tucked away in a word, such as $(...) and <(...).
func (r *reading) inside(n syntax.Node) bool {
	bad := false
	if w, ok := n.(*syntax.Word); ok && w == nil {
		return false
	}
	syntax.Walk(n, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.CmdSubst:
			bad = bad || r.apart(n.Stmts...)
			return false
		case *syntax.ProcSubst:
			bad = bad || r.apart(n.Stmts...)
			return false
		}
		return !bad
	})
	return bad
}

// ---- Files on the line ----

func (r *reading) writes(f, text string, known bool) {
	p := resolve(f, r.cwd)
	if !known {
		r.files.wrote[p] = nil
		return
	}
	if old := r.files.wrote[p]; old != nil {
		text = *old + "\n" + text
	}
	r.files.wrote[p] = &text
}

// text is what a file holds: as written on this line, or as it is on disk.
func (r *reading) text(f string) (string, bool) {
	p := resolve(f, r.cwd)
	if t, ok := r.files.wrote[p]; ok {
		if t == nil {
			return "", false
		}
		return *t, true
	}
	if !r.g.inside(p) && !r.g.temporary(p) || looksSecret(p) {
		return "", false
	}
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 1<<18 {
		return "", false
	}
	b, err := os.ReadFile(p)
	return string(b), err == nil && !strings.Contains(string(b), "\x00")
}

// says is what a command prints, when that can be known without running it.
func (r *reading) says(s *syntax.Stmt, in input) (string, bool) {
	c, ok := s.Cmd.(*syntax.CallExpr)
	if !ok || len(c.Args) == 0 {
		return "", false
	}
	for _, d := range s.Redirs {
		if d.Op == syntax.Hdoc || d.Op == syntax.DashHdoc {
			in = input{text: r.lit(d.Hdoc), given: true}
		}
	}
	var args []string
	for _, w := range c.Args {
		args = append(args, r.words(w)...)
	}
	if len(args) == 0 {
		return "", false
	}
	rest := args[1:]
	switch args[0] {
	case "echo", "printf":
		for len(rest) > 0 && len(rest[0]) == 2 && rest[0][0] == '-' {
			rest = rest[1:]
		}
		text := strings.Join(rest, " ")
		if args[0] == "printf" && len(rest) > 1 {
			text = rest[0]
			for _, a := range rest[1:] {
				if !strings.Contains(text, "%s") {
					text += rest[0]
				}
				text = strings.Replace(text, "%s", a, 1)
			}
		}
		return strings.NewReplacer(`\n`, "\n", `\t`, "\t").Replace(text), !strings.Contains(text, `\x`) && !strings.Contains(text, `\0`)
	case "cat", "tee":
		if in.given && (args[0] == "tee" || len(rest) == 0) {
			return in.text, true
		}
		if args[0] == "cat" && len(rest) == 1 {
			return r.text(rest[0])
		}
	}
	return "", false
}

// lists gives one path that stands for all those a command prints, when it lists files of the copy.
func (r *reading) lists(s *syntax.Stmt) (string, bool) {
	switch c := s.Cmd.(type) {
	case *syntax.BinaryCmd:
		if c.Op == syntax.Pipe {
			if y, ok := c.Y.Cmd.(*syntax.CallExpr); ok && len(y.Args) > 0 && words(`grep head tail sort uniq rg tr`)[r.lit(y.Args[0])] {
				return r.lists(c.X)
			}
		}
	case *syntax.CallExpr:
		var args []string
		for _, w := range c.Args {
			args = append(args, r.words(w)...)
		}
		return r.listed(args)
	}
	return "", false
}

func (r *reading) listed(args []string) (string, bool) {
	if len(args) == 0 {
		return "", false
	}
	line := strings.Join(args, " ")
	switch args[0] {
	case "find", "fd":
		root := r.roots(args[0], args[1:])[0]
		if f := r.finds(args[1:]); f != "" {
			return strings.TrimSuffix(root, "/") + "/" + f, true
		}
		return root, true
	case "ls", "echo", "printf":
		for _, a := range args[1:] {
			if !strings.HasPrefix(a, "-") && !strings.Contains(a, "%") {
				return a, true
			}
		}
		return ".", true
	case "grep", "rg", "ag":
		if strings.Contains(line, " -l") || strings.Contains(line, "l ") || strings.Contains(line, "--files") {
			return "./found", true
		}
	case "git":
		if strings.Contains(line, "ls-files") || strings.Contains(line, "--name-only") || strings.Contains(line, "diff-tree") {
			return "./found", true
		}
	case "lsof":
		return "$pid", true
	case "pgrep":
		c := &prog{reading: r, name: "pkill", args: args[1:]}
		for _, a := range c.args {
			if !strings.HasPrefix(a, "-") {
				c.plain = append(c.plain, a)
			}
		}
		if len(c.plain) > 0 && !c.stops() {
			return "$pid", true
		}
	}
	return "", false
}

// ---- Words ----

// words gives a word's values: braces worked out, and an unquoted variable split where it has spaces.
func (r *reading) words(w *syntax.Word) []string {
	t := r.lit(w)
	if len(w.Parts) == 1 {
		if _, ok := w.Parts[0].(*syntax.ParamExp); ok && (t == "" || strings.ContainsAny(t, " \t\n")) {
			return strings.Fields(t)
		}
	}
	if reRange.MatchString(t) {
		return []string{reRange.ReplaceAllString(t, "1")}
	}
	if !strings.Contains(t, "{") || !strings.Contains(t, ",") || len(t) > 500 {
		return []string{t}
	}
	c := *w
	syntax.SplitBraces(&c)
	var out []string
	for _, e := range expand.Braces(&c) {
		out = append(out, r.lit(e))
	}
	return out
}

var reRange = regexp.MustCompile(`\{[0-9a-z]+\.\.[0-9a-z]+(\.\.[0-9]+)?\}`)

// lit is a word as the shell would see it, with $NAME left where a value is only known when it runs.
func (r *reading) lit(w *syntax.Word) string {
	if w == nil {
		return ""
	}
	var b strings.Builder
	var add func(parts []syntax.WordPart, quoted bool)
	add = func(parts []syntax.WordPart, quoted bool) {
		for _, p := range parts {
			switch p := p.(type) {
			case *syntax.Lit:
				b.WriteString(unescape(p.Value, quoted))
			case *syntax.SglQuoted:
				if p.Dollar && strings.Contains(p.Value, `\`) {
					if s, err := strconv.Unquote(`"` + strings.ReplaceAll(p.Value, `"`, `\"`) + `"`); err == nil {
						b.WriteString(s)
						continue
					}
				}
				b.WriteString(p.Value)
			case *syntax.DblQuoted:
				add(p.Parts, true)
			case *syntax.ParamExp:
				b.WriteString(r.value(p))
			case *syntax.CmdSubst:
				b.WriteString(r.printed(p))
			case *syntax.ArithmExp:
				b.WriteString("1")
			default:
				b.WriteString("$?")
			}
		}
	}
	add(w.Parts, false)
	return b.String()
}

// value is what a variable holds: known when this line set it.
func (r *reading) value(p *syntax.ParamExp) string {
	if p.Param == nil {
		return "$?"
	}
	name := p.Param.Value
	if p.Length || name == "RANDOM" || name == "$" || name == "#" || name == "SECONDS" || name == "LINENO" {
		return "1"
	}
	v, ok := r.vars[name]
	switch {
	case ok:
	case name == "PWD":
		v = r.cwd
	case name == "TMPDIR" || name == "TMP" || name == "TEMP":
		v = os.TempDir()
	default:
		v = "$" + name
	}
	if p.Exp != nil {
		switch p.Exp.Op {
		case syntax.AlternateUnset, syntax.AlternateUnsetOrNull:
			return r.lit(p.Exp.Word)
		case syntax.DefaultUnset, syntax.DefaultUnsetOrNull, syntax.AssignUnset, syntax.AssignUnsetOrNull:
			if v == "" {
				return r.lit(p.Exp.Word)
			}
		case syntax.RemSmallSuffix, syntax.RemLargeSuffix, syntax.ErrorUnset, syntax.ErrorUnsetOrNull:
		case syntax.RemLargePrefix:
			if r.lit(p.Exp.Word) == "*/" && !strings.HasPrefix(v, "$") {
				return filepath.Base(v)
			}
			return "$" + name
		default:
			return "$" + name
		}
	}
	if p.Repl != nil || p.Slice != nil || p.Excl {
		return "$" + name
	}
	return v
}

// printed is what $(...) stands for, for the few commands whose answer is known.
func (r *reading) printed(c *syntax.CmdSubst) string {
	if len(c.Stmts) != 1 {
		return "$?"
	}
	call, ok := c.Stmts[0].Cmd.(*syntax.CallExpr)
	if !ok {
		if s, ok := r.lists(c.Stmts[0]); ok && (!r.sure || s == "$pid") {
			return s
		}
		return "$?"
	}
	var args []string
	for _, w := range call.Args {
		args = append(args, r.lit(w))
	}
	line := strings.Join(args, " ")
	switch {
	case line == "pwd":
		return r.cwd
	case line == "git rev-parse --show-toplevel":
		return r.g.dir
	case len(args) > 0 && args[0] == "mktemp":
		p := filepath.Join(resolve(os.TempDir(), ""), "made-on-this-line")
		if last := args[len(args)-1]; len(args) > 1 && !strings.HasPrefix(last, "-") {
			if p = resolve(last, r.cwd); strings.Contains(line, " -t") || strings.Contains(line, " -p") {
				p = filepath.Join(resolve(os.TempDir(), ""), filepath.Base(last))
			}
		}
		if r.g.temporary(p) {
			r.files.made[p] = true
		}
		return p
	case len(args) == 2 && args[0] == "cat" && !r.outside(args[1]):
		return "$from-file"
	case len(args) == 2 && args[0] == "dirname" && !strings.HasPrefix(args[1], "$"):
		return filepath.Dir(args[1])
	case len(args) == 2 && args[0] == "basename" && !strings.HasPrefix(args[1], "$"):
		return filepath.Base(args[1])
	}
	if s, ok := r.listed(args); ok && args[0] != "echo" && args[0] != "printf" && (!r.sure || s == "$pid") {
		return s
	}
	return "$?"
}

func unescape(s string, quoted bool) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && (!quoted || strings.IndexByte("$`\"\\\n", s[i+1]) >= 0) {
			if i++; s[i] == '\n' {
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func words(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

func isDir(p string) bool { st, err := os.Stat(p); return err == nil && st.IsDir() }

// ---- Plain reading ----

var (
	readers    = words(`ls cat head tail wc grep egrep fgrep rg pwd echo printf true false test [ stat file tree uniq cut tr diff cmp basename dirname which nl cd sort jq less more realpath readlink du date`)
	gitReaders = words(`status diff log show ls-files rev-parse blame describe shortlog`)
	reLines    = regexp.MustCompile(`^[0-9,$]+p$`)
	reFindActs = regexp.MustCompile(` -(delete|exec|ok|fprint|fls)`)
)

// onlyReads is true for a plain look at files: nothing in it can write or start another program.
func onlyReads(line string) bool {
	return eachCall(line, func(args []string) bool {
		all := strings.Join(args, " ")
		switch {
		case args[0] == "git":
			return len(args) > 1 && gitReaders[args[1]] && !strings.Contains(all, " --output") && !strings.Contains(all, " --ext-diff")
		case args[0] == "sed":
			return len(args) > 2 && args[1] == "-n" && reLines.MatchString(args[2])
		case args[0] == "sort":
			return !strings.Contains(all, " -o") && !strings.Contains(all, " --")
		case args[0] == "find":
			return !reFindActs.MatchString(all)
		case args[0] == "rg":
			return !strings.Contains(all, " --pre")
		case len(args) == 3 && shells[filepath.Base(args[0])] && reShC.MatchString(args[1]):
			return onlyReads(args[2])
		}
		return readers[args[0]]
	})
}

// eachCall is true when every command on the line passes, and none sets a variable or writes a file.
func eachCall(line string, pass func(args []string) bool) bool {
	f, err := syntax.NewParser().Parse(strings.NewReader(line), "")
	if err != nil {
		return false
	}
	ok := true
	syntax.Walk(f, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.Redirect:
			ok = ok && n.Word != nil && (literal(n.Word) == "/dev/null" || n.Op == syntax.DplOut || n.Op == syntax.RdrIn)
		case *syntax.CallExpr:
			var args []string
			for _, w := range n.Args {
				args = append(args, literal(w))
			}
			ok = ok && len(n.Assigns) == 0 && len(args) > 0 && pass(args)
		case *syntax.DeclClause, *syntax.FuncDecl:
			ok = false
		}
		return ok
	})
	return ok
}

// sweeps is true when a search goes through every file of a folder that holds files with secrets.
func (g *gate) sweeps(line, cwd string) bool {
	found := false
	eachWord(line, func(args []string) {
		all := " " + strings.Join(args, " ")
		if args[0] == "grep" && reDeep.MatchString(all) || args[0] == "rg" && reHidden.MatchString(all) || strings.HasPrefix(all, " git grep") {
			dir := resolve(cwd, g.dir)
			if last := resolve(args[len(args)-1], dir); isDir(last) && g.inside(last) {
				dir = last
			}
			found = found || len(g.secretsIn(dir)) > 0
		}
	})
	return found
}

var (
	reDeep   = regexp.MustCompile(` -[a-zA-Z]*[rR]| --(dereference-)?recursive`)
	reHidden = regexp.MustCompile(` -[a-zA-Z]*[u.]| --(hidden|no-ignore|unrestricted)`)
)

func eachWord(line string, see func(args []string)) {
	if len(line) > detailLimit {
		return
	}
	f, err := syntax.NewParser().Parse(strings.NewReader(unwrap(line)), "")
	if err != nil {
		return
	}
	syntax.Walk(f, func(n syntax.Node) bool {
		if c, ok := n.(*syntax.CallExpr); ok && len(c.Args) > 0 {
			var args []string
			for _, w := range c.Args {
				args = append(args, literal(w))
			}
			see(args)
		}
		return true
	})
}

// unwrap shows the command itself when a tool has put it inside "bash -lc '...'".
func unwrap(line string) string {
	if len(line) > detailLimit {
		return line
	}
	f, err := syntax.NewParser().Parse(strings.NewReader(line), "")
	if err != nil || len(f.Stmts) != 1 || len(f.Stmts[0].Redirs) > 0 {
		return line
	}
	c, ok := f.Stmts[0].Cmd.(*syntax.CallExpr)
	if !ok || len(c.Args) != 3 || len(c.Assigns) > 0 {
		return line
	}
	if !shells[filepath.Base(literal(c.Args[0]))] || !reShC.MatchString(literal(c.Args[1])) {
		return line
	}
	fixed := true
	syntax.Walk(c.Args[2], func(n syntax.Node) bool {
		switch n.(type) {
		case *syntax.ParamExp, *syntax.CmdSubst, *syntax.ArithmExp:
			fixed = false
		}
		return fixed
	})
	if !fixed {
		return line
	}
	return literal(c.Args[2])
}

// literal is a word without knowing any variable.
func literal(w *syntax.Word) string {
	return (&reading{g: &gate{}, cwd: ".", files: &files{made: map[string]bool{}}}).lit(w)
}
