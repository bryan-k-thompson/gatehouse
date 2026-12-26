from common import *
FF, REF, CT = "merge -q --ff-only", "update-ref -m gatehouse: merge refs/heads/main", "commit-tree"
def traps(r):
    open(r.dir + "/bin/git", "w").write(open(HERE + "/shim.sh").read().replace("RUNDIR", r.dir).replace("MAIN", r.main.name)); os.chmod(r.dir + "/bin/git", 0o755)
def trap(r, pat, when, cmd=None):
    cmd = cmd or f"kill -9 $(cat {r.dir}/{r.main.name}.pid); exit 9"; f = f"{r.dir}/ctl/git-{RNG.randrange(10**6)}.rule"; open(f + "t", "w").write(f"{pat}\n{when}\n{cmd}\n"); os.replace(f + "t", f); return f
HALF = []
def ended(me, t):
    """Merged, or given up with a reason since the approval. Never a glimpse of the state from before it."""
    return wait(lambda: (lambda x: x if x["state"] in ("merged", "failed", "waiting") or x["state"] == "ready" and me.kinds(t, "gate.refused") else None)(me.task(t)), 60) or me.task(t)
def main(rep):
    case = rep.case
    with Run("once") as r:
        class Early:  name = "up" if MODE == "up" else "m1"
        r.main = Early; traps(r); begin(r)
        def die(name, sh, pat, when, cmd=None, person=None, open_=True, moved=False):
            """Approve, die at the trap, let the person do something, start again: it has to be on main once, and right."""
            with rep.part(name):
                me = r.me; p = r.repo(); pr = r.add(me, p); t = r.task(me, pr, sh); h = r.ready(me, t)["head"]
                if not open_: git(p, "switch", "-q", "-c", "mine")
                if moved: r.write(p, "o.txt", "o\n"); r.commit(p)
                old = tip(p); f = trap(r, pat, when, cmd); me.approve(t, h)
                if not wait(lambda: not r.main.alive(), 25): raise Setup("the trap did not kill it; hit: %s" % os.path.exists(f + ".hit"))
                time.sleep(0.1); mid = tip(p); HALF.append((name, mid != old, len(os.listdir(p + "/m")) if os.path.isdir(p + "/m") else 0)); late = person and person(p); me = restart(r); v = ended(me, t); case(f"{name}: it is merged, and the board says so", v["state"] == "merged", (v["state"], v["reason"]))
                if v["state"] != "merged": return mid != old
                m = r.merges(p, t); ev = me.kinds(t, "gate.merged")
                case(f"{name}: one merge", len(m) == 1 and len(ev) == 1 and ev[0]["commit"] == m[0], (m, ev)); par = parents(p, m[0])
                case(f"{name}: of the old main and the approved commit", par[1:] == [h] and (par[0] == old or late and par[0] in (old, late)), (par, old, h)); case(f"{name}: with the right content", tree_of(p, m[0]) == git(p, "merge-tree", "--write-tree", par[0], h).split("\n")[0])
                if late: case(f"{name}: the person's own commit is kept", git(p, "merge-base", "--is-ancestor", late, "main", ok=True))
                if open_: case(f"{name}: the person's folder is whole", tree_on_disk(r, p) == tree_of(p, "main") and git(p, "status", "--porcelain") == "", git(p, "status", "--porcelain")[:300])
                case(f"{name}: approving again is refused", me.approve(t, h).code == "already_approved"); now = tip(p); me = restart(r); time.sleep(.3); case(f"{name}: and nothing more after another restart", tip(p) == now and me.task(t)["state"] == "merged"); return mid != old
        one = "echo x > x.txt; sed -i s/one/ONE/ a.txt; rm gone.txt; chmod +x a.txt"; own = lambda p: (r.write(p, "mine.txt", "m\n"), r.commit(p, "person's"))[1]
        die("killed before the merge commit is made", one, CT, "before"); die("killed after the merge commit is made", one, CT, "after")
        die("killed before main moves", one, FF, "before"); hit = die("killed after main moved", one, FF, "after"); case("(killed after main moved: it really had)", hit)
        die("killed before main moves, main not open", one, REF, "before", open_=False); hit = die("killed after main moved, main not open", one, REF, "after", open_=False); case("(main not open: it really had moved)", hit)
        die("killed after main moved, then the person commits", one, FF, "after", person=own); die("killed before main moves, then the person commits", one, FF, "before", person=own); die("main had moved, killed after the merge", one, FF, "after", moved=True)
        many = "mkdir m; for i in $(seq 1 1500); do seq 1 200 > m/$i; done; rm gone.txt; sed -i s/one/ONE/ a.txt"
        for n in (3, 1200, 700): die(f"git killed too, when it had written file {n}", many, FF, "after", cmd=f"during m/{n}")
        halves = [x for x in HALF if "git killed too" in x[0]]; print("  note: when git was killed too (main had moved, files of 1500 written):", [x[1:] for x in halves]); case("(git was killed in the middle at least once)", any(0 < x[2] < 1500 for x in halves), halves)
        with rep.part("main moves at the last moment"):
            me = r.me; p = r.repo(); pr = r.add(me, p); t = r.task(me, pr, one); h = r.ready(me, t)["head"]; old = tip(p)
            trap(r, FF, "before", f"cd {p}; echo o > late.txt; /usr/bin/git add -A; /usr/bin/git -c user.name=a -c user.email=a@b commit -qm late"); me.approve(t, h); r.until(me, t, "merged"); m = tip(p); late = parents(p, m)[0]
            case("main moves at the last moment: nothing of it is lost and the combination was checked", late != old and os.path.exists(p + "/late.txt") and parents(p, m) == [late, h] and checked(r, "tests", tree=tree_of(p, m)) != [] and tree_of(p, m) == git(p, "merge-tree", "--write-tree", late, h).split("\n")[0], (late, old))
        with rep.part("main moves at the last moment, not open"):
            me = r.me; p = r.repo(); pr = r.add(me, p); t = r.task(me, pr, one); h = r.ready(me, t)["head"]; old = tip(p); git(p, "switch", "-q", "-c", "mine")
            trap(r, REF, "before", f"cd {p}; c=$(/usr/bin/git -c user.name=a -c user.email=a@b commit-tree main^{{tree}} -p main -m late); /usr/bin/git update-ref refs/heads/main $c"); me.approve(t, h); r.until(me, t, "merged"); m = tip(p); case("main moves at the last moment, not open: the person's commit is not lost", parents(p, m)[1] == h and parents(p, m)[0] != old and git(p, "log", "-1", "--format=%s", parents(p, m)[0]) == "late", parents(p, m))
        if MODE == "team":
            with rep.part("the hub is killed"):
                me = r.me; p = r.repo(); pr = r.add(me, p); t = r.task(me, pr, one); h = r.ready(me, t)["head"]; old = tip(p); a = me.approve(t, h); r.hub.stop(); time.sleep(.5); r.hub.start(["serve", "--port", str(r.port)]); wait(lambda: r.hub.out().find("Board:") >= 0); r.until(me, t, "merged"); time.sleep(.5)
                case("the hub is killed after the approval: one merge", a.ok and len(r.merges(p, t)) == 1 and parents(p, tip(p)) == [old, h] and me.approve(t, h).code == "already_approved")
    with Run("pulls") as r:
        open(r.dir + "/bin/gh", "w").write(f"#!/bin/sh\nexec {PY} {HERE}/gh.py {r.dir} \"$@\"\n"); os.chmod(r.dir + "/bin/gh", 0o755); o = r.dir + "/repos/origin.git"
        begin(r); knobs = lambda **k: (open(r.dir + "/ctl/gh.t", "w").write(json.dumps(dict(k, pid=r.main.name + ".pid"))), os.replace(r.dir + "/ctl/gh.t", r.dir + "/ctl/gh.json"))
        p = r.repo(merge="pull_request"); git(r.dir, "clone", "-q", "--bare", p, o); git(p, "remote", "add", "origin", o); git(p, "fetch", "-q", "origin"); git(p, "branch", "-q", "-u", "origin/main"); pr = r.add(r.me, p); O = lambda: tip(o)
        def far(f): d = tmp(r, "far"); git(r.dir, "clone", "-q", o, d); r.write(d, f, "far\n"); c = r.commit(d, "someone else's"); git(d, "push", "-q", "origin", "main"); return c
        asked = lambda h: [x for x in r.log("gh") if x["ev"] == "merge" and x["head"] == h]; done = lambda: len([x for x in r.log("gh") if x["ev"] == "merged"])
        def pull(name, k={}, base=None, die_=False, squash=False):
            with rep.part(name):
                me = r.me; t = r.task(me, pr, f"echo '{name}' > 'f{r.n}.txt'"); h = r.ready(me, t)["head"]; old = O(); n = done(); case(f"{name}: nothing is sent before the approval", h not in git(o, "for-each-ref", "--format=%(objectname)").split()); knobs(**k); me.approve(t, h)
                if die_:
                    if not wait(lambda: not r.main.alive(), 25): raise Setup("the stand-in did not kill it")
                    knobs(); me = restart(r)
                v = ended(me, t); m = O(); case(f"{name}: the board says what happened: merged", v["state"] == "merged", (v["state"], v["reason"], done() - n))
                if v["state"] != "merged": return
                case(f"{name}: one merge on the server", done() == n + 1 and int(git(o, "rev-list", "--count", "--first-parent", f"{old}..{m}")) == 1 and len(me.kinds(t, "gate.merged")) == 1); case(f"{name}: of exactly the approved commit", parents(o, m) == ([old] if squash else [old, h]) and tree_of(o, m) == tree_of(o, h), (parents(o, m), old, h))
                case(f"{name}: the server was told which commit", asked(h) and all(x["match"] == h for x in asked(h)), asked(h)); case(f"{name}: recorded truly", me.kinds(t, "gate.merged")[0]["commit"] == m and me.kinds(t, "gate.merged")[0]["head"] == h); case(f"{name}: approving again is refused", me.approve(t, h).code == "already_approved"); wait(lambda: tip(p) == m, 15); case(f"{name}: the person's own main follows", tip(p) == m and tree_on_disk(r, p) == tree_of(p, m))
        pull("pull request"); pull("pull request, squash only", dict(only="squash"), squash=True); pull("pull request, answer lost", dict(lose=True)); pull("pull request, killed before the host merges", dict(kill="before"), die_=True); pull("pull request, killed after the host merged", dict(kill="after"), die_=True)
        with rep.part("the host's checks"):
            me = r.me; t = r.task(me, pr, "echo r > red.txt"); h = r.ready(me, t)["head"]; old = O(); knobs(rollup=[{"name": "ci", "status": "COMPLETED", "conclusion": "FAILURE"}]); a, v = decide(r, t, h); wait(lambda: me.kinds(t, "gate.refused"), 20); time.sleep(.3); case("the host's own check is red: not merged", O() == old and not asked(h) and me.task(t)["state"] == "ready", me.task(t)["state"]); case("the host's own check is red: it needs a reason now", not me.task(t)["can_approve"] and me.approve(t, h).code == "blocked")
            knobs(rollup=[{"name": "ci", "status": "IN_PROGRESS", "conclusion": ""}]); k = len(r.log("gh")); me.approve(t, h, "known"); wait(lambda: len(r.log("gh")) > k + 1, 25); time.sleep(.5); case("the host's checks still run: not merged yet", O() == old and not asked(h) and me.task(t)["state"] == "merging", me.task(t)["state"])
            new = far("far.txt"); knobs(); r.until(me, t, "merged", secs=60); m = O(); case("the server's main moved meanwhile: the combination was checked first", parents(o, m) == [new, h] and checked(r, "tests", tree=tree_of(o, m)) != [], (parents(o, m), new))
        with rep.part("the server's main moved"):
            t = r.task(me, pr, "echo BAD > left2.txt; echo x > left.txt"); h = r.ready(me, t)["head"]; r.write(p, "x", "x"); os.remove(p + "/x"); d = tmp(r, "far"); git(r.dir, "clone", "-q", o, d); r.write(d, "z.txt", "BAD-CODE\n"); new = r.commit(d, "breaks"); git(d, "push", "-q", "origin", "main"); a, v = decide(r, t, h); case("the server's newest main breaks the checks: not merged", O() == new and not asked(h) and v["state"] != "merged", v["state"])
