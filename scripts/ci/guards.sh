#!/bin/bash
set -euo pipefail
source "$(dirname "$0")/common.sh"
ci_run 'Repository privacy' 180 python3 scripts/privacy_check.py
if [ -n "${CI_BASE_SHA:-}" ]; then
  ci_run 'Commit and changed-file privacy' 180 python3 scripts/privacy_check.py --range "${CI_BASE_SHA}..HEAD"
fi
# CI_BASE_SHA when the workflow set it, otherwise the clone's default branch. A migration already on that base
# cannot be edited, deleted or renamed (comment- and whitespace-only edits pass), and a new one is named by the UTC
# second it was written (YYYYMMDDHHMMSS_<name>.sql), not a hand-picked number.
ci_run 'Frozen migrations' 60 python3 scripts/ci/migration_freeze.py
# Every SQL migration must stay expand-only so N-1 can keep running on the new schema during blue-green cutover.
ci_run 'Migration expand-only contract DDL' 60 python3 scripts/ci/migration_contract_check.py
# Fixed time.Sleep calls in Go tests may stay or fall, never rise. A // sleep-ok: <reason> line does not count.
ci_run 'Fixed sleeps' 60 python3 scripts/ci/sleep_ratchet.py
# Hard-coded px font sizes in web/src may stay or fall, never rise (docs/design/task-cards.md 4.1).
ci_run 'Web font sizes' 60 python3 scripts/ci/web_font_ratchet.py
# Hex colors, arbitrary radii, shadows and motion past the web tokens, and sticky beside overflow-hidden, may stay or
# fall, never rise; so may networkidle waits in the browser end-to-end scripts (#22564).
ci_run 'Web design tokens' 60 python3 scripts/ci/web_token_ratchet.py
ci_run 'Web e2e networkidle waits' 60 python3 scripts/ci/web_e2e_wait_ratchet.py
# Disables of web/src's feature-module boundary (web/eslint.modules.config.mjs) may stay or fall, never rise (#13434).
ci_run 'Web module boundary disables' 60 python3 scripts/ci/web_module_boundary_ratchet.py
# Cross-client public placement parity, shared slots and legacy defaults (#28869).
ci_run 'UI placement ratchet' 60 python3 scripts/ci/ui_placement_ratchet.py
ci_run 'Core UI governance registry' 60 python3 scripts/ci/ui_governance/registry.py
# Engineering jargon and UI anti-patterns in everyday web copy may stay or fall, never rise (#18027).
ci_run 'Everyday web copy' 60 python3 scripts/ci/everyday_copy_ratchet.py
# Lines of Chinese, Japanese or Korean text in docs/, and CLAUDE.md's length, may stay or fall, never rise (#22564).
ci_run 'Docs English only' 60 python3 scripts/ci/docs_english_ratchet.py
ci_run 'CLAUDE.md size' 60 python3 scripts/ci/claude_md_size_ratchet.py
# Enum-like text columns without a CHECK and JSON columns with neither a shape CHECK nor an "opaque: <reason>" note
# may only go, never come: a new one fails (docs/operations/testing.md "Count ratchets", #15397). No Go needed.
ci_run 'Migration enum and JSON checks' 60 python3 scripts/ci/migration_enum_check.py
ci_run 'Prompt language migration' 60 python3 scripts/ci/prompt_language_ratchet.py
# Model-facing prompts and built-in skills are English single-source; CJK may only disappear (#31001).
ci_run 'Prompt English single source' 60 python3 scripts/ci/prompt_english_ratchet.py
# A change to the voice module's code raises the official voice package version it records (#28665); with no
# CI_BASE_SHA there is nothing to compare and it passes.
ci_run 'Voice package record' 60 python3 scripts/ci/voice_package_record.py
# Weak types in the contract packages and the hub's handlers may stay or fall, never rise, and with a base no
# exception may add room (docs/operations/testing.md "Count ratchets", #15397). Needs Go: the hosted runner's go fetches
# the toolchain server/go.mod names; without go the step fails, it is never skipped.
ci_run 'Wire types ratchet' 300 python3 scripts/ci/wire_types_ratchet.py
ci_run 'Case-sensitive paths and external references' 180 bash -c 'python3 scripts/test/test_path_case.py && python3 scripts/test/test_external_service_refs.py'
# No Apple source imports CallKit and no build setting links it: App Review rejects that for China (#9290,
# docs/operations/release.md "No CallKit"). scripts/ci/apple.sh checks the built apps' binaries too.
ci_run 'No CallKit in Apple sources and build settings' 120 python3 scripts/test/test_apple_no_callkit.py
# Generated wire types (schema/extension, schema/wire) match their schemas; fixture samples hold to schema/wire; no
# hand-written copy of a generated type returns (#7891 stage 5).
ci_run 'Generated wire types' 120 python3 scripts/test/test_wire_schema.py
# Standalone extensions under extensions/<id>/ may only depend on sdk/go, sdk/ts, and pluginkit —
# never outer repository directories or sibling extensions.
ci_run 'Extension import isolation' 60 python3 scripts/extensions/check-isolation.py
