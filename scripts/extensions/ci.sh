#!/bin/bash
# Portable checks only. Publication is a separate gated workflow (docs/releases.md).
#
# Usage: scripts/ci.sh                 every module and extension
#        scripts/ci.sh pkg <ext_id>    repository-wide checks plus only this extension's fan-out
#
# scripts/ci-pkg.sh chooses pkg mode or, when shared/ambiguous changes are present, execs this file without arguments.
# PERSONA_CI_PKG_SUPPORT=1 is the explicit fallback contract recognized by the CI runner.
set -euo pipefail
PERSONA_CI_PKG_SUPPORT=1
cd "$(dirname "$0")/../.."
step() { printf '\n== %s\n' "$*"; }

PKG_ID=
if [ "$#" -eq 0 ]; then
  :
elif [ "$1" = pkg ]; then
  if [ "$#" -ne 2 ]; then
    printf '%s\n' "ci: usage: scripts/ci.sh pkg <ext_id>" >&2
    exit 64
  fi
  PKG_ID=$2
  if [[ ! "$PKG_ID" =~ ^[a-z0-9][a-z0-9._-]{0,63}$ || "$PKG_ID" == *..* ]]; then
    printf '%s\n' "ci: invalid extension id: $PKG_ID" >&2
    exit 64
  fi
  if [ ! -d "extensions/$PKG_ID" ]; then
    printf '%s\n' "ci: extensions/$PKG_ID does not exist" >&2
    exit 64
  fi
else
  # Preserve the existing rejection of publication/unknown arguments and its exit status.
  printf '%s\n' 'ci: failed; publication arguments are not supported' >&2
  exit 1
fi

# The source profiles' bundle checks refuse every Node but 22 and 24 (hosted CI uses 24.11.1): stop here rather than
# at the build step, where the checks after it would be left unrun.
step node
node_version=$(node -p process.versions.node 2>/dev/null || echo none)
case "${node_version%%.*}" in
  22|24) echo "node $node_version" ;;
  *) echo "ci: failed; Node 22 or 24 is required (the source profiles' bundle checks refuse others), found $node_version" >&2; exit 1 ;;
esac

step workflow
python3 -I scripts/test-ci-policy.py
go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12 .github/workflows/ci.yml

step docs
python3 -I scripts/check-docs.py
python3 -I scripts/test-docs.py

step layout
python3 -I scripts/extensions/check-layout.py
python3 -I scripts/extensions/check-isolation.py
python3 -I scripts/extensions/test-isolation.py
python3 -I scripts/extensions/test-layout.py
python3 -I scripts/extensions/test-ci-pkg.py

# Each source profile's committed reference bundle embeds its current manifest (the hosted rebuild compares it byte
# for byte; this catches a manifest changed without regenerating it).
step sources
python3 -I scripts/extensions/test-source-rebuild.py
python3 -I scripts/extensions/source-rebuild.py plan

step manifests
scripts/extensions/manifest.py check
python3 -I scripts/extensions/test-manifest.py
python3 -I scripts/extensions/hub_tools.py check
python3 -I scripts/extensions/test-hub-tools.py
python3 -I scripts/extensions/test-config-form.py
python3 -I scripts/extensions/test-icons.py

step gofmt
bad=$(gofmt -l extensions pluginkit tools | grep -v '^dist/' || true)
[ -z "$bad" ] || { echo "not gofmt'ed:"; echo "$bad"; printf '%s\n' "$bad" | xargs -r gofmt -d; exit 1; }

# The copied SDK is checked as it comes from upstream; its go.mod is upstream's too, so no tidiness check.
# In pkg mode shared modules are not re-tested: ci-pkg.sh falls back to the full gate whenever sdk/, pluginkit/,
# tools/ or another shared path changes, so skipping their independent tests cannot hide a selected-change regression.
step sdk
if [ -n "$PKG_ID" ]; then
  echo "sdk: independent SDK tests not selected (shared sdk/ changes require the full gate)"
else
  go -C sdk/go vet ./...
  go -C sdk/go test -count=1 -timeout=90s ./...
fi

# Every other module on its own: pluginkit, tools (the repository's own Go tests) and each extensions/<id>.
# pkg mode always keeps tools because its manifest tests validate the repository against the SDK schema, then adds
# only the requested extension. An extension without go.mod has no Go fan-out.
if [ -n "$PKG_ID" ]; then
  modules="tools"
  if [ -f "extensions/$PKG_ID/go.mod" ]; then
    modules="$modules extensions/$PKG_ID"
  else
    echo "$PKG_ID: no Go module; extension Go tidy/vet/test not selected"
  fi
else
  modules=$(python3 -I scripts/extensions/check-layout.py modules)
fi

step tidy
for m in $modules; do
  go -C "$m" mod tidy -diff || { echo "$m: go.mod or go.sum is not tidy: run go -C $m mod tidy"; exit 1; }
done

step vet
for m in $modules; do go -C "$m" vet ./...; done

# -race: tests start goroutines (connection loops, watchers) next to package settings they shorten for the test.
# The explicit -timeout replaces Go's 10-minute default, which the slowest package no longer fits under -race.
step test
for m in $modules; do go -C "$m" test -race -timeout=20m ./...; done

step limits
# Time and allocation limits the race detector's instrumentation would break, and parity checks it slows past the test
# step's -timeout: those tests skip them under -race (raceEnabled) and are run here without it, limits unchanged. They
# belong to enkeep-memory only.
if [ -z "$PKG_ID" ] || [ "$PKG_ID" = enkeep-memory ]; then
  go -C extensions/enkeep-memory test -count=1 -run '^(TestFoldNearDuplicatesAndSupersedeLargePoolParityAndSpeed|TestProbeYieldedRecall_IndexedParity)$' ./internal/recall/
  go -C extensions/enkeep-memory test -count=1 -run '^TestEncodeStateStreamingNoValueSliceBoxing$' ./internal/store/
  go -C extensions/enkeep-memory test -count=1 -run '^TestFoldWorkSkipsInputAllocForNonEditTools$' ./internal/hubapi/
  go -C extensions/enkeep-memory test -count=1 -run '^TestGatherFoldBytesBoundedAllocation$' ./internal/signals/
  go -C extensions/enkeep-memory test -count=1 -run '^TestDigSegmentBytesBoundedAllocation$' ./internal/signals/
  go -C extensions/enkeep-memory test -count=1 -run '^(TestProbeYieldedRecall_IndexedParity|TestExitAudit_SharedReadAndLookupCacheParity|TestExitAuditProbeYieldedRecallSummaryIsTextFree|TestExitAuditApplicabilityYieldStatsAndCeilingMismatchGuard|TestExitAuditProbeYieldedRecallOverviewCarrierIDsAndMultiPlace)$' .
else
  echo "limits: enkeep-memory-only tests not selected for $PKG_ID"
fi

step python
# Each Python extension (a requirements.txt next to its manifest) runs its own tests with unittest and the standard
# library only: what the program installs on first start is not needed by its tests.
for id in $(scripts/extensions/manifest.py ids); do
  if [ -n "$PKG_ID" ] && [ "$id" != "$PKG_ID" ]; then continue; fi
  [ -f "extensions/$id/requirements.txt" ] || continue
  (cd "extensions/$id" && python3 -I -B -m unittest discover -s tests)
  echo "$id: python tests ok"
done

step build
for id in $(scripts/extensions/manifest.py ids); do
  if [ -n "$PKG_ID" ] && [ "$id" != "$PKG_ID" ]; then continue; fi
  scripts/extensions/package.sh "$id" >/dev/null
  echo "$id $(scripts/extensions/manifest.py version "$id"): ok"
done
python3 -I scripts/extensions/test-package.py

step index
python3 -I scripts/extensions/test-index.py
python3 -I scripts/extensions/catalog_l10n.py check
python3 -I scripts/extensions/test-catalog-l10n.py

step signature
python3 -I scripts/extensions/test-sign-index.py

step publisher
python3 -I scripts/extensions/test-downloads.py
python3 -I scripts/extensions/test-oci.py
python3 -I scripts/extensions/test-publish-oci.py
python3 -I scripts/extensions/test-publication-regressions.py
python3 -I scripts/extensions/test-rename.py

echo
if [ -n "$PKG_ID" ]; then
  echo "ci pkg $PKG_ID: ok"
else
  echo "ci: ok"
fi
