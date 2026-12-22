package app

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/hub/push/rules"
)

func TestSwitchLoadAndAbsentRowDefault(t *testing.T) {
	clock := newControlledClock()
	var reads atomic.Int32
	sw := NewSwitch(time.Minute, clock.now, nil, nil, func() (bool, bool, bool) {
		reads.Add(1)
		return true, false, true // absent hub.ln_mode row
	}, nil)
	sw.Load()
	if enabled, explicit := sw.State(); !enabled || explicit {
		t.Fatalf("absent row state = (%v, %v), want (true, false)", enabled, explicit)
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("reads = %d, want one startup read", got)
	}

	explicitOff := NewSwitch(time.Minute, clock.now, nil, nil, func() (bool, bool, bool) {
		return false, true, true
	}, nil)
	explicitOff.Load()
	if enabled, explicit := explicitOff.State(); enabled || !explicit {
		t.Fatalf("explicit false state = (%v, %v), want (false, true)", enabled, explicit)
	}

	failedStartup := NewSwitch(time.Minute, clock.now, nil, func() bool { return false }, func() (bool, bool, bool) {
		return false, false, false
	}, nil)
	failedStartup.Load()
	if enabled, explicit := failedStartup.State(); !enabled || explicit {
		t.Fatalf("failed startup state = (%v, %v), want default (true, false)", enabled, explicit)
	}
}

func TestSwitchRefreshFailureKeepsLastKnownAndExtendsTTL(t *testing.T) {
	clock := newControlledClock()
	var reads atomic.Int32
	failing := atomic.Bool{}
	recovered := atomic.Bool{}
	sw := NewSwitch(time.Minute, clock.now, nil, nil, func() (bool, bool, bool) {
		reads.Add(1)
		if failing.Load() {
			return false, false, false
		}
		return recovered.Load(), true, true
	}, nil)
	sw.Load() // explicit false at t0

	clock.advance(time.Minute)
	failing.Store(true)
	sw.Refresh()
	if enabled, explicit := sw.State(); enabled || !explicit {
		t.Fatalf("state after failed refresh = (%v, %v), want last known (false, true)", enabled, explicit)
	}
	sw.mu.Lock()
	cachedAt := sw.cachedAt
	sw.mu.Unlock()
	if !cachedAt.Equal(clock.now()) {
		t.Fatalf("cachedAt = %v, want failure-extended %v", cachedAt, clock.now())
	}

	clock.advance(30 * time.Second)
	sw.State() // still fresh after the failed refresh extended the TTL
	if got := reads.Load(); got != 2 {
		t.Fatalf("reads before extended TTL expiry = %d, want 2", got)
	}

	failing.Store(false)
	recovered.Store(true)
	sw.Refresh()
	if enabled, _ := sw.State(); !enabled {
		t.Fatal("successful refresh did not adopt the recovered value")
	}
}

func TestSwitchStateStartsSingleBackgroundRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clock := newControlledClock()
		started := make(chan struct{})
		release := make(chan struct{})
		var calls atomic.Int32
		sw := NewSwitch(time.Minute, clock.now, nil, nil, func() (bool, bool, bool) {
			if calls.Add(1) == 2 {
				close(started)
				<-release
				return true, true, true
			}
			return false, true, true
		}, nil)
		sw.Load()
		clock.advance(time.Minute)

		if enabled, _ := sw.State(); enabled {
			t.Fatal("stale State did not serve the last known false value")
		}
		<-started
		for range 8 {
			if enabled, _ := sw.State(); enabled {
				t.Fatal("State while refreshing did not serve the last known false value")
			}
		}
		if got := calls.Load(); got != 2 {
			t.Fatalf("reads while a refresh is in flight = %d, want 2", got)
		}

		close(release)
		synctest.Wait()
		if enabled, _ := sw.State(); !enabled {
			t.Fatal("background refresh did not publish its new value")
		}
		if got := calls.Load(); got != 2 {
			t.Fatalf("reads after refresh = %d, want no duplicate", got)
		}
	})
}

func TestSwitchStaleRefreshDoesNotUndoSuccessfulSet(t *testing.T) {
	clock := newControlledClock()
	started := make(chan struct{})
	release := make(chan struct{})
	var blockRead atomic.Bool
	blockRead.Store(true)
	sw := NewSwitch(time.Minute, clock.now, nil, nil, func() (bool, bool, bool) {
		if blockRead.Load() {
			close(started)
			<-release
			return false, true, true // what the slow read saw before the write
		}
		return true, true, true
	}, func(context.Context, bool) error { return nil })

	done := make(chan struct{})
	go func() {
		sw.Refresh()
		close(done)
	}()
	<-started

	if err := sw.Set(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	close(release)
	<-done

	if enabled, explicit := sw.State(); !enabled || !explicit {
		t.Fatalf("state after stale refresh = (%v, %v), want (true, true)", enabled, explicit)
	}
	sw.mu.Lock()
	version := sw.version
	refreshing := sw.refreshing
	sw.mu.Unlock()
	if version != 1 {
		t.Fatalf("version = %d, want one successful write", version)
	}
	if refreshing {
		t.Fatal("refresh left the in-flight flag set")
	}
}

func TestSwitchSetSerializesWritesAndAdvancesVersion(t *testing.T) {
	clock := newControlledClock()
	cache := New(time.Minute)
	var active atomic.Int32
	var overlaps atomic.Bool
	var calls atomic.Int32
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var writtenMu sync.Mutex
	var written []bool

	sw := NewSwitch(time.Minute, clock.now, cache, nil, nil, func(_ context.Context, enabled bool) error {
		if active.Add(1) != 1 {
			overlaps.Store(true)
		}
		defer active.Add(-1)
		n := calls.Add(1)
		if n == 1 {
			close(firstStarted)
			<-releaseFirst
		}
		writtenMu.Lock()
		written = append(written, enabled)
		writtenMu.Unlock()
		return nil
	})

	const writers = 32
	start := make(chan struct{})
	var wg sync.WaitGroup
	errCh := make(chan error, writers)
	for i := range writers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			if err := sw.Set(context.Background(), i%2 == 0); err != nil {
				errCh <- err
			}
		}(i)
	}
	close(start)
	<-firstStarted
	close(releaseFirst)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	if overlaps.Load() {
		t.Fatal("Switch.Set ran two persistence writes concurrently")
	}

	writtenMu.Lock()
	last := written[len(written)-1]
	writtenMu.Unlock()
	enabled, explicit := sw.State()
	if enabled != last || !explicit {
		t.Fatalf("final state = (%v, %v), want last write (%v, true)", enabled, explicit, last)
	}
	sw.mu.Lock()
	version := sw.version
	sw.mu.Unlock()
	if version != writers {
		t.Fatalf("version = %d, want %d successful writes", version, writers)
	}
	cache.mu.Lock()
	gen := cache.gen
	cache.mu.Unlock()
	if gen != writers {
		t.Fatalf("cache generation = %d, want one invalidation per write (%d)", gen, writers)
	}
}

func TestSwitchFailedSetDoesNotPolluteStateOrGeneration(t *testing.T) {
	clock := newControlledClock()
	cache := New(time.Minute)
	sw := NewSwitch(time.Minute, clock.now, cache, nil, nil, func(context.Context, bool) error {
		return errors.New("write unavailable")
	})
	sw.Override(false, true)
	sw.mu.Lock()
	beforeVersion := sw.version
	beforeCachedAt := sw.cachedAt
	sw.mu.Unlock()
	cache.mu.Lock()
	beforeGen := cache.gen
	cache.mu.Unlock()

	if err := sw.Set(context.Background(), true); err == nil {
		t.Fatal("failed Set returned nil error")
	}
	if enabled, explicit := sw.State(); enabled || !explicit {
		t.Fatalf("state after failed Set = (%v, %v), want (false, true)", enabled, explicit)
	}
	sw.mu.Lock()
	afterVersion := sw.version
	afterCachedAt := sw.cachedAt
	sw.mu.Unlock()
	if afterVersion != beforeVersion || !afterCachedAt.Equal(beforeCachedAt) {
		t.Fatalf("failed Set changed generation/timestamp: %d->%d %v->%v", beforeVersion, afterVersion, beforeCachedAt, afterCachedAt)
	}
	cache.mu.Lock()
	afterGen := cache.gen
	cache.mu.Unlock()
	if afterGen != beforeGen {
		t.Fatalf("failed Set invalidated cache: gen %d->%d", beforeGen, afterGen)
	}
}

func TestSwitchSuccessfulSetSynchronouslyInvalidatesCache(t *testing.T) {
	clock := newControlledClock()
	cache := NewWithClock(time.Minute, clock.now)
	if _, err := cache.Load(context.Background(), func(context.Context) (rules.Snapshot, error) {
		return rules.Snapshot{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	cache.mu.Lock()
	if cache.snapshot == nil {
		cache.mu.Unlock()
		t.Fatal("test cache was not warmed")
	}
	cache.mu.Unlock()

	sw := NewSwitch(time.Minute, clock.now, cache, nil, nil, func(context.Context, bool) error { return nil })
	if err := sw.Set(context.Background(), false); err != nil {
		t.Fatal(err)
	}

	cache.mu.Lock()
	snapshot := cache.snapshot
	gen := cache.gen
	cache.mu.Unlock()
	if snapshot != nil || gen != 1 {
		t.Fatalf("cache after Set: snapshot=%v gen=%d, want nil and 1", snapshot, gen)
	}
}
