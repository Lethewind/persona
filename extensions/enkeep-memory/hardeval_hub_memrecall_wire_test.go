package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
)

// legacyHubRecallPreChange is the previous offline implementation, retained only
// as a differential oracle for the opt-out path. It must stay byte-for-byte equal
// to the behavior selected when the feature switch is off.
func legacyHubRecallPreChange(pool []memsrc.Entry, tags []string, visible func(memsrc.Entry) bool, maxBytes int) (string, []memsrc.Entry) {
	if len(tags) == 0 || maxBytes <= 0 {
		return "", nil
	}
	type scored struct {
		e            memsrc.Entry
		fullMatch    bool
		matchedTerms int
		score        int
		order        int
	}
	matched := map[string]bool{}
	var lines []string
	var hits []memsrc.Entry
	for _, rawTag := range tags {
		terms := hubRecallTerms(rawTag)
		if len(terms) == 0 {
			continue
		}
		var cands []scored
		for i, e := range pool {
			if visible != nil && !visible(e) {
				continue
			}
			m, subj, exact := hubRecallScore(e, terms)
			if m == 0 {
				continue
			}
			cands = append(cands, scored{e: e, fullMatch: m == len(terms), matchedTerms: m,
				score: exact*40 + subj*15 + m*10 + e.Rank, order: len(pool) - 1 - i})
		}
		slices.SortStableFunc(cands, func(x, y scored) int {
			if x.fullMatch != y.fullMatch {
				if x.fullMatch {
					return -1
				}
				return 1
			}
			if c := cmp.Compare(y.matchedTerms, x.matchedTerms); c != 0 {
				return c
			}
			if c := cmp.Compare(y.score, x.score); c != 0 {
				return c
			}
			if c := cmp.Compare(y.e.Rank, x.e.Rank); c != 0 {
				return c
			}
			return cmp.Compare(y.order, x.order)
		})
		left := maxBytes
		for _, c := range cands {
			text := strings.TrimSpace(c.e.Text)
			if len(text) > left {
				continue
			}
			left -= len(text)
			if !matched[c.e.ID] {
				matched[c.e.ID] = true
				lines = append(lines, fmt.Sprintf("- [%s] %s", c.e.ID, text))
				hits = append(hits, c.e)
			}
			if left == 0 {
				break
			}
		}
	}
	if len(lines) == 0 {
		return "", nil
	}
	return strings.Join(lines, "\n") + "\n", hits
}

func TestHubRecallOptOutMatchesPreChangeBytes(t *testing.T) {
	t.Setenv(hubEnvRecallSNR, "false")
	pool := []memsrc.Entry{
		{ID: "portrait:overview", Text: "cobalt overview with broad profile notes " + strings.Repeat("p", 80), Facet: "persona", Rank: 990, Subjects: []string{"profile-overview"}},
		{ID: "rule-exact", Text: "cobalt release rule for canary deployment", Facet: "workflow", Rank: 880, Subjects: []string{"cobalt"}},
		{ID: "fact-subject", Text: "objective note about the cobalt service", Facet: "world", Rank: 760, Subjects: []string{"cobalt-core"}},
		{ID: "body-high", Text: "cobalt appears in this long body note " + strings.Repeat("b", 180), Facet: "world", Rank: 970},
		{ID: "release-checklist", Text: "release checklist for cobalt and amber rollouts", Facet: "workflow", Rank: 700, Subjects: []string{"release"}},
		{ID: "sensitive-hidden", Text: "cobalt private category entry", Facet: "people", Rank: 995, Categories: []string{"relationships"}},
		{ID: "space-hidden", Text: "cobalt restricted origin entry", Facet: "world", Rank: 996, OriginSpace: "private-space"},
		{ID: "short-extra", Text: "cobalt", Facet: "world", Rank: 600},
	}
	cases := [][]string{
		{"cobalt"},
		{"release cobalt"},
		{"missing-term"},
		{"", "cobalt", "release"},
	}
	visibilities := []struct {
		name string
		fn   func(memsrc.Entry) bool
	}{
		{"nil", nil},
		{"visible", hubVisible},
	}
	for _, tags := range cases {
		for _, maxBytes := range []int{80, 220, 512, 3072} {
			for _, visibility := range visibilities {
				wantText, wantHits := legacyHubRecallPreChange(pool, tags, visibility.fn, maxBytes)
				gotText, gotHits := hubRecall(pool, tags, visibility.fn, maxBytes)
				if gotText != wantText {
					t.Fatalf("tags=%v budget=%d visibility=%s: output bytes differ\n--- got ---\n%q\n--- want ---\n%q",
						tags, maxBytes, visibility.name, gotText, wantText)
				}
				if len(gotHits) != len(wantHits) {
					t.Fatalf("tags=%v budget=%d: hit count %d != %d", tags, maxBytes, len(gotHits), len(wantHits))
				}
				for i := range wantHits {
					if gotHits[i].ID != wantHits[i].ID {
						t.Fatalf("tags=%v budget=%d: hit %d = %s, want %s", tags, maxBytes, i, gotHits[i].ID, wantHits[i].ID)
					}
				}
			}
		}
	}
}

func TestHubRecallSNRWireBlocksPortraitAndKeepsDedup(t *testing.T) {
	pool := []memsrc.Entry{
		{ID: "portrait:overview", Text: "cobalt broad overview " + strings.Repeat("p", 300), Facet: "persona", Rank: 990, Subjects: []string{"profile-overview"}},
		{ID: "w-exact", Text: "cobalt canary rule", Facet: "workflow", Rank: 700, Subjects: []string{"cobalt"}},
		{ID: "w-body", Text: "cobalt body note " + strings.Repeat("b", 80), Facet: "world", Rank: 600},
	}
	on := true
	led := newHubTurnRecallLedger(hubTurnLedgerMaxSessions)
	const session = "sess-snr-wire"
	led.BeginTurn(session, false, false, nil, nil)
	req := hubRecallRequest{
		Session:    session,
		Tag:        "cobalt",
		Pool:       pool,
		MaxBytes:   3072,
		SNREnabled: &on,
	}
	first := led.RecallWithLedger(req)
	if len(first.Hits) == 0 {
		t.Fatal("SNR wire returned no hits")
	}
	for _, hit := range first.Hits {
		if strings.HasPrefix(hit.ID, "portrait:") {
			t.Fatalf("body-only portrait leaked through SNR wire: %s", hit.ID)
		}
	}
	second := led.RecallWithLedger(req)
	if len(second.Hits) != 0 {
		t.Fatalf("second call repeated IDs in the same turn: %v", entryIDs(second.Hits))
	}
}

func TestHubRecallWithLedgerSNRWireTier1StopLoss(t *testing.T) {
	on := true
	led := newHubTurnRecallLedger(hubTurnLedgerMaxSessions)
	const session = "sess-snr-ledger-stoploss"
	led.BeginTurn(session, false, false, nil, nil)
	var pool []memsrc.Entry
	for i := 1; i <= 12; i++ {
		pool = append(pool, memsrc.Entry{
			ID:     fmt.Sprintf("weak-%02d", i),
			Text:   fmt.Sprintf("cobalt weak item %02d %s", i, strings.Repeat("x", 230)),
			Facet:  "world",
			Status: "active",
			Rank:   600 - i,
		})
	}
	req := hubRecallRequest{Session: session, Tag: "cobalt", Pool: pool, SNREnabled: &on}
	first := led.RecallWithLedger(req)
	if len(first.Hits) != 4 {
		t.Fatalf("first SNR call hits = %d, want 4", len(first.Hits))
	}
	firstBytes := recallHitsBytes(first.Hits)
	if got := led.SessionTier1Bytes(session); got != firstBytes {
		t.Fatalf("after first call tier1Bytes=%d, want %d", got, firstBytes)
	}
	second := led.RecallWithLedger(req)
	if len(second.Hits) != 2 {
		t.Fatalf("second SNR call hits = %d, want 2", len(second.Hits))
	}
	totalBytes := firstBytes + recallHitsBytes(second.Hits)
	if totalBytes > hubTurnTier1MaxBytes {
		t.Fatalf("turn Tier 1 bytes = %d > %d", totalBytes, hubTurnTier1MaxBytes)
	}
	if got := led.SessionTier1Bytes(session); got != totalBytes {
		t.Fatalf("ledger tier1Bytes=%d, want %d", got, totalBytes)
	}

	strong := memsrc.Entry{ID: "strong-rule", Text: "cobalt exact subject rule", Facet: "workflow", Status: "active", Rank: 700, Subjects: []string{"cobalt"}}
	req.Pool = append(req.Pool, strong)
	third := led.RecallWithLedger(req)
	if ids := entryIDs(third.Hits); !slices.Equal(ids, []string{"strong-rule"}) {
		t.Fatalf("third call after stop-loss = %v, want [strong-rule]", ids)
	}
	if got := led.SessionTier1Bytes(session); got != totalBytes {
		t.Fatalf("strong-only call changed tier1Bytes from %d to %d", totalBytes, got)
	}
}

func TestHubRecallSNRWithTraceMatchesRecall(t *testing.T) {
	t.Setenv(hubEnvRecallSNR, "true")
	pool := []memsrc.Entry{
		{ID: "portrait:overview", Text: "cobalt broad profile overview " + strings.Repeat("p", 120), Facet: "persona", Rank: 990, Subjects: []string{"profile-overview"}},
		{ID: "rule-exact", Text: "cobalt delivery rule", Facet: "workflow", Rank: 800, Subjects: []string{"cobalt"}},
		{ID: "fact-body", Text: "cobalt additional note", Facet: "world", Rank: 650},
	}
	tags := []string{"cobalt"}
	wantText, wantHits := hubRecall(pool, tags, nil, 3072)
	gotText, gotHits, traces := hubRecallWithTrace(pool, tags, nil, nil, 3072)
	if gotText != wantText {
		t.Fatalf("SNR trace output differs from hubRecall:\ngot %q\nwant %q", gotText, wantText)
	}
	if !slices.Equal(entryIDs(gotHits), entryIDs(wantHits)) {
		t.Fatalf("SNR trace hits = %v, want %v", entryIDs(gotHits), entryIDs(wantHits))
	}
	if len(traces) != 1 || traces[0].SelectedCount != len(wantHits) {
		t.Fatalf("unexpected SNR traces: %+v", traces)
	}
	for _, candidate := range traces[0].Candidates {
		if !candidate.Selected || candidate.MatchTier < hubMatchTierBody || candidate.MatchTier > hubMatchTierStrong || candidate.Layer == "" {
			t.Fatalf("incomplete SNR trace candidate: %+v", candidate)
		}
	}
}

func TestHubRecallSNRMultiTagTier1CapAcrossTags(t *testing.T) {
	t.Setenv(hubEnvRecallSNR, "1")
	var pool []memsrc.Entry
	for _, term := range []string{"aaaa", "bbbb"} {
		for i := 0; i < 6; i++ {
			text := fmt.Sprintf("%s weak item %02d ", term, i)
			text += strings.Repeat("x", 300-len(text))
			pool = append(pool, memsrc.Entry{
				ID:     fmt.Sprintf("weak-%s-%02d", term, i),
				Text:   text,
				Facet:  "world",
				Status: "active",
				Rank:   600 - i,
			})
		}
	}
	pool = append(pool, memsrc.Entry{
		ID: "strong-cccc", Text: "cccc exact subject rule", Facet: "workflow", Status: "active",
		Rank: 700, Subjects: []string{"cccc"},
	})
	tags := []string{"aaaa", "bbbb", "cccc"}

	wantText, wantHits := hubRecall(pool, tags, nil, 3072)
	tier1Bytes := 0
	for _, hit := range wantHits {
		if strings.HasPrefix(hit.ID, "weak-") {
			tier1Bytes += len(strings.TrimSpace(hit.Text))
		}
	}
	if tier1Bytes != hubTurnTier1MaxBytes {
		t.Fatalf("multi-tag Tier 1 bytes = %d, want cumulative cap %d", tier1Bytes, hubTurnTier1MaxBytes)
	}
	if !slices.Contains(entryIDs(wantHits), "strong-cccc") {
		t.Fatalf("strong Tier 3 hit was blocked by Tier 1 stop-loss: %v", entryIDs(wantHits))
	}

	gotText, gotHits, traces := hubRecallWithTrace(pool, tags, nil, nil, 3072)
	if gotText != wantText || !slices.Equal(entryIDs(gotHits), entryIDs(wantHits)) {
		t.Fatalf("trace output diverged from hubRecall: textEqual=%v got=%v want=%v",
			gotText == wantText, entryIDs(gotHits), entryIDs(wantHits))
	}
	traceTier1Bytes := 0
	for _, tt := range traces {
		for _, ct := range tt.Candidates {
			if ct.Selected && strings.HasPrefix(ct.ID, "weak-") {
				traceTier1Bytes += ct.TextBytes
			}
		}
	}
	if traceTier1Bytes != tier1Bytes {
		t.Fatalf("trace Tier 1 bytes = %d, recall = %d", traceTier1Bytes, tier1Bytes)
	}
}

func hubTruncationFixture() []memsrc.Entry {
	specs := []struct {
		id    string
		facet string
		rank  int
	}{
		{"rule-a", "workflow", 950},
		{"rule-b", "workflow", 900},
		{"tool-c", "tools", 850},
		{"fact-d", "world", 800},
	}
	pool := make([]memsrc.Entry, 0, len(specs)+12)
	for _, spec := range specs {
		text := fmt.Sprintf("deploy matched note %s ", spec.id)
		text += strings.Repeat("x", 120-len(text))
		pool = append(pool, memsrc.Entry{
			ID: spec.id, Text: text, Facet: spec.facet, Status: "active", Rank: spec.rank,
			Subjects: []string{"deploy"},
		})
	}
	for i := 0; i < 12; i++ {
		pool = append(pool, memsrc.Entry{
			ID: fmt.Sprintf("unrelated-%02d", i), Text: fmt.Sprintf("ordinary unrelated body note %02d", i),
			Facet: "world", Status: "active", Rank: 990,
		})
	}
	return pool
}

func TestHubRecallSNRWithTraceRetainsAllMatchedCandidates(t *testing.T) {
	t.Setenv(hubEnvRecallSNR, "1")
	pool := hubTruncationFixture()
	const budget = 250
	wantText, wantHits := hubRecall(pool, []string{"deploy"}, nil, budget)
	gotText, gotHits, traces := hubRecallWithTrace(pool, []string{"deploy"}, nil, nil, budget)
	if gotText != wantText || !slices.Equal(entryIDs(gotHits), entryIDs(wantHits)) {
		t.Fatalf("trace output diverged from hubRecall: got=%v want=%v", entryIDs(gotHits), entryIDs(wantHits))
	}
	if len(traces) != 1 {
		t.Fatalf("trace count = %d, want 1", len(traces))
	}
	tt := traces[0]
	if tt.CandidatesTotal != 4 || len(tt.Candidates) != 4 {
		t.Fatalf("CandidatesTotal=%d rows=%d, want 4/4", tt.CandidatesTotal, len(tt.Candidates))
	}
	if tt.SelectedCount != 2 || tt.TruncatedCount < 1 {
		t.Fatalf("SelectedCount=%d TruncatedCount=%d, want 2 and >=1", tt.SelectedCount, tt.TruncatedCount)
	}
	if tt.UsedBytes != 240 || tt.FirstTruncateByte != 120 {
		t.Fatalf("UsedBytes=%d FirstTruncateByte=%d, want 240 and 120", tt.UsedBytes, tt.FirstTruncateByte)
	}
	for i, ct := range tt.Candidates {
		if ct.WindowRank != i+1 || ct.TotalTerms != 1 || ct.MatchedTerms != 1 ||
			ct.SubjectHits != 1 || ct.ExactSubjectHits != 1 || !ct.FullMatch ||
			ct.MatchTier != hubMatchTierStrong || ct.Layer == "" {
			t.Fatalf("inaccurate matched trace row %d: %+v", i, ct)
		}
		if ct.Selected {
			if ct.ByteEnd != ct.ByteStart+ct.TextBytes {
				t.Fatalf("selected byte placement mismatch: %+v", ct)
			}
			continue
		}
		if ct.DuplicateSkipped || !ct.SkippedByBudget || ct.TruncatedAtByte != 120 || ct.RemainingBytes != 130 {
			t.Fatalf("unselected trace row lacks truncation details: %+v", ct)
		}
	}
}

func TestHubRecallWithLedgerSNRCountsMatchedCandidatesAndTruncation(t *testing.T) {
	on := true
	led := newHubTurnRecallLedger(hubTurnLedgerMaxSessions)
	led.BeginTurn(" session-count ", false, false, nil, nil)
	req := hubRecallRequest{
		Session: " session-count ", Tag: "deploy", Pool: hubTruncationFixture(),
		MaxBytes: 250, SNREnabled: &on,
	}
	res := led.RecallWithLedger(req)
	if res.CandidatesBeforePack != 4 {
		t.Fatalf("CandidatesBeforePack=%d, want 4 matched candidates", res.CandidatesBeforePack)
	}
	if len(res.Hits) != 2 || res.TruncatedByBudget != 2 {
		t.Fatalf("hits=%d truncated=%d, want 2 and 2", len(res.Hits), res.TruncatedByBudget)
	}
	if led.SessionGen("session-count") != 1 {
		t.Fatalf("trimmed session generation = %d, want 1", led.SessionGen("session-count"))
	}
}

func TestHubTurnLedgerLookupRefreshesLRUAndTrimsSessions(t *testing.T) {
	led := newHubTurnRecallLedger(2)
	led.BeginTurn(" session-a ", false, false, nil, nil)
	led.getOrCreateSlot("session-b")
	if slot := led.lookupSlot(" session-a "); slot == nil {
		t.Fatal("lookupSlot did not resolve trimmed session key")
	}
	led.getOrCreateSlot("session-c")
	led.mu.Lock()
	_, hasA := led.slots["session-a"]
	_, hasB := led.slots["session-b"]
	_, hasC := led.slots["session-c"]
	led.mu.Unlock()
	if !hasA || hasB || !hasC {
		t.Fatalf("LRU refresh failed: a=%v b=%v c=%v, want true/false/true", hasA, hasB, hasC)
	}
	if got := led.SessionGen(" session-a "); got != 1 {
		t.Fatalf("SessionGen with whitespace = %d, want 1", got)
	}
}

func TestHubRecallSNRSwitchOverridesAndNoActiveTurnFallback(t *testing.T) {
	t.Run("empty_environment_uses_legacy", func(t *testing.T) {
		t.Setenv(hubEnvRecallSNR, "")
		pool := []memsrc.Entry{
			{ID: "portrait:overview", Text: "cobalt overview " + strings.Repeat("p", 120), Facet: "persona", Rank: 990},
			{ID: "w-exact", Text: "cobalt rule", Facet: "workflow", Rank: 700, Subjects: []string{"cobalt"}},
		}
		wantText, wantHits := legacyHubRecallPreChange(pool, []string{"cobalt"}, nil, 3072)
		gotText, gotHits := hubRecall(pool, []string{"cobalt"}, nil, 3072)
		if gotText != wantText || !slices.Equal(entryIDs(gotHits), entryIDs(wantHits)) {
			t.Fatalf("empty env did not preserve legacy output: got=%v want=%v", entryIDs(gotHits), entryIDs(wantHits))
		}
	})

	t.Run("explicit_false_overrides_enabled_environment", func(t *testing.T) {
		t.Setenv(hubEnvRecallSNR, "1")
		off := false
		led := newHubTurnRecallLedger(hubTurnLedgerMaxSessions)
		led.BeginTurn("sess-off", false, false, nil, nil)
		pool := []memsrc.Entry{
			{ID: "portrait:overview", Text: "cobalt overview " + strings.Repeat("p", 120), Facet: "persona", Status: "active", Rank: 990},
			{ID: "w-exact", Text: "cobalt rule", Facet: "workflow", Status: "active", Rank: 700, Subjects: []string{"cobalt"}},
		}
		res := led.RecallWithLedger(hubRecallRequest{
			Session: "sess-off", Tag: "cobalt", Pool: pool, SNREnabled: &off,
		})
		if !slices.Contains(entryIDs(res.Hits), "portrait:overview") {
			t.Fatalf("explicit false did not use legacy selection: %v", entryIDs(res.Hits))
		}
	})

	t.Run("nil_ledger_and_no_begin_turn_degrade_to_noop_dedup", func(t *testing.T) {
		entries := []hubRecallCandidate{
			makeHubSNREntry("weak-a", "cobalt note", "world", nil, 600, 1),
		}
		got := hubSelectRecallSNRInTurn(entries, "cobalt", "", "", nil, "", 3072, nil)
		if len(got) != 1 {
			t.Fatalf("nil ledger returned %d entries, want 1", len(got))
		}
		led := newHubTurnRecallLedger(hubTurnLedgerMaxSessions)
		for call := 0; call < 2; call++ {
			got = hubSelectRecallSNRInTurn(entries, "cobalt", "", "", led, "sess-unstarted", 3072, nil)
			if len(got) != 1 {
				t.Fatalf("unstarted turn call %d returned %d entries, want no-op fallback", call+1, len(got))
			}
		}
		led.BeginTurn("sess-started", false, false, nil, nil)
		first := hubSelectRecallSNRInTurn(entries, "cobalt", "", "", led, "sess-started", 3072, nil)
		second := hubSelectRecallSNRInTurn(entries, "cobalt", "", "", led, "sess-started", 3072, nil)
		if len(first) != 1 || len(second) != 0 {
			t.Fatalf("active turn dedup: first=%d second=%d, want 1 and 0", len(first), len(second))
		}
	})
}

func entryIDs(entries []memsrc.Entry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.ID
	}
	return out
}

func recallHitsBytes(entries []memsrc.Entry) int {
	total := 0
	for _, e := range entries {
		total += len(strings.TrimSpace(e.Text))
	}
	return total
}
