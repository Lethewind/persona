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
	// callsStarted, when non-nil, receives every call number after it is
	// counted. Tests use it to wait for a replacement load deterministically.
	callsStarted chan int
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
	callsStarted := r.callsStarted
	r.mu.Unlock()

	if callsStarted != nil {
		callsStarted <- call
	}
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

func (r *scriptedReader) setSnap(snap rules.Snapshot) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.snap = snap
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
	cache := NewWithClock(time.Minute, clock.now)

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
	cache := NewWithClock(time.Minute, clock.now)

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

	// Invalidation drops even a fresh snapshot and forces the next caller to
	// read the current value.
	cache.Invalidate()
	reader.setSnap(gradingSnapshot(t, "push"))
	got, err = cache.Effective(ctx, reader.read, "manager-b")
	if err != nil {
		t.Fatalf("invalidated reload error = %v", err)
	}
	if got.Actions.P2 != "push" {
		t.Fatalf("invalidated reload P2 = %q, want push", got.Actions.P2)
	}
	if calls := reader.callCount(); calls != 5 {
		t.Fatalf("invalidated reload calls = %d, want 5", calls)
	}
}

func TestCacheInvalidateDuringFlightNeverPublishesStale(t *testing.T) {
	clock := newControlledClock()
	cache := NewWithClock(time.Minute, clock.now)

	v1 := gradingSnapshot(t, "push")
	v2 := gradingSnapshot(t, "hold")
	reader := &scriptedReader{
		snap:         v1,
		started:      make(chan struct{}),
		release:      make(chan struct{}),
		stallCall:    1,
		callsStarted: make(chan int, 8),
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

	// Invalidate while the first read holds v1. A second caller arriving after
	// invalidation must start a replacement load rather than inherit the
	// superseded flight or observe a zero config.
	reader.setSnap(v2)
	cache.Invalidate()
	second := make(chan result, 1)
	go func() {
		got, err := cache.Effective(context.Background(), reader.read, "manager-b")
		second <- result{got: got, err: err}
	}()
	for call := range reader.callsStarted {
		if call == 2 {
			break
		}
	}
	close(reader.release)

	for name, ch := range map[string]chan result{"first": first, "second": second} {
		r := <-ch
		if r.err != nil {
			t.Fatalf("%s caller error = %v", name, r.err)
		}
		if r.got.Actions.P2 != "hold" {
			t.Fatalf("%s caller after invalidation P2 = %q, want hold", name, r.got.Actions.P2)
		}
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

// detachedFirstReader blocks only its first read after capturing the snapshot
// it will return, deliberately ignoring cancellation like a Store call that
// already fetched its rows. Later reads return the current snapshot immediately.
type detachedFirstReader struct {
	mu           sync.Mutex
	calls        int
	firstStarted chan struct{}
	releaseFirst chan struct{}
	snap         rules.Snapshot
}

func (r *detachedFirstReader) read(context.Context) (rules.Snapshot, error) {
	r.mu.Lock()
	r.calls++
	call := r.calls
	snap := r.snap
	r.mu.Unlock()
	if call == 1 {
		close(r.firstStarted)
		<-r.releaseFirst
		return snap, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snap, nil
}

func (r *detachedFirstReader) setSnap(snap rules.Snapshot) {
	r.mu.Lock()
	r.snap = snap
	r.mu.Unlock()
}

func TestCacheDetachedLoadDoesNotClobberReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v1 := gradingSnapshot(t, "silence")
		v2 := gradingSnapshot(t, "hold")
		reader := &detachedFirstReader{
			firstStarted: make(chan struct{}),
			releaseFirst: make(chan struct{}),
			snap:         v1,
		}
		cache := New(time.Minute)

		firstCtx, cancelFirst := context.WithCancel(context.Background())
		firstErr := make(chan error, 1)
		go func() {
			_, err := cache.Effective(firstCtx, reader.read, "manager-b")
			firstErr <- err
		}()
		<-reader.firstStarted

		// Cancel the only waiter so the first load is detached without
		// Invalidate bumping the generation.
		cancelFirst()
		if err := <-firstErr; !errors.Is(err, context.Canceled) {
			close(reader.releaseFirst)
			t.Fatalf("first cancelled caller err = %v, want context.Canceled", err)
		}

		// A replacement load reads and caches v2 while the detached v1 is still
		// blocked.
		reader.setSnap(v2)
		got, err := cache.Effective(context.Background(), reader.read, "manager-b")
		if err != nil {
			close(reader.releaseFirst)
			t.Fatalf("replacement load err = %v", err)
		}
		if got.Actions.P2 != "hold" {
			close(reader.releaseFirst)
			t.Fatalf("replacement load P2 = %q, want hold", got.Actions.P2)
		}

		close(reader.releaseFirst)
		synctest.Wait()

		after, err := cache.Effective(context.Background(), reader.read, "manager-b")
		if err != nil {
			t.Fatalf("post-detached load err = %v", err)
		}
		if after.Actions.P2 != "hold" {
			t.Fatalf("detached load clobbered newer snapshot: P2=%q, want hold", after.Actions.P2)
		}
	})
}

func TestCacheCancelAllWaitersDoesNotExtendExpiredTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := newControlledClock()
		cache := NewWithClock(time.Minute, clock.now)
		v1 := gradingSnapshot(t, "silence")
		v2 := gradingSnapshot(t, "hold")
		reader := &scriptedReader{snap: v1}
		ctx := context.Background()

		if got, err := cache.Effective(ctx, reader.read, "manager-b"); err != nil || got.Actions.P2 != "silence" {
			t.Fatalf("warm load = %+v, %v", got, err)
		}

		clock.advance(time.Minute)
		reader.setSnap(v2)
		reader.mu.Lock()
		reader.release = make(chan struct{})
		reader.callsStarted = make(chan int, 8)
		reader.mu.Unlock()

		cancelCtx, cancel := context.WithCancel(ctx)
		errCh := make(chan error, 1)
		go func() {
			_, err := cache.Effective(cancelCtx, reader.read, "manager-b")
			errCh <- err
		}()
		if call := <-reader.callsStarted; call != 2 {
			t.Fatalf("first expired reload call = %d, want 2", call)
		}
		cancel()
		if err := <-errCh; !errors.Is(err, context.Canceled) {
			close(reader.release)
			t.Fatalf("cancelled reload err = %v, want context.Canceled", err)
		}
		// Let runLoad observe cancellation while release remains open, then
		// unblock its reader and let the replacement load proceed.
		synctest.Wait()
		close(reader.release)

		got, err := cache.Effective(ctx, reader.read, "manager-b")
		if err != nil {
			t.Fatalf("healthy reload after cancelled reload = %v", err)
		}
		if got.Actions.P2 != "hold" {
			t.Fatalf("cancelled reload extended expired TTL: P2=%q, want hold", got.Actions.P2)
		}
		if calls := reader.callCount(); calls != 3 {
			t.Fatalf("read calls = %d, want 3 (warm, cancelled, healthy reload)", calls)
		}
	})
}

func TestCacheInvalidateConcurrentReadersNeverReturnZeroConfig(t *testing.T) {
	cache := New(time.Minute)
	vHold := gradingSnapshot(t, "hold")
	vPush := gradingSnapshot(t, "push")
	reader := &scriptedReader{snap: vHold}
	ctx := context.Background()

	const readers = 12
	const invalidations = 300
	done := make(chan struct{})
	errCh := make(chan error, readers)
	var wg sync.WaitGroup
	for range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				got, err := cache.Effective(ctx, reader.read, "manager-b")
				if err != nil {
					select {
					case errCh <- err:
					default:
					}
					return
				}
				if !got.Enabled || got.Actions.P1 != "push" || (got.Actions.P2 != "hold" && got.Actions.P2 != "push") {
					select {
					case errCh <- errors.New("returned zero or corrupt effective config with nil error"):
					default:
					}
					return
				}
				select {
				case <-done:
					return
				default:
				}
			}
		}()
	}

	for i := range invalidations {
		snap := vHold
		if i%2 == 1 {
			snap = vPush
		}
		reader.setSnap(snap)
		cache.Invalidate()
	}
	close(done)
	wg.Wait()
	select {
	case err := <-errCh:
		t.Fatal(err)
	default:
	}
}
