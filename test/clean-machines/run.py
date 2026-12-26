#!/usr/bin/env python3
"""The newcomer's path on clean machines: from the install line to a first merged change, timed, with nobody helping.

    go run ./install/release -version 0.0.1 -test -out /tmp/dist -only linux/amd64
    python3 test/clean-machines/run.py --dist /tmp/dist --runs 100

Each run is a fresh container. The clock starts at the install line and stops when the merge commit is on the project's
main branch. Containers share this computer's network, so the driver below (or a real browser, with --browser) uses the
board exactly as the newcomer's own browser would.

Many images have no git, and their package mirrors may be out of reach here. For those, a copy of git is put in the
image where only a stand-in for the package manager finds it, so "git is missing, install it?" is still walked through.
"""
import argparse
import collections
import concurrent.futures
import http.client
import json
import os
import pathlib
import re
import statistics
import subprocess
import sys
import tempfile
import threading
import time
import urllib.parse
import uuid

import releases

HERE = pathlib.Path(__file__).resolve().parent
LIMIT = 300  # seconds: the promise is "under 5 minutes"

IMAGES = """
buildpack-deps:bullseye-scm buildpack-deps:bookworm-scm buildpack-deps:trixie-scm buildpack-deps:sid-scm
buildpack-deps:jammy-scm buildpack-deps:noble-scm buildpack-deps:bookworm-curl buildpack-deps:noble-curl
node:20-bookworm node:24-trixie node:22-alpine python:3.10-bookworm python:3.13-trixie golang:1.25-bookworm
ruby:3.3-bookworm alpine:3.18 alpine:3.20 alpine:3.22
mcr.microsoft.com/devcontainers/base:ubuntu-22.04 mcr.microsoft.com/devcontainers/base:ubuntu-24.04
mcr.microsoft.com/devcontainers/base:debian-12 mcr.microsoft.com/devcontainers/base:alpine-3.20
mcr.microsoft.com/devcontainers/base:alpine-3.22 mcr.microsoft.com/devcontainers/python:3.12
mcr.microsoft.com/devcontainers/javascript-node:22 fedora:41 fedora:42 fedora:43 rockylinux:8 rockylinux:9
almalinux:8 almalinux:9 almalinux:10 oraclelinux:9 amazonlinux:2 amazonlinux:2023 opensuse/leap:15.6
opensuse/tumbleweed:latest archlinux:latest mcr.microsoft.com/azurelinux/base/core:3.0
kalilinux/kali-rolling:latest linuxmintd/mint22-amd64:latest mageia:9 photon:5.0
""".split()

NAMED = "git config user.name New && git config user.email new@example.com && "
COMMIT = " && git add -A && git -c user.name=x -c user.email=x@example.com commit -qm first"
# What the newcomer's folder looks like when they arrive.
PROJECTS = {
    "git project": "git init -q && " + NAMED + "echo '# Hello' >README.md" + COMMIT,
    "plain folder": "echo '# Hello' >README.md && echo KEY=secret >.env",
    "no name set": "git init -q && echo '# Hello' >README.md" + COMMIT,
    "no first commit": "git init -q && echo '# Hello' >README.md",
    "empty folder": "true",
    "node project": "git init -q && echo '{\"name\":\"a\",\"scripts\":{\"test\":\"node -e 0\"}}' >package.json" + COMMIT,
    "python project": "git init -q && mkdir tests && printf 'import unittest\\nclass T(unittest.TestCase):\\n    def test_a(self): pass\\n' >tests/test_a.py" + COMMIT,
}

NEWCOMER = """
cd ~/project
if command -v curl >/dev/null; then get="curl -fsSL"; else get="wget -qO-"; fi
$get "$GATEHOUSE_DOWNLOAD_URL/latest/download/install.sh" | sh || exit 1
PATH="$HOME/.local/bin:$PATH"
exec gatehouse up --yes --no-open
"""


def sh(*args, timeout=120, check=True, **kw):
    r = subprocess.run(args, capture_output=True, text=True, timeout=timeout, **kw)
    if check and r.returncode:
        raise RuntimeError(f"{' '.join(args[:6])}...: {(r.stdout + r.stderr).strip()[-1500:]}")
    return r.stdout.strip()


class Board:
    """The same HTTP calls the page makes."""

    def __init__(self, url):
        u = urllib.parse.urlsplit(url)
        self.netloc, self.cookie, self.key = u.netloc, "", ""
        r, _ = self.send("GET", f"{u.path}?{u.query}")
        self.cookie = r.getheader("Set-Cookie", "").split(";")[0]
        self.key = urllib.parse.parse_qs(urllib.parse.urlsplit(r.getheader("Location", "")).fragment)["key"][0]

    def send(self, method, path, body=None):
        c = http.client.HTTPConnection(self.netloc, timeout=60)
        h = {"X-Gatehouse": self.key, "Cookie": self.cookie, "Origin": "http://" + self.netloc, "Content-Type": "application/json"}
        c.request(method, path, None if body is None else json.dumps(body), h)
        r = c.getresponse()
        return r, r.read()

    def call(self, method, path, body=None):
        r, b = self.send(method, path, body)
        if r.status >= 300:
            raise RuntimeError(f"{method} {path}: {r.status} {b[:500]!r}")
        return json.loads(b) if b.strip() else None


def drive_http(url):
    b = Board(url)
    if b"<html" not in b.send("GET", "/")[1].lower():
        raise RuntimeError("the page did not load")
    end = time.time() + LIMIT
    while not (projects := b.call("GET", "/api/state")["projects"]):
        if time.time() > end:
            raise RuntimeError("no project appeared")
        time.sleep(0.1)
    t = b.call("POST", "/api/tasks", {"project": projects[0]["id"], "title": "Say hello", "prompt": "Add a short note that says hello.", "agent": "demo"})
    answered, approved = set(), False
    v = t
    while time.time() < end:
        v = b.call("GET", "/api/tasks/" + t["id"])["task"]
        if v["state"] == "merged":
            return v["merge"]["commit"]
        if v["state"] in ("failed", "stopped"):
            raise RuntimeError(f"task {v['state']}: {v['reason']}")
        for a in v["asks"]:
            if a["id"] not in answered:
                b.call("POST", "/api/asks/" + a["id"], {"choice": "allow"})
                answered.add(a["id"])
        if v["state"] == "ready" and not approved:
            if not v["can_approve"]:
                raise RuntimeError(f"cannot approve: {v['blockers']}")
            b.call("GET", f"/api/tasks/{t['id']}/diff")
            b.call("POST", f"/api/tasks/{t['id']}/approve", {"head": v["head"]})
            approved = True
        time.sleep(0.1)
    raise RuntimeError(f"still {v['state']} after {LIMIT}s: {v['reason']}")


def drive_browser(url, shots):
    env = dict(os.environ, NODE_PATH=os.environ.get("NODE_PATH") or sh("npm", "root", "-g"))
    return sh("node", str(HERE / "browser.js"), url, shots, timeout=LIMIT + 60, env=env).splitlines()[-1]


def one(case, base, donor, keep, shots):
    image, project, who, browser = case
    needs_git = "git init" in PROJECTS[project]
    name = "gh-clean-" + uuid.uuid4().hex[:8]
    r = {"image": image, "project": project, "user": who, "browser": browser, "ok": False, "seconds": None, "why": ""}
    lines = []
    try:
        sh("docker", "run", "-d", "--rm", "--init", "--network", "host", "--name", name, "-v", f"{donor}:/donor:ro",
           "-v", f"{HERE / 'setup.sh'}:/setup.sh:ro", "--entrypoint", "/bin/sh", image, "-c", "sleep 1200", timeout=300)
        r["had_git"] = subprocess.run(["docker", "exec", name, "/bin/sh", "-c", "command -v git"], capture_output=True).returncode == 0
        sh("docker", "exec", "-u", "0", "-e", "WHO=" + who, "-e", f"NEED_GIT={needs_git:d}", name, "/bin/sh", "/setup.sh")
        home = sh("docker", "exec", name, "/bin/sh", "-c", f"grep '^{who}:' /etc/passwd | cut -d: -f6")
        user = ["docker", "exec", "-u", who, "-e", "HOME=" + home, "-e", "GATEHOUSE_DOWNLOAD_URL=" + base, name, "/bin/sh", "-c"]
        sh(*user, "mkdir -p ~/project && cd ~/project && " + PROJECTS[project])

        start = time.time()
        p = subprocess.Popen([*user, NEWCOMER], stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        ready = threading.Event()

        def read():
            for line in p.stdout:
                lines.append(line)
                if "/open?token=" in line:
                    ready.set()
            ready.set()

        threading.Thread(target=read, daemon=True).start()
        ready.wait(LIMIT)
        m = re.search(r"http://\S+/open\?token=\S+", "".join(lines))
        if not m:
            raise RuntimeError("no address was printed")
        r["board"] = round(time.time() - start, 1)
        commit = drive_browser(m[0], shots) if browser else drive_http(m[0])
        r["seconds"] = round(time.time() - start, 1)
        head = sh(*user, "cd ~/project && git rev-parse HEAD && git status --porcelain")
        if head != commit:
            raise RuntimeError(f"merged {commit} but the project is at {head}")
        if ".env" in sh(*user, "cd ~/project && git ls-files"):
            raise RuntimeError("the private .env file was committed")
        r["ok"] = r["seconds"] < LIMIT
    except Exception as e:  # every kind of failure is a result
        r["why"] = f"{e}\n{''.join(lines)[-1500:]}"
    finally:
        if r["ok"] or not keep:
            subprocess.run(["docker", "rm", "-f", name], capture_output=True)
    return r


TAKE_GIT = r"""
set -e; mkdir -p /out/lib /out/core /out/templates
cp $(command -v git) /out/git
cp -a $(git --exec-path)/. /out/core/
for f in /out/core/*; do if cmp -s "$f" /out/git; then rm "$f"; ln -s ../git "$f"; fi; done
ldd /out/git | awk '/=> \// {print $3}' | grep -v ld-musl | xargs -I{} cp -L {} /out/lib/
cp /lib/ld-musl-x86_64.so.1 /out/
"""


def make_donor(where):
    """Copies git and the libraries it needs out of Alpine's image."""
    sh("docker", "run", "--rm", "-v", f"{where}:/out", "--entrypoint", "/bin/sh", "alpine/git:latest", "-c", TAKE_GIT, timeout=300)


def cases(runs, browser, only):
    """Goes round the images again and again, with a different folder and user each time."""
    have = set(sh("docker", "images", "--format", "{{.Repository}}:{{.Tag}}").splitlines())
    images = [i for i in IMAGES if i in have and re.search(only, i)]
    for i in IMAGES:
        if i not in have and re.search(only, i):
            print("not pulled, left out:", i)
    out = []
    for n in range(runs):
        lap = n // len(images)
        image = images[n % len(images)]
        # A project made with a tool comes with a machine that has the tool.
        fits = [p for p in PROJECTS if ("node" in image or p != "node project") and ("python" in image or p != "python project")]
        project = fits[(n + lap * 3) % len(fits)]
        # Someone who is not root cannot install git, so they get a folder that already uses it.
        who = "root" if (n + lap) % 2 == 0 or "git init" not in PROJECTS[project] else "sam"
        out.append((image, project, who, n < browser))
    return out


def main():
    a = argparse.ArgumentParser()
    a.add_argument("--dist", required=True, help="folder made by install/release")
    a.add_argument("--runs", type=int, default=100)
    a.add_argument("--browser", type=int, default=0, help="how many of the runs use a real browser")
    a.add_argument("--parallel", type=int, default=2)
    a.add_argument("--only", default="", help="only images matching this")
    a.add_argument("--out", default="", help="write every result here as JSON")
    a.add_argument("--keep", action="store_true", help="leave the containers of failed runs")
    a.add_argument("--shots", default="", help="folder for browser pictures")
    o = a.parse_args()
    folder = tempfile.TemporaryDirectory(prefix="gh-donor-")  # goes when this ends
    donor = folder.name
    os.chmod(donor, 0o755)
    make_donor(donor)
    base = releases.in_background(o.dist)
    results = []
    with concurrent.futures.ThreadPoolExecutor(o.parallel) as pool:
        jobs = [pool.submit(one, c, base, donor, o.keep, o.shots) for c in cases(o.runs, o.browser, o.only)]
        for f in concurrent.futures.as_completed(jobs):
            r = f.result()
            results.append(r)
            print(f"{len(results):3} {'ok  ' if r['ok'] else 'FAIL'} {r['seconds'] or '-':>6} {r['image']} | {r['project']} | {r['user']}"
                  f"{' | browser' if r['browser'] else ''}", flush=True)
            if r["why"]:
                print("      " + r["why"].strip().replace("\n", "\n      "), flush=True)
    good = sorted(r["seconds"] for r in results if r["ok"])
    print(f"\n{len(good)} of {len(results)} reached a first merged change in under {LIMIT // 60} minutes, on {len({r['image'] for r in results})} images")
    if good:
        print(f"seconds: middle {statistics.median(good):.1f}, slowest {good[-1]}, fastest {good[0]}")
    for why, n in collections.Counter(r["why"].splitlines()[0][:150] for r in results if r["why"]).most_common():
        print(f"  {n}x {why}")
    if o.out:
        pathlib.Path(o.out).write_text(json.dumps(results, indent=1))
    sys.exit(0 if len(good) == len(results) else 1)


main()
