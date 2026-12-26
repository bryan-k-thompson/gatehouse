"""The question a machine asks right before every merge. First a hub that answers it wrongly, then the real hub with a line in between that is slow."""
from fakehub import *
import http.client
class Line:
    """Sits between the real machine and the real hub. before(id): run when the question about a merge is on its way; after(id, answer): when the answer is."""
    def __init__(s, port):
        s.port, s.before, s.after, s.seen = free_port(), None, None, []; line = s
        class H(http.server.BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"
            def log_message(s, *a): pass
            def go(s):
                body = s.rfile.read(int(s.headers.get("Content-Length") or 0)); m = json.loads(body).get("merge") if s.path == "/runner/claim" else None
                if m and line.before: line.before(m)
                c = http.client.HTTPConnection("127.0.0.1", port, timeout=60); c.request(s.command, s.path, body, {k: v for k, v in s.headers.items() if k.lower() != "host"}); x = c.getresponse(); b = x.read()
                if m: line.seen.append((m, x.status, b)); (line.after and line.after(m, b))
                s.send_response(x.status); [s.send_header(k, v) for k, v in x.getheaders() if k.lower() not in ("content-length", "transfer-encoding", "connection")]; s.send_header("Content-Length", str(len(b))); s.end_headers(); s.wfile.write(b)
            do_GET = do_POST = go
        s.srv = http.server.ThreadingHTTPServer(("127.0.0.1", s.port), H); s.srv.daemon_threads = True; s.srv.handle_error = lambda *a: None; threading.Thread(target=s.srv.serve_forever, daemon=True).start()
def lies(rep):
    case = rep.case
    with Run("lies") as r:
        h = FakeHub(r); h.join(); P = h.proof
        def ready(sh="echo 1 > x.txt", repo=None, **k): p = repo or r.repo(); t = h.task(h.project(p), sh, **k); return p, tip(p), t, h.until(t, "ready")["head"]
        def go(t, a): q = P(t, a); i = json.loads(base64.urlsafe_b64decode(q.split(".")[0] + "==="))["id"]; h.approve(t, a, q); return i
        asked = lambda i: h.claims.count(i)
        def held(): e, g = threading.Event(), threading.Event(); return e, g, lambda i, x: (e.set(), g.wait(15), x)[2]
        with rep.part("a plain no"):
            for name, f in {"nothing stands": lambda i, x: {"stand": []}, "no list": lambda i, x: {}, "null": lambda i, x: {"stand": None}, "another approval stands": lambda i, x: {"stand": ["a_000000"]}, "a longer id stands": lambda i, x: {"stand": [i + "0"]}, "the start of the id": lambda i, x: {"stand": [i[:-1], ""]}, "the id under another name": lambda i, x: {"stand": [], "id": i, "ok": True, "merge": i}}.items():
                p, old, t, a = ready(); h.merge = f; i = go(t, a); wait(lambda: h.of(t, "gate.refused"), 15); v = h.until(t, "ready", secs=15); time.sleep(.3); case(f"{name}: not merged, and it says so", asked(i) >= 1 and tip(p) == old and len(h.of(t, "gate.refused")) == 1 and not h.of(t, "gate.merged"), (asked(i), v))
                h.merge = None; i = go(t, a); h.until(t, "merged"); case(f"{name}: a new approval works, asked about first", parents(p, tip(p)) == [old, a] and len(r.merges(p, t)) == 1 and asked(i) >= 1)
        with rep.part("no clear answer"):
            for n, (name, f) in enumerate({"an error": lambda i, x: 500, "a hub that does not know the question": lambda i, x: 404, "forbidden": lambda i, x: 403, "too many": lambda i, x: 429, "not JSON": lambda i, x: b"<html>ok</html>", "nothing at all": lambda i, x: b"", "a word, not a list": lambda i, x: {"stand": i}, "true": lambda i, x: {"stand": True}, "half an answer": lambda i, x: json.dumps(x).encode()[:-2], "the line is cut": lambda i, x: "cut"}.items()):
                p, old, t, a = ready(); h.merge = f; i = go(t, a); wait(lambda: asked(i) >= 3, 15); s = h.state(t); case(f"{name}: not merged; it waits, says so and asks again", asked(i) >= 3 and tip(p) == old and s["state"] == "merging" and "confirm" in s["reason"], (asked(i), s))
                if n % 2: h.merge = lambda i, x: {"stand": []}; h.until(t, "ready", secs=25); case(f"{name}, then no: not merged", tip(p) == old)
                else: h.merge = None; h.until(t, "merged", secs=25); case(f"{name}, then yes: merged once", parents(p, tip(p)) == [old, a] and len(r.merges(p, t)) == 1)
        h.merge = None
        with rep.part("yes too often and for something else"):
            p, old, t, a = ready(); h.merge = lambda i, x: {"stand": x["stand"] * 3 + ["a_1"]}; go(t, a); h.until(t, "merged"); time.sleep(.3); case("yes three times over: one merge", len(r.merges(p, t)) == 1 and parents(p, tip(p)) == [old, a])
            p, old, t, a = ready(); other = json.loads(base64.urlsafe_b64decode(P(t, a).split(".")[0] + "==="))["id"]; h.merge = lambda i, x: {"stand": [other]}; i = go(t, a); wait(lambda: h.of(t, "gate.refused"), 15); time.sleep(.3); case("yes for another approval of the same commit: not merged with this one", tip(p) == old and asked(i) == 1)
        with rep.part("the question about the batch"):
            for name, f, waits in (("a command that does not stand", lambda i, x: {"stand": []}, False), ("no clear answer about a command", lambda i, x: 500, True), ("another command stands", lambda i, x: {"stand": ["c_other"]}, False)):
                h.batch = h.merge = None; p, old, t, a = ready(); h.batch = f; c = h.approve(t, a, P(t, a), ack=not waits); time.sleep(1); case(f"{name}: it is not acted on", tip(p) == old and not h.of(t, "gate.approved") and h.state(t)["state"] == "ready", h.state(t))
                if waits: case(f"{name}: and is not thrown away", c not in h.acked); h.batch = None; h.until(t, "merged", secs=60); case(f"{name}, then it stands: merged once", len(r.merges(p, t)) == 1)
        h.batch = h.merge = None
        with rep.part("a late answer"):
            p, old, t, a = ready(); seen = []; h.merge = lambda i, x: (time.sleep(3), seen.append(tip(p)), x)[2]; go(t, a); h.until(t, "merged"); case("yes after 3 seconds: nothing moved before it", seen and seen[0] == old and parents(p, tip(p)) == [old, a])
        with rep.part("a late answer, stopped meanwhile"):
            h.merge = None; p, old, t, a = ready(); e, g, h.merge = held(); go(t, a); e.wait(10); h.send("task.stop", t); time.sleep(.3); g.set(); h.until(t, "stopped"); time.sleep(.5); case("stopped while it waits for the answer, then a late yes: not merged", tip(p) == old and not h.of(t, "gate.merged"), h.state(t))
        with rep.part("a late answer, sent back meanwhile"):
            h.merge = None; p, old, t, a = ready(); e, g, h.merge = held(); go(t, a); e.wait(10); h.send("task.sendback", t, {"text": f"plan={r.tags[t]}; no"}); time.sleep(.3); g.set(); time.sleep(1.5); v = wait(lambda: (lambda s: s if s["state"] in ("ready", "merged", "failed") else None)(h.state(t)), 30); case("sent back while it waits for the answer, then a late yes: not merged", tip(p) == old, (v, len(h.of(t, "gate.merged"))))
        with rep.part("a late answer, main moves meanwhile"):
            h.merge = None; p, old, t, a = ready(); e, g, h.merge = held(); i = go(t, a); e.wait(10); r.write(p, "other.txt", "o\n"); new = r.commit(p); g.set(); h.until(t, "merged"); m = tip(p); case("main moves while it waits: the combination is checked, and it asks again", parents(p, m) == [new, a] and checked(r, "tests", tree=tree_of(p, m)) != [] and asked(i) >= 2, (parents(p, m), asked(i)))
            h.merge = None; p, old, t, a = ready(); e, g, h.merge = held(); i = go(t, a); e.wait(10); r.write(p, "z.txt", "BAD-CODE\n"); new = r.commit(p); g.set(); wait(lambda: h.of(t, "gate.refused"), 30); time.sleep(.3); case("main moves and breaks it while it waits: not merged", tip(p) == new)
        with rep.part("killed around the answer"):
            h.merge = None; p, old, t, a = ready(); h.merge = lambda i, x: (r.main.stop(), "cut")[1]; i = go(t, a); wait(lambda: not r.main.alive(), 15); case("killed while it asks: nothing merged", tip(p) == old); h.merge = lambda i, x: {"stand": []}; n = asked(i); r.main.start(); h.until(t, "ready", secs=25); case("started again, now no: it asked again and did not merge", asked(i) > n and tip(p) == old, asked(i))
            for name, w in (("right after the yes", 0), ("a moment after the yes", .02), ("later after the yes", .06)):
                h.merge = None; p, old, t, a = ready(); h.merge = lambda i, x: (threading.Timer(w, r.main.stop).start(), x)[1]; i = go(t, a); wait(lambda: not r.main.alive(), 15); mid = tip(p); n = asked(i); h.merge = lambda i, x: {"stand": []}; r.main.start(); v = wait(lambda: (lambda s: s if s["state"] == "merged" or s["state"] == "ready" and h.of(t, "gate.refused") else None)(h.state(t)), 25); time.sleep(.3); k = len(r.merges(p, t))
                print(f"  note: killed {name}: main had moved: {mid != old}"); case(f"killed {name}, then the hub says no: merged once or not at all, and told truly", v and k == (tip(p) != old) == (v["state"] == "merged") and (mid == old or k == 1) and (k == 1 or asked(i) > n), (v, mid != old, asked(i), k))
        with rep.part("removed"): h.merge = None; p, old, t, a = ready(); h.merge = lambda i, x: 401; i = go(t, a); wait(lambda: not r.main.alive(), 10); time.sleep(.5); case("the hub says this machine was removed: not merged", tip(p) == old and asked(i) >= 1)
    with Run("lies2") as r:
        open(r.dir + "/bin/gh", "w").write(f"#!/bin/sh\nexec {PY} {HERE}/gh.py {r.dir} \"$@\"\n"); os.chmod(r.dir + "/bin/gh", 0o755); o = r.dir + "/repos/origin.git"; h = FakeHub(r); h.join(); p = r.repo(merge="pull_request"); git(r.dir, "clone", "-q", "--bare", p, o); git(p, "remote", "add", "origin", o); git(p, "fetch", "-q", "origin"); pr = h.project(p); asked = lambda: [x for x in r.log("gh") if x["ev"] == "merge"]
        for name, f, st in (("no", lambda i, x: {"stand": []}, "ready"), ("an error", lambda i, x: 500, "merging")):
            with rep.part("pull request: " + name):
                t = h.task(pr, f"echo '{name}' > '{name}.txt'"); a = h.until(t, "ready")["head"]; old = tip(o); n, k = len(asked()), len(h.claims); h.merge = f; h.approve(t, a, h.proof(t, a)); wait(lambda: len(h.claims) >= k + (3 if st == "merging" else 1), 40); time.sleep(1); case(f"pull request, {name}: the host is not asked to merge", len(h.claims) > k and len(asked()) == n and tip(o) == old and h.state(t)["state"] == st, h.state(t)); h.merge = None
                if st == "ready": h.approve(t, a, h.proof(t, a))
                h.until(t, "merged", secs=40); case(f"pull request, {name}, then yes: merged once", parents(o, tip(o)) == [old, a] and len(asked()) == n + 1)
def slow(rep):
    case = rep.case
    with Run("slow") as r:
        ann = r.me = r.serve(); real = r.port; line = Line(real)
        code = lambda: ann.must("POST", "/api/runners/code")["code"]; r.main = Proc(r, "m1", ["join", f"http://127.0.0.1:{line.port}", code(), "--yes"], r.dir + "/m1-home"); r.procs.append(r.main); r.main.start()
        online = lambda: [x for x in ann.must("GET", "/api/state")["runners"] if x["online"]]; r.runner = (wait(online, 20) or [{"id": r.main.out()}])[0]["id"]; r.main.args = ["join"]
        def record(t): e = ann.must("GET", "/api/record?limit=200"); return json.dumps([x for x in next(v for v in e.values() if isinstance(v, list)) if t in json.dumps(x)])
        def fresh(): line.before = line.after = None; wait(online, 30); p = r.repo(); t = r.task(ann, r.add(ann, p), "echo 1 > x.txt"); return p, tip(p), t, r.ready(ann, t)["head"]
        def hold(when, secs=12): hit, done = threading.Event(), threading.Event(); setattr(line, when, lambda *x: (hit.set(), done.wait(secs))); return hit, lambda: (setattr(line, when, None), done.set())
        def must(hit):
            if not hit.wait(15): raise Setup("the machine never asked")
        acts = {"stop": lambda t, w: w.post(f"/api/tasks/{t}/stop"), "send back": lambda t, w: w.post(f"/api/tasks/{t}/sendback", {"text": f"plan={r.tags[t]}; no"}), "a message": lambda t, w: w.post(f"/api/tasks/{t}/message", {"text": f"plan={r.tags[t]}; more"}), "the approver becomes a viewer": lambda t, w: ann.req("PATCH", "/api/members/" + w.id, {"role": "viewer"}), "the approver is removed": lambda t, w: ann.req("DELETE", "/api/members/" + w.id)}
        for n, (name, act) in enumerate(acts.items()):
            for when in ("before", "after"):
                with rep.part(f"{name}, {when}"):
                    p, old, t, a = fresh(); bob = r.invite(ann, f"Bob{n}{when}", "member"); hit, let = hold(when); k = len(line.seen); ok = bob.approve(t, a).ok; must(hit); x = act(t, bob)
                    if x.code == "wrong_state": let(); r.until(ann, t, "merged"); case(f"{name}, {when} leave: the board refuses it while it is merging, and it merges once", len(r.merges(p, t)) == 1); continue
                    time.sleep(.4); mid = tip(p); let(); time.sleep(.5); wait(lambda: ann.task(t)["state"] not in ("merging", "working", "checking"), 25); time.sleep(.5); v = ann.task(t); rec = record(t); merged = tip(p) != old; first = json.loads(line.seen[k][2])["stand"]
                    if when == "before": case(f"{name}, before leave was given: not merged", ok and x.ok and first == [] and not merged, (ok, x, first, v["state"], v["reason"], merged))
                    else: case(f"{name}, just after leave was given: once or not at all, and the board tells the truth", ok and x.ok and mid == old and first != [] and merged == (v["state"] == "merged") and len(r.merges(p, t)) == merged and not (merged and "cancelled the approval" in rec), (ok, x, first, v["state"], v["reason"], merged, rec[-600:])); print(f"  note: {name} just after leave: merged={merged}, the board says: {v['state']}: {v['reason']}")
                    if when == "before" and name.startswith("the approver"): case(f"{name}: the record says why the approval was cancelled", "may no longer approve" in rec, rec[-900:])
                    if not merged and v["state"] == "ready": case(f"{name}, {when}, not merged: a new approval works", ann.approve(t, v["head"]).ok); r.until(ann, t, "merged"); case(f"{name}, {when}, a new approval: merged once", len(r.merges(p, t)) == 1)
        with rep.part("a yes that comes after the machine gave up waiting"):
            p, old, t, a = fresh(); k = len(line.seen); hit, once = threading.Event(), []; line.after = lambda *x: once or (once.append(1), hit.set(), time.sleep(22)); ann.approve(t, a); must(hit); x = ann.post(f"/api/tasks/{t}/stop"); time.sleep(23); line.after = None; v = settled(r, t); case("a yes that comes 22 seconds late, stopped meanwhile: not merged", x.ok and tip(p) == old, (x, line.seen[k:], v["state"]))
        with rep.part("the hub dies while it is asked"):
            p, old, t, a = fresh(); hit, let = hold("before"); ann.approve(t, a); must(hit); r.hub.stop(); let(); time.sleep(1); case("the hub is dead while it is asked: not merged", tip(p) == old); r.hub.start(["serve", "--port", str(real)]); wait(lambda: "Board:" in r.hub.out(), 20); r.until(ann, t, "merged", secs=40); case("the hub is back and the approval still stands: merged once", parents(p, tip(p)) == [old, a] and len(r.merges(p, t)) == 1)
        for when in ("before", "after"):
            with rep.part(f"the machine is removed {when}"):
                p, old, t, a = fresh(); hit, let = hold(when); ann.approve(t, a); must(hit); x = ann.req("DELETE", "/api/runners/" + r.runner); time.sleep(.3); let(); time.sleep(1.5); rec = record(t); merged = tip(p) != old
                case(f"the machine is removed {when} it has leave: {'not merged' if when == 'before' else 'the record says that it may still be merged'}", x.ok and (not merged and "cancelled the approval because the machine was disconnected" in rec if when == "before" else "may still be merged" in rec and "cancelled the approval" not in rec), (x, merged, rec[-700:]))
                r.main.stop(); r.main.start(["join", f"http://127.0.0.1:{line.port}", code(), "--yes"]); r.runner = wait(online, 20)[0]["id"]; time.sleep(1.5); case(f"removed {when} it has leave, then joined again: no second merge and no late one", len(r.merges(p, t)) == merged)
        with rep.part("other machines ask"):
            def api(tok, path, b): c = http.client.HTTPConnection("127.0.0.1", real, timeout=30); c.request("POST", path, json.dumps(b), {"Content-Type": "application/json", **({"Authorization": "Bearer " + tok} if tok else {})}); x = c.getresponse(); return x.status, json.loads(x.read() or b"{}")
            eve = r.signup("Eve", "Others"); b1, b2 = [api("", "/runner/join", {"code": w.must("POST", "/api/runners/code")["code"], "info": {"name": "rogue", "os": "linux"}})[1] for w in (ann, eve)]; p, old, t, a = fresh(); ids = []; hit, let = hold("before", 20); f = line.before; line.before = lambda m: (ids.append(m), f(m)); ann.approve(t, a); must(hit); i = ids[0]
            q = [api(x["token"], "/runner/claim", {"merge": i}) for x in (b1, b2)]; case("another machine of the team, and one of another team, get no leave", all(x == (200, {"stand": []}) for x in q), q); case("without a machine's key there is no answer", api("", "/runner/claim", {"merge": i})[0] == 401 and api("nonsense", "/runner/claim", {"merge": i})[0] == 401)
            ev = lambda k, d: {"seq": 1, "task": t, "kind": k, "at": "2026-01-01T00:00:00Z", "actor": {"type": "user", "id": ann.id}, "data": d}; q = api(b1["token"], "/runner/events", {"events": [ev("task.state", {"state": "merged", "head": a})]}); time.sleep(.2); case("another machine's news about this task changes nothing", ann.task(t)["state"] in ("ready", "merging"), (q, ann.task(t)["state"])); let(); r.until(ann, t, "merged"); case("their asking spoils nothing: merged once", len(r.merges(p, t)) == 1 and parents(p, tip(p)) == [old, a]); case("two organisations of one hub have different keys", b1["hub_key"] != b2["hub_key"])
        with rep.part("put back from a backup"):
            p, old, t, a = fresh(); hit, let = hold("before", 40); ann.approve(t, a); must(hit); e = {"HOME": r.dir + "/user", "PATH": "/usr/bin:/bin", "TMPDIR": r.dir + "/t", "GATEHOUSE_HOME": r.dir + "/hubhome", "GATECHECK_RUN": r.dir}; f = r.dir + "/out/b.tgz"; run = lambda *x: subprocess.run([BIN, *x], cwd=r.dir + "/user", env=e, capture_output=True, text=True, timeout=60); b = run("backup", f); x = ann.post(f"/api/tasks/{t}/stop"); r.hub.stop(); os.rename(r.dir + "/hubhome", r.dir + "/hubold"); s = run("restore", f); r.hub.start(["serve", "--port", str(real)]); wait(lambda: "Board:" in r.hub.out(), 20); let(); wait(lambda: len(line.seen) and line.seen[-1][1] == 200 and b'"stand":[]' in line.seen[-1][2], 20); time.sleep(1)
            case("the hub is put back to before the stop: the approval in the backup does not count", x.ok and b.returncode == 0 and s.returncode == 0 and tip(p) == old, (x, b.stderr[-200:], s.stderr[-200:]))
def main(rep): lies(rep)
