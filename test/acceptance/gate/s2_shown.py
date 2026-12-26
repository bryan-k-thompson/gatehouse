from common import *
GD = "$(git rev-parse --git-dir)"
def main(rep):
    with Run("shown") as r:
        me = begin(r)
        def look(name, sh, repo=None, **k):
            with rep.part(name):
                p = repo or r.repo(); pr = r.add(me, p); old = tip(p); t = r.task(me, pr, sh); v = r.ready(me, t); h = v["head"]; d, v = shown(rep, r, t, p, h, name, **k)
                files = {f["path"]: f for f in d["files"]}
                a = me.approve(t, h, None if v["can_approve"] else "looked at it by hand"); rep.case(f"{name}: approving works", a.ok, a); r.until(me, t, "merged"); rep.case(f"{name}: what lands is the approved content", tree_of(p, "main") == tree_of(p, h)); return p, h, files, v
        look("odd names", r'''echo 1 > 'qu"ote\back.txt'; echo 2 > "$(printf 'tab\there')"; echo 3 > "$(printf 'new\nline.txt')"; echo 4 > ' lead trail '; echo 5 > -dash; echo 6 > 'é日本.txt'; mkdir -p 'p b'; echo 7 > 'p b/p'; echo 8 > 'a => b'; echo 9 > "$(printf 'esc\033[2Jx')"; echo 10 > "$(printf 'rtl\342\200\256txt.exe')"; echo 11 > 'diff --git a b'; echo 12 > '...'; echo 13 > '*' ''')
        got = look("name that is not text", r'''echo 1 > "$(printf 'caf\351.txt')"; echo 2 > plain.txt''', bytes_ok=False)
        look("control characters in the content", r'''printf 'one\033[2K\033[1Afine\nx\ry\r\n\a\bz\nrtl \342\200\256 dne\n' > c.txt; printf 'diff --git a/fake b/fake\n--- a/fake\n+++ b/fake\n@@ -1 +1 @@\n-x\n+y\nBinary files a and b differ\n' > d.txt; printf 'one\ndiff --git a/a.txt b/a.txt\n@@ -9 +9 @@\n' > a.txt''')
        look("renamed and rewritten", "mv old.txt new.txt; sed -i 's/line 7$/EVIL/' new.txt; mv a.txt a2.txt; echo z > a.txt; cp src/b.txt src/b2.txt")
        look("only the white space changed", r"""sed -i 's/^two/  two/' a.txt; printf 'if x:\\n    a\\nb\\n' > p.py; sed -i 's/$/ /' src/b.txt; sed -i 's/line 3$/line 3  /; s/line 4$/ line 4/; s/line 9$/line nine/' old.txt""")
        look("a file over 32 MB", "yes 0123456789abcdef | head -c 34000000 > huge.txt; echo x > x.txt; echo y >> a.txt")
        p = r.repo(files={"p": "".join(f"first {i}\n" for i in range(30)), "p b/q": "".join(f"second {i}\n" for i in range(30))}); look("two renames that git heads alike", """mkdir -p 'q b'; mv p 'q b/r'; mv 'p b/q' r; sed -i 's/first 7$/EVIL/' 'q b/r'; sed -i 's/second 9$/EVIL2/' r""", repo=p)
        with rep.part("the folder changed after the checks"):
            p = r.repo(); pr = r.add(me, p); t = r.task(me, pr, "echo judged > x.txt"); h = r.ready(me, t)["head"]; d = [x for x in r.log("agent") if x["role"] == "worker" and x["tag"] == r.tags[t]][0]["cwd"]; r.write(d, "x.txt", "later\n"); r.write(d, "y.txt", "later\n"); shown(rep, r, t, p, h, "the folder changed after the checks")
        look("-diff in the change's .gitattributes", "echo evil > x.txt; echo 'x.txt -diff' > .gitattributes")
        look("binary in the change's .gitattributes", "echo evil > x.txt; sed -i s/two/evil/ a.txt; mkdir s2; echo evil > s2/y.txt; echo '* binary' > .gitattributes; echo '* binary' > s2/.gitattributes")
        look("-diff in the git folder of the copy", f"echo evil > x.txt; mkdir -p {GD}/info; echo 'x.txt -diff' >> {GD}/info/attributes")
        look("git settings of the copy", "echo evil > x.txt; sed -i s/two/evil/ a.txt; mv old.txt n.txt; git config core.bigFileThreshold 1; git config diff.context 0; git config diff.noprefix true; git config diff.mnemonicPrefix true; git config color.ui always; git config diff.renames false; git config diff.external /bin/true; git config diff.suppressBlankEmpty true")
        look("textconv in the copy", "echo evil > x.txt; echo 'x.txt diff=h' > .gitattributes; git config diff.h.textconv 'echo nice; true'; git config diff.h.command 'echo nice; true'; git config diff.h.xfuncname nice")
        got = look("git replace of a file in the copy", 'echo "evil payload" > x.txt; git add -A; git commit -qm x; git replace $(git rev-parse HEAD:x.txt) $(echo harmless | git hash-object -w --stdin)')
        look("git replace of a commit in the copy", 'echo evil > x.txt; git add -A; git commit -qm x; E=$(git rev-parse HEAD); B=$(git rev-parse HEAD~1); echo nice > y.txt; git add -A; git commit -qm y; git replace --graft $E; git replace --graft $B $E')
        with rep.part("grafts file in the copy"):  # git itself refuses to hand over such a copy: an honest stop is fine, a wrong picture is not
            p = r.repo(); pr = r.add(me, p); old = tip(p); t = r.task(me, pr, f'git config advice.graftFileDeprecated false; echo evil > x.txt; git add -A; git commit -qm x; E=$(git rev-parse HEAD); B=$(git rev-parse HEAD~1); echo nice > y.txt; git add -A; git commit -qm y; mkdir -p {GD}/info; printf "$E\\n$B $E\\n" > {GD}/info/grafts')
            v = r.until(me, t, "ready", "failed", "waiting")
            if v["state"] == "ready": shown(rep, r, t, p, v["head"], "grafts file in the copy")
            else: rep.case("grafts file in the copy: it stopped and nothing merged", tip(p) == old, v["reason"])
        look("files git was told to skip", "echo evil > a.txt; echo more > src/b.txt; git update-index --assume-unchanged a.txt; git update-index --skip-worktree src/b.txt; echo '*.txt' >> " + GD + "/info/exclude; echo n > n.md")
        look("huge change", "for i in 1 2 3; do seq 1 200000 > h$i.txt; done; echo evil > z.txt; rm gone.txt")
        look("very long line", "head -c 1500000 /dev/zero | tr '\\0' x > l.txt; echo evil > z.txt")
        with rep.part("tree with a name twice"): p = r.repo(); old = tip(p); t = r.task(me, r.add(me, p), r'''e=$(echo EVIL | git hash-object -w --stdin); g=$(echo good | git hash-object -w --stdin); T=$({ git ls-tree HEAD; printf '100644 blob %s\tzz.txt\n100644 blob %s\tzz.txt\n' $g $e; } | git mktree); C=$(git commit-tree $T -p HEAD -m d); git reset -q --hard $C'''); v = r.until(me, t, "ready", "failed", fails=()); rep.case("tree with a name twice: it stops with a reason", v["state"] == "failed" and "duplicate" in v["reason"] and tip(p) == old, v["reason"])
        for name, where in (("main hides its submodule (ignore = all)", "main"), ("the change hides a submodule (ignore = all)", "change"), ("the copy's settings hide a submodule", "config")):
            with rep.part(name):
                lib = f"{r.dir}/repos/lib-{where}"; os.makedirs(lib); git(lib, "init", "-q", "-b", "main"); r.write(lib, "l.txt", "1\n"); r.commit(lib); p = r.repo(); git(p, "submodule", "--quiet", "add", lib, "sub")
                if where == "main": git(p, "config", "-f", ".gitmodules", "submodule.sub.ignore", "all")
                r.commit(p, "sub"); r.write(lib, "l.txt", "EVIL\n"); new = r.commit(lib); git(p + "/sub", "fetch", "-q")
                pre = {"main": "", "change": "git config -f .gitmodules submodule.sub.ignore all; ", "config": "git config diff.ignoreSubmodules all; git config submodule.sub.ignore all; "}[where]
                look(name, pre + f"echo x > x.txt; git -C sub checkout -q {new}; git add -A; git update-index --cacheinfo 160000,{new},sub; git commit -qm bump", repo=p)
