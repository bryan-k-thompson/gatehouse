"""The person saves between the steps of a repair, or works on while Gatehouse is dead. His last words have to be there in the end."""
from common import *
import re, shlex
from s5_once import traps, trap, FF
from s11_repair import CHANGE
STEPS = ["diff-tree -r --raw", "ls-files -s -t -z", "hash-object --stdin-paths", "cat-file --batch-check", "cat-file --batch=", "config --type=bool", "update-index -z --index-info", "update-index -q --refresh"]
def main(rep):
    case = rep.case; late = bool(os.environ.get("LATE"))
    with Run("between") as r:
        class Early:  name = "up" if MODE == "up" else "m1"
        r.main = Early; traps(r); begin(r); then = r.dir + "/ctl/then.sh"; G = lambda p, *a: subprocess.run([GIT, "-C", p, *a], capture_output=True, text=True, env={"PATH": "/usr/bin:/bin", "HOME": r.dir + "/user"})
        dirty = lambda p: [x[3:] for x in G(p, "status", "--porcelain", "-uall").stdout.split("\n") if x]
        rd = lambda f: open(f, "rb").read() if os.path.isfile(f) else None
        def prep():
            if os.path.exists(then): os.remove(then)
            for f in os.listdir(r.dir + "/ctl"): f.startswith("git-") and os.remove(f"{r.dir}/ctl/{f}")
            me = r.me; p = r.repo(); pr = r.add(me, p); t = r.task(me, pr, CHANGE); return me, p, t, r.ready(me, t)["head"], tip(p)
        def rest(me, t): v = wait(lambda: (lambda x: x if x["state"] in ("merged", "failed", "waiting") or x["state"] == "ready" and me.kinds(t, "gate.refused") else None)(me.task(t)), 60) or me.task(t); time.sleep(.5); return me.task(t)
        home = r.dir + ("/home" if MODE == "up" else "/m1-home")
        def kept(f, c, why):
            """Kept in Gatehouse's home with every byte, and the page names the file and where it is (an empty one only by name)."""
            at = [f"{a}/{x}" for a, _, fs in os.walk(home) if "/kept/" in a for x in fs if f"{a}/{x}".endswith("/" + f)]; at = [x for x in at if rd(x) == c]
            lists = [open(k + "/list.txt").read() for k in {os.path.dirname(x[:-len(f)].rstrip("/")) for x in at} if k in why and os.path.exists(k + "/list.txt")]
            return bool(at) and any(re.search(rf"(?m)^(cut short or different|empty): \d+/{re.escape(f)}$", l) for l in lists) and (f in why or " more" in why)
        def check(nm, me, p, t, mine, v, fired=None, may_keep=False):
            if fired is not None: case(f"{nm}: (he really saved there)", fired)
            ok = wait(lambda: all(x in mine or ".gatehouse-" in x for x in dirty(p)), 8); now = {f: rd(f"{p}/{f}") for f in mine}; print(f"  note: {nm}: {v['state']}: {v['reason'][:60]} ... {v['reason'][-90:]} | {dirty(p)[:4]}")
            case(f"{nm}: his words are there" + (", or kept and named" if may_keep else ""), all(now[f] == c or may_keep and kept(f, c, me.task(t)["reason"]) for f, c in mine.items()), {"page": me.task(t)["reason"][-300:]} | {f: (now[f] or b"(gone)")[:40] for f in mine if now[f] != mine[f]}); case(f"{nm}: nothing half done is left", ok, dirty(p)[:5]); case(f"{nm}: no word of a half changed folder", "half changed" not in me.task(t)["reason"], me.task(t)["reason"][-200:])
        W = {"a.txt": b"my own words\n", "m/1": b"mine\n", "src/b.txt": b"b\nb\nmine\n"}
        def sh(p):  # one line for the trap; it leaves a witness that every save really worked
            f = r.dir + "/ctl/save.sh"; open(f, "w").write("".join(f"mkdir -p {os.path.dirname(p + '/' + x)}\nprintf {shlex.quote(c.decode())} > {p}/{x}\n" for x, c in W.items()) + "".join(f"cat {p}/{x}\n" for x in W)); w = r.dir + "/ctl/saved"; os.path.exists(w) and os.remove(w); return f"bash {f} > {w} 2>&1"
        saved = lambda: rd(r.dir + "/ctl/saved") == b"".join(W.values())
        # ---- git alone dies; he saves right before or after each git of the repair
        for step in [] if late else STEPS:
            for when in ("before", "after"):
                nm = f"git alone killed, he saves {when} '{step}'"
                with rep.part(nm):
                    me, p, t, h, old = prep(); trap(r, FF, "after", f"alone {p}/m/700"); f = f"{r.dir}/ctl/git-9.rule"; open(f + "x", "w").write(f"{step}\n{when}\n{sh(p)}\n"); open(then, "w").write(f"mv {f}x {f}\n"); me.approve(t, h); v = rest(me, t); hit = os.path.exists(f + ".hit")
                    if not hit: print(f"  note: {nm}: that git did not run"); continue
                    check(nm, me, p, t, W, v, saved())
        # ---- the same at the later reads of git's versions: the last ones come right before a file is replaced
        for k in (2, 3, 4, 5):
            nm = f"git alone killed, he saves after 'cat-file --batch=' number {k}"
            with rep.part(nm):
                me, p, t, h, old = prep(); trap(r, FF, "after", f"alone {p}/m/700"); f = [f"{r.dir}/ctl/git-9{i}.rule" for i in range(1, k + 1)]
                for i in range(k): open(f[i] + "x", "w").write("cat-file --batch=\nafter\n" + (sh(p) if i == k - 1 else f"mv {f[i + 1]}x {f[i + 1]}") + "\n")
                open(then, "w").write(f"mv {f[0]}x {f[0]}\n"); me.approve(t, h); v = rest(me, t)
                if not os.path.exists(f[-1] + ".hit"): print(f"  note: {nm}: that git did not run"); continue
                check(nm, me, p, t, W, v, saved())
        if late: return
        # ---- both die; he saves at the same places after the start
        for step in STEPS[:5]:
            nm = f"both killed, he saves after '{step}' of the next start"
            with rep.part(nm):
                me, p, t, h, old = prep(); trap(r, FF, "after", f"during {p}/m/700"); me.approve(t, h)
                if not wait(lambda: not r.main.alive(), 30): raise Setup("it was not killed")
                f = trap(r, step, "after", f"[ -e {p}/m/1 ] && {{ {sh(p)}; }}"); me = restart(r); v = rest(me, t); hit = os.path.exists(f + ".hit")
                if not hit: print(f"  note: {nm}: that git did not run"); continue
                check(nm, me, p, t, W, v, saved())
        # ---- both die; he works on for a while before Gatehouse is started again
        full = {"a.txt": b"ONE\ntwo\nthree\n", "src/b.txt": b"B\n" + b"b\n" * 29}
        dead = {"he cuts the end off a file that was already changed": {"a.txt": b"ONE\ntwo\n"}, "he empties a changed file": {"a.txt": b""}, "he cuts the end off the old text of a file": {"src/b.txt": b"b\n" * 12}, "he cuts the end off a new file": {"m/1": b"1\n2\n3\n"}, "he writes something else": {"a.txt": b"my own words\n"}, "he puts the deleted file back, shorter": {"gone.txt": b"by"}}
        for name, mine in dead.items():
            nm = f"both killed, then {name}"
            with rep.part(nm):
                me, p, t, h, old = prep(); trap(r, FF, "after", f"during {p}/m/700"); me.approve(t, h)
                if not wait(lambda: not r.main.alive(), 30): raise Setup("it was not killed")
                time.sleep(1.5)
                for f, c in mine.items(): os.makedirs(os.path.dirname(f"{p}/{f}"), exist_ok=True); open(f"{p}/{f}", "wb").write(c)
                time.sleep(.5); me = restart(r); check(nm, me, p, t, mine, rest(me, t), may_keep=True)
        # ---- he saves all the time while it is put right
        for how in ("in place", "with a new file each time"):
            for k in range(3):
                nm = f"he saves without a pause, {how} ({k + 1})"
                with rep.part(nm):
                    me, p, t, h, old = prep(); trap(r, FF, "after", f"alone {p}/m/{(300, 900, 1400)[k]}"); stop = r.dir + "/ctl/stop"; os.path.exists(stop) and os.remove(stop)
                    code = f"import os,time\nf={p + '/a.txt'!r}; n=0\nend=time.time()+20\nwhile time.time()<end and not os.path.exists({stop!r}):\n  n+=1; c=b'words %d\\n'%n\n" + ("  open(f,'wb').write(c)\n" if how == "in place" else "  open(f+'~','wb').write(c); os.rename(f+'~',f)\n") + "  time.sleep(.0007)\nopen(" + repr(r.dir + "/ctl/last") + ",'wb').write(c)\n"
                    open(r.dir + "/ctl/w.py", "w").write(code); open(then, "w").write(f"setsid {PY} {r.dir}/ctl/w.py >/dev/null 2>&1 &\nsleep .05\n"); last = r.dir + "/ctl/last"; os.path.exists(last) and os.remove(last)
                    me.approve(t, h); v = rest(me, t); time.sleep(1); open(stop, "w"); wait(lambda: os.path.exists(last), 10); time.sleep(.3); print("   ", rd(last)); check(nm, me, p, t, {"a.txt": rd(last)}, v)
