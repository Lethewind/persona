#!/usr/bin/env bash
# Portable Android verification; no persona_config.py, signing keys, existing hub or emulator.
set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
usage() {
  printf '%s\n' \
    'Usage: scripts/ci/android.sh [--lane full|lint-core-module|lint-feature-heavy|lint-feature-other|lint-app|lint-platform-spacepro|build-checks|test-feature-chat|test-feature-settings|test-feature-assistant-agents|test-feature-other|test-core-module|test-app|test-platform-spacepro|core-alone-test|core-alone-lint|hub-edition-core-only|hub-edition-full|compile-release] [--profile]' \
    '       scripts/ci/android.sh --help' \
    'Requires Bash, Python 3, timeout (or gtimeout), JAVA_HOME pointing to JDK 21,' \
    'and ANDROID_HOME (or ANDROID_SDK_ROOT) pointing to an installed Android SDK.' \
    'hub-edition-core-only and hub-edition-full also need Go and Docker for the disposable real-hub client checks.' \
    'Also requires rustup and NDK 29.0.14206865: core:rustcore tests build the host JNI library;' \
    'core:rustcore-android packages arm64-v8a and x86_64 for the debug APK.' \
    'Terminal VT tests also build a host JNI library (Clang on Linux, Xcode tools on macOS).' \
    'SDK setup: sdkmanager "platforms;android-37.0" "build-tools;37.0.0" "platform-tools" "ndk;29.0.14206865"' \
    'Install the Android Rust targets: rustup target add --toolchain 1.98.0 aarch64-linux-android x86_64-linux-android' \
    'Accept SDK licenses using sdkmanager --licenses if required by your SDK tools.' \
    'Toolchain versions are read from android/gradle/libs.versions.toml.' \
    'No arguments runs the original complete verification. Seventeen CI lanes partition every check cleanly:' \
    'five disjoint lint lanes (lint-core-module, lint-feature-heavy, lint-feature-other, lint-app, lint-platform-spacepro);' \
    'build-checks (parallel checker tests and guards, build-logic :convention:test, debug APK, :app:moduleGuard);' \
    'seven disjoint unit-test lanes (test-feature-chat, test-feature-settings, test-feature-assistant-agents,' \
    'test-feature-other, test-core-module, test-app, test-platform-spacepro); split empty-module-list lanes' \
    '(core-alone-test and core-alone-lint); and split disposable real-hub client lanes' \
    '(hub-edition-core-only and hub-edition-full).' \
    'Together the seventeen lanes run every included module test once (release unit tests included) and every Android module lint once.' \
    'compile-release compiles only the Kotlin the release APK compiles (:app:compileReleaseKotlin and the' \
    'modules it depends on), as the PR-time check does (#27133): no NDK, Rust, lint, tests or signing.' \
    '--profile writes Gradle timing reports to android/build/reports/profile/.' \
    'No instrumentation/device tests or release signing.' \
    'ANDROID_CI_TIMEOUT_SECONDS: timeout per check (default 3600; kill grace 30s).' \
    'ANDROID_CI_MAX_WORKERS: Gradle worker limit (default 2).' \
    'ANDROID_CI_TEST_FORKS: optional intra-module Test maxParallelForks override (default 1).' \
    'ANDROID_CI_GRADLE_JVMARGS: optional override for -Dorg.gradle.jvmargs (default from android/gradle.properties).' \
    'ANDROID_CI_KOTLIN_JVMARGS: optional override for -Pkotlin.daemon.jvmargs (default from android/gradle.properties).' \
    'PERSONA_TERMINAL_VT_JOBS: jobs per Terminal VT native build (1..16, default 2).' \
    'Cache GRADLE_USER_HOME/caches and GRADLE_USER_HOME/wrapper (default ~/.gradle),' \
    'plus ~/.m2/repository for Robolectric runtime downloads; keep the SDK installed.' \
    'Reports: android/**/build/reports/{lint-results*,tests/**}; test XML under' \
    'android/**/build/test-results/**; APK: android/app/build/outputs/apk/debug/app-debug.apk.'
}
LANE=full
PROFILE=()
# Dedicated lanes for empty-module-list app checks, disposable real-hub checks, and Python/resource checkers.
CORE_ALONE_TEST_LANE=core-alone-test
CORE_ALONE_LINT_LANE=core-alone-lint
HUB_CORE_ONLY_LANE=hub-edition-core-only
HUB_FULL_LANE=hub-edition-full
CHECKS_LANE=build-checks
while [[ $# -gt 0 ]]; do
  case $1 in
    --help|-h) usage; exit 0 ;;
    --lane)
      [[ $# -ge 2 ]] || { usage >&2; exit 2; }
      LANE=$2
      shift 2
      ;;
    --profile) PROFILE=(--profile); shift ;;
    *) usage >&2; exit 2 ;;
  esac
done
case $LANE in
  full|lint-core-module|lint-feature-heavy|lint-feature-other|lint-app|lint-platform-spacepro|build-checks|test-feature-chat|test-feature-settings|test-feature-assistant-agents|test-feature-other|test-core-module|test-app|test-platform-spacepro|core-alone-test|core-alone-lint|hub-edition-core-only|hub-edition-full|compile-release) ;;
  *) usage >&2; exit 2 ;;
esac

fail() { printf 'Android CI: FAILED (%s)\n' "$*" >&2; exit 1; }
command -v python3 >/dev/null || fail 'Python 3 is required'
if command -v timeout >/dev/null; then
  TIMEOUT=timeout
elif command -v gtimeout >/dev/null; then
  TIMEOUT=gtimeout
else
  fail 'Install GNU timeout (coreutils on Linux; gtimeout on macOS)'
fi
TIME_LIMIT=${ANDROID_CI_TIMEOUT_SECONDS:-3600}
WORKERS=${ANDROID_CI_MAX_WORKERS:-2}
export PERSONA_TERMINAL_VT_JOBS=${PERSONA_TERMINAL_VT_JOBS:-2}
[[ $TIME_LIMIT =~ ^[1-9][0-9]*$ ]] || fail 'ANDROID_CI_TIMEOUT_SECONDS must be a positive integer'
[[ $WORKERS =~ ^[1-9][0-9]*$ ]] || fail 'ANDROID_CI_MAX_WORKERS must be a positive integer'
[[ $PERSONA_TERMINAL_VT_JOBS =~ ^[1-9][0-9]*$ && $PERSONA_TERMINAL_VT_JOBS -le 16 ]] || fail 'PERSONA_TERMINAL_VT_JOBS must be an integer between 1 and 16'

# Optional JVM heap and intra-module test-fork overrides for high-memory CI runners; local runs inherit android/gradle.properties (16 GB friendly).
GRADLE_JVM_OVERRIDES=()
if [[ -n ${ANDROID_CI_GRADLE_JVMARGS:-} ]]; then
  GRADLE_JVM_OVERRIDES+=("-Dorg.gradle.jvmargs=${ANDROID_CI_GRADLE_JVMARGS}")
fi
if [[ -n ${ANDROID_CI_KOTLIN_JVMARGS:-} ]]; then
  # Kotlin Gradle Plugin resolves kotlin.daemon.jvmargs via Gradle project properties (-P), not -D system properties.
  GRADLE_JVM_OVERRIDES+=("-Pkotlin.daemon.jvmargs=${ANDROID_CI_KOTLIN_JVMARGS}")
fi
if [[ -n ${ANDROID_CI_TEST_FORKS:-} ]]; then
  [[ ${ANDROID_CI_TEST_FORKS} =~ ^[1-9][0-9]*$ ]] || fail 'ANDROID_CI_TEST_FORKS must be a positive integer'
  GRADLE_JVM_OVERRIDES+=("-Ppersona.testMaxParallelForks=${ANDROID_CI_TEST_FORKS}")
fi

# Avoid a Python TOML dependency so the entry point works with Python 3.9 too.
VERSIONS=$(python3 -B - "$ROOT/android/gradle/libs.versions.toml" <<'PY'
import re
import sys
from pathlib import Path

source = Path(sys.argv[1]).read_text().split('[versions]', 1)[1].split('\n[', 1)[0]
values = []
for key in ('jdk', 'compileSdk', 'buildTools'):
    match = re.search(r'^' + key + r'\s*=\s*"([0-9.]+)"\s*$', source, re.M)
    if not match:
        sys.exit('Android CI: invalid or missing toolchain version: ' + key)
    values.append(match.group(1))
print('\t'.join(values))
PY
) || fail 'Cannot read Android toolchain versions'
IFS=$'\t' read -r JDK COMPILE_SDK BUILD_TOOLS <<< "$VERSIONS"
[[ -n ${JAVA_HOME:-} && -x $JAVA_HOME/bin/java && -x $JAVA_HOME/bin/javac ]] || fail "Set JAVA_HOME to JDK $JDK"
JAVA_HOME=$(cd "$JAVA_HOME" && pwd)
export JAVA_HOME
JAVA_VERSION=$("$JAVA_HOME/bin/java" -version 2>&1) || fail 'Cannot run Java'
[[ $JAVA_VERSION =~ version[[:space:]]+\"([0-9]+) ]] || fail 'Cannot determine Java version'
[[ ${BASH_REMATCH[1]} == "$JDK" ]] || fail "JAVA_HOME must select JDK $JDK (including the build-logic toolchain)"

SDK=${ANDROID_HOME:-${ANDROID_SDK_ROOT:-}}
[[ -n $SDK && -d $SDK ]] || fail 'Set ANDROID_HOME or ANDROID_SDK_ROOT to an installed Android SDK'
SDK=$(cd "$SDK" && pwd)
if [[ -n ${ANDROID_HOME:-} && -n ${ANDROID_SDK_ROOT:-} ]]; then
  [[ -d $ANDROID_SDK_ROOT && $(cd "$ANDROID_SDK_ROOT" && pwd) == "$SDK" ]] || fail 'ANDROID_HOME and ANDROID_SDK_ROOT must agree'
fi
export ANDROID_HOME="$SDK" ANDROID_SDK_ROOT="$SDK"
# API 37 is distributed as android-37.0, unlike older platforms' android-<API>.
[[ -f $SDK/platforms/android-$COMPILE_SDK.0/android.jar || -f $SDK/platforms/android-$COMPILE_SDK/android.jar ]] || fail "Install SDK platform android-$COMPILE_SDK.0"
[[ -d $SDK/build-tools/$BUILD_TOOLS ]] || fail "Install SDK build-tools $BUILD_TOOLS"
# The Kotlin compile reads no native library: only the lanes that build the APK or run tests need the NDK and Rust.
if [[ $LANE != compile-release ]]; then
  [[ -d $SDK/ndk/29.0.14206865 ]] || fail 'Install NDK 29.0.14206865 for the Android shared core'
  rustup target list --installed --toolchain 1.98.0 | grep -Fx aarch64-linux-android >/dev/null ||
    rustup target add --toolchain 1.98.0 aarch64-linux-android || fail 'Cannot install the arm64 Android Rust target'
  rustup target list --installed --toolchain 1.98.0 | grep -Fx x86_64-linux-android >/dev/null ||
    rustup target add --toolchain 1.98.0 x86_64-linux-android || fail 'Cannot install the x86_64 Android Rust target'
fi
[[ -f $ROOT/android/gradlew && -f $ROOT/android/gradle/wrapper/gradle-wrapper.jar ]] || fail 'The Gradle wrapper is missing'
# :core:rustcore's tests load a host build of the shared Rust core (native/app-core).
source "$ROOT/scripts/ci/common.sh"
if [[ $LANE != compile-release ]]; then
  ci_rust_toolchain || fail 'Install rustup (https://rustup.rs) for the shared Rust core'
fi
cd "$ROOT"

# The release APK's Kotlin, as :app:assembleRelease compiles it (scripts/release/android_release_worker.py), without
# its release unit tests: the release build does not pass persona.releaseUnitTests either.
RELEASE_UNIT_TESTS=(-Ppersona.releaseUnitTests=true)
if [[ $LANE == compile-release ]]; then
  TASKS=(:app:compileReleaseKotlin)
  RELEASE_UNIT_TESTS=()
else
  # Capture the generator's status before reading its output; process substitution
  # would hide parse failures and could accidentally invoke Gradle's default tasks.
  TASK_LINES=$(python3 -B "$ROOT/scripts/ci/android-shards.py" --lane "$LANE") || fail 'Cannot enumerate Android CI tasks'
  TASKS=()
  while IFS= read -r task; do
    [[ -z $task ]] || TASKS+=("$task")
  done <<< "$TASK_LINES"
fi

FAILED=()
run_check() {
  local name=$1 status
  shift
  printf '\nAndroid CI: running %s\n' "$name"
  if "$TIMEOUT" --kill-after=30s "${TIME_LIMIT}s" "$@"; then
    printf 'Android CI: PASSED (%s)\n' "$name"
  else
    status=$?
    FAILED+=("$name")
    if [[ $status == 124 ]]; then
      printf 'Android CI: TIMEOUT (%s; exit %s)\n' "$name" "$status" >&2
    elif [[ $status == 137 ]]; then
      printf 'Android CI: KILLED (%s; timeout kill grace or external SIGKILL; exit %s)\n' "$name" "$status" >&2
    else
      printf 'Android CI: FAILED (%s; exit %s)\n' "$name" "$status" >&2
    fi
  fi
}

# Run independent read-only Python checks in parallel and print their logs deterministically.
run_parallel_checks() {
  local tmpdir idx=0 pid status name log
  tmpdir=$(mktemp -d "${TMPDIR:-/tmp}/android-ci-checks.XXXXXX")
  local -a pids=() names=() logs=()
  while [[ $# -gt 0 ]]; do
    name=$1
    local workdir=$2
    shift 2
    local -a cmd=()
    while [[ $# -gt 0 && $1 != "--" ]]; do
      cmd+=("$1")
      shift
    done
    [[ ${1:-} == "--" ]] && shift
    log="$tmpdir/$idx.log"
    idx=$((idx + 1))
    names+=("$name")
    logs+=("$log")
    (
      cd "$workdir"
      "$TIMEOUT" --kill-after=30s "${TIME_LIMIT}s" "${cmd[@]}"
    ) >"$log" 2>&1 &
    pids+=("$!")
  done
  for idx in "${!pids[@]}"; do
    name=${names[$idx]}
    log=${logs[$idx]}
    printf '\nAndroid CI: running %s\n' "$name"
    if wait "${pids[$idx]}"; then
      cat "$log"
      printf 'Android CI: PASSED (%s)\n' "$name"
    else
      status=$?
      cat "$log"
      FAILED+=("$name")
      if [[ $status == 124 ]]; then
        printf 'Android CI: TIMEOUT (%s; exit %s)\n' "$name" "$status" >&2
      elif [[ $status == 137 ]]; then
        printf 'Android CI: KILLED (%s; timeout kill grace or external SIGKILL; exit %s)\n' "$name" "$status" >&2
      else
        printf 'Android CI: FAILED (%s; exit %s)\n' "$name" "$status" >&2
      fi
    fi
  done
  rm -rf "$tmpdir"
}

# The checker tests and resource checks run in the build-checks lane alongside the debug APK and module guard.
if [[ $LANE == full || $LANE == "$CHECKS_LANE" ]]; then
  run_parallel_checks \
    'Android shard coverage tests' "$ROOT/scripts/ci" python3 -B test_android_shards.py -- \
    'translation checker tests' "$ROOT/scripts/app" python3 -B test_android_i18n_check.py -- \
    'token checker tests' "$ROOT/scripts/app" python3 -B test_android_token_baseline.py -- \
    'motion checker tests' "$ROOT/scripts/app" python3 -B test_android_motion_baseline.py -- \
    'slot order checker tests' "$ROOT/scripts/app" python3 -B test_android_slot_order.py -- \
    'Compose budget checker tests' "$ROOT/scripts/app" python3 -B test_android_compose_budget.py -- \
    'nested Throwable name checker tests' "$ROOT/scripts/app" python3 -B test_android_nested_throwables.py -- \
    'translation resources and literal baseline' "$ROOT/scripts/app" python3 -B android_i18n_check.py -- \
    'design token baseline' "$ROOT/scripts/app" python3 -B android_token_baseline.py -- \
    'motion literal baseline' "$ROOT/scripts/app" python3 -B android_motion_baseline.py -- \
    'design-system slot order' "$ROOT/scripts/app" python3 -B android_slot_order.py -- \
    'Compose size budget' "$ROOT/scripts/app" python3 -B android_compose_budget.py -- \
    'nested Throwable name rules' "$ROOT/scripts/app" python3 -B android_nested_throwables.py -- \
    'generated design tokens' "$ROOT/scripts/app" python3 -B "$ROOT/scripts/assets/gen_tokens.py" --check \
      --kotlin "$ROOT/android/core/designsystem/src/main/kotlin/persona/core/designsystem/Tokens.kt" -- \
    'icon meanings' "$ROOT/scripts/app" python3 -B "$ROOT/scripts/assets/gen_icon_meanings.py" --check -- \
    'client domain modules (Android)' "$ROOT/scripts/app" python3 -B ../test/test_client_domain_modules.py AndroidDomain
  # The module guard's rules (build-logic ModuleGuard); the guard itself, :app:moduleGuard, runs with the lane's tasks.
  cd "$ROOT/android"
  run_check 'module guard tests' bash ./gradlew --no-daemon --no-watch-fs --console=plain --max-workers="$WORKERS" \
    ${GRADLE_JVM_OVERRIDES[@]+"${GRADLE_JVM_OVERRIDES[@]}"} \
    -p build-logic :convention:test
fi

# The commit About shows: an explicit value, else the runner's public GITHUB_SHA, else unknown. Never read from git here.
BUILD_COMMIT=${PERSONA_BUILD_COMMIT:-${GITHUB_SHA:-unknown}}

cd "$ROOT/android"
# Unqualified lint still covers every module; full preserves the original selectors.
# persona.releaseUnitTests adds the release unit tests (app, core:data) that a local test leaves out, so each
# module's test still runs every variant here.
# --continue collects independent failures, never turns them into success.
# Do not stop shared daemons, update baselines, exclude tests or depend on local.properties.
if [[ ${#TASKS[@]} -gt 0 ]]; then
  printf 'Android CI: lane %s; tasks: %s\n' "$LANE" "${TASKS[*]}"
  run_check "Gradle $LANE" bash ./gradlew \
    --no-daemon --no-watch-fs --console=plain --stacktrace --continue \
    --max-workers="$WORKERS" \
    ${GRADLE_JVM_OVERRIDES[@]+"${GRADLE_JVM_OVERRIDES[@]}"} \
    -PpersonaApplicationId=com.example.persona \
    -PpersonaGoogleOAuthScheme=persona.oauth.unset \
    -PpersonaRepoRoot="$ROOT" \
    -PpersonaBuildCommit="$BUILD_COMMIT" \
    ${RELEASE_UNIT_TESTS[@]+"${RELEASE_UNIT_TESTS[@]}"} \
    ${PROFILE[@]+"${PROFILE[@]}"} "${TASKS[@]}"
else
  printf 'Android CI: no modules in lane %s; no Gradle default tasks invoked\n' "$LANE"
fi

# Persona Core alone (docs/android/android.md "Modules"): the app with an empty module list must still pass its unit
# tests and lint. Its own Gradle run, since -Ppersona.modules changes the app's dependencies and BuildConfig.
CORE_ALONE_TASKS=()
if [[ $LANE == full ]]; then
  CORE_ALONE_TASKS=(:app:testDebugUnitTest :app:lintDebug)
elif [[ $LANE == "$CORE_ALONE_TEST_LANE" ]]; then
  CORE_ALONE_TASKS=(:app:testDebugUnitTest)
elif [[ $LANE == "$CORE_ALONE_LINT_LANE" ]]; then
  CORE_ALONE_TASKS=(:app:lintDebug)
fi
if [[ ${#CORE_ALONE_TASKS[@]} -gt 0 ]]; then
  run_check 'Persona Core alone (empty module list)' bash ./gradlew \
    --no-daemon --no-watch-fs --console=plain --stacktrace --continue \
    --max-workers="$WORKERS" \
    ${GRADLE_JVM_OVERRIDES[@]+"${GRADLE_JVM_OVERRIDES[@]}"} \
    -PpersonaApplicationId=com.example.persona \
    -PpersonaGoogleOAuthScheme=persona.oauth.unset \
    -PpersonaRepoRoot="$ROOT" \
    -PpersonaBuildCommit="$BUILD_COMMIT" \
    -Ppersona.modules= \
    ${PROFILE[@]+"${PROFILE[@]}"} "${CORE_ALONE_TASKS[@]}"
fi

# Real hub integration (#16786): the default app build pairs and reads the live hello on both editions. Its own
# temporary homes, loopback ports and uniquely named disposable Postgres containers; no existing hub is read.
if [[ $LANE == full ]]; then
  run_check 'Android client on core-only and full hubs' python3 -B "$ROOT/scripts/ci/android-core-only-hub.py" \
    --android-dir "$ROOT/android" --edition both --evidence "$ROOT/android/build/reports/core-only-hub/evidence.json"
elif [[ $LANE == "$HUB_CORE_ONLY_LANE" ]]; then
  run_check 'Android client on core-only hub' python3 -B "$ROOT/scripts/ci/android-core-only-hub.py" \
    --android-dir "$ROOT/android" --edition core-only --evidence "$ROOT/android/build/reports/core-only-hub/evidence-core-only.json"
elif [[ $LANE == "$HUB_FULL_LANE" ]]; then
  run_check 'Android client on full hub' python3 -B "$ROOT/scripts/ci/android-core-only-hub.py" \
    --android-dir "$ROOT/android" --edition full --evidence "$ROOT/android/build/reports/core-only-hub/evidence-full.json"
fi

if [[ ${#FAILED[@]} -ne 0 ]]; then
  fail "${FAILED[*]}"
fi
printf '\nAndroid CI: PASSED (lane %s)\n' "$LANE"
