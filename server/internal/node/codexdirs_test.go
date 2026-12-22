//go:build !node_shard || node_codex

package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testhome"
)

func TestCodexDirsBlockedSkipsDiscoveryHooksSQLiteAndListing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	clearPersonaHome(t)
	t.Setenv("CODEX_HOME", "")
	defaultCodex := filepath.Join(home, ".codex")
	ephemeral := filepath.Join(home, "multica_workspaces_abc", "ws1", "issue-42", "codex-home")
	workCodex := filepath.Join(home, ".codex-work")
	for _, dir := range []string{defaultCodex, ephemeral, workCodex} {
		if err := os.MkdirAll(filepath.Join(dir, "sessions", "2026", "12", "08"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Put a rollout and a queue_*.sqlite file inside the ephemeral home so any accidental scan or sqlite3 spawn is caught.
	ephemeralThread := "11111111-1111-4111-8111-111111111111"
	ephemeralRollout := filepath.Join(ephemeral, "sessions", "2026", "12", "08", "rollout-2026-12-08T00-00-00-"+ephemeralThread+".jsonl")
	if err := os.WriteFile(ephemeralRollout, []byte(`{"type":"session_meta","payload":{"id":"`+ephemeralThread+`","cwd":"/tmp/work"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ephemeral, "queue_1.sqlite"), []byte("not-a-db"), 0o600); err != nil {
		t.Fatal(err)
	}
	workThread := "22222222-2222-4222-8222-222222222222"
	workRollout := filepath.Join(workCodex, "sessions", "2026", "12", "08", "rollout-2026-12-08T00-00-00-"+workThread+".jsonl")
	if err := os.WriteFile(workRollout, []byte(`{"type":"session_meta","payload":{"id":"`+workThread+`","cwd":"/tmp/work"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	origQuery := codexNativeQueueQuery
	var sqliteQueried []string
	codexNativeQueueQuery = func(_ context.Context, db, _ string, _ any) error {
		sqliteQueried = append(sqliteQueried, db)
		return nil
	}
	t.Cleanup(func() { codexNativeQueueQuery = origQuery })

	n, err := New("test")
	if err != nil {
		t.Fatal(err)
	}
	n.allowTempCodexHomes = true
	n.bin = "/usr/local/bin/personad"
	n.codices.scan = func() []codexProcess {
		return []codexProcess{
			{pid: 101, home: ephemeral, endpoint: "unix://" + filepath.Join(ephemeral, "srv.sock")},
			{pid: 102, home: workCodex},
		}
	}
	n.codices.checked = func() ([]codexProcess, bool) { return n.codices.scan(), true }
	var reported []proto.CodexConfig
	n.codices.report = func(cfg proto.CodexConfig) { reported = append(reported, cfg) }
	n.codexHanded()

	// Block ephemeral workspaces and explicitly try to block ~/.codex (default must remain immune).
	n.setBlockedCodexDirs([]string{"~/multica_workspaces_*/**/codex-home", "~/.codex"})
	n.configureCodex(proto.CodexConfig{
		Homes: []string{ephemeral, workCodex},
		Servers: []proto.CodexServer{
			{ID: "srv-eph", Home: ephemeral, Endpoint: "unix://" + filepath.Join(ephemeral, "srv.sock")},
		},
	})

	// 1. configureCodex drops blocked homes/servers while keeping default and unblocked homes.
	inv := n.codexInventory()
	canonDefault := canonicalCodexHome(defaultCodex, home)
	canonEphemeral := canonicalCodexHome(ephemeral, home)
	canonWork := canonicalCodexHome(workCodex, home)
	if slices.Contains(inv.Homes, canonEphemeral) {
		t.Fatalf("blocked ephemeral home retained in inventory: %v", inv.Homes)
	}
	if !slices.Contains(inv.Homes, canonDefault) || !slices.Contains(inv.Homes, canonWork) {
		t.Fatalf("default or work home missing from inventory: %v", inv.Homes)
	}
	if len(inv.Servers) != 0 {
		t.Fatalf("blocked server retained: %+v", inv.Servers)
	}

	// 2. discoverCodex never adds blocked ephemeral home/server to inventory.
	n.discoverCodex()
	inv = n.codexInventory()
	if slices.Contains(inv.Homes, canonEphemeral) || len(inv.Servers) != 0 {
		t.Fatalf("discoverCodex admitted blocked home or server: %+v", inv)
	}
	for _, cfg := range reported {
		if slices.Contains(cfg.Homes, canonEphemeral) {
			t.Fatalf("reported blocked home to hub: %+v", cfg.Homes)
		}
	}

	// 3. ensureCodexHooks never writes hooks.json inside a blocked home.
	n.ensureCodexHooks([]string{canonDefault, canonEphemeral, canonWork})
	if _, err := os.Stat(filepath.Join(ephemeral, "hooks.json")); err == nil {
		t.Fatal("ensureCodexHooks wrote hooks.json into blocked ephemeral home")
	}
	if _, err := os.Stat(filepath.Join(defaultCodex, "hooks.json")); err != nil {
		t.Fatalf("ensureCodexHooks skipped default home: %v", err)
	}

	// 4. Registering and listing sessions never touches the blocked home or its queue_*.sqlite.
	if id := n.registerCodex(ephemeral, ephemeralThread, ephemeralRollout); id != "" {
		t.Fatalf("registerCodex registered blocked thread %q", id)
	}
	workID := n.registerCodex(workCodex, workThread, workRollout)
	if workID == "" {
		t.Fatal("registerCodex failed for unblocked work home")
	}
	rows := n.codexSessions(map[string]bool{})
	if len(rows) != 1 || rows[0].SessionID != workID {
		t.Fatalf("codexSessions = %+v, want only %q", rows, workID)
	}
	for _, db := range sqliteQueried {
		if filepath.Dir(db) == canonEphemeral {
			t.Fatalf("codexNativeQueue queried sqlite inside blocked home: %s", db)
		}
	}

	// 5. listCodexDirs reports default (never blocked), unblocked work home, and blocked running ephemeral home (Sessions: 0).
	listed := n.listCodexDirs()
	byPath := map[string]proto.CodexDir{}
	for _, d := range listed {
		byPath[d.Path] = d
	}
	if d := byPath[canonDefault]; !d.Default || d.Blocked {
		t.Fatalf("default dir entry = %+v", d)
	}
	if d := byPath[canonWork]; d.Blocked || d.Running != 1 || d.Sessions != 1 {
		t.Fatalf("work dir entry = %+v", d)
	}
	if d := byPath[canonEphemeral]; !d.Blocked || d.Running != 1 || d.Sessions != 0 {
		t.Fatalf("blocked ephemeral dir entry = %+v", d)
	}

	// 6. Blocking an already-active home immediately prunes it, its threads, and its sessions;
	// lifting the last pattern ([]string{}) allows re-discovery.
	n.setBlockedCodexDirs([]string{"~/multica_workspaces_*/**/codex-home", "~/.codex-work"})
	if inv := n.codexInventory(); slices.Contains(inv.Homes, canonWork) {
		t.Fatalf("newly blocked work home was not pruned: %v", inv.Homes)
	}
	if rows := n.codexSessions(map[string]bool{}); len(rows) != 0 {
		t.Fatalf("sessions from newly blocked home still listed: %+v", rows)
	}
	n.setBlockedCodexDirs([]string{})
	n.discoverCodex()
	if inv := n.codexInventory(); !slices.Contains(inv.Homes, canonWork) || !slices.Contains(inv.Homes, canonEphemeral) {
		t.Fatalf("unblocked homes not rediscovered: %v", inv.Homes)
	}
}

func TestNodeConfigureCodexDirsBlockedAndListRPC(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	clearPersonaHome(t)
	t.Setenv("CODEX_HOME", "")
	claudeWork := filepath.Join(home, ".claude-work")
	ephemeral := filepath.Join(home, "multica_workspaces_x", "codex-home")
	if err := os.MkdirAll(claudeWork, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ephemeral, 0o755); err != nil {
		t.Fatal(err)
	}
	n, err := New("test")
	if err != nil {
		t.Fatal(err)
	}
	n.allowTempCodexHomes = true
	n.setKnownClaudeDirs([]string{claudeWork})

	// Initial configure with both codex_dirs_blocked and codex filters the blocked home before storing it.
	raw, _ := json.Marshal(map[string]any{
		"codex_dirs_blocked": []string{"~/multica_workspaces_*/**/codex-home"},
		"codex":              proto.CodexConfig{Homes: []string{ephemeral}},
	})
	if _, err := n.handle(context.Background(), "node.configure", raw); err != nil {
		t.Fatalf("node.configure: %v", err)
	}
	if slices.Contains(n.codexInventory().Homes, canonicalCodexHome(ephemeral, home)) {
		t.Fatal("blocked codex home survived node.configure")
	}
	// Partial update with codex_dirs_blocked must preserve known Claude config dirs.
	if !slices.Contains(n.claudeConfigDirs(), claudeWork) {
		t.Fatalf("partial codex_dirs_blocked configure wiped claude_dirs: %v", n.claudeConfigDirs())
	}
	res, err := n.handle(context.Background(), "codex.dirs.list", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("codex.dirs.list: %v", err)
	}
	if m, ok := res.(map[string]any); !ok || m["dirs"] == nil {
		t.Fatalf("unexpected codex.dirs.list result: %#v", res)
	}
	// Ensure no stale background hook timer interferes.
	_ = time.Second
}

// Blocking a home sends the pruned inventory to the hub at once: the copy the hub keeps (hub/codex_inventory.go) loses
// the home on that report, not at the inventory's next change. The same patterns again send nothing.
func TestBlockingCodexDirsReportsTheInventoryAtOnce(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	clearPersonaHome(t)
	t.Setenv("CODEX_HOME", "")
	ephemeral := filepath.Join(home, "multica_workspaces_abc", "ws1", "issue-42", "codex-home")
	workCodex := filepath.Join(home, ".codex-work")
	n, err := New("test")
	if err != nil {
		t.Fatal(err)
	}
	n.allowTempCodexHomes = true
	n.codices.scan = func() []codexProcess { return nil }
	var reported []proto.CodexConfig
	n.codices.report = func(cfg proto.CodexConfig) { reported = append(reported, cfg) }
	n.codexHanded()
	n.configureCodex(proto.CodexConfig{
		Homes:   []string{ephemeral, workCodex},
		Servers: []proto.CodexServer{{ID: "srv-eph", Home: ephemeral, Endpoint: "unix://" + filepath.Join(ephemeral, "srv.sock")}},
	})
	canonEphemeral, canonWork := canonicalCodexHome(ephemeral, home), canonicalCodexHome(workCodex, home)
	if inv := n.codexInventory(); !slices.Contains(inv.Homes, canonEphemeral) || len(inv.Servers) != 1 {
		t.Fatalf("inventory before blocking = %+v, want the ephemeral home and its server", inv)
	}

	reported = nil
	patterns := []string{"~/multica_workspaces_*/**/codex-home"}
	n.setBlockedCodexDirs(patterns)
	if len(reported) != 1 {
		t.Fatalf("reports after blocking = %d, want 1 at once", len(reported))
	}
	if got := reported[0]; slices.Contains(got.Homes, canonEphemeral) || len(got.Servers) != 0 || !slices.Contains(got.Homes, canonWork) {
		t.Fatalf("report after blocking = %+v, want the work home without the blocked one and its server", got)
	}

	reported = nil
	n.setBlockedCodexDirs(patterns)
	if len(reported) != 0 {
		t.Fatalf("the same patterns again reported %d times", len(reported))
	}
}

func newPruneTestNode(t *testing.T) *Node {
	n, _ := testNode(t)
	n.allowTempCodexHomes = false
	n.codices = newCodexRegistry()
	n.codices.liveHomeProcs = map[string]int{}
	n.codices.handed = true
	return n
}

func TestCodexTemporaryHomeScopeAndConfigure(t *testing.T) {
	n := newPruneTestNode(t)
	home := filepath.Join(os.TempDir(), "fixture", ".codex")
	if !n.codexTemporaryHome(home) {
		t.Fatal("temporary home was not filtered")
	}
	n.sessionScope = &nodeSessionScope{codex: home}
	if n.codexTemporaryHome(home) {
		t.Fatal("a scoped session home must be exempt")
	}
	n.sessionScope, n.allowTempCodexHomes = nil, true
	if n.codexTemporaryHome(home) {
		t.Fatal("the per-node fixture switch did not allow the home")
	}
	n.allowTempCodexHomes = false
	n.configureCodex(proto.CodexConfig{Homes: []string{home}})
	testhome.RequireNotContains(t, n.codexInventory().Homes, canonicalCodexHome(home, n.home))
}

func TestConfigureCodexPromotesDiscoveredHomesAtTheRightTime(t *testing.T) {
	n := newPruneTestNode(t)
	n.allowTempCodexHomes = true
	r := n.codices
	r.handed = false
	old := time.Now().Add(-30 * time.Hour)
	root := t.TempDir()
	auto := testhome.OldDir(t, root, "auto", old)
	explicit := testhome.OldDir(t, root, "explicit", old)
	r.autoHomes[auto] = true
	n.configureCodex(proto.CodexConfig{Homes: []string{auto, explicit}})
	testhome.RequireMapKey(t, r.configuredHomes, auto)
	testhome.RequireNoMapKey(t, r.autoHomes, auto)
	r.handed = true
	echoed := testhome.OldDir(t, root, "echoed", old)
	r.autoHomes[echoed] = true
	discoveredServer := testhome.OldDir(t, root, "discovered-server", old)
	r.autoHomes[discoveredServer] = true
	n.configureCodex(proto.CodexConfig{
		Homes:   []string{echoed},
		Servers: []proto.CodexServer{{ID: "discovered-one", Home: discoveredServer, Endpoint: "unix://discovered"}},
	})
	testhome.RequireMapKey(t, r.autoHomes, echoed)
	testhome.RequireMapKey(t, r.autoHomes, discoveredServer)
}

func TestPruneStaleCodexHomesProtectsDefaultLegacyEnvAndServers(t *testing.T) {
	n := newPruneTestNode(t)
	n.allowTempCodexHomes = true
	r := n.codices
	old := time.Now().Add(-30 * time.Hour)
	root := t.TempDir()
	legacy := testhome.OldDir(t, root, "legacy", old)
	server := testhome.OldDir(t, root, "server", old)
	envHome := filepath.Join(root, "env-missing")
	t.Setenv("CODEX_HOME", envHome)
	n.configureCodex(proto.CodexConfig{
		LegacyHome: legacy,
		Servers:    []proto.CodexServer{{ID: "explicit-server", Home: server, Endpoint: "unix://explicit"}},
	})
	homes := []string{n.codexHome(), legacy, envHome, server}
	for _, home := range homes {
		r.autoHomes[canonicalCodexHome(home, n.home)] = true
	}
	testhome.RequireFalse(t, n.pruneStaleCodexHomes(time.Now(), true), "a configured default, legacy, environment or server home was pruned")
	for _, home := range homes {
		testhome.RequireContains(t, r.config.Homes, canonicalCodexHome(home, n.home))
	}
}

func TestPruneStaleCodexHomesRequiresCompleteHandedScan(t *testing.T) {
	n := newPruneTestNode(t)
	r := n.codices
	missing := filepath.Join(t.TempDir(), "missing")
	r.autoHomes[missing] = true
	r.config.Homes = []string{missing}
	r.handed = false
	testhome.RequireFalse(t, n.pruneStaleCodexHomes(time.Now(), true), "prune ran before the hub inventory was handed over")
	r.handed = true
	testhome.RequireFalse(t, n.pruneStaleCodexHomes(time.Now(), false), "prune ran on an incomplete process scan")
	if !n.pruneStaleCodexHomes(time.Now(), true) || slices.Contains(r.config.Homes, missing) {
		t.Fatal("a complete handed scan did not retire a missing discovered home")
	}
}

func TestPruneStaleCodexHomesRechecksLiveBeforeRemoval(t *testing.T) {
	n := newPruneTestNode(t)
	r := n.codices
	missing := filepath.Join(t.TempDir(), "missing")
	r.autoHomes[missing] = true
	r.config.Homes = []string{missing}
	n.pruneBeforeRelock = func() {
		r.mu.Lock()
		r.liveHomeProcs[missing] = 1
		r.mu.Unlock()
	}
	if n.pruneStaleCodexHomes(time.Now(), true) || !slices.Contains(r.config.Homes, missing) {
		t.Fatal("a home that became live during the scan was removed")
	}
}

func TestPruneStaleCodexHomesClosesRemoteAndClearsState(t *testing.T) {
	n := newPruneTestNode(t)
	r := n.codices
	missing := filepath.Join(t.TempDir(), "missing")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	r.remotes["srv"] = &codexRemote{n: n, ctx: ctx, spec: proto.CodexServer{ID: "srv", Home: missing}, cancel: cancel, done: done}
	r.retryBook.Begin("srv", proto.CodexServer{ID: "srv"}, time.Now(), "p")
	r.daemonRestarts = map[string]time.Time{missing: time.Now()}
	r.autoHomes[missing], r.config.Homes = true, []string{missing}
	r.foundHomes = []string{missing}
	r.config.Servers = []proto.CodexServer{{ID: "srv", Home: missing, Endpoint: "unix://control"}}
	r.config.Joined = map[string]string{"thread": "srv"}
	id := "c0de-thread"
	r.threads[id] = codexSource{home: missing}
	r.lastRows = map[string]proto.Session{id: {}}
	r.appThreadsGen = map[string]codexAppThreadsCursor{missing: {}}
	r.rolloutSnaps = map[string]*rolloutSnapshot{missing: {}}
	r.index.homes = map[string]*codexHomeScan{missing: {}}
	_, _, _, _ = codexNativeQueueCache.ReadDB(missing, filepath.Join(missing, "queue_1.sqlite"), time.Minute,
		func(string) string { return "stamp" }, func(context.Context, string, string, any) error { return nil })
	t.Cleanup(func() { codexNativeQueueCache.Delete(missing) })
	testhome.RequireTrue(t, n.pruneStaleCodexHomes(time.Now(), true), "missing home was not pruned")
	testhome.RequireNoMapKey(t, r.remotes, "srv")
	if r.retryBook.Has("srv") {
		t.Fatal("retry book entry for srv should be gone")
	}
	testhome.RequireNoMapKey(t, r.daemonRestarts, missing)
	testhome.RequireNoMapKey(t, r.threads, id)
	testhome.RequireNoMapKey(t, r.lastRows, id)
	testhome.RequireNoMapKey(t, r.appThreadsGen, missing)
	testhome.RequireNoMapKey(t, r.rolloutSnaps, missing)
	testhome.RequireNoMapKey(t, r.autoHomes, missing)
	testhome.RequireNoMapKey(t, r.index.homes, missing)
	testhome.RequireNotContains(t, r.foundHomes, missing)
	if len(r.config.Joined)+len(r.config.Homes)+len(r.config.Servers) != 0 || codexNativeQueueCache.Has(missing) {
		t.Fatal("inventory, joins or native queue cache still contain the pruned home")
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("remote context was not cancelled")
	}
	select {
	case <-done:
	default:
		t.Fatal("remote connection was not closed")
	}
}
