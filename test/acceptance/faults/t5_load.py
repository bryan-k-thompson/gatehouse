"""Hidden test 5. 500 live agents at once on a team hub, across many organisations, while one company attacks another.
Checks the hub stays up and quick, loses no events, keeps every organisation apart under load, and bounds its memory.
  python3 -B t5_load.py [--agents 500] [--orgs 10] [--real 40]      HOLDER_VERBOSE=1 shows detail."""
import argparse, collections, concurrent.futures as cf, http.client, json, os, re, secrets, statistics, sys, threading, time
from lib import *
from soft import Soft
K = dict(down="the hub stopped answering while 500 agents were live", slow="the hub became too slow to use while 500 agents were live", leak="under load, one organisation could see another's data",
  lost="under load, events shown live went missing", mem="the hub's memory grew without bound under load", crash="the hub crashed under load", mix="under load, two organisations' answers were mixed up", real="the runner could not keep many real agents going at once")
def rss_mb(pid):
    try: return int(re.search(r"VmRSS:\s+(\d+)", open(f"/proc/{pid}/status").read())[1]) // 1024
    except Exception: return -1

def main():
    ap = argparse.ArgumentParser(); ap.add_argument("--agents", type=int, default=500); ap.add_argument("--orgs", type=int, default=10); ap.add_argument("--real", type=int, default=40); ap.add_argument("--secs", type=int, default=25); a = ap.parse_args()
    rep = Report("load")
    with Run("load") as r:
        r.serve(); P = r.port; case = rep.case
        owners = [signup(P, f"L{i}", f"l{i}.{secrets.token_hex(3)}@example.test", f"Org{i} {secrets.token_hex(2)}") for i in range(a.orgs)]
        tag = {o.org: f"MARK{i}zz{secrets.token_hex(2)}" for i, o in enumerate(owners)}   # a secret string unique to each org
        softs = []
        for o in owners:
            s = Soft(P, o.post("/api/runners/code").json["code"], "ld" + o.org[-4:], [{"id": "p" + secrets.token_hex(6), "name": "lp", "path": "/x", "base": "main", "merge": "local", "review": "none", "checks": []}]); s.owner = o; softs.append(s)
        per = a.agents // a.orgs; live = {}
        # open one live task per agent, each carrying its org's secret marker, then keep them talking
        t0 = time.time()
        for s in softs:
            items = []
            for j in range(per):
                tid = f"t{secrets.token_hex(6)}"; live.setdefault(s.owner.org, []).append(tid)
                items.append(("task.created", tid, {"id": tid, "project": "p", "title": f"job {j} {tag[s.owner.org]}", "prompt": tag[s.owner.org], "agent": "command"}, {"type": "user", "id": s.owner.info["id"], "name": "x"}))
                items.append(("task.state", tid, {"state": "working"}))
            for i in range(0, len(items), 100): s.events(items[i:i+100])
        made = sum(len(v) for v in live.values())
        case(f"{made} live agents (event streams of scripted machines, not processes) were started across {a.orgs} organisations", made >= a.agents * 0.9, K["down"], made)
        # every owner opens a live stream; an attacker from org0 tries to reach org1's stream throughout
        streams = {o.org: Stream(o, after=0) for o in owners}; time.sleep(1)
        stop = threading.Event(); lat = []; errs = [0]; leaks = []
        def chatter():
            # keep the agents live: each soft pushes a line to a slice of its tasks every tick
            n = 0
            while not stop.is_set():
                for s in softs:
                    ts = live[s.owner.org]; sl = ts[(n*20) % len(ts):][:20] or ts[:20]
                    try: s.events([("agent.text", t, {"text": f"line {n} {tag[s.owner.org]}"}) for t in sl])
                    except Exception: errs[0] += 1
                n += 1; time.sleep(0.4)
        def hammer():
            # the hub must stay quick for ordinary reads while 500 stream
            c = http.client.HTTPConnection("127.0.0.1", P, timeout=10)
            while not stop.is_set():
                o = owners[0]; t1 = time.time()
                try:
                    c.request("GET", "/api/state", headers={"Cookie": "gh_session=" + o.cookie, "X-Org": o.org, "X-Gatehouse": "1"}); b = c.getresponse().read(); lat.append(time.time() - t1)
                    if any(tag[x].encode() in b for x in tag if x != o.org): leaks.append(("state", b[:100]))
                except Exception: errs[0] += 1; c = http.client.HTTPConnection("127.0.0.1", P, timeout=10)
                time.sleep(0.02)
        tried = collections.Counter(); ids = {x: live[x][:3] for x in live}; evil = []
        def look(name, who, victim, body):
            tried[name] += 1
            if tag[victim.org].encode() in body or any(t.encode() in body for t in ids[victim.org] if t not in name): leaks.append((name, victim.org, bytes(body[:120])))
        def attack():
            # the first company's owner attacks every other company while 500 agents talk: calls by id, and live streams opened and kept open
            bad = owners[0]
            while not stop.is_set():
                for victim in owners[1:]:
                    t = ids[victim.org][0]
                    for p in ("/api/state", "/api/record?after=0", "/api/projects", f"/api/tasks/{t}", f"/api/tasks/{t}?after=0", f"/api/tasks/{t}/diff", f"/api/history?q={tag[victim.org]}"):
                        for h in ({"X-Org": victim.org}, {}):
                            try: x = bad.req("GET", p, headers=h); tried["call"] += 1; tag[victim.org].encode() in x.body.replace(tag[victim.org].encode() if "q=" in p and not x.ok else b"\0none", b"") and leaks.append((p, victim.org))
                            except Exception: errs[0] += 1
                        if stop.is_set(): return
        def attack_streams():
            bad = owners[0]; ways = [lambda v: ({"X-Org": v.org}, None), lambda v: ({}, f"/api/stream?after=0&org={v.org}"), lambda v: ({"X-Org": v.org, "Last-Event-ID": "0"}, None), lambda v: ({}, f"/api/stream?after=0&focus={ids[v.org][0]}"), lambda v: ({"X-Org": bad.org + "," + v.org}, None), lambda v: ({"X-Org": v.org}, f"/api/stream?after=0&org={bad.org}")]
            n = 0
            while not stop.is_set():
                v = owners[1:][n % (len(owners) - 1)]; h, p = ways[n % len(ways)](v); org, bad2 = bad.org, Person(P, cookie=bad.cookie, org="" if "X-Org" not in h else bad.org); s = Stream(bad2, headers=h, path=p); evil.append((n % len(ways), v, s)); n += 1
                if len([1 for *_, s in evil if not s.ended]) > 24:
                    for *_, s in evil:
                        if not s.ended: s.close(); break
                time.sleep(0.1)
        th = [threading.Thread(target=f, daemon=True) for f in (chatter, hammer, hammer, attack, attack_streams)]
        for t in th: t.start()
        mem = []; hub_pid = r.hub.p.pid
        for _ in range(int(a.secs / 0.5)): mem.append(rss_mb(hub_pid)); time.sleep(0.5); 
        # is the hub still quick and correct right now, at full load?
        probe = []
        for o in owners:
            t1 = time.time(); x = o.get("/api/me"); probe.append((time.time() - t1, x.ok, x))
        stop.set(); time.sleep(1)
        time.sleep(0.5); [s.close() for *_, s in evil]
        for k, v, s in evil: look(f"stream way {k}", owners[0], v, bytes(s.raw))
        for k in range(6): case(f"the attacker opened live streams in way {k} ({tried[f'stream way {k}']}, {sum(1 for w, _, s in evil if w == k and s.status == 200)} answered)", tried[f"stream way {k}"] > 5, K["down"])
        own = [s for w, _, s in evil if s.status == 200 and tag[owners[0].org].encode() in bytes(s.raw)]; case(f"those that opened carried the attacker's own data ({len(own)})", len(own) > 5, K["down"], collections.Counter((w, s.status) for w, _, s in evil))
        case(f"the attacker made calls under load ({tried['call']})", tried["call"] > 200, K["down"], tried["call"])
        for s in streams.values(): s.close()
        # ---- judge
        case("the hub answered every owner at full load", all(ok for _, ok, _ in probe), K["down"], [str(x) for _, ok, x in probe if not ok][:2])
        p95 = statistics.quantiles(lat, n=20)[-1] if len(lat) > 20 else (max(lat) if lat else 0); p50 = statistics.median(lat) if lat else 0
        case(f"reads stayed quick under load (p50 {p50*1000:.0f}ms, p95 {p95*1000:.0f}ms over {len(lat)} reads)", p95 < 2.0 * SLOW and p50 < 0.5 * SLOW, K["slow"], (p50, p95))
        case("no organisation's secret marker leaked to another, under load", not leaks, K["leak"], leaks[:3])
        # each owner's stream carried only their own org's marker, and no other's
        for o in owners:
            raw = bytes(streams[o.org].raw); mine = tag[o.org].encode() in raw; others = [tag[x] for x in tag if x != o.org and tag[x].encode() in raw]
            case(f"stream for {o.org[-4:]} shows its own data and no other org's", not others, K["leak"], others[:2])
        # no lost events: per soft-runner, the seqs the owner's stream saw are contiguous from 1
        for o, s in zip(owners, softs):
            seen = {e["event"]["seq"] for e in streams[o.org].events if e.get("event", {}).get("runner") == s.id}
            if streams[o.org].reload: print("  NOTE the hub asked this reader to start again, so its events are read from the task pages", flush=True); seen |= {e["seq"] for v in o.state()["tasks"] for e in o.events(v["id"]) if e["runner"] == s.id}
            seqs = sorted(seen)
            gaps = sorted(set(range(1, seqs[-1] + 1)) - set(seqs)) if seqs else []
            case(f"no events lost for runner {s.id[-4:]} under load ({len(seqs)} seen of {s.seq})", not gaps and bool(seqs) and seqs[-1] == s.seq, K["lost"], (len(seqs), gaps[:5]))
        growth = (max(mem[-6:]) - min(mem[:6])) if len(mem) > 12 and mem[0] > 0 else 0
        case(f"the hub's memory stayed bounded ({min(mem) if mem else 0}->{max(mem) if mem else 0} MB)", growth < 800, K["mem"], (mem[:3], mem[-3:]))
        case("the hub did not crash under load", r.hub.alive() and "panic" not in r.hub.out(), K["crash"], r.hub.out()[-200:])
        print(f"  live agents {made}, reads {len(lat)} p50 {p50*1000:.0f}ms p95 {p95*1000:.0f}ms, mem {min(mem) if mem else 0}-{max(mem) if mem else 0}MB, stream errs {errs[0]}", flush=True)
    # ---- phase 2: real command agents at scale (a real runner, a real git worktree per task), on its own so the number is honest
    with Run("load-real") as r:
        r.serve(); o = signup(r.port, "RL", f"rl.{secrets.token_hex(3)}@example.test", "RealLoad")
        repo = r.repo("realproj"); m = r.machine(o, "realbox"); pr = r.add_project(o, m.id, repo)
        r.plan("load", talk=4, gap=0.2, sleep=0.3)
        ids = []; t0 = time.time()
        for i in range(a.real):
            rr = o.post("/api/tasks", {"project": pr["id"], "title": f"real {i}", "prompt": f"hx-load-xh real {i}", "agent": "command", "reviewer": "command"})
            if rr.ok: ids.append((rr.json.get("task") or rr.json)["id"])
            time.sleep(0.02)
        rep.case(f"a real runner accepted {a.real} tasks at once", len(ids) >= a.real * 0.9, K["real"], len(ids))
        wait(lambda: sum(1 for t in ids if (o.task(t) or {}).get("task", {}).get("state") in ENDED) == len(ids), 240)
        done = sum(1 for t in ids if (o.task(t) or {}).get("task", {}).get("state") in ENDED)
        rep.case(f"many real command agents reached a resting state ({done}/{len(ids)} in {time.time()-t0:.0f}s)", ids and done == len(ids), K["real"], (len(ids), done))
        rep.case("the hub stayed up and responsive through the real-agent load", r.hub.alive() and o.get("/api/me").ok and "panic" not in r.hub.out(), K["crash"], r.hub.out()[-200:])
        print(f"  real agents: {len(ids)} started, {done} rested in {time.time()-t0:.0f}s", flush=True)
    return rep.done()
if __name__ == "__main__": sys.exit(main())
