#!/bin/bash
set -euo pipefail
# Most checks are quiet pipes: name the one that failed, or the log ends with only an exit code.
trap 'status=$?; printf "FAIL image smoke line %s (exit %s): %s\n" "$LINENO" "$status" "$BASH_COMMAND" >&2' ERR
# A check's grep reads all of its input: grep -q stops at the first match, and the writer (docker compose exec, curl)
# then fails on the closed pipe, which pipefail reports as the check failing (`hub pair` writes a QR code after its link).
holds() { grep "$@" >/dev/null; }
cd "${CI_IMAGE_FIXTURE:?}"
smoke_url="http://127.0.0.1:${CI_IMAGE_PORT:?}"
docker run --rm persona-hub:ci version | grep -Fx "${CI_IMAGE_VERSION:?}"
healthy() {
  for attempt in $(seq 1 60); do
    if curl --max-time 3 -fsS "$smoke_url/api/v1/health"; then return 0; fi
    sleep 2
  done
  printf 'TIMEOUT hub health endpoint\n' >&2
  return 1
}
# The container's programs (docs/operations/docker.md "Programs"): the edge, the active hub slot, and the built-in manager.
runs_in() {
  local svc="$1" pattern="$2"
  for attempt in $(seq 1 30); do
    if docker compose exec -T "$svc" ps -o args | holds -Ex "$pattern"; then
      return 0
    fi
    sleep 2
  done
  printf 'TIMEOUT no process %s in %s\n' "$pattern" "$svc" >&2
  docker compose exec -T "$svc" ps -o args >&2
  return 1
}
docker compose up -d
healthy
printf 'Checking resident edge, hub-blue slot, and built-in manager processes\n'
docker compose exec -T edge personad hub switch --status | holds 'slot blue serving '
# The image launches personad through the /opt/persona/personad symlink created in
# the Dockerfile, so ps shows that argv[0]; accept the direct nodes binary path too
# (the blue-green topology from #22788).
PERSONAD_PROC='(/opt/persona/personad|/opt/persona/nodes/personad-linux-[a-z0-9]+)'
runs_in edge "$PERSONAD_PROC hub edge --external-slots"
runs_in hub-blue "$PERSONAD_PROC hub slot --register --slot blue"
runs_in manager '/opt/persona/nodes/persona-manager assistant'
# Drain producer output under pipefail: an early grep exit can make Docker exec
# return 255 even when the expected pairing link was present.
# In the blue-green topology the resident edge owns the published ports and the
# pairing address; `hub pair` inside a slot cannot reach the slot's own listener
# the way the pre-#22788 single-container image did, so run it against edge.
printf 'Checking pairing and tailcat key\n'
docker compose exec -T edge personad hub pair | holds 'persona://pair?'
docker compose exec -T hub-blue personad hub tailcat-key | holds '^nodekey:'
curl --max-time 10 -fsS "$smoke_url/" | holds -i '<html'
# Password login must ship WASM bytes and their licenses, not the SPA's HTML fallback.
curl --max-time 10 -fsS "$smoke_url/pake/client.wasm" -o password-client.wasm
python3 -c 'from pathlib import Path; assert Path("password-client.wasm").read_bytes()[:4] == b"\x00asm"'
curl --max-time 10 -fsS "$smoke_url/pake/THIRD_PARTY_NOTICES.txt" | holds 'github.com/bytemare/opaque'
curl --max-time 10 -fsSk "https://127.0.0.1:${CI_IMAGE_TLS_PORT:?}/api/v1/health" >/dev/null
docker compose exec -T --user 0 hub-blue test -s /home/persona/.persona/docker/db-password
docker compose exec -T --user 0 hub-blue grep -q '"first_setup": "code"' /home/persona/.persona/hub.json
# The default LAN scope and first_setup=code are independent choices. This
# fixture explicitly selects loopback to test isolation through the mapped port.
docker compose exec -T edge wget -qO- http://127.0.0.1:18660/admin > admin-local.html
holds 'admin/assets/' < admin-local.html
docker compose exec -T edge wget -qO- http://127.0.0.1:18660/api/v1/admin/state | holds '"password_set":false'
curl --max-time 10 -fsS "$smoke_url/" > client.html
curl --max-time 10 -fsS "$smoke_url/admin" > admin-mapped.html
# Out-of-scope admin pages intentionally return the ordinary web client. Both
# pages contain the product name, so that string cannot identify admin exposure.
if cmp -s admin-local.html client.html; then
  printf 'FAIL local admin page is indistinguishable from the client fixture\n' >&2
  exit 1
fi
if holds 'admin/assets/' < admin-mapped.html; then
  printf 'FAIL admin UI exposed through mapped port\n' >&2
  exit 1
fi
cmp client.html admin-mapped.html
admin_code=$(curl --max-time 10 -sS -o admin-state.json -w '%{http_code}' "$smoke_url/api/v1/admin/state")
app_code=$(curl --max-time 10 -sS -o app-state.json -w '%{http_code}' "$smoke_url/api/v1/machines")
[ "$admin_code" = 401 ] && [ "$app_code" = 401 ]
cmp admin-state.json app-state.json
rm admin-local.html client.html admin-mapped.html admin-state.json app-state.json password-client.wasm
if docker info --format '{{json .SecurityOptions}}' | holds 'name=rootless'; then
  mapped_uid="$(docker run --rm --entrypoint awk persona-hub:ci -v uid="$(id -u)" '$1 <= uid && uid < $1 + $3 { print $2 + uid - $1 }' /proc/self/uid_map)"
  [ -n "$mapped_uid" ] && [ "$(stat -c %u data)" = "$mapped_uid" ]
else
  [ "$(stat -c %u data/hub.json)" = "$(id -u)" ]
fi
[ "$(docker compose exec -T --user 0 hub-blue stat -c %u /home/persona/.persona/hub.json)" = "$(id -u)" ]
[ "$(docker compose exec -T --user 0 hub-blue stat -c %a /home/persona/.persona/hub.json)" = 600 ]
if [ -x ./switch.sh ]; then
  printf 'Checking blue-green cutover via switch.sh (blue -> green)\n'
  # #37044: after #36549 the hold path rejects an empty roster until the carrier
  # has reported its machines (verifyIdleRoster -> device_roster_unavailable). On
  # a cold Compose fixture the built-in manager can still be connecting when the
  # cutover runs, so the gate is closed for a fraction of a second. switch.sh
  # already rolls the standby back on a failed hold, making the retry safe; only
  # this exact cold-start refusal is retried, every other cutover error fails at
  # once. The production idle guard itself is intentionally not weakened.
  cutover_output=""
  cutover_ok=0
  for cutover_attempt in $(seq 1 30); do
    if cutover_output="$(./switch.sh --compose-file ./compose.yaml persona-hub:ci 2>&1)"; then
      printf '%s\n' "$cutover_output"
      cutover_ok=1
      break
    fi
    printf '%s\n' "$cutover_output"
    if ! printf '%s' "$cutover_output" | grep -q 'device_roster_unavailable'; then
      printf 'FAIL blue-green cutover with a non-roster error (attempt %s)\n' "$cutover_attempt" >&2
      exit 1
    fi
    printf 'cutover reached the cold-start roster gate before the first device report; retrying in 2s (attempt %s)\n' "$cutover_attempt"
    sleep 2
  done
  [ "$cutover_ok" = 1 ] || { printf 'TIMEOUT waiting for the cold-start roster gate to open\n' >&2; exit 1; }
  healthy
  docker compose exec -T edge personad hub switch --status | holds 'slot green serving '
fi
printf 'Checking PERSONA_SPLIT_PROGRAMS=0 runs built-in manager on personad\n'
PERSONA_SPLIT_PROGRAMS=0 docker compose up -d --no-deps manager
healthy
runs_in manager "$PERSONAD_PROC assistant"
printf 'PASS hub image: edge blue-green cutover, health, TLS, pairing, web, admin isolation, file ownership and its programs\n'
