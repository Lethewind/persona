package devices

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// blockingSettingsStore stalls Setting/PutSetting until release closes (or ctx expires) while
// also implementing nodeStateStore safely under a mutex for state.put / state.load barrier tests.
type blockingSettingsStore struct {
	*memStore

	stallSetting atomic.Bool
	entered      chan string
	release      chan struct{}

	mu       sync.Mutex
	sessions map[string]map[string]db.NodeSession
}

func newBlockingSettingsStore() *blockingSettingsStore {
	return &blockingSettingsStore{
		memStore: newMemStore(),
		entered:  make(chan string, 32),
		release:  make(chan struct{}),
		sessions: map[string]map[string]db.NodeSession{},
	}
}

func (s *blockingSettingsStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if s.stallSetting.Load() {
		select {
		case s.entered <- key:
		default:
		}
		select {
		case <-s.release:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	return s.memStore.Setting(ctx, key, out)
}

func (s *blockingSettingsStore) PutNodeSession(_ context.Context, machine, id string, st db.NodeSession) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessions[machine] == nil {
		s.sessions[machine] = map[string]db.NodeSession{}
	}
	s.sessions[machine][id] = st
	return nil
}

func (s *blockingSettingsStore) NodeSessions(_ context.Context, machine string) (map[string]db.NodeSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]db.NodeSession{}
	for id, st := range s.sessions[machine] {
		out[id] = st
	}
	return out, nil
}

// TestEventQueuePGStall30sFrameAckFastAndZeroDisconnect proves that when Postgres blocks a
// node event handler (e.g. claude.dirs DB read/write) for 30s, Peer.Serve's framed read loop
// still processes subsequent frames, delivers frameAck and control replies in <50ms, and keeps
// the connection alive with zero disconnects.
func TestEventQueuePGStall30sFrameAckFastAndZeroDisconnect(t *testing.T) {
	st := newBlockingSettingsStore()
	st.stallSetting.Store(true)
	d := New(Options{Hub: &fakeHost{}, Store: st, Logf: func(string, ...any) {}})
	m := newMachine(d, MachineConfig{ID: "box-ack", Name: "BoxAck", Kind: "ssh", SSHHost: "box.invalid"})
	m.storeWait = 35 * time.Second
	m.ctx, m.stop = context.WithCancel(context.Background())
	defer m.stop()

	hubConn, nodeConn := net.Pipe()
	defer hubConn.Close()
	defer nodeConn.Close()

	hubPeer := rpc.New("hub", hubConn)
	nodePeer := rpc.New("node", nodeConn)
	hubPeer.EnableLanes(nodeproto.ControlLane, nodeproto.BulkLane)
	nodePeer.EnableLanes(nodeproto.ControlLane, nodeproto.BulkLane)
	hubPeer.EnableResume(30 * time.Second)
	nodePeer.EnableResume(30 * time.Second)

	hubPeer.OnEvent = func(event string, params json.RawMessage) {
		m.dispatchPeerEvent(hubPeer, event, params)
	}
	hubPeer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if method == "ping.ack" {
			return map[string]any{"pong": true}, nil
		}
		return m.onRequest(ctx, method, params)
	}

	serveCtx, cancelServe := context.WithCancel(context.Background())
	defer cancelServe()
	hubErr := make(chan error, 1)
	nodeErr := make(chan error, 1)
	go func() { hubErr <- hubPeer.Serve(serveCtx, hubConn) }()
	go func() { nodeErr <- nodePeer.Serve(serveCtx, nodeConn) }()

	// Upgrade to framed lanes so frameAck credit flow is exercised end-to-end.
	if err := hubPeer.UpgradeLanes(serveCtx); err != nil {
		t.Fatalf("UpgradeLanes: %v", err)
	}
	if !hubPeer.Framed() {
		t.Fatal("expected framed lanes connection")
	}

	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(st.release) }) }
	defer release()

	// Send claude.dirs which triggers a DB Setting read that stays blocked simulating a 30s PG stall.
	if err := nodePeer.Notify("claude.dirs", json.RawMessage(`{"dirs":["/work/app"]}`)); err != nil {
		t.Fatalf("notify claude.dirs: %v", err)
	}
	select {
	case <-st.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("claude.dirs never reached blocked Store")
	}

	// While the DB call is stalled, exercise multiple framed round-trips (which require Peer.Serve
	// to keep reading frames and sending frameAcks immediately).
	for i := 0; i < 5; i++ {
		start := time.Now()
		var out map[string]any
		callCtx, cancel := context.WithTimeout(serveCtx, time.Second)
		err := nodePeer.Call(callCtx, "ping.ack", map[string]any{"n": i}, &out)
		cancel()
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("ping.ack #%d failed while Store blocked: %v", i, err)
		}
		if elapsed > 50*time.Millisecond {
			t.Fatalf("ping.ack #%d took %v (>50ms): read loop or frameAck was delayed by blocked event DB I/O", i, elapsed)
		}
	}

	// Verify zero disconnect while Store remains stalled.
	select {
	case <-hubPeer.Done():
		t.Fatal("hubPeer disconnected while Store stalled")
	case <-nodePeer.Done():
		t.Fatal("nodePeer disconnected while Store stalled")
	default:
	}

	// Release the simulated 30s PG stall and stop cleanly.
	release()
	m.stop()
	if q := m.eventQueue; q != nil && !q.waitDone(3*time.Second) {
		t.Fatal("event queue worker did not exit cleanly after stop")
	}
	hubPeer.Close(context.Canceled)
	nodePeer.Close(context.Canceled)
	cancelServe()
	_ = hubConn.Close()
	_ = nodeConn.Close()
	<-hubErr
	<-nodeErr
}

// TestEventQueueStrictPerMachineOrder verifies that all events for a machine are processed
// strictly in FIFO arrival order by a single worker goroutine (max concurrency == 1).
func TestEventQueueStrictPerMachineOrder(t *testing.T) {
	const total = 64
	var (
		mu       sync.Mutex
		got      []int
		active   atomic.Int32
		maxConc  atomic.Int32
		doneCh   = make(chan struct{})
		doneOnce sync.Once
	)

	d := New(Options{
		Hub:   &fakeHost{},
		Store: newMemStore(),
		Logf:  func(string, ...any) {},
		OnEvent: func(_ string, event string, params json.RawMessage) bool {
			if event != "order.probe" {
				return false
			}
			cur := active.Add(1)
			for {
				prev := maxConc.Load()
				if cur <= prev || maxConc.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer active.Add(-1)

			var p struct {
				Seq int `json:"seq"`
			}
			if err := json.Unmarshal(params, &p); err == nil {
				mu.Lock()
				got = append(got, p.Seq)
				n := len(got)
				mu.Unlock()
				if n == total {
					doneOnce.Do(func() { close(doneCh) })
				}
			}
			return true
		},
	})
	m := newMachine(d, MachineConfig{ID: "box-order", Name: "BoxOrder", Kind: "ssh"})
	m.ctx, m.stop = context.WithCancel(context.Background())
	defer m.stop()

	for i := 0; i < total; i++ {
		m.dispatchPeerEvent(nil, "order.probe", json.RawMessage(fmt.Sprintf(`{"seq":%d}`, i)))
	}

	select {
	case <-doneCh:
	case <-time.After(5 * time.Second):
		mu.Lock()
		n := len(got)
		mu.Unlock()
		t.Fatalf("only %d/%d ordered events processed", n, total)
	}

	if mc := maxConc.Load(); mc != 1 {
		t.Fatalf("max concurrent event workers = %d, want 1", mc)
	}
	mu.Lock()
	defer mu.Unlock()
	for i := 0; i < total; i++ {
		if got[i] != i {
			t.Fatalf("event order mismatch at index %d: got %d, want %d", i, got[i], i)
		}
	}
}

// TestEventQueueStateLoadFlushBarrier verifies that state.load waits for all prior queued events
// (including a state.put queued behind a slower event) to finish and flush through
// nodeStateWriter before reading NodeSessions.
func TestEventQueueStateLoadFlushBarrier(t *testing.T) {
	st := newBlockingSettingsStore()
	entered := make(chan struct{}, 1)
	releaseCh := make(chan struct{})
	d := New(Options{
		Hub:   &fakeHost{},
		Store: st,
		Logf:  func(string, ...any) {},
		OnEvent: func(_ string, event string, _ json.RawMessage) bool {
			if event != "slow.barrier" {
				return false
			}
			select {
			case entered <- struct{}{}:
			default:
			}
			<-releaseCh
			return true
		},
	})
	m := newMachine(d, MachineConfig{ID: "box-barrier", Name: "BoxBarrier", Kind: "ssh"})
	m.storeWait = 10 * time.Second
	m.ctx, m.stop = context.WithCancel(context.Background())
	defer m.stop()

	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
	defer release()

	// 1. Enqueue a slow event that blocks the machine event queue worker.
	m.dispatchPeerEvent(nil, "slow.barrier", json.RawMessage(`{}`))
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("slow.barrier did not enter worker")
	}

	// 2. Enqueue state.put right behind slow.barrier; it cannot run until slow.barrier unblocks.
	m.dispatchPeerEvent(nil, "state.put", json.RawMessage(`{"session_id":"s-barrier","state":{"launcher":"claude","cwd":"/work/barrier"}}`))

	// 3. Issue state.load on a separate goroutine (matching Peer.Serve's request dispatch).
	type loadResult struct {
		out any
		err error
	}
	loaded := make(chan loadResult, 1)
	go func() {
		out, err := m.onRequest(context.Background(), "state.load", json.RawMessage(`{}`))
		loaded <- loadResult{out: out, err: err}
	}()

	// state.load must stay behind the flush barrier while slow.barrier (and thus state.put) is still pending.
	select {
	case r := <-loaded:
		t.Fatalf("state.load bypassed flush barrier before prior state.put completed: %+v (err=%v)", r.out, r.err)
	case <-time.After(150 * time.Millisecond):
	}

	// Release slow.barrier; state.put now runs, commits to Store, and state.load must see it.
	release()

	select {
	case r := <-loaded:
		if r.err != nil {
			t.Fatalf("state.load error: %v", r.err)
		}
		ans, ok := r.out.(map[string]any)
		if !ok {
			t.Fatalf("unexpected state.load type %T", r.out)
		}
		sessions, ok := ans["sessions"].(map[string]db.NodeSession)
		if !ok {
			t.Fatalf("unexpected sessions type %T", ans["sessions"])
		}
		got, exists := sessions["s-barrier"]
		if !exists || got.Cwd != "/work/barrier" {
			t.Fatalf("state.load missed prior state.put behind barrier: got %+v (exists=%v)", got, exists)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("state.load did not finish after barrier released")
	}
}

// TestEventQueueEnvKillSwitchFallsBackToSync proves the kill switch PERSONA_DEVICES_ASYNC_EVENT_QUEUE=0
// restores synchronous dispatch on the caller goroutine (RED behavior baseline).
func TestEventQueueEnvKillSwitchFallsBackToSync(t *testing.T) {
	t.Setenv(EnvAsyncEventQueue, "0")
	if asyncEventQueueEnabled() {
		t.Fatal("expected asyncEventQueueEnabled() == false when kill switch is 0")
	}

	st := newBlockingSettingsStore()
	st.stallSetting.Store(true)
	d := New(Options{Hub: &fakeHost{}, Store: st, Logf: func(string, ...any) {}})
	m := newMachine(d, MachineConfig{ID: "box-sync", Name: "BoxSync", Kind: "ssh"})
	m.storeWait = 5 * time.Second
	m.ctx, m.stop = context.WithCancel(context.Background())
	defer m.stop()

	returned := make(chan struct{})
	go func() {
		m.dispatchPeerEvent(nil, "claude.dirs", json.RawMessage(`{"dirs":["/work/sync"]}`))
		close(returned)
	}()

	select {
	case <-st.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("sync claude.dirs did not reach Store")
	}

	select {
	case <-returned:
		t.Fatal("expected sync fallback to block caller while Store is stalled")
	case <-time.After(100 * time.Millisecond):
	}

	close(st.release)
	select {
	case <-returned:
	case <-time.After(3 * time.Second):
		t.Fatal("sync fallback did not return after Store released")
	}
}
