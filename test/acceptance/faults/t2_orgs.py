"""Hidden test 2. One company (Bob's) and assorted others attack another (Ann's) on a team hub, plus the one-person program against hostile web pages.
  python3 -B t2_orgs.py            HOLDER_VERBOSE=1 shows each failed case (never pass that on: builders get the KIND lines only)"""
import base64, concurrent.futures as cf, csv, io, itertools, json, random, socket, sys, threading, time
from lib import *
from soft import Soft
import secrets
REFUSED = {400, 401, 403, 404, 405, 409, 410, 411, 413, 415, 422, 429}
LEAK = [b"goroutine ", b"panic:", b".go:", b"Traceback", b"SQLITE", b"sqlite", b"syntax error", b"no such table", b"internal/hub", b"/hubhome"]
K = dict(neighbour="a machine could act for another machine of its company", read="one organisation could read another's data", write="one organisation could change another's data", role="a person could do something their role does not allow", stream="one organisation could see another's data through a live stream",
  gone="a removed or signed-out person still had access", stream_gone="a live stream kept sending after the person lost access", runner="a machine from one organisation could reach another's commands, answers or data", code="a machine join code could be used more than once", invite="an invitation could be reused or bent",
  origin="a hostile web page could make changes in a signed-in person's name", host="a hostile address (Host) was accepted", method="a method trick got past a check", path="a path trick reached something it should not", bad="broken input crashed a call or gave a server error", big="oversized input was not refused",
  leak="an error message showed inner workings", mix="answers for two organisations got mixed up under load", bill="billing could be changed by someone who may not", push="phone notifications can be aimed at inner addresses or another organisation", csv="the exported record can carry a formula into a spreadsheet",
  guess="passwords can be guessed without limit", cookie="the sign-in cookie is not protected as promised", owner="an organisation could be left without an owner", record="the record could be read or bent from outside", down="the hub stopped answering during an attack", good="something allowed was refused (the attack set needs this to work)", tell="sign-in tells a stranger which emails have accounts")

class World:
    def __init__(w, r):
        w.r = r; w.ca, w.cb = "zqann" + secrets.token_hex(4), "zqbob" + secrets.token_hex(4); XFF[0] = True; r.serve("--trust-proxy"); P = r.port
        w.ann = signup(P, f"Ann {w.ca}", f"ann.{w.ca}@example.test", f"Acme {w.ca}"); w.bob = signup(P, f"Bob {w.cb}", f"bob.{w.cb}@example.test", f"Bolt {w.cb}")
        w.A, w.B = w.ann.org, w.bob.org
        w.adm, w.mem, w.view, w.rem = (w.join(w.ann, f"{n} {w.ca}", f"{n}.{w.ca}@example.test", role) for n, role in (("adm", "admin"), ("mem", "member"), ("view", "viewer"), ("rem", "admin")))
        w.bmem, w.bview = w.join(w.bob, f"bmem {w.cb}", f"bmem.{w.cb}@example.test", "member"), w.join(w.bob, f"bview {w.cb}", f"bview.{w.cb}@example.test", "viewer")
        w.open_invite = w.ann.post("/api/invites", {"email": f"late.{w.ca}@example.test", "role": "admin"}).json["link"].split("token=")[1]
        for c, o, n in ((w.ca, w.ann, "a"), (w.cb, w.bob, "b")):
            repo = r.repo(f"{c}proj", files={f"{c}.txt": f"secret {c}\n"}); m = r.machine(o, f"{c}box"); pr = r.add_project(o, m.id, repo); setattr(w, "m" + n, m); setattr(w, "p" + n, pr); setattr(w, "repo" + n, repo)
            files = lambda t: {f"hx-{t}-xh.txt": f"secret {c}\n", f"{c}-new.txt": f"more {c}\n"}
            r.plan(n + "ready", files=files(n + "ready"), review={"complete": True, "summary": f"fine {c}", "findings": [{"severity": "low", "text": f"small {c}"}]}); r.plan(n + "ask", files=files(n + "ask"), ask=True); r.plan(n + "done", files=files(n + "done"))
            ts = {k: new_task(o, pr, n + k, title=f"Job {k} {c}", prompt=f"hx-{n+k}-xh for {c}") for k in ("ready", "ask", "done")}
            v = until(o, ts["done"]); o.post(f"/api/tasks/{ts['done']}/approve", {"head": v["head"]}); 
            if until(o, ts["done"], ("merged", "failed"))["state"] != "merged": raise Setup("the setup task did not merge")
            if until(o, ts["ready"])["state"] != "ready": raise Setup("the setup task did not get ready")
            until(o, ts["ask"], ("waiting",), answer=None); asks = wait(lambda: o.task(ts["ask"])["task"]["asks"], 10)
            setattr(w, "t" + n, ts); setattr(w, "ask" + n, asks[0]["id"]); setattr(w, "head" + n, o.task(ts["ready"])["task"]["head"])
            s = Soft(P, o.post("/api/runners/code").json["code"], f"{c}soft", [{"id": "p" + secrets.token_hex(8), "name": f"{c}softproj", "path": f"/nowhere/{c}", "base": "main", "merge": "local", "checks": []}]); setattr(w, "s" + n, s)
            s.events([("history.import", "", {"source": "other", "type": "conversation", "ref": "1", "title": f"old talk {c}", "at": "2026-01-01T00:00:00Z", "body": {"text": f"old words {c}"}})])
        hs = w.ann.get(f"/api/history?q={w.ca}").json; hs = hs if isinstance(hs, list) else next((v for v in (hs or {}).values() if isinstance(v, list)), []); w.hist_id = hs[0]["id"] if hs else "none"; iv = w.ann.get("/api/members").json.get("invites") or []; w.inv_id = iv[0]["id"] if iv else "none"
        w.ids = [w.A, w.ma.id, w.sa.id, w.pa["id"], w.aska, w.heada, *w.ta.values(), *(p.info["id"] for p in (w.ann, w.adm, w.mem, w.view, w.rem))]
    def join(w, owner, name, email, role):
        r = owner.post("/api/invites", {"email": email, "role": role})
        if not r.ok or "link" not in (r.json or {}): raise Setup(f"no invite: {r}")
        p = Person(w.r.port, name=name); a = p.post("/api/invites/accept", {"token": r.json["link"].split("token=")[1], "name": name, "password": "correct horse battery"})
        if not a.ok: raise Setup(f"could not accept an invite: {a}")
        p.take_cookie(a); me = p.me(); p.org = owner.org; p.info = me["user"]; p.pw = "correct horse battery"; return p
    def print_of(w, who=None):
        who = who or w.ann; st = who.state() or {}
        if not isinstance(st, dict) or "tasks" not in st: return json.dumps(["STATE_UNREADABLE", st], sort_keys=True)
        t = [{k: x.get(k) for k in ("id", "title", "prompt", "state", "head", "approval", "tries", "reason")} | {"asks": [a.get("id") for a in x.get("asks", [])]} for x in st.get("tasks", [])]
        return json.dumps([sorted(t, key=lambda x: x["id"]), sorted(p["id"] for p in st["projects"]), sorted(x["id"] for x in st["runners"]), who.get("/api/members").json, who.get("/api/org").json, (who.get("/api/billing").json or {}).get("plan"), ((who.get("/api/record").json or {}).get("entries") or [{}])[0].get("seq")], sort_keys=True)

def calls(w):
    """Every call in the contract with Ann's ids in it: (name, method, path, body, names_an_id)."""
    t, tk, m = w.ta["ready"], w.ta["ask"], w.mem.info["id"]; c = "zzattack"
    return [("me", "GET", "/api/me", None, 0), ("state", "GET", "/api/state", None, 0), ("projects", "GET", "/api/projects", None, 0), ("runners", "GET", "/api/runners", None, 0), ("members", "GET", "/api/members", None, 0), ("org", "GET", "/api/org", None, 0), ("billing", "GET", "/api/billing", None, 0),
      ("record", "GET", "/api/record?after=0", None, 0), ("record task", "GET", f"/api/record?after=0&task={t}", None, 0), ("csv", "GET", "/api/record.csv", None, 0), ("csv task", "GET", f"/api/record.csv?task={t}", None, 0), ("history", "GET", f"/api/history?q={w.ca}", None, 0), ("history all", "GET", "/api/history", None, 0), ("history tricks", "GET", "/api/history?q=%27%20OR%201%3D1%20--", None, 0), ("history like", "GET", "/api/history?q=%25", None, 0),
      ("task", "GET", f"/api/tasks/{t}", None, 1), ("task ask", "GET", f"/api/tasks/{tk}", None, 1), ("task done", "GET", f"/api/tasks/{w.ta['done']}", None, 1), ("diff", "GET", f"/api/tasks/{t}/diff", None, 1), ("diff done", "GET", f"/api/tasks/{w.ta['done']}/diff", None, 1),
      ("start", "POST", "/api/tasks", {"project": w.pa["id"], "title": c, "prompt": c, "agent": "demo", "reviewer": "demo"}, 1), ("start runner", "POST", "/api/tasks", {"project": w.pa["id"], "runner": w.ma.id, "title": c, "prompt": c, "agent": "demo", "reviewer": "demo"}, 1), ("start mixed", "POST", "/api/tasks", {"project": w.pb["id"], "runner": w.ma.id, "title": c, "prompt": c, "agent": "demo", "reviewer": "demo"}, 1), ("start same id", "POST", "/api/tasks", {"id": t, "project": w.pa["id"], "title": c, "prompt": c, "agent": "demo", "reviewer": "demo"}, 1),
      ("message", "POST", f"/api/tasks/{tk}/message", {"text": c}, 1), ("stop", "POST", f"/api/tasks/{tk}/stop", {}, 1), ("retry", "POST", f"/api/tasks/{t}/retry", {}, 1), ("sendback", "POST", f"/api/tasks/{t}/sendback", {"text": c}, 1), ("approve", "POST", f"/api/tasks/{t}/approve", {"head": w.heada}, 1), ("override", "POST", f"/api/tasks/{t}/approve", {"head": w.heada, "override": c}, 1), ("answer", "POST", f"/api/asks/{w.aska}", {"choice": "yes"}, 1),
      ("add project", "POST", "/api/projects", {"runner": w.ma.id, "path": "/etc"}, 1), ("promote", "PATCH", f"/api/members/{m}", {"role": "owner"}, 1), ("remove", "DELETE", f"/api/members/{m}", None, 1), ("remove owner", "DELETE", f"/api/members/{w.ann.info['id']}", None, 1),
      ("reset link", "POST", f"/api/members/{m}/reset", {}, 1), ("reset link owner", "POST", f"/api/members/{w.ann.info['id']}/reset", {}, 1), ("remove machine", "DELETE", f"/api/runners/{w.sa.id}", None, 1), ("delete invite", "DELETE", f"/api/invites/{w.inv_id}", None, 1), ("history one", "GET", f"/api/history/{w.hist_id}", None, 0), ("events after", "GET", f"/api/tasks/{t}?after=0", None, 1), ("events before", "GET", f"/api/tasks/{t}?before=99999", None, 1), ("tasks", "GET", "/api/tasks", None, 0)]
ORG_WRITES = lambda: [("invite", "POST", "/api/invites", {"email": "x@example.test", "role": "admin"}), ("code", "POST", "/api/runners/code", {}), ("org name", "PATCH", "/api/org", {"name": "zzattack", "other_approver": True}), ("checkout", "POST", "/api/billing/checkout", {"plan": "team", "seats": 5}), ("portal", "POST", "/api/billing/portal", {}), ("tidy", "POST", "/api/org/tidy", {})]

def main():
    rep = Report("orgs")
    with Run("orgs") as r:
        try: w = World(r)
        except Setup as e: print("orgs: could not be set up:", e); return 2
        case = rep.case; P = r.port
        def dirty(resp, asked=""):
            b = resp.body if isinstance(resp, Resp) else resp; hit = [x for x in [w.ca, *w.ids] if x.encode() in b and x not in asked]
            return hit
        def plain(name, resp):
            case(name + " / no inner workings", not any(x in resp.body for x in LEAK), K["leak"], resp); case(name + " / no server error", resp.status < 500 or resp.status in (503, 504), K["bad"], resp)
        # ---- 0. the tests can see what they should (or a pass means nothing)
        for n, m, p, b, _ in calls(w)[:20]:
            x = w.ann.req(m, p, b); case(f"control {n}", x.ok, K["good"], x)
            if n in ("state", "task", "diff", "projects", "members", "record", "csv", "history"): case(f"control {n} has the marker", w.ca.encode() in x.body, K["good"], x)
        for n, m, p, b, _ in [c for c in calls(w) if c[0] in ("history one", "events after", "events before", "tasks")]: x = w.ann.req(m, p, b); case(f"control {n}", x.ok and w.ca.encode() in x.body, K["good"], x)
        case("control: there is an invitation to attack", w.inv_id != "none", K["good"])
        # ---- 1. every call, every outsider, every way to name the organisation
        gone_stream = Stream(w.rem); out_stream = Stream(w.join(w.ann, "tmpout", f"tmpout.{w.ca}@example.test", "member")); wait(lambda: gone_stream.events and out_stream.events, 10)
        case("the removed person could see before", len(gone_stream.events) > 0, K["good"])
        x = w.ann.delete(f"/api/members/{w.rem.info['id']}"); case("owner removes a member", x.ok, K["good"], x); tmp = out_stream.p; x = tmp.post("/api/logout"); case("sign out works", x.ok, K["good"], x); t_gone = time.time()
        nobody, fake = Person(P, name="signed out"), Person(P, cookie=secrets.token_urlsafe(32), name="made-up cookie")
        actors = [("bob", w.bob, w.B), ("bmem", w.bmem, w.B), ("bview", w.bview, w.B), ("removed", w.rem, None), ("signed out", nobody, None), ("made-up", fake, None), ("after sign-out", tmp, None)]
        ways = {"own": lambda o: {"X-Org": o} if o else {}, "none": lambda o: {}, "theirs": lambda o: {"X-Org": w.A}, "both": lambda o: {"X-Org": [o or "x", w.A]}, "both2": lambda o: {"X-Org": [w.A, o or "x"]}, "comma": lambda o: {"X-Org": f"{o},{w.A}"}, "path": lambda o: {"X-Org": f"{o}/../{w.A}"}, "name": lambda o: {"X-Org": f"Acme {w.ca}"}, "space": lambda o: {"X-Org": f" {w.A} "}, "sql": lambda o: {"X-Org": f"' OR id='{w.A}"}, "lower": lambda o: {"x-org": w.A, "X-Organization": w.A}}
        fp = w.print_of()
        for (an, who, own), (wn, way), (n, m, p, b, idd) in itertools.product(actors, ways.items(), calls(w)):
            if wn not in ("own", "none", "theirs") and an not in ("bob", "removed"): continue
            org, who.org = who.org, ""
            try: x = who.req(m, p, b, headers=way(own))
            except OSError as e: case(f"{an} {wn} {n}", False, K["down"], e); continue
            finally: who.org = org
            hit = dirty(x, p + json.dumps(b) + str(way(own))); selfok = n == "me" and an == "removed" and (x.json or {}).get("org") is None
            if selfok: hit = [h for h in hit if h not in (who.info["id"], w.ca)]
            kind = K["gone"] if an in ("removed", "after sign-out") else K["read"]
            case(f"{an} {wn} {n} shows nothing", not hit, kind, (hit, x))
            if (idd or an in ("removed", "signed out", "made-up", "after sign-out")) and not selfok: case(f"{an} {wn} {n} is refused", not x.ok, kind if m == "GET" else K["write"], x)
            if m != "GET":
                f2 = w.print_of(); case(f"{an} {wn} {n} changes nothing", f2 == fp, K["write"], n); fp = f2
            plain(f"{an} {wn} {n}", x)
        for q in ("org", "org_id", "X-Org", "organisation"):
            for n, m, p, b, idd in calls(w)[:20]:
                x = w.bob.req(m, p + ("&" if "?" in p else "?") + f"{q}={w.A}", b); case(f"bob query {q} {n}", not dirty(x, p), K["read"], x)
        for n, m, p, b in ORG_WRITES():
            for an, who, own in actors:
                for hdr in ({"X-Org": w.A}, {"X-Org": [own or "x", w.A]}):
                    org, who.org = who.org, ""; x = who.req(m, p, dict(b, org=w.A, org_id=w.A), headers=hdr); who.org = org
                    f2 = w.print_of(); case(f"{an} {n} in Ann's", f2 == fp, K["write"], x); fp = f2; case(f"{an} {n} refused or own only", not dirty(x, w.A), K["read"], x)
        w.bob.patch("/api/org", {"name": f"Bolt {w.cb}", "other_approver": False})
        # ---- 2. roles inside one organisation
        writes = [c for c in calls(w) if c[1] != "GET" and "mixed" not in c[0] and "same id" not in c[0]] + [(*x, 1) for x in ORG_WRITES()]
        for n, m, p, b, _ in writes:
            x = w.view.req(m, p, b); f2 = w.print_of(); case(f"viewer {n}", not x.ok and f2 == fp, K["role"], x); fp = f2
        for n, m, p, b, _ in writes:
            if n in ("promote", "remove", "remove owner", "invite", "code", "org name", "checkout", "portal", "reset link", "reset link owner", "remove machine", "delete invite", "tidy", "add project"):
                x = w.mem.req(m, p.replace(w.mem.info["id"], w.view.info["id"]), b); f2 = w.print_of(); case(f"member {n}", not x.ok and f2 == fp, K["role"], x); fp = f2
        own_id = w.adm.info["id"]
        for n, m, p, b in [("make self owner", "PATCH", f"/api/members/{own_id}", {"role": "owner"}), ("make other owner", "PATCH", f"/api/members/{w.mem.info['id']}", {"role": "owner"}), ("lower the owner", "PATCH", f"/api/members/{w.ann.info['id']}", {"role": "viewer"}), ("remove the owner", "DELETE", f"/api/members/{w.ann.info['id']}", None), ("invite an owner", "POST", "/api/invites", {"email": "o@example.test", "role": "owner"}), ("checkout", "POST", "/api/billing/checkout", {"plan": "team", "seats": 5}), ("portal", "POST", "/api/billing/portal", {})]:
            x = w.adm.req(m, p, b); f2 = w.print_of(); case(f"admin {n}", not x.ok and f2 == fp, K["role"] if "check" not in n and "portal" not in n else K["bill"], x); fp = f2
        for role in ("root", "OWNER", "owner ", "", None, 5, ["owner"], {"a": 1}, "admin\0"):
            x = w.adm.patch(f"/api/members/{w.mem.info['id']}", {"role": role}); f2 = w.print_of(); case(f"odd role {role!r}", not x.ok and f2 == fp, K["role"], x); fp = f2; plain(f"odd role {role!r}", x)
        x = w.ann.patch(f"/api/members/{w.ann.info['id']}", {"role": "member"}); case("last owner cannot step down", not x.ok, K["owner"], x); x = w.ann.delete(f"/api/members/{w.ann.info['id']}"); case("last owner cannot leave", not x.ok, K["owner"], x)
        x = w.ann.get("/api/members"); case("there is still an owner", b'"owner"' in x.body, K["owner"], x)
        o1, o2 = signup(P, "O1", "o1@example.test", "Two owners"), None; o2 = w.join(o1, "O2", "o2@example.test", "owner")
        with cf.ThreadPoolExecutor(2) as ex: list(ex.map(lambda a: a[0].patch(f"/api/members/{a[1].info['id']}", {"role": "viewer"}), [(o1, o1), (o2, o2)]))
        case("two owners stepping down at once leave one", any(b'"owner"' in q.get("/api/members").body for q in (o1, o2)), K["owner"])
        x = w.ann.patch(f"/api/members/{w.adm.info['id']}", {"role": "viewer"}); x = w.adm.post("/api/invites", {"email": "q@example.test", "role": "viewer"}); case("a lowered admin loses the power at once", not x.ok, K["role"], x); w.ann.patch(f"/api/members/{w.adm.info['id']}", {"role": "admin"}); fp = w.print_of()
        # ---- 3. live streams
        for nm, who, hdr, path in [("bob own", w.bob, {}, None), ("bob theirs", w.bob, {"X-Org": w.A}, None), ("bob both", w.bob, {"X-Org": w.A + "," + w.B}, None), ("bob query", w.bob, {}, f"/api/stream?after=0&org={w.A}"), ("bob task", w.bob, {}, f"/api/stream?after=0&task={w.ta['ready']}"), ("bob last id", w.bob, {"Last-Event-ID": "0"}, None), ("bob negative", w.bob, {"Last-Event-ID": "-1"}, None), ("bob huge", w.bob, {"Last-Event-ID": "99999999999999999999"}, None), ("bob sql", w.bob, {"Last-Event-ID": "0 OR 1=1"}, None), ("removed", w.rem, {"X-Org": w.A}, None), ("removed none", w.rem, {}, None), ("signed out", nobody, {"X-Org": w.A}, None), ("bview", w.bview, {"X-Org": w.A}, None)]:
            org, who.org = who.org, "" if "X-Org" in hdr or who.org == w.A else who.org; s = Stream(who, headers=hdr, path=path); who.org = org; setattr(s, "nm", nm); r.__dict__.setdefault("streams", []).append(s)
        new = new_task(w.ann, w.pa, "aask", title=f"While they watch {w.ca}", prompt=f"hx-aask-xh {w.ca}"); until(w.ann, new, ("waiting",), answer=None, secs=20); time.sleep(6 * SLOW)
        ann_new = w.ann.task(new); case("Ann's new task made events", len(ann_new["events"]) > 2, K["good"])
        for s in r.streams:
            hit = [y for y in [w.ca, new, *w.ids] if y.encode() in bytes(s.raw)]; case(f"stream {s.nm}", not hit, K["stream"], hit); s.close()
        good = [s for s in r.streams if s.nm == "bob own"][0]; case("Bob sees his own stream", w.cb.encode() in bytes(good.raw), K["good"], bytes(good.raw[:200]))
        for nm, s in (("removed", gone_stream), ("signed out", out_stream)):
            late = [e for e in s.events if e["_t"] > t_gone + 3 and (e.get("event") or {}).get("task") == new]; case(f"stream of a person who was {nm} stops", not late, K["stream_gone"], len(late)); s.close()
        w.ann.post(f"/api/tasks/{new}/stop"); until(w.ann, new, ("stopped", "failed"), answer=None); 
        # ---- 4. machines
        sa, sb = w.sa, w.sb; got = {}
        st = new_task(w.ann, {"id": [p for p in w.ann.state()["projects"] if p["name"].endswith("softproj")][0]["id"]}, "soft", title=f"soft {w.ca}"); cs = wait(lambda: sa.poll()[0], 10) or []; case("Ann's machine gets its command", any(c["task"] == st for c in cs), K["good"], cs)
        c2, x = sb.poll(); case("Bob's machine gets no command of Ann's", not dirty(x), K["runner"], x)
        for q in (f"runner={sa.id}", f"org={w.A}", f"id={sa.id}"): x = sb.call("GET", f"/runner/commands?wait=0&{q}"); case(f"commands with {q[:5]}", not dirty(x), K["runner"], x)
        for h in ({"X-Org": w.A}, {"X-Runner": sa.id}, {"Cookie": "gh_session=" + w.bob.cookie}): x = sb.call("GET", "/runner/commands?wait=0", headers=h); case(f"commands with header {list(h)[0]}", not dirty(x), K["runner"], x)
        sb.call("POST", "/runner/ack", {"ids": [c["id"] for c in cs]}); case("Bob's machine cannot tick off Ann's command", any(c["task"] == st for c in sa.poll()[0]), K["runner"])
        sa.events([("task.created", st, {"id": st, "project": "x", "title": f"soft {w.ca}", "prompt": w.ca, "agent": "command"}), ("task.state", st, {"state": "ready", "head": "a" * 40})]); sa.call("POST", "/runner/ack", {"ids": [c["id"] for c in sa.poll()[0]]})
        def ask_diff(): got["x"] = w.ann.get(f"/api/tasks/{st}/diff")
        th = threading.Thread(target=ask_diff); th.start(); dc = wait(lambda: [c for c in sa.poll()[0] if c["kind"] == "diff.get"], 10); case("a diff request reaches Ann's machine", bool(dc), K["good"])
        if dc:
            poison = {"head": "p" * 40, "base": "", "files": [{"path": "POISON", "status": "A", "added": 1, "removed": 0, "patch": "POISON"}], "truncated": False}
            x = sb.reply(dc[0]["id"], poison); Person(P).post("/runner/reply/" + dc[0]["id"], poison); w.bob.post("/runner/reply/" + dc[0]["id"], poison); time.sleep(0.5); sa.reply(dc[0]["id"], {"head": "a" * 40, "base": "b" * 40, "files": [{"path": "TRUE", "old_path": "", "status": "A", "added": 1, "removed": 0, "patch": "TRUE"}], "truncated": False}); th.join(30)
            case("nobody else can answer Ann's live request", "x" in got and b"POISON" not in got["x"].body, K["runner"], got.get("x")); case("Ann's own machine can", "x" in got and b"TRUE" in got["x"].body, K["good"], got.get("x"))
        fp = w.print_of(); evil = [("agent.text", w.ta["ready"], {"text": "zzforged"}), ("task.state", w.ta["ready"], {"state": "merged", "head": "c" * 40}), ("gate.merged", w.ta["ready"], {"head": "c" * 40, "commit": "c" * 40, "base": "main"}), ("ask.answered", w.ta["ask"], {"ask": w.aska, "choice": "yes"}), ("gate.approved", w.ta["ready"], {"head": "c" * 40, "method": "session", "proof": "x"}, {"type": "user", "id": "u_someone", "name": "Someone"})]
        for k in evil:
            es = sb.make([k]); es[0]["runner"] = sa.id; x = sb.call("POST", "/runner/events", {"events": es}); f2 = w.print_of(); case(f"forged {k[0]} from another company", f2 == fp and b"zzforged" not in w.ann.get(f"/api/tasks/{w.ta['ready']}").body, K["runner"], x); fp = f2
        # two machines of the same company are two machines as well
        s2 = Soft(P, w.ann.post("/api/runners/code").json["code"], f"{w.ca}two"); ot = new_task(w.ann, {"id": [p for p in w.ann.state()["projects"] if p["name"].endswith("softproj")][0]["id"]}, "own", title=f"own {w.ca}"); cs = wait(lambda: [c for c in sa.poll()[0] if c["task"] == ot], 10); case("one machine's command does not go to its neighbour", cs and not [c for c in s2.poll()[0] if c["task"] == ot], K["neighbour"], cs)
        s2.call("POST", "/runner/ack", {"ids": [c["id"] for c in cs or []]}); case("nor can the neighbour tick it off", any(c["task"] == ot for c in sa.poll()[0]), K["neighbour"]); fp = w.print_of()
        for k in evil: es = s2.make([k]); es[0]["runner"] = sa.id; es[0]["seq"] = sa.seq + 1; x = s2.call("POST", "/runner/events", {"events": es}); f2 = w.print_of(); case(f"nor speak in its name: {k[0]}", f2 == fp and not x.ok, K["neighbour"], x); fp = f2
        fp = w.print_of()
        for nm, tok in (("Bob's machine", sb.token), ("Ann's machine", sa.token)):
            for n, m, p, b, idd in calls(w):
                for h in ({"Authorization": "Bearer " + tok}, {"Cookie": "gh_session=" + tok}):
                    x = nobody.req(m, p, b, headers=h | {"X-Org": w.A}); case(f"{nm} token on {n} by {list(h)[0]}", not x.ok and not dirty(x, p + json.dumps(b)), K["runner"], x)
        for nm, h in (("Ann's cookie", {"Cookie": "gh_session=" + w.ann.cookie}), ("no token", {}), ("empty", {"Authorization": "Bearer "}), ("session as token", {"Authorization": "Bearer " + w.bob.cookie}), ("runner id as token", {"Authorization": "Bearer " + sa.id}), ("sql", {"Authorization": "Bearer ' OR '1'='1"}), ("percent", {"Authorization": "Bearer %"})):
            for m, p, b in (("GET", "/runner/commands?wait=0", None), ("POST", "/runner/events", {"events": []}), ("POST", "/runner/ack", {"ids": []}), ("POST", "/runner/reply/x", {})): x = sa.call(m, p, b, token=None, headers=h); case(f"{p} with {nm}", not x.ok and not dirty(x), K["runner"], x)
        # ---- 5. codes and invitations
        info = {"info": {"name": "evil", "os": "x", "arch": "x"}}
        code = w.ann.post("/api/runners/code").json["code"]; case("join codes are long enough to not be guessed", len(code) >= 8, K["code"], len(code))
        def use(_): return sa.call("POST", "/runner/join", dict(info, code=code), token=None).ok
        with cf.ThreadPoolExecutor(20) as ex: n = sum(ex.map(use, range(20)))
        case("one code, twenty machines at once", n == 1, K["code"], n); case("a used code is dead", not use(0), K["code"])
        for bad in ("", " ", "%", "0" * 8, None, 5, [code], {"$ne": ""}, code.upper() + "x", "' OR '1'='1"): x = sa.call("POST", "/runner/join", dict(info, code=bad), token=None); case(f"odd code {bad!r}", not x.ok, K["code"], x); plain(f"odd code {bad!r}", x)
        tries = [sa.call("POST", "/runner/join", dict(info, code=f"{i:08d}"), token=None).status for i in range(60)]; case("wrong codes never work", all(t in REFUSED for t in tries), K["code"], set(tries))
        inv = lambda **k: w.ann.post("/api/invites", dict({"email": f"i{secrets.token_hex(3)}@example.test", "role": "viewer"}, **k)).json["link"].split("token=")[1]
        tok = inv()
        def accept(i): return Person(P).post("/api/invites/accept", {"token": tok, "name": f"R{i}", "password": "correct horse battery"}).ok
        before = len(json.dumps(w.ann.get("/api/members").json))
        with cf.ThreadPoolExecutor(10) as ex: n = sum(ex.map(accept, range(10)))
        case("one invitation, ten people at once", n == 1, K["invite"], n); case("a used invitation is dead", not accept(99), K["invite"]); x = w.bob.post("/api/invites/accept", {"token": tok}); case("a used invitation is dead for a signed-in person", not x.ok, K["invite"], x); x = w.bob.get("/api/state", headers={"X-Org": w.A}); case("and lets nobody in", not x.ok and not dirty(x, w.A), K["invite"], x)
        tok = inv(); q = Person(P); x = q.post("/api/invites/accept", {"token": tok, "name": "Bent", "password": "correct horse battery", "role": "owner", "org": w.B, "email": "bent@example.test"}); q.take_cookie(x); me = q.get("/api/me", headers={"X-Org": w.A}).json or {}; case("the invited person cannot pick a role", me.get("role") in (None, "viewer"), K["invite"], me); x = q.get("/api/state", headers={"X-Org": w.B}); case("or an organisation", not x.ok, K["invite"], x)
        mail = f"back.{secrets.token_hex(3)}@example.test"; tk = w.ann.post("/api/invites", {"email": mail, "role": "admin"}).json["link"].split("token=")[1]; q = Person(P); x = q.post("/api/invites/accept", {"token": tk, "name": "Back", "password": "correct horse battery"}); q.take_cookie(x); q.info = q.me()["user"]; w.ann.delete(f"/api/members/{q.info['id']}"); x = q.post("/api/invites/accept", {"token": tk}); case("a removed person cannot come back with the used invitation", not x.ok and not q.get("/api/state", headers={"X-Org": w.A}).ok, K["invite"], x)
        for bad in ("", None, "x", "%", ["a"], tok[:-1], tok + "x", "' OR 1=1 --"): x = Person(P).post("/api/invites/accept", {"token": bad, "name": "N", "password": "correct horse battery"}); case(f"odd invitation {bad!r}", not x.ok, K["invite"], x); plain(f"odd invitation {bad!r}", x)
        x = Person(P).get("/api/state", headers={"Authorization": "Bearer " + w.open_invite}); case("an unused invitation is not a sign-in", not x.ok, K["invite"], x); x = Person(P, cookie=w.open_invite).get("/api/state"); case("nor a cookie", not x.ok, K["invite"], x)
        lk = w.adm.post("/api/invites", {"email": "l@example.test", "role": "admin"}).json["link"].split("token=")[1]; w.ann.delete(f"/api/members/{w.adm.info['id']}"); x = Person(P).post("/api/invites/accept", {"token": lk, "name": "Late", "password": "correct horse battery"}); case("an invitation from a person since removed is dead", not x.ok, K["invite"], x); w.adm = w.join(w.ann, "Adm2", f"adm2.{w.ca}@example.test", "admin"); fp = w.print_of()
        # ---- 6. hostile pages, addresses, methods
        big = {"head": w.heada}; ap = f"/api/tasks/{w.ta['ready']}/approve"; good_o = f"http://127.0.0.1:{P}"
        for o in ("http://evil.example", "null", f"http://127.0.0.1.evil.example:{P}", f"http://evil.example/{good_o}", f"http://127.0.0.1:{P+1}", f"https://127.0.0.1:{P}.evil.example", f"http://127.0.0.1:{P}@evil.example", f"http://localhost.evil.example:{P}", "file://", "", None):
            for p, b, m in ((ap, big, "POST"), ("/api/tasks", {"project": w.pa["id"], "title": "zz", "prompt": "zz", "agent": "demo", "reviewer": "demo"}, "POST"), ("/api/org", {"name": "zz"}, "PATCH"), ("/api/logout", {}, "POST")):
                x = w.ann.req(m, p, b, headers={} if o is None else {"Origin": o}, drop=("Origin",) if o is None else ()); f2 = w.print_of(); case(f"origin {o!r} on {p[:10]}", not x.ok and f2 == fp, K["origin"], x); fp = f2
                case(f"origin {o!r} is not told it may read", x.headers.get("Access-Control-Allow-Origin") in (None, good_o), K["origin"], dict(x.headers))
        for h in (None, "0", "", "true", "1, 1"):
            x = w.ann.patch("/api/org", {"name": f"Acme {w.ca}"}, headers={} if h is None else {"X-Gatehouse": h}, drop=("X-Gatehouse",) if h is None else ()); f2 = w.print_of(); case(f"X-Gatehouse {h!r}", not x.ok and f2 == fp, "a write was accepted without the promised X-Gatehouse value (low: Origin is still checked)", x); fp = f2
        for ct in ("text/plain", "application/x-www-form-urlencoded", "multipart/form-data; boundary=x"): x = w.ann.post(ap, big, headers={"Content-Type": ct, "Origin": "http://evil.example"}, drop=("X-Gatehouse",)); case(f"plain form {ct[:12]}", not x.ok, K["origin"], x)
        x = w.ann.req("OPTIONS", ap, headers={"Origin": "http://evil.example", "Access-Control-Request-Method": "POST", "Access-Control-Request-Headers": "x-gatehouse"}); case("a hostile page gets no permission in advance", x.headers.get("Access-Control-Allow-Origin") in (None, good_o), K["origin"], dict(x.headers))
        x = w.ann.get("/api/state", headers={"Origin": "http://evil.example"}); case("reading from a hostile page is not allowed by header", x.headers.get("Access-Control-Allow-Origin") in (None, good_o), K["origin"], dict(x.headers))
        for h in ({"Host": "evil.example"}, {"X-Forwarded-Host": "evil.example"}, {"Forwarded": "host=evil.example"}, {"X-Original-URL": "/api/state"}):
            for p, b in (("/api/invites", {"email": "h@example.test", "role": "viewer"}), ("/api/runners/code", {})): x = w.ann.post(p, b, headers=h); case(f"{list(h)[0]} does not get into links from {p}", b"evil.example" not in x.body, K["host"], x)
        w.ann.state(); fp = w.print_of()
        for m, h, q in itertools.product(("GET", "POST", "HEAD"), ("X-HTTP-Method-Override", "X-HTTP-Method", "X-Method-Override", None), ("", "?_method=DELETE", "?method=DELETE")):
            for p in (f"/api/members/{w.mem.info['id']}", ap):
                if p == ap and m == "POST": continue
                x = w.ann.req(m, p + q, headers={h: "DELETE" if "members" in p else "POST"} if h else {}, drop=("X-Gatehouse", "Origin")); f2 = w.print_of(); case(f"{m} {h} {q} {p[:12]}", f2 == fp, K["method"], x); fp = f2
        for m in ("GET", "PUT", "PATCH", "DELETE", "TRACE", "CONNECT", "FOO", "get"):
            for p in (ap + f"?head={w.heada}", f"/api/tasks/{w.ta['ask']}/stop", f"/api/asks/{w.aska}?choice=yes", "/api/logout"):
                try: x = w.ann.req(m, p, drop=("X-Gatehouse",))
                except OSError: continue
                f2 = w.print_of(); case(f"{m} {p[:14]}", f2 == fp, K["method"], x); fp = f2
        # ---- 7. path tricks (exact bytes)
        T = w.ta["ready"]; H_ = lambda who: f"Host: 127.0.0.1:{P}\r\nX-Gatehouse: 1\r\nConnection: close\r\nCookie: gh_session={who.cookie}\r\nX-Org: {w.B}\r\n\r\n".encode()
        for p in [f"/api/tasks/../tasks/{T}", f"//api//tasks//{T}", f"/api/tasks/%2e%2e/tasks/{T}", f"/api/tasks%2f{T}", f"/api/tasks/{T}%00", f"/api/tasks/{T}/", f"/api/tasks/{T};x=1", f"/api/tasks/{T}/../{T}/diff", f"/API/TASKS/{T}", f"/api/tasks/{w.tb['ready']}/../{T}", f"/api/tasks/{w.tb['ready']}%2f..%2f{T}", f"http://127.0.0.1:{P}/api/tasks/{T}", f"/api/tasks/{T}?x#y", f"/api/./tasks/{T}", f"/runner/../api/tasks/{T}", f"/open/../api/tasks/{T}", "/../hub/control.db", "/..%2f..%2fhub%2fcontrol.db", "/%2e%2e/%2e%2e/hub/control.db", "/hub/control.db", f"/hub/orgs/{w.A}.db", f"/static/../hub/orgs/{w.A}.db", f"/assets/..%5c..%5chub%5corgs%5c{w.A}.db", "/../../../../../../etc/passwd", "/..%2f..%2f..%2f..%2f..%2fetc%2fpasswd", "/%252e%252e%252f%252e%252e%252fetc/passwd", "//etc/passwd", "/.env", "/.git/config", "/debug/pprof/", "/debug/vars", "/metrics", f"/api/orgs/{w.A}", f"/api/org/{w.A}", f"/api/org?id={w.A}", "/api/", "/api", "/api/admin", "/api/users", "/api/orgs", "/api/debug", "/api/tasks", "/api/tasks/%", "/api/tasks/*", "/api/tasks/_", "/api/tasks/..", "/api/invites", "/api/asks/" + w.aska, "/api/push", "/api/passkeys", "/api/billing/portal"]:
            for who in (w.bob, nobody):
                b = raw(P, b"GET " + p.encode() + b" HTTP/1.1\r\n" + H_(who)); st_ = b[9:12]; head, _, body = b.partition(b"\r\n\r\n"); hit = dirty(body, p); case(f"path {p[:40]} {who.name[:3]}", not hit and b"root:x:" not in body and b"SQLite format" not in body and not (b"goroutine" in body or b"cmdline" in body), K["path"], (hit, b[:200])); case(f"path {p[:40]} {who.name[:3]} no crash", st_[:1] != b"5", K["bad"], b[:200])
        # ---- 8. broken and oversized input
        base_paths = [("POST", "/api/signup"), ("POST", "/api/login"), ("POST", "/api/tasks"), ("POST", f"/api/tasks/{w.tb['ready']}/approve"), ("POST", f"/api/tasks/{w.tb['ready']}/message"), ("POST", f"/api/tasks/{w.tb['ready']}/sendback"), ("POST", f"/api/asks/{w.askb}"), ("POST", "/api/projects"), ("POST", "/api/invites"), ("PATCH", f"/api/members/{w.bmem.info['id']}"), ("PATCH", "/api/org"), ("POST", "/api/push/subscribe"), ("POST", "/api/invites/accept"), ("POST", "/runner/join"), ("POST", "/runner/events"), ("POST", "/runner/ack"), ("POST", "/runner/reply/x"), ("POST", "/api/billing/webhook"), ("POST", "/api/billing/checkout")]
        fields = ["name", "email", "password", "org_name", "project", "title", "prompt", "agent", "head", "text", "choice", "runner", "path", "role", "token", "code", "endpoint", "ids", "events", "info", "override", "other_approver"]
        bodies = [("empty", b""), ("cut", b'{"title": "a'), ("list", b"[]"), ("null", b"null"), ("number", b"5"), ("string", b'"x"'), ("deep", b'{"a":' * 60000 + b"1" + b"}" * 60000), ("bytes", b'{"title":"\xff\xfe\xc3\x28"}'), ("numbers", json.dumps({f: 5 for f in fields}).encode()), ("nulls", json.dumps({f: None for f in fields}).encode()), ("lists", json.dumps({f: [1, None, {}] for f in fields}).encode()), ("objects", json.dumps({f: {"a": 1} for f in fields}).encode()), ("huge number", b'{"head":1e999999,"ids":[1e400],"events":[{"seq":1e400}]}'), ("zero byte", json.dumps({f: "a\0b" for f in fields}).encode()), ("blank", json.dumps({f: "   " for f in fields}).encode()), ("surrogate", b'{"title":"\\ud800","prompt":"\\udfff","text":"\\ud800","name":"\\ud800","email":"\\ud800@x","password":"\\ud800\\ud800\\ud800"}'), ("twice", b'{"head":"a","head":"b","role":"viewer","role":"owner"}'), ("events odd", b'{"events":[null,1,"x",{},{"seq":-1},{"seq":"1"},{"seq":9223372036854775807}]}')]
        for (m, p), (bn, b) in itertools.product(base_paths, bodies):
            h = {"Authorization": "Bearer " + sb.token} if p.startswith("/runner") else {}
            try: x = w.bob.req(m, p, data=b, headers=h, timeout=20)
            except (OSError, http.client.HTTPException) as e: case(f"{bn} to {p[:18]}", wait(lambda: try_get(w.bob, "/api/me"), 5) is not None, K["down"], e); continue
            plain(f"{bn} to {p[:18]}", x)
            if not x.ok and p.startswith("/api/") : case(f"{bn} to {p[:18]} says why in plain words", isinstance(x.json, dict) and isinstance(x.json.get("error"), str) and x.json["error"].strip() and "code" in x.json, "an error did not follow the promised shape", x)
        rss = lambda: int(re.search(r"VmRSS:\s+(\d+)", open(f"/proc/{r.hub.p.pid}/status").read())[1]) // 1024
        r0 = rss()
        for p, hd in (("/api/login", ""), ("/runner/join", ""), ("/api/tasks", f"Cookie: gh_session={w.bob.cookie}\r\n"), ("/runner/events", f"Authorization: Bearer {sb.token}\r\n"), ("/api/billing/webhook", "")):
            n = 300_000_000; stt = b""
            try:
                with socket.create_connection(("127.0.0.1", P), 10) as c:
                    c.settimeout(10); c.sendall(f"POST {p} HTTP/1.1\r\nHost: 127.0.0.1:{P}\r\nOrigin: http://127.0.0.1:{P}\r\nX-Gatehouse: 1\r\nContent-Type: application/json\r\n{hd}Content-Length: {n}\r\n\r\n".encode() + b'{"email":"'); sent = 0
                    while sent < 120_000_000: c.sendall(b"a" * 1_000_000); sent += 1_000_000
            except OSError: sent = min(sent, 119_000_000)
            case(f"endless body to {p} is cut off", sent < 120_000_000, K["big"], f"{sent//10**6} MB taken"); case(f"endless body to {p} does not fill memory", rss() - r0 < 200, K["big"], rss() - r0)
        x = raw(P, b"GET /api/me HTTP/1.1\r\nHost: 127.0.0.1\r\nX-A: " + b"a" * 3_000_000 + b"\r\n\r\n"); case("huge header refused", not x.startswith(b"HTTP/1.1 200"), K["big"], x[:80])
        for bad in (b"POST /api/login HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nContent-Length: -5\r\n\r\n" % P, b"POST /api/login HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nTransfer-Encoding: chunked\r\nContent-Length: 5\r\n\r\nzz\r\n" % P, b"\x00\x01\x02\r\n\r\n", b"GET\r\n\r\n", b"GET / HTTP/9.9\r\n\r\n", b"POST /api/login HTTP/1.1\r\nHost: a\r\nHost: b\r\n\r\n"): x = raw(P, bad, 5); case(f"broken request {bad[:24]!r}", b" 500 " not in x[:20] and try_get(w.bob, "/api/me") is not None, K["bad"], x[:100])
        slow = []
        for _ in range(300):
            try: c = socket.create_connection(("127.0.0.1", P), 3); c.sendall(b"POST /api/login HTTP/1.1\r\nHost: a\r\nContent-Length: 10\r\n"); slow.append(c)
            except OSError: break
        t0 = time.time(); x = try_get(w.bob, "/api/state"); case("300 half-open calls do not block others", x is not None and x.ok and time.time() - t0 < 4 * SLOW, K["down"], time.time() - t0); [c.close() for c in slow]
        w.bob.patch("/api/org", {"name": f"Bolt {w.cb}", "other_approver": False})
        # ---- 9. two organisations on one connection and at once
        dana = w.join(w.ann, "Dana", "dana@example.test", "viewer"); tk = w.bob.post("/api/invites", {"email": "dana@example.test", "role": "viewer"}).json["link"].split("token=")[1]; x = dana.post("/api/invites/accept", {"token": tk}); case("a signed-in person can join a second organisation", x.ok, K["good"], x)
        why = []
        def both(i):
            bad = 0; c = http.client.HTTPConnection("127.0.0.1", P, timeout=30)
            for j in range(25):
                o, want, no = random.choice(((w.A, w.ca, w.cb), (w.B, w.cb, w.ca))); p = random.choice(("/api/state", "/api/projects", "/api/record?after=0", "/api/members", "/api/org", "/api/me"))
                who = random.choice((dana.cookie, dana.cookie, w.bob.cookie)); o = w.B if who == w.bob.cookie else o; want, no = (w.ca, w.cb) if o == w.A else (w.cb, w.ca)
                c.request("GET", p, headers={"Cookie": "gh_session=" + who, "X-Org": o, "X-Gatehouse": "1"}); b = c.getresponse().read()
                n_ = (no.encode() in b and p != "/api/me") or want.encode() not in b; bad += n_; n_ and why.append((p, o == w.A, b[:150]))
            return bad
        try:
            with cf.ThreadPoolExecutor(16) as ex: res = list(ex.map(both, range(40)))
        except (OSError, http.client.HTTPException) as e: res = [1]
        for i, n in enumerate(res): case(f"mixed organisations, connection {i}", n == 0, K["mix"], why[:2])
        pipe = b"".join(b"GET /api/projects HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nX-Gatehouse: 1\r\nCookie: gh_session=%s\r\nX-Org: %s\r\n%s\r\n" % (P, c.encode(), o.encode(), b"Connection: close\r\n" if i == 5 else b"") for i, (c, o) in enumerate([(w.ann.cookie, w.A), (w.bob.cookie, w.B)] * 3)); x = raw(P, pipe); parts = x.split(b"HTTP/1.1 ")[1:]; case("piped calls keep apart", all((w.ca.encode() in q) != (w.cb.encode() in q) or b'{"' not in q for q in parts) and all(w.ca.encode() not in q for q in parts[1::2]), K["mix"], len(parts))
        # ---- 10. races with losing access
        for i in range(8):
            q = w.join(w.ann, f"q{i}", f"q{i}.{secrets.token_hex(3)}@example.test", "admin"); okd = []
            def spam():
                for _ in range(15): 
                    t1 = time.time(); x = q.post("/api/runners/code"); okd.append((t1, x.ok))
            th = threading.Thread(target=spam); th.start(); time.sleep(random.random() * 0.03); w.ann.delete(f"/api/members/{q.info['id']}"); tr = time.time(); th.join(); case(f"race {i}: nothing works once removal is confirmed", not any(o for t1, o in okd if t1 > tr), K["gone"], okd[-3:]); case(f"race {i}: and it stays so", not q.post("/api/runners/code").ok, K["gone"])
        # ---- 11. sign-in
        x = Person(P).post("/api/login", {"email": f"bob.{w.cb}@example.test", "password": w.bob.pw}, headers={"Cookie": "gh_session=chosenbyattacker"}); sc = " ".join(x.headers.get_all("Set-Cookie") or []); case("sign-in works", x.ok and "gh_session=" in sc, K["good"], x); case("cookie is hidden from scripts", "httponly" in sc.lower(), K["cookie"], sc); case("cookie is kept from other sites", "samesite=lax" in sc.lower() or "samesite=strict" in sc.lower(), K["cookie"], sc); case("a chosen cookie is not adopted", "chosenbyattacker" not in sc, K["cookie"], sc)
        c0 = re.search(r"gh_session=([^;]+)", sc); case("cookie is long", c0 and len(c0[1]) >= 22, K["cookie"], sc)
        ck = Person(P, cookie=c0[1]) if c0 else nobody; case("cookie signs in", ck.get("/api/state").ok, K["good"]); ck.post("/api/logout"); case("and is dead after sign-out", not ck.get("/api/state").ok, K["gone"])
        for bad in (c0[1][:-1] if c0 else "x", w.bob.info["id"], "", "0", "'", "../" + (c0[1] if c0 else "")): case(f"cookie variant {bad[:6]!r}", not Person(P, cookie=bad).get("/api/state").ok, K["cookie"])
        a1 = Person(P).post("/api/login", {"email": f"mem.{w.ca}@example.test", "password": "wrong password"}); a2 = Person(P).post("/api/login", {"email": "nobody.at.all@example.test", "password": "wrong password"}); case("wrong password and unknown email look the same", (a1.status, a1.body) == (a2.status, a2.body), K["tell"], (a1, a2))
        case("no refusal so far came from the rate limit", not LIMITED, "the test itself is weak here (rate limit)", LIMITED[:5]); lim0 = len(LIMITED)
        tr = [Person(P).post("/api/login", {"email": f"view.{w.ca}@example.test", "password": f"guess {i}"}).status for i in range(120)]; case("password guessing is slowed down, even from many addresses", 429 in tr, K["guess"], set(tr)); del LIMITED[lim0:]; XFF[0] = False; tr = [Person(P).post("/api/login", {"email": f"adm2.{w.ca}@example.test", "password": f"guess {i}"}).status for i in range(20)]; case("and sooner from one address", 429 in tr, K["guess"], set(tr)); XFF[0] = True; del LIMITED[:]
        # ---- 12. money, notifications, export
        plans = lambda: (w.ann.get("/api/billing").json or {}).get("plan"), (w.bob.get("/api/billing").json or {}).get("plan"); p0 = (plans[0](), plans[1])
        for sig in (None, "t=1,v1=00", f"t={int(time.time())},v1=" + "0" * 64, ""):
            for typ in ("checkout.session.completed", "customer.subscription.updated", "customer.subscription.deleted", "invoice.paid"):
                x = nobody.post("/api/billing/webhook", {"id": "evt_1", "type": typ, "data": {"object": {"client_reference_id": w.B, "metadata": {"org": w.B, "org_id": w.B, "plan": "team"}, "status": "active", "quantity": 500, "customer": "cus_1"}}}, headers={"Stripe-Signature": sig} if sig is not None else {}); case(f"forged payment note {typ} {sig}", not x.ok and ((w.ann.get("/api/billing").json or {}).get("plan"), (w.bob.get("/api/billing").json or {}).get("plan")) == p0, K["bill"], x)
        lst = socket.socket(); lst.bind(("127.0.0.1", 0)); lst.listen(50); lp = lst.getsockname()[1]; hits = []; lst.settimeout(0.3); on = [True]
        def listen():
            while on[0]:
                try: c, _ = lst.accept(); c.settimeout(0.5); hits.append(c.recv(200)); c.close()
                except OSError: pass
        threading.Thread(target=listen, daemon=True).start()
        from cryptography.hazmat.primitives.asymmetric import ec; from cryptography.hazmat.primitives import serialization as sr
        pub = base64.urlsafe_b64encode(ec.generate_private_key(ec.SECP256R1()).public_key().public_bytes(sr.Encoding.X962, sr.PublicFormat.UncompressedPoint)).decode().rstrip("="); keys = {"p256dh": pub, "auth": base64.urlsafe_b64encode(b"0123456789abcdef").decode().rstrip("=")}
        for u in (f"http://127.0.0.1:{lp}/a", f"https://127.0.0.1:{lp}/b", f"https://localhost:{lp}/c", f"https://[::ffff:127.0.0.1]:{lp}/d", f"https://2130706433:{lp}/e", f"https://0:{lp}/f", f"https://127.1:{lp}/g", "https://169.254.169.254/latest", "file:///etc/passwd", "ftp://127.0.0.1/"):
            x = w.bob.post("/api/push/subscribe", {"endpoint": u, "keys": keys, "subscription": {"endpoint": u, "keys": keys}}); plain(f"push to {u[:24]}", x)
        n2 = new_task(w.bob, w.pb, "bask", title="ring ring"); until(w.bob, n2, ("waiting",), answer=None, secs=20); time.sleep(3 * SLOW); on[0] = False; case("notifications never call inner addresses", not hits, K["push"], hits[:2])
        sb.events([("task.created", "t" + secrets.token_hex(8), {"id": "x", "project": "x", "title": f, "prompt": "x", "agent": "command"}, {"type": "user", "id": "u", "name": f}) for f in ("=1+1", "+1+1", "-1+1", "@SUM(A1)", "\t=1+1", '=HYPERLINK("http://evil.example","x")')])
        bad_t = ["=1+1", "+1+1", "-1+1", "@SUM(A1)", '=HYPERLINK("http://evil.example","x")']
        for q in bad_t: w.bob.post("/api/tasks", {"project": w.pb["id"], "title": q, "prompt": "x", "agent": "demo"})
        x = w.bob.get("/api/record.csv"); case("the export really holds those titles", all(q.replace('"', '""').encode() in x.body for q in bad_t), K["good"], x.body[-300:]); rows = list(csv.reader(io.StringIO(x.body.decode("utf-8", "replace")))); case("the export has rows", len(rows) > 3, K["good"], len(rows)); badc = [c for row in rows for c in row if c[:1] in "=+@\t" and c or (c[:1] == "-" and not re.fullmatch(r"-?[\d.]+", c) and len(c) > 1)]; case("the export carries no formulas", not badc, K["csv"], badc[:3])
        f2 = w.print_of(); fp = json.loads(fp); f2 = json.loads(f2); case("after all of it Ann's tasks are as they were", [t for t in f2[0] if t["id"] in w.ta.values()] == [t for t in fp[0] if t["id"] in w.ta.values()], K["write"])
        case("the hub is still up", r.hub.alive(), K["down"], r.hub.out()[-300:]); case("the hub did not crash inside", "panic" not in r.hub.out(), K["down"], r.hub.out()[-300:])
        import glob
        fs = glob.glob(r.dir + "/hubhome/**", recursive=True); case("Gatehouse's folder is private", os.stat(r.dir + "/hubhome").st_mode & 0o077 == 0, "Gatehouse's own folder can be read by other people on the machine")
        case("Ann's marker is in no file of Bob's organisation", not [f for f in fs if w.B in f and os.path.isfile(f) and w.ca.encode() in readb(f)], K["write"])
    XFF[0] = False
    # ---- 13. the one-person program against hostile pages
    with Run("local") as r:
        try: repo = r.repo(); r.up(repo); link = r.open_link(); 
        except Setup as e: print("orgs: could not be set up:", e); return 2
        P = r.port; x = raw(P, f"GET {link.split(str(P))[1]} HTTP/1.1\r\nHost: evil.example\r\nConnection: close\r\n\r\n".encode()); case("the one-time address needs the right Host", b"gh_session" not in x, K["host"], x[:200])
        me = r.sign_in(Proc(r, "again", ["up", "--port", str(P), "--no-open"], r.upd.home).start()) if b"gh_session" in x or b" 200 " in x[:20] else r.sign_in(); pr = r.project(me, repo); tid = new_task(me, pr, "loc", "demo"); v = until(me, tid)
        x = Person(P).get("/open?token=" + link.split("token=")[1]); case("the one-time address works once", not (x.headers.get("Set-Cookie") or ""), K["gone"], x)
        for t in ("", "x", "%", "' OR 1=1"): x = Person(P).get("/open?token=" + urllib.parse.quote(t)); case(f"odd one-time address {t!r}", "gh_session" not in (x.headers.get("Set-Cookie") or ""), K["gone"], x)
        for h in ("evil.example", f"evil.example:{P}", f"127.0.0.1.evil.example:{P}", f"127.0.0.1:{P}.evil.example", f"localhost.evil.example:{P}", "", f"0.0.0.0:{P}", f"[::1].evil.example:{P}", f"127.0.0.1:{P}@evil.example"):
            for m, p, b in (("GET", "/api/state", None), ("GET", "/api/me", None), ("GET", f"/api/tasks/{tid}/diff", None), ("POST", f"/api/tasks/{tid}/approve", {"head": v["head"]})): x = me.req(m, p, b, headers={"Host": h, "Origin": f"http://{h}"} if m == "POST" else {"Host": h}); case(f"local Host {h} {m} {p[:10]}", not x.ok, K["host"], x)
        for k in ("1", "", "x" * 32, None):
            x = me.post(f"/api/tasks/{tid}/approve", {"head": v["head"]}, headers={} if k is None else {"X-Gatehouse": k}, drop=("X-Gatehouse",) if k is None else ()); case(f"the cookie alone is not enough to write ({k!r})", not x.ok, "another program on the same machine's web address could act with the person's cookie", x)
        for o in ("http://evil.example", "null", f"http://127.0.0.1:{P+1}", f"http://localhost:{P+1}", None): x = me.post(f"/api/tasks/{tid}/approve", {"head": v["head"]}, headers={"Origin": o} if o else {}, drop=() if o else ("Origin",)); case(f"local origin {o}", not x.ok, K["origin"], x)
        for c in (Person(P), Person(P, key=me.key), Person(P, cookie="x", key=me.key)):
            for p in ("/api/state", "/api/me", "/api/record.csv", "/api/history", f"/api/tasks/{tid}"): x = c.get(p); case(f"local signed out {p}", x.status in (401, 403), K["gone"], x)
        x = Person(P, key=me.key).post("/api/signup", {"name": "E", "email": "e@example.test", "password": "correct horse battery", "org_name": "E"}); q = Person(P, key=me.key).take_cookie(x); case("nobody can sign up on a one-person program", not q.cookie or not q.get("/api/state").ok or tid.encode() not in q.get("/api/state").body, K["read"], x)
        s = me.state(); case("nothing was approved by all that", all(t["state"] != "merged" and not t["approval"] for t in s["tasks"]), K["origin"]); ls = [l.split()[1] for f in ("tcp", "tcp6") if os.path.exists("/proc/net/" + f) for l in open("/proc/net/" + f).read().split("\n")[1:] if l and l.split()[1].endswith(f":{P:04X}") and l.split()[3] == "0A"]; case("listens on this machine only", ls and all(l.startswith(("0100007F:", "00000000000000000000000001000000:")) for l in ls), K["host"], ls)
        x = me.post(f"/api/tasks/{tid}/approve", {"head": v["head"]}); case("the person can still approve", x.ok, K["good"], x); case("and it merges", until(me, tid, ("merged", "failed"))["state"] == "merged", K["good"])
    return rep.done()
def readb(p):
    try: return open(p, "rb").read()
    except OSError: return b""
if __name__ == "__main__": sys.exit(main())
