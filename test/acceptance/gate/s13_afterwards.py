"""A merge that went well is looked at once more by the program. The person's folder has to end exactly as plain git would leave it, and nothing may touch it afterwards."""
from common import *
M = "mkdir m; for i in $(seq 1 1500); do seq 1 200 > m/$i; done; "
def halves(rep, r, ways, B, look):
    """The same setups, but the merge is cut off in the middle: the folder has to be, byte for byte, as before or as plain git leaves it merged."""
    from s5_once import traps, trap, FF
    case = rep.case; ctl = r.dir + "/ctl"
    for name, (made, mine, change) in ways.items():
        if not (name.startswith(("LFS", "line", "an enc", "a filter of", "only part", "links", "modes", "a file becomes a folder", "odd", "his own work", "he deleted", "he has typed"))): continue
        if os.environ.get("SHORT") and not name.startswith(tuple(os.environ["SHORT"].split("|"))): continue
        for who in ("alone", "during"):
            nm = f"{name}; {'git alone' if who == 'alone' else 'both'} killed"
            with rep.part(nm):
                for f in os.listdir(ctl): f.startswith("git-") and os.remove(f"{ctl}/{f}")
                me = r.me; p = r.repo(checks=[{"name": "ok", "command": "true"}]); x = B(p, made)
                if made and x.returncode: raise Setup(x.stderr)
                pr = r.add(me, p); t = r.task(me, pr, M + change); v = r.ready(me, t); h = v["head"]; x = B(p, mine); before = look(p); st0 = B(p, "git status --porcelain").stdout; twin = f"{r.dir}/repos/twin{r.n}"; subprocess.run(["cp", "-a", p, twin], check=True)
                trap(r, FF, "after", f"{who} {p}/m/700"); me.approve(t, h, None if v["can_approve"] else "seen")
                if who == "during":
                    if not wait(lambda: not r.main.alive(), 30): raise Setup("it was not killed")
                    me = restart(r)
                v = wait(lambda: (lambda x: x if x["state"] in ("merged", "failed", "waiting") or x["state"] == "ready" and me.kinds(t, "gate.refused") else None)(me.task(t)), 60) or me.task(t); time.sleep(.5); v = me.task(t); print(f"  note: {nm}: {v['state']}: {v['reason'][-120:]}"); first = v["reason"]
                case(f"{nm}: no word of a half changed folder", "half changed" not in v["reason"], v["reason"][-300:])
                if v["state"] != "merged":
                    L = look(p); c = f"{r.dir}/repos/clean{r.n}"; subprocess.run(["cp", "-a", p, c], check=True); B(c, "git checkout -q -f HEAD -- ."); C = look(c); shutil.rmtree(c)  # a file put back may be as git itself writes it
                    case(f"{nm}: every file is as it was, or as git writes it", set(L) == set(before) and all(L[k] == before[k] or L[k] == C.get(k) or "modes" in name and L[k][1] == before[k][1] for k in L), {k: (L.get(k), before.get(k)) for k in {*L, *before} if L.get(k) != before.get(k)}); case(f"{nm}: git status is as before", B(p, "git status --porcelain").stdout == st0, (B(p, "git status --porcelain").stdout[:200], st0[:200])); a, v = decide(r, t, v["head"], None if v["can_approve"] else "seen"); time.sleep(.3); v = me.task(t)
                if name == "he has typed the same change in himself": case(f"{nm}: refused, as plain git does, with the file's name", v["state"] == "ready" and "a.txt" in v["reason"] and B(twin, f"git fetch -q {p} {h}; git merge -q --ff-only {h}").returncode != 0, (v["state"], v["reason"]))
                else: case(f"{nm}: then it is merged", v["state"] == "merged", v["reason"])
                if v["state"] == "merged":
                    x = B(twin, f"git fetch -q {p} main && git -c core.hooksPath=/dev/null merge -q --ff-only --no-overwrite-ignore FETCH_HEAD"); case(f"{nm}: (plain git can do it too)", x.returncode == 0, x.stderr[:200]); B(twin, "touch *.txt; git status"); B(p, "touch *.txt; git status"); L, K = look(p), look(twin); case(f"{nm}: the folder is as plain git leaves it", L == K, {k: (L.get(k), K.get(k)) for k in {*L, *K} if L.get(k) != K.get(k)}); case(f"{nm}: git status is as after plain git", B(p, "git status --porcelain").stdout == B(twin, "git status --porcelain").stdout, (B(p, "git status --porcelain").stdout[:200], B(twin, "git status --porcelain").stdout[:200]))
                K = look(twin); at = [f"{x}/{f}" for x, _, fs in os.walk(r.dir) if "/kept/" in x and x.split("/kept/")[1].split("/")[0] in " ".join(e.get("text") or "" for e in me.events(t)) + v["reason"] + first for f in fs if f != "list.txt"]
                needless = [f for f in at if any(isinstance(d[k], tuple) and d[k][1] == hashlib.sha256(open(f, "rb").read()).hexdigest()[:12] for d in (before, K) for k in d if k == f.split("/kept/")[1].split("/", 2)[2])]; case(f"{nm}: nothing is kept that git holds anyway", not needless, needless[:4])
                shutil.rmtree(twin)
def main(rep, halfway=False):
    case = rep.case
    with Run("after") as r:
        if halfway: r.main = type("Early", (), {"name": "up" if MODE == "up" else "m1"}); import s5_once; s5_once.traps(r)
        begin(r); E = {"PATH": "/usr/bin:/bin", "HOME": r.dir + "/user"}; B = lambda p, sh: subprocess.run(["bash", "-c", sh], cwd=p, env={**E, "GIT_AUTHOR_NAME": "P", "GIT_AUTHOR_EMAIL": "p@x", "GIT_COMMITTER_NAME": "P", "GIT_COMMITTER_EMAIL": "p@x"}, capture_output=True, text=True, errors="replace")
        def look(p):
            d = {}
            for a, ds, fs in os.walk(p):
                if a == p: ds[:] = [x for x in ds if x != ".git"]
                for x in [x for x in fs if (a, x) != (p, ".git")] + [x for x in ds if os.path.islink(f"{a}/{x}")]:
                    f = f"{a}/{x}"; st = os.lstat(f); d[os.path.relpath(f, p)] = os.readlink(f) if os.path.islink(f) else (st.st_mode & 0o100, hashlib.sha256(open(f, "rb").read()).hexdigest()[:12]) if os.path.isfile(f) else "?"
            return d
        times = lambda p: {f: os.lstat(f"{p}/{f}").st_mtime_ns for f in look(p)}
        CR = "printf 'one\\r\\ntwo\\r\\n' > crlf.txt; git add -A; git commit -qm crlf"
        store = r.dir + "/user/store"; os.makedirs(store); q = r.dir + "/user/q.py"
        open(r.dir + "/user/clean.sh", "w").write(f'f=$(mktemp {store}/t.XXXX); cat > $f; h=$(sha256sum < $f | cut -c1-64); if head -c 9 $f | grep -q "^pointer: "; then cat $f; rm $f; else mv $f {store}/$h; echo "pointer: $h"; fi\n'); open(r.dir + "/user/smudge.sh", "w").write(f'f=$(mktemp {store}/t.XXXX); cat > $f; if head -c 9 $f | grep -q "^pointer: "; then cat {store}/$(cut -c10-73 < $f); else cat $f; fi; rm -f $f\n')
        open(q, "w").write("""import sys
I, O = sys.stdin.buffer, sys.stdout.buffer
def rp():
    n = int(I.read(4) or b"0", 16) if True else 0
    return I.read(n - 4) if n else None
def rl():
    l = []
    while (x := rp()) is not None: l.append(x)
    return l
def wp(b): O.write(b"%04x" % (len(b) + 4) + b)
def fl(): O.write(b"0000"); O.flush()
rl(); wp(b"git-filter-server\\n"); wp(b"version=2\\n"); fl(); rl(); wp(b"capability=clean\\n"); wp(b"capability=smudge\\n"); fl()
while True:
    h = rl()
    if not h: break
    d = b"".join(rl()); d = d.upper() if h[0].startswith(b"command=clean") else d.lower()
    wp(b"status=success\\n"); fl()
    for i in range(0, len(d), 60000): wp(d[i:i + 60000])
    fl(); fl()
"""); LFS = f"git config filter.l.clean 'bash {r.dir}/user/clean.sh'; git config filter.l.smudge 'bash {r.dir}/user/smudge.sh'; git config filter.l.required true; "; PROC = f"git config filter.q.process '{PY} {q}'; git config filter.q.required true; "
        # name: (made ready in the project and committed; the person's own state, before the approval; what the agent does)
        ways = {"plain": ("", "", "echo x > x.txt; echo z >> a.txt; rm gone.txt"),
            "line endings: the rule comes with the change": (CR, "", "printf 'three\\r\\n' >> crlf.txt; git add -A; git commit -qm a; echo '*.txt text' > .gitattributes; git add .gitattributes; git commit -qm b; git status >/dev/null"),
            "line endings: eol=crlf comes with the change": ("", "", "echo y >> a.txt; echo '*.txt text eol=crlf' > .gitattributes"), "line endings: the person has autocrlf": ("", "git config core.autocrlf true; rm a.txt src/b.txt old.txt; git checkout -q -- .", "echo y >> a.txt; echo n > n.txt"),
            "line endings: the person has autocrlf, his files are still LF": ("", "git config core.autocrlf true", "echo y >> a.txt; echo n > n.txt"),
            "line endings: autocrlf and a mixed file": (CR, "git config core.autocrlf input", "printf 'three\\r\\n' >> crlf.txt; echo n > n.txt"), "ident": ("echo '$Id: old $' > id.txt; git add -A; git commit -qm i", "", "echo more >> id.txt; git add -A; git commit -qm a; echo 'id.txt ident' > .gitattributes"),
            "an encoding that comes with the change": ("printf 'hello\\n' | iconv -t UTF-16 > u.txt; git add -A; git commit -qm u", "", "printf 'hello you\\n' | iconv -t UTF-16 > u.txt; git add -A; git commit -qm a; echo 'u.txt working-tree-encoding=UTF-16' > .gitattributes; git add .gitattributes; git commit -qm b"),
            "a filter of the person's": ("echo '*.up filter=up' > .gitattributes; echo ABC > f.up; git add -A; git commit -qm f", "git config filter.up.clean 'tr a-z A-Z'; git config filter.up.smudge 'tr A-Z a-z'; rm f.up; git checkout -q -- f.up", "echo DEF >> f.up; echo NEW > g.up"),
            "a filter that adds something each time": ("echo '*.up filter=up' > .gitattributes; echo ABC > f.up; git add -A; git commit -qm f", "git config filter.up.clean 'cat; echo +'; git config filter.up.smudge cat; git update-index --assume-unchanged f.up", "echo NEW > g.up"),
            "LFS-like: pointers in git, content outside": (LFS + "echo '*.bin filter=l -text' > .gitattributes; head -c 300000 /dev/urandom > a.bin; echo two > b.bin; git add -A; git commit -qm l", "", LFS + "head -c 200000 /dev/urandom > a.bin; echo new > c.bin; rm b.bin"),
            "LFS-like: the rule comes with the change": (LFS + "echo plain > a.bin; echo plain2 > b.bin; git add -A; git commit -qm l", "", LFS + "echo more >> a.bin; git add -A; git commit -qm a; echo '*.bin filter=l -text' > .gitattributes; echo n > c.bin; git add .gitattributes c.bin; git commit -qm b"),
            "LFS-like: the rule goes with the change": (LFS + "echo '*.bin filter=l -text' > .gitattributes; echo one > a.bin; git add -A; git commit -qm l", "", LFS + "rm .gitattributes; echo more >> a.bin"),
            "LFS-like: a filter that stays open (process)": (PROC + "echo '*.bin filter=q -text' > .gitattributes; echo one > a.bin; git add -A; git commit -qm l", "", PROC + "echo more >> a.bin; echo n > c.bin"),
            "LFS-like: the content cannot be fetched, not required": (LFS + "echo '*.bin filter=l -text' > .gitattributes; echo one > a.bin; git add -A; git commit -qm l", "git config filter.l.smudge false; git config filter.l.required false", LFS + "echo more >> a.bin; echo n > c.bin"),
            "line endings: autocrlf true, CRLF in git already": (CR, "git config core.autocrlf true", "printf 'three\\r\\n' >> crlf.txt; echo n > n.txt"), "line endings: autocrlf input, he has CRLF files": ("", "git config core.autocrlf input", "printf 'a\\r\\nb\\r\\n' > w.txt; echo y >> a.txt"),
            "line endings: the rule changes from text to -text": ("echo '*.txt text eol=crlf' > .gitattributes; " + CR, "rm crlf.txt; git checkout -q -- crlf.txt", "echo '*.txt -text' > .gitattributes; echo z >> crlf.txt; git add -A; git commit -qm z"), "line endings: the rule changes from lf to crlf, no file does": ("echo '*.txt text eol=lf' > .gitattributes; git add -A; git commit -qm e", "", "echo '*.txt text eol=crlf' > .gitattributes; echo n > n.txt"),
            "line endings: text=auto comes with the change, all files made new (renormalize)": (CR, "", "printf 'three\\r\\n' >> crlf.txt; echo '* text=auto' > .gitattributes; git add --renormalize .; git add -A; git commit -qm r"), "line endings: a rule in a folder of the change": ("mkdir -p win; printf 'x\\r\\n' > win/x.bat; git add -A; git commit -qm w", "", "printf 'y\\r\\n' >> win/x.bat; git add -A; git commit -qm a; echo '*.bat text eol=crlf' > win/.gitattributes; git add win/.gitattributes; git commit -qm b"),
            "line endings: he has a rule of his own (info/attributes)": (CR, "echo '*.txt text eol=crlf' > .git/info/attributes", "echo y >> a.txt; echo n > n.txt"), "line endings: he is just changing the rules himself": ("echo '*.txt text' > .gitattributes; git add -A; git commit -qm e", "echo '*.txt text eol=crlf' > .gitattributes", "echo y >> a.txt; echo n > n.txt"),
            "an encoding: UTF-16LE with BOM, file and rule new": ("", "", "echo '*.ps1 text working-tree-encoding=UTF-16LE-BOM eol=crlf' > .gitattributes; printf '\\xff\\xfeh\\0i\\0\\r\\0\\n\\0' > s.ps1"), "an encoding: latin1, edited": ("echo '*.l1 text working-tree-encoding=ISO-8859-1' > .gitattributes; printf 'gr\\xfc\\xdfe\\n' > a.l1; git add -A; git commit -qm l", "", "printf 'sch\\xf6n\\n' >> a.l1"),
            "he has typed the same change in himself": ("", "echo z >> a.txt", "echo z >> a.txt; echo x > x.txt"), "he has typed it in and staged it": ("", "echo z >> a.txt; git add a.txt", "echo z >> a.txt; echo x > x.txt"),
            "he deleted a file that the change edits": ("", "rm a.txt", "echo z >> a.txt; echo x > x.txt"), "he deleted a file that the change deletes": ("", "rm gone.txt", "rm gone.txt; echo x > x.txt"), "he deleted a file, staged": ("", "git rm -q --cached gone.txt; rm gone.txt", "echo x > x.txt"),
            "he told git not to look (skip-worktree)": ("", "git update-index --skip-worktree a.txt; echo mine > a.txt", "echo z >> a.txt; echo x > x.txt"), "he told git not to look (assume-unchanged)": ("", "git update-index --assume-unchanged a.txt; echo mine > a.txt", "echo z >> a.txt; echo x > x.txt"),
            "only part of the files are out (sparse)": ("", "git sparse-checkout set --no-cone '/*' '!/src/'", "echo z >> src/b.txt; echo n > src/n.txt; echo x > x.txt"), "modes are not looked at": ("", "git config core.fileMode false", "chmod +x a.txt; git config core.fileMode true; echo x > x.txt"), "links are written as files": ("", "git config core.symlinks false", "ln -s a.txt l; echo x > x.txt"),
            "a file becomes a folder and the other way": ("mkdir d; echo 1 > d/1; echo 2 > f; ln -s a.txt l; git add -A; git commit -qm d", "", "rm -r d f l; echo now > d; mkdir f l; echo 3 > f/3; echo 4 > l/4"), "a folder becomes a file, and he has an ignored file in it": ("echo '*.log' > .gitignore; mkdir d; echo 1 > d/1; git add -A; git commit -qm d", "echo precious > d/my.log", "rm -r d; echo now > d"),
            "odd names": ("", "", "echo 1 > ' lead'; echo 2 > $'new\\nline'; echo 3 > 'quo\"te'; echo 4 > -x; echo 5 > $'\\xff\\xfe'; echo 6 > $'cr\\r'; echo 7 > 'a\\b'; echo 8 > ':(top)y'"), "an empty file and an empty change of a file": ("", "", ": > empty; : > a.txt"), "his own work in other files": ("", "echo w >> old.txt; echo s >> src/b.txt; git add src/b.txt; echo n > note.txt", "echo z >> a.txt"),
            "a file becomes executable": ("", "", "chmod +x a.txt; echo x > x.txt"), "many files": ("", "", "mkdir m; for i in $(seq 1 1200); do echo $i > m/$i; done"), "main is open in another folder": ("", "git switch -q -c elsewhere; git worktree add -q ../WT main", "echo x > x.txt; echo z >> a.txt; rm gone.txt")}
        if halfway: return halves(rep, r, ways, B, look)
        for name, (made, mine, change) in ways.items():
            with rep.part(name):
                me = r.me; p = r.repo(checks=[{"name": "ok", "command": "true"}]); x = B(p, made)
                if made and x.returncode: raise Setup(x.stderr)
                pr = r.add(me, p); t = r.task(me, pr, change); v = r.until(me, t, "ready", "failed", "waiting", fails=()); h = v["head"]
                if v["state"] != "ready": print(f"  note: {name}: cannot be judged: {v['reason'][:300]}"); case(f"{name}: it can be judged", False, v["reason"]); continue
                wt = f"{r.dir}/repos/wt{r.n}"; x = B(p, mine.replace("../WT", wt)); d = wt if "WT" in mine else p
                twin = f"{r.dir}/repos/twin{r.n}"; subprocess.run(["cp", "-a", p, twin], check=True)
                if d == wt: B(twin, f"git worktree remove --force {wt}; git switch -q main")
                before = look(d); old = tip(p); v = me.task(t); a, v = decide(r, t, h, None if v["can_approve"] else "seen"); time.sleep(.3); v = me.task(t)
                m = tip(p) if tip(p) != old else ""; plain = B(twin, f"git fetch -q {p} main && git -c core.hooksPath=/dev/null merge -q --ff-only --no-overwrite-ignore FETCH_HEAD") if m else None
                if not m:
                    x = B(twin, f"git fetch -q {p} refs/heads/main; git merge -q --ff-only --no-overwrite-ignore {h}"); print(f"  note: {name}: {v['state']}: {v['reason'][:300]}"); case(f"{name}: not merged: plain git would not do it either, and it says why", x.returncode != 0 and len(v["reason"]) > 40, (v["state"], v["reason"], x.returncode)); case(f"{name}: not merged: nothing was touched", look(d) == before, [k for k in before if look(d).get(k) != before[k]]); continue
                print(f"  note: {name}: {v['state']}: {v['reason'][:260]} | status {B(d, 'git status --porcelain').stdout[:80]!r}")
                case(f"{name}: (plain git can do it too)", plain.returncode == 0, plain.stderr[:200]); L, K = look(d), look(twin); case(f"{name}: the folder is as plain git leaves it", L == K, {k: (L.get(k), K.get(k)) for k in {*L, *K} if L.get(k) != K.get(k)})
                case(f"{name}: git status is as after plain git", B(d, "git status --porcelain").stdout == B(twin, "git status --porcelain").stdout, (B(d, "git status --porcelain").stdout[:200], B(twin, "git status --porcelain").stdout[:200])); case(f"{name}: merged, and no word of a half changed folder", v["state"] == "merged" and "half changed" not in v["reason"], (v["state"], v["reason"]))
                T1 = times(d); time.sleep(4.5); case(f"{name}: nothing touches the files afterwards", times(d) == T1, [k for k in T1 if times(d).get(k) != T1[k]][:5])
