#!/usr/bin/env bash
# Path-gated formal proof + trace refinement lane for the controlled upgrade
# cutover state machine (Issue #35566 PR 2).
#
# This is a thin entry point over server/internal/upgrade/spec/tools/run_suite.sh
# so the check has a stable scripts/ci lane name and can be invoked locally or
# from .github/workflows/upgrade-formal.yml. The workflow's `paths:` filter is
# what keeps ordinary PRs from paying for it; running this script directly
# always executes the full suite.
#
# Environment mirrors run_suite.sh: TLA2TOOLS_JAR, RUN_PG_TRACES, SKIP_MUTANTS.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"

exec bash "$REPO_ROOT/server/internal/upgrade/spec/tools/run_suite.sh" "$@"
