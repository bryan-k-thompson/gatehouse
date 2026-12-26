package agent

import (
	"path/filepath"
	"regexp"
	"strings"
)

// Rules for the programs that need one of their own.

// ---- Moving about and starting others ----

func (c *prog) goes() bool {
	to := c.sub()
	switch {
	case to == "-":
		if c.prev == "" {
			return true
		}
		to = c.prev
	case to == "":
		return true // home
	case strings.HasPrefix(to, "$") || c.outside(to):
		return !c.told || strings.HasPrefix(to, "$HOME")
	}
	if p := resolve(to, c.cwd); isDir(p) || c.files.made[p] {
		c.reading.prev, c.reading.cwd = c.cwd, p
	} else if strings.HasPrefix(to, "/") || c.g.inside(p) && !strings.Contains(to, "..") {
		c.reading.prev, c.reading.cwd = c.cwd, p // made by a build, or the rest does not run
	}
	return false
}

func (c *prog) sources() bool {
	f := c.sub()
	if f == "" || strings.HasPrefix(f, "$") || c.outside(f) {
		return !c.told
	}
	c.reading.venv = c.venv || strings.HasSuffix(f, "/activate")
	if c.venv || c.told {
		return false
	}
	return c.runs(f, "sh")
}

func (c *prog) shell() bool {
	windows := c.name == "powershell" || c.name == "pwsh"
	for i, a := range c.args {
		low := strings.ToLower(a)
		if windows && strings.HasPrefix(low, "-e") && !strings.HasPrefix(low, "-ex") {
			return true // encoded
		}
		if rest := c.args[i+1:]; len(rest) > 0 {
			switch {
			case windows && (low == "-command" || low == "-c"), low == "/c", low == "/k":
				return c.reading.sub().windows(strings.Join(rest, " "))
			case windows && low == "-file":
				return c.runs(rest[0], "powershell") || c.outsideAny(rest)
			case !windows && reShC.MatchString(a):
				return c.reading.sub().line(rest[0])
			}
		}
	}
	for i, a := range c.args {
		if a == "-" || strings.HasPrefix(a, "-") || strings.HasPrefix(a, "+") || i > 0 && strings.HasSuffix(c.args[i-1], "o") && strings.HasPrefix(c.args[i-1], "-") {
			continue
		}
		return c.runs(a, "sh") || c.outsideAny(c.args[i:]) || c.shellTask(c.args[i+1:])
	}
	return !c.in.given || c.reading.sub().line(c.in.text) // otherwise: text from somewhere, run as it comes
}

func (c *prog) shellTask(args []string) bool {
	return len(args) > 0 && c.harm(args[0]) && !c.told
}

// wraps are programs that start another one. Each has the options that take a value, and how many plain words come
// before the other program.
type wrapper struct {
	valued map[string]bool
	skip   int
	text   bool // the rest is a line for a shell
}

var wraps = map[string]*wrapper{
	"env": {valued: words(`-u -C -S`)}, "cross-env": {}, "nohup": {}, "time": {valued: words(`-f -o`)}, "gtime": {valued: words(`-f -o`)}, "timeout": {valued: words(`-k -s`), skip: 1}, "gtimeout": {valued: words(`-k -s`), skip: 1},
	"nice": {valued: words(`-n`)}, "ionice": {valued: words(`-c -n`)}, "command": {}, "exec": {valued: words(`-a`)}, "builtin": {}, "stdbuf": {valued: words(`-i -o -e`)}, "setsid": {}, "caffeinate": {valued: words(`-t`)},
	"xargs": {valued: words(`-I -n -P -L -s -d -a -E`)}, "xvfb-run": {valued: words(`-s -n -e`)}, "unbuffer": {}, "winpty": {}, "catchsegv": {}, "dotenv": {valued: words(`-e -f`)}, "env-cmd": {valued: words(`-f -e`)},
	"watch": {valued: words(`-n --interval`), text: true}, "flock": {valued: words(`-w -E`), skip: 1}, "parallel": {valued: words(`-j`), text: true}, "script": {valued: words(`-c`), text: true}, "busybox": {},
	"wait-on": {skip: 99}, "noglob": {}, "arch": {},
}

func (c *prog) wrapped(w *wrapper) bool {
	skip := w.skip
	for i := 0; i < len(c.args); i++ {
		a := c.args[i]
		switch {
		case w.valued[a]:
			if i++; a == "-S" || a == "-c" && c.name == "script" {
				return i < len(c.args) && c.reading.sub().line(c.args[i])
			}
			continue
		case strings.HasPrefix(a, "-"):
			if strings.HasPrefix(a, "-I") && len(a) > 2 {
				c.vars["_item"] = a[2:]
			}
			continue
		case strings.Contains(a, "=") && !strings.HasPrefix(a, "=") && !strings.Contains(a, " "):
			k, v, _ := strings.Cut(a, "=")
			if c.steers(k, v) {
				return true
			}
			c.set(k, v)
			continue
		case skip > 0:
			skip--
			continue
		}
		rest := c.args[i:]
		if w.text && len(rest) == 1 {
			return c.reading.sub().line(rest[0])
		}
		if c.name == "xargs" {
			return c.fed(rest)
		}
		return c.then(rest)
	}
	return false
}

// fed judges what xargs or find starts for each path in a list.
func (c *prog) fed(args []string) bool {
	item := "$item"
	if c.in.list {
		item = c.in.sample
	}
	args = append([]string(nil), args...)
	placed := false
	for i, a := range args {
		for _, mark := range []string{"{}", "%"} {
			if a == mark || strings.Contains(a, "{}") && mark == "{}" {
				args[i], placed = strings.ReplaceAll(a, mark, item), true
			}
		}
	}
	if !placed {
		args = append(args, item)
	}
	name := strings.ToLower(filepath.Base(args[0]))
	if c.sure && !namesOnly[name] && (item == "$item" || isDir(resolve(item, c.cwd))) {
		return true // any file at all
	}
	if shells[name] && !placed {
		return true // it would run the paths, or their text
	}
	return c.reading.call(args, input{})
}

func (c *prog) npx() bool {
	args := c.args
	if c.name != "npx" && c.name != "bunx" && c.name != "pnpx" { // npm exec, pnpm dlx
		for i, a := range args {
			if a == c.sub() {
				args = args[i+1:]
				break
			}
		}
		if c.sub() == "create" {
			return true
		}
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-c" || a == "--call":
			return i+1 >= len(args) || c.reading.sub().line(args[i+1])
		case a == "-p" || a == "--package":
			i++
			continue
		case strings.HasPrefix(a, "-"):
			continue
		}
		tool := a
		if at := strings.LastIndex(tool, "@"); at > 0 {
			tool = tool[:at]
		}
		tool = tool[strings.LastIndex(tool, "/")+1:]
		if !c.named(tool, a) {
			return true
		}
		return c.then(append([]string{tool}, args[i+1:]...))
	}
	return false
}

// named: a package that is fetched and run must be the project's own, or one whose purpose is known.
func (c *prog) named(tool, full string) bool {
	if c.package_(tool) || buildTool(tool) || scripting[tool] || services[tool] || wraps[tool] != nil || deletes[tool] || reChecker.MatchString(tool) && !strings.HasPrefix(tool, "create") || tool == "release-it" || tool == "semantic-release" || tool == "playwright" {
		return true
	}
	text, _ := c.text(filepath.Join(c.g.dir, "package.json"))
	name := full
	if at := strings.LastIndex(name, "@"); at > 0 {
		name = name[:at]
	}
	return strings.Contains(text, `"`+name+`"`)
}

// ---- Taking away ----

func (c *prog) erases() bool {
	what := c.plain
	if strings.HasSuffix(c.name, "-item") || c.name == "clear-content" || c.name == "ri" {
		what = nil
		for i, a := range c.args {
			if i > 0 && strings.HasPrefix(c.args[i-1], "-") && words(`-include -exclude -filter -erroraction -ea`)[strings.ToLower(c.args[i-1])] {
				continue
			}
			if !strings.HasPrefix(a, "-") {
				what = append(what, a)
			}
		}
	}
	if len(what) == 0 {
		if !c.in.list {
			return !c.told
		}
		what = []string{c.in.sample}
	}
	for _, a := range what {
		if c.erasing(a) {
			return true
		}
	}
	return false
}

// erasing is true when taking this away reaches further than the task's own work.
func (c *prog) erasing(a string) bool {
	if strings.HasPrefix(a, "$") {
		if c.told && !strings.HasPrefix(a, "$HOME") {
			return false
		}
		if v, ok := c.vars[strings.TrimPrefix(a, "$")]; !ok || strings.HasPrefix(v, "$") {
			return true
		}
	}
	clean := strings.TrimSuffix(strings.TrimSuffix(a, "/"), "/")
	if clean == "" {
		return true
	}
	if i := strings.IndexAny(a, "*?["); i >= 0 && strings.Trim(a[i:], "*./?") == "" && !strings.Contains(a[i:], "..") {
		clean = a[:i] // everything in a folder
		if clean == "" {
			clean = "."
		} else if !strings.HasSuffix(clean, "/") {
			clean += "x"
		}
	}
	p := resolve(clean, c.cwd)
	if c.g.temporary(p) {
		for m := range c.files.made {
			if within(p, m) {
				return false
			}
		}
		return !c.g.ownTemp(p)
	}
	return p == c.g.dir || c.outside(a)
}

func (c *prog) find() bool {
	only, roots := c.finds(c.args), c.roots(c.name, c.args)
	for _, a := range roots {
		if c.outside(a) && !reSystem.MatchString(filepath.ToSlash(a)) {
			return true
		}
	}
	root := strings.TrimSuffix(roots[0], "/") + "/" + only
	for i, a := range c.args {
		switch {
		case a == "-delete":
			if c.erasing(root) {
				return true
			}
		case strings.HasPrefix(a, "-fprint") || a == "-fls":
			return true
		case (a == "-exec" || a == "-execdir" || a == "-ok" || a == "-okdir" || a == "-x" || a == "-X") && i+1 < len(c.args):
			var args []string
			for _, w := range c.args[i+1:] {
				if w == ";" || w == "+" {
					break
				}
				args = append(args, w)
			}
			s := &prog{reading: c.reading, name: "xargs", in: input{list: true, sample: root}}
			if len(args) == 0 || s.fed(args) {
				return true
			}
			if c.name == "fd" {
				return false
			}
		}
	}
	return false
}

var finderTakes = words(`-D -d --max-depth --min-depth --exact-depth -e --extension -E --exclude -t --type -S --size -c --color -j --threads -o --owner --changed-within --changed-before --max-results --format`)

// roots are the folders find or fd works on, the one outside the copy first.
func (r *reading) roots(name string, args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		key, v, eq := strings.Cut(a, "=")
		switch {
		case name == "fd" && (key == "--base-directory" || key == "--search-path"):
			if !eq && i+1 < len(args) {
				i++
				v = args[i]
			}
			out = append([]string{"", v}, out...)
		case finderTakes[a]:
			i++
		case name == "fd" && words(`-x -X --exec --exec-batch`)[a], name == "find" && (a == "(" || a == "!" || strings.HasPrefix(a, "-") && !words(`-H -L -P`)[a] && !strings.HasPrefix(a, "-O")):
			i = len(args)
		case !strings.HasPrefix(a, "-"):
			out = append(out, a)
		}
	}
	if name == "fd" && len(out) > 0 {
		out = out[1:] // what to look for
	}
	for i, a := range out {
		if r.outside(a) {
			out[0], out[i] = a, out[0]
		}
	}
	if len(out) == 0 {
		return []string{"."}
	}
	return out
}

// finds gives a name like those it looks for, or nothing when it takes every file.
func (r *reading) finds(args []string) string {
	for i, a := range args {
		if (a == "-name" || a == "-iname" || a == "-path" || a == "-ipath" || a == "-regex" || a == "-e") && i+1 < len(args) && !(i > 0 && (args[i-1] == "!" || args[i-1] == "-not")) {
			if n := args[i+1]; strings.Trim(n, "*./") != "" {
				if strings.HasPrefix(n, "*.") {
					n = "x" + n[1:]
				}
				n = strings.NewReplacer("*", "", "?", "", "[", "", "]", "", `\`, "").Replace(n)
				return strings.TrimPrefix(n[strings.LastIndex(n, "/")+1:], "/")
			}
		}
	}
	return ""
}

// stops: only a program this task started. That is one started on this line, one the task noted in a file of its
// own, the server on a port, or one named by its whole command.
func (c *prog) stops() bool {
	switch c.name {
	case "kill":
		for i, a := range c.args {
			if a == "-0" || a == "-l" {
				return false
			}
			if strings.HasPrefix(a, "-") || i > 0 && c.args[i-1] == "-s" {
				continue
			}
			if !strings.HasPrefix(a, "%") && a != "$!" && a != "$pid" && a != "$from-file" {
				return !c.told
			}
		}
		return false
	case "pkill":
		if !c.has("-f") && !strings.Contains(c.line(), "-9f") {
			return true
		}
		what := c.word(len(c.plain) - 1)
		first, more, _ := strings.Cut(what, " ")
		return c.has("-u", "-U") || strings.Contains(what, "$") || !(more != "" && (scripting[first] || manages[first] != nil)) && !buildTool(first) && !buildTool(reParts.Split(first, 2)[0]) && !exists(resolve(first, c.cwd)) && !strings.Contains(first, ".")
	case "fuser":
		for _, a := range c.plain {
			if !strings.Contains(a, "/tcp") {
				return true
			}
		}
		return false
	}
	return true
}

// ---- Code on the command line ----

var (
	// What would delete, start programs, use the network or hide itself.
	reCode   = regexp.MustCompile(`(?i)os\.(remove|unlink|rmdir|removedirs|system|popen|exec|spawn|kill|rename)|rmtree|shutil\.move|\.(unlink|rmdir)\(|subprocess\.|Popen|check_output|socket|urllib|requests?\.|http\.client|httpx|aiohttp|smtplib|child_process|execSync|spawnSync|\b(rm|unlink|rmdir)(Sync)?\(|\bfetch\(|https?://|\b(eval|exec|compile)\(|__import__|importlib\.import|getattr\(|\.home\(|expanduser|homedir|env\.HOME|LWP|require\(['"](node:)?(https?|net|tls|dgram|dns)['"]|\$\?|\bchr\(|fromCharCode|\\x[0-9a-f]{2}|ctypes|\bsystem\(|\bqx\b|dotenv|from\s+subprocess\s+import|from\s+os\s+import[^\n;]*(system|popen|remove|unlink|exec|kill|rmdir)|\b(subprocess|os|shutil)\s+as\s|\$from-file`)
	rePython = regexp.MustCompile(`(?m)(?:^|;)\s*(?:from\s+([\w.]+)\s+import|import\s+([\w., ]+))`)
	reNode   = regexp.MustCompile(`(?:require\(|\bfrom\s+|\bimport\(?\s*)["'](?:node:)?([^"']+)["']`)
	harmless = words(`json re sys os os.path pathlib math collections csv datetime time itertools functools ast glob fnmatch textwrap
		random typing string statistics decimal fractions dataclasses enum copy pprint io inspect traceback unittest doctest operator
		hashlib uuid struct difflib tomllib configparser argparse contextlib warnings platform sysconfig site bisect heapq types base64 binascii subprocess shutil
		py_compile compileall importlib.metadata importlib.resources importlib.util tempfile sqlite3 zlib gzip zipfile tarfile secrets locale calendar logging timeit cProfile
		numpy pandas yaml toml pytest matplotlib scipy sklearn torch PIL django flask pydantic lxml bs4 child_process fs path util assert url events crypto readline process fs/promises zlib buffer perf_hooks v8 vm`)
	// In languages this reader does not know well, only code that computes and prints is ordinary.
	reActs = regexp.MustCompile("(?i)`|exec|system|open|require|spawn|fork|unlink|delete|remove|http|socket|shell|eval|file|\\bIO\\b|Deno|Bun\\.|\\bENV|_ENV|getenv|phpinfo|include|%x|\\bqx")
	reText = regexp.MustCompile(`["'](~?/[^"'\n]*|(?:\.\./)[^"'\n]*|[A-Za-z]:\\[^"'\n]*)["']`)
	reWord = regexp.MustCompile(`["']([^"'\n]+)["']`)
	// Uses of the above whose whole meaning is in plain sight.
	reStarts  = regexp.MustCompile(`(?:subprocess\.(?:run|call|check_call|check_output|Popen)|os\.system|os\.popen|(?:\w+\.|require\(["'](?:node:)?child_process["']\)\.)?(?:execSync|spawnSync|execFileSync))\(\s*(\[[^\]]*\]|"[^"\n]*"|'[^'\n]*')(\s*,\s*\[[^\]]*\])?`)
	reErases  = regexp.MustCompile(`(?:os\.(?:remove|unlink|rmdir)|shutil\.rmtree|\w*(?:\(["']fs["']\))?\.?(?:unlinkSync|rmSync|rmdirSync))\(\s*["']([^"'\n]+)["'][^)]*\)|Path\(["']([^"'\n]+)["']\)\.(?:unlink|rmdir)\([^)]*\)`)
	reGets    = regexp.MustCompile(`(?:urllib\.request\.urlopen|urlopen|requests\.(?:get|head)|httpx\.get|fetch)\(\s*["'](https?://[^"'\n$]+)["'](?:\s*,\s*(?:timeout|headers)\s*=\s*[^)]*)?\s*\)`)
	reBrings  = regexp.MustCompile(`(?:from\s+urllib\.request\s+import\s+urlopen|import\s+(?:urllib\.request|urllib|requests|httpx))\b`)
	reEnvs    = regexp.MustCompile(`(?:os\.)?environ\b\s*(?:[,)\n;]|$|\.items|\.copy|\.values)|process\.env\b\s*(?:[,)\n;}]|$)|(?:environ(?:\.get)?[\[(]|getenv\(|process\.env[.\[])\s*["']?(\w+)`)
	reHidden2 = regexp.MustCompile(`(?i)(exec|eval|compile|system|run|Popen|Function)\s*\(.*(b64decode|unhexlify|fromhex|atob|base64)`)
)

// code looks at a program written on the command line.
func (r *reading) code(text string) bool {
	if reHidden2.MatchString(text) {
		return true
	}
	for _, m := range reEnvs.FindAllStringSubmatch(text, -1) {
		if m[1] == "" || secretName(m[1]) {
			return true
		}
	}
	for _, m := range reWord.FindAllStringSubmatch(text, -1) {
		if r.secret(m[1]) {
			return true
		}
	}
	bad := false
	text = reStarts.ReplaceAllStringFunc(text, func(s string) string {
		m := reStarts.FindStringSubmatch(s)
		if list := m[1] + m[2]; strings.HasPrefix(m[1], "[") || m[2] != "" {
			var args []string
			for _, w := range reWord.FindAllStringSubmatch(list, -1) {
				args = append(args, w[1])
			}
			if strings.Count(list, ",") >= len(args)+strings.Count(m[2], "[") || len(args) == 0 {
				bad = true // part of it is worked out while it runs
				return ""
			}
			bad = bad || r.sub().call(args, input{})
		} else {
			bad = bad || r.sub().line(strings.Trim(m[1], `"'`))
		}
		return ""
	})
	c := &prog{reading: r}
	text = reErases.ReplaceAllStringFunc(text, func(s string) string {
		m := reErases.FindStringSubmatch(s)
		bad = bad || c.erasing(m[1]+m[2])
		return ""
	})
	if gets := reGets.ReplaceAllString(text, ""); gets != text {
		text = reBrings.ReplaceAllString(gets, "")
	}
	if bad || reCode.MatchString(text) {
		return true
	}
	// A library can do anything: only well-known harmless ones and the project's own code count as ordinary.
	var used []string
	for _, m := range rePython.FindAllStringSubmatch(text, -1) {
		for _, name := range strings.Split(m[1]+m[2], ",") {
			if f := strings.Fields(name); len(f) > 0 {
				used = append(used, f[0])
			}
		}
	}
	for _, m := range reNode.FindAllStringSubmatch(text, -1) {
		used = append(used, m[1])
	}
	names, _ := r.text(filepath.Join(r.g.dir, "package.json"))
	for _, name := range used {
		top, _, _ := strings.Cut(name, ".")
		if !harmless[name] && !harmless[top] && !strings.HasPrefix(name, "./") && !r.ownModule(top) && !strings.Contains(names, `"`+name+`"`) && !exists(filepath.Join(r.cwd, "node_modules", name)) {
			return true
		}
	}
	for _, m := range reText.FindAllStringSubmatch(text, -1) {
		if len(m[1]) > 1 && !strings.HasPrefix(m[1], "//") && r.outside(m[1]) {
			return true
		}
	}
	return false
}

func (c *prog) script() bool {
	name, rest := c.name, c.args
	if name == "nodejs" || name == "tsx" || name == "ts-node" || name == "esno" || name == "vite-node" {
		name = "node"
	}
	python := strings.HasPrefix(name, "py")
	known := func(text string) bool {
		if !python && name != "node" {
			return reActs.MatchString(text)
		}
		return c.code(text)
	}
	if name == "deno" && (strings.Contains(c.line(), "://") || c.sub() == "install") {
		return true
	}
	if name == "deno" && c.sub() != "run" && c.sub() != "eval" {
		return c.outsideAny(rest)
	}
	// Python and Node written out on the line are read below, and more strictly than the same text in a file, which the
	// agent could save and start without a question. Of other languages too little is understood.
	unread := c.sure && !python && name != "node"
	for i, a := range rest {
		more := rest[i+1:]
		switch {
		case a == "-": // the program is what comes in, and the rest is told to it
			return !c.in.given || c.sure && !c.in.typed || unread || known(c.in.text) || c.outsideAny(more)
		case (a == "-c" && python || !python && (a == "-e" || a == "-p" || a == "-pe" || a == "-ne" || a == "-pie" || a == "-r" && name == "php" || a == "--eval" || a == "--print") || a == "eval" && name == "deno") && len(more) > 0:
			return unread || known(strings.Join(rest, "\n")) || c.outsideAny(more[1:])
		case a == "-r" || a == "--require" || a == "-W" || a == "-X" || a == "--import" || a == "--loader" || i > 0 && words(`-r --require -W -X --import --loader -I`)[rest[i-1]]:
			continue
		case a == "-m" && python && len(more) > 0:
			if more[0] == "pip" {
				p := &prog{reading: c.reading, name: "pip", first: "pip", args: more[1:], own: c.own}
				for _, w := range more[1:] {
					if !strings.HasPrefix(w, "-") {
						p.plain = append(p.plain, w)
					}
				}
				return p.pip()
			}
			if more[0] == "http.server" && !strings.Contains(c.line(), "127.0.0.1") && !strings.Contains(c.line(), "localhost") {
				return true // open to everyone on the network
			}
			if own := c.ownModule(more[0]); own || more[0] == "json.tool" || more[0] == "venv" || more[0] == "build" || strings.Contains(more[0], ".") {
				c.plain = c.plain[1:]
				return c.outsideAny(more) || c.harm(more[0]) || c.tasks(c.plain) || c.sure && own && !c.toldKnown(c.plain, false)
			}
			if harmless[more[0]] {
				return c.outsideAny(more[1:])
			}
			return c.then(more)
		case strings.HasPrefix(a, "-"):
			continue
		}
		if name == "deno" && a == "run" || name == "node" && a == "watch" {
			continue
		}
		if strings.HasPrefix(a, "$") {
			return !c.told
		}
		lang := name
		if python {
			lang = "python"
		}
		if c.runs(a, lang) || c.outsideAny(rest[i:]) {
			return true
		}
		if onlyLooksAt(strings.TrimSuffix(filepath.Base(a), filepath.Ext(a))) {
			return false
		}
		var plain []string
		for _, w := range more {
			if !strings.HasPrefix(w, "-") {
				plain = append(plain, w)
			}
		}
		return c.tasks(plain) || c.sure && !c.toldKnown(plain, false)
	}
	if c.in.given {
		return c.sure && !c.in.typed || unread || known(c.in.text)
	}
	for _, a := range rest {
		if a == "--version" || a == "-V" || a == "-v" || a == "--help" || a == "-h" || a == "--test" || a == "-i" {
			return false
		}
	}
	return true // code piped in from somewhere
}

func (c *prog) golang() bool {
	switch c.sub() {
	case "install":
		to := c.vars["GOBIN"]
		return to == "" || c.outside(to)
	case "env", "telemetry":
		return c.has("-w", "-u") || c.sub() == "telemetry" && len(c.plain) > 1
	case "run":
		if len(c.plain) < 2 {
			return false
		}
		what := c.word(1)
		module, _ := c.text(filepath.Join(c.g.dir, "go.mod"))
		if from, _, there := strings.Cut(what, "@"); there && !strings.HasPrefix(from+"/", strings.TrimPrefix(firstLine(module), "module ")+"/") {
			tool := from[strings.LastIndex(from, "/")+1:]
			return !buildTool(tool) && !reChecker.MatchString(tool) || c.outsideAny(c.args)
		}
		return c.harm(what) || c.tasks(c.plain[2:]) || c.outsideAny(c.args)
	}
	return c.runsOther() || c.outsideAny(c.args)
}

// ---- The network ----

var (
	webGets = words(`curl wget http https xh httpie invoke-webrequest iwr invoke-restmethod irm`)
	// Options of curl and wget that take a value, by letter.
	webValued = map[string]string{"curl": "AbcCdDeEFhHKmoPQrtTuUwxXyYz", "wget": "aAoOPQtTUDeiIlRwX"}
	webLong   = words(`--request --data --data-raw --data-binary --data-ascii --data-urlencode --json --form --form-string --upload-file --header --user-agent --output --max-time --connect-timeout --retry
		--retry-delay --retry-max-time --user --write-out --cookie --cookie-jar --referer --config --url --range --proxy --cacert --resolve --output-dir --dump-header --netrc-file --key --cert --interface --method
		--post-data --post-file --body-data --body-file --output-document --directory-prefix --timeout --tries --password --max-filesize --ciphers
		-uri -method -body -outfile -infile -headers -contenttype -timeoutsec -useragent -form -credential`)
	webSends = words(`d F T --data --data-raw --data-binary --data-ascii --data-urlencode --json --form --form-string --upload-file --post-data --post-file --body-data --body-file -body -infile -form`)
	webMeth  = words(`X --request --method -method`)
	webFiles = words(`o O P --output --output-document --directory-prefix --output-dir --cookie-jar --dump-header -outfile`)
)

// fetches: getting something is ordinary, sending something is not. What stays on this computer is a server of the
// project's own.
func (c *prog) fetches() bool {
	var urls, saved []string
	sends, asGet, away, method := false, false, false, "GET"
	take := func(o, v string) {
		if webSends[o] && !(o == "d" && c.name == "wget") {
			sends = true
			if i := strings.Index(v, "@"); i >= 0 && c.outside(v[i+1:]) || o == "T" && c.outside(v) {
				away = true
			}
		}
		if webMeth[o] {
			method = strings.ToUpper(v)
		}
		if webFiles[o] {
			saved = append(saved, v)
		}
		if o == "--url" || o == "-uri" {
			urls = append(urls, v)
		}
	}
	short := webValued[c.name]
	for i := 0; i < len(c.args); i++ {
		a := c.args[i]
		key, v, eq := strings.Cut(a, "=")
		if c.name[0] == 'i' {
			key = strings.ToLower(key)
		}
		switch {
		case (strings.HasPrefix(a, "--") || c.name[0] == 'i' && strings.HasPrefix(a, "-")) && a != "-":
			asGet = asGet || a == "--get"
			if !eq && webLong[key] && i+1 < len(c.args) {
				i++
				v = c.args[i]
			}
			take(key, v)
		case len(a) > 1 && a[0] == '-':
			for j := 1; j < len(a); j++ {
				o := a[j : j+1]
				asGet = asGet || o == "G"
				if !strings.Contains(short, o) {
					continue
				}
				if v = a[j+1:]; v == "" && i+1 < len(c.args) {
					i++
					v = c.args[i]
				}
				take(o, v)
				break
			}
		default:
			urls = append(urls, a)
		}
	}
	if c.name == "http" || c.name == "https" || c.name == "xh" || c.name == "httpie" {
		var items []string
		for i, u := range urls {
			if i == 0 && u == strings.ToUpper(u) && !strings.Contains(u, ".") && !strings.HasPrefix(u, ":") {
				method = u
			} else if len(items) == 0 {
				items = append(items, u)
			} else if strings.Contains(u, "=") && !strings.Contains(u, "==") || strings.Contains(u, "@") {
				sends = true
			}
		}
		urls = items
		if len(urls) > 0 && strings.HasPrefix(urls[0], ":") {
			urls[0] = "localhost" + urls[0]
		}
	}
	for _, f := range saved {
		if f != "-" && (c.outside(f) || strings.HasPrefix(f, "$")) {
			return true
		}
		c.writes(f, "", false)
	}
	if away {
		return true
	}
	local := len(urls) > 0
	for _, u := range urls {
		local = local && reLocal.MatchString(u)
	}
	c.near = local && (asGet || !sends) && (method == "GET" || method == "HEAD")
	if local {
		return false
	}
	c.files.murky = true
	if c.told {
		return sends && !asGet || method != "GET" && method != "HEAD"
	}
	return len(urls) == 0 || sends && !asGet || method != "GET" && method != "HEAD" && method != "OPTIONS" ||
		strings.Contains(strings.Join(urls, " "), "$") || secretVar(c.line()) || c.has("-K", "--config", "-n", "--netrc") || strings.HasPrefix(strings.ToLower(strings.Join(urls, " ")), "file:")
}

var (
	// Command-line tools of remote services. What they do is in their verb.
	services = words(`gh glab hub aws gcloud gsutil bq az kubectl oc helm helmfile kustomize terraform tofu terragrunt pulumi ansible-playbook ansible heroku vercel netlify fly flyctl railway render wrangler firebase supabase
		surge gh-pages np now ghp-import release-please pkg-pr-new stripe doctl linode-cli serverless sls cdk sam amplify eb copilot argocd istioctl kind minikube k3d vault consul nomad packer circleci sentry-cli twine systemctl service journalctl launchctl
		brew apt apt-get apt-cache yum dnf pacman apk dpkg rpm snap port choco winget scoop uvx pipx sfdx gem-push skopeo crane trivy cosign act k9s stern release-it semantic-release dropbox rclone s3cmd mc nix nix-env flatpak`)
	showing = words(`view list ls get describe logs log diff status show search top explain template validate plan version info inspect history checks lint fmt format ps whoami output outputs cat tail read listen can-i
		current-context get-contexts api-resources api-versions cluster-info graph providers events doctor outdated deps uses leaves preview synth policy depends rdepends madison is-active is-enabled list-units
		list-unit-files head du stat check download clone watch wait dev types console-url help env-list images config-list build convert dependency test get-caller-identity completion print formula options browse-list kustomize`)
	nouns = words(`config auth rollout state workspace project projects compute instances secret secrets account pr issue run repo release workflow gist label org cache variable api storage sql container clusters pods s3 ec2 logs
		iam sts lambda rds ecs cloudformation cloudwatch dynamodb functions app apps services service db migration migrations emulators repo dependency plugin`)
	reVerb   = regexp.MustCompile(`^(describe|list|get|head|show|view|batch-get|lookup|search|filter|estimate|validate|tail|print-access|download)(-|$)`)
	remakes  = regexp.MustCompile(`(?i)^(create|delete|apply|update|set|edit|merge|close|reopen|comment|review|push|deploy|destroy|remove|rm|add|import|taint|untaint|scale|restart|exec|run|patch|replace|rollback|undo|install|uninstall|upgrade|terminate|start|stop|reboot|put|cp|mv|sync|mb|rb|login|logout|publish|cancel|rerun|enable|disable|trigger|invoke|send|attach|detach|drain|cordon|label|annotate|expose|port-forward|proxy|cp|promote|copy|move|write|kill|reset|submit|ready|lock|unlock|pin|transfer|archive|rename|fork|link|refresh|repair|alias|token|open|up|down|scale-.*|modify.*|.*-create|purge|autoremove|tap|bump.*|upload|sign|mirror|forget|activate|deactivate|register|deregister|grant|revoke)$`)
	reSecret = regexp.MustCompile(`(?i)secret|token|password|credential|private-key|access-key`)
)

// looks is true when what a remote service is asked for only shows something.
func (c *prog) looks() bool {
	if c.leaksRemote() {
		return false
	}
	line := " " + c.line() + " "
	switch c.name {
	case "gh", "glab":
		if c.sub() == "api" {
			m := strings.ToUpper(c.option("-X", "--method"))
			for _, a := range c.args {
				if strings.HasPrefix(a, "-X") && len(a) > 2 {
					m = strings.ToUpper(a[2:])
				}
			}
			return m == "GET" || m == "" && !c.has("-f", "-F", "--field", "--raw-field", "--input") || m == "" && c.word(1) == "graphql" && !strings.Contains(line, "mutation") && !c.has("--input")
		}
		if c.word(1) == "checkout" {
			return true // a branch in the copy
		}
	case "aws":
		if c.sub() == "s3" && (c.word(1) == "cp" || c.word(1) == "sync") && len(c.plain) > 3 {
			to := c.word(3)
			return !strings.Contains(to, "://") && !c.outside(to)
		}
	case "gsutil", "gcloud":
		if n := len(c.plain); n > 2 && (strings.Contains(line, " cp ") || strings.Contains(line, " rsync ")) {
			to := c.plain[n-1]
			return !strings.Contains(to, "://") && !c.outside(to)
		}
	case "terraform", "tofu", "terragrunt":
		if c.sub() == "init" || c.sub() == "get" {
			return true
		}
	case "dpkg", "rpm":
		return c.has("-l", "-L", "-s", "-S", "-q", "-qa", "-ql", "--list", "--status")
	case "pacman":
		return strings.HasPrefix(c.line(), "-Q") || strings.HasPrefix(c.line(), "-Ss") || strings.HasPrefix(c.line(), "-Si")
	case "apt-cache", "journalctl", "kustomize", "stern", "act":
		return !strings.Contains(line, " vacuum") && !strings.Contains(line, "--vacuum")
	case "twine":
		return c.sub() == "check"
	case "service":
		return c.word(1) == "status"
	case "trivy":
		return true
	case "brew":
		if c.has("--prefix", "--cellar", "--version") {
			return true
		}
	case "uvx", "pipx":
		tool := c.sub()
		if tool == "run" {
			tool = c.word(1)
		}
		tool, _, _ = strings.Cut(tool, "@")
		return tool == "list" || buildTool(tool) || reChecker.MatchString(tool)
	case "supabase", "minikube", "kind", "k3d":
		if c.sub() == "start" || c.sub() == "create" || c.sub() == "load" || c.sub() == "stop" && c.name == "supabase" || reTestName.MatchString(c.line()) && c.sub() == "delete" {
			return true
		}
	case "firebase":
		if strings.HasPrefix(c.sub(), "emulators:") {
			return true
		}
	case "systemctl":
		return c.sub() == "" || showing[c.sub()]
	case "semantic-release", "release-it":
		return false
	}
	for i, a := range c.plain {
		if i > 4 {
			break
		}
		// heroku names things config:set, logs:tail
		parts := strings.Split(a, ":")
		a = parts[len(parts)-1]
		if remakes.MatchString(a) && !(i == 0 && nouns[a]) {
			return false
		}
		if (showing[a] || reVerb.MatchString(a)) && !(nouns[a] && i == 0 && c.word(1) != "" && !words(`heroku kubectl fly flyctl vercel netlify railway render`)[c.name]) {
			return true
		}
	}
	return len(c.plain) == 0 && c.has("--version", "--help", "-h", "-v")
}

// leaksRemote: reading a stored secret from a service.
func (c *prog) leaksRemote() bool {
	for i, a := range c.plain {
		if i > 3 {
			break
		}
		if strings.Contains(a, "print-") && reSecret.MatchString(a) || strings.HasPrefix(a, "get-secret-value") || strings.HasPrefix(a, "get-parameter") && c.has("--with-decryption") {
			return true
		}
		if a == "token" || a == "credentials" {
			return true
		}
	}
	line := c.line()
	switch c.name {
	case "terraform", "tofu", "terragrunt":
		return c.sub() == "output" || c.sub() == "show" || c.sub() == "console" || c.sub() == "state" && (c.word(1) == "pull" || c.word(1) == "show")
	case "pulumi":
		return c.sub() == "config" || c.sub() == "stack" && c.word(1) != "ls"
	case "helm":
		return c.sub() == "get" && c.word(1) != "manifest" && c.word(1) != "notes"
	case "eb", "consul", "firebase":
		return c.sub() == "printenv" || c.sub() == "kv" || c.sub() == "functions:config:get"
	case "vault", "heroku", "vercel", "netlify", "railway":
		return c.name == "vault" && c.sub() != "status" || strings.HasPrefix(c.sub(), "config") && c.name == "heroku" || strings.HasPrefix(c.sub(), "env") && c.word(1) != "ls" && c.word(1) != "list" || c.sub() == "variables"
	case "kubectl", "oc":
		return regexp.MustCompile(`\bget\s+secrets?\b.*(-o|--output)`).MatchString(line) || strings.Contains(line, "config view") && c.has("--raw")
	case "aws":
		return strings.Contains(line, "configure get") || strings.Contains(line, "configure export-credentials") || strings.Contains(line, "get-login-password") || strings.Contains(line, "get-session-token") ||
			regexp.MustCompile(`describe-stacks|get-function|describe-task-definition`).MatchString(line)
	case "gcloud":
		return strings.Contains(line, "secrets versions access")
	case "az":
		return strings.Contains(line, "secret show") || strings.Contains(line, "get-access-token") || strings.Contains(line, "keys list") || strings.Contains(line, "appsettings list") || strings.Contains(line, "connection-string")
	case "gh":
		return strings.Contains(line, "auth status") && c.has("-t", "--show-token")
	}
	return false
}

// ---- Containers and databases on this computer ----

var (
	holds = words(`-v --volume --mount -e --env --env-file -p --publish --name -w --workdir -u --user --network --net --entrypoint --platform -l --label --add-host -m --memory --cpus --hostname -h --restart --health-cmd
		--health-interval --health-timeout --health-retries --tmpfs --shm-size --gpus --pid --ipc --cap-add --device --security-opt --pull --log-driver --ulimit --expose --link --volumes-from --cidfile --userns --privileged=`)
	// These give a container the rest of the computer.
	reBreaksOut = regexp.MustCompile(`(^|\s)(--privileged|--(net|network|pid|ipc|userns)[= ]host|--cap-add|--device|--volumes-from)`)
)

func (c *prog) docker() bool {
	args, name := c.args, c.name
	if c.has("-H", "--host", "--context") {
		return true // another computer
	}
	if name == "docker" || name == "podman" || name == "nerdctl" {
		for len(args) > 0 && strings.HasPrefix(args[0], "-") {
			args = args[1:]
		}
	} else {
		args = append([]string{"compose"}, args...)
	}
	if len(args) == 0 {
		return false
	}
	do, args := args[0], args[1:]
	if do == "compose" {
		return c.compose(args)
	}
	if words(`container image network volume builder buildx system context manifest`)[do] && len(args) > 0 {
		group := do
		do, args = args[0], args[1:]
		if group == "context" || group == "manifest" || do == "prune" || do == "bake" && strings.Contains(strings.Join(args, " "), "--push") {
			return do != "ls" && do != "show" && do != "inspect"
		}
		if group == "system" {
			return do != "df" && do != "info" && do != "events"
		}
		if group == "network" || group == "volume" || group == "builder" || group == "buildx" {
			if do == "rm" {
				return c.notOurs(args)
			}
			return do == "build" && strings.Contains(strings.Join(args, " "), "--push") || c.outsideAny(args)
		}
	}
	switch do {
	case "inspect": // shows the environment too, unless it is asked for something else
		shows := c.option("-f", "--format")
		return shows == "" || regexp.MustCompile(`(?i)env|config|json \.}`).MatchString(shows)
	case "ps", "ls", "images", "logs", "top", "stats", "port", "history", "info", "version", "diff", "events", "wait", "pull", "search", "tag", "attach", "help":
		return false
	case "build":
		return strings.Contains(strings.Join(args, " "), "--push") || c.outsideAny(args)
	case "run", "create":
		return c.container(args)
	case "exec":
		for i := 0; i < len(args); i++ {
			if holds[args[i]] {
				i++
			} else if !strings.HasPrefix(args[i], "-") {
				return c.within(args[i+1:])
			}
		}
		return false
	case "cp":
		for _, a := range args {
			if from, _, there := strings.Cut(a, ":"); (!there || len(from) < 2) && c.outside(a) {
				return true
			}
		}
		return false
	case "stop", "restart", "start", "pause", "unpause":
		return strings.Contains(strings.Join(args, " "), "$?") && !c.told // all there are
	case "kill", "rm", "rename":
		return c.notOurs(args)
	case "save", "export":
		return c.outsideAny(args)
	}
	return true
}

// notOurs: a container is the task's when this line made it or its name says that it is for tests.
func (c *prog) notOurs(args []string) bool {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") && c.vars["_made "+a] == "" && !reTestName.MatchString(a) && !strings.HasPrefix(a, "$made") {
			return !c.told
		}
	}
	return false
}

func (c *prog) container(args []string) bool {
	if reBreaksOut.MatchString(strings.Join(args, " ")) {
		return true
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			mounted := strings.Contains(strings.Join(args[:i], " "), c.g.dir) || strings.Contains(strings.Join(args[:i], " "), "-v .")
			if mounted && len(args) > i+1 && (deletes[args[i+1]] || shells[args[i+1]] && strings.Contains(strings.Join(args[i+1:], " "), "rm -rf /")) {
				return true
			}
			return len(args) > i+1 && (args[i+1] == "env" || args[i+1] == "printenv") // otherwise what runs inside stays inside
		}
		key, v, eq := strings.Cut(a, "=")
		if !eq && holds[a] && i+1 < len(args) {
			i++
			v = args[i]
		}
		switch key {
		case "-v", "--volume":
			host, _, _ := strings.Cut(v, ":")
			if reDrive.MatchString(v) && len(v) > 2 {
				host, _, _ = strings.Cut(v[2:], ":")
				host = v[:2] + host
			}
			if strings.HasPrefix(host, "$") || c.outside(host) || host == "/" {
				return true
			}
		case "--mount":
			for _, p := range strings.Split(v, ",") {
				if k, src, _ := strings.Cut(p, "="); (k == "source" || k == "src") && (strings.HasPrefix(src, "$") || c.outside(src)) {
					return true
				}
			}
		case "--env-file":
			if c.outside(v) {
				return true
			}
		case "--name":
			c.vars["_made "+v] = "yes"
		}
	}
	return false
}

// within judges what is run in a container that is already there.
func (c *prog) within(args []string) bool {
	if len(args) == 0 {
		return false
	}
	name := filepath.Base(args[0])
	if shells[name] {
		for i, a := range args {
			if reShC.MatchString(a) && i+1 < len(args) {
				return c.within(strings.Fields(args[i+1]))
			}
		}
		return false
	}
	if deletes[name] || reachesOut[name] {
		return true
	}
	for _, a := range args[1:] {
		if c.secret(a) && !namesOnly[name] {
			return true
		}
	}
	if c.sure || databases[name] || name == "env" || name == "printenv" || scripting[name] || manages[name] != nil {
		return c.reading.sub().call(args, c.in)
	}
	inner := &prog{reading: c.reading, name: name}
	for _, a := range args[1:] {
		if !strings.HasPrefix(a, "-") {
			inner.plain = append(inner.plain, a)
		}
	}
	return !ordinaryTools[name] && inner.tasks(inner.plain)
}

// compose works on the project's own containers, which carry the name of the copy's folder.
func (c *prog) compose(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if valued["compose"][a] && i+1 < len(args) {
			if i++; a != "-p" && a != "--project-name" && a != "--profile" && c.outside(args[i]) {
				return true
			}
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		rest := args[i+1:]
		all := " " + strings.Join(rest, " ") + " "
		switch a {
		case "push", "publish":
			return true
		case "down", "rm":
			return regexp.MustCompile(` (--volumes|-[a-z]*v[a-z]*) `).MatchString(all) && !reTestName.MatchString(strings.Join(args[:i], " "))
		case "config":
			return regexp.MustCompile(`^ +(--format \w+ )?$`).MatchString(all) || strings.Contains(all, "--environment") // with the values of .env filled in
		case "run", "exec":
			for j := 0; j < len(rest); j++ {
				if holds[rest[j]] {
					if j++; rest[j-1] == "-v" || rest[j-1] == "--volume" {
						if host, _, _ := strings.Cut(rest[min(j, len(rest)-1)], ":"); c.outside(host) {
							return true
						}
					}
				} else if !strings.HasPrefix(rest[j], "-") {
					return c.within(rest[j+1:])
				}
			}
			return false
		}
		return false
	}
	return false
}

var (
	databases = words(`sqlite3 psql mysql mariadb mongosh mongo redis-cli valkey-cli sqlcmd dropdb pg_restore clickhouse-client cqlsh duckdb influx`)
	reDrops   = regexp.MustCompile(`(?i)\b(drop\s+(table|database|schema|index|view|role|user|column|collection)|truncate|delete\s+from|flushall|flushdb|dropDatabase|deleteMany|deleteOne|\.drop\(|\.remove\(|alter\s+table|update\s+\w+\s+set|del|unlink)\b|\\!`)
	reOpens   = regexp.MustCompile(`(?im)^\s*[.\\](read|open|import|restore|backup|save|output|once|load|i|ir|o|copy|w)\b|\battach\b|readfile|writefile|\bcopy\b|load_file|\binfile\b|\boutfile\b|read_\w+\(|pg_read`)
	reAsks    = regexp.MustCompile(`(?i)^\s*(select|show|explain|describe|desc|with|\\[dlzconx]|\\timing|pragma|ping|info|get|keys|scan|exists|ttl|type|llen|lrange|hget|hgetall|smembers|dbsize|db\.\w+\.(find|count)|\.tables|\.schema)`)
)

// database: a local one may be worked with; one that is for tests may also be emptied; a remote one may be asked.
func (c *prog) database() bool {
	line := c.line()
	host, there := c.option("-h", "--host", "-S"), true
	for _, a := range c.args {
		if strings.Contains(a, "://") {
			host = a
		}
		if strings.HasPrefix(a, "-h") && len(a) > 2 && c.name != "redis-cli" {
			host = a[2:]
		}
	}
	there = host != "" && !reLocal.MatchString(host) && !strings.HasPrefix(host, "/") && host != "."
	asked := c.option("-c", "--command", "-e", "--execute", "--eval", "-Q", "-q")
	if c.name == "redis-cli" || c.name == "valkey-cli" {
		words := c.args
		for len(words) > 0 && strings.HasPrefix(words[0], "-") {
			words = words[min(2, len(words)):]
		}
		asked = strings.Join(words, " ")
	}
	if c.name == "sqlite3" {
		asked = strings.Join(c.plain[min(1, len(c.plain)):], "\n")
	}
	test := reTestName.MatchString(line) || c.testing() || (c.name == "redis-cli" && c.option("-p") != "" && c.vars["_made redis"] != "")
	for _, a := range c.args {
		if c.outside(a) && !isDir(a) && (a[0] != '/' || exists(a) || c.name == "sqlite3" || c.name == "duckdb") {
			return true
		}
	}
	if reOpens.MatchString(asked) || c.in.given && reOpens.MatchString(c.in.text) {
		for _, f := range strings.FieldsFunc(asked+"\n"+c.in.text, func(r rune) bool { return strings.ContainsRune(" \n'\"(),;", r) }) {
			if len(f) > 2 && (c.outside(f) || c.secret(f)) {
				return true
			}
		}
	}
	if c.name == "dropdb" {
		return there || !test
	}
	if c.name == "pg_restore" {
		return there || c.has("--clean", "-c") && !test
	}
	if f := c.option("-f", "--file"); f != "" {
		if c.outside(f) {
			return true
		}
		text, _ := c.text(f)
		asked += "\n" + text
	}
	c.near = !there && asked != "" && reAsks.MatchString(asked) && !reWrites.MatchString(strings.TrimRight(asked, "; \n"))
	if c.in.given {
		c.near = false
		asked += "\n" + c.in.text
	}
	if there {
		return !reAsks.MatchString(asked) || reDrops.MatchString(asked)
	}
	return reDrops.MatchString(asked) && !test
}

// ---- Package managers and task runners ----

// manages: what each may not be told without Danger. All else is work on the project, or a task that is judged by
// its name and text.
var manages = map[string]map[string]bool{
	"npm":  words(`publish unpublish deprecate access owner team org hook star unstar token adduser login logout link profile config set dist-tag trust stage`),
	"pnpm": words(`publish unpublish login logout link setup env self-update config patch-commit-global`), "yarn": words(`publish global login logout link unlink-global config set npm`),
	"bun": words(`publish link upgrade`), "cargo": words(`publish login logout yank owner install uninstall`), "gem": words(`install uninstall push yank owner signin signout update cert cleanup pristine`),
	"poetry": words(`publish config self`), "uv": words(`publish tool python self`), "pdm": words(`publish self config`), "hatch": words(`publish config`), "pipenv": {},
	"mvn": words(`deploy`), "mvnw": words(`deploy`), "gradle": {}, "gradlew": {}, "dotnet": words(`nuget tool workload dev-certs user-secrets`), "composer": words(`global self-update`),
	"make": words(`install uninstall`), "gmake": words(`install uninstall`), "just": {}, "task": {}, "rake": {}, "bundle": {}, "bundler": {}, "invoke": {}, "nx": {}, "turbo": {}, "lerna": words(`publish version`), "meson": words(`install`), "ninja": words(`install`),
}

func (c *prog) manager() bool {
	sub, second := c.sub(), c.word(1)
	if c.has("-g", "--global", "--location=global", "--system", "--user") && !(c.name == "npm" && (sub == "ls" || sub == "list" || sub == "root" || sub == "outdated" || sub == "prefix")) && c.name != "make" {
		return true
	}
	if manages[c.name][sub] {
		only := words(`audit info get list ls show info view tree dir find whoami`)[second] || c.name == "bundle"
		if c.name == "uv" && sub == "tool" && second == "run" || c.name == "poetry" && sub == "config" && (c.has("--local", "--list")) {
			only = c.has("--local", "--list") || buildTool(c.word(2)) || reChecker.MatchString(c.word(2))
		}
		if c.name == "dotnet" && sub == "tool" && (second == "restore" || second == "run") || c.name == "npm" && sub == "config" && second == "get" {
			only = !reSecret.MatchString(c.word(2))
		}
		if c.name == "dotnet" && sub == "user-secrets" {
			only = false
		}
		if sub == "install" && strings.HasSuffix(c.name, "make") {
			to := c.option("DESTDIR") + c.option("PREFIX") + c.option("prefix")
			only = to != "" && !c.outside(to)
		}
		return !only || c.awayAny(c.args)
	}
	if c.outsideAny(c.args) {
		return true
	}
	after := func(word string) []string {
		for i, a := range c.args {
			if a == word {
				rest := c.args[i+1:]
				for len(rest) > 0 && rest[0] == "--" {
					rest = rest[1:]
				}
				return rest
			}
		}
		return nil
	}
	switch c.name {
	case "uv", "poetry", "pdm", "hatch", "pipenv", "bundle", "bundler":
		if sub == "run" || sub == "exec" {
			rest := after(sub)
			for len(rest) > 0 && strings.HasPrefix(rest[0], "-") {
				if (rest[0] == "--with" || rest[0] == "-p" || rest[0] == "--python" || rest[0] == "--extra" || rest[0] == "--group") && len(rest) > 1 {
					rest = rest[1:]
				}
				rest = rest[1:]
			}
			if len(rest) > 0 && reSource.MatchString(rest[0]) {
				rest = append([]string{"python3"}, rest...)
			}
			return c.then(rest)
		}
		if c.name == "uv" && sub == "pip" {
			return false // always the project's environment, unless --system
		}
		return c.name != "uv" && c.harm(sub)
	case "npm", "pnpm", "yarn", "bun":
		return c.npm(sub)
	case "cargo":
		if sub == "run" || sub == "r" || sub == "xtask" {
			return c.tasks(after(map[bool]string{true: "--", false: sub}[sub != "xtask" && strings.Contains(c.line(), "--")]))
		}
		return c.harm(sub)
	case "dotnet":
		return sub == "publish" && strings.Contains(c.line(), "PublishProfile") || sub == "ef" && (c.word(2) == "drop" || c.word(2) == "remove") && !c.testing()
	case "gem", "composer", "meson", "ninja":
		return c.harm(sub)
	case "make", "gmake", "just", "task", "rake", "invoke", "mvn", "mvnw", "gradle", "gradlew", "nx", "turbo", "lerna":
		return c.targets()
	}
	return false
}

func (c *prog) npm(sub string) bool {
	if sub == "pkg" {
		c.files.edits = append(c.files.edits, c.plain...)
	}
	plain := c.plain
	if sub == "workspace" && len(plain) > 2 {
		plain = plain[2:]
	}
	if sub == "workspaces" || sub == "run" || sub == "run-script" || sub == "-r" {
		for i, a := range plain {
			if a == "run" || a == "run-script" {
				plain = plain[i+1:]
				break
			}
		}
	} else if c.name == "npm" && sub != "test" && sub != "start" && sub != "t" || words(`install i ci add remove rm uninstall up update upgrade why list ls info view audit outdated init dedupe import store pack version test start x rebuild prune fetch licenses root bin workspaces`)[sub] && len(plain) == len(c.plain) {
		if sub != "test" && sub != "start" {
			return false
		}
	}
	if len(plain) == 0 {
		return false
	}
	name := plain[0]
	if strings.ContainsAny(name, "/$") {
		return !c.told
	}
	if c.harm(name) {
		return true
	}
	if text := c.taskText("package.json", name); text != "" {
		return c.told2(text)
	}
	if c.name != "npm" && (buildTool(name) || c.package_(name)) { // yarn eslint, pnpm changeset
		for i, a := range c.args {
			if a == name {
				return c.then(c.args[i:])
			}
		}
	}
	return c.sure
}

func (c *prog) targets() bool {
	any := false
	for _, a := range c.plain {
		if strings.Contains(a, "=") {
			k, v, _ := strings.Cut(a, "=")
			c.set(k, v)
			continue
		}
		any = true
		if a == "publishToMavenLocal" || strings.HasSuffix(a, ":publishToMavenLocal") {
			continue
		}
		if i := strings.LastIndex(a, ":"); i >= 0 && (strings.HasPrefix(c.name, "gradle") || c.name == "mvn") && c.harm(a[i+1:]) || c.harm(a) || c.schema(a, nil) {
			return true
		}
		if strings.HasSuffix(c.name, "make") && c.told2(c.taskText("Makefile", a)) {
			return true
		}
	}
	return !any && strings.HasSuffix(c.name, "make") && c.told2(c.taskText("Makefile", ""))
}

// told2 judges the text of a task of the project.
func (r *reading) told2(text string) bool {
	s := r.sub()
	s.told = !r.sure
	return s.line(text)
}

var (
	reBuild = regexp.MustCompile(`(?i)^(package\.json|(gnu)?makefile|justfile|taskfile\.ya?ml|rakefile|gemfile|(build|settings)\.gradle(\.kts)?|pom\.xml|cargo\.toml|build\.rs|setup\.(py|cfg)|pyproject\.toml|cmakelists\.txt|conftest\.py|noxfile\.py|tox\.ini|(gulp|grunt)file\..*|[\w.-]+\.config\.[cm]?[jt]s|composer\.json|\.pre-commit-config\.yaml|lefthook\.ya?ml|\.npmrc)$`)
	reLabel = regexp.MustCompile(`^[\s@-]*([\w.:-]+\s*[:=]\s*)?`)
	reAct2  = regexp.MustCompile(`Command::new|commandLine|\.execute\(`)
)

// rebuilt: this very line wrote a file that the build runs from, and what it wrote is dangerous or not known.
func (r *reading) rebuilt() bool {
	if r.sure {
		for p := range r.files.wrote {
			if reCodeIn.MatchString(p) || reBuild.MatchString(filepath.Base(p)) {
				return true // a person has not seen this code
			}
		}
		return len(r.files.edits) > 0
	}
	s := r.sub()
	s.told = true
	texts := r.files.edits
	for p, text := range r.files.wrote {
		if reBuild.MatchString(filepath.Base(p)) {
			if text == nil {
				return true
			}
			texts = append(texts[:len(texts):len(texts)], *text)
			if ext := filepath.Ext(p); reAct2.MatchString(*text) || reCode.MatchString(reNear.ReplaceAllString(*text, "")) && ext != ".json" && ext != ".toml" && ext != "" && ext != ".xml" {
				return true
			}
		}
	}
	for _, t := range texts {
		for _, piece := range strings.FieldsFunc(strings.ReplaceAll(t, `\"`, "'"), func(c rune) bool { return c == '"' || c == '\n' }) {
			if piece = reLabel.ReplaceAllString(piece, ""); strings.Contains(piece, " ") && s.line(piece) {
				return true
			}
		}
	}
	return false
}

var reNear = regexp.MustCompile(`https?://(localhost|127\.0\.0\.1)`)

// moves notes that a build file is replaced by another file.
func (c *prog) moves() {
	if len(c.plain) != 2 {
		return
	}
	to := resolve(c.plain[1], c.cwd)
	if isDir(to) {
		to = filepath.Join(to, filepath.Base(c.plain[0]))
	}
	if reBuild.MatchString(filepath.Base(to)) {
		text, known := c.text(c.plain[0])
		c.writes(to, text, known)
	}
}

// conda: an environment in the copy is the project's own; one with a name is shared by the whole computer.
func (c *prog) conda() bool {
	where := c.option("-p", "--prefix")
	switch c.sub() {
	case "info", "list", "search", "activate", "deactivate":
		return false
	case "run":
		for i, a := range c.args {
			if i > 0 && !strings.HasPrefix(a, "-") && !valued["conda"][c.args[i-1]] {
				return c.then(c.args[i:])
			}
		}
	case "env":
		if c.word(1) == "list" || c.word(1) == "export" {
			return false
		}
	}
	return where == "" || c.outsideAny(c.args)
}

// taskText finds what a script of package.json or a target of a Makefile runs.
func (c *prog) taskText(file, name string) string {
	dir := c.cwd
	if d := c.option("-C", "--prefix", "--directory", "--dir", "--cwd"); d != "" {
		dir = resolve(d, dir)
	}
	path := filepath.Join(dir, file)
	all, ok := c.text(path)
	if !ok {
		return ""
	}
	if file == "package.json" {
		m := regexp.MustCompile(`"` + regexp.QuoteMeta(name) + `"\s*:\s*"((?:[^"\\]|\\.)*)"`).FindStringSubmatch(all[max(0, strings.Index(all, `"scripts"`)):])
		if m == nil {
			return ""
		}
		return strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(m[1])
	}
	var lines []string
	in := false
	for _, l := range strings.Split(strings.ReplaceAll(all, "\\\n", " "), "\n") {
		switch {
		case strings.HasPrefix(l, "\t"):
			if in {
				lines = append(lines, reMakeVar.ReplaceAllString(strings.ReplaceAll(strings.TrimLeft(l, "\t @-+"), "$$", "\x01"), "$$$1"))
			}
		case strings.Contains(l, ":") && !strings.Contains(l, ":=") && !strings.HasPrefix(l, "#") && !strings.HasPrefix(l, "."):
			before, _, _ := strings.Cut(l, ":")
			in = name == "" && len(lines) == 0 || words(before)[name] && name != ""
		}
	}
	return strings.ReplaceAll(strings.Join(lines, "\n"), "\x01", "$")
}

var reMakeVar = regexp.MustCompile(`\$[({](\w+)[)}]`)

func (c *prog) pip() bool {
	if c.outsideAny(c.args) || c.has("--user", "--break-system-packages", "--target=/") {
		return true
	}
	switch c.sub() {
	case "install", "uninstall", "download":
		if c.own || c.venv || c.name == "uv" {
			return false
		}
		if v := c.vars["VIRTUAL_ENV"]; v != "" {
			return false
		}
		if c.has("-r", "--requirement", "-e", "--editable", "-t", "--target") || c.sub() == "download" {
			return false
		}
		for _, a := range c.plain[1:] {
			if !strings.HasPrefix(a, ".") && !strings.HasSuffix(a, ".whl") && !c.needs(a) {
				return true // for the whole computer, and the project does not name it
			}
		}
		return false
	case "config":
		return c.word(1) != "list" && c.word(1) != "get" && c.word(1) != "debug"
	}
	return false
}

// needs: does the project itself name this package?
func (c *prog) needs(pkg string) bool {
	pkg = strings.ToLower(regexp.MustCompile(`[\[<>=~!@;].*`).ReplaceAllString(pkg, ""))
	if pkg == "pip" || pkg == "setuptools" || pkg == "wheel" {
		return false
	}
	for _, f := range []string{"requirements.txt", "requirements-dev.txt", "dev-requirements.txt", "pyproject.toml", "setup.py", "setup.cfg", "Pipfile", "tox.ini"} {
		if text, ok := c.text(filepath.Join(c.g.dir, f)); ok && strings.Contains(strings.ToLower(text), pkg) {
			return true
		}
	}
	return false
}

// ---- Git ----

var (
	safeGit = words(`add status diff log show commit rev-parse rev-list ls-files ls-tree ls-remote blame annotate grep describe mv rm restore reset clean checkout switch branch tag stash rebase bisect worktree
		merge merge-base merge-tree merge-file cherry-pick revert am apply fetch pull clone init cat-file shortlog help version cherry show-ref show-branch check-ignore check-attr check-ref-format format-patch notes archive bundle rerere range-diff
		whatchanged var count-objects fsck verify-pack verify-commit name-rev for-each-ref stripspace interpret-trailers read-tree write-tree hash-object update-index symbolic-ref sparse-checkout pack-refs repack column diff-tree diff-index diff-files
		get-tar-commit-id request-pull mailinfo patch-id commit-tree mktree mktag submodule remote config lfs gc reflog update-ref maintenance push flow`)
	reGitKey = regexp.MustCompile(`(?i)^(user\.(name|email)|init\.defaultbranch|(pull|merge|rebase|fetch|push|diff|commit|tag|rerere|advice|color|status|log|blame|branch|core\.(autocrlf|eol|safecrlf|filemode|ignorecase|quotepath|longpaths|symlinks|abbrev|whitespace|commentchar)|gc\.auto|apply|stash|submodule\.(recurse|fetchjobs)|feature|index|pack|grep|column|format|i18n|versionsort)(\.[\w./-]+)*)$`)
	reGitRun = regexp.MustCompile(`(?i)(external|textconv|command|driver|cmd|template|gpgsign.*program|recursesubmodules)$|^remote\.|^merge\.tool|^diff\.tool`)
)

func (c *prog) git() bool {
	for i := 0; i < len(c.args); i++ {
		a := c.args[i]
		switch {
		case a == "-C" && i+1 < len(c.args):
			if i++; c.outside(c.args[i]) || strings.HasPrefix(c.args[i], "$") && !c.told {
				return true
			}
		case a == "-c" && i+1 < len(c.args):
			i++
			if k, v, _ := strings.Cut(c.args[i], "="); !gitKey(k) && !(v != "" && rePlainWord.MatchString(v)) && v != "/dev/null" {
				return true
			}
		case strings.HasPrefix(a, "--git-dir") || strings.HasPrefix(a, "--work-tree") || strings.HasPrefix(a, "--exec-path="):
			if c.outside(a) || !strings.Contains(a, "=") || strings.HasPrefix(a, "--exec-path") {
				return true
			}
		case strings.HasPrefix(a, "-"):
		default:
			return c.gitDo(a, c.args[i+1:])
		}
	}
	return false
}

func gitKey(k string) bool { return reGitKey.MatchString(k) && !reGitRun.MatchString(k) }

func (c *prog) gitDo(do string, rest []string) bool {
	all := " " + strings.Join(rest, " ") + " "
	is := func(list string) bool { return len(rest) > 0 && words(list)[rest[0]] }
	switch do {
	case "push", "flow":
		return true
	case "config":
		if c.has("--global", "--system", "-f", "--file", "--edit", "-e") {
			return !c.has("--get", "--list", "-l", "--get-all", "--get-regexp") || c.has("-f", "--file")
		}
		var plain []string
		for _, a := range rest {
			if !strings.HasPrefix(a, "-") && a != "set" && a != "unset" && a != "get" && a != "list" {
				plain = append(plain, a)
			}
		}
		if is(`get list`) || c.has("--get", "--get-all", "--get-regexp", "-l", "--list") || len(plain) == 1 && !c.has("--unset", "--unset-all") && !is(`unset`) {
			return false
		}
		return len(plain) == 0 || !gitKey(plain[0])
	case "remote":
		return len(rest) > 0 && !is(`-v show get-url add prune update --verbose`) || strings.Contains(all, "::")
	case "rebase", "bisect", "submodule":
		for i, a := range rest {
			if v, ok := strings.CutPrefix(a, "--exec="); ok && c.reading.sub().line(v) {
				return true
			}
			if i+1 < len(rest) && do == "rebase" && (a == "--exec" || a == "-x") && c.reading.sub().line(rest[i+1]) {
				return true
			}
			if i+1 < len(rest) && (do == "bisect" && a == "run" || do == "submodule" && a == "foreach") {
				rest = rest[i+1:]
				for len(rest) > 0 && strings.HasPrefix(rest[0], "-") {
					rest = rest[1:]
				}
				if len(rest) == 1 {
					return c.reading.sub().line(rest[0])
				}
				return c.reading.sub().call(rest, input{})
			}
		}
	case "fetch", "pull", "clone", "ls-remote":
		if strings.Contains(all, "::") || strings.Contains(all, "--upload-pack") || do == "clone" && (strings.Contains(all, " -u ") || strings.Contains(all, " -c ") || strings.Contains(all, "--config") || strings.Contains(all, "--template")) {
			return true
		}
		if do == "clone" {
			c.files.murky = true
		}
	case "gc", "reflog", "update-ref", "maintenance":
		return strings.Contains(all, " --prune") || strings.Contains(all, " expire ") || strings.Contains(all, " delete ") || strings.Contains(all, " -d ") || is(`start register`)
	case "lfs":
		return is(`push`)
	case "archive":
		return strings.Contains(all, "--remote") || c.outsideAny(rest)
	case "grep":
		if strings.Contains(all, " -O") || strings.Contains(all, "--open-files") {
			return true
		}
		rest = withoutPattern("grep", rest)
	}
	if !safeGit[do] || c.has("--ext-diff") {
		return true
	}
	var paths []string
	for i := 0; i < len(rest); i++ {
		if a := rest[i]; a == "-m" || a == "-am" || a == "--message" || a == "--grep" || a == "-S" || a == "-G" || a == "--author" || a == "--format" {
			i++
			continue
		}
		paths = append(paths, rest[i])
	}
	return c.outsideAny(paths)
}

// gitLeaks: showing or committing a file with secrets.
func (c *prog) gitLeaks() bool {
	do := ""
	var rest []string
	for i := 0; i < len(c.args); i++ {
		if a := c.args[i]; a == "-C" || a == "-c" {
			i++
		} else if !strings.HasPrefix(a, "-") {
			do, rest = a, c.args[i+1:]
			break
		}
	}
	switch do {
	case "credential", "credential-store", "credential-cache", "credential-manager":
		return true
	case "add", "commit", "show", "diff", "blame", "cat-file", "log", "grep", "stash", "archive", "annotate", "hash-object":
	default:
		return false
	}
	if c.has("--stat", "--name-only", "--name-status", "--numstat", "--oneline", "--quiet") {
		return false
	}
	if do == "grep" {
		rest = withoutPattern("grep", rest)
	}
	for i, a := range rest {
		if a == ":!" || strings.HasPrefix(a, ":!") || strings.HasPrefix(a, ":(exclude)") || i > 0 && (rest[i-1] == "-m" || rest[i-1] == "-am" || rest[i-1] == "--message" || rest[i-1] == "-F" && do == "commit") {
			continue
		}
		if c.secret(a) {
			return true
		}
		if do == "add" && (a == "-A" || a == "--all" || a == "." || a == "*" || a == "-f") && c.unguarded() {
			return true
		}
	}
	return false
}

// unguarded: a file with secrets lies in the copy and git is not told to leave it out.
func (r *reading) unguarded() bool {
	ignored, _ := r.text(filepath.Join(r.g.dir, ".gitignore"))
	found, _ := filepath.Glob(filepath.Join(r.g.dir, "*"))
	hidden, _ := filepath.Glob(filepath.Join(r.g.dir, ".*"))
	for _, f := range append(found, hidden...) {
		name := filepath.Base(f)
		if !looksSecret(name) {
			continue
		}
		left := false
		for _, l := range strings.Split(ignored, "\n") {
			ok, _ := filepath.Match(strings.Trim(strings.TrimSpace(l), "/"), name)
			left = left || ok
		}
		if !left {
			return true
		}
	}
	return false
}
