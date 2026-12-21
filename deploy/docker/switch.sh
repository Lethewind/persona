#!/usr/bin/env bash
# Blue-green hot switch for the Docker Hub Compose deployment (docs/operations/docker.md).
#
# Runs on the Docker host (no docker.sock is mounted inside any container) and performs the strict handover sequence:
#   1. Start the idle slot container (hub-green or hub-blue) and wait for standby self-check
#      (config, database compatibility, and expand-only SQL migration contract check).
#   2. Hold new connections on the resident edge container (`personad hub switch --hold`).
#   3. Send SIGTERM to the old slot container (`docker compose stop`) so it drains in-flight work and
#      releases the Postgres single-writer lease immediately (avoiding the 15 s lease TTL wait).
#   4. Release any residual edge handle and activate the standby slot (`personad hub switch --to <idle> --hub-only`).
#   5. Automatically unhold or restart the old slot if any step fails.
set -euo pipefail

usage() {
  cat <<'EOF'
usage: switch.sh [--image <ref>] [--compose-file <path>] [--standby-timeout <sec>] [--stop-timeout <sec>] [--with-manager | --manager-only] [--drain-timeout <sec>] [--manager-stop-timeout <sec>] [<image>]

Performs a zero-refusal blue-green hot cutover between hub-blue and hub-green behind the resident edge container.
  --image <ref>           Container image tag for the new slot (defaults to PERSONA_IMAGE from env/.env)
  --compose-file <path>   Path to compose.yaml (default: compose.yaml beside this script or in cwd)
  --standby-timeout <sec> Seconds to wait for standby self-check (default: 90)
  --stop-timeout <sec>    SIGTERM grace seconds when stopping the old slot (default: 15)
  --manager-only          Roll only the manager, leaving both hub slots untouched
  --drain-timeout <sec>   Wait for extension checkpoints (default: 30, 0 skips, maximum: 600)
  --manager-stop-timeout <sec>  Manager SIGTERM grace (default: 30)
  --with-manager          After hub cutover succeeds, gracefully roll the manager container to the same image
EOF
}

COMPOSE_FILE=""
NEW_IMAGE=""
STANDBY_TIMEOUT=90
STOP_TIMEOUT=15
WITH_MANAGER=0
MANAGER_ONLY=0
DRAIN_TIMEOUT=30
MANAGER_STOP_TIMEOUT=30

while [ "$#" -gt 0 ]; do
  case "$1" in
    -h|--help)
      usage
      exit 0
      ;;
    --image)
      [ "$#" -ge 2 ] || { echo "switch.sh: --image requires a value" >&2; exit 2; }
      NEW_IMAGE="$2"
      shift 2
      ;;
    --compose-file|-f)
      [ "$#" -ge 2 ] || { echo "switch.sh: $1 requires a path" >&2; exit 2; }
      COMPOSE_FILE="$2"
      shift 2
      ;;
    --standby-timeout)
      [ "$#" -ge 2 ] || { echo "switch.sh: --standby-timeout requires seconds" >&2; exit 2; }
      STANDBY_TIMEOUT="$2"
      shift 2
      ;;
    --stop-timeout)
      [ "$#" -ge 2 ] || { echo "switch.sh: --stop-timeout requires seconds" >&2; exit 2; }
      STOP_TIMEOUT="$2"
      shift 2
      ;;
    --manager-only)
      MANAGER_ONLY=1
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
    --with-manager)
      WITH_MANAGER=1
      shift
      ;;
    --)
      shift
      break
      ;;
    -*)
      echo "switch.sh: unknown option $1" >&2
      usage >&2
      exit 2
      ;;
    *)
      if [ -z "$NEW_IMAGE" ]; then
        NEW_IMAGE="$1"
        shift
      else
        echo "switch.sh: unexpected argument $1" >&2
        exit 2
      fi
      ;;
  esac
done

if [ -z "$COMPOSE_FILE" ]; then
  if [ -f "./compose.yaml" ]; then
    COMPOSE_FILE="./compose.yaml"
  else
    COMPOSE_FILE="$(cd "$(dirname "$0")" && pwd)/compose.yaml"
  fi
fi

compose() {
  docker compose -f "$COMPOSE_FILE" "$@"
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

roll_manager() {
  local output rc
  if [ "$DRAIN_TIMEOUT" -gt 0 ]; then
    trap resume_manager EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM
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
          trap - EXIT
          echo "switch: warning: extension drain unavailable, continuing with graceful stop" >&2
          ;;
        *'HTTP 401'*|*'HTTP 403'*)
          trap - EXIT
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
  if [ -n "$NEW_IMAGE" ]; then
    PERSONA_IMAGE="$NEW_IMAGE" compose up -d --no-deps --force-recreate manager
  else
    compose up -d --no-deps --force-recreate manager
  fi
  trap - EXIT INT TERM
}

if [ "$MANAGER_ONLY" -eq 1 ]; then
  [ "$WITH_MANAGER" -eq 0 ] || { echo "switch: conflicting manager options" >&2; exit 2; }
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
fi
