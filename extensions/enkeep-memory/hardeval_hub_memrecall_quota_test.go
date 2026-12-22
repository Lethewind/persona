package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestHubRecallDualLayerQuotasAndToolsCapParity(t *testing.T) {
	const budget = 3072

	t.Run("rule_and_fact_both_protected_from_starvation", func(t *testing.T) {
		var entries []hubRecallCandidate
		for i := 1; i <= 10; i++ {
			entries = append(entries, makeHubSNREntry(
				fmt.Sprintf("ledger:r-%02d", i),
				fmt.Sprintf("cobalt workflow rule %02d %s", i, strings.Repeat("r", 476)),
				"workflow", []string{"cobalt"}, 950-i, 100-i,
			))
		}
		for i := 1; i <= 4; i++ {
			entries = append(entries, makeHubSNREntry(
				fmt.Sprintf("fact-%02d", i),
				fmt.Sprintf("cobalt world fact %02d %s", i, strings.Repeat("f", 279)),
				"world", []string{"cobalt"}, 700-i, 50-i,
			))
		}
		got := selectHubSNRForTest(entries, "cobalt", "", "", budget)
		ruleCount, factCount := 0, 0
		for _, item := range got {
			switch item.layer {
			case hubRecallLayerRule:
				ruleCount++
			case hubRecallLayerFact:
				factCount++
			}
		}
		if factCount < hubDualLayerMinCount {
			t.Fatalf("LayerFact starved: factCount=%d (want >= %d), ruleCount=%d", factCount, hubDualLayerMinCount, ruleCount)
		}
		if ruleCount < hubDualLayerMinCount {
			t.Fatalf("LayerRule starved: ruleCount=%d (want >= %d)", ruleCount, hubDualLayerMinCount)
		}
	})

	t.Run("unused_layer_quota_backfills_100_percent", func(t *testing.T) {
		entries := []hubRecallCandidate{
			makeHubSNREntry("person:contact-01", "cobalt contact note "+strings.Repeat("f", 180), "people", []string{"cobalt"}, 700, 1),
		}
		for i := 1; i <= 6; i++ {
			entries = append(entries, makeHubSNREntry(
				fmt.Sprintf("ledger:r-%02d", i),
				fmt.Sprintf("cobalt rule %02d %s", i, strings.Repeat("r", 485)),
				"judgement", []string{"cobalt"}, 900-i, 10+i,
			))
		}
		got := selectHubSNRForTest(entries, "cobalt", "", "", budget)
		ruleCount, factCount, totalBytes := 0, 0, 0
		for _, item := range got {
			totalBytes += len(item.entry.text)
			if item.layer == hubRecallLayerRule {
				ruleCount++
			} else if item.layer == hubRecallLayerFact {
				factCount++
			}
		}
		if factCount != 1 || ruleCount != 5 || totalBytes != 2700 {
			t.Fatalf("backfill mismatch: fact=%d rule=%d bytes=%d, want 1, 5, 2700", factCount, ruleCount, totalBytes)
		}
	})

	t.Run("tools_soft_capped_at_50_percent_when_behavioral_rules_match", func(t *testing.T) {
		var entries []hubRecallCandidate
		for i := 1; i <= 5; i++ {
			entries = append(entries, makeHubSNREntry(
				fmt.Sprintf("tool-%02d", i),
				fmt.Sprintf("cobalt tool rule %02d %s", i, strings.Repeat("t", 480)),
				"tools", []string{"cobalt"}, 950-i, 20+i,
			))
		}
		for i := 1; i <= 5; i++ {
			entries = append(entries, makeHubSNREntry(
				fmt.Sprintf("wf-%02d", i),
				fmt.Sprintf("cobalt workflow %02d %s", i, strings.Repeat("w", 481)),
				"workflow", []string{"cobalt"}, 800-i, 10+i,
			))
		}
		got := selectHubSNRForTest(entries, "cobalt", "", "", budget)
		toolsBytes, behaviorBytes := 0, 0
		for _, item := range got {
			if item.entry.facet == "tools" {
				toolsBytes += len(item.entry.text)
			} else {
				behaviorBytes += len(item.entry.text)
			}
		}
		if toolsBytes > behaviorBytes {
			t.Fatalf("tools exceeded 50%% of LayerRule: tools=%d B, behavior=%d B", toolsBytes, behaviorBytes)
		}
		if toolsBytes != 1500 || behaviorBytes != 1500 {
			t.Fatalf("expected 50/50 split (1500/1500 B), got tools=%d behavior=%d", toolsBytes, behaviorBytes)
		}
	})

	t.Run("tools_backfills_100_percent_when_behavioral_candidates_exhausted", func(t *testing.T) {
		var entries []hubRecallCandidate
		for i := 1; i <= 5; i++ {
			entries = append(entries, makeHubSNREntry(
				fmt.Sprintf("tool-%02d", i),
				fmt.Sprintf("cobalt tool rule %02d %s", i, strings.Repeat("t", 480)),
				"tools", []string{"cobalt"}, 950-i, 20+i,
			))
		}
		entries = append(entries, makeHubSNREntry(
			"wf-only", "cobalt workflow single "+strings.Repeat("w", 377), "workflow", []string{"cobalt"}, 800, 1,
		))
		got := selectHubSNRForTest(entries, "cobalt", "", "", budget)
		toolsCount, wfCount := 0, 0
		for _, item := range got {
			if item.entry.facet == "tools" {
				toolsCount++
			} else {
				wfCount++
			}
		}
		if wfCount != 1 || toolsCount != 5 {
			t.Fatalf("tools backfill failed: wf=%d tools=%d, want 1 and 5", wfCount, toolsCount)
		}
	})

	t.Run("fact_higher_rank_still_protects_rule_and_tools_50_percent_with_dual_layer", func(t *testing.T) {
		var entries []hubRecallCandidate
		for i := 1; i <= 6; i++ {
			entries = append(entries, makeHubSNREntry(
				fmt.Sprintf("fact-%02d", i),
				fmt.Sprintf("cobalt world fact %02d %s", i, strings.Repeat("f", 429)),
				"world", []string{"cobalt"}, 960-i, 30+i,
			))
		}
		for i := 1; i <= 3; i++ {
			entries = append(entries, makeHubSNREntry(
				fmt.Sprintf("tool-%02d", i),
				fmt.Sprintf("cobalt tool note %02d %s", i, strings.Repeat("t", 380)),
				"tools", []string{"cobalt"}, 850-i, 20+i,
			))
			entries = append(entries, makeHubSNREntry(
				fmt.Sprintf("wf-%02d", i),
				fmt.Sprintf("cobalt workflow %02d %s", i, strings.Repeat("w", 381)),
				"workflow", []string{"cobalt"}, 800-i, 10+i,
			))
		}
		got := selectHubSNRForTest(entries, "cobalt", "", "", budget)
		ruleCount, factCount, toolsBytes, behaviorBytes := 0, 0, 0, 0
		for _, item := range got {
			switch item.layer {
			case hubRecallLayerFact:
				factCount++
			case hubRecallLayerRule:
				ruleCount++
				if item.entry.facet == "tools" {
					toolsBytes += len(item.entry.text)
				} else {
					behaviorBytes += len(item.entry.text)
				}
			}
		}
		if ruleCount < hubDualLayerMinCount || factCount < hubDualLayerMinCount {
			t.Fatalf("dual-layer starvation: rule=%d fact=%d, want >= %d each", ruleCount, factCount, hubDualLayerMinCount)
		}
		if toolsBytes > behaviorBytes {
			t.Fatalf("tools exceeded 50%% of LayerRule under dual-layer contention: tools=%d behavior=%d", toolsBytes, behaviorBytes)
		}
	})
}

func TestHubRecallModeSwitchCompatibilityParity(t *testing.T) {
	const budget = 3072
	entries := []hubRecallCandidate{
		makeHubSNREntry("portrait:overview", "summary mentioning deploy "+strings.Repeat("p", 900), "persona", []string{"profile-overview"}, 990, 1),
		makeHubSNREntry("qa-global-high", "deploy global checklist", "world", []string{"scope:global"}, 950, 2),
		makeHubSNREntry("qa-alpha-below", "deploy amber service", "workflow", []string{"scope:project:amber"}, 740, 3),
	}

	gotLegacy := hubSelectRecallWithMode(false, entries, "deploy", "amber", "", budget, nil)
	wantLegacy := []string{"portrait:overview", "qa-global-high", "qa-alpha-below"}
	if ids := selectedHubRawIDs(gotLegacy); !slices.Equal(ids, wantLegacy) {
		t.Fatalf("switch OFF (legacy) = %v, want %v", ids, wantLegacy)
	}

	gotSNR := hubSelectRecallWithMode(true, entries, "deploy", "amber", "", budget, nil)
	wantSNR := []string{"qa-alpha-below", "qa-global-high"}
	if ids := selectedHubRawIDs(gotSNR); !slices.Equal(ids, wantSNR) {
		t.Fatalf("switch ON (SNR) = %v, want %v", ids, wantSNR)
	}
}

func TestHubRecallIntraCallDedupParity(t *testing.T) {
	const budget = 3072

	t.Run("suppresses_same_normalized_text_same_layer_and_cross_layer", func(t *testing.T) {
		led := newHubTurnRecallLedger(hubTurnLedgerMaxSessions)
		const sess = "sess-intra-dedup"
		led.BeginTurn(sess, false, false, nil, nil)

		entries := []hubRecallCandidate{
			makeHubSNREntry("lr-rule-1", "Always verify cobalt backup checksums", "workflow", []string{"cobalt"}, 920, 1),
			makeHubSNREntry("w-backing-1", "  always   verify cobalt backup checksums ", "world", []string{"cobalt"}, 700, 2),
			makeHubSNREntry("w-distinct", "cobalt secondary copy remains available for recovery drills", "world", []string{"cobalt"}, 650, 3),
			makeHubSNREntry("t1-dup-a", "cobalt staging log retention is 14 days", "world", nil, 600, 4),
			makeHubSNREntry("t1-dup-b", "  COBALT staging log retention is 14 days ", "world", nil, 590, 5),
		}
		got := hubSelectRecallSNRInTurn(entries, "cobalt", "", "", led, sess, budget, nil)
		want := []string{"lr-rule-1", "w-distinct", "t1-dup-a"}
		if ids := selectedHubRawIDs(got); !slices.Equal(ids, want) {
			t.Fatalf("intra-call dedup = %v, want %v", ids, want)
		}
		wantBytes := len("cobalt staging log retention is 14 days")
		if gotBytes := led.SessionTier1Bytes(sess); gotBytes != wantBytes {
			t.Fatalf("tier1Bytes = %d, want %d (duplicate should not double-count)", gotBytes, wantBytes)
		}
	})

	t.Run("shadowing_last_behavioral_rule_unlocks_deferred_tools", func(t *testing.T) {
		entries := []hubRecallCandidate{
			makeHubSNREntry("fact-shadow", "cobalt shared check "+strings.Repeat("s", 180), "world", []string{"cobalt"}, 960, 1),
			makeHubSNREntry("wf-shadowed", "  COBALT shared check "+strings.Repeat("s", 180)+" ", "workflow", []string{"cobalt"}, 800, 2),
			makeHubSNREntry("tool-1", "cobalt tool primary "+strings.Repeat("t", 380), "tools", []string{"cobalt"}, 900, 3),
			makeHubSNREntry("tool-2", "cobalt tool secondary "+strings.Repeat("u", 378), "tools", []string{"cobalt"}, 890, 4),
			makeHubSNREntry("fact-low", "cobalt low fact "+strings.Repeat("f", 384), "world", []string{"cobalt"}, 700, 5),
		}
		got := selectHubSNRForTest(entries, "cobalt", "", "", 1000)
		ids := selectedHubRawIDs(got)
		if slices.Contains(ids, "wf-shadowed") {
			t.Fatalf("shadowed duplicate wf-shadowed must not be admitted: %v", ids)
		}
		if !slices.Contains(ids, "fact-shadow") || !slices.Contains(ids, "tool-1") {
			t.Fatalf("expected fact-shadow and unlocked tool-1, got %v", ids)
		}
	})
}

func TestHubRecallLedgerPrefixesWithPersonaFacetParity(t *testing.T) {
	const budget = 3072
	var entries []hubRecallCandidate
	for i := 1; i <= 4; i++ {
		entries = append(entries, makeHubSNREntry(
			fmt.Sprintf("lg-guard-%02d", i),
			fmt.Sprintf("cobalt guardrail %02d %s", i, strings.Repeat("g", 380)),
			"persona", []string{"cobalt"}, 935-i, 30+i,
		))
		entries = append(entries, makeHubSNREntry(
			fmt.Sprintf("tool-%02d", i),
			fmt.Sprintf("cobalt tool rule %02d %s", i, strings.Repeat("t", 380)),
			"tools", []string{"cobalt"}, 960-i, 20+i,
		))
	}
	for i := 1; i <= 3; i++ {
		entries = append(entries, makeHubSNREntry(
			fmt.Sprintf("w-fact-%02d", i),
			fmt.Sprintf("cobalt world fact %02d %s", i, strings.Repeat("f", 279)),
			"world", []string{"cobalt"}, 650-i, 10+i,
		))
	}
	got := selectHubSNRForTest(entries, "cobalt", "", "", budget)
	factCount, guardCount, toolsBytes, guardBytes := 0, 0, 0, 0
	for _, item := range got {
		rawID := item.entry.rawID
		switch {
		case strings.HasPrefix(rawID, "w-fact-"):
			factCount++
		case strings.HasPrefix(rawID, "lg-guard-"):
			if item.layer != hubRecallLayerRule {
				t.Fatalf("guardrail %q classified as %q, want %q", rawID, item.layer, hubRecallLayerRule)
			}
			guardCount++
			guardBytes += len(item.entry.text)
		case strings.HasPrefix(rawID, "tool-"):
			toolsBytes += len(item.entry.text)
		}
	}
	if factCount < hubDualLayerMinCount {
		t.Fatalf("real world facts starved by lg-* guardrails: factCount=%d (want >= %d)", factCount, hubDualLayerMinCount)
	}
	if guardCount == 0 || toolsBytes > guardBytes {
		t.Fatalf("tools 50%% cap failed against lg-* persona guardrails: guardCount=%d toolsBytes=%d guardBytes=%d", guardCount, toolsBytes, guardBytes)
	}
}

func TestHubRecallProvenanceTailExcludedFromScoringParity(t *testing.T) {
	const budget = 100
	origText := "cobalt deployment uses canary rollout"
	renderedText := origText + " (from workspace-zebra notes)"
	e := makeHubSNREntry("w-1", renderedText, "world", nil, 800, 1).withMatchText(origText)

	if got := hubSelectRecallWithMode(false, []hubRecallCandidate{e}, "workspace-zebra", "", "", budget, nil); len(got) != 0 {
		t.Fatalf("legacy mode matched provenance tail: %v", selectedHubRawIDs(got))
	}
	if got := selectHubSNRForTest([]hubRecallCandidate{e}, "workspace-zebra", "", "", budget); len(got) != 0 {
		t.Fatalf("SNR mode matched provenance tail: %v", selectedHubRawIDs(got))
	}

	if got := hubSelectRecallWithMode(false, []hubRecallCandidate{e}, "canary", "", "", budget, nil); len(got) != 1 || got[0].entry.text != renderedText {
		t.Fatalf("legacy mode did not preserve renderedText: %+v", got)
	}
	if got := selectHubSNRForTest([]hubRecallCandidate{e}, "canary", "", "", budget); len(got) != 1 || got[0].entry.text != renderedText {
		t.Fatalf("SNR mode did not preserve renderedText: %+v", got)
	}
	if got := hubSelectRecallWithMode(false, []hubRecallCandidate{e}, "canary", "", "", 50, nil); len(got) != 0 {
		t.Fatalf("legacy mode budgeted against origText instead of renderedText: %+v", got)
	}
	if got := selectHubSNRForTest([]hubRecallCandidate{e}, "canary", "", "", 50); len(got) != 0 {
		t.Fatalf("SNR mode budgeted against origText instead of renderedText: %+v", got)
	}
}

func TestHubRecallMatchTierAndDiscriminativeTermParity(t *testing.T) {
	if got := hubComputeMatchTier(0, 0, 0, 1, true); got != hubMatchTierNone {
		t.Fatalf("hubComputeMatchTier(0,0,0,1,true) = %d, want none", got)
	}
	if got := hubComputeMatchTier(0, 0, 0, 0, true); got != hubMatchTierStrong {
		t.Fatalf("hubComputeMatchTier(0,0,0,0,true) = %d, want strong", got)
	}

	cases := []struct {
		term string
		want bool
	}{
		{"this", false},
		{"that", false},
		{"with", false},
		{"should", false},
		{"about", false},
		{"(a)", false},
		{"a--", false},
		{"a-", false},
		{"可以", false},
		{"信息", false},
		{"星", false},
		{"星火", true},
		{"v2", true},
		{"s3", true},
		{"pg-18", true},
		{"cobalt", true},
	}
	for _, tc := range cases {
		if got := hubIsDiscriminativeTerm(tc.term); got != tc.want {
			t.Errorf("hubIsDiscriminativeTerm(%q) = %v, want %v", tc.term, got, tc.want)
		}
	}
}

func TestHubRecallMonotonicMiddleRegimeAndBoundaryParity(t *testing.T) {
	const budget = 3072

	t.Run("sparse_strong_1_to_3_enforces_tier1_snr_and_6_entry_1200B_cap", func(t *testing.T) {
		entries := []hubRecallCandidate{
			makeHubSNREntry("strong-1", "task checklist for release", "workflow", []string{"task"}, 800, 1),
			makeHubSNREntry("weak-low-stopword", "weekly task memo", "world", nil, 300, 2),
		}
		for i := 1; i <= 8; i++ {
			entries = append(entries, makeHubSNREntry(
				fmt.Sprintf("weak-high-%d", i),
				fmt.Sprintf("task note %d %s", i, strings.Repeat("n", 240)),
				"world", nil, 600-i, 10+i,
			))
		}
		got := selectHubSNRForTest(entries, "task", "", "", budget)
		ids := selectedHubRawIDs(got)
		if slices.Contains(ids, "weak-low-stopword") {
			t.Fatalf("sparse-strong regime admitted low-rank stopword Tier 1: %v", ids)
		}
		tier1Count, tier1Bytes := 0, 0
		for _, item := range got {
			if item.matchTier == hubMatchTierBody {
				tier1Count++
				tier1Bytes += len(item.entry.text)
			}
		}
		if tier1Count > hubTier1ZeroStrongMaxCount || tier1Bytes > hubTier1ZeroStrongMaxBytes {
			t.Fatalf("sparse-strong Tier 1 exceeded default cap: count=%d bytes=%d", tier1Count, tier1Bytes)
		}
		if tier1Count != 4 {
			t.Fatalf("sparse-strong Tier 1 count = %d, want 4", tier1Count)
		}
	})

	t.Run("phase2_overbudget_last_behavior_unlocks_deferred_tools_before_lower_fact", func(t *testing.T) {
		entries := []hubRecallCandidate{
			makeHubSNREntry("wf-1", "cobalt wf1 "+strings.Repeat("a", 189), "workflow", []string{"cobalt"}, 950, 1),
			makeHubSNREntry("tool-1", "cobalt t1 "+strings.Repeat("b", 190), "tools", []string{"cobalt"}, 940, 2),
			makeHubSNREntry("tool-2", "cobalt t2 "+strings.Repeat("c", 190), "tools", []string{"cobalt"}, 930, 3),
			makeHubSNREntry("wf-big", "cobalt wfb "+strings.Repeat("d", 489), "workflow", []string{"cobalt"}, 920, 4),
			makeHubSNREntry("fact-1", "cobalt fa "+strings.Repeat("e", 90), "world", []string{"cobalt"}, 800, 5),
			makeHubSNREntry("fact-2", "cobalt fb "+strings.Repeat("f", 90), "world", []string{"cobalt"}, 790, 6),
			makeHubSNREntry("fact-3", "cobalt fc "+strings.Repeat("g", 290), "world", []string{"cobalt"}, 700, 7),
		}
		got := selectHubSNRForTest(entries, "cobalt", "", "", 950)
		ids := selectedHubRawIDs(got)
		if !slices.Contains(ids, "tool-2") || slices.Contains(ids, "fact-3") {
			t.Fatalf("expected deferred tool-2 to unlock ahead of lower-rank fact-3, got %v", ids)
		}
	})

	t.Run("phase1_giant_entry_leaves_room_for_opposing_layer_reserve", func(t *testing.T) {
		entries := []hubRecallCandidate{
			makeHubSNREntry("rule-giant", "cobalt giant "+strings.Repeat("r", 2187), "workflow", []string{"cobalt"}, 950, 1),
			makeHubSNREntry("rule-small", "cobalt small "+strings.Repeat("s", 387), "workflow", []string{"cobalt"}, 900, 2),
			makeHubSNREntry("fact-med", "cobalt fact "+strings.Repeat("f", 938), "world", []string{"cobalt"}, 800, 3),
		}
		got := selectHubSNRForTest(entries, "cobalt", "", "", budget)
		ids := selectedHubRawIDs(got)
		if !slices.Contains(ids, "fact-med") || !slices.Contains(ids, "rule-small") {
			t.Fatalf("giant rule starved opposing fact reserve: got %v", ids)
		}
	})

	t.Run("boundary_inputs_and_summary_gate_with_unqualified_tier1", func(t *testing.T) {
		entry := makeHubSNREntry("w-1", "cobalt note", "world", []string{"cobalt"}, 700, 1)
		if got := selectHubSNRForTest(nil, "cobalt", "", "", budget); len(got) != 0 {
			t.Fatalf("empty entries = %v, want nil", got)
		}
		if got := selectHubSNRForTest([]hubRecallCandidate{entry}, "cobalt", "", "", 0); len(got) != 0 {
			t.Fatalf("zero budget = %v, want nil", got)
		}
		if got := selectHubSNRForTest([]hubRecallCandidate{entry}, "cobalt", "", "", -10); len(got) != 0 {
			t.Fatalf("negative budget = %v, want nil", got)
		}
		huge := makeHubSNREntry("w-huge", "cobalt "+strings.Repeat("x", budget), "world", []string{"cobalt"}, 900, 1)
		if got := selectHubSNRForTest([]hubRecallCandidate{huge}, "cobalt", "", "", budget); len(got) != 0 {
			t.Fatalf("entry > maxBytes = %v, want nil", got)
		}
		projSummary := makeHubSNREntry("portrait:amber", "amber overview", "persona", []string{"scope:project:amber"}, 990, 1)
		projRule := makeHubSNREntry("lr-amber", "amber deploy rule", "workflow", []string{"scope:project:amber"}, 800, 2)
		if got := selectHubSNRForTest([]hubRecallCandidate{projSummary, projRule}, "", "amber", "", budget); !slices.Equal(selectedHubRawIDs(got), []string{"lr-amber"}) {
			t.Fatalf("project-only query leaked summary: %v", selectedHubRawIDs(got))
		}
		summaryBig := makeHubSNREntry("portrait:profile", "profile summary "+strings.Repeat("p", 1200), "persona", []string{"profile"}, 990, 1)
		weakFailSNR := makeHubSNREntry("w-weak", "generic profile mention", "world", nil, 200, 2)
		if got := selectHubSNRForTest([]hubRecallCandidate{summaryBig, weakFailSNR}, "profile", "", "", budget); !slices.Equal(selectedHubRawIDs(got), []string{"portrait:profile"}) {
			t.Fatalf("lone summary blocked by unqualified Tier 1: %v", selectedHubRawIDs(got))
		}
		weakPassSNR := makeHubSNREntry("w-strong-t1", "profile checklist note", "world", nil, 500, 3)
		if got := selectHubSNRForTest([]hubRecallCandidate{summaryBig, weakPassSNR}, "profile", "", "", budget); !slices.Equal(selectedHubRawIDs(got), []string{"w-strong-t1"}) {
			t.Fatalf(">25%% summary not capped when qualified Tier 1 exists: %v", selectedHubRawIDs(got))
		}
	})
}
