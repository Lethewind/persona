#!/bin/bash
set -euo pipefail
source "$(dirname "$0")/common.sh"
# Give the prebuild's privacy step the same change range as the guards. Without a base, its wrapper
# keeps the full tracked-tree scan; an already-passed gate may name a range through PRIVACY_GATE_RANGE.
if [ -z "${PRIVACY_CHECK_RANGE:-}" ] && [ -z "${PRIVACY_GATE_RANGE:-}" ] && [ -n "${CI_BASE_SHA:-}" ]; then
  export PRIVACY_CHECK_RANGE="${CI_BASE_SHA}..HEAD"
fi
# Dedicated build-only mode used by the hosted `Web typecheck and build` job so lint + typecheck + full build +
# core-only build run with 100% dedicated CPU (zero contention against Vitest workers) in parallel with the 12 test shards.
if [ "${PERSONA_WEB_MODE:-}" = "build-only" ]; then
  if [ "${CI_WEB_NODE_MODULES_READY:-}" = "1" ] && [ -d web/node_modules/.bin ] && [ -f web/node_modules/vitest/vitest.mjs ]; then
    echo "Web install: reusing pre-installed web/node_modules"
  else
    ci_run 'Web install' 600 bash -c 'cd web && npm ci --no-audit --no-fund'
  fi
  lint_log="$(mktemp "${TMPDIR:-/tmp}/persona-web-lint.XXXXXX")"
  build_log="$(mktemp "${TMPDIR:-/tmp}/persona-web-prod-build.XXXXXX")"
  trap 'rm -f "$lint_log" "$build_log"' EXIT
  # Run scoped ESLint, Vite bundles (prebuild -> full + subapps -> core-only, serialized to respect Vite 8's
  # project build lock), and TypeScript project checks concurrently on the dedicated build runner.
  (
    set -e
    if [ -n "${PERSONA_WEB_LINT_CONCURRENCY:-}" ]; then
      ci_run 'Web lint' 300 bash -c 'cd web && npm run lint -- --concurrency "$PERSONA_WEB_LINT_CONCURRENCY"'
    else
      ci_run 'Web lint' 300 bash -c 'cd web && npm run lint'
    fi
  ) > "$lint_log" 2>&1 &
  lint_pid=$!
  (
    set -e
    ci_run 'Web prebuild' 300 bash -c 'cd web && npm run prebuild'
    ci_run 'Web build and privacy' 600 bash -c 'cd web && PATH="$PWD/node_modules/.bin:$PATH" node scripts/heap.mjs vite build && PATH="$PWD/node_modules/.bin:$PATH" node scripts/build-subapps.mjs'
    ci_run 'Web core-only build' 600 bash -c 'cd web && npm run build:core-only'
  ) > "$build_log" 2>&1 &
  build_pid=$!
  typecheck_rc=0
  ci_run 'Web typecheck' 300 bash -c 'cd web && PERSONA_TYPECHECK_JOBS="${PERSONA_TYPECHECK_JOBS:-4}" npm run typecheck' || typecheck_rc=$?
  build_rc=0
  wait "$build_pid" || build_rc=$?
  lint_rc=0
  wait "$lint_pid" || lint_rc=$?
  cat "$build_log"
  cat "$lint_log"
  if [ "$lint_rc" -ne 0 ]; then exit "$lint_rc"; fi
  if [ "$typecheck_rc" -ne 0 ]; then exit "$typecheck_rc"; fi
  exit "$build_rc"
fi
# Unsharded local runs execute every shared check (lint, typecheck, full build and core-only build) plus the full and
# core-only test suites. On hosted multi-shard runs (N >= 3), shared checks are spread across the first three shards so
# shard 1/N does not become an unbalanced critical-path outlier (or offloaded to the dedicated build-only job when
# PERSONA_WEB_SKIP_BUILD_ON_SHARD=1):
# - Shard 1/N runs typecheck + full build concurrently with its full + core-only Vitest slices (unless offloaded).
# - Shard 2/N runs core-only build concurrently with its core-only Vitest slice (unless offloaded), plus its full slice.
# - Shard 3/N runs scoped ESLint concurrently with its full + core-only Vitest slices (ESLint is read-only).
# - For N == 2, shard 1/2 carries lint + typecheck + full build and shard 2/2 carries core-only build.
# - Shards 4/N..N/N skip duplicate lint/typecheck/build work and execute only their disjoint Vitest slices.
RUN_LINT=1
RUN_BUILD=1
RUN_CORE_ONLY_BUILD=1
if [ -n "${PERSONA_WEB_TEST_SHARD:-}" ]; then
  case "${PERSONA_WEB_TEST_SHARD}" in
    1/1)
      RUN_LINT=1
      RUN_BUILD=1
      RUN_CORE_ONLY_BUILD=1
      ;;
    1/2)
      RUN_LINT=1
      RUN_BUILD=1
      RUN_CORE_ONLY_BUILD=0
      ;;
    1/*)
      RUN_LINT=0
      RUN_BUILD=1
      RUN_CORE_ONLY_BUILD=0
      ;;
    2/*)
      RUN_LINT=0
      RUN_BUILD=0
      RUN_CORE_ONLY_BUILD=1
      ;;
    3/*)
      RUN_LINT=1
      RUN_BUILD=0
      RUN_CORE_ONLY_BUILD=0
      ;;
    *)
      RUN_LINT=0
      RUN_BUILD=0
      RUN_CORE_ONLY_BUILD=0
      ;;
  esac
  if [ "${PERSONA_WEB_SKIP_BUILD_ON_SHARD:-}" = "1" ]; then
    RUN_LINT=0
    RUN_BUILD=0
    RUN_CORE_ONLY_BUILD=0
  fi
fi
if [ "${CI_WEB_NODE_MODULES_READY:-}" = "1" ] && [ -d web/node_modules/.bin ] && [ -f web/node_modules/vitest/vitest.mjs ]; then
  echo "Web install: reusing pre-installed web/node_modules"
else
  ci_run 'Web install' 600 bash -c 'cd web && npm ci --no-audit --no-fund'
fi
if [ "$RUN_LINT" -eq 1 ] && [ "$RUN_BUILD" -eq 1 ]; then
  # Unsharded local runs (and 1/1, 1/2) keep lint before the parallel typecheck+build / tests phase.
  ci_run 'Web lint' 300 bash -c 'cd web && npm run lint'
fi
if [ "$RUN_BUILD" -eq 1 ]; then
  # The typecheck and the build run beside the tests rather than after them: neither reads what the other writes (the
  # build writes web/dist, ../dist/public-share and public/pake, which npm test does not read). On shard 1/N (N >= 3),
  # keep shard 1's Vitest load lighter by running build/typecheck with full CPU headroom alongside its Vitest slices.
  # Their output follows the tests'; the exit code is the first failed step's, in this order.
  log="$(mktemp "${TMPDIR:-/tmp}/persona-web-build.XXXXXX")"
  trap 'rm -f "$log" "${core_log:-}" "${lint_log:-}"' EXIT
  (
    set -e
    ci_run 'Web typecheck' 300 bash -c 'cd web && PERSONA_TYPECHECK_JOBS="${PERSONA_TYPECHECK_JOBS:-2}" npm run typecheck'
    # Typecheck already passed above and wrote the incremental buildinfo; run build's prebuild + Vite bundles directly
    # on multi-shard hosted runs without re-running typecheck, while keeping unsharded local runs on plain `npm run build`.
    if [ -n "${PERSONA_WEB_TEST_SHARD:-}" ] && [ "${PERSONA_WEB_TEST_SHARD}" != "1/1" ]; then
      ci_run 'Web build and privacy' 600 bash -c 'cd web && npm run prebuild && PATH="$PWD/node_modules/.bin:$PATH" node scripts/heap.mjs vite build && PATH="$PWD/node_modules/.bin:$PATH" node scripts/build-subapps.mjs'
    else
      ci_run 'Web build and privacy' 600 bash -c 'cd web && PERSONA_TYPECHECK_JOBS="${PERSONA_TYPECHECK_JOBS:-2}" npm run build'
    fi
  ) > "$log" 2>&1 &
  build_pid=$!
  tests_rc=0
  # The inner watchdog stops and reports its own processes first; the outer runner leaves 20 seconds for that cleanup.
  ci_run 'Web tests' 920 bash -c 'cd web && PERSONA_WEB_TEST_TIMEOUT_MS=900000 npm test' || tests_rc=$?
  # On multi-shard runs where this shard does not run core-only build, overlap core-only tests with typecheck+build too
  # so shard 1 finishes as soon as max(typecheck+build, tests+core-only-tests) completes.
  core_tests_done=0
  core_tests_rc=0
  if [ "$RUN_CORE_ONLY_BUILD" -eq 0 ] && [ "$tests_rc" -eq 0 ]; then
    ci_run 'Web core-only tests' 920 bash -c 'cd web && PERSONA_WEB_TEST_TIMEOUT_MS=900000 npm run test:core-only' || core_tests_rc=$?
    core_tests_done=1
  fi
  build_rc=0
  wait "$build_pid" || build_rc=$?
  cat "$log"
  if [ "$build_rc" -ne 0 ]; then exit "$build_rc"; fi
  if [ "$tests_rc" -ne 0 ]; then exit "$tests_rc"; fi
  if [ "$core_tests_rc" -ne 0 ]; then exit "$core_tests_rc"; fi
elif [ "$RUN_LINT" -eq 1 ]; then
  # Shard 3/N runs read-only ESLint concurrently with both its full and core-only Vitest slices
  # so shard 3 finishes in max(lint, tests + core-only-tests) rather than waiting for lint before core-only tests.
  lint_log="$(mktemp "${TMPDIR:-/tmp}/persona-web-lint.XXXXXX")"
  trap 'rm -f "${log:-}" "${core_log:-}" "$lint_log"' EXIT
  (
    set -e
    ci_run 'Web lint' 300 bash -c 'cd web && npm run lint'
  ) > "$lint_log" 2>&1 &
  lint_pid=$!
  tests_rc=0
  ci_run 'Web tests' 920 bash -c 'cd web && PERSONA_WEB_TEST_TIMEOUT_MS=900000 npm test' || tests_rc=$?
  core_tests_done=0
  core_tests_rc=0
  if [ "$RUN_CORE_ONLY_BUILD" -eq 0 ] && [ "$tests_rc" -eq 0 ]; then
    ci_run 'Web core-only tests' 920 bash -c 'cd web && PERSONA_WEB_TEST_TIMEOUT_MS=900000 npm run test:core-only' || core_tests_rc=$?
    core_tests_done=1
  fi
  lint_rc=0
  wait "$lint_pid" || lint_rc=$?
  cat "$lint_log"
  if [ "$lint_rc" -ne 0 ]; then exit "$lint_rc"; fi
  if [ "$tests_rc" -ne 0 ]; then exit "$tests_rc"; fi
  if [ "$core_tests_rc" -ne 0 ]; then exit "$core_tests_rc"; fi
else
  # Other shards validate PERSONA_WEB_TEST_SHARD inside npm test (web/scripts/test-shard.mjs) and run their disjoint
  # Vitest partitions.
  ci_run 'Web tests' 920 bash -c 'cd web && PERSONA_WEB_TEST_TIMEOUT_MS=900000 npm test'
  core_tests_done=0
fi
if [ "$RUN_CORE_ONLY_BUILD" -eq 1 ]; then
  # Persona Core alone (#13932, docs/web/web.md "Modules"): built and tested with zero feature modules. Fails when a file
  # outside web/src/modules reaches a module's files, or a core test only passes with a module registered.
  # Run the core-only build beside the core-only tests: build:core-only writes only node_modules/.cache/persona-core-only,
  # which Vitest does not read. On hosted multi-shard runs this executes on shard 2/N to balance wall-clock latency.
  core_log="$(mktemp "${TMPDIR:-/tmp}/persona-web-core-build.XXXXXX")"
  trap 'rm -f "${log:-}" "$core_log" "${lint_log:-}"' EXIT
  (
    set -e
    ci_run 'Web core-only build' 600 bash -c 'cd web && npm run build:core-only'
  ) > "$core_log" 2>&1 &
  core_build_pid=$!
  core_tests_rc=0
  ci_run 'Web core-only tests' 920 bash -c 'cd web && PERSONA_WEB_TEST_TIMEOUT_MS=900000 npm run test:core-only' || core_tests_rc=$?
  core_build_rc=0
  wait "$core_build_pid" || core_build_rc=$?
  cat "$core_log"
  if [ "$core_build_rc" -ne 0 ]; then exit "$core_build_rc"; fi
  if [ "$core_tests_rc" -ne 0 ]; then exit "$core_tests_rc"; fi
elif [ "${core_tests_done:-0}" -eq 0 ]; then
  ci_run 'Web core-only tests' 920 bash -c 'cd web && PERSONA_WEB_TEST_TIMEOUT_MS=900000 npm run test:core-only'
fi
