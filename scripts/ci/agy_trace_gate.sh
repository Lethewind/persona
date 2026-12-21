#!/usr/bin/env bash
# Path-triggered AGY turnfsm TLA <-> code edge / JSONL trace gate (#35511).
#
# Runs only when a turn-lifecycle path changed (see TRIGGER_PATTERNS in
# agy_trace_check.py): the pure edge-set drift check always runs then, and the
# Go trace-export test writes an AGY_TRACE_OUT JSONL which the dependency-free
# checker validates against the committed TLA model. Routine PRs that do not
# touch these paths exit 0 immediately.
#
# Usage:
#   scripts/ci/agy_trace_gate.sh [--base <git-ref>] [--trace-out <file>]
#
# The TLC model itself needs the (never committed) tla2tools.jar and is run
# separately; this gate needs only Python 3 and the Go toolchain.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
CHECK="$ROOT/scripts/ci/agy_trace_check.py"

BASE="${CI_BASE_SHA:-origin/main}"
TRACE_OUT=""

while [[ $# -gt 0 ]]; do
  case "$1" in
    --base) BASE="$2"; shift 2 ;;
    --base=*) BASE="${1#--base=}"; shift ;;
    --trace-out) TRACE_OUT="$2"; shift 2 ;;
    --trace-out=*) TRACE_OUT="${1#--trace-out=}"; shift ;;
    *) echo "agy_trace_gate: unknown argument: $1" >&2; exit 2 ;;
  esac
done

# Path gate first: no trigger path -> nothing to do.
decision="$(python3 -I -B "$CHECK" should-run --base "$BASE")"
if [[ "$decision" == SKIP* ]]; then
  echo "agy trace gate: SKIP (no turn-lifecycle paths changed vs $BASE)"
  exit 0
fi
echo "$decision" | sed -n '1,12p'

# 1) TLA action set must equal the Go edge constants.
python3 -I -B "$CHECK" edges

# 2) Export a deterministic trace from the real kernel via the opt-in recorder.
if [[ -z "$TRACE_OUT" ]]; then
  trace_file="$(mktemp "${TMPDIR:-/tmp}/agy-trace.XXXXXX.jsonl")"
  trap 'rm -f "$trace_file"' EXIT
else
  trace_file="$TRACE_OUT"
  : > "$trace_file"
fi

echo "agy trace gate: exporting JSONL from turnfsm (AGY_TRACE_OUT=$trace_file)"
# The export test is deterministic and also asserts the kernel invariants; the
# recorder is a no-op unless AGY_TRACE_OUT is set.
AGY_TRACE_OUT="$trace_file" go -C "$ROOT/server" test -count=1 \
  -run '^TestTraceExport$' ./internal/agentexec/agy/turnfsm/

if [[ ! -s "$trace_file" ]]; then
  echo "agy trace gate: export produced no events" >&2
  exit 1
fi

# 3) Validate every edge/guard/invariant in the exported trace.
python3 -I -B "$CHECK" trace "$trace_file"
echo "agy trace gate: PASS"
