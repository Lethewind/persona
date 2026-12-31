#!/bin/bash
# The core edition's packages (docs/operations/core-install.md): Persona Core alone, every program built with
# persona_core_only besides server/build-tags.txt, so no built-in module is in it. scripts/release/publish.sh runs this
# for every platform it publishes; scripts/ci/core-install.py for this machine's, to install from what it made.
#
#   LDFLAGS=… scripts/release/core_edition.sh build <out> <os>/<arch>…
#       <out>/bin/<program>-<os>-<arch>[.exe]: personad, persona-link and persona-node for every platform, persona-hub
#       and persona-manager where a hub runs (not Windows). The names the full release's files have in its own
#       directory. LDFLAGS is the full release's (-X main.version, channel, build, commit, updateURL).
#   scripts/release/core_edition.sh pack <out> <version> <build> <commit> [<channel> [<full bin dir>]]
#       checks them and lays them out as they are served, in <out>/dl: core-<name>.gz, core-latest.json (the manifest:
#       edition core, each file's served name), core-SHA256SUMS and core-VERSION. One flat namespace with the full
#       release, which keeps every name it has: a core-only install reads only these (update.FeedName), a full
#       install never does. With <full bin dir>, the full release's programs there are checked the other way: none
#       built with the tag, and neither edition's personad takes the other's manifest.
#
# No iPhone helper: it belongs to a module. Run from the repository's root; nothing is uploaded.
set -euo pipefail
cd "$(dirname "$0")/../.."
# Optional verified supersedes pins, empty unless the plan or env configures them (#41294).
. "$(dirname "${BASH_SOURCE[0]}")/supersedes_args.sh"
CORE_TAG=persona_core_only
usage() { sed -n '2,18p' "$0" >&2; exit 2; }
[ $# -ge 2 ] || usage
mode="$1" out="$2"
shift 2
case "$out" in /*) ;; *) out="$PWD/$out" ;; esac

# built_with_core <file>: its build info records the tag (go version -m reads any platform's build).
built_with_core() {
  go version -m "$1" | grep -E '^[[:space:]]*build[[:space:]]+-tags=' | tr ',= ' '\n\n\n' | grep -qx "$CORE_TAG"
}

case "$mode" in
build)
  [ $# -ge 1 ] || usage
  tags="$(cat server/build-tags.txt),$CORE_TAG"
  mkdir -p "$out/bin"
  for t in "$@"; do
    os="${t%/*}" arch="${t#*/}" ext=""
    programs=(personad persona-link persona-node persona-hub persona-manager)
    if [ "$os" = windows ]; then programs=(personad persona-link persona-node) ext=.exe; fi
    if [ "$os" = linux ]; then programs+=(persona-sandbox-init); fi
    stage="$out/.stage-$os-$arch"
    rm -rf "$stage"
    mkdir -p "$stage"
    targets=()
    for p in "${programs[@]}"; do targets+=("./cmd/$p"); done
    (cd server && GOOS="$os" GOARCH="$arch" CGO_ENABLED=0 go build -tags "$tags" -trimpath -ldflags "${LDFLAGS:?}" \
      -o "$stage/" "${targets[@]}")
    for p in "${programs[@]}"; do
      mv "$stage/$p$ext" "$out/bin/$p-$os-$arch$ext"
    done
    rmdir "$stage"
  done
  ;;
pack)
  [ $# -ge 3 ] || usage
  version="$1" build="$2" commit="$3" channel="${4:-release}" full="${5:-}"
  plat="$(uname -s | tr A-Z a-z)-$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')"
  host="$out/bin/personad-$plat"
  [ -x "$host" ] || { echo "no core-only personad for this machine ($plat) in $out/bin: it writes the manifest" >&2; exit 1; }
  # Every program says its edition in its build info: the core's the tag, the full ones never.
  # Check all binaries concurrently (go version -m is read-only) while still reporting the exact offending file.
  tag_pids=()
  tag_files=()
  for f in "$out/bin"/*; do
    case "$f" in *.gz | *.json) continue ;; esac
    built_with_core "$f" &
    tag_pids+=($!)
    tag_files+=("$f")
  done
  for i in "${!tag_pids[@]}"; do
    wait "${tag_pids[$i]}" || { echo "${tag_files[$i]} was not built with $CORE_TAG" >&2; exit 1; }
  done
  host_ver_v="$("$host" version -v)"
  [ "$("$host" version)" = "$version" ] || { echo "the core-only personad does not report $version" >&2; exit 1; }
  ver_pids=()
  ver_names=(persona-link persona-node persona-hub persona-manager)
  for name in "${ver_names[@]}"; do
    ( [ "$("$out/bin/$name-$plat" version -v)" = "$host_ver_v" ] ) &
    ver_pids+=($!)
  done
  for i in "${!ver_pids[@]}"; do
    wait "${ver_pids[$i]}" || { echo "the core edition's ${ver_names[$i]} is not the same build as its personad" >&2; exit 1; }
  done
  rm -f "$out/bin"/*.gz "$out/bin/latest.json"
  gzip_level="${PERSONA_CORE_GZIP_LEVEL:--9}"
  # Level 0 / -0 writes RFC 1952 stored-deflate .gz streams (disposable loopback CI harness only; default stays -9).
  if [ "$gzip_level" = "0" ] || [ "$gzip_level" = "-0" ]; then
    python3 - "$out/bin" <<'PY'
import concurrent.futures, gzip, pathlib, shutil, sys
bins = sorted(p for p in pathlib.Path(sys.argv[1]).iterdir() if p.is_file() and not p.name.endswith((".gz", ".json")))
def pack_one(src):
    with open(src, "rb") as fin, open(str(src) + ".gz", "wb") as raw:
        with gzip.GzipFile(filename="", mode="wb", compresslevel=0, mtime=0, fileobj=raw) as fout:
            shutil.copyfileobj(fin, fout, 1 << 20)
with concurrent.futures.ThreadPoolExecutor(max_workers=max(1, len(bins))) as pool:
    list(pool.map(pack_one, bins))
PY
  else
    gz_pids=()
    for bin in "$out/bin"/*; do
      gzip -n "$gzip_level" -c "$bin" > "$bin.gz" &
      gz_pids+=($!)
    done
    for pid in "${gz_pids[@]}"; do
      wait "$pid"
    done
  fi
  notes=""
  if [ -n "${PERSONA_RELEASE_PLAN:-}" ]; then
    notes="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("changelog",""))' "$PERSONA_RELEASE_PLAN")"
  fi
  release_supersedes_load "$version" "$channel"
  # Written by the core edition's own personad, which stamps the edition and each file's served name, and read back.
  "$host" release manifest ${PERSONA_RELEASE_PLAN:+--plan "$PERSONA_RELEASE_PLAN"} --notes "$notes" --dir "$out/bin" --version "$version" --build "$build" --commit "$commit" --channel "$channel" --out "$out/bin/latest.json" ${RELEASE_SUPERSEDES_ARGS[@]+"${RELEASE_SUPERSEDES_ARGS[@]}"}
  "$host" release verify ${PERSONA_RELEASE_PLAN:+--plan "$PERSONA_RELEASE_PLAN"} --dir "$out/bin" --manifest "$out/bin/latest.json"
  if [ -n "$full" ]; then
    [ "$("$full/personad-$plat" version -v)" = "$host_ver_v" ] \
      || { echo "the core edition is not the same build as the full release in $full" >&2; exit 1; }
    full_tag_pids=()
    full_tag_files=()
    for f in "$full"/personad-* "$full"/persona-link-* "$full"/persona-node-* "$full"/persona-hub-* "$full"/persona-manager-* "$full"/persona-sandbox-init-*; do
      case "$f" in *.gz) continue ;; esac
      [ -f "$f" ] || continue
      ( if built_with_core "$f"; then exit 1; fi ) &
      full_tag_pids+=($!)
      full_tag_files+=("$f")
    done
    # Neither edition's personad takes the other's manifest: run both negative checks concurrently with full tag checks.
    xver1_pid=""
    xver2_pid=""
    ( if "$full/personad-$plat" release verify ${PERSONA_RELEASE_PLAN:+--plan "$PERSONA_RELEASE_PLAN"} --dir "$out/bin" --manifest "$out/bin/latest.json" >/dev/null 2>&1; then exit 1; fi ) &
    xver1_pid=$!
    if [ -f "$full/latest.json" ]; then
      ( if "$host" release verify ${PERSONA_RELEASE_PLAN:+--plan "$PERSONA_RELEASE_PLAN"} --dir "$full" --manifest "$full/latest.json" >/dev/null 2>&1; then exit 1; fi ) &
      xver2_pid=$!
    fi
    for i in "${!full_tag_pids[@]}"; do
      wait "${full_tag_pids[$i]}" || { echo "${full_tag_files[$i]} of the full release was built with $CORE_TAG" >&2; exit 1; }
    done
    wait "$xver1_pid" || { echo "the full personad took the core edition's manifest" >&2; exit 1; }
    if [ -n "$xver2_pid" ]; then
      wait "$xver2_pid" || { echo "the core edition's personad took the full manifest" >&2; exit 1; }
    fi
  fi
  rm -rf "$out/dl"
  mkdir -p "$out/dl"
  for f in "$out/bin"/*.gz; do ln "$f" "$out/dl/core-${f##*/}" 2>/dev/null || cp "$f" "$out/dl/core-${f##*/}"; done
  cp "$out/bin/latest.json" "$out/dl/core-latest.json"
  (
    cd "$out/dl"
    # Hash core-*.gz files in parallel while preserving sorted core-SHA256SUMS output order.
    sha_dir="$(mktemp -d "${TMPDIR:-/tmp}/core-sha.XXXXXX")"
    trap 'rm -rf "$sha_dir"' EXIT
    sha_pids=()
    idx=0
    for gz in core-*.gz; do
      shasum -a 256 "$gz" > "$sha_dir/$(printf '%04d' "$idx")" &
      sha_pids+=($!)
      idx=$((idx + 1))
    done
    for pid in "${sha_pids[@]}"; do
      wait "$pid"
    done
    cat "$sha_dir"/* > core-SHA256SUMS
    printf '%s\n' "$version" > core-VERSION
  )
  echo "core edition $version: $(ls "$out/dl"/core-*.gz | wc -l | tr -d ' ') downloads in $out/dl"
  ;;
*) usage ;;
esac
