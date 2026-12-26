"""No Gatehouse at all: how many saves does plain `git merge --ff-only` take away from a person who goes on saving?"""
import os, random, subprocess, sys, tempfile, time
from lib import git; from saver import *
W = os.environ["HOLDER_WORK"]; E = {"GIT_AUTHOR_NAME": "K", "GIT_AUTHOR_EMAIL": "k@example.test", "GIT_COMMITTER_NAME": "K", "GIT_COMMITTER_EMAIL": "k@example.test"}
tot = collections.Counter()
for i in range(int(sys.argv[1])):
    with tempfile.TemporaryDirectory(dir=W) as d:
        r = d + "/p"; os.makedirs(r + "/old"); git(r, "init", "-q", "-b", "main"); [open(f"{r}/old/{n}.txt", "w").write(f"old {n}\n" * 5) for n in range(200)]; git(r, "add", "-A"); git(r, "commit", "-qm", "a", env=E); git(r, "switch", "-qc", "x"); os.makedirs(r + "/bulk")
        [open(f"{r}/bulk/{n}.txt", "w").write(f"bulk {n}\n" * 20) for n in range(2500)]; [open(f"{r}/old/{n}.txt", "w").write(f"new {n}\n" * 5) for n in range(200)]; git(r, "add", "-A"); git(r, "commit", "-qm", "b", env=E); git(r, "switch", "-q", "main")
        p = subprocess.Popen(["git", "-C", r, "merge", "-q", "--ff-only", "x"], stdout=subprocess.DEVNULL, stderr=subprocess.PIPE); s = Saver(r, random.Random(i), {"a": [f"old/{n}.txt" for n in range(200)] + [f"bulk/{n}.txt" for n in range(2500)]}, lambda: p.poll() is None, d + "/tmp"); s.hot = "a"
        while not os.path.exists(r + "/.git/index.lock") and p.poll() is None: pass
        s.start(); p.wait(); time.sleep(0.5); s.hold(); bad, info = [], {}; s.judge(lambda *a: bad.append(a), info); s.stop = True
        tot["runs"] += 1; tot["merged"] += p.returncode == 0; tot["saves while git was at work"] += s.n["with git at work"]; tot["saves gone"] += info["saver"]["gone_with_git"] + len(bad); tot["of these not seen as git's"] += len(bad)
        if i < 3: print(p.returncode, info, bad[:2])
print(dict(tot))
