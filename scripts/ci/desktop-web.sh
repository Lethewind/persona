#!/bin/bash
# Builds the web client's bundle (web/dist) for the desktop acceptance smoke.
#
# The desktop lane needs the bundle the hub would serve, not the web lane's verdict. Full 5-project TypeScript
# checking (including all web test projects) and the first-screen size budget belong to the web lane
# (scripts/ci/web.sh), which owns them. Building the PAKE Wasm module and Vite bundles directly keeps the desktop
# lane fast without duplicating ~3 minutes of serial web typechecking. When only the first-screen budget check fails
# after every bundle file is written, this script warns and lets the smoke run on that complete bundle; any other build
# failure fails as usual.
set -euo pipefail
source "$(dirname "$0")/common.sh"
if [[ "${CI_WEB_NODE_MODULES_READY:-}" == "1" ]] && [[ -d web/node_modules/.bin ]] && [[ -f web/node_modules/vite/bin/vite.js ]]; then
  printf 'desktop-web: reusing pre-installed web/node_modules\n'
else
  ci_run 'Web dependencies for the desktop smoke' 900 npm --prefix web ci --no-audit --no-fund
fi
log="$(mktemp)"
trap 'rm -f "${log:?}"' EXIT
set +e
ci_run 'Web client bundle for the desktop smoke' 1200 bash -c '
  set -euo pipefail
  cd web
  npm run prebuild
  npm exec -c "node scripts/heap.mjs vite build"
  npm exec -c "node scripts/build-subapps.mjs"
' 2>&1 | tee "$log"
code="${PIPESTATUS[0]}"
set -e
if [[ "$code" -eq 0 ]]; then
  printf 'desktop-web: PASS the web build passed\n'
  exit 0
fi
complete=1
for file in web/dist/index.html web/dist/sw.js web/dist/pake/client.wasm; do
  [[ -s "$file" ]] || complete=0
done
compgen -G 'web/dist/assets/main-*.js' >/dev/null || complete=0
if [[ "$complete" -eq 1 ]] && grep -q 'first screen is over its budget' "$log" && [[ "$(grep -c 'error during build' "$log")" -eq 1 ]]; then
  message="$(grep -o 'the [^:]* first screen is over its budget of [0-9]* B ([^;]*' "$log" | head -n 1 || true)"
  printf '::warning title=Web first-screen budget::%s). The desktop smoke runs on this complete bundle; the web lane owns the budget.\n' "${message:-the first screen is over its budget (see the log}"
  printf 'desktop-web: PASS with a warning: the bundle is complete, only the web first-screen budget check failed\n'
  exit 0
fi
printf 'desktop-web: FAIL the web build failed (exit %s) and left no usable bundle\n' "$code" >&2
exit 1
