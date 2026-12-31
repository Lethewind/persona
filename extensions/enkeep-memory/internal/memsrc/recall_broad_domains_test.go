package memsrc

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestBroadDomains_AllEightTaskTypesAdmittedByDefault(t *testing.T) {
	taskTypes := []string{
		"problem_discovery",
		"solution_design",
		"build_and_ship",
		"incident_debug",
		"cross_party_coord",
		"open_deliberation",
		"review_and_retro",
		"personal_affair",
	}
	srcs := make([]RecallSource, 0, len(taskTypes)+2)
	for i, tt := range taskTypes {
		dom := WireDomainWork
		if tt == "personal_affair" {
			dom = WireDomainLife
		}
		srcs = append(srcs, RecallSource{
			ID:         "wf-" + tt,
			Kind:       RecallKindWorkflowCard,
			Facet:      "workflow",
			Domain:     dom,
			TaskType:   tt,
			TaskHint:   "synthetic flow " + tt,
			Steps:      []string{"collect baseline facts for " + tt, "evaluate concrete tradeoff " + itoaBench(i)},
			ActiveDays: []string{"2026-12-10", "2026-12-12"},
			Sessions:   2,
			LastDay:    "2026-12-20",
		})
	}
	// Legacy multi-step workflow without structured Steps: derived from Choice.
	srcs = append(srcs, RecallSource{
		ID:         "wf-legacy-choice",
		Kind:       RecallKindWorkflowCard,
		Facet:      "workflow",
		Domain:     WireDomainGeneral,
		TaskType:   "open_deliberation",
		Choice:     "verify first-hand evidence first -> compare realistic options -> avoid abstract preaching",
		ActiveDays: []string{"2026-12-10", "2026-12-15"},
		Sessions:   2,
		LastDay:    "2026-12-20",
	})
	// Explicit single-step workflow must still be rejected.
	srcs = append(srcs, RecallSource{
		ID:         "wf-single-step",
		Kind:       RecallKindWorkflowCard,
		Facet:      "workflow",
		TaskType:   "open_deliberation",
		Steps:      []string{"only one step"},
		ActiveDays: []string{"2026-12-10", "2026-12-15"},
		Sessions:   2,
		LastDay:    "2026-12-20",
	})

	opts := DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-24"
	if opts.FocusOnly {
		t.Fatal("DefaultRecallIndexOptions must default FocusOnly to false")
	}
	idx := BuildRecallIndex(srcs, opts)
	if idx.Stats().WorkflowAdmitted != len(taskTypes)+1 {
		t.Fatalf("admitted=%d want %d (rejected=%v)", idx.Stats().WorkflowAdmitted, len(taskTypes)+1, idx.Stats().WorkflowRejected)
	}
	if idx.Stats().WorkflowRejected["structure_steps"] != 1 {
		t.Fatalf("explicit single-step rejection=%d want 1", idx.Stats().WorkflowRejected["structure_steps"])
	}
}

func TestBroadDomains_OpenDeliberationAndCoordRecall(t *testing.T) {
	opts := recentOpts()
	idx := BuildRecallIndex([]RecallSource{
		{
			ID:         "st-pragmatic",
			Kind:       RecallKindStanceTension,
			Facet:      "judgement",
			Domain:     WireDomainGeneral,
			TaskType:   "open_deliberation",
			TaskHint:   "framing and recommendation style",
			Text:       "Start from concrete problems and first-hand evidence; avoid grand narratives or lecturing.",
			Confirmed:  true,
			SourceRef:  "overview:principle",
			ActiveDays: []string{"2026-12-10", "2026-12-14"},
			Sessions:   3,
			Entities:   []string{"recommendation", "framing"},
		},
		{
			ID:         "pp-comm",
			Kind:       RecallKindPersonProfile,
			Facet:      "persona",
			Domain:     WireDomainGeneral,
			TaskType:   "open_deliberation",
			TaskHint:   "communication_cognition",
			Text:       "Prefers direct plain-language tradeoff comparisons over abstract taxonomy tables.",
			Confirmed:  true,
			SourceRef:  "portrait:communication_cognition",
			ActiveDays: []string{"2026-12-11", "2026-12-15"},
			Sessions:   2,
		},
		{
			ID:         "ef-unrelated-project",
			Kind:       RecallKindEntityFact,
			Facet:      "world",
			Domain:     WireDomainWork,
			Text:       "Build cluster cobalt-runner listens on internal queue worker pool.",
			Confirmed:  true,
			ActiveDays: []string{"2026-12-11", "2026-12-12"},
			Entities:   []string{"project:cobalt"},
		},
	}, opts)

	resp := SelectRecall(RecallRequest{
		Trigger:   RecallTriggerTurnOpen,
		Domain:    WireDomainGeneral,
		TaskType:  "open_deliberation",
		Query:     "compare product recommendation framing without grand narratives",
		SessionID: "sess-delib",
	}, idx, nil, time.Now())

	if len(resp.Items) == 0 {
		t.Fatal("expected deliberation principle and profile items, got none")
	}
	if resp.TotalBytes > RecallDefaultTotalBytes {
		t.Fatalf("total bytes %d > cap %d", resp.TotalBytes, RecallDefaultTotalBytes)
	}
	var gotStance, gotUnrelated bool
	for _, it := range resp.Items {
		if it.ID == "st-pragmatic" {
			gotStance = true
		}
		if it.ID == "ef-unrelated-project" {
			gotUnrelated = true
		}
	}
	if !gotStance {
		t.Fatalf("expected st-pragmatic in deliberation recall, got %+v", resp.Items)
	}
	if gotUnrelated {
		t.Fatalf("unrelated work entity must not pollute deliberation recall: %+v", resp.Items)
	}
}

func TestBroadDomains_LifePrivateSpaceAndHealthHardWall(t *testing.T) {
	opts := recentOpts()
	idx := BuildRecallIndex([]RecallSource{
		{
			ID:         "life-visa",
			Kind:       RecallKindEntityFact,
			Facet:      "world",
			Domain:     WireDomainLife,
			TaskType:   "personal_affair",
			Text:       "H-1B consular appointment checklist lives in the personal legal folder.",
			Confirmed:  true,
			SourceRef:  "portrait:finance_legal",
			ActiveDays: []string{"2026-12-10", "2026-12-12"},
			Entities:   []string{"h-1b", "visa", "consular"},
		},
		{
			ID:         "life-person",
			Kind:       RecallKindPersonProfile,
			Facet:      "people",
			Domain:     WireDomainLife,
			TaskType:   "personal_affair",
			Text:       "Alex Rivera is Morgan's college mentor working on craft publishing.",
			Confirmed:  true,
			SourceRef:  "contact:graph",
			ActiveDays: []string{"2026-12-10", "2026-12-12"},
			Entities:   []string{"alex rivera", "morgan", "craft publishing"},
		},
		{
			ID:         "health-by-domain",
			Kind:       RecallKindEntityFact,
			Facet:      "world",
			Domain:     WireDomainHealth,
			Text:       "Synthetic clinic visit follow-up note.",
			Confirmed:  true,
			ActiveDays: []string{"2026-12-10", "2026-12-12"},
			Entities:   []string{"clinic"},
		},
		{
			ID:          "health-by-space",
			Kind:        RecallKindPersonProfile,
			Facet:       "persona",
			Domain:      WireDomainLife,
			OriginSpace: "health-journal",
			Text:        "Synthetic sleep tracking note from health space.",
			Confirmed:   true,
			ActiveDays:  []string{"2026-12-10", "2026-12-12"},
			Entities:    []string{"sleep"},
		},
		{
			ID:         "health-by-cat",
			Kind:       RecallKindRuleScoped,
			Facet:      "interaction",
			Domain:     WireDomainGeneral,
			Categories: []string{"medical"},
			Text:       "Synthetic medication schedule rule.",
			Confirmed:  true,
			ActiveDays: []string{"2026-12-10", "2026-12-12"},
			Entities:   []string{"medication"},
		},
	}, opts)

	// Health must never enter the index at all.
	for _, it := range idx.Items() {
		if strings.HasPrefix(it.ID, "health-") || it.Domain == WireDomainHealth {
			t.Fatalf("health item entered index: %+v", it)
		}
	}

	// Work space must NEVER receive life items, even in owner private space.
	workResp := SelectRecall(RecallRequest{
		Trigger:             RecallTriggerTurnOpen,
		Domain:              WireDomainWork,
		IsOwnerPrivateSpace: true,
		Query:               "h-1b visa alex rivera",
	}, idx, nil, time.Now())
	for _, it := range workResp.Items {
		if it.Domain == WireDomainLife || it.Domain == WireDomainHealth {
			t.Fatalf("work recall leaked %s item: %+v", it.Domain, it)
		}
	}

	// Non-private space must NEVER receive life items, even on explicit miss_retry.
	nonPrivResp := SelectRecall(RecallRequest{
		Trigger:             RecallTriggerMissRetry,
		Domain:              WireDomainLife,
		IsOwnerPrivateSpace: false,
		ItemIDs:             []string{"life-visa", "life-person", "health-by-domain"},
	}, idx, nil, time.Now())
	if len(nonPrivResp.Items) != 0 {
		t.Fatalf("non-private space leaked items: %+v", nonPrivResp.Items)
	}

	// Owner private life space recalls matching life items cleanly and zero health.
	privResp := SelectRecall(RecallRequest{
		Trigger:             RecallTriggerTurnOpen,
		Domain:              WireDomainLife,
		IsOwnerPrivateSpace: true,
		TaskType:            "personal_affair",
		Query:               "preparing H-1B visa checklist documents",
	}, idx, nil, time.Now())
	var gotVisa bool
	for _, it := range privResp.Items {
		if it.Domain == WireDomainHealth || strings.HasPrefix(it.ID, "health-") {
			t.Fatalf("health leaked into private space: %+v", it)
		}
		if it.ID == "life-visa" {
			gotVisa = true
		}
	}
	if !gotVisa {
		t.Fatalf("expected life-visa in owner private life recall, got %+v", privResp.Items)
	}

	// Explicit health miss_retry in owner private space must still return empty.
	healthRetry := SelectRecall(RecallRequest{
		Trigger:             RecallTriggerMissRetry,
		Domain:              WireDomainHealth,
		IsOwnerPrivateSpace: true,
		ItemIDs:             []string{"health-by-domain", "health-by-space", "health-by-cat"},
	}, idx, nil, time.Now())
	if len(healthRetry.Items) != 0 {
		t.Fatalf("health miss_retry must return empty, got %+v", healthRetry.Items)
	}
}

func TestBroadDomains_NoSignalMatchPreventsOffTopicPollution(t *testing.T) {
	idx := BuildRecallIndex([]RecallSource{
		{
			ID:         "work-net",
			Kind:       RecallKindRuleScoped,
			Facet:      "interaction",
			Domain:     WireDomainWork,
			Text:       "Keep host firewall routing managed through declarative config without manual drift.",
			Confirmed:  true,
			ActiveDays: []string{"2026-12-10", "2026-12-12"},
			Entities:   []string{"firewall", "routing"},
		},
		{
			ID:         "life-hobby",
			Kind:       RecallKindPersonProfile,
			Facet:      "persona",
			Domain:     WireDomainLife,
			Text:       "Prefers quiet architectural walking tours without crowded schedules.",
			Confirmed:  true,
			ActiveDays: []string{"2026-12-10", "2026-12-12"},
			Entities:   []string{"walking tours"},
		},
	}, recentOpts())

	// Query about an unrecorded topic sharing only common English stopwords
	// ("without", "the", "for") must return zero items instead of unrelated noise.
	resp := SelectRecall(RecallRequest{
		Trigger:             RecallTriggerTurnOpen,
		Domain:              WireDomainLife,
		IsOwnerPrivateSpace: true,
		Query:               "find a good lamb hotpot restaurant near the university campus without long waiting",
	}, idx, nil, time.Now())
	if len(resp.Items) != 0 {
		t.Fatalf("unrecorded query must not return off-topic items, got %+v", resp.Items)
	}
}

func TestBroadDomains_LongQueryTokenizationPreservesTailEntities(t *testing.T) {
	// Long query with >40 characters before the target entity at the tail.
	longQuery := "we were discussing several general onboarding topics earlier today and now I want to double check who owns project aurora-beacon and h-1b paperwork"
	terms := tokenizeRecallQuery(longQuery)
	want := []string{"aurora", "beacon", "h-1b", "h1b", "paperwork"}
	for _, w := range want {
		if !containsString(terms, w) {
			t.Errorf("tokenizeRecallQuery missing tail token %q in %v", w, terms)
		}
	}
}

func TestBroadDomains_WorstCaseHeapBudgetAndConstantLocks(t *testing.T) {
	// Verify dynamic and standing budget locks are unchanged.
	if Nucleus4KTotalBudgetBytes != 4096 || RecallDefaultTotalBytes != 1400 ||
		RecallPhaseShiftTotalBytes != 600 || RecallMissRetryTotalBytes != 600 ||
		RecallToolErrorItemMaxBytes != 256 {
		t.Fatal("recall or standing budget constants drifted")
	}

	// Stress all six kinds past every hard cap with max-length 240 B texts.
	pad := strings.Repeat("alpha beta gamma ", 16)
	var srcs []RecallSource
	for i := 0; i < 80; i++ {
		srcs = append(srcs, RecallSource{
			ID: "wf-" + itoaBench(i), Kind: RecallKindWorkflowCard, Facet: "workflow",
			TaskType: "solution_design", TaskHint: "architecture tradeoff",
			Steps:      []string{"step one " + pad[:60], "step two " + pad[:60]},
			ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2, LastDay: "2026-12-20",
		})
	}
	for i := 0; i < 60; i++ {
		srcs = append(srcs, RecallSource{
			ID: "tp-" + itoaBench(i), Kind: RecallKindToolPitfall, Facet: "tools",
			ToolScope: "cli:git", ErrorSigs: []string{"sig_" + itoaBench(i)},
			Pitfall: pad[:110], Fix: pad[:110], Sessions: 2, LastDay: "2026-12-20",
		})
	}
	for _, spec := range []struct {
		prefix, kind, facet string
		n                   int
	}{
		{"st-", RecallKindStanceTension, "judgement", 70},
		{"rs-", RecallKindRuleScoped, "interaction", 60},
		{"ef-", RecallKindEntityFact, "world", 90},
		{"pp-", RecallKindPersonProfile, "people", 70},
	} {
		for i := 0; i < spec.n; i++ {
			srcs = append(srcs, RecallSource{
				ID: spec.prefix + itoaBench(i), Kind: spec.kind, Facet: spec.facet,
				Text: "item " + itoaBench(i) + " " + pad, Confirmed: true,
				ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2, LastDay: "2026-12-20",
				Entities: []string{"entity-" + itoaBench(i)},
			})
		}
	}

	idx := BuildRecallIndex(srcs, recentOpts())
	if idx.Stats().EstimatedBytes >= RecallIndexHeapBudgetBytes {
		t.Fatalf("worst-case EstimatedBytes %d >= 200 KB (%d)", idx.Stats().EstimatedBytes, RecallIndexHeapBudgetBytes)
	}
}

func TestBroadDomains_ShortASCIIWordBoundaryAndUntaggedHealthGuard(t *testing.T) {
	if ContainsQueryToken("sort queue by uuid ascending", "ux") {
		t.Fatal("short ASCII token 'ux' must not substring-match unrelated words")
	}
	if ContainsQueryToken("sort queue by uuid ascending", "id") {
		t.Fatal("short ASCII token 'id' must not substring-match 'uuid'")
	}
	if !ContainsQueryToken("configure id router node", "id") {
		t.Fatal("short ASCII token 'id' must match whole word 'id'")
	}
	if ContainsQueryToken("architecture decision review", "ci") {
		t.Fatal("short ASCII token 'ci' must not substring-match 'decision'")
	}
	if !ContainsQueryToken("run ci pipeline check", "ci") {
		t.Fatal("short ASCII token 'ci' must match whole word 'ci'")
	}

	// Untagged legacy entries carrying biometric/clinical health markers must
	// still be rejected by the defense-in-depth health guard.
	idx := BuildRecallIndex([]RecallSource{
		{
			ID: "legacy-biometric", Kind: RecallKindEntityFact, Facet: "world", Domain: WireDomainWork,
			Text:      "Wearable syncs resting heart rate and blood oxygen into Apple Health.",
			Confirmed: true, ActiveDays: []string{"2026-12-10", "2026-12-12"},
		},
		{
			ID: "normal-work", Kind: RecallKindEntityFact, Facet: "world", Domain: WireDomainWork,
			Text:      "Service health-check endpoint returns HTTP 200 on /readyz.",
			Confirmed: true, ActiveDays: []string{"2026-12-10", "2026-12-12"},
			Entities: []string{"readyz"},
		},
	}, recentOpts())
	for _, it := range idx.Items() {
		if it.ID == "legacy-biometric" {
			t.Fatalf("untagged biometric health entry entered index: %+v", it)
		}
	}
	var gotNormal bool
	for _, it := range idx.Items() {
		if it.ID == "normal-work" {
			gotNormal = true
		}
	}
	if !gotNormal {
		t.Fatal("normal engineering service health-check entry should not be over-blocked")
	}
}

func TestBroadDomains_IDFRarityOutranksCommonTermsAndBaseRank(t *testing.T) {
	// Monotonicity and high-DF cutoff checks on a 60,000-doc corpus.
	wRare := RecallTermIDFWeight(5, 60000)
	wMid := RecallTermIDFWeight(200, 60000)
	wCommon := RecallTermIDFWeight(1500, 60000)
	wCutoff := RecallTermIDFWeight(2400, 60000) // 4.0% >= cutoff
	if !(wRare > wMid && wMid > wCommon && wCommon > 0 && wCutoff == 0) {
		t.Fatalf("unexpected IDF weights: rare=%d mid=%d common=%d cutoff=%d", wRare, wMid, wCommon, wCutoff)
	}

	// Build a large synthetic corpus (600 docs in stats) where a common term
	// appears in >=5% of documents (weight 0), a mid-frequency term appears in
	// 120 docs (below threshold on its own), and a rare term appears in 1 doc.
	highRankCommon := RecallItem{
		ID: "high-rank-common", Kind: RecallKindStanceTension, Domain: WireDomainWork,
		TaskType: "solution_design", Verified: true, Rank: 760,
		Text: "General workflow note about commonphrase and routinecheck across teams.",
	}
	lowRankRare := RecallItem{
		ID: "low-rank-rare", Kind: RecallKindStanceTension, Domain: WireDomainWork,
		TaskType: "solution_design", Verified: false, Rank: 700,
		Text: "Never hardcode quorumlease timeouts; expose them as declarative configuration.",
	}
	idx := &RecallIndex{items: []RecallItem{highRankCommon, lowRankRare}}

	req := RecallRequest{
		Trigger:  RecallTriggerTurnOpen,
		Domain:   WireDomainWork,
		TaskType: "solution_design",
		Query:    "commonphrase routinecheck quorumlease",
	}
	// Align stats with TokenizeRecallQuery(req.Query) = ["commonphrase", "routinecheck", "quorumlease"].
	stats := &RecallCorpusStats{
		TotalDocs: 600,
		TermDF:    []int{60, 20, 1}, // 10% (zeroed), 3.3% (low), 0.17% (rare)
	}
	resp := SelectRecallWithStats(req, idx, nil, stats, nil, time.Now())
	if len(resp.Items) != 1 || resp.Items[0].ID != "low-rank-rare" {
		t.Fatalf("expected only low-rank-rare to pass relevance floor and outrank high-rank-common, got %+v", resp.Items)
	}

	// A query whose tokens only hit overly common terms (>=4.0% DF) must return empty.
	onlyCommonReq := RecallRequest{
		Trigger:  RecallTriggerTurnOpen,
		Domain:   WireDomainWork,
		TaskType: "solution_design",
		Query:    "commonphrase",
	}
	onlyCommonStats := &RecallCorpusStats{TotalDocs: 600, TermDF: []int{60}}
	emptyResp := SelectRecallWithStats(onlyCommonReq, idx, nil, onlyCommonStats, nil, time.Now())
	if len(emptyResp.Items) != 0 {
		t.Fatalf("query with only high-DF common term must return empty, got %+v", emptyResp.Items)
	}

	// Non-overlapping CJK bigram resolution: two adjacent overlapping bigrams
	// (3-char overlap) count as 1 independent hit (max weight, no double-count),
	// whereas a 4-char match yields 2 non-overlapping hits.
	cjkTerms := []RecallQueryTerm{
		{Token: "ab", RunID: 1, Pos: 0},
		{Token: "bc", RunID: 1, Pos: 1},
		{Token: "cd", RunID: 1, Pos: 2},
	}
	weights := []int{200, 420, 300}
	sc3, hits3 := ScoreRecallTermMasks(cjkTerms, weights, 0b011) // pos 0 & 1 overlap
	if sc3 != 420 || hits3 != 1 {
		t.Fatalf("3-char overlap scored (%d, %d), want (420, 1)", sc3, hits3)
	}
	sc4, hits4 := ScoreRecallTermMasks(cjkTerms, weights, 0b111) // pos 0 + pos 2 = 500 > 420
	if sc4 != 500 || hits4 != 2 {
		t.Fatalf("4-char match scored (%d, %d), want (500, 2)", sc4, hits4)
	}

	// DF-valley suppression: a low-DF cross-word seam flanked by >=3x higher-DF
	// neighbors in the same CJK run is zeroed out, while true compound neighbors
	// remain intact.
	valleyDF := []int{600, 12, 800}
	valleyW := []int{450, 900, 420}
	SuppressRecallBigramValleys([][]int{{0, 1, 2}}, valleyDF, valleyW)
	if valleyW[0] != 450 || valleyW[1] != 0 || valleyW[2] != 420 {
		t.Fatalf("valley suppression produced %v, want [450 0 420]", valleyW)
	}

	// Structured project weighting scales by IDF: a broad workspace project
	// (>1.5% DF) is non-specific and gets a lower boost than a specific project.
	wBroad, specBroad := RecallStructuredTermWeight(2000, 60000, false)
	wSpec, specSpec := RecallStructuredTermWeight(120, 60000, false)
	if specBroad || !specSpec || wBroad >= wSpec {
		t.Fatalf("unexpected structured weights: broad=(%d,%v) spec=(%d,%v)", wBroad, specBroad, wSpec, specSpec)
	}

	// Global dynamic item cap enforces RecallDefaultMaxItems uniformly across kinds.
	capTexts := []string{
		"Alpha shard keeps quorumlease timers under explicit database control.",
		"Beta worker validates quorumlease ownership before mutating broker state.",
		"Gamma audit records every quorumlease renewal inside immutable logs.",
		"Delta router isolates quorumlease traffic from external gateway pools.",
		"Epsilon backup verifies quorumlease snapshots prior to cold archival.",
		"Zeta monitor alerts when quorumlease drift exceeds configured bounds.",
	}
	var many []RecallItem
	kinds := []string{RecallKindStanceTension, RecallKindRuleScoped, RecallKindEntityFact, RecallKindPersonProfile}
	for i, txt := range capTexts {
		many = append(many, RecallItem{
			ID: fmt.Sprintf("cap-%d", i), Kind: kinds[i%len(kinds)], Domain: WireDomainWork,
			TaskType: "solution_design", Rank: 720,
			Text: txt,
		})
	}
	capIdx := &RecallIndex{items: many}
	capResp := SelectRecall(RecallRequest{
		Trigger: RecallTriggerTurnOpen, Domain: WireDomainWork,
		TaskType: "solution_design", Query: "quorumlease",
	}, capIdx, nil, time.Now())
	if len(capResp.Items) != RecallDefaultMaxItems {
		t.Fatalf("global cap returned %d items, want %d", len(capResp.Items), RecallDefaultMaxItems)
	}
}

func TestPrivacyClassifierAndRequestAllowlist(t *testing.T) {
	cjkHealthCat := string([]rune{0x5065, 0x5eb7})
	cjkFinanceCat := string([]rune{0x8d22, 0x52a1})
	cjkHeartRate := string([]rune{0x5fc3, 0x7387})

	itemCases := []struct {
		name   string
		domain string
		spaces []string
		cats   []string
		texts  []string
		want   RecallPrivacyClass
	}{
		{"work_clean", WireDomainWork, []string{"eng/core"}, []string{"engineering"}, []string{"declarative broker config"}, RecallPrivacyPublicOrWork},
		{"general_empty_clean", "", nil, nil, []string{"keep deployment repeatable"}, RecallPrivacyPublicOrWork},
		{"health_domain", WireDomainHealth, nil, nil, []string{"routine note"}, RecallPrivacyBlock},
		{"health_space", WireDomainWork, []string{"apple-health"}, nil, []string{"routine note"}, RecallPrivacyBlock},
		{"health_opaque_id_and_cjk_space_name", WireDomainWork, []string{"oc_opaque_1", cjkHealthCat}, nil, []string{"routine note"}, RecallPrivacyBlock},
		{"health_cjk_category", WireDomainWork, nil, []string{cjkHealthCat}, []string{"routine note"}, RecallPrivacyBlock},
		{"health_in_steps_text_ascii", WireDomainWork, []string{"eng/core"}, nil, []string{"normal title", "check blood pressure logs"}, RecallPrivacyBlock},
		{"health_in_steps_text_cjk", WireDomainWork, []string{"eng/core"}, nil, []string{"normal title", "track " + cjkHeartRate}, RecallPrivacyBlock},
		{"life_space_overrides_work", WireDomainWork, []string{"personal/journal"}, nil, []string{"quarterly checklist"}, RecallPrivacyOwnerPrivate},
		{"life_opaque_id_and_space_name", WireDomainWork, []string{"oc_opaque_2", "Personal Life"}, nil, []string{"quarterly checklist"}, RecallPrivacyOwnerPrivate},
		{"visa_space_overrides_work", WireDomainWork, []string{"visa/h1b"}, nil, []string{"document packet"}, RecallPrivacyOwnerPrivate},
		{"sensitive_category_overrides_work", WireDomainWork, []string{"eng/core"}, []string{"legal_id"}, []string{"renewal checklist"}, RecallPrivacyOwnerPrivate},
		{"cjk_finance_category_overrides_work", WireDomainWork, []string{"eng/core"}, []string{cjkFinanceCat}, []string{"account note"}, RecallPrivacyOwnerPrivate},
		{"unrecognized_domain_fail_closed", "secret_lab", []string{"eng/core"}, nil, []string{"internal note"}, RecallPrivacyOwnerPrivate},
		{"health_beats_life", WireDomainLife, []string{"personal/notes"}, []string{"finance"}, []string{"prescription refill"}, RecallPrivacyBlock},
	}
	for _, tc := range itemCases {
		t.Run("item/"+tc.name, func(t *testing.T) {
			got := ClassifyRecallPrivacy(RecallPrivacyInput{
				Domain:       tc.domain,
				Categories:   tc.cats,
				OriginSpaces: tc.spaces,
				Texts:        tc.texts,
			})
			if got != tc.want {
				t.Fatalf("ClassifyRecallPrivacy(%q, %v, %v, %v) = %v, want %v", tc.domain, tc.spaces, tc.cats, tc.texts, got, tc.want)
			}
		})
	}

	reqCases := []struct {
		name string
		req  RecallRequest
		want bool
	}{
		{"private_empty_domain", RecallRequest{IsOwnerPrivateSpace: true, Domain: ""}, true},
		{"private_general_domain", RecallRequest{IsOwnerPrivateSpace: true, Domain: WireDomainGeneral}, true},
		{"private_life_domain", RecallRequest{IsOwnerPrivateSpace: true, Domain: WireDomainLife}, true},
		{"private_personal_alias", RecallRequest{IsOwnerPrivateSpace: true, Domain: "personal"}, true},
		{"private_work_blocked", RecallRequest{IsOwnerPrivateSpace: true, Domain: WireDomainWork}, false},
		{"private_workspace_alias_blocked", RecallRequest{IsOwnerPrivateSpace: true, Domain: "workspace"}, false},
		{"private_health_blocked", RecallRequest{IsOwnerPrivateSpace: true, Domain: WireDomainHealth}, false},
		{"private_unrecognized_domain_blocked", RecallRequest{IsOwnerPrivateSpace: true, Domain: "custom_org"}, false},
		{"non_private_empty_domain_blocked", RecallRequest{IsOwnerPrivateSpace: false, Domain: ""}, false},
		{"non_private_life_domain_blocked", RecallRequest{IsOwnerPrivateSpace: false, Domain: WireDomainLife}, false},
	}
	for _, tc := range reqCases {
		t.Run("req/"+tc.name, func(t *testing.T) {
			if got := RecallRequestAllowsLife(tc.req); got != tc.want {
				t.Fatalf("RecallRequestAllowsLife(%+v) = %v, want %v", tc.req, got, tc.want)
			}
		})
	}
}

func TestRecallCorrectness_ExplicitMissRetryBypassesCapAndEmptyQueryTerms(t *testing.T) {
	items := []RecallItem{
		{ID: "id-1", Kind: RecallKindRuleScoped, Domain: WireDomainWork, Rank: 720, Text: "Rule alpha for service mesh routing."},
		{ID: "id-2", Kind: RecallKindEntityFact, Domain: WireDomainWork, Rank: 710, Text: "Fact beta for broker failover queue."},
		{ID: "id-3", Kind: RecallKindStanceTension, Domain: WireDomainGeneral, Rank: 705, Text: "Principle gamma for small staged rollouts."},
		{ID: "id-4", Kind: RecallKindPersonProfile, Domain: WireDomainGeneral, Rank: 700, Text: "Profile delta for review cadence."},
		{ID: "id-5", Kind: RecallKindRuleScoped, Domain: WireDomainWork, Rank: 695, Text: "Rule epsilon for schema compatibility."},
		{ID: "id-life", Kind: RecallKindEntityFact, Domain: WireDomainLife, Rank: 750, Text: "Private life filing reminder."},
	}
	idx := &RecallIndex{items: items}

	// Explicit miss_retry with 5 work/general IDs bypasses the 3-item cap while
	// still blocking a life ID requested from a work domain.
	resp := SelectRecall(RecallRequest{
		Trigger:             RecallTriggerMissRetry,
		Domain:              WireDomainWork,
		IsOwnerPrivateSpace: true,
		ItemIDs:             []string{"id-1", "id-2", "id-3", "id-4", "id-5", "id-life"},
	}, idx, nil, time.Now())
	if len(resp.Items) != 5 {
		t.Fatalf("explicit miss_retry returned %d items (want 5, bypassing cap=3 and excluding life): %+v", len(resp.Items), resp.Items)
	}
	for _, it := range resp.Items {
		if it.ID == "id-life" {
			t.Fatalf("explicit miss_retry leaked life item into work request: %+v", it)
		}
	}

	// Non-empty query that yields zero effective terms (only stopwords/punctuation)
	// and has no entities/projects/tool scopes must return empty.
	for _, q := range []string{"the and for with", "??? --- !!!", "a of to in"} {
		emptyResp := SelectRecall(RecallRequest{
			Trigger:  RecallTriggerTurnOpen,
			Domain:   WireDomainWork,
			TaskType: "solution_design",
			Query:    q,
		}, idx, nil, time.Now())
		if len(emptyResp.Items) != 0 {
			t.Fatalf("query %q with zero effective terms must return empty, got %+v", q, emptyResp.Items)
		}
	}
}

func TestLifeSwitchDisabledExcludesProjectionAndCatalog(t *testing.T) {
	srcs := []RecallSource{
		{
			ID: "work-wf", Kind: RecallKindWorkflowCard, Facet: "workflow", Domain: WireDomainWork,
			TaskType: "solution_design", TaskHint: "deploy checklist",
			Steps:      []string{"check staging metrics", "roll out canary"},
			ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2, LastDay: "2026-12-20",
			Entities: []string{"project:broker"},
		},
		{
			ID: "life-wf", Kind: RecallKindWorkflowCard, Facet: "workflow", Domain: WireDomainLife,
			OriginSpace: "personal/visa", TaskType: "personal_affair", TaskHint: "visa prep",
			Steps:      []string{"gather original packet", "verify appointment dates"},
			ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2, LastDay: "2026-12-20",
			Entities: []string{"project:visa-trip"},
		},
		{
			ID: "life-person", Kind: RecallKindPersonProfile, Facet: "people", Domain: WireDomainLife,
			Text: "Personal family contact note.", Confirmed: true,
			ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2, LastDay: "2026-12-20",
		},
		{
			ID: "life-stance", Kind: RecallKindStanceTension, Facet: "judgement", Domain: WireDomainLife,
			Text: "Personal trip pace preference.", Confirmed: true,
			ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2, LastDay: "2026-12-20",
		},
		{
			ID: "life-portrait", Kind: RecallKindPersonProfile, Facet: "persona", Domain: WireDomainLife,
			Text: "Prefers quiet neighborhood walks.", Confirmed: true,
			ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2, LastDay: "2026-12-20",
		},
	}

	defer SetRecallAllowLifeDomainForTest(false)()
	idx := BuildRecallIndex(srcs, recentOpts())

	for _, it := range idx.Items() {
		if it.Domain == WireDomainLife || strings.HasPrefix(it.ID, "life-") {
			t.Fatalf("life item entered index while recallAllowLifeDomain=false: %+v", it)
		}
	}
}

func TestRecallSourceReflection_HealthPhraseNeverLeaks(t *testing.T) {
	cjkHeartRate := string([]rune{0x5fc3, 0x7387})
	cjkBloodPressure := string([]rune{0x8840, 0x538b})

	// Entities checks clinical health phrases unconditionally and must not
	// misclassify unrelated engineering entities or person names as life or health.
	if got := ClassifyRecallPrivacy(RecallPrivacyInput{
		Domain:   WireDomainWork,
		Entities: []string{"project:family-router", "personal-cli", "Alex Finance", "health-check-endpoint"},
		Texts:    []string{"Routine service maintenance."},
	}); got != RecallPrivacyPublicOrWork {
		t.Fatalf("engineering entities misclassified: got=%v want=%v", got, RecallPrivacyPublicOrWork)
	}
	// Every health phrase (including hyphen/underscore separators and bare
	// diagnosis/biometric) is unconditionally blocked on Entities and body text.
	for _, ent := range []string{
		"blood pressure", "blood-pressure", "blood_pressure",
		"heart rate", "heart-rate", "heart_rate",
		"sleep-stage", "apple_health",
		"cancer-diagnosis", "wearable-biometric",
		"network-diagnosis", "biometric-auth",
		"medical-diagnosis", "clinical diagnosis", "health-biometric", "patient_diagnosis",
	} {
		if got := ClassifyRecallPrivacy(RecallPrivacyInput{
			Domain:   WireDomainWork,
			Entities: []string{ent},
			Texts:    []string{"Routine note."},
		}); got != RecallPrivacyBlock {
			t.Fatalf("health entity %q not blocked: got=%v want=%v", ent, got, RecallPrivacyBlock)
		}
	}
	for _, body := range []string{
		"Received a diagnosis last week.",
		"Wearable biometric sync failed.",
		"Logged blood-pressure and heart_rate metrics.",
	} {
		if got := ClassifyRecallPrivacy(RecallPrivacyInput{
			Domain: WireDomainWork,
			Texts:  []string{body},
		}); got != RecallPrivacyBlock {
			t.Fatalf("body text %q not blocked: got=%v want=%v", body, got, RecallPrivacyBlock)
		}
	}
	// ToolScope / ErrorSigs carrying health phrases (space, hyphen, underscore,
	// diagnosis, or biometric) are unconditionally blocked.
	for _, tc := range []struct {
		name  string
		scope string
		sigs  []string
	}{
		{"space_scope", "cli:blood pressure", nil},
		{"hyphen_scope", "cli:blood-pressure", nil},
		{"underscore_scope", "cli:heart_rate", nil},
		{"biometric_scope", "cli:biometric-auth", nil},
		{"diagnosis_sig", "cli:netcheck", []string{"network_diagnosis_failed"}},
		{"hyphen_sig", "cli:netcheck", []string{"blood-pressure-sync"}},
	} {
		if _, _, ok := ProjectRecallSource(RecallSource{
			ID: "tool-health-" + tc.name, Kind: RecallKindToolPitfall, Facet: "tools", Domain: WireDomainWork,
			ToolScope: tc.scope, ErrorSigs: tc.sigs, Text: "sync failed", Fix: "retry command",
			ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2, Count: 2, LastDay: "2026-12-20", Confirmed: true,
		}, recentOpts(), "2026-12-25"); ok {
			t.Fatalf("ToolScope/ErrorSigs case %s must be blocked", tc.name)
		}
	}
	// All 13 English kinship/personal relation predicates classify as owner-private via unified privacy.
	for _, pred := range []string{"family", "spouse", "wife", "husband", "parent", "child", "sibling", "brother", "sister", "relative", "friend", "alumni", "personal"} {
		if got := ClassifyRecallPrivacy(RecallPrivacyInput{
			Domain:     WireDomainWork,
			Categories: []string{pred + "_of"},
			Texts:      []string{"Contact relation note."},
		}); got != RecallPrivacyOwnerPrivate {
			t.Fatalf("personal predicate %q got=%v want=%v", pred, got, RecallPrivacyOwnerPrivate)
		}
	}
	// Categories checks both health tags and clinical health phrases.
	for _, cat := range []string{"medication", cjkBloodPressure, "blood pressure"} {
		if got := ClassifyRecallPrivacy(RecallPrivacyInput{
			Domain:     WireDomainWork,
			Categories: []string{cat},
			Texts:      []string{"Weekly note."},
		}); got != RecallPrivacyBlock {
			t.Fatalf("category %q not blocked: got=%v want=%v", cat, got, RecallPrivacyBlock)
		}
	}

	templates := []struct {
		name string
		src  RecallSource
	}{
		{
			name: "workflow",
			src: RecallSource{
				ID: "wf-base", Kind: RecallKindWorkflowCard, Facet: "workflow",
				Domain: WireDomainWork, TaskType: "incident_debug", TaskHint: "queue recovery",
				Steps:      []string{"collect logs", "verify checksum"},
				ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2, Count: 2, LastDay: "2026-12-20",
				Confirmed: true,
			},
		},
		{
			name: "tool",
			src: RecallSource{
				ID: "tool-base", Kind: RecallKindToolPitfall, Facet: "tools",
				Domain: WireDomainWork, ToolScope: "git", Text: "merge conflict in lockfile",
				Fix:        "regenerate lockfile after rebase",
				ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2, Count: 2, LastDay: "2026-12-20",
				Confirmed: true,
			},
		},
		{
			name: "other",
			src: RecallSource{
				ID: "other-base", Kind: RecallKindEntityFact, Facet: "world",
				Domain: WireDomainWork, Text: "Weekly architecture review note.",
				Entities:   []string{"project:broker"},
				ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2, Count: 2, LastDay: "2026-12-20",
				Confirmed: true,
			},
		},
	}

	phrases := []struct {
		label  string
		phrase string
	}{
		{"ascii_blood_pressure_space", "blood pressure"},
		{"ascii_blood_pressure_hyphen", "blood-pressure"},
		{"ascii_heart_rate_underscore", "heart_rate"},
		{"ascii_diagnosis", "diagnosis"},
		{"ascii_biometric", "biometric"},
		{"cjk_heart_rate", cjkHeartRate},
	}

	opts := recentOpts()
	rt := reflect.TypeOf(RecallSource{})
	var checkedFields int

	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		isStr := f.Type.Kind() == reflect.String
		isStrSlice := f.Type.Kind() == reflect.Slice && f.Type.Elem().Kind() == reflect.String
		switch {
		case isStr, isStrSlice:
		case f.Type.Kind() == reflect.Int, f.Type.Kind() == reflect.Bool:
			continue
		case f.Name == "SpaceDomains" && f.Type.Kind() == reflect.Map:
			continue
		default:
			t.Fatalf("unsupported RecallSource field %s of type %s: update reflection privacy test and ClassifyRecallSourcePrivacy", f.Name, f.Type)
		}
		checkedFields++
		for _, ph := range phrases {
			vals := []string{ph.phrase}
			if f.Name == "Entities" {
				vals = append(vals, "project:"+ph.phrase)
			}
			if f.Name == "ToolScope" {
				vals = append(vals, "cli:"+ph.phrase)
			}
			for _, v := range vals {
				for _, tmpl := range templates {
					src := tmpl.src
					rv := reflect.ValueOf(&src).Elem().Field(i)
					if isStr {
						rv.SetString(v)
					} else {
						rv.Set(reflect.ValueOf([]string{v}))
					}

					needle := strings.ToLower(ph.phrase)
					if it, _, ok := ProjectRecallSource(src, opts, opts.NowDay); ok {
						raw, err := json.Marshal(it)
						if err != nil {
							t.Fatalf("marshal item: %v", err)
						}
						if strings.Contains(strings.ToLower(string(raw)), needle) {
							t.Fatalf("field %s (%s/%s) leaked phrase %q into projected item JSON: %s", f.Name, tmpl.name, ph.label, ph.phrase, string(raw))
						}
					}

					idx := BuildRecallIndex([]RecallSource{src}, opts)
					itemsRaw, err := json.Marshal(idx.Items())
					if err != nil {
						t.Fatalf("marshal index items: %v", err)
					}
					if strings.Contains(strings.ToLower(string(itemsRaw)), needle) {
						t.Fatalf("field %s (%s/%s) leaked phrase %q into index JSON: %s", f.Name, tmpl.name, ph.label, ph.phrase, string(itemsRaw))
					}
				}
			}
		}
	}
	if checkedFields < 20 {
		t.Fatalf("reflection test unexpectedly checked too few RecallSource fields: %d", checkedFields)
	}
}

func TestHubSpaceDomainResolutionAndOlderHubFallback(t *testing.T) {
	// 1. ClassifyRecallPrivacy honors Hub-resolved SpaceDomains over slug guessing,
	// while keeping legacy slug fallback when SpaceDomains omits the space.
	privacyCases := []struct {
		name         string
		space        string
		spaceDomains map[string]string
		want         RecallPrivacyClass
	}{
		{name: "hub work overrides life-space slug", space: "life-space", spaceDomains: map[string]string{"life-space": WireDomainWork}, want: RecallPrivacyPublicOrWork},
		{name: "hub work overrides exact life slug", space: "life", spaceDomains: map[string]string{"life": WireDomainWork}, want: RecallPrivacyPublicOrWork},
		{name: "hub explicit life on neutral slug", space: "team-ops", spaceDomains: map[string]string{"team-ops": WireDomainLife}, want: RecallPrivacyOwnerPrivate},
		{name: "hub explicit health on neutral slug", space: "clinic-notes", spaceDomains: map[string]string{"clinic-notes": WireDomainHealth}, want: RecallPrivacyBlock},
		{name: "builtin health always blocks even with work override", space: "health", spaceDomains: map[string]string{"health": WireDomainWork}, want: RecallPrivacyBlock},
		{name: "older hub omitting domain keeps legacy life-space fallback", space: "life-space", spaceDomains: nil, want: RecallPrivacyOwnerPrivate},
	}
	for _, tc := range privacyCases {
		t.Run("privacy/"+tc.name, func(t *testing.T) {
			got := ClassifyRecallPrivacy(RecallPrivacyInput{
				Domain:       WireDomainWork,
				OriginSpaces: []string{tc.space},
				SpaceDomains: tc.spaceDomains,
				Texts:        []string{"quarterly planning checklist"},
			})
			if got != tc.want {
				t.Fatalf("ClassifyRecallPrivacy(%q, %v) = %v, want %v", tc.space, tc.spaceDomains, got, tc.want)
			}
		})
	}

	// 2. HubPageWithContext reflects Hub-resolved SpaceDomains on wire Domain and track tags,
	// and preserves legacy fallback when SpaceDomains is nil.
	st := &store.State{Entries: map[string]*entry.Entry{
		"e-life-slug": {
			ID: "e-life-slug", Facet: entry.World, Status: entry.Stable,
			Domain: entry.Work, OriginSpace: "life-space",
			Text: "Review weekly milestone checklist.", ActiveDays: []string{"2026-12-20"}, Count: 2,
			Last: "2026-12-20", Updated: "2026-12-20T09:00:00Z",
		},
	}}
	resWork, _, err := HubPageWithContext(t.Context(), st, nil, nil, Params{
		Contribution: "memory", Limit: 20, Space: "life-space", Domain: WireDomainWork,
		SpaceDomains: map[string]string{"life-space": WireDomainWork},
		Views:        NewViewSet(),
	})
	if err != nil {
		t.Fatalf("HubPageWithContext work: %v", err)
	}
	if len(resWork.Entries) != 1 || resWork.Entries[0].Domain != WireDomainWork || slices.Contains(resWork.Entries[0].Subjects, TrackLife) {
		t.Fatalf("Hub work space_domain entries = %+v, want domain=work without track:life", resWork.Entries)
	}
	resLife, _, err := HubPageWithContext(t.Context(), st, nil, nil, Params{
		Contribution: "memory", Limit: 20, Space: "life-space", Domain: WireDomainLife,
		SpaceDomains: map[string]string{"life-space": WireDomainLife},
		Views:        NewViewSet(),
	})
	if err != nil {
		t.Fatalf("HubPageWithContext life: %v", err)
	}
	if len(resLife.Entries) != 1 || resLife.Entries[0].Domain != WireDomainLife {
		t.Fatalf("Hub life space_domain entries = %+v, want domain=life", resLife.Entries)
	}
	resLegacy, _, err := HubPageWithContext(t.Context(), st, nil, nil, Params{
		Contribution: "memory", Limit: 20,
		Views: NewViewSet(),
	})
	if err != nil {
		t.Fatalf("HubPageWithContext legacy: %v", err)
	}
	if len(resLegacy.Entries) != 1 || !slices.Contains(resLegacy.Entries[0].Subjects, TrackLife) {
		t.Fatalf("older hub omitting SpaceDomains entries = %+v, want legacy track:life tag", resLegacy.Entries)
	}
}
