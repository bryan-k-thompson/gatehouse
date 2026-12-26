"""Gate check harness. Drives the real program only through HTTP and processes; the witness is git, asked by us with
replace refs, hooks and user settings off. A case that cannot be set up is an ERROR (never a pass)."""
import base64, contextlib, hashlib, http.client, http.server, json, os, random, re, shutil, signal, socket, subprocess, sys, threading, time, traceback, urllib.parse
HERE = os.path.dirname(os.path.abspath(__file__)); TOP = os.path.dirname(HERE)
BIN = os.path.realpath(os.environ.get("GATE_BIN") or TOP + "/bin/gatehouse"); WORK = os.environ.get("GATE_WORK") or TOP + "/w"; PY = sys.executable
SLOW = float(os.environ.get("GATE_SLOW", "1")); GIT = shutil.which("git"); RNG = random.SystemRandom()
class Setup(Exception): pass

def wait(fn, secs=30, every=0.05):
    end = time.time() + secs * SLOW
    while True:
        v = fn()
        if v or time.time() > end: return v
        time.sleep(every)

def git(path, *a, inp=None, env=None, ok=False, raw=False, home="/nonexistent"):
    e = {"PATH": "/usr/bin:/bin", "HOME": home, "LC_ALL": "C", "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_NO_REPLACE_OBJECTS": "1", "GIT_OPTIONAL_LOCKS": "0", "GIT_TERMINAL_PROMPT": "0",
         "GIT_AUTHOR_NAME": "P", "GIT_AUTHOR_EMAIL": "p@x", "GIT_COMMITTER_NAME": "P", "GIT_COMMITTER_EMAIL": "p@x", **(env or {})}
    p = subprocess.run([GIT, "-C", path, "-c", "core.hooksPath=/dev/null", "-c", "protocol.file.allow=always", *a], capture_output=True, env=e, input=inp)
    if ok: return p.returncode == 0
    if p.returncode: raise RuntimeError(f"git {a}: {p.stderr.decode('utf-8', 'replace')[:500]}")
    return p.stdout if raw else p.stdout.decode("utf-8", "surrogateescape").rstrip("\n")

def tree_of(repo, c): return git(repo, "rev-parse", c + "^{tree}")
def changed_paths(repo, a, b):
    """Every path that differs, from the trees themselves (ls-tree), so no diff setting can hide one."""
    def ls(c):
        out = {}
        for l in git(repo, "ls-tree", "-r", "-z", "--full-tree", c, raw=True).split(b"\0"):
            if l: m, n = l.split(b"\t", 1); out[n] = m
        return out
    A, B = ls(a), ls(b); return {n: (A.get(n), B.get(n)) for n in set(A) | set(B) if A.get(n) != B.get(n)}

class Resp:
    def __init__(s, status, headers, body): s.status, s.headers, s.body = status, headers, body
    ok = property(lambda s: 200 <= s.status < 300)
    @property
    def json(s):
        try: return json.loads(s.body)
        except ValueError: return None
    code = property(lambda s: (s.json or {}).get("code", "") if isinstance(s.json, dict) else "")
    def __repr__(s): return f"<{s.status} {s.body[:300]!r}>"

class Person:
    host = "127.0.0.1"
    def __init__(s, port, key="1"): s.port, s.key, s.cookie, s.org = port, key, "", ""
    def req(s, m, path, body=None, headers=None, timeout=40):
        h = {"Host": f"{s.host}:{s.port}", "X-Gatehouse": s.key, "Content-Type": "application/json"}
        if m != "GET": h["Origin"] = f"http://{s.host}:{s.port}"
        if s.cookie: h["Cookie"] = "gh_session=" + s.cookie
        if s.org: h["X-Org"] = s.org
        h.update(headers or {}); h = {k: v for k, v in h.items() if v is not None}
        c = http.client.HTTPConnection("127.0.0.1", s.port, timeout=timeout * SLOW)
        try: c.request(m, path, None if body is None else json.dumps(body), h); r = c.getresponse(); x = Resp(r.status, r.headers, r.read())
        finally: c.close()
        for v in x.headers.get_all("Set-Cookie") or []:
            g = re.match(r"gh_session=([^;]*)", v)
            if g and g.group(1): s.cookie = g.group(1)
        return x
    def get(s, p): return s.req("GET", p)
    def post(s, p, b=None): return s.req("POST", p, b if b is not None else {})
    def must(s, m, p, b=None):
        r = s.req(m, p, b)
        if not r.ok: raise Setup(f"{m} {p}: {r}")
        return r.json
    def task(s, t): return ((s.get("/api/tasks/" + t).json or {}).get("task")) or {}
    def events(s, t):
        out, after = [], 0
        while True:
            r = s.must("GET", f"/api/tasks/{t}?after={after}"); ev = r["events"]; out += ev
            if not r.get("more") or not ev: return out
            after = r["last"]
    def kinds(s, t, k): return [e["data"] for e in s.events(t) if e["kind"] == k]
    def diff(s, t): return s.must("GET", f"/api/tasks/{t}/diff")
    def approve(s, t, head=None, why=None): return s.post(f"/api/tasks/{t}/approve", dict({"head": head or s.task(t).get("head", "")}, **({"override": why} if why else {})))

def pids_of(mark):
    out = []; m = b"GATECHECK_RUN=" + mark.encode()
    for d in os.listdir("/proc"):
        if d.isdigit() and int(d) != os.getpid():
            try:
                if m in open(f"/proc/{d}/environ", "rb").read().split(b"\0"): out.append(int(d))
            except OSError: pass
    return out
def free_port():
    while True:
        p = RNG.randrange(20000, 32000)
        with socket.socket() as s:
            try: s.bind(("127.0.0.1", p)); return p
            except OSError: pass

class Proc:
    def __init__(s, run, name, args, home, env=None): s.run, s.name, s.args, s.home, s.env, s.p, s.log, s.mark = run, name, args, home, env or {}, None, f"{run.dir}/{name}.log", 0
    def start(s, args=None):
        r = s.run; e = {"HOME": r.dir + "/user", "PATH": r.dir + "/bin:/usr/bin:/bin", "LANG": "C.UTF-8", "TMPDIR": r.dir + "/t", "GATEHOUSE_HOME": s.home, "GATECHECK_RUN": r.dir, "GATEHOUSE_COMMAND_AGENT": f"{PY} {HERE}/agent.py {r.dir}", **s.env}
        s.mark = os.path.getsize(s.log) if os.path.exists(s.log) else 0; f = open(s.log, "ab")
        s.p = subprocess.Popen([BIN, *(args or s.args)], cwd=r.dir + "/user", env=e, stdin=subprocess.DEVNULL, stdout=f, stderr=f, start_new_session=True); f.close(); open(f"{r.dir}/{s.name}.pid", "w").write(str(s.p.pid)); return s
    def out(s): return open(s.log, "rb").read()[s.mark:].decode("utf-8", "replace")
    def alive(s): return s.p is not None and s.p.poll() is None
    def stop(s, sig=signal.SIGKILL):
        if s.alive(): os.kill(s.p.pid, sig)
        if s.p: s.p.wait()

DEFCHECK = {"name": "tests", "command": f"{PY} {HERE}/check.py RUN tests"}
class Run:
    def __init__(s, name):
        s.dir = f"{WORK}/{RNG.randrange(16**6):06x}"; s.procs = []; s.n = 0
        for d in ("user", "plans", "repos", "tmp", "t", "bin", "ctl", "out"): os.makedirs(f"{s.dir}/{d}", 0o700)
        open(s.dir + "/user/.gitconfig", "w").write("[user]\n name = Test Person\n email = person@example.test\n[init]\n defaultBranch = main\n")
    def __enter__(s): return s
    def __exit__(s, *a):
        for p in s.procs: p.stop()
        for _ in range(5):
            left = pids_of(s.dir)
            if not left: break
            for p in left:
                try: os.kill(p, 9)
                except OSError: pass
            time.sleep(0.05)
        if not os.environ.get("GATE_KEEP"): shutil.rmtree(s.dir, ignore_errors=True)
    # ---- a project
    def repo(s, name=None, checks=None, files=None, raw=None, **settings):
        s.n += 1; name = name or f"p{s.n}"; p = f"{s.dir}/repos/{name}"; os.makedirs(p); git(p, "init", "-q", "-b", "main")
        cfg = {"checks": [{**c, "command": c["command"].replace("RUN", s.dir)} for c in ([DEFCHECK] if checks is None else checks)], "review": "none", **settings}
        base = {"a.txt": "one\ntwo\nthree\n", "src/b.txt": "b\n" * 30, "old.txt": "".join(f"line {i}\n" for i in range(40)), "gone.txt": "bye\n", "run.sh": "#!/bin/sh\necho hi\n", ".gatehouse.json": json.dumps(cfg) + "\n"}
        for f, c in {**base, **(files or {})}.items(): s.write(p, f, c)
        s.commit(p, "first"); return p
    def write(s, p, f, c): os.makedirs(os.path.dirname(f"{p}/{f}"), exist_ok=True); open(f"{p}/{f}", "wb").write(c if isinstance(c, bytes) else c.encode())
    def commit(s, p, msg="more"): git(p, "add", "-A"); git(p, "commit", "-q", "--allow-empty", "-m", msg); return git(p, "rev-parse", "HEAD")
    def settings(s, p, **k): c = json.load(open(p + "/.gatehouse.json")); c.update(k); s.write(p, ".gatehouse.json", json.dumps(c) + "\n"); return s.commit(p, "settings")
    # ---- the program
    def up(s):
        s.port = free_port(); s.main = Proc(s, "up", ["up", "--port", str(s.port), "--no-open"], s.dir + "/home"); s.procs.append(s.main); s.main.start(); s.me = s.sign_in(); s.runner = wait(lambda: s.me.must("GET", "/api/state")["runners"])[0]["id"]; return s.me
    def sign_in(s):
        m = wait(lambda: re.search(r"http://127\.0\.0\.1:\d+(/open\?token=\S+)", s.main.out()) or not s.main.alive(), 30)
        if not m or m is True: raise Setup("did not start: " + s.main.out()[-500:])
        p = Person(s.port, key=""); r = p.get(m.group(1)); k = re.search(r"#key=([^&]+)", r.headers.get("Location", ""))
        if not k: raise Setup(f"no sign in: {r}")
        p.key = urllib.parse.unquote(k.group(1)); p.org = p.must("GET", "/api/me")["org"]["id"]; return p
    def serve(s, *extra):
        s.port = free_port(); s.hub = Proc(s, "hub", ["serve", "--port", str(s.port), *[x.replace("PORT", str(s.port)) for x in extra]], s.dir + "/hubhome"); s.procs.append(s.hub); s.hub.start()
        m = wait(lambda: re.search(r"Board: http\S+", s.hub.out()) or not s.hub.alive(), 30)
        if not m or m is True: raise Setup("hub: " + s.hub.out()[-500:])
        return s.signup("Ann", "Team")
    def signup(s, name, org, **k):
        p = Person(s.port); r = p.post("/api/signup", {"name": name, "email": name.lower() + "@example.test", "password": "correct horse battery", "org_name": org, **k})
        if not r.ok: raise Setup(f"sign up {r}")
        me = p.must("GET", "/api/me"); p.org, p.id = me["org"]["id"], me["user"]["id"]; return p
    def invite(s, owner, name, role):
        r = owner.must("POST", "/api/invites", {"email": name.lower() + "@example.test", "role": role}); tok = re.search(r"token=([^&\s]+)", r["link"]).group(1)
        p = Person(s.port); r = p.post("/api/invites/accept", {"token": tok, "name": name, "password": "correct horse battery"})
        if not r.ok: raise Setup(f"invite {r}")
        me = p.must("GET", "/api/me"); p.org, p.id = me["org"]["id"], me["user"]["id"]; return p
    def machine(s, owner, name="m1", home=None, url="http://127.0.0.1"):
        before = {r["id"] for r in owner.must("GET", "/api/state")["runners"]}; code = owner.must("POST", "/api/runners/code")["code"]
        m = Proc(s, name, ["join", f"{url}:{s.port}", code, "--yes"], home or f"{s.dir}/{name}-home"); s.procs.append(m); m.start()
        got = wait(lambda: [r["id"] for r in owner.must("GET", "/api/state")["runners"] if r["id"] not in before and r["online"]] or (not m.alive() and "dead"), 30)
        if not got or got == "dead": raise Setup("join: " + m.out()[-500:])
        m.args = ["join"]; m.id = got[0]; return m
    def add(s, who, path, runner=None):
        i = who.must("POST", "/api/projects", {"runner": runner or s.runner, "path": path})["id"]
        if not wait(lambda: any(p["id"] == i for p in who.must("GET", "/api/state")["projects"]), 20): raise Setup("the project never showed up")
        return i
    # ---- a task
    def plan(s, tag, **k): open(f"{s.dir}/plans/{tag}.tmp", "w").write(json.dumps(k)); os.replace(f"{s.dir}/plans/{tag}.tmp", f"{s.dir}/plans/{tag}.json")
    def task(s, who, project, sh="", **k):
        """sh: a script (or a list, one per turn) the agent runs in its copy. reviews: what the reviewer prints, one per reading."""
        s.n += 1; tag = f"t{s.n}x"; spec = k.pop("spec", {}); s.plan(tag, sh=sh if isinstance(sh, list) else [sh], **k)
        t = who.must("POST", "/api/tasks", {"project": project, "title": spec.pop("title", "Change " + tag), "prompt": f"plan={tag};", "agent": "command", "reviewer": spec.pop("reviewer", ""), **spec})["id"]; s.tags = getattr(s, "tags", {}); s.tags[t] = tag; return t
    def until(s, who, t, *states, secs=45, fails=("failed",)):
        """The task in one of the states, else Setup: a wait that ran out is never taken for an answer."""
        v = wait(lambda: (lambda x: x if x.get("state") in states or x.get("state") in fails else None)(who.task(t)), secs)
        if not v or v["state"] not in states: v = who.task(t); raise Setup(f"task is {v.get('state')} ({v.get('reason')}), not {states}")
        return v
    def ready(s, who, t, **k): return s.until(who, t, "ready", **k)
    def log(s, name):
        try: return [json.loads(l) for l in open(f"{s.dir}/out/{name}.jsonl")]
        except OSError: return []
    def merges(s, repo, t, ref="refs/heads/main"): return [h for h in git(repo, "log", "--format=%H", "--grep=^Gatehouse task " + t, ref).split() if h]

KNOWN = set(json.load(open(os.environ["GATE_KNOWN"]))) if os.environ.get("GATE_KNOWN") else set()
class Enough(BaseException): pass
FEW = int(os.environ.get("GATE_FEW", "0"))  # for planted faults: stop after so many bad rows
class Report:
    def __init__(s, quiet=False): s.rows, s.q, s.group, s.lock = [], quiet, "", threading.Lock()
    def case(s, name, ok, detail=""):
        s.rows.append((s.group, name, "ok" if ok else "FAIL", str(detail)[:700]))
        if not ok or not s.q: print(f"  {'ok  ' if ok else 'FAIL'} {s.group}: {name}" + ("" if ok else f"  [{str(detail)[:500]}]"), flush=True)
        s.enough(); return bool(ok)
    def enough(s):
        if FEW and sum(x[2] != "ok" and x[1] not in KNOWN for x in s.rows) >= FEW: raise Enough
    @contextlib.contextmanager
    def part(s, name):
        """A set-up that breaks counts as ERROR for this part, and the rest goes on."""
        try: yield
        except Exception as e:
            s.rows.append((s.group, name, "ERROR", f"{type(e).__name__}: {e}"[:700])); print(f"  ERROR {s.group}: {name} [{type(e).__name__}: {str(e)[:400]}]", flush=True)
            if os.environ.get("GATE_TRACE"): traceback.print_exc()
            s.enough()
