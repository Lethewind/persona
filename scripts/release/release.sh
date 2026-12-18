#!/bin/bash
# Archive a Release build (iPhone app with the embedded watch app) and upload it to App Store Connect.
#
#   ./scripts/release/release.sh [build-number]            # archive + check + upload
#   NO_UPLOAD=1 ./scripts/release/release.sh               # archive + check + export only (build-release/export)
#   NO_PUBLISH=1 ./scripts/release/release.sh              # TestFlight only, no personad at publish.site_url (publish.sh)
#   UPLOADER=asc ./scripts/release/release.sh              # export the ipa, check it, upload it with asc (asc_cli.py)
#
# The App Store Connect API key, bundle id and team come from the config (docs/operations/config.md). Builds into build-release/
# so it never touches the simulator build. The export re-signs manually with the "Persona App Store" / "Persona Watch
# App Store" profiles (create them first with scripts/release/asc_signing.py): the App Manager API key can't cloud-sign.
set -euo pipefail
cd "$(dirname "$0")/../.."
# The same lock covers manual releases and the unattended worker.
if [ "${PERSONA_OPERATION_RELEASE_LOCKED:-}" != 1 ]; then
  exec python3 scripts/operations/operation_lock.py release -- bash "$PWD/scripts/release/release.sh" "$@"
fi
# Keep every xcodebuild subprocess (including entitlement probes) inside a machine-wide slot.
XCODE_RUNNER="${PERSONA_XCODE_RUNNER:-$HOME/.local/bin/xcode-slot}"
if [ -x "$XCODE_RUNNER" ] && [ "${PERSONA_XCODE_SLOT_HELD:-}" != 1 ]; then
  exec env PERSONA_XCODE_SLOT_HELD=1 "$XCODE_RUNNER" bash "$PWD/scripts/release/release.sh" "$@"
fi
if [ -n "${PERSONA_RELEASE_SOURCE:-}" ]; then
  echo "Using the staged Apple release source and its Meta-specific resolved package input: $PERSONA_RELEASE_SOURCE"
  cd "$PERSONA_RELEASE_SOURCE"
fi
_env=$(python3 scripts/persona_config.py env) || exit $?
eval "$_env"; unset _env
python3 scripts/persona_config.py xcconfig
# A TestFlight / App Store build must name the push relay, or a phone that installs it makes every hub without its own
# APNs key drop its relay and stop pushing (#25892): stop before the archive, and check the archived App below.
python3 scripts/release/check_push_relay.py config
native/app-core/scripts/build-apple.sh
echo "Building with $(xcodebuild -version | head -1) (config \"xcode\" picks another, docs/operations/config.md)"
# No private values in what is about to ship from this tree (CLAUDE.md).
python3 scripts/privacy_check.py
# The App ID must have every capability the entitlements need and the App Store profiles must be current, or the export
# fails after a ten-minute archive (a new entitlement invalidates them, docs/operations/release.md "entitlements"). Needs the API key.
if [ -f "${ASC_KEY_PATH:-}" ]; then python3 scripts/release/asc_signing.py --check >/dev/null; fi
# Export the ipa and check it like NO_UPLOAD does, then upload it with asc instead of xcodebuild.
EXPORT_ONLY="${NO_UPLOAD:-}"
if [ "${UPLOADER:-}" = asc ]; then
  # Stop on a missing key now, not after a ten-minute archive.
  [ -n "${NO_UPLOAD:-}" ] || python3 scripts/release/asc_cli.py check >/dev/null
  EXPORT_ONLY=1
fi
OUT=build-release
BUILD="${1:-$(date +%Y%m%d%H%M)}"
# Keep every archive where Xcode Organizer looks, so each version's dSYMs stay around for symbolicating crashes.
ARCHIVE="$HOME/Library/Developer/Xcode/Archives/$(date +%Y-%m-%d)/Persona $BUILD.xcarchive"
AUTH=()
if [ -n "${ASC_KEY_PATH:-}" ] && [ -f "$ASC_KEY_PATH" ]; then
  AUTH=(-allowProvisioningUpdates -authenticationKeyPath "$ASC_KEY_PATH" -authenticationKeyID "$ASC_KEY_ID" -authenticationKeyIssuerID "$ASC_ISSUER_ID")
fi

mkdir -p "$OUT"
cd apple
# The whole project, whatever the shell exported: the switch that leaves the watch app and the share extension out is for
# sim.sh's development builds only (apple/lean-dev-build.yml).
unset PERSONA_LEAN_DEV_BUILD
xcodegen generate -q
cd ..

# Package.resolved is a pinned superset that includes the opt-in Meta SDK. Do not let an optional overlay rewrite its
# originHash or pins in the tracked worktree; with the pin already present, both configurations use the same resolved file.
xcodebuild -project apple/Persona.xcodeproj -scheme Persona -configuration Release \
  -destination 'generic/platform=iOS' -archivePath "$ARCHIVE" -derivedDataPath "$OUT/DerivedData" \
  -disableAutomaticPackageResolution \
  CURRENT_PROJECT_VERSION="$BUILD" ${AUTH[@]+"${AUTH[@]}"} clean archive | grep -E "error:|ARCHIVE (SUCCEEDED|FAILED)"

APP="$ARCHIVE/Products/Applications/Persona.app"
WATCH="$APP/Watch/Persona.app"
# Placeholder purpose strings get the build rejected automatically: stop before uploading.
python3 scripts/release/check_bundle_strings.py "$APP"
if [ -d "$WATCH" ]; then python3 scripts/release/check_bundle_strings.py "$WATCH"; fi
# Anyone with the TestFlight public link can install the build: no hub address, host, email or path of this person in it.
python3 scripts/release/check_bundle_privacy.py "$APP"
python3 scripts/release/check_push_relay.py bundle "$APP"
# Siri / Shortcuts only see the intents if their metadata was extracted at build time.
[ -f "$APP/Metadata.appintents/extract.actionsdata" ] || { echo "missing AppIntents metadata in $APP"; exit 1; }
# Release must not contain the DEBUG-only simulator switches (apple/Persona/App/PersonaApp.swift and the pages they open),
# listed one per line in scripts/release/debug_switches.txt, nor the runtime CLI (apple/Persona/Debug/,
# docs/operations/runtime-cli.md): its switches, its type, the accessibility hooks it turns on. One read of all of
# `strings`: piped into `grep -q` under pipefail, an early match passed (#10616, #10654).
python3 scripts/release/debug_switches.py check "$APP/Persona"

# Every bundle signed with its target's keychain groups (the app shares the Live Activity's persona with PersonaWidgets,
# the push key with PersonaNotify): build 92 shipped without them (docs/operations/release.md "entitlements").
python3 scripts/release/entitlements.py check "$ARCHIVE"
# An iPhone app on a Mac must not strongly bind a symbol the Mac's frameworks lack (dyld stops before app code).
python3 scripts/release/check_mac_imports.py "$APP/Persona"
# Static archives linked without -force_load can silently drop cross-file Swift conformances such as
# MarkdownUI.BlockNode: SwiftUI.View (#17178), causing swift_getAssociatedTypeWitnessSlow to abort at runtime.
python3 scripts/release/check_swift_conformances.py "$APP/Persona"
# The archive's debug symbols to the Sentry-compatible backend that symbolicates the apps' crash reports, when this
# machine's environment names one (PERSONA_SYMBOLS_*, docs/operations/release.md "Debug symbols"); not for NO_UPLOAD
# builds, and a release goes on when the upload fails.
[ -n "${NO_UPLOAD:-}" ] || python3 scripts/release/upload_symbols.py "$ARCHIVE" || echo "warning: the debug symbols were not uploaded (see above)" >&2

OPTS_DIR=""
IPA_DIR=""
cleanup() {
  [ -z "$OPTS_DIR" ] || rm -rf "$OPTS_DIR"
  [ -z "$IPA_DIR" ] || rm -rf "$IPA_DIR"
}
trap cleanup EXIT

_tmpdir="${TMPDIR:-/tmp}"
OPTS_DIR="$(mktemp -d "${_tmpdir%/}/persona-export.XXXXXX")"
unset _tmpdir
OPTS="$OPTS_DIR/export-options.plist"
if [ -n "$EXPORT_ONLY" ]; then
  (umask 077 && python3 scripts/persona_config.py export-options "$OPTS" export)
  rm -rf "$OUT/export"
else
  (umask 077 && python3 scripts/persona_config.py export-options "$OPTS" upload)
fi
# The archive itself is signed automatically with a development profile (that is why its aps-environment reads
# `development`); this step re-signs both bundles with the App Store profiles, which is where the shipped binary gets
# aps-environment=production.
xcodebuild -exportArchive -archivePath "$ARCHIVE" -exportOptionsPlist "$OPTS" -exportPath "$OUT/export" ${AUTH[@]+"${AUTH[@]}"} \
  | grep -E "error:|EXPORT (SUCCEEDED|FAILED)|Upload"
rm -rf "$OPTS_DIR"
OPTS_DIR=""

if [ -n "$EXPORT_ONLY" ]; then
  # Check the binary that would have been uploaded: re-signed entitlements must carry production push.
  IPA_DIR="$PWD/$OUT/ipa"
  rm -rf "$IPA_DIR"
  unzip -o -q "$OUT/export/Persona.ipa" -d "$IPA_DIR"
  if ! codesign -d --entitlements :- "$IPA_DIR/Payload/Persona.app" 2>/dev/null | grep -q "<key>aps-environment</key><string>production</string>"; then
    echo "aps-environment is not production in the exported ipa:" >&2
    codesign -d --entitlements :- "$IPA_DIR/Payload/Persona.app" 2>/dev/null >&2
    exit 1
  fi
  rm -rf "$IPA_DIR"
  IPA_DIR=""
  python3 scripts/release/entitlements.py check "$OUT/export/Persona.ipa"
fi
if [ -z "${NO_UPLOAD:-}" ] && [ "${UPLOADER:-}" = asc ]; then
  python3 scripts/release/asc_cli.py builds upload --ipa "$OUT/export/Persona.ipa" --build-number "$BUILD" --output table
fi
git tag -f "testflight/$BUILD" >/dev/null 2>&1 || true
if [ -n "${NO_UPLOAD:-}" ]; then
  echo "Build $BUILD archived and exported to $OUT/export (not uploaded)."
else
  echo "Build $BUILD uploaded. It appears in App Store Connect → TestFlight in ~10–30 min (python3 scripts/release/asc_testflight.py wait 45 $BUILD)."
fi

# The same release of personad for anyone to install (publish.sh, docs/operations/release.md "Publishing personad"), versioned with this
# build's number. Not with NO_UPLOAD or NO_PUBLISH, nor when the config has no publish.site_url.
if [ -z "${NO_UPLOAD:-}" ] && [ -z "${NO_PUBLISH:-}" ] && [ -n "${PERSONA_PUBLISH_URL:-}" ]; then
  VERSION="$(git describe --tags --match 'v[0-9]*' --always --dirty 2>/dev/null || echo dev)-$BUILD" ./scripts/release/publish.sh
fi
