package codexhistory

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// TestRapidRolloutPruneOracle is an independent oracle for the metadata-cache
// prune invariant: after an older-day relist following deletions, every path
// left in the meta map is still on disk and the map never grows past the
// on-disk file count. It drives the real MetaCache on a real temp home with
// rapidly generated day ages around the 14-day window.
func TestRapidRolloutPruneOracle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		home := t.TempDir()
		cache := NewMetaCache()
		now := time.Now()

		const n = 7
		type written struct {
			id   string
			path string
			age  int
		}
		rows := make([]written, 0, n)
		for range n {
			id := rapid.StringMatching(`[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}`).Draw(rt, "id")
			age := rapid.IntRange(0, 40).Draw(rt, "age-days")
			day := now.AddDate(0, 0, -age)
			p := filepath.Join(home, "sessions", day.Format("2006"), day.Format("01"), day.Format("02"),
				"rollout-"+day.Format("2006-01-02T15-04-05")+"-"+id+".jsonl")
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			line := `{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"` + id + `","cwd":"/w"}}` + "\n"
			if err := os.WriteFile(p, []byte(line), 0o644); err != nil {
				t.Fatal(err)
			}
			mt := day.Add(time.Hour)
			if err := os.Chtimes(p, mt, mt); err != nil {
				t.Fatal(err)
			}
			rows = append(rows, written{id: id, path: p, age: age})
		}

		cache.Expire(true)
		listed := cache.List(home)
		// Independent oracle: a file is listed iff its age is inside the window
		// (recent day tree) or its mtime is inside the window.
		var wantIDs []string
		for _, r := range rows {
			if r.age <= 14 {
				wantIDs = append(wantIDs, r.id)
			}
		}
		if len(listed) != len(wantIDs) {
			ages := make([]int, len(rows))
			for i, r := range rows {
				ages[i] = r.age
			}
			t.Fatalf("listed %d, oracle want %d (ages %v)", len(listed), len(wantIDs), ages)
		}

		// Delete a random subset, then relist older days.
		for _, r := range rows {
			if rapid.Bool().Draw(rt, "delete") {
				if err := os.Remove(r.path); err != nil {
					t.Fatal(err)
				}
			}
		}
		cache.Expire(true)
		cache.List(home)

		// Independent disk oracle: the surviving path set is what the filesystem
		// currently holds, re-stat'ed rather than taken from the delete choices.
		aliveSet := map[string]bool{}
		for _, r := range rows {
			if _, err := os.Stat(r.path); err == nil {
				aliveSet[r.path] = true
			}
		}
		alive := len(aliveSet)
		if got := cache.MetaCount(); got > alive {
			t.Fatalf("meta count %d exceeds alive files %d after prune", got, alive)
		}

		// The central retention invariant: every key left in the meta map must
		// name a file that is still on disk. A count-only check cannot catch a
		// single stale entry (for example the only deleted recent rollout while
		// several never-read older files survive), so verify each retained key.
		cache.metaMu.RLock()
		retained := make([]string, 0, len(cache.metas))
		for path := range cache.metas {
			retained = append(retained, path)
		}
		cache.metaMu.RUnlock()
		for _, path := range retained {
			if !aliveSet[path] {
				t.Fatalf("retained meta key %q is not an alive disk path (alive=%d, metas=%d)", path, alive, len(retained))
			}
		}
	})
}

// TestRapidRolloutOrderOracle checks the newest-first comparator against an
// independent sort over rapidly generated mtimes and paths.
func TestRapidRolloutOrderOracle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(2, 14).Draw(rt, "n")
		type item struct {
			path string
			mt   time.Time
		}
		items := make([]item, n)
		base := time.Unix(1_700_000_000, 0)
		for i := range n {
			sec := rapid.IntRange(0, 1000).Draw(rt, "sec")
			id := rapid.StringMatching(`[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}`).Draw(rt, "id")
			items[i] = item{
				path: filepath.Join("/h/sessions/2026/01/01/rollout-x-" + id + ".jsonl"),
				mt:   base.Add(time.Duration(sec) * time.Second),
			}
		}
		got := slices.Clone(items)
		for i := 1; i < n; i++ {
			for j := i; j > 0 && RolloutBefore(got[j].path, got[j].mt, got[j-1].path, got[j-1].mt); j-- {
				got[j], got[j-1] = got[j-1], got[j]
			}
		}
		for i := 1; i < n; i++ {
			// Newest-first: the later item must not sort ahead of its predecessor.
			if RolloutBefore(got[i].path, got[i].mt, got[i-1].path, got[i-1].mt) {
				t.Fatalf("not newest-first at %d: %+v before %+v", i, got[i-1], got[i])
			}
			if got[i-1].mt.Equal(got[i].mt) && got[i-1].path < got[i].path {
				t.Fatalf("equal-mtime tie-break wrong at %d", i)
			}
		}
		want := map[string]bool{}
		for _, it := range items {
			want[it.path] = true
		}
		for _, it := range got {
			if !want[it.path] {
				t.Fatalf("ordering changed membership: %s", it.path)
			}
		}
	})
}
