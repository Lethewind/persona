//go:build !windows

package peerrelaytest_test

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hooks"
	"github.com/nwverse/persona/server/internal/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodecmd"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/stoploss"
	"github.com/nwverse/persona/server/internal/wireids"
)

func seedStopLossSpool(t *testing.T, dataDir string, sessionIDs ...string) {
	t.Helper()
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sp := hooks.OpenSpool(filepath.Join(dataDir, hooks.SpoolFile))
	now := time.Now()
	for i, sid := range sessionIDs {
		raw, err := json.Marshal(hookwire.Input{
			SessionID:     wireids.SessionID(sid),
			HookEventName: "Stop",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sp.Add(hooks.NewEntry("sp-"+sid+"-"+string(rune('a'+i)), now, "hook", nodeclient.Request{
			Kind:  "hook",
			Input: raw,
		})); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStopLossOfflineReconnectBarrierBlocksUntilControlSyncAndFiltersCancelled(t *testing.T) {
	origRetry := hooks.ReplayRetryAfter
	hooks.ReplayRetryAfter = []time.Duration{25 * time.Millisecond}
	t.Cleanup(func() { hooks.ReplayRetryAfter = origRetry })

	home, err := os.MkdirTemp("/tmp", "slb-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	personaHome := filepath.Join(home, "p")
	t.Setenv("HOME", home)
	t.Setenv("PERSONA_HOME", personaHome)
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	t.Setenv("HERDR_PANE_ID", "")
	t.Setenv("CODEX_THREAD_ID", "")

	cfg := node.DefaultLocalConfig()
	seedStopLossSpool(t, cfg.DataDir, "sess-offline-cancel")

	ctx, cancel := context.WithCancel(t.Context())
	transport, err := node.OpenResidentTransport(ctx, cfg)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	runtimes := node.NewRuntimeHost("test", cfg.DataDir, cfg.RuntimePath)
	extra := make(chan net.Conn, 1)
	attachDone := make(chan error, 1)
	go func() {
		attachDone <- node.AttachWithTransport(ctx, func() (*node.Node, error) {
			return node.New("test", func(m *node.Methods, _, _ string, _ *log.Logger) {
				nodecmd.BindStopLossWithFence(m, stoploss.NewFence(), nil)
			})
		}, extra, runtimes, transport)
	}()

	cNode, cMgr := net.Pipe()
	mgr := rpc.New("manager", cMgr)
	mgr.EnableLanes(nodeproto.ControlLane, nodeproto.BulkLane)

	var stateLoadCalls atomic.Int32
	var allowStateLoad atomic.Bool
	stateFailed := make(chan struct{})
	var failOnce sync.Once
	var hookEventsMu sync.Mutex
	var hookEvents []string

	mgr.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		switch method {
		case "state.load":
			stateLoadCalls.Add(1)
			if !allowStateLoad.Load() {
				failOnce.Do(func() { close(stateFailed) })
				// Simulate transient state.load failure so stateMissed closes on the node!
				return nil, errors.New("state.load temporarily unavailable")
			}
			return map[string]any{"sessions": map[string]any{}}, nil
		default:
			return map[string]any{}, nil
		}
	}
	mgr.OnEvent = func(event string, params json.RawMessage) {
		if event == "hook.event" {
			hookEventsMu.Lock()
			hookEvents = append(hookEvents, string(params))
			hookEventsMu.Unlock()
		}
	}

	mgrDone := make(chan struct{})
	go func() {
		defer close(mgrDone)
		_ = mgr.Serve(ctx, cMgr)
	}()
	t.Cleanup(func() {
		cancel()
		_ = cMgr.Close()
		_ = cNode.Close()
		transport.Close()
		<-mgrDone
		<-attachDone
	})
	extra <- cNode

	// Handshake as N Manager advertising stoploss_sync_v1.
	infoCtx, infoCancel := context.WithTimeout(ctx, 10*time.Second)
	defer infoCancel()
	var info map[string]any
	if err := mgr.Call(infoCtx, "node.info", nodeproto.NodeInfoQuery{
		ManagerFeatures: []string{nodeproto.NodeLanes, nodeproto.StopLossSync},
	}, &info); err != nil {
		t.Fatalf("node.info: %v", err)
	}

	// Wait until first state.load fails (triggering stateMissed on the node).
	select {
	case <-stateFailed:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for node state.load attempt")
	}

	// Even after stateMissed fires AND retried state.load succeeds (without stop_loss),
	// spool MUST remain fenced until stop-loss ControlLane sync arrives!
	allowStateLoad.Store(true)
	sp := hooks.OpenSpool(filepath.Join(cfg.DataDir, hooks.SpoolFile))
	holdTimer := time.NewTimer(150 * time.Millisecond)
	<-holdTimer.C
	if left := sp.Load(); len(left) != 1 {
		t.Fatalf("spool drained before ControlLane stop-loss sync! left=%d", len(left))
	}
	hookEventsMu.Lock()
	earlyHooks := len(hookEvents)
	hookEventsMu.Unlock()
	if earlyHooks != 0 {
		t.Fatalf("offline spool executed before stop-loss sync! events=%v", hookEvents)
	}

	// Push authoritative cancel directive over ControlLane -> releases fence and drops cancelled offline backlog!
	syncCtx, syncCancel := context.WithTimeout(ctx, 5*time.Second)
	defer syncCancel()
	var syncRes proto.StopLossSyncResult
	if err := mgr.Call(syncCtx, nodeproto.MethodStopLossSync, proto.StopLossSyncParams{
		Snapshot: proto.StopLossSnapshot{
			Revision:  12,
			MachineID: wireids.MachineID("box-offline"),
			Directives: []proto.StopLossDirective{
				{ID: "sl-offline-1", Scope: proto.StopLossScopeMachine, Target: "box-offline", Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: 12},
			},
		},
	}, &syncRes); err != nil {
		t.Fatalf("MethodStopLossSync: %v", err)
	}
	if syncRes.AppliedRevision != 12 {
		t.Fatalf("AppliedRevision = %d, want 12", syncRes.AppliedRevision)
	}

	// Spool drains (cancelled entry dropped, ZERO hook.event executions sent to Manager).
	deadline := time.Now().Add(5 * time.Second)
	for len(sp.Load()) != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("spool did not drain after ControlLane release; left=%d", len(sp.Load()))
		}
		wt := time.NewTimer(20 * time.Millisecond)
		<-wt.C
	}
	hookEventsMu.Lock()
	afterHooks := len(hookEvents)
	hookEventsMu.Unlock()
	if afterHooks != 0 {
		t.Fatalf("cancelled offline spool entry must NEVER execute! events=%v", hookEvents)
	}
}

func TestStopLossOfflineReconnectLegacyNMinus1ManagerNoDeadlock(t *testing.T) {
	origRetry := hooks.ReplayRetryAfter
	hooks.ReplayRetryAfter = []time.Duration{25 * time.Millisecond}
	t.Cleanup(func() { hooks.ReplayRetryAfter = origRetry })

	home, err := os.MkdirTemp("/tmp", "slleg-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	personaHome := filepath.Join(home, "p")
	t.Setenv("HOME", home)
	t.Setenv("PERSONA_HOME", personaHome)
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	t.Setenv("HERDR_PANE_ID", "")
	t.Setenv("CODEX_THREAD_ID", "")

	cfg := node.DefaultLocalConfig()
	seedStopLossSpool(t, cfg.DataDir, "sess-legacy-ok")

	ctx, cancel := context.WithCancel(t.Context())
	transport, err := node.OpenResidentTransport(ctx, cfg)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	runtimes := node.NewRuntimeHost("test", cfg.DataDir, cfg.RuntimePath)
	extra := make(chan net.Conn, 1)
	attachDone := make(chan error, 1)
	go func() {
		attachDone <- node.AttachWithTransport(ctx, func() (*node.Node, error) {
			return node.New("test")
		}, extra, runtimes, transport)
	}()

	var legacyLoadAttempts atomic.Int32
	cNode, cMgr := net.Pipe()
	mgr := rpc.New("legacy-manager", cMgr)
	mgr.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "state.load" {
			if legacyLoadAttempts.Add(1) == 1 {
				return nil, errors.New("state.load failed on first attempt on legacy manager")
			}
			return map[string]any{"sessions": map[string]any{}}, nil
		}
		return map[string]any{}, nil
	}
	mgrDone := make(chan struct{})
	go func() {
		defer close(mgrDone)
		_ = mgr.Serve(ctx, cMgr)
	}()
	t.Cleanup(func() {
		cancel()
		_ = cMgr.Close()
		_ = cNode.Close()
		transport.Close()
		<-mgrDone
		<-attachDone
	})
	extra <- cNode

	// Legacy N-1 Manager omits stoploss_sync_v1 in node.info -> MarkLegacyReady() releases fence immediately!
	infoCtx, infoCancel := context.WithTimeout(ctx, 10*time.Second)
	defer infoCancel()
	var info map[string]any
	if err := mgr.Call(infoCtx, "node.info", nodeproto.NodeInfoQuery{
		ManagerFeatures: []string{nodeproto.NodeLanes},
	}, &info); err != nil {
		t.Fatalf("legacy node.info: %v", err)
	}

	// Spool must drain promptly without deadlocking on stopLossFence!
	sp := hooks.OpenSpool(filepath.Join(cfg.DataDir, hooks.SpoolFile))
	deadline := time.Now().Add(5 * time.Second)
	for len(sp.Load()) != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("N-1 legacy Manager deadlocked spool replay! left=%d", len(sp.Load()))
		}
		wt := time.NewTimer(20 * time.Millisecond)
		<-wt.C
	}
}

func TestStopLossNodeManagerEpochFenceSessionStartGateAndAsyncEvent(t *testing.T) {
	t.Setenv(resident.EnvNodeManagerEpochMode, "enforce")
	home, err := os.MkdirTemp("/tmp", "slep-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	t.Setenv("PERSONA_HOME", filepath.Join(home, "p"))
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	t.Setenv("HERDR_PANE_ID", "")
	t.Setenv("CODEX_THREAD_ID", "")

	cfg := node.DefaultLocalConfig()
	ctx, cancel := context.WithCancel(t.Context())
	transport, err := node.OpenResidentTransport(ctx, cfg)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	runtimes := node.NewRuntimeHost("test", cfg.DataDir, cfg.RuntimePath)
	extra := make(chan net.Conn, 4)
	attachDone := make(chan error, 1)
	go func() {
		attachDone <- node.AttachWithTransport(ctx, func() (*node.Node, error) {
			return node.New("test", func(m *node.Methods, _, _ string, _ *log.Logger) {
				nodecmd.BindStopLossWithFence(m, stoploss.NewFence(), nil)
			})
		}, extra, runtimes, transport)
	}()
	t.Cleanup(func() {
		cancel()
		transport.Close()
		<-attachDone
	})

	connectMgr := func(epoch int64) (*rpc.Peer, func()) {
		cNode, cMgr := net.Pipe()
		mgr := rpc.New("mgr", cMgr)
		mgr.EnableLanes(nodeproto.ControlLane, nodeproto.BulkLane)
		mgr.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == "state.load" {
				return map[string]any{"sessions": map[string]any{}, "stop_loss": proto.StopLossSnapshot{Revision: 1, MachineID: "box-ep"}}, nil
			}
			return map[string]any{}, nil
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = mgr.Serve(ctx, cMgr)
		}()
		extra <- cNode
		infoCtx, infoCancel := context.WithTimeout(ctx, 10*time.Second)
		defer infoCancel()
		var info map[string]any
		if err := mgr.Call(infoCtx, "node.info", nodeproto.NodeInfoQuery{
			ManagerFeatures: []string{nodeproto.NodeLanes, nodeproto.StopLossSync},
			ManagerScope:    "assistant",
			ManagerEpoch:    epoch,
		}, &info); err != nil {
			t.Fatalf("node.info(epoch=%d): %v", epoch, err)
		}
		return mgr, func() {
			_ = cMgr.Close()
			_ = cNode.Close()
			<-done
		}
	}

	// 1. Fresh Manager (epoch 10) raises the resident high-water epoch, then disconnects.
	_, closeNew := connectMgr(10)
	closeNew()

	// 2. Stale Manager (epoch 5) connects: MethodStopLossSync MUST fail with stale_manager_epoch,
	//    and EventStopLossSync MUST be ignored by ManagerEpochs.CheckRPC!
	staleMgr, closeStale := connectMgr(5)
	syncCtx, syncCancel := context.WithTimeout(ctx, 5*time.Second)
	var staleRes proto.StopLossSyncResult
	err = staleMgr.Call(syncCtx, nodeproto.MethodStopLossSync, proto.StopLossSyncParams{
		Snapshot: proto.StopLossSnapshot{
			Revision:  99,
			MachineID: "box-ep",
			Directives: []proto.StopLossDirective{
				{ID: "sl-stale", Scope: proto.StopLossScopeMachine, Target: "box-ep", Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: 99},
			},
		},
	}, &staleRes)
	syncCancel()
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != nodeproto.CodeStaleManagerEpoch {
		t.Fatalf("stale manager MethodStopLossSync = %v, want %s", err, nodeproto.CodeStaleManagerEpoch)
	}
	// Stale EventStopLossSync is silently ignored (and ping still works).
	if err := staleMgr.Notify(nodeproto.EventStopLossSync, proto.StopLossSyncParams{
		Snapshot: proto.StopLossSnapshot{
			Revision:  100,
			MachineID: "box-ep",
			Directives: []proto.StopLossDirective{
				{ID: "sl-stale-ev", Scope: proto.StopLossScopeMachine, Target: "box-ep", Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: 100},
			},
		},
	}); err != nil {
		t.Fatalf("stale Notify: %v", err)
	}
	closeStale()

	// 3. Authoritative Manager (epoch 10) reconnects: EventStopLossSync is applied asynchronously
	//    (never blocking the RPC read loop) and Node session.start rejects drained launcher with stoploss_blocked!
	mgr, closeMgr := connectMgr(10)
	defer closeMgr()
	if err := mgr.Notify(nodeproto.EventStopLossSync, proto.StopLossSyncParams{
		Snapshot: proto.StopLossSnapshot{
			Revision:  20,
			MachineID: "box-ep",
			Directives: []proto.StopLossDirective{
				{ID: "sl-drain-claude", Scope: proto.StopLossScopeLauncher, Target: "claude", Action: proto.StopLossActionDrain, State: proto.StopLossStateActive, Revision: 20, Reason: "node drain"},
			},
		},
	}); err != nil {
		t.Fatalf("EventStopLossSync: %v", err)
	}
	// Verify peer read loop stays responsive and session.start enforces stop-loss locally (closing TOCTOU).
	deadline := time.Now().Add(5 * time.Second)
	for {
		callCtx, callCancel := context.WithTimeout(ctx, 3*time.Second)
		err = mgr.Call(callCtx, "session.start", map[string]any{
			"cwd":      home,
			"launcher": "claude",
			"prompt":   "should be blocked by node stop-loss gate",
		}, nil)
		callCancel()
		if errors.As(err, &re) && re.Code == proto.CodeStopLossBlocked {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected session.start rejected with %s, got %v", proto.CodeStopLossBlocked, err)
		}
		wt := time.NewTimer(20 * time.Millisecond)
		<-wt.C
	}
}
