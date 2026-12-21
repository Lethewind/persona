package upgradetest

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/rpc"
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
