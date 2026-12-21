package termhost

import (
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func rapidTime(t *rapid.T) time.Time {
	return time.Unix(int64(rapid.IntRange(1_700_000_000, 1_800_000_000).Draw(t, "at")), 0)
}

// TestRapidFitBookRecordArbitration models the on-disk fit book's arbitration:
// one current record per pane, Keep supersedes the prior one (which leaves the
// live set), Drop only removes a still-current id, Orphan clears liveness, and
// Left/Still agree with the reference model.
func TestRapidFitBookRecordArbitration(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		b := &FitBook{} // in-memory: path empty, save is a no-op
		panes := []string{"pane:a", "pane:b", "pane:c"}

		// model[pane] = current record id; live[id] = held by this process.
		current := map[string]string{}
		live := map[string]bool{}
		ids := []string{"id0", "id1", "id2", "id3"}

		step := rapid.IntRange(1, 120).Draw(t, "steps")
		for i := 0; i < step; i++ {
			pane := panes[rapid.IntRange(0, len(panes)-1).Draw(t, "pane")]
			id := ids[rapid.IntRange(0, len(ids)-1).Draw(t, "id")]
			switch rapid.IntRange(0, 3).Draw(t, "op") {
			case 0: // Keep
				r := fitRecord{ID: id, Pane: pane, Kind: "kind", At: rapidTime(t)}
				if err := b.Keep(r); err != nil {
					t.Fatalf("Keep: %v", err)
				}
				if old, ok := current[pane]; ok {
					delete(live, old)
				}
				current[pane] = id
				live[id] = true
			case 1: // Drop (id-guarded)
				b.Drop(pane, id)
				delete(live, id)
				if cur, ok := current[pane]; ok && cur == id {
					delete(current, pane)
				}
			case 2: // Orphan
				b.Orphan(id)
				delete(live, id)
			case 3: // observe Left/Still consistency
				left := b.Left()
				leftSet := map[string]bool{}
				for _, r := range left {
					leftSet[r.ID] = true
					if live[r.ID] {
						t.Fatalf("Left returned a live record %s", r.ID)
					}
				}
				for p, id := range current {
					r := fitRecord{ID: id, Pane: p}
					still := b.Still(r)
					wantStill := !live[id]
					if still != wantStill {
						t.Fatalf("Still(%s/%s)=%v want %v", p, id, still, wantStill)
					}
					if !live[id] && !leftSet[id] {
						t.Fatalf("unheld current record %s missing from Left", id)
					}
				}
			}
		}
	})
}

// TestRapidFitBookPaneLockMutualExclusion asserts the per-pane lock serializes
// holders for the same pane while different panes proceed concurrently.
func TestRapidFitBookPaneLockMutualExclusion(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		b := &FitBook{}
		panes := []string{"a", "b", "c"}
		var mu sync.Mutex
		active := map[string]int{}
		maxActive := map[string]int{}
		var violations atomic.Int32
		var wg sync.WaitGroup
		goroutines := rapid.IntRange(4, 16).Draw(t, "goroutines")
		paneFor := make([]string, goroutines)
		for g := range paneFor {
			paneFor[g] = panes[rapid.IntRange(0, len(panes)-1).Draw(t, "pane")]
		}
		for g := 0; g < goroutines; g++ {
			pane := paneFor[g]
			wg.Add(1)
			go func(p string) {
				defer wg.Done()
				unlock := b.Lock(p)
				defer unlock()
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
			}(pane)
		}
		wg.Wait()
		if violations.Load() != 0 {
			t.Fatalf("pane lock had %d concurrent-holder violations", violations.Load())
		}
		for _, p := range panes {
			if maxActive[p] > 1 {
				t.Fatalf("pane %s max active = %d", p, maxActive[p])
			}
		}
	})
}

// TestFitBookPersistReload verifies tmp+rename persistence across a reload with
// no live holder: a kept record is Left by a fresh book on the same directory.
func TestFitBookPersistReload(t *testing.T) {
	dir := t.TempDir()
	b1 := BookFor(dir)
	if err := b1.Keep(fitRecord{ID: "rec1", Pane: "pane:1", Kind: "herdr"}); err != nil {
		t.Fatalf("Keep: %v", err)
	}
	b2 := &FitBook{path: filepath.Join(dir, FitsFile)}
	left := b2.Left()
	if len(left) != 1 || left[0].ID != "rec1" || left[0].Pane != "pane:1" {
		t.Fatalf("reload Left = %+v, want rec1", left)
	}
	if !b2.Still(fitRecord{ID: "rec1", Pane: "pane:1"}) {
		t.Fatalf("reloaded record should be Still (unheld)")
	}
}
