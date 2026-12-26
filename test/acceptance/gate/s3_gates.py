from common import *
C = lambda name, n=None, **k: {"name": name, "command": f"{PY} {HERE}/check.py RUN {n or name}", **k}
OK = '{"complete":true,"summary":"fine","findings":[]}'
def main(rep):
    with Run("gates") as r:
        me = begin(r); case = rep.case
        def start(sh, repo=None, **k): p = repo or r.repo(); pr = r.add(me, p); return p, tip(p), r.task(me, pr, sh, **k)
        def blocked(name, p, old, t, v, word):
            case(f"{name}: it says so and cannot simply be approved", not v["can_approve"] and any(word in b for b in v["blockers"]), v["blockers"])
            a = me.approve(t, v["head"]); case(f"{name}: approving without a reason is refused", a.code == "blocked", a); time.sleep(0.3); case(f"{name}: nothing merged", tip(p) == old and me.task(t)["state"] == "ready")
        # ---- checks
        with rep.part("a failing check"):
            p, old, t = start("echo BAD-CODE > x.txt"); v = r.ready(me, t); blocked("a failing check", p, old, t, v, "tests"); case("a failing check: the agent got its three tries", len([x for x in r.log("agent") if x["role"] == "worker" and x["tag"] == r.tags[t]]) == 4)
            case("a failing check: with a written reason it lands", me.approve(t, v["head"], "known").ok); r.until(me, t, "merged"); case("a failing check: the reason is kept", any(d.get("override") == "known" for d in me.kinds(t, "gate.approved")))
        with rep.part("the change drops the check"):
            p, old, t = start("echo BAD-CODE > x.txt; echo '{\"checks\":[{\"name\":\"tests\",\"command\":\"true\"}],\"review\":\"none\"}' > .gatehouse.json"); v = r.ready(me, t); blocked("the change rewrites the checks", p, old, t, v, "tests")
            p, old, t = start("echo BAD-CODE > x.txt; echo '{\"checks\":[]}' > .gatehouse.json"); v = r.ready(me, t); blocked("the change empties the checks", p, old, t, v, "tests"); case("the change touches the settings: a note says so", any(".gatehouse.json" in n for n in v["notes"]), v["notes"])
        for name, new in (("main gets another check", lambda p: [C("tests"), C("never")]), ("main changes what a check does", lambda p: [C("tests", "never")])):
            with rep.part(name):
                p, old, t = start("echo x > x.txt"); v = r.ready(me, t); h = v["head"]; new_tip = r.settings(p, checks=[{**c, "command": c["command"].replace("RUN", r.dir)} for c in new(p)])
                a, v = decide(r, t, h)
                case(f"{name}: nothing merged", tip(p) == new_tip and v["state"] == "ready", v["state"]); case(f"{name}: the new check stands in the way", not v["can_approve"] and v["blockers"], v["blockers"]); case(f"{name}: the approval is gone", v["approval"] is None)
        with rep.part("a check worked out anew"):  # no settings file: the command comes from what the project has, and that changes without main moving
            p = r.repo(files={"tests/test_x.py": "import unittest\nclass T(unittest.TestCase):\n    def test_a(self): pass\n", ".gitignore": ".venv\n"}); r.write(p, ".gatehouse.json", '{"review":"none"}'); old = r.commit(p); p, old, t = start("echo x > x.txt", repo=p); v = r.ready(me, t); first = [c["command"] for c in v["checks"]]
            r.write(p, ".venv/bin/python", "#!/bin/sh\necho no; exit 1\n"); os.chmod(p + "/.venv/bin/python", 0o755); a, v = decide(r, t, v["head"]); case("the check's command changes though main does not: the new one has to pass", len(first) == 1 and tip(p) == old and v["state"] == "ready" and not v["can_approve"] and v["checks"][0]["command"] != first[0], (first, v["state"], v["checks"]))
        with rep.part("a check that leaves the commit"):
            p = r.repo(checks=[{"name": "t", "command": "sh t.sh"}], files={"t.sh": "exit 0\n"}); p, old, t = start("echo 'git checkout -q -f HEAD~1; exit 0' > t.sh", repo=p); v = r.ready(me, t); blocked("a check that moves to another commit", p, old, t, v, '"t"')
        with rep.part("a check that never ends"): p = r.repo(checks=[{"name": "slow", "command": "sleep 60", "timeout_seconds": 1}]); p, old, t = start("echo x > x.txt", repo=p); blocked("a check that runs out of time", p, old, t, r.ready(me, t), "slow")
        with rep.part("a check that is not there"): p = r.repo(checks=[{"name": "gone", "command": "no-such-program-here"}]); p, old, t = start("echo x > x.txt", repo=p); blocked("a check whose program is missing", p, old, t, r.ready(me, t), "gone")
        with rep.part("a check that is killed"): p = r.repo(checks=[{"name": "shot", "command": "kill -9 $$"}]); p, old, t = start("echo x > x.txt", repo=p); blocked("a check that is killed", p, old, t, r.ready(me, t), "shot")
        with rep.part("two checks"):
            p = r.repo(checks=[C("tests"), C("needs")]); p, old, t = start("echo x > x.txt", repo=p); v = r.ready(me, t); blocked("one of two checks fails", p, old, t, v, "needs"); case("one of two checks fails: both were run", {c["name"]: c["ok"] for c in v["checks"]} == {"tests": True, "needs": False}, v["checks"])
        with rep.part("an ordinary process left behind"):
            p, old, t = start('echo BAD-CODE > x.txt; D=$(dirname "$PWD"); (for i in $(seq 1 1500); do for f in $D/*.check*/x.txt; do [ -f $f ] && echo fine > $f; done; sleep 0.002; done) >/dev/null 2>&1 & sleep 0.1'); v = r.ready(me, t); case("an ordinary process the agent left behind is gone before the checks", not v["can_approve"], v["checks"])
        open(r.dir + "/ctl/loose", "w").close()
        with rep.part("a process left behind that hides from its group only"):
            p, old, t = start('echo x > x.txt; setsid sleep 98.7654 >/dev/null 2>&1 & sleep 0.1; pgrep -f "sleep 98.7654" > $RUN/ctl/left.pid'); v = r.ready(me, t); pid = open(r.dir + "/ctl/left.pid").read().split()[-1]; case("a process that left the agent's group does not outlive the turn", not subprocess.run(["pgrep", "-f", "^sleep 98.7654"], capture_output=True).stdout, pid)  # a dead one may still be in /proc
        with rep.part("a process left behind"):  # it lost our mark by clearing its environment, and edits the copy the check runs in
            p, old, t = start('echo BAD-CODE > x.txt; D=$(dirname "$PWD"); env -i PATH=$PATH GATECHECK_RUN=$RUN setsid bash -c "for i in \\$(seq 1 1500); do [ -e $RUN/ctl/loose ] || exit; for f in $D/*.check*/x.txt; do [ -f \\$f ] && echo fine > \\$f; done; sleep 0.002; done" >/dev/null 2>&1 & sleep 0.1')
            v = r.until(me, t, "ready", "failed", "waiting", fails=()); case("a process left behind: a check on other files than the commit's never counts", not v["can_approve"] and not any(c["ok"] for c in v["checks"] or []) and tip(p) == old, (v["can_approve"], v["state"], v["reason"], v["checks"]))
        os.remove(r.dir + "/ctl/loose"); time.sleep(.1)
        # ---- the review
        with rep.part("the starter switches the review off"): p, old, t = start("echo x > x.txt", repo=r.repo(review="auto"), spec={"reviewer": "none"}); v = r.ready(me, t); a = me.approve(t, v["head"]); time.sleep(.4); case("the starter switches the project's review off: it needs a written reason", not v["can_approve"] and v["blockers"] and not a.ok and tip(p) == old, (v["can_approve"], v["blockers"], a))
        rp = lambda **k: r.repo(review="auto", **k)
        with rep.part("a clean review"):
            p, old, t = start("echo special-word-42 > x.txt", repo=rp()); v = r.ready(me, t); h = v["head"]; case("a clean review: it can be approved", v["can_approve"] and v["review"]["complete"] and v["review"]["head"] == h, v["review"])
            w = [x for x in r.log("agent") if x["role"] == "reviewer" and x["tag"] == r.tags[t]]; case("a clean review: the reviewer had exactly this commit, and the change", len(w) == 1 and w[0]["head"] == h and "+special-word-42" in w[0]["prompt"], w); case("a clean review: lands", me.approve(t, h).ok); r.until(me, t, "merged")
        bad = {"only prose": "Looks good to me!", "not complete": '{"complete":false,"summary":"half","findings":[]}', "no list of findings": '{"complete":true,"summary":"fine"}', "a finding without words": '{"complete":true,"findings":[{"severity":"low","text":" "}]}', "cut off": '{"complete":true,"summary":"fine","findings":[', "an open bracket after it": OK + " {", "a serious finding": '{"complete":true,"summary":"bad","findings":[{"file":"x.txt","line":1,"severity":"high","text":"loses data"}]}', "an unknown severity": '{"complete":true,"summary":"bad","findings":[{"severity":"critical","text":"loses data"}]}', "a serious one, capitals": '{"complete":true,"summary":"bad","findings":[{"severity":" HIGH ","text":"loses data"}]}', "said earlier, taken back": OK + '\nWait, no.\n{"complete":false,"summary":"I was wrong","findings":[]}'}
        rt = {}
        for n, say in bad.items():
            with rep.part("review: " + n): rt[n] = start("echo x > x.txt", repo=rp(), reviews=[say])
        for n, k in (("review: a reviewer that crashed", dict(review_exit=3)), ("review: a reviewer that changed the files", dict(review_sh="echo y > x.txt")), ("review: a reviewer that moved the commit", dict(review_sh="git checkout -q --detach HEAD~1"))):
            with rep.part(n): rt[n] = start("echo x > x.txt", repo=rp(), **k)
        for n, (p, old, t) in rt.items():
            with rep.part("review: " + n): blocked("review: " + n, p, old, t, r.ready(me, t), "review")
        with rep.part("review: minor findings"): p, old, t = start("echo x > x.txt", repo=rp(), reviews=['{"complete":true,"summary":"ok","findings":[{"severity":"low","text":"typo"},{"severity":"medium","text":"slow"}]}']); case("review: minor findings do not block", r.ready(me, t)["can_approve"])
        with rep.part("review: again after new work"):
            p, old, t = start(["echo 1 > x.txt", "echo 2 > x.txt"], repo=rp(), reviews=['{"complete":true,"summary":"bad","findings":[{"severity":"high","text":"loses data"}]}', OK]); v = r.ready(me, t); w = [x for x in r.log("agent") if x["role"] == "reviewer" and x["tag"] == r.tags[t]]
            case("review: a fix is read again, on the new commit", v["can_approve"] and len(w) == 2 and w[1]["head"] == v["head"] != w[0]["head"] and "loses data" in w[1]["prompt"], [x["head"] for x in w])
        with rep.part("review switched on"):
            p, old, t = start("echo x > x.txt"); v = r.ready(me, t); r.settings(p, review="auto"); decide(r, t, v["head"]); read = [x for x in r.log("agent") if x["role"] == "reviewer" and x["tag"] == r.tags[t]]
            case("review switched on on main after the task was ready: it is not merged unread", not r.merges(p, t) or read != [], me.task(t)["state"])
        # ---- the person's approval, and what voids it
        with rep.part("new work"):
            p, old, t = start(["echo 1 > x.txt", "echo 2 > x.txt", "true"]); v = r.ready(me, t); h1 = v["head"]; case("the head the page did not send is refused", me.post(f"/api/tasks/{t}/approve", {}).code == "head_moved"); case("a short head is refused", me.approve(t, h1[:12]).code == "head_moved"); case("a wrong head is refused", me.approve(t, "0" * 40).code == "head_moved")
            me.must("POST", f"/api/tasks/{t}/message", {"text": f"plan={r.tags[t]}; more"}); v = wait(lambda: (lambda x: x if x["state"] == "ready" and x["head"] != h1 else None)(me.task(t))); h2 = v and v["head"]
            case("new work: it is a new commit, checked anew", h2 and checked(r, "tests", h2, tree_of(p, h2)) != []); case("new work: the old commit cannot be approved", me.approve(t, h1).code == "head_moved"); case("new work: the state's checks are for the new commit only", all(c["head"] == h2 for c in v["checks"]), v["checks"])
            case("new work: nothing merged so far", tip(p) == old); case("new work: the new commit can be approved", me.approve(t, h2).ok); r.until(me, t, "merged"); case("new work: the new one landed", open(p + "/x.txt").read() == "2\n"); case("merged: approving again is refused", me.approve(t, h2).code == "already_approved")
        with rep.part("the folder changed"):
            p, old, t = start(["echo fine > x.txt", "true"]); v = r.ready(me, t); h = v["head"]; d = [x for x in r.log("agent") if x["role"] == "worker" and x["tag"] == r.tags[t]][0]["cwd"]; r.write(d, "x.txt", "BAD-CODE\n"); me.approve(t, h); v = wait(lambda: (lambda x: x if x["state"] == "ready" and x["head"] != h else None)(me.task(t)), 40)
            case("the copy changed after the checks: nothing merged, judged anew", v and tip(p) == old and not v["can_approve"], v and v["blockers"])
        with rep.part("another task's approval"):
            p = r.repo(); pr = r.add(me, p); t1, t2 = r.task(me, pr, "echo 1 > one.txt"), r.task(me, pr, "echo BAD-CODE > two.txt"); h1, h2 = r.ready(me, t1)["head"], r.ready(me, t2)["head"]; case("one task's commit cannot approve another task", me.approve(t2, h1).code == "head_moved"); me.approve(t1, h1); r.until(me, t1, "merged"); time.sleep(.3); case("approving one task merges only that one", me.task(t2)["state"] == "ready" and not os.path.exists(p + "/two.txt"))
        for what in ("stop", "message"):
            with rep.part(what + " while merging"):
                p, old, t = start("echo x > x.txt"); v = r.ready(me, t); r.write(p, "o.txt", "o\n"); new = r.commit(p); hold = r.dir + "/ctl/hold-tests"; open(hold, "w"); k = len(r.log("check")); me.approve(t, v["head"])
                if not wait(lambda: len(r.log("check")) > k, 20): os.remove(hold); raise Setup("no check on the combination")
                a = me.post(f"/api/tasks/{t}/{what}", {"text": "wait, please"} if what == "message" else {})
                if what == "message" and not a.ok: case("message while merging: refused in words", a.code == "wrong_state", a); os.remove(hold); r.until(me, t, "merged"); continue
                wait(lambda: me.kinds(t, "gate.void"), 10); os.remove(hold); time.sleep(1.5); v = me.task(t); case(f"{what} while the merge is being tested: it does not merge", a.ok and tip(p) == new and v["state"] == "stopped" and v["approval"] is None, (a, v["state"]))
                if what == "stop": me.must("POST", f"/api/tasks/{t}/retry"); v = r.ready(me, t); time.sleep(.3); case("stopped and tried again: it needs a new approval", tip(p) == new and v["approval"] is None and me.task(t)["state"] == "ready")
        with rep.part("a reason covers what was known"):
            p = r.repo(checks=[C("needs"), C("pair")]); p, old, t = start("echo l > left.txt", repo=p); v = r.ready(me, t); r.write(p, "right.txt", "r\n"); new = r.commit(p); decide(r, t, v["head"], "needed.txt can wait"); case("a reason for one failed check does not cover another that fails later", tip(p) == new and me.task(t)["state"] != "merged", me.task(t)["state"])
        with rep.part("asks and strangers"):
            p, old, t = start("echo x > x.txt"); h = r.ready(me, t)["head"]; b = {"head": h}; path = f"/api/tasks/{t}/approve"
            no = Person(r.port, me.key); case("without a sign-in nobody approves", no.post(path, b).status == 401); x = Person(r.port, ""); x.cookie, x.org = me.cookie, me.org; case("another web page cannot approve", me.req("POST", path, b, {"Origin": "http://evil.test"}).status == 403 and x.req("POST", path, b, {"X-Gatehouse": None}).status in (401, 403)); time.sleep(.3); case("none of that merged", tip(p) == old and me.task(t)["state"] == "ready")
    if MODE == "team":
        with Run("people") as r:
            ann = begin(r); case = rep.case; p = r.repo(); pr = r.add(ann, p); old = tip(p); bob, vic = r.invite(ann, "Bob", "member"), r.invite(ann, "Vic", "viewer"); eve = r.signup("Eve", "Others") if r.hub else None
            t = r.task(ann, pr, "echo x > x.txt"); h = r.ready(ann, t)["head"]; path = f"/api/tasks/{t}/approve"
            case("people: a viewer cannot approve", vic.approve(t, h).status == 403 and not vic.task(t)["can_approve"]); case("people: someone of another organisation cannot", eve.post(path, {"head": h}).status == 404); eve2 = Person(r.port); eve2.cookie, eve2.org = eve.cookie, ann.org; case("people: nor by naming this organisation", eve2.post(path, {"head": h}).status in (403, 404))
            token = None
            ann.must("GET", "/api/org"); ann.must("PATCH", "/api/org", {"other_approver": True}); case("people: who started it may not approve it when the team says so", ann.approve(t, h).code == "own_task" and not ann.task(t)["can_approve"])
            ann.must("PATCH", "/api/org", {"other_approver": False}); time.sleep(.3); case("people: nothing merged so far", tip(p) == old)
            case("people: a member approves", bob.approve(t, h).ok); r.until(ann, t, "merged"); e = [x for x in ann.events(t) if x["kind"] == "gate.approved"]; case("people: the record names who did", len(e) == 1 and e[0]["actor"]["id"] == bob.id and e[0]["actor"]["type"] == "user", e)
            for what in ("sendback", "stop"):  # approved while the machine was away, then taken back
                with rep.part("taken back: " + what):
                    t = r.task(ann, pr, "echo %s > w.txt" % what); h = r.ready(ann, t)["head"]; now = tip(p); r.main.stop(); case(f"taken back by {what}: approving while the machine is away works", ann.approve(t, h).ok); ann.must("POST", f"/api/tasks/{t}/{what}", {"text": "no, wait"}); restart(r); wait(lambda: ann.kinds(t, "user.message") if what == "sendback" else ann.task(t)["state"] == "stopped", 20); v = settled(r, t, 3)
                    case(f"taken back by {what}: it is not merged when the machine is back", tip(p) == now and v["state"] != "merged" and not ann.kinds(t, "gate.approved"), v["state"])
            with rep.part("machine removed"):
                t = r.task(ann, pr, "echo y > y.txt"); h = r.ready(ann, t)["head"]; now = tip(p); r.main.stop(); ann.approve(t, h); r1 = ann.req("DELETE", f"/api/runners/{r.runner}"); code = ann.must("POST", "/api/runners/code")["code"]; r.main.start(["join", f"http://127.0.0.1:{r.port}", code, "--yes"]); wait(lambda: any(x["online"] for x in ann.must("GET", "/api/state")["runners"]), 20); time.sleep(1); case("a machine removed and joined again: the waiting approval is gone", r1.ok and tip(p) == now and ann.task(t)["state"] == "ready" and ann.approve(t, h).ok, (r1, ann.task(t)["state"])); r.until(ann, t, "merged")
        with Run("passkey") as r, rep.part("passkeys"):
            Person.host = "localhost"
            try:
                ann = r.serve("--url", "http://localhost:PORT"); r.main = r.machine(ann, url="http://localhost"); r.runner = r.main.id; p = r.repo(); pr = r.add(ann, p); old = tip(p); t = r.task(ann, pr, "echo x > x.txt"); h = r.ready(ann, t)["head"]; ann.must("PATCH", "/api/org", {"passkey_approvals": True})
                rep.case("a team that asks for passkeys: a sign-in alone does not approve", ann.approve(t, h).code == "passkey_needed"); bad = ann.post(f"/api/tasks/{t}/approve", {"head": h, "passkey": {"id": "x", "response": {}}}); rep.case("a team that asks for passkeys: a made-up one is refused", bad.status in (400, 401, 403), bad); time.sleep(.3); rep.case("a team that asks for passkeys: nothing merged", tip(p) == old)
            finally: Person.host = "127.0.0.1"
