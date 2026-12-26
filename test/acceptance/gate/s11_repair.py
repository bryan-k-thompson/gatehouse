"""The machine dies while git is writing the merge into the person's folder. Then the person works on, in many ways, before it is started again."""
from common import *
from s5_once import traps, trap, FF
CHANGE = "mkdir m; for i in $(seq 1 1500); do seq 1 200 > m/$i; done; rm gone.txt; sed -i s/one/ONE/ a.txt; sed -i 's/^b$/B/' src/b.txt; chmod +x old.txt"
def main(rep):
    case = rep.case
    with Run("repair") as r:
        class Early:  name = "up" if MODE == "up" else "m1"
        r.main = Early; traps(r); begin(r); G = lambda p, *a: subprocess.run([GIT, "-C", p, *a], capture_output=True, text=True, env={"PATH": "/usr/bin:/bin", "HOME": r.dir + "/user"})
        W = lambda p, f, c: r.write(p, f, c)
        def unlock(p): os.path.exists(p + "/.git/index.lock") and os.remove(p + "/.git/index.lock")  # as a person does whom git tells to
        # name: (what the person does; the files that are his from then on, and what has to be in them)
        ways = {"nothing": (lambda p: None, {}),
            "a file of his own, not saved in git": (lambda p: W(p, "mine.txt", "my notes\n"), {"mine.txt": "my notes\n"}),
            "edits a file that the merge changes": (lambda p: W(p, "a.txt", "my own words\n"), {"a.txt": "my own words\n"}),
            "edits a file that the merge adds": (lambda p: W(p, "m/1", "my own m1\n"), {"m/1": "my own m1\n"}),
            "makes the file again that the merge deletes": (lambda p: W(p, "gone.txt", "mine now\n"), {"gone.txt": "mine now\n"}),
            "commits one file": (lambda p: (unlock(p), W(p, "mine.txt", "kept\n"), G(p, "add", "mine.txt"), G(p, "commit", "-qm", "own", "--", "mine.txt")), {"mine.txt": "kept\n"}),
            "commits everything, half merge and all": (lambda p: (unlock(p), W(p, "mine.txt", "kept\n"), G(p, "add", "-A"), G(p, "commit", "-qm", "all")), {"mine.txt": "kept\n"}),
            "commits his own version of a file of the merge": (lambda p: (unlock(p), W(p, "a.txt", "committed words\n"), G(p, "add", "a.txt"), G(p, "commit", "-qm", "own a", "--", "a.txt")), {}),
            "switches to another branch": (lambda p: (unlock(p), G(p, "switch", "-qf", "-c", "side"), W(p, "side.txt", "s\n"), G(p, "add", "side.txt"), G(p, "commit", "-qm", "side", "--", "side.txt")), {"side.txt": "s\n"}),
            "puts his work aside (stash)": (lambda p: (unlock(p), W(p, "old.txt", "stashed words\n"), G(p, "stash", "-u")), {}),
            "throws the half away (reset and clean)": (lambda p: (unlock(p), G(p, "reset", "-q", "--hard"), G(p, "clean", "-qfd")), {})}
        for n in (1, 700, 1499):
            for name, (act, mine) in ways.items():
                if n != 700 and name not in ("nothing", "edits a file that the merge changes", "commits everything, half merge and all"): continue
                nm = f"killed at file {n}, then he {name}" if name != "nothing" else f"killed at file {n}"
                with rep.part(nm):
                    me = r.me; p = r.repo(); pr = r.add(me, p); t = r.task(me, pr, CHANGE); h = r.ready(me, t)["head"]; old = tip(p); f = trap(r, FF, "after", f"during m/{n}"); me.approve(t, h)
                    if not wait(lambda: not r.main.alive(), 30): raise Setup("it was not killed")
                    time.sleep(.1); mid = len(os.listdir(p + "/m")) if os.path.isdir(p + "/m") else 0; moved = tip(p) != old; act(p); his = tip(p, "HEAD"); hist = G(p, "rev-list", "--all").stdout.split(); me = restart(r)
                    v = wait(lambda: (lambda x: x if x["state"] in ("merged", "ready", "failed", "waiting") else None)(me.task(t)), 60) or me.task(t); time.sleep(.4); m = r.merges(p, t); st = G(p, "status", "--porcelain").stdout.split("\n")[:4]
                    print(f"  note: {nm}: {mid} files written, main moved={moved} -> {v['state']}: {v['reason'][:150]} | status: {st}")
                    case(f"{nm}: his own words are still there", all(os.path.exists(f"{p}/{x}") and open(f"{p}/{x}").read() == y for x, y in mine.items()) and (name[:7] != "commits" or "his own version" not in name or "committed words\n" in G(p, "show", his + ":a.txt").stdout), {x: os.path.exists(f"{p}/{x}") and open(f"{p}/{x}").read()[:60] for x in mine})
                    case(f"{nm}: no commit of his is lost", all(G(p, "cat-file", "-e", c).returncode == 0 for c in hist) and (G(p, "merge-base", "--is-ancestor", his, "main").returncode == 0 or G(p, "merge-base", "--is-ancestor", his, "HEAD").returncode == 0))
                    if "stash" in name: case(f"{nm}: what he put aside is there", "stashed words" in G(p, "show", "stash@{0}:old.txt").stdout, G(p, "stash", "list").stdout)
                    case(f"{nm}: merged once and said so, or not and said so", len(m) == (v["state"] == "merged") and (v["state"] == "merged" or len(v["reason"]) > 20), (len(m), v["state"], v["reason"]))
                    # what is in his folder is what the folder's own commit holds, but for his own edits
                    d = [x[3:] for x in G(p, "status", "--porcelain", "-uall").stdout.split("\n") if x]; case(f"{nm}: nothing half done is left in his folder", all(x in mine for x in d), d[:6])
                    if v["state"] != "merged" and v["head"]:
                        for x in list(mine) if name.startswith(("edits", "makes")) else []: G(p, "checkout", "--", x) if G(p, "ls-files", "--", x).stdout else os.remove(f"{p}/{x}")
                        a, w = decide(r, t, v["head"], None if v["can_approve"] else "seen"); case(f"{nm}: approving again works or says why not", w["state"] == "merged" and len(r.merges(p, t)) == 1 or len(w["reason"]) > 20, (a, w["state"], w["reason"])); print(f"  note: {nm}: approved again -> {w['state']}: {w['reason'][:140]}")
