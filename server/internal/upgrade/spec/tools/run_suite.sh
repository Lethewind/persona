#!/usr/bin/env bash
# UnifiedCutover anti-vacuity + Go trace-refinement suite.
#
# One command reproduces every gate of Issue #35566 PR 2:
#   1. TLC base gates: normal (MaxCrashes=0), crash (MaxCrashes=3) and a pure
#      deadlock-freedom run, all with zero errors and zero deadlocks.
#   2. Full crash graph DOT + an independent reverse fixed-point proof that
#      every one of the 2000+ legal states reaches a finite safe terminal, plus
#      eleven reachability probes whose TLC counterexample witnesses are
#      independently replayed and shown BFS-minimal.
#   3. A StrictReceipt=FALSE ablation that must reproduce the pre-B3 permanent
#      "stuck" wedge (the gate has teeth).
#   4. Seven isolated single-line directed mutants forming an orthogonal kill
#      matrix: each kills exactly its intended invariant (or the fixed-point
#      gate) and no unrelated invariant.
#   5. Regeneration of the DB-free Go drill JSONL traces and a refinement check
#      proving every checkpoint is inside the legal transition graph, with a
#      tamper self-test that rejects illegal steps. The checked-in corpus under
#      ../traces (including Postgres reference-drill seeds) is validated too.
#
# Environment:
#   TLA2TOOLS_JAR   path to tla2tools.jar (otherwise build/tla2tools.jar, then
#                   /tmp/tla-tools/tla2tools.jar; a pinned v1.8.0 jar is
#                   downloaded and SHA-256 verified when none is present).
#   RUN_PG_TRACES=1 additionally regenerates the Postgres reference-drill
#                   traces. Requires PERSONA_TEST_DATABASE_URL and a matching
#                   PostgreSQL server; the committed PG traces are validated
#                   regardless.
#   SKIP_MUTANTS=1  skip the ~1-minute mutant matrix (not recommended for CI).
#
# Exit code is non-zero if any gate fails. Logs and machine-readable reports
# land under build/ (git-ignored).
set -euo pipefail

SPEC_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
REPO_ROOT="$(cd "$SPEC_DIR/../../../.." && pwd)"
BUILD="$SPEC_DIR/build"
LOGD="$BUILD/logs"
PROBE_LOGD="$BUILD/probe-logs"
mkdir -p "$BUILD" "$LOGD" "$PROBE_LOGD"

# tla2tools 1.8.0 official release jar, pinned by SHA-256.
JAR_VERSION="1.8.0"
JAR_URL="https://github.com/tlaplus/tlaplus/releases/download/v${JAR_VERSION}/tla2tools.jar"
JAR_SHA256="b6cd3c359d6b9f5ee8af6699fb8e0e87606cbbff644954fbe79fd8f4b68da6f7"

START_EPOCH="$(date +%s)"
FAILURES=()
STAGE_TIMES=()

say() { printf '\n\033[1m== %s ==\033[0m\n' "$*"; }
ok()   { printf '  PASS %s\n' "$*"; }
bad()  { printf '  FAIL %s\n' "$*" >&2; FAILURES+=("$*"); }

# stage <name> <command...> : run a timing bracket around a gate.
stage() {
  local name="$1"; shift
  local t0 t1 rc=0
  t0="$(date +%s)"
  "$@" || rc=$?
  t1="$(date +%s)"
  STAGE_TIMES+=("$name:$((t1 - t0))s")
  return $rc
}

sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

jar_matches() {
  [[ -f "$1" ]] && [[ "$(sha256_of "$1")" == "$JAR_SHA256" ]]
}

resolve_jar() {
  # An explicit override is trusted as-is (a different TLC build), but its hash
  # is still reported below.
  local jar="${TLA2TOOLS_JAR:-}"
  if [[ -n "$jar" && -f "$jar" ]]; then
    echo "$jar"; return 0
  fi
  local candidate
  for candidate in "$BUILD/tla2tools.jar" /tmp/tla-tools/tla2tools.jar; do
    if jar_matches "$candidate"; then
      echo "$candidate"; return 0
    fi
  done
  local dest="$BUILD/tla2tools.jar"
  printf '\n== Fetching pinned tla2tools v%s ==\n' "$JAR_VERSION" >&2
  curl -fsSL --retry 3 -o "$dest.tmp" "$JAR_URL" || { rm -f "$dest.tmp"; return 1; }
  if ! jar_matches "$dest.tmp"; then
    rm -f "$dest.tmp"
    printf '  jar SHA-256 mismatch against %s\n' "$JAR_SHA256" >&2
    return 1
  fi
  mv "$dest.tmp" "$dest"
  echo "$dest"
}

require_java() {
  command -v java >/dev/null 2>&1 || { bad "java not found (OpenJDK 21 required)"; return 1; }
  local major
  major="$(java -version 2>&1 | awk -F[\".] '/version/ {print $2; exit}')"
  if [[ -n "$major" && "$major" -lt 17 ]]; then
    bad "Java major $major is too old; OpenJDK 21 recommended"
    return 1
  fi
  ok "java $(java -version 2>&1 | head -1)"
}

# run_tlc <logfile> <cfg> [extra TLC args...] : run TLC from SPEC_DIR.
run_tlc() {
  local logf="$1"; shift
  local cfg="$1"; shift
  ( cd "$SPEC_DIR" && java -jar "$JAR" -config "$cfg" "$@" UnifiedCutover.tla ) \
      >"$logf" 2>&1
}

distinct_states() {
  grep -oE '[0-9]+ distinct states found' "$1" | tail -1 | grep -oE '^[0-9]+' || echo "?"
}
generated_states() {
  grep -oE '[0-9]+ states generated' "$1" | tail -1 | grep -oE '^[0-9]+' || echo "?"
}

###############################################################################
say "UnifiedCutover anti-vacuity suite"
require_java || true
JAR="$(resolve_jar)" || { printf 'cannot obtain tla2tools.jar\n' >&2; exit 2; }
JAR_HASH="$(sha256_of "$JAR")"
printf '  jar: %s\n  sha256: %s\n' "$JAR" "$JAR_HASH"
if [[ "$JAR_HASH" != "$JAR_SHA256" && -z "${TLA2TOOLS_JAR:-}" ]]; then
  bad "jar checksum does not match pinned v${JAR_VERSION}"
fi
if [[ "$JAR_HASH" != "$JAR_SHA256" ]]; then
  printf '  note: using externally provided jar (TLA2TOOLS_JAR); checksum %s is not the pinned one\n' "$JAR_HASH"
fi

###############################################################################
say "Gate 0: production source anchors still resolve"
set +e
python3 -I "$SPEC_DIR/tools/anchor_check.py" --json "$BUILD/anchor-report.json" \
    2>&1 | tee "$LOGD/anchor-check.log"
AC_RC=${PIPESTATUS[0]}
set -e
if [[ $AC_RC -ne 0 ]]; then bad "source-anchor drift: update the spec and anchors.tsv"; else ok "all modeled facts resolve to their Go declarations"; fi

###############################################################################
say "Gate 1: base TLC runs (normal / crash / deadlock)"

run_base_gate() {
  local name="$1" cfg="$2"
  local logf="$LOGD/${name}.log"
  local t0 rc
  t0="$(date +%s)"
  set +e
  run_tlc "$logf" "$cfg"
  rc=$?
  set -e
  local dt=$(( $(date +%s) - t0 ))
  local gen dist
  gen="$(generated_states "$logf")"; dist="$(distinct_states "$logf")"
  printf '  %-9s rc=%-3s %2ss generated=%s distinct=%s\n' "$name" "$rc" "$dt" "$gen" "$dist"
  if [[ $rc -ne 0 ]] || ! grep -q "No error has been found" "$logf"; then
    bad "$name: expected rc=0 and no errors (see $logf)"
    tail -20 "$logf" >&2 || true
  else
    ok "$name: 0 errors, 0 deadlocks"
  fi
}
set -e
stage "normal"  run_base_gate normal cfg/normal.cfg
stage "crash"   run_base_gate crash  cfg/crash.cfg
stage "deadlock" run_base_gate deadlock cfg/deadlock.cfg

###############################################################################
say "Gate 2: full crash graph + reverse fixed point + probes"
GRAPH_DOT="$BUILD/graph.dot"
GRAPH_LOG="$LOGD/graph.log"
t0="$(date +%s)"
set +e
run_tlc "$GRAPH_LOG" cfg/graph.cfg -dump dot,actionlabels "$GRAPH_DOT"
GRAPH_RC=$?
set -e
printf '  graph dump rc=%s %ss\n' "$GRAPH_RC" "$(( $(date +%s) - t0 ))"
if [[ $GRAPH_RC -ne 0 || ! -s "$GRAPH_DOT" ]]; then
  bad "graph DOT generation failed (see $GRAPH_LOG)"
else
  ok "graph DOT generated: $(basename "$GRAPH_DOT")"
fi

# Probe runs are expected to "violate" a negated probe invariant: that violation
# is the reachability witness. We only require a witness + the independent
# replay/minimality check below; TLC rc is 12 for invariant violation.
for p in HubCommit PairCommit SoloCommit RollbackAfterCrash GuardianPrev \
         CommittedUnclaim FivePointCleanup PartialFence MismatchHold \
         BackupResume MigrateResume; do
  plog="$PROBE_LOGD/probe_${p}.log"
  set +e
  run_tlc "$plog" "cfg/probe_${p}.cfg"
  prc=$?
  set -e
  if grep -q "Invariant Probe${p} is violated" "$plog"; then
    ok "probe $p witness found (TLC rc=$prc)"
  else
    bad "probe $p produced no counterexample witness (rc=$prc, see $plog)"
  fi
done

if [[ -s "$GRAPH_DOT" ]]; then
  set +e
  python3 -I "$SPEC_DIR/tools/graph_check.py" "$GRAPH_DOT" \
      --probe-log "$PROBE_LOGD" --json "$BUILD/graph-report.json" \
      2>&1 | tee "$LOGD/graph-check.log"
  GC_RC=${PIPESTATUS[0]}
  set -e
  if [[ $GC_RC -ne 0 ]]; then bad "graph fixed-point/probe proof failed"; else ok "reverse fixed point + 11 probes verified"; fi
fi

###############################################################################
say "Gate 3: B3 ablation must reproduce the permanent-stuck wedge"
ABL_LOG="$LOGD/ablate_b3.log"
set +e
run_tlc "$ABL_LOG" cfg/ablate_b3.cfg
ABL_RC=$?
set -e
if [[ $ABL_RC -eq 0 ]]; then
  bad "ablation unexpectedly passed: StrictReceipt=FALSE still safe (gate has no teeth)"
else
  if grep -q 'run = "stuck"' "$ABL_LOG" && grep -q "AllSafe is violated" "$ABL_LOG"; then
    ok "ablation reproduces pre-B3 stuck wedge (rc=$ABL_RC)"
  else
    bad "ablation failed but did not show the expected run=\"stuck\" witness (see $ABL_LOG)"
  fi
fi

###############################################################################
if [[ "${SKIP_MUTANTS:-0}" != "1" ]]; then
  say "Gate 4: orthogonal single-line mutant kill matrix"
  set +e
  python3 -I "$SPEC_DIR/tools/mutant_matrix.py" \
      --spec "$SPEC_DIR/UnifiedCutover.tla" \
      --jar "$JAR" \
      --graph-check "$SPEC_DIR/tools/graph_check.py" \
      --out "$BUILD/mutant-matrix.json" \
      2>&1 | tee "$LOGD/mutant-matrix.log"
  MM_RC=${PIPESTATUS[0]}
  set -e
  if [[ $MM_RC -ne 0 ]]; then bad "mutant matrix orthogonality expectations failed"; else ok "every mutant kills exactly its directed target"; fi
else
  printf '  SKIP_MUTANTS=1 set; skipping mutant matrix\n'
fi

###############################################################################
say "Gate 5: Go drill traces refine the graph + tamper rejection"
TRACE_CORPUS="$SPEC_DIR/traces"
if [[ -d "$TRACE_CORPUS" && -s "$GRAPH_DOT" ]]; then
  set +e
  python3 -I "$SPEC_DIR/tools/trace_validate.py" "$GRAPH_DOT" \
      --trace-dir "$TRACE_CORPUS" --tamper-selftest \
      --json "$BUILD/trace-report-committed.json" \
      2>&1 | tee "$LOGD/trace-validate-committed.log"
  TV_RC=${PIPESTATUS[0]}
  set -e
  if [[ $TV_RC -ne 0 ]]; then bad "committed trace corpus failed refinement/tamper check"; else ok "committed real-drill corpus refines and tamper is rejected"; fi
else
  bad "committed trace corpus or graph missing"
fi

# Regenerate the DB-free drills from current Go code into build/traces-fresh.
FRESH_TRACES="$BUILD/traces-fresh"
rm -rf "$FRESH_TRACES"
mkdir -p "$FRESH_TRACES"
if command -v go >/dev/null 2>&1; then
  GO_ENV=(env PERSONA_UPGRADE_TRACE_OUT="$FRESH_TRACES")
  t0="$(date +%s)"
  set +e
  ( cd "$REPO_ROOT/server" && PERSONA_UPGRADE_TRACE_OUT="$FRESH_TRACES" \
      go test -count=1 ./internal/upgrade -run 'TestTraceHub' ) \
      >"$LOGD/go-trace-upgrade.log" 2>&1
  U_RC=$?
  ( cd "$REPO_ROOT/server" && PERSONA_UPGRADE_TRACE_OUT="$FRESH_TRACES" \
      go test -count=1 ./internal/hubcli -run 'TestTraceHubcli' ) \
      >"$LOGD/go-trace-hubcli.log" 2>&1
  H_RC=$?
  set -e
  printf '  DB-free drill generation: upgrade rc=%s hubcli rc=%s (%ss)\n' \
      "$U_RC" "$H_RC" "$(( $(date +%s) - t0 ))"
  if [[ $U_RC -ne 0 ]]; then bad "upgrade trace drills failed (see $LOGD/go-trace-upgrade.log)"; fi
  if [[ $H_RC -ne 0 ]]; then bad "hubcli trace drills failed (see $LOGD/go-trace-hubcli.log)"; fi
  FRESH_COUNT="$(find "$FRESH_TRACES" -name '*.jsonl' | wc -l | tr -d ' ')"
  if [[ "$FRESH_COUNT" -ge 5 ]]; then
    ok "regenerated $FRESH_COUNT DB-free trace files from current Go drills"
    set +e
    python3 -I "$SPEC_DIR/tools/trace_validate.py" "$GRAPH_DOT" \
        --trace-dir "$FRESH_TRACES" --tamper-selftest \
        --json "$BUILD/trace-report-fresh.json" \
        2>&1 | tee "$LOGD/trace-validate-fresh.log"
    FV_RC=${PIPESTATUS[0]}
    set -e
    if [[ $FV_RC -ne 0 ]]; then bad "freshly generated traces failed refinement/tamper check"; else ok "fresh Go traces refine and tamper is rejected"; fi
  else
    bad "expected >=5 regenerated DB-free trace files, found $FRESH_COUNT"
  fi
else
  bad "go not found; cannot regenerate DB-free traces"
fi

# Optional Postgres reference-drill regeneration (heavy, needs a database).
if [[ "${RUN_PG_TRACES:-0}" == "1" ]]; then
  if [[ -z "${PERSONA_TEST_DATABASE_URL:-}" ]]; then
    bad "RUN_PG_TRACES=1 but PERSONA_TEST_DATABASE_URL is unset"
  else
    PG_TRACES="$BUILD/traces-pg"
    rm -rf "$PG_TRACES"; mkdir -p "$PG_TRACES"
    say "Gate 5b: Postgres reference-drill trace regeneration"
    set +e
    ( cd "$REPO_ROOT/server" && PERSONA_UPGRADE_TRACE_OUT="$PG_TRACES" \
        go test -count=1 -run 'TestReferenceHubBuiltinSplitTableCutover' ./internal/hub ) \
        >"$LOGD/go-trace-hub-pg.log" 2>&1
    HP_RC=$?
    ( cd "$REPO_ROOT/server" && PERSONA_UPGRADE_TRACE_OUT="$PG_TRACES" \
        go test -count=1 -run 'TestReferenceStandaloneManagerSplitTableRecovery' ./internal/managerupdate ) \
        >"$LOGD/go-trace-mgr-pg.log" 2>&1
    MP_RC=$?
    set -e
    printf '  PG reference drills: hub rc=%s manager rc=%s\n' "$HP_RC" "$MP_RC"
    [[ $HP_RC -eq 0 ]] || bad "hub PG reference drill failed"
    [[ $MP_RC -eq 0 ]] || bad "manager PG reference drill failed"
    if [[ $HP_RC -eq 0 && $MP_RC -eq 0 ]]; then
      python3 -I "$SPEC_DIR/tools/trace_validate.py" "$GRAPH_DOT" \
          --trace-dir "$PG_TRACES" --tamper-selftest \
          --json "$BUILD/trace-report-pg.json" \
          2>&1 | tee "$LOGD/trace-validate-pg.log" || bad "PG traces failed refinement"
    fi
  fi
fi

###############################################################################
say "Summary"
TOTAL_DT=$(( $(date +%s) - START_EPOCH ))
for t in "${STAGE_TIMES[@]+"${STAGE_TIMES[@]}"}"; do printf '  %-28s %s\n' "${t%%:*}" "${t##*:}"; done
printf '  total %ss\n' "$TOTAL_DT"
if [[ ${#FAILURES[@]} -gt 0 ]]; then
  printf '\nSUITE FAILED (%d gate(s)):\n' "${#FAILURES[@]}" >&2
  for f in "${FAILURES[@]}"; do printf '  - %s\n' "$f" >&2; done
  exit 1
fi
printf '\nALL GATES GREEN\n'
