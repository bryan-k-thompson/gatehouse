package agent

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"gatehouse/internal/core"
)

// The test program plays the agents' own programs when it is started under their name. It replays lines in the form
// the real ones use: "< x" is written out, "> x" waits for a line that holds x, "! x" goes to the error output,
// "= N a|b" writes a, N times x, and b;
// "exit N" ends there. A "> x" that never comes fails the test through missed.txt.
func TestMain(m *testing.M) {
	name := strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe")
	if b, err := os.ReadFile(filepath.Join(filepath.Dir(os.Args[0]), name+".script")); err == nil {
		if name == "codex" && len(os.Args) > 1 && os.Args[1] == "sandbox" {
			os.Exit(0)
		}
		os.Exit(play(string(b), filepath.Dir(os.Args[0])))
	}
	os.Exit(m.Run())
}

func play(script, home string) int {
	in := bufio.NewReader(os.Stdin)
	os.WriteFile(filepath.Join(home, "env.txt"), []byte(strings.Join(os.Environ(), "\n")), 0o600)
	os.WriteFile(filepath.Join(home, "args.txt"), []byte(strings.Join(os.Args[1:], "\n")), 0o600)
	for _, l := range strings.Split(script, "\n") {
		kind, rest, _ := strings.Cut(l, " ")
		switch kind {
		case "<":
			fmt.Println(rest)
		case "!":
			fmt.Fprintln(os.Stderr, rest)
		case "=":
			n, around, _ := strings.Cut(rest, " ")
			a, b, _ := strings.Cut(around, "|")
			many, _ := strconv.Atoi(n)
			out := bufio.NewWriter(os.Stdout)
			out.WriteString(a)
			for range many {
				out.WriteByte('x')
			}
			out.WriteString(b + "\n")
			out.Flush()
		case "exit":
			return int(rest[0] - '0')
		case ">":
			var all string
			late := time.AfterFunc(5*time.Second, func() {
				os.WriteFile(filepath.Join(home, "missed.txt"), []byte(rest), 0o600)
				os.Exit(9)
			})
			for {
				got, err := in.ReadString('\n')
				all += got
				if strings.Contains(got, rest) {
					break
				}
				if err != nil {
					os.WriteFile(filepath.Join(home, "missed.txt"), []byte(rest+"\ngot instead:\n"+all), 0o600)
					return 9
				}
			}
			late.Stop()
		}
	}
	return 0
}

// fake puts a stand-in for a program first on the PATH and returns its folder.
func fake(t *testing.T, name, script string) string {
	t.Helper()
	home, self := t.TempDir(), os.Args[0]
	to := filepath.Join(home, name)
	if runtime.GOOS == "windows" {
		b, _ := os.ReadFile(self)
		os.WriteFile(to+".exe", b, 0o755)
	} else {
		abs, _ := filepath.Abs(self)
		os.Symlink(abs, to)
	}
	os.WriteFile(filepath.Join(home, name+".script"), []byte(strings.TrimSpace(script)), 0o600)
	t.Setenv("PATH", home+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Cleanup(func() {
		if m := read(t, home, "missed.txt"); m != "" {
			t.Errorf("%s never got: %s", name, m)
		}
	})
	return home
}

const claudeInit = `{"type":"system","subtype":"init","session_id":"s1","tools":[],"model":"m"}`

func claudeDone(text string) string {
	return `{"type":"result","subtype":"success","is_error":false,"result":"` + text + `","total_cost_usd":0.02,"usage":{"input_tokens":5,"cache_creation_input_tokens":10,"cache_read_input_tokens":20,"output_tokens":7}}`
}

func TestClaudeForm(t *testing.T) {
	fake(t, "claude", `
> "subtype":"initialize"
> Fix it
< `+claudeInit+`
< {"type":"control_request","request_id":"h1","request":{"subtype":"hook_callback","callback_id":"gate","input":{"tool_name":"Edit","tool_input":{"file_path":"greet.py","old_string":"helo","new_string":"hello"}}}}
> "permissionDecision":"allow"
< {"type":"control_request","request_id":"h2","request":{"subtype":"hook_callback","callback_id":"gate","input":{"tool_name":"Bash","tool_input":{"command":"git push"}}}}
> "permissionDecision":"ask"
< {"type":"control_request","request_id":"p1","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"git push"}}}
> "message":"
< {"type":"control_request","request_id":"p2","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","input":{"questions":[{"question":"Tea or coffee?","header":"Drink","options":[{"label":"Tea","description":"hot"},{"label":"Coffee","description":"strong"}]}]}}}
> "Tea or coffee?":"Tea"
< {"type":"control_request","request_id":"h3","request":{"subtype":"hook_callback","callback_id":"gate","input":{"tool_name":"Read","tool_input":{"file_path":"/gatehouse-test/hub/key"}}}}
> "permissionDecision":"deny"
< {"type":"assistant","parent_tool_use_id":null,"message":{"content":[{"type":"text","text":"All done."}]}}
< `+claudeDone("All done.")+`
`)
	got := drive(t, claude{}, core.AgentSpec{Dir: repo(t), Prompt: "Fix it", Mode: "ask", Deny: []string{"/gatehouse-test/hub"}}, func(q core.Ask) core.Answer {
		if q.Kind == "question" {
			return core.Answer{Choice: "Tea"}
		}
		return core.Answer{Choice: "deny", Text: "not now"}
	}, nil)
	if !got.res.OK || got.res.Summary != "All done." || got.session != "s1" || len(got.asks) != 2 || !got.asks[0].Danger || got.usage != (core.UsageData{InputTokens: 35, OutputTokens: 7, USD: 0.02}) {
		t.Errorf("%+v", got)
	}
}

func TestClaudeResumeCost(t *testing.T) {
	home := fake(t, "claude", `
> "subtype":"get_session_cost"
< {"type":"control_response","response":{"subtype":"success","request_id":"cost","response":{"text":"Total cost: $0.0150"}}}
< `+claudeInit+`
< `+claudeDone("ok"))
	got := drive(t, claude{}, core.AgentSpec{Dir: repo(t), Prompt: "x", Resume: "s1"}, nil, nil)
	if got.usage.USD < 0.0049 || got.usage.USD > 0.0051 || !strings.Contains(read(t, home, "args.txt"), "--resume\ns1") {
		t.Errorf("counted what was paid before: %+v", got.usage)
	}
}

func TestClaudeMeter(t *testing.T) {
	old := meterEvery
	meterEvery = 10 * time.Millisecond
	defer func() { meterEvery = old }()
	fake(t, "claude", `
> "subtype":"initialize"
< `+claudeInit+`
> "request_id":"cost-now"
< {"type":"control_response","response":{"subtype":"success","request_id":"cost-now","response":{"text":"Total cost: $0.0050"}}}
> "request_id":"cost-now"
< {"type":"control_response","response":{"subtype":"success","request_id":"cost-now","response":{"text":"Total cost: $0.0050"}}}
< `+claudeDone("ok"))
	reports := 0
	got := drive(t, claude{}, core.AgentSpec{Dir: repo(t), Prompt: "x", Meter: true}, nil, func(_ core.AgentRun, e core.AgentEvent) {
		if e.Usage != nil {
			reports++
		}
	})
	if reports != 2 || got.usage.USD < 0.0149 || got.usage.USD > 0.0151 && got.usage.USD != 0.02 {
		t.Errorf("%d reports: %+v", reports, got.usage)
	}
}

// Another settings file can make holes in Claude's sandbox. Then ordinary commands ask, as they do without one.
func TestClaudeSandboxHoles(t *testing.T) {
	for conf, asks := range map[string]int{
		`{"sandbox":{"enabled":true}}`: 0, `{"sandbox":{"enabled":true,"excludedCommands":["npm *"]}}`: 1, `{"sandbox":{"enabled":true,"filesystem":{"allowWrite":["/"]}}}`: 1,
		`{"sandbox":{"enabled":true},"permissions":{"allow":["Edit(/**)"]}}`: 1, `{"sandbox":{"enabled":false}}`: 1, `{}`: 1,
	} {
		b := newBase(core.AgentSpec{Dir: t.TempDir(), Mode: "auto"})
		r := &claudeRun{base: b, fenced: true}
		r.line([]byte(`{"type":"control_response","response":{"subtype":"success","request_id":"settings","response":{"effective":` + conf + `}}}`))
		v, _ := r.gate.judge(act{kind: "command", command: "go test ./..."})
		if (v == askPerson) != (asks == 1) {
			t.Errorf("%s: %v", conf, v)
		}
	}
}

func TestBadEnds(t *testing.T) {
	codexHello := "> initialize\n< {\"id\":1,\"result\":{}}\n> account/read\n"
	for _, c := range []struct {
		what, bin, script string
		a                 core.Agent
		kind, says        string
	}{
		{"claude signed out", "claude", "> initialize\n< {\"type\":\"assistant\",\"error\":\"authentication_failed\",\"message\":{\"content\":[{\"type\":\"text\",\"text\":\"Not logged in\"}]}}\n< {\"type\":\"result\",\"subtype\":\"success\",\"is_error\":true,\"result\":\"Not logged in\"}", claude{}, "signed_out", "claude auth login"},
		{"claude limit", "claude", "> initialize\n< {\"type\":\"rate_limit_event\",\"rate_limit_info\":{\"status\":\"rejected\",\"resetsAt\":1893456000}}\n< {\"type\":\"result\",\"subtype\":\"success\",\"is_error\":true,\"result\":\"limit\"}", claude{}, "limit", "it resets"},
		{"claude crash", "claude", "! out of memory\nexit 3", claude{}, "crashed", "out of memory"},
		{"claude lost", "claude", "! No conversation found with session ID: x\nexit 1", claude{}, "crashed", "earlier conversation"},
		{"codex signed out", "codex", codexHello + `< {"id":2,"result":{"account":null,"requiresOpenaiAuth":true}}`, codex{}, "signed_out", "codex login"},
		{"codex crash", "codex", "! boom\nexit 1", codex{}, "crashed", "boom"},
		{"gemini signed out", "gemini", "> initialize\n< {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"protocolVersion\":1}}\n> session/new\n< {\"jsonrpc\":\"2.0\",\"id\":2,\"error\":{\"code\":-32000,\"message\":\"Gemini API key is missing or not configured.\"}}", acp{gemini}, "signed_out", "Sign in with: gemini"},
		{"grok signed out", "grok", "> initialize\n< {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"protocolVersion\":1,\"authMethods\":[{\"id\":\"grok.com\"}]}}", acp{grok}, "signed_out", "grok login"},
	} {
		t.Run(c.what, func(t *testing.T) {
			fake(t, c.bin, c.script)
			got := drive(t, c.a, core.AgentSpec{Dir: repo(t), Prompt: "x"}, nil, nil)
			if got.res.OK || got.res.Kind != c.kind || !strings.Contains(got.res.Err, c.says) {
				t.Errorf("%+v", got.res)
			}
		})
	}
	none := acp{acpTool{brand: brand{name: "none", label: "None", bin: "gatehouse-no-such-program", install: "get none"}}}
	if got := drive(t, none, core.AgentSpec{Dir: repo(t), Prompt: "x"}, nil, nil); got.res.Kind != "missing" || !strings.Contains(got.res.Err, "get none") {
		t.Errorf("%+v", got.res)
	}
	if in := none.Info(context.Background()); in.Installed || in.Fix != "get none" {
		t.Errorf("%+v", in)
	}
}

func TestCodexForm(t *testing.T) {
	fake(t, "codex", `
> initialize
< {"id":1,"result":{}}
> account/read
< {"id":2,"result":{"account":{"type":"chatgpt"},"requiresOpenaiAuth":true}}
> auth.json":"deny
< {"id":3,"result":{"thread":{"id":"t1"}}}
> turn/start
< {"id":4,"result":{"turn":{"id":"u1","status":"inProgress"}}}
< {"method":"turn/started","params":{"turn":{"id":"u1","status":"inProgress"}}}
< {"method":"item/started","params":{"item":{"type":"commandExecution","id":"i1","command":"/bin/bash -lc 'npm test'","cwd":".","status":"inProgress"}}}
< {"id":0,"method":"item/commandExecution/requestApproval","params":{"kind":"command","itemId":"i1","command":"/bin/bash -lc 'npm test'"}}
> "decision":"accept"
< {"id":1,"method":"item/commandExecution/requestApproval","params":{"kind":"command","itemId":"i1","command":"/bin/bash -lc 'npm test'","reason":"May it leave?"}}
> "decision":"decline"
< {"id":2,"method":"item/tool/requestUserInput","params":{"questions":[{"id":"q","header":"Drink","question":"Tea or coffee?","options":[{"label":"Tea","description":"hot"}]}]}}
> "answers":["Tea"]
< {"method":"thread/tokenUsage/updated","params":{"tokenUsage":{"total":{"inputTokens":100,"outputTokens":10},"last":{"inputTokens":100,"outputTokens":10}}}}
< {"method":"item/completed","params":{"item":{"type":"agentMessage","id":"i2","text":"All done."}}}
< {"method":"turn/completed","params":{"turn":{"id":"u1","status":"completed"}}}
`)
	got := drive(t, codex{}, core.AgentSpec{Dir: repo(t), Prompt: "Go"}, func(q core.Ask) core.Answer {
		if q.Kind == "question" {
			return core.Answer{Choice: "Tea"}
		}
		if q.Danger {
			return core.Answer{Choice: "deny"}
		}
		return core.Answer{Choice: "allow"}
	}, nil)
	if !got.res.OK || got.res.Summary != "All done." || got.session != "t1" || len(got.asks) != 3 || got.asks[0].Detail != "npm test" || got.asks[0].Danger || !got.asks[1].Danger || got.usage.InputTokens != 100 {
		t.Errorf("%+v", got)
	}
}

func TestACPForm(t *testing.T) {
	fake(t, "gemini", `
> initialize
< {"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true}}}
> session/load
< {"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"g1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"old words"}}}}
< {"jsonrpc":"2.0","id":2,"result":{}}
> session/prompt
< {"jsonrpc":"2.0","id":0,"method":"session/request_permission","params":{"sessionId":"g1","options":[{"optionId":"proceed_always","name":"Allow for this session","kind":"allow_always"},{"optionId":"proceed_once","name":"Allow","kind":"allow_once"},{"optionId":"cancel","name":"Reject","kind":"reject_once"}],"toolCall":{"toolCallId":"c1","status":"pending","title":"ls","content":[{"type":"content","content":{"type":"text","text":"[current working directory /gatehouse-elsewhere] (Look)"}}],"locations":[],"kind":"execute"}}}
> "optionId":"cancel"
< {"jsonrpc":"2.0","id":1,"method":"session/request_permission","params":{"sessionId":"g1","options":[{"optionId":"proceed_always","name":"Allow for this session","kind":"allow_always"},{"optionId":"proceed_once","name":"Allow","kind":"allow_once"},{"optionId":"cancel","name":"Reject","kind":"reject_once"}],"toolCall":{"toolCallId":"c2","status":"pending","title":"npm test","content":[],"locations":[],"kind":"execute"}}}
> "optionId":"proceed_once"
< {"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"g1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"All "}}}}
< {"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"g1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"done."}}}}
< {"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn","usage":{"inputTokens":300,"outputTokens":30,"totalTokens":330}}}
`)
	got := drive(t, acp{gemini}, core.AgentSpec{Dir: repo(t), Prompt: "Go", Resume: "g1"}, func(q core.Ask) core.Answer {
		if q.Danger {
			return core.Answer{Choice: "deny"}
		}
		return core.Answer{Choice: "allow_always"} // only ever kept on this side
	}, nil)
	if !got.res.OK || len(got.texts) != 1 || got.texts[0] != "All done." || len(got.asks) != 2 || !strings.Contains(got.asks[0].Detail, "in the folder /gatehouse-elsewhere") || got.usage.InputTokens != 300 {
		t.Errorf("%+v", got)
	}
}

// An agent that reads messages only between turns is cut off in the middle of one, and answers then.
func TestHurry(t *testing.T) {
	fake(t, "gemini", `
> initialize
< {"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}
> session/new
< {"jsonrpc":"2.0","id":2,"result":{"sessionId":"g1"}}
> session/prompt
< {"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"g1","update":{"sessionUpdate":"tool_call","toolCallId":"c1","title":"Reading","kind":"read","status":"completed"}}}
> session/cancel
< {"jsonrpc":"2.0","id":3,"result":{"stopReason":"cancelled"}}
> Give your answer now
< {"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"g1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"My answer."}}}}
< {"jsonrpc":"2.0","id":4,"result":{"stopReason":"end_turn"}}
`)
	got := drive(t, acp{gemini}, core.AgentSpec{Dir: repo(t), Prompt: "Go"}, nil, func(r core.AgentRun, e core.AgentEvent) {
		if e.Tool != nil {
			r.(interface{ Hurry(string) error }).Hurry("Give your answer now")
		}
	})
	if !got.res.OK || len(got.texts) != 1 || got.texts[0] != "My answer." {
		t.Errorf("%+v", got)
	}
}

func TestCommandAgent(t *testing.T) {
	home := fake(t, "own-agent", `
> {"mode":"auto","model":"m","prompt":"Go","resume":"r1"}
< Looking around.
< {"session":"r2"}
< {"tool":{"name":"edit","summary":"Changed a.txt","status":"ok"}}
< {"usage":{"input_tokens":3,"output_tokens":2}}
< {"ask":{"id":"mine","detail":"git push"}}
> "ask":"mine"
< Finished.
`)
	t.Setenv("GATEHOUSE_COMMAND_AGENT", "own-agent --with 'two words'")
	t.Setenv("MY_SECRET_TOKEN", "x")
	t.Setenv("DATABASE_URL", "postgres://me:pw@db/x")
	t.Setenv("PLAIN_SETTING", "kept")
	got := drive(t, command{}, core.AgentSpec{Dir: repo(t), Prompt: "Go", Mode: "auto", Model: "m", Resume: "r1", Env: []string{"GATEHOUSE_RUN=h.r"}}, say("deny"), nil)
	if !got.res.OK || got.res.Summary != "Finished." || got.session != "r2" || len(got.tools) != 1 || got.usage.InputTokens != 3 || len(got.asks) != 1 || !got.asks[0].Danger {
		t.Errorf("%+v", got)
	}
	if a := read(t, home, "args.txt"); a != "--with\ntwo words" {
		t.Errorf("arguments: %q", a)
	}
	env := read(t, home, "env.txt")
	for _, no := range []string{"MY_SECRET_TOKEN", "DATABASE_URL", "GATEHOUSE_COMMAND_AGENT"} {
		if strings.Contains(env, no) {
			t.Errorf("the agent was given %s", no)
		}
	}
	if !strings.Contains(env, "PLAIN_SETTING=kept") || !strings.Contains(env, "GATEHOUSE_RUN=h.r") {
		t.Error("an ordinary setting or the run's mark is missing")
	}
	os.WriteFile(filepath.Join(home, "own-agent.script"), []byte("! no licence\nexit 4"), 0o600)
	if got := drive(t, command{}, core.AgentSpec{Dir: repo(t), Prompt: "Go"}, nil, nil); got.res.Kind != "crashed" || !strings.Contains(got.res.Err, "error 4. It said: no licence") {
		t.Errorf("%+v", got.res)
	}
	t.Setenv("GATEHOUSE_COMMAND_AGENT", "")
	if got := drive(t, command{}, core.AgentSpec{Dir: repo(t), Prompt: "Go"}, nil, nil); got.res.Kind != "missing" {
		t.Errorf("%+v", got.res)
	}
}

// On a computer that serves a team, the names in Hide do not reach any agent, except what its own sign-in needs.
func TestHide(t *testing.T) {
	for bin, c := range map[string]struct {
		a    core.Agent
		keep string
	}{
		"claude": {claude{}, "ANTHROPIC_API_KEY"}, "codex": {codex{}, "OPENAI_API_KEY"}, "gemini": {acp{gemini}, "GEMINI_API_KEY"}, "grok": {acp{grok}, "XAI_API_KEY"}, "own-agent": {command{}, ""},
	} {
		t.Run(bin, func(t *testing.T) {
			home := fake(t, bin, "exit 1")
			t.Setenv("GATEHOUSE_COMMAND_AGENT", "own-agent")
			t.Setenv("HIDDEN_SETTING", "x")
			t.Setenv("PLAIN_SETTING", "kept")
			s := core.AgentSpec{Dir: repo(t), Prompt: "x", Hide: []string{"HIDDEN_SETTING"}, Env: []string{"GATEHOUSE_RUN=h.r"}}
			if c.keep != "" {
				t.Setenv(c.keep, "mine")
				s.Hide = append(s.Hide, c.keep)
			}
			drive(t, c.a, s, nil, nil)
			env := read(t, home, "env.txt")
			if !strings.Contains(env, "GATEHOUSE_RUN=h.r") || !strings.Contains(env, "PLAIN_SETTING=kept") || strings.Contains(env, "HIDDEN_SETTING") || !strings.Contains(env, c.keep) {
				t.Errorf("the agent got:\n%s", env)
			}
		})
	}
}

// Stop has to end what an agent started too, also a program that left its process group and lost its parent.
func TestStopEndsEverything(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("needs setsid")
	}
	script := filepath.Join(t.TempDir(), "a.sh")
	os.WriteFile(script, []byte("sleep 311 &\nsetsid sh -c 'sleep 312 & sleep 313' &\nsetsid -f sleep 314\ntrap '' TERM INT\nsleep 315\n"), 0o755)
	t.Setenv("GATEHOUSE_COMMAND_AGENT", "sh "+script)
	ctx, cancel := context.WithCancel(context.Background())
	r, err := command{}.Start(ctx, core.AgentSpec{Dir: repo(t), Prompt: "Go"})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"311", "312", "313", "314", "315"} {
		waitFor(t, "sleep "+n)
	}
	start := time.Now()
	cancel()
	for range r.Events() {
	}
	if left := running("sleep 31[1-5]"); left != "" || r.Result().Kind != "stopped" {
		t.Errorf("%+v, still running: %s", r.Result(), left)
	}
	t.Logf("everything gone after %v", time.Since(start).Round(time.Millisecond))
}
