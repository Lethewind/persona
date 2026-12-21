#!/usr/bin/env python3
"""Independent verification of the TLC state graph for UnifiedCutover.

This is the "reverse fixed-point" half of the anti-vacuity proof and the
independent BFS cross-check of the reachability probes. It does not trust TLC's
witnesses: it re-parses the DOT graph TLC exported with `-dump dot,actionlabels`
and computes the reachability itself.

Checks:
  1. Every reachable state has a finite path to a safe terminal (run = end or
     hold) using only recovery/forward actions, i.e. WITHOUT requiring another
     injected crash. Crash edges are excluded from the reverse closure because
     the property is "given the crash that produced this state, it can finish".
  2. Every named probe target is independently reachable; BFS gives the true
     shortest action sequence. When TLC witness logs are supplied, the TLC
     witness is replayed and must reach the same target and be no shorter than
     the BFS minimum.

Usage:
  graph_check.py graph.dot [--probe-log DIR] [--json out.json]
                           [--fixed-point-only]

``--fixed-point-only`` skips probe checks (used for mutant graphs whose
mutation may legitimately remove a probe target) and reports only whether the
reverse recovery fixed point covers the graph.
"""
from __future__ import annotations

import argparse
import json
import re
import sys
from collections import defaultdict, deque
from pathlib import Path

# Fault-injection edges that create a crashed state. The recovery fixed point is
# computed over everything else: a state must be safely finishable without yet
# another crash.
CRASH_ACTIONS = {"Crash", "LegacyWatchArtifact"}

# Source-qualified `.watch` markers (UnifiedCutover.WatchMarkers). The trace
# projection still observes the filename token "watch"; the graph refines it.
WATCH_MARKERS = {
    "watchReserved", "watchReady", "watchApplied", "watchConfirm",
}

# P2-3 crash-resume actions that must remain present in the strict graph.
RESUME_ACTIONS = {"ResumeBackup", "ResumeMigrate"}

NODE_START_RE = re.compile(r"^(-?\d+)\s+\[label=\"")
EDGE_START_RE = re.compile(r"^(-?\d+) -> (-?\d+) \[label=\"")
FIELD_RE = re.compile(r"^/\\\s+([A-Za-z_]+)\s*=\s*(.*)$")


def read_quoted(line: str, start: int):
    """Read a DOT quoted string beginning at line[start]=='\"'.

    Returns (unescaped value, index just after closing quote).
    """
    i = start + 1
    out = []
    while i < len(line):
        ch = line[i]
        if ch == "\\" and i + 1 < len(line):
            nxt = line[i + 1]
            out.append({"n": "\n", '"': '"', "\\": "\\"}.get(nxt, nxt))
            i += 2
            continue
        if ch == '"':
            return "".join(out), i + 1
        out.append(ch)
        i += 1
    return "".join(out), i


def parse_edge(line: str):
    m = EDGE_START_RE.match(line)
    if not m:
        return None
    action, _ = read_quoted(line, m.end() - 1)
    return m.group(1), m.group(2), action


def unescape_dot_label(raw: str) -> str:
    out = []
    i = 0
    while i < len(raw):
        ch = raw[i]
        if ch == "\\" and i + 1 < len(raw):
            nxt = raw[i + 1]
            if nxt == "n":
                out.append("\n")
            elif nxt == '"':
                out.append('"')
            elif nxt == "\\":
                out.append("\\")
            else:
                out.append(nxt)
            i += 2
            continue
        out.append(ch)
        i += 1
    return "".join(out)


def split_node_line(line: str):
    """Return (node_id, raw_label, attrs) from a DOT node statement."""
    m = NODE_START_RE.match(line)
    if not m:
        return None
    nid = m.group(1)
    start = m.end()
    i = start
    while i < len(line):
        if line[i] == "\\" and i + 1 < len(line):
            i += 2
            continue
        if line[i] == '"':
            break
        i += 1
    raw_label = line[start:i]
    rest = line[i + 1:]
    close = rest.find("]")
    attrs = rest[:close] if close >= 0 else rest
    return nid, raw_label, attrs


def parse_value(text: str):
    text = text.strip()
    if text == "TRUE":
        return True
    if text == "FALSE":
        return False
    if text == "null":
        return None
    if text.startswith('"') and text.endswith('"'):
        return text[1:-1]
    if text.startswith("{") and text.endswith("}"):
        inner = text[1:-1].strip()
        if not inner:
            return frozenset()
        return frozenset(parse_value(p.strip()) for p in split_set(inner))
    try:
        return int(text)
    except ValueError:
        return text


def split_set(inner: str):
    # Sets in this spec are flat string literals; split on commas.
    return [p for p in inner.split(",") if p.strip()]


def parse_graph(path: Path):
    states: dict[str, dict] = {}
    starts: set[str] = set()
    edges: dict[str, list[tuple[str, str]]] = defaultdict(list)
    with path.open(encoding="utf-8") as fh:
        for line in fh:
            line = line.strip()
            edge = parse_edge(line)
            if edge:
                a, b, action = edge
                edges[a].append((action, b))
                continue
            parsed_node = split_node_line(line)
            if parsed_node:
                nid, raw_label, attrs = parsed_node
                fields: dict[str, object] = {}
                for raw_line in unescape_dot_label(raw_label).splitlines():
                    fm = FIELD_RE.match(raw_line.strip())
                    if fm:
                        fields[fm.group(1)] = parse_value(fm.group(2))
                states[nid] = fields
                if "filled" in attrs:
                    starts.add(nid)
    return states, edges, starts


def reverse_fixed_point(states, edges):
    """States that reach an end/hold terminal without a Crash edge."""
    reverse: dict[str, set[str]] = defaultdict(set)
    for a, hops in edges.items():
        for action, b in hops:
            if action not in CRASH_ACTIONS:
                reverse[b].add(a)
    safe = {nid for nid, s in states.items() if s.get("run") in {"end", "hold"}}
    ok = set(safe)
    queue = deque(safe)
    while queue:
        b = queue.popleft()
        for a in reverse[b]:
            if a not in ok:
                ok.add(a)
                queue.append(a)
    return ok, safe


def bfs_paths(starts, edges):
    """Shortest action path from any initial state to every node."""
    q = deque(sorted(starts))
    paths: dict[str, list[str]] = {a: [] for a in starts}
    while q:
        a = q.popleft()
        for action, b in sorted(edges.get(a, [])):
            if b not in paths:
                paths[b] = paths[a] + [action]
                q.append(b)
    return paths


# Probe targets: name -> predicate over a parsed state. These mirror the negated
# Probe* operators in the TLA module.
PROBES = {
    "HubCommit": lambda s: s["site"] == "Hub" and s["run"] == "end"
    and s["phase"] == "resolved" and s["receipt"] == "none",
    "PairCommit": lambda s: s["site"] == "Pair" and s["run"] == "end"
    and s["phase"] == "resolved" and s["receipt"] == "none",
    "SoloCommit": lambda s: s["site"] == "Solo" and s["run"] == "end"
    and s["phase"] == "resolved" and s["receipt"] == "none",
    "RollbackAfterCrash": lambda s: s["site"] == "Pair" and s["crashes"] > 0
    and s["run"] == "end" and s["phase"] == "resolved"
    and s["receipt"] == "rollback" and s["image"] == "old",
    "GuardianPrev": lambda s: s["site"] == "Solo" and s["guardPrev"] is True
    and s["phase"] == "resolved" and s["receipt"] == "rollback" and s["run"] == "end",
    "CommittedUnclaim": lambda s: s["phase"] == "committed"
    and s["marker"] in WATCH_MARKERS and s["run"] == "off",
    "FivePointCleanup": lambda s: s["phase"] == "resolved"
    and s["receipt"] == "rollback" and s["marker"] == "absent" and s["run"] == "end",
    "PartialFence": lambda s: s["site"] == "Pair" and s["count"] == 1
    and s["phase"] == "commit_unknown" and s["run"] == "hold",
    "MismatchHold": lambda s: s["evidence"] == "mismatch" and s["run"] == "hold",
    "BackupResume": lambda s: s["site"] == "Pair" and s["phase"] == "quiesced"
    and s.get("backup") is True and s["work"] == "idle"
    and s["run"] == "up" and s["crashes"] > 0,
    "MigrateResume": lambda s: s["site"] == "Pair" and s["phase"] == "may_commit"
    and s["count"] == 1 and s["work"] == "idle"
    and s["run"] == "up" and s["crashes"] > 0,
}


def base_action(action: str) -> str:
    """Normalize an action label to its operator name, dropping parameters.

    DOT labels look like ``StopOld("H")`` while TLC witnesses render the same
    operator with its argument; Go traces record the base name plus track.
    """
    return action.split("(", 1)[0]


def parse_tlc_witness(log_path: Path):
    """Extract the ordered action labels from a TLC counterexample log.

    TLC renders each transition as ``State N: <Action line L, col C ...>`` or
    ``State N: <StopOld("H") line ...>``. We keep parameterized labels intact
    (quotes unescaped) so replay can match the DOT edge labels exactly.
    """
    actions = []
    if not log_path.exists():
        return actions
    for line in log_path.read_text(encoding="utf-8", errors="replace").splitlines():
        m = re.match(r"^State \d+: <(.*?)(?: line \d+, col|>$)", line)
        if not m:
            continue
        label = m.group(1)
        if label == "Initial predicate" or label.startswith("Initial "):
            continue
        actions.append(label)
    return actions


def replay(actions, starts, edges):
    frontier = set(starts)
    for action in actions:
        base = base_action(action)
        nxt = set()
        for a in frontier:
            for act, b in edges.get(a, []):
                if act == action or base_action(act) == base:
                    nxt.add(b)
        frontier = nxt
        if not frontier:
            return set()
    return frontier


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("dot")
    ap.add_argument("--probe-log", default="", help="dir with probe_<Name>.log")
    ap.add_argument("--json", default="")
    ap.add_argument("--fixed-point-only", action="store_true",
                    help="only check the reverse recovery fixed point")
    args = ap.parse_args()

    states, edges, starts = parse_graph(Path(args.dot))
    print(f"graph: {len(states)} states, {sum(len(v) for v in edges.values())} edges, "
          f"{len(starts)} initial")

    ok, safe = reverse_fixed_point(states, edges)
    bad = sorted(set(states) - ok)
    stuck = [n for n in states if states[n].get("run") == "stuck"]
    print(f"reverse fixed point: {len(ok)}/{len(states)} states reach a safe terminal "
          f"(end/hold) without another crash; safe terminals={len(safe)}; "
          f"no-exit={len(bad)}; stuck={len(stuck)}")
    if bad:
        from collections import Counter
        c = Counter((states[n].get("phase"), states[n].get("run"), states[n].get("marker"))
                  for n in bad)
        for key, n in c.most_common(12):
            print("  NO-EXIT", n, key)
    if stuck:
        print("  stuck states present (ablation expected only)")

    paths = bfs_paths(starts, edges)
    probe_logs = Path(args.probe_log) if args.probe_log else None
    results = {}
    all_probes_ok = True

    # P2-3 anti-vacuity lock: the crash-resume transitions must actually carry
    # edges in the strict graph (a future deletion must fail this gate).
    edge_actions = {}
    for hops in edges.values():
        for action, _b in hops:
            base = base_action(action)
            edge_actions[base] = edge_actions.get(base, 0) + 1
    resume_edges = {a: edge_actions.get(a, 0) for a in sorted(RESUME_ACTIONS)}
    print(f"resume edges: {resume_edges}")

    if not args.fixed_point_only:
        for name, pred in PROBES.items():
            targets = [n for n, s in states.items() if pred(s)]
            if not targets:
                print(f"PROBE {name:22s} NOT REACHABLE")
                all_probes_ok = False
                results[name] = {"reachable": False}
                continue
            best = min((len(paths[n]), paths[n]) for n in targets if n in paths)
            min_len, min_path = best
            line = f"PROBE {name:22s} reachable targets={len(targets):4d} bfs_min={min_len:2d} " \
                   f"path={' '.join(min_path)}"
            tlc_note = ""
            if probe_logs:
                log = probe_logs / f"probe_{name}.log"
                seq = parse_tlc_witness(log)
                if seq:
                    frontier = replay(seq, starts, edges)
                    lands = any(pred(states[n]) for n in frontier)
                    tlc_note = f" | TLC witness {len(seq)} steps replay={lands} " \
                               f"minimal={len(seq) == min_len}"
                    if not lands or len(seq) < min_len:
                        all_probes_ok = False
            print(line + tlc_note)
            results[name] = {"reachable": True, "targets": len(targets),
                             "bfs_min": min_len, "bfs_path": min_path}

    if not args.fixed_point_only:
        missing_resume = [a for a, n in resume_edges.items() if n == 0]
        if missing_resume:
            print(f"FAIL: crash-resume actions have no edges: {missing_resume}")
            all_probes_ok = False

    if args.json:
        Path(args.json).write_text(json.dumps({
            "states": len(states), "edges": sum(len(v) for v in edges.values()),
            "initial": len(starts), "safe": len(safe), "no_exit": len(bad),
            "stuck": len(stuck), "resume_edges": resume_edges,
            "probes": results,
        }, indent=2), encoding="utf-8")

    # The strict main graph must have zero states without a safe exit and no stuck.
    if bad or stuck:
        print("FAIL: strict graph has states without a finite safe exit or a stuck state")
        return 1
    if not all_probes_ok:
        print("FAIL: one or more probes failed independent BFS/TLC cross-check")
        return 1
    print("PASS: reverse fixed point covers the whole graph and all probes verify")
    return 0


if __name__ == "__main__":
    sys.exit(main())
