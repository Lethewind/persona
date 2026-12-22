package recall

import (
	"slices"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestSkeletonIdxCompactBuffersAndLazyAdj(t *testing.T) {
	ClearSkeletonCache()
	t.Cleanup(ClearSkeletonCache)

	st := &store.State{
		Graph: &store.Graph{
			Nodes: map[string]*store.Node{
				"n-alpha":  {ID: "n-alpha", Type: "project", Name: "alpha-service", Status: "active", Aliases: []store.Alias{{Name: "AlphaSvc"}}},
				"n-beta":   {ID: "n-beta", Type: "repo", Name: "beta-lib", Status: "active"},
				"n-gamma":  {ID: "n-gamma", Type: "person", Name: "Charlie Tester", Status: "active"},
				"n-merged": {ID: "n-merged", Type: "project", Name: "alpha-legacy", Status: "active", MergedInto: "n-alpha"},
				"n-arch":   {ID: "n-arch", Type: "project", Name: "retired-service", Status: "archived"},
			},
			Assertions: map[string]*store.Assertion{
				"a-1": {ID: "a-1", S: "n-alpha", P: "depends_on", O: "n-beta", Status: "active", ValidFrom: "2026-01-10"},
				"a-2": {ID: "a-2", S: "n-gamma", P: "owns", O: "n-merged", Status: "active", ValidFrom: "2026-01-12"},
				"a-3": {ID: "a-3", S: "me", P: "owns", O: "n-alpha", Status: "active", ValidFrom: "2026-01-13"},
				"a-4": {ID: "a-4", S: "n-alpha", P: "depends_on", O: "n-arch", Status: "active", ValidFrom: "2026-01-14"},
				"a-5": {ID: "a-5", S: "n-alpha", P: "collaborates_with", O: "me", Status: "active", ValidFrom: "2026-01-15"},
				"a-6": {ID: "a-6", S: "n-gamma", P: "collaborates_with", O: "n-beta", Status: "active", ValidFrom: "2026-01-16"},
				"a-7": {ID: "a-7", S: "n-beta", P: "collaborates_with", O: "n-gamma", Status: "active", ValidFrom: "2026-01-16"},
			},
		},
	}

	lookup := NewSkeletonLookup(st)
	if lookup == nil || lookup.idx == nil {
		t.Fatal("NewSkeletonLookup returned nil")
	}

	// Compact flat backing slices must have exact length == capacity.
	if cap(lookup.idx.byNormBuf) != len(lookup.idx.byNormBuf) {
		t.Fatalf("byNormBuf slack: len=%d cap=%d", len(lookup.idx.byNormBuf), cap(lookup.idx.byNormBuf))
	}
	if cap(lookup.idx.neighborBuf) != len(lookup.idx.neighborBuf) {
		t.Fatalf("neighborBuf slack: len=%d cap=%d", len(lookup.idx.neighborBuf), cap(lookup.idx.neighborBuf))
	}

	// Neighbor lookups work via merged aliases and canonical names without materializing adj.
	got := lookup.Neighbors([]string{"alpha-legacy"}, 8)
	want := []string{"Charlie Tester", "beta-lib"}
	if !slices.Equal(got, want) {
		t.Fatalf("Neighbors(alpha-legacy) = %v, want %v", got, want)
	}
	if lookup.idx.adj != nil || lookup.idx.adjBuf != nil {
		t.Fatalf("adj should stay nil during SkeletonLookup/Neighbors serving")
	}

	// Concurrent lazy adj materialization must be race-free and produce deterministic sorted edges.
	const workers = 8
	var wg sync.WaitGroup
	results := make([][]adjEdge, workers)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			results[id] = lookup.idx.adjEdges("n-alpha")
		}(w)
	}
	wg.Wait()

	if len(results[0]) != 3 {
		t.Fatalf("adjEdges(n-alpha) len = %d, want 3 (me->alpha, gamma->alpha, alpha->beta): %+v", len(results[0]), results[0])
	}
	if cap(lookup.idx.adjBuf) != len(lookup.idx.adjBuf) {
		t.Fatalf("adjBuf slack: len=%d cap=%d", len(lookup.idx.adjBuf), cap(lookup.idx.adjBuf))
	}
	for w := 1; w < workers; w++ {
		if !slices.Equal(results[w], results[0]) {
			t.Fatalf("worker %d got different adjEdges: %+v vs %+v", w, results[w], results[0])
		}
	}
	// Undirected collaborates_with duplicate between beta and gamma must appear once.
	betaEdges := lookup.idx.adjEdges("n-beta")
	collabCount := 0
	for _, ae := range betaEdges {
		if ae.edge.Predicate == "collaborates_with" {
			collabCount++
		}
	}
	if collabCount != 1 {
		t.Fatalf("collaborates_with count on n-beta = %d, want 1 (%+v)", collabCount, betaEdges)
	}
}
