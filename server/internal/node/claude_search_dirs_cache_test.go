//go:build !node_shard || node_claude

package node

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestClaudeSearchDirsCacheSharesAndClones(t *testing.T) {
	n := &Node{cdirs: newClaudeDirs()}
	n.storeClaudeSearchDirs([]string{"/a", "/b"})

	got := n.cachedClaudeSearchDirs()
	if !slices.Equal(got, []string{"/a", "/b"}) {
		t.Fatalf("cache miss or wrong contents: %v", got)
	}
	// The cached slice is a clone: mutating a returned copy must not poison it.
	got[0] = "mutated"
	if again := n.cachedClaudeSearchDirs(); again[0] != "/a" {
		t.Fatalf("returned cache slice aliases internal storage: %v", again)
	}
}

func TestClaudeSearchDirsCacheExpiresAndGeneration(t *testing.T) {
	n := &Node{cdirs: newClaudeDirs()}
	n.storeClaudeSearchDirs([]string{"/a"})

	n.claudeSearchDirsMu.Lock()
	n.claudeSearchDirsAt = time.Now().Add(-2 * claudeSessionSearchDirsCacheTTL)
	n.claudeSearchDirsMu.Unlock()
	if got := n.cachedClaudeSearchDirs(); got != nil {
		t.Fatal("expected expired search-dir cache to miss")
	}

	// Fresh TTL but a scan generation change must also miss.
	n.storeClaudeSearchDirs([]string{"/a"})
	n.cdirs.mu.Lock()
	n.cdirs.scanGeneration++
	n.cdirs.mu.Unlock()
	if got := n.cachedClaudeSearchDirs(); got != nil {
		t.Fatal("expected generation change to invalidate search-dir cache")
	}
}

func TestClaudeSearchDirsCacheInvalidatedByConfigEdit(t *testing.T) {
	n := &Node{cdirs: newClaudeDirs()}
	n.storeClaudeSearchDirs([]string{"/a"})
	n.setBlockedClaudeDirs([]string{"/blocked"})
	if got := n.cachedClaudeSearchDirs(); got != nil {
		t.Fatal("blocked-config edit did not invalidate search-dir cache")
	}

	n.storeClaudeSearchDirs([]string{"/a"})
	n.setKnownClaudeDirs([]string{filepath.Join(t.TempDir(), "known")})
	if got := n.cachedClaudeSearchDirs(); got != nil {
		t.Fatal("known-config edit did not invalidate search-dir cache")
	}
}

// Two lookups on the same node within the TTL share one resolution: the memo
// is populated by the first and served by the second.
func TestClaudeSearchDirsMemoCoalescesWithinTTL(t *testing.T) {
	usageTempRootsAre(t, filepath.Join(t.TempDir(), "non-temp-zone"))
	home := t.TempDir()
	root := filepath.Join(home, "cfg")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	n, _ := fanoutTestNode(t, root)

	first := n.claudeSessionSearchDirs()
	if len(first) == 0 {
		t.Fatal("expected at least the configured root")
	}
	n.claudeSearchDirsMu.Lock()
	cached := n.claudeSearchDirsCache != nil
	at := n.claudeSearchDirsAt
	n.claudeSearchDirsMu.Unlock()
	if !cached || time.Since(at) > time.Second {
		t.Fatal("first lookup did not populate the memo")
	}
	second := n.claudeSessionSearchDirs()
	if !slices.Equal(first, second) {
		t.Fatalf("memoized search dirs changed within TTL: %v vs %v", first, second)
	}
}
