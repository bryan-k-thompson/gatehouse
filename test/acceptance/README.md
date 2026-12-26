# Acceptance tests from outside

Two sets of tests that drive the finished program as a stranger would: over HTTP and as processes, never through its code.
They were written apart from the product and kept from its builders until it was done. They need Linux, Python 3 and git; nothing else.

Build first, then point both at the program:

    CGO_ENABLED=0 go build -trimpath -o /tmp/gatehouse-bin ./cmd/gatehouse

**`gate/`: can anything reach main without an approval of exactly that commit, and does a merge leave the folder right?**

    cd test/acceptance/gate
    GATE_BIN=/tmp/gatehouse-bin GATE_WORK=$(mktemp -d) GATE_MODE=up unshare -m python3 -B run.py -q
    GATE_MODE=team …        # the same with a team server and a joined machine
    … run.py -q s3_gates    # one suite

`unshare -m` (as root) is for the suites that fill a small disk. Three cases fail in each mode and are accepted: two where the alarm stays
silent because the same work landed as another commit, and one with a new `ident` rule on an expanded `$Id$`. See `docs/security.md`.
`faults.py`, `v9faults.py` and `lastfaults.py` list faults that were planted in the program, one at a time, to prove the suites notice.
They match the code as it was when they were written.

**`faults/`: does any work get lost?** Set `GATEHOUSE_BIN`, `HOLDER_WORK` and `HOLDER_RESULTS`.

| File | What it does |
|---|---|
| `t1_kill.py` | shuts programs down at random moments; with `powercut.py` it also drops what had not reached the disk |
| `t2_orgs.py` | one team trying to see another's data |
| `t3_gate.py` | what was shown against what was merged, withdrawn approvals, a machine killed or removed |
| `t4_clean.py` | first merge on clean containers (needs Docker) |
| `t5_load.py` | 500 agents and many readers at once |
| `t7_extra.py` | very large output, secrets, passwords, two companies in one home |
| `t8_gitdies.py` | git alone killed, or the disk full, while a person is saving |
| `plants.py` | faults planted to prove these tests notice |

A full round takes hours. Run a suite after changing what it covers.
