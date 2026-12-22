package portrait

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// All fixtures in this file are strictly synthetic neutral English placeholders.

func TestGuardrailDualSourceFivePairsDedupToZero(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	st := &store.State{Entries: map[string]*entry.Entry{}}
	var ledgerItems []entry.ResidentLedgerItem

	// Five dual-source guardrail pairs sharing backing L0 IDs with deliberately low text overlap
	// (well below the legacy 0.72 Jaccard threshold), verifying 5 pairs collapse to 5 unique claims (0 duplicates).
	pairs := []struct {
		l0ID     string
		lgID     string
		seedText string
		ledText  string
	}{
		{
			l0ID:     "i-pair-01",
			lgID:     "lg-pair-01",
			seedText: "Yellow lower tomato leaves are normal aging rather than blight",
			ledText:  "Do not interpret curled basil tips as root rot or pest damage",
		},
		{
			l0ID:     "i-pair-02",
			lgID:     "lg-pair-02",
			seedText: "Drooping squash at noon indicates heat stress without extra watering",
			ledText:  "Limp pumpkin vines mean shade is needed so avoid flooding the raised bed",
		},
		{
			l0ID:     "i-pair-03",
			lgID:     "lg-pair-03",
			seedText: "Pruning crossed apple branches aims at airflow improvement instead of a smaller crop",
			ledText:  "Hard winter pruning targets dead wood and never removes healthy fruit spurs",
		},
		{
			l0ID:     "i-pair-04",
			lgID:     "lg-pair-04",
			seedText: "Skipping extra fertilizer feeds keeps young seedlings sturdy and compact",
			ledText:  "Maintain steady watering rhythm without adding unrequested compost layers",
		},
		{
			l0ID:     "i-pair-05",
			lgID:     "lg-pair-05",
			seedText: "Testing soil acidity verifies conditions before planting permanent fruit trees",
			ledText:  "Pale blueberry leaves call for sulfur rather than digging up the whole bush",
		},
	}

	for _, p := range pairs {
		st.Entries[p.l0ID] = &entry.Entry{
			ID:        p.l0ID,
			Facet:     entry.Persona,
			Type:      "guardrail",
			Text:      p.seedText,
			Status:    entry.Stable,
			Origin:    entry.Seed,
			LedgerRef: p.lgID,
			Count:     2,
			Last:      "2026-11-28",
			Verdicts:  []entry.Verdict{{Mark: "right", By: "user", At: "2026-11-28"}},
		}
		ledgerItems = append(ledgerItems, entry.ResidentLedgerItem{
			ID:              p.lgID,
			Kind:            entry.LedgerKindGuardrail,
			Scope:           "global",
			Text:            p.ledText,
			Status:          entry.LedgerStatusActive,
			Origin:          "extracted",
			GuardrailExempt: true,
			EvidenceCount:   3,
			CoveredIDs:      []string{p.l0ID + "@chats/demo@2026-11-28"},
			LastEvidenceAt:  "2026-11-29",
		})
	}

	// Add 1 distinct standalone self-statement guardrail that shares no lineage with the 5 pairs.
	st.Entries["i-solo-06"] = &entry.Entry{
		ID:       "i-solo-06",
		Facet:    entry.Persona,
		Type:     "guardrail",
		Text:     "Bare plum branches during late winter mean dormancy rather than a dead tree",
		Status:   entry.Stable,
		Count:    2,
		Last:     "2026-11-29",
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Day: "2026-11-29", Authority: entry.AuthDirectSelfStatement, Quote: "When the plum is bare in winter it is resting"}},
	}

	pt := Build(st, BuildOptions{
		Now:         now,
		Lang:        "en",
		DataThrough: "2026-11-29",
		LedgerItems: ledgerItems,
	})

	sec, ok := pt.Section(entry.PortraitDimGuardrails)
	if !ok {
		t.Fatal("missing guardrails section")
	}
	if len(sec.Claims) != 6 {
		t.Fatalf("got %d guardrails after dual-source dedup, want 6 (5 deduplicated pairs + 1 standalone): %+v", len(sec.Claims), sec.Claims)
	}

	// Each of the 5 pairs must exist exactly once, prefer ledger_synced wording, carry LedgerRef, and retain the L0 ID.
	seenLG := map[string]int{}
	for _, cl := range sec.Claims {
		if ref := ClaimLedgerRef(cl); ref != "" {
			seenLG[ref]++
			if cl.SourceKind != SourceLedgerSynced {
				t.Errorf("pair %s kept source %q, want %q", ref, cl.SourceKind, SourceLedgerSynced)
			}
		}
	}
	for _, p := range pairs {
		if seenLG[p.lgID] != 1 {
			t.Errorf("ledger guardrail %s appeared %d times, want 1", p.lgID, seenLG[p.lgID])
		}
		foundL0 := false
		for _, cl := range sec.Claims {
			if ClaimLedgerRef(cl) == p.lgID && slices.Contains(ClaimBaseEvidenceIDs(cl), p.l0ID) {
				foundL0 = true
				if cl.Text != p.ledText {
					t.Errorf("pair %s text = %q, want ledger wording %q", p.lgID, cl.Text, p.ledText)
				}
			}
		}
		if !foundL0 {
			t.Errorf("pair %s lost backing L0 evidence ID %s", p.lgID, p.l0ID)
		}
	}
}

func TestGuardrailFourLevelDedupAndNegationFirst(t *testing.T) {
	// Verify all 4 match levels via claimMatchLevel.
	cL1A := PortraitClaim{Dimension: entry.PortraitDimGuardrails, Text: "Alpha wording one", LedgerRef: "lg-100", SourceKind: SourceLedgerSynced}
	cL1B := PortraitClaim{Dimension: entry.PortraitDimGuardrails, Text: "Completely unrelated wording two", LedgerRef: "lg-100", SourceKind: SourceSeedConfirmed}
	if lvl := claimMatchLevel(cL1A, cL1B); lvl != 1 {
		t.Fatalf("Level 1 LedgerRef match level = %d, want 1", lvl)
	}

	cL2A := PortraitClaim{Dimension: entry.PortraitDimGuardrails, Text: "Phrase alpha", EvidenceIDs: []string{"i-ev-1", "i-ev-2"}, SourceKind: SourceLedgerSynced}
	cL2B := PortraitClaim{Dimension: entry.PortraitDimGuardrails, Text: "Distinct wording beta", EvidenceIDs: []string{"i-ev-1@chat@2026-11-28"}, SourceKind: SourceSeedConfirmed}
	if lvl := claimMatchLevel(cL2A, cL2B); lvl != 2 {
		t.Fatalf("Level 2 EvidenceIDs >=50%% match level = %d, want 2", lvl)
	}

	cL3A := PortraitClaim{Dimension: entry.PortraitDimGuardrails, Text: "Keep the compost piles evenly damp.", SourceKind: SourceLedgerSynced}
	cL3B := PortraitClaim{Dimension: entry.PortraitDimGuardrails, Text: "  KEEP THE COMPOST PILES EVENLY DAMP! ", SourceKind: SourceSeedConfirmed}
	if lvl := claimMatchLevel(cL3A, cL3B); lvl != 3 {
		t.Fatalf("Level 3 normalized exact text match level = %d, want 3", lvl)
	}

	cL4A := PortraitClaim{Dimension: entry.PortraitDimGuardrails, Text: "Avoid labeling curled pepper leaves as a viral mosaic during inspection", SourceKind: SourceLedgerSynced}
	cL4B := PortraitClaim{Dimension: entry.PortraitDimGuardrails, Text: "Avoid labeling curled pepper leaves as a viral mosaic", SourceKind: SourceSeedConfirmed}
	if lvl := claimMatchLevel(cL4A, cL4B); lvl != 4 {
		t.Fatalf("Level 4 cross-source near-duplicate match level = %d, want 4", lvl)
	}

	// Strict negation-first in mergeDuplicateClaims regardless of argument order or incoming source strength.
	rejected := PortraitClaim{
		ID:          "pt-rej",
		Dimension:   entry.PortraitDimGuardrails,
		Text:        "Rejected claim wording",
		Status:      entry.PortraitStatusRejected,
		SourceKind:  SourceSeedConfirmed,
		LedgerRef:   "lg-neg-1",
		EvidenceIDs: []string{"i-neg-1"},
	}
	confirmedLedger := PortraitClaim{
		ID:          "pt-conf",
		Dimension:   entry.PortraitDimGuardrails,
		Text:        "Reworded active ledger claim",
		Status:      entry.PortraitStatusConfirmed,
		SourceKind:  SourceLedgerSynced,
		LedgerRef:   "lg-neg-1",
		EvidenceIDs: []string{"lg-neg-1", "i-neg-1"},
	}
	userEdited := PortraitClaim{
		ID:          "pt-edit",
		Dimension:   entry.PortraitDimGuardrails,
		Text:        "User edited wording",
		UserEdit:    &entry.UserEdit{Text: "User edited wording", At: "2026-12-01"},
		Status:      entry.PortraitStatusConfirmed,
		SourceKind:  SourceUserEdited,
		LedgerRef:   "lg-neg-1",
		EvidenceIDs: []string{"i-neg-1"},
	}

	for _, tc := range []struct {
		name string
		a, b PortraitClaim
	}{
		{"rejected_left_vs_confirmed_ledger", rejected, confirmedLedger},
		{"confirmed_ledger_vs_rejected_right", confirmedLedger, rejected},
		{"rejected_left_vs_user_edited", rejected, userEdited},
		{"user_edited_vs_rejected_right", userEdited, rejected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := mergeDuplicateClaims(tc.a, tc.b)
			if m.Status != entry.PortraitStatusRejected {
				t.Fatalf("mergeDuplicateClaims(%s) status = %q, want %q", tc.name, m.Status, entry.PortraitStatusRejected)
			}
			if ClaimLedgerRef(m) != "lg-neg-1" {
				t.Fatalf("merged LedgerRef = %q, want lg-neg-1", ClaimLedgerRef(m))
			}
			if !slices.Contains(ClaimBaseEvidenceIDs(m), "i-neg-1") {
				t.Fatalf("merged EvidenceIDs = %v, missing i-neg-1", m.EvidenceIDs)
			}
		})
	}

	// Strict negation-first in mergeExistingDecision when Existing had a rejected claim and new build produces confirmed.
	merged := mergeExistingDecision(confirmedLedger, rejected)
	if merged.Status != entry.PortraitStatusRejected {
		t.Fatalf("mergeExistingDecision resurrected rejected claim to %q", merged.Status)
	}

	// Full Build check: rejected claim in Existing + external tombstone must never resurrect even when reworded.
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"i-neg-1": {
				ID:        "i-neg-1",
				Facet:     entry.Persona,
				Type:      "guardrail",
				Text:      "Brand new reworded seed phrasing after rejection",
				Status:    entry.Stable,
				Origin:    entry.Seed,
				LedgerRef: "lg-neg-1",
				Count:     3,
				Last:      "2026-12-01",
				Verdicts:  []entry.Verdict{{Mark: "right", By: "user", At: "2026-12-01"}},
			},
		},
	}
	existing := New("en")
	existing.DataThrough = "2026-12-01"
	sec, _ := existing.Section(entry.PortraitDimGuardrails)
	sec.Claims = append(sec.Claims, rejected)
	existing.AddLineageTombstone(entry.LineageTombstone{
		LedgerRef:   "lg-neg-1",
		EvidenceIDs: []string{"i-neg-1"},
		MarkedBy:    "portrait_reject",
		MarkedAt:    "2026-12-01",
	})

	rebuilt := Build(st, BuildOptions{
		Now:         time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC),
		Lang:        "en",
		DataThrough: "2026-12-01",
		Existing:    existing,
		LedgerItems: []entry.ResidentLedgerItem{{
			ID:              "lg-neg-1",
			Kind:            entry.LedgerKindGuardrail,
			Text:            "Another reworded ledger phrasing",
			Status:          entry.LedgerStatusActive,
			GuardrailExempt: true,
			CoveredIDs:      []string{"i-neg-1"},
			LastEvidenceAt:  "2026-12-01",
		}},
	})
	gSec, _ := rebuilt.Section(entry.PortraitDimGuardrails)
	if len(gSec.Claims) != 1 {
		t.Fatalf("expected 1 deduplicated rejected claim, got %d: %+v", len(gSec.Claims), gSec.Claims)
	}
	if gSec.Claims[0].Status != entry.PortraitStatusRejected {
		t.Fatalf("rebuilt claim status = %q, want %q", gSec.Claims[0].Status, entry.PortraitStatusRejected)
	}
	// Rejected claims must NEVER surface in ExportView.
	view := rebuilt.ExportView()
	for _, cl := range view.Claims {
		if cl.Dimension == entry.PortraitDimGuardrails {
			t.Fatalf("rejected guardrail leaked into ExportView: %+v", cl)
		}
	}
}

func TestComputeCollateralClaimIDs(t *testing.T) {
	// Case 1: 1-to-1 origin tombstone has 0 collateral hits.
	p1 := New("en")
	p1.DataThrough = "2026-12-02"
	gSec, _ := p1.Section(entry.PortraitDimGuardrails)
	gSec.Claims = append(gSec.Claims, PortraitClaim{
		ID:          "pt-origin-1",
		Dimension:   entry.PortraitDimGuardrails,
		Text:        "Origin guardrail claim",
		Status:      entry.PortraitStatusConfirmed,
		LedgerRef:   "lg-origin-1",
		EvidenceIDs: []string{"lg-origin-1", "i-ev-shared"},
	})
	p1.RejectByLineage("lg-origin-1", []string{"i-ev-shared"}, "Origin guardrail claim", "ledger_retire", "2026-12-02", "retired")
	if p1.TombstoneCollateralCount != 0 {
		t.Fatalf("1-to-1 origin tombstone collateral count = %d, want 0", p1.TombstoneCollateralCount)
	}

	// Case 2: Second distinct claim in another dimension shares i-ev-shared -> collateral count = 1.
	vSec, _ := p1.Section(entry.PortraitDimValuesBeliefs)
	vSec.Claims = append(vSec.Claims, PortraitClaim{
		ID:          "pt-collat-2",
		Dimension:   entry.PortraitDimValuesBeliefs,
		Text:        "Unrelated belief citing the same entry",
		Status:      entry.PortraitStatusConfirmed,
		EvidenceIDs: []string{"i-ev-shared"},
	})
	collat := p1.ComputeCollateralClaimIDs(nil)
	if len(collat) != 1 || collat[0] != "pt-collat-2" {
		t.Fatalf("ComputeCollateralClaimIDs = %v, want [pt-collat-2]", collat)
	}
	// Trigger recount via RejectByLineage and verify persisted TombstoneCollateralCount updates to 1.
	p1.RejectByLineage("lg-origin-1", []string{"i-ev-shared"}, "Origin guardrail claim", "ledger_retire", "2026-12-02", "retired")
	if p1.TombstoneCollateralCount != 1 {
		t.Fatalf("persisted TombstoneCollateralCount = %d, want 1 (claims=%s)", p1.TombstoneCollateralCount, fmt.Sprintf("%+v", p1.AllClaims()))
	}
}
