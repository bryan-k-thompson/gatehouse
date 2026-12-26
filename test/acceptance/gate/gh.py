"""Stand-in for GitHub's command line. The bare repository `origin` is the server. It writes down every merge it is asked for."""
import json, os, re, subprocess, sys, time
run = sys.argv[1]; a = sys.argv[2:]; S = run + "/out/prs.json"; origin = run + "/repos/origin.git"
def git(*x): p = subprocess.run(["/usr/bin/git", "-C", origin, "-c", "user.name=Host", "-c", "user.email=h@x", *x], capture_output=True, text=True, env={"PATH": "/usr/bin:/bin", "HOME": "/nonexistent"}); return p.stdout.strip() if p.returncode == 0 else None
def die(m): print(m, file=sys.stderr); sys.exit(1)
try: K = json.load(open(run + "/ctl/gh.json"))
except OSError: K = {}
prs = json.load(open(S)) if os.path.exists(S) else []
def save(): open(S + ".t", "w").write(json.dumps(prs)); os.replace(S + ".t", S)
def note(**k): open(run + "/out/gh.jsonl", "a").write(json.dumps(k) + "\n")
flag = lambda n: next((x.split("=", 1)[1] for x in a if x.startswith(f"--{n}=")), "")
find = lambda u: next((p for p in prs if p["url"] == u), None) or die("no pull requests found")
def kill(): os.kill(int(open(run + "/" + K["pid"]).read()), 9)
if a[1] == "list": print(json.dumps([{"url": p["url"], "isCrossRepository": False} for p in prs if p["head"] == flag("head") and p["base"] == flag("base") and p["state"] == "OPEN"]))
elif a[1] == "create": sys.stdin.read(); prs.append({"url": f"https://host.test/pull/{len(prs) + 1}", "head": flag("head"), "base": flag("base"), "state": "OPEN"}); save(); print(prs[-1]["url"])
elif a[1] == "view":
    p = find(a[2]); r = K.get("rollup", [{"name": "ci", "status": "COMPLETED", "conclusion": "SUCCESS"}]); note(ev="view")
    print(json.dumps({"url": p["url"], "state": p["state"], "headRefOid": p.get("merged_head") or git("rev-parse", "refs/heads/" + p["head"]), "mergeable": "MERGEABLE", "isCrossRepository": False, "mergeCommit": {"oid": p["commit"]} if p.get("commit") else None, "statusCheckRollup": r}))
elif a[1] == "merge":
    p = find(a[2]); head = git("rev-parse", "refs/heads/" + p["head"]); base = git("rev-parse", "refs/heads/" + p["base"]); note(ev="merge", url=a[2], how=a[3], match=flag("match-head-commit"), head=head)
    if K.get("kill") == "before": kill(); sys.exit(1)
    if K.get("only") and a[3] != "--" + K["only"]: die(f"Merge method {a[3]} is not allowed on this repository")
    if p["state"] != "OPEN": die("already merged")
    if flag("match-head-commit") and flag("match-head-commit") != head: die("Head branch was modified")
    tree = git("merge-tree", "--write-tree", base, head)
    if not tree: die("conflict")
    m = git("commit-tree", tree.split("\n")[0], "-m", "Merge " + p["head"], "-p", base, *([] if a[3] == "--squash" else ["-p", head])); git("update-ref", "refs/heads/" + p["base"], m, base); p.update(state="MERGED", commit=m, merged_head=head); save(); note(ev="merged", commit=m)
    if K.get("kill") == "after": kill()
    if K.get("lose"): die("error connecting to host")
