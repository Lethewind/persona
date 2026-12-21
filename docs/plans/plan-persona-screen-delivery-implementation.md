# Persona Screen delivery for Windows: implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** the release builds `persona-screen.exe`, the hub hands a Windows node the download addresses and hashes, and
the node downloads, verifies and installs the helper by itself.

**Architecture:** reuse the helper-program delivery the iPhone bridge uses. The release lists the helper in the
manifest's `helpers` group; the hub resolves it with `HelperDownload` and passes `{urls, size, sha256, binary_sha256}` to
the node; the screen-share module downloads, verifies, self-identifies and atomically installs the binary into the
persona bin directory. The node root forwards `screen.*` methods through one entry point in `internal/node/screenport` so
the root package does not grow. The hub triggers the install from `refreshDesktop`.

**Tech Stack:** Rust (the helper crate; `x86_64-pc-windows-gnu` with mingw-w64), Go (hub and node), bash and Python
(release scripts and their tests).

## Global constraints

- Tests run on the Devbox (this session's build host), never on the Mac mini. Go: `source ~/persona-build/env.sh`.
  Python: `~/persona-build/venv313/bin/python`. Rust: `export PATH="$HOME/.cargo/bin:$PATH"; export CARGO_HOME=$HOME/persona-build/cache/cargo`.
- The `internal/node` root package must not gain lines: `TestRootPackageSizeOnlyShrinks` in
  `server/internal/archguard` holds it at the merge base.
- No new package under `server/internal/node/` and no new module.
- One issue (#36139), one branch (`feat/36139-persona-screen-delivery`), one PR. Every task ends with a commit that
  is gofmt-clean.
- Repository text is English.
- New artifacts: `persona-screen-windows-amd64.exe` and its `.gz`; manifest key
  `helpers.persona-screen["windows-amd64"]`.
- Helper `version` line: `persona-screen <semver> (wire <n>)` where `<n>` is `persona_screen::wire::PROTOCOL_VERSION`.

---

### Task 1: helper `version` subcommand

**Files:**
- Modify: `native/persona-screen/src/args.rs`
- Modify: `native/persona-screen/src/bin/persona-screen.rs`
- Test: `native/persona-screen/tests/args.rs`

**Interfaces:**
- Produces: `args::Mode::Version`; the binary's `version` argument prints one line and exits 0.

- [ ] **Step 1: write the failing test**

Append to `native/persona-screen/tests/args.rs`:

```rust
#[test]
fn version_is_a_mode_of_its_own() {
    assert_eq!(parse(&argv(&["version"])).unwrap().mode, Mode::Version);
}
```

- [ ] **Step 2: run it and watch it fail**

Run (Devbox, in `native/persona-screen`): `cargo test --test args version_is_a_mode_of_its_own`
Expected: FAIL to compile, no variant named `Version`.

- [ ] **Step 3: implement**

In `native/persona-screen/src/args.rs` add the variant to `pub enum Mode`:

```rust
    /// Print the helper's name, version and wire protocol version, then exit.
    Version,
```

In `parse` add `let mut version = false;` next to the other flags, the arm `"version" => version = true,` in the match,
and this block after the `preflight`, `diagnose` and `bench` checks (so an explicit mode flag still wins):

```rust
    if version && connect.is_none() && socket.is_none() {
        return Ok(Arguments { mode: Mode::Version, display, fake, codec, window });
    }
```

In `native/persona-screen/src/bin/persona-screen.rs` add the arm to `run`:

```rust
        Mode::Version => {
            println!("persona-screen {} (wire {})", env!("CARGO_PKG_VERSION"), persona_screen::wire::PROTOCOL_VERSION);
            0
        }
```

- [ ] **Step 4: run the tests**

Run: `cargo test`, then `cargo fmt --check`, then `cargo clippy --all-targets -- -D warnings`
Expected: all tests pass, no warnings.

- [ ] **Step 5: check the line**

Run: `cargo run --quiet -- version`
Expected: one line, `persona-screen 0.1.0 (wire 1)`.

- [ ] **Step 6: commit**

```bash
git add native/persona-screen/src/args.rs native/persona-screen/src/bin/persona-screen.rs native/persona-screen/tests/args.rs
git commit -m "feat(persona-screen): add a version subcommand"
```

---

### Task 2: release script for the helper

**Files:**
- Create: native/persona-screen/release.sh
- Test: scripts/release/test_persona_screen_release_script.py

**Interfaces:**
- Produces: the script native/persona-screen/release.sh, called as `release.sh <out dir> [<os>/<arch> ...]`, writing `<out dir>/persona-screen-windows-amd64.exe`;
  exit 0 with a `note:` line when the toolchain is missing; last line `SCREEN-RELEASE: <built> built, <skipped> skipped`.

- [ ] **Step 1: write the failing test**

Create scripts/release/test_persona_screen_release_script.py:

```python
#!/usr/bin/env python3
"""The Persona Screen release script builds what the machine can and never blocks a release."""
import os
import subprocess
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SCRIPT = ROOT / "native" / "persona-screen" / "release.sh"


class PersonaScreenReleaseScript(unittest.TestCase):
    def run_script(self, platform, home=None, path=None):
        with tempfile.TemporaryDirectory() as out:
            env = dict(os.environ)
            if home is not None:
                env["HOME"] = home
            if path is not None:
                env["PATH"] = path
            r = subprocess.run(["bash", str(SCRIPT), out, platform], capture_output=True, text=True, env=env)
        return r

    def test_missing_toolchain_is_a_note_not_a_failure(self):
        with tempfile.TemporaryDirectory() as empty_home:
            r = self.run_script("windows/amd64", home=empty_home, path="/usr/bin:/bin")
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn("note:", r.stdout + r.stderr)
        self.assertIn("SCREEN-RELEASE: 0 built, 1 skipped", r.stdout)

    def test_unknown_platform_is_skipped(self):
        r = self.run_script("plan9/amd64")
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn("SCREEN-RELEASE: 0 built, 1 skipped", r.stdout)


if __name__ == "__main__":
    unittest.main()
```

- [ ] **Step 2: run it and watch it fail**

Run: `python3 scripts/release/test_persona_screen_release_script.py`
Expected: FAIL, the script does not exist.

- [ ] **Step 3: write the script**

> **Implementation record.** The script printed in this step was the starting point. The committed
> `native/persona-screen/release.sh` was hardened through review: a neutral, uid-namespaced default target
> directory; refusals for a target directory inside the checkout, `¤HOME` or the out dir; ownership and symlink
> checks; a build log that lives inside the validated target dir; and 46 tests. Read the committed file for the
> current text. The requirements this step states still hold.

Create native/persona-screen/release.sh (mode 755), modelled on `native/iphone-bridge/release.sh`:

```bash
#!/usr/bin/env bash
# Release build of persona-screen for Windows, for scripts/release/publish.sh.
#
#   native/persona-screen/release.sh <out dir> [<os>/<arch> ...]
#
# Writes <out dir>/persona-screen-windows-amd64.exe. It needs cargo, the Rust target x86_64-pc-windows-gnu and the
# mingw-w64 linker (x86_64-w64-mingw32-gcc). A platform this computer cannot build is skipped with a "note:" line and
# the script exits 0: a release never waits for a missing helper toolchain. The last line is
# "SCREEN-RELEASE: <n> built, <m> skipped". Exits 1 only when a build that could run failed.
#
# Paths of this computer (the home directory, the checkout) are cut from the binary's panic locations
# (--remap-path-prefix), so it carries nothing private (scripts/release/check_bundle_privacy.py).
set -uo pipefail

main() {
  local out="${1:?usage: release.sh <out dir> [<os>/<arch> ...]}"
  shift
  local dir
  dir="$(cd "$(dirname "$0")" && pwd)"
  mkdir -p "$out" || return 1
  out="$(cd "$out" && pwd)"
  PATH="$HOME/.cargo/bin:$PATH"
  local platforms=("$@")
  [ ${#platforms[@]} -gt 0 ] || platforms=(windows/amd64)
  local built=0 skipped=0 failed=0 p
  for p in "${platforms[@]}"; do
    build_one "$dir" "$out" "$p"
    case $? in
      0) built=$((built + 1)) ;;
      2) skipped=$((skipped + 1)) ;;
      *) failed=$((failed + 1)) ;;
    esac
  done
  local summary="SCREEN-RELEASE: $built built, $skipped skipped"
  [ "$failed" -gt 0 ] && summary+=", $failed failed"
  echo "$summary"
  [ "$failed" -eq 0 ]
}

# build_one <crate dir> <out dir> <os>/<arch>: 0 built, 2 skipped (this computer cannot), 1 failed.
build_one() {
  local dir="$1" out="$2" os="${3%/*}" arch="${3#*/}" target log repo
  if [ "$os" != windows ] || [ "$arch" != amd64 ]; then
    echo "note: persona-screen $os/$arch: no build (Windows amd64 only)"
    return 2
  fi
  if ! command -v cargo >/dev/null 2>&1; then
    echo "note: persona-screen $os/$arch: no Rust toolchain here (install rustup)"
    return 2
  fi
  target=x86_64-pc-windows-gnu
  if command -v rustup >/dev/null 2>&1 && ! rustup target list --installed 2>/dev/null | grep -qx "$target"; then
    echo "note: persona-screen $os/$arch: the Rust target $target isn't installed (rustup target add $target)"
    return 2
  fi
  if ! command -v x86_64-w64-mingw32-gcc >/dev/null 2>&1; then
    echo "note: persona-screen $os/$arch: needs the mingw-w64 linker x86_64-w64-mingw32-gcc"
    return 2
  fi
  repo="$(cd "$dir/../.." && pwd)"
  # The build's output stays out of <out dir>: the release scans everything there for private values.
  log="${TMPDIR:-/tmp}/persona-screen-$os-$arch.log"
  if ! (cd "$dir" && RUSTFLAGS="${RUSTFLAGS:-} --remap-path-prefix=$repo=. --remap-path-prefix=$HOME=~ -C target-feature=+crt-static" \
      CARGO_TERM_QUIET=true cargo build --locked --release --target "$target" >"$log" 2>&1); then
    echo "persona-screen $os/$arch: FAILED (see $log)"
    return 1
  fi
  rm -f "$log"
  cp "${CARGO_TARGET_DIR:-$dir/target}/$target/release/persona-screen.exe" "$out/persona-screen-windows-amd64.exe" || return 1
  chmod 755 "$out/persona-screen-windows-amd64.exe"
  echo "persona-screen $os/$arch: built"
  return 0
}

main "$@"
```

- [ ] **Step 4: run the test**

Run: `python3 scripts/release/test_persona_screen_release_script.py`
Expected: 2 tests OK.

- [ ] **Step 5: build for real on the Devbox**

Run: `bash native/persona-screen/release.sh /tmp/persona-screen-out windows/amd64 && ls -l /tmp/persona-screen-out`
Expected: `persona-screen-windows-amd64.exe` (about 1 MB) and the line `SCREEN-RELEASE: 1 built, 0 skipped`.

- [ ] **Step 6: commit**

```bash
git add native/persona-screen/release.sh scripts/release/test_persona_screen_release_script.py
git commit -m "build(persona-screen): release script for the Windows helper"
```

---
### Task 3: release pipeline wiring

**Files:**
- Modify: `server/internal/update/manifest.go`
- Test: `server/internal/update/manifest_test.go`
- Modify: `scripts/release/publish.sh`
- Modify: `scripts/release/check_bundle_privacy.py`
- Test: `scripts/release/test_check_bundle_privacy.py`

**Interfaces:**
- Consumes: the artifact `persona-screen-windows-amd64.exe.gz` from Task 2.
- Produces: `Manifest.Helpers["persona-screen"]["windows-amd64"]`; the publish script gzips and serves the artifact.

- [ ] **Step 1: write the failing manifest test**

Add to `server/internal/update/manifest_test.go`, beside `TestBuildManifestHelperWindowsExePlatform`:

```go
func TestBuildManifestPersonaScreenHelper(t *testing.T) {
	dir := t.TempDir()
	writeGz(t, filepath.Join(dir, "personad-linux-amd64.gz"), []byte("personad"))
	writeGz(t, filepath.Join(dir, "persona-screen-windows-amd64.exe.gz"), []byte("Windows live-screen helper"))

	m, err := BuildManifest(dir, Manifest{Version: "v1", Build: 202612200000})
	if err != nil {
		t.Fatal(err)
	}
	f, ok := m.HelperFile("persona-screen", "windows-amd64")
	if !ok || f.Name != "persona-screen-windows-amd64.exe.gz" || f.BinarySHA256 == "" {
		t.Fatalf("HelperFile(persona-screen, windows-amd64) = %+v, %v", f, ok)
	}
}
```

- [ ] **Step 2: run it and watch it fail**

Run (Devbox, in `server`): `go test ./internal/update -run TestBuildManifestPersonaScreenHelper`
Expected: FAIL, the helper is not listed.

- [ ] **Step 3: register the helper**

In `server/internal/update/manifest.go`:

```go
// HelperPrograms are the programs in Manifest.Helpers: <name>-<os>-<arch>.gz.
var HelperPrograms = []string{"persona-iphone-bridge", "persona-screen"}
```

- [ ] **Step 4: run the manifest tests**

Run: `go test ./internal/update -run TestBuildManifest`
Expected: PASS.

- [ ] **Step 5: wire the publish script and the privacy pattern**

In `scripts/release/publish.sh`:

1. In `node_archives`, widen the allowlist:

```bash
    [[ "${gz##*/}" =~ ^(personad|persona-node|persona-link|persona-iphone-bridge|persona-screen)-(linux|darwin|windows)-(amd64|arm64)(\.exe)?\.gz$ ]] && printf '%s\n' "$gz"
```

2. After the bridge build block, add the helper build. The release script refuses a target directory inside `¤HOME`
   or the checkout and exits 1 on a real failure, so call it with a neutral target directory (or none: its default is
   neutral and uid-namespaced) and do NOT append `|| echo "note: ..."` — a skip already exits 0 with its own `note:`
   line, and a swallowed non-zero exit would let a release ship without the Windows helper. Key on the exit status,
   not on the summary line (a run that ends before the build prints no summary):

```bash
# The Windows live-screen video helper (persona-screen, Rust, native/persona-screen): latest.json under helpers and
# kept with the node builds under dl/<version>/, where a Windows node fetches it when the hub installs it. It exits
# 0 with its own note when a toolchain is missing; any other non-zero exit is a real failure and must stop the release.
native/persona-screen/release.sh "¤OUT/bin" windows/amd64
```

3. In the gzip loop, add the new prefix:

```bash
for bin in "$OUT/bin"/personad-* "$OUT/bin"/persona-link-* "$OUT/bin"/persona-node-* "$OUT/bin"/persona-hub-* "$OUT/bin"/persona-manager-* \
  "$OUT/bin"/persona-iphone-bridge-* "$OUT/bin"/persona-screen-*; do
```

In `scripts/release/check_bundle_privacy.py`, widen the program pattern in `is_public_go_archive_member`:

```python
    return bool(re.fullmatch(
        r"(personad|persona-hub|persona-manager|persona-node|persona-link|persona-screen)(?:-windows-(?:amd64|arm64))?[.]exe",
        name,
    ))
```

- [ ] **Step 6: test the privacy pattern**

Add a case to `scripts/release/test_check_bundle_privacy.py` that asserts
`is_public_go_archive_member("persona-screen-windows-amd64.exe")` is true (follow the file's existing import and
case style), then run:
`python3 scripts/release/test_check_bundle_privacy.py`
Expected: OK.

- [ ] **Step 6b: run the repo privacy gate on the built helper**

Build the helper with the release script into a temp out dir (on the Devbox), then run the repository's privacy gate
over that directory: `python3 scripts/release/check_bundle_privacy.py <temp out dir>` (use the Python 3.13 venv; the
gate reads the machine's persona config for its private-value terms). If the gate cannot run on the Devbox, say so
in the report and record the check as unverified — do not substitute a weaker check silently.
Expected: exit 0, no private value reported.

- [ ] **Step 7: commit**

```bash
git add server/internal/update/manifest.go server/internal/update/manifest_test.go scripts/release/publish.sh scripts/release/check_bundle_privacy.py scripts/release/test_check_bundle_privacy.py
git commit -m "build(release): publish persona-screen as a helper program"
```

---

### Task 4: node-side verified install

**Files:**
- Modify: `server/internal/node/screenport/media.go`
- Modify: `server/internal/modules/screen-share/nodescreen/screenhelper_stream.go`
- Create: server/internal/modules/screen-share/nodescreen/screenhelper_install.go
- Test: server/internal/modules/screen-share/nodescreen/screenhelper_install_test.go

**Interfaces:**
- Produces: `screenport.HelperInstaller` (an optional capability: `InstallHelper(ctx, params json.RawMessage) (any, error)`)
  answering `screen.helper_install`;
  in nodescreen: `streamInstallSource`, `streamHelperState`, `streamHelperInstall`, `readStreamSidecar`,
  `streamVersionField`, `streamFileSHA256`, the seams `streamHelperVersion`, `streamHelperRename`, `streamHelperName`,
  and `streamPreflights.reset()`.

- [ ] **Step 1: write the failing tests**

Create server/internal/modules/screen-share/nodescreen/screenhelper_install_test.go:

```go
package nodescreen

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/screenport"
	"github.com/nwverse/persona/server/internal/rpc"
)

func gzipForTest(t *testing.T, b []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	if _, err := zw.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func gunzipForTest(t *testing.T, gz []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(zr); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// serveHelper stands in for the release site and returns the install source the hub would hand the node.
func serveHelper(t *testing.T, gz []byte) (streamInstallSource, func()) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(gz) }))
	bin := gunzipForTest(t, gz)
	sum := sha256.Sum256(gz)
	binSum := sha256.Sum256(bin)
	return streamInstallSource{
		URLs:         []string{srv.URL + "/persona-screen-windows-amd64.exe.gz"},
		Size:         int64(len(gz)),
		SHA256:       hex.EncodeToString(sum[:]),
		BinarySHA256: hex.EncodeToString(binSum[:]),
	}, srv.Close
}

// withInstallSandbox points the installer at a temp dir and makes it believe it runs on Windows.
func withInstallSandbox(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	oldDir, oldName, oldVersion, oldRename, oldSupported := screenport.HelperCopyDir, streamHelperName, streamHelperVersion, streamHelperRename, streamHelperSupported
	oldEnv, hadEnv := os.LookupEnv(screenStreamHelperEnv)
	screenport.HelperCopyDir = func() string { return dir }
	streamHelperName = func() string { return "persona-screen.exe" }
	streamHelperVersion = func(context.Context, string) (string, error) { return "persona-screen 0.1.0 (wire 1)", nil }
	streamHelperRename = os.Rename
	streamHelperSupported = func() bool { return true }
	_ = os.Unsetenv(screenStreamHelperEnv)
	t.Cleanup(func() {
		screenport.HelperCopyDir, streamHelperName, streamHelperVersion, streamHelperRename, streamHelperSupported = oldDir, oldName, oldVersion, oldRename, oldSupported
		if hadEnv {
			_ = os.Setenv(screenStreamHelperEnv, oldEnv)
		} else {
			_ = os.Unsetenv(screenStreamHelperEnv)
		}
		streamPreflights.reset()
	})
	return dir
}

func rpcCode(t *testing.T, err error) string {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("err = %v, want *rpc.Error", err)
	}
	return re.Code
}

func TestStreamHelperInstallVerifiesThenInstalls(t *testing.T) {
	dir := withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()

	state, err := streamHelperInstall(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	if state.Version != "0.1.0" || state.SHA256 != src.BinarySHA256 {
		t.Fatalf("state = %+v", state)
	}
	got, err := os.ReadFile(filepath.Join(dir, "persona-screen.exe"))
	if err != nil || string(got) != "MZ fake helper" {
		t.Fatalf("installed bytes = %q, %v", got, err)
	}
	side, err := readStreamSidecar()
	if err != nil || side.SHA256 != src.BinarySHA256 {
		t.Fatalf("sidecar = %+v, %v", side, err)
	}
}

func TestStreamHelperInstallRefusesAWrongArchiveHash(t *testing.T) {
	dir := withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	src.SHA256 = strings.Repeat("0", 64)

	if _, err := streamHelperInstall(context.Background(), src); rpcCode(t, err) != "checksum_mismatch" {
		t.Fatalf("err = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "persona-screen.exe")); !os.IsNotExist(statErr) {
		t.Fatalf("nothing may be installed, stat = %v", statErr)
	}
}

func TestStreamHelperInstallRefusesAnotherBinary(t *testing.T) {
	withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	streamHelperVersion = func(context.Context, string) (string, error) { return "something-else 1.0", nil }

	if _, err := streamHelperInstall(context.Background(), src); rpcCode(t, err) != "bad_helper" {
		t.Fatalf("err = %v", err)
	}
}

func TestStreamHelperInstallReportsBusyWhenTheTargetIsInUse(t *testing.T) {
	withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	streamHelperRename = func(string, string) error { return errors.New("The process cannot access the file") }

	if _, err := streamHelperInstall(context.Background(), src); rpcCode(t, err) != "busy" {
		t.Fatalf("err = %v", err)
	}
}

func TestStreamHelperInstallRefusesANonHTTPAddress(t *testing.T) {
	withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	src.URLs = []string{"file:///tmp/persona-screen.gz"}

	if _, err := streamHelperInstall(context.Background(), src); rpcCode(t, err) != "bad_request" {
		t.Fatalf("err = %v", err)
	}
}

func TestInstallHelperLeavesAnExternalHelperAlone(t *testing.T) {
	withInstallSandbox(t)
	t.Setenv(screenStreamHelperEnv, `C:\custom\persona-screen.exe`)
	raw, _ := json.Marshal(streamInstallSource{URLs: []string{"https://example.invalid/x.gz"}, Size: 1, SHA256: strings.Repeat("a", 64), BinarySHA256: strings.Repeat("b", 64)})

	if _, err := (&Service{}).InstallHelper(context.Background(), raw); rpcCode(t, err) != "externally_managed" {
		t.Fatalf("err = %v", err)
	}
}
```

- [ ] **Step 2: run it and watch it fail**

Run (Devbox, in `server`): `go test ./internal/modules/screen-share/nodescreen/ -run 'StreamHelperInstall|InstallHelper'`
Expected: FAIL to compile, undefined `streamInstallSource` and friends.

- [ ] **Step 3: declare the optional installer capability**

In `server/internal/node/screenport/media.go`, add a separate interface rather than a new method on `Media`: an added
`Media` method would force every existing implementation and test double to change, and the fake in
`server/internal/node/screenlink_test.go` lives in the node root package, whose line ratchet has no headroom.

```go
// HelperInstaller is an optional capability of a Media service: install the release's helper for this
// computer (screen.helper_install). Kept separate from Media so a build or test double that only serves the
// live screen does not have to provide it.
type HelperInstaller interface {
    InstallHelper(ctx context.Context, params json.RawMessage) (any, error)
}
```

The screen-share module's `Service` implements it in Step 5. Do NOT change any file under `server/internal/node` in
this task (root or component).

- [ ] **Step 4: let the preflight cache be dropped**

In `server/internal/modules/screen-share/nodescreen/screenhelper_stream.go`, add to `streamPreflightCache`:

```go
// reset drops the cached answer: a new helper binary was installed.
func (c *streamPreflightCache) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.helper, c.at, c.value = "", time.Time{}, streamPreflightAnswer{}
}
```

- [ ] **Step 5: write the installer**

Create server/internal/modules/screen-share/nodescreen/screenhelper_install.go:

```go
package nodescreen

// screen.helper_install: the hub hands the node the release's helper build for this computer (addresses, sizes,
// hashes) and the node downloads it, checks it and installs it in the helper copy directory, where
// screenStreamHelper finds it. Modelled on the iPhone bridge installer
// (internal/modules/phone-extra/iphone/install.go): verify first, swap in one rename, never leave half a file.

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/screenport"
	"github.com/nwverse/persona/server/internal/rpc"
)

// streamInstallSource is a release's helper build for this computer, as the hub found it in the manifest.
type streamInstallSource struct {
	URLs         []string `json:"urls"`
	Size         int64    `json:"size"`
	SHA256       string   `json:"sha256"`
	BinarySHA256 string   `json:"binary_sha256"`
}

// streamHelperState is what the sidecar file records about the installed helper.
type streamHelperState struct {
	Version     string    `json:"version"`
	SHA256      string    `json:"sha256"`
	InstalledAt time.Time `json:"installed_at"`
}

const (
	streamHelperBase     = "persona-screen"
	streamInstallMax     = 128 << 20
	streamInstallTimeout = 10 * time.Minute
	streamVersionTimeout = 20 * time.Second
)

var (
	streamInstallClient = &http.Client{Timeout: 0}
	// streamHelperName is the installed file name: persona-screen.exe on Windows.
	streamHelperName = func() string {
		if runtime.GOOS == "windows" {
			return streamHelperBase + ".exe"
		}
		return streamHelperBase
	}
	// streamHelperRename swaps the verified binary into place; a seam so a test can stand in a busy target.
	streamHelperRename = os.Rename
	// streamHelperVersion runs a binary's `version` and returns its line; a seam so tests need no Windows binary.
	streamHelperVersion = runStreamHelperVersion
)

func streamHelperTarget() string       { return filepath.Join(screenport.HelperCopyDir(), streamHelperName()) }
func streamHelperSidecarPath() string { return streamHelperTarget() + ".json" }

// streamHelperStagedName is the unpacked binary's name before it is swapped in. It ends in .exe on Windows so the
// self-identification step can run it.
func streamHelperStagedName() string {
	if runtime.GOOS == "windows" {
		return "." + streamHelperBase + ".new.exe"
	}
	return "." + streamHelperBase + ".new"
}

// InstallHelper answers screen.helper_install.
func (s *Service) InstallHelper(ctx context.Context, params json.RawMessage) (any, error) {
	if !streamHelperSupported() {
		return nil, &rpc.Error{Code: "video_unavailable", Message: "this computer has no live-screen video helper"}
	}
	if strings.TrimSpace(os.Getenv(screenStreamHelperEnv)) != "" {
		return nil, &rpc.Error{Code: "externally_managed", Message: screenStreamHelperEnv + " names the helper; the hub leaves it alone"}
	}
	var src streamInstallSource
	if err := json.Unmarshal(params, &src); err != nil {
		return nil, &rpc.Error{Code: "bad_request", Message: "screen.helper_install: bad params"}
	}
	state, err := streamHelperInstall(ctx, src)
	if err != nil {
		if s.logf != nil {
			s.logf("screen helper install: %v", err)
		}
		return nil, err
	}
	streamPreflights.reset()
	return map[string]any{"version": state.Version, "sha256": state.SHA256}, nil
}

// streamHelperInstall downloads, verifies and installs the helper described by src.
func streamHelperInstall(ctx context.Context, src streamInstallSource) (streamHelperState, error) {
	sha, okSHA := normalizeStreamSHA256(src.SHA256)
	binSHA, okBin := normalizeStreamSHA256(src.BinarySHA256)
	if len(src.URLs) == 0 || src.Size <= 0 || src.Size > streamInstallMax || !okSHA || !okBin {
		return streamHelperState{}, &rpc.Error{Code: "bad_request", Message: "screen.helper_install: no build to install"}
	}
	for _, u := range src.URLs {
		if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
			return streamHelperState{}, &rpc.Error{Code: "bad_request", Message: "a build's address must be http(s)"}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, streamInstallTimeout)
	defer cancel()
	dir := screenport.HelperCopyDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return streamHelperState{}, &rpc.Error{Code: "install_failed", Message: err.Error()}
	}
	// The staged binary keeps an .exe suffix: Windows only executes files whose name ends in .exe, and the
	// self-identification step runs it before it is swapped in.
	archive := filepath.Join(dir, "."+streamHelperBase+".download.gz")
	staged := filepath.Join(dir, streamHelperStagedName())
	defer os.Remove(archive)
	defer os.Remove(staged)

	var lastErr error
	integrity := false
	for _, u := range src.URLs {
		lastErr = downloadStreamArchive(ctx, u, archive, src.Size)
		if lastErr == nil {
			var sum string
			var n int64
			sum, n, lastErr = streamFileSHA256(archive)
			if lastErr == nil && n == src.Size && sum == sha {
				break
			}
			integrity = true
			if lastErr == nil {
				lastErr = errors.New("the download is not the release's build (size or sha256)")
			}
		}
	}
	if lastErr != nil {
		code := "download_failed"
		if integrity {
			code = "checksum_mismatch"
		}
		return streamHelperState{}, &rpc.Error{Code: code, Message: lastErr.Error()}
	}
	if err := gunzipStreamArchive(archive, staged, binSHA); err != nil {
		return streamHelperState{}, &rpc.Error{Code: "checksum_mismatch", Message: err.Error()}
	}
	line, err := streamHelperVersion(ctx, staged)
	if err != nil {
		return streamHelperState{}, &rpc.Error{Code: "bad_helper", Message: "the download does not run: " + err.Error()}
	}
	version, ok := streamVersionField(line)
	if !ok {
		return streamHelperState{}, &rpc.Error{Code: "bad_helper", Message: "the download does not say it is persona-screen"}
	}
	if err := streamHelperRename(staged, streamHelperTarget()); err != nil {
		return streamHelperState{}, &rpc.Error{Code: "busy", Message: "persona-screen is in use; the hub retries later"}
	}
	state := streamHelperState{Version: version, SHA256: binSHA, InstalledAt: time.Now().UTC()}
	if err := writeStreamSidecar(state); err != nil {
		return streamHelperState{}, &rpc.Error{Code: "install_failed", Message: err.Error()}
	}
	return state, nil
}

// streamVersionField reads the version out of a `persona-screen <version> (wire <n>)` line.
func streamVersionField(line string) (string, bool) {
	fields := strings.Fields(line)
	if len(fields) < 2 || fields[0] != streamHelperBase {
		return "", false
	}
	return fields[1], true
}

func normalizeStreamSHA256(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) != sha256.Size*2 {
		return "", false
	}
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != sha256.Size {
		return "", false
	}
	return hex.EncodeToString(b), true
}

func downloadStreamArchive(ctx context.Context, url, dest string, size int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := streamInstallClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download: HTTP %d", resp.StatusCode)
	}
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(f, io.LimitReader(resp.Body, size+1))
	closeErr := f.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if n != size {
		return fmt.Errorf("download: got %d bytes, want %d", n, size)
	}
	return nil
}

func streamFileSHA256(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func gunzipStreamArchive(archive, dest, wantSHA string) error {
	in, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer in.Close()
	zr, err := gzip.NewReader(in)
	if err != nil {
		return err
	}
	defer zr.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(zr, streamInstallMax+1))
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != wantSHA {
		return errors.New("the archive does not unpack to the binary the manifest lists")
	}
	return nil
}

func runStreamHelperVersion(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, streamVersionTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "version").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func writeStreamSidecar(state streamHelperState) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	path := streamHelperSidecarPath()
	tmp := path + ".new"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// readStreamSidecar reads what the last install recorded; an error means no hub-installed helper is known.
func readStreamSidecar() (streamHelperState, error) {
	data, err := os.ReadFile(streamHelperSidecarPath())
	if err != nil {
		return streamHelperState{}, err
	}
	var state streamHelperState
	if err := json.Unmarshal(data, &state); err != nil {
		return streamHelperState{}, err
	}
	return state, nil
}
```

- [ ] **Step 6: run the tests**

Run: `go test ./internal/modules/screen-share/nodescreen/...`
Expected: PASS.

- [ ] **Step 7: prove the node package still compiles, and cross-compile for Windows**

Run: `go test ./internal/node/ -run '^$'` (compiles the node root tests without running them; no node root file was
changed), then `GOOS=windows go build ./internal/node/screenport/... ./internal/modules/screen-share/nodescreen/...`
Expected: exit 0, no output from the build.

- [ ] **Step 8: commit**

```bash
git add server/internal/node/screenport/media.go server/internal/modules/screen-share/nodescreen/screenhelper_stream.go server/internal/modules/screen-share/nodescreen/screenhelper_install.go server/internal/modules/screen-share/nodescreen/screenhelper_install_test.go
git commit -m "feat(nodescreen): verified install of the Windows screen helper"
```

---

### Task 5: report the installed helper in `desktop.status`

**Files:**
- Modify: `server/internal/proto/computer.go`
- Test: `server/internal/proto/screen_video_test.go`
- Modify: `server/internal/modules/screen-share/nodescreen/screenhelper_stream.go`
- Test: server/internal/modules/screen-share/nodescreen/screenhelper_install_test.go (append)

**Interfaces:**
- Produces: `proto.ScreenVideoHelper` and `ScreenVideo.Helper *ScreenVideoHelper` (`version`, `sha256`, `managed`);
  `streamHelperIdentity(ctx, helper) *proto.ScreenVideoHelper`.

- [ ] **Step 1: write the failing tests**

Append to `server/internal/proto/screen_video_test.go` (add `encoding/json` and `strings` to that file's imports if they
are not there yet):

```go
// The helper identity rides desktop.status: absent when none is installed, kept through JSON when it is.
func TestScreenVideoHelperJSON(t *testing.T) {
	none := &ScreenVideo{Version: 1, Codecs: []string{"h264"}, Permission: "granted"}
	if b, err := json.Marshal(none); err != nil || strings.Contains(string(b), "helper") {
		t.Fatalf("no helper must be omitted: %s, %v", b, err)
	}
	with := &ScreenVideo{Version: 1, Helper: &ScreenVideoHelper{Version: "0.1.0", SHA256: "abc", Managed: "hub"}}
	b, err := json.Marshal(with)
	if err != nil {
		t.Fatal(err)
	}
	var back ScreenVideo
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.Helper == nil || *back.Helper != *with.Helper {
		t.Fatalf("helper round-trip: %+v", back.Helper)
	}
}
```

Append to server/internal/modules/screen-share/nodescreen/screenhelper_install_test.go:

```go
func TestStreamScreenVideoReportCarriesTheHubInstalledHelper(t *testing.T) {
	withInstallSandbox(t)
	src, closeSrv := serveHelper(t, gzipForTest(t, []byte("MZ fake helper")))
	defer closeSrv()
	if _, err := streamHelperInstall(context.Background(), src); err != nil {
		t.Fatal(err)
	}
	streamPreflightForTest = func(context.Context, string) streamPreflightAnswer {
		return streamPreflightAnswer{permission: "granted", codecs: []string{"h264"}}
	}
	old := screenStreamHelper
	screenStreamHelper = func() string { return streamHelperTarget() }
	t.Cleanup(func() {
		streamPreflightForTest = runStreamPreflight
		screenStreamHelper = old
	})

	video := streamScreenVideoReport(context.Background())
	if video == nil || video.Helper == nil || video.Helper.Managed != "hub" || video.Helper.Version != "0.1.0" || video.Helper.SHA256 != src.BinarySHA256 {
		t.Fatalf("video = %+v", video)
	}
}

func TestStreamScreenVideoReportMarksAnExternalHelper(t *testing.T) {
	dir := withInstallSandbox(t)
	external := filepath.Join(dir, "custom-screen.exe")
	if err := os.WriteFile(external, []byte("MZ custom"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(screenStreamHelperEnv, external)
	streamHelperVersion = func(context.Context, string) (string, error) { return "persona-screen 9.9.9 (wire 1)", nil }
	streamPreflightForTest = func(context.Context, string) streamPreflightAnswer {
		return streamPreflightAnswer{permission: "granted", codecs: []string{"h264"}}
	}
	t.Cleanup(func() { streamPreflightForTest = runStreamPreflight })

	video := streamScreenVideoReport(context.Background())
	if video == nil || video.Helper == nil || video.Helper.Managed != "external" || video.Helper.Version != "9.9.9" || video.Helper.SHA256 == "" {
		t.Fatalf("video = %+v", video)
	}
}
```

- [ ] **Step 2: run them and watch them fail**

Run: `go test ./internal/proto/ -run TestScreenVideoHelperJSON` and
`go test ./internal/modules/screen-share/nodescreen/ -run TestStreamScreenVideoReport`
Expected: FAIL to compile, no `ScreenVideoHelper` and no `streamPreflightForTest`.

- [ ] **Step 3: add the wire type**

In `server/internal/proto/computer.go`, add the field to `ScreenVideo`:

```go
	// Helper: the helper binary behind the channel; absent when none is installed or its origin is unknown.
	Helper *ScreenVideoHelper `json:"helper,omitempty"`
```

and the type after `ScreenVideo`:

```go
// ScreenVideoHelper identifies the helper binary behind the video channel.
type ScreenVideoHelper struct {
	// Version: the helper's own version (the second field of its `version` line).
	Version string `json:"version,omitempty"`
	// SHA256: of the installed binary.
	SHA256 string `json:"sha256,omitempty"`
	// Managed: who owns the binary: "hub" (installed by screen.helper_install) or "external" (the one
	// PERSONA_SCREEN_HELPER names, which the hub never replaces).
	Managed string `json:"managed,omitempty"`
}
```

- [ ] **Step 4: fill it from the module**

In `server/internal/modules/screen-share/nodescreen/screenhelper_stream.go`:

1. Add a seam for the preflight run so the status test needs no binary: next to `runStreamPreflight` add
   `var streamPreflightForTest = runStreamPreflight`, and in `streamPreflightCache.get` call
   `c.value = streamPreflightForTest(ctx, helper)` instead of `runStreamPreflight(ctx, helper)`.

2. Replace `streamScreenVideoReport` and add `streamHelperIdentity`:

```go
// streamScreenVideoReport is screen_video for a computer that runs the stream helper: nil without one.
func streamScreenVideoReport(ctx context.Context) *proto.ScreenVideo {
	helper := screenStreamHelper()
	if helper == "" {
		return nil
	}
	answer := streamPreflights.get(ctx, helper)
	return &proto.ScreenVideo{Version: screenVideoVersion, Codecs: answer.codecs, Permission: answer.permission, Helper: streamHelperIdentity(ctx, helper)}
}

// streamHelperIdentity is what desktop.status reports of the installed helper: the hub-installed build (from its
// sidecar), or the binary PERSONA_SCREEN_HELPER names, marked external.
func streamHelperIdentity(ctx context.Context, helper string) *proto.ScreenVideoHelper {
	if strings.TrimSpace(os.Getenv(screenStreamHelperEnv)) != "" {
		id := &proto.ScreenVideoHelper{Managed: "external"}
		if sum, _, err := streamFileSHA256(helper); err == nil {
			id.SHA256 = sum
		}
		if line, err := streamHelperVersion(ctx, helper); err == nil {
			id.Version, _ = streamVersionField(line)
		}
		return id
	}
	state, err := readStreamSidecar()
	if err != nil || state.SHA256 == "" {
		return nil
	}
	return &proto.ScreenVideoHelper{Version: state.Version, SHA256: state.SHA256, Managed: "hub"}
}
```

- [ ] **Step 5: run the tests**

Run: `go test ./internal/proto/ ./internal/modules/screen-share/nodescreen/...`
Expected: PASS.

- [ ] **Step 6: check the wire-type gate**

Run from the repository root: `python3 scripts/ci/merge_wire_types.py --root . --base <origin/main sha> --head HEAD`
Expected: "the merge adds no weak type".

- [ ] **Step 7: commit**

```bash
git add server/internal/proto/computer.go server/internal/proto/screen_video_test.go server/internal/modules/screen-share/nodescreen/screenhelper_stream.go server/internal/modules/screen-share/nodescreen/screenhelper_install_test.go
git commit -m "feat(proto,nodescreen): report the installed screen helper in desktop.status"
```

---
### Task 6: one `screen.*` forwarder in `internal/node/screenport`

**Files:**
- Create: server/internal/node/screenport/dispatch.go
- Test: server/internal/node/screenport/dispatch_test.go
- Modify: `server/internal/node/node.go`
- Modify: `server/internal/node/modules.go`

**Interfaces:**
- Produces: `screenport.ScreenMethod(m Media, method string, ctx context.Context, params json.RawMessage) (any, error)`.
- Consumes: `Media.Dial`, `Media.Phone`, and the optional `HelperInstaller`.

- [ ] **Step 1: write the failing test**

Create server/internal/node/screenport/dispatch_test.go:

```go
package screenport

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"testing"

	"github.com/nwverse/persona/server/internal/rpc"
)

type fakeMedia struct{ called string }

func (f *fakeMedia) Dial(context.Context, json.RawMessage) (any, error) { f.called = "dial"; return "dial", nil }
func (f *fakeMedia) Phone(context.Context, json.RawMessage) (any, error) {
	f.called = "phone"
	return "phone", nil
}
func (f *fakeMedia) InstallHelper(context.Context, json.RawMessage) (any, error) {
	f.called = "install"
	return "install", nil
}
func (f *fakeMedia) Observe(_ string, c net.Conn) net.Conn { return c }
func (f *fakeMedia) SignedIn(string) bool                  { return false }
func (f *fakeMedia) AskPermission(string, func())          {}
func (f *fakeMedia) EndAll()                               {}

func TestScreenMethodForwardsToTheMediaService(t *testing.T) {
	for method, want := range map[string]string{"screen.dial": "dial", "screen.phone": "phone", "screen.helper_install": "install"} {
		media := &fakeMedia{}
		got, err := ScreenMethod(media, method, context.Background(), nil)
		if err != nil || got != want || media.called != want {
			t.Fatalf("%s: got %v, %v, called %q", method, got, err, media.called)
		}
	}
}

func TestScreenMethodWithoutTheModuleKeepsTheUnavailableErrors(t *testing.T) {
	for method, code := range map[string]string{"screen.dial": "video_unavailable", "screen.phone": "unavailable", "screen.helper_install": "video_unavailable"} {
		_, err := ScreenMethod(nil, method, context.Background(), nil)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != code {
			t.Fatalf("%s: err = %v, want code %s", method, err, code)
		}
	}
}

// A media service that only serves the live screen (no HelperInstaller) refuses the install.
type bareMedia struct{ Media }

func TestScreenMethodWithoutAnInstallerRefusesTheInstall(t *testing.T) {
	_, err := ScreenMethod(bareMedia{}, "screen.helper_install", context.Background(), nil)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "video_unavailable" {
		t.Fatalf("err = %v, want video_unavailable", err)
	}
}

func TestScreenMethodRefusesAnUnknownMethod(t *testing.T) {
	if _, err := ScreenMethod(&fakeMedia{}, "screen.nope", context.Background(), nil); err == nil {
		t.Fatal("want an error")
	}
}
```

- [ ] **Step 2: run it and watch it fail**

Run (Devbox, in `server`): `go test ./internal/node/screenport/ -run TestScreenMethod`
Expected: FAIL to compile, undefined `ScreenMethod`.

- [ ] **Step 3: write the forwarder**

Create server/internal/node/screenport/dispatch.go:

```go
package screenport

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/rpc"
)

// ScreenMethod forwards a screen.* node method to the module's media service. With no media service (a build without
// the module, or the hub switched it off) it answers the unavailable error the node has always returned, so an old
// caller sees what it saw before.
func ScreenMethod(m Media, method string, ctx context.Context, params json.RawMessage) (any, error) {
	switch method {
	case "screen.dial":
		if m != nil {
			return m.Dial(ctx, params)
		}
		return nil, &rpc.Error{Code: "video_unavailable", Message: "no live-screen video helper on this node"}
	case "screen.phone":
		if m != nil {
			return m.Phone(ctx, params)
		}
		return nil, &rpc.Error{Code: "unavailable", Message: "phone screen needs a Mac"}
	case "screen.helper_install":
		if inst, ok := m.(HelperInstaller); ok {
			return inst.InstallHelper(ctx, params)
		}
		return nil, &rpc.Error{Code: "video_unavailable", Message: "no live-screen video helper on this node"}
	}
	return nil, &rpc.Error{Code: "unknown_method", Message: "unknown method " + method}
}
```

- [ ] **Step 4: point the node root at it**

In `server/internal/node/node.go`, replace the two cases

```go
	case "screen.dial": // live-screen video channel (#3954): start the capture helper for a signed-in pair (screen.go)
		return n.screenDial(ctx, params)
	case "screen.phone": // Phone Screen (#9314): the virtual display and its window, for a signed-in pair (phonescreen.go)
		return n.screenPhone(ctx, params)
```

with one:

```go
	case "screen.dial", "screen.phone", "screen.helper_install": // the screen-share module's per-node methods (screenport.ScreenMethod)
		return n.screenMethod(ctx, method, params)
```

In `server/internal/node/modules.go`, delete `screenDial` and `screenPhone` and add:

```go
// screenMethod is the screen.* dispatch. With the module present it delegates to the typed Media service; without it
// (tag-cut build or hub switch off) screenport.ScreenMethod returns the unavailable error the node used to return.
func (n *Node) screenMethod(ctx context.Context, method string, params json.RawMessage) (any, error) {
	return screenport.ScreenMethod(n.screenMedia(), method, ctx, params)
}
```

Remove the now-unused `rpc` import from `modules.go` if nothing else in that file uses it.

In `server/internal/node/screenlink_test.go`, update the three call sites that used the removed methods:
`r.n.screenDial(context.Background(), body)` and `n.screenDial(context.Background(), body)` become
`n.screenMethod(context.Background(), "screen.dial", body)`; `n.screenPhone(context.Background(), body)` becomes
`n.screenMethod(context.Background(), "screen.phone", body)`.

- [ ] **Step 5: run the tests**

Run: `go test ./internal/node/screenport/ ./internal/node/ -run 'ScreenMethod|Screen|Desktop'`
Expected: PASS.

- [ ] **Step 6: check the root-package guards**

Run: `CI_BASE_SHA=<origin/main sha> go test -count=1 ./internal/archguard -run 'TestRootPackageSizeOnlyShrinks|TestNodeFlatMicroPackagesOnlyShrink|TestDomainLayers|TestInternalPackagesAdmission'`
Expected: PASS. Then from the repository root: `python3 -I -B scripts/ci/archguard_delta.py --base <origin/main sha>`
Expected: exit 0, no `adds a failure on HEAD`.

- [ ] **Step 7: commit**

```bash
git add server/internal/node/screenport/dispatch.go server/internal/node/screenport/dispatch_test.go server/internal/node/node.go server/internal/node/modules.go
git commit -m "refactor(node): forward screen.* methods through screenport"
```

---

### Task 7: hub trigger, state and manual action

**Files:**
- Create: server/internal/extmgr/desktop_helper.go
- Test: server/internal/extmgr/desktop_helper_test.go
- Modify: `server/internal/extmgr/machines.go`
- Modify: `server/internal/extmgr/desktop.go`
- Modify: `server/internal/extmgr/serve.go`

**Interfaces:**
- Consumes: `helperSource.HelperDownload` (`server/internal/extmgr/iphone.go`), `Machine.call`, `update.File`.
- Produces: `Manager.maybeInstallScreenHelper(ctx, m)`, `Manager.installScreenHelper(m, reported, force)`,
  `Machine.screenHelperView()`, `GET/POST /api/v1/machines/{mid}/desktop/helper`.

- [ ] **Step 1: write the failing tests**

Create server/internal/extmgr/desktop_helper_test.go:

```go
package extmgr

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/update"
)

type fakeHelperSource struct {
	file update.File
	err  error
}

func (f fakeHelperSource) HelperDownload(context.Context, string, string, string) ([]string, update.File, error) {
	if f.err != nil {
		return nil, update.File{}, f.err
	}
	return []string{"https://dl.example/persona-screen-windows-amd64.exe.gz"}, f.file, nil
}

// helperNode is a Windows computer whose node answers desktop.status with *answer and screen.helper_install with
// installErr (or a version), counting the install calls.
func helperNode(t *testing.T, h *Manager, id string, answer *proto.Desktop, installErr error) (*Machine, func() int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h2nR, h2nW := io.Pipe()
	n2hR, n2hW := io.Pipe()
	hubSide, nodeSide := rpc.New("h", h2nW), rpc.New("n", n2hW)
	var mu sync.Mutex
	installs := 0
	nodeSide.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		switch method {
		case "desktop.status":
			return *answer, nil
		case "screen.helper_install":
			installs++
			if installErr != nil {
				return nil, installErr
			}
			return map[string]any{"version": "0.1.0", "sha256": "abc"}, nil
		}
		return nil, &rpc.Error{Message: "unknown method " + method}
	}
	go func() { _ = hubSide.Serve(ctx, n2hR) }()
	go func() { _ = nodeSide.Serve(ctx, h2nR) }()
	t.Cleanup(func() { cancel(); _ = h2nW.Close(); _ = n2hW.Close() })
	m := newMachine(h, MachineConfig{ID: id, Name: id})
	m.peer, m.online, m.info = hubSide, true, proto.NodeInfo{OS: "windows", Arch: "amd64"}
	h.fleetMu.Lock()
	h.machines, h.byID[id] = append(h.machines, m), m
	h.fleetMu.Unlock()
	return m, func() int { mu.Lock(); defer mu.Unlock(); return installs }
}

func currentHelperFile() update.File {
	return update.File{Name: "persona-screen-windows-amd64.exe.gz", Size: 10, SHA256: "gz-sha", BinarySHA256: "abc"}
}

func waitHelperState(t *testing.T, m *Machine, want string) screenHelperView {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if v := m.screenHelperView(); v.State == want {
			return v
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("state = %+v, want %s", m.screenHelperView(), want)
	return screenHelperView{}
}

func TestHubInstallsTheHelperWhenTheNodeHasNone(t *testing.T) {
	h := newTestManager(t)
	h.opts.Devices = fakeHelperSource{file: currentHelperFile()}
	answer := &proto.Desktop{VNC: true, Port: 5900, ScreenVideo: &proto.ScreenVideo{Version: 1}}
	m, installs := helperNode(t, h, "w1", answer, nil)

	h.refreshDesktop(context.Background(), m)
	if v := waitHelperState(t, m, "installed"); v.Version != "0.1.0" {
		t.Fatalf("view = %+v", v)
	}
	if installs() != 1 {
		t.Fatalf("installs = %d, want 1", installs())
	}
}

func TestHubSkipsACurrentHelper(t *testing.T) {
	h := newTestManager(t)
	h.opts.Devices = fakeHelperSource{file: currentHelperFile()}
	answer := &proto.Desktop{VNC: true, Port: 5900, ScreenVideo: &proto.ScreenVideo{Version: 1, Helper: &proto.ScreenVideoHelper{Version: "0.1.0", SHA256: "abc", Managed: "hub"}}}
	m, installs := helperNode(t, h, "w2", answer, nil)

	h.refreshDesktop(context.Background(), m)
	waitHelperState(t, m, "installed")
	if installs() != 0 {
		t.Fatalf("installs = %d, want 0", installs())
	}
}

func TestHubLeavesAnExternalHelperAlone(t *testing.T) {
	h := newTestManager(t)
	h.opts.Devices = fakeHelperSource{file: currentHelperFile()}
	answer := &proto.Desktop{VNC: true, Port: 5900, ScreenVideo: &proto.ScreenVideo{Version: 1, Helper: &proto.ScreenVideoHelper{Version: "9.9.9", SHA256: "zzz", Managed: "external"}}}
	m, installs := helperNode(t, h, "w3", answer, nil)

	h.refreshDesktop(context.Background(), m)
	waitHelperState(t, m, "external")
	if installs() != 0 {
		t.Fatalf("installs = %d, want 0", installs())
	}
}

func TestHubRecordsNoBuildAsUnavailable(t *testing.T) {
	h := newTestManager(t)
	h.opts.Devices = fakeHelperSource{err: devices.ErrNoHelper}
	answer := &proto.Desktop{VNC: true, Port: 5900, ScreenVideo: &proto.ScreenVideo{Version: 1}}
	m, installs := helperNode(t, h, "w4", answer, nil)

	h.refreshDesktop(context.Background(), m)
	waitHelperState(t, m, "unavailable")
	if installs() != 0 {
		t.Fatalf("installs = %d, want 0", installs())
	}
}

func TestHubBacksOffAfterAFailure(t *testing.T) {
	h := newTestManager(t)
	h.opts.Devices = fakeHelperSource{file: currentHelperFile()}
	answer := &proto.Desktop{VNC: true, Port: 5900, ScreenVideo: &proto.ScreenVideo{Version: 1}}
	m, installs := helperNode(t, h, "w5", answer, &rpc.Error{Code: "download_failed", Message: "boom"})

	for i := 0; i < 5; i++ {
		h.refreshDesktop(context.Background(), m)
		waitHelperState(t, m, "failed")
	}
	if got := installs(); got != 1 {
		t.Fatalf("installs = %d, want 1 (the backoff must hold the retries)", got)
	}
}
```

func TestHubSkipsTheHelperWhenTheModuleIsOff(t *testing.T) {
	h := newTestManagerWithModules(t, moduleswitch.Off("screen-share"))
	h.opts.Devices = fakeHelperSource{file: currentHelperFile()}
	answer := &proto.Desktop{VNC: true, Port: 5900, ScreenVideo: &proto.ScreenVideo{Version: 1}}
	m, installs := helperNode(t, h, "w6", answer, nil)

	h.refreshDesktop(context.Background(), m)
	if installs() != 0 || m.screenHelperView().State != "" {
		t.Fatalf("installs = %d, view = %+v", installs(), m.screenHelperView())
	}
}
```

The test helpers are the ones `desktop_test.go` uses (`newTestManager`, `newMachine`); the module-off test uses
`newTestManagerWithModules` from `server/internal/extmgr/harness_test.go`.

- [ ] **Step 2: run them and watch them fail**

Run (Devbox, in `server`): `go test ./internal/extmgr/ -run 'TestHub(Installs|Skips|Leaves|Records|Backs)'`
Expected: FAIL to compile, undefined `screenHelperView`, `fakeHelperSource`, `screenHelperInstall`.

- [ ] **Step 3: add the per-machine state**

In `server/internal/extmgr/machines.go`, add to `Machine`:

```go
	// screenHelper: the Persona Screen install state for a Windows computer (desktop_helper.go).
	screenHelper *screenHelperInstall
```

- [ ] **Step 4: write the trigger**

Create server/internal/extmgr/desktop_helper.go:

```go
package extmgr

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The hub installs the Windows live-screen video helper on a node that has none or an older one. It reads the
// release's build for the node's platform with the same HelperDownload the iPhone bridge uses, hands the node the
// addresses and hashes (screen.helper_install), and the node downloads, verifies and installs it.

const screenHelperProgram = "persona-screen"

// screenHelperRetry and screenHelperGiveUp bound the retries: after a failure the hub waits, and after three
// consecutive failures it stops until the user retries or the node reconnects.
const (
	screenHelperRetry  = 10 * time.Minute
	screenHelperGiveUp = 3
)

// screenHelperInstall is one machine's install state, guarded by Machine.mu.
type screenHelperInstall struct {
	State    string // "", "installing", "installed", "failed", "unavailable", "external"
	Err      string
	Version  string
	Attempts int
	NextTry  time.Time
}

// screenHelperView is what the machine's helper endpoint returns.
type screenHelperView struct {
	State   string `json:"state"`
	Version string `json:"version,omitempty"`
	Error   string `json:"error,omitempty"`
}

func (m *Machine) screenHelperView() screenHelperView {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.screenHelper == nil {
		return screenHelperView{}
	}
	return screenHelperView{State: m.screenHelper.State, Version: m.screenHelper.Version, Error: m.screenHelper.Err}
}

func (h *Manager) finishScreenHelper(m *Machine, next screenHelperInstall) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.screenHelper == nil {
		m.screenHelper = &screenHelperInstall{}
	}
	cur := m.screenHelper
	if next.State == "failed" {
		cur.Attempts++
		cur.NextTry = time.Now().Add(screenHelperRetry)
	} else if next.State == "installed" || next.State == "external" {
		cur.Attempts, cur.NextTry = 0, time.Time{}
	}
	cur.State, cur.Err = next.State, next.Err
	if next.Version != "" {
		cur.Version = next.Version
	}
}

// maybeInstallScreenHelper decides, after a desktop.status answer, whether m needs the release's helper. It returns at
// once while an install runs, inside the retry window, or after the retries were given up.
func (h *Manager) maybeInstallScreenHelper(ctx context.Context, m *Machine) {
	d := h.desktopOf(m)
	if d == nil || !m.isOnline() {
		return
	}
	var reported *proto.ScreenVideoHelper
	if d.ScreenVideo != nil {
		reported = d.ScreenVideo.Helper
	}
	if reported != nil && reported.Managed == "external" {
		h.finishScreenHelper(m, screenHelperInstall{State: "external", Version: reported.Version})
		return
	}
	m.mu.Lock()
	st := m.screenHelper
	busy := st != nil && st.State == "installing"
	gaveUp := st != nil && st.State == "failed" && st.Attempts >= screenHelperGiveUp
	waiting := st != nil && time.Now().Before(st.NextTry)
	start := !busy && !gaveUp && !waiting
	if start {
		if m.screenHelper == nil {
			m.screenHelper = &screenHelperInstall{}
		}
		m.screenHelper.State, m.screenHelper.Err = "installing", ""
	}
	m.mu.Unlock()
	if !start {
		return
	}
	go h.installScreenHelper(m, reported, false)
}

// installScreenHelper resolves the release's helper for m and asks its node to install it.
func (h *Manager) installScreenHelper(m *Machine, reported *proto.ScreenVideoHelper, force bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	src, ok := h.opts.Devices.(helperSource)
	if !ok {
		h.finishScreenHelper(m, screenHelperInstall{State: "unavailable", Err: "this hub has no release source for helpers"})
		return
	}
	m.mu.Lock()
	goos, arch := m.info.OS, m.info.Arch
	m.mu.Unlock()
	urls, f, err := src.HelperDownload(ctx, goos, arch, screenHelperProgram)
	if errors.Is(err, devices.ErrNoHelper) || errors.Is(err, devices.ErrNoHelperSource) {
		h.finishScreenHelper(m, screenHelperInstall{State: "unavailable", Err: "the release has no persona-screen for this computer"})
		return
	}
	if err != nil {
		h.finishScreenHelper(m, screenHelperInstall{State: "failed", Err: err.Error()})
		return
	}
	if !force && reported != nil && reported.Managed == "hub" && reported.SHA256 == f.BinarySHA256 {
		h.finishScreenHelper(m, screenHelperInstall{State: "installed", Version: reported.Version})
		return
	}
	var out struct {
		Version string `json:"version"`
		SHA256  string `json:"sha256"`
	}
	err = m.call(ctx, "screen.helper_install", map[string]any{
		"urls": urls, "size": f.Size, "sha256": f.SHA256, "binary_sha256": f.BinarySHA256,
	}, &out)
	if err != nil {
		var re *rpc.Error
		if errors.As(err, &re) && re.Code == "externally_managed" {
			h.finishScreenHelper(m, screenHelperInstall{State: "external", Err: err.Error()})
			return
		}
		h.finishScreenHelper(m, screenHelperInstall{State: "failed", Err: err.Error()})
		return
	}
	h.finishScreenHelper(m, screenHelperInstall{State: "installed", Version: out.Version})
}

// getDesktopHelper: GET /api/v1/machines/{mid}/desktop/helper, the Persona Screen install state for this machine.
func (h *Manager) getDesktopHelper(w http.ResponseWriter, _ *http.Request, m *Machine) {
	writeJSON(w, m.screenHelperView())
}

// postDesktopHelper: POST /api/v1/machines/{mid}/desktop/helper, install or reinstall the release's helper now
// (clears the backoff and the give-up).
func (h *Manager) postDesktopHelper(w http.ResponseWriter, _ *http.Request, m *Machine) {
	d := h.desktopOf(m)
	if d == nil || !m.isOnline() {
		writeErr(w, http.StatusConflict, i18n.Err("hub-desktop.err_off"))
		return
	}
	var reported *proto.ScreenVideoHelper
	if d.ScreenVideo != nil {
		reported = d.ScreenVideo.Helper
	}
	m.mu.Lock()
	if m.screenHelper == nil {
		m.screenHelper = &screenHelperInstall{}
	}
	m.screenHelper.Attempts, m.screenHelper.NextTry = 0, time.Time{}
	m.screenHelper.State, m.screenHelper.Err = "installing", ""
	m.mu.Unlock()
	go h.installScreenHelper(m, reported, true)
	writeJSON(w, m.screenHelperView())
}
```

- [ ] **Step 5: call the trigger and register the routes**

In `server/internal/extmgr/desktop.go`, in `refreshDesktop`, call the trigger after `keepDesktop`:

```go
	if h.keepDesktop(m, d, asked) {
		h.broadcastMachines()
	}
	h.maybeInstallScreenHelper(ctx, m)
	return h.desktopOf(m)
```

In `server/internal/extmgr/serve.go`, after the desktop route:

```go
	api.HandleFunc("GET /api/v1/machines/{mid}/desktop/helper", withMachine(h.getDesktopHelper))
	api.HandleFunc("POST /api/v1/machines/{mid}/desktop/helper", withMachine(h.postDesktopHelper))
```

- [ ] **Step 6: run the tests**

Run: `go test ./internal/extmgr/ -run 'TestHub(Installs|Skips|Leaves|Records|Backs)|Desktop'` then `go test ./internal/extmgr/...`
Expected: PASS.

- [ ] **Step 7: commit**

```bash
git add server/internal/extmgr/desktop_helper.go server/internal/extmgr/desktop_helper_test.go server/internal/extmgr/machines.go server/internal/extmgr/desktop.go server/internal/extmgr/serve.go
git commit -m "feat(hub): install the Windows screen helper on the node"
```

---
### Task 8: docs and the real-machine check

**Files:**
- Modify: `docs/operations/windows.md` (the section "Persona Screen: the hardware video channel")
- Modify: `native/persona-screen/README.md`
- Modify: `docs/extensions/computer-use.md`

**Interfaces:**
- Consumes: everything above.

- [ ] **Step 1: update the docs**

- `docs/operations/windows.md`: replace "Where the node looks for it" with the hub-delivered install: the release
  lists the helper under `helpers`, the hub hands a Windows node the addresses and hashes, the node verifies and
  installs it into `~/.persona/bin`; say what `PERSONA_SCREEN_HELPER` does (the hub never replaces it); name the
  release-machine toolchain (Rust, `x86_64-pc-windows-gnu`, mingw-w64) and that a release without it skips the helper
  with a note; mention `GET/POST /api/v1/machines/{mid}/desktop/helper` for the state and a manual reinstall.
- `native/persona-screen/README.md`: document the `version` subcommand and the release script.
- `docs/extensions/computer-use.md`: in "Windows video channel", state that the helper is installed by the hub.

- [ ] **Step 2: run the doc checks**

Run on the Devbox:

```bash
python3 scripts/test/test_doc_paths.py
python3 scripts/test/test_doc_sections.py
python3 scripts/test/test_doc_go_paths.py
python3 scripts/ci/claude_md_size_ratchet.py --root .
```

Expected: all pass.

- [ ] **Step 3: full verification on the Devbox**

Run from the repository root (the base is the merge base with origin/main):

```bash
BASE=$(git merge-base HEAD origin/main)
python3 scripts/ci/merge_gofmt.py --root . --base "$BASE" --head HEAD
python3 scripts/ci/changed_ratchets.py --root . --base "$BASE" --head HEAD
python3 scripts/ci/changed_ratchets.py --root . --base "$BASE" --head HEAD --pr-static
python3 scripts/ci/merge_docs_checks.py --root . --base "$BASE" --head HEAD
python3 scripts/ci/merge_wire_types.py --root . --base "$BASE" --head HEAD
python3 -I -B scripts/ci/archguard_delta.py --base "$BASE"
(cd server && CI_BASE_SHA="$BASE" go test -count=1 ./internal/archguard -run 'TestRootPackageSizeOnlyShrinks|TestNodeFlatMicroPackagesOnlyShrink')
(cd server && go test ./internal/extmgr/... ./internal/node/... ./internal/proto/... ./internal/node/screenport/... ./internal/modules/screen-share/nodescreen/...)
(cd server && GOOS=windows go build ./internal/extmgr/... ./internal/node/... ./internal/proto/...)
(cd native/persona-screen && cargo test && cargo clippy --all-targets -- -D warnings && cargo fmt --check)
```

Expected: every command exits 0. Two sets of failures are already on the base and stay as they are: `internal/extmgr`'s
Bun-dependent tests and the `internal/node` root package's environment tests.

- [ ] **Step 4: the real-machine check on itx**

With a release directory that carries a real `persona-screen-windows-amd64.exe.gz` and a hub whose node packages URL
points at it: pair itx's node, leave `screen-share` on, wait for the hub to hand it the helper, then confirm
`desktop.status` reports `screen_video.helper` with the release's sha256 and that a second refresh sends no install.

- [ ] **Step 5: commit**

```bash
git add docs/operations/windows.md native/persona-screen/README.md docs/extensions/computer-use.md
git commit -m "docs(windows): the hub installs the Persona Screen helper"
```

---

## Self-review

- **Spec coverage:** design section 1 (release artifact) is Tasks 1-3; sections 2 and 3 (install call, node-side
  install) are Tasks 4 and 6; section 4 (status reporting) is Task 5; section 5 (hub trigger) is Task 7; the docs and
  the real-machine check are Task 8. The failure modes and the security rules from the design are the tested error
  codes in Tasks 4, 6 and 7.
- **No placeholders:** every step carries its code or its exact command; the base SHA is computed from the tree, not
  pasted.
- **Type consistency:** `streamInstallSource` / `streamHelperState` (Task 4) are what `streamHelperIdentity` reads
  (Task 5); `Media.InstallHelper` (Task 4) is what `screenport.ScreenMethod` calls (Task 6); the hub sends
  `{urls, size, sha256, binary_sha256}` (Task 7), the fields `streamInstallSource` decodes (Task 4);
  `proto.ScreenVideoHelper` (Task 5) is what the hub compares against `update.File.BinarySHA256` (Task 7).
