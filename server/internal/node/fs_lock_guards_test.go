package node

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/tokenuse"
)

func TestDiscoverCodexSkipsBlockedHomeAndFindsHealthySocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix control socket fixture")
	}
	synctest.Test(t, func(t *testing.T) {
		n := boundedTestNode(t)
		n.codices.scan = func() []codexProcess { return nil }
		n.codices.checked = func() ([]codexProcess, bool) { return nil, true }

		slowRoot, err := os.MkdirTemp("/tmp", "cxs-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(slowRoot) })
		healthyRoot, err := os.MkdirTemp("/tmp", "cxh-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(healthyRoot) })

		slowHome := canonicalCodexHome(filepath.Join(slowRoot, ".codex"), n.home)
		healthyHome := canonicalCodexHome(filepath.Join(healthyRoot, ".codex"), n.home)
		for _, home := range []string{slowHome, healthyHome} {
			ctrl := filepath.Join(home, "app-server-control")
			if err := os.MkdirAll(ctrl, 0o700); err != nil {
				t.Fatal(err)
			}
			listenCodexControlSocket(t, filepath.Join(ctrl, "app-server-control.sock"))
		}
		n.configureCodex(proto.CodexConfig{Homes: []string{slowHome, healthyHome}})
		// Finish a cold healthy scan that outlasts discovery's per-home budget.
		entered, finishHealthy := blockCodexGlobsFor(t, n, healthyHome, &codexAppDBGlob)
		n.indexCodexHome(healthyHome, time.Time{})
		<-entered
		synctest.Sleep(2 * codexHomeScanWait)
		finishHealthy()
		if !n.codexHomeReadable(healthyHome, time.Time{}) {
			t.Fatal("healthy Codex home did not finish indexing")
		}
		blockCodexGlobsFor(t, n, slowHome, &codexAppDBGlob)

		n.discoverCodex()
		if !n.codexHomeStalled(slowHome) {
			t.Fatal("discovery did not pass a still-blocked home")
		}

		servers := n.codexInventory().Servers
		if slices.ContainsFunc(servers, func(s proto.CodexServer) bool { return s.Home == slowHome }) {
			t.Fatalf("discoverCodex probed blocked home socket despite unreadable index: %+v", servers)
		}
		if !slices.ContainsFunc(servers, func(s proto.CodexServer) bool { return s.Home == healthyHome }) {
			t.Fatalf("discoverCodex missed healthy home socket: %+v", servers)
		}
	})
}

func TestUsageSnapshotDoesNotHoldLockDuringCollection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := boundedTestNode(t)

		slowHome := canonicalCodexHome(filepath.Join(t.TempDir(), ".codex"), n.home)
		if err := os.MkdirAll(slowHome, 0o700); err != nil {
			t.Fatal(err)
		}
		n.configureCodex(proto.CodexConfig{Homes: []string{slowHome}})

		entered, unblock := blockCodexGlobsFor(t, n, slowHome, &codexAppDBGlob)

		snapDone := make(chan proto.UsageSnapshot, 1)
		go func() { snapDone <- n.usageSnapshot() }()

		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("usageSnapshot never entered blocked home probe")
		}

		if !n.usageWin.mu.TryLock() {
			t.Fatal("usageSnapshot held usageWin.mu during collection")
		}
		n.usageWin.mu.Unlock()
		n.setUsageWindows(false)

		unblock()
		select {
		case snap := <-snapDone:
			if len(snap.Accounts) != 0 || snap.Enabled {
				t.Fatalf("usageSnapshot re-populated disabled snapshot: %+v", snap)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("usageSnapshot did not finish after unblock")
		}
	})
}

func TestCodexUsageMeterSkipsBlockedHome(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := boundedTestNode(t)
		now := time.Now().UTC()
		rolloutDir := filepath.Join(n.codexHome(), "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
		if err := os.MkdirAll(rolloutDir, 0o700); err != nil {
			t.Fatal(err)
		}
		healthyRollout := filepath.Join(rolloutDir, "rollout-2026-12-03T00-00-00-e1000000-0000-4000-8000-000000000001.jsonl")
		if err := os.WriteFile(healthyRollout, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		slowHome := canonicalCodexHome(filepath.Join(t.TempDir(), ".codex"), n.home)
		slowDir := filepath.Join(slowHome, "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
		if err := os.MkdirAll(slowDir, 0o700); err != nil {
			t.Fatal(err)
		}
		slowRollout := filepath.Join(slowDir, "rollout-2026-12-03T00-00-00-e1000000-0000-4000-8000-000000000002.jsonl")
		if err := os.WriteFile(slowRollout, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		n.configureCodex(proto.CodexConfig{Homes: []string{slowHome}})
		blockCodexGlobsFor(t, n, slowHome, &codexAppDBGlob)

		paths := testSource(n, tokenuse.Codex).Paths(now.Add(-time.Hour))
		if !slices.Contains(paths, healthyRollout) {
			t.Fatalf("codexUsage.paths missed healthy rollout %q: %v", healthyRollout, paths)
		}
		if slices.Contains(paths, slowRollout) {
			t.Fatalf("codexUsage.paths walked blocked home rollout %q: %v", slowRollout, paths)
		}
	})
}

func TestUsageWindowCodexHomesSkipsBlockedHomeBeforeRealPath(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := boundedTestNode(t)
		if err := os.MkdirAll(n.codexHome(), 0o700); err != nil {
			t.Fatal(err)
		}
		slowHome := canonicalCodexHome(filepath.Join(t.TempDir(), ".codex"), n.home)
		if err := os.MkdirAll(slowHome, 0o700); err != nil {
			t.Fatal(err)
		}
		n.configureCodex(proto.CodexConfig{Homes: []string{slowHome}})
		blockCodexGlobsFor(t, n, slowHome, &codexAppDBGlob)

		oldReal := usageRealPath
		usageRealPath = func(p string) string {
			if filepath.Clean(p) == filepath.Clean(slowHome) {
				t.Fatalf("usageRealPath called on blocked Codex home %q", p)
			}
			return oldReal(p)
		}
		t.Cleanup(func() { usageRealPath = oldReal })

		homes := n.usageWindowCodexHomes()
		if !slices.Contains(homes, n.codexHome()) {
			t.Fatalf("usageWindowCodexHomes missed default home: %v", homes)
		}
		if slices.Contains(homes, slowHome) {
			t.Fatalf("usageWindowCodexHomes kept blocked home: %v", homes)
		}
	})
}

func TestUsageSnapshotDoesNotClobberConcurrentRuntimeUsage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := boundedTestNode(t)

		now := time.Now().UTC()
		rolloutDir := filepath.Join(n.codexHome(), "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
		if err := os.MkdirAll(rolloutDir, 0o700); err != nil {
			t.Fatal(err)
		}
		resetAt := now.Add(2 * time.Hour).Unix()
		line := fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","rate_limits":{"plan_type":"plus","primary":{"used_percent":42,"window_minutes":300,"resets_at":%d}}}}`+"\n", now.Format(time.RFC3339), resetAt)
		if err := os.WriteFile(filepath.Join(rolloutDir, "rollout-2026-12-03T00-00-00-e2000000-0000-4000-8000-000000000001.jsonl"), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}

		slowHome := canonicalCodexHome(filepath.Join(t.TempDir(), ".codex"), n.home)
		if err := os.MkdirAll(slowHome, 0o700); err != nil {
			t.Fatal(err)
		}
		n.configureCodex(proto.CodexConfig{Homes: []string{slowHome}})

		entered, unblock := blockCodexGlobsFor(t, n, slowHome, &codexAppDBGlob)

		snapDone := make(chan proto.UsageSnapshot, 1)
		go func() { snapDone <- n.usageSnapshot() }()

		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("usageSnapshot never entered blocked home probe")
		}

		rt := &runtimeConn{}
		rt.hello.Runtime = "opencode"
		payload := fmt.Sprintf(`{"provider":"opencode","name":"OpenCode","account_key":"acct-1","sampled_at":%q,"windows":[{"window_minutes":300,"used_percent":17,"resets_at":%q}]}`,
			now.Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339))
		if !n.usageWin.mu.TryLock() {
			t.Fatal("usageSnapshot held usageWin.mu during collection")
		}
		n.usageWin.mu.Unlock()
		n.runtimeUsageWindows(rt, []byte(payload), now)

		unblock()
		snap := <-snapDone
		if !slices.ContainsFunc(snap.Accounts, func(a proto.UsageNodeAccount) bool { return a.Provider == "opencode" }) {
			t.Fatalf("usageSnapshot dropped concurrent runtime sample: %+v", snap.Accounts)
		}
		if !slices.ContainsFunc(snap.Accounts, func(a proto.UsageNodeAccount) bool { return a.Provider == "codex" }) {
			t.Fatalf("usageSnapshot missed local Codex rollout sample: %+v", snap.Accounts)
		}
	})
}

func TestClaudeDirActiveSinceReleasesMutexBeforeRealPath(t *testing.T) {
	n := &Node{home: t.TempDir()}
	d := newClaudeDirs()
	n.cdirs = d
	pidDir := filepath.Join(t.TempDir(), "claude-profile")
	d.mu.Lock()
	d.byPID = map[int]string{424242: pidDir}
	d.mu.Unlock()

	oldReal := claudeActiveRealPath
	sawUnlocked := false
	claudeActiveRealPath = func(p string) string {
		if d.mu.TryLock() {
			sawUnlocked = true
			d.mu.Unlock()
		} else {
			t.Fatal("claudeDirs.mu held across claudeActiveRealPath syscall")
		}
		return oldReal(p)
	}
	t.Cleanup(func() { claudeActiveRealPath = oldReal })

	if !n.claudeDirActiveSince(t.TempDir(), oldReal(pidDir), time.Now()) {
		t.Fatal("expected claudeDirActiveSince to match live PID dir")
	}
	if !sawUnlocked {
		t.Fatal("claudeActiveRealPath was never invoked")
	}
}
