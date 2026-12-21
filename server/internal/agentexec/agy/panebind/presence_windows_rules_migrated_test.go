//go:build windows

package panebind_test

// Migrated from server/internal/node/agypresence_windows_test.go (#33387, W10-1c2).
// The Windows lock-state classification is the pure stat rule
// panebind.PresenceFile: a missing path (or directory) is LockMissing, an
// existing file is LockUnprobed pending process evidence, and a stat failure is
// LockUnknown. Assertions are preserved verbatim; only the root wrapper resolves
// to the exported domain API and the conversation id uses the migPb fixture.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/agy/panebind"
)

func TestAgyPresenceWindowsNeedsProcessEvidence(t *testing.T) {
	path := filepath.Join(t.TempDir(), migPbTestID+".lock")
	if _, got := panebind.PresenceFile(path); got != panebind.LockMissing {
		t.Fatalf("missing lock: got %d, want missing", got)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, got := panebind.PresenceFile(path); got != panebind.LockUnprobed {
		t.Fatalf("presence file: got %d, want process evidence", got)
	}
	if _, got := panebind.PresenceFile(path + "\x00"); got != panebind.LockUnknown {
		t.Fatalf("failed stat: got %d, want unknown", got)
	}
}
