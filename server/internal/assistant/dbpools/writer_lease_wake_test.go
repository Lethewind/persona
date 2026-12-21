package dbpools

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestParseWakeReverifyMode(t *testing.T) {
	for _, tc := range []struct {
		raw     string
		enforce bool
	}{
		{"", false},
		{"observe", false},
		{"OBSERVE", false},
		{"invalid", false},
		{"enforce", true},
		{"  EnFoRcE  ", true},
	} {
		got := ParseWakeReverifyMode(tc.raw)
		if got.IsEnforce() != tc.enforce || got.IsObserve() == tc.enforce {
			t.Fatalf("ParseWakeReverifyMode(%q) = %s, enforce=%v", tc.raw, got, tc.enforce)
		}
	}
}

func TestLeaseHandleLiveSwapInRenewal(t *testing.T) {
	handle := NewLeaseHandle(&db.ManagerWriterLease{Holder: "mgr-1", Token: "tok-1", Epoch: 1})
	if handle.Epoch() != 1 {
		t.Fatalf("initial epoch = %d, want 1", handle.Epoch())
	}

	var calls atomic.Int32
	inSecondRenew := make(chan struct{})
	releaseSecondRenew := make(chan struct{})
	sawEpoch2 := make(chan struct{})
	sawEpoch3 := make(chan struct{})
	var lost atomic.Int32

	renew := func(_ context.Context, l *db.ManagerWriterLease, _ time.Duration) error {
		n := calls.Add(1)
		switch {
		case n == 1:
			if l.Epoch != 1 || l.Token != "tok-1" {
				t.Errorf("first renew saw epoch=%d token=%s, want 1/tok-1", l.Epoch, l.Token)
			}
			return nil
		case n == 2 && l.Epoch == 1:
			close(inSecondRenew)
			<-releaseSecondRenew
			return db.ErrWriterLeaseLost
		case l.Epoch == 2 && l.Token == "tok-2":
			select {
			case <-sawEpoch2:
			default:
				close(sawEpoch2)
			}
			return nil
		case l.Epoch == 3 && l.Token == "tok-3":
			select {
			case <-sawEpoch3:
			default:
				close(sawEpoch3)
			}
			return nil
		default:
			return nil
		}
	}
	reclaim := func(_ context.Context, _ *db.ManagerWriterLease, _ time.Duration) error {
		t.Error("reclaim must not run for a superseded stale handle binding")
		return db.ErrWriterLeaseLost
	}

	stop, _ := RenewWriterLeaseHandle(t.Context(), renew, reclaim, handle, 30*time.Millisecond, nil, func() {
		lost.Add(1)
	}, nil)
	defer stop()

	select {
	case <-inSecondRenew:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for second renewal attempt")
	}

	// Simulate handover reclaim (e -> e+1) while epoch 1 renewal is in flight.
	handle.UpdateLease(&db.ManagerWriterLease{Holder: "mgr-1", Token: "tok-2", Epoch: 2})
	close(releaseSecondRenew)

	select {
	case <-sawEpoch2:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for renewal on swapped epoch 2")
	}
	if lost.Load() != 0 {
		t.Fatalf("onLost called %d times after live handle swap, want 0", lost.Load())
	}

	// Simulate TakeBack (e+1 -> e+2) in place without restarting renewal loop.
	handle.UpdateLease(&db.ManagerWriterLease{Holder: "mgr-1", Token: "tok-3", Epoch: 3})
	select {
	case <-sawEpoch3:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for renewal on swapped epoch 3")
	}
	if handle.Epoch() != 3 || lost.Load() != 0 {
		t.Fatalf("epoch=%d lost=%d, want 3 / 0", handle.Epoch(), lost.Load())
	}
}

func TestLeaseWakeGuardHotPathWallJumpAndMonoStallSingleflight(t *testing.T) {
	handle := NewLeaseHandle(&db.ManagerWriterLease{Holder: "mgr-1", Token: "tok-1", Epoch: 4})
	gate := rpc.NewSideEffectGate()
	gate.SetMode(rpc.GateModeEnforce)

	var clockMu sync.Mutex
	mono := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	wall := mono

	var reclaimCalls atomic.Int32
	reclaimEntered := make(chan struct{})
	reclaimRelease := make(chan struct{})
	var sawPoolLease atomic.Bool

	reclaim := func(ctx context.Context, l *db.ManagerWriterLease, ttl time.Duration) error {
		if db.PoolRoleFromContext(ctx) == db.PoolLease {
			sawPoolLease.Store(true)
		}
		n := reclaimCalls.Add(1)
		if n == 1 {
			close(reclaimEntered)
			<-reclaimRelease
		}
		return nil
	}

	guard := NewLeaseWakeGuard(handle, reclaim, 15*time.Second, gate, nil, nil)
	guard.setClocks(
		func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return mono },
		func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return wall },
	)
	guard.NoteHealthy()
	gate.SetBeforePass(guard.BeforePass)

	// Awake hot path: mono +1s, wall +1s -> zero DB reclaims.
	clockMu.Lock()
	mono = mono.Add(time.Second)
	wall = wall.Add(time.Second)
	clockMu.Unlock()
	if err := gate.Pass(t.Context()); err != nil {
		t.Fatalf("awake hot path Pass err = %v", err)
	}
	if reclaimCalls.Load() != 0 {
		t.Fatalf("awake hot path called reclaim %d times, want 0", reclaimCalls.Load())
	}

	// Wall jump > 5s: 8 concurrent callers coalesce to 1 singleflight reclaim on PoolLease.
	clockMu.Lock()
	mono = mono.Add(time.Second)
	wall = wall.Add(20 * time.Second)
	clockMu.Unlock()

	const callers = 8
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- gate.Pass(t.Context())
		}()
	}
	select {
	case <-reclaimEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for coalesced wake reclaim")
	}
	close(reclaimRelease)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("coalesced wake Pass err = %v", err)
		}
	}
	if !sawPoolLease.Load() {
		t.Fatal("wake reclaim did not run on db.PoolLease")
	}
	if got := reclaimCalls.Load(); got != 1 {
		t.Fatalf("coalesced reclaim calls = %d, want 1", got)
	}
	if st := guard.Stats(); st.VerifiedTotal() != 1 {
		t.Fatalf("VerifiedTotal = %d, want 1", st.VerifiedTotal())
	}

	// Monotonic stall >= ttl*2/3 (10s for 15s TTL): triggers second reclaim.
	clockMu.Lock()
	mono = mono.Add(11 * time.Second)
	wall = wall.Add(11 * time.Second)
	clockMu.Unlock()
	if err := gate.Pass(t.Context()); err != nil {
		t.Fatalf("mono stall Pass err = %v", err)
	}
	if got := reclaimCalls.Load(); got != 2 {
		t.Fatalf("reclaim calls after mono stall = %d, want 2", got)
	}

	// Negative wall jump (NTP step-back > 5s) must also trigger verification ("wall_jump_back").
	clockMu.Lock()
	mono = mono.Add(time.Second)
	wall = wall.Add(-10 * time.Second)
	clockMu.Unlock()
	need, reason := guard.NeedsVerify()
	if !need || reason != "wall_jump_back" {
		t.Fatalf("NeedsVerify after negative wall jump = (%v, %q), want (true, wall_jump_back)", need, reason)
	}
	if err := gate.Pass(t.Context()); err != nil {
		t.Fatalf("negative wall jump Pass err = %v", err)
	}
	if got := reclaimCalls.Load(); got != 3 {
		t.Fatalf("reclaim calls after negative wall jump = %d, want 3", got)
	}
}

func TestLeaseWakeGuardConfirmedLossFencesGateAndCallsOnLost(t *testing.T) {
	for _, mode := range []WakeReverifyMode{WakeReverifyModeObserve, WakeReverifyModeEnforce} {
		t.Run(mode.String(), func(t *testing.T) {
			handle := NewLeaseHandle(&db.ManagerWriterLease{Holder: "mgr-1", Token: "tok-1", Epoch: 9})
			gate := rpc.NewSideEffectGate()
			gate.SetMode(rpc.GateModeEnforce)
			fence := newWriterLeaseFence()
			fence.extend(time.Now(), time.Minute)
			var lost atomic.Int32

			guard := NewLeaseWakeGuard(handle, func(context.Context, *db.ManagerWriterLease, time.Duration) error {
				return db.ErrWriterLeaseLost
			}, 15*time.Second, gate, func() {
				lost.Add(1)
			}, nil)
			guard.SetMode(mode)
			guard.SetFence(fence)

			err := guard.VerifyNow(t.Context(), "bus_wake")
			if !errors.Is(err, db.ErrWriterLeaseLost) {
				t.Fatalf("VerifyNow err = %v, want ErrWriterLeaseLost", err)
			}
			if got := gate.Snapshot().State(); got != rpc.GateFenced {
				t.Fatalf("gate state = %s, want %s", got, rpc.GateFenced)
			}
			if !errors.Is(context.Cause(fence.Context()), db.ErrWriterLeaseLost) {
				t.Fatalf("fence cause = %v, want ErrWriterLeaseLost", context.Cause(fence.Context()))
			}
			if lost.Load() != 1 {
				t.Fatalf("onLost calls = %d, want 1", lost.Load())
			}
			if guard.Stats().LostTotal() != 1 {
				t.Fatalf("LostTotal = %d, want 1", guard.Stats().LostTotal())
			}
		})
	}
}

func TestLeaseWakeGuardTransientErrorObserveVsEnforce(t *testing.T) {
	t.Run("observe passes and rate-limits log", func(t *testing.T) {
		handle := NewLeaseHandle(&db.ManagerWriterLease{Holder: "mgr-1", Token: "tok-1", Epoch: 3})
		gate := rpc.NewSideEffectGate()
		gate.SetMode(rpc.GateModeEnforce)
		var logs atomic.Int32
		var lost atomic.Int32

		base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
		var now atomic.Int64
		now.Store(base.UnixNano())

		guard := NewLeaseWakeGuard(handle, func(context.Context, *db.ManagerWriterLease, time.Duration) error {
			return errors.New("connection refused")
		}, 15*time.Second, gate, func() {
			lost.Add(1)
		}, func(string, ...any) {
			logs.Add(1)
		})
		guard.SetMode(WakeReverifyModeObserve)
		guard.setClocks(
			func() time.Time { return time.Unix(0, now.Load()) },
			func() time.Time { return time.Unix(0, now.Load()) },
		)

		if err := guard.VerifyNow(t.Context(), "wall_jump"); err != nil {
			t.Fatalf("observe VerifyNow #1 err = %v, want nil", err)
		}
		if err := guard.VerifyNow(t.Context(), "wall_jump"); err != nil {
			t.Fatalf("observe VerifyNow #2 err = %v, want nil", err)
		}
		if logs.Load() != 1 {
			t.Fatalf("rate-limited observe logs = %d, want 1 within 1m", logs.Load())
		}
		now.Store(base.Add(2 * time.Minute).UnixNano())
		if err := guard.VerifyNow(t.Context(), "wall_jump"); err != nil {
			t.Fatalf("observe VerifyNow #3 err = %v, want nil", err)
		}
		if logs.Load() != 2 {
			t.Fatalf("observe logs after 2m = %d, want 2", logs.Load())
		}
		if st := guard.Stats(); st.TransientErrorsTotal() != 3 {
			t.Fatalf("TransientErrorsTotal = %d, want 3", st.TransientErrorsTotal())
		}
		if gate.Snapshot().State() != rpc.GateOpen || lost.Load() != 0 {
			t.Fatalf("observe transient error must not fence gate or call onLost")
		}
	})

	t.Run("enforce retries until recovery or ctx deadline", func(t *testing.T) {
		handle := NewLeaseHandle(&db.ManagerWriterLease{Holder: "mgr-1", Token: "tok-1", Epoch: 3})
		var attempts atomic.Int32
		guard := NewLeaseWakeGuard(handle, func(context.Context, *db.ManagerWriterLease, time.Duration) error {
			if attempts.Add(1) < 3 {
				return errors.New("temporary db outage")
			}
			return nil
		}, 15*time.Second, nil, nil, nil)
		guard.SetMode(WakeReverifyModeEnforce)
		guard.mu.Lock()
		guard.retryBase = time.Millisecond
		guard.mu.Unlock()

		if err := guard.VerifyNow(t.Context(), "wall_jump"); err != nil {
			t.Fatalf("enforce recovery VerifyNow err = %v, want nil", err)
		}
		if attempts.Load() != 3 {
			t.Fatalf("attempts = %d, want 3", attempts.Load())
		}

		// Always failing in enforce mode must fail closed when ctx expires.
		failGuard := NewLeaseWakeGuard(handle, func(context.Context, *db.ManagerWriterLease, time.Duration) error {
			return errors.New("db down")
		}, 15*time.Second, nil, nil, nil)
		failGuard.SetMode(WakeReverifyModeEnforce)
		failGuard.mu.Lock()
		failGuard.retryBase = time.Millisecond
		failGuard.mu.Unlock()

		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
		defer cancel()
		if err := failGuard.VerifyNow(ctx, "wall_jump"); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("enforce timeout VerifyNow err = %v, want DeadlineExceeded", err)
		}
	})
}

func TestLeaseWakeGuardConcurrentSwapReverifiesNewBinding(t *testing.T) {
	handle := NewLeaseHandle(&db.ManagerWriterLease{Holder: "mgr-1", Token: "tok-1", Epoch: 1})
	entered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var sawEpoch2 atomic.Bool
	var attempts atomic.Int32

	guard := NewLeaseWakeGuard(handle, func(_ context.Context, l *db.ManagerWriterLease, _ time.Duration) error {
		n := attempts.Add(1)
		if n == 1 && l.Epoch == 1 {
			close(entered)
			<-releaseFirst
			return db.ErrWriterLeaseLost
		}
		if l.Epoch == 2 && l.Token == "tok-2" {
			sawEpoch2.Store(true)
			return db.ErrWriterLeaseLost // new binding is also lost -> must NOT mask with NoteHealthy!
		}
		return nil
	}, 15*time.Second, nil, nil, nil)
	guard.SetMode(WakeReverifyModeEnforce)

	done := make(chan error, 1)
	go func() { done <- guard.VerifyNow(t.Context(), "wall_jump") }()
	<-entered
	handle.UpdateLease(&db.ManagerWriterLease{Holder: "mgr-1", Token: "tok-2", Epoch: 2})
	close(releaseFirst)

	err := <-done
	if !sawEpoch2.Load() {
		t.Fatal("wake guard did not re-verify swapped epoch 2 binding")
	}
	if !errors.Is(err, db.ErrWriterLeaseLost) {
		t.Fatalf("VerifyNow err = %v, want ErrWriterLeaseLost for also-lost swapped binding", err)
	}
}

func TestRenewWriterLeaseHoldHonoredUnderWakeEnforceAndDBOutage(t *testing.T) {
	handle := NewLeaseHandle(&db.ManagerWriterLease{Holder: "mgr-1", Token: "tok-1", Epoch: 1})
	var failDB atomic.Bool

	guard := NewLeaseWakeGuard(handle, func(ctx context.Context, _ *db.ManagerWriterLease, _ time.Duration) error {
		if failDB.Load() {
			return errors.New("db outage")
		}
		return nil
	}, 60*time.Millisecond, nil, nil, nil)
	guard.SetMode(WakeReverifyModeEnforce)
	guard.mu.Lock()
	guard.retryBase = time.Millisecond
	guard.mu.Unlock()

	runCtx, endRun := context.WithCancel(t.Context())
	stop, fence := renewWriterLeaseHandle(runCtx,
		func(ctx context.Context, _ *db.ManagerWriterLease, _ time.Duration) error {
			if failDB.Load() {
				return errors.New("db outage")
			}
			return nil
		},
		func(ctx context.Context, _ *db.ManagerWriterLease, _ time.Duration) error {
			return errors.New("db outage")
		},
		handle, 60*time.Millisecond, 120*time.Millisecond, guard, nil, nil)
	defer stop()

	// Trigger DB outage and force wake-guard stall while ending run -> stop-hold must expire on time!
	failDB.Store(true)
	guard.noteHealthyAt(time.Now().Add(-time.Hour), time.Now().Add(-time.Hour))
	endRun()

	select {
	case <-fence.Context().Done():
		if !errors.Is(context.Cause(fence.Context()), db.ErrWriterLeaseLost) {
			t.Fatalf("fence cause = %v, want ErrWriterLeaseLost", context.Cause(fence.Context()))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("WriterLeaseStopHold was starved under WAKE=enforce + DB outage")
	}
}

type stubSessionStore struct {
	mu       sync.Mutex
	lease    *db.ManagerWriterLease
	reclaim  func(context.Context, *db.ManagerWriterLease, time.Duration) error
	released chan struct{}
}

func (s *stubSessionStore) AcquireManagerWriterLease(_ context.Context, holder string, _ time.Duration) (*db.ManagerWriterLease, error) {
	return &db.ManagerWriterLease{Holder: holder, Token: "tok-1", Epoch: 1}, nil
}
func (s *stubSessionStore) RenewManagerWriterLease(_ context.Context, _ *db.ManagerWriterLease, _ time.Duration) error {
	return nil
}
func (s *stubSessionStore) ReclaimManagerWriterLease(ctx context.Context, l *db.ManagerWriterLease, ttl time.Duration) error {
	if s.reclaim != nil {
		return s.reclaim(ctx, l, ttl)
	}
	return nil
}
func (s *stubSessionStore) ReleaseManagerWriterLease(_ context.Context, _ *db.ManagerWriterLease) error {
	if s.released != nil {
		select {
		case <-s.released:
		default:
			close(s.released)
		}
	}
	return nil
}
func (s *stubSessionStore) SetWriterLease(l *db.ManagerWriterLease) {
	s.mu.Lock()
	s.lease = l
	s.mu.Unlock()
}
func (s *stubSessionStore) WriterLease() *db.ManagerWriterLease {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lease
}

func TestWriterLeaseSessionTriggerLostEndsFenceAndStopAndReleaseDrainsWake(t *testing.T) {
	reclaimStarted := make(chan struct{})
	reclaimEnded := make(chan struct{})
	var reclaimExited atomic.Bool
	releasedCh := make(chan struct{})

	store := &stubSessionStore{
		released: releasedCh,
		reclaim: func(ctx context.Context, _ *db.ManagerWriterLease, _ time.Duration) error {
			close(reclaimStarted)
			<-ctx.Done()
			reclaimExited.Store(true)
			close(reclaimEnded)
			return ctx.Err()
		},
	}

	var onLostSawFenceEnded atomic.Bool
	var sess *WriterLeaseSession
	var err error
	sess, err = StartWriterLeaseSession(t.Context(), store, "mgr-1", 60*time.Millisecond, time.Millisecond, time.Second, func() {
		if sess != nil && sess.Fence() != nil && sess.Fence().Context().Err() != nil {
			onLostSawFenceEnded.Store(true)
		}
	}, nil)
	if err != nil {
		t.Fatalf("StartWriterLeaseSession: %v", err)
	}

	// TriggerLost from outside renewal (e.g. observeStoreWriteErr) must end WriterLeaseFence BEFORE onLost.
	sess.TriggerLost()
	if !onLostSawFenceEnded.Load() {
		t.Fatal("TriggerLost did not end WriterLeaseFence before calling onLost")
	}
	if !errors.Is(context.Cause(sess.Fence().Context()), db.ErrWriterLeaseLost) {
		t.Fatalf("fence cause = %v, want ErrWriterLeaseLost", context.Cause(sess.Fence().Context()))
	}
	if !sess.Gate().Snapshot().State().IsFenced() {
		t.Fatal("TriggerLost did not fence SideEffectGate")
	}

	// Start an in-flight wake verification and verify StopAndRelease cancels & waits for it BEFORE Release.
	wakeDone := make(chan error, 1)
	go func() { wakeDone <- sess.VerifyWake(context.Background()) }()
	<-reclaimStarted

	sess.StopAndRelease()
	if !reclaimExited.Load() {
		t.Fatal("StopAndRelease returned before in-flight wake reclaim exited")
	}
	<-reclaimEnded
	<-wakeDone
	select {
	case <-releasedCh:
	default:
		t.Fatal("StopAndRelease did not call ReleaseManagerWriterLease")
	}
}
