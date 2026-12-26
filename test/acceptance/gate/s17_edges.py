"""Rare moments of the repair, each made on purpose."""
from common import *
import hashlib
from s5_once import traps, trap, FF
from s11_repair import CHANGE
OLD = b"one\ntwo\nthree\n"
def main(rep):
    case = rep.case
    with Run("edges") as r:
        class Early:  name = "up" if MODE == "up" else "m1"
        r.main = Early; traps(r); begin(r); ctl = r.dir + "/ctl"; then = ctl + "/then.sh"; E = {"PATH": "/usr/bin:/bin", "HOME": r.dir + "/user"}
        G = lambda p, *a: subprocess.run([GIT, "-C", p, *a], capture_output=True, text=True, env=E).stdout; rd = lambda f: open(f, "rb").read() if os.path.isfile(f) else None
        def prep(sh=CHANGE):
            for f in os.listdir(ctl): (f.startswith("git-") or f == "then.sh") and os.remove(f"{ctl}/{f}")
            me = r.me; p = r.repo(); pr = r.add(me, p); t = r.task(me, pr, sh); return me, p, t, r.ready(me, t)["head"]
        def rest(me, t): wait(lambda: (lambda x: x["state"] in ("merged", "failed", "waiting") or x["state"] == "ready" and me.kinds(t, "gate.refused"))(me.task(t)), 60); time.sleep(3); return me.task(t)
        def later(pat, cmd):  # a rule that waits until it is moved into place
            f = f"{ctl}/git-9.rule"; open(f + "x", "w").write(f"{pat}\nafter\n{cmd}\n"); return f"mv {f}x {f}", f + ".hit"
        with rep.part("old text back"):
            me, p, t, h = prep(); old = rd(p + "/a.txt"); go, hit = later("diff-tree -r --raw", f"cp {ctl}/old {p}/a.txt"); open(ctl + "/old", "wb").write(old); trap(r, FF, "after", go); me.approve(t, h); v = rest(me, t)
            case("right after a good merge he puts the old text back: (he really did)", os.path.exists(hit)); case("right after a good merge he puts the old text back: it stays", v["state"] == "merged" and rd(p + "/a.txt") == old, (v["state"], v["reason"], rd(p + "/a.txt")))
        with rep.part("deleted after"):
            me, p, t, h = prep(); go, hit = later("diff-tree -r --raw", f"rm {p}/a.txt"); trap(r, FF, "after", go); me.approve(t, h); v = rest(me, t)
            case("right after a good merge he deletes a file: (he really did)", os.path.exists(hit)); case("right after a good merge he deletes a file: it stays deleted", v["state"] == "merged" and not os.path.exists(p + "/a.txt"), (v["state"], v["reason"]))
        with rep.part("shortened after git ended"):
            me, p, t, h = prep(); open(ctl + "/short", "wb").write(OLD.replace(b"one", b"ONE")[:8]); go, hit = later("diff-tree -r --raw", f"cp {ctl}/short {p}/a.txt"); open(then, "w").write(go + "\n"); trap(r, FF, "after", f"alone {p}/m/700"); me.approve(t, h); v = rest(me, t)
            case("he shortens a file after git had ended: (he really did)", os.path.exists(hit)); case("he shortens a file after git had ended: it stays in its place", rd(p + "/a.txt") == b"ONE\ntwo\n", (v["reason"][-300:], rd(p + "/a.txt")))
        with rep.part("sparse"):
            nm = "only part of the files are out, killed right after git ended"; me, p, t, h = prep("echo z >> src/b.txt; echo n > src/n.txt; echo x > x.txt"); G(p, "sparse-checkout", "set", "--no-cone", "/*", "!/src/"); out = os.path.exists(p + "/src/b.txt"); trap(r, FF, "after"); me.approve(t, h)
            if not wait(lambda: not r.main.alive(), 30): raise Setup("it was not killed")
            me = restart(r); v = rest(me, t); case(f"{nm}: merged, and what he left out stays out", v["state"] == "merged" and not out and os.path.exists(p + "/x.txt") and not os.path.exists(p + "/src"), (v["state"], v["reason"], out, os.listdir(p))); case(f"{nm}: git status is clean", not G(p, "status", "--porcelain"), G(p, "status", "--porcelain")[:300])
        with rep.part("empty folders"):
            me, p, t, h = prep("mkdir m; for i in $(seq 1 1500); do seq 1 200 > m/$i; done; rm old.txt; mkdir -p old.txt/deep; echo x > old.txt/deep/x"); old = rd(p + "/old.txt"); assert old; open(then, "w").write(f"rm -rf {p}/old.txt; mkdir -p {p}/old.txt/deep\n"); trap(r, FF, "after", f"alone {p}/m/700"); me.approve(t, h); v = rest(me, t)
            case("git had only made the empty folders where a file was: the file is back", rd(p + "/old.txt") == old and not G(p, "status", "--porcelain"), (v["reason"][-300:], G(p, "status", "--porcelain")[:200]))
        for what in ("index.lock", "refs/heads/main.lock", "HEAD.lock"):
            nm = f"somebody else's {what} from before"
            with rep.part(nm):
                me, p, t, h = prep(); l = f"{p}/.git/{what}"; open(l, "w").write("not yours"); os.utime(l, (time.time() - 600,) * 2); me.approve(t, h); v = rest(me, t); case(f"{nm}: it stays", rd(l) == b"not yours", v["reason"][-300:]); st = G(p, "status", "--porcelain")
                case(f"{nm}: merged whole, or not and nothing touched", not st or v["state"] == "merged", (v["state"], st[:200])); os.path.exists(l) and os.remove(l)
                if v["state"] != "merged": time.sleep(3); v = me.task(t); me.approve(t, v["head"]); v = wait(lambda: (lambda x: x if x["state"] == "merged" else None)(me.task(t)), 30) or me.task(t); case(f"{nm}: gone, approved again: merged", v["state"] == "merged" and not G(p, "status", "--porcelain"), v["reason"])
        ids = set()
        with rep.part("the name of files moved aside"):
            me, p, t, h = prep(); trap(r, FF, "after", f"alone {p}/m/1400"); me.approve(t, h); end = time.time() + 30
            while time.time() < end and not ids: ids = {x.split("-")[1] for x in os.listdir(p) if x.startswith(".gatehouse-")}
            rest(me, t); case("(the name of files moved aside was seen)", bool(ids))
        for nm, aside, now, want in (("the old version", OLD, b"brand new words\n", b"brand new words\n"), ("the person's text", b"his earlier words\n", b"brand new words\n", b"brand new words\n"), ("the person's text, no other", b"his earlier words\n", None, b"his earlier words\n")):
            nm = f"killed with {nm} moved aside" + (", he writes the file anew" if now else "")
            with rep.part(nm):
                me, p, t, h = prep(); trap(r, FF, "after", f"during {p}/m/700"); me.approve(t, h)
                if not wait(lambda: not r.main.alive(), 30): raise Setup("it was not killed")
                f = f"{p}/.gatehouse-{ids.copy().pop()}-{hashlib.sha256(b'a.txt').hexdigest()[:16]}.old"; open(f, "wb").write(aside); os.remove(p + "/a.txt"); now and open(p + "/a.txt", "wb").write(now); me = restart(r); v = rest(me, t)
                case(f"{nm}: his newest text is in its place", rd(p + "/a.txt") == want, (v["reason"][-300:], rd(p + "/a.txt"))); case(f"{nm}: nothing of ours is left", not os.path.exists(f))
                if aside != OLD and now: at = [f"{a}/{x}" for a, _, c in os.walk(r.dir) if "/kept/" in a for x in c if x == "a.txt"]; case(f"{nm}: the earlier one is kept and named", any(rd(x) == aside and x.split("/kept/")[1].split("/")[0] in v["reason"] for x in at) and "a.txt" in v["reason"], (at, v["reason"][-400:]))
