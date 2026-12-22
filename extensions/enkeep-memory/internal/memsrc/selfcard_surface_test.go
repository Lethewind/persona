package memsrc

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func selfCardTestCoreCandidates(n int) []Candidate {
	out := make([]Candidate, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, Candidate{
			ID:     "lr-core-" + itoa(i+1),
			Text:   "[界] synthetic core rule number " + itoa(i+1) + " stays in the nucleus",
			Bucket: BucketGuardrail,
			Hard:   true,
		})
	}
	return out
}

func TestCompileSelfCardSurfaceAndExitGatePass(t *testing.T) {
	surf := CompileSelfCardSurface(SurfaceCompileInput{
		AsOfDay:        "2026-12-05",
		Lang:           "en",
		SlotInputs:     allProjectedSelfCardInputs(),
		Atlas:          selfCardAtlasFullInput(),
		CoreCandidates: selfCardTestCoreCandidates(5),
	})
	if surf.ResidentBytes > GateResidentBytesLimit {
		t.Fatalf("surface resident bytes %d > %d", surf.ResidentBytes, GateResidentBytesLimit)
	}
	if len(surf.Entries) != len(surf.SelfCard.Lines)+len(surf.CoreRules)+len(surf.Atlas.Lines) {
		t.Fatalf("entry count %d != segments %d+%d+%d", len(surf.Entries),
			len(surf.SelfCard.Lines), len(surf.CoreRules), len(surf.Atlas.Lines))
	}
	// Rank order: self card band > core band > atlas band, and entries are
	// emitted rank-descending.
	for i := 1; i < len(surf.Entries); i++ {
		if surf.Entries[i-1].Rank < surf.Entries[i].Rank {
			t.Fatalf("entries not rank-descending at %d: %d < %d", i, surf.Entries[i-1].Rank, surf.Entries[i].Rank)
		}
		if !surf.Entries[i].Standing {
			t.Fatalf("self-card surface entry %s not marked standing", surf.Entries[i].ID)
		}
	}
	if got := surf.Entries[0].ID; got != "w2:selfcard:identity.name" {
		t.Fatalf("top entry = %q, want w2:selfcard:identity.name", got)
	}
	if surf.CoreSig == "" || surf.SurfaceHash == "" {
		t.Fatal("surface must carry core signature and hash")
	}

	rep := RunExitGate(surf)
	if !rep.Pass {
		for _, c := range rep.Checks {
			if !c.Pass {
				t.Errorf("check %s failed: %s %v", c.ID, c.Message, c.Failures)
			}
		}
		t.Fatalf("gate report not passing: %+v", rep)
	}
	if rep.MapSlotValueLeaks != 0 || rep.SelfCardLabelMissing != 0 ||
		rep.ResidentRuleCount != 5 || rep.ResidentBytes > 8192 {
		t.Fatalf("report metrics wrong: %+v", rep)
	}
	b, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	var back ExitGateReport
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !back.Pass || len(back.Checks) != 4 {
		t.Fatalf("report JSON round trip wrong: %+v", back)
	}
}

func TestExitGateFailureChecks(t *testing.T) {
	// A well-formed card line whose rendered Text carries both labels (the
	// strengthened Check 4 verifies Text containment).
	goodSelfCard := &SelfCard{Lines: []SelfCardLine{{
		Slot: "identity.name", Qual: "caliber", SourceLabel: "typed · 2026-11",
		Text: "Name: Theta (caliber; typed · 2026-11)",
	}}}

	t.Run("resident bytes over cap", func(t *testing.T) {
		surf := &SelfCardSurface{
			AsOf: "2026-12-05", SelfCard: goodSelfCard,
			Atlas:         &AtlasMap{Lines: []AtlasLine{{Section: "tools", Text: "guide"}}},
			CoreRules:     selfCardTestCoreCandidates(2),
			ResidentBytes: GateResidentBytesLimit + 1,
			SegmentBytes:  [3]int{100, 200, 9000},
		}
		rep := RunExitGate(surf)
		if rep.Pass {
			t.Fatal("expected gate failure for over-budget resident set")
		}
		c := gateCheck(rep, "resident_bytes")
		if c == nil || c.Pass || c.Actual != GateResidentBytesLimit+1 || len(c.Failures) == 0 {
			t.Fatalf("resident_bytes check wrong: %+v", c)
		}
	})

	t.Run("rule count over cap", func(t *testing.T) {
		surf := &SelfCardSurface{
			AsOf: "2026-12-05", SelfCard: goodSelfCard,
			Atlas:         &AtlasMap{Lines: []AtlasLine{}},
			CoreRules:     selfCardTestCoreCandidates(GateResidentRulesLimit + 1),
			ResidentBytes: 1000,
		}
		rep := RunExitGate(surf)
		c := gateCheck(rep, "resident_rules")
		if c == nil || c.Pass || c.Actual != 16 || len(c.Failures) == 0 {
			t.Fatalf("resident_rules check wrong: %+v", c)
		}
		if rep.Pass {
			t.Fatal("gate must fail with 16 rules")
		}
	})

	t.Run("atlas slot leak", func(t *testing.T) {
		surf := &SelfCardSurface{
			AsOf:          "2026-12-05",
			SelfCard:      goodSelfCard,
			Atlas:         &AtlasMap{Lines: []AtlasLine{{Section: "timeline", Text: "2026 handle evt-synth-level-j"}}},
			CoreValues:    []CoreSlotValue{{Slot: "career.level", Value: "synth-level-j"}},
			ResidentBytes: 1000,
		}
		rep := RunExitGate(surf)
		c := gateCheck(rep, "atlas_slot_leaks")
		if c == nil || c.Pass || c.Actual != 1 || len(c.Failures) == 0 {
			t.Fatalf("atlas leak check wrong: %+v", c)
		}
		if rep.MapSlotValueLeaks != 1 || rep.Pass {
			t.Fatalf("report leak metric/pass wrong: %+v", rep)
		}
	})

	t.Run("selfcard missing labels", func(t *testing.T) {
		surf := &SelfCardSurface{
			AsOf: "2026-12-05",
			SelfCard: &SelfCard{Lines: []SelfCardLine{
				{Slot: "identity.name", Qual: "caliber", SourceLabel: "typed · 2026-11", Text: "Name: Theta (caliber; typed · 2026-11)"},
				{Slot: "career.level", Qual: "", SourceLabel: ""},
			}},
			Atlas:         &AtlasMap{Lines: []AtlasLine{}},
			ResidentBytes: 1000,
		}
		rep := RunExitGate(surf)
		c := gateCheck(rep, "selfcard_labels")
		if c == nil || c.Pass || c.Actual != 1 || len(c.Failures) == 0 {
			t.Fatalf("selfcard labels check wrong: %+v", c)
		}
		if rep.SelfCardLabelMissing != 1 || rep.Pass {
			t.Fatalf("label metric/pass wrong: %+v", rep)
		}
	})
}

func gateCheck(rep ExitGateReport, id string) *GateCheck {
	for i := range rep.Checks {
		if rep.Checks[i].ID == id {
			return &rep.Checks[i]
		}
	}
	return nil
}

func TestPageWithSelfCardPaginationAndOrder(t *testing.T) {
	stStore, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st := stStore.S
	surf := CompileSelfCardSurface(SurfaceCompileInput{
		AsOfDay:        "2026-12-05",
		Lang:           "en",
		SlotInputs:     allProjectedSelfCardInputs(),
		Atlas:          selfCardAtlasFullInput(),
		CoreCandidates: selfCardTestCoreCandidates(5),
	})

	// First page with a small limit: only the top self-card surface standing entries.
	res, _, err := HubPageWithContext(context.Background(), st, nil, nil, Params{
		Contribution: "memory", Limit: 5, AsOfDay: "2026-12-05", SelfCardSurface: surf,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Entries) != 5 || !res.HasMore || res.After == "" {
		t.Fatalf("first page = %d entries hasMore=%t after=%q", len(res.Entries), res.HasMore, res.After)
	}
	if res.StandingBytes != Core15TotalBudgetBytes {
		t.Fatalf("self-card surface page must declare standing_bytes=%d, got %d", Core15TotalBudgetBytes, res.StandingBytes)
	}
	for _, e := range res.Entries {
		if !e.Standing {
			t.Fatalf("self-card surface page entry %s not standing", e.ID)
		}
	}

	// Walk all pages with the cursor; every self-card surface entry must appear exactly once.
	// Seed the seen set with the first page already fetched above.
	seen := map[string]bool{}
	for _, e := range res.Entries {
		seen[e.ID] = true
	}
	p := Params{Contribution: "memory", Limit: 5, AsOfDay: "2026-12-05", SelfCardSurface: surf}
	p.After = res.After
	pages := 1
	for {
		r, _, err := HubPageWithContext(context.Background(), st, nil, nil, p)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for _, e := range r.Entries {
			if seen[e.ID] {
				t.Fatalf("duplicate entry across pages: %s", e.ID)
			}
			seen[e.ID] = true
		}
		if !r.HasMore {
			break
		}
		p.After = r.After
		if pages > 20 {
			t.Fatal("pagination did not terminate")
		}
	}
	if len(seen) != len(surf.Entries) {
		t.Fatalf("paginated %d unique entries, surface has %d", len(seen), len(surf.Entries))
	}
	for _, e := range surf.Entries {
		if !seen[e.ID] {
			t.Errorf("surface entry %s never reached by pagination", e.ID)
		}
	}

	// Nil self-card surface keeps the legacy path working on the same empty state.
	legacy, _, err := HubPageWithContext(context.Background(), st, nil, nil, Params{
		Contribution: "memory", Limit: 500, AsOfDay: "2026-12-05",
	})
	if err != nil {
		t.Fatalf("legacy path with nil self-card surface failed: %v", err)
	}
	if legacy.StandingBytes != 0 {
		t.Fatalf("legacy profile must leave standing_bytes unset, got %d", legacy.StandingBytes)
	}
}
