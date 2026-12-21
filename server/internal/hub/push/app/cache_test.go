package app

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/hub/push/rules"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
)

// controlledClock is a mutex-guarded deterministic clock. Tests advance it
// explicitly instead of sleeping.
type controlledClock struct {
	mu sync.Mutex
	t  time.Time
}

func newControlledClock() *controlledClock {
	return &controlledClock{t: time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)}
}

func (c *controlledClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *controlledClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// scriptedReader is a deterministic ReadFunc port. The first call can be held
// on release while ignoring context cancellation, mirroring a store read that
// already fetched its value.
type scriptedReader struct {
	mu        sync.Mutex
	calls     int
	err       error
	snap      rules.Snapshot
	started   chan struct{}
	startOnce sync.Once
	release   chan struct{}
	stallCall int // 1-based call number to stall; 0 disables
}

func (r *scriptedReader) read(ctx context.Context) (rules.Snapshot, error) {
	r.mu.Lock()
	r.calls++
	call := r.calls
	err := r.err
	snap := r.snap
	started := r.started
	release := r.release
	stall := r.stallCall
	r.mu.Unlock()

	if started != nil {
		r.startOnce.Do(func() { close(started) })
	}
	if stall != 0 && call == stall && release != nil {
		// Deliberately ignore ctx.Done here: the read already obtained its
		// value and only waits for the test to release it.
		<-release
		return snap, err
	}
	if release != nil {
		select {
		case <-release:
		case <-ctx.Done():
			return rules.Snapshot{}, ctx.Err()
		}
	}
	if err != nil {
		return rules.Snapshot{}, err
	}
	return snap, nil
}

func (r *scriptedReader) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func (r *scriptedReader) setErr(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.err = err
}

func gradingSnapshot(t *testing.T, p2 string) rules.Snapshot {
	t.Helper()
	base, err := pushburst.ParseConfig([]byte(`{"version":1,"enabled":true,"actions":{"P1":"push","P2":"` + p2 + `"}}`))
	if err != nil {
		t.Fatalf("parse base config: %v", err)
	}
	if err := base.Validate(false); err != nil {
		t.Fatalf("validate base config: %v", err)
	}
	return rules.Snapshot{Base: &base}
}

func TestCacheSingleFlightMergesConcurrentReaders(t *testing.T) {
	clock := newControlledClock()
	cache := New(time.Minute)
	cache.SetClock(clock.now)

	reader := &scriptedReader{
		snap:    gradingSnapshot(t, "push"),
		started: make(chan struct{}),
		release: make(chan struct{}),
	}

	const workers = 24
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			manager := "manager-a"
			if i%2 == 1 {
				manager = "manager-b"
			}
			got, err := cache.Effective(context.Background(), reader.read, manager)
			if err != nil {
				errs <- err
				return
			}
			if got.Actions.P2 != "push" {
				errs <- errors.New("effective configuration crossed managers")
			}
		}(i)
	}
	close(start)
	<-reader.started
	close(reader.release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if calls := reader.callCount(); calls != 1 {
		t.Fatalf("read calls = %d, want single-flight load", calls)
	}
}

func TestCacheTTLExpiryAndFailureReusesLastGood(t *testing.T) {
	clock := newControlledClock()
	cache := New(time.Minute)
	cache.SetClock(clock.now)

	reader := &scriptedReader{snap: gradingSnapshot(t, "push")}
	ctx := context.Background()

	got, err := cache.Effective(ctx, reader.read, "manager-b")
	if err != nil {
		t.Fatal(err)
	}
	if got.Actions.P2 != "push" {
		t.Fatalf("warm P2 = %q, want push", got.Actions.P2)
	}

	clock.advance(59 * time.Second)
	if _, err := cache.Effective(ctx, reader.read, "manager-b"); err != nil {
		t.Fatal(err)
	}
	if calls := reader.callCount(); calls != 1 {
		t.Fatalf("fresh cache calls = %d, want 1", calls)
	}

	// Expire and reload a newer snapshot.
	clock.advance(time.Second)
	reader.snap = gradingSnapshot(t, "hold")
	got, err = cache.Effective(ctx, reader.read, "manager-b")
	if err != nil {
		t.Fatal(err)
	}
	if got.Actions.P2 != "hold" {
		t.Fatalf("expired reload P2 = %q, want hold", got.Actions.P2)
	}
	if calls := reader.callCount(); calls != 2 {
		t.Fatalf("expired reload calls = %d, want 2", calls)
	}

	// A failed reload past TTL reuses the last good snapshot and extends TTL.
	clock.advance(time.Minute)
	loadErr := errors.New("settings unavailable")
	reader.setErr(loadErr)
	got, err = cache.Effective(ctx, reader.read, "manager-b")
	if err != nil {
		t.Fatalf("stale fallback error = %v", err)
	}
	if got.Actions.P2 != "hold" {
		t.Fatalf("stale fallback P2 = %q, want hold", got.Actions.P2)
	}
	if calls := reader.callCount(); calls != 3 {
		t.Fatalf("failed reload calls = %d, want 3", calls)
	}

	// The fallback extended the TTL: no retry before it expires again.
	clock.advance(30 * time.Second)
	if _, err := cache.Effective(ctx, reader.read, "manager-b"); err != nil {
		t.Fatal(err)
	}
	if calls := reader.callCount(); calls != 3 {
		t.Fatalf("stale snapshot retried before TTL: calls=%d", calls)
	}

	// Recovery after the extended TTL.
	clock.advance(30 * time.Second)
	reader.setErr(nil)
	reader.snap = gradingSnapshot(t, "silence")
	got, err = cache.Effective(ctx, reader.read, "manager-b")
	if err != nil {
		t.Fatalf("recovered reload error = %v", err)
	}
	if got.Actions.P2 != "silence" {
		t.Fatalf("recovered reload P2 = %q, want silence", got.Actions.P2)
	}
	if calls := reader.callCount(); calls != 4 {
		t.Fatalf("recovery calls = %d, want 4", calls)
	}
}

func TestCacheInvalidateDuringFlightNeverPublishesStale(t *testing.T) {
	clock := newControlledClock()
	cache := New(time.Minute)
	cache.SetClock(clock.now)

	v1 := gradingSnapshot(t, "push")
	v2 := gradingSnapshot(t, "hold")
	reader := &scriptedReader{
		snap:      v1,
		started:   make(chan struct{}),
		release:   make(chan struct{}),
		stallCall: 1,
	}

	type result struct {
		got pushburst.GradingEffective
		err error
	}
	first := make(chan result, 1)
	go func() {
		got, err := cache.Effective(context.Background(), reader.read, "manager-b")
		first <- result{got: got, err: err}
	}()
	<-reader.started

	// Invalidate while the first read holds v1, then release it. The engine must
	// discard v1 and retry, observing the current v2.
	reader.mu.Lock()
	reader.snap = v2
	reader.mu.Unlock()
	cache.Invalidate()
	close(reader.release)

	r1 := <-first
	if r1.err != nil {
		t.Fatalf("first caller error = %v", r1.err)
	}
	if r1.got.Actions.P2 != "hold" {
		t.Fatalf("first caller after invalidation P2 = %q, want hold", r1.got.Actions.P2)
	}

	got, err := cache.Effective(context.Background(), reader.read, "manager-b")
	if err != nil {
		t.Fatalf("subsequent call error = %v", err)
	}
	if got.Actions.P2 != "hold" {
		t.Fatalf("subsequent call P2 = %q, want hold", got.Actions.P2)
	}
}

func TestCacheLeaderCancellationDoesNotPoisonWaiters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := New(time.Minute)
		reader := &scriptedReader{
			snap:    gradingSnapshot(t, "push"),
			started: make(chan struct{}),
			release: make(chan struct{}),
		}

		leaderCtx, cancelLeader := context.WithCancel(context.Background())
		defer cancelLeader()
		leaderErr := make(chan error, 1)
		go func() {
			_, err := cache.Effective(leaderCtx, reader.read, "manager-a")
			leaderErr <- err
		}()
		<-reader.started

		waiterRes := make(chan pushburst.GradingEffective, 1)
		waiterErr := make(chan error, 1)
		go func() {
			got, err := cache.Effective(context.Background(), reader.read, "manager-b")
			if err != nil {
				waiterErr <- err
				return
			}
			waiterRes <- got
		}()
		synctest.Wait()

		cancelLeader()
		select {
		case err := <-leaderErr:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled leader err = %v, want context.Canceled", err)
			}
		default:
			// Under synctest the cancellation is delivered once the bubble
			// schedules the leader; yield until it observes ctx.Done.
			synctest.Wait()
			select {
			case err := <-leaderErr:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("cancelled leader err = %v, want context.Canceled", err)
				}
			default:
				t.Fatal("leader did not return after cancellation")
			}
		}
		synctest.Wait()
		close(reader.release)

		select {
		case err := <-waiterErr:
			t.Fatalf("healthy waiter poisoned by leader cancellation: %v", err)
		case got := <-waiterRes:
			if got.Actions.P2 != "push" {
				t.Fatalf("healthy waiter P2 = %q, want push", got.Actions.P2)
			}
		}
		if calls := reader.callCount(); calls != 1 {
			t.Fatalf("read calls = %d, want one shared load", calls)
		}
	})
}

type panickingReader struct {
	panicVal any
}

func (r *panickingReader) read(context.Context) (rules.Snapshot, error) {
	panic(r.panicVal)
}

func TestCachePanicUnwindsWithoutSwallowingOrDeadlocking(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		cache := New(time.Minute)

		loadCtx, cancel := context.WithCancel(ctx)
		flight := &load{
			done:   make(chan struct{}),
			cancel: cancel,
			gen:    cache.gen,
		}
		cache.mu.Lock()
		cache.loading = flight
		cache.mu.Unlock()

		healthy := &scriptedReader{snap: gradingSnapshot(t, "push")}
		const waiters = 2
		waiterErrs := make(chan error, waiters)
		for range waiters {
			go func() {
				_, err := cache.Effective(ctx, healthy.read, "manager-a")
				waiterErrs <- err
			}()
		}
		synctest.Wait()

		var recovered any
		func() {
			defer func() { recovered = recover() }()
			cache.runLoad(flight, loadCtx, (&panickingReader{panicVal: "simulated read panic"}).read)
		}()
		if recovered != "simulated read panic" {
			t.Fatalf("runLoad recovered = %v, want panic to propagate", recovered)
		}
		if !errors.Is(loadCtx.Err(), context.Canceled) {
			t.Fatalf("loadCtx.Err() = %v, want context.Canceled", loadCtx.Err())
		}
		for range waiters {
			if err := <-waiterErrs; err == nil {
				t.Fatal("waiter error = nil, want non-nil aborted load error")
			}
		}

		got, err := cache.Effective(ctx, healthy.read, "manager-a")
		if err != nil {
			t.Fatalf("subsequent Effective after panic unwind = %v", err)
		}
		if !got.Enabled || got.Actions.P1 != "push" || got.Actions.P2 != "push" {
			t.Fatalf("subsequent Effective = %+v, want healthy cached config", got)
		}
		if calls := healthy.callCount(); calls != 1 {
			t.Fatalf("healthy reader calls = %d, want 1", calls)
		}
	})
}
