#!/bin/bash
# Incrementally build and sync the selected extension bundles for local development.
#
# The input hash covers the catalog selection, selected extension sources, packaging scripts and schemas. A complete
# verified cache entry is reused as-is; a changed input gets a new content-addressed entry. Corruption in an existing
# entry is a hard error, never an automatic rebuild over it. The output is a dedicated development directory and
# build-local/ is refused. No installed extension record or shared build-local artifact is touched.
#
#   scripts/dev/sync-bundled-extensions.sh --output /tmp/persona-dev-bundles
#   scripts/dev/sync-bundled-extensions.sh --target linux-arm64 --edition full --output /tmp/persona-dev-bundles
#   scripts/dev/sync-bundled-extensions.sh --extension imessage --output /tmp/persona-dev-bundles
set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
PYTHON=${PYTHON:-python3}
TARGET=""
EDITION="full"
OUTPUT=${PERSONA_BUNDLED_DEV_DIR:-${XDG_CONFIG_HOME:-$HOME/.config}/persona/dev-bundled-extensions}
CACHE_ROOT=${PERSONA_BUNDLED_CACHE_DIR:-${XDG_CACHE_HOME:-$HOME/.cache}/persona/bundled-extensions}
CATALOG=""
EXTENSIONS=()

usage() {
  sed -n '2,16p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --target|--platform)
      [ "$#" -ge 2 ] || { echo "$1 needs a value" >&2; exit 2; }
      TARGET="$2"; shift 2 ;;
    --edition)
      [ "$#" -ge 2 ] || { echo "$1 needs a value" >&2; exit 2; }
      EDITION="$2"; shift 2 ;;
    --output|--output-dir)
      [ "$#" -ge 2 ] || { echo "$1 needs a value" >&2; exit 2; }
      OUTPUT="$2"; shift 2 ;;
    --cache|--cache-dir)
      [ "$#" -ge 2 ] || { echo "$1 needs a value" >&2; exit 2; }
      CACHE_ROOT="$2"; shift 2 ;;
    --catalog)
      [ "$#" -ge 2 ] || { echo "$1 needs a value" >&2; exit 2; }
      CATALOG="$2"; shift 2 ;;
    --extension)
      [ "$#" -ge 2 ] || { echo "$1 needs a value" >&2; exit 2; }
      EXTENSIONS+=("$2"); shift 2 ;;
    --root)
      [ "$#" -ge 2 ] || { echo "$1 needs a value" >&2; exit 2; }
      ROOT="$2"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

if [ -z "$TARGET" ]; then
  case "$(uname -s):$(uname -m)" in
    Linux:x86_64|Linux:amd64) TARGET=linux-amd64 ;;
    Linux:aarch64|Linux:arm64) TARGET=linux-arm64 ;;
    Darwin:x86_64|Darwin:amd64) TARGET=darwin-amd64 ;;
    Darwin:arm64|Darwin:aarch64) TARGET=darwin-arm64 ;;
    *) echo "cannot detect a supported Manager target; pass --target" >&2; exit 2 ;;
  esac
fi
case "$TARGET" in
  linux-amd64|linux-arm64|darwin-amd64|darwin-arm64) ;;
  *) echo "unsupported target: $TARGET" >&2; exit 2 ;;
esac
case "$EDITION" in
  full|core-only) ;;
  *) echo "edition must be full or core-only" >&2; exit 2 ;;
esac

for managed_dir in "$OUTPUT" "$CACHE_ROOT"; do
  case "/$managed_dir/" in
    */build-local/*)
      echo "refusing to use build-local/ for development bundles or cache; choose a separate directory" >&2
      exit 2 ;;
  esac
done
case "$OUTPUT" in /*) ;; *) OUTPUT="$PWD/$OUTPUT" ;; esac
case "$CACHE_ROOT" in /*) ;; *) CACHE_ROOT="$PWD/$CACHE_ROOT" ;; esac

BUILDER="$ROOT/scripts/release/build_bundled_extensions.py"
[ -f "$BUILDER" ] || { echo "missing bundle builder: $BUILDER" >&2; exit 1; }

common_args=(--root "$ROOT" --target "$TARGET" --edition "$EDITION")
if [ -n "$CATALOG" ]; then common_args+=(--catalog "$CATALOG"); fi
for extension_id in ${EXTENSIONS[@]+"${EXTENSIONS[@]}"}; do
  common_args+=(--extension "$extension_id")
done

INPUT_HASH=$("$PYTHON" "$BUILDER" "${common_args[@]}" --input-hash)
case "$INPUT_HASH" in
  *[!0-9a-f]*|"") echo "unexpected input hash from builder: $INPUT_HASH" >&2; exit 1 ;;
esac
[ "${#INPUT_HASH}" -eq 64 ] || { echo "unexpected input hash length" >&2; exit 1; }

mkdir -p "$CACHE_ROOT"
CACHE_DIR="$CACHE_ROOT/$INPUT_HASH"
TEMP_CACHE=""
cleanup() {
  if [ -n "$TEMP_CACHE" ]; then rm -rf "$TEMP_CACHE"; fi
}
trap cleanup EXIT

if [ -e "$CACHE_DIR" ]; then
  [ -f "$CACHE_DIR/bundle.json" ] || {
    echo "cache entry $CACHE_DIR is incomplete; refusing to reuse or replace it automatically" >&2
    exit 1
  }
  if ! "$PYTHON" "$BUILDER" --root "$ROOT" --verify-bundle "$CACHE_DIR"; then
    echo "cache entry $INPUT_HASH failed digest or manifest verification; refusing to continue" >&2
    exit 1
  fi
  CACHE_HIT=1
else
  TEMP_CACHE=$(mktemp -d "$CACHE_ROOT/.build.XXXXXX")
  "$PYTHON" "$BUILDER" "${common_args[@]}" --output "$TEMP_CACHE"
  "$PYTHON" "$BUILDER" --root "$ROOT" --verify-bundle "$TEMP_CACHE"
  mv "$TEMP_CACHE" "$CACHE_DIR"
  TEMP_CACHE=""
  CACHE_HIT=0
fi

"$PYTHON" "$BUILDER" --root "$ROOT" --install-bundle "$CACHE_DIR" --output "$OUTPUT"
if [ "$CACHE_HIT" -eq 1 ]; then
  echo "cache hit: $INPUT_HASH"
else
  echo "rebuilt changed inputs: $INPUT_HASH"
fi
echo "synced $EDITION for $TARGET -> $OUTPUT"
