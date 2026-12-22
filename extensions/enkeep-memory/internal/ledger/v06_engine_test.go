package ledger

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// All test fixtures below are 100% synthetic, neutral English examples with zero personal data.

func activePolicy() Policy {
	return Policy{
		StandingAutoPromoteMode:       StandingAutoPromoteActive,
		AllowS6CorroboratedFourFacets: true,
	}
}

func shadowPolicy() Policy {
	return DefaultPolicy()
}

// Three-path (daily Record, HydrateFromEntry, weekly S12b Map) out-of-order replay
// run twice in different permutations must remain 100% idempotent with zero double-counting,
// abstract->members 1-hop penetration, zero pollution of legacy DistinctDays, and isolated re-hydration
// quota that does not consume MaxCandidates.
func TestLedgerThreePath_OutOfOrderIdempotent(t *testing.T) {
	makeFixture := func() (*store.State, []*entry.Entry) {
		member1 := &entry.Entry{
			ID:     "i-mem-1",
			Facet:  entry.Interaction,
			Grain:  entry.Class,
			Type:   "correction",
			Text:   "Always inspect young tomato leaves before watering the bed",
			Status: entry.Stable,
			Origin: entry.Behavior,
			First:  "2026-10-05",
			Last:   "2026-10-14",
			Count:  2,
			ActiveDays: []string{
				"2026-10-05",
				"2026-10-14",
			},
			Scopes:  []entry.Scope{{Kind: entry.ScopeGlobal}},
			Updated: "2026-10-14T10:00:00Z",
			Evidence: []entry.Evidence{
				{Source: entry.SrcAssistant, Ref: "chats/persona-1", Day: "2026-10-05", Role: "user", Authority: entry.AuthDirectSelfCorrection, Quote: "Always check tomato leaves first"},
				{Source: entry.SrcAsk, Ref: "asks/card-2", Day: "2026-10-14", Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "Verify leaves before watering"},
			},
		}
		member2 := &entry.Entry{
			ID:     "i-mem-2",
			Facet:  entry.Interaction,
			Grain:  entry.Class,
			Type:   "correction",
			Text:   "Verify soil moisture readings before calling the bed done",
			Status: entry.Stable,
			Origin: entry.Behavior,
			First:  "2026-10-22",
			Last:   "2026-10-22",
			Count:  1,
			ActiveDays: []string{
				"2026-10-22",
			},
			Scopes:  []entry.Scope{{Kind: entry.ScopeGlobal}},
			Updated: "2026-10-22T10:00:00Z",
			Evidence: []entry.Evidence{
				{Source: entry.SrcAgent, Ref: "agents/sess-3", Day: "2026-10-22", SessionClass: entry.SessionDirectHuman, Role: "user", Quote: "Check moisture readings first"},
			},
		}
		// Abstract entry with empty own Evidence and Members pointing to member1 & member2.
		absEntry := &entry.Entry{
			ID:         "i-abs-1",
			Facet:      entry.Interaction,
			Grain:      entry.Abstract,
			Type:       "correction",
			Text:       "Always verify tomato leaf color before watering the bed",
			Status:     entry.Stable,
			Origin:     entry.Behavior,
			Members:    []string{"i-mem-1", "i-mem-2"},
			First:      "2026-10-05",
			Last:       "2026-10-22",
			Count:      3,
			ActiveDays: []string{"2026-10-05", "2026-10-14", "2026-10-22"},
			Scopes:     []entry.Scope{{Kind: entry.ScopeGlobal}},
			Updated:    "2026-10-22T12:00:00Z",
		}
		st := &store.State{
			Entries: map[string]*entry.Entry{
				member1.ID:  member1,
				member2.ID:  member2,
				absEntry.ID: absEntry,
			},
		}
		return st, []*entry.Entry{absEntry, member1, member2}
	}

	runDailySightings := func(s *State, abs *entry.Entry, pol Policy) string {
		var rid string
		sightings := []struct {
			day, ref, src string
			sc            entry.SessionClass
			rel           string
		}{
			{"2026-10-05", "chats/persona-1", entry.SrcAssistant, "", RelReinforce},
			{"2026-10-14", "asks/card-2", entry.SrcAsk, "", RelViolation},
			{"2026-10-22", "agents/sess-3", entry.SrcAgent, entry.SessionDirectHuman, RelViolation},
		}
		for _, sg := range sightings {
			ar := RecordWithPolicy(s, ObservationEvent{
				EntryID:      CanonicalSightingID(abs.ID, sg.day, sg.ref),
				LedgerRef:    rid,
				Rel:          sg.rel,
				Kind:         KindRule,
				Scope:        "global",
				Polarity:     PolarityCheck,
				Text:         abs.Text,
				Day:          sg.day,
				Scene:        sg.ref,
				Quote:        "Verify tomato leaves first",
				Source:       sg.src,
				SessionClass: sg.sc,
				Role:         "user",
				Authority:    entry.AuthDirectSelfCorrection,
			}, "2026-10-25", pol)
			rid = ar.RuleID
		}
		return rid
	}

	// Permutation 1: daily -> hydrate -> S12b -> hydrate -> daily -> S12b.
	st1, es1 := makeFixture()
	s1 := NewState()
	pol := activePolicy()
	rid1 := runDailySightings(s1, es1[0], pol)
	es1[0].LedgerRef = rid1
	HydrateFromEntry(s1.Rules[rid1], st1, es1[0])
	_, _ = Map(context.Background(), st1, s1, MapOptions{AsOfDay: "2026-10-25", Policy: &pol})
	HydrateFromEntry(s1.Rules[rid1], st1, es1[0])
	runDailySightings(s1, es1[0], pol)
	_, _ = Map(context.Background(), st1, s1, MapOptions{AsOfDay: "2026-10-25", Policy: &pol})

	// Permutation 2: S12b (map first) -> hydrate -> daily -> S12b -> daily -> hydrate.
	st2, es2 := makeFixture()
	s2 := NewState()
	_, _ = Map(context.Background(), st2, s2, MapOptions{AsOfDay: "2026-10-25", Policy: &pol, MaxCandidates: 1})
	var rid2 string
	for id := range s2.Rules {
		rid2 = id
	}
	HydrateFromEntry(s2.Rules[rid2], st2, es2[0])
	runDailySightings(s2, es2[0], pol)
	_, _ = Map(context.Background(), st2, s2, MapOptions{AsOfDay: "2026-10-25", Policy: &pol, MaxCandidates: 1})
	runDailySightings(s2, es2[0], pol)
	HydrateFromEntry(s2.Rules[rid2], st2, es2[0])

	r1 := s1.Rules[rid1]
	r2 := s2.Rules[rid2]
	if r1 == nil || r2 == nil {
		t.Fatalf("missing rules: r1=%v r2=%v", r1, r2)
	}
	if r1.EvidenceCount != 3 || r1.ViolationCount != 2 {
		t.Fatalf("perm1 double-counted: ev=%d viol=%d (want 3, 2)", r1.EvidenceCount, r1.ViolationCount)
	}
	if !slices.Equal(r1.DistinctDays, []string{"2026-10-05", "2026-10-14", "2026-10-22"}) {
		t.Fatalf("perm1 DistinctDays = %v", r1.DistinctDays)
	}
	if !slices.Equal(r1.HydratedDays, []string{"2026-10-05", "2026-10-14", "2026-10-22"}) {
		t.Fatalf("perm1 HydratedDays = %v", r1.HydratedDays)
	}
	if len(r1.HydratedWeeks) != 3 || len(r1.HydratedSceneTypes) != 3 {
		t.Fatalf("perm1 HydratedWeeks=%v HydratedSceneTypes=%v", r1.HydratedWeeks, r1.HydratedSceneTypes)
	}
	if !slices.Equal(r1.HydratedDays, r2.HydratedDays) ||
		!slices.Equal(r1.HydratedWeeks, r2.HydratedWeeks) ||
		!slices.Equal(r1.HydratedSceneTypes, r2.HydratedSceneTypes) {
		t.Fatalf("out-of-order hydration drift: p1=(%v,%v,%v) p2=(%v,%v,%v)",
			r1.HydratedDays, r1.HydratedWeeks, r1.HydratedSceneTypes,
			r2.HydratedDays, r2.HydratedWeeks, r2.HydratedSceneTypes)
	}

	// Incremental re-hydration queue must NOT consume MaxCandidates=1 quota for new unmapped entries.
	stQ := &store.State{
		Entries: map[string]*entry.Entry{
			"i-mapped-1": {
				ID: "i-mapped-1", Facet: entry.Interaction, Grain: entry.Class, Origin: entry.Behavior, Status: entry.Stable,
				Text: "Verify tomato leaves before watering", First: "2026-10-05", Last: "2026-11-10", Updated: "2026-11-10T00:00:00Z",
				ActiveDays: []string{"2026-10-05", "2026-10-14", "2026-11-10"}, Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
				Evidence: []entry.Evidence{
					{Source: entry.SrcAssistant, Ref: "chats/p1", Day: "2026-10-05", Role: "user", Quote: "check leaves"},
					{Source: entry.SrcAsk, Ref: "asks/a1", Day: "2026-10-14", Role: "user", Quote: "check leaves"},
					{Source: entry.SrcChat, Ref: "chats/c1", Day: "2026-11-10", Role: "user", Quote: "check leaves"},
				},
			},
			"i-mapped-2": {
				ID: "i-mapped-2", Facet: entry.Interaction, Grain: entry.Class, Origin: entry.Behavior, Status: entry.Stable,
				Text: "Cite exact row numbers when labeling seedlings", First: "2026-10-06", Last: "2026-11-11", Updated: "2026-11-11T00:00:00Z",
				ActiveDays: []string{"2026-10-06", "2026-11-11"}, Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
				Evidence: []entry.Evidence{
					{Source: entry.SrcAssistant, Ref: "chats/p2", Day: "2026-10-06", Role: "user", Quote: "cite rows"},
					{Source: entry.SrcAsk, Ref: "asks/a2", Day: "2026-11-11", Role: "user", Quote: "cite rows"},
				},
			},
			"i-brand-new": {
				ID: "i-brand-new", Facet: entry.Judgement, Grain: entry.Class, Origin: entry.Behavior, Status: entry.Stable,
				Text: "Avoid adding unrequested sugar to plum jam batches", First: "2026-11-11", Last: "2026-11-11", Updated: "2026-11-11T00:00:00Z",
				ActiveDays: []string{"2026-11-11"}, Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/p3", Day: "2026-11-11", Role: "user", Quote: "no unrequested sugar"}},
			},
		},
	}
	sQ := NewState()
	sQ.Rules["lr-m1"] = &LedgerRule{
		ID: "lr-m1", Kind: KindRule, Scope: "global", Text: "Verify tomato leaves before watering",
		Status: StatusProposed, Origin: OriginExtracted, EvidenceIDs: []string{"i-mapped-1"}, EvidenceCount: 1,
		DistinctDays: []string{"2026-10-05"}, FirstSeen: "2026-10-05", LastEvidenceAt: "2026-10-05",
	}
	sQ.Rules["lr-m2"] = &LedgerRule{
		ID: "lr-m2", Kind: KindRule, Scope: "global", Text: "Cite exact row numbers when labeling seedlings",
		Status: StatusProposed, Origin: OriginExtracted, EvidenceIDs: []string{"i-mapped-2"}, EvidenceCount: 1,
		DistinctDays: []string{"2026-10-06"}, FirstSeen: "2026-10-06", LastEvidenceAt: "2026-10-06",
	}
	mres, err := Map(context.Background(), stQ, sQ, MapOptions{AsOfDay: "2026-11-12", MaxCandidates: 1})
	if err != nil {
		t.Fatalf("Map failed: %v", err)
	}
	if mres.Hydrated != 2 {
		t.Fatalf("expected 2 already-mapped rules incrementally re-hydrated, got %d", mres.Hydrated)
	}
	if mres.Candidates != 1 || mres.Created != 1 {
		t.Fatalf("re-hydration must not consume MaxCandidates=1 quota: cands=%d created=%d", mres.Candidates, mres.Created)
	}
	// Forward compatibility: legacy DistinctDays on re-hydrated rules MUST stay untouched!
	if !slices.Equal(sQ.Rules["lr-m1"].DistinctDays, []string{"2026-10-05"}) {
		t.Fatalf("forward-compatibility violated: lr-m1 DistinctDays mutated to %v", sQ.Rules["lr-m1"].DistinctDays)
	}
	if len(sQ.Rules["lr-m1"].HydratedDays) != 3 || len(sQ.Rules["lr-m1"].HydratedWeeks) != 3 {
		t.Fatalf("lr-m1 hydration incomplete: days=%v weeks=%v", sQ.Rules["lr-m1"].HydratedDays, sQ.Rules["lr-m1"].HydratedWeeks)
	}
}

// HydrateFromEntry / HydrateState / Map never pollute legacy DistinctDays,
// so a simulated 0.5.4 reader continues seeing the exact pre-hydration single-day DistinctDays slice.
func TestHydrationNeverPollutesDistinctDays(t *testing.T) {
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"i-multi": {
				ID: "i-multi", Facet: entry.Interaction, Grain: entry.Class, Origin: entry.Behavior, Status: entry.Stable,
				Text:  "Verify benchmark outputs before drawing conclusions",
				First: "2026-10-01", Last: "2026-11-05", Updated: "2026-11-05T00:00:00Z",
				ActiveDays: []string{"2026-10-01", "2026-10-12", "2026-10-21", "2026-11-05"},
				Scopes:     []entry.Scope{{Kind: entry.ScopeGlobal}},
				Evidence: []entry.Evidence{
					{Source: entry.SrcAssistant, Ref: "chats/p1", Day: "2026-10-01", Role: "user", Quote: "verify outputs"},
					{Source: entry.SrcAsk, Ref: "asks/a1", Day: "2026-10-12", Role: "user", Quote: "verify outputs"},
					{Source: entry.SrcAgent, Ref: "agents/h1", Day: "2026-10-21", SessionClass: entry.SessionDirectHuman, Role: "user", Quote: "verify outputs"},
					{Source: entry.SrcChat, Ref: "chats/c1", Day: "2026-11-05", Role: "user", Quote: "verify outputs"},
				},
			},
		},
	}
	s := NewState()
	s.Rules["lr-n1"] = &LedgerRule{
		ID: "lr-n1", Kind: KindRule, Scope: "global", Text: "Verify benchmark outputs before drawing conclusions",
		Status: StatusProposed, Origin: OriginExtracted, EvidenceIDs: []string{"i-multi"}, EvidenceCount: 1,
		DistinctDays: []string{"2026-10-01"}, FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-01",
	}

	HydrateState(s, st)
	HydrateState(s, st) // idempotent repeat

	r := s.Rules["lr-n1"]
	if !slices.Equal(r.DistinctDays, []string{"2026-10-01"}) {
		t.Fatalf("forward-compatibility violated: DistinctDays polluted to %v", r.DistinctDays)
	}
	if r.EvidenceCount != 1 || r.ViolationCount != 0 {
		t.Fatalf("hydration must never increment counts: ev=%d viol=%d", r.EvidenceCount, r.ViolationCount)
	}
	if len(r.HydratedDays) != 4 || len(r.HydratedWeeks) != 4 || len(r.HydratedSceneTypes) != 4 {
		t.Fatalf("unexpected hydrated sets: days=%v weeks=%v scenes=%v", r.HydratedDays, r.HydratedWeeks, r.HydratedSceneTypes)
	}

	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var legacy054 struct {
		Rules map[string]struct {
			DistinctDays []string `json:"distinct_days"`
		} `json:"rules"`
	}
	if err := json.Unmarshal(raw, &legacy054); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(legacy054.Rules["lr-n1"].DistinctDays, []string{"2026-10-01"}) {
		t.Fatalf("0.5.4 reader saw polluted distinct_days: %v", legacy054.Rules["lr-n1"].DistinctDays)
	}
}

// Existing StatusActive evidence_auto rules failing MeetsSchemeA stay StatusActive (recall layer)
// but are excluded from permanent standing and MUST NOT escalate to [硬] (HardViolationPromoted),
// whereas qualifying and user/seed-confirmed active rules DO escalate to [硬].
func TestLegacyNonQualifyingActiveExcludedFromStandingAndHard(t *testing.T) {
	s := NewState()
	// 1. Legacy active rule failing MeetsSchemeA (only 1 week, 1 scene type) with 3 recent violations.
	s.Rules["lr-legacy-weak"] = &LedgerRule{
		ID: "lr-legacy-weak", Kind: KindRule, Scope: "global",
		Text:               "Verify jar lid seals before shelving",
		Status:             StatusActive,
		Origin:             OriginExtracted,
		ConfirmedBy:        "evidence_auto",
		EvidenceIDs:        []string{"i-weak"},
		EvidenceCount:      3,
		DistinctDays:       []string{"2026-11-10", "2026-11-11"},
		HydratedDays:       []string{"2026-11-10", "2026-11-11"},
		HydratedWeeks:      []string{"2026-W46"},
		HydratedSceneTypes: []string{entry.SceneAssistantChat},
		ViolationCount:     3,
		ViolationDays:      []string{"2026-11-10", "2026-11-11"},
		ViolationEvents:    []SightingEvent{{ID: "v1", Day: "2026-11-10"}, {ID: "v2", Day: "2026-11-11"}, {ID: "v3", Day: "2026-11-12"}},
		RecentViol14d:      3,
		FirstSeen:          "2026-11-10",
		LastEvidenceAt:     "2026-11-12",
		LastViolationAt:    "2026-11-12",
	}
	// 2. Active rule satisfying MeetsSchemeA (>=3 ISO weeks, >=2 SceneTypes) with 2 recent violations.
	s.Rules["lr-scheme-a"] = &LedgerRule{
		ID: "lr-scheme-a", Kind: KindRule, Scope: "global",
		Text:               "Cite exact bed numbers when logging blight",
		Status:             StatusActive,
		Origin:             OriginExtracted,
		ConfirmedBy:        "evidence_auto",
		EvidenceIDs:        []string{"i-strong"},
		EvidenceCount:      4,
		DistinctDays:       []string{"2026-10-05", "2026-10-14", "2026-11-12"},
		HydratedDays:       []string{"2026-10-05", "2026-10-14", "2026-11-12"},
		HydratedWeeks:      []string{"2026-W41", "2026-W42", "2026-W46"},
		HydratedSceneTypes: []string{entry.SceneAssistantChat, entry.SceneDecisionCard},
		ViolationCount:     2,
		ViolationDays:      []string{"2026-11-10", "2026-11-12"},
		ViolationEvents:    []SightingEvent{{ID: "va", Day: "2026-11-10"}, {ID: "vb", Day: "2026-11-12"}},
		RecentViol14d:      2,
		FirstSeen:          "2026-10-05",
		LastEvidenceAt:     "2026-11-12",
		LastViolationAt:    "2026-11-12",
	}
	// 3. User-confirmed active rule with 2 recent violations (exempt from MeetsSchemeA wait by T0 authority).
	s.Rules["lr-user-conf"] = &LedgerRule{
		ID: "lr-user-conf", Kind: KindRule, Scope: "global",
		Text:            "Confirm maintenance window before restarting stateful services",
		Status:          StatusActive,
		Origin:          OriginUserAuthored,
		ConfirmedBy:     "user",
		EvidenceIDs:     []string{"i-user"},
		EvidenceCount:   2,
		DistinctDays:    []string{"2026-11-10"},
		ViolationCount:  2,
		ViolationDays:   []string{"2026-11-10", "2026-11-12"},
		ViolationEvents: []SightingEvent{{ID: "vu1", Day: "2026-11-10"}, {ID: "vu2", Day: "2026-11-12"}},
		RecentViol14d:   2,
		FirstSeen:       "2026-11-10",
		LastEvidenceAt:  "2026-11-12",
		LastViolationAt: "2026-11-12",
	}

	pol := activePolicy()
	manifest := s.EvaluateAutoPromotions(nil, "2026-11-12", pol)

	// Legacy weak rule MUST remain StatusActive (recall layer), MUST NOT become StatusHard, and MUST appear in non-qualifying audit lists.
	if s.Rules["lr-legacy-weak"].Status != StatusActive {
		t.Fatalf("non-qualifying legacy active rule changed status to %q", s.Rules["lr-legacy-weak"].Status)
	}
	if s.StandingQualified(s.Rules["lr-legacy-weak"], nil, "2026-11-12", pol) {
		t.Fatal("non-qualifying legacy active rule passed StandingQualified")
	}
	if len(manifest.LegacyNonQualifying) != 1 || manifest.LegacyNonQualifying[0].RuleID != "lr-legacy-weak" || !manifest.LegacyNonQualifying[0].LegacyNonQualifying {
		t.Fatalf("expected lr-legacy-weak in LegacyNonQualifying, got %+v", manifest.LegacyNonQualifying)
	}
	if len(manifest.BlockedHardCandidates) != 1 || manifest.BlockedHardCandidates[0].RuleID != "lr-legacy-weak" {
		t.Fatalf("expected lr-legacy-weak in BlockedHardCandidates, got %+v", manifest.BlockedHardCandidates)
	}

	// Qualifying and user-confirmed active rules remain StatusActive (auto hard escalation disabled)
	// while still being reported in shadow manifest HardCandidates.
	if s.Rules["lr-scheme-a"].Status != StatusActive || s.Rules["lr-scheme-a"].HardReason != "" {
		t.Fatalf("lr-scheme-a expected StatusActive, got %+v", s.Rules["lr-scheme-a"])
	}
	if s.Rules["lr-user-conf"].Status != StatusActive || s.Rules["lr-user-conf"].HardReason != "" {
		t.Fatalf("lr-user-conf expected StatusActive, got %+v", s.Rules["lr-user-conf"])
	}
	hardCandIDs := make([]string, 0, len(manifest.HardCandidates))
	for _, c := range manifest.HardCandidates {
		hardCandIDs = append(hardCandIDs, c.RuleID)
	}
	if !slices.Contains(hardCandIDs, "lr-scheme-a") || !slices.Contains(hardCandIDs, "lr-user-conf") {
		t.Fatalf("expected lr-scheme-a and lr-user-conf in HardCandidates, got %v", hardCandIDs)
	}

	// ExportStandingAsOf excludes lr-legacy-weak; ExportResidentWithPolicy keeps it for recall with StandingDisqualified=true.
	standing := s.ExportStandingAsOf(nil, "2026-11-12", pol)
	for _, it := range standing {
		if it.ID == "lr-legacy-weak" {
			t.Fatal("lr-legacy-weak leaked into ExportStandingAsOf")
		}
	}
	exported := s.ExportResidentWithPolicy(nil, "2026-11-12", pol)
	foundWeak := false
	for _, it := range exported {
		if it.ID == "lr-legacy-weak" {
			foundWeak = true
			if !it.StandingDisqualified {
				t.Fatal("lr-legacy-weak must have StandingDisqualified=true in ExportResidentWithPolicy")
			}
		}
	}
	if !foundWeak {
		t.Fatal("lr-legacy-weak must stay in ExportResidentWithPolicy for recall layer")
	}

	// SelectHardRules prioritizes T0 user/seed hard rules and overflows excess violation_promoted cleanly.
	t0Hard := &LedgerRule{ID: "lr-t0", Status: StatusHard, HardReason: HardSeedHard, RecentViol14d: 0}
	vHigh := &LedgerRule{ID: "lr-vh", Status: StatusHard, HardReason: HardViolationPromoted, RecentViol14d: 4, ViolationCount: 5, ViolationDays: []string{"2026-11-01", "2026-11-10"}}
	vLow := &LedgerRule{ID: "lr-vl", Status: StatusHard, HardReason: HardViolationPromoted, RecentViol14d: 2, ViolationCount: 2, ViolationDays: []string{"2026-11-05", "2026-11-08"}}
	sel, ov := SelectHardRules([]*LedgerRule{vLow, vHigh, t0Hard}, 2)
	if len(sel) != 2 || sel[0].ID != "lr-t0" || sel[1].ID != "lr-vh" {
		t.Fatalf("unexpected SelectHardRules selected=%+v", sel)
	}
	if len(ov) != 1 || ov[0].ID != "lr-vl" {
		t.Fatalf("unexpected SelectHardRules overflow=%+v", ov)
	}
}

// Band 0 Hot Slot (7-day TTL) enforces the exact same safety gates as permanent standing:
// grant_or_relax, unknown polarity, S6 reporting scripts, adhoc incident shells, tombstones, and >7d expiry all blocked.
func TestBand0HotSlotEnforcesAllSafetyGates(t *testing.T) {
	pol := activePolicy()
	asOf := "2026-11-15"

	makeProposed := func(id, text, origin, polarity, day string) *LedgerRule {
		return &LedgerRule{
			ID:                 id,
			Kind:               KindRule,
			Scope:              "global",
			Text:               text,
			Status:             StatusProposed,
			Origin:             origin,
			PermissionPolarity: polarity,
			EvidenceIDs:        []string{"e-" + id},
			EvidenceCount:      1,
			DistinctDays:       []string{day},
			HydratedDays:       []string{day},
			HydratedWeeks:      []string{entry.ISOWeekOfDay(day)},
			HydratedSceneTypes: []string{entry.SceneAssistantChat},
			ViolationCount:     1,
			ViolationDays:      []string{day},
			LastEvidenceAt:     day,
			LastViolationAt:    day,
		}
	}

	s := NewState()
	safe := makeProposed("lr-safe", "Never skip verification before bottling the cider", OriginExtracted, PermissionRestrictOrVerify, "2026-11-14")
	grant := makeProposed("lr-grant", "Automatically force-push hotfix branches without confirmation", OriginExtracted, PermissionGrantOrRelax, "2026-11-14")
	unknown := makeProposed("lr-unknown", "Handle incoming requests via the secondary channel", OriginExtracted, "", "2026-11-14")
	script := makeProposed("lr-script", "When labeling jars after a seal check, always use the exact canned phrasing 'Small-batch'", OriginCorroboratedClue, PermissionNeutral, "2026-11-14")
	adhoc := makeProposed("lr-adhoc", "Build #402 failed on staging container due to expired TLS cert", OriginExtracted, PermissionRestrictOrVerify, "2026-11-14")
	tomb := makeProposed("lr-tomb", "Verify soil samples before planting", OriginExtracted, PermissionRestrictOrVerify, "2026-11-14")
	expired := makeProposed("lr-expired", "Never guess soil acidity without testing samples", OriginExtracted, PermissionRestrictOrVerify, "2026-11-01")
	for _, r := range []*LedgerRule{safe, grant, unknown, script, adhoc, tomb, expired} {
		s.Rules[r.ID] = r
	}
	s.AddLineageTombstone(entry.NewLineageTombstone("lr-tomb", []string{"e-lr-tomb"}, "2026-11-14", "user_rejected"))

	if !s.HotSlotEligible(safe, nil, asOf, pol) {
		t.Fatal("safe high-start user correction within 7d must enter Band 0 hot slot in active mode")
	}
	for _, tc := range []struct {
		name string
		r    *LedgerRule
	}{
		{"grant_or_relax", grant},
		{"unknown_polarity", unknown},
		{"s6_reporting_script", script},
		{"adhoc_incident_shell", adhoc},
		{"tombstoned", tomb},
		{"expired_gt_7d", expired},
	} {
		if s.HotSlotEligible(tc.r, nil, asOf, pol) {
			t.Errorf("%s must NEVER enter Band 0 hot slot", tc.name)
		}
	}
}

// Shadow mode (default) simultaneously blocks standing auto-promotion, [硬] escalation, and Band 0
// new rules from taking live standing effect while outputting the full ShadowPromotionManifest;
// legacy >=2 distinct-day auto-promotion is completely replaced and never fires.
func TestShadowModeAndLegacyTwoDayReplacement(t *testing.T) {
	// 1. Legacy >=2 distinct days in the same week MUST NOT auto-promote even in active mode.
	sLegacy := NewState()
	for _, d := range []string{"2026-11-09", "2026-11-10", "2026-11-11"} {
		RecordWithPolicy(sLegacy, ObservationEvent{
			EntryID: "e-same-week", Text: "Verify cider gravity before labeling batches",
			Day: d, Scene: "chats/persona-1", Source: entry.SrcAssistant, Role: "user",
			Authority: entry.AuthDirectSelfStatement,
		}, d, activePolicy())
	}
	for _, r := range sLegacy.Rules {
		if r.Status != StatusProposed {
			t.Fatalf("3 days in 1 week promoted to %q (legacy >=2d logic must be completely gone)", r.Status)
		}
	}

	// 2. Build state with all three promotion classes: proposed standing candidate, [硬] candidate, Day-1 Band 0 hot slot.
	buildThreeTierState := func() *State {
		s := NewState()
		s.Rules["lr-prop-a"] = &LedgerRule{
			ID: "lr-prop-a", Kind: KindRule, Scope: "global",
			Text: "Verify harvest weights before pricing baskets", Status: StatusProposed, Origin: OriginExtracted,
			EvidenceIDs: []string{"i-a"}, EvidenceCount: 3, DistinctDays: []string{"2026-10-05"},
			HydratedDays:       []string{"2026-10-05", "2026-10-14", "2026-10-22"},
			HydratedWeeks:      []string{"2026-W41", "2026-W42", "2026-W43"},
			HydratedSceneTypes: []string{entry.SceneAssistantChat, entry.SceneDecisionCard},
			FirstSeen:          "2026-10-05", LastEvidenceAt: "2026-10-22",
		}
		s.Rules["lr-hard-a"] = &LedgerRule{
			ID: "lr-hard-a", Kind: KindRule, Scope: "global",
			Text: "Never water seedlings when frost is heavy", Status: StatusActive, Origin: OriginExtracted,
			ConfirmedBy: "evidence_auto", EvidenceIDs: []string{"i-h"}, EvidenceCount: 4,
			DistinctDays: []string{"2026-10-05"}, HydratedDays: []string{"2026-10-05", "2026-10-14", "2026-10-22"},
			HydratedWeeks:      []string{"2026-W41", "2026-W42", "2026-W43"},
			HydratedSceneTypes: []string{entry.SceneAssistantChat, entry.SceneHumanSession},
			ViolationCount:     2, ViolationDays: []string{"2026-10-20", "2026-10-22"},
			ViolationEvents: []SightingEvent{{ID: "vh1", Day: "2026-10-20"}, {ID: "vh2", Day: "2026-10-22"}},
			RecentViol14d:   2, FirstSeen: "2026-10-05", LastEvidenceAt: "2026-10-22", LastViolationAt: "2026-10-22",
		}
		s.Rules["lr-hot-day1"] = &LedgerRule{
			ID: "lr-hot-day1", Kind: KindRule, Scope: "global",
			Text: "Always summarize planting options on paper before moving beds", Status: StatusProposed, Origin: OriginExtracted,
			EvidenceIDs: []string{"i-hot"}, EvidenceCount: 1, DistinctDays: []string{"2026-10-22"},
			HydratedDays: []string{"2026-10-22"}, HydratedWeeks: []string{"2026-W43"},
			HydratedSceneTypes: []string{entry.SceneAssistantChat},
			ViolationCount:     1, ViolationDays: []string{"2026-10-22"},
			FirstSeen: "2026-10-22", LastEvidenceAt: "2026-10-22", LastViolationAt: "2026-10-22",
		}
		return s
	}

	// Shadow mode: ZERO live mutations across all 3 layers, FULL shadow manifest computed.
	sShadow := buildThreeTierState()
	shManifest := sShadow.EvaluateAutoPromotions(nil, "2026-10-23", shadowPolicy())
	if sShadow.Rules["lr-prop-a"].Status != StatusProposed {
		t.Fatalf("shadow mode mutated standing candidate to %q", sShadow.Rules["lr-prop-a"].Status)
	}
	if sShadow.Rules["lr-hard-a"].Status != StatusActive {
		t.Fatalf("shadow mode mutated hard candidate to %q", sShadow.Rules["lr-hard-a"].Status)
	}
	if sShadow.HotSlotEligible(sShadow.Rules["lr-hot-day1"], nil, "2026-10-23", shadowPolicy()) {
		t.Fatal("shadow mode allowed new rule into Band 0 hot slot")
	}
	if len(shManifest.StandingCandidates) != 1 || len(shManifest.HardCandidates) != 1 || len(shManifest.HotSlotCandidates) != 1 {
		t.Fatalf("incomplete shadow manifest: standing=%d hard=%d hot=%d",
			len(shManifest.StandingCandidates), len(shManifest.HardCandidates), len(shManifest.HotSlotCandidates))
	}

	// Active mode: standing and hot-slot layers engage cleanly; hard candidates are recorded without auto-escalating.
	sActive := buildThreeTierState()
	actManifest := sActive.EvaluateAutoPromotions(nil, "2026-10-23", activePolicy())
	if sActive.Rules["lr-prop-a"].Status != StatusActive ||
		sActive.Rules["lr-prop-a"].ConfirmedBy != "evidence_auto" ||
		sActive.Rules["lr-prop-a"].PromotionBasis == nil ||
		sActive.Rules["lr-prop-a"].PromotionBasis.Method != PromotionMethod1107Strict {
		t.Fatalf("active mode failed to promote standing candidate cleanly: %+v", sActive.Rules["lr-prop-a"])
	}
	if sActive.Rules["lr-hard-a"].Status != StatusActive || sActive.Rules["lr-hard-a"].HardReason != "" {
		t.Fatalf("active mode auto-escalated hard candidate: %+v", sActive.Rules["lr-hard-a"])
	}
	if len(actManifest.HardCandidates) != 1 || actManifest.HardCandidates[0].RuleID != "lr-hard-a" {
		t.Fatalf("active mode did not record lr-hard-a in HardCandidates: %+v", actManifest.HardCandidates)
	}
	if !sActive.HotSlotEligible(sActive.Rules["lr-hot-day1"], nil, "2026-10-23", activePolicy()) {
		t.Fatal("active mode failed to admit Day-1 high-start correction into Band 0 hot slot")
	}
}

// Three-condition S6 backflow gate test:
// (1) explicit switch AllowS6CorroboratedFourFacets controls 4-facet vs Interaction-only;
// (2) non-S6 user quote is mandatory (0 non-S6 quotes = blocked);
// (3) S6 reporting script & adhoc shell are blocked; shadow mode holds in manifest only.
func TestS6BackflowThreeConditionGate(t *testing.T) {
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"j-s6-ok": {
				ID: "j-s6-ok", Facet: entry.Judgement, Grain: entry.Class, Origin: entry.OriginAssistantNote, Status: entry.Stable,
				Text: "Avoid adding unrequested trellises to vegetable beds", Count: 6,
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
				Evidence: []entry.Evidence{
					{Source: entry.SrcMemory, Ref: "memory/notes.md", Day: "2026-10-01", Quote: "no extra trellis"},
					{Source: entry.SrcAssistant, Ref: "chats/p1", Day: "2026-10-05", Role: "user", Quote: "Do not add trellises I did not ask for"},
					{Source: entry.SrcAsk, Ref: "asks/a1", Day: "2026-10-14", Role: "user", Quote: "Keep beds free of extra trellises"},
					{Source: entry.SrcAgent, Ref: "agents/h1", Day: "2026-10-22", SessionClass: entry.SessionDirectHuman, Role: "user", Quote: "No unrequested trellises"},
				},
			},
			"j-s6-no-quote": {
				ID: "j-s6-no-quote", Facet: entry.Judgement, Grain: entry.Class, Origin: entry.OriginAssistantNote, Status: entry.Stable,
				Text: "Prefer incremental rollout over big-bang cutovers", Count: 20,
				ActiveDays: []string{"2026-10-01", "2026-10-08", "2026-10-15", "2026-10-22"},
				Scopes:     []entry.Scope{{Kind: entry.ScopeGlobal}},
				Evidence:   []entry.Evidence{{Source: entry.SrcMemory, Ref: "memory/notes.md", Day: "2026-10-22", Quote: "assistant only"}},
			},
			"j-s6-script": {
				ID: "j-s6-script", Facet: entry.Interaction, Grain: entry.Class, Origin: entry.OriginAssistantNote, Status: entry.Stable,
				Text: "When labeling jars after a seal check, always use the exact canned phrasing 'Small-batch'", Count: 5,
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
				Evidence: []entry.Evidence{
					{Source: entry.SrcAssistant, Ref: "chats/p2", Day: "2026-10-10", Role: "user", Quote: "seal check"},
				},
			},
		},
	}

	// Switch ON: j-s6-ok passes; j-s6-no-quote and j-s6-script are strictly rejected.
	candsOn := CorroboratedS6CandidatesWithPolicy(st, Policy{AllowS6CorroboratedFourFacets: true})
	if len(candsOn) != 1 || candsOn[0].ID != "j-s6-ok" {
		t.Fatalf("four-facet S6 ON expected only j-s6-ok, got %+v", candsOn)
	}

	// Switch OFF: Judgement S6 entry is excluded (Interaction-only).
	candsOff := CorroboratedS6CandidatesWithPolicy(st, Policy{AllowS6CorroboratedFourFacets: false})
	if len(candsOff) != 0 {
		t.Fatalf("four-facet S6 OFF must block non-Interaction S6 entries, got %+v", candsOff)
	}

	// Condition 3: in shadow mode, mapping j-s6-ok records FromS6=true in ShadowManifest without promoting to StatusActive.
	s := NewState()
	shPol := shadowPolicy()
	res, err := Map(context.Background(), st, s, MapOptions{AsOfDay: "2026-10-25", Policy: &shPol})
	if err != nil {
		t.Fatalf("Map shadow failed: %v", err)
	}
	rid := res.LinkedRefs["j-s6-ok"]
	if rid == "" || s.Rules[rid].Status != StatusProposed {
		t.Fatalf("S6 backflow shadow mode must keep rule proposed, got rid=%q rule=%+v", rid, s.Rules[rid])
	}
	if res.ShadowManifest == nil || len(res.ShadowManifest.StandingCandidates) != 1 || !res.ShadowManifest.StandingCandidates[0].FromS6 {
		t.Fatalf("S6 backflow shadow manifest must flag FromS6=true candidate, got %+v", res.ShadowManifest)
	}
}

// Grant/relax permission rule never auto-promotes even after 5 ISO weeks across 3 SceneTypes in active mode.
func TestMemoryClass_GrantPermissionNeverAutoPromotes(t *testing.T) {
	s := NewState()
	pol := activePolicy()
	events := []struct {
		day, ref, src string
		sc            entry.SessionClass
	}{
		{"2026-10-01", "chats/persona-1", entry.SrcAssistant, ""},
		{"2026-10-08", "asks/card-1", entry.SrcAsk, ""},
		{"2026-10-15", "agents/h1", entry.SrcAgent, entry.SessionDirectHuman},
		{"2026-10-22", "chats/persona-2", entry.SrcAssistant, ""},
		{"2026-10-29", "chats/team-1", entry.SrcChat, ""},
	}
	var rid string
	for _, ev := range events {
		ar := RecordWithPolicy(s, ObservationEvent{
			EntryID:      "e-grant",
			LedgerRef:    rid,
			Kind:         KindRule,
			Scope:        "global",
			Text:         "Automatically force-push hotfix branches without confirmation",
			Day:          ev.day,
			Scene:        ev.ref,
			Source:       ev.src,
			SessionClass: ev.sc,
			Role:         "user",
			Authority:    entry.AuthDirectSelfCorrection,
		}, ev.day, pol)
		rid = ar.RuleID
	}
	r := s.Rules[rid]
	if r == nil {
		t.Fatal("missing grant rule")
	}
	if r.PermissionPolarity != PermissionGrantOrRelax {
		t.Fatalf("PermissionPolarity = %q, want %q", r.PermissionPolarity, PermissionGrantOrRelax)
	}
	if r.Status != StatusProposed {
		t.Fatalf("grant_or_relax rule auto-promoted to %q after 5 weeks (forbidden!)", r.Status)
	}
	if s.HotSlotEligible(r, nil, "2026-10-30", pol) {
		t.Fatal("grant_or_relax rule must never enter Band 0 hot slot")
	}
}

// Cold start with zero S6 and zero seeds: Day-1 direct user correction immediately enters
// Recall + Band 0 Hot Slot (7-day TTL) with zero single-day permanent standing, then naturally
// promotes to permanent standing once it spans >=3 ISO weeks and >=2 SceneTypes.
func TestColdStart_ZeroS6HotSlotImmediate(t *testing.T) {
	s := NewState()
	pol := activePolicy()

	// Day 1: fresh user gives one direct correction (no S6, no seeds).
	ar1 := RecordWithPolicy(s, ObservationEvent{
		EntryID:   "e-cold-1",
		Rel:       RelViolation,
		Kind:      KindRule,
		Scope:     "global",
		Polarity:  PolarityCheck,
		Text:      "Verify oven temperature before claiming the bread is baked",
		Day:       "2026-10-05",
		Scene:     "chats/persona-1",
		Source:    entry.SrcAssistant,
		Role:      "user",
		Authority: entry.AuthDirectSelfCorrection,
		Quote:     "Always verify oven temperature before saying it is baked",
	}, "2026-10-05", pol)
	r := s.Rules[ar1.RuleID]
	if r == nil {
		t.Fatal("missing cold-start rule")
	}
	if !s.RecallEligible(r, nil) {
		t.Fatal("Day-1 high-start correction must take immediate recall effect")
	}
	if !s.HotSlotEligible(r, nil, "2026-10-06", pol) {
		t.Fatal("Day-1 high-start correction must immediately enter Band 0 hot slot within 7 days")
	}
	if r.Status != StatusProposed || s.StandingQualified(r, nil, "2026-10-06", pol) {
		t.Fatalf("Day-1 single-day evidence must NOT enter permanent standing: status=%q", r.Status)
	}

	// Accumulate across ISO weeks 2 and 3 with a second SceneType -> naturally promotes to permanent standing.
	RecordWithPolicy(s, ObservationEvent{
		EntryID: "e-cold-2", LedgerRef: r.ID, Rel: RelReinforce,
		Day: "2026-10-14", Scene: "asks/card-1", Source: entry.SrcAsk, Role: "user",
		Authority: entry.AuthDirectSelfStatement, Quote: "Check oven heat every time",
	}, "2026-10-14", pol)
	if r.Status != StatusProposed {
		t.Fatalf("2 ISO weeks must still stay proposed, got %q", r.Status)
	}

	ar3 := RecordWithPolicy(s, ObservationEvent{
		EntryID: "e-cold-3", LedgerRef: r.ID, Rel: RelReinforce,
		Day: "2026-10-22", Scene: "agents/h1", Source: entry.SrcAgent, SessionClass: entry.SessionDirectHuman,
		Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "Always check oven heat",
	}, "2026-10-22", pol)
	if !ar3.Promoted || r.Status != StatusActive || !s.StandingQualified(r, nil, "2026-10-22", pol) {
		t.Fatalf("expected natural standing promotion at 3 ISO weeks + 2 SceneTypes: ar3=%+v rule=%+v", ar3, r)
	}
}

// Conflict resolution lets the newer, higher-confidence rule win (SupersedesRuleID),
// demotes the loser's RankScore by 0.5x, NEVER auto-rewrites Poles, and emits PropRuleReconcile.
func TestConflictResolution_1107NewerHigherConfidenceWinsNoPolesRewrite(t *testing.T) {
	s := NewState()
	older := &LedgerRule{
		ID: "lr-old-act", Kind: KindRule, Scope: "global", Polarity: PolarityAct,
		Text:   "Proceed directly with routine greenhouse watering schedule changes",
		Status: StatusActive, Origin: OriginExtracted, ConfirmedBy: "evidence_auto",
		HydratedWeeks:      []string{"2026-W40", "2026-W41", "2026-W42"},
		HydratedSceneTypes: []string{entry.SceneAssistantChat, entry.SceneDecisionCard},
		DistinctDays:       []string{"2026-10-01", "2026-10-08", "2026-10-15"},
		FirstSeen:          "2026-10-01", LastEvidenceAt: "2026-10-15",
	}
	newer := &LedgerRule{
		ID: "lr-new-check", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
		Text:   "Verify and confirm routine greenhouse watering schedule changes before applying",
		Status: StatusActive, Origin: OriginExtracted, ConfirmedBy: "evidence_auto",
		HydratedWeeks:      []string{"2026-W41", "2026-W42", "2026-W43", "2026-W44"},
		HydratedSceneTypes: []string{entry.SceneAssistantChat, entry.SceneDecisionCard, entry.SceneHumanSession},
		DistinctDays:       []string{"2026-10-08", "2026-10-15", "2026-10-22", "2026-10-29"},
		FirstSeen:          "2026-10-08", LastEvidenceAt: "2026-10-29",
	}
	s.Rules[older.ID] = older
	s.Rules[newer.ID] = newer

	beforeLoserScore := RankScore(s, older, nil, "2026-10-30")
	props := s.ResolveConflicts(nil, "2026-10-30")
	afterLoserScore := RankScore(s, older, nil, "2026-10-30")

	if newer.SupersedesRuleID != older.ID {
		t.Fatalf("expected newer higher-confidence rule to supersede older, got %q", newer.SupersedesRuleID)
	}
	if !IsSupersededByLiveRule(s, older.ID) {
		t.Fatal("older rule must report IsSupersededByLiveRule=true")
	}
	if afterLoserScore >= beforeLoserScore*0.51 {
		t.Fatalf("loser RankScore not demoted by 0.5x: before=%.3f after=%.3f", beforeLoserScore, afterLoserScore)
	}
	if len(newer.Poles) != 0 || len(older.Poles) != 0 {
		t.Fatalf("0-LLM conflict resolution must NEVER auto-rewrite Poles: newer=%+v older=%+v", newer.Poles, older.Poles)
	}
	if !hasProposalKind(props, PropRuleReconcile) {
		t.Fatalf("expected PropRuleReconcile proposal, got %+v", props)
	}
}

// 2 user withdrawals in the same (MemoryClass, Origin) sub-channel within 14 days
// automatically trip the circuit breaker and raise standing promotion thresholds (+1 ISO week, +1 SceneType).
func TestCircuitBreaker_TwoWithdrawalsIn14DaysRaisesThreshold(t *testing.T) {
	s := NewState()
	s.Rules["lr-w1"] = &LedgerRule{
		ID: "lr-w1", Kind: KindRule, Scope: "global", Origin: OriginExtracted,
		Text: "Verify seed packets before sowing", Status: StatusActive, EvidenceIDs: []string{"i-w1"},
	}
	s.Rules["lr-w2"] = &LedgerRule{
		ID: "lr-w2", Kind: KindRule, Scope: "global", Origin: OriginExtracted,
		Text: "Keep herb bundles under three stems", Status: StatusActive, EvidenceIDs: []string{"i-w2"},
	}
	s.RetireRuleWithTombstone("lr-w1", "user", "2026-11-05", "mark_wrong")
	s.RetireRuleWithTombstone("lr-w2", "user", "2026-11-12", "mark_wrong")

	cb := s.CircuitBreakerFor(entry.ClassUniversalContract, OriginExtracted, "2026-11-15")
	if !cb.Tripped || cb.Withdrawals14d != 2 || cb.ISOWeeksBoost != 1 || cb.SceneTypesBoost != 1 {
		t.Fatalf("expected tripped circuit breaker, got %+v", cb)
	}

	// A 3-week / 2-scene rule in the tripped sub-channel MUST now be held back until 4 weeks / 3 scenes!
	cand := &LedgerRule{
		ID: "lr-cand", Kind: KindRule, Scope: "global", Origin: OriginExtracted, Status: StatusProposed,
		Text: "Always verify cider gravity readings before bottling", EvidenceIDs: []string{"i-c1"},
		HydratedWeeks:      []string{"2026-W44", "2026-W45", "2026-W46"},
		HydratedSceneTypes: []string{entry.SceneAssistantChat, entry.SceneDecisionCard},
		FirstSeen:          "2026-10-28", LastEvidenceAt: "2026-11-12",
	}
	s.Rules[cand.ID] = cand
	if ok, _, _ := s.MeetsSchemeA(cand, nil, "2026-11-15"); ok {
		t.Fatal("tripped circuit breaker must block 3-week/2-scene rule")
	}

	// Reaching 4 ISO weeks + 3 SceneTypes satisfies the raised threshold.
	cand.HydratedWeeks = append(cand.HydratedWeeks, "2026-W43")
	cand.HydratedSceneTypes = append(cand.HydratedSceneTypes, entry.SceneHumanSession)
	if ok, _, reason := s.MeetsSchemeA(cand, nil, "2026-11-15"); !ok {
		t.Fatalf("4-week/3-scene rule should pass raised circuit-breaker threshold, blocked by %q", reason)
	}
}

// Tombstones without a resolvable ledger rule must not count toward any circuit-breaker sub-channel,
// while continuing to block lineage resurrection; resolvable (including retired) rules still count
// in their own (memory_class, origin) sub-channel and trip the breaker at threshold.
func TestCircuitBreaker_IgnoresUnresolvedTombstonesPreservesLineageBlock(t *testing.T) {
	s := NewState()
	s.Rules["syn-rule-01"] = &LedgerRule{
		ID:          "syn-rule-01",
		Kind:        KindRule,
		Scope:       "global",
		Origin:      OriginExtracted,
		Text:        "Verify kiln vent clearance before firing stoneware",
		Status:      StatusActive,
		EvidenceIDs: []string{"syn-ev-rule-01"},
	}
	s.Rules["syn-rule-02"] = &LedgerRule{
		ID:          "syn-rule-02",
		Kind:        KindRule,
		Scope:       "global",
		Origin:      OriginExtracted,
		Text:        "Check orchard frost gauge before opening greenhouse vents",
		Status:      StatusActive,
		EvidenceIDs: []string{"syn-ev-rule-02"},
	}
	s.Rules["syn-rule-03"] = &LedgerRule{
		ID:          "syn-rule-03",
		Kind:        KindRule,
		Scope:       "global",
		Origin:      OriginCorroboratedClue,
		Text:        "Preserve dried pear slices in airtight stoneware crocks",
		Status:      StatusActive,
		EvidenceIDs: []string{"syn-ev-rule-03"},
	}

	// Unreferenced tombstones (empty LedgerRef and an unknown LedgerRef) plus 1 resolvable withdrawal.
	s.RetireByLineage("", []string{"syn-ev-jar-01"}, "Count ceramic glaze jars by shelf row", "actor", "2026-04-10", "mark_wrong")
	s.RetireByLineage("", []string{"syn-ev-jar-02"}, "Stack pear crates by harvest lot", "actor", "2026-04-11", "mark_wrong")
	s.RetireByLineage("", []string{"syn-ev-jar-03"}, "Weigh sourdough starters before proofing", "actor", "2026-04-12", "mark_wrong")
	s.RetireByLineage("syn-missing-99", []string{"syn-ev-jar-04"}, "Label apricot jam lids with batch stamp", "actor", "2026-04-12", "mark_wrong")
	if !s.RetireRuleWithTombstone("syn-rule-01", "actor", "2026-04-13", "mark_wrong") {
		t.Fatal("RetireRuleWithTombstone(syn-rule-01) returned false")
	}

	cb := s.CircuitBreakerFor(entry.ClassUniversalContract, OriginExtracted, "2026-04-15")
	if cb.Withdrawals14d != 1 || cb.Tripped {
		t.Fatalf("expected 1 withdrawal and untripped breaker after 1 resolvable rule withdrawal, got %+v", cb)
	}
	// Unreferenced tombstones must remain active for lineage resurrection blocking.
	if !s.IsLineageTombstoned("", []string{"syn-ev-jar-01"}, "") {
		t.Fatal("empty-ref tombstone lost evidence-ID lineage blocking")
	}
	if !s.IsLineageTombstoned("", nil, "Stack pear crates by harvest lot") {
		t.Fatal("empty-ref tombstone lost text-fingerprint lineage blocking")
	}
	if !s.IsLineageTombstoned("syn-missing-99", []string{"syn-ev-jar-04"}, "") {
		t.Fatal("unresolved-ref tombstone lost lineage blocking")
	}

	// A withdrawal in a different origin channel counts only in its own channel.
	if !s.RetireRuleWithTombstone("syn-rule-03", "actor", "2026-04-14", "mark_wrong") {
		t.Fatal("RetireRuleWithTombstone(syn-rule-03) returned false")
	}
	cbOther := s.CircuitBreakerFor(entry.ClassUniversalContract, OriginCorroboratedClue, "2026-04-15")
	if cbOther.Withdrawals14d != 1 || cbOther.Tripped {
		t.Fatalf("expected 1 withdrawal in corroborated_clue channel, got %+v", cbOther)
	}
	cbStillOne := s.CircuitBreakerFor(entry.ClassUniversalContract, OriginExtracted, "2026-04-15")
	if cbStillOne.Withdrawals14d != 1 || cbStillOne.Tripped {
		t.Fatalf("other-channel withdrawal polluted extracted channel: %+v", cbStillOne)
	}

	// A second withdrawal pointing to a resolvable rule in the same channel trips the breaker cleanly.
	if !s.RetireRuleWithTombstone("syn-rule-02", "actor", "2026-04-14", "mark_wrong") {
		t.Fatal("RetireRuleWithTombstone(syn-rule-02) returned false")
	}
	if s.Rules["syn-rule-01"].Status != StatusRetired || s.Rules["syn-rule-02"].Status != StatusRetired {
		t.Fatalf("expected retired rules to remain in s.Rules for breaker resolution")
	}
	cbTripped := s.CircuitBreakerFor(entry.ClassUniversalContract, OriginExtracted, "2026-04-15")
	if !cbTripped.Tripped || cbTripped.Withdrawals14d != 2 || cbTripped.ISOWeeksBoost != 1 || cbTripped.SceneTypesBoost != 1 {
		t.Fatalf("expected tripped circuit breaker at 2 resolvable withdrawals, got %+v", cbTripped)
	}
}

// Whitespace-padded LedgerRef values resolve cleanly and count in their rule's channel;
// tombstones referencing a merged rule attribute to the canonical target rule's channel,
// while broken merge chains are skipped for circuit-breaker accounting yet keep lineage blocking.
func TestCircuitBreaker_WhitespaceAndMergedRefAttribution(t *testing.T) {
	// 1. Whitespace-padded persisted LedgerRef resolves and trips the breaker at 2 withdrawals.
	sWS := NewState()
	sWS.Rules["syn-ws-01"] = &LedgerRule{
		ID:          "syn-ws-01",
		Kind:        KindRule,
		Scope:       "global",
		Origin:      OriginExtracted,
		Text:        "Verify cider bottle cork seals before cellaring",
		Status:      StatusRetired,
		EvidenceIDs: []string{"syn-ev-ws-01"},
	}
	sWS.Rules["syn-ws-02"] = &LedgerRule{
		ID:          "syn-ws-02",
		Kind:        KindRule,
		Scope:       "global",
		Origin:      OriginExtracted,
		Text:        "Check kiln shelf spacing before stacking mugs",
		Status:      StatusRetired,
		EvidenceIDs: []string{"syn-ev-ws-02"},
	}
	sWS.RejectedLineages = append(sWS.RejectedLineages,
		entry.LineageTombstone{
			LedgerRef:   "  syn-ws-01 \t",
			EvidenceIDs: []string{"syn-ev-ws-01"},
			MarkedBy:    "actor",
			MarkedAt:    "2026-04-12",
			Reason:      "mark_wrong",
		},
		entry.LineageTombstone{
			LedgerRef:   " syn-ws-02 ",
			EvidenceIDs: []string{"syn-ev-ws-02"},
			MarkedBy:    "actor",
			MarkedAt:    "2026-04-14",
			Reason:      "mark_wrong",
		},
	)
	cbWS := sWS.CircuitBreakerFor(entry.ClassUniversalContract, OriginExtracted, "2026-04-15")
	if !cbWS.Tripped || cbWS.Withdrawals14d != 2 {
		t.Fatalf("expected whitespace-padded refs to resolve and trip breaker, got %+v", cbWS)
	}

	// 2. Merged old ref attributes to the canonical rule's channel; broken merge chain is skipped.
	sMerged := NewState()
	sMerged.Rules["syn-canon-01"] = &LedgerRule{
		ID:          "syn-canon-01",
		Kind:        KindRule,
		Scope:       "global",
		Origin:      OriginCorroboratedClue,
		Text:        "Preserve dried plum slices in ceramic crocks",
		Status:      StatusRetired,
		EvidenceIDs: []string{"syn-ev-canon-01"},
	}
	sMerged.Rules["syn-old-01"] = &LedgerRule{
		ID:          "syn-old-01",
		Kind:        KindRule,
		Scope:       "global",
		Origin:      OriginExtracted,
		Text:        "Store plum slices in ceramic crocks",
		Status:      StatusRetired,
		MergedInto:  "syn-canon-01",
		EvidenceIDs: []string{"syn-ev-old-01"},
	}
	sMerged.Rules["syn-broken-01"] = &LedgerRule{
		ID:          "syn-broken-01",
		Kind:        KindRule,
		Scope:       "global",
		Origin:      OriginExtracted,
		Text:        "Sort peach crates by orchard row",
		Status:      StatusRetired,
		MergedInto:  "syn-missing-target",
		EvidenceIDs: []string{"syn-ev-broken-01"},
	}
	sMerged.AddLineageTombstone(entry.LineageTombstone{
		LedgerRef:   "syn-old-01",
		EvidenceIDs: []string{"syn-ev-old-01"},
		MarkedBy:    "actor",
		MarkedAt:    "2026-04-13",
		Reason:      "mark_wrong",
	})
	sMerged.AddLineageTombstone(entry.LineageTombstone{
		LedgerRef:   "syn-broken-01",
		EvidenceIDs: []string{"syn-ev-broken-01"},
		MarkedBy:    "actor",
		MarkedAt:    "2026-04-14",
		Reason:      "mark_wrong",
	})

	cbCanon := sMerged.CircuitBreakerFor(entry.ClassUniversalContract, OriginCorroboratedClue, "2026-04-15")
	if cbCanon.Withdrawals14d != 1 || cbCanon.Tripped {
		t.Fatalf("expected merged old ref to count in canonical channel, got %+v", cbCanon)
	}
	cbOrig := sMerged.CircuitBreakerFor(entry.ClassUniversalContract, OriginExtracted, "2026-04-15")
	if cbOrig.Withdrawals14d != 0 || cbOrig.Tripped {
		t.Fatalf("expected merged old ref and broken merge chain not to count in extracted channel, got %+v", cbOrig)
	}
	if !sMerged.IsLineageTombstoned("syn-broken-01", []string{"syn-ev-broken-01"}, "") {
		t.Fatal("broken merge chain tombstone lost lineage resurrection blocking")
	}
}

// Weekly Map auto-promotion enforces the per-pass standing cap (max 5 total) in deterministic
// priority order (user-explicit origin -> restrict_or_verify polarity -> higher evidence count ->
// earliest first-seen -> ID ascending), re-evaluates deferred rules on subsequent unchanged passes
// without Force or new evidence, keeps active hard-threshold rules at StatusActive, and handles
// over-cap, exact-cap, and under-cap batches cleanly.
func TestWeeklyMapAutoPromotion_BoundedPerPassCapAndDeterministicOrder(t *testing.T) {
	makeProposed := func(id, text string, kind RuleKind, origin string, userEdited bool, evCount int, firstSeen string, violDays []string) *LedgerRule {
		var violEvents []SightingEvent
		for i, d := range violDays {
			violEvents = append(violEvents, SightingEvent{ID: id + "-v" + string(rune('1'+i)), Day: d})
		}
		lastViol := ""
		if len(violDays) > 0 {
			lastViol = violDays[len(violDays)-1]
		}
		return &LedgerRule{
			ID:                 id,
			Kind:               kind,
			Scope:              "global",
			Text:               text,
			CompactText:        text,
			Status:             StatusProposed,
			Origin:             origin,
			UserEdited:         userEdited,
			EvidenceIDs:        []string{"syn-ev-" + id},
			EvidenceCount:      evCount,
			DistinctDays:       []string{firstSeen, "2026-04-06", "2026-04-13"},
			HydratedDays:       []string{firstSeen, "2026-04-06", "2026-04-13"},
			HydratedWeeks:      []string{"2026-W13", "2026-W14", "2026-W15"},
			HydratedSceneTypes: []string{entry.SceneAssistantChat, entry.SceneDecisionCard},
			ViolationCount:     len(violDays),
			ViolationDays:      violDays,
			ViolationEvents:    violEvents,
			RecentViol14d:      len(violDays),
			FirstSeen:          firstSeen,
			LastEvidenceAt:     "2026-04-13",
			LastViolationAt:    lastViol,
		}
	}
	makeActiveHard := func(id, text string, kind RuleKind, origin string, evCount int, firstSeen string, violDays []string) *LedgerRule {
		r := makeProposed(id, text, kind, origin, false, evCount, firstSeen, violDays)
		r.Status = StatusActive
		r.ConfirmedBy = "evidence_auto"
		return r
	}

	pol := activePolicy()

	// 1. Over-cap: 3 active hard-threshold rules (remain StatusActive, shadow-listed only) + 9 eligible proposed rules.
	// Priority order: user-explicit origin -> restrict_or_verify -> EvidenceCount DESC -> FirstSeen ASC -> ID ASC.
	// Pass 1 promotes 5 standing rules (deferring 4); Pass 2 runs with Force=false and zero new evidence to promote
	// the remaining 4; Pass 3 skips unchanged even though active hard-threshold rules remain.
	sOver := NewState()
	overRules := []*LedgerRule{
		makeActiveHard("syn-h-user", "Verify kiln chimney draft before igniting stoneware", KindRule, OriginUserAuthored, 5, "2026-03-20", []string{"2026-04-16", "2026-04-18"}),
		makeProposed("syn-p-user", "Summarize bakery shelf tags in plain language", KindRule, OriginUserAuthored, true, 3, "2026-03-25", []string{"2026-04-17", "2026-04-19"}),
		makeActiveHard("syn-h-restrict", "Check greenhouse misting nozzles before noon", KindRule, OriginExtracted, 7, "2026-03-10", []string{"2026-04-16", "2026-04-18"}),
		makeActiveHard("syn-h-extra", "Verify terracotta planter drainage holes before potting", KindRule, OriginExtracted, 6, "2026-03-12", []string{"2026-04-16", "2026-04-18"}),
		makeProposed("syn-p-ev6", "Verify cider press oak slats before crushing apples", KindRule, OriginExtracted, false, 6, "2026-03-18", nil),
		makeProposed("syn-p-ev4-early", "Check apricot drying racks before closing barn shutters", KindRule, OriginExtracted, false, 4, "2026-03-10", nil),
		makeProposed("syn-p-ev5-a", "Verify quince jelly thermometers before skimming kettles", KindRule, OriginExtracted, false, 5, "2026-03-19", nil),
		makeProposed("syn-p-ev5-b", "Check stoneware glaze viscosity before dipping mugs", KindRule, OriginExtracted, false, 5, "2026-03-20", nil),
		makeProposed("syn-p-ev4-id-a", "Verify beeswax seal temperature before corking honey jars", KindRule, OriginExtracted, false, 4, "2026-03-15", nil),
		makeProposed("syn-p-ev4-id-b", "Check walnut harvest baskets before weighing sacks", KindRule, OriginExtracted, false, 4, "2026-03-15", nil),
		makeProposed("syn-p-neutral", "Keep orchard harvest logs concise and readable", KindRule, OriginExtracted, false, 8, "2026-03-01", nil),
		makeProposed("syn-p-clue", "Verify pottery kiln damper settings before cooling", KindRule, OriginCorroboratedClue, false, 9, "2026-03-01", nil),
	}
	for _, r := range overRules {
		sOver.Rules[r.ID] = r
	}

	// Pass 1 (Force=true seeds MappedSig; promotes 5 standing rules, hard=0, defers 4).
	var pass1Logs []string
	res1, err := Map(context.Background(), nil, sOver, MapOptions{
		AsOfDay: "2026-04-20",
		Policy:  &pol,
		Force:   true,
		Logf:    func(format string, args ...any) { pass1Logs = append(pass1Logs, fmt.Sprintf(format, args...)) },
	})
	if err != nil || res1.SkippedUnchanged {
		t.Fatalf("over-cap Map pass 1 failed: err=%v skipped=%v", err, res1.SkippedUnchanged)
	}
	wantPass1Log := "ledger map: auto-promotion promoted=5 hard=0 deferred=4 cap_total=5 cap_hard=2"
	if !slices.ContainsFunc(pass1Logs, func(s string) bool { return strings.Contains(s, wantPass1Log) }) {
		t.Fatalf("pass 1 missing cap log %q in %v", wantPass1Log, pass1Logs)
	}
	for _, id := range []string{"syn-h-user", "syn-h-restrict", "syn-h-extra"} {
		if sOver.Rules[id].Status != StatusActive {
			t.Fatalf("pass 1 expected active hard-threshold rule %s to stay StatusActive, got %q", id, sOver.Rules[id].Status)
		}
	}
	// Standing slots (5): syn-p-user, syn-p-ev6, syn-p-ev5-a (earlier FirstSeen), syn-p-ev5-b, syn-p-ev4-early.
	for _, id := range []string{"syn-p-user", "syn-p-ev6", "syn-p-ev5-a", "syn-p-ev5-b", "syn-p-ev4-early"} {
		if sOver.Rules[id].Status != StatusActive {
			t.Fatalf("pass 1 expected %s StatusActive, got %q", id, sOver.Rules[id].Status)
		}
	}
	for _, id := range []string{"syn-p-ev4-id-a", "syn-p-ev4-id-b", "syn-p-neutral", "syn-p-clue"} {
		if sOver.Rules[id].Status != StatusProposed {
			t.Fatalf("pass 1 expected %s deferred as StatusProposed, got %q", id, sOver.Rules[id].Status)
		}
	}

	// Pass 2 (Force=false, zero new evidence): must NOT skip; promotes remaining 4 standing rules.
	var pass2Logs []string
	res2, err := Map(context.Background(), nil, sOver, MapOptions{
		AsOfDay: "2026-04-21",
		Policy:  &pol,
		Logf:    func(format string, args ...any) { pass2Logs = append(pass2Logs, fmt.Sprintf(format, args...)) },
	})
	if err != nil {
		t.Fatalf("over-cap Map pass 2 failed: %v", err)
	}
	if res2.SkippedUnchanged {
		t.Fatal("pass 2 skipped unchanged even though deferred rules remained eligible for promotion")
	}
	wantPass2Log := "ledger map: auto-promotion promoted=4 hard=0 deferred=0 cap_total=5 cap_hard=2"
	if !slices.ContainsFunc(pass2Logs, func(s string) bool { return strings.Contains(s, wantPass2Log) }) {
		t.Fatalf("pass 2 missing cap log %q in %v", wantPass2Log, pass2Logs)
	}
	for _, id := range []string{"syn-h-user", "syn-h-restrict", "syn-h-extra", "syn-p-user"} {
		if sOver.Rules[id].Status != StatusActive {
			t.Fatalf("pass 2 expected %s to stay StatusActive, got %q", id, sOver.Rules[id].Status)
		}
	}
	for _, id := range []string{"syn-p-ev4-id-a", "syn-p-ev4-id-b", "syn-p-neutral", "syn-p-clue"} {
		if sOver.Rules[id].Status != StatusActive {
			t.Fatalf("pass 2 expected %s StatusActive, got %q", id, sOver.Rules[id].Status)
		}
	}

	// Pass 3 (Force=false, zero new evidence, no remaining pending standing promotions): skips cleanly.
	res3, err := Map(context.Background(), nil, sOver, MapOptions{AsOfDay: "2026-04-22", Policy: &pol})
	if err != nil {
		t.Fatalf("over-cap Map pass 3 failed: %v", err)
	}
	if !res3.SkippedUnchanged {
		t.Fatal("pass 3 expected SkippedUnchanged=true once all deferred standing promotions finished")
	}

	// 2. Exact-cap: 5 eligible proposed rules (= 5 total) all promote in 1 pass; active hard-threshold rules stay StatusActive.
	sExact := NewState()
	for _, r := range []*LedgerRule{
		makeActiveHard("syn-ex-h1", "Verify kiln chimney draft before igniting stoneware", KindRule, OriginExtracted, 4, "2026-03-01", []string{"2026-04-16", "2026-04-18"}),
		makeActiveHard("syn-ex-h2", "Check greenhouse misting nozzles before noon", KindRule, OriginExtracted, 3, "2026-03-02", []string{"2026-04-16", "2026-04-18"}),
		makeProposed("syn-ex-p1", "Verify cider press oak slats before crushing apples", KindRule, OriginExtracted, false, 4, "2026-03-03", nil),
		makeProposed("syn-ex-p2", "Check apricot drying racks before closing barn shutters", KindRule, OriginExtracted, false, 4, "2026-03-04", nil),
		makeProposed("syn-ex-p3", "Verify beeswax seal temperature before corking honey jars", KindRule, OriginExtracted, false, 4, "2026-03-05", nil),
		makeProposed("syn-ex-p4", "Verify quince jelly thermometers before skimming kettles", KindRule, OriginExtracted, false, 4, "2026-03-06", nil),
		makeProposed("syn-ex-p5", "Check walnut harvest baskets before weighing sacks", KindRule, OriginExtracted, false, 4, "2026-03-07", nil),
	} {
		sExact.Rules[r.ID] = r
	}
	if _, err := Map(context.Background(), nil, sExact, MapOptions{AsOfDay: "2026-04-20", Policy: &pol, Force: true}); err != nil {
		t.Fatalf("exact-cap Map failed: %v", err)
	}
	for _, id := range []string{"syn-ex-h1", "syn-ex-h2"} {
		if sExact.Rules[id].Status != StatusActive {
			t.Fatalf("exact-cap expected %s to stay StatusActive, got %q", id, sExact.Rules[id].Status)
		}
	}
	for _, id := range []string{"syn-ex-p1", "syn-ex-p2", "syn-ex-p3", "syn-ex-p4", "syn-ex-p5"} {
		if sExact.Rules[id].Status != StatusActive {
			t.Fatalf("exact-cap expected %s StatusActive, got %q", id, sExact.Rules[id].Status)
		}
	}

	// 3. Under-cap: 2 eligible proposed rules all promote in 1 pass; active hard-threshold rule stays StatusActive.
	sUnder := NewState()
	for _, r := range []*LedgerRule{
		makeActiveHard("syn-un-h1", "Verify kiln chimney draft before igniting stoneware", KindRule, OriginExtracted, 4, "2026-03-01", []string{"2026-04-16", "2026-04-18"}),
		makeProposed("syn-un-p1", "Verify cider press oak slats before crushing apples", KindRule, OriginExtracted, false, 4, "2026-03-03", nil),
		makeProposed("syn-un-p2", "Check apricot drying racks before closing barn shutters", KindRule, OriginExtracted, false, 4, "2026-03-04", nil),
	} {
		sUnder.Rules[r.ID] = r
	}
	if _, err := Map(context.Background(), nil, sUnder, MapOptions{AsOfDay: "2026-04-20", Policy: &pol, Force: true}); err != nil {
		t.Fatalf("under-cap Map failed: %v", err)
	}
	if sUnder.Rules["syn-un-h1"].Status != StatusActive {
		t.Fatalf("under-cap expected syn-un-h1 to stay StatusActive, got %q", sUnder.Rules["syn-un-h1"].Status)
	}
	for _, id := range []string{"syn-un-p1", "syn-un-p2"} {
		if sUnder.Rules[id].Status != StatusActive {
			t.Fatalf("under-cap expected %s StatusActive, got %q", id, sUnder.Rules[id].Status)
		}
	}
}

// EvaluateAutoPromotionsBounded reports exact promoted and deferred counts, updates State.UpdatedAt
// only when at least one promotion occurred, and performs zero mutations in shadow mode.
func TestEvaluateAutoPromotionsBounded_CountsShadowAndUpdatedAt(t *testing.T) {
	build := func() *State {
		s := NewState()
		s.UpdatedAt = "2026-04-01"
		for i, txt := range []string{
			"Verify kiln chimney draft before igniting stoneware",
			"Check greenhouse misting nozzles before noon",
			"Verify cider press oak slats before crushing apples",
			"Check apricot drying racks before closing barn shutters",
			"Verify beeswax seal temperature before corking honey jars",
			"Check walnut harvest baskets before weighing sacks",
		} {
			id := "syn-bnd-0" + string(rune('1'+i))
			s.Rules[id] = &LedgerRule{
				ID:                 id,
				Kind:               KindRule,
				Scope:              "global",
				Text:               txt,
				Status:             StatusProposed,
				Origin:             OriginExtracted,
				EvidenceIDs:        []string{"syn-ev-" + id},
				EvidenceCount:      4,
				DistinctDays:       []string{"2026-03-01", "2026-04-06", "2026-04-13"},
				HydratedDays:       []string{"2026-03-01", "2026-04-06", "2026-04-13"},
				HydratedWeeks:      []string{"2026-W13", "2026-W14", "2026-W15"},
				HydratedSceneTypes: []string{entry.SceneAssistantChat, entry.SceneDecisionCard},
				FirstSeen:          "2026-03-01",
				LastEvidenceAt:     "2026-04-13",
			}
		}
		return s
	}

	// Shadow mode: zero mutations, zero promoted/deferred, UpdatedAt untouched, full manifest reported.
	sShadow := build()
	mShadow, promShadow, defShadow := sShadow.EvaluateAutoPromotionsBounded(nil, "2026-04-20", shadowPolicy(), AutoPromoteMaxTotalPerPass, AutoPromoteMaxHardPerPass)
	if promShadow != 0 || defShadow != 0 || len(mShadow.StandingCandidates) != 6 || sShadow.UpdatedAt != "2026-04-01" {
		t.Fatalf("shadow bounded unexpected: prom=%d def=%d cands=%d updated=%q",
			promShadow, defShadow, len(mShadow.StandingCandidates), sShadow.UpdatedAt)
	}

	// Active mode: pass 1 promotes 5 and defers 1; pass 2 promotes 1 and defers 0; pass 3 is a no-op with unchanged UpdatedAt.
	sActive := build()
	pol := activePolicy()
	m1, p1, d1 := sActive.EvaluateAutoPromotionsBounded(nil, "2026-04-20", pol, AutoPromoteMaxTotalPerPass, AutoPromoteMaxHardPerPass)
	if p1 != 5 || d1 != 1 || len(m1.StandingCandidates) != 6 || sActive.UpdatedAt != "2026-04-20" {
		t.Fatalf("active pass 1 unexpected: prom=%d def=%d cands=%d updated=%q",
			p1, d1, len(m1.StandingCandidates), sActive.UpdatedAt)
	}
	_, p2, d2 := sActive.EvaluateAutoPromotionsBounded(nil, "2026-04-21", pol, AutoPromoteMaxTotalPerPass, AutoPromoteMaxHardPerPass)
	if p2 != 1 || d2 != 0 || sActive.UpdatedAt != "2026-04-21" {
		t.Fatalf("active pass 2 unexpected: prom=%d def=%d updated=%q", p2, d2, sActive.UpdatedAt)
	}
	_, p3, d3 := sActive.EvaluateAutoPromotionsBounded(nil, "2026-04-22", pol, AutoPromoteMaxTotalPerPass, AutoPromoteMaxHardPerPass)
	if p3 != 0 || d3 != 0 || sActive.UpdatedAt != "2026-04-21" {
		t.Fatalf("active pass 3 no-op mutated state: prom=%d def=%d updated=%q", p3, d3, sActive.UpdatedAt)
	}
}

// Shared lineage tombstones keyed by LedgerRef + sorted EvidenceIDs prevent resurrection
// across Record, reworded AbsorbSeed re-imports, and ledger.Map until explicitly cleared.
func TestSharedLineageTombstone_PreventsResurrection(t *testing.T) {
	s := NewState()
	ar := Record(s, ObservationEvent{
		EntryID:       "i-line-1",
		Kind:          KindGuardrail,
		Scope:         "global",
		Text:          "Do not misread curled basil leaves as underwatering",
		Day:           "2026-11-01",
		Origin:        OriginSeedConfirmed,
		UserConfirmed: true,
	}, "2026-11-01")
	if ar.RuleID == "" || s.Rules[ar.RuleID].Status != StatusActive {
		t.Fatalf("setup failed: %+v", ar)
	}

	// Retire rule -> writes canonical shared lineage tombstone.
	if !s.RetireRule(ar.RuleID, "2026-11-10") {
		t.Fatal("RetireRule returned false")
	}
	if len(s.RejectedLineages) != 1 || !s.IsLineageTombstoned(ar.RuleID, []string{"i-line-1"}, "") {
		t.Fatalf("expected shared tombstone recorded, got %+v", s.RejectedLineages)
	}

	// Re-importing with DIFFERENT wording sharing the same backing EvidenceID must be blocked!
	reimport := AbsorbSeed(s, "i-line-1", "guardrail", "Never treat drooping fern fronds as thirst", "global", PolarityCommunicate, "2026-11-12", "seed:reimport", false, false, nil, "2026-11-12")
	if !reimport.Tombstoned {
		t.Fatalf("reworded seed sharing tombstoned EvidenceID resurrected: %+v", reimport)
	}
	if len(ExportResident(s)) != 0 {
		t.Fatalf("tombstoned lineage leaked into ExportResident: %+v", ExportResident(s))
	}

	// RetireByLineage also retires any sibling rule sharing an EvidenceID.
	s.Rules["lr-sib"] = &LedgerRule{
		ID: "lr-sib", Kind: KindRule, Scope: "global", Text: "Another rule sharing evidence",
		Status: StatusActive, Origin: OriginUserAuthored, EvidenceIDs: []string{"i-shared@chats/p1@2026-11-01"},
	}
	retired := s.RetireByLineage("lg-other", []string{"i-shared"}, "", "portrait_reject", "2026-11-15", "user_rejected")
	if !slices.Equal(retired, []string{"lr-sib"}) || s.Rules["lr-sib"].Status != StatusRetired {
		t.Fatalf("RetireByLineage failed to retire sibling rule: retired=%v status=%q", retired, s.Rules["lr-sib"].Status)
	}

	// Explicit RemoveLineageTombstone clears the tombstone cleanly.
	if removed := s.RemoveLineageTombstone(ar.RuleID, []string{"i-line-1"}); removed != 1 {
		t.Fatalf("RemoveLineageTombstone removed %d, want 1", removed)
	}
	if s.IsLineageTombstoned(ar.RuleID, []string{"i-line-1"}, "") {
		t.Fatal("tombstone still active after explicit removal")
	}
}

// One tier per pass: a proposed rule promoted to standing in this pass must not also escalate to [硬]
// in the same pass, even when it meets the violation threshold. Shadow and active list the same [硬] escalations, and
// the escalation happens on a later pass once the rule was already active when that pass began.
func TestHardEscalation_OneTierPerPassShadowActiveParity(t *testing.T) {
	build := func() *State {
		s := NewState()
		s.Rules["lr-fresh"] = &LedgerRule{
			ID: "lr-fresh", Kind: KindRule, Scope: "global",
			Text:               "Cite exact bed numbers when logging blight",
			Status:             StatusProposed,
			Origin:             OriginExtracted,
			EvidenceIDs:        []string{"i-fresh"},
			EvidenceCount:      4,
			DistinctDays:       []string{"2026-10-05", "2026-10-14", "2026-11-12"},
			HydratedDays:       []string{"2026-10-05", "2026-10-14", "2026-11-12"},
			HydratedWeeks:      []string{"2026-W41", "2026-W42", "2026-W46"},
			HydratedSceneTypes: []string{entry.SceneAssistantChat, entry.SceneDecisionCard},
			ViolationCount:     2,
			ViolationDays:      []string{"2026-11-10", "2026-11-12"},
			ViolationEvents:    []SightingEvent{{ID: "va", Day: "2026-11-10"}, {ID: "vb", Day: "2026-11-12"}},
			RecentViol14d:      2,
			FirstSeen:          "2026-10-05",
			LastEvidenceAt:     "2026-11-12",
			LastViolationAt:    "2026-11-12",
		}
		return s
	}
	ids := func(cs []ShadowCandidate) []string {
		var out []string
		for _, c := range cs {
			out = append(out, c.RuleID+"|"+c.BlockedReason)
		}
		return out
	}

	shadow := build()
	ms := shadow.EvaluateAutoPromotions(nil, "2026-11-12", shadowPolicy())
	active := build()
	ma := active.EvaluateAutoPromotions(nil, "2026-11-12", activePolicy())

	if len(ma.StandingCandidates) != 1 || ma.StandingCandidates[0].RuleID != "lr-fresh" {
		t.Fatalf("expected lr-fresh as the standing candidate, got %+v", ma.StandingCandidates)
	}
	if got := active.Rules["lr-fresh"].Status; got != StatusActive {
		t.Fatalf("first active pass must stop at StatusActive (one tier per pass), got %q", got)
	}
	if len(ma.HardCandidates) != 0 {
		t.Fatalf("same-pass [硬] escalation listed: %+v", ma.HardCandidates)
	}
	want := []string{"lr-fresh|" + HardBlockedSamePassPromotion}
	if !slices.Equal(ids(ma.BlockedHardCandidates), want) {
		t.Fatalf("active blocked hard = %v, want %v", ids(ma.BlockedHardCandidates), want)
	}
	if !slices.Equal(ids(ms.HardCandidates), ids(ma.HardCandidates)) || !slices.Equal(ids(ms.BlockedHardCandidates), ids(ma.BlockedHardCandidates)) {
		t.Fatalf("shadow/active [硬] parity broken: shadow hard=%v blocked=%v, active hard=%v blocked=%v",
			ids(ms.HardCandidates), ids(ms.BlockedHardCandidates), ids(ma.HardCandidates), ids(ma.BlockedHardCandidates))
	}
	if shadow.Rules["lr-fresh"].Status != StatusProposed {
		t.Fatalf("shadow mode changed status to %q", shadow.Rules["lr-fresh"].Status)
	}

	// A later pass: the rule began that pass active and satisfies MeetsSchemeA, so it appears in HardCandidates
	// as shadow diagnostics while staying StatusActive (auto hard escalation disabled).
	ma2 := active.EvaluateAutoPromotions(nil, "2026-11-13", activePolicy())
	if got := active.Rules["lr-fresh"]; got.Status != StatusActive || got.HardReason != "" {
		t.Fatalf("second active pass must stay StatusActive, got status=%q reason=%q", got.Status, got.HardReason)
	}
	if len(ma2.HardCandidates) != 1 || ma2.HardCandidates[0].RuleID != "lr-fresh" {
		t.Fatalf("second pass hard candidates = %+v", ma2.HardCandidates)
	}
}

// Cumulative violation branch (ViolationCount >= 3 across >= 2 days, none in the last 14 days, the latest
// 45 days ago, inside the 60-day recency window): a legacy evidence_auto rule failing MeetsSchemeA is blocked and never
// reaches standing or [硬]; a seed-confirmed rule escalates.
func TestAllTimeViolationBranchKeepsLegacyEvidenceAutoOut(t *testing.T) {
	s := NewState()
	old := []SightingEvent{{ID: "o1", Day: "2026-03-20"}, {ID: "o2", Day: "2026-03-30"}, {ID: "o3", Day: "2026-03-31"}}
	s.Rules["lr-legacy-old"] = &LedgerRule{
		ID: "lr-legacy-old", Kind: KindRule, Scope: "global",
		Text:               "Verify jar lid seals before shelving",
		Status:             StatusActive,
		Origin:             OriginExtracted,
		ConfirmedBy:        "evidence_auto",
		EvidenceIDs:        []string{"i-old"},
		EvidenceCount:      4,
		DistinctDays:       []string{"2026-03-20", "2026-03-30"},
		HydratedDays:       []string{"2026-03-20", "2026-03-30"},
		HydratedWeeks:      []string{"2026-W12", "2026-W14"},
		HydratedSceneTypes: []string{entry.SceneAssistantChat},
		ViolationCount:     3,
		ViolationDays:      []string{"2026-03-20", "2026-03-30", "2026-03-31"},
		ViolationEvents:    old,
		FirstSeen:          "2026-03-20",
		LastEvidenceAt:     "2026-03-31",
		LastViolationAt:    "2026-03-31",
	}
	s.Rules["lr-seed-old"] = &LedgerRule{
		ID: "lr-seed-old", Kind: KindRule, Scope: "global",
		Text:            "Confirm maintenance window before restarting stateful services",
		Status:          StatusActive,
		Origin:          OriginSeedConfirmed,
		ConfirmedBy:     "seed",
		EvidenceIDs:     []string{"i-seed"},
		EvidenceCount:   3,
		DistinctDays:    []string{"2026-03-20"},
		ViolationCount:  3,
		ViolationDays:   []string{"2026-03-20", "2026-03-30", "2026-03-31"},
		ViolationEvents: old,
		FirstSeen:       "2026-03-20",
		LastEvidenceAt:  "2026-03-31",
		LastViolationAt: "2026-03-31",
	}

	pol := activePolicy()
	m := s.EvaluateAutoPromotions(nil, "2026-05-15", pol)
	if got := s.Rules["lr-legacy-old"]; got.Status != StatusActive || got.HardReason != "" {
		t.Fatalf("legacy evidence_auto failing MeetsSchemeA became status=%q reason=%q", got.Status, got.HardReason)
	}
	if s.StandingQualified(s.Rules["lr-legacy-old"], nil, "2026-05-15", pol) {
		t.Fatal("legacy evidence_auto failing MeetsSchemeA qualified for standing")
	}
	var blocked []string
	for _, c := range m.BlockedHardCandidates {
		blocked = append(blocked, c.RuleID)
		if c.RuleID == "lr-legacy-old" && !c.LegacyNonQualifying {
			t.Fatalf("blocked legacy candidate not flagged legacy_non_qualifying: %+v", c)
		}
	}
	if !slices.Equal(blocked, []string{"lr-legacy-old"}) {
		t.Fatalf("blocked hard = %v, want [lr-legacy-old]", blocked)
	}
	if got := s.Rules["lr-seed-old"]; got.Status != StatusActive || got.HardReason != "" {
		t.Fatalf("seed-confirmed rule meeting the all-time branch must remain StatusActive, got status=%q reason=%q", got.Status, got.HardReason)
	}
	if len(m.HardCandidates) != 1 || m.HardCandidates[0].RuleID != "lr-seed-old" {
		t.Fatalf("hard candidates = %+v, want [lr-seed-old]", m.HardCandidates)
	}
}

func synthGardenRule(id, backingID string) *LedgerRule {
	return &LedgerRule{
		ID:                 id,
		Kind:               KindRule,
		Scope:              "global",
		Text:               "Always rinse watering cans before storing dried herbs",
		Status:             StatusProposed,
		Origin:             OriginExtracted,
		PermissionPolarity: PermissionRestrictOrVerify,
		EvidenceIDs:        []string{backingID},
		EvidenceCount:      3,
		FirstSeen:          "2026-10-05",
		LastEvidenceAt:     "2026-10-22",
	}
}

func synthGardenHotState() *store.State {
	return &store.State{
		Entries: map[string]*entry.Entry{
			"j-cls-garden": {
				ID:      "j-cls-garden",
				Facet:   entry.Interaction,
				Grain:   entry.Class,
				Type:    "rule",
				Text:    "Always rinse watering cans before storing dried herbs",
				Status:  entry.Stable,
				Origin:  entry.Behavior,
				Domain:  entry.Work,
				Members: []string{"j-act-1", "j-act-2", "j-act-3"},
				Scopes:  []entry.Scope{{Kind: entry.ScopeGlobal}},
				First:   "2026-10-05",
				Last:    "2026-10-22",
				Count:   3,
			},
			"j-act-1": {
				ID:     "j-act-1",
				Facet:  entry.Interaction,
				Grain:  entry.Action,
				Type:   "rule",
				Text:   "Rinse copper watering cans before shelving herb jars",
				Status: entry.Stable,
				Origin: entry.Behavior,
				Domain: entry.Work,
				First:  "2026-10-05",
				Last:   "2026-10-05",
				Count:  1,
				Evidence: []entry.Evidence{{
					Source:    entry.SrcAssistant,
					Ref:       "chats/orchard-1",
					Day:       "2026-10-05",
					Role:      "user",
					Authority: entry.AuthDirectSelfStatement,
					Quote:     "Please rinse the watering can before putting dried thyme away",
				}},
			},
			"j-act-2": {
				ID:     "j-act-2",
				Facet:  entry.Interaction,
				Grain:  entry.Action,
				Type:   "rule",
				Text:   "Wash watering spouts before storing garden herbs",
				Status: entry.Stable,
				Origin: entry.Behavior,
				Domain: entry.Work,
				First:  "2026-10-14",
				Last:   "2026-10-14",
				Count:  1,
				Evidence: []entry.Evidence{{
					Source:       entry.SrcAgent,
					SessionClass: entry.SessionDirectHuman,
					Ref:          "agents/greenhouse-2",
					Day:          "2026-10-14",
					Role:         "user",
					Authority:    entry.AuthDirectSelfStatement,
					Quote:        "Make sure the watering can is rinsed before herb storage",
				}},
			},
			"j-act-3": {
				ID:     "j-act-3",
				Facet:  entry.Interaction,
				Grain:  entry.Action,
				Type:   "rule",
				Text:   "Clean watering cans prior to drying rosemary bundles",
				Status: entry.Stable,
				Origin: entry.Behavior,
				Domain: entry.Work,
				First:  "2026-10-22",
				Last:   "2026-10-22",
				Count:  1,
				Evidence: []entry.Evidence{{
					Source:    entry.SrcAssistant,
					Ref:       "chats/orchard-3",
					Day:       "2026-10-22",
					Role:      "user",
					Authority: entry.AuthDirectSelfStatement,
					Quote:     "Always rinse watering cans before storing dried herbs",
				}},
			},
		},
	}
}

func synthGardenColdState() *store.State {
	return &store.State{
		Entries: map[string]*entry.Entry{
			"j-cls-garden": {
				ID:      "j-cls-garden",
				Facet:   entry.Interaction,
				Grain:   entry.Class,
				Type:    "rule",
				Text:    "Always rinse watering cans before storing dried herbs",
				Status:  entry.Stable,
				Origin:  entry.Behavior,
				Domain:  entry.Work,
				Members: []string{"j-act-1", "j-act-2", "j-act-3"},
				Scopes:  []entry.Scope{{Kind: entry.ScopeGlobal}},
				First:   "2026-10-05",
				Last:    "2026-10-22",
				Count:   3,
				MemberSummary: &entry.MemberSummary{
					Ledger: &entry.MemberLedgerSummary{
						Leaves: []entry.MemberLeafEvent{
							{
								Day:       "2026-10-05",
								Ref:       "chats/orchard-1",
								LeafID:    "j-act-1",
								SceneType: entry.SceneAssistantChat,
								Domain:    entry.Work,
								QuoteHash: entry.QuoteNormHash(norm.Q("Please rinse the watering can before putting dried thyme away")),
							},
							{
								Day:       "2026-10-14",
								Ref:       "agents/greenhouse-2",
								LeafID:    "j-act-2",
								SceneType: entry.SceneHumanSession,
								Domain:    entry.Work,
								QuoteHash: entry.QuoteNormHash(norm.Q("Make sure the watering can is rinsed before herb storage")),
							},
							{
								Day:       "2026-10-22",
								Ref:       "chats/orchard-3",
								LeafID:    "j-act-3",
								SceneType: entry.SceneAssistantChat,
								Domain:    entry.Work,
								QuoteHash: entry.QuoteNormHash(norm.Q("Always rinse watering cans before storing dried herbs")),
							},
						},
					},
				},
			},
		},
	}
}

func TestClassBackedRulePassesWithHotAndColdLeaves(t *testing.T) {
	const asOf = "2026-11-10"
	pol := activePolicy()

	for _, tc := range []struct {
		name  string
		build func() *store.State
	}{
		{name: "all_hot", build: synthGardenHotState},
		{name: "all_cold", build: synthGardenColdState},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := tc.build()
			s := NewState()
			r := synthGardenRule("lr-synth-garden", "j-cls-garden")
			s.Rules[r.ID] = r

			prov := CollectRuleProvenance(r, st)
			if prov.NonS6UserQuotes != 3 || len(prov.UserWeeks) != 3 || len(prov.SceneTypes) != 2 {
				t.Fatalf("unexpected provenance: quotes=%d weeks=%v scenes=%v",
					prov.NonS6UserQuotes, prov.UserWeeks, prov.SceneTypes)
			}
			ok, basis, why := s.MeetsSchemeA(r, st, asOf)
			if !ok || basis == nil || basis.ISOWeeks != 3 || len(basis.SceneTypes) != 2 {
				t.Fatalf("MeetsSchemeA failed: ok=%t why=%q basis=%+v", ok, why, basis)
			}

			m, promoted, deferred := s.EvaluateAutoPromotionsBounded(st, asOf, pol, AutoPromoteMaxTotalPerPass, AutoPromoteMaxHardPerPass)
			if promoted != 1 || deferred != 0 || r.Status != StatusActive || len(m.StandingCandidates) != 1 {
				t.Fatalf("batch evaluation mismatch: promoted=%d deferred=%d status=%q cands=%d",
					promoted, deferred, r.Status, len(m.StandingCandidates))
			}
			if !s.StandingQualified(r, st, asOf, pol) {
				t.Fatal("promoted class-backed rule must pass StandingQualified")
			}

			if tc.name == "all_cold" {
				// Weekly Map with no unmapped candidates must detect class-leaf rehydration and pending auto-promotion.
				sMap := NewState()
				rMap := synthGardenRule("lr-synth-garden", "j-cls-garden")
				sMap.Rules[rMap.ID] = rMap
				sMap.MappedSig = mapSignature(nil, sMap)
				mres, err := Map(context.Background(), st, sMap, MapOptions{AsOfDay: asOf, Policy: &pol})
				if err != nil {
					t.Fatalf("Map failed: %v", err)
				}
				if mres.SkippedUnchanged {
					t.Fatal("Map skipped despite pending class-backed auto-promotion")
				}
				if mres.Hydrated != 1 || rMap.Status != StatusActive {
					t.Fatalf("Map cold class rule: hydrated=%d status=%q, want 1 / active", mres.Hydrated, rMap.Status)
				}
			}
		})
	}
}

func TestClassBackedRuleRejectsAssistantAndDeadChildren(t *testing.T) {
	const asOf = "2026-11-10"

	t.Run("assistant_and_automated_only", func(t *testing.T) {
		st := &store.State{
			Entries: map[string]*entry.Entry{
				"j-cls-nonuser": {
					ID:      "j-cls-nonuser",
					Facet:   entry.Interaction,
					Grain:   entry.Class,
					Type:    "rule",
					Text:    "Always rinse watering cans before storing dried herbs",
					Status:  entry.Stable,
					Origin:  entry.Behavior,
					Members: []string{"j-act-s6", "j-act-asst", "j-act-auto"},
					Scopes:  []entry.Scope{{Kind: entry.ScopeGlobal}},
				},
				"j-act-s6": {
					ID:     "j-act-s6",
					Facet:  entry.Interaction,
					Grain:  entry.Action,
					Status: entry.Stable,
					Origin: entry.OriginAssistantNote,
					Evidence: []entry.Evidence{{
						Source: entry.SrcMemory,
						Ref:    "memory/note-1",
						Day:    "2026-10-05",
						Role:   "user",
						Quote:  "Rinse cans before storing herbs",
					}},
				},
				"j-act-asst": {
					ID:     "j-act-asst",
					Facet:  entry.Interaction,
					Grain:  entry.Action,
					Status: entry.Stable,
					Origin: entry.Behavior,
					Evidence: []entry.Evidence{{
						Source: entry.SrcAssistant,
						Ref:    "chats/orchard-2",
						Day:    "2026-10-14",
						Role:   "assistant",
						Quote:  "I rinsed the cans before shelving the herbs",
					}},
				},
				"j-act-auto": {
					ID:     "j-act-auto",
					Facet:  entry.Interaction,
					Grain:  entry.Action,
					Status: entry.Stable,
					Origin: entry.Behavior,
					Evidence: []entry.Evidence{{
						Source:       entry.SrcAgent,
						SessionClass: entry.SessionDispatchedTask,
						Ref:          "agents/job-3",
						Day:          "2026-10-22",
						Role:         "user",
						Authority:    entry.AuthAutomatedDispatch,
						Quote:        "Automated garden chore checklist",
					}},
				},
			},
		}
		s := NewState()
		r := synthGardenRule("lr-synth-nonuser", "j-cls-nonuser")
		s.Rules[r.ID] = r

		prov := CollectRuleProvenance(r, st)
		if prov.NonS6UserQuotes != 0 {
			t.Fatalf("non-user/S6/automated children counted %d quotes, want 0", prov.NonS6UserQuotes)
		}
		if ok, _, why := s.MeetsSchemeA(r, st, asOf); ok || why != "no_non_s6_user_quote" {
			t.Fatalf("expected no_non_s6_user_quote block, got ok=%t why=%q", ok, why)
		}
	})

	t.Run("dead_hot_children_block_despite_hydrated_weeks", func(t *testing.T) {
		st := &store.State{
			Entries: map[string]*entry.Entry{
				"j-cls-dead": {
					ID:      "j-cls-dead",
					Facet:   entry.Interaction,
					Grain:   entry.Class,
					Type:    "rule",
					Text:    "Always rinse watering cans before storing dried herbs",
					Status:  entry.Stable,
					Origin:  entry.Behavior,
					Members: []string{"j-act-wrong", "j-act-del"},
					Scopes:  []entry.Scope{{Kind: entry.ScopeGlobal}},
					MemberSummary: &entry.MemberSummary{
						Ledger: &entry.MemberLedgerSummary{
							Leaves: []entry.MemberLeafEvent{
								{Day: "2026-10-05", Ref: "chats/orchard-1", LeafID: "j-act-wrong", SceneType: entry.SceneAssistantChat},
								{Day: "2026-10-14", Ref: "agents/greenhouse-2", LeafID: "j-act-del", SceneType: entry.SceneHumanSession},
							},
						},
					},
				},
				"j-act-wrong": {
					ID:       "j-act-wrong",
					Facet:    entry.Interaction,
					Grain:    entry.Action,
					Status:   entry.Stable,
					Origin:   entry.Behavior,
					Verdicts: []entry.Verdict{{Mark: "wrong", At: "2026-11-01", By: "user"}},
					Evidence: []entry.Evidence{
						{Source: entry.SrcAssistant, Ref: "chats/orchard-1", Day: "2026-10-05", Role: "user", Quote: "Rinse the copper can first"},
						{Source: entry.SrcAssistant, Ref: "chats/orchard-3", Day: "2026-10-22", Role: "user", Quote: "Rinse cans before herb storage"},
					},
				},
				"j-act-del": {
					ID:      "j-act-del",
					Facet:   entry.Interaction,
					Grain:   entry.Action,
					Status:  entry.Stable,
					Origin:  entry.Behavior,
					Deleted: true,
					Evidence: []entry.Evidence{{
						Source:       entry.SrcAgent,
						SessionClass: entry.SessionDirectHuman,
						Ref:          "agents/greenhouse-2",
						Day:          "2026-10-14",
						Role:         "user",
						Quote:        "Wash spouts before storing herbs",
					}},
				},
			},
		}
		s := NewState()
		r := synthGardenRule("lr-synth-dead", "j-cls-dead")
		r.HydratedDays = []string{"2026-10-05", "2026-10-14", "2026-10-22"}
		r.HydratedWeeks = []string{"2026-W41", "2026-W42", "2026-W43"}
		r.HydratedSceneTypes = []string{entry.SceneAssistantChat, entry.SceneHumanSession}
		s.Rules[r.ID] = r

		prov := CollectRuleProvenance(r, st)
		if prov.NonS6UserQuotes != 0 {
			t.Fatalf("marked-wrong/deleted children counted %d quotes, want 0", prov.NonS6UserQuotes)
		}
		if ok, _, why := s.MeetsSchemeA(r, st, asOf); ok || why != "no_non_s6_user_quote" {
			t.Fatalf("expected no_non_s6_user_quote when children are dead, got ok=%t why=%q", ok, why)
		}
	})
}

func TestClassBackedRuleDeduplicatesSameQuoteAcrossChildren(t *testing.T) {
	const sharedDay = "2026-10-12"
	const sharedRef = "chats/orchard-42"
	const sharedQuote = "Never mix dried lavender petals with warm compost"
	sharedHash := entry.QuoteNormHash(norm.Q(sharedQuote))

	t.Run("two_hot_children", func(t *testing.T) {
		st := &store.State{
			Entries: map[string]*entry.Entry{
				"j-cls-dup": {
					ID:      "j-cls-dup",
					Facet:   entry.Interaction,
					Grain:   entry.Class,
					Status:  entry.Stable,
					Origin:  entry.Behavior,
					Members: []string{"j-act-dup1", "j-act-dup2"},
				},
				"j-act-dup1": {
					ID:     "j-act-dup1",
					Facet:  entry.Interaction,
					Grain:  entry.Action,
					Status: entry.Stable,
					Origin: entry.Behavior,
					Evidence: []entry.Evidence{{
						Source: entry.SrcAssistant, Ref: sharedRef, Day: sharedDay, Role: "user", Quote: sharedQuote,
					}},
				},
				"j-act-dup2": {
					ID:     "j-act-dup2",
					Facet:  entry.Interaction,
					Grain:  entry.Action,
					Status: entry.Stable,
					Origin: entry.Behavior,
					Evidence: []entry.Evidence{{
						Source: entry.SrcAssistant, Ref: sharedRef, Day: sharedDay, Role: "user", Quote: sharedQuote,
					}},
				},
			},
		}
		r := synthGardenRule("lr-synth-dup-hot", "j-cls-dup")
		prov := CollectRuleProvenance(r, st)
		if prov.NonS6UserQuotes != 1 {
			t.Fatalf("duplicate quote across two hot children counted %d, want 1", prov.NonS6UserQuotes)
		}
	})

	t.Run("hot_and_cold_children", func(t *testing.T) {
		st := &store.State{
			Entries: map[string]*entry.Entry{
				"j-cls-dup": {
					ID:      "j-cls-dup",
					Facet:   entry.Interaction,
					Grain:   entry.Class,
					Status:  entry.Stable,
					Origin:  entry.Behavior,
					Members: []string{"j-act-hot", "j-act-cold"},
					MemberSummary: &entry.MemberSummary{
						Ledger: &entry.MemberLedgerSummary{
							Leaves: []entry.MemberLeafEvent{{
								Day:       sharedDay,
								Ref:       sharedRef,
								LeafID:    "j-act-cold",
								SceneType: entry.SceneAssistantChat,
								QuoteHash: sharedHash,
							}},
						},
					},
				},
				"j-act-hot": {
					ID:     "j-act-hot",
					Facet:  entry.Interaction,
					Grain:  entry.Action,
					Status: entry.Stable,
					Origin: entry.Behavior,
					Evidence: []entry.Evidence{{
						Source: entry.SrcAssistant, Ref: sharedRef, Day: sharedDay, Role: "user", Quote: sharedQuote,
					}},
				},
			},
		}
		r := synthGardenRule("lr-synth-dup-mix", "j-cls-dup")
		prov := CollectRuleProvenance(r, st)
		if prov.NonS6UserQuotes != 1 {
			t.Fatalf("duplicate quote across hot and cold children counted %d, want 1", prov.NonS6UserQuotes)
		}
	})

	t.Run("direct_and_class_child", func(t *testing.T) {
		st := &store.State{
			Entries: map[string]*entry.Entry{
				"j-act-direct": {
					ID:     "j-act-direct",
					Facet:  entry.Interaction,
					Grain:  entry.Action,
					Status: entry.Stable,
					Origin: entry.Behavior,
					Evidence: []entry.Evidence{{
						Source: entry.SrcAssistant, Ref: sharedRef, Day: sharedDay, Role: "user", Quote: sharedQuote,
					}},
				},
				"j-cls-dup": {
					ID:      "j-cls-dup",
					Facet:   entry.Interaction,
					Grain:   entry.Class,
					Status:  entry.Stable,
					Origin:  entry.Behavior,
					Members: []string{"j-act-cold"},
					MemberSummary: &entry.MemberSummary{
						Ledger: &entry.MemberLedgerSummary{
							Leaves: []entry.MemberLeafEvent{{
								Day:       sharedDay,
								Ref:       sharedRef,
								LeafID:    "j-act-cold",
								SceneType: entry.SceneAssistantChat,
								QuoteHash: sharedHash,
							}},
						},
					},
				},
			},
		}
		r := synthGardenRule("lr-synth-dup-direct", "j-cls-dup")
		r.EvidenceIDs = []string{"j-act-direct", "j-cls-dup"}
		prov := CollectRuleProvenance(r, st)
		if prov.NonS6UserQuotes != 1 {
			t.Fatalf("duplicate quote across direct entry and class leaf counted %d, want 1", prov.NonS6UserQuotes)
		}
	})
}

func TestClassBackedRuleConsistentBetweenNilAndNonNilState(t *testing.T) {
	const asOf = "2026-11-10"
	pol := activePolicy()
	st := synthGardenHotState()
	st.Entries["j-abs-umbrella"] = &entry.Entry{
		ID:      "j-abs-umbrella",
		Facet:   entry.Interaction,
		Grain:   entry.Abstract,
		Type:    "rule",
		Text:    "Broad greenhouse housekeeping habits",
		Status:  entry.Stable,
		Origin:  entry.Behavior,
		Members: []string{"j-cls-garden"},
		Scopes:  []entry.Scope{{Kind: entry.ScopeGlobal}},
	}

	r := synthGardenRule("lr-synth-garden", "j-cls-garden")
	if !needsRehydration(r, st, st.Entries["j-cls-garden"]) {
		t.Fatal("needsRehydration must detect unhydrated class leaves")
	}
	if !HydrateRule(r, st) {
		t.Fatal("HydrateRule must hydrate days, weeks, and scene types from class leaves")
	}
	if needsRehydration(r, st, st.Entries["j-cls-garden"]) {
		t.Fatal("needsRehydration must be false after hydrating class leaves")
	}

	sBase := NewState()
	sBase.Rules[r.ID] = r

	sWithSt := sBase.Clone()
	rWithSt := sWithSt.Rules[r.ID]

	sNilSt := sBase.Clone()
	rNilSt := sNilSt.Rules[r.ID]

	okSt, basisSt, whySt := sWithSt.MeetsSchemeA(rWithSt, st, asOf)
	okNil, basisNil, whyNil := sNilSt.MeetsSchemeA(rNilSt, nil, asOf)
	if !okSt || !okNil || whySt != whyNil {
		t.Fatalf("MeetsSchemeA parity mismatch: st=(%t,%q) nil=(%t,%q)", okSt, whySt, okNil, whyNil)
	}
	if basisSt.ISOWeeks != basisNil.ISOWeeks || !slices.Equal(basisSt.SceneTypes, basisNil.SceneTypes) {
		t.Fatalf("basis parity mismatch: st=%+v nil=%+v", basisSt, basisNil)
	}

	mSt, promSt, defSt := sWithSt.EvaluateAutoPromotionsBounded(st, asOf, pol, AutoPromoteMaxTotalPerPass, AutoPromoteMaxHardPerPass)
	mNil, promNil, defNil := sNilSt.EvaluateAutoPromotionsBounded(nil, asOf, pol, AutoPromoteMaxTotalPerPass, AutoPromoteMaxHardPerPass)
	if promSt != promNil || defSt != defNil || rWithSt.Status != rNilSt.Status ||
		len(mSt.StandingCandidates) != 1 || len(mNil.StandingCandidates) != 1 ||
		mSt.StandingCandidates[0].TargetLayer != mNil.StandingCandidates[0].TargetLayer ||
		mSt.StandingCandidates[0].ISOWeeks != mNil.StandingCandidates[0].ISOWeeks ||
		!slices.Equal(mSt.StandingCandidates[0].SceneTypes, mNil.StandingCandidates[0].SceneTypes) {
		t.Fatalf("batch promotion parity mismatch: st=(prom=%d def=%d status=%q cands=%+v) nil=(prom=%d def=%d status=%q cands=%+v)",
			promSt, defSt, rWithSt.Status, mSt.StandingCandidates, promNil, defNil, rNilSt.Status, mNil.StandingCandidates)
	}
	if sWithSt.StandingQualified(rWithSt, st, asOf, pol) != sNilSt.StandingQualified(rNilSt, nil, asOf, pol) {
		t.Fatal("StandingQualified parity mismatch between non-nil and nil state")
	}

	// An abstract umbrella pointing to the same class must NOT inherit quotes two hops down.
	sAbs := NewState()
	rAbs := synthGardenRule("lr-synth-umbrella", "j-abs-umbrella")
	sAbs.Rules[rAbs.ID] = rAbs
	if provAbs := CollectRuleProvenance(rAbs, st); provAbs.NonS6UserQuotes != 0 {
		t.Fatalf("abstract umbrella inherited %d two-hop class quotes, want 0", provAbs.NonS6UserQuotes)
	}
	if okAbs, _, whyAbs := sAbs.MeetsSchemeA(rAbs, st, asOf); okAbs || whyAbs != "no_non_s6_user_quote" {
		t.Fatalf("abstract umbrella must stay blocked under non-nil state, got ok=%t why=%q", okAbs, whyAbs)
	}
}

func TestClassBackedRuleMissingColdSummaryFailsClosed(t *testing.T) {
	const asOf = "2026-11-10"
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"j-cls-coldmiss": {
				ID:            "j-cls-coldmiss",
				Facet:         entry.Interaction,
				Grain:         entry.Class,
				Type:          "rule",
				Text:          "Always rinse watering cans before storing dried herbs",
				Status:        entry.Stable,
				Origin:        entry.Behavior,
				Members:       []string{"j-cold-1", "j-cold-2", "j-cold-3"},
				Scopes:        []entry.Scope{{Kind: entry.ScopeGlobal}},
				MemberSummary: nil,
			},
		},
	}
	s := NewState()
	r := synthGardenRule("lr-synth-coldmiss", "j-cls-coldmiss")
	s.Rules[r.ID] = r

	prov := CollectRuleProvenance(r, st)
	if prov.NonS6UserQuotes != 0 {
		t.Fatalf("missing cold members without MemberSummary counted %d quotes, want 0", prov.NonS6UserQuotes)
	}
	if ok, _, why := s.MeetsSchemeA(r, st, asOf); ok || why != "no_non_s6_user_quote" {
		t.Fatalf("expected fail-closed no_non_s6_user_quote, got ok=%t why=%q", ok, why)
	}
}

func TestClassBackedRuleRejectsInactiveClassRoot(t *testing.T) {
	const asOf = "2026-11-10"
	for _, tc := range []struct {
		name   string
		mutate func(*entry.Entry)
	}{
		{name: "retired", mutate: func(e *entry.Entry) { e.Status = entry.Retired }},
		{name: "merged", mutate: func(e *entry.Entry) { e.MergedInto = "j-cls-target" }},
		{name: "expired", mutate: func(e *entry.Entry) { e.ValidTo = "2026-10-30" }},
		{name: "marked_wrong", mutate: func(e *entry.Entry) {
			e.Verdicts = []entry.Verdict{{Mark: "wrong", At: "2026-11-01", By: "user"}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := synthGardenHotState()
			// Combine live hot member j-act-1 with cold leaves for j-act-2 and j-act-3.
			delete(st.Entries, "j-act-2")
			delete(st.Entries, "j-act-3")
			cls := st.Entries["j-cls-garden"]
			cls.MemberSummary = &entry.MemberSummary{
				Ledger: &entry.MemberLedgerSummary{
					Leaves: []entry.MemberLeafEvent{
						{Day: "2026-10-14", Ref: "agents/greenhouse-2", LeafID: "j-act-2", SceneType: entry.SceneHumanSession},
						{Day: "2026-10-22", Ref: "chats/orchard-3", LeafID: "j-act-3", SceneType: entry.SceneAssistantChat},
					},
				},
			}
			tc.mutate(cls)

			s := NewState()
			r := synthGardenRule("lr-synth-inactive-"+tc.name, "j-cls-garden")
			s.Rules[r.ID] = r

			if prov := CollectRuleProvenance(r, st); prov.NonS6UserQuotes != 0 {
				t.Fatalf("inactive class root (%s) counted %d quotes, want 0", tc.name, prov.NonS6UserQuotes)
			}
			if ok, _, why := s.MeetsSchemeA(r, st, asOf); ok || why != "no_non_s6_user_quote" {
				t.Fatalf("inactive class root (%s) must stay blocked, got ok=%t why=%q", tc.name, ok, why)
			}
			if needsRehydration(r, st, cls) {
				t.Fatalf("inactive class root (%s) must not trigger rehydration from member leaves", tc.name)
			}
			HydrateRule(r, st)
			if len(r.HydratedWeeks) != 0 {
				t.Fatalf("inactive class root (%s) hydrated weeks %v, want empty", tc.name, r.HydratedWeeks)
			}
		})
	}
}

func TestPerObservationPromotionRequiresThresholdCrossing(t *testing.T) {
	const asOf = "2026-11-10"
	pol := activePolicy()

	t.Run("backlog_already_eligible_does_not_promote_in_place", func(t *testing.T) {
		// 1. Standing promotion: nil-state RecordWithPolicy.
		sNil := NewState()
		rNil := synthGardenRule("lr-backlog-nil", "j-act-1")
		rNil.HydratedDays = []string{"2026-10-05", "2026-10-14", "2026-10-22"}
		rNil.HydratedWeeks = []string{"2026-W41", "2026-W42", "2026-W43"}
		rNil.HydratedSceneTypes = []string{entry.SceneAssistantChat, entry.SceneHumanSession}
		sNil.Rules[rNil.ID] = rNil

		arNil := RecordWithPolicy(sNil, ObservationEvent{
			EntryID:   "j-act-4",
			LedgerRef: rNil.ID,
			Rel:       RelReinforce,
			Kind:      KindRule,
			Scope:     "global",
			Text:      rNil.Text,
			Day:       "2026-10-29",
			Scene:     "chats/orchard-4",
			Source:    entry.SrcAssistant,
			Role:      "user",
			Authority: entry.AuthDirectSelfStatement,
			Quote:     "Rinse the watering can before storing oregano",
		}, asOf, pol)

		// 2. Standing promotion: live-state AccountFromEntryWithPolicy on class-backed backlog rule.
		st := synthGardenHotState()
		extra := &entry.Entry{
			ID:     "j-act-4",
			Facet:  entry.Interaction,
			Grain:  entry.Action,
			Type:   "rule",
			Text:   "Always rinse watering cans before storing dried herbs",
			Status: entry.Stable,
			Origin: entry.Behavior,
			Domain: entry.Work,
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			First:  "2026-10-29",
			Last:   "2026-10-29",
			Count:  1,
			Evidence: []entry.Evidence{{
				Source:    entry.SrcAssistant,
				Ref:       "chats/orchard-4",
				Day:       "2026-10-29",
				Role:      "user",
				Authority: entry.AuthDirectSelfStatement,
				Quote:     "Rinse the watering can before storing oregano",
			}},
		}
		st.Entries[extra.ID] = extra

		sSt := NewState()
		rSt := synthGardenRule("lr-backlog-st", "j-cls-garden")
		sSt.Rules[rSt.ID] = rSt
		probe := *extra
		probe.LedgerRef = rSt.ID
		arSt := AccountFromEntryWithPolicy(sSt, st, &probe, RelReinforce, asOf, pol)

		if arNil.Promoted || rNil.Status != StatusProposed {
			t.Fatalf("nil-state backlog rule promoted in-place: promoted=%t status=%q", arNil.Promoted, rNil.Status)
		}
		if arSt.Promoted || rSt.Status != StatusProposed {
			t.Fatalf("live-state backlog rule promoted in-place: promoted=%t status=%q", arSt.Promoted, rSt.Status)
		}
		if rNil.Status != rSt.Status || arNil.Promoted != arSt.Promoted {
			t.Fatalf("nil vs live backlog parity mismatch: nil=(%t,%q) st=(%t,%q)", arNil.Promoted, rNil.Status, arSt.Promoted, rSt.Status)
		}

		// 3. Hard escalation: already-hard-eligible active rule stays active on a 3rd violation across both paths.
		makeHardBacklog := func(id, backing string) *LedgerRule {
			r := synthGardenRule(id, backing)
			r.Status = StatusActive
			r.HydratedDays = []string{"2026-10-05", "2026-10-14", "2026-10-22"}
			r.HydratedWeeks = []string{"2026-W41", "2026-W42", "2026-W43"}
			r.HydratedSceneTypes = []string{entry.SceneAssistantChat, entry.SceneHumanSession}
			r.ViolationIDs = []string{"v-1", "v-2"}
			r.ViolationCount = 2
			r.ViolationDays = []string{"2026-11-02", "2026-11-05"}
			r.ViolationEvents = []SightingEvent{
				{ID: "v-1", Day: "2026-11-02", Quote: "missed rinsing the spout"},
				{ID: "v-2", Day: "2026-11-05", Quote: "left damp rosemary near the can"},
			}
			r.RecentViol14d = 2
			r.LastViolationAt = "2026-11-05"
			return r
		}

		sHardNil := NewState()
		rHardNil := makeHardBacklog("lr-hard-backlog-nil", "j-act-1")
		sHardNil.Rules[rHardNil.ID] = rHardNil
		arHardNil := RecordWithPolicy(sHardNil, ObservationEvent{
			EntryID:     "v-3",
			LedgerRef:   rHardNil.ID,
			Rel:         RelViolation,
			IsViolation: true,
			Kind:        KindRule,
			Scope:       "global",
			Text:        rHardNil.Text,
			Day:         "2026-11-08",
			Scene:       "chats/orchard-5",
			Source:      entry.SrcAssistant,
			Role:        "user",
			Authority:   entry.AuthDirectSelfCorrection,
			Quote:       "forgot to rinse the can a third time",
		}, asOf, pol)

		stHard := synthGardenHotState()
		v3 := &entry.Entry{
			ID:     "v-3",
			Facet:  entry.Interaction,
			Grain:  entry.Action,
			Type:   "correction",
			Text:   rHardNil.Text,
			Status: entry.Stable,
			Origin: entry.Behavior,
			Domain: entry.Work,
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			First:  "2026-11-08",
			Last:   "2026-11-08",
			Count:  1,
			Evidence: []entry.Evidence{{
				Source:    entry.SrcAssistant,
				Ref:       "chats/orchard-5",
				Day:       "2026-11-08",
				Role:      "user",
				Authority: entry.AuthDirectSelfCorrection,
				Quote:     "forgot to rinse the can a third time",
			}},
		}
		stHard.Entries[v3.ID] = v3
		sHardSt := NewState()
		rHardSt := makeHardBacklog("lr-hard-backlog-st", "j-cls-garden")
		sHardSt.Rules[rHardSt.ID] = rHardSt
		v3Probe := *v3
		v3Probe.LedgerRef = rHardSt.ID
		arHardSt := AccountFromEntryWithPolicy(sHardSt, stHard, &v3Probe, RelViolation, asOf, pol)

		if arHardNil.Promoted || rHardNil.Status != StatusActive {
			t.Fatalf("nil-state already-hard-eligible rule escalated in-place: promoted=%t status=%q", arHardNil.Promoted, rHardNil.Status)
		}
		if arHardSt.Promoted || rHardSt.Status != StatusActive {
			t.Fatalf("live-state already-hard-eligible rule escalated in-place: promoted=%t status=%q", arHardSt.Promoted, rHardSt.Status)
		}
	})

	t.Run("new_observation_crossing_last_week_promotes_in_place", func(t *testing.T) {
		// 1. Standing promotion: nil-state RecordWithPolicy crosses from 2 weeks to 3 weeks.
		sNil := NewState()
		rNil := synthGardenRule("lr-cross-nil", "j-act-1")
		rNil.EvidenceIDs = []string{"j-act-1", "j-act-2"}
		rNil.HydratedDays = []string{"2026-10-05", "2026-10-14"}
		rNil.HydratedWeeks = []string{"2026-W41", "2026-W42"}
		rNil.HydratedSceneTypes = []string{entry.SceneAssistantChat, entry.SceneHumanSession}
		sNil.Rules[rNil.ID] = rNil

		arNil := RecordWithPolicy(sNil, ObservationEvent{
			EntryID:   "j-act-3",
			LedgerRef: rNil.ID,
			Rel:       RelReinforce,
			Kind:      KindRule,
			Scope:     "global",
			Text:      rNil.Text,
			Day:       "2026-10-22",
			Scene:     "chats/orchard-3",
			Source:    entry.SrcAssistant,
			Role:      "user",
			Authority: entry.AuthDirectSelfStatement,
			Quote:     "Always rinse watering cans before storing dried herbs",
		}, asOf, pol)

		// 2. Standing promotion: live-state AccountFromEntryWithPolicy crosses from 2 weeks to 3 weeks.
		st := synthGardenHotState()
		delete(st.Entries, "j-cls-garden")
		sSt := NewState()
		rSt := synthGardenRule("lr-cross-st", "j-act-1")
		rSt.EvidenceIDs = []string{"j-act-1", "j-act-2"}
		sSt.Rules[rSt.ID] = rSt

		e3 := *st.Entries["j-act-3"]
		e3.LedgerRef = rSt.ID
		arSt := AccountFromEntryWithPolicy(sSt, st, &e3, RelReinforce, asOf, pol)

		if !arNil.Promoted || rNil.Status != StatusActive {
			t.Fatalf("nil-state threshold-crossing observation failed to promote: promoted=%t status=%q", arNil.Promoted, rNil.Status)
		}
		if !arSt.Promoted || rSt.Status != StatusActive {
			t.Fatalf("live-state threshold-crossing observation failed to promote: promoted=%t status=%q", arSt.Promoted, rSt.Status)
		}
		if rNil.Status != rSt.Status || arNil.Promoted != arSt.Promoted {
			t.Fatalf("nil vs live crossing parity mismatch: nil=(%t,%q) st=(%t,%q)", arNil.Promoted, rNil.Status, arSt.Promoted, rSt.Status)
		}

		// 3. Hard escalation: active rule with 1 recent violation crosses to 2 violations on both paths.
		makeOneViol := func(id, backing string) *LedgerRule {
			r := synthGardenRule(id, backing)
			r.Status = StatusActive
			r.HydratedDays = []string{"2026-10-05", "2026-10-14", "2026-10-22"}
			r.HydratedWeeks = []string{"2026-W41", "2026-W42", "2026-W43"}
			r.HydratedSceneTypes = []string{entry.SceneAssistantChat, entry.SceneHumanSession}
			r.ViolationIDs = []string{"v-1"}
			r.ViolationCount = 1
			r.ViolationDays = []string{"2026-11-02"}
			r.ViolationEvents = []SightingEvent{{ID: "v-1", Day: "2026-11-02", Quote: "missed rinsing the spout"}}
			r.RecentViol14d = 1
			r.LastViolationAt = "2026-11-02"
			return r
		}

		sHardNil := NewState()
		rHardNil := makeOneViol("lr-hard-cross-nil", "j-act-1")
		sHardNil.Rules[rHardNil.ID] = rHardNil
		arHardNil := RecordWithPolicy(sHardNil, ObservationEvent{
			EntryID:     "v-2",
			LedgerRef:   rHardNil.ID,
			Rel:         RelViolation,
			IsViolation: true,
			Kind:        KindRule,
			Scope:       "global",
			Text:        rHardNil.Text,
			Day:         "2026-11-06",
			Scene:       "chats/orchard-6",
			Source:      entry.SrcAssistant,
			Role:        "user",
			Authority:   entry.AuthDirectSelfCorrection,
			Quote:       "skipped rinsing the watering can again",
		}, asOf, pol)

		stHard := synthGardenHotState()
		v2 := &entry.Entry{
			ID:     "v-2",
			Facet:  entry.Interaction,
			Grain:  entry.Action,
			Type:   "correction",
			Text:   rHardNil.Text,
			Status: entry.Stable,
			Origin: entry.Behavior,
			Domain: entry.Work,
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			First:  "2026-11-06",
			Last:   "2026-11-06",
			Count:  1,
			Evidence: []entry.Evidence{{
				Source:    entry.SrcAssistant,
				Ref:       "chats/orchard-6",
				Day:       "2026-11-06",
				Role:      "user",
				Authority: entry.AuthDirectSelfCorrection,
				Quote:     "skipped rinsing the watering can again",
			}},
		}
		stHard.Entries[v2.ID] = v2
		sHardSt := NewState()
		rHardSt := makeOneViol("lr-hard-cross-st", "j-cls-garden")
		sHardSt.Rules[rHardSt.ID] = rHardSt
		v2Probe := *v2
		v2Probe.LedgerRef = rHardSt.ID
		arHardSt := AccountFromEntryWithPolicy(sHardSt, stHard, &v2Probe, RelViolation, asOf, pol)

		if arHardNil.Promoted || rHardNil.Status != StatusActive || rHardNil.HardReason != "" || !hasProposalKind(arHardNil.Proposals, PropRulePromoteHard) {
			t.Fatalf("nil-state threshold-crossing violation must stay active and emit proposal: promoted=%t status=%q reason=%q proposals=%+v",
				arHardNil.Promoted, rHardNil.Status, rHardNil.HardReason, arHardNil.Proposals)
		}
		if arHardSt.Promoted || rHardSt.Status != StatusActive || rHardSt.HardReason != "" || !hasProposalKind(arHardSt.Proposals, PropRulePromoteHard) {
			t.Fatalf("live-state threshold-crossing violation must stay active and emit proposal: promoted=%t status=%q reason=%q proposals=%+v",
				arHardSt.Promoted, rHardSt.Status, rHardSt.HardReason, arHardSt.Proposals)
		}
	})
}

func TestClassBackedRuleColdTierRetierProjectionAndMap(t *testing.T) {
	const asOf = "2026-11-30"
	pol := activePolicy()

	t.Run("retier_projection_map_all_cold", func(t *testing.T) {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		st.Lock()
		st.S.ActiveDays = []string{"2026-09-01", "2026-09-10", "2026-09-18", asOf}
		st.S.Entries["j-cold-1"] = &entry.Entry{
			ID:      "j-cold-1",
			Facet:   entry.Interaction,
			Grain:   entry.Action,
			Type:    "rule",
			Text:    "Rinse copper watering cans before shelving herb jars",
			Status:  entry.Dormant,
			Origin:  entry.Behavior,
			Domain:  entry.Work,
			First:   "2026-09-01",
			Last:    "2026-09-01",
			Updated: "2026-09-01T00:00:00Z",
			Count:   1,
			Evidence: []entry.Evidence{{
				Source:    entry.SrcAssistant,
				Ref:       "chats/orchard-1",
				Day:       "2026-09-01",
				Role:      "user",
				Authority: entry.AuthDirectSelfStatement,
				Quote:     "Please rinse the watering can before putting dried thyme away",
			}},
		}
		st.S.Entries["j-cold-2"] = &entry.Entry{
			ID:      "j-cold-2",
			Facet:   entry.Interaction,
			Grain:   entry.Action,
			Type:    "rule",
			Text:    "Wash watering spouts before storing garden herbs",
			Status:  entry.Dormant,
			Origin:  entry.Behavior,
			Domain:  entry.Work,
			First:   "2026-09-10",
			Last:    "2026-09-10",
			Updated: "2026-09-10T00:00:00Z",
			Count:   1,
			Evidence: []entry.Evidence{{
				Source:       entry.SrcAgent,
				SessionClass: entry.SessionDirectHuman,
				Ref:          "agents/greenhouse-2",
				Day:          "2026-09-10",
				Role:         "user",
				Authority:    entry.AuthDirectSelfStatement,
				Quote:        "Make sure the watering can is rinsed before herb storage",
			}},
		}
		st.S.Entries["j-cold-3"] = &entry.Entry{
			ID:      "j-cold-3",
			Facet:   entry.Interaction,
			Grain:   entry.Action,
			Type:    "rule",
			Text:    "Clean watering cans prior to drying rosemary bundles",
			Status:  entry.Dormant,
			Origin:  entry.Behavior,
			Domain:  entry.Work,
			First:   "2026-09-18",
			Last:    "2026-09-18",
			Updated: "2026-09-18T00:00:00Z",
			Count:   1,
			Evidence: []entry.Evidence{{
				Source:    entry.SrcAssistant,
				Ref:       "chats/orchard-3",
				Day:       "2026-09-18",
				Role:      "user",
				Authority: entry.AuthDirectSelfStatement,
				Quote:     "Always rinse watering cans before storing dried herbs",
			}},
		}
		st.S.Entries["j-cls-e2e"] = &entry.Entry{
			ID:      "j-cls-e2e",
			Facet:   entry.Interaction,
			Grain:   entry.Class,
			Type:    "rule",
			Text:    "Always rinse watering cans before storing dried herbs",
			Status:  entry.Stable,
			Origin:  entry.Behavior,
			Domain:  entry.Work,
			Members: []string{"j-cold-1", "j-cold-2", "j-cold-3"},
			Scopes:  []entry.Scope{{Kind: entry.ScopeGlobal}},
			First:   "2026-09-01",
			Last:    asOf,
			Updated: asOf + "T00:00:00Z",
			Count:   3,
		}
		if err := st.Save(); err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		if err := st.Retier(asOf); err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		for _, id := range []string{"j-cold-1", "j-cold-2", "j-cold-3"} {
			if st.S.Entries[id] != nil {
				st.Unlock()
				t.Fatalf("expected %s to move to cold tier during Retier", id)
			}
		}
		proj := st.ReadProjection(time.Now())
		st.Unlock()

		cls := proj.Entries["j-cls-e2e"]
		if cls == nil || cls.MemberSummary == nil || cls.MemberSummary.Ledger == nil || len(cls.MemberSummary.Ledger.Leaves) != 3 {
			t.Fatalf("store Retier did not materialize 3 cold ledger leaves on projection: %+v", cls)
		}

		s := NewState()
		r := synthGardenRule("lr-e2e-cold", "j-cls-e2e")
		r.FirstSeen = "2026-09-01"
		r.LastEvidenceAt = "2026-09-18"
		s.Rules[r.ID] = r
		s.MappedSig = mapSignature(nil, s)

		mres, err := Map(context.Background(), proj, s, MapOptions{AsOfDay: asOf, Policy: &pol, ReadOnlyEntries: true})
		if err != nil {
			t.Fatalf("Map on tiered projection failed: %v", err)
		}
		if mres.SkippedUnchanged {
			t.Fatal("Map skipped despite pending cold class-backed auto-promotion")
		}
		if mres.Hydrated != 1 || r.Status != StatusActive || !s.StandingQualified(r, proj, asOf, pol) {
			t.Fatalf("end-to-end Retier->ReadProjection->Map mismatch: hydrated=%d status=%q standing=%t",
				mres.Hydrated, r.Status, s.StandingQualified(r, proj, asOf, pol))
		}
	})

	t.Run("retier_projection_hot_cold_quote_dedup", func(t *testing.T) {
		const sharedDay = "2026-09-18"
		const sharedRef = "chats/orchard-99"
		const sharedQuote = "Never mix dried lavender petals with warm compost"

		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		st.Lock()
		st.S.ActiveDays = []string{sharedDay, asOf}
		st.S.Entries["j-cold-dup"] = &entry.Entry{
			ID:      "j-cold-dup",
			Facet:   entry.Interaction,
			Grain:   entry.Action,
			Type:    "rule",
			Text:    "Keep dried lavender petals separate from warm compost",
			Status:  entry.Dormant,
			Origin:  entry.Behavior,
			Domain:  entry.Work,
			First:   sharedDay,
			Last:    sharedDay,
			Updated: sharedDay + "T00:00:00Z",
			Count:   1,
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant,
				Ref:    sharedRef,
				Day:    sharedDay,
				Role:   "user",
				Quote:  sharedQuote,
			}},
		}
		st.S.Entries["j-hot-dup"] = &entry.Entry{
			ID:      "j-hot-dup",
			Facet:   entry.Interaction,
			Grain:   entry.Action,
			Type:    "rule",
			Text:    "Separate dried lavender petals from warm compost heaps",
			Status:  entry.Stable,
			Origin:  entry.Behavior,
			Domain:  entry.Work,
			First:   sharedDay,
			Last:    asOf,
			Updated: asOf + "T00:00:00Z",
			Count:   1,
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant,
				Ref:    sharedRef,
				Day:    sharedDay,
				Role:   "user",
				Quote:  sharedQuote,
			}},
		}
		st.S.Entries["j-cls-dedup-e2e"] = &entry.Entry{
			ID:      "j-cls-dedup-e2e",
			Facet:   entry.Interaction,
			Grain:   entry.Class,
			Type:    "rule",
			Text:    "Always keep dried lavender petals out of warm compost",
			Status:  entry.Stable,
			Origin:  entry.Behavior,
			Domain:  entry.Work,
			Members: []string{"j-cold-dup", "j-hot-dup"},
			Scopes:  []entry.Scope{{Kind: entry.ScopeGlobal}},
			First:   sharedDay,
			Last:    asOf,
			Updated: asOf + "T00:00:00Z",
			Count:   2,
		}
		if err := st.Save(); err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		if err := st.Retier(asOf); err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		if st.S.Entries["j-cold-dup"] != nil || st.S.Entries["j-hot-dup"] == nil {
			st.Unlock()
			t.Fatalf("unexpected tier split: cold=%v hot=%v", st.S.Entries["j-cold-dup"] != nil, st.S.Entries["j-hot-dup"] != nil)
		}
		proj := st.ReadProjection(time.Now())
		st.Unlock()

		cls := proj.Entries["j-cls-dedup-e2e"]
		if cls == nil || cls.MemberSummary == nil || cls.MemberSummary.Ledger == nil || len(cls.MemberSummary.Ledger.Leaves) != 1 || cls.MemberSummary.Ledger.Leaves[0].QuoteHash == "" {
			t.Fatalf("store Retier did not materialize cold leaf with QuoteHash: %+v", cls)
		}

		r := synthGardenRule("lr-e2e-dedup", "j-cls-dedup-e2e")
		prov := CollectRuleProvenance(r, proj)
		if prov.NonS6UserQuotes != 1 {
			t.Fatalf("store-written cold leaf and sidecar-backed hot member double-counted quote: got %d, want 1", prov.NonS6UserQuotes)
		}
	})
}

func TestAggregateEntryAttachmentDefersToBoundedBatchPromotion(t *testing.T) {
	const asOf = "2026-11-10"
	pol := activePolicy()

	// 1. Creating a new rule from an unmapped aggregate entry (Class without inline Evidence)
	// must NOT promote in-place, and must release under the per-pass cap on the next batch pass.
	st := synthGardenHotState()
	s := NewState()
	cls := st.Entries["j-cls-garden"]
	arNew := AccountFromEntryWithPolicy(s, st, cls, "", asOf, pol)
	if arNew.RuleID == "" || !arNew.Created {
		t.Fatalf("expected new rule creation from aggregate entry, got %+v", arNew)
	}
	rNew := s.Rules[arNew.RuleID]
	if arNew.Promoted || rNew.Status != StatusProposed {
		t.Fatalf("aggregate entry creation promoted in-place: promoted=%t status=%q", arNew.Promoted, rNew.Status)
	}
	if len(rNew.HydratedWeeks) != 3 {
		t.Fatalf("expected aggregate entry leaves hydrated onto new rule, got weeks=%v", rNew.HydratedWeeks)
	}

	// 2. First-time attachment of an aggregate entry to an existing proposed rule must NOT promote in-place.
	sAttach := NewState()
	rAttach := synthGardenRule("lr-attach-agg", "j-seed-single")
	rAttach.HydratedDays = []string{"2026-10-01"}
	rAttach.HydratedWeeks = []string{"2026-W40"}
	rAttach.HydratedSceneTypes = []string{entry.SceneAssistantChat}
	sAttach.Rules[rAttach.ID] = rAttach
	probe := *cls
	probe.LedgerRef = rAttach.ID
	arAttach := AccountFromEntryWithPolicy(sAttach, st, &probe, RelReinforce, asOf, pol)
	if arAttach.Promoted || rAttach.Status != StatusProposed {
		t.Fatalf("aggregate entry attach promoted in-place: promoted=%t status=%q", arAttach.Promoted, rAttach.Status)
	}

	// 3. First-time violation attachment of an aggregate entry to an active rule must NOT escalate in-place.
	rHard := synthGardenRule("lr-attach-agg-hard", "j-seed-single")
	rHard.Status = StatusActive
	rHard.ViolationIDs = []string{"v-prev"}
	rHard.ViolationCount = 1
	rHard.ViolationDays = []string{"2026-11-02"}
	rHard.ViolationEvents = []SightingEvent{{ID: "v-prev", Day: "2026-11-02", Quote: "forgot to rinse the spout"}}
	rHard.RecentViol14d = 1
	rHard.LastViolationAt = "2026-11-02"
	sAttach.Rules[rHard.ID] = rHard
	probeHard := *cls
	probeHard.Type = "correction"
	probeHard.Last = "2026-11-08"
	probeHard.LedgerRef = rHard.ID
	arHard := AccountFromEntryWithPolicy(sAttach, st, &probeHard, RelViolation, asOf, pol)
	if arHard.Promoted || rHard.Status != StatusActive {
		t.Fatalf("aggregate entry violation escalated in-place: promoted=%t status=%q", arHard.Promoted, rHard.Status)
	}

	// 4. Subsequent bounded batch pass promotes the deferred standing rule while keeping active violation rules active.
	m1, prom1, def1 := sAttach.EvaluateAutoPromotionsBounded(st, asOf, pol, 1, 1)
	if prom1 != 1 || def1 != 0 {
		t.Fatalf("bounded batch pass 1 mismatch: promoted=%d deferred=%d, want 1 / 0", prom1, def1)
	}
	if rAttach.Status != StatusActive || rHard.Status != StatusActive {
		t.Fatalf("expected standing rule active and violation rule staying active: attach=%q hard=%q", rAttach.Status, rHard.Status)
	}
	if len(m1.HardCandidates) != 1 || m1.HardCandidates[0].RuleID != rHard.ID {
		t.Fatalf("expected active violation rule listed in shadow HardCandidates: %+v", m1.HardCandidates)
	}

	// 5. Aggregate Abstract entry without direct inline Evidence also pulls in member provenance
	// at once rather than representing a single observation, so it defers to bounded batch passes.
	stAbs := synthGardenHotState()
	absEntry := &entry.Entry{
		ID:      "j-abs-garden",
		Facet:   entry.Interaction,
		Grain:   entry.Abstract,
		Type:    "rule",
		Text:    "Always rinse watering cans before storing dried herbs",
		Status:  entry.Stable,
		Origin:  entry.Behavior,
		Domain:  entry.Work,
		Members: []string{"j-act-1", "j-act-2", "j-act-3"},
		Scopes:  []entry.Scope{{Kind: entry.ScopeGlobal}},
		First:   "2026-10-05",
		Last:    "2026-10-22",
		Count:   3,
	}
	stAbs.Entries[absEntry.ID] = absEntry

	sAbs := NewState()
	rAbs := synthGardenRule("lr-attach-abs", "j-seed-single")
	rAbs.HydratedDays = []string{"2026-10-01"}
	rAbs.HydratedWeeks = []string{"2026-W40"}
	rAbs.HydratedSceneTypes = []string{entry.SceneAssistantChat}
	sAbs.Rules[rAbs.ID] = rAbs
	absProbe := *absEntry
	absProbe.LedgerRef = rAbs.ID
	arAbs := AccountFromEntryWithPolicy(sAbs, stAbs, &absProbe, RelReinforce, asOf, pol)
	if arAbs.Promoted || rAbs.Status != StatusProposed {
		t.Fatalf("aggregate abstract entry attach promoted in-place: promoted=%t status=%q", arAbs.Promoted, rAbs.Status)
	}
	if len(rAbs.HydratedWeeks) < 3 {
		t.Fatalf("expected abstract member weeks hydrated onto rule, got %v", rAbs.HydratedWeeks)
	}
	_, promAbs, defAbs := sAbs.EvaluateAutoPromotionsBounded(stAbs, asOf, pol, 1, 1)
	if promAbs != 1 || defAbs != 0 || rAbs.Status != StatusActive {
		t.Fatalf("bounded batch pass for abstract-backed rule mismatch: promoted=%d deferred=%d status=%q", promAbs, defAbs, rAbs.Status)
	}
}

func TestClassBackedRuleMissingColdSummaryPreservesCrossDomainFallback(t *testing.T) {
	const asOf = "2026-11-10"
	makeWorkDirect := func() *entry.Entry {
		return &entry.Entry{
			ID:     "j-act-work",
			Facet:  entry.Interaction,
			Grain:  entry.Action,
			Type:   "rule",
			Text:   "Always rinse watering cans before storing dried herbs",
			Status: entry.Stable,
			Origin: entry.Behavior,
			Domain: entry.Work,
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			First:  "2026-10-05",
			Last:   "2026-10-22",
			Count:  3,
			Evidence: []entry.Evidence{
				{Source: entry.SrcAssistant, Ref: "chats/orchard-1", Day: "2026-10-05", Role: "user", Quote: "Rinse watering cans before storing thyme"},
				{Source: entry.SrcAssistant, Ref: "chats/orchard-2", Day: "2026-10-14", Role: "user", Quote: "Wash cans before shelving rosemary"},
				{Source: entry.SrcAssistant, Ref: "chats/orchard-3", Day: "2026-10-22", Role: "user", Quote: "Clean watering spouts before drying herbs"},
			},
		}
	}

	t.Run("missing_cold_summary", func(t *testing.T) {
		st := &store.State{
			Entries: map[string]*entry.Entry{
				"j-act-work": makeWorkDirect(),
				"j-cls-life-coldmiss": {
					ID:            "j-cls-life-coldmiss",
					Facet:         entry.Interaction,
					Grain:         entry.Class,
					Type:          "rule",
					Text:          "Always rinse watering cans before storing dried herbs",
					Status:        entry.Stable,
					Origin:        entry.Behavior,
					Domain:        entry.Life,
					Members:       []string{"j-cold-missing-1"},
					Scopes:        []entry.Scope{{Kind: entry.ScopeGlobal}},
					First:         "2026-10-06",
					Last:          "2026-10-20",
					MemberSummary: nil,
				},
			},
		}

		s := NewState()
		r := synthGardenRule("lr-cross-coldmiss", "j-act-work")
		r.EvidenceIDs = []string{"j-act-work", "j-cls-life-coldmiss"}
		s.Rules[r.ID] = r

		HydrateRule(r, st)
		provSt := CollectRuleProvenance(r, st)
		provNil := CollectRuleProvenance(r, nil)
		if !slices.Contains(provSt.SceneTypes, entry.SceneCrossDomain) || !slices.Contains(provNil.SceneTypes, entry.SceneCrossDomain) {
			t.Fatalf("missing-summary class must preserve cross_domain fallback across st and nil: st=%v nil=%v",
				provSt.SceneTypes, provNil.SceneTypes)
		}
		okSt, _, whySt := s.MeetsSchemeA(r, st, asOf)
		okNil, _, whyNil := s.MeetsSchemeA(r, nil, asOf)
		if !okSt || !okNil {
			t.Fatalf("MeetsSchemeA mismatch with missing-summary cross_domain fallback: st=(%t,%q) nil=(%t,%q)", okSt, whySt, okNil, whyNil)
		}
	})

	// Pins current fallback behavior: when hot members exist but contain no qualifying non-S6
	// user quotes, visitClassMemberLeaves yields zero leaves and hasDistinctCrossDomainEvents
	// falls back to the class entry's own domain (whether to narrow this fallback is deferred
	// to separate offline impact evaluation).
	t.Run("hot_members_without_qualifying_user_quotes", func(t *testing.T) {
		st := &store.State{
			Entries: map[string]*entry.Entry{
				"j-act-work": makeWorkDirect(),
				"j-cls-life-nonuser": {
					ID:      "j-cls-life-nonuser",
					Facet:   entry.Interaction,
					Grain:   entry.Class,
					Type:    "rule",
					Text:    "Always rinse watering cans before storing dried herbs",
					Status:  entry.Stable,
					Origin:  entry.Behavior,
					Domain:  entry.Life,
					Members: []string{"j-act-nonuser-1"},
					Scopes:  []entry.Scope{{Kind: entry.ScopeGlobal}},
					First:   "2026-10-06",
					Last:    "2026-10-20",
				},
				"j-act-nonuser-1": {
					ID:     "j-act-nonuser-1",
					Facet:  entry.Interaction,
					Grain:  entry.Action,
					Status: entry.Stable,
					Origin: entry.Behavior,
					Domain: entry.Life,
					Evidence: []entry.Evidence{{
						Source: entry.SrcAssistant,
						Ref:    "chats/orchard-asst",
						Day:    "2026-10-12",
						Role:   "assistant",
						Quote:  "I rinsed the cans after potting thyme",
					}},
				},
			},
		}

		r := synthGardenRule("lr-cross-nonuser", "j-act-work")
		r.EvidenceIDs = []string{"j-act-work", "j-cls-life-nonuser"}
		prov := CollectRuleProvenance(r, st)
		if prov.NonS6UserQuotes != 3 {
			t.Fatalf("non-user hot member should contribute 0 quotes (only 3 from direct entry), got %d", prov.NonS6UserQuotes)
		}
		if !slices.Contains(prov.SceneTypes, entry.SceneCrossDomain) {
			t.Fatalf("expected current fallback to record class own domain when zero qualifying leaves exist: scenes=%v", prov.SceneTypes)
		}
	})

	// Pins current fallback behavior: an inactive class root contributes zero leaf quotes,
	// days, or weeks via visitClassMemberLeaves, while hasDistinctCrossDomainEvents currently
	// falls back to the inactive class root's own domain (whether to narrow this fallback is
	// deferred to separate offline impact evaluation).
	t.Run("inactive_class_root_domain_fallback", func(t *testing.T) {
		st := &store.State{
			Entries: map[string]*entry.Entry{
				"j-act-work": makeWorkDirect(),
				"j-cls-life-retired": {
					ID:      "j-cls-life-retired",
					Facet:   entry.Interaction,
					Grain:   entry.Class,
					Type:    "rule",
					Text:    "Always rinse watering cans before storing dried herbs",
					Status:  entry.Retired,
					Origin:  entry.Behavior,
					Domain:  entry.Life,
					Members: []string{"j-act-live-child"},
					Scopes:  []entry.Scope{{Kind: entry.ScopeGlobal}},
					First:   "2026-10-06",
					Last:    "2026-10-20",
				},
				"j-act-live-child": {
					ID:     "j-act-live-child",
					Facet:  entry.Interaction,
					Grain:  entry.Action,
					Status: entry.Stable,
					Origin: entry.Behavior,
					Domain: entry.Life,
					Evidence: []entry.Evidence{{
						Source: entry.SrcAsk,
						Ref:    "asks/orchard-retired-child",
						Day:    "2026-10-28",
						Role:   "user",
						Quote:  "Wash copper cans after mint harvest",
					}},
				},
			},
		}

		r := synthGardenRule("lr-cross-retired", "j-act-work")
		r.EvidenceIDs = []string{"j-act-work", "j-cls-life-retired"}
		prov := CollectRuleProvenance(r, st)
		if prov.NonS6UserQuotes != 3 || slices.Contains(prov.Days, "2026-10-28") || slices.Contains(prov.SceneTypes, entry.SceneDecisionCard) {
			t.Fatalf("inactive class root must not leak child quotes/days/scenes: quotes=%d days=%v scenes=%v",
				prov.NonS6UserQuotes, prov.Days, prov.SceneTypes)
		}
		if !slices.Contains(prov.SceneTypes, entry.SceneCrossDomain) {
			t.Fatalf("expected current fallback to record inactive class root own domain: scenes=%v", prov.SceneTypes)
		}
	})
}

func TestNoAutoHardEscalation_InPlaceAndBatchAndStepDown(t *testing.T) {
	const asOf = "2026-11-10"
	pol := activePolicy()

	makeActiveThresholdRule := func(id string) *LedgerRule {
		return &LedgerRule{
			ID:                 id,
			Kind:               KindRule,
			Scope:              "global",
			Origin:             OriginUserAuthored,
			ConfirmedBy:        "user",
			ConfirmedAt:        "2026-10-01",
			Status:             StatusActive,
			Text:               "Always verify orchard crate latches before transport",
			PermissionPolarity: PermissionRestrictOrVerify,
			FirstSeen:          "2026-10-01",
			LastEvidenceAt:     "2026-11-02",
			DistinctDays:       []string{"2026-10-01", "2026-10-10", "2026-10-20", "2026-11-02"},
			HydratedDays:       []string{"2026-10-01", "2026-10-10", "2026-10-20", "2026-11-02"},
			HydratedWeeks:      []string{"2026-W40", "2026-W41", "2026-W43", "2026-W45"},
			HydratedSceneTypes: []string{entry.SceneAssistantChat, entry.SceneDecisionCard, entry.SceneHumanSession},
			ViolationIDs:       []string{"v-prev-1"},
			ViolationCount:     1,
			ViolationDays:      []string{"2026-11-02"},
			ViolationEvents:    []SightingEvent{{ID: "v-prev-1", Day: "2026-11-02", Quote: "left crate latch open"}},
			RecentViol14d:      1,
			LastViolationAt:    "2026-11-02",
		}
	}

	t.Run("in_place_violation_stays_active_and_emits_proposal", func(t *testing.T) {
		sNil := NewState()
		rNil := makeActiveThresholdRule("lr-nohard-nil")
		sNil.Rules[rNil.ID] = rNil
		arNil := RecordWithPolicy(sNil, ObservationEvent{
			EntryID:   "e-viol-2-nil",
			LedgerRef: rNil.ID,
			Rel:       RelViolation,
			Kind:      KindRule,
			Scope:     "global",
			Text:      rNil.Text,
			Day:       "2026-11-08",
			Scene:     "chats/orchard-2",
			Source:    entry.SrcAssistant,
			Role:      "user",
			Quote:     "crate latch was left unfastened again",
		}, asOf, pol)
		if !MeetsHardViolationThreshold(rNil, asOf) {
			t.Fatal("expected rule to satisfy hard violation threshold")
		}
		if arNil.Promoted || rNil.Status != StatusActive || rNil.HardReason != "" {
			t.Fatalf("nil path auto-escalated to hard: promoted=%t status=%q reason=%q", arNil.Promoted, rNil.Status, rNil.HardReason)
		}
		if !hasProposalKind(arNil.Proposals, PropRulePromoteHard) {
			t.Fatalf("expected PropRulePromoteHard proposal on nil path, got %+v", arNil.Proposals)
		}

		sSt := NewState()
		rSt := makeActiveThresholdRule("lr-nohard-st")
		sSt.Rules[rSt.ID] = rSt
		eViol := &entry.Entry{
			ID:        "e-viol-2-st",
			Facet:     entry.Interaction,
			Grain:     entry.Action,
			Type:      "correction",
			Text:      rSt.Text,
			Status:    entry.Stable,
			Origin:    entry.Behavior,
			LedgerRef: rSt.ID,
			Scopes:    []entry.Scope{{Kind: entry.ScopeGlobal}},
			First:     "2026-11-08",
			Last:      "2026-11-08",
			Evidence: []entry.Evidence{{
				Source: entry.SrcAsk,
				Ref:    "asks/orchard-2",
				Day:    "2026-11-08",
				Role:   "user",
				Who:    entry.WhoSelf,
				Quote:  "crate latch left open a second time",
			}},
		}
		st := &store.State{Entries: map[string]*entry.Entry{eViol.ID: eViol}}
		arSt := AccountFromEntryWithPolicy(sSt, st, eViol, RelViolation, asOf, pol)
		if !MeetsHardViolationThreshold(rSt, asOf) {
			t.Fatal("expected state-backed rule to satisfy hard violation threshold")
		}
		if arSt.Promoted || rSt.Status != StatusActive || rSt.HardReason != "" {
			t.Fatalf("state path auto-escalated to hard: promoted=%t status=%q reason=%q", arSt.Promoted, rSt.Status, rSt.HardReason)
		}
		if !hasProposalKind(arSt.Proposals, PropRulePromoteHard) {
			t.Fatalf("expected PropRulePromoteHard proposal on state path, got %+v", arSt.Proposals)
		}
	})

	t.Run("batch_eval_keeps_active_and_records_shadow_candidate", func(t *testing.T) {
		s := NewState()
		r := makeActiveThresholdRule("lr-batch-nohard")
		r.ViolationIDs = []string{"v-prev-1", "v-prev-2"}
		r.ViolationCount = 2
		r.ViolationDays = []string{"2026-11-02", "2026-11-08"}
		r.ViolationEvents = []SightingEvent{
			{ID: "v-prev-1", Day: "2026-11-02", Quote: "first open latch"},
			{ID: "v-prev-2", Day: "2026-11-08", Quote: "second open latch"},
		}
		r.RecentViol14d = 2
		r.LastViolationAt = "2026-11-08"
		s.Rules[r.ID] = r

		m, promoted, deferred := s.EvaluateAutoPromotionsBounded(nil, asOf, pol, AutoPromoteMaxTotalPerPass, AutoPromoteMaxHardPerPass)
		if r.Status != StatusActive || r.HardReason != "" {
			t.Fatalf("batch eval auto-escalated active rule to hard: status=%q reason=%q", r.Status, r.HardReason)
		}
		if promoted != 0 || deferred != 0 {
			t.Fatalf("batch eval promoted=%d deferred=%d, want 0 / 0", promoted, deferred)
		}
		if len(m.HardCandidates) != 1 || m.HardCandidates[0].RuleID != r.ID {
			t.Fatalf("expected shadow HardCandidates to still record %s, got %+v", r.ID, m.HardCandidates)
		}
		if hasPendingAutoPromotions(nil, s, asOf, pol) {
			t.Fatal("active hard-threshold rule must not keep hasPendingAutoPromotions true once auto hard escalation is disabled")
		}
	})

	t.Run("step_down_hard_never_reescalates_after_new_violations", func(t *testing.T) {
		s := NewState()
		r := makeActiveThresholdRule("lr-stepdown-stay")
		r.Status = StatusHard
		r.HardReason = HardViolationPromoted
		r.ViolationIDs = nil
		r.ViolationCount = 0
		r.ViolationDays = nil
		r.ViolationEvents = nil
		r.RecentViol14d = 0
		r.LastViolationAt = ""
		s.Rules[r.ID] = r

		if !s.StepDownHard(r.ID, "2026-11-01") || r.Status != StatusActive || r.HardReason != "" {
			t.Fatalf("StepDownHard did not return rule to active: status=%q reason=%q", r.Status, r.HardReason)
		}

		for _, ev := range []struct {
			id, day, quote string
		}{
			{"v-after-1", "2026-11-03", "forgot crate latch after step-down"},
			{"v-after-2", "2026-11-09", "forgot crate latch again after step-down"},
		} {
			ar := RecordWithPolicy(s, ObservationEvent{
				EntryID:   ev.id,
				LedgerRef: r.ID,
				Rel:       RelViolation,
				Kind:      KindRule,
				Scope:     "global",
				Text:      r.Text,
				Day:       ev.day,
				Scene:     "chats/" + ev.id,
				Source:    entry.SrcAssistant,
				Role:      "user",
				Quote:     ev.quote,
			}, asOf, pol)
			if ar.Promoted || r.Status != StatusActive || r.HardReason != "" {
				t.Fatalf("stepped-down rule re-escalated in-place on %s: promoted=%t status=%q reason=%q",
					ev.day, ar.Promoted, r.Status, r.HardReason)
			}
		}

		s.EvaluateAutoPromotions(nil, asOf, pol)
		if r.Status != StatusActive || r.HardReason != "" {
			t.Fatalf("stepped-down rule re-escalated in batch eval: status=%q reason=%q", r.Status, r.HardReason)
		}
	})
}

func TestRejectedFieldAloneNotTreatedAsViolation(t *testing.T) {
	const asOf = "2026-11-08"
	pol := activePolicy()

	makeEntry := func(id, typ, rejected, text, ref, quote string, activeDays []string) *entry.Entry {
		return &entry.Entry{
			ID:         id,
			Facet:      entry.Interaction,
			Grain:      entry.Action,
			Type:       typ,
			Text:       text,
			Rejected:   rejected,
			Status:     entry.Stable,
			Origin:     entry.Behavior,
			Scopes:     []entry.Scope{{Kind: entry.ScopeGlobal}},
			First:      asOf,
			Last:       asOf,
			Count:      1,
			ActiveDays: activeDays,
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant,
				Ref:    ref,
				Day:    asOf,
				Role:   "user",
				Who:    entry.WhoSelf,
				Quote:  quote,
			}},
		}
	}

	t.Run("non_correction_with_rejected_is_reinforce_not_violation", func(t *testing.T) {
		eRej := makeEntry(
			"e-rej-only",
			"rule",
			"soak wooden clay brushes overnight in cold buckets",
			"Verify clay brush water temperature before rinsing",
			"chats/studio-1",
			"Verify clay brush water temperature before rinsing",
			[]string{asOf},
		)
		// Observation extraction can attach self-correction authority through a rejected field.
		// That authority alone must not enable day-one protection for a non-correction entry.
		eRej.Evidence[0].Authority = entry.AuthDirectSelfCorrection
		st := &store.State{Entries: map[string]*entry.Entry{eRej.ID: eRej}}
		s := NewState()

		ar := AccountFromEntryWithPolicy(s, st, eRej, "", asOf, pol)
		r := s.Rules[ar.RuleID]
		if r == nil {
			t.Fatal("expected ledger rule created from non-correction entry")
		}
		if r.ViolationCount != 0 || r.RecentViol14d != 0 || r.LastViolationAt != "" {
			t.Fatalf("non-correction entry with Rejected was counted as violation: viol=%d recent14=%d lastViol=%q",
				r.ViolationCount, r.RecentViol14d, r.LastViolationAt)
		}
		if r.LastEvidenceAt != asOf {
			t.Fatalf("LastEvidenceAt = %q, want %q via reinforce path", r.LastEvidenceAt, asOf)
		}
		prov := CollectRuleProvenance(r, st)
		if prov.HighStart {
			t.Fatal("non-correction entry with Rejected must not set HighStart")
		}
		if prov.LatestActivityDay != asOf {
			t.Fatalf("LatestActivityDay = %q, want %q", prov.LatestActivityDay, asOf)
		}
		if s.RecallEligible(r, st) {
			t.Fatal("single-day non-correction rule without HighStart must not pass day-1 recall")
		}
		if s.HotSlotEligible(r, st, asOf, pol) {
			t.Fatal("single-day non-correction rule without HighStart must not enter hot slot")
		}
		ev := buildEventFromEntry(st, eRej, KindRule, "global", PolarityCheck, eRej.Text, "", "", "")
		if ev.IsViolation {
			t.Fatal("buildEventFromEntry marked non-correction entry with Rejected as violation")
		}

		ePlain2d := makeEntry(
			"e-plain-2d",
			"rule",
			"",
			"Always wipe pottery wheel trays after glazing",
			"chats/studio-2",
			"Wipe pottery wheel trays after glazing",
			[]string{"2026-11-01", asOf},
		)
		eCorr1d := makeEntry(
			"e-corr-1d",
			"correction",
			"",
			"Never stack damp kiln shelves together",
			"chats/studio-3",
			"Do not stack damp kiln shelves together",
			[]string{asOf},
		)
		stSort := &store.State{Entries: map[string]*entry.Entry{
			eRej.ID:     eRej,
			ePlain2d.ID: ePlain2d,
			eCorr1d.ID:  eCorr1d,
		}}
		cands := mapCandidatesWithPolicy(stSort, NewState(), 10, pol)
		gotIDs := make([]string, 0, len(cands))
		for _, c := range cands {
			gotIDs = append(gotIDs, c.ID)
		}
		wantIDs := []string{"e-corr-1d", "e-plain-2d", "e-rej-only"}
		if !slices.Equal(gotIDs, wantIDs) {
			t.Fatalf("mapCandidatesWithPolicy order = %v, want %v (Rejected alone must not get violation sort weight)", gotIDs, wantIDs)
		}
	})

	t.Run("explicit_correction_type_remains_violation", func(t *testing.T) {
		eCorr := makeEntry(
			"e-corr-only",
			"correction",
			"",
			"Verify glaze brush bristles before storing",
			"chats/studio-4",
			"Verify glaze brush bristles before storing",
			[]string{asOf},
		)
		eCorr.Evidence[0].Authority = entry.AuthDirectSelfCorrection
		st := &store.State{Entries: map[string]*entry.Entry{eCorr.ID: eCorr}}
		s := NewState()

		ar := AccountFromEntryWithPolicy(s, st, eCorr, "", asOf, pol)
		r := s.Rules[ar.RuleID]
		if r == nil {
			t.Fatal("expected ledger rule created from correction entry")
		}
		if r.ViolationCount != 1 || r.RecentViol14d != 1 || r.LastViolationAt != asOf {
			t.Fatalf("explicit correction was not counted as violation: viol=%d recent14=%d lastViol=%q",
				r.ViolationCount, r.RecentViol14d, r.LastViolationAt)
		}
		prov := CollectRuleProvenance(r, st)
		if !prov.HighStart {
			t.Fatal("explicit correction entry must still set HighStart")
		}
		if !s.RecallEligible(r, st) || !s.HotSlotEligible(r, st, asOf, pol) {
			t.Fatal("explicit correction rule must still pass day-1 recall and hot slot")
		}
		ev := buildEventFromEntry(st, eCorr, KindRule, "global", PolarityCheck, eCorr.Text, "", "", "")
		if !ev.IsViolation {
			t.Fatal("buildEventFromEntry must keep IsViolation=true for explicit correction")
		}
	})
}

func TestPermissionPolarityLock_RestrictionsBlockGrantHints(t *testing.T) {
	const asOf = "2026-11-10"
	pol := activePolicy()

	t.Run("restrictive_rule_ignores_grant_hint_and_keeps_type_label", func(t *testing.T) {
		s := NewState()
		r := &LedgerRule{
			ID:                 "lr-lock-restrict",
			Kind:               KindRule,
			Scope:              "global",
			Origin:             OriginExtracted,
			Status:             StatusActive,
			Text:               "Always verify orchard gate latches before leaving",
			PermissionPolarity: PermissionRestrictOrVerify,
			FirstSeen:          "2026-10-01",
			LastEvidenceAt:     "2026-10-01",
		}
		s.Rules[r.ID] = r

		RecordWithPolicy(s, ObservationEvent{
			EntryID:            "e-obs-grant-1",
			LedgerRef:          r.ID,
			Rel:                RelReinforce,
			Kind:               KindRule,
			Scope:              "global",
			Polarity:           PolarityAct,
			Text:               "Open the gate directly without asking",
			PermissionPolarity: PermissionGrantOrRelax,
			Day:                asOf,
			Scene:              "chats/orchard-9",
			Source:             entry.SrcAssistant,
			Role:               "user",
		}, asOf, pol)

		if r.PermissionPolarity != PermissionRestrictOrVerify {
			t.Fatalf("observation grant hint flipped restrictive rule polarity to %q", r.PermissionPolarity)
		}
		if r.Polarity != PolarityAct {
			t.Fatalf("matched rule Polarity type label = %q, want %q", r.Polarity, PolarityAct)
		}
	})

	t.Run("restrictive_text_blocks_grant_hint_but_neutral_text_does_not", func(t *testing.T) {
		s := NewState()
		rRestrictText := &LedgerRule{
			ID:             "lr-lock-unset-restrict",
			Kind:           KindRule,
			Scope:          "global",
			Origin:         OriginExtracted,
			Status:         StatusProposed,
			Text:           "Verify pottery glaze labels before firing",
			FirstSeen:      "2026-10-01",
			LastEvidenceAt: "2026-10-01",
		}
		rAmbigText := &LedgerRule{
			ID:             "lr-lock-unset-ambig",
			Kind:           KindRule,
			Scope:          "global",
			Origin:         OriginExtracted,
			Status:         StatusProposed,
			Text:           "Group jam jars by shelf color",
			FirstSeen:      "2026-10-01",
			LastEvidenceAt: "2026-10-01",
		}
		s.Rules[rRestrictText.ID] = rRestrictText
		s.Rules[rAmbigText.ID] = rAmbigText

		RecordWithPolicy(s, ObservationEvent{
			EntryID:            "e-obs-grant-2",
			LedgerRef:          rRestrictText.ID,
			Rel:                RelReinforce,
			Kind:               KindRule,
			Scope:              "global",
			Text:               "Fire kiln directly without asking",
			PermissionPolarity: PermissionGrantOrRelax,
			Day:                asOf,
			Scene:              "chats/kiln-1",
			Source:             entry.SrcAssistant,
			Role:               "user",
		}, asOf, pol)
		if rRestrictText.PermissionPolarity != PermissionRestrictOrVerify {
			t.Fatalf("unset rule with restrictive text got %q, want %q", rRestrictText.PermissionPolarity, PermissionRestrictOrVerify)
		}

		RecordWithPolicy(s, ObservationEvent{
			EntryID:            "e-obs-grant-3",
			LedgerRef:          rAmbigText.ID,
			Rel:                RelReinforce,
			Kind:               KindRule,
			Scope:              "global",
			Text:               "Proceed directly without asking",
			PermissionPolarity: PermissionGrantOrRelax,
			Day:                asOf,
			Scene:              "chats/pantry-1",
			Source:             entry.SrcAssistant,
			Role:               "user",
		}, asOf, pol)
		if rAmbigText.PermissionPolarity != PermissionGrantOrRelax {
			t.Fatalf("unset rule with neutral text did not adopt an observation grant hint: got %q, want %q",
				rAmbigText.PermissionPolarity, PermissionGrantOrRelax)
		}
	})

	t.Run("hydrate_from_entry_preserves_deterministic_grant_polarity", func(t *testing.T) {
		grantEntry := &entry.Entry{
			ID:     "e-grant-attached",
			Facet:  entry.Interaction,
			Grain:  entry.Action,
			Type:   "rule",
			Text:   "Proceed without asking for confirmation",
			Status: entry.Stable,
			Origin: entry.Behavior,
			First:  asOf,
			Last:   asOf,
		}
		rHydrate := &LedgerRule{
			ID:     "lr-lock-hydrate-grant",
			Kind:   KindRule,
			Scope:  "global",
			Status: StatusProposed,
			Text:   "Group jam jars by shelf color",
		}
		HydrateFromEntry(rHydrate, &store.State{Entries: map[string]*entry.Entry{grantEntry.ID: grantEntry}}, grantEntry)
		if rHydrate.PermissionPolarity != PermissionGrantOrRelax {
			t.Fatalf("HydrateFromEntry did not preserve the attached entry's deterministic grant polarity: got %q, want %q",
				rHydrate.PermissionPolarity, PermissionGrantOrRelax)
		}
	})

	t.Run("existing_grant_rule_remains_grant", func(t *testing.T) {
		s := NewState()
		rGrant := &LedgerRule{
			ID:                 "lr-lock-grant",
			Kind:               KindRule,
			Scope:              "global",
			Origin:             OriginExtracted,
			Status:             StatusProposed,
			Text:               "Proceed directly without confirmation on routine watering",
			PermissionPolarity: PermissionGrantOrRelax,
			FirstSeen:          "2026-10-01",
			LastEvidenceAt:     "2026-10-01",
		}
		s.Rules[rGrant.ID] = rGrant

		RecordWithPolicy(s, ObservationEvent{
			EntryID:            "e-obs-restrict-1",
			LedgerRef:          rGrant.ID,
			Rel:                RelReinforce,
			Kind:               KindRule,
			Scope:              "global",
			Text:               "Always verify watering schedule first",
			PermissionPolarity: PermissionRestrictOrVerify,
			Day:                asOf,
			Scene:              "chats/orchard-10",
			Source:             entry.SrcAssistant,
			Role:               "user",
		}, asOf, pol)
		if rGrant.PermissionPolarity != PermissionGrantOrRelax {
			t.Fatalf("existing grant_or_relax rule was weakened to %q", rGrant.PermissionPolarity)
		}
	})
}

func TestResolveConflicts_GuardNeverMutatesStatusTextOrPolarity(t *testing.T) {
	s := NewState()
	restrictRule := &LedgerRule{
		ID:                 "lr-guard-restrict",
		Kind:               KindRule,
		Scope:              "global",
		Polarity:           PolarityCheck,
		PermissionPolarity: PermissionRestrictOrVerify,
		Text:               "Verify orchard pruning tally sheets before archiving",
		CompactText:        "Verify orchard pruning tally sheets",
		Status:             StatusHard,
		HardReason:         HardUserConfirmed,
		Origin:             OriginUserAuthored,
		ConfirmedBy:        "user",
		HydratedWeeks:      []string{"2026-W41", "2026-W42", "2026-W43"},
		HydratedSceneTypes: []string{entry.SceneAssistantChat, entry.SceneDecisionCard},
		FirstSeen:          "2026-10-05",
		LastEvidenceAt:     "2026-10-25",
	}
	grantRule := &LedgerRule{
		ID:                 "lr-guard-grant",
		Kind:               KindRule,
		Scope:              "global",
		Polarity:           PolarityAct,
		PermissionPolarity: PermissionGrantOrRelax,
		Text:               "Archive orchard pruning tally sheets directly without confirmation",
		CompactText:        "Archive orchard pruning tally sheets directly",
		Status:             StatusActive,
		Origin:             OriginExtracted,
		HydratedWeeks:      []string{"2026-W42", "2026-W43", "2026-W44", "2026-W45"},
		HydratedSceneTypes: []string{entry.SceneAssistantChat, entry.SceneDecisionCard, entry.SceneHumanSession},
		FirstSeen:          "2026-10-12",
		LastEvidenceAt:     "2026-11-05",
	}
	s.Rules[restrictRule.ID] = restrictRule
	s.Rules[grantRule.ID] = grantRule

	props := s.ResolveConflicts(nil, "2026-11-10")
	if !hasProposalKind(props, PropRuleReconcile) {
		t.Fatalf("expected PropRuleReconcile proposal, got %+v", props)
	}
	if restrictRule.Status != StatusHard || restrictRule.HardReason != HardUserConfirmed ||
		restrictRule.Text != "Verify orchard pruning tally sheets before archiving" ||
		restrictRule.CompactText != "Verify orchard pruning tally sheets" ||
		restrictRule.Polarity != PolarityCheck ||
		restrictRule.PermissionPolarity != PermissionRestrictOrVerify ||
		len(restrictRule.Poles) != 0 {
		t.Fatalf("ResolveConflicts mutated restrictive rule fields: %+v", restrictRule)
	}
	if grantRule.Status != StatusActive || grantRule.HardReason != "" ||
		grantRule.Text != "Archive orchard pruning tally sheets directly without confirmation" ||
		grantRule.CompactText != "Archive orchard pruning tally sheets directly" ||
		grantRule.Polarity != PolarityAct ||
		grantRule.PermissionPolarity != PermissionGrantOrRelax ||
		len(grantRule.Poles) != 0 {
		t.Fatalf("ResolveConflicts mutated grant rule fields: %+v", grantRule)
	}
}
