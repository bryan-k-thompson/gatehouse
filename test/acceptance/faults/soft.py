"""A machine made of test code: speaks the runner calls in DESIGN.md, so a test knows every command id and can lie on purpose."""
import base64, http.client, json, os, threading, time
from lib import *
now = lambda: time.strftime("%Y-%m-%dT%H:%M:%S", time.gmtime()) + ".%06dZ" % (time.time() % 1 * 1e6)
class Soft:
    def __init__(s, port, code, name="soft", projects=()):
        s.port, s.seq, s.lock, s.cmds, s.replies, s.stop, s.live = port, 0, threading.Lock(), [], {}, False, False
        r = s.call("POST", "/runner/join", {"code": code, "info": {"id": "", "name": name, "os": "linux", "arch": "amd64", "version": "1", "agents": [{"name": "command", "label": "Command", "installed": True, "signed_in": True}], "projects": []}}, token=None)
        if not r.ok: raise Setup(f"soft machine could not join: {r}")
        s.id, s.token, s.key = r.json["runner"], r.json["token"], r.json["hub_key"]
        s.events([("runner.hello", "", {"id": s.id, "name": name, "os": "linux", "arch": "amd64", "version": "1", "agents": [], "projects": list(projects)})] + [("project.added", "", p) for p in projects])
    def call(s, m, path, body=None, token="own", timeout=35, headers=None, conn=None):
        c = conn or http.client.HTTPConnection("127.0.0.1", s.port, timeout=timeout)
        h = {"Content-Type": "application/json", **({"Authorization": "Bearer " + (s.token if token == "own" else token)} if token else {}), **({"X-Forwarded-For": addr()} if XFF[0] else {}), **(headers or {})}
        try:
            c.request(m, path, None if body is None else json.dumps(body), h); r = c.getresponse()
            if r.status == 429: LIMITED.append((m, path[:40]))
            return Resp(r.status, r.headers, r.read())
        finally:
            if not conn: c.close()
    def make(s, items, actor=None):
        out = []
        for kind, task, data, *a in items:
            s.seq += 1; out.append({"id": f"e{time.time_ns():020d}{s.seq}", "runner": s.id, "seq": s.seq, "task": task, "kind": kind, "at": now(), "actor": (a[0] if a else actor) or {"type": "system", "id": "gatehouse"}, "data": data})
        return out
    def events(s, items, conn=None):
        with s.lock: r = s.call("POST", "/runner/events", {"events": s.make(items)}, conn=conn)
        if not r.ok: raise Setup(f"events refused: {r}")
        return r
    def poll(s, wait=0): r = s.call("GET", f"/runner/commands?wait={wait}", timeout=wait + 15); return (r.json or {}).get("commands") or [], r
    def serve(s, fn):
        def loop():
            while not s.stop:
                try:
                    for c in s.poll(5)[0]:
                        s.cmds.append(c); fn(c); s.call("POST", "/runner/ack", {"ids": [c["id"]]})
                except (OSError, http.client.HTTPException): time.sleep(0.2)
        threading.Thread(target=loop, daemon=True).start()
    def reply(s, cid, body, token="own"): return s.call("POST", "/runner/reply/" + cid, body, token=token)
