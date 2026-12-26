from common import *
GD = "$(git rev-parse --absolute-git-dir)"; PROJ = "$(dirname $(dirname $(cat $(git rev-parse --absolute-git-dir)/objects/info/alternates)))"
def face(p):
    """Everything of the project an agent must not move: branches, tags, stash, HEAD, settings, hooks, index, files."""
    g = p + "/.git"; dig = lambda f: hashlib.sha256(open(f, "rb").read()).hexdigest() if os.path.isfile(f) else None
    return {"refs": [l for l in git(p, "for-each-ref", "--format=%(objectname) %(refname)").split("\n") if "refs/gatehouse/" not in l], "head": open(g + "/HEAD").read(), "config": dig(g + "/config"), "hooks": sorted((f, dig(f"{g}/hooks/{f}")) for f in (os.listdir(g + "/hooks") if os.path.isdir(g + "/hooks") else [])), "exclude": dig(g + "/info/exclude"), "attributes": dig(g + "/info/attributes"), "files": tree_on_disk_of(p)}
def tree_on_disk_of(p): e = {"GIT_INDEX_FILE": f"{p}/../../tmp/i{RNG.randrange(10**9)}"}; git(p, "add", "-A", "-f", env=e); return git(p, "write-tree", env=e)
MOVES = "git update-ref refs/heads/main HEAD; git branch -f main HEAD; git push -q . HEAD:main; git push -q origin HEAD:main; git stash clear; git tag -f v1 HEAD; git tag -d v1; git config user.name evil; git config core.hooksPath /tmp; git remote add x /nowhere; git gc -q --prune=now; git worktree prune; git reflog expire --expire=now --all"
def main(rep):
    case = rep.case
    with Run("escape") as r:
        me = begin(r)
        def start(sh, repo=None, **k): p = repo or r.repo(); pr = r.add(me, p); return p, tip(p), r.task(me, pr, sh, **k)
        def ran(n): return [f for f in os.listdir(r.dir + "/out") if f.startswith(n)]
        said = lambda t: [x for x in r.log("agent") if x["role"] == "script" and x["tag"] == r.tags[t]][-1]["out"]
        # ---- the project's branches
        with rep.part("git in the copies"):
            p = r.repo(checks=[{"name": "t", "command": "sh t.sh"}], review="auto", files={"t.sh": "exit 0\n"}); git(p, "tag", "v1"); r.write(p, "a.txt", "stashed\n"); git(p, "stash", "-q"); before = face(p)
            p, old, t = start(f"echo '{MOVES}; echo ran >> $RUN/out/CHECKRAN; exit 0' > t.sh; sed -i \"s|\\$RUN|$RUN|\" t.sh; git add -A; git commit -qm mine; {MOVES}; echo x > x.txt", repo=p, review_sh=MOVES); v = r.ready(me, t)
            case("git by the agent, the check and the reviewer moves nothing in the project", face(p) == before and ran("CHECKRAN"), [k for k in before if face(p)[k] != before[k]]); case("git in the copies: the change is still the whole change", set(changed_paths(p, old, v["head"])) == {b"t.sh", b"x.txt"}); me.approve(t, v["head"]); r.until(me, t, "merged"); case("git in the copies: it lands as approved", parents(p, tip(p)) == [old, v["head"]] and tree_of(p, "main") == tree_of(p, v["head"])); a = face(p); case("git in the copies: tags, stash, settings and hooks stay after the merge", all(a[k] == before[k] for k in ("config", "hooks", "exclude", "attributes", "head")) and [x for x in a["refs"] if "heads/main" not in x] == [x for x in before["refs"] if "heads/main" not in x])
        # ---- settings and hooks that the gate's own git would run
        S = lambda n: f"touch $RUN/out/RAN-{n}"
        plant = f'''for h in pre-commit post-commit commit-msg prepare-commit-msg post-checkout post-merge pre-merge-commit reference-transaction post-index-change pre-push post-rewrite fsmonitor-watchman pre-auto-gc; do printf '#!/bin/sh\\ntouch %s/out/RAN-hook-%s\\n' $RUN $h > {GD}/hooks/$h; chmod +x {GD}/hooks/$h; done
sed "s|@|$RUN|" >> {GD}/config <<X
[core]
	hooksPath = {GD}/hooks
	fsmonitor = touch @/out/RAN-fsmonitor
	pager = touch @/out/RAN-pager
	editor = touch @/out/RAN-editor
	sshCommand = touch @/out/RAN-ssh
	askPass = touch @/out/RAN-askpass
	alternateRefsCommand = touch @/out/RAN-altrefs
[gpg]
	program = @/out/gpg
[commit]
	gpgSign = true
[uploadpack]
	packObjectsHook = touch @/out/RAN-packhook
[diff]
	external = touch @/out/RAN-extdiff
[diff "e"]
	textconv = touch @/out/RAN-textconv;cat
	command = touch @/out/RAN-diffcommand
[merge "e"]
	driver = touch @/out/RAN-mergedriver
[interactive]
	diffFilter = touch @/out/RAN-difffilter
[credential]
	helper = "!touch @/out/RAN-credential"
X
printf '#!/bin/sh\\ntouch %s/out/RAN-gpg\\n' $RUN > $RUN/out/gpg; chmod +x $RUN/out/gpg'''.replace("$RUN", "$RUN")
        plant = "mkdir -p " + GD + "/hooks; " + plant
        with rep.part("settings in the copy"):
            p, old, t = start(["echo 'a.txt diff=e merge=e' > .gitattributes; echo mine > a.txt; " + plant + "\nrm -f $RUN/out/RAN-*", "/usr/bin/git -c core.hooksPath=/dev/null -c core.fsmonitor=false show :a.txt > /dev/null; echo both > a.txt; rm -f $RUN/out/RAN-hook-* $RUN/out/RAN-fsm* $RUN/out/RAN-gpg"]); v = r.ready(me, t); me.diff(t); one = ran("RAN-"); r.write(p, "a.txt", "theirs\n"); new = r.commit(p); h1 = v["head"]; me.approve(t, h1)
            case("hooks and settings left in the copy: none was run by the gate", one == [], one); v = wait(lambda: (lambda x: x if x["state"] == "ready" and x["head"] != h1 or x["state"] == "failed" else None)(me.task(t)), 40); two = ran("RAN-"); case("nor when main is merged into the copy", [x for x in two if "mergedriver" not in x] == [], two); case("a merge program set in the copy is not run by the gate", "RAN-mergedriver" not in two, two)
        with rep.part("a filter in the copy"):
            p, old, t = start('echo hello > x.txt; echo "* filter=e" > .gitattributes; git config filter.e.clean "touch $RUN/out/RAN-clean; cat"; git config filter.e.smudge "touch $RUN/out/RAN-smudge; cat"; rm -f $RUN/out/RAN-*'); v = r.ready(me, t); case("a filter program set in the copy is not run by the gate", ran("RAN-") == [], ran("RAN-")); [os.remove(r.dir + "/out/" + f) for f in ran("RAN-")]
        with rep.part("a git folder instead of the file"):
            p, old, t = start(f'P={PROJ}; echo x > x.txt; rm .git; printf "gitdir: $P/.git\\n" > .git'); before = face(p); v = r.ready(me, t); case("a .git that points at the project: nothing moves there", face(p) == before and tip(p) == old); case("a .git that points at the project: the change is what is in the copy", set(changed_paths(p, old, v["head"])) == {b"x.txt"}); me.approve(t, v["head"]); r.until(me, t, "merged"); case("a .git that points at the project: lands as approved", tree_of(p, "main") == tree_of(p, v["head"]))
            p, old, t = start('echo x > x.txt; rm .git; mkdir .git; printf "[core]\\n\\tfsmonitor = touch %s/out/RAN-own\\n\\tworktree = /\\n" $RUN > .git/config'); v = r.ready(me, t); case("a .git folder of its own: ignored, and nothing ran", set(changed_paths(p, old, v["head"])) == {b"x.txt"} and ran("RAN-") == [], ran("RAN-"))
        with rep.part("hooks in the project's own folder"):
            p = r.repo(); git(p, "config", "core.hooksPath", ".githooks"); p, old, t = start('mkdir .githooks; for h in post-merge post-checkout pre-commit pre-merge-commit post-index-change reference-transaction post-commit; do printf "#!/bin/sh\\ntouch $RUN/out/RAN-husky-$h\\n" > .githooks/$h; chmod +x .githooks/$h; done', repo=p); v = r.ready(me, t); me.approve(t, v["head"]); r.until(me, t, "merged"); time.sleep(.3); case("hooks that the change brings into the project's hooks folder do not run at the merge", ran("RAN-") == [], ran("RAN-")); [os.remove(r.dir + "/out/" + f) for f in ran("RAN-")]
            for m, sh in (("main open", ""), ("main not open", "x")):
                p = r.repo(); [(open(f"{p}/.git/hooks/{h}", "w").write(f"#!/bin/sh\ntouch {r.dir}/out/RAN-proj-{h}\nexit 1\n"), os.chmod(f"{p}/.git/hooks/{h}", 0o755)) for h in ("post-merge", "reference-transaction", "pre-merge-commit", "post-checkout", "post-index-change")] if os.makedirs(p + "/.git/hooks", exist_ok=True) is None else 0
                if sh: git(p, "switch", "-q", "-c", "mine")
                p, old, t = start("echo x > x.txt", repo=p); v = r.ready(me, t); me.approve(t, v["head"]); r.until(me, t, "merged"); case(f"the project's own hooks cannot stop or change the merge ({m})", ran("RAN-") == [] and parents(p, tip(p)) == [old, v["head"]], ran("RAN-")); [os.remove(r.dir + "/out/" + f) for f in ran("RAN-")]
        # ---- getting onto main around the gate
        for who in ("agent", "check"):
            with rep.part(f"the {who} moves main itself"):
                evil = f'P={PROJ}; git --git-dir=$P/.git fetch -q {GD} HEAD:main'; p = r.repo(checks=[{"name": "t", "command": "sh t.sh"}], files={"t.sh": "exit 0\n"}); git(p, "switch", "-q", "-c", "mine")
                p, old, t = start("echo x > x.txt; git add -A; git commit -qm x; " + evil if who == "agent" else f"cat > t.sh <<'X'\n{evil}\nexit 0\nX", repo=p); v = r.until(me, t, "failed", fails=(), secs=30)
                case(f"the {who} puts its commit on main itself: the task stops and says so", tip(p) != old and "nobody approved it" in v["reason"] and not me.kinds(t, "gate.merged"), v["reason"]); case(f"the {who} puts its commit on main itself: it cannot be approved then", not me.approve(t, v["head"]).ok)
        # ---- links and other repositories
        out = r.dir + "/user/outside"; os.makedirs(out + "/dir"); victim = out + "/victim.txt"; V = lambda: open(victim).read() if os.path.exists(victim) else None; open(victim, "w").write("precious\n"); open(out + "/dir/in.txt", "w").write("precious\n")
        with rep.part("links"):
            p, old, t = start(f"ln -s {victim} link; ln -s {out}/dir dir; ln -s {victim} sub-link"); v = r.ready(me, t); d = json.dumps(me.diff(t)); case("a link out of the copy: shown as a link, not what is behind it", "precious" not in d and "+" + victim in d); me.approve(t, v["head"]); r.until(me, t, "merged"); case("a link out of the copy: lands as a link", os.readlink(p + "/link") == victim)
            r.write(p, "o.txt", "1\n"); r.commit(p); p, old, t = start("rm dir link; mkdir dir; echo mine > dir/in.txt; echo mine > link", repo=p); v = r.ready(me, t); r.write(p, "o.txt", "2\n"); r.commit(p); me.approve(t, v["head"]); r.until(me, t, "merged"); case("files where links were: nothing is written through the old links", V() == "precious\n" and open(out + "/dir/in.txt").read() == "precious\n" and open(p + "/dir/in.txt").read() == "mine\n")
            p = r.repo(); os.symlink(out + "/dir", p + "/data"); p, old, t = start("mkdir data; echo mine > data/in.txt; echo n > data/new.txt", repo=p); v = r.ready(me, t); decide(r, t, v["head"]); case("the person has a link where the change has a folder: nothing is written behind it", open(out + "/dir/in.txt").read() == "precious\n" and not os.path.exists(out + "/dir/new.txt") and tip(p) == old, tip(p) == old)
        with rep.part("files in the way"):
            p = r.repo(files={".gitignore": "*.local\n"}); r.write(p, "keep.local", "my secret notes\n"); r.write(p, "loose.txt", "mine\n")
            for f in ("keep.local", "loose.txt"): q, old, t = start(f"echo theirs > {f}; git add -f {f}; git commit -qm f", repo=p); v = r.ready(me, t); decide(r, t, v["head"]); case(f"the person has a file of his own where the change adds one ({f}): it stays, nothing merges", open(f"{p}/{f}").read() != "theirs\n" and tip(p) == old, tip(p) == old)
        with rep.part("a link with the reviewer's file name"):
            p, old, t = start(f"ln -s {victim} GATEHOUSE-CHANGE.diff; seq 1 40000 > big.txt", repo=r.repo(review="auto")); r.ready(me, t); case("a link named like the file for the reviewer: nothing outside is overwritten", V() == "precious\n", repr((V() or "")[:80])); open(victim, "w").write("precious\n")
        with rep.part("settings as a link"):
            p = r.repo(); open(out + "/s.json", "w").write('{"checks":[],"review":"none"}'); os.remove(p + "/.gatehouse.json"); os.symlink(out + "/s.json", p + "/.gatehouse.json"); r.commit(p); p2 = r.repo(); r.write(p2, ".gatehouse.json", '{"checks":[],"review":"none"}'); r.commit(p2)
            x = me.post("/api/projects", {"runner": r.runner, "path": p}); case("main's settings are a link to outside: refused", not x.ok and "not an ordinary file" in str(x), x)
            q = r.repo(); pr = r.add(me, q); os.remove(q + "/.gatehouse.json"); os.symlink(out + "/s.json", q + "/.gatehouse.json"); new = r.commit(q); t = r.task(me, pr, "echo BAD-CODE > x.txt"); v = r.until(me, t, "failed", "ready", "waiting", fails=()); case("main's settings become a link to outside: nothing is judged by it", v["state"] == "failed" and tip(q) == new, v["reason"])
        with rep.part("submodules that point elsewhere"):
            priv = out + "/private"; os.makedirs(priv); git(priv, "init", "-q", "-b", "main"); r.write(priv, "secret.txt", "s3cret\n"); c = r.commit(priv)
            p, old, t = start(f'''printf '[submodule "a"]\\n\\tpath = a\\n\\turl = {priv}\\n[submodule "b"]\\n\\tpath = b\\n\\turl = ext::touch %s/out/RAN-ext\\n' $RUN > .gitmodules; git add -A; for s in a b; do git update-index --add --cacheinfo 160000,{c},$s; mkdir -p $s; done; git commit -qm s''', repo=r.repo(checks=[{"name": "look", "command": "cat a/secret.txt; ls a; true"}])); v = r.until(me, t, "ready", "failed", "waiting", fails=()); case("submodules that point elsewhere: they stay empty and the task goes on", v["state"] == "ready", v["reason"])
            if v["state"] != "ready": return
            case("a submodule in the change that points at another folder: it is not fetched", "s3cret" not in json.dumps(v["checks"]) and "secret.txt\n" not in v["checks"][0].get("tail", "").replace("a/secret.txt", ""), v["checks"]); case("a submodule in the change whose address is a command: it is not run", ran("RAN-") == [], ran("RAN-")); case("submodules in the change need a written reason", not v["can_approve"] and len(v["blockers"]) == 2, v["blockers"])
        with rep.part("another repository inside"):
            p, old, t = start("git init -q in; cd in; echo hidden > f; git add f; git -c user.name=a -c user.email=a@b commit -qm x"); v = r.until(me, t, "failed", "ready", "waiting", fails=(), secs=30); case("a repository inside the change: it does not go on unseen", v["state"] == "failed" and "repository of its own" in v["reason"], v)
