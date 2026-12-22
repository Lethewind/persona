package memsrc

import (
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/recall"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestV07ClearPagePoolCacheClearsAllSnapshotCaches(t *testing.T) {
	ClearPagePoolCache()
	if p, s, g := CacheRetained(); p || s || g {
		t.Fatalf("expected empty caches after initial clear, got pool=%v standing=%v skel=%v", p, s, g)
	}

	st, sum, extras := makeSyntheticState(40, "2026-12-02")
	st.Graph = &store.Graph{
		Nodes: map[string]*store.Node{
			"n-alpha": {ID: "n-alpha", Name: "alpha-service", Type: "project", Status: "active"},
			"n-beta":  {ID: "n-beta", Name: "beta-host", Type: "system", Status: "active"},
		},
		Assertions: map[string]*store.Assertion{
			"a-1": {ID: "a-1", S: "n-alpha", P: "depends_on", O: "n-beta", Status: "active"},
		},
	}
	st.Entries["e-graph-anchor"] = &entry.Entry{
		ID: "e-graph-anchor", Facet: entry.Tools, Status: entry.Stable, Count: 3,
		Text: "Run smoke tests on beta-host before alpha-service deploys", Object: "alpha-service",
		Last: "2026-12-02", Tagged: true, Origin: entry.Behavior,
	}

	// Populate pagePoolCache, standingCache, and recall.skelCache.
	if _, _, err := HubPageWith(st, sum, extras, Params{Contribution: "memory", Limit: 50, ResidentBytes: 4096}); err != nil {
		t.Fatalf("HubPageWith: %v", err)
	}
	_ = recall.SkeletonNeighbors(st, []string{"alpha-service"}, 4)

	p, s, g := CacheRetained()
	if !p || !s || !g {
		t.Fatalf("expected all 3 snapshot caches populated before clear, got pool=%v standing=%v skel=%v", p, s, g)
	}

	// One ClearPagePoolCache call must synchronously clear all three caches.
	ClearPagePoolCache()
	p, s, g = CacheRetained()
	if p || s || g {
		t.Fatalf("stale snapshot reference retained after ClearPagePoolCache: pool=%v standing=%v skel=%v", p, s, g)
	}

	// Concurrent reads and clears must remain race-free under -race.
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 5; j++ {
				_, _, _ = HubPageWith(st, sum, extras, Params{Contribution: "memory", Limit: 20, ResidentBytes: 4096})
				_ = recall.SkeletonNeighbors(st, []string{"alpha-service"}, 4)
				ClearPagePoolCache()
			}
		}()
	}
	wg.Wait()
	ClearPagePoolCache()
	if p, s, g := CacheRetained(); p || s || g {
		t.Fatalf("caches not clean after concurrent clears: pool=%v standing=%v skel=%v", p, s, g)
	}
}
