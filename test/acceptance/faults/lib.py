"""Shared by every hidden test: talks to the real program over HTTP and as processes only.
GATEHOUSE_BIN picks the program (default: the stand-in in fake/). Everything a run makes lives under one folder."""
import http.client, json, os, random, re, shutil, signal, socket, subprocess, sys, threading, time, urllib.parse

HERE = os.path.dirname(os.path.abspath(__file__))
BIN = os.environ.get("GATEHOUSE_BIN") or HERE + "/fake/gatehouse"
WORK = os.environ.get("HOLDER_WORK") or HERE + "/work"
PY = sys.executable
SLOW = float(os.environ.get("HOLDER_SLOW", "1"))  # stretch every wait on a busy machine

RES = os.environ.get("HOLDER_RESULTS") or HERE + "/results"
def stamp():
    import hashlib
    b = os.path.realpath(BIN); c = os.path.join(os.path.dirname(b), "COMMIT")
    return f"commit {open(c).read().strip() if os.path.exists(c) else 'UNKNOWN'} sha256 {hashlib.sha256(open(b,'rb').read()).hexdigest()}"
XFF, LIMITED = [False], []   # with `serve --trust-proxy`: every call from its own address, and every answer that came from the rate limit is written down
def addr(): return "10.%d.%d.%d" % tuple(random.SystemRandom().randrange(1, 255) for _ in range(3))
class Setup(Exception): "The test could not be set up: never counted as a pass or as a caught fault."

def free_port():
    while True:
        p = random.SystemRandom().randrange(20000, 32000)  # below the range the kernel gives to outgoing calls
        with socket.socket() as s:
            try: s.bind(("127.0.0.1", p)); return p
            except OSError: pass

def wait(fn, secs, every=0.05, what=""):
    end = time.time() + secs * SLOW
    while True:
        v = fn()
        if v: return v
        if time.time() > end: return None
        time.sleep(every)

class Resp:
    def __init__(s, status, headers, body): s.status, s.headers, s.body = status, headers, body
    @property
    def ok(s): return 200 <= s.status < 300
    @property
    def json(s):
        try: return json.loads(s.body)
        except ValueError: return None
    @property
    def text(s): return (s.body or b"").decode("utf-8", "replace") if isinstance(s.body, (bytes, bytearray)) else (s.body or "")
    @property
    def code(s): return (s.json or {}).get("code", "") if isinstance(s.json, dict) else ""
    def __repr__(s): return f"<{s.status} {s.body[:200]!r}>"

def raw(port, data, timeout=8, host="127.0.0.1"):
    """Send exact bytes, return exact bytes."""
    with socket.create_connection((host, port), timeout=timeout) as c:
        try: c.sendall(data)
        except OSError: pass
        out = b""
        try:
            while True:
                b = c.recv(65536)
                if not b: break
                out += b
                if len(out) > 5_000_000: break
        except OSError: pass
        return out

class Person:
    """One browser. `cookie` and `key` are exactly what the product handed out."""
    def __init__(s, port, cookie="", org="", key="1", name=""):
        s.port, s.cookie, s.org, s.key, s.name, s.info = port, cookie, org, key, name, {}
    def req(s, method, path, body=None, headers=None, timeout=30, drop=(), data=None):
        h = {"Host": f"127.0.0.1:{s.port}", "X-Gatehouse": s.key}
        if method not in ("GET", "HEAD"): h["Origin"] = f"http://127.0.0.1:{s.port}"; h["Content-Type"] = "application/json"
        if s.cookie: h["Cookie"] = "gh_session=" + s.cookie
        if s.org: h["X-Org"] = s.org
        if XFF[0]: h["X-Forwarded-For"] = addr()
        h.update(headers or {})
        for d in drop: h.pop(d, None)
        c = http.client.HTTPConnection("127.0.0.1", s.port, timeout=timeout * SLOW)
        try:
            c.putrequest(method, path, skip_host=True, skip_accept_encoding=True)
            d = data if data is not None else (json.dumps(body).encode() if body is not None else None)
            if d is None and method not in ("GET", "HEAD"): d = b""
            for k, v in h.items():
                for x in (v if isinstance(v, list) else [v]): c.putheader(k, x)
            if d is not None and "Content-Length" not in h and "Transfer-Encoding" not in h: c.putheader("Content-Length", str(len(d)))
            c.endheaders(d or None); r = c.getresponse()
            if r.status == 429: LIMITED.append((method, path[:40]))
            return Resp(r.status, r.headers, r.read())
        finally: c.close()
    def get(s, path, **k): return s.req("GET", path, **k)
    def post(s, path, body=None, **k): return s.req("POST", path, body if body is not None else {}, **k)
    def patch(s, path, body, **k): return s.req("PATCH", path, body, **k)
    def delete(s, path, **k): return s.req("DELETE", path, **k)
    def take_cookie(s, r):
        for v in r.headers.get_all("Set-Cookie") or []:
            m = re.match(r"gh_session=([^;]*)", v)
            if m: s.cookie = m.group(1)
        return s
    def me(s): return s.get("/api/me").json
    def state(s): return s.get("/api/state").json
    def task(s, tid): return s.get("/api/tasks/" + tid).json
    def events(s, tid):
        """Every event of a task, page by page from the first (GET ?after=N gives last and more)."""
        out, at = [], 0
        for _ in range(400):
            j = s.get(f"/api/tasks/{tid}?after={at}").json or {}
            out += j.get("events") or []
            if not j.get("more"): return out
            if j["last"] <= at: raise Setup("paging does not move on")
            at = j["last"]
        raise Setup("paging never ends")

def signup(port, name, email, org, pw="correct horse battery"):
    p = Person(port, name=name); r = p.post("/api/signup", {"name": name, "email": email, "password": pw, "org_name": org})
    if not r.ok: raise Setup(f"sign-up failed: {r}")
    p.take_cookie(r); me = p.me(); p.org = me["org"]["id"]; p.info = me["user"]; p.pw = pw
    if not p.cookie: raise Setup("no session cookie after sign-up")
    return p

class Stream(threading.Thread):
    """Keeps every byte and every event a live stream shows."""
    def __init__(s, person, after=0, headers=None, on=None, path=None):
        super().__init__(daemon=True); s.p, s.after, s.h, s.on = person, after, headers or {}, on
        s.reload = False; s.events, s.raw, s.status, s.ended, s.stop, s.path = [], bytearray(), None, None, False, path; s.sock = None; s.opened = threading.Event(); s.start()
    def run(s):
        try:
            c = s.sock = http.client.HTTPConnection("127.0.0.1", s.p.port, timeout=30 * SLOW)
            h = {"Host": f"127.0.0.1:{s.p.port}", "Cookie": "gh_session=" + s.p.cookie, "X-Gatehouse": s.p.key, "Accept": "text/event-stream"}
            if s.p.org: h["X-Org"] = s.p.org
            h.update(s.h); c.request("GET", s.path or f"/api/stream?after={s.after}", headers=h); r = c.getresponse(); s.status = r.status; s.opened.set()
            ev = {}
            while not s.stop:
                line = r.readline()
                if not line: break
                s.raw += line; line = line.decode("utf-8", "replace").rstrip("\r\n")
                if not line:
                    if ev.get("event") == "reload": s.reload = True; break   # too far behind: the hub asks to start again
                    if "data" in ev:
                        try: d = json.loads(ev["data"])
                        except ValueError: d = {"bad": ev["data"]}
                        d["_id"] = ev.get("id"); d["_t"] = time.time(); s.events.append(d)
                        if s.on: s.on(d)
                    ev = {}
                elif not line.startswith(":"):
                    k, _, v = line.partition(":"); v = v[1:] if v[:1] == " " else v; ev[k] = ev[k] + "\n" + v if k in ev else v
        except Exception as e: s.error = e
        finally: s.ended = time.time(); s.opened.set()
    def close(s):
        s.stop = True
        try: s.sock.sock.shutdown(2)
        except Exception: pass

def descendants(pid):
    kids = {}
    for d in os.listdir("/proc"):
        if d.isdigit():
            try: kids.setdefault(int(open(f"/proc/{d}/stat").read().rsplit(")", 1)[1].split()[1]), []).append(int(d))
            except (OSError, IndexError): pass
    out, todo = [], [pid]
    while todo:
        for k in kids.get(todo.pop(), []): out.append(k); todo.append(k)
    return out

def tagged(mark):
    """Every live process started for this run, found by the run folder in its environment (survives a parent's death)."""
    out = []; m = b"HOLDER_RUN=" + mark.encode()
    for d in os.listdir("/proc"):
        if d.isdigit() and int(d) != os.getpid():
            try:
                if m in open(f"/proc/{d}/environ", "rb").read().split(b"\0") or (mark.encode() in open(f"/proc/{d}/cmdline", "rb").read() and int(d) != os.getppid()): out.append(int(d))
            except OSError: pass
    return out

def kill9(pids):
    for p in pids:
        try: os.kill(p, signal.SIGKILL)
        except OSError: pass

class Proc:
    """One product process (up, serve or join) that can be killed and started again with the same words."""
    def __init__(s, run, name, args, home, env=None, cwd=None, wrap=()):
        s.run, s.name, s.args, s.home, s.env, s.cwd, s.wrap, s.p, s.n = run, name, list(args), home, env or {}, cwd or run.dir, list(wrap), None, 0
        s.log = f"{run.dir}/{name}.log"
    def start(s, args=None):
        e = {k: v for k, v in os.environ.items() if k in ("LANG", "TERM", "TZ", "TMPDIR", "USER", "FAKE_FAULTS")}
        e.update({"GATEHOUSE_HOME": s.home, "HOLDER_RUN": s.run.dir, "HOME": s.run.dir + "/userhome", "PATH": free_path()}, **s.run.env); e.update(s.env)
        e = {k: v for k, v in e.items() if v is not None}
        s.mark = os.path.getsize(s.log) if os.path.exists(s.log) else 0; s.f = open(s.log, "ab"); s.n += 1
        s.p = subprocess.Popen([*s.wrap, BIN, *(args or s.args)], cwd=s.cwd, env=e, stdin=subprocess.DEVNULL, stdout=s.f, stderr=s.f, start_new_session=True); return s
    def out(s): return open(s.log, "rb").read()[s.mark:].decode("utf-8", "replace")
    def alive(s): return s.p and s.p.poll() is None
    def kill(s, sig=signal.SIGKILL):
        if s.p:
            try: os.kill(s.p.pid, sig)
            except OSError: pass
            if sig == signal.SIGKILL: s.p.wait()

class Run:
    """A folder with everything one test run needs, cleaned up at the end."""
    def __init__(s, name, env=None, keep=False):
        s.dir = f"{WORK}/{name}-{os.getpid()}-{random.SystemRandom().randrange(10**9)}"; s.keep = keep; s.env = env or {}
        for d in ("userhome", "plans", "repos"): os.makedirs(f"{s.dir}/{d}")
        open(s.dir + "/userhome/.gitconfig", "w").write("[user]\n name = Test Person\n email = person@example.test\n[init]\n defaultBranch = main\n[advice]\n detachedHead = false\n")
        s.env.setdefault("GATEHOUSE_COMMAND_AGENT", f"{PY} {HERE}/agent.py {s.dir}"); s.procs = []
    def __enter__(s): return s
    def __exit__(s, *a): s.close()
    def close(s):
        for p in s.procs: p.kill()
        for _ in range(3):
            left = tagged(s.dir)
            if not left: break
            kill9(left); time.sleep(0.1)
        if not s.keep: shutil.rmtree(s.dir, ignore_errors=True)
    # ---- git
    def repo(s, name="proj", files=None, checks=None, review="auto", base="main", settings=None):
        path = f"{s.dir}/repos/{name}"; os.makedirs(path); g = lambda *a: git(path, *a, home=s.dir + "/userhome")
        g("init", "-q", "-b", base)
        cfg = {"checks": checks if checks is not None else [{"name": "tests", "command": f"{PY} {HERE}/check.py {s.dir}"}], "base": base, "merge": "local", "review": review}
        for f, c in dict({"README.md": "# A small project\n", "src/a.txt": "one\ntwo\nthree\n", "notes.txt": "plain notes\n", ".gatehouse.json": json.dumps(dict(cfg, **(settings or {})), indent=1) + "\n"}, **(files or {})).items():
            os.makedirs(os.path.dirname(f"{path}/{f}"), exist_ok=True); open(f"{path}/{f}", "w").write(c)
        g("add", "-A"); g("commit", "-q", "-m", "First"); return path
    # ---- product
    def up(s, *paths, home=None, env=None, wrap=()):
        s.port = free_port(); u = Proc(s, "up", ["up", *paths, "--port", str(s.port), "--no-open"], home or s.dir + "/home", env, wrap=wrap); s.procs.append(u); s.upd = u; u.start(); return u
    def open_link(s, u=None, secs=30):
        u = u or s.upd
        m = wait(lambda: re.search(r"http://127\.0\.0\.1:%d/open\?token=\S+" % s.port, u.out()) or (not u.alive() and "dead"), secs)
        if not m or m == "dead": raise Setup("the program did not start or did not print its sign-in address: " + u.out()[-600:])
        return m.group(0)
    def sign_in(s, u=None):
        link = s.open_link(u); p = Person(s.port, name="local"); r = wait(lambda: try_get(p, link), 15)
        if not r or r.status not in (301, 302, 303, 307): raise Setup(f"the one-time address did not sign in: {r}")
        p.take_cookie(r); m = re.search(r"[#&]key=([^&]+)", r.headers.get("Location", "")); p.key = urllib.parse.unquote(m.group(1)) if m else "1"
        me = p.me()
        if not me or "org" not in me: raise Setup(f"signed in but /api/me says {me}")
        p.org = me["org"]["id"]; p.info = me["user"]; return p
    def serve(s, *extra, wrap=()):
        s.port = free_port(); u = Proc(s, "hub", ["serve", "--port", str(s.port), "--no-open", *extra], s.dir + "/hubhome", wrap=wrap); s.procs.append(u); s.hub = u; u.start(); s.hub_up(); return u
    def hub_up(s, secs=30):
        if not wait(lambda: try_get(Person(s.port), "/api/me"), secs): raise Setup("the hub did not start: " + s.hub.out()[-600:])
    def machine(s, owner, name, env=None, url=None, wrap=(), home=None, extra=()):
        r = owner.post("/api/runners/code"); code = (r.json or {}).get("code")
        if not code: raise Setup(f"no join code: {r}")
        m = Proc(s, name, ["join", *extra, url or f"http://127.0.0.1:{s.port}", code], home or f"{s.dir}/{name}-home", dict({"FAKE_NAME": name}, **(env or {})), wrap=wrap); s.procs.append(m)
        before = {x["id"] for x in owner.state()["runners"]}; m.start(); m.args = ["join"]
        got = wait(lambda: [x for x in owner.state()["runners"] if x["id"] not in before], 30)
        if not got: raise Setup("the machine did not join: " + m.out()[-600:])
        m.id = got[0]["id"]; return m
    def add_project(s, who, runner_id, path):
        r = who.post("/api/projects", {"runner": runner_id, "path": path})
        if not r.ok: raise Setup(f"could not add project: {r}")
        return s.project(who, path)
    def project(s, who, path):
        real = os.path.realpath(path); p = wait(lambda: [x for x in who.state()["projects"] if os.path.realpath(x["path"]) == real], 30)
        if not p: raise Setup("the project never appeared")
        return p[0]
    def plan(s, tag, **k): json.dump(k, open(f"{s.dir}/plans/{tag}.tmp", "w")); os.replace(f"{s.dir}/plans/{tag}.tmp", f"{s.dir}/plans/{tag}.json")
    def log(s, name):
        try: return [json.loads(l) for l in open(f"{s.dir}/{name}.jsonl")]
        except OSError: return []

def try_get(p, path):
    try: return p.get(path, timeout=5)
    except (OSError, http.client.HTTPException): return None

def git(path, *a, home=None, ok=False, inp=None, env=None):
    e = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}; e.update({"GIT_CONFIG_NOSYSTEM": "1", "GIT_NO_REPLACE_OBJECTS": "1", "GIT_OPTIONAL_LOCKS": "0", "GIT_TERMINAL_PROMPT": "0"}, **(env or {}))
    if home: e["HOME"] = home
    p = subprocess.run(["git", "-C", path, "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "safe.directory=*", *a], capture_output=True, env=e, input=inp)
    if ok: return p.returncode == 0
    if p.returncode: raise RuntimeError(f"git {a}: {p.stderr.decode('utf-8', 'replace')[:400]}")
    return p.stdout.decode("utf-8", "surrogateescape").rstrip("\n")

ENDED = ("ready", "merged", "failed", "stopped")
BRANDS = ("claude", "codex", "gemini", "grok")
def free_path():
    """A PATH with no paid agent on it: tests must never start one. Folders that hold one are replaced by links to everything else in them."""
    out = []
    for d in os.environ["PATH"].split(":"):
        if not os.path.isdir(d): continue
        if any(os.path.exists(f"{d}/{b}") for b in BRANDS):
            n = f"{WORK}/path{d.replace('/', '_')}"
            if not os.path.isdir(n):
                t = f"{n}.{os.getpid()}"; os.makedirs(t)
                for f in os.listdir(d):
                    if f.split(".")[0] not in BRANDS: os.symlink(f"{d}/{f}", f"{t}/{f}")
                try: os.rename(t, n)
                except OSError: shutil.rmtree(t, ignore_errors=True)
            d = n
        out.append(d)
    return ":".join(out)

def new_task(who, project, tag, agent="command", title=None, prompt=None, **k):
    r = who.post("/api/tasks", dict({"project": project["id"], "title": title or f"Change {tag}", "prompt": prompt or f"Please do hx-{tag}-xh now.", "agent": agent, "reviewer": agent}, **k))
    if not r.ok: raise Setup(f"could not start a task: {r}")
    return (r.json.get("task") or r.json)["id"]

def until(who, tid, states=ENDED, secs=60, answer="allow", seen=None):
    """Wait for one of the states, answering questions on the way."""
    end = time.time() + secs * SLOW; done = set()
    while time.time() < end:
        try: v = who.task(tid)
        except (OSError, http.client.HTTPException): time.sleep(0.2); continue
        t = (v or {}).get("task")
        if t:
            if t["state"] in states: return t
            if answer:
                for a in t["asks"]:
                    if a["id"] not in done and who.post("/api/asks/" + a["id"], {"choice": answer if answer in a["choices"] or not a["choices"] else a["choices"][0]}).ok: done.add(a["id"])
        time.sleep(0.1)
    return t if (t := (who.task(tid) or {}).get("task")) else None

class Report:
    """Counts cases. `kind` is the only text a builder may ever be told."""
    def __init__(s, suite, only=None): s.suite, s.cases, s.only = suite, [], only
    def case(s, name, ok, kind, detail=""):
        s.cases.append((name, bool(ok), kind, str(detail)[:600]))
        if not ok and os.environ.get("HOLDER_VERBOSE"): print(f"  FAIL {name}: {kind} [{str(detail)[:400]}]", flush=True)
        if not ok: s._flush()   # persist findings as we go, so a mid-run crash still records what was caught
        return bool(ok)
    def _flush(s):
        try:
            os.makedirs(RES, exist_ok=True)
            json.dump({"suite": s.suite, "cases": len(s.cases), "failed": [dict(case=n, kind=k, detail=d) for n, ok, k, d in s.fails], "partial": True}, open(f"{RES}/{s.suite}.json", "w"), indent=1)
        except Exception: pass
    @property
    def fails(s): return [c for c in s.cases if not c[1]]
    def done(s, save=True):
        kinds = {}
        for n, ok, k, d in s.fails: kinds.setdefault(k, []).append((n, d))
        print(f"[{stamp()}]"); print(f"{s.suite}: {len(s.cases)} cases, {len(s.fails)} failed")
        for k, v in sorted(kinds.items()): print(f"  KIND: {k} ({len(v)})")
        if save:
            os.makedirs(RES, exist_ok=True)
            json.dump({"suite": s.suite, "cases": len(s.cases), "failed": [dict(case=n, kind=k, detail=d) for n, ok, k, d in s.fails]}, open(f"{RES}/{s.suite}.json", "w"), indent=1)
        return 1 if s.fails else 0
