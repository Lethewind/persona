package recordingext

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestCmdRecordingBuildAndProbe builds the standalone cmd/recording binary and
// exercises its two startup paths: the manifest probe the host sends before
// spawning the process, and a clean EOF shutdown of the stdio loop. This proves
// the nested module builds independently and the entry point is runnable.
func TestCmdRecordingBuildAndProbe(t *testing.T) {
	setRecordingBridgeEnv(t)
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not available")
	}
	// go test runs a package's tests in its directory, which is this module's
	// root. runtime.Caller would not do: under -trimpath (set in CI) it returns
	// the import path, not a directory on disk.
	moduleRoot, err := os.Getwd()
	if err != nil {
		t.Fatalf("cannot locate the module root: %v", err)
	}

	bin := filepath.Join(t.TempDir(), "recording")
	buildCtx, cancelBuild := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancelBuild()
	build := exec.CommandContext(buildCtx, goBin, "build", "-o", bin, "./cmd/recording")
	build.Dir = moduleRoot
	build.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/recording: %v\n%s", err, out)
	}

	// manifest probe prints the embedded manifest with the extension id.
	probeCtx, cancelProbe := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelProbe()
	probe := exec.CommandContext(probeCtx, bin, "manifest")
	probe.Dir = moduleRoot
	probe.Env = withoutRecordingHostEnv(os.Environ())
	out, err := probe.CombinedOutput()
	if err != nil {
		t.Fatalf("recording manifest: %v\n%s", err, out)
	}
	var manifest struct {
		ID              string `json:"id"`
		ManifestVersion int    `json:"manifest_version"`
	}
	if err := json.Unmarshal(out, &manifest); err != nil {
		t.Fatalf("manifest probe output is not JSON: %v\n%s", err, out)
	}
	if manifest.ID != extensionID || manifest.ManifestVersion != 1 {
		t.Fatalf("manifest probe = id %q version %d", manifest.ID, manifest.ManifestVersion)
	}

	// The program now declares runtime.http, so ext.Main requires the hub-given
	// socket even for the stdio loop. Feed one initialize (so stdin has bytes
	// and the EOF is a real protocol close rather than the HTTP-only idle case),
	// then close stdin: the program must drain and exit 0 rather than hang or
	// fail. The full two-entry parity is locked in dual_entry_parity_test.go.
	sock := filepath.Join(t.TempDir(), "recording.sock")
	serveCtx, cancelServe := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelServe()
	serve := exec.CommandContext(serveCtx, bin)
	serve.Stdin = strings.NewReader("{\"id\":\"1\",\"method\":\"initialize\",\"params\":{\"protocol\":1}}\n")
	serve.Dir = moduleRoot
	serve.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off", "PERSONA_EXTENSION_SOCKET="+sock)
	if out, err := serve.CombinedOutput(); err != nil {
		t.Fatalf("recording with initialized then closed stdin: %v\n%s", err, out)
	}
}
