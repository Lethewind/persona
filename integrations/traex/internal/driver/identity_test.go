package driver

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIdentityBindResolveAndOwnership(t *testing.T) {
	home := t.TempDir()
	id := loadIdentity(home)

	const nodeSID = "persona-session-1"
	const threadID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"

	id.Bind(nodeSID, threadID, true, ownedStarted)

	if got := id.ResolveThread(nodeSID); got != threadID {
		t.Fatalf("ResolveThread(%q) = %q, want %q", nodeSID, got, threadID)
	}
	if got := id.ResolveNodeID(threadID); got != nodeSID {
		t.Fatalf("ResolveNodeID(%q) = %q, want %q", threadID, got, nodeSID)
	}
	if !id.IsOwned(threadID) {
		t.Fatal("canonical thread must be owned after Bind")
	}
	if !id.IsOwned(nodeSID) {
		t.Fatal("node alias must also report owned")
	}
	if id.IsOwned("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb") {
		t.Fatal("unrelated native session must not be owned")
	}

	// Unknown ids pass through unchanged.
	if got := id.ResolveThread("raw-uuid"); got != "raw-uuid" {
		t.Fatalf("unknown ResolveThread = %q", got)
	}
}

func TestIdentityPersistsAcrossRestart(t *testing.T) {
	home := t.TempDir()
	id := loadIdentity(home)
	const threadID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	id.Bind("node-2", threadID, true, ownedAdopted)

	// The state file exists with restrictive permissions.
	path := filepath.Join(home, identityFileName)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("identity state file missing: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("state file perm = %o, want 0600", info.Mode().Perm())
	}

	// Reload from disk: ownership and alias survive a driver restart.
	reloaded := loadIdentity(home)
	if !reloaded.IsOwned(threadID) {
		t.Fatal("ownership did not survive reload")
	}
	if got := reloaded.ResolveNodeID(threadID); got != "node-2" {
		t.Fatalf("alias did not survive reload: %q", got)
	}
	if got := reloaded.ResolveThread("node-2"); got != threadID {
		t.Fatalf("reverse alias did not survive reload: %q", got)
	}
}

func TestIdentityNativeSessionsUnowned(t *testing.T) {
	home := t.TempDir()
	id := loadIdentity(home)
	// A fresh registry owns nothing: native TRAE CLI sessions stay false.
	if id.IsOwned("dddddddd-dddd-4ddd-8ddd-dddddddddddd") {
		t.Fatal("fresh identity must report native sessions unowned")
	}
}

func TestIdentityRebindReplacesPriorAlias(t *testing.T) {
	home := t.TempDir()
	id := loadIdentity(home)
	const threadID = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"

	id.Bind("node-old", threadID, true, ownedStarted)
	id.Bind("node-new", threadID, true, ownedAdopted)

	for i := 0; i < 64; i++ {
		if got := id.ResolveNodeID(threadID); got != "node-new" {
			t.Fatalf("iter %d: ResolveNodeID(%q) = %q, want %q", i, threadID, got, "node-new")
		}
	}

	reloaded := loadIdentity(home)
	for i := 0; i < 64; i++ {
		if got := reloaded.ResolveNodeID(threadID); got != "node-new" {
			t.Fatalf("reloaded iter %d: ResolveNodeID(%q) = %q, want %q", i, threadID, got, "node-new")
		}
	}
	if got := reloaded.ResolveThread("node-new"); got != threadID {
		t.Fatalf("reloaded ResolveThread(node-new) = %q, want %q", got, threadID)
	}
}

func TestIdentityResolveNodeIDDeterministicOnLegacyDuplicateAliases(t *testing.T) {
	home := t.TempDir()
	const threadID = "ffffffff-ffff-4fff-8fff-ffffffffffff"
	path := filepath.Join(home, identityFileName)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	legacy := `{"version":1,"aliases":{"node-b":"` + threadID + `","node-a":"` + threadID + `"}}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}

	reloaded := loadIdentity(home)
	for i := 0; i < 64; i++ {
		if got := reloaded.ResolveNodeID(threadID); got != "node-a" {
			t.Fatalf("iter %d: ResolveNodeID(%q) = %q, want deterministic %q", i, threadID, got, "node-a")
		}
	}
}
