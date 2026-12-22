#!/usr/bin/env bash
# Blue-green hot switch and serialized maintenance entrypoint for the Docker Hub Compose deployment
# (docs/operations/docker.md).
#
# Runs on the Docker host (no docker.sock is mounted inside any container), acquires a per-deployment
# maintenance lock so hub cutovers, manager reloads, and extension maintenance never collide, and performs
# the strict handover sequence:
#   1. Start the idle slot container (hub-green or hub-blue) and wait for standby self-check
#      (config, database compatibility, and expand-only SQL migration contract check).
#   2. Hold new connections on the resident edge container (`personad hub switch --hold`).
#   3. Send SIGTERM to the old slot container (`docker compose stop`) so it drains in-flight work and
#      releases the Postgres single-writer lease immediately (avoiding the 15 s lease TTL wait).
#   4. Release any residual edge handle and activate the standby slot (`personad hub switch --to <idle> --hub-only`).
#   5. Automatically unhold or restart the old slot if any step fails.
#   6. Optionally roll the manager container unconditionally (`--with-manager`) or only when its image
#      or Compose configuration changed (`--manager-if-changed`).
set -euo pipefail

usage() {
  cat <<'EOF'
usage: switch.sh [options] [<image>]
       switch.sh --run-locked [--compose-file <path>] [--lock-wait <sec>] [--lock-file <path>] [--lock-label <text>] -- <command> [args...]

Performs a serialized zero-refusal blue-green hot cutover between hub-blue and hub-green behind the resident edge container.
  --image <ref>                 Container image tag for the new hub slot (defaults to PERSONA_IMAGE from env/.env)
  --manager-image <ref>         Target image tag specifically for the manager service (sets PERSONA_MANAGER_IMAGE)
  --compose-file, -f <path>     Path to compose.yaml (default: compose.yaml beside this script or in cwd)
  --standby-timeout <sec>       Seconds to wait for standby self-check (default: 90)
  --stop-timeout <sec>          SIGTERM grace seconds when stopping the old slot (default: 15)
  --with-manager                After hub cutover succeeds, gracefully roll the manager container unconditionally
  --manager-if-changed          After hub cutover succeeds, roll the manager only if its image ID or Compose config changed
  --manager-only                Roll only the manager (drain + recreate), leaving both hub slots untouched
  --reload-manager              Alias for --manager-only
  --drain-timeout <sec>         Wait for extension checkpoints before stopping manager (default: 30, 0 skips, max: 600)
  --manager-stop-timeout <sec>  Manager SIGTERM grace seconds (default: 30)
  --lock-wait <sec>             Max seconds to wait for an active maintenance lock (default: 300, 0 fails fast, max: 3600)
  --lock-file <path>            Override the host maintenance lock directory path
  --lock-label <text>           Human-readable caller label stored in lock metadata while waiting/holding
  --run-locked -- <cmd...>      Run an arbitrary maintenance command under the same per-deployment lock
EOF
}

COMPOSE_FILE=""
NEW_IMAGE=""
MANAGER_IMAGE=""
STANDBY_TIMEOUT=90
STOP_TIMEOUT=15
WITH_MANAGER=0
MANAGER_IF_CHANGED=0
MANAGER_ONLY=0
RUN_LOCKED=0
DRAIN_TIMEOUT=30
MANAGER_STOP_TIMEOUT=30
LOCK_WAIT=300
LOCK_FILE_OPT=""
LOCK_LABEL=""
LOCKED_CMD=()

while [ "$#" -gt 0 ]; do
  case "$1" in
    -h|--help)
      usage
      exit 0
      ;;
    --image)
      if [ "$#" -lt 2 ] || [ -z "$2" ]; then echo "switch.sh: --image requires a value" >&2; exit 2; fi
      NEW_IMAGE="$2"
      shift 2
      ;;
    --manager-image)
      if [ "$#" -lt 2 ] || [ -z "$2" ]; then echo "switch.sh: --manager-image requires a value" >&2; exit 2; fi
      MANAGER_IMAGE="$2"
      shift 2
      ;;
    --compose-file|-f)
      if [ "$#" -lt 2 ] || [ -z "$2" ]; then echo "switch.sh: $1 requires a path" >&2; exit 2; fi
      COMPOSE_FILE="$2"
      shift 2
      ;;
    --standby-timeout|--stop-timeout)
      [[ ${2:-} =~ ^(0|[1-9][0-9]{0,8})$ ]] || { echo "switch.sh: $1 requires whole seconds" >&2; exit 2; }
      [ "$2" -gt 0 ] || { echo "switch.sh: $1 must be positive" >&2; exit 2; }
      if [ "$1" = --standby-timeout ]; then
        STANDBY_TIMEOUT="$2"
      else
        STOP_TIMEOUT="$2"
      fi
      shift 2
      ;;
    --manager-only|--reload-manager)
      MANAGER_ONLY=1
      shift
      ;;
    --manager-if-changed)
      MANAGER_IF_CHANGED=1
      shift
      ;;
    --with-manager)
      WITH_MANAGER=1
      shift
      ;;
    --run-locked)
      RUN_LOCKED=1
      shift
      ;;
    --drain-timeout|--manager-stop-timeout)
      [[ ${2:-} =~ ^(0|[1-9][0-9]{0,8})$ ]] || { echo "switch: $1 requires whole seconds" >&2; exit 2; }
      if [ "$1" = --drain-timeout ]; then
        [ "$2" -le 600 ] || { echo "switch: drain timeout exceeds 600 seconds" >&2; exit 2; }
        DRAIN_TIMEOUT="$2"
      else
        [ "$2" -gt 0 ] || { echo "switch: manager stop timeout must be positive" >&2; exit 2; }
        MANAGER_STOP_TIMEOUT="$2"
      fi
      shift 2
      ;;
    --lock-wait)
      [[ ${2:-} =~ ^(0|[1-9][0-9]{0,8})$ ]] || { echo "switch.sh: --lock-wait requires whole seconds" >&2; exit 2; }
      [ "$2" -le 3600 ] || { echo "switch.sh: --lock-wait exceeds 3600 seconds" >&2; exit 2; }
      LOCK_WAIT="$2"
      shift 2
      ;;
    --lock-file)
      if [ "$#" -lt 2 ] || [ -z "$2" ]; then echo "switch.sh: --lock-file requires a path" >&2; exit 2; fi
      LOCK_FILE_OPT="$2"
      shift 2
      ;;
    --lock-label)
      if [ "$#" -lt 2 ] || [ -z "$2" ]; then echo "switch.sh: --lock-label requires a value" >&2; exit 2; fi
      LOCK_LABEL="$2"
      shift 2
      ;;
    --)
      shift
      if [ "$RUN_LOCKED" -eq 1 ]; then
        LOCKED_CMD=("$@")
        set --
      fi
      break
      ;;
    -*)
      echo "switch.sh: unknown option $1" >&2
      usage >&2
      exit 2
      ;;
    *)
      if [ "$RUN_LOCKED" -eq 1 ]; then
        LOCKED_CMD=("$@")
        set --
        break
      elif [ -z "$NEW_IMAGE" ]; then
        NEW_IMAGE="$1"
        shift
      else
        echo "switch.sh: unexpected argument $1" >&2
        exit 2
      fi
      ;;
  esac
done

while [ "$#" -gt 0 ]; do
  if [ -z "$NEW_IMAGE" ]; then
    NEW_IMAGE="$1"
    shift
  else
    echo "switch.sh: unexpected argument $1" >&2
    exit 2
  fi
done

# Validate mutually exclusive modes before acquiring any lock or invoking Docker.
mode_count=$((WITH_MANAGER + MANAGER_IF_CHANGED + MANAGER_ONLY + RUN_LOCKED))
if [ "$mode_count" -gt 1 ]; then
  echo "switch: conflicting manager/lock mode options" >&2
  exit 2
fi
if [ "$RUN_LOCKED" -eq 1 ]; then
  if [ -n "$NEW_IMAGE" ] || [ -n "$MANAGER_IMAGE" ]; then
    echo "switch: --run-locked cannot be combined with image options" >&2
    exit 2
  fi
  if [ "${#LOCKED_CMD[@]}" -eq 0 ]; then
    echo "switch.sh: --run-locked requires a command to execute" >&2
    exit 2
  fi
fi
if [ -n "$MANAGER_IMAGE" ] && [ "$WITH_MANAGER" -eq 0 ] && [ "$MANAGER_IF_CHANGED" -eq 0 ] && [ "$MANAGER_ONLY" -eq 0 ]; then
  echo "switch: --manager-image requires --with-manager, --manager-if-changed, or --manager-only" >&2
  exit 2
fi

canonicalize_path() {
  local p="$1" dir base abs_dir
  if [ "$p" != "/" ]; then
    p="${p%/}"
  fi
  if command -v realpath >/dev/null 2>&1; then
    if realpath "$p" 2>/dev/null; then
      return 0
    fi
  fi
  if command -v readlink >/dev/null 2>&1; then
    if readlink -f "$p" 2>/dev/null; then
      return 0
    fi
  fi
  dir="$(dirname "$p")"
  base="$(basename "$p")"
  if [ -d "$dir" ]; then
    abs_dir="$(CDPATH="" cd -P -- "$dir" >/dev/null 2>&1 && pwd -P)"
    if [ -n "$abs_dir" ]; then
      printf '%s/%s\n' "${abs_dir%/}" "$base"
      return 0
    fi
  fi
  printf '%s\n' "$p"
}

canonicalize_lock_path() {
  local p="$1" dir base abs_dir
  if [ "$p" != "/" ]; then
    p="${p%/}"
  fi
  dir="$(dirname "$p")"
  base="$(basename "$p")"
  abs_dir="$(canonicalize_path "$dir")"
  printf '%s/%s\n' "${abs_dir%/}" "$base"
}

hash_string() {
  local input="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    printf '%s' "$input" | sha256sum | awk '{print substr($1, 1, 24)}'
  elif command -v shasum >/dev/null 2>&1; then
    printf '%s' "$input" | shasum -a 256 | awk '{print substr($1, 1, 24)}'
  elif command -v cksum >/dev/null 2>&1; then
    printf '%s' "$input" | cksum | awk '{print $1 "-" $2}'
  elif command -v md5sum >/dev/null 2>&1; then
    printf '%s' "$input" | md5sum | awk '{print substr($1, 1, 24)}'
  elif command -v md5 >/dev/null 2>&1; then
    printf '%s' "$input" | md5 -q 2>/dev/null | awk '{print substr($1, 1, 24)}'
  else
    printf '%s' "$input" | tr -c 'A-Za-z0-9._-' '_' | cut -c1-80
  fi
}

if [ -z "$COMPOSE_FILE" ]; then
  if [ -f "./compose.yaml" ]; then
    COMPOSE_FILE="./compose.yaml"
  else
    COMPOSE_FILE="$(CDPATH="" cd -P -- "$(dirname "$0")" >/dev/null 2>&1 && pwd -P)/compose.yaml"
  fi
fi

COMPOSE_ABS="$(canonicalize_path "$COMPOSE_FILE")"

if [ -n "$LOCK_FILE_OPT" ]; then
  LOCK_PATH="$(canonicalize_lock_path "$LOCK_FILE_OPT")"
elif [ -n "${PERSONA_MAINTENANCE_LOCK_FILE:-}" ]; then
  LOCK_PATH="$(canonicalize_lock_path "$PERSONA_MAINTENANCE_LOCK_FILE")"
else
  compose_hash="$(hash_string "$COMPOSE_ABS")"
  LOCK_PATH="$(canonicalize_lock_path "${PERSONA_MAINTENANCE_LOCK_DIR:-/tmp}/persona-switch-${compose_hash}.lock.d")"
fi
RECLAIM_LOCK_PATH="${LOCK_PATH}.reclaim.d"

if [ "$RUN_LOCKED" -eq 1 ]; then
  LOCK_OP="run-locked"
elif [ "$MANAGER_ONLY" -eq 1 ]; then
  LOCK_OP="manager-reload"
elif [ "$WITH_MANAGER" -eq 1 ]; then
  LOCK_OP="hub-switch+manager"
elif [ "$MANAGER_IF_CHANGED" -eq 1 ]; then
  LOCK_OP="hub-switch+manager-if-changed"
else
  LOCK_OP="hub-switch"
fi

LOCK_LABEL="$(printf '%s' "${LOCK_LABEL:-$LOCK_OP}" | tr '\r\n' '  ')"
STALE_LOCK_GRACE=10
if [[ ${PERSONA_SWITCH_STALE_LOCK_GRACE:-} =~ ^[1-9][0-9]{0,5}$ ]]; then
  STALE_LOCK_GRACE="$PERSONA_SWITCH_STALE_LOCK_GRACE"
fi

LOCK_HELD=0
LOCK_INHERITED=0
LOCK_META_WRITTEN=0
RECLAIM_HELD=0
RECLAIM_TAKEOVER_PATH=""
LOCK_TOKEN=""
RESUME_ARMED=0
CHILD_PID=""

current_hostname() {
  hostname 2>/dev/null || uname -n 2>/dev/null || printf 'unknown\n'
}

read_lock_meta_snapshot() {
  local file="$1"
  [ -f "$file" ] || return 0
  cat "$file" 2>/dev/null || true
}

lock_field_from_snapshot() {
  local snapshot="$1" want="$2" k v
  [ -n "$snapshot" ] || return 0
  while IFS='=' read -r k v || [ -n "$k" ]; do
    if [ "$k" = "$want" ]; then
      printf '%s\n' "$v"
      return 0
    fi
  done <<< "$snapshot"
}

pid_is_alive() {
  local pid="$1" err="" stat_line="" state=""
  [[ $pid =~ ^[1-9][0-9]*$ ]] || return 1
  if err="$(LC_ALL=C kill -0 "$pid" 2>&1)"; then
    if [ -r "/proc/$pid/stat" ]; then
      stat_line="$(cat "/proc/$pid/stat" 2>/dev/null || true)"
      state="${stat_line##*) }"
      state="${state%% *}"
      if [ "$state" = "Z" ]; then
        return 1
      fi
    fi
    return 0
  fi
  # kill -0 fails with EPERM when another user owns a live process (even under hidepid=2 / BusyBox).
  case "$err" in
    *"Operation not permitted"*|*"not permitted"*|*"Permission denied"*)
      return 0
      ;;
  esac
  if [ -d "/proc/$pid" ]; then
    return 0
  fi
  if ps -p "$pid" >/dev/null 2>&1; then
    return 0
  fi
  return 1
}

path_mtime() {
  stat -c %Y "$1" 2>/dev/null || stat -f %m "$1" 2>/dev/null || printf '0\n'
}

write_lock_meta() {
  local tmp="${LOCK_PATH}/meta.tmp.$$"
  local now_iso now_epoch host user_name
  now_iso="$(date -u '+%Y-%m-%dT%H:%M:%SZ' 2>/dev/null || date '+%Y-%m-%dT%H:%M:%S')"
  now_epoch="$(date +%s)"
  host="$(current_hostname)"
  user_name="$(id -un 2>/dev/null || printf 'unknown')"
  cat > "$tmp" <<EOF
pid=$$
host=${host}
user=${user_name}
op=${LOCK_OP}
label=${LOCK_LABEL}
compose=${COMPOSE_ABS}
started_at=${now_iso}
started_epoch=${now_epoch}
token=${LOCK_TOKEN}
EOF
  mv "$tmp" "${LOCK_PATH}/meta"
}

write_lock_child_pid() {
  local child_pid="$1" tmp
  if [ "$LOCK_HELD" -ne 1 ] || [ "$LOCK_INHERITED" -eq 1 ]; then
    return 0
  fi
  tmp="${LOCK_PATH}/child_pid.tmp.$$"
  if printf '%s\n' "$child_pid" > "$tmp" 2>/dev/null; then
    if ! mv "$tmp" "${LOCK_PATH}/child_pid" 2>/dev/null; then
      rm -f "$tmp" 2>/dev/null || true
    fi
  else
    rm -f "$tmp" 2>/dev/null || true
  fi
}

clear_lock_child_pid() {
  if [ "$LOCK_HELD" -ne 1 ] || [ "$LOCK_INHERITED" -eq 1 ]; then
    return 0
  fi
  rm -f "${LOCK_PATH}/child_pid" 2>/dev/null || true
}

lock_child_is_alive() {
  local child_pid_file="${LOCK_PATH}/child_pid"
  local cpid=""
  cpid="$(cat "$child_pid_file" 2>/dev/null || true)"
  cpid="${cpid%%$'\n'*}"
  [[ $cpid =~ ^[1-9][0-9]*$ ]] && pid_is_alive "$cpid"
}

release_reclaim_takeover() {
  if [ -n "$RECLAIM_TAKEOVER_PATH" ]; then
    rmdir "$RECLAIM_TAKEOVER_PATH" 2>/dev/null || true
    RECLAIM_TAKEOVER_PATH=""
  fi
}

release_reclaim_guard() {
  if [ "$RECLAIM_HELD" -eq 1 ]; then
    RECLAIM_HELD=0
    rmdir "$RECLAIM_LOCK_PATH" 2>/dev/null || true
  fi
  release_reclaim_takeover
}

try_acquire_reclaim_guard() {
  local now="$1" guard_mtime check_now bucket takeover_dir tk tk_mtime stale_tmp
  if mkdir "$RECLAIM_LOCK_PATH" 2>/dev/null; then
    RECLAIM_HELD=1
    return 0
  fi
  if [ ! -d "$RECLAIM_LOCK_PATH" ] || [ -L "$RECLAIM_LOCK_PATH" ]; then
    return 1
  fi
  guard_mtime="$(path_mtime "$RECLAIM_LOCK_PATH")"
  if [ "$guard_mtime" -le 0 ] || [ $((now - guard_mtime)) -lt "$STALE_LOCK_GRACE" ]; then
    return 1
  fi

  # Serialize stale .reclaim.d takeover via a time-bucketed latch so a slow waiter
  # can never move away a fresh .reclaim.d created by a concurrent winner.
  for tk in "${RECLAIM_LOCK_PATH}".takeover.*.d; do
    if [ ! -d "$tk" ] || [ -L "$tk" ]; then continue; fi
    tk_mtime="$(path_mtime "$tk")"
    if [ "$tk_mtime" -gt 0 ] && [ $((now - tk_mtime)) -ge "$STALE_LOCK_GRACE" ]; then
      rmdir "$tk" 2>/dev/null || true
    else
      return 1
    fi
  done

  bucket=$((now / STALE_LOCK_GRACE))
  takeover_dir="${RECLAIM_LOCK_PATH}.takeover.${bucket}.d"
  mkdir "$takeover_dir" 2>/dev/null || return 1
  RECLAIM_TAKEOVER_PATH="$takeover_dir"

  check_now="$(date +%s)"
  for tk in "${RECLAIM_LOCK_PATH}".takeover.*.d; do
    if [ ! -d "$tk" ] || [ -L "$tk" ] || [ "$tk" = "$takeover_dir" ]; then continue; fi
    tk_mtime="$(path_mtime "$tk")"
    if [ "$tk_mtime" -le 0 ] || [ $((check_now - tk_mtime)) -lt "$STALE_LOCK_GRACE" ]; then
      release_reclaim_takeover
      return 1
    fi
  done

  if [ -d "$RECLAIM_LOCK_PATH" ] && [ ! -L "$RECLAIM_LOCK_PATH" ]; then
    guard_mtime="$(path_mtime "$RECLAIM_LOCK_PATH")"
    if [ "$guard_mtime" -gt 0 ] && [ $((check_now - guard_mtime)) -ge "$STALE_LOCK_GRACE" ]; then
      stale_tmp="${RECLAIM_LOCK_PATH}.stale.$$.${RANDOM:-0}"
      if mv "$RECLAIM_LOCK_PATH" "$stale_tmp" 2>/dev/null; then
        rm -rf "$stale_tmp" 2>/dev/null || true
        if mkdir "$RECLAIM_LOCK_PATH" 2>/dev/null; then
          RECLAIM_HELD=1
          release_reclaim_takeover
          return 0
        fi
      fi
    fi
  elif [ ! -e "$RECLAIM_LOCK_PATH" ] && [ ! -L "$RECLAIM_LOCK_PATH" ]; then
    if mkdir "$RECLAIM_LOCK_PATH" 2>/dev/null; then
      RECLAIM_HELD=1
      release_reclaim_takeover
      return 0
    fi
  fi

  release_reclaim_takeover
  return 1
}

try_reclaim_dead_pid_lock() {
  local host="$1" now="$2"
  local meta_file="${LOCK_PATH}/meta"
  local snap1 snap2 pid1 host1 token1 token2 op1 label1 tombstone reclaimed=1

  try_acquire_reclaim_guard "$now" || return 1

  snap1="$(read_lock_meta_snapshot "$meta_file")"
  pid1="$(lock_field_from_snapshot "$snap1" pid)"
  host1="$(lock_field_from_snapshot "$snap1" host)"
  token1="$(lock_field_from_snapshot "$snap1" token)"
  op1="$(lock_field_from_snapshot "$snap1" op)"
  label1="$(lock_field_from_snapshot "$snap1" label)"

  if [ -n "$token1" ] && [ -n "$host1" ] && [ "$host1" = "$host" ] && \
     [[ $pid1 =~ ^[1-9][0-9]*$ ]] && ! pid_is_alive "$pid1" && ! lock_child_is_alive; then
    # Re-read token after confirming pid1 and any tracked --run-locked child are dead:
    # the reclaim guard serializes all reclaimers, preventing ABA deletion of a live lock.
    snap2="$(read_lock_meta_snapshot "$meta_file")"
    token2="$(lock_field_from_snapshot "$snap2" token)"
    if [ -n "$token2" ] && [ "$token2" = "$token1" ] && ! lock_child_is_alive; then
      tombstone="${LOCK_PATH}.stale.$$.${RANDOM:-0}"
      if mv "$LOCK_PATH" "$tombstone" 2>/dev/null; then
        echo "switch: reclaimed stale maintenance lock from dead pid=${pid1} op=${op1:-unknown} label=${label1:-unknown}" >&2
        rm -rf "$tombstone" 2>/dev/null || true
        reclaimed=0
      fi
    fi
  fi

  release_reclaim_guard
  return "$reclaimed"
}

try_reclaim_incomplete_lock() {
  local now="$1"
  local meta_file="${LOCK_PATH}/meta"
  local now_check dir_mtime tombstone reclaimed=1

  try_acquire_reclaim_guard "$now" || return 1

  if [ -d "$LOCK_PATH" ] && [ ! -f "$meta_file" ]; then
    now_check="$(date +%s)"
    dir_mtime="$(path_mtime "$LOCK_PATH")"
    if [ "$dir_mtime" -gt 0 ] && [ $((now_check - dir_mtime)) -ge "$STALE_LOCK_GRACE" ] && [ ! -f "$meta_file" ]; then
      tombstone="${LOCK_PATH}.stale.$$.${RANDOM:-0}"
      if mv "$LOCK_PATH" "$tombstone" 2>/dev/null; then
        echo "switch: reclaimed incomplete stale maintenance lock (${LOCK_PATH})" >&2
        rm -rf "$tombstone" 2>/dev/null || true
        reclaimed=0
      fi
    fi
  fi

  release_reclaim_guard
  return "$reclaimed"
}

release_maintenance_lock() {
  if [ "$LOCK_HELD" -ne 1 ] || [ "$LOCK_INHERITED" -eq 1 ]; then
    return 0
  fi
  LOCK_HELD=0
  if [ "$LOCK_META_WRITTEN" -eq 0 ]; then
    rm -f "${LOCK_PATH}/meta.tmp.$$" 2>/dev/null || true
    rmdir "$LOCK_PATH" 2>/dev/null || true
    return 0
  fi
  local meta_snapshot="" current_token="" rel_path=""
  meta_snapshot="$(read_lock_meta_snapshot "${LOCK_PATH}/meta")"
  current_token="$(lock_field_from_snapshot "$meta_snapshot" token)"
  if [ -n "$LOCK_TOKEN" ] && [ "$current_token" = "$LOCK_TOKEN" ]; then
    rel_path="${LOCK_PATH}.rel.$$.${RANDOM:-0}"
    if mv "$LOCK_PATH" "$rel_path" 2>/dev/null; then
      rm -rf "$rel_path" 2>/dev/null || true
    else
      meta_snapshot="$(read_lock_meta_snapshot "${LOCK_PATH}/meta")"
      current_token="$(lock_field_from_snapshot "$meta_snapshot" token)"
      if [ "$current_token" = "$LOCK_TOKEN" ]; then
        rm -rf "$LOCK_PATH" 2>/dev/null || true
      fi
    fi
  fi
}

compose() {
  docker compose -f "$COMPOSE_FILE" "$@"
}

compose_manager() {
  if [ -n "$MANAGER_IMAGE" ]; then
    if [ -n "$NEW_IMAGE" ]; then
      PERSONA_IMAGE="$NEW_IMAGE" PERSONA_MANAGER_IMAGE="$MANAGER_IMAGE" compose "$@"
    elif [ -z "${PERSONA_IMAGE:-}" ] && [ -z "${JARVIS_IMAGE:-}" ]; then
      PERSONA_IMAGE="$MANAGER_IMAGE" PERSONA_MANAGER_IMAGE="$MANAGER_IMAGE" compose "$@"
    else
      PERSONA_MANAGER_IMAGE="$MANAGER_IMAGE" compose "$@"
    fi
  elif [ -n "$NEW_IMAGE" ]; then
    PERSONA_IMAGE="$NEW_IMAGE" compose "$@"
  else
    compose "$@"
  fi
}

# Only edge owns the loopback listener. Its personad wrapper selects the shared state volume.
manager_drain() {
  local seconds="$1"
  shift
  timeout "$((seconds + 5))" docker compose -f "$COMPOSE_FILE" exec -T edge personad extension drain --timeout "${seconds}s" --manager assistant "$@"
}

resume_manager() {
  manager_drain 4 --resume || echo "switch: warning: could not resume extensions" >&2
}

cleanup_on_exit() {
  local rc=$?
  trap - EXIT
  trap '' INT TERM
  if [ "$RESUME_ARMED" -eq 1 ]; then
    RESUME_ARMED=0
    resume_manager || true
  fi
  release_reclaim_guard || true
  release_maintenance_lock || true
  exit "$rc"
}

handle_signal() {
  local sig="$1" code="$2"
  trap '' INT TERM
  if [ -n "$CHILD_PID" ]; then
    kill "-$sig" "$CHILD_PID" 2>/dev/null || true
    while true; do
      if wait "$CHILD_PID" 2>/dev/null; then
        break
      fi
      kill -0 "$CHILD_PID" 2>/dev/null || break
    done
    CHILD_PID=""
    clear_lock_child_pid
  fi
  exit "$code"
}

acquire_maintenance_lock() {
  local parent_dir host start_epoch deadline now last_log waited remaining
  local meta_file meta_snapshot held_path_canon
  local holder_pid holder_host holder_op holder_label holder_started holder_user holder_token holder_compose
  local dir_mtime

  host="$(current_hostname)"
  meta_file="${LOCK_PATH}/meta"

  # Support verified nested calls inside --run-locked without self-deadlocking,
  # strictly scoped to the same canonical lock path and Compose stack.
  if [ -n "${PERSONA_MAINTENANCE_LOCK_TOKEN:-}" ] && [ -n "${PERSONA_MAINTENANCE_LOCK_HELD_PATH:-}" ]; then
    held_path_canon="$(canonicalize_lock_path "$PERSONA_MAINTENANCE_LOCK_HELD_PATH")"
    if [ "$LOCK_PATH" = "$held_path_canon" ]; then
      meta_snapshot="$(read_lock_meta_snapshot "$meta_file")"
      holder_token="$(lock_field_from_snapshot "$meta_snapshot" token)"
      holder_pid="$(lock_field_from_snapshot "$meta_snapshot" pid)"
      holder_host="$(lock_field_from_snapshot "$meta_snapshot" host)"
      holder_compose="$(lock_field_from_snapshot "$meta_snapshot" compose)"
      if [ -n "$holder_token" ] && [ "$holder_token" = "$PERSONA_MAINTENANCE_LOCK_TOKEN" ] && \
         [ -n "$holder_host" ] && [ "$holder_host" = "$host" ] && \
         { [ -n "$LOCK_FILE_OPT" ] || [ "$holder_compose" = "$COMPOSE_ABS" ]; } && \
         pid_is_alive "$holder_pid"; then
        LOCK_HELD=1
        LOCK_INHERITED=1
        LOCK_TOKEN="$holder_token"
        return 0
      fi
    fi
  fi

  parent_dir="$(dirname "$LOCK_PATH")"
  if ! mkdir -p "$parent_dir" 2>/dev/null; then
    echo "switch: cannot create maintenance lock parent directory (${parent_dir})" >&2
    exit 1
  fi
  if [ ! -w "$parent_dir" ]; then
    echo "switch: maintenance lock parent directory is not writable (${parent_dir})" >&2
    exit 1
  fi
  if [ -L "$LOCK_PATH" ] || { [ -e "$LOCK_PATH" ] && [ ! -d "$LOCK_PATH" ]; }; then
    echo "switch: maintenance lock path exists and is not a directory (${LOCK_PATH})" >&2
    exit 1
  fi

  start_epoch="$(date +%s)"
  deadline=$((start_epoch + LOCK_WAIT))
  last_log=0
  waited=0

  while true; do
    if mkdir "$LOCK_PATH" 2>/dev/null; then
      LOCK_HELD=1
      LOCK_INHERITED=0
      LOCK_META_WRITTEN=0
      LOCK_TOKEN="$$-$(date +%s)-${RANDOM:-0}-${RANDOM:-0}"
      write_lock_meta
      LOCK_META_WRITTEN=1
      if [ "$waited" -eq 1 ]; then
        now="$(date +%s)"
        echo "switch: acquired maintenance lock (${LOCK_PATH}) after waiting $((now - start_epoch))s" >&2
      fi
      return 0
    fi

    if [ -L "$LOCK_PATH" ] || { [ -e "$LOCK_PATH" ] && [ ! -d "$LOCK_PATH" ]; }; then
      echo "switch: maintenance lock path exists and is not a directory (${LOCK_PATH})" >&2
      exit 1
    fi
    if [ ! -d "$LOCK_PATH" ] && [ ! -w "$parent_dir" ]; then
      echo "switch: maintenance lock parent directory is not writable (${parent_dir})" >&2
      exit 1
    fi
    if [ ! -e "$LOCK_PATH" ] && [ ! -L "$LOCK_PATH" ]; then
      continue
    fi

    now="$(date +%s)"
    holder_pid=""
    holder_host=""
    holder_op=""
    holder_label=""
    holder_started=""
    holder_user=""
    holder_token=""

    meta_snapshot="$(read_lock_meta_snapshot "$meta_file")"
    if [ -n "$meta_snapshot" ]; then
      holder_pid="$(lock_field_from_snapshot "$meta_snapshot" pid)"
      holder_host="$(lock_field_from_snapshot "$meta_snapshot" host)"
      holder_op="$(lock_field_from_snapshot "$meta_snapshot" op)"
      holder_label="$(lock_field_from_snapshot "$meta_snapshot" label)"
      holder_started="$(lock_field_from_snapshot "$meta_snapshot" started_at)"
      holder_user="$(lock_field_from_snapshot "$meta_snapshot" user)"
      holder_token="$(lock_field_from_snapshot "$meta_snapshot" token)"

      if [ -n "$holder_token" ] && [ -n "$holder_host" ] && [ "$holder_host" = "$host" ] && \
         [[ $holder_pid =~ ^[1-9][0-9]*$ ]] && ! pid_is_alive "$holder_pid" && ! lock_child_is_alive; then
        if try_reclaim_dead_pid_lock "$host" "$now"; then
          continue
        fi
      fi
    elif [ -d "$LOCK_PATH" ]; then
      dir_mtime="$(path_mtime "$LOCK_PATH")"
      if [ "$dir_mtime" -gt 0 ] && [ $((now - dir_mtime)) -ge "$STALE_LOCK_GRACE" ] && [ ! -f "$meta_file" ]; then
        if try_reclaim_incomplete_lock "$now"; then
          continue
        fi
      fi
    else
      continue
    fi

    remaining=$((deadline - now))
    if [ "$remaining" -le 0 ]; then
      echo "switch: timed out after ${LOCK_WAIT}s waiting for maintenance lock (${LOCK_PATH}) held by pid=${holder_pid:-unknown} user=${holder_user:-unknown} op=${holder_op:-unknown} label=${holder_label:-unknown} since=${holder_started:-unknown}" >&2
      exit 1
    fi

    waited=1
    if [ "$last_log" -eq 0 ] || [ $((now - last_log)) -ge 5 ]; then
      echo "switch: waiting for maintenance lock (${LOCK_PATH}) held by pid=${holder_pid:-unknown} op=${holder_op:-unknown} label=${holder_label:-unknown} since=${holder_started:-unknown} (${remaining}s remaining)" >&2
      last_log="$now"
    fi
    sleep 0.2 2>/dev/null || sleep 1
  done
}

extract_manager_image_from_yaml() {
  awk '
    /^services:/ { in_services=1; next }
    in_services && /^[^ ]/ { in_services=0 }
    in_services && /^  manager:/ { in_mgr=1; next }
    in_mgr && /^  [^ ]/ { in_mgr=0 }
    in_mgr && /^    image:/ {
      sub(/^    image:[[:space:]]*/, "")
      sub(/[[:space:]]*(#.*)?$/, "")
      gsub(/^["'\'']|["'\'']$/, "")
      sub(/[[:space:]]+$/, "")
      if (length($0) > 0) {
        print
        exit
      }
    }
  '
}

resolve_manager_target_image() {
  if [ -n "$MANAGER_IMAGE" ]; then
    printf '%s\n' "$MANAGER_IMAGE"
    return 0
  fi
  local cfg_out="" cfg_img=""
  if cfg_out="$(compose_manager config --no-path-resolution 2>/dev/null)" && [ -n "$cfg_out" ]; then
    cfg_img="$(printf '%s\n' "$cfg_out" | extract_manager_image_from_yaml || true)"
  fi
  if [ -z "$cfg_img" ]; then
    if cfg_out="$(compose_manager config 2>/dev/null)" && [ -n "$cfg_out" ]; then
      cfg_img="$(printf '%s\n' "$cfg_out" | extract_manager_image_from_yaml || true)"
    fi
  fi
  if [ -n "$cfg_img" ]; then
    printf '%s\n' "$cfg_img"
    return 0
  fi
  if [ -n "${PERSONA_MANAGER_IMAGE:-}" ]; then
    printf '%s\n' "$PERSONA_MANAGER_IMAGE"
  elif [ -n "$NEW_IMAGE" ]; then
    printf '%s\n' "$NEW_IMAGE"
  elif [ -n "${PERSONA_IMAGE:-}" ]; then
    printf '%s\n' "$PERSONA_IMAGE"
  elif [ -n "${JARVIS_IMAGE:-}" ]; then
    printf '%s\n' "$JARVIS_IMAGE"
  fi
}

# Returns 0 when manager must be rolled, 1 when running manager already matches target image ID and Compose config.
manager_needs_roll() {
  local cid running_image_id running_hash target_hash target_image_ref target_image_id

  cid="$(compose ps -q --status running manager 2>/dev/null | head -n 1 || true)"
  if [ -z "$cid" ]; then
    echo "switch: manager container is not running; manager roll required"
    return 0
  fi

  running_image_id="$(docker inspect --format '{{.Image}}' "$cid" 2>/dev/null | head -n 1 || true)"
  running_hash="$(docker inspect --format '{{index .Config.Labels "com.docker.compose.config-hash"}}' "$cid" 2>/dev/null | head -n 1 || true)"
  [ "$running_hash" != "<no value>" ] || running_hash=""

  target_hash="$(compose_manager config --hash manager 2>/dev/null | awk '$1 == "manager" { print $2; exit }' || true)"
  if [ -z "$target_hash" ]; then
    echo "switch: could not compute manager compose config hash; rolling manager safely"
    return 0
  fi
  if [ -z "$running_hash" ] || [ "$running_hash" != "$target_hash" ]; then
    echo "switch: manager compose configuration changed; manager roll required"
    return 0
  fi

  target_image_ref="$(resolve_manager_target_image)"
  if [ -z "$running_image_id" ] || [ -z "$target_image_ref" ]; then
    echo "switch: could not verify target or running manager image; rolling manager safely"
    return 0
  fi

  target_image_id="$(docker image inspect --format '{{.Id}}' "$target_image_ref" 2>/dev/null | head -n 1 || true)"
  if [ -z "$target_image_id" ]; then
    echo "switch: could not inspect target manager image '${target_image_ref}'; rolling manager safely"
    return 0
  fi

  if [ "$running_image_id" != "$target_image_id" ]; then
    echo "switch: manager image changed (${running_image_id} -> ${target_image_id}); manager roll required"
    return 0
  fi

  echo "switch: manager image (${running_image_id}) and configuration unchanged; skipping manager restart"
  return 1
}

roll_manager() {
  local output rc
  if [ "$DRAIN_TIMEOUT" -gt 0 ]; then
    RESUME_ARMED=1
    if output="$(manager_drain "$DRAIN_TIMEOUT" --json 2>&1)"; then
      echo "switch: extensions ready for manager restart"
    else
      rc=$?
      printf '%s\n' "$output" >&2
      # An interrupted request or partial result may have paused some workers.
      # Keep the resume trap armed unless the endpoint could not be reached.
      case "$rc:$output" in
        124:*|*'"all_safe":false'*|*'"timed_out":true'*)
          echo "switch: warning: incomplete drain, continuing with graceful stop" >&2
          ;;
        *'unknown extension command'*|*'unknown command'*|*'unknown option'*|*'404'*|*'503'*|\
        *'assistant_offline'*|*'hub_too_old'*|*'have this endpoint'*|*'connection refused'*)
          RESUME_ARMED=0
          echo "switch: warning: extension drain unavailable, continuing with graceful stop" >&2
          ;;
        *'HTTP 401'*|*'HTTP 403'*)
          RESUME_ARMED=0
          echo "switch: local owner authorization failed" >&2
          return 1
          ;;
        *)
          echo "switch: warning: drain failed (exit $rc), continuing with graceful stop" >&2
          ;;
      esac
    fi
  fi
  compose stop -t "$MANAGER_STOP_TIMEOUT" manager
  compose_manager up -d --no-deps --force-recreate manager
  RESUME_ARMED=0
}

trap cleanup_on_exit EXIT
trap 'handle_signal INT 130' INT
trap 'handle_signal TERM 143' TERM

acquire_maintenance_lock

if [ "$RUN_LOCKED" -eq 1 ]; then
  PERSONA_MAINTENANCE_LOCK_HELD_PATH="$LOCK_PATH" \
  PERSONA_MAINTENANCE_LOCK_TOKEN="$LOCK_TOKEN" \
    "${LOCKED_CMD[@]}" &
  CHILD_PID=$!
  write_lock_child_pid "$CHILD_PID"
  rc=0
  wait "$CHILD_PID" || rc=$?
  CHILD_PID=""
  clear_lock_child_pid
  exit "$rc"
fi

if [ "$MANAGER_ONLY" -eq 1 ]; then
  roll_manager
  exit 0
fi

compose_slot() {
  local slot="$1"
  shift
  if [ "$slot" = "green" ]; then
    compose --profile green "$@"
  else
    compose "$@"
  fi
}

edge_status() {
  compose exec -T edge personad hub switch --status
}

parse_active_slot() {
  printf '%s\n' "$1" | sed -n 's/.*slot \([a-z0-9_-]*\) serving .*/\1/p' | head -n 1
}

parse_standby_state() {
  local status_text="$1" target="$2"
  local line
  line="$(printf '%s\n' "$status_text" | sed -n 's/.*standby=\(.*\)/\1/p' | head -n 1)"
  case ",$line," in
    *",${target}=standby,"*) printf 'standby\n' ;;
    *",${target}=starting,"*) printf 'starting\n' ;;
    *",${target}=failed:"*)
      printf '%s\n' "$line" | sed -n "s/.*${target}=\(failed:[^,]*\).*/\1/p"
      ;;
    *) printf 'absent\n' ;;
  esac
}

echo "switch: inspecting resident edge status..."
STATUS_OUT="$(edge_status)"
if ! printf '%s\n' "$STATUS_OUT" | grep -q 'external_slots=true'; then
  echo "switch: edge is not running in external-slots mode:" >&2
  printf '%s\n' "$STATUS_OUT" >&2
  exit 1
fi

ACTIVE="$(parse_active_slot "$STATUS_OUT")"
case "$ACTIVE" in
  blue)  IDLE="green" ;;
  green) IDLE="blue" ;;
  *)
    echo "switch: could not determine active blue/green slot from edge status:" >&2
    printf '%s\n' "$STATUS_OUT" >&2
    exit 1
    ;;
esac

echo "switch: active slot is '$ACTIVE'; preparing standby slot '$IDLE'"

# 1. Start the idle slot container with the target image (if specified) without touching edge or active slot.
if [ -n "$NEW_IMAGE" ]; then
  if [ "$IDLE" = "green" ]; then
    PERSONA_GREEN_IMAGE="$NEW_IMAGE" compose_slot "$IDLE" up -d --no-deps --force-recreate "hub-${IDLE}"
  else
    PERSONA_BLUE_IMAGE="$NEW_IMAGE" compose_slot "$IDLE" up -d --no-deps --force-recreate "hub-${IDLE}"
  fi
else
  compose_slot "$IDLE" up -d --no-deps --force-recreate "hub-${IDLE}"
fi

# Wait for standby self-check (config + database compatibility + expand-only SQL contract DDL check).
echo "switch: waiting up to ${STANDBY_TIMEOUT}s for hub-${IDLE} standby self-check..."
deadline=$(( $(date +%s) + STANDBY_TIMEOUT ))
standby_ok=0
while [ "$(date +%s)" -le "$deadline" ]; do
  STATUS_OUT="$(edge_status)"
  state="$(parse_standby_state "$STATUS_OUT" "$IDLE")"
  case "$state" in
    standby)
      standby_ok=1
      break
      ;;
    failed:*)
      echo "switch: hub-${IDLE} failed standby self-check ($state); leaving hub-${ACTIVE} untouched" >&2
      compose_slot "$IDLE" stop -t 5 "hub-${IDLE}" >/dev/null 2>&1 || true
      exit 1
      ;;
  esac
  if [ -z "$(compose_slot "$IDLE" ps -q --status running "hub-${IDLE}" 2>/dev/null || true)" ]; then
    echo "switch: hub-${IDLE} exited before completing standby self-check; leaving hub-${ACTIVE} untouched" >&2
    compose_slot "$IDLE" logs --tail=40 "hub-${IDLE}" >&2 || true
    exit 1
  fi
  sleep 1
done

if [ "$standby_ok" -ne 1 ]; then
  echo "switch: timed out waiting for hub-${IDLE} standby self-check; leaving hub-${ACTIVE} untouched" >&2
  compose_slot "$IDLE" stop -t 5 "hub-${IDLE}" >/dev/null 2>&1 || true
  exit 1
fi
echo "switch: hub-${IDLE} passed standby self-check"

# 2. Hold new connections on edge before stopping the old slot.
echo "switch: holding new connections on edge..."
if ! compose exec -T edge personad hub switch --hold; then
  echo "switch: edge --hold failed; stopping standby hub-${IDLE} and leaving hub-${ACTIVE} active" >&2
  compose_slot "$IDLE" stop -t 5 "hub-${IDLE}" >/dev/null 2>&1 || true
  exit 1
fi

# 3. Send SIGTERM to the old slot so it drains in-flight work and releases the single-writer Postgres lease.
echo "switch: stopping hub-${ACTIVE} (SIGTERM, grace ${STOP_TIMEOUT}s) to release single-writer lease..."
if ! compose_slot "$ACTIVE" stop -t "$STOP_TIMEOUT" "hub-${ACTIVE}"; then
  echo "switch: failed to stop hub-${ACTIVE}; unholding edge and aborting cutover" >&2
  compose exec -T edge personad hub switch --unhold >/dev/null 2>&1 || true
  compose_slot "$IDLE" stop -t 5 "hub-${IDLE}" >/dev/null 2>&1 || true
  exit 1
fi

# 4. Release any residual handle and activate the standby slot.
echo "switch: activating standby slot '$IDLE'..."
if ! compose exec -T edge personad hub switch --to "$IDLE" --hub-only; then
  echo "switch: activation of '$IDLE' failed; rolling back to hub-${ACTIVE}" >&2
  compose_slot "$IDLE" stop -t 5 "hub-${IDLE}" >/dev/null 2>&1 || true
  # Step 3 only stopped hub-${ACTIVE} without removing it; `start` brings back that exact container
  # and image instead of recreating it from `.env` when it was previously launched with `--image`.
  compose_slot "$ACTIVE" start "hub-${ACTIVE}" || true
  rollback_deadline=$(( $(date +%s) + STANDBY_TIMEOUT ))
  while [ "$(date +%s)" -le "$rollback_deadline" ]; do
    if [ "$(parse_active_slot "$(edge_status 2>/dev/null || true)")" = "$ACTIVE" ]; then
      echo "switch: rolled back cleanly to hub-${ACTIVE}" >&2
      exit 1
    fi
    sleep 1
  done
  echo "switch: rollback to hub-${ACTIVE} did not report ready within ${STANDBY_TIMEOUT}s" >&2
  exit 1
fi

echo "switch: cutover complete"
edge_status

if [ "$WITH_MANAGER" -eq 1 ]; then
  roll_manager
elif [ "$MANAGER_IF_CHANGED" -eq 1 ]; then
  if manager_needs_roll; then
    roll_manager
  fi
fi
