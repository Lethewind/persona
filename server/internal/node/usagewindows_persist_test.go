//go:build !node_shard || node_launcher

package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func reportAgyUsageForPersistence(t *testing.T, n *Node, now time.Time) {
	t.Helper()
	h := new(runtimeConn)
	h.hello.Runtime = "agy"
	data, err := json.Marshal(proto.UsageNodeAccount{
		AccountKey: "agy-account",
		UsageAccount: proto.UsageAccount{
			Provider: "agy", Name: "Antigravity", SampledAt: now.Add(-time.Minute),
			Windows: []proto.UsageWindow{{WindowMinutes: 10080, UsedPercent: 75}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	n.runtimeUsageWindows(h, data, now)
}

func TestUsageWindowsRestoresRuntimeSampleAlongsideLocalFiles(t *testing.T) {
	n, home := testNode(t)
	n.dir = filepath.Join(home, "node")
	now := time.Now().UTC()
	reportAgyUsageForPersistence(t, n, now)

	if runtime.GOOS != "windows" {
		for path, mode := range map[string]os.FileMode{
			filepath.Join(n.dir, "usage"):                 0o700,
			filepath.Join(n.dir, "usage", "windows.json"): 0o600,
		} {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode().Perm(); got != mode {
				t.Errorf("%s permissions = %o, want %o", path, got, mode)
			}
		}
	}

	restarted, _ := testNode(t)
	restarted.dir = n.dir
	// Run startup without starting a polling round.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	restarted.runUsageWindows(ctx)
	if len(restarted.usageWin.accounts) != 1 {
		t.Fatalf("startup did not restore the runtime sample: %+v", restarted.usageWin.accounts)
	}
	rolloutAt(t, restarted.codexHome(), now, "44444444-4444-4444-8444-444444444444", tokenCount(now, 23, 300, now.Add(time.Hour)))

	snap := restarted.usageSnapshot()
	if !snap.Enabled || len(snap.Accounts) != 2 {
		t.Fatalf("want restored Antigravity and locally scanned Codex, got %+v", snap)
	}
	codex, agy := snap.Accounts[0], snap.Accounts[1]
	if codex.Provider != "codex" || len(codex.Windows) != 1 || codex.Windows[0].UsedPercent != 23 {
		t.Errorf("local Codex sample: %+v", codex)
	}
	if agy.Provider != "agy" || agy.AccountKey != "agy-account" || agy.SourceKey != "runtime:agy:agy-account" ||
		!agy.SampledAt.Equal(now.Add(-time.Minute)) || len(agy.Windows) != 1 || agy.Windows[0].UsedPercent != 75 {
		t.Errorf("restored Antigravity sample: %+v", agy)
	}
}

func TestUsageWindowsRestoreFiltersSampleTimes(t *testing.T) {
	n, home := testNode(t)
	n.dir = filepath.Join(home, "node")
	now := time.Now().UTC()
	accounts := map[string]proto.UsageNodeAccount{}
	for source, at := range map[string]time.Time{
		"fresh": now.Add(-time.Minute),
		"old":   now.Add(-usageWindowsMaxAge - time.Second),
		"ahead": now.Add(5*time.Minute + time.Second),
		"zero":  {},
	} {
		accounts[source] = proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{SampledAt: at}, SourceKey: source}
	}
	if err := n.writeUsageWindowsFile(accounts); err != nil {
		t.Fatal(err)
	}
	n.restoreUsageWindows(now)
	if got := n.usageWin.accounts; len(got) != 1 || got["fresh"].SourceKey != "fresh" {
		t.Fatalf("want only the fresh sample, got %+v", got)
	}
}

func TestUsageWindowsRestoreStartsEmptyWithUnreadableCache(t *testing.T) {
	for _, tc := range []struct {
		name, data string
	}{
		{name: "missing"},
		{name: "empty"},
		{name: "corrupt", data: `{"runtime:agy":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, home := testNode(t)
			n.dir = filepath.Join(home, "node")
			if tc.name != "missing" {
				path := n.usageWindowsPath()
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(tc.data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if snap := n.usageSnapshot(); !snap.Enabled || len(snap.Accounts) != 0 {
				t.Fatalf("want an empty snapshot, got %+v", snap)
			}
		})
	}
}

func TestUsageWindowsDisableRemovesPersistedSamples(t *testing.T) {
	n, home := testNode(t)
	n.dir = filepath.Join(home, "node")
	now := time.Now().UTC()
	reportAgyUsageForPersistence(t, n, now)
	if _, err := os.Stat(n.usageWindowsPath()); err != nil {
		t.Fatal(err)
	}
	n.setUsageWindows(false)
	reportAgyUsageForPersistence(t, n, now)
	if snap := n.usageSnapshot(); snap.Enabled || len(snap.Accounts) != 0 {
		t.Fatalf("want a disabled and empty snapshot, got %+v", snap)
	}
	if _, err := os.Stat(n.usageWindowsPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("want the cache file removed, stat returned %v", err)
	}

	restarted, _ := testNode(t)
	restarted.dir = n.dir
	if snap := restarted.usageSnapshot(); !snap.Enabled || len(snap.Accounts) != 0 {
		t.Fatalf("want no cache after restart, got %+v", snap)
	}
}
