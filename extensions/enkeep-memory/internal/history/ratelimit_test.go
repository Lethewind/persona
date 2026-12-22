package history

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Deterministic tests for the history lane dual rate gate: concurrency ≤ cap and the
// sliding 8/min RPM limit with an injected clock and fake sleep.

type manualClock struct {
	mu sync.Mutex
	t  time.Time
}

func newManualClock() *manualClock {
	return &manualClock{t: time.Date(2026, 12, 5, 1, 0, 0, 0, time.UTC)}
}

func (c *manualClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *manualClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func fakeSleep(c *manualClock) SleepFunc {
	return func(_ context.Context, d time.Duration) error {
		c.advance(d)
		return nil
	}
}

func TestModelGateConcurrencyCap(t *testing.T) {
	gate := NewModelGate(2, 100, time.Now, nil)
	r1, err := gate.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	r2, err := gate.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if gate.activeCalls() != 2 {
		t.Fatalf("active = %d, want 2", gate.activeCalls())
	}
	var thirdGot atomic.Bool
	done := make(chan struct{})
	go func() {
		rel, err := gate.Acquire(context.Background())
		if err != nil {
			t.Errorf("third acquire: %v", err)
			return
		}
		thirdGot.Store(true)
		rel()
		close(done)
	}()
	// Give the goroutine time to block on the semaphore.
	time.Sleep(50 * time.Millisecond)
	if thirdGot.Load() {
		t.Fatal("third acquire must block while both slots are held")
	}
	r1()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("third acquire did not proceed after a release")
	}
	r2()
}

func TestSlidingRPMWindow(t *testing.T) {
	clk := newManualClock()
	// Test the RPM window directly: the combined ModelGate also has a
	// concurrency semaphore, so holding eight Acquire slots and requesting a
	// ninth would correctly block on the semaphore and is not an RPM test.
	rpm := newSlidingRPM(8, clk.now)
	ctx := context.Background()
	for i := 0; i < 8; i++ {
		if err := rpm.wait(ctx, fakeSleep(clk)); err != nil {
			t.Fatalf("rpm token %d: %v", i, err)
		}
	}
	before := clk.now()
	// The ninth token must wait until the oldest call ages out of the
	// one-minute window: the fake sleep advances the manual clock by 60s.
	if err := rpm.wait(ctx, fakeSleep(clk)); err != nil {
		t.Fatalf("ninth rpm token: %v", err)
	}
	after := clk.now()
	if d := after.Sub(before); d < 59*time.Second {
		t.Fatalf("ninth call waited %v, want ~60s sliding window", d)
	}
}

func TestModelGateRPMSubLimitWired(t *testing.T) {
	// The gate constructs its RPM limiter with the configured limit.
	gate := NewModelGate(2, 3, nil, nil)
	if gate.rpm.limit != 3 {
		t.Fatalf("gate rpm limit = %d, want 3", gate.rpm.limit)
	}
	if gate.Concurrency() != 2 {
		t.Fatalf("gate concurrency = %d, want 2", gate.Concurrency())
	}
}

func TestModelGateRPMDefaultLimits(t *testing.T) {
	gate := NewModelGate(0, 0, nil, nil)
	if gate.Concurrency() != DefaultExecConcurrency {
		t.Fatalf("default concurrency = %d", gate.Concurrency())
	}
	if gate.rpm.limit != DefaultExecRPM {
		t.Fatalf("default rpm = %d", gate.rpm.limit)
	}
}

func TestModelGateAcquireContextCancel(t *testing.T) {
	gate := NewModelGate(1, 100, time.Now, nil)
	rel, err := gate.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = gate.Acquire(ctx)
	if err == nil {
		t.Fatal("expected context cancellation error")
	}
	rel()
}

// TestSlidingRPMAtomicUnderConcurrency runs many concurrent waiters against a
// limit-4 window with an instant-advancing fake clock and an admission hook
// that records the post-append in-window count. The check-and-append is atomic
// under the limiter mutex, so the admitted count must never exceed the limit
// (the all-lane -race run also validates no data race).
func TestSlidingRPMAtomicUnderConcurrency(t *testing.T) {
	clk := newManualClock()
	var maxAdmitted atomic.Int32
	rpm := newSlidingRPMWindow(4, clk.now, time.Hour, func(inWindow int) {
		for {
			cur := maxAdmitted.Load()
			if int32(inWindow) <= cur || maxAdmitted.CompareAndSwap(cur, int32(inWindow)) {
				return
			}
		}
	})
	const workers = 32
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := rpm.wait(context.Background(), fakeSleep(clk)); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent rpm wait: %v", err)
	}
	if got := maxAdmitted.Load(); got > 4 {
		t.Fatalf("RPM window admitted %d concurrent tokens, cap is 4 (TOCTOU)", got)
	}
	if got := maxAdmitted.Load(); got != 4 {
		t.Logf("peak in-window admissions = %d (cap 4; clock advancement ages windows)", got)
	}
}

// TestModelGateCancelDuringRPMReleasesSem verifies the Acquire order
// (semaphore first, RPM second): when the RPM wait fails on a cancelled
// context, the held concurrency slot is released and no RPM quota is recorded.
func TestModelGateCancelDuringRPMReleasesSem(t *testing.T) {
	clk := newManualClock()
	rpm := newSlidingRPMWindow(1, clk.now, time.Minute, nil)
	gate := &ModelGate{
		sem:   make(chan struct{}, 4),
		rpm:   rpm,
		now:   clk.now,
		sleep: func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
	}
	// Consume the single RPM token at t0.
	if err := rpm.wait(context.Background(), fakeSleep(clk)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := gate.Acquire(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if got := len(gate.sem); got != 0 {
		t.Fatalf("semaphore leaked %d slots after RPM cancellation", got)
	}
	rpm.mu.Lock()
	calls := len(rpm.calls)
	rpm.mu.Unlock()
	if calls != 1 {
		t.Fatalf("cancelled RPM attempt recorded %d calls, want 1", calls)
	}
}
