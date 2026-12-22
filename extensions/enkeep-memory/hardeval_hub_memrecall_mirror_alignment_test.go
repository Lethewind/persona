package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
)

// All fixtures in this file use clearly fictional garden, bakery, and library scenarios.

func TestHubMirrorSNRTieredScoringSummaryGateAndQuotas(t *testing.T) {
	on := true
	led := newHubTurnRecallLedger(hubTurnLedgerMaxSessions)
	const session = "sess-garden-bakery-snr"
	led.BeginTurn(session, false, false, nil, nil)

	pool := []memsrc.Entry{
		{
			ID:       "portrait:overview",
			Text:     "Broad garden summary mentioning sourdough oven timing " + strings.Repeat("p", 320),
			Facet:    "persona",
			Status:   "active",
			Rank:     990,
			Subjects: []string{"owner-profile"},
		},
		{
			ID:     "world-body-high",
			Text:   "Casual note that mentions garden tools once in prose " + strings.Repeat("w", 120),
			Facet:  "world",
			Status: "active",
			Rank:   960,
		},
		{
			ID:       "lr-garden-rule",
			Text:     "Check soil moisture before turning on the garden drip line.",
			Facet:    "workflow",
			Status:   "active",
			Rank:     260,
			Subjects: []string{"garden"},
		},
		{
			ID:       "w-garden-fact",
			Text:     "The garden greenhouse stores spare clay pots on the north rack.",
			Facet:    "world",
			Status:   "active",
			Rank:     250,
			Subjects: []string{"garden"},
		},
	}

	res := led.RecallWithLedger(hubRecallRequest{
		Session:    session,
		Tag:        "garden",
		Pool:       pool,
		MaxBytes:   hubRecallMaxBytes,
		SNREnabled: &on,
	})
	if res.SummaryHits != 0 {
		t.Fatalf("body-only summary hit leaked into recall: summary_hits=%d hits=%v", res.SummaryHits, entryIDs(res.Hits))
	}
	if len(res.Hits) < 2 {
		t.Fatalf("expected strong rule and fact hits, got %v", entryIDs(res.Hits))
	}
	// MatchTier 3 exact-subject entries (Rank 260/250) must outrank body-only Rank 960.
	if res.Hits[0].ID != "lr-garden-rule" || res.Hits[1].ID != "w-garden-fact" {
		t.Fatalf("tiered order = %v, want [lr-garden-rule, w-garden-fact] ahead of body-only", entryIDs(res.Hits))
	}
	if len(res.SelectedTiers) != len(res.Hits) || len(res.SelectedLayers) != len(res.Hits) {
		t.Fatalf("diagnostics length mismatch: hits=%d tiers=%d layers=%d", len(res.Hits), len(res.SelectedTiers), len(res.SelectedLayers))
	}
	if res.SelectedTiers[0] != hubMatchTierStrong || res.SelectedLayers[0] != hubRecallLayerRule {
		t.Fatalf("first hit diagnostics = tier:%d layer:%q, want tier:%d layer:%q",
			res.SelectedTiers[0], res.SelectedLayers[0], hubMatchTierStrong, hubRecallLayerRule)
	}
	if res.SelectedTiers[1] != hubMatchTierStrong || res.SelectedLayers[1] != hubRecallLayerFact {
		t.Fatalf("second hit diagnostics = tier:%d layer:%q, want tier:%d layer:%q",
			res.SelectedTiers[1], res.SelectedLayers[1], hubMatchTierStrong, hubRecallLayerFact)
	}

	// Explicit summary subject match with no other matching layer uses lone-match exception up to maxBytes.
	lone := led.RecallWithLedger(hubRecallRequest{
		Session:    session,
		Tag:        "owner-profile",
		Pool:       pool,
		MaxBytes:   hubRecallMaxBytes,
		SNREnabled: &on,
	})
	if lone.SummaryHits != 1 || !slices.Equal(entryIDs(lone.Hits), []string{"portrait:overview"}) {
		t.Fatalf("explicit lone summary query = hits:%v summary_hits:%d, want [portrait:overview] / 1",
			entryIDs(lone.Hits), lone.SummaryHits)
	}
}

func TestHubMirrorSNRResolveProjectMatchesHubNormalizer(t *testing.T) {
	on := true
	led := newHubTurnRecallLedger(hubTurnLedgerMaxSessions)
	const session = "sess-library-project-norm"
	led.BeginTurn(session, false, false, nil, nil)

	pool := []memsrc.Entry{
		{
			ID:       "lib-main-rule",
			Text:     "Shelve returned fiction books in the main library reading room.",
			Facet:    "workflow",
			Status:   "active",
			Rank:     800,
			Subjects: []string{"scope:project:main", "library"},
		},
		{
			ID:       "lib-bakery-rule",
			Text:     "Keep bakery recipe binders away from the flour bin.",
			Facet:    "workflow",
			Status:   "active",
			Rank:     850,
			Subjects: []string{"scope:project:rye-bakery", "library"},
		},
	}

	// Hub memrecall.ResolveProject keeps non-global project slugs such as "main" and excludes other scoped projects.
	res := led.RecallWithLedger(hubRecallRequest{
		Session:          session,
		EntryPoint:       hubEntryPointLeader,
		Tag:              "library",
		BoundProjectSlug: "project:Main",
		BoundProjectName: "Main Library",
		Pool:             pool,
		MaxBytes:         hubRecallMaxBytes,
		SNREnabled:       &on,
	})
	if res.EffectiveProjectSlug != "main" {
		t.Fatalf("EffectiveProjectSlug = %q, want %q", res.EffectiveProjectSlug, "main")
	}
	if !slices.Equal(entryIDs(res.Hits), []string{"lib-main-rule"}) {
		t.Fatalf("project-filtered SNR hits = %v, want [lib-main-rule]", entryIDs(res.Hits))
	}
	if res.ExcludedByProject != 1 {
		t.Fatalf("ExcludedByProject = %d, want 1", res.ExcludedByProject)
	}

	// Main chat must never infer a project from bound fields.
	if s, n := hubResolveRecallProjectSNR(hubEntryPointMain, "", "rye-bakery", "Rye Bakery"); s != "" || n != "" {
		t.Fatalf("main chat inferred project (%q, %q), want empty", s, n)
	}
	if s, n := hubResolveRecallProjectSNR(hubEntryPointLeader, "scope:project:global", "rye-bakery", "Rye Bakery"); s != "rye-bakery" || n != "Rye Bakery" {
		t.Fatalf("global explicit override fell back to (%q, %q), want (rye-bakery, Rye Bakery)", s, n)
	}
}

func TestHubMirrorReplayTurnArmV8WithSNRStopLossAndDiagnostics(t *testing.T) {
	on := true
	var pool []memsrc.Entry
	for _, topic := range []string{"bakery", "garden"} {
		for i := 0; i < 6; i++ {
			txt := fmt.Sprintf("Routine %s checklist note %02d ", topic, i)
			txt += strings.Repeat("x", 300-len(txt))
			pool = append(pool, memsrc.Entry{
				ID:     fmt.Sprintf("weak-%s-%02d", topic, i),
				Text:   txt,
				Facet:  "world",
				Status: "active",
				Rank:   620 - i,
			})
		}
	}
	pool = append(pool, memsrc.Entry{
		ID:       "strong-library-rule",
		Text:     "Verify library book barcodes before archiving returns.",
		Facet:    "workflow",
		Status:   "active",
		Rank:     700,
		Subjects: []string{"library"},
	})

	turn := hubReplayTurnArmV8WithSNR(
		"sess-arm-v8-snr",
		pool,
		hubVisible,
		nil,
		nil,
		"Prepare morning schedule.",
		[]string{"bakery", "garden", "library"},
		"",
		nil,
		hubRecallMaxBytes,
		&on,
	)
	if turn.DupCounts.Total != 0 {
		t.Fatalf("expected 0 within-turn duplicates, got %+v", turn.DupCounts)
	}
	if turn.TurnTier1Bytes != hubTurnTier1MaxBytes {
		t.Fatalf("TurnTier1Bytes = %d, want exact per-turn cap %d", turn.TurnTier1Bytes, hubTurnTier1MaxBytes)
	}
	if !slices.Contains(entryIDs(turn.RecallHits), "strong-library-rule") {
		t.Fatalf("strong Tier 3 entry blocked after Tier 1 stop-loss: %v", entryIDs(turn.RecallHits))
	}
	if len(turn.CallResults) != 3 || turn.CallResults[2].Tier1Bytes != 0 {
		t.Fatalf("third call should add 0 Tier 1 bytes, got %+v", turn.CallResults)
	}
}

func TestHubHighDiscriminabilitySubjectRejectsPunctuationOnlyNonASCII(t *testing.T) {
	for _, raw := range []string{"——", "《》", "。。", "1234", "ab"} {
		if _, _, ok := hubHighDiscriminabilitySubject(raw); ok {
			t.Errorf("hubHighDiscriminabilitySubject(%q) = ok, want false", raw)
		}
	}
	for _, raw := range []string{"library", "bakery-oven", "花园", "面包房"} {
		if _, _, ok := hubHighDiscriminabilitySubject(raw); !ok {
			t.Errorf("hubHighDiscriminabilitySubject(%q) = false, want ok", raw)
		}
	}
}

func TestHubMirrorRecallWithLedgerVsSelectInTurnBoundary(t *testing.T) {
	on := true
	weakText := "Routine garden soil check note " + strings.Repeat("g", 180)
	pool := []memsrc.Entry{
		{
			ID:     "weak-garden-boundary",
			Text:   weakText,
			Facet:  "world",
			Status: "active",
			Rank:   500,
		},
	}

	// Without BeginTurn, RecallWithLedger uses getOrCreateSlot so legacy fixtures still deduplicate
	// and track Tier 1 bytes within the session.
	ledLegacy := newHubTurnRecallLedger(hubTurnLedgerMaxSessions)
	const sessLegacy = "sess-garden-no-beginturn-legacy"
	first := ledLegacy.RecallWithLedger(hubRecallRequest{
		Session:    sessLegacy,
		Tag:        "garden",
		Pool:       pool,
		MaxBytes:   hubRecallMaxBytes,
		SNREnabled: &on,
	})
	if len(first.Hits) != 1 || first.Tier1Bytes == 0 {
		t.Fatalf("RecallWithLedger first call = hits:%d tier1:%d, want 1 hit and >0 Tier 1 bytes", len(first.Hits), first.Tier1Bytes)
	}
	second := ledLegacy.RecallWithLedger(hubRecallRequest{
		Session:    sessLegacy,
		Tag:        "garden",
		Pool:       pool,
		MaxBytes:   hubRecallMaxBytes,
		SNREnabled: &on,
	})
	if len(second.Hits) != 0 || second.SkippedByLedger != 1 {
		t.Fatalf("RecallWithLedger second call = hits:%d skipped:%d, want deduplicated (0 hits, skipped=1)", len(second.Hits), second.SkippedByLedger)
	}
	if ledLegacy.SessionTier1Bytes(sessLegacy) != first.Tier1Bytes {
		t.Fatalf("SessionTier1Bytes = %d, want %d", ledLegacy.SessionTier1Bytes(sessLegacy), first.Tier1Bytes)
	}

	// By contrast, hubSelectRecallSNRInTurn mirrors Hub's strict post-restart no-active-turn fallback:
	// without BeginTurn it neither deduplicates across calls nor accumulates Tier 1 bytes.
	ledStrict := newHubTurnRecallLedger(hubTurnLedgerMaxSessions)
	const sessStrict = "sess-garden-no-beginturn-strict"
	cands := []hubRecallCandidate{hubCandidateFromEntry(pool[0], 0)}
	out1 := hubSelectRecallSNRInTurn(cands, "garden", "", "", ledStrict, sessStrict, hubRecallMaxBytes, normalizeHubMemoryLine)
	out2 := hubSelectRecallSNRInTurn(cands, "garden", "", "", ledStrict, sessStrict, hubRecallMaxBytes, normalizeHubMemoryLine)
	if len(out1) != 1 || len(out2) != 1 {
		t.Fatalf("hubSelectRecallSNRInTurn without BeginTurn = (%d, %d) hits, want (1, 1) without dedup", len(out1), len(out2))
	}
	if got := ledStrict.SessionTier1Bytes(sessStrict); got != 0 {
		t.Fatalf("hubSelectRecallSNRInTurn without BeginTurn accumulated Tier1Bytes = %d, want 0", got)
	}
}
