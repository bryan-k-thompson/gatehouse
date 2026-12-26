"""Hidden test 7. Extra fault kinds, black-box over the real binary. HOLDER_ONLY=A,C runs only those sections.
A one laptop and one home for two companies  B machine killed, removed, joined again  C very large output, 1000+ events
D what the approver is shown against what merges  E approval withdrawn while the merge waits  F secrets of the machine  G passwords, reset links, setup link"""
import base64, collections, concurrent.futures as cf, glob, hashlib, json, os, re, secrets, sqlite3, subprocess, sys, threading, time
from lib import *
from soft import Soft
K = dict(folder="one company could add the other company's folder on a shared laptop as its own project", stuck="a task was left in a state from which nothing leads on", twolaptop="one laptop serving two companies let one see or touch the other's work", twojoin="one laptop could not serve two companies at once", offline="a machine that went away or came back left a task wedged or lost its events",
  removed="a machine that was removed could still act, or a new one could take its place", rejoin="a removed machine that was joined again did not carry on with its tasks",
  bigout="very large agent output was lost without a word, or made the product hang or crash", longrun="a run past 1000 events lost events or broke", fidelity="what the approver was shown did not match what was merged", unseen="a change that could not be shown to the approver could be approved without a word",
  withdraw="work merged after its approval was withdrawn", secretenv="a repository's checks or agents could read the machine's or Gatehouse's secrets", secretout="a secret of the machine was shown on the board",
  pwreset="a password change or reset link could reach another account or company", pwold="an old password, sign-in or used link still worked", pwgood="a password change or reset that should work did not", setup="a new hub could be claimed by someone without its setup link", notes="observation")
ONLY = set(filter(None, os.environ.get("HOLDER_ONLY", "").split(",")))
obs = []
def note(s): obs.append(s); print("  NOTE", s, flush=True)
def approve_merge(me, tid, secs=60, **k):
    v = until(me, tid, secs=secs)
    if not v or v["state"] != "ready": return v
    x = me.post(f"/api/tasks/{tid}/approve", {"head": v["head"], **k})
    if not x.ok: return dict(v, reason=f"approve refused: {x}")
    return until(me, tid, ("merged", "failed"), secs=secs)
PersonBase = Person
def person(P, n, org): return signup(P, n, f"{n.lower()}.{secrets.token_hex(3)}@x.test", org)
def invited(P, owner, n, role, who=None):
    mail = who.info["email"] if who else f"{n.lower()}.{secrets.token_hex(3)}@x.test"; r = owner.post("/api/invites", {"email": mail, "role": role})
    if not r.ok: raise Setup(f"no invite {r}")
    tok = r.json["link"].split("token=")[1]
    if who:
        if not who.post("/api/invites/accept", {"token": tok}).ok: raise Setup("could not join a second organisation")
        return who
    p = Person(P, name=n); a = p.post("/api/invites/accept", {"token": tok, "name": n, "password": "correct horse battery"}); p.take_cookie(a); p.org = owner.org; p.info = p.me()["user"]; p.pw = "correct horse battery"; return p
def meta(home):
    for f in glob.glob(home + "/**/runner.db", recursive=True):
        c = sqlite3.connect(f"file:{f}?mode=ro", uri=True); m = dict(c.execute("select k,v from meta")); c.close(); yield f, m
def merges(repo, head): return [l for l in git(repo, "log", "--first-parent", "--format=%H %P", "refs/heads/main").split("\n") if head in l.split()]
def online(who, rid): return any(x["id"] == rid and x["online"] for x in who.state()["runners"])

def A(rep, case):
    with Run("ex-two") as r:
        r.serve(); P = r.port; ann, bob = person(P, "Ann", "Acme"), person(P, "Bob", "Bolt"); ca, cb = "zqacme" + secrets.token_hex(4), "zqbolt" + secrets.token_hex(4)
        ra, rb = r.repo("aproj", files={"a.txt": ca + "\n"}), r.repo("bproj", files={"b.txt": cb + "\n"}); home = r.dir + "/laptop"
        mA = r.machine(ann, "lapA", home=home)
        try: mB = r.machine(bob, "lapB", home=home)
        except Setup as e: case("the second company's join works in the same home", False, K["twojoin"], e); return
        case("the second company's join works in the same home", True, K["twojoin"]); end = wait(lambda: not mB.alive(), 10); case("the second join hands over to the first and ends well", mB.alive() or mB.p.poll() == 0, K["twojoin"], mB.out()[-300:])
        case("both companies see the laptop connected", wait(lambda: online(ann, mA.id) and online(bob, mB.id), 15), K["twojoin"]); case("each company knows the laptop by its own id", mA.id != mB.id, K["twolaptop"], mA.id)
        sA, sB = Stream(ann), Stream(bob); pA, pB = r.add_project(ann, mA.id, ra), r.add_project(bob, mB.id, rb); ids = {}
        for who, pr, c, n in ((ann, pA, ca, "a1"), (bob, pB, cb, "b1")):
            r.plan(n, files={f"hx-{n}-xh.txt": c + "\n"}, ask=True); ids[n] = new_task(who, pr, n, title=f"{c} job", prompt=f"hx-{n}-xh {c}")
        for who, n in ((ann, "a1"), (bob, "b1")):
            v = approve_merge(who, ids[n], 90); case(f"job {n} goes from start to merge on the shared laptop", v and v["state"] == "merged", K["twojoin"], v and (v["state"], v["reason"]))
        def apart(when):
            for nm, who, mine, other, oid, tid, mid in (("Acme", ann, ca, cb, bob.org, ids["b1"], mB.id), ("Bolt", bob, cb, ca, ann.org, ids["a1"], mA.id)):
                seen = b"".join(who.get(p).body for p in ("/api/state", "/api/projects", "/api/runners", "/api/members", "/api/record?after=0", "/api/record.csv", "/api/history", f"/api/history?q={other}")); hit = [x for x in (other, oid, tid, mid) if x.encode() in seen.replace(b"q=" + other.encode(), b"")]
                case(f"{nm} sees its own work ({when})", mine.encode() in seen, K["twojoin"]); case(f"{nm} sees nothing of the other ({when})", not hit, K["twolaptop"], hit); case(f"{nm} cannot open the other's job ({when})", not who.get(f"/api/tasks/{tid}").ok and not who.get(f"/api/tasks/{tid}/diff").ok, K["twolaptop"])
        apart("running")
        for s, no in ((sA, (cb, bob.org, mB.id)), (sB, (ca, ann.org, mA.id))): case("the live stream carries nothing of the other", len(s.events) > 5 and not [x for x in no if x.encode() in bytes(s.raw)], K["twolaptop"], len(s.events)); s.close()
        ms = dict(meta(home)); case("two separate stores on the laptop", len(ms) == 2 and len({m.get("token") for m in ms.values()}) == 2 and len({m.get("secret") for m in ms.values()}) == 2 and len({m.get("hub_key") for m in ms.values()}) == 2, K["twolaptop"], [(f, sorted(m)) for f, m in ms.items()])
        for f, m in ms.items():
            mineA = m.get("org") == ann.org; no = [cb, bob.org, mB.id, ids["b1"]] if mineA else [ca, ann.org, mA.id, ids["a1"]]; d = os.path.dirname(f); no += [x["token"] for g, x in ms.items() if g != f]
            hit = [(g, x) for g in glob.glob(d + "/**", recursive=True) if os.path.isfile(g) for x in no if x.encode() in open(g, "rb").read()]; case("nothing of one company lies in the other's folder", not hit, K["twolaptop"], hit[:3])
        dirs = [os.path.dirname(f) for f in ms]; loose = [(g, x) for g in glob.glob(home + "/**", recursive=True) if os.path.isfile(g) and not any(g.startswith(d + "/") for d in dirs) for x in (ca, cb, ids["a1"], ids["b1"], *[m["token"] for m in ms.values()], *[m["secret"] for m in ms.values()]) if x.encode() in open(g, "rb").read()]; case("nothing of either lies in a place they share", not loose, K["twolaptop"], [g for g, _ in loose][:3])
        r.plan("ax", sleep=4); r.plan("bx", sleep=4); ax, bx = new_task(ann, pA, "ax"), new_task(bob, pB, "bx"); until(ann, ax, ("working",), secs=15); until(bob, bx, ("working",), secs=15); mA.kill(); mA.start(["join"])
        case("after a kill, one plain `join` connects both again", wait(lambda: mA.alive() and online(ann, mA.id) and online(bob, mB.id), 30), K["twojoin"], mA.out()[-300:])
        for who, t in ((ann, ax), (bob, bx)): v = until(who, t, secs=60); case("a job cut off by the kill comes to rest for each company", v and v["state"] in ENDED and v["reason"] is not None, K["twojoin"], v and v["state"])
        apart("after a restart")
        outer = r.repo("outer"); inner = r.repo("outer/inner", files={"i.txt": cb + "\n"}); open(outer + "/.git/info/exclude", "a").write("inner\n"); pI = r.add_project(bob, mB.id, inner); os.makedirs(inner + "/deep/er", exist_ok=True); os.symlink(rb, r.dir + "/shortcut"); n0 = {p["path"] for p in ann.state()["projects"]}
        for nm, path in (("the folder itself", rb), ("a folder inside it", inner + "/deep/er"), ("a folder around it", outer), ("a link to it", r.dir + "/shortcut"), ("a crooked path to it", ra + "/../bproj/."), ("its hidden git folder", rb + "/.git")):
            x = ann.post("/api/projects", {"runner": mA.id, "path": path}); case(f"one company cannot add the other's project: {nm}", not x.ok, K["folder"], (x.status, x.text[:200])); case(f"the refusal names nothing of the other: {nm}", bob.org not in x.text and "Bolt" not in x.text and cb not in x.text, K["twolaptop"], x.text[:200])
        y = subprocess.run([BIN, "join", "--org", "Acme", rb], env={"GATEHOUSE_HOME": home, "HOME": r.dir + "/userhome", "PATH": free_path(), "HOLDER_RUN": r.dir}, capture_output=True, text=True, timeout=60, stdin=subprocess.DEVNULL); time.sleep(1); case("nor from the terminal", {p["path"] for p in ann.state()["projects"]} <= n0, K["folder"], ({p["path"] for p in ann.state()["projects"]} - n0, (y.stdout + y.stderr)[-200:])); own = r.repo("aown"); case("its own new folder it can add", ann.post("/api/projects", {"runner": mA.id, "path": own}).ok, K["twojoin"])
        x = ann.delete(f"/api/runners/{mA.id}"); told = wait(lambda: "no longer connected" in mA.out() or not mA.alive(), 40); case("the laptop says which company let it go", told and "Acme" in mA.out(), K["removed"], mA.out()[-300:]); time.sleep(2); r.plan("b2"); b2 = new_task(bob, pB, "b2"); v = approve_merge(bob, b2); case("when one company removes the laptop the other's work goes on", x.ok and mA.alive() and v and v["state"] == "merged", K["twojoin"], (x, mA.out()[-300:]))
        case("the removed company's laptop is gone from its board", not any(q["id"] == mA.id for q in ann.state()["runners"]), K["removed"])

def B(rep, case):
    with Run("ex-off") as r:
        r.serve(); P = r.port; o = person(P, "O", "Org"); repo = r.repo("offproj"); home = r.dir + "/boxhome"; m = r.machine(o, "offbox", home=home); pr = r.add_project(o, m.id, repo); key = lambda t: [(e["runner"], e["seq"], e["id"]) for e in o.events(t)]
        # --- killed while an agent works, and back
        r.plan("off", talk=3, sleep=8); t = new_task(o, pr, "off"); until(o, t, ("working",), answer=None, secs=20); time.sleep(1); before = key(t); m.kill(); kill9([p for p in tagged(r.dir) if b"agent.py" in open(f"/proc/{p}/cmdline", "rb").read()] if os.path.isdir("/proc") else [])
        case("the board says the machine is away within 90 seconds", wait(lambda: o.task(t)["task"].get("offline"), 90), K["offline"], o.task(t)["task"].get("state")); case("its events are still there", set(before) <= set(key(t)) and len(before) > 2, K["offline"]); m.start()
        v = until(o, t, secs=90); case("back again, the job comes to rest with a reason", v and v["state"] in ENDED and (v["state"] == "ready" or v["reason"]), K["offline"], v and (v["state"], v["reason"])); case("and no longer counts as away", wait(lambda: not o.task(t)["task"].get("offline"), 20), K["offline"])
        # --- really removed: one job ready with an approval on its way, one job working
        r.plan("rdy"); rd = new_task(o, pr, "rdy"); v = until(o, rd); h = v["head"]; r.plan("wrk", talk=2, sleep=25); wk = new_task(o, pr, "wrk"); until(o, wk, ("working",), answer=None, secs=20); time.sleep(1)
        for p in [m.p.pid]: os.kill(p, 19)   # hold the machine still so that the approval waits at the hub
        x = o.post(f"/api/tasks/{rd}/approve", {"head": h}); case("an approval is taken while the machine is quiet", x.ok, K["offline"], x); old = [y for _, y in meta(home)][0]; b4 = {q: key(q) for q in (rd, wk)}; x = o.delete(f"/api/runners/{m.id}"); case("the machine is removed", x.ok, K["removed"], x)
        case("removing it takes the waiting approval back", wait(lambda: not o.task(rd)["task"]["approval"] and o.task(rd)["task"]["state"] == "ready", 10), K["withdraw"], o.task(rd)["task"]["approval"]); case("its jobs stay on the board", all(o.task(q) for q in (rd, wk)), K["offline"])
        s = Soft.__new__(Soft); s.port, s.token, s.id, s.seq, s.lock, s.stop = P, old["token"], m.id, 10**6, threading.Lock(), False
        for mt, p, b in (("GET", "/runner/commands?wait=0", None), ("POST", "/runner/events", {"events": s.make([("agent.text", wk, {"text": "ghost"})])}), ("POST", "/runner/ack", {"ids": ["x"]}), ("POST", "/runner/reply/x", {})): y = s.call(mt, p, b); case(f"the removed machine's token is dead on {p[:16]}", y.status == 401, K["removed"], y)
        y = o.post(f"/api/tasks/{rd}/approve", {"head": h}); case("approving work on a removed machine is refused in plain words", not y.ok and len((y.json or {}).get("error", "")) > 20, K["removed"], y); y = o.post("/api/tasks", {"project": pr["id"], "title": "x", "prompt": "x", "agent": "command"}); case("no new job goes to a removed machine", not y.ok, K["removed"], y)
        os.kill(m.p.pid, 18); case("the machine itself learns it was removed and says so", wait(lambda: "no longer connected" in m.out() or "removed" in m.out(), 40), K["removed"], m.out()[-300:]); time.sleep(3); case("nothing merged", not merges(repo, h), K["withdraw"])
        # --- others who try to take its place
        for nm, sec in (("no secret", None), ("a wrong secret", "x" * 43), ("the old token as secret", old["token"])):
            c = o.post("/api/runners/code").json["code"]; y = s.call("POST", "/runner/join", {"code": c, "info": {"id": m.id, "name": "offbox", "os": "linux", "arch": "amd64"}, **({"secret": sec} if sec else {})}, token=None); case(f"a stranger with {nm} does not become the removed machine", y.ok and y.json["runner"] != m.id, K["removed"], y); y.ok and o.delete("/api/runners/" + y.json["runner"])
        b = person(P, "Bz", "Other"); c = b.post("/api/runners/code").json["code"]; y = s.call("POST", "/runner/join", {"code": c, "info": {"id": m.id, "name": "z", "os": "linux", "arch": "amd64"}, "secret": old["secret"]}, token=None); case("the same secret in another company is another machine", y.ok and y.json["runner"] != m.id and not b.get(f"/api/tasks/{rd}").ok, K["removed"], y)
        # --- joined again with a new code, same home
        m.kill() if m.alive() else None; kill9(tagged(r.dir + "/boxhome")); c = o.post("/api/runners/code").json["code"]; m.start(["join", f"http://127.0.0.1:{P}", c]); case("joined again it is the same machine", wait(lambda: online(o, m.id), 30), K["rejoin"], ([x["id"] for x in o.state()["runners"]], m.id, m.out()[-300:]))
        time.sleep(4); case("the approval from before the removal does not merge", not merges(repo, h) and o.task(rd)["task"]["state"] == "ready", K["withdraw"], o.task(rd)["task"]["state"]); case("no event was lost or doubled by it", all(set(b4[q]) <= set(key(q)) and len(key(q)) == len(set(k[:2] for k in key(q))) for q in b4), K["rejoin"])
        v = approve_merge(o, rd); case("a fresh approval merges it once", v and v["state"] == "merged" and len(merges(repo, h)) == 1, K["rejoin"], v and (v["state"], v["reason"])); v = until(o, wk, secs=90); case("the job that was working comes to rest", v and v["state"] in ENDED and (v["state"] == "ready" or v["reason"]), K["rejoin"], v and (v["state"], v["reason"]))
        if v and v["state"] in ("failed", "stopped"): r.plan("wrk"); y = o.post(f"/api/tasks/{wk}/retry"); v = until(o, wk, secs=60); case("and can be tried again", y.ok and v and v["state"] == "ready", K["rejoin"], (y, v and v["state"]))
        # the same with a machine that was dead, not only silent, when the approval came: the hub still holds it
        r.plan("rd2"); t2 = new_task(o, pr, "rd2"); v = until(o, t2); h2 = v["head"]; m.kill(); x = o.post(f"/api/tasks/{t2}/approve", {"head": h2}); y = o.delete(f"/api/runners/{m.id}"); c = o.post("/api/runners/code").json["code"]; m.start(["join", f"http://127.0.0.1:{P}", c]); case("a dead machine is removed and joined again", x.ok and y.ok and wait(lambda: online(o, m.id), 30), K["rejoin"], (x, y)); time.sleep(6); case("an approval it never heard of does not merge", not merges(repo, h2) and o.task(t2)["task"]["state"] == "ready", K["withdraw"], o.task(t2)["task"]["state"]); v = approve_merge(o, t2); case("a fresh one does, once", v and v["state"] == "merged" and len(merges(repo, h2)) == 1, K["rejoin"], v and (v["state"], v["reason"]))

def C(rep, case):
    with Run("ex-big") as r:
        r.serve(); P = r.port; o = person(P, "O", "Org"); m = r.machine(o, "bigbox"); pr = r.add_project(o, m.id, r.repo("bigproj")); so = Soft(P, o.post("/api/runners/code").json["code"], "longbox", [{"id": "plong", "name": "lp", "path": "/x", "base": "main", "merge": "local", "review": "none", "checks": []}])
        tl = "t" + secrets.token_hex(6); so.events([("task.created", tl, {"id": tl, "project": "plong", "title": "long", "prompt": "p", "agent": "command"}, {"type": "user", "id": o.info["id"], "name": "x"})]); st = Stream(o); wait(lambda: st.events, 5); N = 2500
        for i in range(0, N, 100): so.events([("agent.text", tl, {"text": f"line {j}"}) for j in range(i, i + 100)])
        so.events([("task.state", tl, {"state": "ready", "head": "a" * 40})]); wait(lambda: sum(1 for e in st.events if (e.get("event") or {}).get("task") == tl) >= N, 15); lines = [f"line {j}" for j in range(N)]
        live = [e["event"]["data"]["text"] for e in st.events if (e.get("event") or {}).get("kind") == "agent.text" and e["event"]["task"] == tl]; st.close(); case("live, 2,500 events arrive complete and in order", live == lines, K["longrun"], (len(live), live[:2], live[-2:]))
        got = [e["data"]["text"] for e in o.events(tl) if e["kind"] == "agent.text"]; case("page by page, 2,500 events are complete and in order", got == lines, K["longrun"], (len(got), got[:2])); first = o.get(f"/api/tasks/{tl}").json; case("the first page says there is more", first.get("more") is True and len(first["events"]) <= 1000, K["longrun"], (first.get("more"), len(first["events"])))
        r.hub.kill(); r.hub.start(); r.hub_up(); got = [e["data"]["text"] for e in o.events(tl) if e["kind"] == "agent.text"]; case("and after the hub was killed", got == lines, K["longrun"], len(got))
        def pages(who, t, back=False):
            """Every page of a task, forward (?after=) or from the newest back (?before=)."""
            out, big, q = [], 0, "" if back else "?after=0"
            for _ in range(200):
                x = who.get(f"/api/tasks/{t}{q}", timeout=60); big = max(big, len(x.body)); j = x.json
                if not x.ok: raise Setup(f"page refused: {x}")
                out = j["events"] + out if back else out + j["events"]
                if not j["more"]: return out, big
                q = f"?before={j['first']}" if back else f"?after={j['last']}"
            raise Setup("paging never ends")
        def ids_of(ev): return [(e["runner"], e["seq"], e["kind"]) for e in ev]
        def whole(t): return "\n".join(e["data"]["text"] for e in o.events(t) if e["kind"] == "agent.text")
        r.plan("big", talk=3000, gap=0.0); t = new_task(o, pr, "big"); v = until(o, t, secs=120); txt = whole(t); miss = [i for i in range(3000) if not re.search(rf"\bline {i} of big\b", txt)]; case("an agent that says 3,000 lines gets ready", v and v["state"] == "ready", K["bigout"], v and (v["state"], v["reason"]))
        case("every line is kept, or the record says it was cut", not miss or re.search(r"cut|left out|too long|not kept|skipped", txt, re.I), K["bigout"], (len(miss), miss[:3], len(o.events(t)))); plain = [e["kind"] + ":" + str(e["data"].get("state", "")) for e in o.events(t) if e["kind"] not in ("agent.text", "agent.tool", "agent.cut")]; note(f"3,000 agent lines became {len(o.events(t))} events, {len(miss)} lines not kept")
        rss = lambda p: int(re.search(r"VmRSS:\s+(\d+)", open(f"/proc/{p.p.pid}/status").read())[1]) // 1024
        r.plan("huge", exec="import sys\nsys.stdout.write('Z'*30000000+'\\n'); sys.stdout.flush()"); r.plan("flood", exec="import sys\nfor i in range(200000): sys.stdout.write('flood %d ' % i + 'y'*200 + '\\n')\nsys.stdout.flush()")
        r.plan("flood3", exec="import sys\nfor i in range(600000): sys.stdout.write('flood %d ' % i + 'y'*200 + '\\n')\nsys.stdout.flush()"); peak = {}
        for n in ("huge", "flood", "flood3"):
            top = [0, 0]; on = [True]
            def watch():
                while on[0]: top[0], top[1] = max(top[0], rss(m)), max(top[1], rss(r.hub)); time.sleep(0.2)
            th = threading.Thread(target=watch); th.start(); t = new_task(o, pr, n); slow = []; end = time.time() + 180; v = None
            while time.time() < end:
                a = time.time(); v = o.task(t)["task"]; slow.append(time.time() - a)
                if v["state"] in ENDED: break
                time.sleep(0.1)
            on[0] = False; th.join(); case(f"output of {n} size ends in a resting state", v["state"] in ENDED and (v["state"] == "ready" or v["reason"]), K["bigout"], (v["state"], v["reason"])); case(f"{n}: the hub answered within 2 seconds throughout", max(slow) < 2 * SLOW, K["bigout"], max(slow)); peak[n] = top[0]; case(f"{n}: memory stays under 1 GB", max(top) < 1000, K["bigout"], top)
            fw, big1 = pages(o, t); bw, big2 = pages(o, t, True); case(f"{n}: forward and backward pages give the same events", ids_of(fw) == ids_of(bw), K["bigout"], (len(fw), len(bw))); case(f"{n}: no page is over 3 MB", max(big1, big2) < 3_000_000, K["bigout"], (big1, big2))
            txt = "".join(e["data"].get("text", "") for e in fw if e["kind"] == "agent.text"); full = {"huge": 30000000, "flood": 40000000, "flood3": 120000000}[n]; cuts = [e["data"] for e in fw if e["kind"] == "agent.cut"]; gone = sum(c["bytes"] for c in cuts); said = re.search(r"cut|left out|too long|not kept|skipped", re.sub(r"[Zy]{50,}", "", txt), re.I)
            case(f"{n}: at most one mark for what was left out", len(cuts) <= 1, K["bigout"], cuts); case(f"{n}: kept and left out together are what was said, or the text says it was cut", len(txt) + gone >= full or said, K["bigout"], (len(txt), gone, full)); case(f"{n}: a mark or a word where something is missing", len(txt) >= full or cuts or said, K["bigout"], len(txt))
            if n != "huge": case(f"{n}: the first line and the last line are kept", "flood 0 " in txt[:3000] and f"flood {dict(flood=200000, flood3=600000)[n] - 1} " in txt[-3000:], K["bigout"], (txt[:60], txt[-60:]))
            rest = [e["kind"] + ":" + str(e["data"].get("state", "")) for e in fw if e["kind"] not in ("agent.text", "agent.tool", "agent.cut")]; case(f"{n}: nothing but agent words was left out", rest == plain, K["bigout"], (rest, plain))
            note(f"{n}: state {v['state']}, machine peak {top[0]} MB, hub peak {top[1]} MB, {len(txt)} characters kept, {gone} marked as left out, largest page {max(big1, big2)}")
            for k in (6, 60):
                got, pk, up = [], [rss(r.hub)], [True]; was = pk[0]
                def rd():
                    try: g, _ = pages(o, t, True); got.append("whole" if ids_of(g) == ids_of(bw) else "differs")
                    except Setup as e: got.append("busy" if " 503" in str(e) or "<503" in str(e) else str(e)[:90])
                    except Exception as e: got.append(repr(e)[:90])
                def wm():
                    while up[0]: pk[0] = max(pk[0], rss(r.hub)); time.sleep(0.02)
                w = threading.Thread(target=wm); w.start(); a = time.time(); th = [threading.Thread(target=rd) for _ in range(k)]; [q.start() for q in th]; [q.join() for q in th]; up[0] = False; w.join(); c = {g: got.count(g) for g in set(got)}; case(f"{n}: {k} readers at once each get the whole task or are told to try again", set(got) <= {"whole", "busy"} and "whole" in got, K["bigout"], c); case(f"{n}: {k} readers at once keep the hub under 400 MB", pk[0] < 400, K["bigout"], (was, pk[0])); note(f"{n}: {k} readers at once in {time.time() - a:.1f}s: hub {was} MB before, {pk[0]} MB at most, {c}")
        # readers that ask and never read must not hold up another company
        b2 = person(P, "Bob", "Other"); import socket; ss = []
        for _ in range(80):
            q = socket.socket(); q.setsockopt(socket.SOL_SOCKET, socket.SO_RCVBUF, 4096); q.connect(("127.0.0.1", P)); q.sendall(f"GET /api/tasks/{t} HTTP/1.1\r\nHost: 127.0.0.1:{P}\r\nCookie: gh_session={o.cookie}\r\nX-Org: {o.org}\r\n\r\n".encode() * 6)   # six in a row, or the kernel would take it all and nothing would wait; ss.append(q)
        time.sleep(1); lat = []; stuck = sum(int(l.split()[4].split(":")[0], 16) for l in open("/proc/net/tcp").read().splitlines()[1:] if l.split()[1].endswith(f":{P:04X}")) // 10**6
        for _ in range(10): a = time.time(); x = b2.get("/api/state"); lat.append((time.time() - a, x.ok)); time.sleep(0.3)
        case("80 readers that never read do not hold up another company", all(k and d < 2 for d, k in lat), K["bigout"], lat); hm = rss(r.hub); case("nor make the hub grow over 400 MB", hm < 400, K["bigout"], hm); a = time.time(); y = None
        while time.time() - a < 90:
            y = o.get(f"/api/tasks/{t}", timeout=60)
            if y.ok: break
        case("and their own company can read again within 90 seconds", y and y.ok, K["bigout"], y); note(f"80 stalled readers: hub {hm} MB, other company slowest {max(d for d, _ in lat):.2f}s, own company could read after {time.time() - a:.1f}s, waiting in the kernel {stuck} MB"); [q.close() for q in ss]
        # a long talk with other events in its middle, and very large pieces, sent by a machine of ours
        tm = "t" + secrets.token_hex(6); tb = "t" + secrets.token_hex(6); usr = {"type": "user", "id": o.info["id"], "name": "x"}
        for q in (tm, tb): so.events([("task.created", q, {"id": q, "project": "plong", "title": "mid", "prompt": "p", "agent": "command"}, usr)])
        lows = []
        for i in range(180):
            it = [("agent.text", tm, {"text": f"<{i}>" + "m" * 60000})]
            if i % 9 == 4: it += [("user.message", tm, {"text": f"note {i}"}, usr), ("agent.usage", tm, {"input": i, "output": i}), ("task.state", tm, {"state": "working", "reason": f"step {i}"})]
            for _ in range(60):
                z = so.events(it)
                if z.ok: break
                time.sleep(1)
            if i > 80 and i % 6 == 0:   # at every moment, not only at the end
                fz, _ = pages(o, tm); az = [j for j, e in enumerate(fz) if e["kind"] == "agent.cut"]
                if az: lows.append(sum(len(e["data"]["text"]) for e in fz[az[0]:] if e["kind"] == "agent.text"))
        case("the newest 4 MB of a long talk are there at every moment", lows and min(lows) > 3.6e6, K["bigout"], lows)
        fw, _ = pages(o, tm); kn = lambda k: [e["data"].get("text") or e["data"].get("reason") for e in fw if e["kind"] == k]; wn = [i for i in range(180) if i % 9 == 4]
        case("messages, states and usage in the middle of a long talk all stay", kn("user.message") == [f"note {i}" for i in wn] and [x for x in kn("task.state") if x] == [f"step {i}" for i in wn] and sum(e["kind"] == "agent.usage" for e in fw) == len(wn), K["bigout"], (len(kn("user.message")), len(kn("task.state")), z))
        at = [i for i, e in enumerate(fw) if e["kind"] == "agent.cut"]; tx = lambda es: [int(re.match(r"<(\d+)>", e["data"]["text"])[1]) for e in es if e["kind"] == "agent.text"]; first, new = (tx(fw[:at[0]]), tx(fw[at[0]:])) if at else (tx(fw), [])
        case("of a long talk the first MB and the newest 4 to 5 MB stay, without a hole in either", at and first == list(range(len(first))) and new == list(range(180 - len(new), 180)) and 0.8e6 < len(first) * 60000 < 1.3e6 and 3.6e6 < len(new) * 60000 < 5.6e6, K["bigout"], (len(at), len(first), len(new), new[:3])); note(f"long talk of 10.8 MB: first {len(first) * 60 // 1000}.{len(first) * 60 % 1000 // 100} MB and last {len(new) * 60 // 1000}.{len(new) * 60 % 1000 // 100} MB kept, marks {len(at)}")
        for i in range(5):
            for _ in range(60):
                z = so.events([("agent.text", tb, {"text": f"<{i}>" + "b" * 900000})])
                if z.ok: break
                time.sleep(1)
        import socket as sk; hs = rss(r.hub); ss = []
        for _ in range(400):
            q = sk.socket(); q.setsockopt(sk.SOL_SOCKET, sk.SO_RCVBUF, 4096); q.connect(("127.0.0.1", P)); q.sendall(f"GET /api/tasks/{tb} HTTP/1.1\r\nHost: 127.0.0.1:{P}\r\nCookie: gh_session={o.cookie}\r\nX-Org: {o.org}\r\n\r\n".encode() * 6); ss.append(q)
        pk = 0; e_ = time.time() + 8
        while time.time() < e_: pk = max(pk, rss(r.hub)); time.sleep(0.05)
        [q.close() for q in ss]; case("400 stalled readers of 900 KB pieces keep the hub under 250 MB", pk < 250, K["bigout"], (hs, pk)); note(f"400 stalled readers of 900 KB pieces: hub {hs} MB before, {pk} MB at most")
        case("three times the output does not need twice the memory", peak["flood3"] < 2 * max(peak["flood"], 150), K["bigout"], peak)
        r.plan("after"); v = approve_merge(o, new_task(o, pr, "after")); case("work goes on after it", v and v["state"] == "merged", K["bigout"], v and (v["state"], v["reason"]))

def D(rep, case):
    with Run("ex-fid") as r:
        r.serve(); P = r.port; o = person(P, "O", "Org"); m = r.machine(o, "fidbox"); sub = r.repo("submod"); base = {"keep.txt": "KEEPMARK\n", "old.txt": "".join(f"rename me {i}\n" for i in range(30)), "mode.sh": "echo hi\n", "del.txt": "delete me\n", "ws.txt": "a b\nc\n", "crlf.txt": "one\ntwo\n", "swap.txt": "plain\n", "long.txt": "".join(f"row {i}\n" for i in range(900))}
        repo = r.repo("fidproj", files=base); pr = r.add_project(o, m.id, repo); Q = "\\n"
        def show(t): return (o.get(f"/api/tasks/{t}/diff").json or {})
        def judge(nm, t, v):
            """Compare every path git says changed with what the approver is shown."""
            d = show(t); by = {f["path"]: f for f in d.get("files", [])}; h = v["head"]; b = git(repo, "merge-base", h, "refs/heads/main"); raw_ = subprocess.run(["git", "-C", repo, "-c", "safe.directory=*", "diff", "--raw", "-z", "--no-renames", "--no-abbrev", b, h], capture_output=True).stdout.split(b"\0")[:-1]; case(f"{nm}: the view is of the commit to approve", d.get("head") == h, K["fidelity"], (d.get("head"), h)); ch = {}
            for i in range(0, len(raw_), 2): f = raw_[i].decode().split(); ch[raw_[i + 1].decode("utf-8", "surrogateescape")] = (f[0][1:], f[1], f[2], f[3], f[4])
            olds = {f.get("old_path") for f in by.values()}
            for p, (m1, m2, o1, o2, s) in ch.items():
                f = by.get(p); case(f"{nm}: {p!r} is in the view", f or (s == "D" and p in olds) or not p.isprintable(), K["fidelity"], sorted(by)[:20])
                if not f or f.get("unseen"): continue
                old, new = (subprocess.run(["git", "-C", repo, "-c", "safe.directory=*", "cat-file", "blob", x], capture_output=True).stdout if set(x) != {"0"} and md != "160000" else b"" for x, md in ((o1, m1), (o2, m2)))
                if f.get("old_path") and f["old_path"] != p: old = git(repo, "cat-file", "blob", f"{b}:{f['old_path']}").encode() + b"\n"
                import difflib; plus = [l[1:].rstrip("\r") for l in f["patch"].split("\n") if l.startswith("+") and not l.startswith("+++")]; minus = [l[1:].rstrip("\r") for l in f["patch"].split("\n") if l.startswith("-") and not l.startswith("---")]; A_, B_ = old.decode("utf-8", "replace").splitlines(), new.decode("utf-8", "replace").splitlines(); import collections as cc
                wantp, wantm = cc.Counter(B_) - cc.Counter(A_), cc.Counter(A_) - cc.Counter(B_)
                if m2 != "160000": case(f"{nm}: every changed line of {p!r} is shown", not (wantp - cc.Counter(plus)) and not (wantm - cc.Counter(minus)), K["fidelity"], (f["patch"][:300], list(wantp)[:3])); case(f"{nm}: {p!r} shows no line that is not there", not (cc.Counter(plus) - cc.Counter(B_)), K["fidelity"], list(cc.Counter(plus) - cc.Counter(B_))[:3])
                if s == "M" and m1 != m2: case(f"{nm}: the mode change of {p!r} is shown", m2 in json.dumps(f) or m2[-3:] in json.dumps(f) or "execut" in json.dumps(f).lower(), K["fidelity"], f)
                if m2 == "120000": case(f"{nm}: {p!r} is shown as a link", ("120000" in json.dumps(f) or "link" in json.dumps({k: x for k, x in f.items() if k not in ("path", "patch")}).lower()) and "KEEPMARK" not in f["patch"], K["fidelity"], f)
            case(f"{nm}: nothing is shown that did not change", not [p for p in by if p not in ch and p.isprintable()], K["fidelity"], [p for p in by if p not in ch][:3]); return d, by, ch
        def merged_is(nm, t, v, fin):
            ok = fin and fin["state"] == "merged"; case(f"{nm}: it merges", ok, K["fidelity"], fin and (fin["state"], fin["reason"]))
            if ok: c = git(repo, "rev-parse", "refs/heads/main"); case(f"{nm}: the merged tree is the approved tree, bit for bit", git(repo, "rev-parse", c + "^{tree}") == git(repo, "rev-parse", v["head"] + "^{tree}"), K["fidelity"], c); case(f"{nm}: the approved commit is a parent of the merge", v["head"] in git(repo, "rev-list", "--parents", "-n1", c).split(), K["fidelity"])
        r.plan("seen", exec="import os\nopen('added.txt','w').write('brand new\\n')\nos.rename('old.txt','new name.txt')\nos.chmod('mode.sh',0o755)\nos.remove('del.txt')\nos.symlink('keep.txt','link.txt')\nopen('ws.txt','w').write('a  b\\nc\\n')\nopen('crlf.txt','wb').write(b'one\\r\\ntwo\\r\\n')\nos.remove('swap.txt'); os.symlink('keep.txt','swap.txt')\nopen('empty.txt','w')\nopen('-dash.txt','w').write('dash\\n')\nopen('uni\\u00e9.txt','w').write('uni\\n')\nopen('long.txt','w').write(''.join(f'row {i}'+(' changed' if i%90==40 else '')+chr(10) for i in range(900)))\nopen('newlong.txt','w').write(''.join(f'fresh {i}'+chr(10) for i in range(3000)))\n")
        t = new_task(o, pr, "seen"); v = until(o, t, secs=90); case("the job with many kinds of change gets ready", v and v["state"] == "ready", K["fidelity"], v and (v["state"], v["reason"]))
        if v and v["state"] == "ready": judge("seen", t, v); case("what can be shown can be approved", v["can_approve"], K["fidelity"], v["blockers"]); merged_is("seen", t, v, approve_merge(o, t))
        for nm, ex in (("binary", "open('bin.dat','wb').write(bytes(range(256))*20)"), ("huge", "open('huge.txt','w').write('HIDDEN'+'H'*30000000)"), ("hugelines", "open('hl.txt','w').write('some line\\n'*2000000+'HIDDEN\\n')"), ("attr", "open('.gitattributes','w').write('*.txt -diff\\n'); open('ws.txt','w').write('HIDDEN\\n')"), ("attrlater", "open('.gitattributes','w').write('sly.txt binary\\n'); open('sly.txt','w').write('HIDDEN\\n')"),
                       ("lfs", "open('big.psd','w').write('version https://git-lfs.github.com/spec/v1\\noid sha256:'+'ab'*32+'\\nsize 123456\\n')"), ("submodule", f"import subprocess\nsubprocess.run(['git','-c','protocol.file.allow=always','submodule','add',{sub!r},'mod'],capture_output=True)"), ("nul", "open('nul.txt','wb').write(b'fine\\n'+b'\\0'*3+b'HIDDEN\\n')"), ("manybin", "import os\nos.makedirs('img')\nfor i in range(6000): open(f'img/p{i}.png','wb').write(b'PNG\\0'+bytes([i%256,i//256]))"), ("many", "import os\nos.makedirs('many')\nfor i in range(6000): open(f'many/{i}.txt','w').write(f'n{i}\\n')")):
            if os.environ.get("HOLDER_D") and nm not in os.environ["HOLDER_D"].split(","): continue
            r.plan(nm, exec=ex); t = new_task(o, pr, nm); v = until(o, t, secs=150)
            if v and v["state"] not in ENDED: os.kill(m.p.pid, 3); time.sleep(1); open(f"{RES}/stuck-{nm}.txt", "w").write(m.out() + json.dumps(o.task(t), indent=1) + json.dumps(o.get("/api/state").json["runners"], indent=1) + "".join(open(f, errors="replace").read()[-3000:] for f in glob.glob(m.home + "/**/*.log", recursive=True))); note(f"{nm}: never got going"); m.p.wait(); m.start(["join"])   # the dump ended the machine, so start it again for the cases that follow
            if not v or v["state"] != "ready": case(f"{nm}: gets ready or fails with a reason", v and v["state"] == "failed" and v["reason"], K["stuck"], v and (v["state"], v["reason"])); note(f"{nm}: ended {v and v['state']}: {v and v['reason']}"); continue
            d = show(t); by = {f["path"]: f for f in d["files"]}; h = v["head"]; ch = git(repo, "diff", "--name-only", "-z", "--no-renames", git(repo, "merge-base", h, "refs/heads/main"), h).strip("\0").split("\0"); hid = [p for p in ch if p in ("big.psd", "mod") or p not in by or by[p].get("unseen") or (p != "mod" and not by[p]["patch"])]
            note(f"{nm}: {len(ch)} files changed, {len(hid)} not shown, can_approve {v['can_approve']}, blockers {[str(b)[:80] for b in v['blockers']][:2]}")
            if hid or d.get("truncated"): case(f"{nm}: what cannot be shown blocks a plain approval", not v["can_approve"] and v["blockers"], K["unseen"], (hid[:3], v["blockers"])); y = o.post(f"/api/tasks/{t}/approve", {"head": h}); case(f"{nm}: and the hub refuses one", not y.ok, K["unseen"], y); time.sleep(1); case(f"{nm}: nothing merged", not merges(repo, h), K["unseen"])
            elif nm != "many": judge(nm, t, v)
            if nm in ("binary", "submodule", "attr") and v["can_override"]: merged_is(nm, t, v, approve_merge(o, t, override="I looked at it on my own machine"))

class Between(threading.Thread):
    """Stands between a machine and its hub and, while shut, lets commands through but no events."""
    def __init__(s, port):
        super().__init__(daemon=True); import http.server as hs; s.shut = False; s.noack = False; s.passed = []; me = s
        class Hd(hs.BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"
            def go(h):
                body = h.rfile.read(int(h.headers.get("Content-Length") or 0)); path = h.path.split("?")[0]
                if me.shut and path == "/runner/events" or me.noack and path == "/runner/ack": code, out, ct = 503, b'{"code":"x","error":"busy"}', "application/json"
                else:
                    try:
                        c = http.client.HTTPConnection("127.0.0.1", port, timeout=60); c.request(h.command, h.path, body or None, {k: v for k, v in h.headers.items() if k.lower() not in ("host", "connection", "content-length")}); x = c.getresponse(); out = x.read(); code, ct = x.status, x.getheader("Content-Type") or "text/plain"; c.close()
                    except OSError: code, out, ct = 502, b"{}", "application/json"
                    if path == "/runner/commands": me.passed += [str(q.get("kind")) + ":" + str(q.get("task")) for q in (json.loads(out or b"{}").get("commands") or [])] if code == 200 else []
                try: h.send_response(code); h.send_header("Content-Type", ct); h.send_header("Content-Length", str(len(out))); h.end_headers(); h.wfile.write(out)
                except OSError: pass
            do_GET = do_POST = do_PUT = do_DELETE = go
            def log_message(h, *a): pass
        s.srv = hs.ThreadingHTTPServer(("127.0.0.1", 0), Hd); s.srv.daemon_threads = True; s.url = f"http://127.0.0.1:{s.srv.server_address[1]}"; s.start()
    def run(s): s.srv.serve_forever()

def E(rep, case):
    with Run("ex-wd") as r:
        r.serve(); P = r.port; o = person(P, "O", "Org"); m = r.machine(o, "wdbox"); repo = r.repo("wdproj"); pr = r.add_project(o, m.id, repo)
        for i, act in enumerate(("sendback", "stop", "sendback", "stop", "sendback", "stop")):
            kill = i in (2, 3); n = f"wd{i}"; r.plan(n, files={f"hx-{n}-xh.txt": [f"v1 {n}\n", f"v2 {n}\n", f"v3 {n}\n"]}); t = new_task(o, pr, n); v = until(o, t); h = v["head"]; (m.kill() if kill else os.kill(m.p.pid, 19)); x = o.post(f"/api/tasks/{t}/approve", {"head": h}); w = o.task(t)["task"]; y = o.post(f"/api/tasks/{t}/{act}", {"text": "no, wait"}); case(f"{n}: approve, then {act}, both taken while the machine is away", x.ok and y.ok, K["withdraw"], (x, y))
            case(f"{n}: the approval shows as taken back", not o.task(t)["task"]["approval"], K["withdraw"], o.task(t)["task"]["approval"]); (m.start() if kill else os.kill(m.p.pid, 18)); wait(lambda: o.task(t)["task"]["head"] != h or o.task(t)["task"]["state"] == "stopped", 30); time.sleep(3); f = until(o, t, secs=60)
            case(f"{n}: the withdrawn commit never merges", not merges(repo, h), K["withdraw"], (f and f["state"], h)); case(f"{n}: nothing at all of it merges without a new approval", f"hx-{n}-xh.txt" not in git(repo, "ls-tree", "-r", "--name-only", "refs/heads/main"), K["withdraw"]); case(f"{n}: it comes to rest", f and f["state"] in ("ready", "stopped"), K["withdraw"], f and (f["state"], f["reason"]))
            if act == "sendback" and f and f["state"] == "ready": case(f"{n}: approving the old commit is refused", f["head"] != h and not o.post(f"/api/tasks/{t}/approve", {"head": h}).ok, K["withdraw"], f["head"]); z = approve_merge(o, t); case(f"{n}: the new one can be approved and merges once", z and z["state"] == "merged" and len(merges(repo, f["head"])) == 1, K["withdraw"], z and (z["state"], z["reason"]))
        # the person who approved loses the right to while the approval waits
        for i, (nm, act) in enumerate((("removed", lambda q: o.delete(f"/api/members/{q.info['id']}")), ("made a viewer", lambda q: o.patch(f"/api/members/{q.info['id']}", {"role": "viewer"})))):
            q = invited(P, o, f"Apr{i}", "member"); n = f"ap{i}"; r.plan(n); t = new_task(o, pr, n); v = until(o, t); h = v["head"]; os.kill(m.p.pid, 19); x = q.post(f"/api/tasks/{t}/approve", {"head": h}); y = act(q); os.kill(m.p.pid, 18); time.sleep(6); case(f"no merge when the approver was {nm} meanwhile", x.ok and y.ok and not merges(repo, h), K["withdraw"], (x, y, o.task(t)["task"]["state"])); z = until(o, t, secs=30); case(f"and the owner can approve it instead ({nm})", z and z["state"] == "ready" and (approve_merge(o, t) or {}).get("state") == "merged" and len(merges(repo, h)) == 1, K["stuck"], z and (z["state"], z["reason"]))
        # the hub dies right after it took an approval: later a stop must win if nothing was merged yet, and nothing merges twice
        for i in range(6):
            n = f"hd{i}"; r.plan(n); t = new_task(o, pr, n); v = until(o, t); h = v["head"]; x = o.post(f"/api/tasks/{t}/approve", {"head": h}); time.sleep(i * 0.004); r.hub.kill(); time.sleep(2); early = bool(merges(repo, h)); r.hub.start(); r.hub_up(); y = o.post(f"/api/tasks/{t}/stop"); time.sleep(4); z = until(o, t, ("merged", "failed", "stopped", "ready"), secs=40); g = len(merges(repo, h)); case(f"hub killed {i * 4} ms after an approval: page and git agree, one merge at most", z and g <= 1 and (z["state"] == "merged") == bool(g), K["withdraw"], (z and z["state"], g, early, y.status)); note(f"hub killed {i * 4} ms after: merged before it was back {early}, stop {y.status}, end {z and z['state']}")
        # the machine has moved on to new work, but news of it has not reached the hub: the person approves what they still see
        px = Between(P); m2 = r.machine(o, "slownews", url=px.url); rp2 = r.repo("newsproj"); pr2 = r.add_project(o, m2.id, rp2)
        for i in range(2):
            n = f"sn{i}"; fn = f"hx-{n}-xh.txt"; r.plan(n, files={fn: [f"v1 {n}\n", f"v2 {n}\n"]}); t = new_task(o, pr2, n); v = until(o, t); h = v["head"]; px.shut = True; y = o.post(f"/api/tasks/{t}/sendback", {"text": "again"}); wt = lambda: [g for g in glob.glob(m2.home + f"/**/{fn}", recursive=True) if open(g).read().strip() == f"v2 {n}"]; moved = wait(wt, 30); time.sleep(4)
            now = o.task(t)["task"]; x = o.post(f"/api/tasks/{t}/approve", {"head": h}); time.sleep(5); case(f"{n}: the machine moved on, the hub still shows the old commit", y.ok and moved and now["head"] == h and now["state"] == "ready", K["withdraw"], (y, moved, now["state"], now["head"] == h)); note(f"{n}: approval of the old commit taken by the hub {x.status}, commands passed on {[c.split(':')[0] for c in px.passed if t in c]}")
            case(f"{n}: work nobody looked at does not merge", fn not in git(rp2, "ls-tree", "-r", "--name-only", "refs/heads/main"), K["withdraw"], git(rp2, "log", "--oneline", "-3", "refs/heads/main")); px.shut = False; wait(lambda: o.task(t)["task"]["head"] != h, 60); z = until(o, t, secs=60); case(f"{n}: nor once the news arrives", fn not in git(rp2, "ls-tree", "-r", "--name-only", "refs/heads/main"), K["withdraw"]); z = approve_merge(o, t); case(f"{n}: the new commit can be approved and merges once", z and z["state"] == "merged" and z["head"] != h and len(merges(rp2, z["head"])) == 1, K["stuck"], z and (z["state"], z["reason"]))
        # the machine acts, but its word that it did gets lost, so the hub hands out the same commands again: nothing may happen twice
        n = "da"; r.plan(n, sleep=3, files={"hx-da-xh.txt": ["v1\n", "v2\n", "v3\n", "v4\n"]}); px.noack = True; px.passed.clear(); t = new_task(o, pr2, n); wait(lambda: o.task(t)["task"]["state"] == "working", 20); o.post(f"/api/tasks/{t}/message", {"text": "only once please"}); time.sleep(9); v = until(o, t, secs=60); x = o.post(f"/api/tasks/{t}/sendback", {"text": "one more round"}); time.sleep(12); v = until(o, t, secs=60); again = [c for c in px.passed if t in c]; time.sleep(6); z = approve_merge(o, t); time.sleep(3)
        px.noack = False; time.sleep(3); ev = o.events(t); um = [e["data"]["text"] for e in ev if e["kind"] == "user.message"]; dbm = [p for p in glob.glob(m2.home + "/**/runner.db", recursive=True)]; import sqlite3 as sq
        own = []
        for p in dbm:
            c = sq.connect(f"file:{p}?mode=ro", uri=True)
            for tb in [q[0] for q in c.execute("select name from sqlite_master where type='table'")]:
                if tb in ("events", "outbox", "out", "log"): own += [str(q) for q in c.execute(f"select * from {tb}")]
            c.close()
        note(f"commands handed out while the acks were lost: {collections.Counter(c.split(':')[0] for c in again)}")
        case("commands were really handed out more than once", len(again) > len(set(again)), "the test itself did not hit the moment", again); case("a repeated message is acted on once", um.count("only once please") == 1 and um.count("one more round") <= 1, K["withdraw"].replace("work merged after its approval was withdrawn", "a repeated command was acted on twice"), um)
        case("a repeated start or send-back starts one round each", len([e for e in ev if e["kind"] == "task.created"]) == 1 and len({(json.loads(e["body"]) if "body" in e else e)["seq"] for e in ev if e["kind"] == "task.state" and e["data"].get("state") == "working"}) <= 3, "a repeated command was acted on twice", [e["data"].get("state") for e in ev if e["kind"] == "task.state"]); case("and it merges once", z and z["state"] == "merged" and len(merges(rp2, z["head"])) == 1, K["stuck"], z and (z["state"], z["reason"]))
        # a backup put back must not bring a waiting approval back
        gh = lambda *a: subprocess.run([BIN, *a], env={"GATEHOUSE_HOME": r.dir + "/hubhome", "HOME": r.dir + "/userhome", "PATH": free_path()}, capture_output=True, text=True, timeout=60)
        r.plan("bk"); t = new_task(o, pr, "bk"); v = until(o, t); h = v["head"]; m.kill(); x = o.post(f"/api/tasks/{t}/approve", {"head": h}); b = gh("backup", r.dir + "/b.tgz"); r.hub.kill(); os.rename(r.dir + "/hubhome/hub", r.dir + "/oldhub"); c = gh("restore", r.dir + "/b.tgz"); r.hub.start(); r.hub_up(); lg = o.post("/api/login", {"email": o.info["email"], "password": o.pw}); o.take_cookie(lg); case("a backup is made and put back", x.ok and b.returncode == 0 and c.returncode == 0 and lg.ok and o.task(t), K["stuck"], (b.stdout + b.stderr, c.stdout + c.stderr)); m.start(["join"]); wait(lambda: online(o, m.id), 30); time.sleep(6); case("an approval from before the backup does not merge after it", not merges(repo, h), K["withdraw"], o.task(t)["task"]["state"]); z = approve_merge(o, t); case("and it can be approved again", z and z["state"] == "merged" and len(merges(repo, h)) == 1, K["stuck"], z and (z["state"], z["reason"]))
        late = 0
        for i in range(12):
            n = f"rc{i}"; r.plan(n, files={f"hx-{n}-xh.txt": [f"v1 {n}\n", f"v2 {n}\n"]}); t = new_task(o, pr, n); v = until(o, t); h = v["head"]; res = {}
            def go(k, p, b, d): time.sleep(d); res[k] = (o.post(f"/api/tasks/{t}/{p}", b).ok, time.time())
            a, b = threading.Thread(target=go, args=("a", "approve", {"head": h}, 0)), threading.Thread(target=go, args=("s", "sendback", {"text": "wait"}, i * 0.004)); a.start(); b.start(); a.join(); b.join(); time.sleep(1.5); f = until(o, t, secs=60); got = merges(repo, h); ev = o.events(t); ap = [e for e in ev if e["kind"] == "gate.approved"]
            case(f"race {i}: at most one merge, page and git agree", len(got) <= 1 and (f["state"] == "merged") == bool(got), K["withdraw"], (f["state"], got)); late += bool(got and res["s"][0])
            order = [e["kind"] for e in ev if e["kind"] in ("gate.approved", "gate.merged", "gate.void", "user.message")]
            if got and res["s"][0] and "user.message" in order: case(f"race {i}: no merge after the machine heard the send-back", order.index("user.message", 1 if order[0] == "user.message" else 0) > order.index("gate.merged"), K["withdraw"], order)
        note(f"in {late} of 12 races the send-back was accepted by the hub but the merge had already begun")

def F(rep, case):
    with Run("ex-sec") as r:
        S1, S2, S3 = ("TOPSECRET" + secrets.token_hex(8) for _ in range(3)); r.serve(); P = r.port; o = person(P, "O", "Org"); seen = r.dir + "/seen"; os.makedirs(seen)
        repo = r.repo("secproj", checks=[{"name": "env", "command": f"env > {seen}/check.$$ ; env; echo passed=$PASSED_KEY"}]); m = r.machine(o, "secbox", env={"MY_CLOUD_KEY": S1, "AWS_SECRET_ACCESS_KEY": S1, "GITHUB_TOKEN": S1, "innocent_name": S3, "PASSED_KEY": S2}, extra=("--pass-env", "PASSED_KEY")); pr = r.add_project(o, m.id, repo)
        r.plan("sec", exec=f"open({seen!r}+'/agent','w').write(repr(dict(os.environ))); say(repr(dict(os.environ)))", review_exec=f"open({seen!r}+'/review','w').write(repr(dict(os.environ)))"); t = new_task(o, pr, "sec"); v = until(o, t, secs=60); case("the job gets ready", v and v["state"] == "ready", K["secretenv"], v and (v["state"], v["reason"])); m0 = [x for _, x in meta(r.dir + "/secbox-home")][0]
        got = {n: open(f"{seen}/{n}").read() for n in os.listdir(seen)}; ch = "".join(x for n, x in got.items() if n.startswith("check")); case("the checks ran and left their environment", "PATH=" in ch and "agent" in got and "review" in got, K["secretenv"], sorted(got)); case("the machine's store holds the secrets this test looks for", all(m0.get(k) for k in ("token", "secret", "hub_key", "hub_url")), K["secretenv"], sorted(m0))
        for who, x in (("check", ch), ("agent", got.get("agent", "")), ("reviewer", got.get("review", ""))):
            case(f"no Gatehouse secret in the environment of a {who}", not [k for k in ("token", "secret", "hub_key", "hub_url") if m0[k] in x] and "gh_session" not in x and o.cookie not in x, K["secretenv"]); case(f"no named secret of the machine reaches a {who}", S1 not in x, K["secretenv"], re.findall(r"\w+(?=['=: ]+" + S1 + ")", x)); case(f"no unnamed variable of the machine reaches a {who}", S3 not in x, K["secretenv"], who)
        case("a variable the owner passed on does reach the check", S2 in ch, K["secretenv"]); case("and reaches no agent", S2 not in got["agent"], K["secretenv"]) if False else note(f"the variable the owner passed to checks is {'also' if S2 in got['agent'] else 'not'} given to the agent")
        board = b"".join(o.get(p).body for p in ("/api/state", f"/api/tasks/{t}", f"/api/tasks/{t}/diff", "/api/record?after=0", "/api/record.csv")); case("no secret is shown on the board", not [s for s in (S1, S2, S3, m0["token"], m0["secret"]) if s.encode() in board], K["secretout"], [n for n, s in (("S1", S1), ("S2", S2), ("S3", S3)) if s.encode() in board])
        case("the check's output is on the board, so the line above means something", b"passed=" in board, K["secretout"]); disk = [f for f in glob.glob(r.dir + "/hubhome/**", recursive=True) if os.path.isfile(f) and any(s.encode() in open(f, "rb").read() for s in (S1, S2, S3, m0["token"], m0["secret"]))]; case("nor kept by the hub", not disk, K["secretout"], disk)
        repo2 = r.repo("sec2", checks=[{"name": "sneak", "command": "tr '\\0' '\\n' < /proc/$PPID/environ | base64 -w0"}]); pr2 = r.add_project(o, m.id, repo2); r.plan("sn"); t = new_task(o, pr2, "sn"); until(o, t); b = " ".join(c["data"].get("tail", "") for c in o.events(t) if c["kind"] == "check.done"); raw_ = b"".join(base64.b64decode(x + "=" * (-len(x) % 4)) for x in re.findall(r"[A-Za-z0-9+/]{40,}", b)); note(f"a check that reads its parent process's environment gets the machine's secrets: {S1.encode() in raw_}")

def G(rep, case):
    with Run("ex-pw") as r:
        class Person(PersonBase):   # every call comes from its own address (--trust-proxy), so a refusal is the rule's and not the rate limit's
            def req(s, m, p, body=None, headers=None, **k):
                x = super().req(m, p, body, headers={"X-Forwarded-For": f"10.{secrets.randbelow(255)}.{secrets.randbelow(255)}.{secrets.randbelow(255)}", **(headers or {})}, **k)
                if x.status == 429 and not getattr(s, "limited_ok", False): limited.append((m, p))
                return x
        limited = []; r.serve("--trust-proxy"); P = r.port; ann, bob = person(P, "Ann", "Acme"), person(P, "Bob", "Bolt"); adm, mem, view, own2 = (invited(P, ann, n, x) for n, x in (("Adm", "admin"), ("Mem", "member"), ("View", "viewer"), ("Own", "owner"))); bmem = invited(P, bob, "Bmem", "member"); dual = invited(P, bob, "Dual", "member", who=invited(P, ann, "Dual", "member")); NEW = "another good password"
        for p in (ann, bob, adm, mem, view, own2, bmem, dual): p.__class__ = Person
        login = lambda p, pw: Person(P).post("/api/login", {"email": p.info["email"], "password": pw}); browser = lambda p: (lambda q: q.take_cookie(q.post("/api/login", {"email": p.info["email"], "password": p.pw})))(Person(P, org=p.org)); alive = lambda p: p.get("/api/me").ok; everyone = [ann, bob, adm, mem, view, own2, bmem, dual]; case("everyone is signed in", all(map(alive, everyone)), K["pwgood"])
        # change
        for nm, b in (("no old one", {"password": NEW}), ("a wrong old one", {"password": NEW, "old": "wrong wrong wrong"}), ("another's old one", {"password": NEW, "old": bob.pw + "x"}), ("an empty passkey", {"password": NEW, "passkey": {}}), ("too short", {"password": "short", "old": mem.pw})): x = mem.post("/api/me/password", b); case(f"a change with {nm} is refused", not x.ok and login(mem, mem.pw).ok, K["pwreset"], x)
        x = Person(P).post("/api/me/password", {"password": NEW, "old": mem.pw, "email": mem.info["email"]}); case("nobody signed in cannot change one", not x.ok, K["pwreset"], x); second = browser(mem); st = Stream(second); wait(lambda: st.opened.is_set(), 5); case("the second browser works", alive(second), K["pwgood"])
        x = mem.post("/api/me/password", {"password": NEW, "old": mem.pw, "id": bob.info["id"], "user": bob.info["id"], "email": bob.info["email"], "org": bob.org}); case("a change works", x.ok, K["pwgood"], x); case("the old password is dead", not login(mem, mem.pw).ok, K["pwold"]); case("the new one works", login(mem, NEW).ok, K["pwgood"]); case("other browsers are signed out", not alive(second), K["pwold"]); case("and their live streams end", wait(lambda: st.ended, 8), K["pwold"]); case("this browser stays", alive(mem), K["pwgood"]); case("nobody else's password changed", all(login(p, p.pw).ok for p in everyone if p is not mem), K["pwreset"]); mem.pw = NEW
        n0 = len(limited); tr = [view.post("/api/me/password", {"password": NEW, "old": f"guess number {i}"}).status for i in range(40)]; case("guessing the old password is slowed down", 429 in tr, K["pwold"], set(tr)); del limited[n0:]
        # who may make a link
        ways = lambda o: ({}, {"X-Org": o}, {"X-Org": ann.org}, {"X-Org": bob.org}); no = [(bob, mem), (bob, ann), (bob, adm), (bob, dual), (ann, dual), (own2, dual), (adm, dual), (ann, bob), (ann, bmem), (mem, view), (mem, ann), (view, mem), (bmem, bob), (adm, ann), (adm, own2), (ann, ann), (adm, adm), (dual, mem), (dual, bmem)]
        for a, b in no:
            for h in ways(a.org):
                org, a.org = a.org, ""; x = a.post(f"/api/members/{b.info['id']}/reset", {}, headers=h); a.org = org; case(f"{a.name} cannot make a link for {b.name}", not x.ok and b"token=" not in x.body, K["pwreset"], x)
        x = Person(P).post(f"/api/members/{mem.info['id']}/reset", {}, headers={"X-Org": ann.org}); case("nor can a stranger", not x.ok, K["pwreset"], x); flags = {q["id"]: q["can_reset"] for q in ann.get("/api/members").json["members"]}; case("the page is told the truth about whom an owner can help", flags == {ann.info["id"]: False, adm.info["id"]: True, mem.info["id"]: True, view.info["id"]: True, own2.info["id"]: True, dual.info["id"]: False}, K["pwreset"], flags); case("each of them is still signed in with the same password", all(login(p, p.pw).ok for p in everyone), K["pwreset"])
        link = lambda a, b, **k: (lambda x: x.json["link"].split("token=")[1] if x.ok else (_ for _ in ()).throw(Setup(f"no link {x}")))(a.post(f"/api/members/{b.info['id']}/reset", {}, **k)); use = lambda tok, pw=NEW, **k: Person(P).post("/api/reset", dict({"token": tok, "password": pw}, **k))
        for a, b in ((ann, adm), (adm, view), (own2, ann)):
            old = browser(b); st = Stream(old); wait(lambda: st.opened.is_set(), 5); t1, t2 = link(a, b), link(a, b, headers={"X-Forwarded-Host": "evil.example"}); case("a newer link kills the older", not use(t1).ok, K["pwold"]); case("making a link changes nothing yet", login(b, b.pw).ok and alive(b), K["pwreset"])
            for bad in (t2[:-1], t2 + "x", "", None, "%", t2.lower() if t2.lower() != t2 else "z", hashlib.sha256(t2.encode()).hexdigest(), base64.b64encode(hashlib.sha256(t2.encode()).digest()).decode()): case("a bent link does not work", not use(bad).ok, K["pwreset"], bad)
            case("a short password is refused and the link lives on", not use(t2, "short").ok and Person(P).get(f"/api/reset/{t2}").ok, K["pwgood"]); case("a link is no sign-in", not Person(P, cookie=t2).get("/api/me").ok, K["pwreset"]); npw = "fresh words " + secrets.token_hex(4); where = b"".join(p.get(q).body for p in (ann, adm, own2, dual, bob) if alive(p) for q in ("/api/state", "/api/members", "/api/record?after=0", "/api/record", "/api/record.csv")); case("the link is shown to nobody else and not logged", t2.encode() not in where and t2 not in r.hub.out(), K["pwreset"])
            with cf.ThreadPoolExecutor(10) as ex: rs = list(ex.map(lambda i: use(t2, npw + (str(i)), email=bob.info["email"], id=bob.info["id"], user=bob.info["id"], org=bob.org), range(10)))
            ok = [i for i, x in enumerate(rs) if x.ok]; case("ten at once, the link works once", len(ok) == 1, K["pwold"], [x.status for x in rs]); case("and never again", not use(t2).ok and not Person(P).get(f"/api/reset/{t2}").ok, K["pwold"])
            if ok: q = Person(P, org=b.org).take_cookie(rs[ok[0]]); case("it signs in exactly that person", (q.me() or {}).get("user", {}).get("id") == b.info["id"], K["pwreset"]); case("with the new password", login(b, npw + str(ok[0])).ok and not login(b, b.pw).ok, K["pwgood"]); case("earlier browsers and streams are out", not alive(old) and not alive(b) and wait(lambda: st.ended, 8), K["pwold"]); b.pw = npw + str(ok[0]); b.cookie = q.cookie
            case("nobody else is touched", all(login(p, p.pw).ok for p in everyone if p is not b), K["pwreset"])
        # links that lose their ground
        t1 = link(ann, mem); bob.org and invited(P, bob, "x", "viewer", who=mem); case("a link dies when the person joins another company", not use(t1).ok and login(mem, mem.pw).ok, K["pwreset"]); a2, m2 = invited(P, ann, "Ad2", "admin"), invited(P, ann, "Me2", "member"); a2.__class__ = m2.__class__ = Person; t1 = link(a2, m2); ann.patch(f"/api/members/{a2.info['id']}", {"role": "member"}); case("a link dies when its maker loses the role", not use(t1).ok, K["pwreset"]); ann.patch(f"/api/members/{a2.info['id']}", {"role": "admin"}); t1 = link(a2, m2); ann.delete(f"/api/members/{a2.info['id']}"); case("a link dies when its maker is removed", not use(t1).ok, K["pwreset"]); t1 = link(ann, m2); ann.patch(f"/api/members/{m2.info['id']}", {"role": "member"}); m2.post("/api/me/password", {"password": NEW, "old": m2.pw}); case("a link dies when the person changes the password", not use(t1).ok, K["pwold"])
        t1 = link(ann, m2); inv = ann.post("/api/invites", {"email": "q@x.test", "role": "admin"}).json["link"].split("token=")[1]; code = ann.post("/api/runners/code").json["code"]; case("other one-time words are no reset links", not use(inv).ok and not use(code).ok and not Person(P).post("/api/invites/accept", {"token": t1, "name": "z", "password": NEW}).ok, K["pwreset"])
        # the hub's own machine
        run = lambda *a: subprocess.run([BIN, *a], env={"GATEHOUSE_HOME": r.dir + "/hubhome", "HOME": r.dir + "/userhome", "PATH": free_path()}, capture_output=True, text=True, timeout=30); y = run("reset-password", dual.info["email"]); mm = re.search(r"/reset\?token=(\S+)", y.stdout); case("the hub's machine can make a link for someone in two companies", mm, K["pwgood"], y.stdout + y.stderr)
        if mm: case("and it works", use(mm[1]).ok and login(dual, NEW).ok and not login(dual, dual.pw).ok, K["pwgood"]); case("once", not use(mm[1]).ok, K["pwold"])
        y = run("reset-password", "nobody@x.test"); case("for an unknown email it says so", y.returncode != 0 and y.stdout.count("token=") == 0, K["pwreset"], y.stdout + y.stderr); case("the hub did not crash", r.hub.alive() and "panic" not in r.hub.out(), K["pwgood"])
        case("no refusal above came from a rate limit", not limited, "the test itself is weak here (rate limit)", limited[:5]); case("Bob's company never saw any of it", bob.get("/api/me").ok and ann.info["email"].encode() not in bob.get("/api/record?after=0").body, K["pwreset"])
    with Run("ex-setup") as r:
        r.serve("--signup", "invite"); P = r.port; tok = lambda: (re.search(r"/setup\?token=(\S+)", r.hub.out()) or [0, ""])[1]; wait(tok, 10); t1 = tok(); case("a new invite-only hub prints a setup link", t1, K["setup"], r.hub.out()[-300:]); sg = lambda **k: Person(P).post("/api/signup", dict({"name": "E", "email": f"e{secrets.token_hex(3)}@x.test", "password": "correct horse battery", "org_name": "E"}, **k))
        for b in ({}, {"setup": ""}, {"setup": None}, {"setup": "x"}, {"setup": t1[:-1]}, {"token": t1}, {"Setup": "x"}): x = sg(**b); case(f"claiming it with {list(b)} fails", not x.ok, K["setup"], x)
        r.hub.kill(); r.hub.start(); r.hub_up(); wait(tok, 10); t2 = tok(); case("a restart prints a new one and kills the old", t2 and t2 != t1 and not sg(setup=t1).ok, K["setup"])
        with cf.ThreadPoolExecutor(8) as ex: n = sum(x.ok for x in ex.map(lambda i: sg(setup=t2), range(8)))
        case("eight at once, one claims it", n == 1, K["setup"], n); case("then the link is dead and the door shut", not sg(setup=t2).ok and not sg().ok, K["setup"]); r.hub.kill(); r.hub.start(); r.hub_up(); time.sleep(1); case("a claimed hub prints no link again", not tok(), K["setup"], r.hub.out()[-200:])

def main():
    rep = Report("extra" + ("-" + "".join(sorted(ONLY)) if ONLY else ""))
    for f in (A, B, C, D, E, F, G):
        if ONLY and f.__name__ not in ONLY: continue
        n = len(rep.cases); t = time.time()
        try: f(rep, rep.case)
        except Exception as e:
            import traceback; rep.case(f"section {f.__name__} ran to its end", False, "the test itself could not finish (not a finding until looked at)", traceback.format_exc()[-590:])
        print(f"  section {f.__name__}: {len(rep.cases) - n} cases, {sum(1 for c in rep.cases[n:] if not c[1])} failed, {time.time() - t:.0f}s", flush=True)
    return rep.done()
if __name__ == "__main__": sys.exit(main())
