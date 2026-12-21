package herdr

import (
	"sync"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"
)

// TestRapidResumeLocksPerPaneExclusion models ResumeLocks: reports for one
// pane take turns (at most one holder at a time per pane), while different
// panes are independent. Every unlock must release so a later lock succeeds.
func TestRapidResumeLocksPerPaneExclusion(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		rl := NewResumeLocks()
		panes := []string{"pane:1", "pane:2", "pane:3"}
		var mu sync.Mutex
		active := map[string]int{}
		maxActive := map[string]int{}
		var violations atomic.Int32
		var wg sync.WaitGroup
		goroutines := rapid.IntRange(4, 20).Draw(t, "goroutines")
		iters := rapid.IntRange(1, 8).Draw(t, "iters")
		for g := 0; g < goroutines; g++ {
			pane := panes[rapid.IntRange(0, len(panes)-1).Draw(t, "pane")]
			wg.Add(1)
			go func(p string) {
				defer wg.Done()
				for i := 0; i < iters; i++ {
					unlock := rl.Lock(p)
					mu.Lock()
					active[p]++
					if active[p] > maxActive[p] {
						maxActive[p] = active[p]
					}
					if active[p] > 1 {
						violations.Add(1)
					}
					mu.Unlock()
					mu.Lock()
					active[p]--
					mu.Unlock()
					unlock()
				}
			}(pane)
		}
		wg.Wait()
		if violations.Load() != 0 {
			t.Fatalf("resume lock had %d concurrent-holder violations", violations.Load())
		}
		for _, p := range panes {
			if maxActive[p] > 1 {
				t.Fatalf("pane %s max concurrent holders = %d", p, maxActive[p])
			}
		}
	})
}

// TestRapidWatcherSignalsIdentityAndKick models WatcherSignals: a watcher only
// clears its own live id (a replaced watcher must not be cleared by the old
// one), and the buffered kick coalesces (many pokes drain as one).
func TestRapidWatcherSignalsIdentityAndKick(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s := NewWatcherSignals()
		id1 := s.WatcherID()
		id2 := s.WatcherID()
		if id1 >= id2 {
			t.Fatalf("watcher ids must increase: %d then %d", id1, id2)
		}
		s.SetLive(id1)
		if !s.IsLive() {
			t.Fatalf("id1 should be live")
		}
		// An older/different id must not clear id1's live state.
		s.ClearLive(id2)
		if !s.IsLive() {
			t.Fatalf("clearing foreign id %d must not clear live %d", id2, id1)
		}
		s.ClearLive(id1)
		if s.IsLive() {
			t.Fatalf("clearing own id must clear liveness")
		}

		// Kick coalescing: many pokes before a drain yield exactly one drain.
		n := rapid.IntRange(1, 10).Draw(t, "pokes")
		for i := 0; i < n; i++ {
			s.Poke(i%2 == 0)
		}
		if !s.Drained() {
			t.Fatalf("poke must make drained true")
		}
		if s.Drained() {
			t.Fatalf("second drain must be false (buffered 1 coalesces)")
		}
	})
}
