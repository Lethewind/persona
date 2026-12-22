package upgradetest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/update"
)

// FakeBusEpochStore is a programmable in-memory bus store implementing Hub's busStore and
// optional busEpochStore interfaces for deterministic non-PG busAccept tests.
type FakeBusEpochStore struct {
	mu      sync.Mutex
	advance func(ctx context.Context, id string, floor int64) (int64, bool, error)
	syncFn  func(ctx context.Context, id string, floor int64) error
}

// SetAdvance overrides AdvanceBusEpoch behavior for a scenario.
func (s *FakeBusEpochStore) SetAdvance(fn func(ctx context.Context, id string, floor int64) (int64, bool, error)) {
	s.mu.Lock()
	s.advance = fn
	s.mu.Unlock()
}

// SetSyncFloor overrides SyncBusEpochFloor behavior for a scenario.
func (s *FakeBusEpochStore) SetSyncFloor(fn func(ctx context.Context, id string, floor int64) error) {
	s.mu.Lock()
	s.syncFn = fn
	s.mu.Unlock()
}

func (s *FakeBusEpochStore) SaveBusIdentity(context.Context, db.BusIdentity, string) error {
	return nil
}
func (s *FakeBusEpochStore) BusIdentityByHash(context.Context, string) (*db.BusIdentity, error) {
	return nil, nil
}
func (s *FakeBusEpochStore) BusIdentities(context.Context) ([]db.BusIdentity, error) { return nil, nil }
func (s *FakeBusEpochStore) DeleteBusIdentity(context.Context, string) (bool, error) {
	return false, nil
}

func (s *FakeBusEpochStore) AdvanceBusEpoch(ctx context.Context, id string, floor int64) (int64, bool, error) {
	s.mu.Lock()
	fn := s.advance
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx, id, floor)
	}
	return floor + 1, true, nil
}

func (s *FakeBusEpochStore) SyncBusEpochFloor(ctx context.Context, id string, floor int64) error {
	s.mu.Lock()
	fn := s.syncFn
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx, id, floor)
	}
	return nil
}

// BusEpochConn drives a single Hub busConn inside RunBusEpochAcceptScenarios.
type BusEpochConn struct {
	Hello    func(ctx context.Context, raw []byte) error
	Replaced func() bool
	Revoked  func() bool
	Current  func() bool
	Epoch    func() int64
}

func (c BusEpochConn) helloManager(ctx context.Context, raw []byte) (int64, error) {
	err := c.Hello(ctx, raw)
	return c.Epoch(), err
}

func (c BusEpochConn) helloComponent(ctx context.Context, raw []byte) (int64, error) {
	err := c.Hello(ctx, raw)
	return c.Epoch(), err
}

func (c BusEpochConn) isReplaced() bool { return c.Replaced() }
func (c BusEpochConn) isRevoked() bool  { return c.Revoked() }
func (c BusEpochConn) isCurrent() bool  { return c.Current() }
func (c BusEpochConn) busEpoch() int64  { return c.Epoch() }

// BusEpochHarness binds a Hub's unexported busAccept / quiesce entry points for unit scenarios.
type BusEpochHarness struct {
	NewConn      func(ident, role, tag string) BusEpochConn
	PrefixOwner  func(prefix string) string
	PauseWrites  func()
	ResumeWrites func()
	WaitWorkers  func()
	Stats        func() bus.HubEpochStats
}

// RunBusEpochAcceptScenarios verifies five always-run (non-PG) Hub busAccept invariants:
// (a) out-of-order concurrent A(10) vs B(11),
// (b) revoked/deleted AdvanceBusEpoch ok=false with zero local fallback,
// (c) resumeDevelopmentWriters -> resumeBusEpochs flushing pending floors via SyncBusEpochFloor,
// (d) rejected stale component.hello not polluting sticky componentPrefixes, and
// (e) concurrent initial manager.hello on the same busConn not self-killing the live connection.
func RunBusEpochAcceptScenarios(t *testing.T, makeEnv func(t *testing.T) (*FakeBusEpochStore, BusEpochHarness)) {
	t.Helper()

	t.Run("out_of_order_concurrent_accept", func(t *testing.T) {
		st, h := makeEnv(t)
		var call int
		var mu sync.Mutex
		aAlloc := make(chan struct{})
		releaseA := make(chan struct{})
		st.SetAdvance(func(_ context.Context, _ string, _ int64) (int64, bool, error) {
			mu.Lock()
			call++
			n := call
			mu.Unlock()
			if n == 1 {
				close(aAlloc)
				<-releaseA
				return 10, true, nil
			}
			return 11, true, nil
		})
		connA := h.NewConn("mgr-race", bus.RoleManager, "inst-a")
		connB := h.NewConn("mgr-race", bus.RoleManager, "inst-b")
		rawA, _ := json.Marshal(map[string]any{"id": "mgr-race", "host": "host-a"})
		rawB, _ := json.Marshal(map[string]any{"id": "mgr-race", "host": "host-b"})

		errA := make(chan error, 1)
		go func() {
			_, err := connA.helloManager(t.Context(), rawA)
			errA <- err
		}()
		<-aAlloc
		epB, err := connB.helloManager(t.Context(), rawB)
		if err != nil || epB != 11 || !connB.isCurrent() {
			t.Fatalf("connB hello: ep=%d err=%v current=%v", epB, err, connB.isCurrent())
		}
		close(releaseA)
		gotErr := <-errA
		var coded *rpc.Error
		if !errors.As(gotErr, &coded) || coded.Code != bus.CodeStaleConnection {
			t.Fatalf("stale connA err = %v, want CodeStaleConnection", gotErr)
		}
		info := bus.ParseReplacedReason(coded.Message)
		if !info.HasEpoch() || info.Epoch() != 11 || info.Prev() != 10 || info.By() != "inst-b" {
			t.Fatalf("stale connA embedded reason = %q (parsed epoch=%d prev=%d by=%q)", coded.Message, info.Epoch(), info.Prev(), info.By())
		}
		if !connA.isReplaced() || !connB.isCurrent() || h.Stats().StaleRejected() != 1 {
			t.Fatalf("state: A.replaced=%v B.current=%v staleRejected=%d", connA.isReplaced(), connB.isCurrent(), h.Stats().StaleRejected())
		}
	})

	t.Run("deleted_identity_revokes_without_local_fallback", func(t *testing.T) {
		st, h := makeEnv(t)
		st.SetAdvance(func(context.Context, string, int64) (int64, bool, error) {
			return 0, false, nil
		})
		conn := h.NewConn("mgr-gone", bus.RoleManager, "inst-gone")
		raw, _ := json.Marshal(map[string]any{"id": "mgr-gone", "host": "host-gone"})
		_, err := conn.helloManager(t.Context(), raw)
		var coded *rpc.Error
		if !errors.As(err, &coded) || coded.Code != bus.CodeTokenRevoked {
			t.Fatalf("deleted hello err = %v, want CodeTokenRevoked", err)
		}
		if !conn.isRevoked() || conn.isCurrent() || h.Stats().LocalFallbacks() != 0 {
			t.Fatalf("revoked=%v current=%v localFallbacks=%d", conn.isRevoked(), conn.isCurrent(), h.Stats().LocalFallbacks())
		}
	})

	t.Run("quiesce_resume_flushes_pending_epoch_floor", func(t *testing.T) {
		st, h := makeEnv(t)
		st.SetAdvance(func(context.Context, string, int64) (int64, bool, error) {
			t.Error("AdvanceBusEpoch must not be called while writes are quiesced")
			return 0, false, nil
		})
		syncedCh := make(chan int64, 1)
		st.SetSyncFloor(func(_ context.Context, id string, floor int64) error {
			if id == "mgr-quiesce" {
				syncedCh <- floor
			}
			return nil
		})
		h.PauseWrites()
		conn := h.NewConn("mgr-quiesce", bus.RoleManager, "inst-q")
		raw, _ := json.Marshal(map[string]any{"id": "mgr-quiesce", "host": "host-q"})
		ep, err := conn.helloManager(t.Context(), raw)
		if err != nil || ep != 1 || h.Stats().LocalFallbacks() != 1 || h.Stats().PendingSyncs() != 1 {
			t.Fatalf("quiesced hello: ep=%d err=%v stats=%+v", ep, err, h.Stats())
		}
		h.ResumeWrites()
		h.WaitWorkers()
		select {
		case floor := <-syncedCh:
			if floor != 1 {
				t.Fatalf("synced floor = %d, want 1", floor)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("SyncBusEpochFloor was not called after resumeDevelopmentWriters")
		}
		if h.Stats().PendingSyncs() != 0 {
			t.Fatalf("pendingSyncs = %d, want 0", h.Stats().PendingSyncs())
		}
	})

	t.Run("stale_component_hello_does_not_pollute_component_prefixes", func(t *testing.T) {
		st, h := makeEnv(t)
		var call int
		var mu sync.Mutex
		aAlloc := make(chan struct{})
		releaseA := make(chan struct{})
		st.SetAdvance(func(_ context.Context, _ string, _ int64) (int64, bool, error) {
			mu.Lock()
			call++
			n := call
			mu.Unlock()
			if n == 1 {
				close(aAlloc)
				<-releaseA
				return 10, true, nil
			}
			return 11, true, nil
		})
		connA := h.NewConn("comp-race", bus.RoleComponent, "comp-a")
		connB := h.NewConn("comp-race", bus.RoleComponent, "comp-b")
		rawA, _ := json.Marshal(extwire.ComponentDeclaration{ID: "comp-race", Prefixes: []string{"stale-only"}})
		rawB, _ := json.Marshal(extwire.ComponentDeclaration{ID: "comp-race", Prefixes: []string{"live-prefix"}})

		errA := make(chan error, 1)
		go func() {
			_, err := connA.helloComponent(t.Context(), rawA)
			errA <- err
		}()
		<-aAlloc
		if epB, err := connB.helloComponent(t.Context(), rawB); err != nil || epB != 11 {
			t.Fatalf("connB componentHello: ep=%d err=%v", epB, err)
		}
		close(releaseA)
		gotErr := <-errA
		var coded *rpc.Error
		if !errors.As(gotErr, &coded) || coded.Code != bus.CodeStaleConnection {
			t.Fatalf("stale component err = %v, want CodeStaleConnection", gotErr)
		}
		if owner := h.PrefixOwner("stale-only"); owner != "" {
			t.Fatalf("stale component hello polluted componentPrefixes: stale-only -> %q", owner)
		}
		if owner := h.PrefixOwner("live-prefix"); owner != "comp-race" {
			t.Fatalf("live-prefix owner = %q, want comp-race", owner)
		}
	})

	t.Run("concurrent_initial_hello_on_same_conn_does_not_self_kill", func(t *testing.T) {
		st, h := makeEnv(t)
		var call int
		var mu sync.Mutex
		firstEntered := make(chan struct{})
		releaseFirst := make(chan struct{})
		st.SetAdvance(func(_ context.Context, _ string, _ int64) (int64, bool, error) {
			mu.Lock()
			call++
			n := call
			mu.Unlock()
			if n == 1 {
				close(firstEntered)
				<-releaseFirst
				return 10, true, nil
			}
			return 11, true, nil
		})
		conn := h.NewConn("mgr-same", bus.RoleManager, "inst-same")
		raw1, _ := json.Marshal(map[string]any{"id": "mgr-same", "host": "h1"})
		raw2, _ := json.Marshal(map[string]any{"id": "mgr-same", "host": "h2"})

		type res struct {
			ep  int64
			err error
		}
		ch1 := make(chan res, 1)
		go func() {
			ep, err := conn.helloManager(t.Context(), raw1)
			ch1 <- res{ep, err}
		}()
		<-firstEntered
		ep2, err2 := conn.helloManager(t.Context(), raw2)
		if err2 != nil || ep2 != 11 || !conn.isCurrent() {
			t.Fatalf("second hello on same conn: ep=%d err=%v current=%v", ep2, err2, conn.isCurrent())
		}
		close(releaseFirst)
		r1 := <-ch1
		if r1.err != nil || r1.ep != 11 {
			t.Fatalf("first hello on same conn self-killed or diverged: ep=%d err=%v", r1.ep, r1.err)
		}
		if !conn.isCurrent() || conn.isReplaced() || conn.busEpoch() != 11 || h.Stats().StaleRejected() != 0 {
			t.Fatalf("same-conn state: current=%v replaced=%v epoch=%d stale=%d",
				conn.isCurrent(), conn.isReplaced(), conn.busEpoch(), h.Stats().StaleRejected())
		}
	})
}

// RunBypassHoldAbortScenario proves that Hub callBus(..., MethodManagerHandoverAbort, ...) penetrates
// an actively held HandoverHold immediately without deadlocking in WaitTurn, reaches the child manager,
// triggers TakeBack abort, and releases the active hold (Pass 2 P0 regression).
func RunBypassHoldAbortScenario(
	t *testing.T,
	attachPeer func(hubPeer *rpc.Peer),
	hold *bus.HandoverHold,
	callBus func(ctx context.Context, method string, params, out any) error,
) {
	t.Helper()
	t.Setenv(assistantwire.EnvHotHandover, "on")
	a2bR, a2bW := io.Pipe()
	b2aR, b2aW := io.Pipe()
	hubPeer, mgrPeer := rpc.New("h", a2bW), rpc.New("m", b2aW)
	var childReceivedAbort bool
	mgrPeer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == assistantwire.MethodManagerHandoverAbort {
			childReceivedAbort = true
			_ = hold.Abort(assistantwire.AssistantID, 12)
			return assistantwire.ManagerHandoverAbortReply{OK: true, Epoch: 12}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	go func() { _ = hubPeer.Serve(t.Context(), b2aR) }()
	go func() { _ = mgrPeer.Serve(t.Context(), a2bR) }()
	t.Cleanup(func() {
		_ = a2bW.Close()
		_ = b2aW.Close()
		hold.Close()
	})
	attachPeer(hubPeer)
	if err := hold.Begin(assistantwire.AssistantID, 10, 11, 15*time.Second, nil); err != nil {
		t.Fatalf("hold.Begin: %v", err)
	}
	// Queue a normal call in background -> MUST stay held until abort releases the hold.
	normalDone := make(chan error, 1)
	go func() {
		var out map[string]any
		normalDone <- callBus(t.Context(), "ping", map[string]any{}, &out)
	}()
	// Abort MUST bypass WaitTurn immediately and release the hold (and the held normal call)!
	var rep assistantwire.ManagerHandoverAbortReply
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := callBus(ctx, assistantwire.MethodManagerHandoverAbort, assistantwire.ManagerHandoverAbortRequest{Generation: 1, Reason: "switch_failed"}, &rep); err != nil {
		t.Fatalf("bypass-hold abort deadlocked or failed: %v", err)
	}
	if !childReceivedAbort || !rep.OK || rep.Epoch != 12 || hold.IsHolding(assistantwire.AssistantID) {
		t.Fatalf("unexpected bypass-hold abort state: received=%v rep=%+v holding=%v", childReceivedAbort, rep, hold.IsHolding(assistantwire.AssistantID))
	}
	select {
	case err := <-normalDone:
		if err != nil {
			t.Fatalf("held normal call after abort release err = %v, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("held normal call did not resume after bypass-hold abort released hold")
	}
}

// WantDialError asserts that bus.Dial fails with an error matching want.
func WantDialError(t *testing.T, ctx context.Context, address, token string, want error) {
	t.Helper()
	conn, err := bus.Dial(ctx, address, token, nil)
	if conn != nil {
		defer conn.CloseNow()
	}
	if !errors.Is(err, want) {
		t.Fatalf("bus dial: %v, want %v", err, want)
	}
}

// TestRPCPair wires two in-memory rpc.Peers over net.Pipe and cleans them up with t.Cleanup.
func TestRPCPair(t *testing.T, onHub, onRemote rpc.Handler, remoteEvent rpc.EventHandler) (*rpc.Peer, *rpc.Peer) {
	t.Helper()
	near, far := net.Pipe()
	hub, remote := rpc.New("h", near), rpc.New("r", far)
	hub.OnRequest, remote.OnRequest, remote.OnEvent = onHub, onRemote, remoteEvent
	var workers sync.WaitGroup
	workers.Go(func() { _ = hub.Serve(t.Context(), near) })
	workers.Go(func() { _ = remote.Serve(t.Context(), far) })
	t.Cleanup(func() {
		near.Close()
		far.Close()
		workers.Wait()
	})
	return hub, remote
}

// RunChildProbationFailFastScenario proves end-to-end in Child Mode that when the one-shot Stage-A
// probation child exits non-zero before confirming (e.g. snapshot restore failure), superviseAssistant
// halts instead of respawning a plain spec="" child (which could otherwise steal an expired probation
// lease and falsely confirm bad v2), aborts the 15s hold, and wakes updater.confirm immediately to
// send MsgSwitch{Kind: KindRollback, HandoverGen: 7, HandoverTakeBack: true}.
func RunChildProbationFailFastScenario(
	t *testing.T,
	wireSlot func(slot *hubedge.Slot, dir string),
	swapAssistantCmd func(fn func(context.Context) (*exec.Cmd, error)) func(),
	runSupervise func(context.Context),
	runConfirm func(context.Context, update.Pending),
	isHolding func() bool,
) {
	t.Helper()
	t.Setenv(assistantwire.EnvHotHandover, "on")
	t.Setenv(assistantwire.EnvManagerHandover, "7")

	// Start a real unix-socket fake edge to capture exact MsgSwitch frames from u.slotExec.
	sockDir, err := os.MkdirTemp("/tmp", "p-w51b1-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	ctrlPath := filepath.Join(sockDir, "edge.sock")
	ln, err := osproc.Listen("unix", ctrlPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	rollbackMsgCh := make(chan hubedge.Msg, 1)
	edgeDone := make(chan struct{})
	go func() {
		defer close(edgeDone)
		c, aerr := ln.Accept()
		if aerr != nil {
			return
		}
		defer c.Close()
		sc := bufio.NewScanner(c)
		for sc.Scan() {
			var m hubedge.Msg
			if json.Unmarshal(sc.Bytes(), &m) != nil {
				continue
			}
			switch m.T {
			case hubedge.MsgRegister:
				raw, _ := json.Marshal(hubedge.Msg{T: hubedge.MsgRegistered, OK: true, Slot: m.Slot})
				_, _ = c.Write(append(raw, '\n'))
			case hubedge.MsgSwitch:
				select {
				case rollbackMsgCh <- m:
				default:
				}
				raw, _ := json.Marshal(hubedge.Msg{T: hubedge.MsgRelease})
				_, _ = c.Write(append(raw, '\n'))
				return
			}
		}
	}()

	slot, err := hubedge.Register(t.Context(), ctrlPath, "b", false, "v2.0.0", 2)
	if err != nil {
		t.Fatalf("hubedge.Register: %v", err)
	}
	t.Cleanup(func() { _ = slot.Close(); <-edgeDone })
	slot.Ready()

	updDir := t.TempDir()
	targetBin := filepath.Join(updDir, "personad")
	prevBin := filepath.Join(updDir, "personad.prev")
	if err := os.WriteFile(targetBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prevBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	wireSlot(slot, updDir)

	// Fake failing probation child: records its PERSONA_MANAGER_HANDOVER env and exits 1 immediately.
	envFile := filepath.Join(updDir, "child_envs.log")
	failScript := filepath.Join(updDir, "fail_child.sh")
	if err := os.WriteFile(failScript, []byte("#!/bin/sh\nprintf '%s\\n' \"${PERSONA_MANAGER_HANDOVER:-<empty>}\" >> '"+envFile+"'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var spawns atomic.Int32
	restoreCmd := swapAssistantCmd(func(ctx context.Context) (*exec.Cmd, error) {
		spawns.Add(1)
		return exec.CommandContext(ctx, failScript), nil
	})
	t.Cleanup(restoreCmd)

	ctx, cancel := context.WithCancel(t.Context())
	supDone := make(chan struct{})
	go func() {
		defer close(supDone)
		runSupervise(ctx)
	}()

	pending := update.Pending{
		FromVersion: "v1.0.0",
		ToVersion:   "v2.0.0",
		ToBuild:     2,
		Target:      targetBin,
		Prev:        prevBin,
		Started:     time.Now(),
	}
	confirmDone := make(chan struct{})
	go func() {
		defer close(confirmDone)
		runConfirm(ctx, pending)
	}()

	// Must trigger immediate <7>:takeback rollback well under the 20s childDeadline!
	select {
	case msg := <-rollbackMsgCh:
		if msg.Kind != hubedge.KindRollback || msg.HandoverGen != 7 || !msg.HandoverTakeBack {
			t.Fatalf("unexpected rollback MsgSwitch: %+v (want KindRollback gen=7 takeback=true)", msg)
		}
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("updater.confirm did not immediately roll back on probation child failure (stalled waiting for 20s childDeadline)")
	}

	// Supervise goroutine MUST have exited (halted respawn) without ever spawning a plain Child #2!
	select {
	case <-supDone:
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("superviseAssistant did not halt after probation child exited before confirming")
	}
	select {
	case <-confirmDone:
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("updater.confirm did not exit after rollback")
	}
	cancel()

	if got := spawns.Load(); got != 1 {
		t.Fatalf("child assistant spawn count = %d, want exactly 1 (must NOT respawn plain child)", got)
	}
	rawEnvs, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatalf("read child env log: %v", err)
	}
	if strings.TrimSpace(string(rawEnvs)) != "7" {
		t.Fatalf("child envs = %q, want single launch with \"7\"", strings.TrimSpace(string(rawEnvs)))
	}
	if isHolding() {
		t.Fatal("Hub handover hold stayed active after probation child failed")
	}
}
