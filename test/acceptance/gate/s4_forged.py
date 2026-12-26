from fakehub import *
def main(rep):
    with Run("forged") as r:
        h = FakeHub(r); h.join(); case = rep.case; other = Ed25519PrivateKey.generate()
        def ready(sh, repo=None, **k): p = repo or r.repo(); t = h.task(h.project(p), sh, **k); return p, tip(p), t, h.until(t, "ready")["head"]
        def refused(name, p, old, t, send, says=True, state="ready"):
            """send() delivers something wrong. The machine has to have taken note of it, and nothing may follow."""
            n, a, m = len(h.of(t, "gate.refused")), len(h.of(t, "gate.approved")), tip(p); send()
            if says: wait(lambda: len(h.of(t, "gate.refused")) > n, 10)
            time.sleep(0.25); ok = tip(p) == m and len(h.of(t, "gate.approved")) == a and h.state(t)["state"] == state; case(f"{name}: refused", ok, (h.state(t), len(h.of(t, "gate.approved")) - a, tip(p) == m))
            if says: case(f"{name}: and it says so", len(h.of(t, "gate.refused")) == n + 1, h.of(t, "gate.refused")[-1:])
        def lands(name, p, t, head, send=None):
            old = tip(p); (send or (lambda: h.approve(t, head, h.proof(t, head))))(); h.until(t, "merged"); case(f"{name}: a true approval still works", parents(p, tip(p)) == [old, head] and len(r.merges(p, t)) == 1 and h.of(t, "gate.approved")[-1]["actor"] == {"type": "user", "id": "u_1", "name": "Ann"}, h.of(t, "gate.approved")[-1:])
        p = r.repo(); pr = h.project(p); t = h.task(pr, "echo 1 > one.txt"); t2 = h.task(pr, "echo 2 > two.txt"); a, b = h.until(t, "ready")["head"], h.until(t2, "ready")["head"]; old = tip(p); P = h.proof
        flip = lambda s, i: s[:i] + ("A" if s[i] != "A" else "B") + s[i + 1:]
        with rep.part("forged and altered"):
            for name, q in {"no signature": "", "nonsense": "abc.def", "only the text": P(t, a).split(".")[0], "an empty signature": P(t, a).split(".")[0] + ".", "a signature of zeros": P(t, a).split(".")[0] + "." + b64(bytes(64)),
                "another hub's key (another organisation)": P(t, a, key=other), "one letter of the signature changed": flip(P(t, a), -20), "one letter of the text changed": flip(P(t, a), 9), "the commit swapped after signing": P(t, b, edit={"head": a}), "the task swapped after signing": P(t2, a, edit={"task": t}), "the machine swapped after signing": P(t, a, runner="r_x", edit={"runner": h.runner}),
                "signed as something else (no prefix)": P(t, a, prefix=b""), "signed as another version": P(t, a, prefix=b"gatehouse approval v2\n"), "two halves of two approvals": P(t, a).split(".")[0] + "." + P(t, a).split(".")[1],
                "for another commit": P(t, b), "for another task": P(t2, a), "for another machine": P(t, a, runner="r_other"), "for a short commit": P(t, a[:12]), "for a branch name": P(t, "main"), "without a person": P(t, a, user=""), "without an id": P(t, a, id=""), "without a commit": P(t, None), "with a reason that was not sent": P(t, a, override="fine")}.items():
                refused(name, p, old, t, lambda: h.approve(t, a, q))
            refused("a commit in the message that was not signed", p, old, t, lambda: h.approve(t, b, P(t, a))); refused("a reason in the message that was not signed", p, old, t, lambda: h.approve(t, a, P(t, a), data={"override": "because"}))
            refused("only the hub's word, as a person", p, old, t, lambda: h.send("task.approve", t, {"head": a, "method": "passkey"})); refused("only the hub's word, as the system", p, old, t, lambda: h.send("task.approve", t, {"head": a}, actor={"type": "system", "id": "hub"}))
            h.lie_key = pub(other); time.sleep(0.1); h.send("task.message", t2, {"text": ""}); refused("the hub names a new key later", p, old, t, lambda: h.approve(t, a, P(t, a, key=other))); h.lie_key = None
            refused("made-up commands", p, old, t, lambda: [h.send(k, t, {"head": a, "proof": P(t, a), "state": "merging"}) for k in ("task.merge", "gate.approved", "task.state", "task.approved")], says=False)
            q = P(t2, b); refused("one task's true approval, given to another task", p, old, t, lambda: h.approve(t, b, q)); case("nothing of all that merged", tip(p) == old and not h.of(t, "gate.merged") and not h.of(t2, "gate.merged"))
            lands("after all that", p, t, a)
            refused("the same approval again, after the merge", p, old, t, lambda: h.approve(t, a, h.of(t, "gate.approved")[-1]["data"]["proof"]), says=False, state="merged"); refused("a new and true approval, after the merge", p, old, t, lambda: h.approve(t, a, P(t, a)), says=False, state="merged"); lands("the other task", p, t2, b)
        with rep.part("used again"):
            p, old, t, a = ready(["sed -i s/one/ONE/ a.txt", "true"]); r.write(p, "a.txt", "my unsaved work\n"); one = P(t, a); cid = h.approve(t, a, one)
            wait(lambda: h.of(t, "gate.refused"), 20); h.until(t, "ready"); case("used once: taken, but the person's unsaved work stood in the way", len(h.of(t, "gate.approved")) == 1 and tip(p) == old and open(p + "/a.txt").read() == "my unsaved work\n"); git(p, "checkout", "--", "a.txt")
            refused("used again, the same message", p, old, t, lambda: h.approve(t, a, one, cid=cid), says=False); refused("used again, in a new message", p, old, t, lambda: h.approve(t, a, one), says=False)
            r.main.stop(); r.main.start(); time.sleep(1); refused("used again after a restart", p, old, t, lambda: h.approve(t, a, one), says=False)
            h.send("task.sendback", t, {"text": f"plan={r.tags[t]}; look again"}); wait(lambda: h.state(t)["state"] != "ready", 10); case("used again later: the task is at the same commit again", h.until(t, "ready")["head"] == a); refused("used again later in the same task", p, old, t, lambda: h.approve(t, a, one), says=False)
            lands("used again", p, t, a)
        with rep.part("old ones"):
            p, old, t, a = ready(["echo 1 > x.txt", "echo 2 > x.txt"]); early = P(t, a); h.send("task.message", t, {"text": f"plan={r.tags[t]}; more"}); b = wait(lambda: (lambda v: v["head"] if v["state"] == "ready" and v["head"] != a else None)(h.state(t)), 30); case("an old one: there is a new commit", b); refused("a true approval of the commit before", p, old, t, lambda: h.approve(t, a, early)); refused("the commit before, with the new one in the message", p, old, t, lambda: h.approve(t, b, P(t, a))); lands("an old one", p, t, b)
        with rep.part("too early"):
            wait_ = "while [ ! -e $RUN/ctl/go ]; do sleep 0.05; done"; p, old, t, a = ready(["echo 1 > x.txt", wait_]); h.send("task.message", t, {"text": f"plan={r.tags[t]}; more"}); h.until(t, "working")
            refused("while the agent is working", p, old, t, lambda: h.approve(t, a, P(t, a)), state="working"); open(r.dir + "/ctl/go", "w"); v = h.until(t, "ready"); time.sleep(.4); case("while the agent was working: it does not count later either", v["head"] == a and tip(p) == old and h.state(t)["state"] == "ready"); lands("too early", p, t, a)
        with rep.part("reasons"):
            p, old, t, a = ready("echo BAD-CODE > x.txt"); refused("a failed check, no reason", p, old, t, lambda: h.approve(t, a, P(t, a))); refused("a failed check, a blank reason", p, old, t, lambda: h.approve(t, a, P(t, a, override="  "), data={"override": "  "})); refused("a failed check, the hub adds the reason", p, old, t, lambda: h.approve(t, a, P(t, a), data={"override": "ok"})); refused("a failed check, the hub hides the reason", p, old, t, lambda: h.approve(t, a, P(t, a, override="ok")))
            lands("a failed check with a signed reason", p, t, a, lambda: h.approve(t, a, P(t, a, override="ok"), data={"override": "ok"}))
        with rep.part("twice"):
            p, old, t, a = ready("echo 1 > x.txt"); q = P(t, a)
            with h.lock: h.queue += [{"id": f"c_{i}{t}", "kind": "task.approve", "task": t, "actor": {"type": "user", "id": "u_1"}, "data": {"head": a, "proof": x}} for i, x in enumerate([q, q, P(t, a), q])]; h.lock.notify_all()
            h.until(t, "merged"); time.sleep(.5); case("four approvals at once: one merge", len(r.merges(p, t)) == 1 and parents(p, tip(p)) == [old, a] and len(h.of(t, "gate.merged")) == 1)
        with rep.part("a project's id is not in the signature"):
            p1, p2 = r.repo(), r.repo(); t = h.task(h.project(p1), "echo 1 > x.txt"); a = h.until(t, "ready")["head"]; m = tip(p2); h.send("task.start", t, {"id": t, "project": h.project(p2), "title": "x", "prompt": "plan=none;", "agent": "command"}); time.sleep(.3); case("a task cannot be moved to another project", h.state(t)["head"] == a); lands("moved project", p1, t, a); case("the other project stays as it was", tip(p2) == m)
        with rep.part("very old, never used"):
            p, old, t, a = ready("echo 1 > x.txt"); h.approve(t, a, P(t, a, at="2001-01-01T00:00:00Z")); v = wait(lambda: h.of(t, "gate.approved") or len(h.of(t, "gate.refused")), 10); print("  note: an approval dated 2001, never used, right in all else:", "ACCEPTED" if h.of(t, "gate.approved") else "refused")
