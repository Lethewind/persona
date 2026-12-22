package memsrc

import (
	"fmt"
	"math/rand"
	"testing"
)

func referenceFirstIdentityMatch(c Candidate, chosen []Candidate) (string, bool) {
	for _, h := range chosen {
		if sharesStandingIdentity(h, c) {
			return h.ID, true
		}
	}
	return "", false
}

func referenceIdentityCoverID(c Candidate, chosen []Candidate) (string, bool) {
	for _, h := range chosen {
		if sharesStandingIdentity(c, h) && h.ID != "" {
			return h.ID, true
		}
	}
	return "", false
}

func TestStandingCoverageIndex_EdgeCasesAndOrderingParity(t *testing.T) {
	chosen := []Candidate{
		{
			ID:        "stand-empty-text",
			Text:      "",
			LedgerRef: "lr-001",
			CoveredIDs: []string{
				"base-cov-a@2026-12-01",
				"base-cov-b",
				"base-cov-a", // duplicate
			},
			EvidenceIDs: []string{"ev-001", "ev-002", "ev-003", "ev-004", "ev-005", "ev-006", "ev-007", "ev-008", "ev-009", "ev-010"},
			FromLedger:  true,
		},
		{
			ID:   "stand-text-match-early",
			Text: "[硬] Always inspect greenhouse vents before morning irrigation",
		},
		{
			ID:          "stand-lineage-match-late",
			Text:        "Completely unrelated pottery kiln instructions",
			EvidenceIDs: []string{"ev-shared-late"},
		},
		{
			ID:              "stand-guardrail-1",
			Text:            "[界] Never skip temperature check on sourdough starter",
			Bucket:          BucketGuardrail,
			GuardrailExempt: true,
			EvidenceIDs:     []string{"ev-guard-shared"},
		},
		{
			ID:          "",
			Text:        "Anonymous standing rule without ID",
			LedgerRef:   "lr-anon",
			EvidenceIDs: []string{"ev-anon"},
		},
		{
			ID:        "stand-after-anon",
			Text:      "Named standing rule sharing lr-anon",
			LedgerRef: "lr-anon",
		},
	}

	idx := newStandingCoverageIndexFromSlice(chosen)

	probes := []Candidate{
		// Empty candidate.
		{},
		// Direct LedgerRef match on index 0.
		{ID: "probe-lr", LedgerRef: "lr-001", Text: "unrelated"},
		// CoveredIDs base-ID match with @suffix normalization.
		{ID: "base-cov-a@2026-12-05", Text: "unrelated", L1: true},
		// Candidate's CoveredIDs naming standing's LedgerRef.
		{ID: "probe-rev-cov", CoveredIDs: []string{"lr-001@rev2"}, Text: "unrelated", L1: true},
		// Text matches index 1 earlier than lineage match on index 2 -> must return index 1!
		{
			ID:          "probe-order-text-first",
			Text:        "Always inspect greenhouse vents before morning irrigation",
			EvidenceIDs: []string{"ev-shared-late"},
		},
		// Lineage matches index 0 earlier than text match on index 1 -> must return index 0!
		{
			ID:          "probe-order-lineage-first",
			Text:        "Always inspect greenhouse vents before morning irrigation",
			EvidenceIDs: []string{"ev-009"},
		},
		// Non-guardrail L1 sharing only EvidenceID must NOT match via lineage.
		{
			ID:          "probe-l1-no-lineage",
			Text:        "Distinct orchard pruning guideline",
			L1:          true,
			EvidenceIDs: []string{"ev-shared-late"},
		},
		// Portrait claim sharing EvidenceID MUST match via full lineage.
		{
			ID:          "pt-portrait-1",
			Text:        "Distinct portrait observation",
			L1:          true,
			TraceKind:   TraceKindPortraitClaim,
			EvidenceIDs: []string{"ev-shared-late"},
		},
		// Guardrail sharing EvidenceID with guardrail MUST match sharesStandingIdentity.
		{
			ID:          "probe-guard-2",
			Text:        "Distinct guardrail wording",
			Bucket:      BucketGuardrail,
			L1:          true,
			EvidenceIDs: []string{"ev-guard-shared"},
		},
		// Non-guardrail L1 sharing EvidenceID with guardrail must NOT match sharesStandingIdentity.
		{
			ID:          "probe-nonguard-l1",
			Text:        "Distinct contract wording",
			Bucket:      BucketContract,
			L1:          true,
			EvidenceIDs: []string{"ev-guard-shared"},
		},
		// Matches anonymous standing item (index 4) AND named item (index 5) via LedgerRef.
		{
			ID:        "probe-anon-vs-named",
			LedgerRef: "lr-anon",
			Text:      "unrelated",
			L1:        true,
		},
	}

	for _, c := range probes {
		wantCov, wantID := coveredByStanding(c, chosen)
		gotCov, gotID := idx.coveredBy(c)
		if gotCov != wantCov || gotID != wantID {
			t.Errorf("coveredBy(%q) = (%v, %q), want (%v, %q)", c.ID, gotCov, gotID, wantCov, wantID)
		}

		wantMatchID, wantMatch := referenceFirstIdentityMatch(c, chosen)
		gotMatchID, gotMatch := idx.firstIdentityMatch(c)
		if gotMatch != wantMatch || gotMatchID != wantMatchID {
			t.Errorf("firstIdentityMatch(%q) = (%q, %v), want (%q, %v)", c.ID, gotMatchID, gotMatch, wantMatchID, wantMatch)
		}
		if gotShares := idx.sharesIdentity(c); gotShares != wantMatch {
			t.Errorf("sharesIdentity(%q) = %v, want %v", c.ID, gotShares, wantMatch)
		}

		ck := newCandidateCoverageKey(c)
		wantNonEmptyID, wantNonEmpty := referenceIdentityCoverID(c, chosen)
		gotNonEmptyID, gotNonEmpty := idx.identityCoverIDWithKey(c, &ck)
		if gotNonEmpty != wantNonEmpty || gotNonEmptyID != wantNonEmptyID {
			t.Errorf("identityCoverIDWithKey(%q) = (%q, %v), want (%q, %v)", c.ID, gotNonEmptyID, gotNonEmpty, wantNonEmptyID, wantNonEmpty)
		}
	}
}

func TestStandingCoverageIndex_RandomizedDifferentialParity(t *testing.T) {
	rng := rand.New(rand.NewSource(20261214))

	texts := []string{
		"",
		"Always check greenhouse thermometer before opening roof vents",
		"[硬] Check greenhouse thermometer before opening roof vents each morning",
		"[界] Never leave pottery kiln unattended during high firing",
		"Prefer crisp concise bullet summaries for bakery inventory logs",
		"Keep garden tool shed locked after dusk",
		"Verify sourdough starter temperature before mixing dough",
		"Log weekly orchard irrigation volume in notebook",
		"Sort ceramic glazes by firing cone number",
		"Water young cedar saplings twice weekly in summer",
	}
	buckets := []string{BucketHot, BucketGuardrail, BucketProfile, BucketContract, BucketPrinciple}
	idPool := make([]string, 30)
	for i := range idPool {
		idPool[i] = fmt.Sprintf("synth-id-%02d", i)
	}
	randIDs := func(maxN int) []string {
		n := rng.Intn(maxN + 1)
		if n == 0 {
			return nil
		}
		out := make([]string, n)
		for i := 0; i < n; i++ {
			id := idPool[rng.Intn(len(idPool))]
			if rng.Intn(4) == 0 {
				id += "@2026-12-01"
			}
			out[i] = id
		}
		return out
	}

	const totalCands = 120
	all := make([]Candidate, totalCands)
	for i := 0; i < totalCands; i++ {
		id := fmt.Sprintf("cand-%03d", i)
		if rng.Intn(5) == 0 {
			id = idPool[rng.Intn(len(idPool))]
		} else if rng.Intn(8) == 0 {
			id = "pt-" + id
		}
		var lr string
		if rng.Intn(3) == 0 {
			lr = idPool[rng.Intn(len(idPool))]
		}
		all[i] = Candidate{
			ID:              id,
			Text:            texts[rng.Intn(len(texts))],
			Bucket:          buckets[rng.Intn(len(buckets))],
			L1:              rng.Intn(2) == 0,
			FromLedger:      rng.Intn(3) == 0,
			GuardrailExempt: rng.Intn(6) == 0,
			LedgerRef:       lr,
			CoveredIDs:      randIDs(12),
			EvidenceIDs:     randIDs(12),
		}
	}

	var chosen []Candidate
	idx := newStandingCoverageIndex(32)
	for step := 0; step < 30; step++ {
		c := all[step]
		chosen = append(chosen, c)
		idx.add(c)

		// Compare every candidate against the incrementally growing standing set.
		for j := 0; j < totalCands; j++ {
			probe := all[j]
			wantCov, wantID := coveredByStanding(probe, chosen)
			gotCov, gotID := idx.coveredBy(probe)
			if gotCov != wantCov || gotID != wantID {
				t.Fatalf("step %d probe %d (%q): coveredBy = (%v, %q), want (%v, %q)",
					step, j, probe.ID, gotCov, gotID, wantCov, wantID)
			}

			wantIDMatch, wantHas := referenceFirstIdentityMatch(probe, chosen)
			gotIDMatch, gotHas := idx.firstIdentityMatch(probe)
			if gotHas != wantHas || gotIDMatch != wantIDMatch {
				t.Fatalf("step %d probe %d (%q): firstIdentityMatch = (%q, %v), want (%q, %v)",
					step, j, probe.ID, gotIDMatch, gotHas, wantIDMatch, wantHas)
			}
		}
	}
}
