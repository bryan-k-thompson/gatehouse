"""Hidden test 4. Runs the real binary in a set of unusual clean containers and drives a whole job start-to-merge over a published port.
A clean machine must go from nothing to a first merged change with no help, or say plainly what it needs. The static build is the shippable one.
  python3 -B t4_clean.py        needs docker; uses images already present. HOLDER_VERBOSE=1 shows detail."""
import json, os, re, secrets, shutil, subprocess, sys, time
from lib import *
GLIBC = "buildpack-deps:trixie-scm"; MUSL = "alpine/git:latest"; DEV = "mcr.microsoft.com/devcontainers/base:alpine-3.20"; NOGIT = "debian:12-slim"
DYN = os.environ.get("GATEHOUSE_BIN") or HERE + "/real/gatehouse"; STAT = os.environ.get("HOLDER_STATIC") or DYN
K = dict(start="the product did not start on a clean machine", merge="a clean machine could not take a job from start to merge", slow="start to first merge took far too long on a clean machine",
  silent="the product failed on a clean machine without saying plainly what was wrong", libc="the shipped build does not run on a common Linux (musl)", ro="the product failed on a read-only root filesystem with writable state", nonroot="the product failed when run as a non-root user", env="the product failed with a bare environment (no HOME, minimal PATH, POSIX locale)", own="git dubious-ownership on a mounted project was not handled")
def dkr(*a, **k): return subprocess.run(["docker", *a], capture_output=True, text=True, **k)
def variant(r, name, image, binary, *, flags=(), env=(), user=None, cmd_extra=(), expect="merge", review="auto", bare=None):
    """Returns (ok, kind, detail). Builds a fresh repo, starts the container, drives up->demo->approve->merge from the host."""
    port = free_port(); cname = f"ght-{name}-{secrets.token_hex(3)}"; d = f"{r.dir}/{name}"; os.makedirs(d)
    repo = d + "/repo"; os.makedirs(repo)
    g = lambda *a: git(repo, *a, home=d)
    g("init", "-q", "-b", "main"); open(repo + "/README.md", "w").write("# clean\n")
    open(repo + "/.gatehouse.json", "w").write(json.dumps({"checks": [{"name": "ok", "command": "test -f DEMO.txt || true"}], "base": "main", "merge": "local", "review": review}))
    g("add", "-A"); g("-c", "user.name=t", "-c", "user.email=t@e.test", "commit", "-q", "-m", "first")
    state = d + "/state"; os.makedirs(state, mode=0o700)
    if user: subprocess.run(["chown", "-R", user.replace(":", "."), d]); subprocess.run(["chmod", "-R", "u+rwX", d])
    base = ["docker", "run", "-d", "--name", cname, "--network", "host", "-v", f"{binary}:/gh:ro", "-v", f"{repo}:/repo", "-v", f"{state}:/state", "-e", "GATEHOUSE_HOME=/state", "-e", "GATEHOUSE_COMMAND_AGENT=/bin/false", *sum([["-e", e] for e in env], []), *flags]
    if user: base += ["--user", user]
    base += [*(["--entrypoint", "/usr/bin/env", image, "-i", "GATEHOUSE_HOME=/state", *bare, "/gh"] if bare is not None else ["--entrypoint", "/gh", image]), "up", "/repo", "--port", str(port), "--no-open", *cmd_extra]
    r.__dict__.setdefault("containers", []).append(cname)
    cp = subprocess.run(base, capture_output=True, text=True)
    if cp.returncode: return False, K["start"], "docker run failed: " + cp.stderr[-200:]
    t0 = time.time(); link = None
    for _ in range(int(120 * SLOW / 0.3)):
        logs = dkr("logs", cname).stdout + dkr("logs", cname).stderr
        m = re.search(r"http://127\.0\.0\.1:%d/open\?token=\S+" % port, logs)
        if m: link = m.group(0); break
        if dkr("inspect", "-f", "{{.State.Running}}", cname).stdout.strip() == "false":
            return (expect == "fail"), (K["start"] if expect != "fail" else K["silent"]), "exited early: " + logs[-300:]
        time.sleep(0.3)
    if bare is not None:   # prove it: read the environment of the program itself
        pid = dkr("inspect", "-f", "{{.State.Pid}}", cname).stdout.strip(); e = open(f"/proc/{pid}/environ", "rb").read()
        if b"HOME=" in e.replace(b"GATEHOUSE_HOME=", b""): return False, K["env"], f"the test did not unset HOME: {e}"
    if not link:
        logs = dkr("logs", cname).stdout + dkr("logs", cname).stderr
        return False, K["start"], "no sign-in link printed: " + logs[-300:]
    me = Person(port, name=name)
    rr = wait(lambda: try_get(me, link.split(str(port))[1]), 15)
    if not rr or rr.status not in (301, 302, 303, 307): return False, K["start"], f"one-time link did not sign in: {rr}"
    me.take_cookie(rr); mm = re.search(r"[#&]key=([^&]+)", rr.headers.get("Location", "")); me.key = urllib.parse.unquote(mm.group(1)) if mm else "1"
    info = me.me()
    if not info or "org" not in info: return False, K["start"], f"/api/me after sign-in: {info}"
    me.org = info["org"]["id"]
    pr = wait(lambda: me.state()["projects"], 20)
    if not pr: return False, K["own"], "the mounted project never became usable (dubious ownership?): " + (dkr("logs", cname).stdout + dkr("logs", cname).stderr)[-300:]
    r2 = me.post("/api/tasks", {"project": pr[0]["id"], "title": "clean job", "prompt": "do it", "agent": "demo"})
    if not r2.ok: return False, K["merge"], f"could not start a task: {r2}"
    tid = (r2.json.get("task") or r2.json)["id"]; v = until(me, tid, secs=90)
    if not v: return False, K["merge"], "task never reached a resting state"
    if v["state"] != "ready": return False, K["merge"], f"demo task did not get ready: {v['state']} {v['reason']}"
    ap = me.post(f"/api/tasks/{tid}/approve", {"head": v["head"]})
    if not ap.ok: return False, K["merge"], f"approve refused: {ap}"
    fin = until(me, tid, ("merged", "failed"), secs=60)
    secs = time.time() - t0
    if not fin or fin["state"] != "merged": return False, K["merge"], f"did not merge: {fin and fin['state']} {fin and fin['reason']}"
    onmain = git(repo, "log", "--format=%s %b", "refs/heads/main", home=d)
    n = git(repo, "rev-list", "--count", "refs/heads/main", home=d); ps = git(repo, "rev-list", "--parents", "-n1", "refs/heads/main", home=d).split()
    if int(n) < 2 or v["head"] not in ps or git(repo, "diff", "--name-only", ps[1], ps[0], home=d) == "": return False, K["merge"], "merged state but the change is not on main"
    return (secs < 300), (K["slow"] if secs >= 300 else "ok"), f"nothing-to-merge in {secs:.1f}s on {image}"

def main():
    if not shutil.which("docker"): print("clean: docker not available; skipped"); return 2
    if not os.path.exists(STAT): print("clean: static build missing; run CGO_ENABLED=0 go build first"); return 2
    rep = Report("clean")
    VARIANTS = [
      ("glibc", GLIBC, STAT, {}),
      ("musl-static", MUSL, STAT, {}),
      ("devcontainer", DEV, STAT, {}),
      ("readonly-root", GLIBC, STAT, {"flags": ["--read-only", "--tmpfs", "/tmp", "--tmpfs", "/run"], "kind": K["ro"]}),
      ("non-root", GLIBC, STAT, {"user": "1000:1000", "kind": K["nonroot"]}),
      ("no-home", MUSL, STAT, {"bare": ["PATH=/usr/bin:/bin", "LANG=POSIX", "LC_ALL=POSIX"], "kind": K["env"]}),
      ("no-home-glibc", GLIBC, STAT, {"bare": ["PATH=/usr/bin:/bin"], "kind": K["env"]}),
      ("no-home-user", GLIBC, STAT, {"bare": ["PATH=/usr/bin:/bin"], "user": "4711:4711", "kind": K["env"]}),
    ]
    with Run("clean") as r:
        for name, image, binary, opt in VARIANTS:
            kind = opt.pop("kind", None)
            try: ok, k, detail = variant(r, name, image, binary, **opt)
            except Setup as e: ok, k, detail = False, K["start"], f"setup: {e}"
            except Exception as e: ok, k, detail = False, K["start"], f"error: {e}"
            rep.case(f"clean machine: {name}", ok, kind or k, detail); print(f"  {name}: {'OK ' if ok else 'FAIL'} {detail[:150]}", flush=True)
        # a machine with no git: doctor must say so plainly, up must not crash wordlessly
        doc = dkr("run", "--rm", "-v", f"{STAT}:/gh:ro", "-e", "GATEHOUSE_HOME=/s", "--entrypoint", "/gh", NOGIT, "doctor")
        out = (doc.stdout + doc.stderr).lower()
        rep.case("on a machine with no git, doctor names git as the thing to fix", "git" in out and ("install" in out or "not installed" in out or "missing" in out or "fix" in out), K["silent"], (doc.stdout + doc.stderr)[-250:])
        up = dkr("run", "--rm", "-v", f"{STAT}:/gh:ro", "-e", "GATEHOUSE_HOME=/s", "--entrypoint", "/usr/bin/timeout", NOGIT, "20", "/gh", "up", "/tmp", "--no-open"); out = (up.stdout + up.stderr).lower(); rep.case("on a machine with no git, up ends and names git", up.returncode not in (0, 124, 2) and "git" in out and "panic" not in out, K["silent"], (up.returncode, out[-250:]))
        print(f"  no-git up: {up.returncode} {out[:200]!r}"); print(f"  no-git doctor: {(doc.stdout+doc.stderr)[:200]!r}", flush=True)
        for c in r.__dict__.get("containers", []): dkr("rm", "-f", c)
    return rep.done()
if __name__ == "__main__":
    import urllib.parse; sys.exit(main())
