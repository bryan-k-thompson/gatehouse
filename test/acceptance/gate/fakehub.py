"""A hub made of test code. It holds the key, so it can sign rightly, wrongly, or not at all, and deliver anything, any number of times."""
from common import *
import socket
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PrivateKey
b64 = lambda b: base64.urlsafe_b64encode(b).decode().rstrip("=")
pub = lambda k: b64(k.public_key().public_bytes_raw())
class FakeHub:
    def __init__(s, r):
        s.r, s.key, s.port, s.lock, s.events, s.queue, s.acked, s.replies, s.lie_key = r, Ed25519PrivateKey.generate(), free_port(), threading.Condition(), [], [], set(), {}, None; s.runner = "r_" + os.urandom(6).hex(); s.batch = s.merge = None; s.claims = []; hub = s
        class H(http.server.BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"
            def log_message(s, *a): pass
            def say(s, x, code=200): b = json.dumps(x).encode(); s.send_response(code); s.send_header("Content-Length", str(len(b))); s.end_headers(); s.wfile.write(b)
            def do_GET(s):
                end = time.time() + 5
                with hub.lock:
                    while not hub.queue and time.time() < end: hub.lock.wait(0.2)
                    s.say({"commands": list(hub.queue)})
            def do_POST(s):
                d = json.loads(s.rfile.read(int(s.headers["Content-Length"])) or b"{}")
                if s.path == "/runner/join": s.say({"org": "o_one", "org_name": "One", **({} if d.get("peek") else {"runner": hub.runner, "token": "tok", "hub_key": pub(hub.key)})})
                elif s.path == "/runner/events":
                    with hub.lock:
                        for e in d["events"] or []:
                            if e["seq"] == len(hub.events) + 1: hub.events.append(e)
                        s.say({"have": len(hub.events), "org": "o_one", "org_name": "One", **({"hub_key": hub.lie_key} if hub.lie_key else {})})
                elif s.path == "/runner/ack":
                    with hub.lock: hub.queue = [c for c in hub.queue if c["id"] not in d["ids"]]; hub.acked |= set(d["ids"])
                    s.say({"ok": True})
                elif s.path == "/runner/claim":  # honest unless told otherwise: what is still queued stands, and every approval may be merged
                    if d.get("merge"): hub.claims.append(d["merge"])
                    f = hub.merge if d.get("merge") else hub.batch; x = {"stand": [d["merge"]] if d.get("merge") else [c["id"] for c in hub.queue if c["id"] in d["ids"]]}
                    if f: x = f(d.get("merge") or d["ids"], x)
                    if x == "cut": s.close_connection = True; s.connection.shutdown(socket.SHUT_RDWR); return
                    if isinstance(x, bytes): s.send_response(200); s.send_header("Content-Length", str(len(x))); s.end_headers(); s.wfile.write(x)
                    elif isinstance(x, int): s.say({"error": "no"}, x)
                    else: s.say(x)
                else: hub.replies[s.path.rsplit("/", 1)[1]] = d; s.say({"ok": True})
        s.srv = http.server.ThreadingHTTPServer(("127.0.0.1", s.port), H); s.srv.daemon_threads = True; s.srv.handle_error = lambda *a: None; threading.Thread(target=s.srv.serve_forever, daemon=True).start()
    def join(s): s.r.main = Proc(s.r, "m1", ["join", f"http://127.0.0.1:{s.port}", "ABCD-EFGH-JKLM-NPQR", "--yes"], s.r.dir + "/m1-home"); s.r.procs.append(s.r.main); s.r.main.start(); s.r.main.args = ["join"]; return wait(lambda: s.events) or (_ for _ in ()).throw(Setup("no join: " + s.r.main.out()))
    def send(s, kind, task="", data=None, actor=None, cid=None, ack=True):
        c = {"id": cid or "c_" + os.urandom(8).hex(), "kind": kind, "task": task, "actor": actor or {"type": "user", "id": "u_1", "name": "Ann"}, "data": data or {}}
        with s.lock: s.acked.discard(c["id"]); s.queue.append(c); s.lock.notify_all()
        if ack and not wait(lambda: c["id"] in s.acked, 20): raise Setup(f"{kind} was never acknowledged")
        return c["id"]
    def of(s, t, kind=None):
        with s.lock: return [e for e in s.events if e.get("task") == t and (kind is None or e["kind"] == kind)]
    def state(s, t): e = s.of(t, "task.state"); return e[-1]["data"] if e else {}
    def until(s, t, *st, secs=40):
        v = wait(lambda: (lambda x: x if x.get("state") in st else None)(s.state(t)), secs)
        if not v: raise Setup(f"task is {s.state(t)}, not {st}")
        return v
    def project(s, path):
        c = s.send("project.add", data={"path": path}, ack=False); p = wait(lambda: s.replies.get(c), 20)
        if not p or "id" not in p: raise Setup(f"no project: {p}")
        return p["id"]
    def task(s, project, sh, **k):
        s.r.n += 1; tag = f"t{s.r.n}x"; s.r.plan(tag, sh=sh if isinstance(sh, list) else [sh], **k); t = "t_" + os.urandom(6).hex(); s.r.tags = getattr(s.r, "tags", {}); s.r.tags[t] = tag
        s.send("task.start", t, {"id": t, "project": project, "title": "Change " + tag, "prompt": f"plan={tag};", "agent": "command"}); return t
    # ---- signatures, made here by our own code from the text of the contract
    def proof(s, t, head, key=None, prefix=b"gatehouse approval v1\n", edit=None, **k):
        p = {"id": "a_" + os.urandom(6).hex(), "runner": s.runner, "task": t, "head": head, "user": "u_1", "name": "Ann", "method": "session", "at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), **k}; p = {a: b for a, b in p.items() if b is not None}
        body = json.dumps(p).encode(); sig = (key or s.key).sign(prefix + body)
        if edit: p.update(edit); body = json.dumps(p).encode()
        return b64(body) + "." + b64(sig)
    def approve(s, t, head, proof, **k): return s.send("task.approve", t, {"head": head, "method": "session", "proof": proof, **k.pop("data", {})}, **k)
