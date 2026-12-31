package kb

import (
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestSearchSnapshotDirtyLogShard(t *testing.T) {
	const rel = "projects/atlas/logs/02.md"
	const query = "amberquartz violetstone"
	const old = "copperstone silverquill"
	for _, tc := range []struct {
		name     string
		existing bool
	}{
		{"new_link", false},
		{"replaced_by_link", true},
		{"dangling_link", true},
		{"directory_link", false},
		{"regular_update", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shards := map[string]string{"01.md": "first shard\n", "03.md": "last shard\n"}
			if tc.existing {
				shards["02.md"] = old + "\n"
			}
			e := newProjectWithLogLayout(t, "atlas", shards, nil)
			if err := ageFiles(e.Store.Dir, 2*time.Hour); err != nil {
				t.Fatal(err)
			}
			stage1Index(t, e)
			v := e.Store.search.directory.Load()
			if v == nil {
				t.Skip("filesystem has no synchronous directory watch")
			}
			original := slices.Clone(v.order.files)
			if searchOrderHas(&v.order, rel) != tc.existing {
				t.Fatal("unexpected indexed order")
			}
			search := func(q string) string {
				for _, result := range e.SearchTieredResultsContext(t.Context(), q, "", true, 10, nil) {
					for _, hit := range result.Hits {
						if hit.Path == rel {
							return hit.Line
						}
					}
				}
				return ""
			}
			if (search(old) != "") != tc.existing {
				t.Fatal("unexpected warm search result")
			}

			path := filepath.Join(e.Store.Dir, rel)
			regular := tc.name == "regular_update"
			if regular {
				// A dirty regular file can keep both parts of the cached stamp.
				st := v.snap.stamp(rel)
				matchesWrite(t, path, query+"\n")
				at := time.Unix(0, st.mod)
				if err := os.Chtimes(path, at, at); err != nil {
					t.Fatal(err)
				}
				if statFile(path) != st {
					t.Fatal("expected the same size and mtime")
				}
			} else {
				if tc.existing {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				}
				target := filepath.Join(t.TempDir(), "sample.md")
				switch tc.name {
				case "directory_link":
					target = filepath.Dir(target)
				case "new_link", "replaced_by_link":
					matchesWrite(t, target, query+" fixture\n")
				}
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			}
			reads := e.find.dirReads.Load()
			want := ""
			if regular {
				want = query
			}
			if line := search(query); line != want {
				t.Errorf("dirty search for %s returned %q, want %q", rel, line, want)
			}
			if line := search(old); line != "" {
				t.Errorf("stale hit: %q", line)
			}
			if e.find.dirReads.Load() != reads {
				t.Error("dirty search walked the directory")
			}
			walk := e.rankedFiles("", true)
			if searchOrderHas(&walk, rel) != regular {
				t.Fatal("unexpected full walk result")
			}
			indexed := newSearchRequest(t.Context(), e, KindProject, false, nil)
			if !indexed.indexedOrder(&searchFilter{snap: v.snap}) || searchOrderHas(&indexed.order, rel) != regular {
				t.Error("indexed candidates disagree with the full walk")
			}
			var wg sync.WaitGroup
			for range 4 {
				wg.Go(func() {
					req := newSearchRequest(t.Context(), e, "", true, nil)
					scan := tieredScan{engine: e, ctx: t.Context(), req: req}
					got := scan.hybridOrder(true)
					if req.directory != v || !req.dirty[rel] {
						t.Error("expected a dirty watched directory")
					}
					if !slices.EqualFunc(got.files, walk.files, func(a, b *dirEnt) bool { return a.rel == b.rel }) {
						t.Errorf("dirty order contains shard=%v, full walk=%v", searchOrderHas(&got, rel), regular)
					}
				})
			}
			wg.Wait()
			if !slices.Equal(v.order.files, original) {
				t.Fatal("shared directory order changed")
			}
		})
	}
}

func TestSearchDirtyLogShardRechecksBeforeRead(t *testing.T) {
	const rel = "projects/atlas/logs/02.md"
	for _, link := range []string{rel, "projects/atlas/logs", "projects/atlas", "projects"} {
		t.Run(link, func(t *testing.T) {
			e := newProjectWithLogLayout(t, "atlas", map[string]string{"02.md": "regular shard\n"}, nil)
			req := newSearchRequest(t.Context(), e, "", true, nil)
			req.dirty = map[string]bool{rel: true}
			scan := tieredScan{engine: e, ctx: t.Context(), req: req, limit: 10}
			order := searchOrder{files: []*dirEnt{rankedEntry(rel)}}
			lanes := scan.lanes(order, nil)
			candidate := lanes.next(nil)[0]
			if !candidate.st.ok {
				t.Fatal("regular shard missing before replacement")
			}
			// Swap after selection. The linked file still has the very same stamp.
			path := filepath.Join(e.Store.Dir, link)
			moved := filepath.Join(t.TempDir(), "moved")
			if err := os.Rename(path, moved); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(moved, path); err != nil {
				t.Fatal(err)
			}
			if text, _ := scan.readCandidate(candidate); text != nil {
				t.Error("read through a link after selection")
			}
			lanes = scan.lanes(order, nil)
			candidate = lanes.next(nil)[0]
			if candidate.st.ok {
				t.Error("dirty stat followed a link")
			}
			if text, _ := scan.readCandidate(candidate); text != nil {
				t.Error("missing stamp fell back to reading through a link")
			}
			walk := e.rankedFiles("", true)
			if searchOrderHas(&walk, rel) {
				t.Error("full walk unexpectedly included link")
			}
		})
	}
}
