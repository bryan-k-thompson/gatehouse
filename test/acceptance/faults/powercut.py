"""Rebuilds what a disk would hold after the plug is pulled, from a strace of every file call.
Rules (those of a normal Linux disk, ext4 defaults): what was fsynced is kept; a file renamed over another keeps its data;
unsynced data may be lost, cut short in 512-byte steps or torn; names changed after the last fsync may be lost, newest first."""
import os, random, re, shutil, stat
CALLS = "open,openat,openat2,creat,write,pwrite64,writev,pwritev,pwritev2,ftruncate,truncate,rename,renameat,renameat2,link,linkat,unlink,unlinkat,mkdir,mkdirat,rmdir,symlink,symlinkat,fsync,fdatasync,sync,syncfs,lseek,copy_file_range,sendfile,chdir,fallocate,close"
def wrap(log): return ["strace", "-f", "-y", "-xx", "-ttt", "-s", "2000000", "-e", "trace=" + CALLS, "-e", "signal=none", "-o", log]
STR = re.compile(r'"((?:\\x[0-9a-f]{2})*)"(\.\.\.)?')
unhex = lambda s: bytes.fromhex(s.replace("\\x", ""))
def fdpath(s):
    m = re.search(r"<((?:[^<>]|\\x3c|\\x3e)*)>", s); return re.sub(r"\\x([0-9a-f]{2})", lambda m: chr(int(m[1], 16)), m[1]).replace(" (deleted)", "").removesuffix("(deleted)") if m else None

class Node:
    __slots__ = ("dur", "pend", "live")
    def __init__(s, b=b""): s.dur, s.pend, s.live = b, [], len(b)
def put(b, op):
    if op[0] == "t": return b[:op[1]] + bytes(max(0, op[1] - len(b)))
    o, d = op[1], op[2]; return b[:o] + bytes(max(0, o - len(b))) + d + b[o + len(d):]
def flush(n):
    b = n.dur
    if n.pend:
        b = bytearray(b)
        for op in n.pend:
            if op[0] == "t":
                if op[1] < len(b): del b[op[1]:]
                else: b.extend(bytes(op[1] - len(b)))
            else:
                e = op[1] + len(op[2])
                if op[1] > len(b): b.extend(bytes(op[1] - len(b)))
                b[op[1]:e] = op[2]
        n.dur, n.pend = bytes(b), []

def lines(path):
    part = {}
    for l in open(path, errors="replace"):
        m = re.match(r"(\d+) +(\d+\.\d+) (.*)", l.rstrip("\n"))
        if not m: continue
        pid, ts, t = m[1], float(m[2]), m[3]
        if t.endswith("<unfinished ...>"): part[pid] = t[:-16].rstrip(); continue
        r = re.match(r"<\.\.\. \w+ resumed>(.*)", t)
        if r: t = part.pop(pid, "") + r[1]
        c = re.match(r"(\w+)\((.*)\)\s+= (-?\d+|\?)(.*)$", t)
        if c and not c[3].startswith("-") and c[3] != "?": yield pid, ts, c[1], c[2], int(c[3]), c[4]

def load(root):
    ns = {}
    for r, ds, fs in os.walk(root):
        for d in ds:
            p = os.path.join(r, d); ns[p] = ("l", os.readlink(p)) if os.path.islink(p) else ("d",)
        for f in fs:
            p = os.path.join(r, f)
            if os.path.islink(p): ns[p] = ("l", os.readlink(p))
            elif stat.S_ISREG(os.lstat(p).st_mode): ns[p] = Node(open(p, "rb").read())
    ns[root] = ("d",); return ns

class Names:
    """File names on a strict disk: a new, moved or removed name is only safe once the folder that holds it was synced. (ext4 is milder: there any
    fsync also saves the names made before it.)"""
    def __init__(s, ns): s.dur, s.pend, s.lost = dict(ns), [], []
    def add(s, *acts): s.pend.append(({os.path.dirname(a[1]) for a in acts}, acts))
    def do(s, acts):
        for a in acts:
            if a[0] == "set": s.dur[a[1]] = a[2]
            elif a[0] == "del":
                for q in [q for q in s.dur if q == a[1] or q.startswith(a[1] + "/")]: del s.dur[q]
            else:   # a folder moves with what was safe in it; names made in it and not yet safe follow it
                for q in [q for q in s.dur if q == a[2] or q.startswith(a[2] + "/")]: s.dur[a[1] + q[len(a[2]):]] = s.dur.pop(q)
                s.dur.setdefault(a[1], ("d",))
    def moved(s, a, b):
        f = lambda p: b + p[len(a):] if p == a or p.startswith(a + "/") else p
        s.pend = [({f(d) for d in ds}, tuple((x[0], f(x[1]), *x[2:]) for x in acts)) for ds, acts in s.pend]
    def sync(s, d=None):
        left = []
        for ds, acts in s.pend:
            if d is None or d in ds: s.do(acts)
            else: left.append((ds, acts))
        s.pend = left
    def end(s, rng):
        """What was not safe: in half of the cuts all of it is lost, else each folder keeps some of its oldest changes."""
        keep = {}; allgone = rng.random() < 0.5
        for ds, acts in s.pend:
            d = sorted(ds)[0]; keep.setdefault(d, 0 if allgone else rng.random())
        seen, n = {}, {}
        for ds, acts in s.pend: d = sorted(ds)[0]; n[d] = n.get(d, 0) + 1
        for ds, acts in s.pend:
            d = sorted(ds)[0]; seen[d] = seen.get(d, 0) + 1
            if seen[d] <= keep[d] * n[d]: s.do(acts)
            else: s.lost.append(acts[0][1])
        for p in sorted(s.dur, key=len):   # a name in a folder that is not there itself is out of reach
            q = os.path.dirname(p)
            if p not in s.roots and s.dur.get(q) != ("d",): del s.dur[p]; s.lost.append(p)
        return s.dur

def cut(log, roots, before, rng, frac=None, at=None, strict=False):
    """roots: folders to rebuild; before: {root: copy taken before the start}. Returns the time of the cut. Rewrites the roots in place."""
    ops = list(lines(log)); assert ops, "strace saw nothing"
    m = int(len(ops) * (frac if frac is not None else rng.random())); m = sum(o[1] <= at for o in ops) if at else m; tcut = at or ops[min(m, len(ops) - 1)][1]; ops = ops[:m]
    syncs = [i for i, o in enumerate(ops) if o[2] in ("fsync", "fdatasync", "sync", "syncfs")]
    k = rng.randint(syncs[-1] + 1 if syncs else 0, m)
    if rng.random() < 0.5 or strict: k = m
    inside = lambda p: p and any(p == r or p.startswith(r + "/") for r in roots)
    ns, made, gone = {}, set(), 0
    for r in roots:
        for p, v in load(before[r]).items(): ns[r + p[len(before[r]):]] = v
    cwd, pos = {}, {}; nm = Names(ns) if strict else None
    if strict: nm.roots = set(roots)
    def ab(pid, part):
        s = STR.search(part); p = os.fsdecode(unhex(s[1])) if s else ""
        base = fdpath(part[:s.start()]) if s and "<" in part[:s.start()] else cwd.get(pid)
        return os.path.normpath(os.path.join(base or "/", p))
    def move(a, b):
        for q in [q for q in ns if q == a or q.startswith(a + "/")]: ns[b + q[len(a):]] = ns.pop(q)
    for i, (pid, ts, call, args, ret, rest) in enumerate(ops):
        w = re.search(r"AT_FDCWD<([^>]*)>", args)
        if w: cwd[pid] = fdpath("<" + w[1] + ">")
        if call == "chdir": cwd[pid] = ab(pid, args); continue
        meta = i < k
        if strict and call in ("fsync", "fdatasync") and (dp := fdpath(args.split(",")[0])) and ns.get(dp) == ("d",): nm.sync(dp); continue
        if strict and call in ("sync", "syncfs"): nm.sync()
        if call in ("write", "pwrite64", "ftruncate", "writev", "pwritev", "pwritev2", "lseek", "fallocate", "fsync", "fdatasync", "copy_file_range", "sendfile"):
            p = fdpath(args.split(",")[0]) if call not in ("copy_file_range",) else fdpath(args.split(",")[2])
            if not inside(p) or not isinstance(ns.get(p), Node):
                if inside(p) and i < k and p not in made and p not in ns and call != "lseek" and "deleted" not in args: raise RuntimeError(f"the power-cut tool missed how {p} was made ({call})")
                continue
            n = ns[p]; fd = (p, args.split("<")[0], pid)
            if call in ("fsync", "fdatasync"): flush(n); continue
            if call == "lseek": pos[p] = ret; continue
            if call == "ftruncate": n.pend.append(("t", int(args.rsplit(",", 1)[1]))); n.live = n.pend[-1][1]; continue
            if call in ("copy_file_range", "sendfile", "fallocate"): continue
            data = b"".join(unhex(s[1]) for s in STR.finditer(args))[:ret]
            if call == "pwrite64": off = int(args.rsplit(",", 1)[1])
            elif call in ("pwritev", "pwritev2"): off = int(re.split(r", (?=\d+(?:, \w+)?$)", args)[-1].split(",")[0])
            else: off = n.live if pos.get(p) == "a" else pos.get(p, 0); pos[p] = "a" if pos.get(p) == "a" else off + len(data)
            n.pend.append(("w", off, data)); n.live = max(n.live, off + len(data)); continue
        if call in ("sync", "syncfs"):
            for n in ns.values():
                if isinstance(n, Node): flush(n)
            continue
        if not meta: continue
        if call in ("open", "openat", "openat2", "creat"):
            p = ab(pid, args)
            if not inside(p) or not ("O_CREAT" in args or "O_WRONLY" in args or "O_RDWR" in args or call == "creat"): continue
            p = fdpath(rest) or fdpath("<" + rest + ">") or p; pos[p] = "a" if "O_APPEND" in args else 0
            if not inside(p): continue
            made.add(p)
            if not isinstance(ns.get(p), Node):
                ns[p] = Node(); strict and nm.add(("set", p, ns[p]))
            elif "O_TRUNC" in args: ns[p].pend.append(("t", 0)); ns[p].live = 0
        elif call.startswith(("rename", "link")):
            ps = list(STR.finditer(args)); a = ab(pid, args[:ps[0].end()]); b = ab(pid, args[ps[0].end():])
            if not (inside(a) or inside(b)): continue
            if call.startswith("link"):
                made.add(b)
                if a in ns: ns[b] = ns[a]; strict and nm.add(("set", b, ns[a]))
            elif a in ns:
                if isinstance(ns[a], Node) and b in ns and not strict: flush(ns[a])
                if strict:
                    if ns[a] == ("d",): nm.add(("mv", b, a), ("del", a)); nm.moved(a, b)
                    else: nm.add(("set", b, ns[a]), ("del", a))
                for q in [q for q in ns if q.startswith(b + "/")]: del ns[q]
                made.add(b); move(a, b)
        elif call in ("unlink", "unlinkat", "rmdir"):
            p = ab(pid, args)
            if inside(p) and p in ns: ns.pop(p); strict and nm.add(("del", p))
        elif call.startswith("mkdir"):
            p = ab(pid, args)
            if inside(p): ns[p] = ("d",); strict and nm.add(("set", p, ("d",)))
        elif call.startswith("symlink"):
            ps = list(STR.finditer(args)); p = ab(pid, args[ps[0].end():])
            if inside(p): ns[p] = ("l", os.fsdecode(unhex(ps[0][1]))); strict and nm.add(("set", p, ns[p]))
    torn = 0; live = len(ns)
    if strict:
        # check of the tool itself: with every folder synced the strict disk must hold exactly what the live one did
        import copy; t = Names({}); t.dur, t.pend, t.roots = dict(nm.dur), list(nm.pend), nm.roots; t.sync()
        if set(t.dur) != set(ns) or any(t.dur[p] is not ns[p] and t.dur[p] != ns[p] for p in ns): raise RuntimeError(f"the power-cut tool lost its way: {sorted(set(t.dur) ^ set(ns))[:5]}")
        ns = nm.end(rng)
    modes = {p: stat.S_IMODE(os.lstat(p).st_mode) for p in ns if os.path.lexists(p)}
    for r in roots: shutil.rmtree(r, ignore_errors=True)
    for p in sorted(ns):
        v = ns[p]
        if v == ("d",): os.makedirs(p, exist_ok=True)
    done = {}
    for p in sorted(ns):
        v = ns[p]
        if isinstance(v, Node):
            if p.endswith("-shm"): continue
            os.makedirs(os.path.dirname(p), exist_ok=True)
            if id(v) not in done:
                if v.pend:
                    torn += 1; keep = rng.randint(0, len(v.pend)); ops_ = v.pend[:keep]
                    if ops_ and ops_[-1][0] == "w" and rng.random() < 0.7: o = ops_[-1]; ops_[-1] = ("w", o[1], o[2][:rng.randint(0, len(o[2]) // 512) * 512])
                    v.pend = ops_; flush(v)
                done[id(v)] = v.dur
            open(p, "wb").write(done[id(v)])
        elif v[0] == "l" and not os.path.lexists(p): os.makedirs(os.path.dirname(p), exist_ok=True); os.symlink(v[1], p)
        if p in modes and v[0:1] != ("l",) if not isinstance(v, Node) else p in modes: os.chmod(p, modes[p])
    for p, v in ns.items():
        if v == ("d",) and os.path.isdir(p) and p in modes: os.chmod(p, modes[p])
    return tcut, {"ops": len(ops), "torn": torn, "names_lost": len(nm.lost) if strict else m - k, **({"lost": [x for x in nm.lost if not x.endswith("-shm")][:400]} if strict else {})}
