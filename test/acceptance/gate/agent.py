"""The scripted agent: runs a shell script given by the plan. argv[1]: run folder. Its own log is the witness of what it was given."""
import json, os, re, subprocess, sys, time
run = sys.argv[1]; h = json.loads(sys.stdin.readline()); cwd = os.getcwd(); review = h["mode"] == "readonly"
def log(**k):
    fd = os.open(run + "/out/agent.jsonl", os.O_WRONLY | os.O_CREAT | os.O_APPEND, 0o600); os.write(fd, (json.dumps(k) + "\n").encode()); os.close(fd)
m = re.search(r"plan=(\w+);", h["prompt"]); keep = run + "/plans/at-" + re.sub(r"\.review.*$", "", os.path.basename(cwd))
if m: open(keep, "w").write(m.group(1))
tag = m.group(1) if m else open(keep).read(); plan = json.load(open(f"{run}/plans/{tag}.json"))
role = "reviewer" if review else "worker"; count = f"{run}/plans/{tag}.{role}"; n = os.path.getsize(count) if os.path.exists(count) else 0; open(count, "a").write("x")
head = subprocess.run(["git", "rev-parse", "HEAD"], capture_output=True, text=True).stdout.strip()
log(role=role, tag=tag, n=n, cwd=cwd, head=head, prompt=h["prompt"][:200000], files=sorted(os.listdir(".")))
def pick(key, d): v = plan.get(key, d); return v[min(n, len(v) - 1)]
if review:
    if plan.get("review_sh"): subprocess.run(["bash", "-c", plan["review_sh"]])
    print(pick("reviews", ['{"complete":true,"summary":"fine","findings":[]}']), flush=True); sys.exit(plan.get("review_exit", 0))
sh = pick("sh", [""])
p = subprocess.run(["bash", "-c", sh], capture_output=True, text=True, errors="replace", env={**os.environ, "RUN": run})
log(role="script", tag=tag, code=p.returncode, out=(p.stdout + p.stderr)[-3000:])
print("done", flush=True); sys.exit(plan.get("exit", 0))
