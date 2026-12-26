"""Disk full in the middle of a merge, folder waiting to be put right: does what the person writes then stay? Every write is checked first."""
from common import *
from s5_once import traps, trap, FF
from s11_repair import CHANGE
with Run("full") as r:
    class Early:  name = "up" if MODE == "up" else "m1"
    disk = r.dir + "/repos"; os.makedirs(disk, exist_ok=True); assert subprocess.run(["mount", "-t", "tmpfs", "-o", "size=90m", "none", disk]).returncode == 0
    r.main = Early; traps(r); me = begin(r); B = disk + "/ballast"
    for n in range(int(os.environ.get("N","12"))):
        p = r.repo(); pr = r.add(me, p); t = r.task(me, pr, CHANGE); h = r.ready(me, t)["head"]; trap(r, FF, "before", f"dd if=/dev/zero of={B} bs=1024 count=$(( $(df --output=avail -k {disk} | tail -1) - 60 ))"); me.approve(t, h)
        v = wait(lambda: (lambda x: x if x["state"] == "ready" and me.kinds(t, "gate.refused") else None)(me.task(t)), 60); half = "half changed" in v["reason"]; time.sleep(1.2 if os.environ.get("N") else .15 * n)
        f = p + "/a.txt"; was = open(f, "rb").read(); words = b"my own words\n"; err = ""; t0 = time.time_ns()
        try:
            fd = os.open(f, os.O_WRONLY | os.O_TRUNC); os.write(fd, words); os.close(fd)
        except OSError as e: err = str(e); os.close(fd)
        now = open(f, "rb").read(); time.sleep(.3); soon = open(f, "rb").read(); time.sleep(2.5); later = open(f, "rb").read(); os.remove(B); time.sleep(4.5); end = open(f, "rb").read()
        print(n, "half:", half, v["state"], [k for k in ("gate.refused","task.merged","gate.approved") if me.kinds(t,k)], subprocess.run(["df","-k",disk],capture_output=True,text=True).stdout.split()[-3:], repr(v["reason"][:400]), "| before:", was[:14], "| write:", err or "ok", now[:14], "| .3 s:", soon[:14], "| 3 s:", later[:14], "| with room:", end[:14], "LOST" if not err and end != words else "", flush=True); shutil.rmtree(p)
    for a, b, c in os.walk(r.dir):
        if "dbg" in c: print(a, open(a + "/dbg").read())
