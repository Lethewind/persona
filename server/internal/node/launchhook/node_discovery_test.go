package launchhook_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/node/launchhook"
)

func writeExecutable(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// Moved verbatim from the node root's launcher_nodejs_test.go (#33387,
// W10-1b5): the assertion and fixture are unchanged; only the package and
// qualifier changed.
func TestLauncherNodeDirUsesResolvedNPMPrefix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a Unix npm launcher")
	}
	home := t.TempDir()
	prefix := filepath.Join(home, "node-install")
	script := writeExecutable(t, filepath.Join(prefix, "lib", "node_modules", "fixture", "cli.js"), "#!/usr/bin/env node\n")
	matched := filepath.Dir(writeExecutable(t, filepath.Join(prefix, "bin", "node"), "#!/bin/sh\n"))
	other := filepath.Dir(writeExecutable(t, filepath.Join(home, ".local", "bin", "node"), "#!/bin/sh\n"))
	launcher := filepath.Join(other, "claude")
	if err := os.Symlink(script, launcher); err != nil {
		t.Fatal(err)
	}
	matched, err := filepath.EvalSymlinks(matched)
	if err != nil {
		t.Fatal(err)
	}
	if dir, needsNode := launchhook.LauncherNodeDir(launcher); !needsNode || dir != matched {
		t.Fatalf("launcher needs Node: %t, matching bin: %q, want %q", needsNode, dir, matched)
	}
}
