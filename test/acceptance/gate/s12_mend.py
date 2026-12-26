"""Git alone dies, or the disk fills up, while the person's folder is being updated. Gatehouse goes on living and has to put the folder right without taking anything of the person's. Run it under `unshare -m`: the small disk is a mount of its own."""
from common import *
from s5_once import traps, trap, FF
from s11_repair import CHANGE
AT = "it was as it was"
def main(rep):
    case = rep.case; E = {"PATH": "/usr/bin:/bin"}
    with Run("mend") as r:
        class Early:  name = "up" if MODE == "up" else "m1"
        disk = r.dir + "/repos"; os.makedirs(disk, exist_ok=True); own = subprocess.run(["mount", "-t", "tmpfs", "-o", "size=90m", "none", disk]).returncode == 0
        r.main = Early; traps(r); begin(r); G = lambda p, *a: subprocess.run([GIT, "-C", p, *a], capture_output=True, text=True, env={**E, "HOME": r.dir + "/user"}); W = r.write; then = r.dir + "/ctl/then.sh"
        def dirty(p): return [x[3:] for x in G(p, "status", "--porcelain", "-uall").stdout.split("\n") if x]
        def refused(me, t, n=0): return wait(lambda: (lambda x: x if len(me.kinds(t, "gate.refused")) > n and x["state"] == "ready" or x["state"] in ("merged", "failed", "waiting") else None)(me.task(t)), 60) or me.task(t)
        def prep(sh=CHANGE):
            if os.path.exists(then): os.remove(then)
            me = r.me; p = r.repo(); pr = r.add(me, p); t = r.task(me, pr, sh); return me, p, t, r.ready(me, t)["head"], tip(p)
        def again(nm, me, p, t, h, old, mine, base=None):
            """The person moves his own things away, approves again: once on main, all of it, folder whole."""
            for x in mine: G(p, "checkout", "--", x) if G(p, "ls-files", "--", x).stdout else os.path.exists(f"{p}/{x}") and os.remove(f"{p}/{x}")
            v = me.task(t); a, w = decide(r, t, v["head"], None if v["can_approve"] else "seen")
            if w["state"] == "ready" and w["head"] != h: a, w = decide(r, t, w["head"], None if w["can_approve"] else "seen")  # main has moved on: a new combination
            case(f"{nm}: approved again, it lands once and whole", w["state"] == "merged" and len(r.merges(p, t)) == 1 and dirty(p) == [] and len(os.listdir(p + "/m") if os.path.isdir(p + "/m") else []) in (0, 1500), (a, w["state"], w["reason"], dirty(p)[:4]))
        # ---- git alone is killed
        acts = {"": ("", {}), "he edits a file that the merge changes": ("echo my own words > a.txt", {"a.txt": "my own words\n"}), "he edits a file that the merge adds": ("echo my own > m/1", {"m/1": "my own\n"}), "he makes the deleted file again": ("echo mine now > gone.txt", {"gone.txt": "mine now\n"}), "he adds a file": ("echo notes > mine.txt", {"mine.txt": "notes\n"}),
            "he adds a file in the new folder": ("echo notes > m/mine.txt", {"m/mine.txt": "notes\n"}), "he commits a file of his": ("rm -f .git/index.lock; echo kept > mine.txt; git add mine.txt; git commit -qm own -- mine.txt", {"mine.txt": "kept\n"}), "he puts a folder in the place of a new file": ("rm -f m/2; mkdir m/2; echo notes > m/2/n", {"m/2/n": "notes\n"})}
        for n in ((1, 700, 1499) if not os.environ.get("QUICK") else ()):
            for name, (sh, mine) in acts.items():
                if n != 700 and name: continue
                nm = f"git alone killed at file {n}" + (", then " + name if name else "")
                with rep.part(nm):
                    me, p, t, h, old = prep(); trap(r, FF, "after", f"alone {p}/m/{n}")
                    if sh: open(then, "w").write(f"export HOME={r.dir}/user PATH=/usr/bin:/bin; cd {p}; {sh}\n")
                    me.approve(t, h); v = refused(me, t); time.sleep(.3); v = me.task(t); print(f"  note: {nm}: {v['state']}: {v['reason'][-170:]} | {dirty(p)[:4]}"); case(f"{nm}: the program lives on", r.main.alive() if hasattr(r.main, "alive") else True)
                    if v["state"] == "merged": case(f"{nm}: merged once and whole", len(r.merges(p, t)) == 1 and all(x in mine for x in dirty(p)), dirty(p)[:4]); continue
                    case(f"{nm}: not merged, and it says so", tip(p) == old or name.startswith("he commits") and not r.merges(p, t), v["reason"]); case(f"{nm}: nothing half done is left", all(x in mine for x in dirty(p)), dirty(p)[:6])
                    case(f"{nm}: his own words are still there", all(os.path.isfile(f"{p}/{f}") and open(f"{p}/{f}").read() == c for f, c in mine.items()), {f: os.path.isfile(f"{p}/{f}") and open(f"{p}/{f}").read()[:40] for f in mine})
                    if "folder" in name and "place" in name: shutil.rmtree(p + "/m/2", ignore_errors=True); mine = {}
                    if "commits" in name: mine = {}
                    again(nm, me, p, t, h, old, mine)
        # ---- killed right after a file's executable bit, git alone or both
        for who in ("alone", "during"):
            nm = f"the executable bit, {'git alone' if who == 'alone' else 'both'} killed"
            with rep.part(nm):
                me, p, t, h, old = prep("chmod +x old.txt; mkdir z; for i in $(seq 1 1500); do seq 1 200 > z/$i; done"); trap(r, FF, "after", f"{who} {p}/z/1"); me.approve(t, h)
                if who == "during": wait(lambda: not r.main.alive(), 30); half = dirty(p); me = restart(r); v = wait(lambda: (lambda x: x if x["state"] in ("merged", "failed") or me.kinds(t, "gate.refused") else None)(me.task(t)), 40) or me.task(t)
                else: v = refused(me, t)
                time.sleep(.3); print(f"  note: {nm}: {v['state']}: {v['reason'][-150:]} | {dirty(p)[:3]}"); case(f"{nm}: the folder is clean again", dirty(p) == [], dirty(p)[:4])
                if v["state"] != "merged": again(nm, me, p, t, h, old, {})
        with rep.part("the executable bit is the person's own"):
            me, p, t, h, old = prep(); trap(r, FF, "after", f"alone {p}/m/700"); os.chmod(p + "/run.sh", 0o755); me.approve(t, h); refused(me, t); time.sleep(.3); case("a file's executable bit that the person set, in a file the merge does not touch, stays", os.stat(p + "/run.sh").st_mode & 0o100 and dirty(p) == ["run.sh"], dirty(p)[:4])
        # ---- the disk fills up
        fill = lambda left: f"dd if=/dev/zero of={disk}/ballast bs=1024 count=$(( $(df --output=avail -k {disk} | tail -1) - {left} )) 2>/dev/null"
        free = lambda: os.path.exists(disk + "/ballast") and os.remove(disk + "/ballast")
        pend = {"": ({}, None), "he edits a changed file": ({"a.txt": "my own words\n"}, None), "he empties a changed file": ({"src/b.txt": ""}, None), "he shortens an added file": ({"m/1": "1\n2\n"}, None), "it is started again": ({}, "restart"), "he commits": ({}, "commit"), "he switches to another branch": ({}, "switch"), "he sets main to it himself": ({}, "merge")}
        if case("(a small disk of its own is there)", own): pass
        for left in (3000, 700, 60) if own else ():
            for name, (mine, act) in pend.items():
                if left != 60 and name: continue
                if os.environ.get("ONLY") and os.environ["ONLY"] not in name: continue
                nm = f"disk full with {left} kB left" + (", then " + name if name else "")
                with rep.part(nm):
                    me, p, t, h, old = prep(); trap(r, FF, "before", fill(left)); me.approve(t, h); v = refused(me, t); time.sleep(.5); v = me.task(t); half = dirty(p); q = G(p, "status", "--porcelain"); print(f"  note: {nm}: {v['state']}: {v['reason'][-330:]} | half: {len(half)} {q.stderr[:150]} files in m: {len(os.listdir(p + '/m')) if os.path.isdir(p + '/m') else None}")
                    case(f"{nm}: not merged, and it says so", tip(p) == old and v["state"] == "ready" and len(v["reason"]) > 40, v["reason"]); small = {f: c for f, c in mine.items()}
                    if left == 60: case(f"{nm}: (the folder is not put right yet, and it says so)", "half changed" in v["reason"], v["reason"][:200])
                    for f, c in small.items():
                        os.makedirs(os.path.dirname(f"{p}/{f}"), exist_ok=True); open(f"{p}/{f}", "w").write(c); os.sync() if False else None
                    if act == "restart": me = restart(r)
                    if act in ("commit", "switch", "merge"): os.truncate(disk + "/ballast", max(0, os.path.getsize(disk + "/ballast") - 400000))
                    if act == "commit": W(p, "mine.txt", "kept\n"); x = [G(p, "add", "mine.txt"), G(p, "commit", "-qm", "own", "--", "mine.txt")]; his = tip(p)
                    if act == "switch": x = G(p, "switch", "-qf", "-c", "side")
                    if act == "merge": free(); x = G(p, "reset", "-q", "--hard", h); W(p, "x", "1"); os.remove(p + "/x"); print("  note: his merge:", x.returncode, x.stderr[:300], tip(p) == h)
                    time.sleep(2.5); free(); ok = wait(lambda: all(x in mine for x in dirty(p)), 15); time.sleep(2.5); v = me.task(t); print(f"  note: {nm}, room again: {v['state']}: {v['reason'][-200:]} | {dirty(p)[:3]}")
                    case(f"{nm}: with room again nothing half done is left", ok, dirty(p)[:5]); case(f"{nm}: what he wrote meanwhile stays", all(os.path.exists(f"{p}/{f}") and open(f"{p}/{f}").read() == c for f, c in mine.items()), {f: os.path.exists(f"{p}/{f}") and open(f"{p}/{f}").read()[:40] for f in mine})
                    case(f"{nm}: and the page no longer says it is half done", "half changed" not in v["reason"], v["reason"])
                    if act == "commit": case(f"{nm}: his commit is kept", G(p, "merge-base", "--is-ancestor", his, "main").returncode == 0 and his != old)
                    if act == "merge": case(f"{nm}: his own merge stays", G(p, "merge-base", "--is-ancestor", h, "main").returncode == 0 and dirty(p) == [], me.task(t)["reason"]); continue
                    if act == "switch": G(p, "switch", "-q", "main")
                    again(nm, me, p, t, h, old, mine); shutil.rmtree(p)
        with rep.part("too little room from the start"):
            if own: me, p, t, h, old = prep(); subprocess.run(["bash", "-c", fill(1500)]); n = 0; me.approve(t, h); v = refused(me, t); case("too little room from the start: nothing is touched, and it says so", tip(p) == old and dirty(p) == [] and "room" in v["reason"], v["reason"]); free(); again("too little room from the start", me, p, t, h, old, {})
        # ---- git has written every file and its index, and only then cannot move the branch
        for name, act in (("", ""), (", he had staged the same text before", "sed -i s/one/ONE/ a.txt; git add a.txt")):
            nm = "the branch is locked at the last moment" + name
            with rep.part(nm):
                if own: free(); [shutil.rmtree(f"{disk}/{x}") for x in os.listdir(disk)]
                me, p, t, h, old = prep(); act and subprocess.run(["bash", "-c", act], cwd=p, env=E, check=True); st0 = G(p, "status", "--porcelain").stdout; trap(r, FF, "before", f"touch {p}/.git/refs/heads/main.lock"); me.approve(t, h); v = refused(me, t); time.sleep(.5); v = me.task(t); print(f"  note: {nm}: {v['state']}: {v['reason'][:300]}")
                case(f"{nm}: not merged, and it says so", tip(p) == old and v["state"] == "ready", (v["state"], v["reason"])); case(f"{nm}: files and index are as before", G(p, "status", "--porcelain").stdout == st0, (G(p, "status", "--porcelain").stdout[:200], st0))
                l = p + "/.git/refs/heads/main.lock"; os.path.exists(l) and os.remove(l)
                if not act: again(nm, me, p, t, h, old, {})
        # ---- both die while the repair itself is at work
        with rep.part("killed in the repair too"):
            if own: free(); [shutil.rmtree(f"{disk}/{x}") for x in os.listdir(disk)]
            me, p, t, h, old = prep(); trap(r, FF, "after", f"alone {p}/m/700"); trap(r, "ls-files -s -t -z", "before"); me.approve(t, h); died = wait(lambda: not r.main.alive(), 30); me = restart(r); time.sleep(1); v = wait(lambda: (lambda x: x if x["state"] in ("ready", "merged") else None)(me.task(t)), 40) or me.task(t); time.sleep(2.5); case("killed in the repair too: (it really died there)", died); print(f"  note: killed in the repair too: {v['state']}: {v['reason'][-150:]} | {dirty(p)[:3]}"); case("killed in the repair too: nothing half done is left", dirty(p) == [], dirty(p)[:4])
            if v["state"] != "merged": again("killed in the repair too", me, p, t, h, old, {})
        if own: free(); 
