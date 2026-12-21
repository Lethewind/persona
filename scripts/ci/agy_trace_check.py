#!/usr/bin/env python3
"""Lightweight TLA <-> Go edge alignment and JSONL trace checker for AGY turnfsm.

This is the dependency-free half of the #35511 PR2 formal cross-check
(REPORT.md section 7). It does three jobs:

1. ``edges``  - parse the transition actions out of the committed
   ``tla/AgyTurnRecon.tla`` Next unions and the canonical Go edge constants in
   ``trace.go`` and assert the two sets are identical. A model or code change
   that adds/removes an edge without the other fails here.
2. ``trace``  - validate an ``AGY_TRACE_OUT`` JSONL export line by line:
   * every ``edge`` is in the TLA/Go allowed set;
   * the edge's fixed-semantics guard holds across ``*_before``/``*_after``
     (generation delta, marker invalidation, FIFO length delta);
   * invariants I1 (queue conservation at the length level), I2 (no stuck
     projection), I3 (present marker is generation-aligned) and I5 (completion
     and applied generations never exceed the admitted round) hold after every
     event.
3. ``gate``   - path-triggered wrapper: inspect the changed files against a base
   ref and run the edge drift check (and a trace when ``--trace`` is given) only
   when a guarded path changed. Otherwise report ``SKIP`` and exit 0 so routine
   PRs pay nothing.

Only the Python standard library is used; the same module is exercised by
``scripts/test/test_agy_trace_check.py``.
"""

from __future__ import annotations

import argparse
import json
import re
import subprocess
import sys
from dataclasses import dataclass
from pathlib import Path
from typing import Dict, Iterable, List, Optional, Sequence, Set, Tuple

ROOT = Path(__file__).resolve().parents[2]
TLA_PATH = ROOT / "server/internal/agentexec/agy/turnfsm/tla/AgyTurnRecon.tla"
TRACE_GO_PATH = ROOT / "server/internal/agentexec/agy/turnfsm/trace.go"

# Paths that own the cross-process turn lifecycle. A change to any of them must
# re-run the edge/trace cross-check (issue #35511, REPORT.md 7.4).
TRIGGER_PATTERNS: Tuple[str, ...] = (
    "server/internal/agentexec/agy/turnfsm/**",
    "server/internal/node/agy*.go",
    "server/internal/node/steerrest/agy_stop*.go",
    "integrations/antigravity/src/turn-*.ts",
    "integrations/antigravity/src/work-progress.ts",
    "**/*.tla",
    # The gate/checker themselves: editing the contract must exercise it.
    "scripts/ci/agy_trace_check.py",
    "scripts/ci/agy_trace_gate.sh",
)

# The one rejection the fixed model permits: a Send-Now that cannot be cancelled
# safely because an owner permission ask is open (#32423 unsafe-cancel arm).
UNSAFE_CANCEL_REASON = "cancel_unavailable"


@dataclass
class Violation:
    seq: int
    seed: int
    edge: str
    rule: str
    detail: str

    def render(self) -> str:
        location = f"seq={self.seq}"
        if self.seed:
            location += f" seed={self.seed}"
        hint = ""
        if self.seed:
            hint = (
                f"\n    reproduce: RAPID_SEED={self.seed} go test "
                "-C server ./internal/agentexec/agy/turnfsm/... -run Rapid"
            )
        return f"[{location}] edge={self.edge} {self.rule}: {self.detail}{hint}"


# --------------------------------------------------------------------------- #
# Edge-set parsing
# --------------------------------------------------------------------------- #

def _union_block(text: str, start_name: str, end_name: str) -> str:
    """Return the body of ``start_name ==`` up to the next ``end_name ==``."""
    start = re.search(rf"(?m)^{re.escape(start_name)}\s*==", text)
    if not start:
        return ""
    end = re.search(rf"(?m)^{re.escape(end_name)}\s*==", text[start.end():])
    body = text[start.end():]
    if end:
        body = body[: end.start()]
    return body


def parse_tla_edges(tla_path: Path = TLA_PATH) -> Set[str]:
    """Authoritative transition-edge set from the NormalNext/FaultNext unions.

    Parameterised actions (``Enqueue(1)``, ``Redeliver(2)``) collapse to their
    bare action name. Only the two Next unions are read, so helper predicates
    such as ``CorrectGate``/``I1Conserve`` are never mistaken for edges.
    """
    text = tla_path.read_text(encoding="utf-8")
    normal = _union_block(text, "NormalNext", "FaultNext")
    fault = _union_block(text, "FaultNext", "Next")
    edges: Set[str] = set()
    for block in (normal, fault):
        for token in re.findall(r"[A-Za-z_][A-Za-z0-9_]*", block):
            # Union bodies contain only action references, numbers and operators.
            if token not in {"NormalNext", "FaultNext"}:
                edges.add(token)
    return edges


def parse_go_edges(trace_go_path: Path = TRACE_GO_PATH) -> Set[str]:
    """Canonical edge names declared in trace.go.

    The kernel declares one untyped ``edge<Action>Name = "Action"`` constant per
    edge and builds the typed ``Edge`` value through ``edgeOf(...)``; the string
    literal is the canonical wire/TLA action name.
    """
    text = trace_go_path.read_text(encoding="utf-8")
    return set(re.findall(r"\bedge[A-Za-z0-9_]*Name\s*=\s*\"([A-Za-z0-9_]+)\"", text))


def edge_set_problems() -> List[str]:
    tla = parse_tla_edges()
    go = parse_go_edges()
    problems: List[str] = []
    missing_in_go = sorted(tla - go)
    missing_in_tla = sorted(go - tla)
    if missing_in_go:
        problems.append(
            "TLA actions missing from Go AllEdges/trace constants: " + ", ".join(missing_in_go)
        )
    if missing_in_tla:
        problems.append(
            "Go edges missing from the TLA Next unions: " + ", ".join(missing_in_tla)
        )
    if not tla:
        problems.append("no edges parsed from the TLA model; is the file present?")
    return problems


# --------------------------------------------------------------------------- #
# Per-edge guard table (FIXED=TRUE semantics)
# --------------------------------------------------------------------------- #
# gen_delta: required GenAfter-GenBefore.
# q_delta:   required queue_len_after - queue_len_before for the FIFO queue.
# clear_marker: marker_after must be zero (atomic invalidate on advance/crash).
# q_delta None means the edge restores/rebuilds the queue and may move length.
@dataclass(frozen=True)
class EdgeRule:
    gen_delta: Optional[int] = 0
    q_delta: Optional[int] = 0
    clear_marker: bool = False
    settle: bool = False
    apply: bool = False
    reject: bool = False
    crash_ts: bool = False


RULES: Dict[str, EdgeRule] = {
    "Enqueue": EdgeRule(gen_delta=0, q_delta=+1),
    "AdmitFresh": EdgeRule(gen_delta=+1, q_delta=-1, clear_marker=True),
    "Steer": EdgeRule(gen_delta=+1, q_delta=-1, clear_marker=True),
    "FgWork": EdgeRule(),
    "FgAlign": EdgeRule(),
    "QuietElapse": EdgeRule(),
    "TsSettle": EdgeRule(settle=True),
    "SkipPoll": EdgeRule(),  # Actual/FIXED=FALSE defect edge; state-only below.
    "GoApply": EdgeRule(apply=True),
    "BgStart": EdgeRule(),
    "BgFinish": EdgeRule(),
    "SendNowDeliver": EdgeRule(gen_delta=+1, q_delta=-1, clear_marker=True),
    "SendNowReject": EdgeRule(reject=True),
    "Redeliver": EdgeRule(),
    "CrashTs": EdgeRule(clear_marker=True, crash_ts=True),
    "RestartTs": EdgeRule(),
    "ReconcileTs": EdgeRule(q_delta=None, clear_marker=True),
    "CrashGo": EdgeRule(),
    "RestartGo": EdgeRule(),
    "ReconcileGo": EdgeRule(q_delta=None),
}


def _as_int(value: object) -> int:
    # JSON numbers arrive as int; tolerate a missing/zero field.
    if isinstance(value, bool):
        return int(value)
    if isinstance(value, (int, float)):
        return int(value)
    return 0


def validate_events(events: Sequence[dict], allowed: Set[str]) -> List[Violation]:
    violations: List[Violation] = []
    prev_seq: Optional[int] = None

    for index, ev in enumerate(events):
        seq = _as_int(ev.get("seq")) or (index + 1)
        seed = _as_int(ev.get("seed"))
        edge = str(ev.get("edge", ""))

        def add(rule: str, detail: str) -> None:
            violations.append(Violation(seq, seed, edge or "<missing>", rule, detail))

        if not edge:
            add("edge.allowed", "event has no edge")
            continue
        if edge not in allowed:
            add("edge.allowed", f"{edge!r} is not in the TLA/Go edge set")
            continue
        if prev_seq is not None and seq <= prev_seq:
            add("seq.order", f"seq {seq} is not strictly increasing after {prev_seq}")
        prev_seq = seq

        gb = _as_int(ev.get("gen_before"))
        ga = _as_int(ev.get("gen_after"))
        mb = _as_int(ev.get("marker_before"))
        ma = _as_int(ev.get("marker_after"))
        qb = _as_int(ev.get("queue_len_before"))
        qa = _as_int(ev.get("queue_len_after"))
        ab = _as_int(ev.get("applied_before"))
        aa = _as_int(ev.get("applied_after"))
        comp = _as_int(ev.get("completion_gen"))
        fg = str(ev.get("fg") or "")
        reason = str(ev.get("reason") or "")
        decision = str(ev.get("decision") or "")
        rule = RULES.get(edge)

        # --- Global invariants on the AFTER state ------------------------- #
        # I3: a present marker must belong to the current generation.
        if ma != 0 and ma != ga:
            add("I3Fence", f"marker_after={ma} but gen_after={ga} (stale marker)")
        # I5: applied and durable completion generations never exceed round.
        if aa > ga:
            add("I5Align", f"applied_after={aa} exceeds gen_after={ga}")
        if comp > ga:
            add("I5Align", f"completion_gen={comp} exceeds gen_after={ga}")
        if aa < ab:
            add("I5Align", f"applied went backwards {ab} -> {aa}")
        # I1 length level: queues are never negative.
        if qa < 0 or qb < 0:
            add("I1Conserve", f"negative queue length before={qb} after={qa}")
        # I2/I4 projections in the fixed model.
        if fg == "stuck":
            add("I2NoStuck", "post-state fg is 'stuck' (permanent false-working)")
        if fg == "rejected" and not (
            edge == "SendNowReject" and reason == UNSAFE_CANCEL_REASON
        ):
            add("I4NoReject", f"post-state fg is 'rejected' (reason={reason!r})")

        if rule is None:
            continue

        # --- Per-edge guard ----------------------------------------------- #
        if ga < gb:
            add("gen.monotonic", f"gen went backwards {gb} -> {ga} on {edge}")
        if rule.gen_delta is not None and ga - gb != rule.gen_delta:
            add(
                "guard.gen",
                f"{edge} requires gen delta {rule.gen_delta:+d}, got {ga - gb:+d} "
                f"({gb} -> {ga})",
            )
        if rule.q_delta is not None and qa - qb != rule.q_delta:
            add(
                "guard.queue",
                f"{edge} requires queue length delta {rule.q_delta:+d}, got "
                f"{qa - qb:+d} ({qb} -> {qa})",
            )
        if rule.clear_marker and ma != 0:
            add(
                "guard.marker_reset",
                f"{edge} must clear the stale marker atomically, marker_after={ma}",
            )
        if rule.settle:
            # A settle writes the completion for the CURRENT round and leaves a
            # marker either absent (foreground) or aligned to that round (bg).
            if comp != 0 and comp != ga:
                add("guard.settle", f"TsSettle completion_gen={comp} != gen_after={ga}")
            if ma != 0 and ma != ga:
                add("guard.settle", f"TsSettle marker_after={ma} not aligned to gen {ga}")
        if rule.apply:
            if decision == "applied" and aa != ga:
                add("guard.apply", f"applied decision recorded applied_after={aa} but gen={ga}")
            if decision == "rejected" and aa != ab:
                add("guard.apply", "a rejected apply must not move applied")
        if rule.reject:
            # The only fixed-model reject is the unsafe-to-cancel arm; it changes
            # no generation/queue state.
            if reason != UNSAFE_CANCEL_REASON:
                add(
                    "guard.reject",
                    "SendNowReject is allowed in the fixed trace only with "
                    f"reason={UNSAFE_CANCEL_REASON!r}, got {reason!r}",
                )
            if ga != gb or qa != qb or aa != ab:
                add("guard.reject", "SendNowReject must leave all state unchanged")
        if rule.crash_ts and ma != 0:
            add("guard.crash", "CrashTs must clear the volatile background marker")

    return violations


def load_jsonl(path: Path) -> List[dict]:
    events: List[dict] = []
    with path.open("r", encoding="utf-8") as handle:
        for lineno, line in enumerate(handle, 1):
            line = line.strip()
            if not line:
                continue
            try:
                events.append(json.loads(line))
            except json.JSONDecodeError as exc:
                raise ValueError(f"{path}:{lineno}: invalid JSON: {exc}") from exc
    return events


def check_trace_file(path: Path, allowed: Set[str]) -> List[Violation]:
    return validate_events(load_jsonl(path), allowed)


# --------------------------------------------------------------------------- #
# Path gate
# --------------------------------------------------------------------------- #

def changed_paths(base: str, root: Path = ROOT) -> List[str]:
    """Repository-relative changed paths between ``base`` and HEAD (three-dot)."""
    for ref in (f"{base}...HEAD", f"{base}..HEAD"):
        proc = subprocess.run(
            ["git", "-C", str(root), "diff", "--no-renames", "--name-only", ref],
            capture_output=True,
            text=True,
            check=False,
        )
        if proc.returncode == 0:
            return [p for p in proc.stdout.splitlines() if p]
    return []


def _glob_to_regex(pattern: str) -> "re.Pattern[str]":
    """Translate a path glob to a regex where ``*`` never crosses ``/``.

    ``**`` matches any number of path segments (including zero), so
    ``dir/**`` matches ``dir/a.go`` and ``dir/a/b.go``; ``**/*.tla`` matches at
    every depth. fnmatch's ``*`` does cross separators, which would wrongly let
    ``node/agy*.go`` match ``node/agysubagent/x.go``.
    """
    i = 0
    out = ["^"]
    while i < len(pattern):
        c = pattern[i]
        if c == "*":
            if i + 1 < len(pattern) and pattern[i + 1] == "*":
                # ``**``: consume the stars and an optional following slash.
                i += 2
                if i < len(pattern) and pattern[i] == "/":
                    i += 1
                    out.append("(?:.*/)?")  # any leading directories, or none
                else:
                    out.append(".*")
                continue
            out.append("[^/]*")
        elif c == "?":
            out.append("[^/]")
        elif c == "/":
            out.append("/")
        else:
            out.append(re.escape(c))
        i += 1
    out.append("$")
    return re.compile("".join(out))


def path_matches_trigger(path: str, patterns: Sequence[str] = TRIGGER_PATTERNS) -> bool:
    path = path.replace("\\", "/").lstrip("./")
    for pattern in patterns:
        if _glob_to_regex(pattern).match(path):
            return True
    return False


def should_run(paths: Iterable[str]) -> Tuple[bool, List[str]]:
    hit = sorted({p for p in paths if path_matches_trigger(p)})
    return bool(hit), hit


# --------------------------------------------------------------------------- #
# CLI
# --------------------------------------------------------------------------- #

def _print_violations(violations: Sequence[Violation]) -> int:
    for violation in violations:
        print("AGY TRACE FAIL " + violation.render(), file=sys.stderr)
    print(f"agy trace check: {len(violations)} violation(s)", file=sys.stderr)
    return 1


def main(argv: Optional[Sequence[str]] = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    sub = parser.add_subparsers(dest="cmd", required=True)

    sub.add_parser("edges", help="check TLA action set == Go edge constants")

    trace_p = sub.add_parser("trace", help="validate one or more JSONL exports")
    trace_p.add_argument("files", nargs="+", type=Path)

    gate_p = sub.add_parser("gate", help="run the path-triggered gate")
    gate_p.add_argument("--base", default="", help="git base ref (e.g. origin/main, SHA)")
    gate_p.add_argument("--trace", type=Path, action="append", default=[],
                        help="JSONL export(s) to validate when triggered")
    gate_p.add_argument("--paths-file", type=Path,
                        help="NUL or newline separated changed paths (CI alternative)")
    gate_p.add_argument("--root", type=Path, default=ROOT)

    changed_p = sub.add_parser("should-run", help="print RUN/SKIP for changed paths")
    changed_p.add_argument("--base", default="")
    changed_p.add_argument("--paths-file", type=Path)
    changed_p.add_argument("--root", type=Path, default=ROOT)

    args = parser.parse_args(argv)
    allowed = parse_tla_edges() | parse_go_edges()

    if args.cmd == "edges":
        problems = edge_set_problems()
        if problems:
            for problem in problems:
                print("AGY EDGE DRIFT FAIL " + problem, file=sys.stderr)
            return 1
        print(f"agy edges: TLA/Go edge sets aligned ({len(parse_tla_edges())} edges)")
        return 0

    if args.cmd == "trace":
        violations: List[Violation] = []
        count = 0
        for path in args.files:
            events = load_jsonl(path)
            count += len(events)
            violations.extend(check_trace_file(path, parse_tla_edges()))
        if violations:
            return _print_violations(violations)
        print(f"agy trace: OK ({count} event(s), {len(parse_tla_edges())} allowed edges)")
        return 0

    if args.cmd in ("gate", "should-run"):
        paths: List[str] = []
        if args.paths_file is not None:
            raw = args.paths_file.read_bytes()
            sep = b"\0" if b"\0" in raw else b"\n"
            paths = [p.decode() for p in raw.split(sep) if p]
        elif args.base:
            paths = changed_paths(args.base, args.root)
        else:
            # No base: fall back to the working tree vs HEAD so local runs work.
            proc = subprocess.run(
                ["git", "-C", str(args.root), "diff", "--name-only", "HEAD"],
                capture_output=True, text=True, check=False,
            )
            paths = proc.stdout.splitlines() if proc.returncode == 0 else []
        run, hit = should_run(paths)
        if args.cmd == "should-run":
            print("RUN" if run else "SKIP")
            for path in hit:
                print(f"  trigger: {path}")
            return 0
        if not run:
            print("agy gate: SKIP (no turn-lifecycle paths changed)")
            return 0
        print("agy gate: RUN; triggered by:")
        for path in hit:
            print(f"  - {path}")
        problems = edge_set_problems()
        if problems:
            for problem in problems:
                print("AGY EDGE DRIFT FAIL " + problem, file=sys.stderr)
            return 1
        violations = []
        total = 0
        for trace_path in args.trace:
            events = load_jsonl(trace_path)
            total += len(events)
            violations.extend(validate_events(events, parse_tla_edges()))
        if violations:
            return _print_violations(violations)
        if args.trace:
            print(f"agy gate: edge drift aligned and {total} trace event(s) valid")
        else:
            print("agy gate: edge drift aligned (no --trace supplied)")
        return 0

    parser.error(f"unknown command {args.cmd}")
    return 2


if __name__ == "__main__":
    raise SystemExit(main())
