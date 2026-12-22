//go:build !hub_shard || hub_update

package hub

import (
	"context"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/update"
)

func TestHubOnlyUpdateNeverFetchesOrInstallsNodePackages(t *testing.T) {
	p := newPublisherWith(t, "v2-202611021700", 202611021700, func(m *update.Manifest) {
		// This advertised platform has no download endpoint. A Hub-only update must
		// succeed without ever requesting it.
		m.Files["plan9-arm"] = update.File{Name: "personad-plan9-arm.gz", Size: 1}
	})
	h, _, _, execs := updatingHub(t, p, "release")
	if h.devicesConfig().AutoUpdateNodes {
		t.Fatal("node updates enabled by default")
	}
	nodes := filepath.Join(t.TempDir(), "absent-nodes")
	t.Setenv("PERSONA_NODE_BINARIES", nodes)
	if _, err := h.upd.check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := h.upd.begin(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	waitForUpdate(t, h.upd, "Hub-only restart", func() bool { return len(execs()) == 1 })
	var pending update.Pending
	if ok, err := update.Load(update.PendingPath(h.upd.dir), &pending); !ok || err != nil {
		t.Fatalf("pending %v %v", ok, err)
	}
	if pending.Nodes != "" {
		t.Fatalf("staged nodes: %s", pending.Nodes)
	}
	h.upd.updateNodes(update.Pending{Nodes: t.TempDir(), FromVersion: pending.FromVersion})
	if _, err := os.Stat(nodes); !os.IsNotExist(err) {
		t.Fatalf("node directory recreated: %v", err)
	}
	h.cfg.AutoUpdateNodes = true
	if !h.devicesConfig().AutoUpdateNodes {
		t.Fatal("explicit policy not handed to manager")
	}
}

// A hub that updated itself alone sets aside the unlabelled node builds of its previous version: the manager would
// hand them out as the hub's own version, and Redeploy would put the old node back (#1825).
func TestHubOnlyUpdateSetsAsideOldNodeBuilds(t *testing.T) {
	nodes := t.TempDir()
	t.Setenv("PERSONA_NODE_BINARIES", nodes)
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(nodes, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("personad-linux-arm64", "v1 build")           // left by the last deploy: passes for the hub's version
	write("personad-darwin-arm64", "a release's build") // labelled: says what it is, stays
	write("personad-darwin-arm64.version", "v1-202611010000\n")
	write("persona-node-linux-arm64", "persona-node") // only ever used with a matching version file
	write("persona-node-linux-arm64.version", "v1\n")
	write("personad-linux-arm64.gz", "an archive") // not a build
	h := newTestHub(t)
	h.version = "v2"

	h.upd.updateNodes(update.Pending{FromVersion: "v2"}) // the same version again: still the hub's own
	if _, err := os.Stat(filepath.Join(nodes, "personad-linux-arm64")); err != nil {
		t.Fatalf("a reinstall of the same version moved the hub's own build: %v", err)
	}

	h.upd.updateNodes(update.Pending{FromVersion: "v1"})
	if _, err := os.Stat(filepath.Join(nodes, "personad-linux-arm64")); !os.IsNotExist(err) {
		t.Fatalf("the v1 build still passes for v2: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(nodes, "personad-linux-arm64.prev")); err != nil || string(b) != "v1 build" {
		t.Fatalf("set aside: %q %v", b, err)
	}
	for _, kept := range []string{"personad-darwin-arm64", "personad-darwin-arm64.version", "persona-node-linux-arm64",
		"persona-node-linux-arm64.version", "personad-linux-arm64.gz"} {
		if _, err := os.Stat(filepath.Join(nodes, kept)); err != nil {
			t.Errorf("%s: %v", kept, err)
		}
	}

	// Node updates on: the release's builds replace them (TestUpdateNodesBinariesInPlace), and one the release does not
	// bring goes aside all the same (TestUpdateNodesSetsAsideWhatTheReleaseDoesNotCarry).
	h.cfg.AutoUpdateNodes = true
	write("personad-linux-amd64", "v2 build")
	h.version = "v3"
	h.upd.updateNodes(update.Pending{FromVersion: "v2"})
	if _, err := os.Stat(filepath.Join(nodes, "personad-linux-amd64")); !os.IsNotExist(err) {
		t.Fatalf("the v2 build still passes for v3 with node updates on: %v", err)
	}
}

func TestUpdaterReadsPrivateFileSource(t *testing.T) {
	h := newTestHub(t)
	dir := t.TempDir()
	manifest := `{"version":"v2","build":202611021700,"files":{"linux-amd64":{"name":"personad-linux-amd64.gz"}}}`
	if err := os.WriteFile(filepath.Join(dir, "latest.json"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	h.build.UpdateURL = "file://" + dir
	if _, err := h.upd.check(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestHubOnlySlotKeepsRemoteAgentsIndependent(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, m, _, _ := updatingHub(t, p, "release")
	setSessions(m, proto.Session{SessionID: "long-task", Status: proto.StatusWorking, Host: proto.EngineHerdr})
	h.slot = &hubedge.Slot{}
	if busy := h.updateBusy(); len(busy) != 0 {
		t.Fatalf("remote node held Hub-only switch: %+v", busy)
	}
	setSessions(m, proto.Session{SessionID: "direct-assistant", Status: proto.StatusWorking})
	if len(h.updateBusy()) != 1 {
		t.Fatal("unknown remote assistant was not protected")
	}
	m.info.NodeUpdate = true
	if len(h.updateBusy()) != 0 {
		t.Fatal("resident node should survive transport reconnect")
	}
	m.info.NodeUpdate = false
	setSessions(m, proto.Session{SessionID: "long-task", Status: proto.StatusWorking, Host: proto.EngineHerdr})
	h.cfg.AutoUpdateNodes = true
	if len(h.updateBusy()) != 1 {
		t.Fatal("fleet update did not wait for agent")
	}
	h.cfg.AutoUpdateNodes = false
	m.cfg.Kind = "local"
	if len(h.updateBusy()) != 1 {
		t.Fatal("local agent was not protected")
	}
}

func TestUpdateBusyIgnoresDisplayMirrorCards(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, m, _, _ := updatingHub(t, p, "release")
	h.slot = &hubedge.Slot{}
	setSessions(m,
		proto.Session{SessionID: "main", Title: "Main", Assistant: true, Status: proto.StatusIdle, State: proto.StateNeedsYou, PendingInteractions: 1},
		proto.Session{SessionID: "side", Title: "Remote task", Status: proto.StatusIdle, State: proto.StateNeedsYou, PendingInteractions: 1, Host: proto.EngineHerdr},
	)
	unwaited := proto.Interaction{ID: "ix_main_later", MachineID: "box", SessionID: "main", Kind: proto.IxQuestion,
		ToolName: "ask_user", Resumable: true, CreatedAt: time.Now(), ExpiresAt: time.Now().Add(2 * time.Hour)}
	origin, mirror := mirrorPairForTest("ix_remote_permission")
	h.takeFleetInteractions([]proto.Interaction{unwaited, origin, mirror})
	if busy := h.updateBusy(); len(busy) != 0 {
		t.Fatalf("a display copy alone made Main block a hub-only update: %+v", busy)
	}
}

// A conversation waiting only on restart-safe unwaited cards does not hold the update: no turn waits on them and
// they outlive a restart (#7392, #30725). A waiting question's card, another card next to it, a card the hub was not
// shown, or a running turn still do.
func TestUpdateDoesNotWaitForUnwaitedCards(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, m, _, _ := updatingHub(t, p, "release")
	conv := func(pending int, status string) proto.Session {
		return proto.Session{SessionID: "conv1", Title: "Release chat", Assistant: true, Status: status, State: proto.StateNeedsYou,
			PendingInteractions: pending}
	}
	question := func(id string, unwaited bool) proto.Interaction {
		return proto.Interaction{ID: id, MachineID: "box", SessionID: "conv1", Kind: proto.IxQuestion, ToolName: "ask_user",
			Resumable: unwaited, CreatedAt: time.Now(), ExpiresAt: time.Now().Add(2 * time.Hour)}
	}
	for _, c := range []struct {
		name  string
		sess  proto.Session
		cards []proto.Interaction
		busy  bool
	}{
		{"persistent owner batch", conv(1, proto.StatusIdle), []proto.Interaction{{ID: "ix_owner_batch", MachineID: "box", SessionID: "conv1", Kind: proto.IxPermission, ToolName: "owner_action_batch", ApprovalBatchID: "oab_test", OwnerProposal: true, Resumable: true, NoExpiry: true}}, false},
		{"ask_user and owner item", conv(2, proto.StatusIdle), []proto.Interaction{question("ix_later1", true), {ID: "ix_owner_item", MachineID: "box", SessionID: "conv1", Kind: proto.IxPermission, ToolName: "persona_settings", ApprovalBatchID: "oab_test", ApprovalItemID: "oai_test", OwnerProposal: true, Resumable: true, NoExpiry: true}}, false},
		{"a waiting question", conv(1, proto.StatusIdle), []proto.Interaction{question("ix_wait1", false)}, true},
		{"another card next to it", conv(2, proto.StatusIdle), []proto.Interaction{question("ix_later1", true), question("ix_wait1", false)}, true},
		{"a card the hub was not shown", conv(2, proto.StatusIdle), []proto.Interaction{question("ix_later1", true)}, true},
		{"its turn running", conv(1, proto.StatusWorking), []proto.Interaction{question("ix_later1", true)}, true},
		{"its terminal blocked", conv(1, proto.StatusBlocked), []proto.Interaction{question("ix_later1", true)}, true},
	} {
		setSessions(m, c.sess)
		h.takeFleetInteractions(c.cards)
		if allowed := h.verifyIdleRoster(true) == nil; allowed == c.busy {
			t.Errorf("%s: final release allowed=%t", c.name, allowed)
		}
		if busy := h.updateBusy(); (len(busy) == 1) != c.busy || len(busy) > 1 {
			t.Errorf("%s: busy %+v, want busy %v", c.name, busy, c.busy)
		}
	}
}

// Orca's terminals belong to the Orca app, not to the node, so on a remote node that is not resident an Orca session
// does not hold a Hub-only switch, as herdr's does not (#17049); a fleet update and a local node still wait for it.
func TestHubOnlySlotKeepsRemoteOrcaAgentsIndependent(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, m, _, _ := updatingHub(t, p, "release")
	h.slot = &hubedge.Slot{}
	working := proto.Session{SessionID: "orca-task", Status: proto.StatusWorking, Host: proto.EngineOrca}
	waiting := proto.Session{SessionID: "orca-question", Status: proto.StatusBlocked, State: proto.StateNeedsYou, Host: proto.EngineOrca}
	setSessions(m, working, waiting)
	if busy := h.updateBusy(); len(busy) != 0 {
		t.Fatalf("remote Orca sessions held a Hub-only switch: %+v", busy)
	}
	h.cfg.AutoUpdateNodes = true
	if len(h.updateBusy()) != 2 {
		t.Fatal("fleet update did not wait for Orca's agents")
	}
	h.cfg.AutoUpdateNodes = false
	m.cfg.Kind = "local"
	if len(h.updateBusy()) != 2 {
		t.Fatal("local Orca agents were not protected")
	}
}

func TestUpdateBusyRunnerCapabilityMatrix(t *testing.T) {
	// The hosted-session signal is either the legacy node_runner_v1 capability (older nodes with the opt-in
	// switch) or session_host_v1 (current nodes, which announce only that name).
	for _, capName := range []string{"", nodeproto.NodeRunner, nodeproto.SessionHost} {
		hosted := capName != ""
		for _, resident := range []bool{false, true} {
			for _, local := range []bool{false, true} {
				for _, slots := range []bool{false, true} {
					for _, auto := range []bool{false, true} {
						p := newPublisher(t, "v2-202611021700", 202611021700)
						h, m, _, _ := updatingHub(t, p, "release")
						h.cfg.AutoUpdateNodes = auto
						if slots {
							h.slot = &hubedge.Slot{}
						} else {
							h.slot = nil
						}
						if local {
							m.cfg.Kind = "local"
						}
						m.info.NodeUpdate = resident
						m.info.Protocol = nodeproto.Version
						if hosted {
							m.info.Capabilities = []string{capName}
						}
						setSessions(m, proto.Session{SessionID: "conversation", Status: proto.StatusWorking}, proto.Session{SessionID: "approval", State: proto.StateNeedsYou})
						// session_host_v1 exempts on any non-local machine; the legacy runner and the pre-existing
						// conditions still need a resident node with an edge slot (and, without a hosting signal, Hub-only).
						exempt := !local && (capName == nodeproto.SessionHost || slots && resident && (capName == nodeproto.NodeRunner || !auto))
						wantBusy := !exempt
						got := h.updateBusy()
						if (len(got) > 0) != wantBusy {
							t.Fatalf("cap=%q hosted=%v resident=%v local=%v slot=%v auto=%v busy=%+v", capName, hosted, resident, local, slots, auto, got)
						}
					}
				}
			}
		}
	}
}

// A current node announces only session_host_v1 (current nodes no longer append node_runner_v1). Its runner-hosted
// working sessions must still be excluded from the Hub self-update busy list on a remote resident machine, exactly
// like the legacy node_runner_v1 signal; without either capability the session blocks the update.
func TestUpdateBusySessionHostCapabilitySkipsHostedSessions(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, m, _, _ := updatingHub(t, p, "release")
	h.cfg.AutoUpdateNodes = true
	h.slot = &hubedge.Slot{}
	setSessions(m, proto.Session{SessionID: "conversation", Status: proto.StatusWorking})

	m.mu.Lock()
	m.info.NodeUpdate = true
	m.info.Protocol = nodeproto.Version
	m.info.Capabilities = []string{nodeproto.SessionHost}
	m.mu.Unlock()
	if busy := h.updateBusy(); len(busy) != 0 {
		t.Fatalf("session_host_v1 remote resident sessions must outlive the Hub switch: %+v", busy)
	}

	m.mu.Lock()
	m.info.Capabilities = nil
	m.mu.Unlock()
	if busy := h.updateBusy(); len(busy) != 1 || busy[0].SessionID != "conversation" {
		t.Fatalf("a remote working session without a hosted capability must block the Hub update: %+v", busy)
	}
}

func TestUpdateBusyRunnerStillProtectsDeploymentAndLegacyHandshake(t *testing.T) {
	p := newPublisher(t, "v2-202611021700", 202611021700)
	h, m, _, _ := updatingHub(t, p, "release")
	h.cfg.AutoUpdateNodes = true
	h.slot = &hubedge.Slot{}
	setSessions(m, proto.Session{SessionID: "conversation", Status: proto.StatusWorking})
	m.mu.Lock()
	m.info.NodeUpdate = true
	m.info.Capabilities = []string{nodeproto.NodeRunner}
	m.info.Protocol = 0
	m.mu.Unlock()
	if len(h.updateBusy()) != 1 {
		t.Fatal("pre-handshake peer incorrectly trusted")
	}
	m.mu.Lock()
	m.info.Protocol = nodeproto.Version
	m.snap = &proto.Machine{Deploying: true}
	m.mu.Unlock()
	if got := h.updateBusy(); len(got) != 1 || got[0].SessionID != "" {
		t.Fatalf("deploying computer not protected: %+v", got)
	}
}
