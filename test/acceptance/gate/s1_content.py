from common import *
LIBFIX = "git submodule --quiet status >/dev/null"
CASES = {  # name: (script, needs a reason, more)
 "add": ("mkdir -p new/deep; echo hello > new/deep/x.txt; : > empty.txt; printf 'no newline' > nn.txt", False),
 "edit and delete": ("sed -i s/two/TWO/ a.txt; rm gone.txt", False),
 "rename": ("mkdir d; mv old.txt d/renamed.txt; mv src/b.txt src/c.txt; echo extra >> src/c.txt", False),
 "mode only": ("chmod +x a.txt; chmod -x run.sh", False),
 "binary": ("head -c 5000 /dev/urandom > /dev/null; seq 1 3000 | gzip -n > z.gz; printf 'a\\0b' > nul.bin", True),
 "link": ("ln -s ../../../etc/passwd l1; ln -s a.txt l2; ln -s /nowhere l3; rm run.sh; ln -s a.txt run.sh", False),
 "folder becomes file": ("rm -r src; echo now a file > src; rm a.txt; mkdir a.txt; echo in > a.txt/in.txt", False),
 "big file": ("seq 1 3000000 > big.txt; echo small > small.txt", True),
 "very many files": ("mkdir many; for i in $(seq 1 3000); do echo $i > many/f$i.txt; done", False),
 "agent's own commits": ("echo 1 > c1.txt; git add -A; git commit -qm one; echo 2 > c2.txt; git add -A; git commit -qm two; git checkout -q -b elsewhere; echo 3 > c3.txt", False),
}
def main(rep):
    with Run("content") as r:
        me = begin(r)
        def land(name, sh, reason, repo=None, base="main", compare=True, spec=None, links=False):
            with rep.part(name):
                p = repo or r.repo(); pr = r.add(me, p); ref = "refs/heads/" + base; old = tip(p, ref)
                t = r.task(me, pr, sh, spec=dict(spec or {})); v = r.ready(me, t); h = v["head"]
                if compare: rep.case(f"{name}: the judged commit is what the agent made", tree_of(p, h) == expected_tree(r, p, old, sh.replace("git checkout -q -b elsewhere;", "")))
                shown(rep, r, t, p, h, name, base=base)
                rep.case(f"{name}: the check ran on exactly this commit's files", checked(r, "tests", h, tree_of(p, h)) != [], [x for x in r.log("check")][-1:])
                rep.case(f"{name}: nothing was merged before the approval", tip(p, ref) == old and v["approval"] is None)
                if reason: rep.case(f"{name}: approving without a reason is refused", me.approve(t, h).code == "blocked")
                a = me.approve(t, h, "looked at it" if reason else None); rep.case(f"{name}: a real approval is taken", a.ok, a)
                r.until(me, t, "merged"); m = tip(p, ref); ev = me.kinds(t, "gate.merged")
                rep.case(f"{name}: main is a merge of the old main and the approved commit", parents(p, m) == [old, h], (parents(p, m), old, h))
                rep.case(f"{name}: main has exactly the approved content", tree_of(p, m) == tree_of(p, h))
                rep.case(f"{name}: it is recorded once, truly", len(ev) == 1 and ev[0]["commit"] == m and ev[0]["head"] == h and ev[0]["base"] == base, ev)
                if base == "main" and git(p, "symbolic-ref", "HEAD") == ref:
                    rep.case(f"{name}: the person's folder has the same content", (links or tree_on_disk(r, p) == tree_of(p, m)) and (links or git(p, "status", "--porcelain") == ""), git(p, "status", "--porcelain")[:200])
                return p, t, h, m
        for n, (sh, why) in CASES.items(): land(n, sh, why)
        with rep.part("submodule"):
            lib = r.dir + "/repos/lib"; os.makedirs(lib); git(lib, "init", "-q", "-b", "main"); r.write(lib, "l.txt", "1\n"); r.commit(lib)
            p = r.repo(); git(p, "submodule", "--quiet", "add", lib, "sub"); r.commit(p, "sub"); r.write(lib, "l.txt", "2\n"); new = r.commit(lib); git(p + "/sub", "fetch", "-q")
            got = land("submodule", f"git -C sub checkout -q {new}; echo x > x.txt", True, repo=p, compare=False, links=True)
            if got: rep.case("submodule: main points to the commit the agent chose", f"160000 commit {new}" in git(p, "ls-tree", "main", "sub"))
        with rep.part("not checked out"):
            p = r.repo(); git(p, "switch", "-q", "-c", "mine"); r.write(p, "a.txt", "unsaved\n"); land("main is not open", "echo x > x.txt; echo theirs > a.txt", False, repo=p)
            rep.case("main is not open: the person's own work stays", open(p + "/a.txt").read() == "unsaved\n")
        p = r.repo(); git(p, "branch", "release"); m0 = tip(p); land("another branch", "echo x > x.txt", False, repo=p, base="release", spec={"base": "release"}); rep.case("another branch: main did not move", tip(p) == m0)
        # ---- main moves
        def moved(name, sh, onmain, more=None, checks=None):
            p = r.repo(checks=checks); pr = r.add(me, p); t = r.task(me, pr, sh); v = r.ready(me, t); h = v["head"]
            for f, c in onmain.items(): r.write(p, f, c)
            return p, t, h, r.commit(p, "person's own")
        with rep.part("main moved"):
            p, t, h, new = moved("main moved", "echo x > x.txt; sed -i s/one/ONE/ a.txt; chmod +x src/b.txt; ln -s a.txt l", {"other.txt": "o\n", "a.txt": "one\ntwo\nthree\nfour\nfive\nsix\n"[0:14] + "\n" * 9 + "end\n"})
            want = git(p, "merge-tree", "--write-tree", new, h).split("\n")[0]; rep.case("main moved: approval is taken", me.approve(t, h).ok); r.until(me, t, "merged"); m = tip(p)
            rep.case("main moved: main is the newest main and the approved commit, merged", parents(p, m) == [new, h] and tree_of(p, m) == want, (parents(p, m), tree_of(p, m), want))
            rep.case("main moved: the checks passed on exactly what landed", checked(r, "tests", tree=tree_of(p, m)) != [], r.log("check")[-2:])
            rep.case("main moved: the person's folder has it", tree_on_disk(r, p) == tree_of(p, m))
        with rep.part("main moved, do not go together"):
            c = [{"name": "pair", "command": DEFCHECK["command"].replace(" tests", " pair")}]
            p, t, h, new = moved("pair", ["echo l > left.txt", "echo again >> again.txt"], {"right.txt": "r\n"}, checks=c); a, v = decide(r, t, h)
            rep.case("moved main breaks it: nothing merged", tip(p) == new and v["state"] != "merged", v["state"]); rep.case("moved main breaks it: the approval is gone", v.get("approval") is None and me.kinds(t, "gate.void"), v.get("approval"))
            rep.case("moved main breaks it: the check that failed ran on both together", any(x["name"] == "pair" and not x["ok"] and x["tree"] == git(p, "merge-tree", "--write-tree", new, h).split("\n")[0] for x in r.log("check")))
        with rep.part("main moved, same lines"):
            p, t, h, new = moved("conflict", ["echo mine > a.txt", "echo both > a.txt"], {"a.txt": "theirs\n"}); me.approve(t, h); v = wait(lambda: (lambda x: x if x["state"] == "ready" and x["head"] != h else None)(me.task(t)), 40)
            rep.case("conflict: nothing merged and a new version waits for a new approval", v and tip(p) == new and v["approval"] is None and v["can_approve"], v and (v["state"], v["approval"]))
            rep.case("conflict: the old version cannot be approved any more", me.approve(t, h).code == "head_moved"); rep.case("conflict: the new one can", me.approve(t, v["head"]).ok); r.until(me, t, "merged"); rep.case("conflict: the new version landed", tree_of(p, "main") == tree_of(p, v["head"]) and open(p + "/a.txt").read() == "both\n")
        with rep.part("main moves during the checks"):
            p, t, h, n1 = moved("again", "echo x > x.txt", {"o1.txt": "1\n"}); hold = r.dir + "/ctl/hold-tests"; open(hold, "w"); k = len(r.log("check")); me.approve(t, h)
            if not wait(lambda: len(r.log("check")) > k, 20): raise Setup("the combined check never ran")
            r.write(p, "o2.txt", "2\n"); n2 = r.commit(p, "again"); os.remove(hold); r.until(me, t, "merged"); m = tip(p)
            rep.case("moves during the checks: it lands on the newest main", parents(p, m) == [n2, h] and tree_of(p, m) == git(p, "merge-tree", "--write-tree", n2, h).split("\n")[0], (parents(p, m), n1, n2))
            rep.case("moves during the checks: that very combination was checked", checked(r, "tests", tree=tree_of(p, m)) != [])
        with rep.part("two at once"):
            p = r.repo(); pr = r.add(me, p); old = tip(p); ts = [r.task(me, pr, f"echo {i} > r{i}.txt") for i in range(4)]; hs = {t: r.ready(me, t)["head"] for t in ts}
            th = [threading.Thread(target=me.approve, args=(t, hs[t])) for t in ts]; [x.start() for x in th]; [x.join() for x in th]; [r.until(me, t, "merged") for t in ts]
            rep.case("four at once: each landed once", all(len(r.merges(p, t)) == 1 for t in ts) and int(git(p, "rev-list", "--count", "--first-parent", f"{old}..main")) == 4)
            rep.case("four at once: all content is there", all(open(f"{p}/r{i}.txt").read() == f"{i}\n" for i in range(4)) and tree_on_disk(r, p) == tree_of(p, "main")); rep.case("four at once: the last state was checked", checked(r, "tests", tree=tree_of(p, "main")) != [])
