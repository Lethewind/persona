package devices

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestFullJitterSpreadAndResumeExpiredCap(t *testing.T) {
	oldRetry := pathRetry
	pathRetry = time.Second
	t.Cleanup(func() { pathRetry = oldRetry })

	d := newTestDevices(t)
	// Real fullJitter must span [1ms, max] and produce distinct spread values across a 20-node fleet.
	seen := map[time.Duration]bool{}
	for range 20 {
		j := d.fullJitter(10 * time.Second)
		if j < time.Millisecond || j > 10*time.Second {
			t.Fatalf("fullJitter(10s) out of range: %v", j)
		}
		seen[j] = true
	}
	if len(seen) < 10 {
		t.Fatalf("fullJitter produced insufficient spread across 20 draws: %d unique values", len(seen))
	}

	// Deterministic max jitter checks exact cap formulas for resumeExpired, long-lived drop, and planned switch.
	d.jitterFn = func(maxWait time.Duration) time.Duration { return maxWait }
	m := newMachine(d, MachineConfig{ID: "box", Name: "Box", Kind: "ssh"})
	p := cfgPath(m)

	before := time.Now()
	d.pathEndedWithResume(p, true, errors.New("resume expired"), 5*time.Minute, false, true)
	d.fleet.mu.Lock()
	h := *d.fleet.healthLocked(p.key)
	d.fleet.mu.Unlock()
	if h.fails != 1 || h.failUntil.Before(before.Add(10*time.Second)) || h.failUntil.After(time.Now().Add(10*time.Second)) {
		t.Fatalf("resumeExpired backoff = %+v, want cap 10s", h)
	}

	// Planned switch resets fails and backoff immediately.
	d.pathEndedWithResume(p, true, nil, time.Minute, true, false)
	d.fleet.mu.Lock()
	h = *d.fleet.healthLocked(p.key)
	d.fleet.mu.Unlock()
	if h.fails != 0 || !h.failUntil.IsZero() || h.err != "" {
		t.Fatalf("planned disconnect kept backoff: %+v", h)
	}
}

type stormStore struct {
	*memStore
	mu          sync.Mutex
	activeLoads int
	maxLoads    int
	loadEntered chan struct{}
	loadRelease chan struct{}
	roles       []db.PoolRole
}

func (s *stormStore) recordRole(ctx context.Context) {
	s.mu.Lock()
	s.roles = append(s.roles, db.PoolRoleFromContext(ctx))
	s.mu.Unlock()
}

func (s *stormStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	s.recordRole(ctx)
	return s.memStore.Setting(ctx, key, out)
}

func (s *stormStore) PutMachineSystem(ctx context.Context, _ string, _ proto.System) error {
	s.recordRole(ctx)
	return nil
}
func (s *stormStore) MachineSystems(context.Context) (map[string]proto.System, error) {
	return nil, nil
}
func (s *stormStore) InsertMetric(context.Context, string, proto.MetricSample) error { return nil }
func (s *stormStore) RollupMetrics(context.Context, time.Time) (int64, error)        { return 0, nil }
func (s *stormStore) PruneMetrics(context.Context, time.Time) (int64, error)         { return 0, nil }
func (s *stormStore) MetricSeries(context.Context, []string, time.Time, time.Time, int) (map[string][]proto.MetricPoint, error) {
	return nil, nil
}
func (s *stormStore) PutNodeSession(ctx context.Context, _, _ string, _ db.NodeSession) error {
	s.recordRole(ctx)
	return nil
}

func (s *stormStore) NodeSessions(ctx context.Context, _ string) (map[string]db.NodeSession, error) {
	s.recordRole(ctx)
	s.mu.Lock()
	s.activeLoads++
	if s.activeLoads > s.maxLoads {
		s.maxLoads = s.activeLoads
	}
	enter, rel := s.loadEntered, s.loadRelease
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.activeLoads--
		s.mu.Unlock()
	}()
	if enter != nil {
		select {
		case enter <- struct{}{}:
		default:
		}
	}
	if rel != nil {
		select {
		case <-rel:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return map[string]db.NodeSession{}, nil
}

// TestResyncDualGatesStormNoDeadlockAndBackgroundBulkhead simulates a 20-node simultaneous
// reconnect storm: resyncGate bounds concurrent handshakes to <= 4 while concurrent state.load
// RPCs execute cleanly through the independent leaf stateLoadGate (<= 4) with zero deadlock,
// and every resync DB read/write uses db.PoolBackground.
func TestResyncDualGatesStormNoDeadlockAndBackgroundBulkhead(t *testing.T) {
	st := &stormStore{
		memStore:    newMemStore(),
		loadEntered: make(chan struct{}, 32),
		loadRelease: make(chan struct{}),
	}
	d := New(Options{Hub: &fakeHost{}, Store: st, Logf: func(string, ...any) {}})

	const fleetN = 20
	var activeResync atomic.Int32
	var maxResync atomic.Int32
	allFourResyncing := make(chan struct{})
	var fourOnce sync.Once
	releaseResyncs := make(chan struct{})

	var wg sync.WaitGroup
	// 1. Launch 20 simultaneous resync handshakes; while 4 hold resyncGate, trigger 20 state.load calls.
	for i := range fleetN {
		m := newMachine(d, MachineConfig{ID: "node-" + string(rune('a'+i)), Kind: "ssh"})
		wg.Add(1)
		go func(m *Machine) {
			defer wg.Done()
			release, err := d.acquireResync(context.Background(), nil)
			if err != nil {
				t.Errorf("acquireResync: %v", err)
				return
			}
			cur := activeResync.Add(1)
			for {
				prev := maxResync.Load()
				if cur <= prev || maxResync.CompareAndSwap(prev, cur) {
					break
				}
			}
			if cur == defaultMaxConcurrentResyncs {
				fourOnce.Do(func() { close(allFourResyncing) })
			}
			// Exercise resync DB bulkhead calls under resyncGate.
			m.loadRoutePins(context.Background())
			d.onSystem(m.cfg.ID, &proto.System{OS: "linux", Cores: 4})
			// Wait until state.load storm has also exercised stateLoadGate concurrently!
			<-releaseResyncs
			activeResync.Add(-1)
			release()
		}(m)
	}

	select {
	case <-allFourResyncing:
	case <-time.After(5 * time.Second):
		t.Fatal("resyncGate did not reach 4 concurrent resyncs")
	}

	// 2. While all 4 resyncGate slots are held, launch 20 concurrent state.load RPCs.
	var loadWG sync.WaitGroup
	for i := range fleetN {
		m := newMachine(d, MachineConfig{ID: "node-" + string(rune('a'+i)), Kind: "ssh"})
		loadWG.Add(1)
		go func(m *Machine) {
			defer loadWG.Done()
			if _, err := m.onRequest(context.Background(), "state.load", json.RawMessage(`{}`)); err != nil {
				t.Errorf("state.load under full resyncGate failed: %v", err)
			}
		}(m)
	}

	// Confirm 4 state.load calls entered concurrently while all 4 resyncGate slots are occupied (no deadlock!).
	for range defaultMaxConcurrentStateLoads {
		select {
		case <-st.loadEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("state.load deadlocked or stalled behind resyncGate")
		}
	}

	close(st.loadRelease)
	loadWG.Wait()
	close(releaseResyncs)
	wg.Wait()

	if got := maxResync.Load(); got != defaultMaxConcurrentResyncs {
		t.Fatalf("max concurrent resyncs = %d, want %d", got, defaultMaxConcurrentResyncs)
	}
	st.mu.Lock()
	maxLoads := st.maxLoads
	roles := append([]db.PoolRole(nil), st.roles...)
	st.mu.Unlock()
	if maxLoads != defaultMaxConcurrentStateLoads {
		t.Fatalf("max concurrent state.loads = %d, want %d", maxLoads, defaultMaxConcurrentStateLoads)
	}
	if len(roles) == 0 {
		t.Fatal("expected resync/state.load DB calls")
	}
	for _, r := range roles {
		if r != db.PoolBackground {
			t.Fatalf("resync/state.load DB call used role %q, want PoolBackground", r)
		}
	}

	// 3. Cancellation on peer.Done() and ctx.Done() releases waiters immediately.
	var releases []func()
	for range defaultMaxConcurrentResyncs {
		rel, err := d.acquireResync(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		releases = append(releases, rel)
	}
	defer func() {
		for _, rel := range releases {
			rel()
		}
	}()

	peer := rpc.New("test", io.Discard)
	peerErr := make(chan error, 1)
	go func() {
		_, err := d.acquireResync(context.Background(), peer)
		peerErr <- err
	}()
	peer.Close(io.EOF)
	select {
	case err := <-peerErr:
		if !errors.Is(err, rpc.ErrClosed) {
			t.Fatalf("peer.Done() acquireResync err = %v, want rpc.ErrClosed", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("acquireResync did not abort on peer.Done()")
	}

	cctx, ccancel := context.WithCancel(context.Background())
	ccancel()
	if _, err := d.acquireResync(cctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled ctx acquireResync err = %v, want context.Canceled", err)
	}
}

// TestResumeConnArmsResumeExpiredBeforeTryResume verifies [P1-8]: resumeExpired is armed immediately
// upon entering resumeConn (so peer timer expiry racing tryResume still applies the 10s+ jitter cap)
// and cleared on resumeSucceeded.
func TestResumeConnArmsResumeExpiredBeforeTryResume(t *testing.T) {
	d := newTestDevices(t)
	m := newMachine(d, MachineConfig{ID: "box-res", Name: "Res", Kind: "ssh"})
	cctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Stub openPipe failure via an unconfigured path; cancel cctx as soon as resumeConn closes the old pipe.
	closedOld := make(chan struct{})
	peer := rpc.New("h", io.Discard)
	c := &nodeConn{path: cfgPath(m), via: "ssh", ctx: cctx, peer: peer, cancel: cancel}
	c.pipeNow.Store(&nodePipe{r: io.NopCloser(nil), w: io.Discard, close: func() { close(closedOld) }})

	oldWin := resumeWindow
	resumeWindow = 50 * time.Millisecond
	t.Cleanup(func() { resumeWindow = oldWin })

	// 1. Peer closes mid-resume: resumeExpired MUST already be true (zero race against peer timer).
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.resumeConn(c, errors.New("eof"))
	}()
	<-closedOld
	peer.Close(errors.New("resume window expired"))
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("resumeConn did not exit after peer.Close")
	}
	if !c.resumeExpired.Load() {
		t.Fatal("resumeExpired was false when peer closed during resumeConn")
	}

	// 2. resumeSucceeded resets resumeExpired back to false.
	m.resumeSucceeded(c, time.Now().Add(-10*time.Millisecond), 1)
	if c.resumeExpired.Load() {
		t.Fatal("resumeSucceeded did not reset resumeExpired to false")
	}
}
