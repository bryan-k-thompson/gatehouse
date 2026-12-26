"""No Gatehouse: the disk fills while plain git merges, and a person shortens and empties old files meanwhile. How many of these does git itself undo?"""
import random, subprocess, sys, tempfile
from saver import *
W = os.environ["HOLDER_WORK"]; E = {"GIT_AUTHOR_NAME": "K", "GIT_AUTHOR_EMAIL": "k@example.test", "GIT_COMMITTER_NAME": "K", "GIT_COMMITTER_EMAIL": "k@example.test"}; tot = collections.Counter()
for i in range(int(sys.argv[1])):
    d = tempfile.mkdtemp(dir=W); subprocess.run(["mount", "-t", "tmpfs", "-o", "size=100m", "tmpfs", d], check=True)
    try:
        r = d + "/p"; os.makedirs(r + "/old"); git(r, "init", "-q", "-b", "main"); [open(f"{r}/old/{n}.txt", "w").write(f"old {n}\n" * 5) for n in range(200)]; git(r, "add", "-A"); git(r, "commit", "-qm", "a", env=E); git(r, "switch", "-qc", "x"); os.makedirs(r + "/bulk")
        [open(f"{r}/bulk/{n}.txt", "w").write(f"bulk {n}\n" * 20) for n in range(2500)]; [open(f"{r}/old/{n}.txt", "w").write(f"new {n}\n" * 5) for n in range(200)]; git(r, "add", "-A"); git(r, "commit", "-qm", "b", env=E); git(r, "switch", "-q", "main")
        free = lambda: (lambda f: f.f_bavail * f.f_frsize)(os.statvfs(r)); fd = os.open(d + "/ball", os.O_CREAT | os.O_WRONLY); p = subprocess.Popen(["git", "-C", r, "merge", "-q", "--ff-only", "x"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        while not os.path.exists(r + "/.git/index.lock") and p.poll() is None: pass
        s = Saver(r, random.Random(i), {"a": [f"old/{n}.txt" for n in range(200)]}, lambda: p.poll() is None, d + "/tmp"); s.hot = "a"; s.focus = True; s.start();
        size = 0
        for _ in range(40):
            eat = free() - 500 * 1024
            if eat < 4096: break
            try: os.posix_fallocate(fd, size, eat); size += eat
            except OSError: pass
        p.wait(); time.sleep(0.1); s.hold(); s.stop = True
        done = {f: w for f, w in s.when.items() if w[1] in ("shortened", "emptied") and w[2] == "git at work"}; tot["runs"] += 1; tot["git failed"] += p.returncode != 0; tot["shortened or emptied while git was at work"] += len(done); tot["undone when git ended"] += sum(rd(s.p(f)) != s.last[f] for f in done); os.close(fd)
    finally: subprocess.run(["umount", "-l", d]); os.rmdir(d)
print(dict(tot))
