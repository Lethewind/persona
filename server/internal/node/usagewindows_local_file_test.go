//go:build (darwin || linux) && (!node_shard || node_launcher)

package node

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/usagequota/orchestrator"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLocalUsageFileRefreshKeepsTheNewestSample(t *testing.T) {
	n := &Node{home: t.TempDir(), dir: t.TempDir(), cdirs: newClaudeDirs()}
	n.cdirs.scan = func() map[int]procEnv { return nil }
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", filepath.Join(n.home, ".codex"))
	cacheAgyUsageLaunchers(t, []proto.Launcher{}, nil, time.Now())
	stubAgyUsagePolling(t)

	dir := makeLocalUsageSourceDir(t, n.dir)
	source := filepath.Join(dir, "custom-plan.json")
	now := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	reset := now.Add(48 * time.Hour)
	write := func(at time.Time, used float64) {
		t.Helper()
		writeLocalUsageFixture(t, source, localUsageFixture(at, fmt.Sprintf(
			`"windows":[{"window_minutes":21600,"used_percent":%g,"resets_at":%q}], "balance":{"amount":"12.340","currency":"USD"}`,
			used, reset.Format(time.RFC3339))), 0o600)
	}
	refresh := func() proto.UsageSnapshot {
		t.Helper()
		got, err := n.usageWindowsRefresh(t.Context(), struct{}{})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	expectAccount := func(snap proto.UsageSnapshot, at time.Time, used float64) proto.UsageNodeAccount {
		t.Helper()
		if !snap.Enabled || len(snap.Accounts) != 1 {
			t.Fatalf("want one active source: %+v", snap)
		}
		a := snap.Accounts[0]
		if a.Provider != "my-provider" || a.Name != "Custom plan" || a.Plan != "Standard" || a.ReadingSource != proto.UsageReadingLocalFile ||
			a.SourceKey == "" || strings.Contains(a.SourceKey, "custom-plan") || !a.SampledAt.Equal(at) {
			t.Fatalf("wrong account metadata: %+v", a)
		}
		if len(a.Windows) != 1 || a.Windows[0].Label != "15d" || a.Windows[0].WindowMinutes != 21600 ||
			a.Windows[0].UsedPercent != used || a.Windows[0].ResetsAt == nil || !a.Windows[0].ResetsAt.Equal(reset) {
			t.Fatalf("wrong window: %+v", a.Windows)
		}
		if a.Balance == nil || a.Balance.Amount != "12.340" || a.Balance.Currency != "USD" {
			t.Fatalf("wrong balance: %+v", a.Balance)
		}
		return a
	}

	write(now, 10)
	if got := n.usageSnapshot(); !got.Enabled || len(got.Accounts) != 0 {
		t.Fatalf("the regular usage RPC polled the registered file: %+v", got)
	}
	first := expectAccount(refresh(), now, 10)

	newer := now.Add(time.Minute)
	write(newer, 30)
	expectAccount(n.usageSnapshot(), now, 10)
	n.refreshUsageWindows(t.Context())
	if next := expectAccount(n.usageSnapshot(), newer, 30); first.SourceKey != next.SourceKey {
		t.Errorf("source changed identity between reads: %q, %q", first.SourceKey, next.SourceKey)
	}
	// A previous scan can still be inside the filesystem after a caller gave up waiting.
	func() {
		write(newer.Add(time.Minute), 95)
		n.usageWin.localFileScan.Lock()
		defer n.usageWin.localFileScan.Unlock()
		ctx, cancel := context.WithTimeout(t.Context(), orchestrator.LocalFileScanBudget)
		defer cancel()
		done := make(chan proto.UsageSnapshot, 1)
		go func() {
			n.refreshUsageWindows(ctx)
			done <- n.usageSnapshot()
		}()
		select {
		case snap := <-done:
			expectAccount(snap, newer, 30)
		case <-ctx.Done():
			t.Fatal("refresh waited on the busy local file scanner")
		}
	}()
	write(now, 99)
	expectAccount(refresh(), newer, 30)
	write(newer, 99)
	expectAccount(refresh(), newer, 30)
	writeLocalUsageFixture(t, source, `{"provider":`, 0o600)
	expectAccount(refresh(), newer, 30)
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	expectAccount(refresh(), newer, 30)

	cleared := newer.Add(time.Minute)
	writeLocalUsageFixture(t, source, localUsageFixture(cleared, `"windows":[]`), 0o600)
	if got := refresh(); !got.Enabled || len(got.Accounts) != 0 {
		t.Fatalf("an intentional clear left an account visible: %+v", got)
	}
	n = &Node{home: n.home, dir: n.dir, cdirs: n.cdirs}
	write(newer, 99)
	if got := refresh(); len(got.Accounts) != 0 {
		t.Fatalf("an older file revived a cleared sample after restart: %+v", got)
	}
	write(cleared.Add(time.Minute), 40)
	expectAccount(refresh(), cleared.Add(time.Minute), 40)

	n.setUsageWindows(false)
	write(cleared.Add(2*time.Minute), 50)
	if got := refresh(); got.Enabled || len(got.Accounts) != 0 {
		t.Fatalf("the off switch exposed a registered account: %+v", got)
	}
	if _, err := os.Stat(source); err != nil {
		t.Fatalf("the off switch touched the user's registration: %v", err)
	}
	n.setUsageWindows(true)
	if got := n.usageSnapshot(); !got.Enabled || len(got.Accounts) != 0 {
		t.Fatalf("re-enabling restored a sample without a refresh: %+v", got)
	}
	expectAccount(refresh(), cleared.Add(2*time.Minute), 50)
}

func TestLocalUsageFilePreservesNameForBuiltInProviderID(t *testing.T) {
	now := time.Now().UTC()
	body := strings.Replace(localUsageFixture(now, `"balance":{"amount":"0","currency":"USD"}`), "my-provider", agyAgent, 1)
	account, ok := orchestrator.ParseLocalUsageFile([]byte(body), now)
	if !ok {
		t.Fatal("the registered source rejected a built-in provider ID")
	}
	key := orchestrator.LocalFileKey("custom-plan.json")
	n := &Node{home: t.TempDir(), dir: t.TempDir()}
	n.usageWin.setAccounts(map[string]proto.UsageNodeAccount{key: {UsageAccount: account, SourceKey: key}}, now)
	n.persistUsageWindows()

	restarted := &Node{home: n.home, dir: n.dir}
	if snap := restarted.usageSnapshot(); len(snap.Accounts) != 1 || snap.Accounts[0].Provider != agyAgent ||
		snap.Accounts[0].Name != "Custom plan" {
		t.Fatalf("the registered account name changed after restart: %+v", snap.Accounts)
	}
}

func makeLocalUsageSourceDir(t *testing.T, stateDir string) string {
	t.Helper()
	dir := filepath.Join(stateDir, "usage", "sources")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeLocalUsageFixture(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func localUsageFixture(at time.Time, data string) string {
	return fmt.Sprintf(`{"provider":"my-provider","name":"Custom plan","plan":"Standard","sampled_at":%q,%s}`, at.Format(time.RFC3339Nano), data)
}
