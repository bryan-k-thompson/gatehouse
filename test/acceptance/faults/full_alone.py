"""The saving person alone on a full disk, with no Gatehouse and no git at work. Whatever this reports is the tool's own fault. argv: module name, runs"""
import importlib, os, random, subprocess, sys, tempfile, time, collections
m = importlib.import_module(sys.argv[1]); kinds = collections.Counter()
for i in range(int(sys.argv[2])):
    d = tempfile.mkdtemp(dir=os.environ["HOLDER_WORK"]); subprocess.run(["mount", "-t", "tmpfs", "-o", "size=4m", "tmpfs", d], check=True)
    try:
        r = d + "/p"; os.makedirs(r + "/a"); m.git(r, "init", "-q"); [open(f"{r}/a/{n}", "w").write(f"old {n}\n" * 5) for n in range(60)]; fd = os.open(d + "/ball", os.O_CREAT | os.O_WRONLY); f = os.statvfs(r); os.posix_fallocate(fd, 0, f.f_bavail * f.f_frsize)
        s = m.Saver(r, random.Random(i), {"a": [f"a/{n}" for n in range(60)]}, lambda: None, d + "/tmp"); s.hot = "a"; s.start(); time.sleep(3)
        s2 = os.open(d + "/ball", os.O_WRONLY); s.hold(); s.judge(lambda k, x="": kinds.update([k]), {}); s.stop = True; os.close(fd); os.close(s2)
    finally: time.sleep(0.1); subprocess.run(["umount", "-l", d]); os.rmdir(d)
print(sys.argv[1], dict(kinds))
