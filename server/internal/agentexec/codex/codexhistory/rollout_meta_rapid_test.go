package codexhistory

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// TestRapidRolloutPruneOracle is an independent oracle for the metadata-cache
// prune invariant: after an older-day relist following deletions, every path
// left in the meta map is still on disk and the map never grows past the
// on-disk file count. It drives the real MetaCache used by the node scan on a
// real temp home with rapidly generated day ages around the 14-day window.
func TestRapidRolloutPruneOracle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		home := t.TempDir()
		cache := NewMetaCache()
		now := time.Now()
		const window = 14 * 24 * time.Hour

		const n = 7
		type written struct {
			id   string
			path string
			mt   time.Time
			age  int
		}
		rows := make([]written, 0, n)
		for i := range n {
			id := rapid.StringMatching(`[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}`).Draw(rt, "id")
			age := rapid.IntRange(0, 40).Draw(rt, "age-days")
			day := now.AddDate(0, 0, -age)
			p := filepath.Join(home, "sessions", day.Format("2006"), day.Format("01"), day.Format("02"),
				fmt.Sprintf("rollout-%s-%02d-%s.jsonl", day.Format("2006-01-02T15-04-05"), i, id))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				rt.Fatal(err)
			}
			line := `{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"` + id + `","cwd":"/w"}}` + "\n"
			if err := os.WriteFile(p, []byte(line), 0o644); err != nil {
				rt.Fatal(err)
			}
			mt := day.Add(time.Hour)
			if err := os.Chtimes(p, mt, mt); err != nil {
				rt.Fatal(err)
			}
			rows = append(rows, written{id: id, path: p, mt: mt, age: age})
		}

		// Independent window model: today and the previous 14 calendar day
		// directories are recent; an older directory contributes only a file
		// whose mtime is still inside the window.
		listed := func(r written) bool {
			return r.age <= 14 || now.Sub(r.mt) <= window
		}
		for _, r := range rows {
			if !listed(r) {
				continue
			}
			st, err := os.Stat(r.path)
			if err != nil {
				rt.Fatal(err)
			}
			if _, _, ok := cache.Inspect(r.path, r.id, st, now, metaTestSettle); !ok {
				rt.Fatalf("listed rollout %s was rejected", r.path)
			}
		}

		// Delete a random subset, then relist older days. Every surviving path
		// appears in either the recent scan or the older/archive glob, so the
		// node passes all of them to Prune; files outside the mtime window are
		// still in that older listing even though the scan later skips them.
		for _, r := range rows {
			if rapid.Bool().Draw(rt, "delete") {
				if err := os.Remove(r.path); err != nil {
					rt.Fatal(err)
				}
			}
		}
		aliveSet := map[string]bool{}
		var keep []string
		for _, r := range rows {
			if _, err := os.Stat(r.path); err == nil {
				aliveSet[r.path] = true
				keep = append(keep, r.path)
			}
		}
		cache.Prune(keep)

		// The scan inspects every surviving in-window file again after pruning.
		for _, r := range rows {
			if !aliveSet[r.path] || !listed(r) {
				continue
			}
			st, err := os.Stat(r.path)
			if err != nil {
				rt.Fatal(err)
			}
			if _, _, ok := cache.Inspect(r.path, r.id, st, now, metaTestSettle); !ok {
				rt.Fatalf("surviving listed rollout %s was rejected", r.path)
			}
		}

		alive := len(aliveSet)
		if got := cache.MetaCount(); got > alive {
			rt.Fatalf("meta count %d exceeds alive files %d after prune", got, alive)
		}
		cache.mu.RLock()
		retained := make([]string, 0, len(cache.metas))
		for path := range cache.metas {
			retained = append(retained, path)
		}
		cache.mu.RUnlock()
		for _, path := range retained {
			if !aliveSet[path] {
				rt.Fatalf("retained meta key %q is not an alive disk path (alive=%d, metas=%d)", path, alive, len(retained))
			}
		}
	})
}

// TestRapidRolloutOrderOracle checks the production newest-first comparator
// against an independent numeric reference model: larger unix seconds first,
// then lexicographically larger paths for equal mtimes. It never calls the
// comparator under test to construct the expected order.
func TestRapidRolloutOrderOracle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(2, 14).Draw(rt, "n")
		type item struct {
			path string
			mt   time.Time
			sec  int64
		}
		items := make([]item, n)
		base := time.Unix(1_700_000_000, 0)
		for i := range n {
			sec := rapid.IntRange(0, 1000).Draw(rt, "sec")
			id := rapid.StringMatching(`[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}`).Draw(rt, "id")
			items[i] = item{
				path: fmt.Sprintf("/h/sessions/2026/01/01/rollout-x-%02d-%s.jsonl", i, id),
				mt:   base.Add(time.Duration(sec) * time.Second),
				sec:  int64(sec),
			}
		}

		got := slices.Clone(items)
		sort.Slice(got, func(i, j int) bool {
			return RolloutBefore(got[i].path, got[i].mt, got[j].path, got[j].mt)
		})

		want := slices.Clone(items)
		slices.SortFunc(want, func(a, b item) int {
			if a.sec != b.sec {
				if a.sec > b.sec {
					return -1
				}
				return 1
			}
			if a.path > b.path {
				return -1
			}
			if a.path < b.path {
				return 1
			}
			return 0
		})

		for i := range want {
			if got[i].path != want[i].path || !got[i].mt.Equal(want[i].mt) {
				rt.Fatalf("order at %d = %s (%d), want %s (%d)", i, got[i].path, got[i].sec, want[i].path, want[i].sec)
			}
		}
	})
}
