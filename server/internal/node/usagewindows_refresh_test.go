//go:build !node_shard || node_launcher

package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// usage.windows.refresh runs a polling round before it answers; usage.windows answers what the last round kept.
func TestUsageWindowsRefreshAnswersANewRound(t *testing.T) {
	useFakeClaudeUsageCLI(t)
	prevCodex := codexUsageCLI
	codexUsageCLI = func() (string, error) { return "", os.ErrNotExist }
	t.Cleanup(func() { codexUsageCLI = prevCodex })

	home := t.TempDir()
	defaultDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(defaultDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("PERSONA_TEST_CLAUDE_DEFAULT_DIR", defaultDir)

	nodeDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(nodeDir, "usage"), 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	drop := func(used int) {
		t.Helper()
		data := fmt.Sprintf(`{"rate_limits":{"five_hour":{"used_percentage":%d,"resets_at":%d}},"persona_account":{"email":"me@example.com","plan":"max"}}`, used, now.Add(2*time.Hour).Unix())
		if err := os.WriteFile(filepath.Join(nodeDir, "usage", "claude-work.json"), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	drop(25)

	n := &Node{home: home, dir: nodeDir, cdirs: newClaudeDirs()}
	n.cdirs.scan = func() map[int]procEnv { return nil }
	used := func(snap proto.UsageSnapshot) float64 {
		t.Helper()
		if len(snap.Accounts) != 1 || len(snap.Accounts[0].Windows) != 1 {
			t.Fatalf("snapshot: %+v", snap)
		}
		if d := snap.Accounts[0].Details; d == nil || d.Email != "me@example.com" || d.Plan != "max" {
			t.Fatalf("details: %+v", snap.Accounts[0])
		}
		return snap.Accounts[0].Windows[0].UsedPercent
	}
	if got := used(n.usageSnapshot()); got != 25 {
		t.Fatalf("first answer: %v", got)
	}
	drop(70)
	if got := used(n.usageSnapshot()); got != 25 {
		t.Fatalf("usage.windows answers the kept snapshot: %v", got)
	}
	snap, err := n.usageWindowsRefresh(t.Context(), struct{}{})
	if err != nil || used(snap) != 70 {
		t.Fatalf("refresh: %+v %v", snap, err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := n.usageWindowsRefresh(ctx, struct{}{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("a dropped round is an error: %v", err)
	}

	n.setUsageWindows(false)
	if snap, err := n.usageWindowsRefresh(t.Context(), struct{}{}); err != nil || snap.Enabled || len(snap.Accounts) != 0 {
		t.Fatalf("off: %+v %v", snap, err)
	}
}

// A newer CLI reading of the same account (resets a few seconds apart) takes an older named drop's place and its name,
// so the account keeps one row on the manager, which matches reset seconds exactly; when a fresh drop or one at least
// as new replaces the reading, the named drop keeps its place and its name. A reading that matches the drops
// of two named accounts cannot say which one it is: both drops stay, and so does the reading.
