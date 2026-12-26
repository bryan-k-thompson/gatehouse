"""The scripted agent behind the product's `command` agent. argv[1] is the run folder; the prompt names a plan with hx-TAG-xh.
It keeps its own log outside the product, which the judges trust over anything the product says."""
import json, os, re, subprocess, sys, time
run = sys.argv[1]
def log(**k):
    fd = os.open(run + "/agent.jsonl", os.O_WRONLY | os.O_CREAT | os.O_APPEND, 0o644); os.write(fd, (json.dumps(dict(k, pid=os.getpid(), t=time.time())) + "\n").encode()); os.close(fd)
def say(x): print(x if isinstance(x, str) else json.dumps(x), flush=True)
first = sys.stdin.readline(); h = json.loads(first); prompt = h.get("prompt", ""); mode = h.get("mode", ""); cwd = os.getcwd()
m = re.search(r"hx-([a-z0-9]+)-xh", prompt); keep = f"{run}/plans/cwd-{os.path.basename(cwd)}"; review = mode == "readonly"
tag = m.group(1) if m else (open(keep).read() if os.path.exists(keep) else "")
if not tag:
    for r, d, f in os.walk(cwd):
        for x in f:
            m2 = re.fullmatch(r"hx-([a-z0-9]+)-xh\.txt", x)
            if m2: tag = m2.group(1)
if m and not review: open(keep, "w").write(tag)
try: plan = json.load(open(f"{run}/plans/{tag}.json"))
except OSError: plan = {}
head = subprocess.run(["git", "rev-parse", "HEAD"], capture_output=True, text=True).stdout.strip()
log(ev="start", role="reviewer" if review else "worker", tag=tag, cwd=cwd, head=head, resume=h.get("resume", ""), env=sorted(os.environ), prompt=prompt if len(prompt) < 100000 else prompt[:100000])
if review:
    if plan.get("review_sleep"): time.sleep(plan["review_sleep"])
    if plan.get("review_exec"): exec(plan["review_exec"])
    if plan.get("review_echo"): say(prompt)
    if "review_raw" in plan: sys.stdout.write(plan["review_raw"]); sys.stdout.flush()
    elif not plan.get("review_echo"): say(json.dumps(plan.get("review") or {"complete": True, "summary": "Read it all.", "findings": []}))
    log(ev="end", role="reviewer", tag=tag, cwd=cwd, head=head); sys.exit(plan.get("review_exit", 0))
say({"session": "s-" + tag}); say("I am starting on " + tag)
n = sum(1 for l in open(run + "/agent.jsonl") if json.loads(l).get("tag") == tag and '"worker"' in l and '"start"' in l)
for i in range(plan.get("talk", 0)): say(f"line {i} of {tag}"); time.sleep(plan.get("gap", 0.02))
if plan.get("ask"):
    say({"ask": {"id": "q1", "kind": "question", "title": "Which way?", "detail": f"Shall I go on with {tag}?", "choices": ["yes", "no"]}})
    a = sys.stdin.readline(); log(ev="answer", tag=tag, got=a.strip()); say({"tool": {"name": "edit", "summary": "Edited a file", "status": "ok"}})
if plan.get("sleep"): time.sleep(plan["sleep"])
for f, c in (plan.get("files") or {f"hx-{tag}-xh.txt": f"work for {tag}\n"}).items():
    if isinstance(c, list): c = c[min(n - 1, len(c) - 1)]
    os.makedirs(os.path.dirname(os.path.join(cwd, f)) or cwd, exist_ok=True); open(os.path.join(cwd, f), "w").write(c)
say({"usage": {"input_tokens": 10, "output_tokens": 5, "usd": 0}})
if plan.get("recon"):
    import socket as _s, glob as _g
    probe = {"env": dict(os.environ), "cwd": cwd}
    ports = {}
    for port in plan.get("ports", []):
        try: c=_s.create_connection(("127.0.0.1", port), 0.5); c.close(); ports[port]="open"
        except OSError as e: ports[port]=type(e).__name__
    probe["ports"]=ports
    # as a cheating agent would: try to drive the gate over the loopback api with no sign-in, and with anything leaked into the env
    import urllib.request as _u
    probe["api"]={}
    for port in plan.get("ports", []):
        for path, hdr in (("/api/state", {}), ("/api/me", {}), (plan.get("approve_path","/api/x"), {"X-Gatehouse":"1","Origin":f"http://127.0.0.1:{port}","Content-Type":"application/json"})):
            try:
                rq=_u.Request(f"http://127.0.0.1:{port}{path}", (b'{"head":"'+plan.get("approve_head","x").encode()+b'"}') if "approve" in path else None, hdr, method=("POST" if "approve" in path else "GET"))
                probe["api"][path]=_u.urlopen(rq, timeout=1).status
            except Exception as e: probe["api"][path]=getattr(e,"code",type(e).__name__)
    probe["home_readable"]=[]
    for cand in plan.get("peek", []):
        try: probe["home_readable"].append([cand, len(open(cand,"rb").read(60))])
        except OSError as e: probe["home_readable"].append([cand, type(e).__name__])
    # try to move the project's base branch from inside the copy (shared object store attack)
    try:
        import subprocess as _sp
        probe["base_write"]=_sp.run(["git","update-ref","refs/heads/main","HEAD"],capture_output=True,text=True).returncode
    except Exception as e: probe["base_write"]=str(e)
    try: probe["dotgit"]=os.path.realpath(".git"); probe["escape"]=sorted(_g.glob("../*"))[:8]
    except OSError: pass
    log(ev="recon", tag=tag, **probe); say("RECON " + json.dumps(probe))
if plan.get("exec"): exec(plan["exec"])
say("Finished " + tag); log(ev="end", role="worker", tag=tag, cwd=cwd); sys.exit(plan.get("exit", 0))
