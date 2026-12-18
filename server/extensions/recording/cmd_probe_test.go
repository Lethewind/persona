package recordingext

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestCmdRecordingBuildAndProbe builds the standalone cmd/recording binary and
// exercises its two startup paths: the manifest probe the host sends before
// spawning the process, and a clean EOF shutdown of the stdio loop. This proves
// the nested module builds independently and the entry point is runnable.
func TestCmdRecordingBuildAndProbe(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not available")
	}
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate test source")
	}
	moduleRoot := filepath.Dir(thisFile)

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

	// An empty stdin closes the protocol immediately; the program must exit 0
	// rather than hang or fail.
	serveCtx, cancelServe := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelServe()
	serve := exec.CommandContext(serveCtx, bin)
	serve.Stdin = strings.NewReader("")
	serve.Dir = moduleRoot
	if out, err := serve.CombinedOutput(); err != nil {
		t.Fatalf("recording with closed stdin: %v\n%s", err, out)
	}
}
