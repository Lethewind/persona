#!/bin/bash
# Publish personad for anyone to install (docs/operations/release.md "Publishing personad"): build the four binaries with the web client
# inside (no skills in them: those live in each machine's ~/.persona/skills), and the connector persona-link for the
# same four, plus Windows amd64 and arm64 (the node service, docs/operations/link.md), check them for private values,
# write the release manifest latest.json
# (every file's sha256, docs/operations/hub-update.md "Public publishing"), then deploy the site/ worker with dl/ and install.sh added, at the
# config's publish.site_url. Every hub of the release channel updates itself to it. The worker also runs the push
# relay (/relay/*): it is deployed with it.
#
#   curl -fsSL <publish.site_url>/install.sh | sh
#
#   ./scripts/release/publish.sh            # build, check, deploy
#   NO_DEPLOY=1 ./scripts/release/publish.sh  # build and check only (build-publish/site)
#   SITE_ONLY=1 ./scripts/release/publish.sh  # the pages only: site/ as committed with the release already served
#
# Never deploy site/ with a plain `wrangler deploy`: it serves without dl/ and install.sh, and every hub's update
# check and the install script 404 (docs/lessons/server.md).
#
# The downloads (dl/*.gz) live in the R2 bucket DL_BUCKET, not in the site: a Workers static file is at most 25 MiB
# (#2541). A release goes to one of two slots, <slot>/<name>, the one not served now; the deploy then switches dl/SLOT
# (a static file, deployed with latest.json) to it. The slot left keeps the release before until the next one, so a
# download that started before the deploy finishes. Only the newest version is served there. Every release also goes
# to release/<version>/ (its node and connector builds and its manifest as manifest.json), kept: a hub's manager
# fetches those builds of the hub's own version from there (dl/<version>/…, docs/operations/node-update.md), a Docker
# image's version too (X.Y.Z, when the release is the tag vX.Y.Z). release.sh runs this after uploading to TestFlight.
set -euo pipefail
cd "$(dirname "$0")/../.."
_env=$(python3 scripts/persona_config.py env) || exit $?
eval "$_env"; unset _env
[ -n "$PERSONA_PUBLISH_URL" ] || { echo "publish.site_url is not set in the config (docs/operations/config.md)" >&2; exit 2; }
WRANGLER="${PERSONA_WRANGLER:-}"
SITE_LANGUAGE_CHECK="${PERSONA_SITE_LANGUAGE_CHECK:-$PWD/scripts/release/site_language_check.sh}"
SITE_LANGUAGE_FAILED=""
DL_BUCKET="${PERSONA_DL_BUCKET:-persona-dl}" # the r2_buckets binding DL in site/wrangler.jsonc
# wr <dir> <args…>: wrangler in <dir> (a copy of site/, for its account).
wr() { local dir="$1"; shift; (cd "$dir" && if [ -n "$WRANGLER" ]; then "$WRANGLER" "$@"; else npx wrangler "$@"; fi); }
# check_served <SHA256SUMS> <slot>: what the site serves now is that release: dl/SLOT, and every download's sha256.
check_served() {
  local sums="$1" slot="$2" dir name expected size got actual
  dir="$(dirname "$sums")"
  [ "$(curl -fsSL "$PERSONA_PUBLISH_URL/dl/SLOT" 2>/dev/null)" = "$slot" ] || { echo "served dl/SLOT is not $slot" >&2; return 1; }
  while read -r expected name; do
    size=""
    [ -f "$dir/$name" ] && size="$(wc -c <"$dir/$name" | tr -d ' ')"
    got="$(curl -fsSI "$PERSONA_PUBLISH_URL/dl/$name" | tr -d '\r' | awk 'tolower($1)=="content-length:"{print $2}')"
    [ -n "$got" ] || { echo "served dl/$name is missing" >&2; return 1; }
    [ -z "$size" ] || [ "$got" = "$size" ] || { echo "served dl/$name is $got bytes, not $size" >&2; return 1; }
    actual="$(served_sha256 "$PERSONA_PUBLISH_URL/dl/$name" "$got")" || { echo "served dl/$name could not be downloaded" >&2; return 1; }
    [ "$actual" = "$expected" ] || { echo "served dl/$name has sha256 $actual, not $expected" >&2; return 1; }
  done < "$sums"
}
# served_sha256 <url> <size>: hash the served bytes themselves, bounded by the HEAD's size and five minutes.
served_sha256() {
  curl -fsSL --max-time 300 --max-filesize "$2" "$1" | shasum -a 256 | awk '{print $1}'
}
# settled <what> <command…>: the command passes now, or within about two minutes. Right after a deploy the site can
# still serve the release before for a while (the entry and the edge cache; three releases on 2026-11-06, #5698).
settled() {
  local what="$1" try
  shift
  for try in $(seq 1 12); do
    "$@" 2>/dev/null && return 0
    [ "$try" -lt 12 ] && sleep 10
  done
  "$@" || { echo "$what still differs about two minutes after the deploy" >&2; return 1; }
}
served_is() { [ "$(curl -fsSL "$PERSONA_PUBLISH_URL/dl/$1" 2>/dev/null)" = "$(cat "$2")" ]; }
# node_archives <dir>: the node builds among the downloads (personad-<os>-<arch>.gz, persona-node-<os>-<arch>.gz), the
# connector's (persona-link-<os>-<arch>.gz, which a switch of an ssh computer to Persona Link sends it) and the
# helpers' (persona-iphone-bridge-<os>-<arch>.gz, persona-screen-<os>-<arch>[.exe].gz), the only ones fetched from
# dl/<version>/.
node_archives() {
  local gz
  for gz in "$1"/*.gz; do
    [[ "${gz##*/}" =~ ^(personad|persona-node|persona-link|persona-iphone-bridge|persona-screen)-(linux|darwin|windows)-(amd64|arm64)(\.exe)?\.gz$ ]] && printf '%s\n' "$gz"
  done
  return 0
}
# check_versioned <dir> <version>: dl/<version>/ serves that release: its exact manifest, and every node build's sha256.
check_versioned() {
  local dir="$1" v="$2" gz size got expected actual
  curl -fsSL "$PERSONA_PUBLISH_URL/dl/$v/manifest.json" | cmp -s - "$dir/latest.json" || { echo "served dl/$v/manifest.json differs" >&2; return 1; }
  while IFS= read -r gz; do
    size="$(wc -c <"$gz" | tr -d ' ')"
    got="$(curl -fsSI "$PERSONA_PUBLISH_URL/dl/$v/${gz##*/}" | tr -d '\r' | awk 'tolower($1)=="content-length:"{print $2}')"
    [ "$got" = "$size" ] || { echo "served dl/$v/${gz##*/} is ${got:-missing}, not $size bytes" >&2; return 1; }
    expected="$(shasum -a 256 "$gz" | awk '{print $1}')"
    actual="$(served_sha256 "$PERSONA_PUBLISH_URL/dl/$v/${gz##*/}" "$size")" || { echo "served dl/$v/${gz##*/} could not be downloaded" >&2; return 1; }
    [ "$actual" = "$expected" ] || { echo "served dl/$v/${gz##*/} has sha256 $actual, not $expected" >&2; return 1; }
  done < <(node_archives "$dir")
}
same_as_served() { curl -fsSL "$PERSONA_PUBLISH_URL/$1" | cmp -s - "$2"; }
# fetch_served_manifest <dest>: fetch dl/latest.json; only HTTP 404 means no release is served yet.
fetch_served_manifest() {
  local dest="$1" status
  status="$(curl -sSL --retry 5 --retry-delay 3 --max-time 60 "$PERSONA_PUBLISH_URL/dl/latest.json" -o "$dest" -w '%{http_code}')" \
    || { rm -f "$dest"; echo "could not fetch served dl/latest.json" >&2; return 1; }
  case "$status" in
    200)
      [ -s "$dest" ] || { rm -f "$dest"; echo "served dl/latest.json was empty (HTTP 200)" >&2; return 1; }
      return 0
      ;;
    404)
      : > "$dest"
      return 0
      ;;
    *)
      rm -f "$dest"
      echo "could not fetch served dl/latest.json (HTTP $status)" >&2
      return 1
      ;;
  esac
}
# select_next_slot: print the inactive R2 slot (a or b); only HTTP 404 initializes slot a.
select_next_slot() {
  (
    tmp="$(mktemp "${TMPDIR:-/tmp}/persona-slot.XXXXXX")"
    trap 'rm -f "$tmp"' EXIT
    status="$(curl -sSL --retry 5 --retry-delay 3 --max-time 60 "$PERSONA_PUBLISH_URL/dl/SLOT" -o "$tmp" -w '%{http_code}')" \
      || { echo "could not fetch served dl/SLOT" >&2; exit 1; }
    case "$status" in
      200)
        served_slot="$(tr -d '\r' < "$tmp")"
        case "$served_slot" in
          a) printf 'b\n' ;;
          b) printf 'a\n' ;;
          *) echo "unexpected served dl/SLOT: $served_slot" >&2; exit 1 ;;
        esac
        ;;
      404)
        printf 'a\n'
        ;;
      *)
        echo "could not fetch served dl/SLOT (HTTP $status)" >&2
        exit 1
        ;;
    esac
  )
}
# relay_ok: the push relay the site runs (/relay/*, docs/operations/push-relay.md) answers its health check with ok and
# apns both true. Its settings are secrets of the Worker, kept under the Worker's name: deployed under a new name, the
# site answers 503 "push relay not configured" and no phone gets a push (#1263, docs/operations/site.md).
relay_ok() {
  curl -fsS --max-time 10 "$PERSONA_PUBLISH_URL/relay/v1/health" 2>/dev/null | python3 -c '
import json, sys
health = json.load(sys.stdin)
sys.exit(0 if isinstance(health, dict) and health.get("ok") is True and health.get("apns") is True else 1)' 2>/dev/null
}
# deploy_site <dir>: deploy that copy of site/ (with dl/ and install.sh in it), the log in <dir>/../deploy.log. A push
# relay that worked before the deploy must still work after it; a site that runs none gets only a note. A language-check
# failure is loud but deferred: every normal post-deploy release check still runs before site_language_result fails.
deploy_site() {
  local dir="$1" log="$1/../deploy.log" relay_before=""
  relay_ok && relay_before=1
  # cf's OAuth token lasts about an hour and wrangler does not renew it; any cf call that finds it stale does (twice a
  # release failed here with "Authentication error" until `cf auth whoami` ran).
  command -v cf >/dev/null && cf auth whoami >/dev/null 2>&1 || true
  wr "$dir" deploy >"$log" 2>&1 \
    || { tail -20 "$log" >&2; echo "deploy failed; see $log (only run cf auth login for authentication errors)" >&2; exit 1; }
  if [ -z "$relay_before" ]; then
    echo "note: $PERSONA_PUBLISH_URL/relay/v1/health was not healthy before this deploy either (docs/operations/push-relay.md)" >&2
  else
    settled "the push relay's health check" relay_ok \
      || { echo "the push relay worked before this deploy and does not now: check the Worker's secrets (docs/operations/site.md)" >&2; exit 1; }
  fi
  if ! "$SITE_LANGUAGE_CHECK" "$PERSONA_PUBLISH_URL"; then
    SITE_LANGUAGE_FAILED=1
    printf '\n*** SITE LANGUAGE CHECK FAILED ***\nThe external entry may be caching one visitor\x27s language for everyone. Fix its cache as documented in docs/operations/site.md, "Current routing". Other release checks will still run.\n\n' >&2
  fi
  return 0
}
site_language_result() {
  [ -z "${SITE_LANGUAGE_FAILED:-}" ] && return 0
  echo "publish failed the site language check after completing the other release checks (docs/operations/site.md, \"Current routing\")" >&2
  return 1
}

# SITE_ONLY: no new build. The release served now (VERSION, SHA256SUMS, latest.json, SLOT and install.sh, plus
# core-VERSION, core-SHA256SUMS and core-latest.json when the site serves the core edition) is fetched back and
# deployed again next to site/ as committed; its downloads stay where they are, in the bucket's served slot.
if [ -n "${SITE_ONLY:-}" ]; then
  if [ -z "${NO_DEPLOY:-}" ] && [ -n "$(git status --porcelain -- site)" ]; then
    echo "site/ has changes not committed: commit them first" >&2; exit 1
  fi
  OUT=build-publish-site
  rm -rf "$OUT"
  mkdir -p "$OUT/dl"
  get() { curl -fsSL --retry 5 --retry-all-errors --retry-delay 3 --max-time 60 "$PERSONA_PUBLISH_URL/$1" -o "$2"; }
  for f in VERSION SHA256SUMS latest.json; do get "dl/$f" "$OUT/dl/$f"; done
  get install.sh "$OUT/install.sh"
  get dl/SLOT "$OUT/dl/SLOT" 2>/dev/null || { echo "the site serves no dl/SLOT (a release from before the bucket, #2541): run a full publish" >&2; exit 1; }
  SLOT="$(cat "$OUT/dl/SLOT")"
  case "$SLOT" in a|b) ;; *) echo "unexpected served dl/SLOT: $SLOT" >&2; exit 1 ;; esac
  while read -r _ name; do
    case "$name" in */*|""|.*) echo "unexpected name in the served SHA256SUMS: $name" >&2; exit 1 ;; esac
  done < "$OUT/dl/SHA256SUMS"
  HAS_CORE=""
  core_status="$(curl -sSL --retry 5 --retry-delay 3 --max-time 60 "$PERSONA_PUBLISH_URL/dl/core-latest.json" -o "$OUT/dl/core-latest.json" -w '%{http_code}')" \
    || { echo "could not check served dl/core-latest.json" >&2; exit 1; }
  case "$core_status" in
    200)
      HAS_CORE=1
      for f in core-VERSION core-SHA256SUMS; do get "dl/$f" "$OUT/dl/$f"; done
      while read -r _ name; do
        case "$name" in */*|""|.*) echo "unexpected name in the served core-SHA256SUMS: $name" >&2; exit 1 ;; esac
      done < "$OUT/dl/core-SHA256SUMS"
      ;;
    404)
      rm -f "$OUT/dl/core-latest.json"
      ;;
    *)
      echo "could not check served dl/core-latest.json (HTTP $core_status)" >&2
      exit 1
      ;;
  esac
  VERSION="$(cat "$OUT/dl/VERSION")"
  cp -R site "$OUT/site"
  cp -R "$OUT/dl" "$OUT/site/public/dl"
  cp "$OUT/install.sh" "$OUT/site/public/install.sh"
  python3 scripts/deploy/check_asset_sizes.py "$OUT/site/public"
  if [ -n "${NO_DEPLOY:-}" ]; then echo "site with personad $VERSION ready in $OUT/site (not deployed)."; exit 0; fi
  deploy_site "$OUT/site"
  for f in VERSION SHA256SUMS latest.json; do
    settled "served dl/$f" same_as_served "dl/$f" "$OUT/dl/$f" || exit 1
  done
  settled "served install.sh" same_as_served install.sh "$OUT/install.sh" || exit 1
  settled "the served downloads" check_served "$OUT/dl/SHA256SUMS" "$SLOT" || exit 1
  if [ -n "$HAS_CORE" ]; then
    for f in core-VERSION core-SHA256SUMS core-latest.json; do
      settled "served dl/$f" same_as_served "dl/$f" "$OUT/dl/$f" || exit 1
    done
    settled "the served core downloads" check_served "$OUT/dl/core-SHA256SUMS" "$SLOT" || exit 1
  fi
  site_language_result || exit 1
  echo "site deployed with personad $VERSION unchanged: $PERSONA_PUBLISH_URL"
  exit 0
fi

# The build number orders releases (UTC YYYYMMDDHHMM): hubs install only a larger one. A release-PR workflow pins it
# in its immutable plan so a retry verifies exactly the same downloads; ordinary builds keep the current UTC minute.
BUILD="${PERSONA_RELEASE_BUILD:-$(date -u +%Y%m%d%H%M)}"
[[ "$BUILD" =~ ^[0-9]{12}$ ]] || { echo "PERSONA_RELEASE_BUILD must be UTC YYYYMMDDHHMM" >&2; exit 2; }
# The nearest vX.Y.Z tag, a lightweight one too, as deploy.sh names its builds (#7201).
VERSION="${PERSONA_RELEASE_VERSION:-${VERSION:-$(git describe --tags --match 'v[0-9]*' --always --dirty 2>/dev/null || echo dev)-$BUILD}}"
# A bare semantic version is a public release even with NO_DEPLOY=1: the independent cli-web workflow builds and
# checks without deploying but still needs the verified plan for its bridge role, bilingual notes and policy
# evidence. Local/site builds carry a build or git suffix (v1.2.3-202612151001, v1.2.3-4-gabcdef0-123) and stay
# plan-free.
if [[ -n "${PERSONA_RELEASE_TAG:-}" || -n "${PERSONA_RELEASE_VERSION:-}" ||
      "$VERSION" =~ ^v?[0-9]+\.[0-9]+\.[0-9]+(-beta\.[0-9]+)?$ ]]; then
  : "${PERSONA_RELEASE_PLAN:?a public release needs its verified version plan}"
fi
COMMIT="$(git rev-parse HEAD)"
# A release is the committed code: latest.json says which commit and lists every one it contains, and a hub
# installs a release by itself only when its own commit is among them (docs/operations/hub-update.md "No regression"). Published with
# changes not committed, every hub running it would wait for a person from then on. The binaries say which commit
# they are (STAMP, "-dirty" only in a NO_DEPLOY build).
STAMP="$COMMIT"
if [ -n "$(git status --porcelain -- server web)" ]; then
  [ -n "${NO_DEPLOY:-}" ] || { echo "server/ or web/ has changes not committed: commit them first" >&2; exit 1; }
  STAMP="$COMMIT-dirty"
fi
# Policy gate for every build path: verify the append-only release-policy ledger, the committed current snapshot
# and deterministic directed-graph reachability before the expensive web/cross builds. Every semver release path
# additionally carries the verified plan checked above (bridge, notes and baseline).
(cd server && go run ./cmd/personad release policy-check)
OUT=build-publish
rm -rf "$OUT"
mkdir -p "$OUT/bin"

# The web client goes into the binary (server/internal/hub/webdist, embedded); the placeholder stays.
WEBDIST=server/internal/hub/webdist
# The same build's index of its script files (web/source-offsets.ts) goes into the manager alone, never into web/dist:
# it names the source file a long frame ran in (server/internal/telemetry/webindex, docs/web/web.md "Telemetry").
WEBINDEX=server/internal/telemetry/webindex/data/offsets.json
# And its scripts with their source maps, only for the Sentry-compatible backend (scripts/release/upload_sourcemaps.py),
# in a directory of their own that is removed on exit: never in web/dist or the binary.
WEBMAPS="$(mktemp -d)"
cleanup() { find "$WEBDIST" -mindepth 1 ! -name README.md -exec rm -rf {} + 2>/dev/null || true; }
trap 'cleanup; rm -f "$WEBINDEX"; rm -rf "${WEBMAPS:?}"' EXIT
rm -f "$WEBINDEX"
# The public registry, whatever this machine's npm is set to: package-lock.json resolves there, and a mirror can miss
# a package (2026-11-06 one lacked elkjs and the release stopped here).
NPM_REGISTRY="${PERSONA_NPM_REGISTRY:-https://registry.npmjs.org/}"
(cd web && { [ -d node_modules ] || npm ci --no-audit --no-fund --registry="$NPM_REGISTRY"; } &&
  PERSONA_WEB_OFFSETS="$PWD/../$WEBINDEX" PERSONA_WEB_SOURCEMAPS="$WEBMAPS" npm run build) >/dev/null
[ -s "$WEBINDEX" ] || { echo "the web build wrote no index of its script files ($WEBINDEX)" >&2; exit 1; }
# A release never stops for its source maps: not configured is one line, a failure one warning.
python3 scripts/release/upload_sourcemaps.py "$WEBMAPS" web/dist || echo "warning: the web build's source maps were not uploaded (above)" >&2
cleanup
cp -R web/dist/. "$WEBDIST/"
# The binaries' privacy scan below reads printable strings, which gzip hides: scan the web client as built first. Then
# keep its hashed assets gzipped, as the hub sends them (docs/web/web.md "Precompressed assets"), and check that it did.
python3 scripts/release/check_bundle_privacy.py --whole-short "$WEBDIST"
(cd server && go run ./internal/webasset/precompress internal/hub/webdist)
[ -n "$(find "$WEBDIST/assets" -type f -name '*.gz' -print -quit)" ] || { echo "no precompressed web assets in $WEBDIST" >&2; exit 1; }
left="$(find "$WEBDIST/assets" -type f -size +1023c \( -name '*.js' -o -name '*.mjs' -o -name '*.css' -o -name '*.svg' \
  -o -name '*.json' -o -name '*.txt' -o -name '*.html' -o -name '*.xml' -o -name '*.wasm' \) -print -quit)"
[ -z "$left" ] || { echo "web asset left uncompressed: $left" >&2; exit 1; }

# Public dependency constants are classified by build-info checksums; verify the actual module cache before building.
(cd server && go mod verify)
# Where the binaries look for their updates: the config's publish.update_url, else this site's dl/
# (scripts/persona_config.py update_url; a GitHub repository's releases/latest/download works as it is). A hub's
# hub.json update.url replaces it at run time (docs/operations/hub-update.md "Update source").
UPDATE_URL="${PERSONA_UPDATE_URL:-$PERSONA_PUBLISH_URL/dl}"
[ "$UPDATE_URL" = "$PERSONA_PUBLISH_URL/dl" ] \
  || echo "note: these binaries look for updates at $UPDATE_URL (publish.update_url), not at the $PERSONA_PUBLISH_URL/dl this publishes to" >&2
LDFLAGS="-s -w -X main.version=$VERSION -X main.channel=release -X main.build=$BUILD -X main.commit=$STAMP -X main.updateURL=$UPDATE_URL"
# The runtime packages personad carries (the DSH plugin's code, docs/integrations/runtimes.md "Auto-update"), from integrations/.
(cd server && go generate ./internal/runtimepkg)
# Their size budget is a release check, not part of every test run (TestDistBudget, docs/operations/release.md
# "Publishing personad"): -v prints the measured size, and a release over the budget stops here.
(cd server && go test -tags releasecheck -count=1 -run '^TestDistBudget$' -v ./internal/runtimepkg)
# The tags are server/build-tags.txt (server/internal/buildtags). No persona file builds differently with any of them
# (TestOneBuild). The public marker marks the binary for check_bundle_privacy.py, which then knows the dependency
# constants it may skip. The ts_omit_ tags leave out the tailscale.com features persona never uses.
TAGS="$(cat server/build-tags.txt)"
for t in linux/amd64 linux/arm64 darwin/arm64 darwin/amd64; do
  (cd server && GOOS=${t%/*} GOARCH=${t#*/} CGO_ENABLED=0 go build -tags "$TAGS" -trimpath -ldflags "$LDFLAGS" \
    -o "../$OUT/bin/personad-${t%/*}-${t#*/}" ./cmd/personad)
  (cd server && GOOS=${t%/*} GOARCH=${t#*/} CGO_ENABLED=0 go build -tags "$TAGS" -trimpath -ldflags "$LDFLAGS" \
    -o "../$OUT/bin/persona-link-${t%/*}-${t#*/}" ./cmd/persona-link)
  # The device's own program (cmd/persona-node): install.sh --node puts it at ~/.persona/bin/persona-node. It is in
  # SHA256SUMS, and in latest.json under nodes (a hub's own update still swaps personad alone; its manager fetches
  # persona-node from dl/<version>/ for a device that runs it, docs/operations/node-update.md "Node packages").
  (cd server && GOOS=${t%/*} GOARCH=${t#*/} CGO_ENABLED=0 go build -tags "$TAGS" -trimpath -ldflags "$LDFLAGS" \
    -o "../$OUT/bin/persona-node-${t%/*}-${t#*/}" ./cmd/persona-node)
done
# The Windows connector and resident-node programs run natively on Windows. They are node downloads, not a native hub:
# Windows personad is listed under Files so the manager can send it to a node; a hub never selects another OS for its
# own self-update. The connector and persona-node keep their separate Links and Nodes entries.
for t in windows/amd64 windows/arm64; do
  for p in personad persona-link persona-node; do
    (cd server && GOOS=${t%/*} GOARCH=${t#*/} CGO_ENABLED=0 go build -tags "$TAGS" -trimpath -ldflags "$LDFLAGS" \
      -o "../$OUT/bin/$p-${t%/*}-${t#*/}.exe" "./cmd/$p")
  done
done
# The hub and manager programs are released and swapped together with personad (update.ProgramNames).
for t in linux/amd64 linux/arm64 darwin/arm64 darwin/amd64; do
  # The hub's and the manager's own programs (docs/server/server.md "Programs"): the same code as personad's hub and
  # manager commands, each without the other's.
  for p in persona-hub persona-manager; do
    (cd server && GOOS=${t%/*} GOARCH=${t#*/} CGO_ENABLED=0 go build -tags "$TAGS" -trimpath -ldflags "$LDFLAGS" \
      -o "../$OUT/bin/$p-${t%/*}-${t#*/}" "./cmd/$p")
  done
done
# core_step <what> <command…>: an optional core package never stops the full release. Publishing the core makes its
# build and checks required; otherwise a failure is loud, its incomplete output is removed, and the full release goes on.
core_step() {
  local what="$1"
  shift
  if "$@"; then return 0; fi
  if [ "${PERSONA_PUBLISH_CORE:-0}" = 1 ]; then
    echo "core edition $what failed; PERSONA_PUBLISH_CORE=1 requires the core packages" >&2
    exit 1
  fi
  printf '\n*** CORE EDITION %s FAILED; FULL RELEASE CONTINUES ***\nNo core package from this run will be published. Set PERSONA_PUBLISH_CORE=1 to require and publish it, or PERSONA_CORE_PACKAGES=0 to skip it deliberately.\n\n' "$what" >&2
  rm -rf "$CORE"
  return 0
}
# The core edition (docs/operations/core-install.md, scripts/release/core_edition.sh): the same programs for the same
# platforms, built with persona_core_only as well, so no built-in module is in them. Their own directory, served as
# core-<name> beside the full release. Built here, while the web client is in place. PERSONA_CORE_PACKAGES=0 leaves the
# edition out of this run.
CORE="$OUT/core"
if [ "${PERSONA_CORE_PACKAGES:-1}" != 0 ]; then
  core_step build env LDFLAGS="$LDFLAGS" scripts/release/core_edition.sh build "$CORE" linux/amd64 linux/arm64 darwin/arm64 darwin/amd64 windows/amd64 windows/arm64
fi
# The iPhone helper (persona-iphone-bridge, Rust, native/iphone-bridge) for each platform this machine can build: in
# latest.json under helpers (only the builds that are here, all of which go up with the rest below) and kept with the
# node builds under dl/<version>/, where a computer's node fetches it when the app installs it
# (docs/extensions/iphone-bridge.md "Releases"). Never in the release's way: a platform it can't build here (no Rust
# target, no zig) or a build that fails is left out with a note, and the release goes on without it. Cargo's build
# directory is kept between runs.
CARGO_TARGET_DIR="${PERSONA_BRIDGE_TARGET:-$HOME/.cache/persona/iphone-bridge-target}" \
  native/iphone-bridge/release.sh "$OUT/bin" || echo "note: some persona-iphone-bridge builds failed; this release goes without them" >&2
# The Windows live-screen video helper (persona-screen, Rust, native/persona-screen): latest.json under helpers and
# kept with the node builds under dl/<version>/, where a Windows node fetches it when the hub installs it. It exits
# 0 with its own note when a toolchain is missing; any other non-zero exit is a real failure and must stop the release.
native/persona-screen/release.sh "$OUT/bin" windows/amd64
# adhoc_identifiers <dir>: the darwin builds in dir, signed ad hoc again under their program's identifier
# (com.nwverse.personad, com.nwverse.persona-node, ...) in place of the a.out Go's linker always writes. Only the name
# changes: an ad-hoc signature's designated requirement stays the build's cdhash, so keeping macOS privacy permissions
# across updates takes a certificate on the node's Mac (docs/operations/mac-node-signing.md). Only on a Mac, which has
# codesign; builds made elsewhere keep a.out.
adhoc_identifiers() {
  local f prog
  [ "$(uname -s)" = Darwin ] && command -v codesign >/dev/null 2>&1 || return 0
  for f in "$1"/*-darwin-amd64 "$1"/*-darwin-arm64; do
    [ -f "$f" ] || continue
    prog=${f##*/}
    prog=${prog%-darwin-*}
    codesign --force --sign - --identifier "com.nwverse.$prog" "$f" 2>/dev/null ||
      echo "note: $f keeps the Go linker's ad-hoc identifier a.out (codesign failed)" >&2
  done
}
# Before anything hashes or packs them.
adhoc_identifiers "$OUT/bin"
cleanup
python3 scripts/persona_identity.py --render-installer scripts/deploy/install.sh "$OUT/install.sh" "$UPDATE_URL"

# Anyone can download these: no private values in them (CLAUDE.md), and no copied skill (only the built-in ones
# assistantskills.Redistributable lists; a copied skill lives in the user's ~/.persona/skills or comes with its
# extension). install.sh is the repo's (scripts/privacy_check.py covers it) plus the site's address, which is public
# on purpose.
python3 scripts/release/check_bundle_privacy.py --whole-short "$OUT/bin"
python3 scripts/release/check_bundle_skills.py "$OUT/bin/personad-linux-amd64"
python3 scripts/release/check_bundle_skills.py "$OUT/bin/persona-manager-linux-amd64" # it embeds the same skills
host_bin="$OUT/bin/personad-$(uname -s | tr A-Z a-z)-$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')"
[ "$("$host_bin" version)" = "$VERSION" ] || { echo "the built personad does not report $VERSION" >&2; exit 1; }
host_link="$OUT/bin/persona-link-${host_bin##*/personad-}"
[ "$("$host_link" version -v)" = "$("$host_bin" version -v)" ] || { echo "persona-link is not the same build as personad" >&2; exit 1; }
host_node="$OUT/bin/persona-node-${host_bin##*/personad-}"
[ "$("$host_node" version -v)" = "$("$host_bin" version -v)" ] || { echo "persona-node is not the same build as personad" >&2; exit 1; }
"$host_bin" version -v | grep -qx "channel release, build $BUILD" || { echo "the built personad is not release build $BUILD" >&2; exit 1; }
for p in persona-hub persona-manager; do
  host_p="$OUT/bin/$p-${host_bin##*/personad-}"
  [ "$("$host_p" version -v)" = "$("$host_bin" version -v)" ] || { echo "$p is not the same build as personad" >&2; exit 1; }
done

# Releases only move forward: a larger build number than the one served, and the served commit an ancestor of this one.
fetch_served_manifest "$OUT/served.json"
RETRY_SAME_BUILD=0
if ! "$host_bin" release check-next "$OUT/served.json" --build "$BUILD" --commit "$COMMIT"; then
  # A retry of the exact same commit/build is allowed only after the served manifest verifies against these bytes.
  if [ -s "$OUT/served.json" ] \
    && [ "$(python3 -c 'import json; print(json.load(open("'"$OUT"'/served.json"))["build"])' 2>/dev/null)" = "$BUILD" ] \
    && [ "$(python3 -c 'import json; print(json.load(open("'"$OUT"'/served.json"))["commit"])' 2>/dev/null)" = "$COMMIT" ]; then
    RETRY_SAME_BUILD=1
  else
    exit 1
  fi
fi

# The privacy scan checked the raw binaries; only the gzipped ones are published (to the bucket, see above).
for bin in "$OUT/bin"/personad-* "$OUT/bin"/persona-link-* "$OUT/bin"/persona-node-* "$OUT/bin"/persona-hub-* "$OUT/bin"/persona-manager-* \
  "$OUT/bin"/persona-iphone-bridge-* "$OUT/bin"/persona-screen-*; do
  [ -f "$bin" ] || continue # no helper built here
  gzip -n -9 -c "$bin" > "$bin.gz"
done
notes=""
if [ -n "${PERSONA_RELEASE_PLAN:-}" ]; then
  notes="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("changelog",""))' "$PERSONA_RELEASE_PLAN")"
fi
if [ "$RETRY_SAME_BUILD" = 1 ]; then
  "$host_bin" release verify ${PERSONA_RELEASE_PLAN:+--plan "$PERSONA_RELEASE_PLAN"} --dir "$OUT/bin" --manifest "$OUT/served.json"
fi
# Only current product names are public downloads; command compatibility stays inside installed services.
(cd "$OUT/bin" && shasum -a 256 *.gz > SHA256SUMS && printf '%s\n' "$VERSION" > VERSION)

# The manifest hubs update from: version, build number, commit and every download's sha256 (not signed, the user's
# call: it guards against a broken download over HTTPS, docs/operations/hub-update.md "Security").
"$host_bin" release manifest ${PERSONA_RELEASE_PLAN:+--plan "$PERSONA_RELEASE_PLAN"} --notes "$notes" --dir "$OUT/bin" --version "$VERSION" --build "$BUILD" --commit "$COMMIT" --channel "${RELEASE_CHANNEL:-release}" --out "$OUT/bin/latest.json"
# The latest.json about to go up, read back against the downloads it lists: sizes and sha256s, this machine's binaries
# run (version -v), the others' build number. A manifest of another build than its binaries (v0.2.1, #4522) stops here.
"$host_bin" release verify ${PERSONA_RELEASE_PLAN:+--plan "$PERSONA_RELEASE_PLAN"} --dir "$OUT/bin" --manifest "$OUT/bin/latest.json"

# The core edition's downloads, checked like the full ones and laid out as they are served ($CORE/dl), and both
# editions checked against each other: no full program built with the tag, neither personad taking the other's manifest.
pack_core_packages() {
  adhoc_identifiers "$CORE/bin" &&
    python3 scripts/release/check_bundle_privacy.py --whole-short "$CORE/bin" &&
    python3 scripts/release/check_bundle_skills.py "$CORE/bin/personad-linux-amd64" &&
    python3 scripts/release/check_bundle_skills.py "$CORE/bin/persona-manager-linux-amd64" &&
    scripts/release/core_edition.sh pack "$CORE" "$VERSION" "$BUILD" "$COMMIT" "${RELEASE_CHANNEL:-release}" "$OUT/bin"
}
if [ -d "$CORE/bin" ]; then
  core_step checks pack_core_packages
fi

# The site with dl/ and install.sh added, deployed from a copy (site/ in the tree stays as committed).
rm -rf "$OUT/site"
cp -R site "$OUT/site"
mkdir -p "$OUT/site/public/dl"
# The slot not served now (a when nothing is): the release before stays in the other one until the next release.
SLOT="$(select_next_slot)"
printf '%s\n' "$SLOT" > "$OUT/bin/SLOT"
cp "$OUT/bin/SHA256SUMS" "$OUT/bin/VERSION" "$OUT/bin/latest.json" "$OUT/bin/SLOT" "$OUT/site/public/dl/"
cp "$OUT/install.sh" "$OUT/site/public/install.sh"
python3 scripts/deploy/check_asset_sizes.py "$OUT/site/public"
# The core edition goes up only when asked (PERSONA_PUBLISH_CORE=1): its small files with the site, its downloads to
# the bucket below.
PUBLISH_CORE=""
if [ -d "$CORE/dl" ] && [ "${PERSONA_PUBLISH_CORE:-0}" = 1 ]; then
  PUBLISH_CORE=1
  cp "$CORE/dl/core-SHA256SUMS" "$CORE/dl/core-VERSION" "$CORE/dl/core-latest.json" "$OUT/site/public/dl/"
fi
if [ -n "${NO_DEPLOY:-}" ]; then
  echo "personad $VERSION built and checked in $OUT (not deployed)."
  [ ! -d "$CORE/dl" ] || echo "core edition: $CORE/dl (core-latest.json, core-SHA256SUMS, core-*.gz)."
  exit 0
fi
# The downloads first, into the slot no one is served from; then the deploy that points dl/SLOT at it.
# cf's OAuth token lasts about an hour and runs out between uploads too (twice on 2026-11-06, #4202): refresh it before
# each file, and once more before the one retry.
refresh_cf() { command -v cf >/dev/null && cf auth whoami >/dev/null 2>&1 || true; }
# put <file>: upload it into the slot. Absolute paths: wr runs wrangler inside the site copy.
# put_at <key> <file> <content type>: upload it to that key of the bucket, once more after a refresh when it fails.
put_at() {
  local key="$1" file="$2" type="$3"
  refresh_cf
  up() { wr "$OUT/site" r2 object put "$DL_BUCKET/$key" --file "$file" --content-type "$type" --remote >>"$OUT/upload.log" 2>&1; }
  up || { sleep 5; refresh_cf; up; } \
    || { tail -20 "$OUT/upload.log" >&2; echo "upload of $key to R2 failed; see $OUT/upload.log" >&2; exit 1; }
}
for gz in "$PWD/$OUT/bin/"*.gz; do
  put_at "$SLOT/${gz##*/}" "$gz" application/gzip
done
# The versioned copies, kept: release/<version>/ (and release/X.Y.Z/ when the release is the tag vX.Y.Z, the version
# of the Docker image built from that tag), the node_archives builds and the manifest only: a manager fetches a node
# build or the connector from there (docs/operations/node-update.md). The tag is looked up among all the commit's tags
# (release.sh tags it testflight/<build> too).
VERSIONS=("$VERSION")
# A build with changes not committed (-dirty) is not the tag's release, and gets no alias.
if [[ "$VERSION" != *-dirty* ]] && tag="$(git tag --points-at HEAD | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' | head -1)" && [ -n "$tag" ]; then
  VERSIONS+=("${tag#v}")
fi
NODE_ARCHIVES=()
while IFS= read -r gz; do NODE_ARCHIVES+=("$gz"); done < <(node_archives "$PWD/$OUT/bin")
for v in "${VERSIONS[@]}"; do
  for gz in "${NODE_ARCHIVES[@]}"; do
    put_at "release/$v/${gz##*/}" "$gz" application/gzip
  done
  put_at "release/$v/manifest.json" "$PWD/$OUT/bin/latest.json" application/json
done
if [ -n "$PUBLISH_CORE" ]; then
  for gz in "$PWD/$CORE/dl/"core-*.gz; do
    put_at "$SLOT/${gz##*/}" "$gz" application/gzip
  done
  for v in "${VERSIONS[@]}"; do
    for gz in "$PWD/$CORE/dl/"core-*.gz; do
      [[ "${gz##*/}" =~ ^core-(personad|persona-node|persona-link)- ]] || continue
      put_at "release/$v/${gz##*/}" "$gz" application/gzip
    done
    put_at "release/$v/core-manifest.json" "$PWD/$CORE/dl/core-latest.json" application/json
  done
fi
deploy_site "$OUT/site"

# What is served now is what was built (allowing the site a moment to switch over).
settled "served dl/VERSION" served_is VERSION "$OUT/bin/VERSION" \
  || { echo "deployed, but $PERSONA_PUBLISH_URL/dl/VERSION says '$(curl -fsSL "$PERSONA_PUBLISH_URL/dl/VERSION" 2>/dev/null)'" >&2; exit 1; }
settled "served dl/SHA256SUMS" same_as_served dl/SHA256SUMS "$OUT/bin/SHA256SUMS" || exit 1
settled "served dl/latest.json" same_as_served dl/latest.json "$OUT/bin/latest.json" || exit 1
settled "the served downloads" check_served "$OUT/bin/SHA256SUMS" "$SLOT" || exit 1
for v in "${VERSIONS[@]}"; do
  settled "dl/$v/" check_versioned "$OUT/bin" "$v" || exit 1
done
if [ -n "$PUBLISH_CORE" ]; then
  settled "served dl/core-latest.json" same_as_served dl/core-latest.json "$CORE/dl/core-latest.json" || exit 1
  settled "the served core downloads" check_served "$CORE/dl/core-SHA256SUMS" "$SLOT" || exit 1
fi
site_language_result || exit 1
echo "personad $VERSION published: curl -fsSL $PERSONA_PUBLISH_URL/install.sh | sh"
