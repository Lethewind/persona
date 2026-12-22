# 2D Avatar (avatar2d)

A Go service that draws a talking 2D avatar on the hub CPU. Connect [Realtime Voice](../voice/README.md) to its loopback launch endpoint. The service follows the reply audio, animates the character pack at 25 fps and publishes constrained-baseline H.264 and Opus to LiveKit. While the user speaks it shows the nonverbal reactions the voice extension sends (avatar controls `listen.v1`), corrected, capped and thinned out by the pack's temperament; see [Listening motions](../../docs/extensions/avatar2d.md#listening-motions-listenv1). A geometric placeholder is available until you choose a pack. While calls are in progress it reports them to the hub (`host.busy`), so automatic upgrades wait until the last call ends.

See the [extension guide](../../docs/extensions/avatar2d.md) for installation, the service key, settings, uploads, privacy and troubleshooting. The voice extension must share the hub's loopback network. The sandbox cannot selectively expose the listener and WebRTC media: for a file install, use `personad extension sandbox avatar2d off` only after reviewing the package. The service listens on `127.0.0.1:18790` by default. The management socket is private to the hub.

## Video codec

OpenH264 Video Codec provided by Cisco Systems, Inc.

No video encoder binary is bundled. When **启用 OpenH264 视频编码** (`openh264_enabled`, on by default) is enabled, first startup downloads only the [official Cisco OpenH264 2.7.0 library](https://github.com/cisco/openh264/releases/tag/v2.7.0) from `https://ciscobinary.openh264.org/`. The extension verifies SHA-256 before and after decompression, then stores the library in `openh264/` in its data directory. On every subsequent startup the cached library is verified before it is loaded. Turn the setting off to prevent both download and use, or back on to resume. The [complete Cisco licence and AVC conditions](assets/OPENH264.txt) apply; coverage is not unconditional, especially for remunerated uses. See also the [third-party notices](assets/THIRD_PARTY.txt).

For offline setup, obtain the matching `.bz2` directly from Cisco, unpack it, then set **本机 OpenH264 动态库路径** (`openh264_path`) to the absolute path of the unpacked file. The same [pinned hashes](internal/codec/download.go) apply. A bad local path never triggers a download. If disabled, offline without a copy, or unable to verify or load the file, the extension shows the reason in `/health`, `avatar2d_status` and the packs page, and refuses calls. Correct the setting or remove a damaged cached copy and retry. Linux requires glibc 2.28 or later and the standard C++ runtime. Releases target Linux and macOS on amd64 and arm64.

## Pack importer

Run the platform executable from `bin/` (shown as `avatar2d` below). Import and validation do not start the service or fetch a codec.

```sh
avatar2d import --base base.png --sprites sprites --rects rects.json \
  --out pack --id demo --label Demo --preview sheet.png
avatar2d import --check pack --preview checked.png
```

`--base`, `--sprites`, `--rects` and `--out` build a rig2d-pack v1 directory. Cropped sprites and full-canvas layers are accepted. `--id` and `--label` override layout metadata. The importer derives a rig from eye and mouth positions; `--rig overrides.json` merges overrides. `--preview` writes a contact sheet outside the output pack. `--force` replaces an existing pack; leave it off to avoid overwriting. `--check` validates an existing directory, including its checksums if present. Zip the resulting directory for upload, or point `pack_path` at it.

## Development

Build with Go 1.27.1 or later. Keep the Opus dependency compatible with the toolchain specified in `pluginkit/go.mod`. The program calls the verified Cisco library through purego without cgo. `internal/rig` implements validation, framing, resampling, motion, visemes and rendering. `internal/listen` corrects, filters and compiles listening motions. `internal/store` manages versioned imports; `internal/ui` provides the packs page and read-only tools. The service, LiveKit sessions and extension protocol run in the same process.

```sh
go test ./...
go vet ./...
CGO_ENABLED=0 go build -o avatar2d .
```

Tests run offline. Set `AVATAR2D_TEST_OPENH264` to a matching local Cisco library to include the native encoder smoke test. `TestCallCost` measures what one call costs without a network: it replays a few minutes of synthetic speech with replies, pauses and expressions through the media loop at 25 fps, including Opus and H.264, and reports cores per call, per-frame P50/P95 and the start-up self-test's estimate:

```sh
AVATAR2D_BENCH_SECONDS=180 AVATAR2D_BENCH_OPENH264=/abs/libopenh264-2.7.0-linux64.8.so \
  AVATAR2D_BENCH_PACK=/abs/pack go test -run '^TestCallCost$' -count=1 -v -timeout 30m .
```

Leave out `AVATAR2D_BENCH_PACK` for the placeholder. Run it with the machine otherwise idle: per-frame cost depends on how busy the rest of the machine keeps the CPU. From the repository root run `scripts/ci.sh pkg avatar2d` to check and package all targets.
