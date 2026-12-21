#!/usr/bin/env python3
"""Refine real Go drill JSONL traces against the TLC UnifiedCutover graph.

Each JSONL file is one scenario: ordered checkpoints with an action delta and a
normalized state projection. The validator keeps the set of graph nodes
consistent with every checkpoint so far (an existential frontier), advances it
through the recorded action labels, and filters by the observed fields. A
trace is inside the legal transition graph iff the frontier never becomes
empty. Fields absent from a checkpoint are unobserved wildcards; this is the
same projection discipline as the independent BFS proof.

The built-in tamper self-test mutates genuine traces (illegal action, illegal
field, illegal jump) and requires every mutation to be rejected.

Usage:
  trace_validate.py graph.dot trace.jsonl [trace2.jsonl ...] [--json out.json]
  trace_validate.py graph.dot --trace-dir DIR [--tamper-selftest]
"""
from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import graph_check as gc  # noqa: E402

# JSON trace key -> DOT/TLC field name.
FIELD_MAP = {
    "site": "site",
    "phase": "phase",
    "marker": "marker",
    "image": "image",
    "run": "run",
    "work": "work",
    "receipt": "receipt",
    "evidence": "evidence",
    "guard_prev": "guardPrev",
    "backup": "backup",
    "count": "count",
    "crashes": "crashes",
    "old_writers": "oldW",
    "new_writers": "newW",
    "decisions": "decisions",
}


def normalize_value(key: str, value):
    if key in ("old_writers", "new_writers", "decisions"):
        return frozenset(value or [])
    return value


def observed_fields(state: dict):
    """Yield (dot_field, value) for fields the drill actually observed."""
    for jkey, dkey in FIELD_MAP.items():
        if jkey not in state:
            continue
        value = state[jkey]
        if value is None:
            continue
        if isinstance(value, str) and value == "":
            continue
        if isinstance(value, (list, dict)) and len(value) == 0:
            continue
        yield dkey, normalize_value(jkey, value)


def advance(frontier, actions, edges):
    for action in actions or []:
        base = gc.base_action(str(action))
        nxt = set()
        for a in frontier:
            for act, b in edges.get(a, []):
                if gc.base_action(act) == base:
                    nxt.add(b)
        frontier = nxt
        if not frontier:
            return frontier
    return frontier


def matches(node_fields: dict, state: dict):
    for dkey, value in observed_fields(state):
        node_value = node_fields.get(dkey)
        # The drill projection observes the filesystem token "watch" for a
        # claimed pending marker; the graph refines it into source-qualified
        # watch* values so Unclaim can restore the exact preemption source.
        if dkey == "marker" and value == "watch":
            if node_value not in gc.WATCH_MARKERS:
                return False
            continue
        if node_value != value:
            return False
    return True


def split_segments(records):
    """Split one concatenated append stream into independent recorder streams.

    When ``PERSONA_UPGRADE_TRACE_OUT`` is a single ``.jsonl`` file, every
    ``Recorder`` opens it in append mode and restarts its own ``seq`` at 0, so
    several scenarios (or repeated runs of one scenario) are concatenated. A
    boundary is a change of ``scenario`` or a new ``seq == 0`` recorder start.
    Each returned segment is one from-Init (or seeded) trace.
    """
    segments = []
    current = []
    current_scenario = None
    for row in records:
        scenario = row.get("scenario")
        seq = row.get("seq")
        boundary = bool(current) and (
            (scenario is not None
             and current_scenario is not None
             and scenario != current_scenario)
            or seq == 0
        )
        if boundary:
            segments.append(current)
            current = []
        current.append(row)
        current_scenario = scenario
    if current:
        segments.append(current)
    return segments


def segment_structure_error(segment):
    """Reject an interleaved/tampered stream that is not one contiguous seq run."""
    seqs = [row.get("seq") for row in segment]
    if seqs and all(isinstance(s, int) and not isinstance(s, bool) for s in seqs):
        if seqs != list(range(len(seqs))):
            return f"seq {seqs} is not a contiguous 0..{len(seqs) - 1} run"
    scenarios = {row.get("scenario") for row in segment}
    if len(scenarios) > 1:
        return f"mixed scenarios {sorted(str(s) for s in scenarios)} in one stream"
    return None


def validate_file(records, states, edges, starts):
    """Validate a whole JSONL file, splitting append-concatenated streams.

    Returns ``(ok, reason, final_run, segments)``. An empty file is rejected;
    every segment must be structurally contiguous and inside the graph.
    """
    if not records:
        return False, "empty trace", None, 0
    segments = split_segments(records)
    final_run = None
    for index, segment in enumerate(segments):
        struct_err = segment_structure_error(segment)
        if struct_err:
            return False, f"stream {index}: {struct_err}", None, len(segments)
        ok, reason, run = validate_records(segment, states, edges, starts)
        if not ok:
            scenario = segment[0].get("scenario", "?") if segment else "?"
            return False, f"stream {index} ({scenario}): {reason}", run, len(segments)
        final_run = run
    return True, "ok", final_run, len(segments)


def validate_records(records, states, edges, starts):
    """Return (ok, reason, final_run).

    A checkpoint may carry ``"seed": true``. Journal-level drills construct a
    durable precondition through the real API (for example MarkMayCommit then
    RecordCommitted) without recording the whole production pipeline; such a
    row seeds the frontier at *every* graph node matching its projection. Every
    TLC graph node is reachable from Init by construction, so a seeded state is
    still inside the graph, and every later delta is edge-checked normally.
    """
    if not records:
        return False, "empty trace", None
    frontier = set(starts)
    for i, row in enumerate(records):
        actions = row.get("actions", []) or []
        state = row.get("state", {})
        if row.get("seed"):
            frontier = set(states.keys())
        frontier = advance(frontier, actions, edges)
        if not frontier:
            return False, f"checkpoint {i}: action sequence {actions!r} has no legal edge", None
        frontier = {n for n in frontier if matches(states[n], state)}
        if not frontier:
            observed = dict(observed_fields(state))
            return False, f"checkpoint {i}: observed state {observed} matches no reached graph node", None
    final = records[-1].get("state", {})
    return True, "ok", final.get("run")


def load_trace(path: Path):
    records = []
    with path.open(encoding="utf-8") as fh:
        for ln, line in enumerate(fh, 1):
            line = line.strip()
            if not line:
                continue
            try:
                records.append(json.loads(line))
            except json.JSONDecodeError as exc:
                raise ValueError(f"{path}:{ln}: invalid JSON: {exc}") from exc
    return records


def tamper_selftest(traces, states, edges, starts):
    """Mutate real traces and confirm each illegal mutation is rejected."""
    checks = []

    # Directed tampers need a full from-Init rollback-terminal trace: a seed
    # row resets the frontier to every node, which would neutralize the
    # "first action" mutation. Pick the longest non-seed trace ending in a
    # rollback receipt; fall back to the longest non-seed trace.
    def is_full(recs):
        return recs and not any(r.get("seed") for r in recs)

    rollback = [(p, r) for p, r in traces.items()
                if is_full(r) and r[-1].get("state", {}).get("receipt") == "rollback"]
    pool = rollback or [(p, r) for p, r in traces.items() if is_full(r)]
    if not pool:
        # Only seed fragments are loaded: the universal unknown-action checks
        # below still run; directed graph-path tampers are covered by the
        # combined suite that includes a full trace.
        for path, recs in traces.items():
            m = json.loads(json.dumps(recs))
            if m:
                m[0]["actions"] = ["DefinitelyNotAnAction"]
            ok, _, _ = validate_records(m, states, edges, starts)
            checks.append((f"unknown action rejected for {Path(path).name}", not ok, "frontier empty"))
        return checks

    base_path, records = max(pool, key=lambda kv: len(kv[1]))
    ok, reason, _ = validate_records(records, states, edges, starts)
    checks.append((f"genuine trace accepted ({Path(base_path).name})", ok, reason))

    # 1. Replace the first delta with an action that is not enabled at init.
    m = json.loads(json.dumps(records))
    if m:
        m[0]["actions"] = ["Commit"]
    ok, reason, _ = validate_records(m, states, edges, starts)
    checks.append(("illegal first action Commit rejected", not ok, reason))

    # 2. Skip the Reserve/Prepare prefix and claim directly.
    m = json.loads(json.dumps(records))
    if len(m) >= 2:
        m[1]["actions"] = ["Claim"]
    ok, reason, _ = validate_records(m, states, edges, starts)
    checks.append(("skipped Reserve/Prepare jump rejected", not ok, reason))

    # 3. Contradict the receipt direction on the final old-image resolved state.
    m = json.loads(json.dumps(records))
    if m:
        m[-1]["state"]["receipt"] = "none"
    ok, reason, _ = validate_records(m, states, edges, starts)
    checks.append(("receipt downgrade on old resolved state rejected", not ok, reason))

    # 4. Forge a committed+watch+up state that the fixed graph never contains.
    m = json.loads(json.dumps(records))
    if m:
        m[-1]["state"].update({"phase": "committed", "marker": "watch", "run": "up",
                               "receipt": "none"})
    ok, reason, _ = validate_records(m, states, edges, starts)
    checks.append(("committed+watch+up forgery rejected", not ok, reason))

    # 5. Insert a stuck terminal (the ablated wedge) into a strict trace.
    m = json.loads(json.dumps(records))
    if m:
        m[-1]["state"]["run"] = "stuck"
    ok, reason, _ = validate_records(m, states, edges, starts)
    checks.append(("stuck-terminal forgery rejected", not ok, reason))

    # 6. Every loaded trace must reject a nonexistent action name.
    for path, recs in traces.items():
        m = json.loads(json.dumps(recs))
        if not m:
            continue
        m[0]["actions"] = ["DefinitelyNotAnAction"]
        ok, _, _ = validate_records(m, states, edges, starts)
        checks.append((f"unknown action rejected for {Path(path).name}", not ok, "frontier empty"))

    return checks


def append_split_selftest(traces, states, edges, starts):
    """Prove single-file append streams split by scenario/seq=0 and stay strict.

    Uses the genuine loaded traces as building blocks so the positive cases are
    known-legal graph paths; the negative cases mutate structure/actions and
    must be rejected.
    """
    checks = []

    def check(label, passed, detail=""):
        checks.append((label, bool(passed), detail))

    full = [recs for recs in traces.values()
            if recs and not any(r.get("seed") for r in recs)]
    if not full:
        check("append-split self-test needs a full trace", False, "no non-seed trace")
        return checks

    primary = max(full, key=len)
    primary_scenario = primary[0].get("scenario")
    other = next((r for r in full if r[0].get("scenario") != primary_scenario), None)

    # 1. Same scenario appended twice (two runs, each restarting seq at 0).
    repeated = json.loads(json.dumps(primary)) + json.loads(json.dumps(primary))
    parts = split_segments(repeated)
    ok, reason, _run, nseg = validate_file(repeated, states, edges, starts)
    check("same-scenario repeated append splits into 2 streams",
          len(parts) == 2 and nseg == 2, f"segments={len(parts)}")
    check("same-scenario repeated append accepted", ok, reason)

    # 2. Two different scenarios concatenated into one .jsonl.
    if other is not None:
        multi = json.loads(json.dumps(primary)) + json.loads(json.dumps(other))
        parts = split_segments(multi)
        ok, reason, _run, nseg = validate_file(multi, states, edges, starts)
        check("multi-scenario append splits into 2 streams",
              len(parts) == 2 and nseg == 2, f"segments={len(parts)}")
        check("multi-scenario append accepted", ok, reason)

        # 3. A tampered action inside the second appended stream is still caught.
        tampered = json.loads(json.dumps(other))
        tampered[0]["actions"] = ["DefinitelyNotAnAction"]
        bad = json.loads(json.dumps(primary)) + tampered
        ok, reason, _run, _n = validate_file(bad, states, edges, starts)
        check("tamper in appended second stream rejected", not ok, reason)
    else:
        # Only one full trace is available: exercise a seq gap instead.
        gap = json.loads(json.dumps(primary))
        if len(gap) >= 3:
            gap[1]["seq"] = 5
            ok, reason, _run, _n = validate_file(gap, states, edges, starts)
            check("seq gap within a stream rejected", not ok, reason)

    # 4. Empty file is still rejected.
    ok, reason, _run, nseg = validate_file([], states, edges, starts)
    check("empty single file rejected", not ok and nseg == 0, reason)

    # 5. Illegal fine-grained interleaving of two streams is rejected.
    if other is not None and len(primary) >= 2 and len(other) >= 1:
        interleave = [
            json.loads(json.dumps(primary[0])),
            json.loads(json.dumps(other[0])),
            json.loads(json.dumps(primary[1])),
        ]
        ok, reason, _run, _n = validate_file(interleave, states, edges, starts)
        check("interleaved scenarios rejected", not ok, reason)

    return checks


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("dot", type=Path)
    ap.add_argument("traces", nargs="*", type=Path)
    ap.add_argument("--trace-dir", type=Path, default=None)
    ap.add_argument("--json", type=Path, default=None)
    ap.add_argument("--tamper-selftest", action="store_true")
    args = ap.parse_args()

    states, edges, starts = gc.parse_graph(args.dot)
    print(f"graph: {len(states)} states, {sum(len(v) for v in edges.values())} edges, "
          f"{len(starts)} initial")

    files = list(args.traces)
    if args.trace_dir:
        files += sorted(args.trace_dir.glob("*.jsonl"))
    if not files:
        print("ERROR: no trace files given")
        return 2

    traces = {}
    report = {"traces": {}}
    all_ok = True
    total_cp = 0
    for path in files:
        records = load_trace(path)
        traces[str(path)] = records
        ok, reason, final_run, nseg = validate_file(records, states, edges, starts)
        total_cp += len(records)
        scenarios = sorted({r.get("scenario", "?") for r in records})
        seg_note = f"streams={nseg} " if nseg != 1 else ""
        print(f"TRACE {path.name:42s} checkpoints={len(records):3d} "
              f"{seg_note}scenario={','.join(scenarios)} final_run={final_run} "
              f"{'INSIDE' if ok else 'OUTSIDE'}")
        if not ok:
            print(f"    REJECTED: {reason}")
            all_ok = False
        report["traces"][path.name] = {"checkpoints": len(records), "streams": nseg,
                                        "ok": ok, "reason": reason, "final_run": final_run}

    if args.tamper_selftest:
        print("\ntamper / append-split self-test:")
        for label, passed, detail in tamper_selftest(traces, states, edges, starts):
            print(f"  [{'PASS' if passed else 'FAIL'}] {label} ({detail})")
            if not passed:
                all_ok = False
        for label, passed, detail in append_split_selftest(traces, states, edges, starts):
            print(f"  [{'PASS' if passed else 'FAIL'}] {label} ({detail})")
            if not passed:
                all_ok = False

    if args.json:
        args.json.write_text(json.dumps(report, indent=2), encoding="utf-8")

    if all_ok:
        print(f"\nPASS: {len(files)} real drill trace(s), {total_cp} checkpoints "
              f"are inside the legal transition graph")
        return 0
    print("\nFAIL: one or more traces are outside the graph or a tamper was accepted")
    return 1


if __name__ == "__main__":
    sys.exit(main())
