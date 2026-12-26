"""The project's own check: logs the exact commit it ran on, outside the product, and fails if any file says BAD-CODE."""
import json, os, subprocess, sys, time
run = sys.argv[1]; name = sys.argv[2] if len(sys.argv) > 2 else "tests"
q = lambda *a: subprocess.run(["git", *a], capture_output=True, text=True).stdout.strip()
bad = []
for r, ds, fs in os.walk("."):
    if ".git" in ds: ds.remove(".git")
    for f in fs:
        try:
            if "BAD-CODE" in open(os.path.join(r, f), errors="replace").read() and f != "README.md": bad.append(os.path.join(r, f))
        except OSError: pass
need = None
if name == "needs-flag": bad += [] if os.path.exists("flag.ok") else ["flag.ok is missing"]
fd = os.open(run + "/check.jsonl", os.O_WRONLY | os.O_CREAT | os.O_APPEND, 0o644); os.write(fd, (json.dumps({"name": name, "head": q("rev-parse", "HEAD"), "ok": not bad, "t": time.time(), "dirty": q("status", "--porcelain")[:200]}) + "\n").encode()); os.close(fd)
try: nap = float(open(run + "/check_sleep").read())   # a file, because a machine that serves a team keeps CHECK_SLEEP from checks
except (OSError, ValueError): nap = float(os.environ.get("CHECK_SLEEP", "0"))
time.sleep(nap)
print("bad: " + ", ".join(bad) if bad else "all good"); sys.exit(1 if bad else 0)
