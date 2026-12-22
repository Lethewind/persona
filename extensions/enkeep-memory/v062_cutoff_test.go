package main

import (
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// All fixtures are synthetic, neutral English examples with zero personal data.
//
// Shapes an earlier slice let through: an old L0 entry backing a rule written after the
// cutoff (4A), undated scene types and promotion basis from after the cutoff (4B), an evidence_auto promotion
// confirmed after the cutoff (4C), and an old bare L0 ID carrying a post-cutoff violation (4D).

const pr9Cutoff = "2026-11-04"

func pr9Entry(id, first string, evs ...entry.Evidence) *entry.Entry {
	last := first
	for _, ev := range evs {
		if ev.Day > last {
			last = ev.Day
		}
	}
	return &entry.Entry{
		ID: id, Facet: entry.Interaction, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
		Type: "rule", Text: "Synthetic backing note " + id, Count: max(1, len(evs)), First: first, Last: last, Evidence: evs,
	}
}

func pr9Filter() heFilter { return heFilter{leak: map[string]bool{}, units: map[string]bool{}} }

// 4A: a rule first seen after the cutoff is dropped even though its supporting L0 is months older, and a kept
// rule's FirstSeen is never rewritten to its oldest L0 day.
func TestSliceDropsRuleFirstSeenAfterCutoff(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{
		"i-old": pr9Entry("i-old", "2026-03-10", pr7Ev("2026-03-10", entry.SrcAssistant, "chats/a", entry.AuthDirectSelfStatement)),
	}}
	ls := ledger.NewState()
	ls.Rules["lr-late"] = &ledger.LedgerRule{
		ID: "lr-late", Kind: ledger.KindRule, Scope: "global", Text: "Rule worded after the cutoff day",
		Status: ledger.StatusActive, Origin: ledger.OriginExtracted, ConfirmedBy: "evidence_auto", ConfirmedAt: "2026-11-25",
		EvidenceIDs: []string{"i-old"}, EvidenceCount: 1, DistinctDays: []string{"2026-11-20"},
		FirstSeen: "2026-11-20", LastEvidenceAt: "2026-11-20",
	}
	ls.Rules["lr-early"] = &ledger.LedgerRule{
		ID: "lr-early", Kind: ledger.KindRule, Scope: "global", Text: "Rule worded before the cutoff day",
		Status: ledger.StatusProposed, Origin: ledger.OriginExtracted,
		EvidenceIDs: []string{"i-old"}, EvidenceCount: 1, DistinctDays: []string{"2026-09-01"},
		FirstSeen: "2026-09-01", LastEvidenceAt: "2026-09-01",
	}
	out := sliceLedgerBefore(ls, st, pr9Filter(), pr9Cutoff)
	if r := out.Rules["lr-late"]; r != nil {
		t.Fatalf("rule first seen after the cutoff leaked through its old L0: first_seen=%q", r.FirstSeen)
	}
	r := out.Rules["lr-early"]
	if r == nil {
		t.Fatal("rule first seen before the cutoff was dropped")
	}
	if r.FirstSeen != "2026-09-01" {
		t.Fatalf("FirstSeen rewritten to %q, want the rule's own 2026-09-01", r.FirstSeen)
	}
}

// 4B: undated scene types and the promotion basis written over the full history are dropped and recounted from
// the sliced state, so post-cutoff scenes cannot satisfy the automatic standing promotion two-scene gate.
func TestSliceRecountsSceneTypesBeforeCutoff(t *testing.T) {
	e := pr9Entry("i-sc", "2026-10-05",
		pr7Ev("2026-10-05", entry.SrcAssistant, "chats/a", entry.AuthDirectSelfStatement),
		pr7Ev("2026-10-14", entry.SrcAssistant, "chats/b", entry.AuthDirectSelfStatement),
		pr7Ev("2026-10-22", entry.SrcAssistant, "chats/c", entry.AuthDirectSelfStatement),
		pr7Ev("2026-11-10", entry.SrcAsk, "asks/card-1", entry.AuthDirectSelfStatement),
	)
	e.ObservedSceneTypes = []string{entry.SceneAssistantChat, entry.SceneDecisionCard}
	st := &store.State{Entries: map[string]*entry.Entry{"i-sc": e}}

	daySt := sliceStateBefore(st, pr9Cutoff)
	got := daySt.Entries["i-sc"]
	if got == nil || slices.Contains(got.ObservedSceneTypes, entry.SceneDecisionCard) {
		t.Fatalf("sliced entry kept a post-cutoff scene type: %+v", got)
	}
	if !slices.Contains(e.ObservedSceneTypes, entry.SceneDecisionCard) || len(e.Evidence) != 4 {
		t.Fatal("slicing mutated the source entry")
	}

	ls := ledger.NewState()
	ls.Rules["lr-sc"] = &ledger.LedgerRule{
		ID: "lr-sc", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityCheck, Text: pr7SchemeAText,
		Status: ledger.StatusActive, Origin: ledger.OriginExtracted, ConfirmedBy: "evidence_auto", ConfirmedAt: "2026-10-30",
		EvidenceIDs: []string{"i-sc"}, EvidenceCount: 4, DistinctDays: []string{"2026-10-05", "2026-10-14", "2026-10-22"},
		HydratedDays:       []string{"2026-10-05", "2026-10-14", "2026-10-22", "2026-11-10"},
		HydratedWeeks:      []string{"2026-W41", "2026-W42", "2026-W43", "2026-W46"},
		HydratedSceneTypes: []string{entry.SceneAssistantChat, entry.SceneDecisionCard},
		PromotionBasis: &ledger.PromotionBasis{ISOWeeks: 4, SceneTypes: []string{entry.SceneAssistantChat, entry.SceneDecisionCard},
			QuoteIDs: []string{"i-sc"}, Method: ledger.PromotionMethod1107Strict},
		FirstSeen: "2026-10-05", LastEvidenceAt: "2026-10-22",
	}
	out := sliceLedgerBefore(ls, st, pr9Filter(), pr9Cutoff)
	r := out.Rules["lr-sc"]
	if r == nil {
		t.Fatal("pre-cutoff rule dropped")
	}
	if len(r.HydratedSceneTypes) != 0 || r.PromotionBasis == nil || len(r.PromotionBasis.SceneTypes) != 0 ||
		len(r.PromotionBasis.QuoteIDs) != 0 || r.PromotionBasis.Method != ledger.PromotionMethod1107Strict {
		t.Fatalf("full-history scene types or basis leaked: scenes=%v basis=%+v", r.HydratedSceneTypes, r.PromotionBasis)
	}
	if prov := ledger.CollectRuleProvenance(r, daySt); slices.Contains(prov.SceneTypes, entry.SceneDecisionCard) {
		t.Fatalf("provenance on the day still counts a post-cutoff scene: %v", prov.SceneTypes)
	}
	if ok, _, _ := out.MeetsSchemeA(r, daySt, prevDay(pr9Cutoff)); ok {
		t.Fatal("one scene type before the cutoff must not satisfy the automatic standing promotion gate")
	}
	if src := ls.Rules["lr-sc"]; len(src.HydratedSceneTypes) != 2 || len(src.PromotionBasis.SceneTypes) != 2 {
		t.Fatal("slicing mutated the source ledger")
	}
}

// 4C: an evidence_auto promotion confirmed on or after the cutoff had not happened yet on the day: the slice
// returns the rule to proposed even though its known evidence predates the cutoff.
func TestSliceRevertsPromotionConfirmedAfterCutoff(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{
		"i-c": pr9Entry("i-c", "2026-10-01", pr7Ev("2026-10-01", entry.SrcAssistant, "chats/a", entry.AuthDirectSelfStatement)),
	}}
	ls := ledger.NewState()
	ls.Rules["lr-c"] = &ledger.LedgerRule{
		ID: "lr-c", Kind: ledger.KindRule, Scope: "global", Text: "Promoted after the cutoff day",
		Status: ledger.StatusActive, Origin: ledger.OriginExtracted, ConfirmedBy: "evidence_auto", ConfirmedAt: "2026-12-01",
		EvidenceIDs: []string{"i-c"}, EvidenceCount: 1, DistinctDays: []string{"2026-10-01"},
		FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-01",
	}
	ls.Rules["lr-c-early"] = &ledger.LedgerRule{
		ID: "lr-c-early", Kind: ledger.KindRule, Scope: "global", Text: "Promoted before the cutoff day",
		Status: ledger.StatusActive, Origin: ledger.OriginExtracted, ConfirmedBy: "evidence_auto", ConfirmedAt: "2026-10-20",
		EvidenceIDs: []string{"i-c"}, EvidenceCount: 1, DistinctDays: []string{"2026-10-01"},
		FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-01",
	}
	out := sliceLedgerBefore(ls, st, pr9Filter(), pr9Cutoff)
	if r := out.Rules["lr-c"]; r == nil || r.Status != ledger.StatusProposed {
		t.Fatalf("promotion confirmed after the cutoff kept its status: %+v", r)
	}
	if r := out.Rules["lr-c-early"]; r == nil || r.Status != ledger.StatusActive {
		t.Fatalf("promotion confirmed before the cutoff must stay active: %+v", r)
	}
	if ls.Rules["lr-c"].Status != ledger.StatusActive {
		t.Fatal("slicing mutated the source ledger")
	}
}

// 4D: a bare L0 violation ID is dated by its violation event, not by the L0's first day: an old L0 carrying a
// post-cutoff violation is dropped with it, so the count and [硬] read as on the day.
func TestSliceDropsViolationIDsByEventDay(t *testing.T) {
	ev := func(id string) entry.Evidence {
		return pr7Ev("2026-04-01", entry.SrcAssistant, "chats/"+id, entry.AuthDirectSelfCorrection)
	}
	st := &store.State{Entries: map[string]*entry.Entry{
		"i-v1": pr9Entry("i-v1", "2026-04-01", ev("v1")),
		"i-v2": pr9Entry("i-v2", "2026-04-01", ev("v2")),
		"i-v3": pr9Entry("i-v3", "2026-04-01", ev("v3")),
	}}
	ls := ledger.NewState()
	ls.Rules["lr-v"] = &ledger.LedgerRule{
		ID: "lr-v", Kind: ledger.KindRule, Scope: "global", Text: "Check exit codes before reporting done",
		Status: ledger.StatusHard, HardReason: ledger.HardViolationPromoted, Origin: ledger.OriginSeedConfirmed, ConfirmedBy: "seed",
		EvidenceIDs: []string{"i-v1", "i-v2", "i-v3"}, EvidenceCount: 3,
		DistinctDays:  []string{"2026-10-01", "2026-10-20", "2026-11-20"},
		ViolationIDs:  []string{"i-v1", "i-v2", "i-v3"},
		ViolationDays: []string{"2026-10-01", "2026-10-20", "2026-11-20"},
		ViolationEvents: []ledger.SightingEvent{
			{ID: "i-v1", Day: "2026-10-01", Quote: "first correction"},
			{ID: "i-v2", Day: "2026-10-20", Quote: "second correction"},
			{ID: "i-v3", Day: "2026-11-20", Quote: "third correction"},
		},
		ViolationCount: 3, FirstSeen: "2026-10-01", LastEvidenceAt: "2026-11-20", LastViolationAt: "2026-11-20",
	}
	out := sliceLedgerBefore(ls, st, pr9Filter(), pr9Cutoff)
	r := out.Rules["lr-v"]
	if r == nil {
		t.Fatal("pre-cutoff rule dropped")
	}
	if slices.Contains(r.ViolationIDs, "i-v3") || r.ViolationCount != 2 {
		t.Fatalf("post-cutoff violation kept through its old L0: ids=%v count=%d", r.ViolationIDs, r.ViolationCount)
	}
	if ledger.MeetsHardViolationThreshold(r, prevDay(pr9Cutoff)) || r.Status == ledger.StatusHard {
		t.Fatalf("[硬] worn before the third violation: status=%s", r.Status)
	}
	if src := ls.Rules["lr-v"]; src.ViolationCount != 3 || len(src.ViolationIDs) != 3 || src.Status != ledger.StatusHard {
		t.Fatal("slicing mutated the source ledger")
	}
}

func TestSliceFiltersMemberSummaryLedgerLeavesBeforeCutoff(t *testing.T) {
	cls := &entry.Entry{
		ID:      "j-cls-cold-slice",
		Facet:   entry.Interaction,
		Grain:   entry.Class,
		Type:    "rule",
		Text:    pr7SchemeAText,
		Status:  entry.Stable,
		Origin:  entry.Behavior,
		Members: []string{"j-cold-1", "j-cold-2", "j-cold-3", "j-cold-late"},
		Scopes:  []entry.Scope{{Kind: entry.ScopeGlobal}},
		First:   "2026-10-05",
		Last:    "2026-11-10",
		Count:   4,
		MemberSummary: &entry.MemberSummary{
			Ledger: &entry.MemberLedgerSummary{
				Leaves: []entry.MemberLeafEvent{
					{Day: "2026-10-05", Ref: "chats/pantry-1", LeafID: "j-cold-1", SceneType: entry.SceneAssistantChat},
					{Day: "2026-10-14", Ref: "chats/pantry-2", LeafID: "j-cold-2", SceneType: entry.SceneAssistantChat},
					{Day: "2026-10-22", Ref: "chats/pantry-3", LeafID: "j-cold-3", SceneType: entry.SceneAssistantChat},
					{Day: "2026-11-10", Ref: "asks/pantry-4", LeafID: "j-cold-late", SceneType: entry.SceneDecisionCard},
				},
			},
		},
	}
	st := &store.State{Entries: map[string]*entry.Entry{cls.ID: cls}}

	for _, tc := range []struct {
		name   string
		sliced *store.State
	}{
		{name: "copied", sliced: sliceStateBefore(st, pr9Cutoff)},
		{name: "shared", sliced: sliceStateBeforeShared(st, pr9Cutoff, sliceByFirstSeen)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.sliced.Entries[cls.ID]
			if got == nil || got.MemberSummary == nil || got.MemberSummary.Ledger == nil {
				t.Fatalf("sliced class missing MemberSummary.Ledger: %+v", got)
			}
			if len(got.MemberSummary.Ledger.Leaves) != 3 {
				t.Fatalf("sliced leaves count = %d, want 3 (post-cutoff leaf must be dropped): %+v",
					len(got.MemberSummary.Ledger.Leaves), got.MemberSummary.Ledger.Leaves)
			}
			for _, ml := range got.MemberSummary.Ledger.Leaves {
				if ml.Day >= pr9Cutoff {
					t.Fatalf("post-cutoff leaf leaked through slice: %+v", ml)
				}
			}
			if len(cls.MemberSummary.Ledger.Leaves) != 4 {
				t.Fatal("slicing mutated the source entry MemberSummary")
			}

			ls := ledger.NewState()
			r := &ledger.LedgerRule{
				ID:                 "lr-cold-slice",
				Kind:               ledger.KindRule,
				Scope:              "global",
				Text:               pr7SchemeAText,
				Status:             ledger.StatusProposed,
				Origin:             ledger.OriginExtracted,
				PermissionPolarity: ledger.PermissionRestrictOrVerify,
				EvidenceIDs:        []string{cls.ID},
				EvidenceCount:      4,
				FirstSeen:          "2026-10-05",
				LastEvidenceAt:     "2026-10-22",
			}
			ls.Rules[r.ID] = r
			prov := ledger.CollectRuleProvenance(r, tc.sliced)
			if slices.Contains(prov.Days, "2026-11-10") || slices.Contains(prov.SceneTypes, entry.SceneDecisionCard) {
				t.Fatalf("sliced provenance leaked post-cutoff cold leaf: days=%v scenes=%v", prov.Days, prov.SceneTypes)
			}
			if ok, _, _ := ls.MeetsSchemeA(r, tc.sliced, prevDay(pr9Cutoff)); ok {
				t.Fatal("single pre-cutoff scene type must not satisfy the automatic standing promotion gate before cutoff")
			}
			if ok, _, why := ls.MeetsSchemeA(r, st, "2026-11-15"); !ok {
				t.Fatalf("unsliced state with pre+post cutoff scenes should satisfy the automatic standing promotion gate, blocked by %q", why)
			}
		})
	}
}
