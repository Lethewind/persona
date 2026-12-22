package settle

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestWireNodeSetInlineAndSpillParity(t *testing.T) {
	// Empty set preserves non-nil empty slice semantics.
	var empty wireNodeSet
	gotEmpty, droppedEmpty := empty.sorted(wireMaxPlaces)
	if gotEmpty == nil || len(gotEmpty) != 0 || droppedEmpty {
		t.Fatalf("empty.sorted = (%#v, %v), want non-nil empty slice and dropped=false", gotEmpty, droppedEmpty)
	}

	// Single item fast path.
	var single wireNodeSet
	single.add(WirePlace{Kind: WirePlaceProject, ID: "project-maple"}, "2026-12-01")
	single.add(WirePlace{Kind: WirePlaceProject, ID: "project-maple"}, "2026-12-05")
	gotSingle, droppedSingle := single.sorted(wireMaxPlaces)
	wantSingle := []WirePlace{{Kind: WirePlaceProject, ID: "project-maple"}}
	if !reflect.DeepEqual(gotSingle, wantSingle) || droppedSingle {
		t.Fatalf("single.sorted = (%#v, %v), want (%#v, false)", gotSingle, droppedSingle, wantSingle)
	}

	// Test boundary sizes around inline capacity (8) and wireMaxPlaces (32):
	// 5 (inline), 8 (exact inline cap), 9 (first map spill), 40 (above wireMaxPlaces).
	for _, count := range []int{5, 8, 9, 40} {
		var s wireNodeSet
		s.add(WirePlace{Kind: WirePlaceProject, ID: "proj-z"}, "2026-11-01")
		s.add(WirePlace{Kind: WirePlaceSystem, ID: HubSystemPersona}, "2026-10-01")
		for i := 0; i < count; i++ {
			day := fmt.Sprintf("2026-12-%02d", (i%28)+1)
			s.add(WirePlace{Kind: WirePlaceProject, ID: fmt.Sprintf("proj-%02d", i)}, day)
		}
		// Re-add an existing node with a newer day to verify max-day update across inline/spill.
		s.add(WirePlace{Kind: WirePlaceProject, ID: "proj-z"}, "2026-12-31")
		// Re-add with an older day to verify max-day does not regress.
		s.add(WirePlace{Kind: WirePlaceProject, ID: "proj-z"}, "2026-01-01")

		got, dropped := s.sorted(wireMaxPlaces)
		if count+2 > wireMaxPlaces && !dropped {
			t.Fatalf("count=%d: expected dropped=true", count)
		}
		if count+2 <= wireMaxPlaces && dropped {
			t.Fatalf("count=%d: unexpected dropped=true", count)
		}
		if len(got) == 0 || got[0].Kind != WirePlaceSystem {
			t.Fatalf("count=%d: expected system node first, got %#v", count, got)
		}
		if got[1].ID != "proj-z" {
			t.Fatalf("count=%d: expected updated newest project proj-z at index 1, got %#v", count, got[1])
		}
	}
}

func TestProjectSpaceTrackerInlineAndSpill(t *testing.T) {
	// 4 distinct single-space projects (exact inline cap) -> multi=false.
	var tr1 projectSpaceTracker
	for i := 0; i < 4; i++ {
		tr1.note(Place{System: SystemPersona, Space: "main", Project: fmt.Sprintf("proj-%d", i)})
		tr1.note(Place{System: SystemPersona, Space: "main", Project: fmt.Sprintf("proj-%d", i)})
	}
	if tr1.multi {
		t.Fatal("expected multi=false for 4 single-space projects")
	}

	// Spill to 6 distinct single-space projects -> multi=false.
	for i := 4; i < 6; i++ {
		tr1.note(Place{System: SystemPersona, Space: "main", Project: fmt.Sprintf("proj-%d", i)})
	}
	if tr1.multi {
		t.Fatal("expected multi=false for 6 single-space projects after spill")
	}

	// Adding a second space for an already-tracked project after spill -> multi=true.
	tr1.note(Place{System: SystemPersona, Space: "work", Project: "proj-1"})
	if !tr1.multi {
		t.Fatal("expected multi=true when proj-1 appears in both main and work spaces")
	}

	// Inline multi-space detection without spilling.
	var tr2 projectSpaceTracker
	tr2.note(Place{System: SystemPersona, Space: "main", Project: "proj-alpha"})
	tr2.note(Place{System: SystemPersona, Space: "other", Project: "proj-alpha"})
	if !tr2.multi {
		t.Fatal("expected inline multi=true for proj-alpha across two spaces")
	}
}

func TestFoldForWireSmallSetParity(t *testing.T) {
	mkGroup := func(proj, day string) ClaimGroupReading {
		return ClaimGroupReading{
			Group: entry.ClaimGroup{
				K: entry.ClaimKey{Ss: entry.ClaimStated, D: true, Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: proj}}},
				U: []entry.ClaimUnit{{R: "chats/" + proj, X: []entry.ClaimUnitCoord{{I: 0, D: day + ":0"}}}},
			},
			App: Applicability{
				Place: PlaceApplicability{
					Value:     TriLimited,
					LimitedTo: []Place{{System: SystemPersona, Space: "main", Project: proj}},
					UsedAt:    []Place{{System: SystemPersona, Space: "main", Project: proj}},
				},
				Actor: ActorApplicability{Value: TriUnstated},
				Time:  TimeApplicability{Value: TriUnstated},
			},
		}
	}

	r := ClaimsReading{
		ID: "synth-fold-alloc",
		Groups: []ClaimGroupReading{
			mkGroup("project-maple", "2026-12-01"),
			mkGroup("project-cedar", "2026-12-05"),
			mkGroup("project-birch", "2026-12-10"),
		},
	}

	fast := FoldForWire(r, nil, "2026-12-14", true)
	full := FoldForWireWithFullSelfCheck(r, nil, "2026-12-14", true)
	if !reflect.DeepEqual(fast, full) {
		t.Fatalf("FoldForWire mismatch vs FoldForWireWithFullSelfCheck:\ngot:  %#v\nwant: %#v", fast, full)
	}

	// Verify shared read-only mainRootPersonaOnly map remains intact after folding.
	rSingle := ClaimsReading{
		ID: "synth-fold-main-root",
		Groups: []ClaimGroupReading{{
			Group: entry.ClaimGroup{
				K: entry.ClaimKey{Ss: entry.ClaimDefaulted},
				U: []entry.ClaimUnit{{R: "chats/single", X: []entry.ClaimUnitCoord{{I: 0, D: "2026-12-10:0"}}}},
			},
			App: Applicability{
				Place: PlaceApplicability{
					Value:           TriUnstated,
					UsedAt:          []Place{{System: SystemPersona}},
					MainRootSystems: []string{SystemPersona},
				},
				Actor: ActorApplicability{Value: TriUnstated},
				Time:  TimeApplicability{Value: TriUnstated},
			},
		}},
	}
	w := FoldForWire(rSingle, nil, "2026-12-14", true)
	if w.Where.Mode != WireModeUnstated || len(w.Where.Places) != 1 {
		t.Fatalf("unexpected fold output: %#v", w)
	}
	gotRoot := mainRootSystemSet([]string{SystemPersona})
	if len(gotRoot) != 1 || !gotRoot[SystemPersona] {
		t.Fatalf("mainRootPersonaOnly mutated: %#v", gotRoot)
	}
}

func TestFoldForWireSmallSetAllocBudget(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation limits are inflated under -race; enforced in non-race test runs")
	}

	// Inline wireNodeSet.add for <=8 nodes must perform 0 heap allocations.
	inlinePlaces := [8]WirePlace{
		{Kind: WirePlaceProject, ID: "proj-0"},
		{Kind: WirePlaceProject, ID: "proj-1"},
		{Kind: WirePlaceProject, ID: "proj-2"},
		{Kind: WirePlaceProject, ID: "proj-3"},
		{Kind: WirePlaceProject, ID: "proj-4"},
		{Kind: WirePlaceProject, ID: "proj-5"},
		{Kind: WirePlaceProject, ID: "proj-6"},
		{Kind: WirePlaceProject, ID: "proj-7"},
	}
	nodeAllocs := testing.AllocsPerRun(50, func() {
		var s wireNodeSet
		for i := range inlinePlaces {
			s.add(inlinePlaces[i], "2026-12-10")
		}
		// Re-adding existing nodes also stays inline with 0 allocations.
		s.add(inlinePlaces[3], "2026-12-12")
		if s.n != 8 || s.idx != nil {
			t.Fatalf("unexpected inline set state: n=%d spilled=%v", s.n, s.idx != nil)
		}
	})
	if nodeAllocs != 0 {
		t.Fatalf("inline wireNodeSet.add (8 nodes) allocs = %.1f, want 0", nodeAllocs)
	}

	// Single-group unstated entry with persona main-root should stay within a tight alloc budget.
	rSingle := ClaimsReading{
		ID: "synth-fold-single",
		Groups: []ClaimGroupReading{{
			Group: entry.ClaimGroup{
				K: entry.ClaimKey{Ss: entry.ClaimDefaulted},
				U: []entry.ClaimUnit{{R: "chats/single", X: []entry.ClaimUnitCoord{{I: 0, D: "2026-12-10:0"}}}},
			},
			App: Applicability{
				Place: PlaceApplicability{
					Value:           TriUnstated,
					UsedAt:          []Place{{System: SystemPersona}},
					MainRootSystems: []string{SystemPersona},
				},
				Actor: ActorApplicability{Value: TriUnstated},
				Time:  TimeApplicability{Value: TriUnstated},
			},
		}},
	}
	allocs := testing.AllocsPerRun(20, func() {
		w := FoldForWire(rSingle, nil, "2026-12-14", true)
		if w.Where.Mode != WireModeUnstated || len(w.Where.Places) != 1 {
			t.Fatalf("unexpected fold output: %#v", w)
		}
	})
	if allocs > 14 {
		t.Fatalf("single-group FoldForWire allocs = %.1f, want <= 14", allocs)
	}
}
