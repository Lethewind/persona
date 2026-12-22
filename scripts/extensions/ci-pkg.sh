#!/bin/bash
# Single-extension entry reserved by the CI runner: `persona-extensions <ref> pkg <ext_id>`.
# Validation and fail-closed shared-change detection live in ci-pkg.py; the selected checks stay in ci.sh.
set -euo pipefail
cd "$(dirname "$0")/../.."
exec python3 -I scripts/extensions/ci-pkg.py "$@"
