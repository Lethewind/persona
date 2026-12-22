#!/bin/bash
# Run the prebuilt debug HAPs on one otherwise idle DevEco emulator.
# MOCK_ENV='MOCK_TASKS=1 MOCK_PLAN_UNVERIFIED=1' AA_TEST_ARGS='-s mockHubSuite planOwnerConfirm -s mockPlanMode confirmable' ./run_mock_hub_ui_test.sh
# Add PULL_SHOTS_DIR=<new directory> to save the screenshots reported by the selected suite.
set -euo pipefail
umask 077
export LC_ALL=C

fail() { printf '%s\n' "$1" >&2; exit 1; }
for arg in "$@"; do
  case "$arg" in
    MOCK_HUB_PORT=*|HDC_PORT=*|DEVICE_NAME=*|MOCK_ENV=*|AA_TEST_ARGS=*|HAP_ROOT=*|PULL_SHOTS_DIR=*|BOOT_TIMEOUT_SECONDS=*) export "$arg" ;;
    *) fail 'Expected a MOCK_HUB_PORT, HDC_PORT, DEVICE_NAME, MOCK_ENV, AA_TEST_ARGS, HAP_ROOT, PULL_SHOTS_DIR or BOOT_TIMEOUT_SECONDS assignment' ;;
  esac
done

ROOT=$(cd "$(dirname "$0")/../.." && pwd)
MOCK_HUB_PORT=${MOCK_HUB_PORT:-18088}
DEVICE_NAME=${DEVICE_NAME:-Mate 90 Pro}
MOCK_ENV=${MOCK_ENV:-MOCK_TASKS=1}
AA_TEST_ARGS=${AA_TEST_ARGS:--s mockHubSmoke 1}
HAP_ROOT=${HAP_ROOT:-$ROOT/harmony/entry/build/default/outputs}
BOOT_TIMEOUT_SECONDS=${BOOT_TIMEOUT_SECONDS:-180}
APP_HAP="$HAP_ROOT/default/entry-default-unsigned.hap"
TEST_HAP="$HAP_ROOT/ohosTest/entry-ohosTest-unsigned.hap"
DEVECO=${DEVECO_HOME:-/Applications/DevEco-Studio.app/Contents}
PATH="$PATH:$DEVECO/sdk/default/openharmony/toolchains"
EMULATOR=${EMULATOR:-$DEVECO/tools/emulator/Emulator}
INSTANCE_PATH=${INSTANCE_PATH:-$HOME/.Huawei/Emulator/deployed}
BUNDLE=com.example.persona.harmony
BASE_URL="http://127.0.0.1:$MOCK_HUB_PORT"

[[ $MOCK_HUB_PORT =~ ^[1-9][0-9]{0,4}$ && $MOCK_HUB_PORT -le 65535 ]] || fail 'Invalid mock Hub port'
[[ $BOOT_TIMEOUT_SECONDS =~ ^[1-9][0-9]{1,2}$ && $BOOT_TIMEOUT_SECONDS -ge 60 && $BOOT_TIMEOUT_SECONDS -le 600 ]] || fail 'BOOT_TIMEOUT_SECONDS must be in 60..600'
[[ -f $APP_HAP && -f $TEST_HAP ]] || fail 'Build both default and ohosTest debug HAPs first'
[[ -x $EMULATOR ]] || fail 'Set EMULATOR to the DevEco Emulator executable'
# Use the device's configured system image, which can be outside the SDK installation.
if [[ -z ${IMAGE_ROOT:-} ]]; then
  IMAGE_ROOT=$(python3 -I - "$INSTANCE_PATH/$DEVICE_NAME/hardware-qemu.ini" <<'PY'
import sys
from pathlib import Path
for line in Path(sys.argv[1]).read_text().splitlines():
    key, _, value = line.partition('=')
    if key.strip() == 'disk.systemPartition.initPath' and '/system-image/' in value:
        print(value.strip().split('/system-image/')[0])
        break
PY
  )
fi
[[ -d $IMAGE_ROOT ]] || fail 'Set IMAGE_ROOT to the emulator image directory'
read -r -a mock_flags <<< "$MOCK_ENV"
for flag in "${mock_flags[@]}"; do
  [[ $flag =~ ^MOCK_[A-Z0-9_]+= ]] || fail 'MOCK_ENV expects space-separated MOCK_ assignments'
done

targets() { hdc list targets | tr -d '\r'; }
cache="$HOME/.cache/codex-verify/harmony-mock-hub"
mkdir -p "$cache"
lock_dir="$cache/harness.lock"
lock_owned=false
if ! mkdir "$lock_dir" 2>/dev/null; then
  fail 'Refusing to run: another mock hub harness holds the emulator lock'
fi
lock_owned=true
run=$(mktemp -d "$cache/run.XXXXXX")
mock_pid=''
emulator_pid=''
emulator_owned=false
TARGET=''
rport_set=false
remote="/data/local/tmp/persona-$$.hap"
cleanup() {
  local status=$?
  trap - EXIT
  set +e
  if $rport_set; then
    local removal
    removal=$(hdc -t "$TARGET" fport rm "tcp:$MOCK_HUB_PORT" "tcp:$MOCK_HUB_PORT") || status=1
    if [[ $removal == *'[Fail]'* ]]; then
      printf 'fport rm failed: %s\n' "$removal" >&2
      status=1
    fi
    hdc -t "$TARGET" shell rm -f "$remote" >/dev/null
  fi
  if [[ -n $mock_pid ]]; then
    kill "$mock_pid" 2>/dev/null
    wait "$mock_pid" 2>/dev/null
  fi
  if $emulator_owned; then
    "$EMULATOR" -stop "$DEVICE_NAME" >/dev/null 2>&1 || true
    local end=$((SECONDS + 30))
    while (( SECONDS < end )); do
      local still_listed=false
      if [[ $(targets) != '[Empty]' ]]; then still_listed=true; fi
      local still_alive=false
      if [[ -n $emulator_pid ]] && kill -0 "$emulator_pid" 2>/dev/null; then still_alive=true; fi
      if pgrep -f -- "$INSTANCE_PATH/$DEVICE_NAME" >/dev/null 2>&1; then still_alive=true; fi
      if ! $still_listed && ! $still_alive; then break; fi
      sleep 1
    done
    if [[ -n $emulator_pid ]] && kill -0 "$emulator_pid" 2>/dev/null; then
      kill -TERM "$emulator_pid" 2>/dev/null || true
      local term_end=$((SECONDS + 5))
      while (( SECONDS < term_end )) && kill -0 "$emulator_pid" 2>/dev/null; do sleep 1; done
      if kill -0 "$emulator_pid" 2>/dev/null; then
        kill -KILL "$emulator_pid" 2>/dev/null || true
        sleep 1
      fi
    fi
    if [[ -n $emulator_pid ]] && kill -0 "$emulator_pid" 2>/dev/null; then
      printf 'Emulator process %s did not exit during cleanup\n' "$emulator_pid" >&2
      status=1
    elif [[ -n $emulator_pid ]]; then
      wait "$emulator_pid" 2>/dev/null || true
    fi
    if [[ $(targets) == '[Empty]' ]]; then
      printf 'hdc list targets: [Empty]\n'
    else
      printf 'Emulator cleanup did not return hdc to [Empty]\n' >&2
      status=1
    fi
  elif [[ -n $emulator_pid ]]; then
    if kill -0 "$emulator_pid" 2>/dev/null; then
      kill -TERM "$emulator_pid" 2>/dev/null || true
      local term_end=$((SECONDS + 5))
      while (( SECONDS < term_end )) && kill -0 "$emulator_pid" 2>/dev/null; do sleep 1; done
      if kill -0 "$emulator_pid" 2>/dev/null; then
        kill -KILL "$emulator_pid" 2>/dev/null || true
        sleep 1
      fi
    fi
    if ! kill -0 "$emulator_pid" 2>/dev/null; then
      wait "$emulator_pid" 2>/dev/null || true
    fi
  fi
  rm -f "$run/hub.log" "$run/before" "$run/after"
  rmdir "$run"
  if $lock_owned; then
    rmdir "$lock_dir" 2>/dev/null || true
  fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP

[[ $(targets) == '[Empty]' ]] || fail 'Refusing to run: expected hdc list targets to be [Empty]'
if pgrep -f -- "$INSTANCE_PATH/$DEVICE_NAME" >/dev/null 2>&1; then
  fail "Refusing to run: emulator instance '$DEVICE_NAME' is already running or starting"
fi
if [[ -z ${HDC_PORT:-} ]]; then
  HDC_PORT=$(python3 -I - <<'PY'
import socket, sys
for port in range(15555, 16556):
    s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    try:
        s.bind(('127.0.0.1', port))
    except OSError:
        continue
    finally:
        s.close()
    print(port)
    sys.exit(0)
sys.exit('No free loopback HDC port found in 15555..16555')
PY
  )
fi
[[ $HDC_PORT =~ ^[1-9][0-9]{4}$ && $HDC_PORT -ge 10000 && $HDC_PORT -le 16555 ]] || fail 'HDC_PORT must be in 10000..16555'
EXPECTED_TARGET="127.0.0.1:$HDC_PORT"

# The mock's public example credential enables its otherwise optional /api/ gate.
env -i PATH="$PATH" HOME="$HOME" PORT="$MOCK_HUB_PORT" MOCK_TASKS=1 MOCK_DEVICE_TOKEN=mock "${mock_flags[@]}" \
  python3 -IB "$ROOT/scripts/mock/mock_hub.py" >"$run/hub.log" 2>&1 &
mock_pid=$!
python3 -I - "$BASE_URL" "$run/hub.log" "$mock_pid" <<'PY'
import json, os, sys, time, urllib.request
from pathlib import Path
base, log, pid = sys.argv[1:]
opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
deadline = time.monotonic() + 20
while time.monotonic() < deadline:
    os.kill(int(pid), 0)
    if 'mock hub on ' + base.removeprefix('http://') in Path(log).read_text():
        try:
            with opener.open(base + '/mock/plan-starts', timeout=1) as response:
                if isinstance(json.load(response).get('requests'), list):
                    break
        except (OSError, ValueError):
            pass
    time.sleep(0.2)
else:
    sys.exit('Mock Hub did not become ready in 20s (requires MOCK_TASKS=1)')
PY

[[ $(targets) == '[Empty]' ]] || fail 'Another device connected before boot'
"$EMULATOR" -start "$DEVICE_NAME" -instancePath "$INSTANCE_PATH" -imageRoot "$IMAGE_ROOT" \
  -hdcPort "$HDC_PORT" -bootMode coldboot -noWindow >/dev/null 2>&1 &
emulator_pid=$!
end=$((SECONDS + BOOT_TIMEOUT_SECONDS))
while :; do
  (( SECONDS < end )) || fail 'Emulator boot timed out'
  if [[ -n $emulator_pid ]] && ! kill -0 "$emulator_pid" 2>/dev/null; then
    launch_rc=0
    wait "$emulator_pid" 2>/dev/null || launch_rc=$?
    emulator_pid=''
    if (( launch_rc != 0 )); then
      fail "Emulator launcher exited with status $launch_rc"
    fi
    if [[ $(targets) != *"$EXPECTED_TARGET"* ]]; then
      fail "Emulator exited before exposing owned target $EXPECTED_TARGET"
    fi
  fi
  candidate=$(targets)
  if printf '%s\n' "$candidate" | grep -Fx -- "$EXPECTED_TARGET" >/dev/null; then
    emulator_owned=true
    TARGET=$EXPECTED_TARGET
    boot=$(hdc -t "$TARGET" shell param get bootevent.boot.completed | tr -d '[:space:]' || true)
    if [[ $boot == true || $boot == 1 ]]; then break; fi
  fi
  sleep 1
done
sleep 6
# Keep the coldbooted emulator awake and dismiss the lock screen before launching UI abilities.
hdc -t "$TARGET" shell power-shell wakeup >/dev/null 2>&1 || true
hdc -t "$TARGET" shell power-shell setmode 602 >/dev/null 2>&1 || true
sleep 1
hdc -t "$TARGET" shell uinput -T -m 640 2400 640 600 300 >/dev/null 2>&1 || true
sleep 2
hdc -t "$TARGET" shell uinput -T -m 640 2400 640 600 300 >/dev/null 2>&1 || true
sleep 1

faults() {
  local listing
  listing=$(hdc -t "$TARGET" shell ls -1 /data/log/faultlog/faultlogger)
  case "$listing" in *'[Fail]'*|*'Permission denied'*|*'ls:'*) fail 'Cannot read faultlogger' ;; esac
  printf '%s\n' "$listing" | tr -d '\r' | sort -u
}
faults >"$run/before"
forward=$(hdc -t "$TARGET" rport "tcp:$MOCK_HUB_PORT" "tcp:$MOCK_HUB_PORT")
[[ $forward != *'[Fail]'* ]] || fail 'hdc rport failed'
rport_set=true
for hap in "$APP_HAP" "$TEST_HAP"; do
  hdc -t "$TARGET" file send "$hap" "$remote" >/dev/null
  installed=$(hdc -t "$TARGET" shell bm install -p "$remote" -r || true)
  if [[ $installed != *success* ]]; then
    sleep 3
    installed=$(hdc -t "$TARGET" shell bm install -p "$remote" -r || true)
  fi
  [[ $installed == *success* ]] || fail "bm install failed: $installed"
  hdc -t "$TARGET" shell rm -f "$remote" >/dev/null
done

# Only retry an interrupted run; never replace a completed failing report with a pass.
test_status=0
python3 -I - "$TARGET" "$BUNDLE" "$AA_TEST_ARGS" "$BASE_URL" <<'PY' || test_status=$?
import os, re, shlex, subprocess, sys
from pathlib import Path
target, bundle, args, url = sys.argv[1:]
shell = ['hdc', '-t', target, 'shell']
command = ['aa', 'test', '-b', bundle, '-m', 'entry_test', '-s', 'unittest', 'OpenHarmonyTestRunner',
           '-s', 'timeout', '90000', *shlex.split(args), '-s', 'mockHubUrl', url]
for attempt in range(2):
    if attempt:
        subprocess.run(shell + ['aa', 'force-stop', bundle], check=True, timeout=15, stdout=subprocess.DEVNULL)
    try:
        result = subprocess.run(shell + [shlex.join(command)], timeout=120, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    except subprocess.TimeoutExpired:
        continue
    reports = [line.strip() for line in result.stdout.splitlines() if line.strip().startswith('OHOS_REPORT_RESULT:')]
    if not reports:
        continue
    report = reports[0]
    if (result.returncode or len(reports) != 1 or not re.search(r'\bPass:\s*[1-9]\d*\b', report)
            or not re.search(r'\bFailure:\s*0\b', report) or not re.search(r'\bError:\s*0\b', report)
            or re.search(r'(?:Failure|Error):\s*[1-9]', report)):
        sys.exit('Hypium did not report a clean pass')
    print('OHOS_REPORT_RESULT:', ', '.join(re.findall(r'(?:Tests run|Failure|Error|Pass|Ignore):\s*\d+', report)))
    # Only forward the harness's sandbox filenames, never raw aa output or launch arguments.
    shots = sorted(set(re.findall(r'SHOT:files/([a-z0-9_]+\.png)\b', result.stdout)))
    dest = os.environ.get('PULL_SHOTS_DIR')
    if dest and not shots:
        sys.exit('No screenshots reported by the selected suite')
    for name in shots:
        print('SHOT:files/' + name)
        if dest:
            Path(dest).mkdir(parents=True, exist_ok=True)
            path = Path(dest).resolve() / name
            if path.exists() or path.is_symlink():
                sys.exit('Refusing to overwrite ' + name)
            for remote_shot in ('data/storage/el2/base/files/' + name,
                                'data/storage/el2/base/haps/entry_test/files/' + name,
                                'files/' + name):
                subprocess.run(['hdc', '-t', target, 'file', 'recv', '-b', bundle, remote_shot, str(path)],
                               check=False, timeout=20, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                if path.is_file() and path.stat().st_size > 0:
                    break
                path.unlink(missing_ok=True)
            if not path.is_file() or path.stat().st_size == 0:
                sys.exit('Failed to pull ' + name)
    break
else:
    sys.exit('aa test timed out or returned no Hypium report after two attempts')
PY
faults >"$run/after"
new_faults=$(comm -13 "$run/before" "$run/after")
if grep -iqF persona <<< "$new_faults"; then fail 'FAULTLOGGER_CLEAN=false'; fi
printf 'FAULTLOGGER_CLEAN=true\n'
exit "$test_status"
