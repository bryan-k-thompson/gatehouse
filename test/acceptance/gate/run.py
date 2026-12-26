"""run.py [-q] [-o out.json] suite..."""
import importlib, sys
from gk import *
a = sys.argv[1:]; quiet = "-q" in a; out = a[a.index("-o") + 1] if "-o" in a else None; names = [x for x in a if not x.startswith("-") and x != out]
rep = Report(quiet); t0 = time.time()
for n in names or ["s1_content", "s2_shown", "s3_gates", "s4_forged", "s5_once", "s6_escape", "s7_claim", "s8_line", "s9_own", "s10_final", "s11_repair", "s12_mend", "s13_afterwards", "s14_between", "s15_halfway", "s16_killed_repair", "s17_edges"]:
    rep.group = n; t = time.time()
    try:
        with rep.part("whole group"): importlib.import_module(n).main(rep)
    except Enough: print("  (enough)"); break
    print(f"  -- {n}: {time.time() - t:.0f}s", flush=True)
c = lambda k: sum(1 for x in rep.rows if x[2] == k)
print(f"{hashlib.sha256(open(BIN, 'rb').read()).hexdigest()[:16]} mode={os.environ.get('GATE_MODE', 'up')}: {len(rep.rows)} cases, {c('FAIL')} failed, {c('ERROR')} errors, {time.time() - t0:.0f}s")
if out: json.dump(rep.rows, open(out, "w"), indent=0)
