package fleetinventory_test

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
)

func TestTodoIndexCacheOriginsAndReviewers(t *testing.T) {
	var cache fleetinventory.TodoIndexCache
	var todoGen atomic.Uint64
	todoGen.Store(1)

	var mu sync.RWMutex
	origins := map[string]string{"t1": "conv_a"}
	todoRevs := [][2]string{{"mac", "rev_todo_1"}}
	var builds atomic.Int64

	build := func() fleetinventory.TodoIndexSnapshot {
		builds.Add(1)
		var b fleetinventory.TodoIndexBuilder
		for id, o := range origins {
			b.AddTodo(id, o, true)
		}
		for _, r := range todoRevs {
			b.AddAgent("t1", r[0], r[1], true, false, false)
		}
		return b.Build()
	}
	withLock := func(fn func(uint64, func() fleetinventory.TodoIndexSnapshot)) {
		mu.RLock()
		defer mu.RUnlock()
		fn(todoGen.Load(), build)
	}

	snap := cache.Snapshot(todoGen.Load(), withLock)
	if snap.Origins()["t1"] != "conv_a" || builds.Load() != 1 {
		t.Fatalf("first snapshot = %+v builds=%d", snap.Origins(), builds.Load())
	}
	// Cache hit avoids rebuilding.
	snap2 := cache.Snapshot(todoGen.Load(), withLock)
	if snap2.Origins()["t1"] != "conv_a" || builds.Load() != 1 {
		t.Fatalf("cached snapshot = %+v builds=%d", snap2.Origins(), builds.Load())
	}

	// Reviewers union with session reviews and per-machine index.
	sessionRevs := map[[2]string]bool{{"mac", "rev_sess_1"}: true, {"box", "rev_box_1"}: true}
	revs := cache.Reviewers(todoGen.Load(), 2, sessionRevs, withLock)
	if !revs[[2]string{"mac", "rev_todo_1"}] || !revs[[2]string{"mac", "rev_sess_1"}] || !revs[[2]string{"box", "rev_box_1"}] {
		t.Fatalf("reviewers = %+v", revs)
	}
	if builds.Load() != 1 {
		t.Fatalf("expected todo snapshot reuse, builds=%d", builds.Load())
	}
	macHidden := cache.ReviewersForMachine(todoGen.Load(), 2, "mac", sessionRevs, withLock)
	if !macHidden["rev_todo_1"] || !macHidden["rev_sess_1"] || macHidden["rev_box_1"] {
		t.Fatalf("macHidden = %+v", macHidden)
	}

	// Updating session review revision invalidates merged reviewers without rescanning todos.
	nextSessionRevs := map[[2]string]bool{{"mac", "rev_sess_2"}: true}
	revs2 := cache.Reviewers(todoGen.Load(), 3, nextSessionRevs, withLock)
	if !revs2[[2]string{"mac", "rev_todo_1"}] || !revs2[[2]string{"mac", "rev_sess_2"}] || revs2[[2]string{"mac", "rev_sess_1"}] {
		t.Fatalf("after session review update = %+v", revs2)
	}
	if builds.Load() != 1 {
		t.Fatalf("session review change should not rebuild todo snapshot, builds=%d", builds.Load())
	}

	// Todo mutation bumps todoGen and invalidates both origins and reviewers immediately.
	mu.Lock()
	origins["t2"] = "conv_b"
	todoRevs = append(todoRevs, [2]string{"mac", "rev_todo_2"})
	todoGen.Add(1)
	mu.Unlock()
	if got := cache.Snapshot(todoGen.Load(), withLock).Origins(); got["t2"] != "conv_b" || builds.Load() != 2 {
		t.Fatalf("after todo mutation origins=%+v builds=%d", got, builds.Load())
	}
	if got := cache.ReviewersForMachine(todoGen.Load(), 3, "mac", nextSessionRevs, withLock); !got["rev_todo_2"] || !got["rev_sess_2"] {
		t.Fatalf("after todo mutation mac reviewers=%+v", got)
	}

	// Zero generation bypasses cache.
	if got := cache.SnapshotLocked(0, build).Origins(); got["t2"] != "conv_b" || builds.Load() != 3 {
		t.Fatalf("zero gen bypass builds=%d, want 3", builds.Load())
	}
}

func TestExpandDirectionTreeIDs(t *testing.T) {
	edges := map[string][]string{
		"open_child":    {"closed_parent"},
		"closed_parent": {"closed_sibling"},
		"open_worker":   {"closed_leader"},
		"failed_start":  {"closed_cover"},
	}
	selected := fleetinventory.ExpandDirectionTreeIDs([]string{"open_child", "open_worker", "failed_start"}, func(id string, add func(string)) {
		for _, n := range edges[id] {
			add(n)
		}
	})
	for _, want := range []string{"open_child", "closed_parent", "closed_sibling", "open_worker", "closed_leader", "failed_start", "closed_cover"} {
		if !selected[want] {
			t.Fatalf("missing required closure todo %q in %+v", want, selected)
		}
	}
	if selected["historical_closed_0001"] {
		t.Fatalf("unexpected unrelated closed todo in %+v", selected)
	}
}

func TestTodoIndexCacheConcurrentRace(t *testing.T) {
	var cache fleetinventory.TodoIndexCache
	var mu sync.RWMutex
	var todoGen, revGen atomic.Uint64
	todoGen.Store(1)
	revGen.Store(2)
	origins := map[string]string{"t0": "conv"}
	reviewKeys := map[[2]string]bool{{"mac", "r0"}: true}

	build := func() fleetinventory.TodoIndexSnapshot {
		var b fleetinventory.TodoIndexBuilder
		for id, o := range origins {
			b.AddTodo(id, o, true)
		}
		b.AddAgent("t0", "mac", "rt0", true, false, false)
		return b.Build()
	}
	withLock := func(fn func(uint64, func() fleetinventory.TodoIndexSnapshot)) {
		mu.RLock()
		defer mu.RUnlock()
		fn(todoGen.Load(), build)
	}

	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				_ = cache.Snapshot(todoGen.Load(), withLock)
				mu.RLock()
				rg, rk := revGen.Load(), reviewKeys
				mu.RUnlock()
				_ = cache.Reviewers(todoGen.Load(), rg, rk, withLock)
				_ = cache.ReviewersForMachine(todoGen.Load(), rg, "mac", rk, withLock)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 50 {
			mu.Lock()
			origins[fmt.Sprintf("t%d", i%5)] = fmt.Sprintf("conv_%d", i)
			todoGen.Add(1)
			reviewKeys = map[[2]string]bool{{"mac", fmt.Sprintf("r%d", i)}: true}
			revGen.Add(1)
			mu.Unlock()
		}
	}()
	wg.Wait()
}

func BenchmarkTodoOriginsAndReviewers(b *testing.B) {
	type benchTodo struct {
		id, origin, revSess string
		open                bool
	}
	todos := make([]benchTodo, 0, 5244)
	leads := []string{"lead_a", "lead_b", "lead_c"}
	for i := range 5103 {
		rev := ""
		if i < 20 {
			rev = fmt.Sprintf("rev_%02d", i)
		}
		todos = append(todos, benchTodo{id: fmt.Sprintf("old_%04d", i), origin: leads[i%len(leads)], revSess: rev})
	}
	for i := range 141 {
		todos = append(todos, benchTodo{id: fmt.Sprintf("cur_%03d", i), origin: leads[i%len(leads)], open: i >= 20})
	}
	build := func() fleetinventory.TodoIndexSnapshot {
		var bld fleetinventory.TodoIndexBuilder
		for _, t := range todos {
			bld.AddTodo(t.id, t.origin, t.open)
			if t.revSess != "" {
				bld.AddAgent(t.id, "mac", t.revSess, true, false, !t.open)
			}
		}
		return bld.Build()
	}
	withLock := func(fn func(uint64, func() fleetinventory.TodoIndexSnapshot)) { fn(1, build) }
	sessRevs := map[[2]string]bool{{"mac", "sess_rev_1"}: true}

	b.Run("UncachedBuild", func(b *testing.B) {
		var cache fleetinventory.TodoIndexCache
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			_ = cache.SnapshotLocked(0, build).Origins()
			_ = cache.ReviewersLocked(0, 0, sessRevs, build)
		}
	})

	b.Run("CachedHit", func(b *testing.B) {
		var cache fleetinventory.TodoIndexCache
		_ = cache.Snapshot(1, withLock)
		_ = cache.Reviewers(1, 2, sessRevs, withLock)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			_ = cache.Snapshot(1, withLock).Origins()
			_ = cache.Reviewers(1, 2, sessRevs, withLock)
			_ = cache.ReviewersForMachine(1, 2, "mac", sessRevs, withLock)
		}
	})
}
