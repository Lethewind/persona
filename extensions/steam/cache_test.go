package main

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/cache"
)

func waitForCache(t *testing.T, ready func() bool) {
	t.Helper()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for !ready() {
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatal("cache operation did not complete")
		}
	}
}

func receiveCache[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case result := <-ch:
		return result
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for a cache operation")
		var zero T
		return zero
	}
}

func TestCacheSlotReturnsPersistedStaleDataDuringRefresh(t *testing.T) {
	dir := t.TempDir()
	now, advance := syntheticClock()
	initial := "persisted"
	env := cacheEnv{disk: newCacheDisk(dir, config{}.cacheLimit()), now: now}
	newSlot[string](env, "profile.json").Read(t.Context(), "account", profileTTL, true, func(context.Context) (*string, problem) {
		return &initial, ""
	})

	var work cacheWork
	events := make(chan string, 4)
	work.init(t.Context(), func(id string) error { events <- id; return nil })
	t.Cleanup(work.Close)
	env.disk, env.work = newCacheDisk(dir, config{}.cacheLimit()), &work
	slot := newSlot[string](env, "profile.json")
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	updated := "updated"
	fetch := func(ctx context.Context) (*string, problem) {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
			return &updated, ""
		case <-ctx.Done():
			return nil, problemCanceled
		}
	}
	if got := slot.Read(t.Context(), "account", profileTTL, false, fetch); got.Stale || got.Data == nil || *got.Data != initial || calls.Load() != 0 {
		t.Fatalf("fresh restart hit fetched upstream: %+v", got)
	}
	advance(2 * 24 * time.Hour)
	readCtx, cancelRead := context.WithCancel(t.Context())
	defer cancelRead()
	var readers sync.WaitGroup
	for range 12 {
		readers.Go(func() {
			if got := slot.Read(readCtx, "account", profileTTL, false, fetch); !got.Stale || got.Data == nil || *got.Data != initial {
				t.Errorf("wanted the persisted stale reading, got %+v", got)
			}
		})
	}
	readersDone := make(chan struct{})
	go func() { readers.Wait(); close(readersDone) }()
	receiveCache(t, started)
	receiveCache(t, readersDone)
	cancelRead()
	if calls.Load() != 1 {
		t.Fatalf("stale readers started %d refreshes", calls.Load())
	}
	close(release)
	for _, want := range []string{extensionID, summaryID} {
		if got := receiveCache(t, events); got != want {
			t.Fatalf("invalidated %q, want %q", got, want)
		}
	}

	restarted := newSlot[string](cacheEnv{disk: newCacheDisk(dir, config{}.cacheLimit()), now: now}, "profile.json")
	if got := restarted.Read(t.Context(), "account", profileTTL, false, fetch); got.Stale || got.Data == nil || *got.Data != updated || calls.Load() != 1 {
		t.Fatalf("async refresh was not committed before invalidation: %+v", got)
	}
}

func TestCacheSlotBackoffManualRefreshAndUnchangedData(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now, advance := syntheticClock()
		var work cacheWork
		var notices []string
		work.init(t.Context(), func(id string) error { notices = append(notices, id); return nil })
		defer work.Close()
		s := newSlot[string](cacheEnv{now: now, work: &work}, "")
		current := "initial"
		var calls int
		var failure problem
		fetch := func(context.Context) (*string, problem) {
			calls++
			if failure != "" {
				return nil, failure
			}
			value := current
			return &value, ""
		}
		s.Read(t.Context(), "a", profileTTL, true, fetch)
		advance(profileTTL)
		failure = problemRateLimited
		if got := s.Read(t.Context(), "a", profileTTL, false, fetch); !got.Stale || got.Issue != "" {
			t.Fatalf("first stale read: %+v", got)
		}
		synctest.Wait()
		for range 4 {
			if got := s.Read(t.Context(), "a", profileTTL, false, fetch); got.Issue != failure || got.Data == nil || !got.Stale {
				t.Fatalf("backoff reading: %+v", got)
			}
		}
		synctest.Wait()
		if calls != 2 {
			t.Fatalf("backoff allowed %d calls", calls)
		}
		advance(retryDelay)
		failure = ""
		s.Read(t.Context(), "a", profileTTL, false, fetch)
		synctest.Wait()
		time.Sleep(cache.Debounce)
		synctest.Wait()
		if calls != 3 || len(notices) != 2 {
			t.Fatalf("an unchanged value recovering from an error must invalidate once, calls=%d events=%v", calls, notices)
		}

		advance(profileTTL)
		if got := s.Read(t.Context(), "a", profileTTL, false, fetch); !got.Stale || got.Issue != "" {
			t.Fatalf("non-view read should still get the stale snapshot: %+v", got)
		}
		synctest.Wait()
		time.Sleep(cache.Debounce)
		synctest.Wait()
		if calls != 4 || len(notices) != 2 {
			t.Fatalf("an equal refresh without a stale view should only renew the cache, calls=%d events=%v", calls, notices)
		}
		for range 4 {
			if got := s.Read(t.Context(), "a", profileTTL, false, fetch); got.Stale || got.Issue != "" || !got.At.Equal(now()) {
				t.Fatalf("fresh reading after background refresh: %+v", got)
			}
		}
		synctest.Wait()
		time.Sleep(cache.Debounce)
		synctest.Wait()
		if calls != 4 || len(notices) != 2 {
			t.Fatalf("fresh reads must not start more refreshes or invalidations, calls=%d events=%v", calls, notices)
		}

		failure = problemNetwork
		s.Read(t.Context(), "a", profileTTL, true, fetch)
		failure = ""
		updated := "forced"
		current = updated
		if got := s.Read(t.Context(), "a", profileTTL, true, fetch); got.Data == nil || *got.Data != updated || got.Stale || calls != 6 {
			t.Fatalf("explicit refresh did not fetch synchronously through backoff: %+v, calls=%d", got, calls)
		}
	})
}

func TestCacheSlotRevalidatesIncompatibleSnapshotAndJoinsShutdown(t *testing.T) {
	now, _ := syntheticClock()
	var work cacheWork
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	work.init(parent, nil)
	t.Cleanup(work.Close)
	slot := newSlot[string](cacheEnv{now: now, work: &work}, "")
	slot.IsFresh = func(s *string) bool { return *s != "old schema" }
	initial := "old schema"
	slot.Read(t.Context(), "a", profileTTL, true, func(context.Context) (*string, problem) {
		return &initial, ""
	})
	started, canceled := make(chan struct{}), make(chan struct{})
	got := slot.Read(t.Context(), "a", profileTTL, false, func(ctx context.Context) (*string, problem) {
		close(started)
		<-ctx.Done()
		close(canceled)
		return nil, problemCanceled
	})
	if got.Data == nil || !got.Stale {
		t.Fatalf("an incompatible record should remain visible while revalidating: %+v", got)
	}
	receiveCache(t, started)
	cancel()
	work.Close()
	receiveCache(t, canceled)
	ctx, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	refreshed := slot.Read(ctx, "a", profileTTL, true, func(context.Context) (*string, problem) {
		return new("fresh"), ""
	})
	if refreshed.Issue != "" || refreshed.Data == nil || *refreshed.Data != "fresh" {
		t.Fatalf("shutdown left a refresh running: %+v", refreshed)
	}
}

func TestCacheInvalidationCoalescesBothContributionsAndClear(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var work cacheWork
		events := make(chan string, 16)
		work.init(t.Context(), func(id string) error { events <- id; return nil })
		defer work.Close()
		for range 10 {
			work.invalidate(invalidatePage)
			work.invalidate(invalidatePage | invalidateSummary)
		}
		time.Sleep(cache.Debounce - time.Millisecond)
		if len(events) != 0 {
			t.Fatal("invalidated before the debounce window elapsed")
		}
		time.Sleep(time.Millisecond)
		if page, summary := receiveCache(t, events), receiveCache(t, events); page != extensionID || summary != summaryID || len(events) != 0 {
			t.Fatalf("expected both contributions once, got %q and %q", page, summary)
		}
		work.invalidate(invalidatePage)
		work.invalidate(invalidateAll)
		time.Sleep(cache.Debounce)
		if got := receiveCache(t, events); got != "" || len(events) != 0 {
			t.Fatalf("clear should collapse to a single global invalidate, got %q", got)
		}
	})
}
