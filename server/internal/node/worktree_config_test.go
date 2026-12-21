//go:build !node_shard || node_extgate

package node

import (
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"

	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestNodeConfigureSetsWorktreeBuildCache(t *testing.T) {
	n := &Node{}
	if n.workspaceState.BuildCacheEnabled() {
		t.Fatal("worktreeBuildCache should default to false")
	}
	if _, err := n.handle(t.Context(), "node.configure", json.RawMessage(`{"worktree_build_cache":true}`)); err != nil {
		t.Fatalf("node.configure true: %v", err)
	}
	if !n.workspaceState.BuildCacheEnabled() {
		t.Fatal("worktreeBuildCache should be true after node.configure")
	}
	if _, err := n.handle(t.Context(), "node.configure", json.RawMessage(`{"worktree_build_cache":false}`)); err != nil {
		t.Fatalf("node.configure false: %v", err)
	}
	if n.workspaceState.BuildCacheEnabled() {
		t.Fatal("worktreeBuildCache should be false after rollback node.configure")
	}
}

func TestWorktreeCacheGCPurgeOnToggleOff(t *testing.T) {
	n := &Node{dir: t.TempDir()}
	n.workspaceState.EnableBuildCache(true)

	cacheRoot := filepath.Join(t.TempDir(), localws.TargetCacheDirName)
	cargoEntry := filepath.Join(cacheRoot, "cargo-abc")
	if err := os.MkdirAll(filepath.Join(cargoEntry, "target"), 0o755); err != nil {
		t.Fatal(err)
	}
	n.localWorkspace().RecordWorktreeCacheRoot(cacheRoot)

	if _, err := n.handle(t.Context(), "node.configure", json.RawMessage(`{"worktree_build_cache":false}`)); err != nil {
		t.Fatalf("node.configure false: %v", err)
	}

	waitWithin(t, 3*time.Second, "cacheRoot purged after disabling worktree_build_cache", func() bool {
		_, err := os.Stat(cacheRoot)
		return errors.Is(err, os.ErrNotExist)
	})
}
