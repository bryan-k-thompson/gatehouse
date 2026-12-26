"""Killed while a file is moved aside in the repair, in many tries: nothing of ours stays behind and no word is lost."""
from common import *
import sqlite3
from s5_once import traps, trap, FF
from s11_repair import CHANGE
def main(rep):
    case = rep.case; hits = {"old": 0, "new": 0, "none": 0}
    with Run("again") as r:
        class Early:  name = "up" if MODE == "up" else "m1"
        r.main = Early; traps(r); begin(r); G = lambda p, *a: subprocess.run([GIT, "-C", p, *a], capture_output=True, text=True, env={"PATH": "/usr/bin:/bin", "HOME": r.dir + "/user"}).stdout
        for n in range(8):
            nm = f"killed in the repair, try {n + 1}"
            with rep.part(nm):
                me = r.me; p = r.repo(); pr = r.add(me, p); t = r.task(me, pr, CHANGE); h = r.ready(me, t)["head"]; words = b"ONE\ntwo\n"
                trap(r, FF, "after", f"during {p}/m/1400"); me.approve(t, h)
                if not wait(lambda: not r.main.alive(), 30): raise Setup("it was not killed")
                time.sleep(.3); open(p + "/a.txt", "wb").write(words); r.main.start(["up", "--port", str(r.port), "--no-open"] if MODE == "up" else ["join"]); end = time.time() + 15; seen = ""
                while time.time() < end and not seen:  # the place of a.txt, src/b.txt and gone.txt, then m
                    for d in (p, p + "/src"):
                        for x in os.listdir(d):
                            if x.startswith(".gatehouse-") and (n % 2 or x.endswith(".old")): seen = x
                    if not n % 2 and n > 3 and not seen: seen = next((x for x in os.listdir(p + "/m") if x.startswith(".gatehouse-")), "") if os.path.isdir(p + "/m") else ""
                os.kill(r.main.p.pid, 9); r.main.p.wait(); left = [x for a, b, c in os.walk(p) for x in c if x.startswith(".gatehouse-")]; hits["old" if any(x.endswith(".old") for x in left) else "new" if left else "none"] += 1
                me = restart(r); v = wait(lambda: (lambda x: x if x["state"] in ("merged", "failed", "waiting") or x["state"] == "ready" and me.kinds(t, "gate.refused") else None)(me.task(t)), 60) or me.task(t); time.sleep(.6); v = me.task(t); st = G(p, "status", "--porcelain", "-uall").split("\n"); st = [x for x in st if x and x[3:] != "a.txt"]
                print(f"  note: {nm}: seen {seen[-24:]!r}, left {[x[-24:] for x in left]} -> {v['state']}: {v['reason'][:130]}")
                case(f"{nm}: nothing half done and nothing of ours is left", not st and not [x for a, b, c in os.walk(p) for x in c if x.startswith(".gatehouse-")], st[:4]); at = [f"{a}/{x}" for a, b, c in os.walk(r.dir + ("/home" if MODE == "up" else "/m1-home")) if "/kept/" in a for x in c if x == "a.txt"]
                case(f"{nm}: what he wrote is there, or kept and named", open(p + "/a.txt", "rb").read() == words or any(open(x, "rb").read() == words and x.split("/kept/")[1].split("/")[0] in v["reason"] for x in at) and ("a.txt" in v["reason"] or " more" in v["reason"]), (v["reason"], at))
        print("  note: what was there at the second kill:", hits); case("(it was killed at least once with a file moved aside)", hits["old"] > 0, hits)
