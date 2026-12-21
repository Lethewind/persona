# Persona Screen (Rust)

The capture-and-encode helper for persona's live-screen hardware video channel
(docs/extensions/computer-use.md, "Live screen video (#3954)"). On a Mac the same job is done by the Swift helper in
`apple/PersonaLink/Sources/PersonaScreen` (ScreenCaptureKit + VideoToolbox); this crate is its Windows counterpart:
DXGI desktop duplication with Windows.Graphics.Capture and GDI as fallbacks, the D3D11 video processor for scaling
and NV12 conversion, and a Media Foundation hardware encoder (H.264 High, HEVC Main where the GPU offers one), all
speaking the same video wire
(`spec/fixtures/screen-video`).

The node starts it for one stream with a loopback address and a one-time token, and joins its connection to the
pair's screen session (`server/internal/modules/screen-share/nodescreen/screenhelper_stream.go`).

## Layout

| Module | What it is |
| --- | --- |
| `wire` | The framed messages, a streaming parser and the bodies both sides agree on. Replays the shared fixtures. |
| `plan` | Codec, size, frame rate and bitrate from a client's start/update; the configuration gate; the once-a-second check. |
| `rate` | Bandwidth adaptation from receiver reports (queueing delay over a 10 s floor, cuts, skips, raises, tiers). |
| `refinement` | Idle refinement: re-encoding a still screen at a boosted bitrate while the link is calm. |
| `timing` | The per-second medians the connection stats show. |
| `session` | The frame loop that ties a capture backend and an encoder backend to those decisions. |
| `capture` | The capture trait, a synthetic source for tests, and `capture::dxgi`, `capture::wgc` and `capture::gdi` for Windows (tried in that order). |
| `encode` | The encoder trait, a fake encoder for tests, and `encode::mf` for Windows. |
| `annexb` | Annex B to length-prefixed NAL units; parameter sets. |
| `args` | Command line: `--connect <host:port> --token <t>`, `--preflight`, `--diagnose`, `--bench <seconds>`, `--codec <name>`, `--window`, `--display <n>`, `--fake`, `version`. |
| `bench` | `--bench`: capture and encode for a while on this machine and print codec, size, frames, bitrate, the capture and encode medians and whether it paused. The one-command check on a real Windows machine. |

Everything except `capture::dxgi` and `encode::mf` is portable and has no clock or I/O of its own, so the tests drive
it on any host.

## Checking a Windows machine

Run the helper from the signed-in user's interactive session:

```sh
persona-screen.exe --diagnose            # adapters, outputs, monitors, capture items
persona-screen.exe --preflight           # screen_recording: granted|missing, codecs: ...
persona-screen.exe --bench 10            # capture, convert and encode for ten seconds, then report
persona-screen.exe --bench 10 --codec h264
persona-screen.exe --bench 10 --window   # capture a window of the helper's own with Windows.Graphics.Capture
                                          # instead of a display (the bench animates it, so frames keep coming)
```

`--diagnose` says when no display is attached to the desktop. That is a headless machine: `EnumDisplayMonitors` still
reports a placeholder monitor, but nothing is composed onto it, so every backend reads black.

## Build and test

```sh
cargo test                                   # the portable core, on any host
cargo check --target x86_64-pc-windows-msvc  # the Windows backends (needs the target's standard library)
cargo build --release --target x86_64-pc-windows-msvc   # the binary (needs the Windows SDK linker)
```

The node looks for `persona-screen.exe` next to its own executable and in `~/.persona/bin`; `PERSONA_SCREEN_HELPER`
names one explicitly. Without it `screen.dial` answers `video_unavailable` and the client keeps the VNC picture.

## The `version` subcommand

`persona-screen version` prints one line and exits 0:

```sh
persona-screen.exe version     # persona-screen 0.1.0 (wire 1)
```

The version is the crate's own (`CARGO_PKG_VERSION`) and the number in parentheses is
`persona_screen::wire::PROTOCOL_VERSION` (`src/wire.rs`), the video wire this build speaks. The node runs it on a freshly
downloaded binary before swapping it in (`server/internal/modules/screen-share/nodescreen/screenhelper_install.go`):
the line must name `persona-screen` and carry the wire number that node speaks, or the build is refused as a
`bad_helper`.

## The release script

`release.sh <out dir> [<os>/<arch> ...]` writes `<out dir>/persona-screen-windows-amd64.exe` for
`scripts/release/publish.sh`, which gzips it into the release as `persona-screen-windows-amd64.exe.gz`. The default
platform is `windows/amd64`; another platform is skipped with a `note:` line. The build needs cargo, the Rust target
`x86_64-pc-windows-gnu` and the mingw-w64 linker `x86_64-w64-mingw32-gcc`; a machine without them skips the platform
with a `note:` line and exits 0, so a release is never blocked by a missing helper toolchain. The last line is
`SCREEN-RELEASE: <n> built, <m> skipped`, with `, <k> failed` appended when a build failed; a run that ends before the
builds prints no such line at all, and the caller must treat a missing one as a failure. A build that could run and
failed exits 1, and the caller must not swallow that. The build goes to a target directory outside the checkout and
outside `$HOME`, and this computer's paths are remapped out of the binary
(`scripts/release/check_bundle_privacy.py` scans the release for them).

## Status

- The portable core is covered by tests, including a replay of `spec/fixtures/screen-video/messages.json` and ports
  of the Swift behaviour tests (rate control, refinement, timing, capture plan).
- The Windows backends type-check for `x86_64-pc-windows-msvc` and build for `x86_64-pc-windows-gnu`. On a real
  Windows 11 machine (RTX 3080 Ti, driver 32.0.16.1656) `--diagnose` and `--preflight` ran, and `--bench 10` captured,
  converted and hardware-encoded 1080p at about 11 fps for both HEVC and H.264 (encode 8-11 ms a frame).
- That machine's desktop had no display attached (a headless desktop behind a remote-access virtual display), so its
  pictures were black: the DXGI and Windows.Graphics.Capture paths have not yet been seen capturing real pixels.
- Limits, by design: the helper runs in the signed-in user's session with no administrator rights. It cannot read the
  secure desktop (UAC prompts, the lock screen, Ctrl+Alt+Del): `DuplicateOutput` answers `E_ACCESSDENIED` there and
  the helper pauses with `locked` until the session comes back. Input, clipboard and the fallback picture stay on
  RFB (the VNC server).
