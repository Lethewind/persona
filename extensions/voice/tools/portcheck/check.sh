#!/bin/bash
# The port's fidelity check (portcheck check): every ported file is the hub's with its imports rewritten, every
# declaration of a minimal copy is the hub's (or listed in port.json with why), every template and catalog is copied
# byte for byte; then the table of what changed on purpose. Run from anywhere:
#   extensions/voice/tools/portcheck/check.sh [persona checkout]
# Without a checkout, github.com/nwverse/persona is fetched at the commit port.json names into a temporary directory.
set -euo pipefail
cd "$(dirname "$0")/../.."
src="${1:-}"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
if [ -z "$src" ]; then
  rev=$(python3 -I -c 'import json; print(json.load(open("port.json"))["source"])')
  src="$tmp/persona"
  git init -q "$src"
  git -C "$src" fetch -q --depth=1 https://github.com/nwverse/persona.git "$rev"
  git -C "$src" checkout -q FETCH_HEAD
fi
go build -o "$tmp/portcheck" ./tools/portcheck
"$tmp/portcheck" check "$src"
echo
"$tmp/portcheck" table "$src"
