# Persona Terminal VT

Persona Terminal VT is a headless terminal parser and viewport snapshot library for Persona client developers.
It wraps pinned libghostty-vt with a C11 API and an Android JNI bridge. The Apple package and Android module
that consume these artifacts are delivered separately.

## Building

Use Python 3.10 or later and a host with Bash, curl, tar and patch: macOS, Linux, or Windows x86-64 in Git Bash for
the Android and host builds (`docs/android/android.md`, "Windows host"). The [lock file](upstream.json) pins
Ghostty, Zig for all supported toolchain hosts, and Android NDK r29. The Zig build uses ReleaseSmall,
SIMD disabled, stripping enabled and two jobs by default. Android builds retain native symbols
until the packaging step and use the same pinned dependencies and optimization.

| Command | Outputs and prerequisites |
| --- | --- |
| `scripts/build-host.sh [output_dir]` | `libpersona_terminal_vt.a` and host JNI `.dylib`, `.so` or, on Windows, `.dll` under `build/host`. Requires Clang (on Windows the pinned Zig's `zig cc`, for `x86_64-windows-gnu`), JDK 21, and `readelf` on Linux to validate libc allocator imports. The script checks `JAVA_HOME` first and Homebrew `openjdk@21` on macOS. |
| `scripts/build-apple.sh [--simulator] [--output DIR]` | `PersonaTerminalVTC.xcframework` with arm64 iOS, arm64 iOS simulator and arm64 macOS on macOS. Linux produces the two iOS slices with a portable writer. The default is `apple/Packages/PersonaTerminalVT/build/PersonaTerminalVTC.xcframework` from the repository root. `--simulator` produces a simulator-only bundle. |
| `scripts/build-android.sh [output_dir] [symbols_dir] [reports_dir]` | Default outputs under `build/android`, `build/android-symbols` and `build/android-reports`. Set `ANDROID_NDK_HOME` or select the pinned NDK through `ANDROID_HOME`. The default `PERSONA_ANDROID_ABIS` is `arm64-v8a x86_64`. |

Apple builds use Xcode on macOS. On Linux, point `APPLE_BUILD_SDK_ROOT` at imported iPhoneOS and
iPhoneSimulator SDKs in Xcode's directory layout, or set `sdk_root` in
`${XDG_CONFIG_HOME:-~/.config}/apple-build/config.json`. The script sets `PERSONA_TERMINAL_VT_APPLE_SDK`
to the resolved SDK path for each slice's Ghostty build. The Apple defaults are iOS 18.0 and macOS 15.0.
`IPHONEOS_DEPLOYMENT_TARGET` and `MACOSX_DEPLOYMENT_TARGET` override them. On macOS the build
force-loads every archive into a C program and checks that libSystem is its only dynamic dependency.
It compares the portable writer's iOS slice files and SHA-256 hashes and parsed plist metadata with Xcode output
using the same input archives.

Android links against API 30 and produces separate unstripped and stripped copies for each requested ABI.
The build checks every ELF `LOAD` alignment for exactly `0x4000` and checks dynamic dependencies in both copies.
`abi-sizes.json` records sizes, hashes, alignments and `NEEDED` entries. The report directory also includes
the raw `llvm-readelf` output.

### Shared cache and offline CI

- `PERSONA_TERMINAL_VT_CACHE` defaults to `~/Library/Caches/persona/terminal-vt` on macOS,
  `${XDG_CACHE_HOME:-~/.cache}/persona/terminal-vt` on Linux and `%LOCALAPPDATA%\persona\terminal-vt` on Windows. Set it to `0` to disable shared reuse.
  Pinned input archives remain available for offline compilation. Each artifact family keeps its newest
  three content keys.
- `PERSONA_TERMINAL_VT_OFFLINE=1` disables downloads. The build fails on a missing or invalid input archive.
- `PERSONA_TERMINAL_VT_JOBS` accepts an integer from `1` through `16` and defaults to `2`.
- Build staging uses `TMPDIR` when set and the ignored build directory otherwise.
  When set, use a writable `TMPDIR` for the run.

Seed the cache on a connected worker of the same host OS and architecture. Verify the Android NDK or Apple SDK
and install the host JDK separately as appropriate. Restore the `inputs` subtree on the offline worker.
You can omit the `artifacts` subtree to force fresh compilation. To seed from archives carried into an
isolated environment, run `prefetch --archives DIR` with the official filenames from the lock file.

```sh
export PERSONA_TERMINAL_VT_CACHE=/absolute/path/to/terminal-vt-cache
python3 -B native/terminal-vt/scripts/build_support.py prefetch

# In the offline job, after restoring the cache at the same or a new path.
export PERSONA_TERMINAL_VT_OFFLINE=1
native/terminal-vt/tests/run-tests.sh
native/terminal-vt/scripts/build-apple.sh
native/terminal-vt/scripts/build-android.sh
```

The helper verifies the official tarballs by size and SHA-256 before extraction, applies the ordered local
patches and passes the unpacked official dependency bundle to Zig via `--system`. Every Zig build runs
in system package mode, with network package fetching disabled even during a connected run.

## C ABI and lifetime

The public entry points are in [persona_terminal_vt.h](c/persona_terminal_vt.h). ABI version is 1.
A handle is a nonzero opaque integer. Creation returns zero on failure. Other terminal operations return
`0` on success, `-1` for invalid arguments or handles and `-2` for an upstream, allocation or serialization
failure. A destroy invalidates the handle immediately. Operations that already acquired it may complete.
Feed writes to each terminal must arrive in stream order. Resize preserves terminal state and reset clears
the parser, viewport and scrollback while preserving geometry and the scrollback limit. Scrollback is
counted in physical lines and pruned by Ghostty at page boundaries.

A successful snapshot returns one buffer owned by the caller. Release it with
`persona_terminal_vt_buffer_free`. With `ack_clean=0`, changes remain pending for subsequent snapshots.
A successful acknowledged snapshot consumes the pending render damage. A failed serialization or JNI
delivery retains damage for retry. If feeding succeeded before delivery failed, retry with a snapshot
alone to avoid applying the input twice. A failed Ghostty render update may require a full snapshot on retry.

## Snapshot wire format v1

Every integer is unsigned and little-endian. Records are packed with no implicit padding, and the sections
appear in this order.

1. Fixed 40-byte header.
2. Dirty row table, with `rowCount` records of 12 bytes each.
3. Cell array, with `cellCount` records of 28 bytes each.
4. Hyperlink table, with `linkCount` records of 8 bytes each.
5. UTF-8 byte pool, `poolLength` bytes with no terminators.

| Header offset | Type | Meaning |
| --- | --- | --- |
| 0 | 4 bytes | ASCII `PTVT` |
| 4 | u16 | Format version, 1 |
| 6 | u8 | Global damage, `NONE=0`, `PARTIAL=1`, `FULL=2` |
| 7 | u8 | Alternate screen flag, 0 or 1 |
| 8, 10 | u16 each | Viewport columns and rows |
| 12, 14 | u16 each | Cursor column and row, zero-based. Both are zero when absent from the viewport. |
| 16 | u8 | Cursor visible flag, 0 or 1 |
| 17 | u8 | Cursor style, bar 0, block 1, underline 2, hollow block 3 |
| 18 | u16 | Reserved, zero |
| 20, 24, 28, 32 | u32 each | `rowCount`, `cellCount`, `linkCount`, `poolLength` |
| 36 | u32 | Reserved, zero |

Each row record contains three u32 fields in order, the zero-based viewport row, first cell index
and cell count. Rows are ascending and each listed row replaces the whole row. `FULL` includes every
row. `PARTIAL` includes rows with pending damage and can report metadata changes without row damage.
`NONE` contains no rows. The header always carries the current cursor and screen metadata.
The row table can represent every row in the u16 viewport.

| Cell offset | Type | Meaning |
| --- | --- | --- |
| 0 | u16 | Zero-based column |
| 2 | u8 | Cell width, continuation 0, narrow or blank 1, wide lead 2 |
| 3, 4 | u8 each | Foreground and background color tags |
| 5 | u8 | Reserved, zero |
| 6 | u16 | Style flags and underline style |
| 8, 12 | u32 each | Foreground and background values |
| 16 | u32 | Hyperlink ID, 0 for none, otherwise one-based into this snapshot's hyperlink table |
| 20, 24 | u32 each | Grapheme byte offset and byte length within the pool. Empty cells have length 0. |

Color tags are default (0, value 0), palette index (1, value 0–255) and RGB (2, value `0x00RRGGBB`).
Style bits 0–7 are bold, italic, faint, blink, inverse, invisible, strikethrough and overline, respectively.
Bits 8–10 hold underline style, none 0, single 1, double 2, curly 3, dotted 4 or dashed 5.
Other bits are reserved.

A hyperlink record is a u32 pool offset followed by a u32 byte length. Identical OSC 8 URI bytes share
one entry within a snapshot. Cells with invalid UTF-8 URIs have ID 0. Decoders must resolve links
within the same snapshot, check section lengths and bounds with overflow-safe arithmetic, and advance
by byte lengths, including for graphemes with combining marks.

## JNI contract

The bridge exports static methods on `persona.core.terminalvt.NativeTerminalVt`.

| Java method | JNI descriptor |
| --- | --- |
| `int nativeAbiVersion()` | `()I` |
| `long nativeCreate(int cols, int rows, int maxScrollback)` | `(III)J` |
| `void nativeDestroy(long handle)` | `(J)V` |
| `void nativeFeed(long handle, byte[] bytes, int offset, int length)` | `(J[BII)V` |
| `void nativeResize(long handle, int cols, int rows)` | `(JII)V` |
| `void nativeReset(long handle)` | `(J)V` |
| `byte[] nativeSnapshot(long handle, boolean ackClean)` | `(JZ)[B` |
| `byte[] nativeFeedAndSnapshot(long handle, byte[] bytes, int offset, int length, boolean ackClean)` | `(J[BIIZ)[B` |

`nativeFeedAndSnapshot` feeds bytes and returns a snapshot during a single call while holding the
terminal lock. It copies the requested input slice and returns one Java byte array. Invalid slices
throw `IndexOutOfBoundsException`, null input throws `NullPointerException`, invalid dimensions or
negative scrollback throw `IllegalArgumentException`, and invalid handles or native terminal
failures throw `IllegalStateException`. JVM allocation failures propagate through JNI and the bridge
only acknowledges the snapshot after copying it successfully to Java.

## Non-goals

This library covers VT output parsing and visible viewport snapshots. PTY/process management,
terminal input encoding, scrollback navigation, renderer and font integration, client packaging,
and UI behavior belong to their respective layers.
