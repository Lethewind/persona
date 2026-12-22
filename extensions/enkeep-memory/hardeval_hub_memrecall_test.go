package main

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
)

// All fixtures in this file are synthetic, neutral English examples. The cases
// mirror the public Hub selector's behavior so later edits can be compared against
// the same boundary vectors.

func makeHubSNREntry(rawID, text, facet string, tags []string, rank, order int) hubRecallCandidate {
	return hubRecallCandidate{
		id:    hubMemoryExtensionIDPrefix + rawID,
		rawID: rawID,
		text:  text,
		facet: facet,
		tags:  tags,
		rank:  rank,
		order: order,
	}
}

func selectedHubRawIDs(items []hubSelectedRecallEntry) []string {
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = item.entry.rawID
	}
	return out
}

func selectHubSNRForTest(entries []hubRecallCandidate, query, projectSlug, projectName string, maxBytes int) []hubSelectedRecallEntry {
	return hubSelectRecallWithMode(true, entries, query, projectSlug, projectName, maxBytes, nil)
}

func TestHubRecallSNRSwitchAndParityConstants(t *testing.T) {
	if hubRecallSNREnabled(nil) {
		t.Fatal("nil getenv must default to false")
	}
	cases := []struct {
		raw  string
		want bool
	}{
		{"", false},
		{"0", false},
		{"false", false},
		{"off", false},
		{"no", false},
		{"unexpected", false},
		{"1", true},
		{"true", true},
		{"TRUE", true},
		{"  on  ", true},
		{"Yes", true},
	}
	for _, tc := range cases {
		got := hubRecallSNREnabled(func(key string) string {
			if key != hubEnvRecallSNR {
				return ""
			}
			return tc.raw
		})
		if got != tc.want {
			t.Errorf("hubRecallSNREnabled(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}

	if hubSummaryMaxCount != 1 || hubSummaryBudgetPercent != 25 ||
		hubDualLayerMinCount != 2 || hubDualLayerMinBudgetPercent != 30 ||
		hubTier1StrongEnoughCount != 4 || hubTier1StrongEnoughBytes != 900 ||
		hubTier1AfterStrongMaxCount != 2 || hubTier1AfterStrongMaxBytes != 400 ||
		hubTier1ZeroStrongMaxCount != 6 || hubTier1ZeroStrongMaxBytes != 1200 ||
		hubTier1MinRank != 450 || hubTurnTier1MaxBytes != 1500 {
		t.Fatal("recall selector constants drifted from the mirrored behavior")
	}
}

func TestHubRecallClassifyLayer(t *testing.T) {
	cases := []struct {
		id, facet, want string
	}{
		{"portrait:overview", "persona", hubRecallLayerSummary},
		{"memory-extension:portrait:boundaries", "interaction", hubRecallLayerSummary},
		{"profile:main", "world", hubRecallLayerSummary},
		{"ledger:rule-1", "interaction", hubRecallLayerRule},
		{"memory-extension:ov:item-1", "", hubRecallLayerRule},
		{"lr-1234abcd", "persona", hubRecallLayerRule},
		{"memory-extension:lr-5678ef01", "workflow", hubRecallLayerRule},
		{"lg-9999aaaa", "persona", hubRecallLayerRule},
		{"memory-extension:lg-8888bbbb", "", hubRecallLayerRule},
		{"lp-7777cccc", "persona", hubRecallLayerRule},
		{"w-1", "workflow", hubRecallLayerRule},
		{"j-1", "judgement", hubRecallLayerRule},
		{"i-1", "interaction", hubRecallLayerRule},
		{"t-1", "tools", hubRecallLayerRule},
		{"e-1", "world", hubRecallLayerFact},
		{"p-1", "people", hubRecallLayerFact},
		{"person:contact-01", "interaction", hubRecallLayerFact},
		{"misc-1", "", hubRecallLayerFact},
	}
	for _, tc := range cases {
		if got := hubClassifyRecallLayer(tc.id, tc.facet); got != tc.want {
			t.Errorf("hubClassifyRecallLayer(%q, %q) = %q, want %q", tc.id, tc.facet, got, tc.want)
		}
	}
}

func TestHubRecallSummaryGateParity(t *testing.T) {
	const budget = 3072

	t.Run("blocks_body_only_substring_match", func(t *testing.T) {
		entries := []hubRecallCandidate{
			makeHubSNREntry("portrait:overview", "overview mentioning cobalt rollout "+strings.Repeat("x", 1200), "persona", []string{"user-profile", "boundaries"}, 990, 1),
			makeHubSNREntry("profile:summary", "profile mentioning cobalt notes "+strings.Repeat("y", 900), "persona", []string{"profile-card"}, 980, 2),
			makeHubSNREntry("w-cobalt", "cobalt rollout requires canary check", "world", []string{"cobalt"}, 250, 3),
		}
		got := selectHubSNRForTest(entries, "cobalt", "", "", budget)
		if ids := selectedHubRawIDs(got); !slices.Equal(ids, []string{"w-cobalt"}) {
			t.Fatalf("Summary Gate failed to block body-only portrait/profile: got %v, want [w-cobalt]", ids)
		}
	})

	t.Run("explicit_subject_capped_at_one_block_and_25_percent_with_other_layers", func(t *testing.T) {
		entries := []hubRecallCandidate{
			makeHubSNREntry("portrait:large", "portrait summary "+strings.Repeat("a", 1200), "persona", []string{"portrait"}, 990, 1),
			makeHubSNREntry("portrait:compact-1", "portrait compact primary "+strings.Repeat("b", 400), "persona", []string{"portrait"}, 950, 2),
			makeHubSNREntry("profile:compact-2", "portrait compact secondary "+strings.Repeat("c", 300), "persona", []string{"portrait"}, 900, 3),
			makeHubSNREntry("r-1", "rule noting portrait privacy boundaries", "interaction", []string{"portrait"}, 800, 4),
		}
		got := selectHubSNRForTest(entries, "portrait", "", "", budget)
		if ids := selectedHubRawIDs(got); !slices.Equal(ids, []string{"portrait:compact-1", "r-1"}) {
			t.Fatalf("got %v, want [portrait:compact-1 r-1]", ids)
		}
		if got[0].layer != hubRecallLayerSummary || len(got[0].entry.text) > budget/4 {
			t.Fatalf("admitted summary violates layer or 25%% cap: layer=%q len=%d", got[0].layer, len(got[0].entry.text))
		}
	})

	t.Run("lone_summary_match_allowed_above_25_percent_up_to_max_bytes", func(t *testing.T) {
		entries := []hubRecallCandidate{
			makeHubSNREntry("portrait:full", "portrait overview "+strings.Repeat("p", 1400), "persona", []string{"portrait"}, 990, 1),
			makeHubSNREntry("profile:second", "portrait extra "+strings.Repeat("q", 500), "persona", []string{"portrait"}, 950, 2),
		}
		got := selectHubSNRForTest(entries, "portrait", "", "", budget)
		if ids := selectedHubRawIDs(got); !slices.Equal(ids, []string{"portrait:full"}) {
			t.Fatalf("lone summary match got %v, want [portrait:full]", ids)
		}
	})
}

func TestHubRecallMatchTierParity(t *testing.T) {
	const budget = 3072

	t.Run("single_term_tier3_beats_tier2_beats_tier1_regardless_of_rank", func(t *testing.T) {
		entries := []hubRecallCandidate{
			makeHubSNREntry("body-high", "general notes about cobalt pipeline", "interaction", []string{"general"}, 980, 1),
			makeHubSNREntry("subj-sub", "pipeline checklist", "world", []string{"cobalt-core"}, 950, 2),
			makeHubSNREntry("subj-exact", "exact subject rule for cobalt", "world", []string{"cobalt"}, 250, 3),
		}
		got := selectHubSNRForTest(entries, "cobalt", "", "", budget)
		want := []string{"subj-exact", "subj-sub", "body-high"}
		if ids := selectedHubRawIDs(got); !slices.Equal(ids, want) {
			t.Fatalf("order = %v, want %v", ids, want)
		}
		if got[0].matchTier != hubMatchTierStrong || got[1].matchTier != hubMatchTierMedium || got[2].matchTier != hubMatchTierBody {
			t.Fatalf("tiers = [%d %d %d], want [3 2 1]", got[0].matchTier, got[1].matchTier, got[2].matchTier)
		}
	})

	t.Run("project_match_and_multi_term_full_match_lexicographic_order", func(t *testing.T) {
		entries := []hubRecallCandidate{
			makeHubSNREntry("full-body", "release rollback runbook", "workflow", nil, 200, 1),
			makeHubSNREntry("proj-tier3", "release gate for amber", "workflow", []string{"release", "scope:project:amber"}, 300, 2),
			makeHubSNREntry("global-tier3", "release global rule", "workflow", []string{"release"}, 950, 3),
			makeHubSNREntry("body-tier1", "rollback log snippet", "world", nil, 990, 4),
		}
		got := selectHubSNRForTest(entries, "release rollback", "amber", "", budget)
		want := []string{"full-body", "proj-tier3", "global-tier3", "body-tier1"}
		if ids := selectedHubRawIDs(got); !slices.Equal(ids, want) {
			t.Fatalf("lexicographic order = %v, want %v", ids, want)
		}
	})
}

func TestHubRecallTier1CutoffAndTurnStopLossParity(t *testing.T) {
	const budget = 3072

	t.Run("after_4_strong_entries_tier1_capped_at_2_entries_and_400B", func(t *testing.T) {
		var entries []hubRecallCandidate
		for i := 1; i <= 4; i++ {
			entries = append(entries, makeHubSNREntry(
				fmt.Sprintf("strong-%d", i),
				fmt.Sprintf("strong rule %d for cobalt", i),
				"workflow", []string{"cobalt"}, 800-i, i,
			))
		}
		for i := 1; i <= 5; i++ {
			entries = append(entries, makeHubSNREntry(
				fmt.Sprintf("weak-%d", i),
				fmt.Sprintf("cobalt weak body %d %s", i, strings.Repeat("w", 130)),
				"world", nil, 700-i, 10+i,
			))
		}
		got := selectHubSNRForTest(entries, "cobalt", "", "", budget)
		tier1Count, tier1Bytes := 0, 0
		for _, item := range got {
			if item.matchTier == hubMatchTierBody {
				tier1Count++
				tier1Bytes += len(item.entry.text)
			}
		}
		if tier1Count != 2 || tier1Bytes > hubTier1AfterStrongMaxBytes {
			t.Fatalf("after 4 strong entries: tier1Count=%d tier1Bytes=%d, want 2 and <= %d", tier1Count, tier1Bytes, hubTier1AfterStrongMaxBytes)
		}
	})

	t.Run("after_900B_strong_entries_tier1_capped_at_400B", func(t *testing.T) {
		entries := []hubRecallCandidate{
			makeHubSNREntry("strong-big-1", "cobalt spec "+strings.Repeat("s", 500), "workflow", []string{"cobalt"}, 850, 1),
			makeHubSNREntry("strong-big-2", "cobalt spec "+strings.Repeat("t", 450), "workflow", []string{"cobalt"}, 840, 2),
			makeHubSNREntry("weak-260a", "cobalt note a "+strings.Repeat("a", 246), "world", nil, 700, 3),
			makeHubSNREntry("weak-260b", "cobalt note b "+strings.Repeat("b", 246), "world", nil, 690, 4),
			makeHubSNREntry("weak-120", "cobalt note c "+strings.Repeat("c", 106), "world", nil, 680, 5),
		}
		got := selectHubSNRForTest(entries, "cobalt", "", "", budget)
		tier1Count, tier1Bytes := 0, 0
		for _, item := range got {
			if item.matchTier == hubMatchTierBody {
				tier1Count++
				tier1Bytes += len(item.entry.text)
			}
		}
		if tier1Count != 2 || tier1Bytes != 380 {
			t.Fatalf("after >=900B strong: tier1Count=%d tier1Bytes=%d, want 2 and 380", tier1Count, tier1Bytes)
		}
	})

	t.Run("zero_strong_requires_snr_gate_and_caps_at_6_entries_1200B", func(t *testing.T) {
		entries := []hubRecallCandidate{
			makeHubSNREntry("low-stopword", "weekly task memo", "world", nil, 300, 1),
			makeHubSNREntry("high-rank", "important task checkpoint", "world", nil, 450, 2),
		}
		got := selectHubSNRForTest(entries, "task", "", "", budget)
		if ids := selectedHubRawIDs(got); !slices.Equal(ids, []string{"high-rank"}) {
			t.Fatalf("zero-strong stopword SNR gate got %v, want [high-rank]", ids)
		}

		techEntries := []hubRecallCandidate{
			makeHubSNREntry("tech-whole", "cluster runs pg-18 with wal archiving", "world", nil, 250, 1),
			makeHubSNREntry("tech-sub", "cluster runs pg-180 legacy node", "world", nil, 250, 2),
		}
		gotTech := selectHubSNRForTest(techEntries, "pg-18", "", "", budget)
		if ids := selectedHubRawIDs(gotTech); !slices.Equal(ids, []string{"tech-whole"}) {
			t.Fatalf("zero-strong tech identifier got %v, want [tech-whole]", ids)
		}

		var shortEntries []hubRecallCandidate
		for i := 1; i <= 10; i++ {
			shortEntries = append(shortEntries, makeHubSNREntry(
				fmt.Sprintf("short-%d", i), fmt.Sprintf("cobalt short note %d", i), "world", nil, 600-i, i,
			))
		}
		gotShort := selectHubSNRForTest(shortEntries, "cobalt", "", "", budget)
		if len(gotShort) != hubTier1ZeroStrongMaxCount {
			t.Fatalf("zero-strong short count = %d, want %d", len(gotShort), hubTier1ZeroStrongMaxCount)
		}

		var medEntries []hubRecallCandidate
		for i := 1; i <= 6; i++ {
			medEntries = append(medEntries, makeHubSNREntry(
				fmt.Sprintf("med-%d", i),
				fmt.Sprintf("cobalt body %d %s", i, strings.Repeat("m", 336)),
				"world", nil, 600-i, i,
			))
		}
		gotMed := selectHubSNRForTest(medEntries, "cobalt", "", "", budget)
		totalBytes := 0
		for _, item := range gotMed {
			totalBytes += len(item.entry.text)
		}
		if len(gotMed) != 3 || totalBytes > hubTier1ZeroStrongMaxBytes {
			t.Fatalf("zero-strong medium cap = %d entries / %d B, want 3 entries / <= %d B", len(gotMed), totalBytes, hubTier1ZeroStrongMaxBytes)
		}
	})

	t.Run("turn_ledger_1500B_stoploss_and_tier23_exempt", func(t *testing.T) {
		led := newHubTurnRecallLedger(hubTurnLedgerMaxSessions)
		const sess = "sess-tier1-stoploss"
		led.BeginTurn(sess, false, false, nil, nil)

		var pool []hubRecallCandidate
		for i := 1; i <= 12; i++ {
			pool = append(pool, makeHubSNREntry(
				fmt.Sprintf("t1-%02d", i),
				fmt.Sprintf("cobalt weak item %02d %s", i, strings.Repeat("x", 230)),
				"world", nil, 600-i, i,
			))
		}
		r1 := hubSelectRecallSNRInTurn(pool, "cobalt", "", "", led, sess, budget, nil)
		if len(r1) != 4 || led.SessionTier1Bytes(sess) != 1000 {
			t.Fatalf("call 1: len=%d tier1Bytes=%d, want 4 and 1000", len(r1), led.SessionTier1Bytes(sess))
		}
		r2 := hubSelectRecallSNRInTurn(pool, "cobalt", "", "", led, sess, budget, nil)
		if len(r2) != 2 || led.SessionTier1Bytes(sess) != 1500 {
			t.Fatalf("call 2: len=%d tier1Bytes=%d, want 2 and 1500", len(r2), led.SessionTier1Bytes(sess))
		}
		poolWithStrong := append(slices.Clone(pool),
			makeHubSNREntry("strong-t3", "cobalt exact subject rule", "workflow", []string{"cobalt"}, 700, 99),
			makeHubSNREntry("strong-t2", "cobalt partial subject rule", "judgement", []string{"cobalt-ops"}, 650, 98),
		)
		r3 := hubSelectRecallSNRInTurn(poolWithStrong, "cobalt", "", "", led, sess, budget, nil)
		if ids := selectedHubRawIDs(r3); !slices.Equal(ids, []string{"strong-t3", "strong-t2"}) {
			t.Fatalf("call 3 after Tier 1 stop-loss: got %v, want [strong-t3 strong-t2]", ids)
		}
		if led.SessionTier1Bytes(sess) != 1500 {
			t.Fatalf("tier1Bytes changed on strong-only call: %d", led.SessionTier1Bytes(sess))
		}
		led.BeginTurn(sess, false, false, nil, nil)
		if led.SessionTier1Bytes(sess) != 0 {
			t.Fatalf("BeginTurn did not reset tier1Bytes: %d", led.SessionTier1Bytes(sess))
		}
		rNext := hubSelectRecallSNRInTurn(pool, "cobalt", "", "", led, sess, budget, nil)
		if len(rNext) != 4 {
			t.Fatalf("new turn call len=%d, want 4", len(rNext))
		}
	})

	t.Run("concurrent_calls_zero_duplicates_and_respect_turn_tier1_cap", func(t *testing.T) {
		led := newHubTurnRecallLedger(hubTurnLedgerMaxSessions)
		const sess = "sess-tier1-concurrent"
		led.BeginTurn(sess, false, false, nil, nil)

		var pool []hubRecallCandidate
		for i := 1; i <= 20; i++ {
			pool = append(pool, makeHubSNREntry(
				fmt.Sprintf("conc-t1-%02d", i),
				fmt.Sprintf("cobalt concurrent item %02d %s", i, strings.Repeat("z", 224)),
				"world", nil, 700-i, i,
			))
		}

		const workers = 8
		results := make([][]hubSelectedRecallEntry, workers)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for w := range workers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				results[idx] = hubSelectRecallSNRInTurn(pool, "cobalt", "", "", led, sess, budget, nil)
			}(w)
		}
		close(start)
		wg.Wait()

		seen := map[string]bool{}
		totalBytes := 0
		for _, result := range results {
			for _, item := range result {
				if seen[item.entry.id] {
					t.Fatalf("duplicate entry %q across concurrent selector calls", item.entry.id)
				}
				seen[item.entry.id] = true
				totalBytes += len(item.entry.text)
			}
		}
		if totalBytes > hubTurnTier1MaxBytes {
			t.Fatalf("concurrent Tier 1 total = %d B > %d B", totalBytes, hubTurnTier1MaxBytes)
		}
		if led.SessionTier1Bytes(sess) != totalBytes {
			t.Fatalf("ledger tier1Bytes = %d, want %d", led.SessionTier1Bytes(sess), totalBytes)
		}
	})
}
