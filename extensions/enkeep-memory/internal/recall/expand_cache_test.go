package recall

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestSkeletonIdxSealedSnapshotZeroScansAndInvalidation(t *testing.T) {
	ClearSkeletonCache()
	t.Cleanup(ClearSkeletonCache)

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	st.Lock()
	g := st.MutateGraph()
	reg, _ := graph.NewRegistry(nil, nil)
	b := &graph.Builder{G: g, Reg: reg, Today: "2026-12-01"}
	b.EnsureMe()
	const pairs = 600
	for i := 0; i < pairs; i++ {
		projID := fmt.Sprintf("n-project-%04d", i)
		sysID := fmt.Sprintf("n-system-%04d", i)
		g.Nodes[projID] = &store.Node{
			ID:       projID,
			Type:     "project",
			Name:     fmt.Sprintf("Greenhouse-%04d", i),
			Status:   "active",
			Created:  "2026-11-01",
			LastSeen: "2026-12-01",
		}
		g.Nodes[sysID] = &store.Node{
			ID:       sysID,
			Type:     "system",
			Name:     fmt.Sprintf("Watering-Pump-%04d", i),
			Status:   "active",
			Created:  "2026-11-01",
			LastSeen: "2026-12-01",
		}
		aid := fmt.Sprintf("a-dep-%04d", i)
		g.Assertions[aid] = &store.Assertion{
			ID:        aid,
			S:         projID,
			P:         "depends_on",
			O:         sysID,
			ValidFrom: "2026-11-15",
			Observed:  "2026-12-01",
			Status:    "active",
		}
	}
	g.BumpRev()
	snap := st.ReadProjection(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC))
	st.Unlock()

	if !snap.IsProjection() {
		t.Fatal("expected ReadProjection snapshot to report IsProjection() == true")
	}
	if !snap.Graph.Sealed() {
		t.Fatal("expected ReadProjection graph to be sealed")
	}

	scansBefore := skelGraphCountScans.Load()
	buildsBefore := skelIdxBuilds.Load()

	for i := 0; i < 250; i++ {
		got := SkeletonNeighbors(snap, []string{"Greenhouse-0001"}, 8)
		if !slices.Contains(got, "Watering-Pump-0001") {
			t.Fatalf("iter %d: expected Watering-Pump-0001 in neighbors, got %v", i, got)
		}
	}
	lookup := NewSkeletonLookup(snap)
	for i := 0; i < 250; i++ {
		got := lookup.Neighbors([]string{"Greenhouse-0002"}, 8)
		if !slices.Contains(got, "Watering-Pump-0002") {
			t.Fatalf("lookup iter %d: expected Watering-Pump-0002 in neighbors, got %v", i, got)
		}
	}

	if deltaScans := skelGraphCountScans.Load() - scansBefore; deltaScans != 0 {
		t.Fatalf("sealed snapshot triggered %d graphSnapshotCounts scans across 500 calls, want 0", deltaScans)
	}
	if deltaBuilds := skelIdxBuilds.Load() - buildsBefore; deltaBuilds != 1 {
		t.Fatalf("sealed snapshot triggered %d skeleton index rebuilds across 500 calls, want 1", deltaBuilds)
	}

	// Mutation 1: add a new assertion via MutateGraph + ReadProjection must invalidate cache immediately.
	st.Lock()
	g2 := st.MutateGraph()
	g2.Nodes["n-system-compost"] = &store.Node{
		ID:       "n-system-compost",
		Type:     "system",
		Name:     "Compost-Thermometer",
		Status:   "active",
		Created:  "2026-12-02",
		LastSeen: "2026-12-02",
	}
	g2.Assertions["a-dep-compost"] = &store.Assertion{
		ID:        "a-dep-compost",
		S:         "n-project-0001",
		P:         "depends_on",
		O:         "n-system-compost",
		ValidFrom: "2026-12-02",
		Observed:  "2026-12-02",
		Status:    "active",
	}
	g2.BumpRev()
	snap2 := st.ReadProjection(time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC))
	st.Unlock()

	if got := SkeletonNeighbors(snap2, []string{"Greenhouse-0001"}, 8); !slices.Contains(got, "Compost-Thermometer") {
		t.Fatalf("after adding assertion, expected Compost-Thermometer in %v", got)
	}

	// Mutation 2: merge n-project-0003 into n-project-0001 via graph.Builder.Merge.
	st.Lock()
	g3 := st.MutateGraph()
	b3 := &graph.Builder{G: g3, Reg: reg, Today: "2026-12-03"}
	if err := b3.Merge("n-project-0003", "n-project-0001", "p-merge-1"); err != nil {
		st.Unlock()
		t.Fatalf("Merge: %v", err)
	}
	snap3 := st.ReadProjection(time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC))
	st.Unlock()

	if got := SkeletonNeighbors(snap3, []string{"Greenhouse-0001"}, 8); !slices.Contains(got, "Watering-Pump-0003") {
		t.Fatalf("after Merge, expected Watering-Pump-0003 in %v", got)
	}

	// Mutation 3: unmerge n-project-0003 via graph.Builder.Unmerge.
	st.Lock()
	g4 := st.MutateGraph()
	b4 := &graph.Builder{G: g4, Reg: reg, Today: "2026-12-04"}
	if err := b4.Unmerge("n-project-0003"); err != nil {
		st.Unlock()
		t.Fatalf("Unmerge: %v", err)
	}
	snap4 := st.ReadProjection(time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC))
	st.Unlock()

	if got := SkeletonNeighbors(snap4, []string{"Greenhouse-0001"}, 8); slices.Contains(got, "Watering-Pump-0003") {
		t.Fatalf("after Unmerge, Watering-Pump-0003 must no longer appear in %v", got)
	}
}

func TestSkeletonIdxUnsealedLiteralGraphInvalidation(t *testing.T) {
	ClearSkeletonCache()
	t.Cleanup(ClearSkeletonCache)

	g := &store.Graph{
		Nodes: map[string]*store.Node{
			"n-p1": {ID: "n-p1", Type: "project", Name: "Library-Catalog", Status: "active"},
			"n-s1": {ID: "n-s1", Type: "system", Name: "Book-Scanner", Status: "active"},
			"n-s2": {ID: "n-s2", Type: "system", Name: "Spine-Printer", Status: "active"},
		},
		Assertions: map[string]*store.Assertion{
			"a-1": {ID: "a-1", S: "n-p1", P: "depends_on", O: "n-s1", ValidFrom: "2026-12-01", Status: "active"},
		},
	}
	st := &store.State{Graph: g}

	if got := SkeletonNeighbors(st, []string{"Library-Catalog"}, 8); !slices.Equal(got, []string{"Book-Scanner"}) {
		t.Fatalf("initial neighbors = %v, want [Book-Scanner]", got)
	}

	// Direct map insert without BumpRev.
	g.Assertions["a-2"] = &store.Assertion{ID: "a-2", S: "n-p1", P: "depends_on", O: "n-s2", ValidFrom: "2026-12-02", Status: "active"}
	if got := SkeletonNeighbors(st, []string{"Library-Catalog"}, 8); !slices.Contains(got, "Spine-Printer") {
		t.Fatalf("after direct assertion insert, got %v, want Spine-Printer", got)
	}

	// Direct in-place assertion retraction without changing map lengths or BumpRev.
	g.Assertions["a-2"].Status = "retracted"
	if got := SkeletonNeighbors(st, []string{"Library-Catalog"}, 8); slices.Contains(got, "Spine-Printer") {
		t.Fatalf("after direct assertion retract, stale Spine-Printer remained in %v", got)
	}

	// Direct in-place node archive without changing map lengths or BumpRev.
	g.Nodes["n-s1"].Status = "archived"
	if got := SkeletonNeighbors(st, []string{"Library-Catalog"}, 8); len(got) != 0 {
		t.Fatalf("after direct node archive, expected empty neighbors, got %v", got)
	}

	// Restore node and test in-place rename + BumpRev invalidation.
	g.Nodes["n-s1"].Status = "active"
	if got := SkeletonNeighbors(st, []string{"Library-Catalog"}, 8); !slices.Equal(got, []string{"Book-Scanner"}) {
		t.Fatalf("after restore, got %v, want [Book-Scanner]", got)
	}
	g.Nodes["n-s1"].Name = "Barcode-Reader"
	g.BumpRev()
	if got := SkeletonNeighbors(st, []string{"Library-Catalog"}, 8); !slices.Equal(got, []string{"Barcode-Reader"}) {
		t.Fatalf("after rename + BumpRev, got %v, want [Barcode-Reader]", got)
	}

	// Direct merge & undo without BumpRev.
	g.Nodes["n-p2"] = &store.Node{ID: "n-p2", Type: "project", Name: "Reading-Room", Status: "active", MergedInto: "n-p1"}
	g.Nodes["n-s3"] = &store.Node{ID: "n-s3", Type: "system", Name: "Lamp-Timer", Status: "active"}
	g.Assertions["a-3"] = &store.Assertion{ID: "a-3", S: "n-p2", P: "depends_on", O: "n-s3", ValidFrom: "2026-12-03", Status: "active"}
	g.Merges = []*store.MergeRec{{From: "n-p2", Into: "n-p1", At: "2026-12-03"}}
	if got := SkeletonNeighbors(st, []string{"Library-Catalog"}, 8); !slices.Contains(got, "Lamp-Timer") {
		t.Fatalf("after direct merge, expected Lamp-Timer in %v", got)
	}
	g.Nodes["n-p2"].MergedInto = ""
	g.Merges[0].Undone = "2026-12-04"
	if got := SkeletonNeighbors(st, []string{"Library-Catalog"}, 8); slices.Contains(got, "Lamp-Timer") {
		t.Fatalf("after direct unmerge, stale Lamp-Timer remained in %v", got)
	}
}

func TestSkeletonIdxConcurrentRace(t *testing.T) {
	ClearSkeletonCache()
	t.Cleanup(ClearSkeletonCache)

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	st.Lock()
	g := st.MutateGraph()
	for i := 0; i < 40; i++ {
		p := fmt.Sprintf("n-p-%d", i)
		s := fmt.Sprintf("n-s-%d", i)
		g.Nodes[p] = &store.Node{ID: p, Type: "project", Name: fmt.Sprintf("Orchard-%d", i), Status: "active"}
		g.Nodes[s] = &store.Node{ID: s, Type: "system", Name: fmt.Sprintf("Trellis-%d", i), Status: "active"}
		g.Assertions[fmt.Sprintf("a-%d", i)] = &store.Assertion{
			ID: fmt.Sprintf("a-%d", i), S: p, P: "depends_on", O: s, ValidFrom: "2026-12-01", Status: "active",
		}
	}
	g.BumpRev()
	var snapMu sync.RWMutex
	curSnap := st.ReadProjection(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	st.Unlock()

	var wg sync.WaitGroup
	// Readers sharing and rotating snapshots concurrently.
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				snapMu.RLock()
				s := curSnap
				snapMu.RUnlock()
				_ = SkeletonNeighbors(s, []string{fmt.Sprintf("Orchard-%d", (id+i)%40)}, 6)
				lk := NewSkeletonLookup(s)
				_ = lk.Neighbors([]string{fmt.Sprintf("Orchard-%d", (id+i+1)%40)}, 6)
				if i%17 == 0 {
					ClearSkeletonCache()
				}
			}
		}(r)
	}
	// Writer publishing CoW graph mutations concurrently.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			st.Lock()
			mg := st.MutateGraph()
			aid := fmt.Sprintf("a-dyn-%d", i)
			mg.Assertions[aid] = &store.Assertion{
				ID:        aid,
				S:         "n-p-0",
				P:         "depends_on",
				O:         fmt.Sprintf("n-s-%d", (i+1)%40),
				ValidFrom: "2026-12-02",
				Status:    "active",
			}
			mg.BumpRev()
			next := st.ReadProjection(time.Date(2026, 12, 2, 0, i, 0, 0, time.UTC))
			st.Unlock()
			snapMu.Lock()
			curSnap = next
			snapMu.Unlock()
		}
	}()
	wg.Wait()
}

func TestSkeletonCacheClearGenPreventsStaleRepin(t *testing.T) {
	ClearSkeletonCache()
	t.Cleanup(ClearSkeletonCache)

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	st.Lock()
	g := st.MutateGraph()
	g.Nodes["n-p1"] = &store.Node{ID: "n-p1", Type: "project", Name: "Herb-House", Status: "active"}
	g.Nodes["n-s1"] = &store.Node{ID: "n-s1", Type: "system", Name: "Vent-Sensor", Status: "active"}
	g.Assertions["a-1"] = &store.Assertion{ID: "a-1", S: "n-p1", P: "depends_on", O: "n-s1", ValidFrom: "2026-12-01", Status: "active"}
	g.BumpRev()
	snap := st.ReadProjection(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	st.Unlock()

	if got := SkeletonNeighbors(snap, []string{"Herb-House"}, 4); !slices.Equal(got, []string{"Vent-Sensor"}) {
		t.Fatalf("initial neighbors = %v, want [Vent-Sensor]", got)
	}
	if !SkeletonCacheRetained() {
		t.Fatal("expected SkeletonCacheRetained == true after lookup")
	}

	skelCache.mu.RLock()
	genBefore := skelCache.clearGen
	skelCache.mu.RUnlock()

	ClearSkeletonCache()

	skelCache.mu.RLock()
	genAfter := skelCache.clearGen
	skelCache.mu.RUnlock()
	if genAfter <= genBefore {
		t.Fatalf("ClearSkeletonCache did not advance clearGen (%d -> %d)", genBefore, genAfter)
	}
	if SkeletonCacheRetained() {
		t.Fatal("expected SkeletonCacheRetained == false immediately after ClearSkeletonCache")
	}

	// Concurrent getSkeletonIdx vs ClearSkeletonCache race stress; final clear must leave cache empty.
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 80; j++ {
				_ = getSkeletonIdx(snap)
				if j%7 == 0 {
					ClearSkeletonCache()
				}
			}
		}()
	}
	wg.Wait()
	ClearSkeletonCache()
	if SkeletonCacheRetained() {
		t.Fatal("expected SkeletonCacheRetained == false after concurrent stress + ClearSkeletonCache")
	}
}

func TestSkeletonNeighborsPreNormalizedParityAndLowAlloc(t *testing.T) {
	ClearSkeletonCache()
	t.Cleanup(ClearSkeletonCache)

	g := &store.Graph{
		Nodes: map[string]*store.Node{
			"n-hub-a": {ID: "n-hub-a", Type: "project", Name: "Orchard-Main", Status: "active"},
			"n-hub-b": {ID: "n-hub-b", Type: "project", Name: "Greenhouse-West", Status: "active"},
			"n-gen":   {ID: "n-gen", Type: "system", Name: "system", Status: "active"}, // generic stop word
			"n-me":    {ID: "me", Type: "person", Name: "用户", Status: "active"},
		},
		Assertions: map[string]*store.Assertion{},
	}
	// Attach 80 neighbors (including parallel predicates, self/generic edges,
	// and overlapping neighbors shared between n-hub-a and n-hub-b).
	for i := 0; i < 80; i++ {
		nid := fmt.Sprintf("n-nb-%03d", i)
		name := fmt.Sprintf("Service-Node-%03d", i)
		g.Nodes[nid] = &store.Node{ID: nid, Type: "system", Name: name, Status: "active"}
		g.Assertions[fmt.Sprintf("a-a1-%03d", i)] = &store.Assertion{
			ID: fmt.Sprintf("a-a1-%03d", i), S: "n-hub-a", P: "depends_on", O: nid, ValidFrom: "2026-12-01", Status: "active",
		}
		// Parallel edge to same neighbor tests deduplication.
		g.Assertions[fmt.Sprintf("a-a2-%03d", i)] = &store.Assertion{
			ID: fmt.Sprintf("a-a2-%03d", i), S: "n-hub-a", P: "owns", O: nid, ValidFrom: "2026-12-02", Status: "active",
		}
		if i%2 == 0 {
			g.Assertions[fmt.Sprintf("a-b-%03d", i)] = &store.Assertion{
				ID: fmt.Sprintf("a-b-%03d", i), S: "n-hub-b", P: "depends_on", O: nid, ValidFrom: "2026-12-03", Status: "active",
			}
		}
	}
	g.Assertions["a-gen"] = &store.Assertion{ID: "a-gen", S: "n-hub-a", P: "depends_on", O: "n-gen", Status: "active"}
	g.Assertions["a-me"] = &store.Assertion{ID: "a-me", S: "n-hub-a", P: "owns", O: "me", Status: "active"}
	g.Assertions["a-cross"] = &store.Assertion{ID: "a-cross", S: "n-hub-a", P: "depends_on", O: "n-hub-b", Status: "active"}

	st := &store.State{Graph: g}
	lookup := NewSkeletonLookup(st)
	if lookup == nil {
		t.Fatal("expected non-nil SkeletonLookup")
	}

	// Single matched node: excludes generic, excludes "me", includes n-hub-b ("Greenhouse-West") first lexicographically.
	got1 := lookup.Neighbors([]string{"Orchard-Main"}, 4)
	want1 := []string{"Greenhouse-West", "Service-Node-000", "Service-Node-001", "Service-Node-002"}
	if !slices.Equal(got1, want1) {
		t.Fatalf("single-node Neighbors = %v, want %v", got1, want1)
	}

	// Self-exclusion when a neighbor name is itself passed in entityNames.
	gotSelf := lookup.Neighbors([]string{"Orchard-Main", "Greenhouse-West", "Service-Node-000"}, 4)
	wantSelf := []string{"Service-Node-001", "Service-Node-002", "Service-Node-003", "Service-Node-004"}
	if !slices.Equal(gotSelf, wantSelf) {
		t.Fatalf("multi-node self-excluded Neighbors = %v, want %v", gotSelf, wantSelf)
	}

	// Single-node fast path over an 80-neighbor (160-edge) hub must stay O(limit) allocations,
	// never re-normalizing all 160 edges per call.
	allocs := testing.AllocsPerRun(200, func() {
		res := lookup.Neighbors([]string{"Orchard-Main"}, 4)
		if len(res) != 4 {
			t.Fatalf("unexpected len %d", len(res))
		}
	})
	if allocs > 6 {
		t.Fatalf("single-node Neighbors over 160-edge hub allocated %.1f times/op, want <= 6", allocs)
	}
}
