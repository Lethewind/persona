package convworkapply_test

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convwork/convworkapply"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func makeScaleFacts(now time.Time) []fact {
	oldDone := now.Add(-30 * 24 * time.Hour)
	recentDone := now.Add(-2 * time.Hour)
	origins := []string{"lead_a", "lead_b", "lead_c"}
	facts := make([]fact, 0, 5244)
	for i := range 5103 {
		d := oldDone
		facts = append(facts, fact{origin: origins[i%len(origins)], doneAt: &d})
	}
	for i := range 141 {
		f := fact{origin: origins[i%len(origins)]}
		if i < 20 {
			d := recentDone
			f.doneAt = &d
		}
		facts = append(facts, f)
	}
	return facts
}

func sourceOfFacts(facts []fact) convworkapply.TodoSource {
	ids := make([]string, len(facts))
	for i := range facts {
		ids[i] = fmt.Sprintf("t%d", i)
	}
	return func(yield convworkapply.TodoYield) {
		for i, f := range facts {
			yield(ids[i], f.origin, f.doneAt, f.startError, f.waitState, f.doneBy, f.cancelledAt, f.phase, f.supervision)
		}
	}
}

func TestDecorateConversationWorkCacheHitAndInvalidation(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	var cache convworkapply.Cache
	var gen atomic.Uint64
	gen.Store(1)

	var mu sync.RWMutex
	facts := []fact{{origin: "conv"}, {origin: "conv"}}
	var scans atomic.Int64
	withSource := func(fn func(uint64, convworkapply.TodoSource)) {
		scans.Add(1)
		mu.RLock()
		defer mu.RUnlock()
		fn(gen.Load(), sourceOfFacts(facts))
	}

	rows := []proto.Session{{SessionID: "conv"}}
	cache.DecorateCached(rows, now, gen.Load(), withSource, nil)
	if rows[0].Work == nil || rows[0].Work.Running != 2 {
		t.Fatalf("first decorate = %+v, want running 2", rows[0].Work)
	}
	if scans.Load() != 1 {
		t.Fatalf("scans = %d, want 1", scans.Load())
	}

	// Repeated decoration at the same generation hits the cache without calling withSource.
	for range 10 {
		rows = []proto.Session{{SessionID: "conv"}}
		cache.DecorateCached(rows, now.Add(time.Minute), gen.Load(), withSource, nil)
		if rows[0].Work == nil || rows[0].Work.Running != 2 {
			t.Fatalf("cached decorate = %+v, want running 2", rows[0].Work)
		}
	}
	if scans.Load() != 1 {
		t.Fatalf("scans after cache hits = %d, want 1", scans.Load())
	}

	// Closing a todo and bumping gen makes the change immediately visible.
	doneAt := now.Add(2 * time.Minute)
	mu.Lock()
	facts[0].doneAt = &doneAt
	gen.Add(1)
	mu.Unlock()
	rows = []proto.Session{{SessionID: "conv"}}
	cache.DecorateCached(rows, doneAt, gen.Load(), withSource, nil)
	if rows[0].Work == nil || rows[0].Work.Running != 1 || rows[0].Work.DoneRecent != 1 {
		t.Fatalf("after close = %+v, want running 1 done_recent 1", rows[0].Work)
	}
	if scans.Load() != 2 {
		t.Fatalf("scans after close = %d, want 2", scans.Load())
	}

	// Cancelling the remaining todo immediately drops it from Work.
	cancelAt := doneAt.Add(time.Minute)
	mu.Lock()
	facts[1].cancelledAt = &cancelAt
	facts[0].doneBy = "cancelled"
	gen.Add(1)
	mu.Unlock()
	rows = []proto.Session{{SessionID: "conv"}}
	cache.DecorateCached(rows, cancelAt, gen.Load(), withSource, nil)
	if rows[0].Work != nil {
		t.Fatalf("after cancel = %+v, want nil Work", rows[0].Work)
	}
	if scans.Load() != 3 {
		t.Fatalf("scans after cancel = %d, want 3", scans.Load())
	}

	// Zero generation bypasses the cache so direct test fixtures stay immediately visible.
	rows = []proto.Session{{SessionID: "conv"}}
	cache.DecorateAt(rows, cancelAt, 0, sourceOfFacts([]fact{{origin: "conv"}}), nil)
	if rows[0].Work == nil || rows[0].Work.Running != 1 {
		t.Fatalf("zero gen = %+v, want running 1", rows[0].Work)
	}
}

func TestDecorateConversationWorkRecentWindowExpiry(t *testing.T) {
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	done1 := base.Add(-23 * time.Hour)
	done2 := base.Add(-22 * time.Hour)
	facts := []fact{
		{origin: "conv", doneAt: &done1},
		{origin: "conv", doneAt: &done2},
	}
	var cache convworkapply.Cache
	var scans atomic.Int64
	withSource := func(fn func(uint64, convworkapply.TodoSource)) {
		scans.Add(1)
		fn(7, sourceOfFacts(facts))
	}

	// Initial build at base: both todos are inside 24h recent window.
	rows := []proto.Session{{SessionID: "conv"}}
	cache.DecorateCached(rows, base, 7, withSource, nil)
	if rows[0].Work == nil || rows[0].Work.DoneRecent != 2 {
		t.Fatalf("at base = %+v, want done_recent 2", rows[0].Work)
	}

	// Exactly at done1 + 24h: still recent (inclusive boundary), cache hit without rescanning.
	rows = []proto.Session{{SessionID: "conv"}}
	cache.DecorateCached(rows, done1.Add(24*time.Hour), 7, withSource, nil)
	if rows[0].Work == nil || rows[0].Work.DoneRecent != 2 || scans.Load() != 1 {
		t.Fatalf("at boundary = %+v scans=%d, want done_recent 2 scans=1", rows[0].Work, scans.Load())
	}

	// 1ns past done1 + 24h: automatically recomputes even with unchanged gen; done2 remains recent.
	rows = []proto.Session{{SessionID: "conv"}}
	cache.DecorateCached(rows, done1.Add(24*time.Hour+time.Nanosecond), 7, withSource, nil)
	if rows[0].Work == nil || rows[0].Work.DoneRecent != 1 || scans.Load() != 2 {
		t.Fatalf("after first expiry = %+v scans=%d, want done_recent 1 scans=2", rows[0].Work, scans.Load())
	}

	// 1ns past done2 + 24h: recomputes again and drops the second todo.
	rows = []proto.Session{{SessionID: "conv"}}
	cache.DecorateCached(rows, done2.Add(24*time.Hour+time.Nanosecond), 7, withSource, nil)
	if rows[0].Work != nil || scans.Load() != 3 {
		t.Fatalf("after second expiry = %+v scans=%d, want nil scans=3", rows[0].Work, scans.Load())
	}

	// Backwards clock recomputes safely rather than serving a future expired snapshot.
	rows = []proto.Session{{SessionID: "conv"}}
	cache.DecorateCached(rows, base, 7, withSource, nil)
	if rows[0].Work == nil || rows[0].Work.DoneRecent != 2 || scans.Load() != 4 {
		t.Fatalf("backwards clock = %+v scans=%d, want done_recent 2 scans=4", rows[0].Work, scans.Load())
	}
}

func TestTodoWorkCacheHitAndInvalidation(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	var cache convworkapply.Cache
	var scans atomic.Int64
	facts := []fact{
		{origin: "c1"},
		{origin: "c2", phase: assistantwire.TaskPhaseWaiting, waitState: &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitUser}},
	}
	withSource := func(gen uint64) func(func(uint64, convworkapply.TodoSource)) {
		return func(fn func(uint64, convworkapply.TodoSource)) {
			scans.Add(1)
			fn(gen, sourceOfFacts(facts))
		}
	}

	got := cache.TodoWorkCached(now, 3, withSource(3))
	if got["c1"].Running != 1 || got["c2"].NeedsYou != 1 || scans.Load() != 1 {
		t.Fatalf("first TodoWorkCached = %+v scans=%d", got, scans.Load())
	}
	got2 := cache.TodoWorkCached(now.Add(time.Second), 3, withSource(3))
	if got2["c1"].Running != 1 || got2["c2"].NeedsYou != 1 || scans.Load() != 1 {
		t.Fatalf("cached TodoWorkCached = %+v scans=%d", got2, scans.Load())
	}
}

func TestDecorateConversationWorkConcurrentRace(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	var cache convworkapply.Cache
	var mu sync.RWMutex
	var gen atomic.Uint64
	gen.Store(1)
	facts := []fact{{origin: "conv"}}
	withSource := func(fn func(uint64, convworkapply.TodoSource)) {
		mu.RLock()
		defer mu.RUnlock()
		fn(gen.Load(), sourceOfFacts(facts))
	}

	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 200 {
				rows := []proto.Session{{SessionID: "conv"}}
				cache.DecorateCached(rows, now.Add(time.Duration(i)*time.Second), gen.Load(), withSource, nil)
				_ = cache.TodoWorkCached(now.Add(time.Duration(i)*time.Second), gen.Load(), withSource)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 50 {
			mu.Lock()
			if i%2 == 0 {
				facts = append(facts, fact{origin: "conv"})
			} else if len(facts) > 1 {
				facts = facts[:len(facts)-1]
			}
			gen.Add(1)
			mu.Unlock()
		}
	}()
	wg.Wait()
}

func BenchmarkDecorateConversationWork(b *testing.B) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	facts := makeScaleFacts(now)
	src := sourceOfFacts(facts)
	origins := []string{"lead_a", "lead_b", "lead_c"}
	base := make([]proto.Session, 30)
	for i := range base {
		sid := fmt.Sprintf("sess_%02d", i)
		if i < len(origins) {
			sid = origins[i]
		}
		base[i] = proto.Session{MachineID: "mac", SessionID: sid}
	}
	rows := make([]proto.Session, len(base))

	b.Run("UncachedStreaming", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			copy(rows, base)
			convworkapply.DecorateAt(rows, now, src, nil)
		}
	})

	b.Run("CachedHit", func(b *testing.B) {
		var cache convworkapply.Cache
		withSource := func(fn func(uint64, convworkapply.TodoSource)) { fn(1, src) }
		copy(rows, base)
		cache.DecorateCached(rows, now, 1, withSource, nil)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			copy(rows, base)
			cache.DecorateCached(rows, now, 1, withSource, nil)
		}
	})
}
