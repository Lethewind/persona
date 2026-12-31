//go:build !node_shard || node_codex

package node

import (
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/node/codexapptest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testhome"
)

// Every connection is a new Node with an empty Codex registry; the hub hands it the inventory it keeps for the
// computer (the homes, the app-servers, the threads the user joined) in node.configure. The engine is settled before
// that (engine.use is the first call of the manager's handshake), and a report then would have the hub store the empty
// registry over what it kept. The node's reports wait for node.configure's codex, and the first one after it carries
// the hub's inventory with what the node found meanwhile.
func TestCodexInventoryReportWaitsForTheHubsInventory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, home := testNode(t)
		n.codices = newCodexRegistry()
		n.codices.scan = func() []codexProcess { return nil }
		n.codices.checked = nil
		n.logger = log.New(io.Discard, "", 0)
		n.transcriptMetaCache.ClearMetaAndScans()
		n.dir = filepath.Join(home, ".persona")
		reports := make(chan proto.CodexConfig, 64)
		n.codices.report = func(c proto.CodexConfig) { reports <- c }
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); n.runCodex(ctx) }()
		defer func() { cancel(); <-done }()

		n.configured() // engine.use's handler ends with this (node.go "engine.use")
		synctest.Wait()
		select {
		case c := <-reports:
			t.Fatalf("the node reported its Codex inventory before node.configure handed it the hub's: homes=%v joined=%v servers=%v",
				c.Homes, c.Joined, c.Servers)
		default:
		}

		// The manager's node.configure with what the hub kept (devices.connected).
		thread := "c0de-11111111222222223333333344444444"
		work := filepath.Join(home, ".codex-work")
		kept := proto.CodexConfig{Homes: []string{work}, Joined: map[string]string{thread: "one"}}
		if _, err := request(t, n, "node.configure", map[string]any{"machine_id": "box", "codex": kept}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		var first proto.CodexConfig
		select {
		case first = <-reports:
		default:
			t.Fatal("no Codex inventory reported after node.configure handed the hub's")
		}
		if first.Joined[thread] != "one" || len(first.Homes) < 2 {
			t.Fatalf("the first report lost what the hub kept: homes=%v joined=%v", first.Homes, first.Joined)
		}
	})
}

func TestCodexDirsBlockedSkipsDiscoveryHooksSQLiteAndListing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	clearPersonaHome(t)
	t.Setenv("CODEX_HOME", "")
	defaultCodex := filepath.Join(home, ".codex")
	ephemeral := filepath.Join(home, "multica_workspaces_abc", "ws1", "issue-42", "codex-home")
	workCodex := filepath.Join(home, ".codex-work")
	ephemeralThread := "11111111-1111-4111-8111-111111111111"
	workThread := "22222222-2222-4222-8222-222222222222"
	ephemeralRollout, workRollout := codexapptest.SeedDirectoryScan(t, defaultCodex, ephemeral, workCodex, ephemeralThread, workThread)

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
	if codexNativeQueueCache.Has(ephemeral) || codexNativeQueueCache.Has(canonEphemeral) {
		t.Fatal("read the queue inside a blocked home")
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
	testSetKnown(n, []string{claudeWork})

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
	if !slices.Contains(n.claudeDirsOwner().ConfigDirs(), claudeWork) {
		t.Fatalf("partial codex_dirs_blocked configure wiped claude_dirs: %v", n.claudeDirsOwner().ConfigDirs())
	}
	res, err := n.handle(context.Background(), "codex.dirs.list", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("codex.dirs.list: %v", err)
	}
	if m, ok := res.(map[string]any); !ok || m["dirs"] == nil {
		t.Fatalf("unexpected codex.dirs.list result: %#v", res)
	}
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
	testhome.RequireTrue(t, n.codexTemporaryHome(home), "temporary home was not filtered")
	n.sessionScope = &nodeSessionScope{codex: home}
	testhome.RequireFalse(t, n.codexTemporaryHome(home), "a scoped session home must be exempt")
	n.sessionScope, n.allowTempCodexHomes = nil, true
	testhome.RequireFalse(t, n.codexTemporaryHome(home), "the per-node fixture switch did not allow the home")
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

// Each connection starts an empty registry and gets the inventory back from the hub. A home discovery added is still
// retired there once idle; one the user configured, or whose origin the hub does not say, is not.
func TestReconnectedNodeRetiresOnlyDiscoveredHomes(t *testing.T) {
	root, old, kept, first := t.TempDir(), time.Now().Add(-30*time.Hour), []byte(nil), newPruneTestNode(t)
	auto, explicit := testhome.OldDir(t, root, "auto", old), testhome.OldDir(t, root, "explicit", old)
	first.allowTempCodexHomes = true
	first.codices.checked = func() ([]codexProcess, bool) { return []codexProcess{{home: auto}, {home: explicit}}, true }
	first.codices.report = func(c proto.CodexConfig) { kept, _ = json.Marshal(c) }
	first.configureCodex(proto.CodexConfig{Homes: []string{explicit}})
	first.discoverCodex()
	for _, unmarked := range []bool{false, true} {
		var handed proto.CodexConfig
		if err := json.Unmarshal(kept, &handed); err != nil || !slices.Contains(handed.Homes, auto) {
			t.Fatalf("reported inventory %s: %v", kept, err)
		}
		if unmarked { // through a hub from before the field
			handed = proto.CodexConfig{Homes: handed.Homes, LegacyHome: handed.LegacyHome}
		}
		n := newPruneTestNode(t)
		n.allowTempCodexHomes, n.codices.handed = true, false
		n.configureCodex(handed)
		n.codexHanded()
		n.pruneStaleCodexHomes(time.Now(), true)
		if homes := n.codexInventory().Homes; slices.Contains(homes, auto) != unmarked || !slices.Contains(homes, explicit) {
			t.Fatalf("unmarked %t: homes after the prune = %v", unmarked, homes)
		}
	}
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
	testhome.RequireFalse(t, !n.pruneStaleCodexHomes(time.Now(), true) || slices.Contains(r.config.Homes, missing), "a complete handed scan did not retire a missing discovered home")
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
	testhome.RequireFalse(t, n.pruneStaleCodexHomes(time.Now(), true) || !slices.Contains(r.config.Homes, missing), "a home that became live during the scan was removed")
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
	r.appThreadsGen = map[string]appdb.Cursor{missing: {}}
	r.rolloutSnaps = map[string]*rolloutSnapshot{missing: {}}
	r.index = codexhome.NewHomeIndex(0, 0, 0)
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
	if r.index.KnownAbsent(missing) {
		t.Fatal("removed home still has fresh absent state")
	}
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

func TestCodexRegistrationDuringSlowRolloutLookup(t *testing.T) {
	n := remoteTestNode(t)
	codexapptest.CheckRegistration(t, n.codexHome(), n.registerCodexPath, n.registerCodexAssistant,
		func(id string) (string, bool) { src, ok := n.codexSource(id); return src.path, ok }, n.setBlockedCodexDirs)
}

func registrationFixture(root string) codexapptest.Registry {
	n := &Node{home: root, codices: newCodexRegistry(), allowTempCodexHomes: true}
	n.configureCodex(proto.CodexConfig{})
	return codexapptest.Registry{
		Register: n.registerCodexPath, Start: n.registerCodexAssistant, Block: n.setBlockedCodexDirs,
		Configure: n.configureCodex, Inventory: n.codexInventory,
		Lookup: func(id string) (string, bool) { src, ok := n.codexSource(id); return src.path, ok },
	}
}

func TestCodexRegistrationInterleavings(t *testing.T) {
	codexapptest.CheckRegistrationModel(t, registrationFixture)
}
