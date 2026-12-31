#!/bin/bash
# Linux-runnable iOS automated verification: Apple static crash-trap guards, Swift 6 syntax gate
# across apple/, headless SwiftPM package suites with live mock-hub HTTP E2E, and the Rust-to-Swift
# PersonaCore C-FFI continuity, projection, and crash-safety suite.
#
# Usage: scripts/ci/apple-linux.sh [all|guards|syntax|packages|e2e|core]
# Environment overrides:
#   SWIFT_BIN                        Path to the Swift 6.2+ toolchain binary (default: swift on PATH)
#   CI_SWIFT_SCRATCH                 Scratch directory for SwiftPM builds (default: $TMPDIR/persona-apple-linux-spm)
#   CARGO_TARGET_DIR                 Target directory for native/app-core builds (default: $CI_SWIFT_SCRATCH/cargo-target)
#   PERSONA_CARGO_IGNORE_RUST_VERSION=1  Allow building persona-core-ffi with a host cargo older than rust-version
set -euo pipefail
source "$(dirname "$0")/common.sh"

LANE="${1:-all}"
case "$LANE" in
  all|guards|syntax|packages|e2e|core) ;;
  *)
    printf 'Usage: %s [all|guards|syntax|packages|e2e|core]\n' "$0" >&2
    exit 2
    ;;
esac
[ "$#" -le 1 ] || { printf 'apple-linux: too many arguments\n' >&2; exit 2; }
[ "$(uname -s)" = Linux ] || { printf 'apple-linux: FAIL requires Linux (use scripts/ci/apple.sh on macOS)\n' >&2; exit 1; }
command -v python3 >/dev/null || { printf 'apple-linux: FAIL missing python3\n' >&2; exit 1; }

SWIFT_BIN="${SWIFT_BIN:-$(command -v swift || true)}"
if [ "$LANE" != guards ]; then
  [ -n "$SWIFT_BIN" ] && [ -x "$SWIFT_BIN" ] || {
    printf 'apple-linux: FAIL missing swift toolchain (set SWIFT_BIN or add swift 6.2+ to PATH)\n' >&2
    exit 1
  }
  SWIFTC_BIN="${SWIFTC_BIN:-$(dirname "$SWIFT_BIN")/swiftc}"
  [ -x "$SWIFTC_BIN" ] || SWIFTC_BIN="$(command -v swiftc || true)"
  [ -n "$SWIFTC_BIN" ] && [ -x "$SWIFTC_BIN" ] || {
    printf 'apple-linux: FAIL missing swiftc beside %s\n' "$SWIFT_BIN" >&2
    exit 1
  }
  "$SWIFT_BIN" --version
fi

SCRATCH="${CI_SWIFT_SCRATCH:-${TMPDIR:-/tmp}/persona-apple-linux-spm}"
mkdir -p "$SCRATCH"
SCRATCH="$(cd "$SCRATCH" && pwd)"

MOCK_PID=""
MOCK_LOG=""
cleanup() {
  local code=$?
  trap - EXIT
  if [ -n "$MOCK_PID" ]; then
    kill "$MOCK_PID" 2>/dev/null || true
    wait "$MOCK_PID" 2>/dev/null || true
  fi
  if [ -n "$MOCK_LOG" ] && [ -f "$MOCK_LOG" ]; then
    if [ "$code" -ne 0 ]; then
      printf 'apple-linux: mock_hub stderr tail:\n' >&2
      tail -n 40 "$MOCK_LOG" >&2 || true
    fi
    rm -f "$MOCK_LOG"
  fi
  printf 'apple-linux: %s (lane=%s, exit=%s)\n' "$([ "$code" = 0 ] && printf PASS || printf FAIL)" "$LANE" "$code"
  exit "$code"
}
trap cleanup EXIT

start_mock_hub() {
  local port
  port=$(python3 -I -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
  MOCK_LOG="$(mktemp "${TMPDIR:-/tmp}/persona-apple-linux-mock.XXXXXX.log")"
  MOCK_TOKEN="persona-linux-e2e"
  PORT="$port" MOCK_PAIR_TOKEN="$MOCK_TOKEN" python3 -I "$CI_ROOT/scripts/mock/mock_hub.py" >"$MOCK_LOG" 2>&1 &
  MOCK_PID=$!
  python3 -I - "$port" "$MOCK_PID" <<'PY'
import os, sys, time, urllib.request
port, pid = sys.argv[1], int(sys.argv[2])
url = f"http://127.0.0.1:{port}/api/v1/health"
deadline = time.monotonic() + 15.0
while time.monotonic() < deadline:
    try:
        os.kill(pid, 0)
    except OSError:
        sys.exit(f"apple-linux: FAIL mock_hub exited before becoming ready on port {port}")
    try:
        with urllib.request.urlopen(url, timeout=1.0) as resp:
            if resp.status == 200:
                sys.exit(0)
    except Exception:
        time.sleep(0.05)
sys.exit(f"apple-linux: FAIL mock_hub did not answer {url} within 15s")
PY
  export PERSONA_E2E_HUB_URL="http://127.0.0.1:${port}"
  export PERSONA_E2E_HUB_TOKEN="$MOCK_TOKEN"
  export PERSONA_E2E_HUB_REQUIRED="1"
  printf 'apple-linux: mock_hub ready at %s\n' "$PERSONA_E2E_HUB_URL"
}

run_guards() {
  ci_run 'No CallKit in Apple sources and build settings' 120 python3 -B "$CI_ROOT/scripts/test/test_apple_no_callkit.py"
  ci_run 'Apple compiler traps and banned patterns' 120 python3 -B "$CI_ROOT/scripts/test/test_apple_compiler_traps.py"
  ci_run 'No retired macOS branches in Apple app targets' 120 python3 -B "$CI_ROOT/scripts/test/test_apple_no_macos_branches.py"
  ci_run 'Apple background callback guards' 120 python3 -B "$CI_ROOT/scripts/test/test_apple_background_callbacks.py"
  ci_run 'Apple audio session broker guards' 120 python3 -B "$CI_ROOT/scripts/test/test_apple_audio_session_broker.py"
  ci_run 'Apple shell boundary guards' 120 python3 -B "$CI_ROOT/scripts/test/test_apple_shell_boundaries.py"
}

run_syntax() {
  ci_run 'Apple Swift 6 syntax parse gate (all targets)' 120 python3 -I - "$SWIFTC_BIN" "$CI_ROOT/apple" <<'PY'
import concurrent.futures
import os
from pathlib import Path
import subprocess
import sys

swiftc = sys.argv[1]
apple_root = Path(sys.argv[2])
target_dirs = [
    "Persona", "Shared", "Modules", "PersonaWatch", "PersonaWidgets",
    "PersonaWatchWidgets", "LiveActivity", "Vision", "PersonaShare",
    "PersonaNotify", "PersonaCallIntents", "PersonaTests", "PersonaUITests",
]
files = []
for name in target_dirs:
    root = apple_root / name
    if root.is_dir():
        files.extend(sorted(str(p) for p in root.rglob("*.swift")))
if not files:
    sys.exit("apple-linux: FAIL found no Apple Swift files to parse")

batch_size = 64
batches = [files[i:i + batch_size] for i in range(0, len(files), batch_size)]

def parse_batch(batch):
    proc = subprocess.run(
        [swiftc, "-frontend", "-parse", "-swift-version", "6", *batch],
        capture_output=True, text=True, timeout=60,
    )
    return proc.returncode, proc.stdout + proc.stderr

workers = min(max(os.cpu_count() or 4, 2), 16)
failures = []
with concurrent.futures.ThreadPoolExecutor(max_workers=workers) as pool:
    for rc, out in pool.map(parse_batch, batches):
        if rc != 0:
            failures.append(out.strip())

if failures:
    print("\n".join(failures[:5]), file=sys.stderr)
    sys.exit(f"apple-linux: FAIL swiftc -frontend -parse failed in {len(failures)} batch(es)")
print(f"apple-linux: parsed {len(files)} Swift files across {len(target_dirs)} targets with 0 errors")
PY
}

run_swift_package() {
  local pkg="$1"
  local timeout_sec="$2"
  shift 2
  ci_run "$pkg Linux Swift tests" "$timeout_sec" "$SWIFT_BIN" test \
    --package-path "$CI_ROOT/apple/Packages/$pkg" \
    --scratch-path "$SCRATCH/$pkg" \
    -Xswiftc -warnings-as-errors "$@"
}

run_packages() {
  start_mock_hub
  run_swift_package PersonaWire 600
  run_swift_package PersonaAppCore 300
  run_swift_package PersonaSettings 300
  run_swift_package PersonaChat 300
  run_swift_package PersonaAssistant 300
  run_swift_package PersonaAgentSwitch 300
  run_swift_package PersonaIntegrations 300
  run_swift_package TasksKernel 300
  run_swift_package PersonaNavigationSchedules 300
  run_swift_package PersonaInputKit 300
  run_swift_package PersonaScreenCore 300
  local sk_resolved="$CI_ROOT/apple/Packages/PersonaScreenKit/Package.resolved"
  local had_sk_resolved=0
  [ -e "$sk_resolved" ] && had_sk_resolved=1
  local sk_rc=0
  run_swift_package PersonaScreenKit 300 || sk_rc=$?
  [ "$had_sk_resolved" = 1 ] || rm -f "$sk_resolved"
  [ "$sk_rc" = 0 ] || return "$sk_rc"
  ci_run 'isolation-lint Linux Swift tests' 300 "$SWIFT_BIN" test \
    --package-path "$CI_ROOT/scripts/test/isolation-lint" \
    --scratch-path "$SCRATCH/isolation-lint"
}

run_e2e_only() {
  start_mock_hub
  run_swift_package PersonaWire 600 --filter HubLoopbackE2ETests
  run_swift_package PersonaNavigationSchedules 300 --filter NavigationHubE2ETests
}

run_core() {
  local core_target_dir="${CARGO_TARGET_DIR:-$SCRATCH/cargo-target}"
  local channel
  channel=$(sed -n 's/^channel = "\(.*\)"$/\1/p' "$CI_ROOT/native/app-core/rust-toolchain.toml")
  local cargo_cmd=()
  if command -v rustup >/dev/null 2>&1 && [ -n "$channel" ] && rustup run "$channel" cargo --version >/dev/null 2>&1; then
    cargo_cmd=(rustup run "$channel" cargo)
  else
    local cargo_bin
    cargo_bin="$(command -v cargo || true)"
    if [ -z "$cargo_bin" ] && [ -x "$HOME/.cargo/bin/cargo" ]; then
      cargo_bin="$HOME/.cargo/bin/cargo"
    fi
    [ -n "$cargo_bin" ] || { printf 'apple-linux: FAIL cargo is required to build persona-core-ffi\n' >&2; exit 1; }
    export PATH="$(dirname "$cargo_bin"):$PATH"
    cargo_cmd=("$cargo_bin")
  fi
  local cargo_args=(build --manifest-path "$CI_ROOT/native/app-core/Cargo.toml" --locked --release -p persona-core-ffi)
  if [ "${PERSONA_CARGO_IGNORE_RUST_VERSION:-0}" = 1 ]; then
    cargo_args+=(--ignore-rust-version)
  fi
  ci_run 'Build native/app-core C library for Linux' 1200 env CARGO_TARGET_DIR="$core_target_dir" "${cargo_cmd[@]}" "${cargo_args[@]}"
  local lib_dir="$core_target_dir/release"
  [ -f "$lib_dir/libpersona_core.so" ] || [ -f "$lib_dir/libpersona_core.a" ] || {
    printf 'apple-linux: FAIL expected libpersona_core in %s\n' "$lib_dir" >&2
    exit 1
  }
  run_swift_package PersonaCore 600 \
    -Xlinker "-L$lib_dir" \
    -Xlinker -lpersona_core \
    -Xlinker -rpath -Xlinker "$lib_dir"
}

case "$LANE" in
  guards) run_guards ;;
  syntax) run_syntax ;;
  packages) run_packages ;;
  e2e) run_e2e_only ;;
  core) run_core ;;
  all)
    run_guards
    run_syntax
    run_packages
    run_core
    ;;
esac
