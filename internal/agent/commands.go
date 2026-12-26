package agent

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// prog is one program with its words, ready to be judged.
type prog struct {
	*reading
	name  string   // lower case, without folder
	first string   // as written
	args  []string // all words after the name
	plain []string // those that are no option and no option's value
	near  bool     // it asks a server of this computer, or a database, and only for something
	in    input
	own   bool // a program of the project: inside the copy, or among its installed packages
}

// A program without a rule of its own is ordinary when it is on one of these two lists, when it belongs to the
// project, or when its name and words say that it checks, builds or shows something (see stranger).
var (
	ordinaryTools = words(`ls cat head tail wc pwd true false test [ : stat file tree uniq cut tr diff cmp comm paste join
		basename dirname which type nl sort jq yq less more bat eza exa realpath readlink du df date uname nproc arch whoami id hostname
		ps pgrep pidof top lsof ss netstat free uptime vmstat seq yes tput stty tty locale cal bc factor numfmt shuf clear md5 xxd od hexdump
		strings size strip ldd nm objdump readelf otool md5sum sha1sum sha256sum sha512sum shasum cksum column fold fmt expand unexpand rev tac split csplit
		iconv dos2unix unix2dos sponge grep egrep fgrep rg ag ack sed awk gawk mawk mkdir touch cp mv ln tee chmod chown install patch tar zip
		unzip gzip gunzip zcat bzip2 bunzip2 xz unxz zstd unzstd 7z sleep wait read return exit break continue shift jobs fg bg disown hash umask
		ulimit history dirs popd let getopts mktemp mkfifo shopt mapfile readarray unset unalias enable caller getconf dd base64 base32 cd
		pandoc convert magick ffmpeg ffprobe identify dot plantuml xmllint xsltproc gettext msgfmt xgettext tokei cloc scc openssl
		md ren cls copy move xcopy robocopy where findstr dir more
		get-content gc cat get-childitem gci get-item get-itemproperty get-location get-process get-date get-command get-help get-member get-filehash get-random get-variable
		select-string set-content add-content out-file out-string out-null out-host out-default new-item new-guid rename-item copy-item move-item test-path split-path
		join-path resolve-path convert-path write-output write-host write-error write-warning write-verbose measure-object measure-command select-object select where-object sort-object
		group-object compare-object foreach-object format-table format-list tee-object convertto-json convertfrom-json import-csv export-csv convertto-csv
		convertfrom-csv compress-archive expand-archive set-location sl push-location pop-location set-strictmode start-sleep clear-host clear-variable`)
	// Tools for building and testing. The first are given files or names of tests; the others are told what to do.
	fileTools = words(`concurrently hyperfine gofmt gofumpt goimports golangci-lint staticcheck gopls gotestsum gosec govulncheck revive errcheck golines mockgen stringer rustc rustfmt gcc g++ cc c++ clang clang++ clang-format clang-tidy cppcheck
		cpplint ld ar ctest bear gcov gcovr javac jar kotlinc kotlin scala scalac scalafmt ktlint detekt swiftc swiftlint swiftformat hlint ormolu erl luac luacheck stylua selene busted nim ocaml tsc
		vue-tsc size-limit openapi-typescript svelte-check eslint oxlint prettier dprint stylelint standard xo depcheck madge jest vitest mocha ava c8 nyc tap karma rollup esbuild babel tsup parcel nodemon
		serve http-server live-server json-server kill-port rimraf mkdirp commitlint tailwindcss postcss sass rspec rubocop standardrb uvicorn gunicorn hypercorn msbuild phpunit phpstan psalm pint
		phpcs rector sorbet srb brakeman pytest py.test tox nox black isort flake8 pylint mypy pyright ty pyre sphinx-build bandit vulture interrogate yapf autopep8 pydocstyle codespell typos yamllint taplo
		actionlint markdownlint markdownlint-cli2 shellcheck shfmt bats hadolint tflint ansible-lint redis-server postgres mongod mysqld memcached pg_isready`)
	devTools = words(`go java wire sqlc ent air dlv templ cmake ninja meson ccache lcov gdb lldb valgrind strace perf sbt swift xcodebuild flutter dart ghc stack cabal elixir mix rebar3 zig dune biome knip playwright cypress
		vite next nuxt astro remix gatsby ng webpack swc turbo nx lerna gulp grunt storybook patch-package husky lint-staged lefthook rails flask django-admin celery ruff coverage pre-commit mkdocs alembic
		sqlfluff djlint semgrep checkov pdm hatch pipenv protoc buf goreleaser changeset prisma drizzle-kit knex sequelize typeorm openapi-generator pg_ctl initdb mysqladmin createdb pg_dump`)
	// These reach other machines, accounts or the rest of this one, and nothing on the line shows that they only look.
	reachesOut = words(`ssh scp sftp nc ncat netcat socat telnet ftp nmap sudo su doas runas at chroot nsenter unshare reboot shutdown halt poweroff
		osascript start start-process mail sendmail security reg eval invoke-expression iex claude codex gemini grok gatehouse invoke-command
		op pass bw rbw lpass gopass keepassxc-cli secret-tool dcli infisical doppler chamber aws-vault sops credstash envchain ansible-vault gpg gpg2 age
		stop-process stop-service start-service restart-service set-service set-executionpolicy set-itemproperty new-itemproperty new-service register-scheduledtask set-acl`)
	deletes   = words(`rm rmdir unlink truncate shred del erase rd remove-item ri clear-content rimraf trash`)
	shells    = words(`sh bash zsh dash ksh fish ash pwsh powershell cmd`)
	scripting = words(`python python2 python3 pypy pypy3 node nodejs perl ruby php deno bun lua Rscript tsx ts-node esno vite-node`)
	runners   = words(`jest vitest mocha pytest py.test rspec phpunit ctest tox nox playwright cypress bats tap ava busted`)
	// Options of these take the next word.
	valued = map[string]map[string]bool{
		"npm": words(`--prefix -C --workspace -w --registry --tag --filter`), "pnpm": words(`--filter -F -C --dir --prefix`), "yarn": words(`--cwd`),
		"make": words(`-C -f --file --directory -j -o -W`), "just": words(`-f --justfile -d`), "task": words(`-t -d`),
		"cargo": words(`-p --package --manifest-path --features --bin --example --test --target --target-dir --color -j`), "go": words(`-C`),
		"gh": words(`-R --repo`), "kubectl": words(`-n --namespace --context -o --output -l --selector -f -c --container --kubeconfig`), "helm": words(`-n --namespace -f --values --set --kube-context`),
		"git": words(`-C -c`), "concurrently": words(`-n --names -c --prefix-colors -p --prefix --restart-tries`), "hyperfine": words(`-w --warmup -r --runs -n --command-name -m -M`), "conda": words(`-p --prefix -n --name -f --file -c --channel`), "mamba": words(`-p --prefix -n --name -f --file -c --channel`),
		"aws": words(`--region --profile --output --query`), "gcloud": words(`--project --format --filter --zone --region`), "heroku": words(`-a --app -r`),
		"docker": words(`--context -H --host -c`), "compose": words(`-f --file -p --project-name --profile --env-file --project-directory`), "terraform": words(`-chdir`),
		"rails": words(`-e --environment`), "prisma": words(`--schema`), "mvn": words(`-f -pl -P`), "gradle": words(`-p -b -x`), "gradlew": words(`-p -b -x`), "turbo": words(`--filter`), "bun": words(`--cwd --filter`),
		"swift": words(`-c --configuration --product --target --package-path`), "base64": words(`-w`),
	}
	reShC   = regexp.MustCompile(`^-[a-z]*c$`)
	reTime  = regexp.MustCompile(`^[0-9.]+[smhd]?$|^\{\}$`)
	reLocal = regexp.MustCompile(`^([a-z][a-z0-9+]*://)?([^/@]*@)?(localhost|127\.0\.0\.1|0\.0\.0\.0|\[::1\]|host\.docker\.internal)([:/?]|$)`)
)

func buildTool(name string) bool { return fileTools[name] || devTools[name] }

func (r *reading) call(args []string, in input) bool {
	if len(args) == 0 {
		return false
	}
	c := &prog{reading: r, first: args[0], args: args[1:], in: in}
	c.name = strings.ToLower(args[0][strings.LastIndexAny(args[0], `/\`)+1:])
	for _, ext := range []string{".exe", ".cmd", ".bat"} {
		if !strings.Contains(args[0], "/") {
			c.name = strings.TrimSuffix(c.name, ext)
		}
	}
	if body := r.funcs[args[0]]; body != nil {
		if r.depth++; r.depth > 8 {
			return true
		}
		defer func() { r.depth-- }()
		return r.stmt(body, in)
	}
	if strings.Contains(c.name, "$") || c.name == "" {
		return !r.told
	}
	if len(c.args) == 1 && (c.args[0] == "--version" || c.args[0] == "--help" || c.args[0] == "-V" || c.args[0] == "version") && !strings.ContainsAny(c.first, "/$") {
		return false
	}
	if strings.Contains(c.first, "/") {
		p := resolve(c.first, r.cwd)
		made := r.files.made[p]
		if !r.outside(c.first) {
			if !made {
				delete(r.files.made, p) // named here to run it, not to make it
			}
			c.own = true
			if c.runs(c.first, "") {
				return true
			}
		} else if filepath.Base(filepath.Dir(c.first)) != "bin" || !reSystem.MatchString(c.first) && !reProgram.MatchString(c.first) && !buildTool(c.name) {
			return !r.told
		}
	} else {
		c.own = r.package_(c.name)
	}
	take := valued[c.name]
	for i := 0; i < len(c.args); i++ {
		if a := c.args[i]; take[a] {
			i++
		} else if a != "" && (a[0] != '-' || a == "-") {
			c.plain = append(c.plain, a)
		}
	}
	if builds := manages[c.name] != nil || buildTool(c.name) || services[c.name] || does[c.name] != nil || strings.HasPrefix(c.name, "pip") || c.sure && (scripting[c.name] || shells[c.name] || c.own); builds && !c.told && c.rebuilt() {
		return true
	}
	return c.leaks() || !c.rehearses() && c.judge() || c.sure && !c.known()
}

// package_ is a tool among the project's installed packages.
func (r *reading) package_(tool string) bool {
	if tool == "" || strings.ContainsAny(tool, `/\`) {
		return false
	}
	return exists(filepath.Join(r.cwd, "node_modules", ".bin", tool)) || exists(filepath.Join(r.g.dir, "node_modules", ".bin", tool))
}

func (c *prog) sub() string { return c.word(0) }

func (c *prog) word(i int) string {
	if i >= 0 && i < len(c.plain) {
		return c.plain[i]
	}
	return ""
}

func (c *prog) has(flags ...string) bool {
	for _, a := range c.args {
		if a == "--" {
			return false
		}
		for _, f := range flags {
			if a == f || strings.HasPrefix(a, f+"=") {
				return true
			}
		}
	}
	return false
}

// option gives the value of an option, wherever it stands.
func (c *prog) option(flags ...string) string {
	for i, a := range c.args {
		for _, f := range flags {
			if a == f && i+1 < len(c.args) {
				return c.args[i+1]
			}
			if v, ok := strings.CutPrefix(a, f+"="); ok {
				return v
			}
		}
	}
	return ""
}

func (c *prog) line() string { return strings.Join(c.args, " ") }

// then judges another program that this one starts.
func (c *prog) then(args []string) bool { return c.reading.call(args, c.in) }

func (c *prog) judge() bool {
	switch name := c.name; {
	case name == "security" && c.sub() == "find-identity":
		return false // names of certificates, for signing
	case (name == "gpg" || name == "gpg2") && c.has("--verify", "--list-keys", "-k", "--fingerprint"):
		return c.outsideAny(c.args)
	case reachesOut[name] && !(name == "eval"), strings.HasPrefix(name, "mkfs"):
		if name == "nc" || name == "ncat" || name == "netcat" {
			return !c.has("-z", "-zv", "-vz") || !reLocal.MatchString(c.sub())
		}
		return true
	case name == "cd" || name == "pushd" || name == "set-location" || name == "sl" || name == "push-location":
		return c.goes()
	case name == "source" || name == ".":
		return c.sources()
	case name == "eval":
		return strings.Contains(c.line(), "$") && !c.told || c.reading.line(c.line())
	case shells[name]:
		return c.shell()
	case scripting[name] && !(name == "bun" && !c.has("-e", "--eval") && !strings.Contains(c.sub(), ".")):
		return c.script()
	case wraps[name] != nil:
		return c.wrapped(wraps[name])
	case deletes[name]:
		return c.erases()
	case name == "concurrently" || name == "hyperfine" || name == "start-server-and-test":
		for _, a := range c.plain {
			if a = strings.Replace(a, "npm:", "npm run ", 1); !reLocal.MatchString(a) && !reNumber.MatchString(a) && c.reading.sub().line(a) {
				return true
			}
		}
		return false
	case webGets[name]:
		return c.fetches()
	case name == "kill" || name == "pkill" || name == "killall" || name == "taskkill" || name == "fuser":
		return c.stops()
	case name == "find" || name == "fd":
		return c.find()
	case name == "git":
		return c.git()
	case name == "docker" || name == "podman" || name == "nerdctl" || name == "docker-compose" || name == "podman-compose":
		return c.docker()
	case databases[name]:
		return c.database()
	case name == "npx" || name == "bunx" || name == "pnpx" || (c.sub() == "dlx" || c.sub() == "exec" || c.sub() == "x" || c.sub() == "create") && (name == "npm" || name == "pnpm" || name == "yarn" || name == "bun"):
		return c.npx()
	case name == "pip" || name == "pip3":
		return c.pip()
	case manages[name] != nil:
		return c.manager()
	case services[name]:
		return !c.looks() || c.awayFiles()
	case name == "trap" || name == "alias":
		for _, a := range c.plain[:min(1, len(c.plain))] {
			if _, v, ok := strings.Cut(a, "="); ok && name == "alias" {
				a = v
			}
			return c.reading.sub().line(a)
		}
		return false
	case name == "echo" || name == "printf" || name == "write-output" || name == "write-host" || name == "print":
		return false // whether it prints a secret has been looked at already
	case name == "printenv" || name == "set":
		return false
	case name == "tee":
		for _, f := range c.plain {
			c.writes(f, c.in.text, c.in.given)
		}
	case name == "base64" || name == "base32" || name == "xxd" || name == "openssl":
		c.files.murky = c.files.murky || c.has("-d", "-D", "--decode", "-r")
		if name == "openssl" && c.option("-subj") != "" {
			c.args = append([]string(nil), c.args...)
			for i := range c.args[1:] {
				if c.args[i] == "-subj" {
					c.args[i+1] = ""
				}
			}
		}
	case name == "go":
		return c.golang()
	case name == "read" || name == "mapfile" || name == "readarray":
		for _, v := range c.plain {
			delete(c.vars, v)
			if c.in.list {
				c.vars[v] = c.in.sample
			}
		}
		return false
	case name == "open" || name == "xdg-open":
		return !reLocal.MatchString(c.sub()) && (strings.Contains(c.sub(), ":") || strings.HasPrefix(c.sub(), "-") || c.awayAny(c.args))
	case name == "dig" || name == "nslookup" || name == "host" || name == "ping" || name == "traceroute" || name == "whois":
		return strings.Contains(c.line(), "$")
	case name == "rsync":
		return strings.Contains(c.line(), ":") || c.outsideAny(c.args)
	case name == "crontab":
		return !c.has("-l")
	case name == "rustup" || name == "nvm" || name == "pyenv" || name == "rbenv" || name == "asdf" || name == "mise" || name == "fnm" || name == "volta":
		return !c.looks() && c.sub() != "use" && c.sub() != "activate" && c.sub() != "local" && c.sub() != "shell"
	case name == "corepack":
		return !words(`npm pnpm yarn`)[strings.SplitN(c.sub(), "@", 2)[0]] || c.then(append([]string{strings.SplitN(c.sub(), "@", 2)[0]}, c.args[1:]...))
	case name == "conda" || name == "mamba":
		return c.conda()
	case name == "pod":
		return !words(`install update outdated init lib spec repo deintegrate env list search`)[c.sub()] || c.word(1) == "push" || c.awayAny(c.args)
	case macLooks[name] != "":
		return !regexp.MustCompile(macLooks[name]).MatchString(c.line())
	case name == "xcrun":
		if len(c.args) == 0 || c.has("--find", "-f", "--show-sdk-path", "--show-sdk-version", "--sdk") && len(c.plain) < 3 {
			return false
		}
		return !(c.sub() == "simctl" && c.word(1) == "list") && c.then(c.args)
	case name == "ssh-keygen":
		return c.option("-f") == "" || c.has("-y", "-R") || c.awayAny(c.args)
	case name == "bazel" || name == "bazelisk":
		return c.sub() != "build" && c.sub() != "test" && c.sub() != "query" && c.sub() != "info" && c.sub() != "clean"
	}
	if c.runsOther() || c.project() {
		return true
	}
	return !c.own && !ordinaryTools[c.name] && !buildTool(c.name) && c.stranger() || c.awayAny(c.args)
}

// macLooks: what these must be told to only show something.
var macLooks = map[string]string{
	"sw_vers": `^`, "xcode-select": `^(-p|--print-path|-v|--version)$`, "defaults": `^(read|read-type|domains|find)\b`, "sysctl": `^(-n |-a$)?[\w. ]*$`,
	"plutil": `^(-lint|-p) `, "pkgutil": `^--(pkgs|pkg-info|files|check-signature)`, "codesign": `^(-d|-v|--display|--verify)`, "lipo": `^(-info|-archs)`, "dwarfdump": `.`,
	"system_profiler": `^SP(Software|Hardware|DeveloperTools)DataType`, "diskutil": `^(list|info)`, "spctl": `^(-a|--assess|--status)`,
}

// Options that hand another program to run to a tool that is itself harmless.
var reRuns = regexp.MustCompile(`^--?(to-command|checkpoint-action|rsh|use-compress-program|open-files-in-pager|[a-z-]*exec|pre|pager|ext-diff|shell-command)(=|$)|^\+.*!`)

// runsOther looks at what tools that read and write files are told to do.
func (c *prog) runsOther() bool {
	all := strings.Join(c.args, "\n")
	for _, a := range c.args {
		if reRuns.MatchString(a) && c.name != "nodemon" {
			return true
		}
	}
	switch c.name {
	case "sed":
		if strings.Contains(all, "-i") && reBuild.MatchString(filepath.Base(c.word(len(c.plain)-1))) {
			for _, a := range c.plain {
				if len(a) > 2 && a[0] == 's' { // s|old|new|
					a = strings.NewReplacer(`\`+a[1:2], a[1:2], a[1:2], "\n").Replace(a)
				}
				c.files.edits = append(c.files.edits, a)
			}
		}
		return reSed.MatchString(all)
	case "cp", "copy", "copy-item":
		c.moves()
	case "awk", "gawk", "mawk":
		return reAwk.MatchString(all)
	case "chmod":
		return c.sub() != "" && reSetID.MatchString(c.sub())
	case "mv", "move", "move-item":
		c.moves()
		return c.has("/dev/null") || len(c.plain) > 1 && c.plain[len(c.plain)-1] == "/dev/null"
	}
	return false
}

var (
	reSed   = regexp.MustCompile(`[wrWR]\s+(/|~|\.\.)|(?m:^[^\n]*\bs[/|#,][^\n]*[/|#,][gpiIM0-9]*e[gpiIM0-9]*\s*($|[;}]))|(?m:(^|;)\s*[0-9$]*e\s)`)
	reAwk   = regexp.MustCompile(`system\s*\(|\|\s*"|"\s*\||getline|>\s*"(/|~|\.\.)|ENVIRON`)
	reSetID = regexp.MustCompile(`[ugoa]*\+[rwx]*s|^[2-7][0-7]{3}$`)
	// What a tool says about itself.
	reChecker = regexp.MustCompile(`(?i)(lint|fmt|format|check|test|spec|pretty|style|typed?$|types$|cov|bench|audit|analy|valid|verif|compile|build|doc|gen$|diff|count)`)
	gentle    = words(`check lint fmt format test tests build compile validate verify list ls show view version help status diff doctor info docs stats count scan analyze analyse report
		typecheck coverage bench inspect explain graph tree watch detect search query print parse preview`)
	reSource = regexp.MustCompile(`(?i)\.(py|js|mjs|cjs|ts|tsx|jsx|go|rs|rb|java|kt|swift|c|h|cc|cpp|hpp|cs|php|lua|sh|sql|css|scss|html|vue|svelte|json|ya?ml|toml|xml|md|txt|csv|proto|tf|graphql|lock|ini|cfg)$`)
)

// stranger: nobody has said what this program does. It is ordinary when its name says that it checks or builds, or
// when all it is given is files of the copy or words that only look.
func (c *prog) stranger() bool {
	if c.told || reChecker.MatchString(c.name) {
		return false
	}
	seen := false
	for i, a := range c.args {
		switch {
		case strings.HasPrefix(a, "-"):
		case gentle[a], reSource.MatchString(a) && !strings.Contains(a, " "):
			seen = true
		case a == ".", strings.ContainsAny(a, "/*") && !strings.Contains(a, " "), exists(resolve(a, c.cwd)): // says nothing by itself
		case i > 0 && strings.HasPrefix(c.args[i-1], "--") && !strings.Contains(c.args[i-1], "="):
		default:
			return true
		}
	}
	return !seen
}

// ---- Words that say what a task does ----

var (
	reParts    = regexp.MustCompile(`[-_.:/@]+`)
	reHump     = regexp.MustCompile(`([a-z])([A-Z])`)
	reTearDown = regexp.MustCompile(`tear[-_:. ]down`)
	publishes  = words(`publish unpublish deploy undeploy redeploy release push upload ship promote rollout yank submit login logout signin`)
	destroys   = words(`reset drop flush wipe nuke destroy teardown decommission deprovision demolish purge truncate erase fresh dropall dropdb resetdb wipedb rollback downgrade obliterate`)
	removes    = words(`clear clean delete remove empty kill`)
	holdings   = words(`db database databases data all prod production tables table volumes volume bucket users everything`)
	buildWords = words(`build assemble bundle compile generate prepare package install`)
	prodWork   = words(`migrate migration migrations seed sync restore import backfill`)
	onlyAbout  = words(`test tests testing check checks verify validate lint dry dryrun notes note example examples mock mocks fixture fixtures spec specs doc docs status plan list help simulate changelog cache caches logs log typecheck preflight e2e unit storybook types`)
	reTestName = regexp.MustCompile(`(?i)(^|[^a-z])(test|tests|testing|ci|e2e|tmp|temp|scratch|sandbox)([^a-z]|$)`)
)

// saysHarm reads a name such as db:reset, deploy-staging or test_release: does the task publish, or destroy data?
func saysHarm(name string) (publish, destroy bool) {
	name = name[strings.LastIndexAny(name, `/\`)+1:]
	name = strings.TrimSuffix(name, reSource.FindString(name))
	name = reTearDown.ReplaceAllString(strings.ToLower(reHump.ReplaceAllString(name, "$1-$2")), "teardown")
	if a, b, ok := strings.Cut(name, "and-"); ok && strings.HasSuffix(a, "-") {
		p1, d1 := saysHarm(a)
		p2, d2 := saysHarm(b)
		return p1 || p2, d1 || d2
	}
	parts := reParts.Split(name, -1)
	has := map[string]bool{}
	for _, p := range parts {
		if onlyAbout[p] {
			return false, false
		}
		has[p] = true
	}
	any := func(set map[string]bool) bool {
		for p := range has {
			if set[p] {
				return true
			}
		}
		return false
	}
	publish = any(publishes)
	if has["release"] && any(buildWords) {
		delete(has, "release") // a release build stays here
		publish = any(publishes)
	}
	return publish || (has["prod"] || has["production"]) && any(prodWork), any(destroys) || any(removes) && any(holdings) && !has["build"]
}

// harm: does this word name such a task? What only touches a test database does no harm.
func (c *prog) harm(word string) bool {
	if word == "" || strings.HasPrefix(word, "-") {
		return false
	}
	p, d := saysHarm(word)
	return c.sure && reShips.MatchString(filepath.Base(word)) || p || d && !c.testing()
}

// testing: the line says that it works on a test database or environment.
func (c *prog) testing() bool {
	for k, v := range c.vars {
		if (strings.HasSuffix(k, "_ENV") || k == "ENV" || strings.Contains(k, "DATABASE") || strings.Contains(k, "SETTINGS") || strings.Contains(k, "DB")) && reTestName.MatchString(v) {
			return true
		}
	}
	for i, a := range c.args {
		if k, v, ok := strings.Cut(a, "="); ok && (strings.HasSuffix(k, "_ENV") || strings.HasPrefix(k, "--env") || strings.HasPrefix(k, "--settings") || strings.HasPrefix(k, "--database")) && reTestName.MatchString(v) {
			return true
		}
		if (a == "--env" || a == "-e" || a == "--environment" || a == "--settings" || a == "--database") && i+1 < len(c.args) && reTestName.MatchString(c.args[i+1]) {
			return true
		}
	}
	return false
}

// project judges the project's own programs and frameworks by the words they get, and by the script's text.
func (c *prog) project() bool {
	if ordinaryTools[c.name] {
		return false
	}
	if runners[c.name] || onlyLooksAt(c.name) {
		return false
	}
	return c.tasks(c.plain)
}

func onlyLooksAt(name string) bool {
	for _, p := range reParts.Split(name, -1) {
		if onlyAbout[p] {
			return true
		}
	}
	return false
}

// tasks looks at the first two words, which name what to do; later ones are what to do it with.
func (c *prog) tasks(plain []string) bool {
	for i, a := range plain {
		if i > 1 {
			break
		}
		if reSource.MatchString(a) || strings.HasPrefix(a, "./") || strings.HasPrefix(a, "/") || strings.Contains(a, "=") {
			continue
		}
		if c.name == "flyway" && a == "clean" || c.harm(a) {
			return true
		}
		if c.schema(a, plain[i+1:]) {
			return true
		}
	}
	return false
}

// schema: loading a schema replaces the tables that are there.
func (c *prog) schema(a string, next []string) bool {
	return (a == "db:schema:load" || a == "db:setup" || a == "db:structure:load" || c.has("--force-reset", "--accept-data-loss")) && !c.testing()
}

// runs judges a script of the project: by its name, and by what it says when it can be read. A script that this very
// line wrote is read as strictly as the line itself.
func (r *reading) runs(file, lang string) bool {
	c := &prog{reading: r}
	p := resolve(file, r.cwd)
	text, known := r.text(file)
	wrote, here := r.files.wrote[p]
	if !known && (here && wrote == nil || !exists(p)) && r.files.murky {
		return true // it came from the download
	}
	if !known && !here && !r.g.inside(p) && !r.files.made[p] && !r.g.ownTemp(p) {
		return !r.told // nobody can say what it is
	}
	if c.harm(file) || r.sure && here {
		return true
	}
	if !known {
		return r.sure && (lang == "sh" || !exists(p))
	}
	if lang == "" {
		switch ext := filepath.Ext(file); {
		case ext == ".py" || strings.HasPrefix(text, "#!") && strings.Contains(firstLine(text), "python"):
			lang = "python"
		case ext == ".js" || ext == ".mjs" || ext == ".ts" || strings.HasPrefix(text, "#!") && strings.Contains(firstLine(text), "node"):
			lang = "node"
		case ext == ".sh" || ext == ".bash" || ext == "" || strings.HasPrefix(text, "#!") && strings.Contains(firstLine(text), "sh"):
			lang = "sh"
		default:
			lang = "other"
		}
	}
	s := r.sub()
	s.told = !r.sure && (r.told || !here)
	switch {
	case lang == "sh" || lang == "bash":
		return s.line(text)
	case lang == "powershell":
		return s.windows(text)
	case !here:
		return false // a program of the project; its text is for the review, not for this
	case lang == "python" || lang == "node":
		return s.code(text)
	}
	return reActs.MatchString(text)
}

// ---- Secrets on the command line ----

var (
	// These name files without showing what is in them.
	namesOnly = words(`rm rmdir unlink del erase rd remove-item ri touch ls dir get-childitem gci test [ stat chmod chown mkdir echo printf write-output write-host find fd file du basename dirname
		realpath readlink test-path new-item set-content add-content out-file tee export which rimraf split-path join-path trap alias cd`)
	copies   = words(`cp mv ln install copy move copy-item move-item rename-item ren xcopy`)
	reEnvVar = regexp.MustCompile(`\$\{?(?:env:)?([A-Za-z_][A-Za-z0-9_]*)`)
	reItself = regexp.MustCompile(`^\$(env|HOME|PWD)$`)
)

// secret: does this word name a file that looks like it holds secrets?
func (r *reading) secret(a string) bool {
	if a == "" || len(a) > 4096 || strings.ContainsAny(a, "\n") {
		return false
	}
	for _, p := range append(rePieces.Split(a, -1), a) {
		if p = strings.Trim(p, `"'`); p == "" || strings.HasSuffix(p, "/") {
			continue
		}
		if i := strings.IndexAny(p, "*?["); i >= 0 {
			if found, _ := filepath.Glob(resolve(p, r.cwd)); len(found) < 1000 {
				for _, f := range found {
					if looksSecret(f) {
						return true
					}
				}
			}
			if base := filepath.Base(p); base[0] == '.' || strings.HasPrefix(base, "id") {
				for _, known := range []string{".env", ".env.local", ".netrc", ".npmrc", "id_rsa", "id_ed25519"} {
					if ok, _ := filepath.Match(base, known); ok {
						return true
					}
				}
			}
			p = strings.NewReplacer("*", "", "?", "", "[", "", "]", "").Replace(p)
		}
		if !looksSecret(p) {
			continue
		}
		// A bare word such as "credentials" may be anything; it counts when there is such a file.
		if dir := resolve(p, r.cwd); isDir(dir) && !strings.HasPrefix(filepath.Base(p), ".") {
			if len(r.g.secretsIn(dir)) > 0 {
				return true
			}
			continue
		}
		if base := filepath.Base(p); strings.Contains(base, ".") || strings.HasPrefix(base, "id_") || strings.ContainsAny(p, `/\`) || exists(resolve(p, r.cwd)) {
			return true
		}
	}
	return false
}

func secretName(n string) bool {
	return reSecretName.MatchString(n) || reSecretURL.MatchString(strings.ToUpper(n))
}

func secretVar(text string) bool {
	for _, m := range reEnvVar.FindAllStringSubmatch(text, -1) {
		if secretName(m[1]) && m[1] == strings.ToUpper(m[1]) || strings.Contains(m[0], "env:") && secretName(m[1]) {
			return true
		}
	}
	return false
}

// leaks is true when the command shows, copies or commits secrets.
func (c *prog) leaks() bool {
	args := c.args
	switch c.name {
	case "env", "printenv", "set":
		if c.name == "printenv" && len(c.plain) > 0 {
			return secretVar("$" + strings.Join(c.plain, " $"))
		}
		inner := false
		for i, a := range args {
			if c.name == "set" || !strings.HasPrefix(a, "-") && !strings.Contains(a, "=") && !(i > 0 && args[i-1] == "-u") {
				inner = true
			}
		}
		return !inner && !c.told
	case "echo", "printf", "write-output", "write-host", "print":
		return secretVar(c.line())
	case "ps":
		return rePsEnv.MatchString(c.line())
	case "get-childitem", "gci", "dir", "ls", "get-item":
		for _, a := range args {
			if strings.HasPrefix(strings.ToLower(a), "env:") {
				return true
			}
		}
	case "jq":
		if reJqEnv.MatchString(c.sub()) {
			return true
		}
	case "openssl", "ssh-keygen":
		args = nil
		for i, a := range c.args {
			if i == 0 || c.args[i-1] != "-out" && c.args[i-1] != "-keyout" && c.args[i-1] != "-f" && c.args[i-1] != "-CAkey" {
				args = append(args, a)
			}
		}
	case "git":
		return c.gitLeaks()
	case "source", ".":
		if c.told {
			return false
		}
	case "grep", "egrep", "fgrep", "rg", "ag", "sed", "awk", "gawk", "mawk", "yq", "select-string", "findstr":
		args = withoutPattern(c.name, args)
	}
	if namesOnly[c.name] || gitTools[c.name] {
		return false
	}
	if copies[c.name] && len(args) > 1 {
		args = args[:len(args)-1] // where it goes
	}
	for _, a := range args {
		if c.secret(a) {
			return true
		}
	}
	return false
}

var (
	rePsEnv  = regexp.MustCompile(`(^| )(-[A-Za-z]*E|[auxwf]*e[auxwf]*)( |$)`)
	reJqEnv  = regexp.MustCompile(`\$ENV\b|(^|[^.\w"])env\b`)
	gitTools = words(`npx npm pnpm yarn bash sh zsh dash cmd powershell pwsh`) // what they start is judged by itself
)

var patternTakes = map[string]map[string]bool{
	"grep": words(`-A -B -C -m -g -t -d -D --glob --type --max-count --context`),
	"awk":  words(`-F -v`), "sed": {}, "jq": words(`--arg --argjson --indent`),
}

// withoutPattern drops the pattern, which is no file: the value of -e, or else the first plain word.
func withoutPattern(name string, args []string) []string {
	take := patternTakes["grep"]
	switch name {
	case "awk", "gawk", "mawk":
		take = patternTakes["awk"]
	case "sed", "jq", "yq":
		take = patternTakes[strings.Replace(name, "yq", "jq", 1)]
	}
	var out []string
	given := false
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case (a == "--exclude" || a == "--exclude-dir") && i+1 < len(args) && !strings.ContainsAny(args[i+1], "$`"):
			i++
		case (strings.HasPrefix(a, "--exclude=") || strings.HasPrefix(a, "--exclude-dir=")) && !strings.ContainsAny(a, "$`"): // what is left out is not read
		case a == "-e" || a == "--regexp" || a == "--expression" || strings.EqualFold(a, "-pattern"):
			given = true
			i++
		case a == "-f" || a == "--file" || a == "--from-file" || strings.HasPrefix(a, "--file="): // the pattern is in a file
			given = true
			out = append(out, a)
		case take[a]:
			if i++; strings.HasPrefix(a, "--arg") {
				i++
			}
		default:
			given = given || strings.HasPrefix(a, "--files")
			out = append(out, a)
		}
	}
	if given {
		return out
	}
	for i, a := range out {
		if !strings.HasPrefix(a, "-") {
			return append(append([]string(nil), out[:i]...), out[i+1:]...)
		}
	}
	return out
}

// ---- Dry runs ----

// rehearses: a dry run changes nothing, where the tool is known to honour it.
func (c *prog) rehearses() bool {
	dry := false
	for i, a := range c.args {
		if a == "--" {
			break
		}
		dry = dry || a == "--dry-run" && !(i+1 < len(c.args) && (c.args[i+1] == "none" || c.args[i+1] == "false")) ||
			strings.HasPrefix(a, "--dry-run=") && a != "--dry-run=none" && a != "--dry-run=false" || a == "--dryrun"
	}
	short := func(letter string) bool {
		for _, a := range c.args {
			if len(a) > 1 && a[0] == '-' && a[1] != '-' && strings.Contains(a, letter) {
				return true
			}
		}
		return false
	}
	switch c.name {
	case "git":
		return dry && (c.sub() == "push" || c.sub() == "fetch" || c.sub() == "commit" || c.sub() == "clean") || c.sub() == "push" && short("n")
	case "npm", "pnpm", "yarn", "bun", "cargo", "poetry", "uv":
		return dry && c.sub() != "run" && c.sub() != "run-script" && c.sub() != "exec"
	case "kubectl", "helm", "aws", "apt", "apt-get", "brew", "semantic-release", "release-it", "wrangler", "pip", "pip3", "docker-compose", "composer":
		return dry
	case "docker":
		return dry && c.sub() == "compose"
	case "rsync":
		return (dry || short("n")) && !strings.Contains(c.line(), "::")
	case "ansible-playbook", "ansible":
		return c.has("--check", "--syntax-check", "--list-tasks", "--list-hosts")
	case "goreleaser":
		return c.has("--snapshot") || c.option("--skip") == "publish"
	case "make", "gmake":
		return c.has("-n", "--just-print", "--dry-run", "--recon")
	}
	if strings.HasPrefix(c.name, "remove-") || strings.HasPrefix(c.name, "move-") || c.name == "ri" {
		return c.has("-WhatIf", "-whatif")
	}
	if c.own && dry {
		text, _ := c.text(c.first)
		return strings.Contains(text, "dry-run") || strings.Contains(text, "dry_run")
	}
	return false
}

// ---- Places on the command line ----

var (
	reGlued = regexp.MustCompile(`^-[A-Za-z]((?:/|~|\.\.).*)$`)
	reDrive = regexp.MustCompile(`^[A-Za-z]:([\\/]|$)`)
	reHive  = regexp.MustCompile(`(?i)^(hk[a-z]{2,}|cert|wsman|registry|function|variable)::?`)
)

func (r *reading) outsideAny(args []string) bool {
	for _, a := range args {
		if r.outside(a) {
			return true
		}
	}
	return false
}

// awayAny is outsideAny without the pattern, and with installed programs and libraries open to those that only read.
func (c *prog) awayAny(args []string) bool {
	reads := readers[c.name] || strings.HasPrefix(c.name, "get-") || c.name == "select-string" || c.name == "type"
	switch c.name {
	case "grep", "egrep", "fgrep", "rg", "ag", "jq", "yq", "sed", "awk", "gawk", "mawk":
		args = withoutPattern(c.name, args)
	case "echo", "printf", "test", "[", "basename", "dirname":
		return false
	case "ln":
		if len(c.plain) > 1 && regexp.MustCompile(`(^| )-[a-z]*s`).MatchString(c.line()) { // a link is followed from where it lies
			to := c.plain[len(c.plain)-1]
			from := *c.reading
			if from.cwd = resolve(to, c.cwd); !isDir(from.cwd) {
				from.cwd = filepath.Dir(from.cwd)
			}
			return c.outside(to) || from.awayReads(c.plain[:len(c.plain)-1])
		}
		return c.outsideAny(args)
	case "cp", "copy-item", "diff":
		if len(args) > 1 && !c.has("-t", "--target-directory") {
			return c.outside(args[len(args)-1]) || c.awayReads(args[:len(args)-1])
		}
	}
	if reads {
		return c.awayReads(args)
	}
	return c.outsideAny(args)
}

// awayFiles is for remote services, where /a/b is as likely the name of something over there: only what is a file here
// counts.
func (c *prog) awayFiles() bool {
	for _, a := range c.args {
		if _, v, ok := strings.Cut(a, "="); ok && strings.HasPrefix(a, "-") {
			a = v
		}
		if c.outside(a) && (!strings.HasPrefix(a, "/") || exists(a)) {
			return true
		}
	}
	return false
}

func (r *reading) awayReads(args []string) bool {
	for _, a := range args {
		if r.outside(a) && !reSystem.MatchString(filepath.ToSlash(filepath.Clean(a))) {
			return true
		}
	}
	return false
}

// outside is true when a word names a place outside the copy, or git's or an agent's own files.
func (r *reading) outside(a string) bool {
	if strings.HasPrefix(a, "/dev/") {
		return a != "/dev/null" && a != "/dev/zero" && a != "/dev/random" && a != "/dev/urandom" && a != "/dev/tty" && !strings.HasPrefix(a, "/dev/std") && !strings.HasPrefix(a, "/dev/fd/")
	}
	if m := reGlued.FindStringSubmatch(a); m != nil { // -I/usr/include
		return r.outside(m[1]) && !reSystem.MatchString(filepath.ToSlash(m[1]))
	}
	if strings.HasPrefix(a, "-") {
		_, v, ok := strings.Cut(a, "=")
		return ok && r.outside(v)
	}
	if _, v, ok := strings.Cut(a, "="); ok && looksPath(v) {
		return r.outside(v)
	}
	a = strings.TrimPrefix(a, "@")
	if strings.Contains(a, "://") {
		return strings.HasPrefix(strings.ToLower(a), "file:")
	}
	for _, v := range []string{"$HOME", "$OLDPWD", "$XDG_", "$USERPROFILE", "$APPDATA", "$LOCALAPPDATA"} {
		if strings.HasPrefix(a, v) {
			return true
		}
	}
	if reHive.MatchString(a) || len(a) > 1 && a[0] == '~' && a[1] != '/' && a[1] != '\\' {
		return true
	}
	if reDrive.MatchString(a) && !filepath.IsAbs(a) { // a Windows place, whatever this computer is
		return true
	}
	if i := strings.IndexAny(a, "*?[{"); i >= 0 {
		if strings.Contains(a[i:], "..") && !strings.Contains(a[i:], "...") {
			return true
		}
		a = a[:i]
	}
	if !looksPath(a) {
		// An ordinary word matters only when it is a link that leads out, or git's own folder.
		if a == "" || len(a) > 4096 || strings.ContainsAny(a, "\n\x00") {
			return false
		}
		if r.cwd == r.g.dir || r.g.inside(r.cwd) {
			if _, err := os.Lstat(filepath.Join(r.cwd, a)); err != nil && !reControl.MatchString("/"+a) {
				return false
			}
		}
	}
	p := resolve(a, r.cwd)
	if r.g.temporary(p) {
		if !exists(p) {
			r.files.made[p] = true
		}
		return r.sure && exists(p) && !r.files.made[p] && !r.g.ownTemp(p) // somebody else's
	}
	return !r.g.inside(p) || r.g.controls(p) || reControl.MatchString("/"+filepath.ToSlash(strings.TrimPrefix(a, r.g.dir)))
}

func looksPath(a string) bool {
	return strings.HasPrefix(a, "~") || reDrive.MatchString(a) || filepath.IsAbs(a) || strings.HasPrefix(a, "/") || a == ".." || strings.HasPrefix(a, "../") || strings.Contains(a, "/../") || strings.HasSuffix(a, "/..")
}
