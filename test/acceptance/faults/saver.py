"""The person goes on working while a merge is done, cut off or put right: saves (three ways), shortens, empties and deletes files of that change at random moments.
What they saved last must be in its place at the end. No helper file may stay in the folder: what Gatehouse was not sure about is in <home>/kept/<date-id>/<n>/<path> and named on the page. Only the person's own later act may take a save away."""
import collections, glob, os, re, threading, time
from lib import git
LOST = "something the person saved while a merge was done or put right is gone"
BESIDE = "the person's newest save is only in a helper file beside its place"
STRAY = "a helper file of Gatehouse stayed in the person's folder"
SHORT = "a file the person shortened came back in full, and the shortened text is not kept in Gatehouse's home or not named on the task's page"
EMPTY = "naming: a file the person emptied came back and is not named on the task's page"
BACK = "a file the person deleted came back though Gatehouse was not killed in that repair"
UNNAMED = "naming: a file Gatehouse kept in its home is not named on the task's page"
COUNT = "naming: the number of kept files on the page is not right"
HALF = "the person's folder is still half changed at the end"
def rd(p):
    try: return open(p, "rb").read()
    except (FileNotFoundError, NotADirectoryError, IsADirectoryError): return None
class Saver(threading.Thread):
    def __init__(s, repo, rng, groups, gitpid, tmp):
        super().__init__(daemon=True); s.repo, s.rng, s.groups, s.gitpid, s.tmp = repo, rng, groups, gitpid, tmp
        s.want, s.hist, s.when, s.touched, s.n = {}, collections.defaultdict(list), {}, set(), collections.Counter(); s.hot = None; s.cool = lambda: []; s.stop = s.pause = False; s.idle = threading.Event(); s.pend = {}; s.gone_with_git = {}; s.k = 0; s.down = False; s.oops = None; s.clear = set(); s.last = {}; s.kills = []; s.busy = None; s.focus = False; s.away = {}; s.git_end = 0
    def p(s, f): return f"{s.repo}/{f}"
    def note(s, f, act, want, git_on, left=0):
        s.want[f] = want; s.when[f] = (round(time.time(), 3), act, "git at work" if git_on else "Gatehouse down" if s.down else "no git at work"); s.touched.add(f); s.n[act] += 1; s.n["with git at work"] += git_on; s.n["with Gatehouse down"] += s.down; s.gone_with_git.pop(f, None); s.pend.pop(f, None)
        if want is not None: s.hist[f].append(want)
        now = want if left == 0 else left
        s.last[f] = now
        if git_on: s.pend[f] = now
    def act(s, f):
        s.k += 1; r = s.rng.random() if not s.focus else s.rng.uniform(0.70, 0.89); full = s.p(f); g0 = bool(s.gitpid()); s.busy = f   # what git undid stays on the list also when this act turns out to do nothing
        try:
            if r < 0.70:
                b = f"the person's own words {s.k} {s.rng.random()}\n".encode() * s.rng.randint(1, 30); how = s.rng.choice(["saved over", "saved over", "saved by renaming", "saved slowly"])
                os.makedirs(os.path.dirname(full), exist_ok=True); old = s.want.get(f)
                if how == "saved by renaming":
                    try:
                        with open(s.tmp, "wb", 0) as h:
                            if h.write(b) < len(b): raise OSError(28, "short")
                        os.replace(s.tmp, full)
                    except OSError as e:
                        if e.errno == 28: s.n["not saved, the disk was full"] += 1; return
                        raise
                else:
                    s.want[f] = None; s.touched.add(f); s.when.pop(f, None)
                    fd = os.open(full, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o644)
                    try:
                        if how == "saved slowly": time.sleep(s.rng.uniform(0, 0.3))
                        n = os.write(fd, b)
                        if n < len(b): raise OSError(28, "short")
                        try: away = os.stat(full).st_ino != os.fstat(fd).st_ino   # the file was replaced while the person's program had it open
                        except FileNotFoundError: away = True
                    finally: os.close(fd)
                s.note(f, how, b, g0 or bool(s.gitpid())); s.away[f] = how != "saved by renaming" and away
            elif r < 0.78:
                b = rd(full)
                if b and b.count(b"\n") > 2 and s.want.get(f) is None:
                    b = b"".join(b.splitlines(True)[:-1]); s.want[f] = None; s.touched.add(f); s.when.pop(f, None); fd = os.open(full, os.O_WRONLY | os.O_TRUNC)   # when the write fails, nothing is asked for this file any more
                    try: n = os.write(fd, b)
                    finally: os.close(fd)
                    b = b[:n]; s.note(f, "shortened", None, g0 or bool(s.gitpid()), b)
            elif r < 0.89:
                if os.path.exists(full): s.want[f] = None; s.touched.add(f); os.close(os.open(full, os.O_WRONLY | os.O_TRUNC)); s.note(f, "emptied", None, g0 or bool(s.gitpid()), b""); s.hist[f].append(b"")
            elif os.path.exists(full): s.want[f] = None; s.touched.add(f); os.remove(full); s.note(f, "deleted", None, g0 or bool(s.gitpid()), None)
        except FileNotFoundError: s.n["folder went away while saving"] += 1
        except OSError as e:
            if e.errno == 28: s.n["not saved, the disk was full"] += 1; s.want[f] = None
            else: s.n[f"could not save: {e.strerror}"] += 1
        finally: s.busy = None
    def watch(s):
        while not s.stop: s.after_git(); time.sleep(0.004)
    def after_git(s):
        """As soon as no git is at work any more: which saves of its time are still there? From then on only Gatehouse can lose them."""
        g = s.gitpid()
        if not g and s.pend:   # look twice more: a process list read in a busy moment can leave one out
            for _ in range(2):
                time.sleep(0.002); g = g or s.gitpid()
            if g: s.n["git overlooked once"] += 1
        if g: s.git_end = time.time()
        if s.pend and not g:
            t = time.time()
            was = [x for x in list(s.pend.items()) if x[0] != s.busy]
            for f, b in was:
                if f in s.when and s.last.get(f) == b and rd(s.p(f)) != b and not (b and s.beside(f, b)): s.gone_with_git[f] = round(t - s.when[f][0], 3)
            for f, b in was:
                if s.pend.get(f) == b: s.pend.pop(f, None)
    def beside(s, f, b): return any(rd(x) == b for x in glob.glob(glob.escape(os.path.dirname(s.p(f))) + "/.gatehouse-*.old"))
    def put_away(s, group):
        """Gatehouse named files of theirs that are in the way: the person looks at them and moves them away. A save that is not in its place right now stays required."""
        for f in s.groups[group]:
            if f in s.touched and os.path.exists(s.p(f)) and (s.want.get(f) is None or rd(s.p(f)) == s.want[f]):
                s.n["moved away"] += s.want.get(f) is not None; s.back(f)
            elif f in s.touched and s.want.get(f) is None: s.back(f)
    def back(s, f):
        s.want[f] = None; s.pend.pop(f, None); s.when.pop(f, None); l = git(s.repo, "ls-tree", "HEAD", "--", f)
        if l:
            os.makedirs(os.path.dirname(s.p(f)), exist_ok=True); open(s.p(f), "w").write(git(s.repo, "show", "HEAD:" + f) + "\n"); os.chmod(s.p(f), 0o755 if l.startswith("100755") else 0o644)
        elif os.path.exists(s.p(f)): os.remove(s.p(f))
    def run(s):
        recent = []; threading.Thread(target=s.watch, daemon=True).start()
        while not s.stop:
            if s.pause: s.idle.set(); time.sleep(0.01); continue
            s.idle.clear()
            try:
                for g in list(s.clear): s.clear.discard(g); s.put_away(g)
                fs = [f for g in ([s.hot] if s.hot else s.cool()) for f in s.groups.get(g, [])]
                if not fs: time.sleep(0.02); continue
                f = s.rng.choice(recent) if recent and s.rng.random() < 0.15 else s.rng.choice(fs)
                if f in fs: s.act(f); recent = (recent + [f])[-8:]
                time.sleep(s.rng.choice([0, 0.002, 0.01, 0.03]) if s.hot else s.rng.uniform(0.02, 0.3))
            except Exception as e: s.oops = repr(e)[:300]; time.sleep(0.05)
        s.idle.set()
    def hold(s): s.idle.clear(); s.pause = True; s.idle.wait(5)
    def helpers(s): return [os.path.join(d, x) for d, ds, fs in os.walk(s.repo) if "/.git" not in d for x in fs if x.startswith(".gatehouse-")]
    def judge(s, fail, info, page=lambda: "", homes=()):
        """Call when nothing is at work any more and the saver is held."""
        end = time.time() + 20; miss = lambda: {f: b for f, b in s.want.items() if b is not None and rd(s.p(f)) != b}
        while time.time() < end and (miss() and set(miss()) - set(s.gone_with_git) or [x for x in s.helpers() if x.endswith(".new")]): time.sleep(0.5)
        withgit = 0; text = re.sub(r"nable to (write|create)[^\n]{0,40}?[\w/.-]+\.txt", "", page()); und = collections.Counter(); kept = collections.defaultdict(list)   # path in the project -> [(what was kept, its folder)]
        for h in homes:
            for x in glob.glob(glob.escape(h) + "/kept/*/*") + glob.glob(glob.escape(h) + "/join/*/kept/*/*"):   # a machine of a company keeps its things one folder deeper
                for d, _, fs in os.walk(x):
                    for n in fs: kept[os.path.relpath(os.path.join(d, n), x)].append((rd(os.path.join(d, n)), os.path.dirname(x)))
        info["kept"] = sum(map(len, kept.values())); inkept = lambda f, b: any(k == b for k, _ in kept.get(f, [])); lists = {d: (rd(d + "/list.txt") or b"").decode("utf-8", "replace").split("\n") for v in kept.values() for _, d in v}
        # named: the page gives the folder, and the page or list.txt in that folder names the file
        named = lambda f: any(d in text and (f in text or any(re.search(r": \d+/" + re.escape(f) + "$", l) for l in lists[d])) for _, d in kept.get(f, []))
        info["kept_not_named"] = [(f, [x[0] and x[0][:30] for x in v]) for f, v in kept.items() if not named(f)]; info["kept_empty"] = sum(k == b"" for v in kept.values() for k, _ in v)
        if info["kept_not_named"]: fail(UNNAMED, info["kept_not_named"][:3])
        for d in lists:
            n = sum(x == d for v in kept.values() for _, x in v); said = [int(c) for c in re.findall(r"right version of (\d+) files? there and kept what was there before, in case it is yours, in " + re.escape(d), text)]
            if d in text and (not said or said[-1] != n and n not in said): fail(COUNT, (n, said))
        # the repair has done looking when the first file that the person left alone gets its right version
        after_ = [os.stat(s.p(f)).st_ctime for g in s.groups.values() for f in g if (f not in s.touched or f in s.when and s.when[f][1] == "deleted") and os.path.exists(s.p(f)) and os.stat(s.p(f)).st_ctime > s.git_end + 0.02]; looked = min(after_, default=0); info["looked"] = round(looked - s.git_end, 2) if looked else None; ago = lambda f: (f, round(s.when[f][0] - s.git_end, 2), "came back", round(os.stat(s.p(f)).st_ctime - s.git_end, 2), "first file put right", info["looked"])
        for f, b in miss().items():
            if s.beside(f, b): fail(BESIDE, (f, s.when[f])); continue
            if s.away.get(f): und["written through an open file whose place had been taken: " + ("kept and named" if inkept(f, b) and named(f) else "gone")] += 1; info.setdefault("open_file", []).append((ago(f) if os.path.exists(s.p(f)) else f, s.when[f], f in s.gone_with_git)); continue
            if inkept(f, b): fail(BESIDE, (f, s.when[f], "in kept")); continue
            if f in s.gone_with_git: withgit += 1; info.setdefault("gone_with_git", []).append((f, s.when[f], s.gone_with_git[f])); continue
            now = rd(s.p(f)); fail(LOST, (f, s.when[f], now and now[:40], [len(h) for h in s.hist[f]][-3:]))
        for x in s.helpers(): b = rd(x); fail(STRAY, (os.path.relpath(x, s.repo), b and b[:40]))
        for f, w in s.when.items():
            b = s.last.get(f)
            if w[1] not in ("shortened", "emptied", "deleted") or rd(s.p(f)) == b: continue
            if f in s.gone_with_git: und[f"{w[1]}, undone when git itself ended"] += 1; continue
            if w[1] == "deleted":
                if any(abs(k - w[0]) < 15 for k in s.kills): und["deleted, came back, Gatehouse was off or killed in that repair"] += 1
                elif looked and w[0] < looked: und["deleted, came back, during the repair's look"] += 1
                else: fail(BACK, ago(f))
            elif w[1] == "emptied":
                if named(f): und["emptied, came back, named on the page"] += 1
                else: fail(EMPTY, (w, ago(f)))
            else:
                if named(f) and inkept(f, b): und["shortened, came back, kept in the home and named"] += 1
                else: fail(SHORT, (w, ago(f), "named" if named(f) else "not named", "kept" if inkept(f, b) else "not kept", [x[0] and x[0][:30] for x in kept.get(f, [])]))
        info["saver"] = dict(s.n, checked=sum(b is not None for b in s.want.values()), gone_with_git=withgit); info["undone"] = dict(und); s.oops and info.update(saver_oops=s.oops)
