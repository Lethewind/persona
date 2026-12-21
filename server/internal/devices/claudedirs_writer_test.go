package devices

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

type retryableDirsStore struct {
	*memStore
	mu          sync.Mutex
	failPutLeft int
	failGetLeft int
	holdWrite   chan struct{}
	writeEnter  chan struct{}
	roles       []db.PoolRole
	putCalls    atomic.Int32
}

func (s *retryableDirsStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	s.roles = append(s.roles, db.PoolRoleFromContext(ctx))
	if s.failGetLeft > 0 {
		s.failGetLeft--
		s.mu.Unlock()
		return false, errors.New("transient read failure")
	}
	s.mu.Unlock()
	return s.memStore.Setting(ctx, key, out)
}

func (s *retryableDirsStore) PutSetting(ctx context.Context, key string, v any) error {
	s.putCalls.Add(1)
	s.mu.Lock()
	s.roles = append(s.roles, db.PoolRoleFromContext(ctx))
	hold, enter := s.holdWrite, s.writeEnter
	if s.failPutLeft > 0 {
		s.failPutLeft--
		s.mu.Unlock()
		return errors.New("transient write failure")
	}
	s.mu.Unlock()
	if enter != nil {
		select {
		case enter <- struct{}{}:
		default:
		}
	}
	if hold != nil {
		<-hold
	}
	return s.memStore.PutSetting(ctx, key, v)
}

func TestClaudeDirsWriterRetriesBackoffUsesBackgroundPoolAndHandlesConcurrentUpdates(t *testing.T) {
	st := &retryableDirsStore{
		memStore:    newMemStore(),
		failGetLeft: 1,
		failPutLeft: 1,
	}
	d := New(Options{Hub: &fakeHost{}, Store: st, Logf: func(string, ...any) {}})
	m := newMachine(d, MachineConfig{ID: "m-retry", Name: "Retry", Kind: "ssh"})
	m.ctx, m.stop = context.WithCancel(context.Background())
	t.Cleanup(func() {
		m.stop()
		d.workers.Wait()
	})

	var retryDelays []time.Duration
	var delayMu sync.Mutex
	w := newClaudeDirsWriter(m)
	w.pause = func(_ context.Context, _ int, delay time.Duration) {
		delayMu.Lock()
		retryDelays = append(retryDelays, delay)
		delayMu.Unlock()
	}
	m.claudeDirsWriterOnce.Do(func() {
		m.claudeDirsWriterMu.Lock()
		m.claudeDirsWriter = w
		m.claudeDirsWriterMu.Unlock()
		d.workers.Add(1)
		go func() {
			defer d.workers.Done()
			w.run()
		}()
	})

	m.rememberClaudeDirs(json.RawMessage(`{"dirs":["/home/me/.claude-a","/home/me/.claude-b","/home/me/.claude-a"]}`))

	waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !w.waitClean(waitCtx) {
		t.Fatal("claudeDirsWriter did not converge to clean after transient failures")
	}

	var saved []string
	if _, err := st.memStore.Setting(context.Background(), claudeDirsKey("m-retry"), &saved); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(saved, []string{"/home/me/.claude-a", "/home/me/.claude-b"}) {
		t.Fatalf("saved dirs = %v, want [a b]", saved)
	}
	delayMu.Lock()
	if len(retryDelays) != 2 || retryDelays[0] != claudeDirsBackoffMin || retryDelays[1] != 2*claudeDirsBackoffMin {
		t.Fatalf("backoff delays = %v, want [%v %v]", retryDelays, claudeDirsBackoffMin, 2*claudeDirsBackoffMin)
	}
	delayMu.Unlock()

	st.mu.Lock()
	for _, role := range st.roles {
		if role != db.PoolBackground {
			t.Fatalf("claudeDirsWriter used pool role %q, want PoolBackground", role)
		}
	}
	st.mu.Unlock()

	// Concurrent arrival mid-flush must keep dirty bit set until the newer dir is also persisted.
	hold := make(chan struct{})
	entered := make(chan struct{}, 1)
	st.mu.Lock()
	st.holdWrite, st.writeEnter = hold, entered
	st.mu.Unlock()

	m.rememberClaudeDirs(json.RawMessage(`{"dirs":["/home/me/.claude-c"]}`))
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("writer did not enter PutSetting for claude-c")
	}
	// Enqueue claude-d while claude-c write is in flight, and concurrently block a dir (no lock nesting!).
	m.rememberClaudeDirs(json.RawMessage(`{"dirs":["/home/me/.claude-d"]}`))
	blockDone := make(chan error, 1)
	go func() {
		blockDone <- m.setBlockedClaudeDirs(context.Background(), []string{"/home/me/.claude-blocked"})
	}()

	st.mu.Lock()
	st.holdWrite, st.writeEnter = nil, nil
	st.mu.Unlock()
	close(hold)

	if err := <-blockDone; err != nil {
		t.Fatalf("concurrent setBlockedClaudeDirs failed: %v", err)
	}
	waitCtx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel2()
	if !w.waitClean(waitCtx2) {
		t.Fatal("writer did not flush concurrent claude-d arrival")
	}
	saved = nil
	_, _ = st.memStore.Setting(context.Background(), claudeDirsKey("m-retry"), &saved)
	if !slices.Contains(saved, "/home/me/.claude-c") || !slices.Contains(saved, "/home/me/.claude-d") {
		t.Fatalf("missing mid-flush dir in saved=%v", saved)
	}

	// Clean shutdown drains and seals.
	m.stop()
	if !w.waitDone(3 * time.Second) {
		t.Fatal("claudeDirsWriter did not exit on machine stop")
	}
	if w.enqueue([]string{"/home/me/.after-seal"}) {
		t.Fatal("sealed claudeDirsWriter accepted enqueue")
	}
}

func TestNodeStateWriterVersionedRejectsStaleRetryAndAllowsIdempotentOrNewConn(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := &Machine{cfg: MachineConfig{ID: "box"}, ctx: ctx, d: New(Options{})}

	var writes []db.NodeSession
	var mu sync.Mutex
	w := newNodeStateWriter(m, func(_ context.Context, _, _ string, state db.NodeSession) error {
		mu.Lock()
		writes = append(writes, state)
		mu.Unlock()
		return nil
	})
	go w.run()
	defer func() { cancel(); w.waitDone(3 * time.Second) }()

	// Accept ver=5 on mgrEpoch=1, clientEpoch=1.
	if owned, ok := w.enqueueVersioned("s1", db.NodeSession{Launcher: "claude", Cwd: "/v5"}, 1, 1, 5); !owned || !ok {
		t.Fatalf("v5 = (%v,%v), want (true,true)", owned, ok)
	}
	// Reject older ver=4 retry on same epoch.
	if owned, ok := w.enqueueVersioned("s1", db.NodeSession{Launcher: "claude", Cwd: "/v4-stale"}, 1, 1, 4); !owned || ok {
		t.Fatalf("stale v4 = (%v,%v), want (true,false)", owned, ok)
	}
	// Accept idempotent resync retry at same ver=5.
	if owned, ok := w.enqueueVersioned("s1", db.NodeSession{Launcher: "claude", Cwd: "/v5-retry"}, 1, 1, 5); !owned || !ok {
		t.Fatalf("idempotent v5 = (%v,%v), want (true,true)", owned, ok)
	}
	// Reject older mgrEpoch=1 put after mgrEpoch=2 reconnect; allow restarted node ver=1 on mgrEpoch=2.
	if owned, ok := w.enqueueVersioned("s1", db.NodeSession{Launcher: "claude", Cwd: "/restarted-v1"}, 2, 1, 1); !owned || !ok {
		t.Fatalf("new mgrEpoch restarted v1 = (%v,%v), want (true,true)", owned, ok)
	}
	if owned, ok := w.enqueueVersioned("s1", db.NodeSession{Launcher: "claude", Cwd: "/old-conn"}, 1, 1, 99); !owned || ok {
		t.Fatalf("old mgrEpoch = (%v,%v), want (true,false)", owned, ok)
	}
	// N-1 (version=0, clientEpoch=0) on current mgrEpoch remains accepted AND does NOT zero prior clientVer.
	if owned, ok := w.enqueueVersioned("s1", db.NodeSession{Launcher: "claude", Cwd: "/v5-live"}, 2, 1, 5); !owned || !ok {
		t.Fatalf("v5-live = (%v,%v), want (true,true)", owned, ok)
	}
	if owned, ok := w.enqueueVersioned("s1", db.NodeSession{Launcher: "claude", Cwd: "/n-1"}, 2, 0, 0); !owned || !ok {
		t.Fatalf("N-1 unversioned = (%v,%v), want (true,true)", owned, ok)
	}
	// Stale v4 arriving after unversioned put must STILL be rejected because clientVer=5 was preserved!
	if owned, ok := w.enqueueVersioned("s1", db.NodeSession{Launcher: "claude", Cwd: "/v4-after-n1"}, 2, 1, 4); !owned || ok {
		t.Fatalf("stale v4 after unversioned = (%v,%v), want (true,false)", owned, ok)
	}
	// Older mgrEpoch=1 arriving after unversioned put must STILL be rejected (mgrEpoch=2 was not downgraded).
	if owned, ok := w.enqueueVersioned("s1", db.NodeSession{Launcher: "claude", Cwd: "/old-epoch-after-n1"}, 1, 1, 999); !owned || ok {
		t.Fatalf("old mgrEpoch after unversioned = (%v,%v), want (true,false)", owned, ok)
	}

	if !w.flushed(ctx) {
		t.Fatal("writer did not flush")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(writes) == 0 || writes[len(writes)-1].Cwd != "/n-1" {
		t.Fatalf("final persisted state = %+v", writes)
	}
	for _, s := range writes {
		if s.Cwd == "/v4-stale" || s.Cwd == "/old-conn" || s.Cwd == "/v4-after-n1" || s.Cwd == "/old-epoch-after-n1" {
			t.Fatalf("stale retry reached Store: %+v", s)
		}
	}
}

type syncNodeStateStore struct {
	*memStore
	mu   sync.Mutex
	rows map[string]map[string]db.NodeSession
}

func (s *syncNodeStateStore) PutNodeSession(_ context.Context, machine, session string, state db.NodeSession) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rows == nil {
		s.rows = map[string]map[string]db.NodeSession{}
	}
	if s.rows[machine] == nil {
		s.rows[machine] = map[string]db.NodeSession{}
	}
	s.rows[machine][session] = state
	return nil
}

func (s *syncNodeStateStore) NodeSessions(_ context.Context, machine string) (map[string]db.NodeSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]db.NodeSession, len(s.rows[machine]))
	for k, v := range s.rows[machine] {
		out[k] = v
	}
	return out, nil
}

func TestQueuedOldPeerStatePutFencedByCapturedEpochAndClientVerMapBounded(t *testing.T) {
	st := &syncNodeStateStore{memStore: newMemStore()}
	d := New(Options{Hub: &fakeHost{}, Store: st, Logf: func(string, ...any) {}})
	m := newMachine(d, MachineConfig{ID: "box-fence", Name: "Fence", Kind: "ssh"})
	m.ctx, m.stop = context.WithCancel(context.Background())
	t.Cleanup(func() {
		m.stop()
		d.workers.Wait()
	})

	// Hold the event queue with a barrier event so old-peer state.put stays queued while peer replaces.
	blocked := make(chan struct{})
	entered := make(chan struct{}, 1)
	d.opts.OnEvent = func(_ string, event string, _ json.RawMessage) bool {
		if event == "test.hold" {
			entered <- struct{}{}
			<-blocked
			return true
		}
		return false
	}

	oldPeer := rpc.New("old", io.Discard)
	newPeer := rpc.New("new", io.Discard)
	m.mu.Lock()
	m.peer = oldPeer
	m.connEpoch.Store(1)
	m.mu.Unlock()

	// Enqueue barrier, then old-peer state.put (captures immutable mgrEpoch=1 at enqueue time!).
	m.dispatchPeerEventWithEpoch(oldPeer, 1, "test.hold", json.RawMessage(`{}`))
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("barrier did not enter event queue worker")
	}
	m.dispatchPeerEventWithEpoch(oldPeer, 1, "state.put", json.RawMessage(`{"session_id":"s-race","version":10,"conn_epoch":1,"state":{"launcher":"claude","cwd":"/stale-old-peer"}}`))

	// Old peer closes and new peer (mgrEpoch=2) commits newer state directly BEFORE the queued old event drains.
	oldPeer.Close(io.EOF)
	m.mu.Lock()
	m.peer = newPeer
	m.connEpoch.Store(2)
	m.mu.Unlock()
	m.onStatePutForEpoch(2, json.RawMessage(`{"session_id":"s-race","version":1,"conn_epoch":1,"state":{"launcher":"claude","cwd":"/fresh-new-peer"}}`))

	// Release barrier: queued old-peer state.put bypasses peer.Done() but carries mgrEpoch=1 < 2, so it MUST be rejected!
	close(blocked)
	m.awaitQueuedEvents(context.Background())
	m.awaitQueuedStates(context.Background())

	sessions, err := st.NodeSessions(context.Background(), "box-fence")
	if err != nil {
		t.Fatal(err)
	}
	if got := sessions["s-race"].Cwd; got != "/fresh-new-peer" {
		t.Fatalf("queued old-peer state.put clobbered new-peer state: cwd=%q, want /fresh-new-peer", got)
	}

	// [P2-3] Verify nodeStateWriter.clientVer map stays strictly bounded at <= maxStateClientVersions.
	w := m.stateWriter
	for i := 0; i < maxStateClientVersions+250; i++ {
		w.enqueueVersioned(fmt.Sprintf("sess-%d", i), db.NodeSession{Launcher: "claude", Cwd: "/cap"}, 3, 1, uint64(i+1))
	}
	w.mu.Lock()
	n := len(w.clientVer)
	w.mu.Unlock()
	if n > maxStateClientVersions {
		t.Fatalf("clientVer map grew unbounded: len=%d > cap=%d", n, maxStateClientVersions)
	}
}
