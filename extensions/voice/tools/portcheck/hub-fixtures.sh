#!/bin/bash
# Writes testdata/hub/*.json: the hub types the voice program reads, as the hub encodes them (testdata/hub/gen.go, run
# with the hub's own server/internal/proto). Run from extensions/voice with a throwaway checkout of
# github.com/nwverse/persona (the generator is copied into it, then removed):
#   tools/portcheck/hub-fixtures.sh <persona checkout>
set -euo pipefail
src="$(cd "${1:?usage: tools/portcheck/hub-fixtures.sh <persona checkout>}" && pwd)"
cd "$(dirname "$0")/../.."
out="$(pwd)/testdata/hub"
tmp="$src/server/internal/zz_voice_fixtures"
mkdir -p "$tmp"
trap 'rm -rf "$tmp"' EXIT
cp testdata/hub/gen.go "$tmp/gen.go"
(cd "$src/server" && go run ./internal/zz_voice_fixtures/gen.go "$out")
echo "hub-fixtures: wrote $(ls "$out"/*.json | wc -l) fixtures from persona $(git -C "$src" rev-parse --short=10 HEAD)"
