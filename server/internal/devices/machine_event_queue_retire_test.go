package devices

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func newRetireTestPipePeer(t *testing.T, name string) (hubPeer, nodePeer *rpc.Peer, cleanup func()) {
	t.Helper()
	hubConn, nodeConn := net.Pipe()
	hubPeer = rpc.New(name+"-hub", hubConn)
	nodePeer = rpc.New(name+"-node", nodeConn)
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Go(func() { _ = hubPeer.Serve(ctx, hubConn) })
	wg.Go(func() { _ = nodePeer.Serve(ctx, nodeConn) })
	cleanup = func() {
		cancel()
		hubPeer.Close(context.Canceled)
		nodePeer.Close(context.Canceled)
		_ = hubConn.Close()
		_ = nodeConn.Close()
		wg.Wait()
	}
	return hubPeer, nodePeer, cleanup
}

// TestMachineEventQueueRetireFenceBlocksStaleSessionsChanged deterministically reproduces the
// race between async event queue worker dispatch and peer retirement (conn.close + eventRetire +
// detach), verifying that a stale sessions.changed cannot overwrite StatusUnknown, flip
// sessionsListed=true, or forward to the hub after detach.
func TestMachineEventQueueRetireFenceBlocksStaleSessionsChanged(t *testing.T) {
	t.Run("queued_behind_slow_event", func(t *testing.T) {
		t.Setenv(EnvAsyncEventQueue, "1")
		host := &fakeHost{}
		entered := make(chan struct{})
		gate := make(chan struct{})
		var gateOnce sync.Once
		releaseGate := func() { gateOnce.Do(func() { close(gate) }) }
		defer releaseGate()

		d := New(Options{
			Hub:   host,
			Store: newMemStore(),
			Logf:  func(string, ...any) {},
			OnEvent: func(_, event string, _ json.RawMessage) bool {
				if event == "slow.gate" {
					close(entered)
					<-gate
					return true
				}
				return false
			},
		})
		m := newMachine(d, MachineConfig{ID: "box-retire-queued", Name: "BoxRetireQueued", Kind: "ssh"})
		m.reconnectGrace = 0
		m.ctx, m.stop = context.WithCancel(context.Background())
		q := m.ensureEventQueue()
		defer func() {
			releaseGate()
			m.stop()
			if !q.waitDone(5 * time.Second) {
				t.Error("event queue worker did not exit")
			}
		}()

		oldPeer, _, cleanupPeer := newRetireTestPipePeer(t, "old")
		defer cleanupPeer()

		m.mu.Lock()
		m.peer = oldPeer
		m.online = true
		m.sessions = []proto.Session{{SessionID: "s1", Status: proto.StatusWorking}}
		m.sessionsListed = false
		m.mu.Unlock()

		// 1. Hold the single event queue worker on slow.gate.
		m.dispatchPeerEvent(nil, "slow.gate", json.RawMessage(`{}`))
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("slow.gate did not enter worker")
		}

		// 2. Queue old connection's sessions.changed behind slow.gate.
		m.dispatchPeerEvent(oldPeer, "sessions.changed", json.RawMessage(`{"sessions":[{"session_id":"s1","status":"working"}]}`))

		// 3. Close peer and run detach concurrently under m.eventRetire (slow.gate holds eventRetire
		// until releaseGate lets it finish, matching conn.go's retirement path).
		oldPeer.Close(errors.New("dropped"))
		detached := make(chan struct{})
		go func() {
			m.eventRetire.Lock()
			m.detach(errors.New("dropped"), false)
			m.eventRetire.Unlock()
			close(detached)
		}()

		// 4. Release slow.gate and wait for both detach and queue flush.
		releaseGate()
		select {
		case <-detached:
		case <-time.After(5 * time.Second):
			t.Fatal("detach did not finish after releasing slow.gate")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if !q.flush(ctx) {
			t.Fatal("event queue did not flush")
		}

		m.mu.Lock()
		online := m.online
		listed := m.sessionsListed
		var status string
		if len(m.sessions) == 1 {
			status = m.sessions[0].Status
		}
		m.mu.Unlock()

		if online || listed || status != proto.StatusUnknown {
			t.Fatalf("post-detach state corrupted by stale queued event: online=%v listed=%v status=%q", online, listed, status)
		}
		host.mu.Lock()
		var forwardedSessions int
		for _, ev := range host.events {
			if ev.Event == "sessions.changed" {
				forwardedSessions++
			}
		}
		host.mu.Unlock()
		if forwardedSessions != 0 {
			t.Fatalf("forwarded %d stale sessions.changed events after detach, want 0", forwardedSessions)
		}
	})

	t.Run("race_window_after_dequeue_before_onEvent", func(t *testing.T) {
		t.Setenv(EnvAsyncEventQueue, "1")
		host := &fakeHost{}
		d := New(Options{
			Hub:   host,
			Store: newMemStore(),
			Logf:  func(string, ...any) {},
		})
		m := newMachine(d, MachineConfig{ID: "box-retire-window", Name: "BoxRetireWindow", Kind: "ssh"})
		m.reconnectGrace = 0
		m.ctx, m.stop = context.WithCancel(context.Background())
		q := m.ensureEventQueue()
		defer func() {
			m.stop()
			if !q.waitDone(5 * time.Second) {
				t.Error("event queue worker did not exit")
			}
		}()

		oldPeer, _, cleanupPeer := newRetireTestPipePeer(t, "old-window")
		defer cleanupPeer()

		m.mu.Lock()
		m.peer = oldPeer
		m.online = true
		m.sessions = []proto.Session{{SessionID: "s1", Status: proto.StatusWorking}}
		m.sessionsListed = false
		m.mu.Unlock()

		// Hold eventRetire -> sessionsEventMu in valid lock order so the worker pauses at the
		// exact point where it must fence against detach:
		// - Without eventRetire in handleQueuedPeerEventWithEpoch: worker passes peer.Done() while
		//   oldPeer is still open and blocks on sessionsEventMu.Lock().
		// - With eventRetire in handleQueuedPeerEventWithEpoch: worker blocks on eventRetire.Lock()
		//   before checking peer.Done() and never reaches sessionsEventMu.
		m.eventRetire.Lock()
		m.sessionsEventMu.Lock()

		m.dispatchPeerEvent(oldPeer, "sessions.changed", json.RawMessage(`{"sessions":[{"session_id":"s1","status":"working"}]}`))

		// Wait until the worker has popped the event from q.items and entered q.dispatch.
		deadline := time.Now().Add(5 * time.Second)
		for {
			q.mu.Lock()
			inFlight := q.inFlightSeq
			q.mu.Unlock()
			if inFlight != 0 {
				break
			}
			if time.Now().After(deadline) {
				m.sessionsEventMu.Unlock()
				m.eventRetire.Unlock()
				t.Fatal("worker did not dequeue sessions.changed in time")
			}
			time.Sleep(time.Millisecond) // sleep-ok: bounded 1ms poll until worker enters dispatch; 5s deadline enforced
		}
		// Give the unfixed worker a brief window to advance past peer.Done() to sessionsEventMu.Lock().
		time.Sleep(15 * time.Millisecond) // sleep-ok: deterministic race-window positioning between peer.Done() check and sessionsEventMu

		// Retire oldPeer and detach while holding eventRetire.
		oldPeer.Close(errors.New("dropped"))
		m.detach(errors.New("dropped"), false)
		m.eventRetire.Unlock()
		m.sessionsEventMu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if !q.flush(ctx) {
			t.Fatal("event queue did not flush")
		}

		m.mu.Lock()
		online := m.online
		listed := m.sessionsListed
		var status string
		if len(m.sessions) == 1 {
			status = m.sessions[0].Status
		}
		m.mu.Unlock()

		if online || listed || status != proto.StatusUnknown {
			t.Fatalf("stale sessions.changed overwrote detach state: online=%v listed=%v status=%q", online, listed, status)
		}
		host.mu.Lock()
		var forwardedSessions int
		for _, ev := range host.events {
			if ev.Event == "sessions.changed" {
				forwardedSessions++
			}
		}
		host.mu.Unlock()
		if forwardedSessions != 0 {
			t.Fatalf("forwarded %d stale sessions.changed events after detach, want 0", forwardedSessions)
		}
	})
}

// TestMachineEventQueueClosedPeerListGapDoesNotClearNewListBase verifies that an overflow
// listGap event queued on an old connection does not invoke onListGap after that peer closes
// and a new connection has re-established listBase, while nil-peer events still trigger onListGap.
func TestMachineEventQueueClosedPeerListGapDoesNotClearNewListBase(t *testing.T) {
	t.Run("closed_peer_list_gap_ignored", func(t *testing.T) {
		t.Setenv(EnvAsyncEventQueue, "1")
		host := &fakeHost{}
		entered := make(chan struct{})
		gate := make(chan struct{})
		var gateOnce sync.Once
		releaseGate := func() { gateOnce.Do(func() { close(gate) }) }
		defer releaseGate()

		d := New(Options{
			Hub:   host,
			Store: newMemStore(),
			Logf:  func(string, ...any) {},
			OnEvent: func(_, event string, _ json.RawMessage) bool {
				if event == "slow.gate" {
					close(entered)
					<-gate
					return true
				}
				return false
			},
		})
		m := newMachine(d, MachineConfig{ID: "box-listgap", Name: "BoxListGap", Kind: "ssh"})
		m.reconnectGrace = 0
		m.ctx, m.stop = context.WithCancel(context.Background())
		q := m.ensureEventQueue()
		q.mu.Lock()
		q.maxDepth = 2
		q.mu.Unlock()
		defer func() {
			releaseGate()
			m.stop()
			if !q.waitDone(5 * time.Second) {
				t.Error("event queue worker did not exit")
			}
		}()

		// Hold worker on slow.gate.
		m.dispatchPeerEvent(nil, "slow.gate", json.RawMessage(`{}`))
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("slow.gate did not enter worker")
		}

		oldPeer := rpc.New("old-gap", io.Discard)
		m.mu.Lock()
		m.peer = oldPeer
		m.online = true
		m.mu.Unlock()

		// Overflow q.items (maxDepth=2) on oldPeer so the trailing sessions.patch carries listGap=true.
		m.dispatchPeerEvent(oldPeer, "sessions.changed", json.RawMessage(`{"sessions":[{"session_id":"old-1"}]}`))
		m.dispatchPeerEvent(oldPeer, "sessions.changed", json.RawMessage(`{"sessions":[{"session_id":"old-2"}]}`))
		m.dispatchPeerEvent(oldPeer, nodeproto.EventSessionsPatch, json.RawMessage(`{"base":0,"rows":{}}`))

		q.mu.Lock()
		var hasListGap bool
		for _, item := range q.items {
			if item.peer == oldPeer && item.listGap {
				hasListGap = true
				break
			}
		}
		q.mu.Unlock()
		if !hasListGap {
			t.Fatal("expected queued oldPeer event with listGap=true")
		}

		// Close oldPeer and rapidly attach newPeer with a fresh listBase before the stale
		// listGap=true event from oldPeer is dispatched by the queue worker.
		oldPeer.Close(errors.New("dropped"))

		newPeer := rpc.New("new-gap", io.Discard)
		defer newPeer.Close(context.Canceled)
		m.mu.Lock()
		m.peer = newPeer
		m.online = true
		m.info.Capabilities = []string{nodeproto.SessionListPatch}
		m.listBase.attached()
		m.mu.Unlock()

		m.onEvent("sessions.changed", json.RawMessage(`{"sessions":[{"session_id":"new-1","status":"working"}]}`))

		m.listBase.mu.Lock()
		knownBefore := m.listBase.known
		m.listBase.mu.Unlock()
		if !knownBefore {
			t.Fatal("expected new connection listBase.known == true before releasing stale queue")
		}

		// Release worker so oldPeer's listGap=true event is dispatched.
		releaseGate()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if !q.flush(ctx) {
			t.Fatal("event queue did not flush")
		}

		m.listBase.mu.Lock()
		knownAfter := m.listBase.known
		m.listBase.mu.Unlock()
		if !knownAfter {
			t.Fatal("closed peer's stale listGap cleared new connection's listBase")
		}

		// Verify a subsequent patch on newPeer applies cleanly without asking for resync.
		m.onEvent(nodeproto.EventSessionsPatch, json.RawMessage(`{"base":0,"rows":{"new-1":{"session_id":"new-1","status":"idle"}}}`))
		m.listBase.mu.Lock()
		asked := m.listBase.asked
		m.listBase.mu.Unlock()
		m.mu.Lock()
		var status string
		if len(m.sessions) == 1 {
			status = m.sessions[0].Status
		}
		m.mu.Unlock()
		if asked || status != proto.StatusIdle {
			t.Fatalf("new connection patch failed after stale listGap: asked=%v status=%q", asked, status)
		}
	})

	t.Run("nil_peer_list_gap_preserved", func(t *testing.T) {
		var gapCalls atomic.Int32
		q := &machineEventQueue{
			handle:    func(*rpc.Peer, string, json.RawMessage) {},
			onListGap: func() { gapCalls.Add(1) },
		}
		q.dispatch(queuedMachineEvent{peer: nil, event: nodeproto.EventSessionsPatch, listGap: true})
		if got := gapCalls.Load(); got != 1 {
			t.Fatalf("nil-peer listGap calls = %d, want 1", got)
		}
	})
}

// TestMachineEventQueueRetireConcurrentStress hammers concurrent sessions.changed queuing,
// randomized peer.Close, and m.eventRetire.Lock()+m.detach under -race -count=5.
func TestMachineEventQueueRetireConcurrentStress(t *testing.T) {
	t.Setenv(EnvAsyncEventQueue, "1")
	const rounds = 40

	var retired atomic.Bool
	var staleForwarded atomic.Int32
	host := &fakeHost{}
	d := New(Options{
		Hub:   host,
		Store: newMemStore(),
		Logf:  func(string, ...any) {},
		Event: func(_, event string, _ json.RawMessage) bool {
			if event == "sessions.changed" && retired.Load() {
				staleForwarded.Add(1)
			}
			return true
		},
	})
	m := newMachine(d, MachineConfig{ID: "box-stress", Name: "BoxStress", Kind: "ssh"})
	m.reconnectGrace = 0
	m.ctx, m.stop = context.WithCancel(context.Background())
	q := m.ensureEventQueue()
	defer func() {
		m.stop()
		if !q.waitDone(10 * time.Second) {
			t.Error("event queue worker did not exit")
		}
	}()

	rng := rand.New(rand.NewPCG(0x5e71e01, 0x99aabbcc))
	workingPayload := json.RawMessage(`{"sessions":[{"session_id":"s1","status":"working"}]}`)

	for i := range rounds {
		peer := rpc.New("stress", io.Discard)
		retired.Store(false)
		m.mu.Lock()
		m.peer = peer
		m.online = true
		m.sessions = []proto.Session{{SessionID: "s1", Status: proto.StatusWorking}}
		m.sessionsListed = false
		m.mu.Unlock()

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := range 8 {
				if j%3 == 0 {
					runtime.Gosched()
				}
				m.dispatchPeerEvent(peer, "sessions.changed", workingPayload)
			}
		}()
		go func(spins int) {
			defer wg.Done()
			for range spins {
				runtime.Gosched()
			}
			peer.Close(errors.New("dropped"))
			m.eventRetire.Lock()
			retired.Store(true)
			m.detach(errors.New("dropped"), false)
			m.eventRetire.Unlock()
		}(rng.IntN(6))

		wg.Wait()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		flushed := q.flush(ctx)
		cancel()
		if !flushed {
			t.Fatalf("round %d: event queue flush timed out", i)
		}

		m.mu.Lock()
		online := m.online
		curPeer := m.peer
		var statuses []string
		for _, s := range m.sessions {
			statuses = append(statuses, s.Status)
		}
		m.mu.Unlock()

		if online || curPeer != nil {
			t.Fatalf("round %d: expected offline/nil peer after detach, got online=%v peer=%v", i, online, curPeer)
		}
		for _, st := range statuses {
			if st != proto.StatusUnknown {
				t.Fatalf("round %d: session status = %q after detach+flush, want %q", i, st, proto.StatusUnknown)
			}
		}
	}

	if n := staleForwarded.Load(); n != 0 {
		t.Fatalf("forwarded %d stale sessions.changed events after detach", n)
	}
}
