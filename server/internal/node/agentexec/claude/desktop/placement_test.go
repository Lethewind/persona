package desktop_test

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestPlaceClaudeDesktopUsesInjectedPhysicalResolver proves the node kernel can
// supply its cached physical-directory lookup through the resolver adapter:
// the injected spelling excludes a home-rooted project, while a resolver that
// does not resolve leaves the row placed.
func TestPlaceClaudeDesktopUsesInjectedPhysicalResolver(t *testing.T) {
	realHome := t.TempDir()
	linkHome := filepath.Join(t.TempDir(), "home-link")
	if err := os.Symlink(realHome, linkHome); err != nil {
		t.Skipf("symlinks are unavailable on this platform: %v", err)
	}

	var calls atomic.Int32
	resolve := func(dir string) string {
		calls.Add(1)
		if dir == linkHome {
			return realHome
		}
		return dir
	}
	rows := []proto.Session{{Agent: "claude", SourceKind: proto.SourceClaudeDesktop, RepoRoot: realHome}}
	desktop.Listing{}.Place(rows, linkHome, resolve)
	if rows[0].SpaceID != "" {
		t.Fatalf("physical home became a project: %+v", rows[0])
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("resolver calls = %d, want 1", got)
	}

	// Without a physical spelling the lexical link home does not contain the
	// physical root, so the row is placed as before.
	rows = []proto.Session{{Agent: "claude", SourceKind: proto.SourceClaudeDesktop, RepoRoot: realHome}}
	desktop.Listing{}.Place(rows, linkHome, func(string) string { return "" })
	if rows[0].SpaceID == "" {
		t.Fatal("a project outside the unresolved home should be placed")
	}
}

// TestPlaceClaudeDesktopDefaultResolverStillPlaces ensures the nil resolver keeps
// the package default and does not panic.
func TestPlaceClaudeDesktopDefaultResolverStillPlaces(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "project")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	rows := []proto.Session{{Agent: "claude", SourceKind: proto.SourceClaudeDesktop, RepoRoot: root}}
	desktop.Listing{}.Place(rows, home, nil)
	if want := "codex-project:" + root; rows[0].SpaceID != want {
		t.Fatalf("default placement = %q, want %s", rows[0].SpaceID, want)
	}
}
