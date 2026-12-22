package cache

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func testEnv() Env[string] {
	return Env[string]{
		Now: time.Now, MaxStaleAge: time.Hour, RetryDelay: time.Minute, RefreshTimeout: time.Second,
		Temporary:   func(issue string) bool { return issue == "retry" },
		Interrupted: func(err error) string { return err.Error() },
		Empty:       "empty", Canceled: "canceled", DiscardAll: "hidden",
	}
}

func TestKeyedMissCoalescesAndPinsActiveEntry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entries := NewKeyed[int](testEnv(), "items", 1)
		var calls atomic.Int32
		release := make(chan struct{})
		fetch := func(context.Context) (*int, string) {
			calls.Add(1)
			<-release
			return new(7), ""
		}
		var readers sync.WaitGroup
		for range 8 {
			readers.Go(func() {
				got := entries.Read(t.Context(), "a", time.Minute, false, fetch)
				if got.Issue != "" || got.Data == nil || *got.Data != 7 {
					t.Errorf("read: %+v", got)
				}
			})
		}
		synctest.Wait()
		entries.Read(t.Context(), "b", time.Minute, false, func(context.Context) (*int, string) { return new(8), "" })
		close(release)
		readers.Wait()
		if value := entries.Peek("a", time.Minute); calls.Load() != 1 || value == nil || *value != 7 || entries.Peek("b", time.Minute) != nil {
			t.Fatalf("active entry evicted or refetched: %d calls, %v", calls.Load(), value)
		}
	})
}

func TestDiskRestartAndClearDuringFetch(t *testing.T) {
	root := filepath.Join(t.TempDir(), "cache")
	kinds := map[string]Kind{"item.json": {Files: 1, Size: 1024}}
	env := testEnv()
	env.Disk = NewDisk(root, 1024, kinds)
	slot := NewSlot[int](env, "item.json")
	slot.Read(t.Context(), "scope", time.Minute, true, func(context.Context) (*int, string) { return new(1), "" })
	env.Disk = NewDisk(root, 1024, kinds)
	slot = NewSlot[int](env, "item.json")
	if got := slot.Peek("scope", time.Minute); got == nil || *got != 1 {
		t.Fatal("restart lost snapshot")
	}
	got := slot.Read(t.Context(), "scope", time.Minute, true, func(context.Context) (*int, string) {
		if err := env.Disk.Clear(); err != nil {
			t.Fatal(err)
		}
		return new(2), ""
	})
	if got.Data == nil || *got.Data != 2 || slot.Peek("scope", time.Minute) != nil || env.Disk.Size() != 0 || NewDisk(root, 1024, kinds).Size() != 0 {
		t.Fatalf("in-flight response should be returned but not persisted: %+v", got)
	}
}

func TestTemporaryFailureAndCrossScopeDiscard(t *testing.T) {
	slot := NewSlot[int](testEnv(), "")
	slot.Read(t.Context(), "old", time.Minute, true, func(context.Context) (*int, string) { return new(42), "" })
	got := slot.Read(t.Context(), "old", time.Minute, true, func(context.Context) (*int, string) { return nil, "retry" })
	if !got.Stale || got.Issue != "retry" || got.Data == nil || *got.Data != 42 {
		t.Fatalf("stale fallback: %+v", got)
	}
	slot.Read(t.Context(), "new", time.Minute, true, func(context.Context) (*int, string) { return nil, "hidden" })
	if slot.Peek("old", time.Minute) != nil {
		t.Fatal("cross-scope invalidation left old data visible")
	}
}

func TestRunBatchesStopsQueuedWorkInInputOrder(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	got := RunBatches(ctx, []int{1, 2, 3, 4, 5}, 2, 1, time.Minute, func(err error) error { return err }, func(batchCtx context.Context, items []int) ([]int, error) {
		if _, ok := batchCtx.Deadline(); !ok {
			t.Error("missing batch deadline")
		}
		cancel()
		return items, nil
	})
	if len(got) != 3 || !slices.Equal(got[0].Value, []int{1, 2}) || got[0].Issue != nil || !errors.Is(got[1].Issue, context.Canceled) || !errors.Is(got[2].Issue, context.Canceled) {
		t.Fatalf("batch results: %+v", got)
	}
}
