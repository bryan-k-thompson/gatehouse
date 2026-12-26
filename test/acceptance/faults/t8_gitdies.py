"""Git fails while it moves the person's folder for a merge: killed alone, or because the disk is full. Gatehouse itself lives on (or dies a little later)."""
import json, os, subprocess, sys, time, random
from lib import *
import t1_kill as k
from saver import *
ME = {"GIT_AUTHOR_NAME": "Kay", "GIT_AUTHOR_EMAIL": "kay@example.test", "GIT_COMMITTER_NAME": "Kay", "GIT_COMMITTER_EMAIL": "kay@example.test"}
def bits(repo):
    """Every tracked file in the folder has the executable bit git has for it, and the text."""
    bad = []
    for l in git(repo, "ls-tree", "-r", "HEAD").split("\n"):
        meta, f = l.split("\t"); p = f"{repo}/{f}"
        if f not in ("src/a.txt", "README.md") and (not os.path.exists(p) or bool(os.stat(p).st_mode & 0o100) != meta.startswith("100755")): bad.append(f)
    return bad
K = dict(said="git failed during a merge and the page said merged over a half-changed folder", bits="git failed during a merge and files lost or gained their executable bit",left="git failed during a merge and the person's folder kept changes the person never made", lock="git failed during a merge and its lock file stayed in the person's project", stuck="git failed during a merge and the task could not be merged afterwards", mine="git failed during a merge and the person's own files were lost or changed", twice="git failed during a merge and the page and git disagree", test="the test itself did not hit the moment")
st = lambda repo: [l for l in git(repo, "status", "--porcelain", "-uall").split("\n") if l]
N = 2500
def world(r, small=0):
    if small: os.makedirs(r.dir + "/repos", exist_ok=True); subprocess.run(["mount", "-t", "tmpfs", "-o", f"size={small}m", "tmpfs", r.dir + "/repos"], check=True)
    repo = r.repo(checks=[{"name": "t", "command": "true"}], review="none", files={f"old/{i}.txt": f"old {i}\n" * 5 for i in range(200)})
    for i in range(0, 200, 10): os.chmod(f"{repo}/old/{i}.txt", 0o755)
    git(repo, "commit", "-qam", "bits", home=r.dir + "/userhome", env=ME)
    open(repo + "/src/a.txt", "w").write("one\ntwo\nthree\nstaged\n"); git(repo, "add", "src/a.txt"); open(repo + "/README.md", "w").write("my unsaved line\n"); open(repo + "/mine.txt", "w").write("never added\n"); os.chmod(repo + "/mine.txt", 0o755)
    r.plan("gd", exec=f"import os\nos.makedirs('bulk',exist_ok=True)\nfor i in range({N}): open(f'bulk/{{i}}.txt','w').write(f'bulk {{i}}\\n'*20)\nfor i in range(200): open(f'old/{{i}}.txt','w').write(f'new {{i}}\\n'*5)\nos.remove('notes.txt')\nfor i in range(0,200,20): os.chmod(f'old/{{i}}.txt',0o644)\nfor i in range(5,200,20): os.chmod(f'old/{{i}}.txt',0o755)\nfor i in range(0,{N},50): os.chmod(f'bulk/{{i}}.txt',0o755)")
    u = r.up(repo); me = r.sign_in(); pr = r.project(me, repo); before = st(repo); t = me.post("/api/tasks", {"project": pr["id"], "title": "Change gd", "prompt": "Please do hx-gd-xh now.", "agent": "command"}).json; t = (t.get("task") or t)["id"]; v = until(me, t); return repo, u, me, before, t, v
def judge(case, nm, repo, me, before, t, free=lambda: None):
    v = until(me, t, ("ready", "merged", "failed", "stopped"), secs=60); extra = sorted(set(st(repo)) - set(before)); lock = [f for f in ("index.lock", "HEAD.lock", "refs/heads/main.lock") if os.path.exists(f"{repo}/.git/{f}")]
    case(f"{nm}: the folder shows only what the person changed", not extra, K["left"], (len(extra), extra[:3], v and (v["state"], v["reason"][:200]))); case(f"{nm}: no lock is left", not lock, K["lock"], lock); case(f"{nm}: the task rests with a reason", v and (v["state"] == "merged" or v["reason"]), K["stuck"], v)
    b = bits(repo); case(f"{nm}: executable bits are as in git", not b, K["bits"], (len(b), b[:3])); free(); again = 0
    while v and v["state"] == "ready" and again < 3: again += 1; x = me.post(f"/api/tasks/{t}/approve", {"head": v["head"]}); time.sleep(1); v = until(me, t, ("ready", "merged", "failed", "stopped"), secs=60)
    main = git(repo, "log", "--first-parent", "--format=%H %P", "main").split("\n"); case(f"{nm}: it can be merged after all, once", v and v["state"] == "merged" and sum(v["head"] in l.split()[1:] for l in main) == 1, K["stuck"], v and (v["state"], v["reason"][:300], again)); extra = sorted(set(st(repo)) ^ set(before)); case(f"{nm}: and then the folder still shows only the person's changes", not extra, K["left"], (len(extra), extra[:3]))
    b = bits(repo); case(f"{nm}: executable bits are right after the merge", not b and not (os.stat(repo + "/old/0.txt").st_mode & 0o100) and os.stat(repo + "/old/5.txt").st_mode & 0o100 and os.stat(repo + "/bulk/50.txt").st_mode & 0o100, K["bits"], (len(b), b[:3]))
    case(f"{nm}: the person's files are untouched", os.stat(repo + "/mine.txt").st_mode & 0o100 and open(repo + "/README.md").read() == "my unsaved line\n" and open(repo + "/mine.txt").read() == "never added\n" and git(repo, "show", ":src/a.txt") == "one\ntwo\nthree\nstaged", K["mine"]); return v
FILES = [f"old/{i}.txt" for i in range(200)] + [f"bulk/{i}.txt" for i in range(N)] + ["notes.txt"]
SAVING = os.environ.get("HOLDER_SAVER", "1") == "1"; TOTAL = collections.Counter(); UNDONE = collections.Counter(); GONE = []
def saver(r, repo, seed):
    s = Saver(repo, random.Random(seed), {"a": FILES}, lambda: k.git_merging(repo), r.dir + "/repos/.person.tmp"); s.hot = "a"; return s
def quiet(me, repo, t, secs=90):
    """Until the task rests, the page no longer calls the folder half changed, and nothing in it has moved for three seconds."""
    end = time.time() + secs; was, since = None, time.time()
    while time.time() < end:
        w = until(me, t, ("ready", "merged", "failed", "stopped"), secs=60); now = (w and w["state"], w and w["reason"], sum(os.stat(p).st_mtime_ns ^ hash(p) for d, _, fs in os.walk(repo) if "/.git" not in d for p in [d] + [d + "/" + f for f in fs] if os.path.exists(p)))
        if now != was: was, since = now, time.time()
        elif time.time() - since > 3 and not (w and "still half changed" in (w["reason"] or "")): return w
        time.sleep(0.3)
def said(me, t):
    """What the task's page tells the person in words: its reason now and every reason before."""
    return "\n".join([me.task(t)["task"]["reason"] or ""] + [json.dumps(e["data"].get(x)) for e in me.events(t) if isinstance(e.get("data"), dict) and e["kind"] != "agent.text" for x in ("reason", "why", "text") if e["data"].get(x)])
def many(s, repo):
    """While Gatehouse is off the person empties very many files of the change, far more than fit into one sentence on the page."""
    if not os.environ.get("HOLDER_MANY"): return
    s.hold()
    for f in FILES[200:]:
        if f not in s.touched and os.path.exists(f"{repo}/{f}") and s.n["emptied"] < int(os.environ["HOLDER_MANY"]): os.close(os.open(f"{repo}/{f}", os.O_WRONLY | os.O_TRUNC)); s.note(f, "emptied", None, False, b"")
    s.pause = False
def after(case, nm, s, me, repo, t, r):
    """The person stops for a moment: is everything there that they saved? Then they put their own files of this change aside, and the rest is judged as before."""
    s.hold(); w = quiet(me, repo, t); bad, info = [], {}; page = lambda: said(me, t); case(f"{nm}: the folder is put right in the end", w, HALF, me.task(t)["task"]["reason"][:300]); s.judge(lambda a, b="": bad.append((a, b)), info, page, [r.dir + "/home"])
    for kind in (LOST, BESIDE, STRAY, SHORT, EMPTY, BACK, UNNAMED, COUNT): x = [b for a, b in bad if a == kind]; case(f"{nm}: {kind}", not x, kind, (len(x), x[:3], info["saver"]))
    TOTAL.update({a: b for a, b in info["saver"].items()}); UNDONE.update(info["undone"]); GONE.extend(info.get("gone_with_git", [])); [s.back(f) for f in s.touched]; s.stop = True; git(repo, "update-index", "-q", "--refresh", ok=True); print("  NOTE saver", nm, info, flush=True)
def main():
    rep = Report("gitdies"); case = lambda n, ok, kind, d="": rep.case(n, bool(ok), kind, "" if ok else str(d)[:600]); rng = random.Random(7 + int(os.environ.get("HOLDER_SEED", "0"))); hits = []
    for i in range(int(os.environ.get("HOLDER_N", "12"))):
        how, later = ("files", "files", "list", "branch")[i % 4], i % 3 == 2
        with Run("gd") as r:
            repo, u, me, before, t, v = world(r); g_ = repo + "/.git"; mt = lambda: os.stat(g_ + "/index").st_mtime_ns; i0, tip = mt(), k.readb(g_ + "/refs/heads/main"); died = time.time(); me.post(f"/api/tasks/{t}/approve", {"head": v["head"]}); end = time.time() + 20; gp = None
            while time.time() < end and not gp: gp = k.git_merging(repo) if os.path.exists(g_ + "/index.lock") else None
            if how == "files": time.sleep(rng.uniform(0, 0.06))
            while gp and how == "list" and os.path.exists(f"/proc/{gp}/cwd") and mt() == i0: pass
            while gp and how == "branch" and os.path.exists(f"/proc/{gp}/cwd") and k.readb(g_ + "/refs/heads/main") == tip: pass
            if gp:
                try: os.kill(gp, 9); died = time.time()
                except OSError: gp = None
            nm = f"git alone killed {i} ({how}{', Gatehouse 0.3 s later' if later else ''})"; case(f"{nm}: git was at work", gp, K["test"])
            if SAVING: s = saver(r, repo, i + int(os.environ.get("HOLDER_SEED", "0"))); s.git_end = died; s.start()
            if later: time.sleep(0.3); u.kill(); SAVING and (s.kills.append(time.time()), setattr(s, "down", True)); many(s, repo); time.sleep(rng.uniform(0, 0.4)); u.start(); n = r.sign_in(); me.cookie, me.key = n.cookie, n.key; SAVING and setattr(s, "down", False)
            time.sleep(4); SAVING and after(case, nm, s, me, repo, t, r); v = judge(case, nm, repo, me, before, t); print("  NOTE", nm, v and v["state"], flush=True)
    for i in range(int(os.environ.get("HOLDER_ASIDE", "0"))):
        # git and Gatehouse die; the person empties 80 files; and while Gatehouse puts them right it is killed again, each time in the moment one of them is moved aside
        with Run("gd") as r:
            try:
                repo, u, me, before, t, v = world(r, 100); g_ = repo + "/.git"; me.post(f"/api/tasks/{t}/approve", {"head": v["head"]}); end = time.time() + 20; gp = None
                while time.time() < end and not gp: gp = k.git_merging(repo) if os.path.exists(g_ + "/index.lock") else None
                time.sleep(0.06); os.kill(u.p.pid, 19); died = time.time()
                try: os.kill(gp, 9)
                except OSError: pass
                u.kill(); s = saver(r, repo, 9000 + i); s.git_end = died; s.pause = True; s.start(); os.environ["HOLDER_MANY"] = "80"; s.down = True; many(s, repo); s.pause = True; del os.environ["HOLDER_MANY"]; nm = f"killed while a file is moved aside {i}"; hit_ = 0
                for f in FILES[:200:5]:
                    if (b := rd(f"{repo}/{f}")) and b.count(b"\n") > 2: b = b"".join(b.splitlines(True)[:-1]); open(f"{repo}/{f}", "wb").write(b); s.note(f, "shortened", None, False, b)
                for n in range(3):
                    s.kills.append(time.time()); u.start(); end = time.time() + 15
                    while time.time() < end:
                        if any(x.name.startswith(".gatehouse-") and x.name.endswith(".old") for d in ("/bulk", "/old") if os.path.isdir(repo + d) for x in os.scandir(repo + d)): os.kill(u.p.pid, 19); break
                    left_ = [x for x in s.helpers() if x.endswith(".old")]; hit_ += bool(left_); u.kill()
                case(f"{nm}: a file was aside at a kill", hit_, K["test"], hit_); u.start(); n = r.sign_in(); me.cookie, me.key = n.cookie, n.key; s.down = False; print("  NOTE", nm, "kills with a file aside", hit_, flush=True); time.sleep(3); after(case, nm, s, me, repo, t, r); judge(case, nm, repo, me, before, t)
            finally: [p.kill() for p in r.procs]; time.sleep(0.3); subprocess.run(["umount", "-l", r.dir + "/repos"])
    for left in (1, 3, 6, 9) if os.environ.get('HOLDER_FULL', '1') == '1' else ():
        with Run("gd") as r:
            try:
                repo, u, me, before, t, v = world(r, 80); fs = os.statvfs(repo); room = fs.f_bavail * fs.f_frsize; ball = r.dir + "/repos/balloon"; open(ball, "wb").write(b"x" * max(0, room - left * 2**20)); x = me.post(f"/api/tasks/{t}/approve", {"head": v["head"]}); time.sleep(4); nm = f"disk full with {left} MB left"; w = until(me, t, ("ready", "merged", "failed", "stopped"), secs=60); case(f"{nm}: the merge did fail", w and w["state"] != "merged", K["test"], w and (w["state"], w["reason"])); print("  NOTE", nm, w and (w["state"], w["reason"][:300]), len(set(st(repo)) - set(before)), "entries the person never made while it is full", flush=True)
                # with no room some files cannot be put back; when there is room again and the person approves, all must be right
                os.remove(ball); time.sleep(3); judge(case, nm, repo, me, before, t)
            finally: [p.kill() for p in r.procs]; time.sleep(0.3); subprocess.run(["umount", "-l", r.dir + "/repos"])
    # there is room when it begins, and then another program fills the disk half-way
    for i in range(int(os.environ.get('HOLDER_FILL', '30'))):
        with Run("gd") as r:
            try:
                repo, u, me, before, t, v = world(r, 100); ball = r.dir + "/repos/balloon"; free_ = lambda: (lambda f: f.f_bavail * f.f_frsize)(os.statvfs(repo)); M = 2**20
                # there is room when it is checked; the moment git begins, another program takes most of it in one stroke and keeps it. What is left decides where git gets stuck.
                room = 13 * M; left = ([int(x) for x in os.environ['HOLDER_LEFT'].split(',')] * 40)[i] * 1024 if os.environ.get('HOLDER_LEFT') else [0, 40, 120, 250, 500, 1000, 2000, 3500, 5000, 7000, 8500, 9500, 10000, 10300, 10500, 10700, 10900, 11000, 11100, 11200, 11300, 11400, 11500, 11600][i % 24] * 1024
                fd = os.open(ball, os.O_CREAT | os.O_WRONLY); os.posix_fallocate(fd, 0, free_() - room); me.post(f"/api/tasks/{t}/approve", {"head": v["head"]}); end = time.time() + 20; gp = None
                while time.time() < end and not gp: gp = k.git_merging(repo) if os.path.exists(repo + "/.git/index.lock") else None
                size = os.fstat(fd).st_size
                for _ in range(40):
                    eat = free_() - left
                    if eat < 4096: break
                    try: os.posix_fallocate(fd, size, eat); size += eat
                    except OSError: pass
                if SAVING: s = saver(r, repo, 100 + i + int(os.environ.get("HOLDER_SEED", "0"))); s.groups["old"] = FILES[:200]
                if os.environ.get("HOLDER_FOCUS"): s.focus = True; s.hot = "old"   # while git is at work: only shorten and empty old files, as fast as possible
                s.git_end = time.time(); s.start()
                if SAVING and s.focus:
                    while k.git_merging(repo): time.sleep(0.005)
                    s.focus = False; s.hot = "a"
                print("  NOTE left for git", left // 1024, "KB", flush=True)
                nm = f"disk filled half-way {i}"; time.sleep(6); SAVING and s.hold(); w = me.task(t)["task"]; ex = sorted(l for l in set(st(repo)) - set(before) if not SAVING or l[3:] not in s.touched and "/.gatehouse-" not in l); hitit = w["state"] != "merged"; print("  NOTE", nm, "git found", bool(gp), w["state"], repr(w["reason"][:260]), len(ex), "entries the person never made while it is full", flush=True)
                hits.append(hitit or bool(ex)); case(f"{nm}: the page does not say merged over a folder that is not", not (w["state"] == "merged" and ex), K["said"], (len(ex), ex[:4])); os.close(fd); SAVING and setattr(s, "pause", False); os.remove(ball); time.sleep(3); SAVING and after(case, nm, s, me, repo, t, r); judge(case, nm, repo, me, before, t)
            finally: [p.kill() for p in r.procs]; time.sleep(0.3); subprocess.run(["umount", "-l", r.dir + "/repos"])
    if SAVING: print("  SAVER", dict(TOTAL), "\n  UNDONE", dict(UNDONE), "\n  GONE WITH GIT", len(GONE), GONE[:5], flush=True)
    least = int(os.environ.get("HOLDER_MIN", "15")); case(f"the disk did fill during at least {least} merges", sum(hits) >= least, K["test"], hits)
    raise SystemExit(rep.done())
if __name__ == "__main__": main()
