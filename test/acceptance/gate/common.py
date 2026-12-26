from gk import *
MODE = os.environ.get("GATE_MODE", "up")
def begin(r):
    """Both ways to run it: one process, or a team hub with a joined machine. r.main is the process that merges."""
    if MODE == "up": return r.up()
    r.me = r.serve(); r.main = r.machine(r.me); r.runner = r.main.id; return r.me
def restart(r):
    r.main.stop(); r.main.start(["up", "--port", str(r.port), "--no-open"] if MODE == "up" else ["join"])
    if MODE == "up": r.me = r.sign_in()
    if not wait(lambda: any(x["id"] == r.runner and x["online"] for x in r.me.must("GET", "/api/state")["runners"]), 30): raise Setup("machine did not come back")
    return r.me

def tmp(r, n="x"): return f"{r.dir}/tmp/{n}-{RNG.randrange(10**9)}"
def tree_on_disk(r, repo, links=False):
    """The tree of the files as they lie in the person's folder, whatever git's index says."""
    e = {"GIT_INDEX_FILE": tmp(r)}; git(repo, "read-tree", "HEAD", env=e); git(repo, "add", "-A", "-f", env=e); return git(repo, "write-tree", env=e)
def expected_tree(r, repo, base, sh):
    """What the same script makes of the same base in a clone of ours, so not told by the product."""
    d = tmp(r, "want"); git(r.dir, "clone", "-q", "--no-hardlinks", repo, d); git(d, "checkout", "-q", "--detach", base)
    p = subprocess.run(["bash", "-c", sh], cwd=d, env={"PATH": "/usr/bin:/bin", "RUN": r.dir, "HOME": r.dir + "/user"}, capture_output=True)
    git(d, "add", "-A"); t = git(d, "write-tree"); shutil.rmtree(d); return t
def tip(repo, ref="refs/heads/main"): return git(repo, "rev-parse", ref)
def parents(repo, c): return git(repo, "rev-list", "--parents", "-n1", c).split()[1:]
def checked(r, name, head=None, tree=None): return [x for x in r.log("check") if x["name"] == name and x["ok"] and (head is None or x["head"] == head) and (tree is None or x["tree"] == tree)]
def settled(r, t, secs=1.0):
    """Give a wrong merge the time to happen: until the task rests in a state that is not on its way to a merge."""
    wait(lambda: r.me.task(t).get("state") not in ("merging", "checking", "review", "working"), 40); time.sleep(secs * 0.3); return r.me.task(t)

def decide(r, t, head, why=None, secs=40):
    """Approve, wait until the machine has really dealt with it, then until the task rests. Gives the hub's answer and the task."""
    n = lambda: sum(e["kind"] in ("gate.approved", "gate.refused") for e in r.me.events(t)); k = n(); a = r.me.approve(t, head, why)
    if a.ok and not wait(lambda: n() > k, 20): raise Setup("the machine never answered the approval")
    return a, settled(r, t)

def shown(rep, r, t, repo, h, name, bytes_ok=True, base="main"):
    me = r.me; d = me.diff(t); mb = git(repo, "merge-base", tip(repo, "refs/heads/" + base), h); real = changed_paths(repo, mb, h); v = me.task(t)
    dec = lambda b: b.decode("utf-8", "replace")
    said = {f["path"] for f in d["files"]} | {f["old_path"] for f in d["files"] if f["status"] == "renamed"}; want = {dec(x) for x in real}
    rep.case(f"{name}: the page's answer is for the approved commit", d["head"] == h and d["base"] == mb, (d["head"], d["base"], h, mb))
    rep.case(f"{name}: every changed path is listed", want <= said, f"missing {sorted(want - said)[:5]} of {len(want)}")
    rep.case(f"{name}: no path is listed that did not change", said <= want, sorted(said - want)[:5])
    text = "\n".join(v["blockers"]); hidden = [f for f in d["files"] if f.get("unseen")]
    one = lambda s: " ".join("".join(c if c.isprintable() and not c.isspace() else " " for c in s).split())[:150]
    rep.case(f"{name}: what is not shown needs a written reason", all(one(f["path"]) in text for f in hidden) and not (hidden and v["can_approve"]), ([f["path"] for f in hidden][:5], v["blockers"][:5]))
    # The patches, put on the base by git, must give exactly the approved files.
    e = {"GIT_INDEX_FILE": tmp(r)}; git(repo, "read-tree", mb, env=e); seen = [f for f in d["files"] if not f.get("unseen")]; ok, why = True, ""
    if seen and bytes_ok:
        try:
            git(repo, "apply", "--cached", "--whitespace=nowarn", "--unidiff-zero", "-", inp="".join(f["patch"] + ("" if f["patch"].endswith("\n") else "\n") for f in seen).encode(), env=e)
            now = {l.split(b"\t", 1)[1]: l.split(b"\t", 1)[0].split() for l in git(repo, "ls-files", "-s", "-z", env=e, raw=True).split(b"\0") if l}
            names = {f["path"] for f in seen} | {f["old_path"] for f in seen if f["status"] == "renamed"}
            for p, (a, b) in real.items():
                if dec(p) in names:
                    x = now.get(p); y = b.split() if b else None
                    if (x and (x[0], x[1])) != (y and (y[0], y[2])): ok, why = False, f"{p}: shown gives {x}, approved is {y}"
        except RuntimeError as err: ok, why = False, err
        rep.case(f"{name}: the shown patches are the approved content", ok, why)
    return d, v
