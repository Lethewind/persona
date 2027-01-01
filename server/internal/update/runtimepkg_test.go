package update

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

func buildEmbeddedDistStub(t *testing.T, program, goos, goarch string, distFiles map[string]string) string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool:", err)
	}
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "go.mod"), []byte("module example.test/runtimepkg\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmdDir := filepath.Join(src, "cmd", program)
	distDir := filepath.Join(cmdDir, "dist")
	if err := os.MkdirAll(distDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range distFiles {
		if err := os.WriteFile(filepath.Join(distDir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mainGo := `package main

import (
	"embed"
	"fmt"
)

//go:embed all:dist
var embedded embed.FS

func main() {
	entries, _ := embedded.ReadDir("dist")
	fmt.Println(len(entries))
}
`
	if err := os.WriteFile(filepath.Join(cmdDir, "main.go"), []byte(mainGo), 0o644); err != nil {
		t.Fatal(err)
	}
	ext := ""
	if goos == "windows" {
		ext = ".exe"
	}
	out := filepath.Join(t.TempDir(), program+"-"+goos+"-"+goarch+ext)
	cmd := exec.Command(goBin, "build", "-buildvcs=false", "-trimpath", "-ldflags", "-s -w", "-o", out, "./cmd/"+program)
	cmd.Dir = src
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=", "GOWORK=off", "GOOS="+goos, "GOARCH="+goarch)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build %s %s/%s: %v\n%s", program, goos, goarch, err, b)
	}
	return out
}

func TestCheckRuntimePackagesAndCheckReplace(t *testing.T) {
	const part = "antigravity-0123456789abcdef.tar.gz"
	emptyDist := map[string]string{"README.md": "Generated: runtime packages\n"}
	fullDist := map[string]string{
		"README.md":  "Generated: runtime packages\n",
		"index.json": `{"persona-antigravity-runtime":["` + part + `"]}` + "\n",
		part:         "packed",
	}
	indexOnlyDist := map[string]string{
		"README.md":  "Generated: runtime packages\n",
		"index.json": "{}\n",
	}

	for _, tc := range []struct {
		program string
		goos    string
		goarch  string
	}{
		{nodeproto.ProgramPersonad, "windows", "amd64"},
		{nodeproto.ProgramPersonad, "linux", "amd64"},
		{nodeproto.ProgramPersonaNode, "darwin", "arm64"},
	} {
		t.Run(tc.program+"-"+tc.goos+"-"+tc.goarch, func(t *testing.T) {
			t.Parallel() // builds programs of its own and only reads them
			empty := buildEmbeddedDistStub(t, tc.program, tc.goos, tc.goarch, emptyDist)
			full := buildEmbeddedDistStub(t, tc.program, tc.goos, tc.goarch, fullDist)
			indexOnly := buildEmbeddedDistStub(t, tc.program, tc.goos, tc.goarch, indexOnlyDist)

			if err := CheckRuntimePackages(empty, tc.program); err == nil || !strings.Contains(err.Error(), "built without go generate ./internal/runtimepkg") {
				t.Fatalf("CheckRuntimePackages(empty) = %v, want error", err)
			}
			if err := CheckRuntimePackages(indexOnly, tc.program); err == nil || !strings.Contains(err.Error(), "built without go generate ./internal/runtimepkg") {
				t.Fatalf("CheckRuntimePackages(indexOnly) = %v, want error", err)
			}
			if err := CheckRuntimePackages(full, tc.program); err != nil {
				t.Fatalf("CheckRuntimePackages(full) = %v, want nil", err)
			}
			// CheckReplace refuses replacing a generated node binary with an empty-dist one,
			// while allowing valid -> valid, empty -> valid (recovery), and empty -> empty (dev).
			if err := CheckReplace(full, empty); err == nil || !strings.Contains(err.Error(), "built without go generate ./internal/runtimepkg") {
				t.Fatalf("CheckReplace(full, empty) = %v, want error", err)
			}
			if err := CheckReplace(full, full); err != nil {
				t.Fatalf("CheckReplace(full, full) = %v, want nil", err)
			}
			if err := CheckReplace(empty, full); err != nil {
				t.Fatalf("CheckReplace(empty, full) = %v, want nil", err)
			}
			if err := CheckReplace(empty, empty); err != nil {
				t.Fatalf("CheckReplace(empty, empty) = %v, want nil", err)
			}
		})
	}

	t.Run("non-node programs and non-Go files pass", func(t *testing.T) {
		t.Parallel()
		mgr := buildEmbeddedDistStub(t, "persona-manager", "linux", "amd64", emptyDist)
		if err := CheckRuntimePackages(mgr, "persona-manager"); err != nil {
			t.Fatalf("persona-manager refused: %v", err)
		}
		link := buildEmbeddedDistStub(t, "persona-link", "windows", "amd64", emptyDist)
		if err := CheckRuntimePackages(link, "persona-link"); err != nil {
			t.Fatalf("persona-link refused: %v", err)
		}
		script := filepath.Join(t.TempDir(), "personad")
		if err := os.WriteFile(script, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := CheckRuntimePackages(script, "personad"); err != nil {
			t.Fatalf("non-Go file refused: %v", err)
		}
	})
}

func TestScanEmbeddedRuntimePackagesChunkBoundary(t *testing.T) {
	// Place both markers right across the 1 MiB streaming chunk boundary so overlap scanning is exercised.
	const boundary = 1 << 20
	var buf bytes.Buffer
	buf.Write(bytes.Repeat([]byte("A"), boundary-4))
	buf.WriteString("dist/index.json")
	buf.Write(bytes.Repeat([]byte("B"), boundary-10))
	buf.WriteString("dist/runtime-sdk-0123456789abcdef.tar.gz")
	buf.WriteString("tail")

	_, hasIndex, hasPart, err := scanEmbeddedRuntimePackages(&buf)
	if err != nil || !hasIndex || !hasPart {
		t.Fatalf("boundary scan: hasIndex=%t hasPart=%t err=%v", hasIndex, hasPart, err)
	}
}

func TestPublishPackagesRejectsEmptyDistAtomically(t *testing.T) {
	emptyWin := buildEmbeddedDistStub(t, nodeproto.ProgramPersonad, "windows", "amd64", map[string]string{
		"README.md": "Generated: runtime packages\n",
	})
	raw, err := os.ReadFile(emptyWin)
	if err != nil {
		t.Fatal(err)
	}
	stage, dst := t.TempDir(), t.TempDir()
	// Include a valid non-node artifact sorted before personad-windows-amd64.exe to ensure nothing is published on failure.
	if err := os.WriteFile(filepath.Join(stage, "persona-link-linux-amd64"), []byte("link"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, "personad-windows-amd64.exe"), raw, 0o755); err != nil {
		t.Fatal(err)
	}
	err = PublishPackages(stage, dst, Build{Version: "v2", Number: 202612070000, Commit: "fixture"}, nil)
	if err == nil || !strings.Contains(err.Error(), "built without go generate ./internal/runtimepkg") {
		t.Fatalf("PublishPackages = %v, want missing runtime packages error", err)
	}
	if entries, err := os.ReadDir(dst); err != nil || len(entries) != 0 {
		t.Fatalf("PublishPackages published partial files on error: %v %v", entries, err)
	}
}
