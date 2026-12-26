"""A project's check. Writes down, outside the product, the exact commit AND the tree of the files it really ran on; fails on BAD-CODE."""
import json, os, subprocess, sys, time
run, name = sys.argv[1:3]
idx = f"{run}/tmp/idx-{os.getpid()}"; e = {**os.environ, "GIT_INDEX_FILE": idx}
q = lambda *a, **k: subprocess.run(["git", "-c", "core.hooksPath=/dev/null", *a], capture_output=True, text=True, **k).stdout.strip()
head = q("rev-parse", "HEAD"); q("read-tree", "HEAD", env=e); q("add", "-A", "-f", env=e); tree = q("write-tree", env=e)
bad = q("grep", "--untracked", "-l", "BAD-CODE", "--", ":!.gatehouse.json").split("\n") if q("grep", "--untracked", "-l", "BAD-CODE", "--", ":!.gatehouse.json") else []
if name == "needs" and not os.path.exists("needed.txt"): bad.append("needed.txt is missing")
if name == "pair" and os.path.exists("left.txt") and os.path.exists("right.txt"): bad.append("left and right do not go together")
if name == "never": bad.append("never passes")
hold = f"{run}/ctl/hold-{name}"
fd = os.open(run + "/out/check.jsonl", os.O_WRONLY | os.O_CREAT | os.O_APPEND, 0o600); os.write(fd, (json.dumps({"name": name, "head": head, "tree": tree, "ok": not bad}) + "\n").encode()); os.close(fd)
end = time.time() + 40
while os.path.exists(hold) and time.time() < end: time.sleep(0.05)
print("bad: " + ", ".join(bad) if bad else "all good"); sys.exit(1 if bad else 0)
