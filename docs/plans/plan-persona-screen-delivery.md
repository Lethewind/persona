# Plan: Persona Screen delivery for Windows (hub-installed helper)

Issue: #36139. The design was agreed before implementation; this file is the written record the implementation plan
is built from.

## Problem

A Windows computer that runs Persona Link can offer the live-screen hardware video channel only when
`persona-screen.exe` is on disk. The node looks for it next to its own executable, in `~/.persona/bin`, or at
`PERSONA_SCREEN_HELPER` (`server/internal/modules/screen-share/nodescreen/screenhelper_stream.go`). Nothing builds
that binary in the release, ships it, or installs it, so a fresh install has no video channel until someone
cross-compiles the helper by hand and copies it over.

The `screen-share` module is already on by default (its manifest declares no opt-in), so the missing piece is
delivery, not enablement.

## Goals

- The release builds and publishes the Windows helper.
- A Windows node that is online with the module on installs the helper by itself and keeps it current.
- The hub and the node agree on what is installed, so "missing" and "outdated" are distinguishable from "managed by
  the user".
- The change respects the repository's guards: no growth of the `internal/node` root package
  (`TestRootPackageSizeOnlyShrinks` in `server/internal/archguard`), no new flat child package under
  `internal/node`, and no new module.

## Non-goals

- Windows arm64 builds of the helper (amd64 only in this plan; the release script skips arm64 with a note).
- Changing `persona-link install`: once paired, the hub installs the helper, so the installer needs no new step.
- Signing the helper. Windows release downloads are not Authenticode-signed today; the manifest's sizes and hashes
  are the integrity check.
- A video session that works without a VNC server, input injection and clipboard. Those are separate sub-projects
  that build on the delivery this plan defines.

## What already exists (reused, not rebuilt)

- The helper crate `native/persona-screen` (capture, NV12 conversion, Media Foundation encode, the video wire).
- Helper-program delivery for the iPhone bridge: the manifest's `helpers` group and `HelperPrograms` in
  `server/internal/update/manifest.go`, the hub-side lookup `HelperDownload` in
  `server/internal/devices/helpers.go`, and the node-side installer
  `server/internal/modules/phone-extra/iphone/install.go` (download, verify, run-and-self-identify, atomic install
  into the persona bin directory).
- The release pattern for a Rust helper: `native/iphone-bridge/release.sh`, called from
  `scripts/release/publish.sh`; a platform the build machine cannot build is skipped with a note and the release
  goes on.

## Design

### 1. Release artifact

- Add a release script to `native/persona-screen` with the same shape as `native/iphone-bridge/release.sh`:
  `release.sh <out dir> [<os>/<arch> ...]`, default platform `windows/amd64`, output
  `persona-screen-windows-amd64.exe`.
- Build target `x86_64-pc-windows-gnu` with mingw-w64 (the toolchain the real-machine verification used). Apply
  `--remap-path-prefix` so no build-machine path is embedded, as the bridge script does.
- If cargo, the target or the mingw linker is missing, print a `note:` line, report the platform as skipped and
  exit 0. A release is never blocked by a missing helper toolchain.
- Add a `version` subcommand to the helper that prints `persona-screen <version> (wire 1)`. `release verify`
  runs a helper for the build machine's own platform and expects that line; the node-side installer uses the same
  output to confirm a freshly downloaded binary before swapping it in.
- `scripts/release/publish.sh`: add `persona-screen` to the artifact-name allowlist and to the gzip loop, and
  call the new release script next to the bridge build.
- `server/internal/update/manifest.go`: add `persona-screen` to `HelperPrograms`. The manifest builder already
  strips `.exe` from helper names, so the manifest key is `helpers.persona-screen["windows-amd64"]` with the
  archive's size and sha256 and the unpacked binary's sha256.
- `scripts/release/check_bundle_privacy.py`: add `persona-screen` to the program-name pattern it scans.

### 2. Hub-to-node install call

- New node method `screen.helper_install` with the same parameter shape the iPhone bridge already receives:
  `{urls: [..], size, sha256, binary_sha256}`. The hub resolves the addresses with the existing `HelperDownload`
  (`dl/<version>/` first, then `latest.json`), so no new lookup path is introduced.
- The implementation lives in the screen-share module behind an optional `screenport.HelperInstaller` capability
  (`server/internal/node/screenport/media.go`). It is kept out of `Media` so existing implementations and test doubles
  do not change and the node root package's line ratchet is untouched.
- The `internal/node` root package forwards `screen.*` methods today with one case per method in
  `server/internal/node/node.go` and thin wrappers in `server/internal/node/modules.go`. Adding a case there
  would grow a root package whose line ratchet has no headroom. Instead the forwarding moves into
  `internal/node/screenport` as one generic entry point (`screenport.ScreenMethod`), and the root package keeps a
  single forwarder (`screenMethod`). `handleMethod`'s switch keeps the two labels it has, `screen.dial` and
  `screen.phone`: its labels are a frozen list, so `screen.helper_install` is registered in the node's method table
  with `nodeRPC` in `server/internal/node/modules.go` instead, which is consulted before that switch and reaches the
  same forwarder. The root package ends with no more lines than it has today.

### 3. Node-side install

In the screen-share module, modelled on `server/internal/modules/phone-extra/iphone/install.go`:

1. Validate the request: at least one `http(s)` URL, size within a cap (128 MiB, as the bridge uses), both hashes
   well-formed.
2. Try the URLs in order: download to a hidden temp file in the target directory, check the archive's size and
   sha256, gunzip it, check the unpacked binary's sha256.
3. Run the unpacked binary's `version` and require it to start with `persona-screen ` (the bridge's
   run-and-self-identify step). On Windows this needs no extra permission: the node runs in the signed-in session.
4. Rename it into place at `~/.persona/bin/persona-screen.exe` (one rename, so a running file is never half
   replaced). If the rename fails because a stream is using the file, answer `busy`; the hub retries later.
5. Write a sidecar file next to it with `{sha256, version, installed_at}`; the status report reads it.

Anything that fails verification is deleted and nothing is left half-written.

### 4. Status reporting

- `proto.ScreenVideo` (`server/internal/proto/computer.go`) gains an optional `helper` member: a small struct
  with `version`, `sha256` and `managed` (`"hub"` or `"external"`). It is a typed sub-struct, not a bare
  string, so the contract packages keep their "no weak fields" rule.
- The module's status provider fills it: `managed: "external"` with the binary's own version and sha256 when
  `PERSONA_SCREEN_HELPER` names one, otherwise what the sidecar records, otherwise absent (no helper).
- The field rides the existing `desktop.status` answer; the hub already asks for it on connect and on refresh, and
  `Machine.desktop` is passed through to the clients unchanged.

### 5. Hub trigger

In `server/internal/extmgr/desktop.go`, after `refreshDesktop` stores what the node reported:

- Act only when the machine is Windows, online, and the `screen-share` module is on.
- Skip when the status says `managed: "external"`; the user owns that binary.
- Install when the status has no helper, or when its sha256 differs from the manifest's `binary_sha256` for the
  node's platform. A binary that sits in the managed directory without a sidecar file (copied there by hand) counts
  as outdated and is replaced; only `PERSONA_SCREEN_HELPER` marks a binary the hub must not touch.
- Skip, and record why, when the release source has no helper for that platform
  (`devices.ErrNoHelper` / `ErrNoHelperSource` from `HelperDownload`).
- Rate limit per machine: one install in flight; after a failure wait 10 minutes; after three consecutive failures
  stop and leave the error visible until the user retries or the node reconnects.
- Expose the install state on the machine's desktop status (`installing`, `installed`, `failed` with the
  reason) and a manual action that forces a reinstall.
- An older node answers "unknown method": the hub records `unavailable` and re-checks at the 10-minute cadence,
  never giving up on it, so a node that gains the method later gets the helper.

### 6. Failure modes

| Failure | Node | Hub |
| --- | --- | --- |
| No helper build for the platform in the release | not called | status `unavailable`, re-checked every 10 minutes, never given up on |
| Download or verification fails | temp files deleted, error returned | `failed` with the reason, backoff |
| Target file in use by a live stream | `busy`, nothing changed | retry after the backoff |
| `PERSONA_SCREEN_HELPER` set | `externally_managed` | skips the machine |

### 7. Security and privacy

- Downloads use the release source's HTTPS and are accepted only if they match the manifest's size, archive sha256
  and binary sha256. No new trust anchor is introduced (no signing today).
- The installer rejects non-`http(s)` URLs and archives over the cap.
- The release script remaps build paths so binaries carry no local paths; the existing privacy scan covers the new
  program name.

### 8. Tests and validation

- Rust: the `version` subcommand output; the release script's skip-with-note path when the toolchain is absent.
- Go: the manifest lists `persona-screen` for `windows-amd64`; the node installer (hash mismatch, bad URL
  scheme, oversize archive, self-identification failure, successful atomic install, `busy` on a locked target,
  external override); the generic `screen.*` forwarder, the node-root line ratchet and the child-package ceiling;
  the hub trigger (missing installs, current skips, external skips, module off skips, no-build skips, backoff).
- Release scripts: the Python tests for `scripts/release/publish.sh` and the manifest learn the new artifact name.
- Real machine: on `itx`, with a hub whose release source serves a real build, confirm the node installs the helper
  by itself, that `desktop.status` reports it, and that a second attempt is a no-op.

### 9. Delivery order

1. Release side (helper `version`, release script, publish and manifest wiring, privacy pattern).
2. Node side (installer, status field, generic `screen.*` forwarder).
3. Hub side (trigger, rate limit, status, manual action).
4. Docs.

Each step is its own commit on the issue's branch and keeps the guards green.

## Decisions recorded

- Delivery reuses the helper-program channel rather than embedding the binary in `personad` (which would change
  the release build order and the embed budget) or extending `persona-link install` (which would not cover machines
  that are already installed).
- The installer lives in the screen-share module and the forwarder in `internal/node/screenport`; no new package
  and no new module, because the node flat-child ceiling and the internal package inventory both refuse them.
- amd64 only for now; arm64 is a follow-up when a build target is available.

## References

- `native/persona-screen`
- `native/iphone-bridge/release.sh`
- `scripts/release/publish.sh`
- `scripts/release/check_bundle_privacy.py`
- `server/internal/update/manifest.go`
- `server/internal/devices/helpers.go`
- `server/internal/modules/phone-extra/iphone/install.go`
- `server/internal/modules/screen-share/nodescreen/screenhelper_stream.go`
- `server/internal/node/screenport/media.go`
- `server/internal/node/node.go`
- `server/internal/node/modules.go`
- `server/internal/extmgr/desktop.go`
- `server/internal/proto/computer.go`
- `server/internal/archguard`
- `docs/operations/windows.md` "Persona Screen: the hardware video channel"
- `docs/operations/node-update.md` "Node packages"
