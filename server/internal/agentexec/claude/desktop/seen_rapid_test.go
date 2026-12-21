package desktop

import (
	"os"
	"testing"

	"pgregory.net/rapid"
)

// TestRapidSeenStoreMonotonicUnread drives SeenStore against an independent
// model. The decision is the monotonic-unread rule, a Note only retains
// sessions whose turn edge is still after their focus, and the store survives
// a reload from its JSON file. No wall clock or sleep is involved: all times
// are drawn integers.
func TestRapidSeenStoreMonotonicUnread(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		dir, err := os.MkdirTemp("", "seen-rapid-*")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)
		store := &SeenStore{}
		ids := []string{"t1", "t2", "t3"}

		// model is the reference seenAt map.
		model := map[string]int64{}

		for step := 0; step < rapid.IntRange(1, 120).Draw(t, "steps"); step++ {
			// Build a fresh index each step from drawn edges.
			seen := map[string]ClaudeDesktopSeen{}
			for _, id := range ids {
				focused := int64(rapid.IntRange(0, 1000).Draw(t, "focused"))
				turnEdge := int64(rapid.IntRange(0, 1200).Draw(t, "turn"))
				seen[id] = ClaudeDesktopSeen{Focused: focused, TurnEdge: turnEdge}
			}
			lastShown := int64(rapid.IntRange(0, 1000).Draw(t, "lastShown"))
			idx := ClaudeDesktopIndex{Seen: seen, LastShown: lastShown}

			id := rapid.SampledFrom(ids).Draw(t, "id")
			attended := rapid.Bool().Draw(t, "attended")
			nowMS := int64(rapid.IntRange(0, 1500).Draw(t, "now"))

			asked := false
			got := store.TurnUnread(dir, id, idx, func() bool { asked = true; return attended }, func() int64 { return nowMS })

			// Independent reference decision.
			e, ok := idx.Seen[id]
			at := model[id]
			want, wantAsked := false, false
			if ok && e.TurnEdge > max64(e.Focused, at) {
				wantAsked = idx.Shown(id) // the probe runs only for a shown session's unread turn
				if idx.Shown(id) && attended {
					model[id] = nowMS
					for k, se := range idx.Seen {
						if se.TurnEdge <= se.Focused {
							delete(model, k)
						}
					}
				} else {
					want = true
				}
			}
			if got != want {
				t.Fatalf("step %d id %s TurnUnread=%v want %v (edge=%+v at=%d shown=%v attended=%v now=%d)",
					step, id, got, want, e, at, idx.Shown(id), attended, nowMS)
			}
			if asked != wantAsked {
				t.Fatalf("step %d id %s asked the attendance probe=%v, want %v", step, id, asked, wantAsked)
			}
		}

		// Persistence: a brand-new store reloaded from the same directory must
		// agree on every retained timestamp. If no attended note fired, both
		// are the zero map and the absent file is equally correct.
		reloaded := &SeenStore{}
		for _, id := range ids {
			if got, want := reloaded.At(dir, id), store.At(dir, id); got != want {
				t.Fatalf("reload mismatch for %s: %d vs %d", id, got, want)
			}
		}
	})
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
