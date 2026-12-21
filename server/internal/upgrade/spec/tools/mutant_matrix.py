#!/usr/bin/env python3
"""Directed single-line mutant kill matrix for UnifiedCutover.

Each mutant is an isolated, one-spot perturbation of the canonical spec
(generated under build/mutants/<id>/); the checked-in UnifiedCutover.tla is
never modified. For every mutant we run TLC against each named safety
invariant and re-run the independent reverse fixed-point proof on the mutant
DOT graph. A valid anti-vacuity matrix shows each directed mutant killed by
exactly its intended invariant (or by the recovery fixed-point gate) and by no
unrelated invariant.

Usage:
  mutant_matrix.py --spec UnifiedCutover.tla --jar /path/tla2tools.jar \
      --out build/mutant-matrix.json [--report-only]

Exit code 0 when the matrix matches the declared expectations (or
--report-only is given); 1 otherwise.
"""
from __future__ import annotations

import argparse
import json
import re
import subprocess
import sys
import time
from pathlib import Path

INVARIANTS = [
    "I1_BackupBeforeGen",
    "I2_WriterMutex",
    "I3_AllTracksBeforeCommit",
    "I4_FenceMonotone",
    "I5_NoStuck",
    "I5_RecoveryExit",
    "I6_ReceiptGatedCleanup",
    "I7_ClaimBeforeWatch",
    "I7_CommittedMarker",
]

# Each mutation changes exactly one guard/assignment line. ``old`` must occur
# exactly once in the canonical source. ``target`` is the invariant (or
# "fixed_point") that is expected to kill it; ``expect_kills`` lists the exact
# set of invariants that must fail for orthogonality.
MUTANTS = [
    {
        "id": "M1_b1_rename_after_commit",
        "title": "B1: allow the watchdog rename after the commit fence",
        "target": "I7_ClaimBeforeWatch",
        "old": "RenameWatch ==\n  /\\ run \\in {\"up\", \"off\"} /\\ phase = \"rolling_back\"",
        "new": "RenameWatch ==\n  /\\ run \\in {\"up\", \"off\"} /\\ phase \\in {\"rolling_back\", \"committed\"}",
        "expect_kills": ["I7_ClaimBeforeWatch"],
    },
    {
        "id": "M2_b2_confirm_drops_marker",
        "title": "B2: confirmation clears the marker while still committed",
        "target": "I7_CommittedMarker",
        "old": '  /\\ marker\' = "confirm"',
        "new": '  /\\ marker\' = "absent"',
        "expect_kills": ["I7_CommittedMarker"],
    },
    {
        "id": "M3_b3_reopen_gate_forced",
        "title": "B3: force the permanent-stuck reopen despite strict receipt",
        "target": "I5_NoStuck",
        "old": '  /\\ ~StrictReceipt /\\ run = "off" /\\ phase = "resolved" /\\ receipt = "rollback"',
        "new": '  /\\ TRUE /\\ run = "off" /\\ phase = "resolved" /\\ receipt = "rollback"',
        "expect_kills": ["I5_NoStuck"],
    },
    {
        "id": "M4_fence_early_commit",
        "title": "fence: commit with fewer than Last migrated tracks",
        "target": "I3_AllTracksBeforeCommit",
        "old": '  /\\ run = "up" /\\ phase = "may_commit" /\\ count = Last',
        "new": '  /\\ run = "up" /\\ phase = "may_commit" /\\ count \\in 0..Last',
        "expect_kills": ["I3_AllTracksBeforeCommit"],
    },
    {
        "id": "M5_backup_gate_bypassed",
        "title": "I1: cross the fence without a durable paired backup",
        "target": "I1_BackupBeforeGen",
        "old": '  /\\ run = "up" /\\ phase = "quiesced" /\\ work = "saved" /\\ backup',
        "new": '  /\\ run = "up" /\\ phase = "quiesced" /\\ work = "idle"',
        "expect_kills": ["I1_BackupBeforeGen"],
    },
    {
        "id": "M6_b2_unclaim_skips_committed",
        "title": "B2: Unclaim no longer handles a committed .watch artifact",
        "target": "fixed_point",
        "old": "Unclaim ==\n  /\\ run = \"off\" /\\ IsWatch(marker)",
        "new": "Unclaim ==\n  /\\ run = \"off\" /\\ IsWatch(marker) "
               '/\\ phase \\in {"rolling_back", "resolved"}',
        "expect_kills": [],
        "expect_fixed_point": True,
    },
    {
        "id": "M7_i5_hold_branch_hollow",
        "title": "I5: route a pre-fence quiesced crash state into fail-closed hold",
        "target": "I5_RecoveryExit",
        "old": 'phase \\in {"commit_unknown", "recovery_blocked"}',
        "new": 'phase \\in {"commit_unknown", "recovery_blocked", "quiesced"}',
        "expect_kills": ["I5_RecoveryExit"],
    },
]

CFG_TEMPLATE = """CONSTANTS MaxCrashes = 3
          StrictReceipt = TRUE
INIT Init
NEXT FaultNext
INVARIANT {inv}
CHECK_DEADLOCK FALSE
"""

GRAPH_CFG = """CONSTANTS MaxCrashes = 3
          StrictReceipt = TRUE
INIT Init
NEXT FaultNext
"""


def run_tlc(cwd: Path, jar: Path, cfg_name: str, tla_name: str, timeout: int = 240):
    started = time.monotonic()
    proc = subprocess.run(
        ["java", "-jar", str(jar), "-config", cfg_name, tla_name],
        cwd=cwd, capture_output=True, text=True, timeout=timeout,
    )
    elapsed = time.monotonic() - started
    out = proc.stdout + proc.stderr
    return proc.returncode, out, elapsed


def classify_invariant(rc: int, out: str, inv: str) -> str:
    if f"Invariant {inv} is violated" in out or "Invariant AllSafe is violated" in out:
        return "killed"
    if "No error has been found" in out:
        return "survived"
    if "is violated" in out:
        return "killed"  # a different invariant; matrix records which via log
    return "error"


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--spec", required=True, type=Path)
    ap.add_argument("--jar", required=True, type=Path)
    ap.add_argument("--out", required=True, type=Path)
    ap.add_argument("--graph-check", default="", type=Path,
                    help="path to tools/graph_check.py")
    ap.add_argument("--report-only", action="store_true")
    args = ap.parse_args()

    spec_src = args.spec.read_text(encoding="utf-8")
    mroot = args.out.parent / "mutants"
    matrix = {"spec": str(args.spec), "mutants": []}

    for m in MUTANTS:
        occurrences = spec_src.count(m["old"])
        if occurrences != 1:
            print(f"ERROR {m['id']}: anchor occurs {occurrences} times (need exactly 1)")
            return 2
        mutated = spec_src.replace(m["old"], m["new"], 1)
        mdir = mroot / m["id"]
        logdir = mdir / "logs"
        logdir.mkdir(parents=True, exist_ok=True)
        (mdir / "UnifiedCutover.tla").write_text(mutated, encoding="utf-8")
        (mdir / "graph.cfg").write_text(GRAPH_CFG, encoding="utf-8")

        row = {"id": m["id"], "title": m["title"], "target": m["target"],
               "expect_kills": m["expect_kills"], "invariants": {}, "runs": []}

        for inv in INVARIANTS:
            cfg_name = f"cfg_{inv}.cfg"
            (mdir / cfg_name).write_text(CFG_TEMPLATE.format(inv=inv), encoding="utf-8")
            try:
                rc, out, elapsed = run_tlc(mdir, args.jar, cfg_name, "UnifiedCutover.tla")
            except subprocess.TimeoutExpired:
                row["invariants"][inv] = "timeout"
                continue
            (logdir / f"{inv}.log").write_text(out, encoding="utf-8")
            verdict = classify_invariant(rc, out, inv)
            row["invariants"][inv] = verdict
            row["runs"].append({"invariant": inv, "rc": rc,
                                "seconds": round(elapsed, 2), "verdict": verdict})
            print(f"{m['id']:32s} {inv:24s} {verdict:9s} rc={rc:3d} {elapsed:5.1f}s")

        # Reverse fixed-point gate on the mutant graph (DOT dump needs CLI flags
        # beyond the invariant runs).
        dot = mdir / "graph.dot"
        started = time.monotonic()
        proc = subprocess.run(
            ["java", "-jar", str(args.jar), "-config", "graph.cfg",
             "-dump", "dot,actionlabels", "graph.dot", "UnifiedCutover.tla"],
            cwd=mdir, capture_output=True, text=True, timeout=240,
        )
        fp_elapsed = time.monotonic() - started
        (logdir / "graph.log").write_text(proc.stdout + proc.stderr, encoding="utf-8")
        fp = {"seconds": round(fp_elapsed, 2)}
        if args.graph_check and args.graph_check.exists():
            report_json = mdir / "graph-report.json"
            gc = subprocess.run(
                [sys.executable, "-I", str(args.graph_check), str(dot),
                 "--fixed-point-only", "--json", str(report_json)],
                capture_output=True, text=True,
            )
            (logdir / "graph_check.log").write_text(
                gc.stdout + gc.stderr, encoding="utf-8")
            if report_json.exists():
                rep = json.loads(report_json.read_text(encoding="utf-8"))
                fp.update({k: rep[k] for k in
                           ("states", "edges", "no_exit", "stuck") if k in rep})
                fp["fixed_point_killed"] = bool(rep.get("no_exit") or rep.get("stuck"))
        row["fixed_point"] = fp
        print(f"{m['id']:32s} fixed-point no_exit={fp.get('no_exit')} "
              f"stuck={fp.get('stuck')} killed={fp.get('fixed_point_killed')}")

        kills = sorted(i for i, v in row["invariants"].items() if v == "killed")
        row["actual_kills"] = kills
        matrix["mutants"].append(row)

    args.out.write_text(json.dumps(matrix, indent=2), encoding="utf-8")
    print(f"\nwrote {args.out}")

    if args.report_only:
        return 0

    failures = []
    for row in matrix["mutants"]:
        expected = set(row["expect_kills"])
        actual = set(row["actual_kills"])
        if expected != actual:
            failures.append(f"{row['id']}: expected kills {sorted(expected)}, "
                            f"got {sorted(actual)}")
        if row["target"] == "fixed_point":
            if not row["fixed_point"].get("fixed_point_killed"):
                failures.append(f"{row['id']}: expected fixed-point kill, none found")
        else:
            if row["target"] not in actual:
                failures.append(f"{row['id']}: target {row['target']} not killed")
    if failures:
        print("\nMATRIX EXPECTATION FAILURES:")
        for f in failures:
            print("  -", f)
        return 1
    print("\nPASS: every mutant kills exactly its directed target")
    return 0


if __name__ == "__main__":
    sys.exit(main())
