#!/usr/bin/env python3
"""Installs, installs again, updates and uninstalls in clean containers, and checks that damaged and forged downloads
are refused: installer.py OLD_DIST NEW_DIST. Both made by install/release with the same -sign key, NEW with a higher
version."""
import pathlib
import shutil
import subprocess
import sys
import tempfile

import releases

HERE = pathlib.Path(__file__).parent
IMAGES = ["alpine:3.22", "buildpack-deps:noble-curl", "fedora:43", "amazonlinux:2", "opensuse/tumbleweed:latest",
          "mcr.microsoft.com/azurelinux/base/core:3.0", "photon:5.0", "archlinux:latest"]


def version(dist):
    return (pathlib.Path(dist) / "version.txt").read_text().strip()


def variants(new, tmp):
    """Copies of the new release that must be refused."""
    def copy(name):
        d = pathlib.Path(tmp) / name
        shutil.copytree(new, d)
        return d
    broken, unlisted, forged = copy("broken"), copy("unlisted"), copy("forged")
    for f in broken.glob("gatehouse_*"):
        with open(f, "ab") as h:
            h.write(b"x")
    (unlisted / "checksums.txt").write_text("")
    with open(forged / "checksums.txt", "a") as h:
        h.write("\n")
    return {"BROKEN": broken, "UNLISTED": unlisted, "FORGED": forged}


def main(old, new):
    failed = 0
    with tempfile.TemporaryDirectory(prefix="gh-installer-") as tmp:
        env = {k: releases.in_background(d) for k, d in {"OLD": old, "NEW": new, **variants(new, tmp)}.items()}
        env |= {"OLDV": version(old), "NEWV": version(new)}
        settings = [x for k, v in env.items() for x in ("-e", f"{k}={v}")]
        for image in IMAGES:
            r = subprocess.run(["docker", "run", "--rm", "--network", "host", "-v", f"{HERE / 'installer.sh'}:/t.sh:ro", *settings,
                                "--entrypoint", "/bin/sh", image, "/t.sh"], capture_output=True, text=True, timeout=300)
            good = r.stdout.strip().endswith("GOOD")
            failed += not good
            print("ok  " if good else "FAIL", image, "" if good else (r.stdout + r.stderr).strip()[-600:], flush=True)
    return failed


if __name__ == "__main__":
    sys.exit(1 if main(*sys.argv[1:3]) else 0)
