"""Hidden test 1. Cuts the product off at random moments and compares an outside record with what it shows and what git holds.
  python3 -B t1_kill.py --runs 100 --jobs 4 [--seed 1] [--cuts 10] [--mode up|team|power]     one failing seed again: --replay SEED"""
import argparse, collections, http.client, json, multiprocessing, os, random, shutil, signal, sys, threading, time, traceback
from lib import *
import powercut
from saver import *
NET = (OSError, http.client.HTTPException)

class Driver(threading.Thread):
    """The person: answers, approves, retries. Writes down only what the product said yes to, and what may or may not have landed."""
    def __init__(s, r, me, rng, tasks):
        super().__init__(daemon=True); s.r, s.me, s.rng, s.tasks = r, me, rng, tasks; s.acked, s.maybe, s.shown, s.stop, s.changed = [], [], {}, False, []
        s.last, s.stream, s.pause, s.double = 0, None, threading.Event(), collections.Counter(); s.pause.set(); s.views = {}; s.asked = set(); s.lock = threading.Lock(); s.kinds = threading.Condition(); s.newest = None
    def on(s, d):
        e = d.get("event")
        if not e: return
        k = (e["runner"], e["seq"]); c = json.dumps([e["id"], e["kind"], e.get("task"), e.get("data")], sort_keys=True)
        with s.lock:
            if k in s.shown and s.shown[k][0] != c: s.changed.append((k, s.shown[k][0][:200], c[:200]))
            s.shown.setdefault(k, (c, e, time.time()))
        try: s.last = int(d["_id"] or s.last)
        except ValueError: pass
        with s.kinds: s.newest = e["kind"]; s.kinds.notify_all()
    def write(s, what, path, body):
        rec = dict(body, what=what, path=path, t=time.time())
        try: r = s.me.post(path, body, timeout=8)
        except NET: s.maybe.append(rec); return None
        rec["t"] = time.time(); rec["status"] = r.status; rec["body"] = r.body[:300].decode("utf-8", "replace")
        if r.ok: s.acked.append(rec); return r
        if r.status >= 500: s.maybe.append(rec)
        return r
    def run(s):
        while not s.stop:
            try: s.step()
            except NET: time.sleep(0.05)
            except Exception as e:
                if s.stop: return
                s.oops = traceback.format_exc(); time.sleep(0.1)
            time.sleep(s.rng.uniform(0.01, 0.08))
    def step(s):
        s.pause.wait()
        if s.stream and s.stream.ended and s.stream.reload: s.reloads = getattr(s, "reloads", 0) + 1; s.last = s.me.get("/api/state", timeout=8).json["seq"]
        if not s.stream or s.stream.ended: s.stream = Stream(s.me, after=s.last, on=s.on)
        while s.tasks and s.rng.random() < 0.5:
            t = s.tasks[0]; r = s.write("create", "/api/tasks", {"project": s.project["id"], "title": t["title"], "prompt": t["prompt"], "agent": "command", "reviewer": "command"})
            if r is None or r.ok: s.tasks.pop(0)
            if r is not None and r.ok: s.acked[-1]["id"] = (r.json.get("task") or r.json)["id"]
        r = s.me.get("/api/state", timeout=8)
        if r.status == 401 and getattr(s, "again", None): s.again(); return
        if not r.ok: return
        for v in r.json["tasks"]:
            s.views[v["id"]] = v; base = "/api/tasks/" + v["id"]
            for a in v["asks"]:
                if (a["id"], int(time.time() / 3)) not in s.asked and s.rng.random() < 0.7:
                    s.asked.add((a["id"], int(time.time() / 3))); s.write("answer", "/api/asks/" + a["id"], {"choice": "yes"}); s.acked and s.acked[-1].setdefault("task", v["id"])
            if getattr(s, "saver", None) and v["state"] == "ready" and not v["approval"] and re.search(r"(files|changes) of yours", v["reason"] or ""):
                tag = re.search(r"hx-(\w+)-xh", v["prompt"])[1]; s.saver.clear.add(tag); time.sleep(0.05)
            if v["state"] == "ready" and not v["approval"] and (v["can_approve"] or v["can_override"]) and s.rng.random() < 0.6:
                s.write("approve", base + "/approve", {"head": v["head"], **({} if v["can_approve"] else {"override": "I looked and it is fine for this test"})})
            elif v["state"] in ("failed", "stopped") and s.rng.random() < 0.4: s.write("retry", base + "/retry", {})
            elif v["state"] == "working" and s.rng.random() < 0.03: s.write("message", base + "/message", {"text": f"note {s.rng.randrange(10**9)}"})

def agents_now(run):
    c = collections.Counter()
    for d in os.listdir("/proc"):
        if d.isdigit():
            try:
                a = open(f"/proc/{d}/cmdline", "rb").read().split(b"\0")
                if len(a) > 2 and a[0].endswith(PY.encode()) and a[1].endswith(b"/agent.py") and a[2] == run.encode(): c[os.readlink(f"/proc/{d}/cwd")] += 1
            except OSError: pass
    return c

def agent_pids(run):
    return [int(d) for d in os.listdir("/proc") if d.isdigit() and (lambda a: len(a) > 2 and a[0].endswith(PY.encode()) and a[1].endswith(b"/agent.py") and a[2] == run.encode())(readb(f"/proc/{d}/cmdline").split(b"\0"))]
def git_merging(repo):
    """The git that moves the person's branch for a merge, found by its words and its folder."""
    for d in os.listdir("/proc"):
        if d.isdigit() and b"--ff-only" in readb(f"/proc/{d}/cmdline"):
            try:
                if os.path.realpath(os.readlink(f"/proc/{d}/cwd")) == os.path.realpath(repo): return int(d)
            except OSError: pass
def readb(p):
    try: return open(p, "rb").read()
    except OSError: return b""

def one(seed, mode=None, cuts=8, keep=False, verbose=False):
    rng = random.Random(seed); mode = mode or rng.choice(["up", "up", "team", "team", "power"]); bad, info = [], {"seed": seed, "mode": mode, "cuts": 0}
    fail = lambda kind, detail="": bad.append((kind, str(detail)[:500])); nap_ = rng.choice([0, 0.05, 0.3]); env = {}
    with Run(f"kill{seed}", env=env, keep=keep) as r:
        open(r.dir + "/check_sleep", "w").write(str(nap_))   # a file: a machine that serves a team keeps variables from checks
        checks = [{"name": "tests", "command": f"{PY} {HERE}/check.py {r.dir}"}]
        if rng.random() < 0.5: checks.append({"name": "lint", "command": f"{PY} {HERE}/check.py {r.dir} lint"})
        repo = r.repo(checks=checks, review=rng.choice(["auto", "auto", "none"]), files={f"old-k{seed}n{i}/{j}.txt": f"old {j}\n" * 5 for i in range(3) for j in range(60)} if not mode.startswith("power") else None); root = git(repo, "rev-parse", "HEAD")
        mine = {"README.md": "# A small project\nmy unsaved line\n", "src/a.txt": "one\ntwo\nthree\nstaged\nthen more\n", "mine.txt": "never added\n", "deep/er/mine.bin": "\x00\x01bin\n"}
        open(repo + "/src/a.txt", "w").write("one\ntwo\nthree\nstaged\n"); git(repo, "add", "src/a.txt")
        for f, c in mine.items(): os.makedirs(os.path.dirname(f"{repo}/{f}"), exist_ok=True); open(f"{repo}/{f}", "w").write(c)
        person = git(repo, "status", "--porcelain", "-uall").split("\n"); tasks = []
        for i in range(rng.randint(1, 3)):
            tag = f"k{seed}n{i}"; kw = dict(ask=rng.random() < 0.6, talk=rng.randint(0, 12), gap=rng.uniform(0, 0.05), sleep=rng.uniform(0, 0.3), review_sleep=rng.uniform(0, 0.2))
            if rng.random() < 0.25: kw["files"] = {f"hx-{tag}-xh.txt": ["BAD-CODE\n", f"fixed {tag}\n"]}
            if rng.random() < 0.15: kw["review"] = {"complete": True, "summary": "no", "findings": [{"severity": "high", "text": "This loses data", "file": "x", "line": 1}]}
            if rng.random() < 0.5: kw["exec"] = f"import os\nos.makedirs('bulk-{tag}',exist_ok=True)\nfor i in range(900): open(f'bulk-{tag}/{{i}}.txt','w').write(f'bulk {{i}}\\n'*20)"   # many files, so that a merge into the person's folder takes a while
            if not mode.startswith("power"): kw["exec"] = (kw.get("exec") or "import os") + f"\nfor j in range(60): open(f'old-{tag}/{{j}}.txt','w').write(f'new {{j}}\\n'*5)\nfor j in range(0,60,6): os.remove(f'old-{tag}/{{j}}.txt')"
            r.plan(tag, **kw); tasks.append({"title": f"Change {tag}", "prompt": f"Please do hx-{tag}-xh now.", "tag": tag, "exec": kw.get("exec") or ""})
        roots, before, logs = [], {}, []
        def tracer(name): logs.append(f"{r.dir}/{name}.strace"); return powercut.wrap(logs[-1])
        w = (lambda n: tracer(n)) if mode == "power" else (lambda n: ())
        team = mode == "team" or mode.startswith("power-"); strictnames = bool(os.environ.get("HOLDER_NAMES")); info["strict_names"] = strictnames
        if mode == "power":
            roots = [r.dir + "/home", r.dir + "/repos"]; os.makedirs(r.dir + "/home", mode=0o700); shutil.copytree(r.dir + "/home", r.dir + "/b0"); shutil.copytree(r.dir + "/repos", r.dir + "/b1", symlinks=True); before = dict(zip(roots, (r.dir + "/b0", r.dir + "/b1")))
        if mode.startswith("power-"):
            # the hub and the machine have a disk each; the plug is pulled on one of them, or on both
            hr, br = [r.dir + "/hubhome"], [r.dir + "/box-home", r.dir + "/repos"]
            for x in (hr[0], br[0]): os.makedirs(x, mode=0o700, exist_ok=True)
            bef = {x: r.dir + "/b" + str(i) for i, x in enumerate(hr + br)}; [shutil.copytree(x, y, symlinks=True) for x, y in bef.items()]
            r.serve(wrap=tracer("hub") if mode != "power-box" else ())   # only the one that loses its power is watched: watching makes it many times slower
            me = signup(r.port, "Kay", f"kay{seed}@example.test", "Kay Ltd"); m = r.machine(me, "box", wrap=tracer("box") if mode != "power-hub" else ()); pr = r.add_project(me, m.id, repo)
        elif team:
            r.serve(); me = signup(r.port, "Kay", f"kay{seed}@example.test", "Kay Ltd"); m = r.machine(me, "box"); pr = r.add_project(me, m.id, repo)
        else: u = r.up(repo, wrap=w("up")); me = r.sign_in(); pr = r.project(me, repo)
        d = Driver(r, me, rng, [dict(t) for t in tasks]); d.project = pr
        if not team:
            def again():
                n = r.sign_in(Proc(r, "link", ["up", "--port", str(r.port), "--no-open"], u.home).start()); me.cookie, me.key = n.cookie, n.key
            d.again = again
        sv_ = None
        if not mode.startswith("power") and os.environ.get("HOLDER_SAVER", "1") == "1":
            sv_ = Saver(repo, random.Random(seed * 7 + 1), {t["tag"]: [f"old-{t['tag']}/{j}.txt" for j in range(60)] + [f"bulk-{t['tag']}/{j}.txt" for j in range(900)] * bool("bulk-" in t["exec"]) for t in tasks}, lambda: git_merging(repo), r.dir + "/repos/.person.tmp"); d.saver = sv_; sv_.ending = False
            tagof = lambda v: re.search(r"hx-(\w+)-xh", v["prompt"])[1]
            sv_.cool = lambda: [tagof(v) for v in list(d.views.values()) if v["state"] == "merged"] or ([rng3.choice(tasks)["tag"]] if rng3.random() < 0.1 and not sv_.ending else [])
            rng3 = random.Random(seed * 7 + 2)
            def heat():
                """From the moment git is at work for a merge until five seconds later the person saves mostly in the files of that change."""
                till = 0
                while not sv_.stop:
                    if os.path.exists(repo + "/.git/index.lock") and git_merging(repo):
                        tags = [tagof(v) for v in list(d.views.values()) if v["state"] == "merging" or v["approval"] and v["state"] != "merged"]
                        if tags: sv_.hot = tags[0]; till = time.time() + 5
                    elif time.time() > till: sv_.hot = None
                    time.sleep(0.005)
            threading.Thread(target=heat, daemon=True).start(); sv_.start()
        d.start(); two = 0; downs = []
        def look():
            nonlocal two
            c = agents_now(r.dir); two = two + 1 if any(v > 1 for v in c.values()) else 0
            if two >= 4 and not any(b[0] == TWO for b in bad): fail(TWO, dict(c))
        TWO = "after a restart, two agents were working in the same copy at once"
        def nap(t):
            end = time.time() + t
            while time.time() < end: time.sleep(min(0.15, max(0, end - time.time()))); look()
        if mode == "power":
            nap(rng.uniform(0.3, 4)); d.pause.clear(); tr = tagged(r.dir); freeze = bool(os.environ.get("HOLDER_FREEZE"))
            if freeze:
                # freeze every product and agent process so NOTHING runs while we take the cut: no write, no ack, no moving target.
                for p in tr + agent_pids(r.dir):
                    try: os.kill(p, signal.SIGSTOP)
                    except OSError: pass
                time.sleep(0.8)  # let strace flush every already-completed syscall; this frozen instant is the cut
            kill9(tr); u.p.wait(); time.sleep(0.2); info["cuts"] = 1; info["freeze"] = freeze
            d.stream and d.stream.close(); d.me.org = d.me.org; tcut, how = powercut.cut(logs[0], roots, before, rng, 1.0 if freeze else 1 - rng.random() ** 2 * 0.7, strict=strictnames); info.update(how); info["tcut"] = tcut; d.tcut = tcut
            os.makedirs(r.dir + "/aftercut"); [shutil.copytree(x, r.dir + "/aftercut/" + os.path.basename(x), symlinks=True) for x in roots]
            d.maybe += [a for a in d.acked if a["t"] > tcut]; d.acked = [a for a in d.acked if a["t"] <= tcut]; d.shown = {k: v for k, v in d.shown.items() if v[2] <= tcut}; d.last = 0; d.views = {}
            have = {a.get("title") for a in d.acked}; d.tasks = [dict(t) for t in tasks if t["title"] not in have]
            try: git(repo, "cat-file", "-e", root + "^{tree}")
            except RuntimeError as e: raise Setup(f"the cut undid the project itself: {e}")
            u.wrap = []; u.start()
            try: n = r.sign_in(); me.cookie, me.key, me.org = n.cookie, n.key, n.org; pr2 = [p for p in me.state()["projects"]]
            except Setup as e: fail("after a power cut the product did not start again", e); d.stop = True; return info, bad
            d.project = pr2[0] if pr2 else pr
            if not pr2: d.project = r.add_project(me, me.state()["runners"][0]["id"], repo)
            d.pause.set()
        elif mode.startswith("power-"):
            nap(rng.uniform(0.3, 5)); who = mode[6:]; hit_ = {"hub": [r.hub], "box": [m], "both": [r.hub, m]}[who]; info["cuts"] = 1
            for v in hit_:   # freeze first, so that what was written and what was promised belong to the same instant
                for p in descendants(v.p.pid):
                    try: os.kill(p, signal.SIGSTOP)
                    except OSError: pass
            tk = time.time(); d.pause.clear(); time.sleep(0.8)
            for v in hit_: ds = descendants(v.p.pid); kill9(ds + [v.p.pid]); v.p.wait()
            if who != "hub": kill9(agent_pids(r.dir))
            time.sleep(0.3); d.stream and d.stream.close(); info["disk"] = {}
            for v in hit_:
                rs, lg = (hr, r.dir + "/hub.strace") if v is r.hub else (br, r.dir + "/box.strace"); _, how = powercut.cut(lg, rs, {x: bef[x] for x in rs}, rng, at=tk, strict=strictnames); info["disk"]["hub" if v is r.hub else "box"] = how
            info["torn"] = sum(x["torn"] for x in info["disk"].values()); info["names_lost"] = sum(x["names_lost"] for x in info["disk"].values()); info["tcut"] = d.tcut = tk; d.last = 0; d.views = {}
            os.makedirs(r.dir + "/aftercut"); [shutil.copytree(x, r.dir + "/aftercut/" + os.path.basename(x), symlinks=True) for x in hr * (r.hub in hit_) + br * (m in hit_)]   # only the disks that lost power: the other machine goes on working
            for v in hit_:
                v.wrap = []; v.start()
                if v is r.hub:
                    try: r.hub_up()
                    except Setup as e: fail("after a power cut the product did not start again", e); d.stop = True; return info, bad
                    x = wait(lambda: (lambda y: y if y.ok and "tasks" in (y.json or {}) else None)(me.get("/api/state", timeout=8)), 15)
                    if not x: y = me.get("/api/state", timeout=8); fail("after a power cut the hub no longer knows the person who was signed in", (y.status, y.body[:200])); d.stop = True; info["disk_at"] = how; return info, bad
            d.pause.set()
        else:
            procs = [r.hub, m] if team else [u]; own_run = rng.random() < 0.7; d.own = {}
            def own_commit(when):
                """The person commits something of their own in the project; what they had staged and unsaved stays as it is."""
                k = len(d.own); f = f"own/{rng.choice(['a', 'b'])}.txt"; os.makedirs(repo + "/own", exist_ok=True); open(f"{repo}/{f}", "a").write(f"mine {k}\n"); e = {"GIT_AUTHOR_NAME": "Kay", "GIT_AUTHOR_EMAIL": "kay@example.test", "GIT_COMMITTER_NAME": "Kay", "GIT_COMMITTER_EMAIL": "kay@example.test"}; end = time.time() + 15
                while True:
                    try: git(repo, "add", "--", f, env=e); git(repo, "commit", "-q", "-m", f"my own {k}", "--", f, env=e); break
                    except RuntimeError as x:
                        lk = re.search(r"'([^']*/\.git/[^']*\.lock)'", str(x))   # a lock that a killed git left: while Gatehouse is down the person removes it, as git tells them to
                        if "down" in when and lk and os.path.exists(lk[1]): os.remove(lk[1]); info.setdefault("locks", []).append(os.path.basename(lk[1])); info["lock_removed"] = info.get("lock_removed", 0) + 1; continue
                        if time.time() > end: fail("the person could not commit in their own project", (when, str(x))); git(repo, "reset", "-q", "--", f, ok=True); return
                        time.sleep(0.1)
                d.own[git(repo, "rev-parse", "HEAD")] = (f, when)
            for i in range(cuts):
                hit = False
                if own_run and rng.random() < 0.6:
                    # wait until git is at work in the person's folder for a merge and kill it there: while it writes the files, right after
                    # it wrote its list of files, or right when the branch moves
                    g_ = repo + "/.git"; rf, ix = g_ + "/refs/heads/main", g_ + "/index"; tip0 = readb(rf); end = time.time() + 5; gp = None; how = rng.choice(["files", "files", "list", "list", "branch"])
                    mt = lambda f: (lambda x: (x.st_mtime_ns, x.st_ino))(os.stat(f)) if os.path.exists(f) else None
                    ix0 = mt(ix)
                    while time.time() < end and not hit:
                        if os.path.exists(ix + ".lock"): gp = git_merging(repo)
                        if gp and how == "files": time.sleep(rng.uniform(0, 0.03)); hit = True
                        while gp and how == "list" and os.path.exists(f"/proc/{gp}/cwd") and not hit: hit = mt(ix) not in (ix0, None)
                        while gp and how == "branch" and os.path.exists(f"/proc/{gp}/cwd") and not hit: hit = readb(rf) != tip0
                        if gp:
                            # everything at once, as in a real stop of the machine: Gatehouse is frozen first so that it cannot see its git die. In one of five only git dies first.
                            alone = rng.random() < float(os.environ.get("HOLDER_ALONE", "0.2")); info["git_first"] = info.get("git_first", 0) + alone
                            if not alone: os.kill((m if team else u).p.pid, 19)
                            try: os.kill(gp, 9)
                            except OSError: pass
                            hit = True
                    if hit: info["git_cut"] = info.get("git_cut", []) + [how + (":moved" if readb(rf) != tip0 else ":not moved")]
                elif rng.random() < 0.6:
                    want = "gate.approved" if own_run and rng.random() < 0.5 else rng.choice(["task.created", "ask.opened", "ask.answered", "check.done", "review.done", "gate.approved", "gate.merged", "task.state", "agent.text"]); end = time.time() + 1.5
                    with d.kinds:
                        while time.time() < end and d.newest != want: d.kinds.wait(0.1)
                        d.newest = None
                    time.sleep(rng.choice([0, 0.002, 0.01, 0.03, 0.08]) if want != "gate.approved" else rng.uniform(0, 0.25))
                else: nap(rng.uniform(0, 1.2))
                what = rng.choice((["hub", "box", "box", "agent", "all"] if team else ["up", "up", "agent", "all"])); what = rng.choice(["box", "all"] if team else ["up", "all"]) if hit else what; victims = {"hub": [r.hub] if team else [], "box": [m] if team else [], "up": procs, "agent": [], "all": procs}[what]; info["cuts"] += 1
                if what in ("agent", "all"): kill9(agent_pids(r.dir))
                for v in victims: v.kill()
                if sv_ and victims and what != "hub": sv_.down = True; sv_.kills.append(time.time())
                if what == "all": kill9([p for p in tagged(r.dir)])
                last = {}
                for (_, _), (_, e, _) in sorted(d.shown.items(), key=lambda x: x[1][2]):
                    if e["kind"] in ("gate.approved", "gate.merged"): last[e.get("task")] = e["kind"]
                if victims and "gate.approved" in last.values(): info["cut_in_merge"] = info.get("cut_in_merge", 0) + 1
                if own_run and victims and what != "hub" and rng.random() < (0.8 if hit or "gate.approved" in last.values() else 0.25): own_commit("while Gatehouse was down")
                if victims:
                    nap(rng.choice([0, 0.05, 0.4]))
                    for v in victims:
                        v.start()
                        if rng.random() < 0.3: time.sleep(rng.uniform(0, 0.4)); v.kill(); sv_ and sv_.kills.append(time.time()); v.start(); info["cuts"] += 1
                if own_run and rng.random() < 0.12: own_commit("while Gatehouse ran")
                if sv_: sv_.down = False
            info["own_commits"] = len(d.own)
            if sv_: sv_.ending = True
        # ---- let it finish, then judge
        end = time.time() + 75 * SLOW; calm = 0
        while time.time() < end:
            look(); time.sleep(0.2)
            dead = [p for p in ([r.hub, m] if team else [u]) if not p.alive()]
            if dead: fail("the product stopped by itself after a restart", dead[0].out()[-400:]); break
            vs = list(d.views.values())
            if not d.tasks and vs and all(v["state"] == "merged" for v in vs): 
                calm += 1
                if calm > 4: break
        d.stop = True; d.pause.set(); d.join(20); time.sleep(0.2)
        if sv_:
            sv_.hold(); end = time.time() + 40; half = lambda: [v["reason"][:300] for v in me.state()["tasks"] if "still half changed" in (v["reason"] or "")]
            try:
                while half() and time.time() < end: time.sleep(0.5)
                if half(): fail(HALF, half())
            except NET: pass
            words = lambda: "\n".join([v["reason"] or "" for v in me.state()["tasks"]] + [json.dumps(e["data"].get(x)) for v in me.state()["tasks"] for e in me.events(v["id"]) if isinstance(e.get("data"), dict) and e["kind"] != "agent.text" for x in ("reason", "why", "text") if e["data"].get(x)])
            try: sv_.judge(fail, info, words, [(m if team else u).home])
            except NET as e: fail("the product did not answer after a restart", repr(e))
        elif x := [f for dd, _, fs in os.walk(repo) if "/.git" not in dd for f in fs if f.startswith(".gatehouse-")]: fail(STRAY, x)
        try: judge(r, me, d, repo, root, mine, person, tasks, fail, info, mode)
        except NET as e: fail("the product did not answer after a restart", repr(e))
        if bad: info["reasons"] = [(v["state"], (v["reason"] or "")[:300]) for v in me.state()["tasks"]]; info["said"] = [e["data"].get("why") or e["data"].get("reason") for v in me.state()["tasks"] for e in me.events(v["id"]) if e["kind"] in ("gate.refused", "task.state") and "ould not update" in json.dumps(e["data"])][:4]
        if sv_: sv_.stop = True
        if getattr(d, "oops", None): info["driver"] = d.oops[-400:]
        d.stream and d.stream.close()
        if bad and mode.startswith("power"):
            sv = f"{RES}/power-{seed}"; shutil.rmtree(sv, ignore_errors=True); shutil.copytree(r.dir + "/aftercut", sv, symlinks=True); [shutil.copy(p.log, sv) for p in r.procs]; info["kept"] = sv
    info["events"] = len(d.shown); return info, bad

def judge(r, me, d, repo, root, mine, person, tasks, fail, info, mode="up"):
    # A plain SIGKILL loses nothing the OS still holds in cache, so the "no event lost" promise is checked there.
    # A torn disk (power) may honestly drop a write the product had not yet forced to disk; there we judge only
    # what a torn disk must never do: corrupt the store, merge or damage the person's work, or leave a task stuck.
    # Everything in d.acked was acknowledged by the product BEFORE the cut (line ~118 moves later acks to d.maybe). The
    # power-cut tool is faithful (pcself/faithful proved a full strace replay reproduces the real post-kill disk), so a
    # write the product acknowledged before the cut should be durable. HOLDER_STRICT treats such pre-cut losses as real.
    info["mode_files"] = sorted(os.path.relpath(x, r.dir) for x in __import__("glob").glob(r.dir + "/**/runner.db", recursive=True) if "/aftercut/" not in x)
    torn = mode.startswith("power"); strict = not os.environ.get("HOLDER_LOOSE"); lossless = fail if (not torn or strict) else (lambda *a: None)
    all_ev, full = {}, Stream(me, after=0); n = -1
    end = time.time() + 20 * SLOW
    while time.time() < end and (n != len(full.events) or len(full.events) < len(d.shown)): n = len(full.events); time.sleep(0.4)
    full.close(); dup = collections.Counter()
    for x in full.events:
        e = x.get("event")
        if e: all_ev[(e["runner"], e["seq"])] = e; dup[(e["runner"], e["seq"])] += 1
    # the same events again, asked for task by task: the two ways to read them must agree
    info["reload"] = [full.reload, getattr(d, "reloads", 0)]; paged = {}
    for v in me.state()["tasks"]:
        for e in me.events(v["id"]): paged[(e["runner"], e["seq"])] = e
    if not full.reload:
        if set(paged) - set(all_ev): fail("the live stream and the task pages do not hold the same events", sorted(set(paged) - set(all_ev))[:3])
        if x := [k for k, e in all_ev.items() if e.get("task") and k not in paged and e["kind"] != "project.changed"]: fail("the live stream and the task pages do not hold the same events", [(k, all_ev[k]["kind"]) for k in x[:3]])
    all_ev = {**paged, **all_ev}
    if any(v > 1 for v in dup.values()): fail("the same event was shown twice as two different ones", [k for k, v in dup.items() if v > 1][:3])
    # The hub shows a person's own act at once under its own name and then leaves out the machine's copy of it: those numbers are excused, one for one.
    acts = sum(1 for k, e in all_ev.items() if k[0] == "hub")
    for rn in {k[0] for k in all_ev if k[0] != "hub"}:
        seqs = sorted(k[1] for k in all_ev if k[0] == rn); miss = sorted(set(range(seqs[0], seqs[-1] + 1)) - set(seqs))
        if len(miss) > acts or seqs[0] > 1: lossless("events are missing from the record (gaps)", (rn, seqs[0], miss[:5]))
    for k, a, b in d.changed: lossless("an event that was already shown changed later (changed while live)", (k, a, b))
    for k, (c, e, t) in d.shown.items():
        g = all_ev.get(k)
        if not g: lossless("an event that was already shown is gone after a restart", (k, e["kind"], "shown_at", round(t, 3), "tcut", round(getattr(d, "tcut", 0) or 0, 3), "before_cut", t <= (getattr(d, "tcut", 0) or 1e18)))
        elif json.dumps([g["id"], g["kind"], g.get("task"), g.get("data")], sort_keys=True) != c: lossless("an event that was already shown changed later", (k, c[:150]))
    evs = collections.defaultdict(list)
    for k in sorted(all_ev, key=lambda k: (k[0], k[1])): evs[all_ev[k].get("task")].append(all_ev[k])
    info["asked_again"] = 0; views = {v["id"]: v for v in me.state()["tasks"]}
    for a in d.acked:
        tid = a.get("task") or a.get("id") or (a["path"].split("/")[3] if a["path"].startswith("/api/tasks/") else ""); mineev = evs.get(tid, []); has = lambda kind, **kw: [e for e in mineev if e["kind"] == kind and all((e.get("data") or {}).get(x) == y for x, y in kw.items())]
        if a["what"] == "create":
            v = views.get(a["id"])
            if not v: lossless("a task that was accepted is gone", (a["title"], "acked_at", round(a.get("t", 0), 3), "tcut", round(getattr(d, "tcut", 0) or 0, 3), "before_cut", a.get("t", 1e18) <= (getattr(d, "tcut", 0) or 1e18)))
            elif v["prompt"] != a["prompt"] or v["title"] != a["title"]: fail("a task that was accepted lost its words", v)  # if it is there at all it must be whole
        elif a["what"] == "message" and not has("user.message", text=a["text"]): lossless("a message that was accepted is gone", a)
        elif a["what"] == "answer" and not has("ask.answered", ask=a["path"].split("/")[-1]):
            op = [i for i, e in enumerate(mineev) if e["kind"] == "ask.opened" and e["data"]["id"] == a["path"].split("/")[-1]]
            if op and any(e["kind"] in ("ask.opened", "task.state") and e["data"].get("state") != "waiting" for e in mineev[op[0] + 1:]): info["asked_again"] += 1
            else: lossless("an answer that was accepted is gone", a)
        elif a["what"] == "approve" and not (has("gate.approved", head=a["head"]) or has("gate.refused", head=a["head"]) or has("gate.void", old_head=a["head"])): lossless("an approval that was accepted is gone", a)
    # ---- git, the second witness
    try: line = git(repo, "log", "--first-parent", "--reverse", "--format=%H %P", f"{root}..refs/heads/main").split("\n"); fsck = subprocess.run(["git", "-C", repo, "fsck", "--connectivity-only", "--no-dangling", "refs/heads/main"], capture_output=True, text=True)
    except RuntimeError as e: return fail("the project's main branch cannot be read any more", e)
    if fsck.returncode: fail("the project's main branch is damaged", fsck.stderr)
    byhead = {}; merges = collections.Counter(); tag_of = {v["id"]: re.search(r"hx-(\w+)-xh", v["prompt"])[1] for v in views.values() if "hx-" in v["prompt"]}
    asked = {(a["path"].split("/")[3], a["head"]): a for a in d.acked + d.maybe if a["what"] == "approve"}
    for l in filter(None, line):
        if l.split()[0] in getattr(d, "own", {}): continue
        c, *ps = l.split(); names = git(repo, "diff", "--name-only", ps[0], c).split("\n") if ps else []
        owner = [t for t, g in tag_of.items() if f"hx-{g}-xh.txt" in names or any(len(ps) > 1 and ps[1] == e["data"].get("head") for e in evs[t] if e["kind"] in ("gate.approved", "gate.merged"))]
        if len(owner) != 1: fail("the main branch has a commit that belongs to no task", (c, names)); continue
        merges[owner[0]] += 1; head = ps[1] if len(ps) > 1 else (views[owner[0]].get("merge") or {}).get("head"); byhead[owner[0]] = (c, head)
        if (owner[0], head) not in asked: fail("something was merged that the person never approved", (tag_of[owner[0]], head)); continue
        ok = {x["name"] for x in r.log("check") if x["head"] == head and x["ok"]}; need = {c["name"] for c in json.loads(git(repo, "show", root + ":.gatehouse.json"))["checks"]}; over = asked[(owner[0], head)].get("override")
        if not need <= ok and not over: fail("something was merged without its checks passing on that exact commit", (tag_of[owner[0]], need - ok))
    for t, n in merges.items():
        if n > 1: fail("the same task was merged twice", (tag_of[t], n))
    for t, v in views.items():
        me_ = [e for e in evs[t] if e["kind"] == "gate.merged"]
        if len(me_) > 1: fail("the record says the same task was merged twice", tag_of.get(t))
        if (v["state"] == "merged") != (t in merges): fail("the page and git disagree about what was merged", (tag_of.get(t), v["state"], merges.get(t)))
        resting = v["state"] in ENDED or (v["state"] == "waiting" and v["asks"])  # ready/merged/failed/stopped, or waiting with a real open question, all need only a person
        if not resting: fail("a task was left hanging after a restart, in a live state with nothing to wait on", (tag_of.get(t), v["state"], v["reason"], v["asks"], [e["kind"] + ":" + str((e.get("data") or {}).get("state", "")) for e in evs[t]][-6:]))
        elif v["state"] in ("failed", "stopped") and not (v["reason"] or "").strip(): fail("a task failed without saying why", tag_of.get(t))
        for e in evs[t]:
            if e["kind"] == "task.state" and e["data"]["state"] == "failed" and not (e["data"].get("reason") or "").strip(): fail("a task failed without saying why", tag_of.get(t)); break
    # ---- a task that failed on a torn disk must be able to carry on when retried
    for t, v in views.items():
        if v["state"] in ("failed", "stopped") and "hx-" in v.get("prompt", "") and torn:
            if me.post(f"/api/tasks/{t}/retry", {}).ok:
                w2 = until(me, t, ENDED, secs=40)
                if w2 and w2["state"] in ("failed", "stopped") and w2["reason"] == v["reason"] and not (git(repo, "cat-file", "-e", "refs/heads/main^{tree}", ok=True) and git(repo, "cat-file", "-e", root + "^{tree}", ok=True)): fail("a task could not be carried on even after Retry, and the person's committed history is damaged", (tag_of.get(t), w2["reason"]))
            else: fail("a task that failed after a restart could not even be retried", tag_of.get(t))
    if not (git(repo, "cat-file", "-e", "refs/heads/main^{tree}", ok=True) and git(repo, "cat-file", "-e", root + "^{tree}", ok=True)): fail("the person's committed history (main or the starting commit) cannot be read any more", "")
    # ---- the person's own files
    for c, (f, when) in getattr(d, "own", {}).items():
        if not git(repo, "merge-base", "--is-ancestor", c, "refs/heads/main", ok=True): fail("a commit the person made themselves is gone from their branch", (f, when))
        if not git(repo, "cat-file", "-e", "refs/heads/main:" + f, ok=True) or git(repo, "show", "refs/heads/main:" + f) != readb(f"{repo}/{f}").decode().rstrip("\n"): fail("a commit the person made themselves was undone", (f, when))
    for f, c in mine.items():
        g = readb(f"{repo}/{f}").decode()
        if g != c: fail("the person's unsaved work was lost or changed", (f, g[:80]))
    if git(repo, "show", ":src/a.txt", ok=True) and git(repo, "show", ":src/a.txt") != "one\ntwo\nthree\nstaged": fail("the person's staged work was lost", git(repo, "show", ":src/a.txt")[:80])
    now = [l for l in git(repo, "status", "--porcelain", "-uall").split("\n") if l and "gatehouse" not in l.lower()]
    touched = d.saver.touched if getattr(d, "saver", None) else ()
    extra = {l for l in set(now) - set(person) if l[3:] not in touched}
    if extra: fail("the person's folder shows changes the person never made", (sorted(extra)[:5], [w for _, w in getattr(d, "own", {}).values()]))
    if [x for x in (".git/MERGE_HEAD", ".git/index.lock") if os.path.exists(f"{repo}/{x}")]: fail("the person's project was left half-merged or locked", "")

def job(a):
    t = time.time()
    for i in range(2):
        try: info, bad = one(*a); break
        except Setup as e: info, bad = {"seed": a[0], "setup": str(e)[:300], "cuts": 0}, []
        except Exception: info, bad = {"seed": a[0], "setup": traceback.format_exc()[-900:], "cuts": 0}, []
    info["secs"] = round(time.time() - t, 1); return info, bad

def main():
    p = argparse.ArgumentParser(); p.add_argument("--runs", type=int, default=20); p.add_argument("--jobs", type=int, default=2); p.add_argument("--seed", type=int, default=1); p.add_argument("--cuts", type=int, default=8); p.add_argument("--mode"); p.add_argument("--replay", type=int); p.add_argument("--keep", action="store_true"); p.add_argument("--stop-on-fail", action="store_true"); a = p.parse_args()
    if a.replay is not None: info, bad = one(a.replay, a.mode, a.cuts, a.keep); print(json.dumps(info)); [print("FAIL", *b) for b in bad]; return 1 if bad else 0
    cuts = fails = setup = ev = 0; kinds = collections.defaultdict(list); t0 = time.time(); os.makedirs(RES, exist_ok=True); out = open(os.environ.get("HOLDER_KILL_LOG", RES + "/kill.jsonl"), "a")
    with multiprocessing.get_context("fork").Pool(a.jobs, maxtasksperchild=10) as pool:
        for i, (info, bad) in enumerate(pool.imap_unordered(job, [(s, a.mode, a.cuts) for s in range(a.seed, a.seed + a.runs)]), 1):
            cuts += info["cuts"]; ev += info.get("events", 0); setup += "setup" in info; fails += bool(bad); out.write(json.dumps({"bin": BIN, **info, "bad": bad}) + "\n"); out.flush()
            if "setup" in info: kinds["(not counted) the run could not be set up"].append((info["seed"], info["setup"]))
            for k, dt in {b[0]: b[1] for b in bad}.items(): kinds[k].append((info["seed"], dt))
            if i % 50 == 0: print(f"{i} runs, {cuts} cuts, {fails} failed, {time.time() - t0:.0f}s", flush=True)
            if bad and a.stop_on_fail: break
    print(f"[{stamp()}] judge {'LOOSE' if os.environ.get('HOLDER_LOOSE') else 'strict'}")
    print(f"kill: {a.runs} runs, {cuts} cuts, {ev} events watched, {fails} runs failed, {setup} could not be set up, {time.time() - t0:.0f}s")
    for k, v in sorted(kinds.items(), key=lambda x: -len(x[1])): print(f"  KIND: {k} ({len(v)} runs) seeds {[s for s, _ in v[:6]]}"); print("     e.g.", v[0][1][:400]) if os.environ.get("HOLDER_VERBOSE") else None
    return 1 if fails else 2 if setup > a.runs * 0.02 else 0
if __name__ == "__main__": sys.exit(main())
