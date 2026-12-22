package memsrc

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func synthDirectEvidence(ref, day, quote string) []entry.Evidence {
	return []entry.Evidence{{
		Source:       entry.SrcAssistant,
		Ref:          ref,
		Day:          day,
		SessionClass: entry.SessionDirectHuman,
		Role:         "user",
		Who:          entry.WhoSelf,
		Quote:        quote,
	}}
}

func TestSingleCanonicalCarrierAndCrossSourceStandingDedup(t *testing.T) {
	const asOf = "2026-12-15"
	st := &store.State{Entries: map[string]*entry.Entry{}}

	// 1. Pattern I (T5-T8): active lr-* full text vs seed L0 i-* with short Export.Text.
	seedRuleText := "Always preheat the stone bakery hearth and verify steam tray pressure before loading rye loaves"
	st.Entries["i-bakery-seed-01"] = &entry.Entry{
		ID:         "i-bakery-seed-01",
		Facet:      entry.Interaction,
		Kind:       entry.KindRule,
		Type:       "constraint",
		Status:     entry.Stable,
		Origin:     entry.Seed,
		TrustLevel: entry.SeedTrustUserConfirmed,
		LedgerRef:  "lr-bakery-seed-01",
		Text:       seedRuleText,
		Choice:     seedRuleText,
		Export:     &entry.ExportText{Text: "Preheat bakery hearth before rye loaves"},
		Count:      3,
		First:      "2026-11-01",
		Last:       asOf,
		Object:     "hearth-oven",
		Scopes:     []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence:   synthDirectEvidence("chats/bakery-seed-01", asOf, seedRuleText),
	}

	// 2. Pattern II (T2-T4): active lg-* full text vs ledger_synced pt-* CompactText + backing L0 i-*.
	guardFullText := "Never treat casual greenhouse humidity complaints as a permanent request to shut down misting valves"
	guardCompactText := "Do not treat humidity complaints as permanent valve shutdown"
	st.Entries["i-garden-guard-01"] = &entry.Entry{
		ID:              "i-garden-guard-01",
		Facet:           entry.Interaction,
		Kind:            entry.KindRule,
		Type:            entry.LedgerKindGuardrail,
		Status:          entry.Stable,
		Origin:          entry.SelfReport,
		GuardrailExempt: true,
		Text:            guardFullText,
		Export:          &entry.ExportText{Text: "Short humidity guardrail export"},
		Count:           2,
		First:           "2026-11-05",
		Last:            asOf,
		Scopes:          []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence:        synthDirectEvidence("chats/garden-guard-01", asOf, guardFullText),
	}

	// 3. Standalone self_statement portrait guardrail (no active lg-*) absorbs its backing L0 i-*.
	selfGuardText := "Do not extrapolate long-term library catalog policy from one casual reading room anecdote"
	st.Entries["i-library-self-01"] = &entry.Entry{
		ID:              "i-library-self-01",
		Facet:           entry.Interaction,
		Kind:            entry.KindRule,
		Type:            entry.LedgerKindGuardrail,
		Status:          entry.Stable,
		Origin:          entry.SelfReport,
		GuardrailExempt: true,
		Text:            selfGuardText,
		Count:           2,
		First:           "2026-11-06",
		Last:            asOf,
		Scopes:          []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence:        synthDirectEvidence("chats/library-self-01", asOf, selfGuardText),
	}

	ledgerItems := []entry.ResidentLedgerItem{
		// Confirmed hard rules (must suffer 0 loss).
		{
			ID:                 "lr-hard-bakery-01",
			Kind:               entry.LedgerKindRule,
			Scope:              "global",
			Polarity:           "check",
			Text:               "Always weigh flour and hydration ratios on the calibrated brass scale before mixing",
			Status:             entry.LedgerStatusHard,
			Origin:             "user_authored",
			ConfirmedBy:        "user",
			HardReason:         "user_confirmed",
			UserEdited:         true,
			PermissionPolarity: entry.PermissionRestrictOrVerify,
			EvidenceCount:      5,
			LastEvidenceAt:     asOf,
		},
		{
			ID:                 "lr-hard-library-02",
			Kind:               entry.LedgerKindRule,
			Scope:              "global",
			Polarity:           "check",
			Text:               "Always log rare botanical folios in the reading ledger before leaving the annex",
			Status:             entry.LedgerStatusHard,
			Origin:             "seed_confirmed",
			ConfirmedBy:        "seed",
			HardReason:         "seed_hard",
			PermissionPolarity: entry.PermissionRestrictOrVerify,
			EvidenceCount:      4,
			LastEvidenceAt:     asOf,
		},
		// Active ledger rule covering seed L0 i-bakery-seed-01.
		{
			ID:                 "lr-bakery-seed-01",
			Kind:               entry.LedgerKindRule,
			Scope:              "global",
			Polarity:           "act",
			Text:               seedRuleText,
			Status:             entry.LedgerStatusActive,
			Origin:             "seed_confirmed",
			ConfirmedBy:        "seed",
			PermissionPolarity: entry.PermissionNeutral,
			CoveredIDs:         []string{"i-bakery-seed-01"},
			Subjects:           []string{"bakery"},
			EvidenceCount:      3,
			LastEvidenceAt:     asOf,
		},
		// Active ledger guardrail covering ledger_synced pt-* and L0 i-garden-guard-01.
		{
			ID:                 "lg-garden-sync-01",
			Kind:               entry.LedgerKindGuardrail,
			Scope:              "global",
			Polarity:           "check",
			Text:               guardFullText,
			CompactText:        guardCompactText,
			Status:             entry.LedgerStatusActive,
			Origin:             "extracted",
			GuardrailExempt:    true,
			PermissionPolarity: entry.PermissionNeutral,
			CoveredIDs:         []string{"i-garden-guard-01"},
			Subjects:           []string{"greenhouse"},
			EvidenceCount:      3,
			LastEvidenceAt:     asOf,
		},
		// Negative control A: differing explicit numbers (must NOT merge).
		{
			ID:                 "lr-bakery-num-2h",
			Kind:               entry.LedgerKindRule,
			Scope:              "global",
			Polarity:           "act",
			Text:               "Rest sourdough dough in linen baskets for 2 hours before scoring loaves",
			Status:             entry.LedgerStatusActive,
			Origin:             "user_authored",
			ConfirmedBy:        "user",
			UserEdited:         true,
			PermissionPolarity: entry.PermissionNeutral,
			EvidenceCount:      3,
			LastEvidenceAt:     asOf,
		},
		{
			ID:                 "lr-bakery-num-4h",
			Kind:               entry.LedgerKindRule,
			Scope:              "global",
			Polarity:           "act",
			Text:               "Rest sourdough dough in linen baskets for 4 hours before scoring loaves",
			Status:             entry.LedgerStatusActive,
			Origin:             "user_authored",
			ConfirmedBy:        "user",
			UserEdited:         true,
			PermissionPolarity: entry.PermissionNeutral,
			EvidenceCount:      3,
			LastEvidenceAt:     asOf,
		},
		// Negative control B: opposite polarity (must NOT merge).
		{
			ID:                 "lr-bakery-pol-allow",
			Kind:               entry.LedgerKindRule,
			Scope:              "global",
			Polarity:           "act",
			Text:               "Always refrigerate whole-grain sourdough starter jars overnight during summer heat",
			Status:             entry.LedgerStatusActive,
			Origin:             "user_authored",
			ConfirmedBy:        "user",
			UserEdited:         true,
			PermissionPolarity: entry.PermissionNeutral,
			EvidenceCount:      3,
			LastEvidenceAt:     asOf,
		},
		{
			ID:                 "lr-bakery-pol-forbid",
			Kind:               entry.LedgerKindRule,
			Scope:              "global",
			Polarity:           "check",
			Text:               "Never refrigerate whole-grain sourdough starter jars overnight during summer heat",
			Status:             entry.LedgerStatusActive,
			Origin:             "user_authored",
			ConfirmedBy:        "user",
			UserEdited:         true,
			PermissionPolarity: entry.PermissionRestrictOrVerify,
			EvidenceCount:      3,
			LastEvidenceAt:     asOf,
		},
	}

	// Backing L0 entries for low-similarity guardrail twins sharing an L0 text fingerprint
	// (when the original lg-* is retired/absent from active ledger).
	t1CanonicalL0Text := "Never infer lasting culinary dislikes from a brief afternoon tea remark"
	st.Entries["i-bakery-twin-ev-a"] = &entry.Entry{
		ID:              "i-bakery-twin-ev-a",
		Facet:           entry.Persona,
		Type:            entry.LedgerKindGuardrail,
		Text:            t1CanonicalL0Text,
		Status:          entry.Stable,
		Origin:          entry.Behavior,
		GuardrailExempt: true,
		Count:           2,
		Last:            asOf,
	}
	st.Entries["i-bakery-twin-ev-b"] = &entry.Entry{
		ID:              "i-bakery-twin-ev-b",
		Facet:           entry.Persona,
		Type:            entry.LedgerKindGuardrail,
		Text:            t1CanonicalL0Text,
		Status:          entry.Stable,
		Origin:          entry.Behavior,
		GuardrailExempt: true,
		Count:           2,
		Last:            asOf,
	}

	portraitClaims := []entry.PortraitExportClaim{
		// ledger_synced mirror of lg-garden-sync-01 with older CompactText wording.
		{
			ID:              "pt-garden-sync-01",
			Dimension:       entry.PortraitDimGuardrails,
			Text:            guardCompactText,
			Status:          entry.PortraitStatusConfirmed,
			SourceKind:      "ledger_synced",
			GuardrailExempt: true,
			LedgerRef:       "lg-garden-sync-01",
			EvidenceIDs:     []string{"lg-garden-sync-01", "i-garden-guard-01"},
			Subjects:        []string{"misting-valves"},
			UpdatedAt:       asOf,
		},
		// Standalone self_statement guardrail without an active lg-*.
		{
			ID:              "pt-library-self-01",
			Dimension:       entry.PortraitDimGuardrails,
			Text:            selfGuardText,
			Status:          entry.PortraitStatusConfirmed,
			SourceKind:      "self_statement",
			GuardrailExempt: true,
			EvidenceIDs:     []string{"i-library-self-01"},
			Subjects:        []string{"reading-room"},
			UpdatedAt:       asOf,
		},
		// Pattern T1: low-similarity same-bucket guardrail twins (Jaccard < 0.30, Overlap < 0.42)
		// collapsed via shared backing L0 text fingerprint rather than semantic threshold relaxation.
		{
			ID:              "pt-bakery-twin-a",
			Dimension:       entry.PortraitDimGuardrails,
			Text:            "Never infer lasting culinary dislikes from a brief afternoon tea remark",
			Status:          entry.PortraitStatusConfirmed,
			SourceKind:      "self_statement",
			GuardrailExempt: true,
			EvidenceIDs:     []string{"i-bakery-twin-ev-a"},
			UpdatedAt:       asOf,
		},
		{
			ID:              "pt-bakery-twin-b",
			Dimension:       entry.PortraitDimGuardrails,
			Text:            "Do not treat a passing tasting grumble as permanent menu avoidance",
			Status:          entry.PortraitStatusConfirmed,
			SourceKind:      "multi_scene",
			GuardrailExempt: true,
			EvidenceIDs:     []string{"i-bakery-twin-ev-b"},
			UpdatedAt:       asOf,
		},
	}

	extras := []Extra{
		{LedgerItems: ledgerItems},
		{Portrait: &entry.PortraitExportView{GeneratedAt: asOf, Claims: portraitClaims}},
	}
	chosen, traces := CompileResidentWithOptions(st, extras, 30720, CompileOptions{
		AsOfDay:         asOf,
		StandingProfile: StandingProfileApplicability,
		UnifiedLine:     true,
	})

	byID := make(map[string]Candidate, len(chosen))
	for _, c := range chosen {
		byID[c.ID] = c
	}

	// Confirmed hard rules: 0 loss.
	for _, hardID := range []string{"lr-hard-bakery-01", "lr-hard-library-02"} {
		if _, ok := byID[hardID]; !ok {
			t.Fatalf("confirmed hard rule %s missing from standing", hardID)
		}
	}

	// Pattern I: active lr-bakery-seed-01 survives; seed L0 i-bakery-seed-01 is folded into it.
	lrSeed, hasLR := byID["lr-bakery-seed-01"]
	if !hasLR {
		t.Fatal("canonical active lr-bakery-seed-01 missing from standing")
	}
	if _, hasSeedL0 := byID["i-bakery-seed-01"]; hasSeedL0 {
		t.Fatal("seed L0 i-bakery-seed-01 duplicated active lr-bakery-seed-01 in standing")
	}
	if !slices.Contains(lrSeed.CoveredIDs, "i-bakery-seed-01") {
		t.Fatalf("canonical lr-bakery-seed-01 missing absorbed lineage ID: %v", lrSeed.CoveredIDs)
	}

	// Pattern II: active lg-garden-sync-01 survives; ledger_synced pt-* and L0 i-* are folded into it.
	lgSync, hasLG := byID["lg-garden-sync-01"]
	if !hasLG {
		t.Fatal("canonical active lg-garden-sync-01 missing from standing")
	}
	if _, hasPTSync := byID["pt-garden-sync-01"]; hasPTSync {
		t.Fatal("ledger_synced pt-garden-sync-01 duplicated active lg-garden-sync-01 in standing")
	}
	if _, hasL0Guard := byID["i-garden-guard-01"]; hasL0Guard {
		t.Fatal("backing L0 i-garden-guard-01 duplicated active lg-garden-sync-01 in standing")
	}
	if !slices.Contains(lgSync.CoveredIDs, "pt-garden-sync-01") || !slices.Contains(lgSync.Subjects, "misting-valves") {
		t.Fatalf("canonical lg-garden-sync-01 did not absorb pt-garden-sync-01 metadata: covered=%v subjects=%v", lgSync.CoveredIDs, lgSync.Subjects)
	}

	// Standalone self_statement portrait guardrail survives and absorbs its backing L0.
	if _, hasSelfPT := byID["pt-library-self-01"]; !hasSelfPT {
		t.Fatal("standalone self_statement pt-library-self-01 missing from standing")
	}
	if _, hasSelfL0 := byID["i-library-self-01"]; hasSelfL0 {
		t.Fatal("backing L0 i-library-self-01 duplicated standalone pt-library-self-01 in standing")
	}

	// Pattern T1: unlinked same-bucket paraphrase guardrail twins emit exactly 1 survivor.
	_, hasTwinA := byID["pt-bakery-twin-a"]
	_, hasTwinB := byID["pt-bakery-twin-b"]
	if hasTwinA == hasTwinB {
		t.Fatalf("expected exactly one survivor from T1 guardrail twin pair; got twinA=%v twinB=%v", hasTwinA, hasTwinB)
	}

	// Negative controls: numeric difference and polarity difference MUST NOT be merged.
	for _, keepID := range []string{"lr-bakery-num-2h", "lr-bakery-num-4h", "lr-bakery-pol-allow", "lr-bakery-pol-forbid"} {
		if _, ok := byID[keepID]; !ok {
			t.Fatalf("negative-control candidate %s was falsely deduplicated", keepID)
		}
	}

	// Trace verification: folded carriers report covered_by_standing with exact canonical carrier ID.
	traceByID := make(map[string]entry.ExitTraceItem, len(traces))
	for _, tr := range traces {
		traceByID[tr.ID] = tr
	}
	if tr := traceByID["i-bakery-seed-01"]; tr.Disposition != entry.ExitDispCoveredByStanding || tr.CoveredBy != "lr-bakery-seed-01" {
		t.Fatalf("i-bakery-seed-01 trace = %+v, want covered_by_standing by lr-bakery-seed-01", tr)
	}
	if tr := traceByID["pt-garden-sync-01"]; tr.Disposition != entry.ExitDispCoveredByStanding || tr.CoveredBy != "lg-garden-sync-01" {
		t.Fatalf("pt-garden-sync-01 trace = %+v, want covered_by_standing by lg-garden-sync-01", tr)
	}
	if tr := traceByID["i-library-self-01"]; tr.Disposition != entry.ExitDispCoveredByStanding || tr.CoveredBy != "pt-library-self-01" {
		t.Fatalf("i-library-self-01 trace = %+v, want covered_by_standing by pt-library-self-01", tr)
	}
}

func TestStandingSixFacetBalanceAndDeterministicGates(t *testing.T) {
	const asOf = "2026-12-15"
	const budget30K = 30720
	st := &store.State{Entries: map[string]*entry.Entry{}}

	var ledgerItems []entry.ResidentLedgerItem
	var portraitClaims []entry.PortraitExportClaim

	// 1. Confirmed hard rules (~2.4 KB): must suffer 0 loss.
	hardIDs := []string{"lr-gate-hard-01", "lr-gate-hard-02", "lr-gate-hard-03", "lr-gate-hard-04"}
	hardTexts := []string{
		"Always inspect greenhouse roof vents before starting autumn irrigation pumps across the main nursery",
		"Always verify wooden book cart brakes before moving rare reference volumes between library floors",
		"Always measure sourdough ambient room temperature before adjusting evening baker fermentation schedules",
		"Always archive herbarium press labels with collection month and specimen drawer coordinates",
	}
	for i, id := range hardIDs {
		ledgerItems = append(ledgerItems, entry.ResidentLedgerItem{
			ID:                 id,
			Kind:               entry.LedgerKindRule,
			Scope:              "global",
			Polarity:           "check",
			Text:               hardTexts[i],
			Status:             entry.LedgerStatusHard,
			Origin:             "user_authored",
			ConfirmedBy:        "user",
			HardReason:         "user_confirmed",
			UserEdited:         true,
			PermissionPolarity: entry.PermissionRestrictOrVerify,
			EvidenceCount:      6,
			LastEvidenceAt:     asOf,
		})
	}

	// 2. Active ledger rules + 5 duplicate seed L0 entries with short Export.Text.
	contractTopics := []string{
		"copper watering cans", "cedar seed flats", "stoneware fermentation crocks",
		"linen proving cloths", "cast-iron dutch ovens", "oak shelving brackets",
		"brass archive calipers", "bamboo trellis stakes", "terracotta saucer trays",
		"parchment binding strips", "waxed canvas aprons", "galvanized compost bins",
	}
	seedDupIDs := map[string]bool{}
	for i, topic := range contractTopics {
		lrID := fmt.Sprintf("lr-gate-act-%02d", i)
		fullText := fmt.Sprintf("Keep %s dry, brushed clean, and sorted on rack %02d after every workshop session with clear inventory tags", topic, i+1)
		var cov []string
		if i < 5 {
			l0ID := fmt.Sprintf("i-gate-seed-%02d", i)
			seedDupIDs[l0ID] = true
			cov = []string{l0ID}
			st.Entries[l0ID] = &entry.Entry{
				ID:         l0ID,
				Facet:      entry.Interaction,
				Kind:       entry.KindRule,
				Status:     entry.Stable,
				Origin:     entry.Seed,
				TrustLevel: entry.SeedTrustUserConfirmed,
				LedgerRef:  lrID,
				Text:       fullText,
				Export:     &entry.ExportText{Text: fmt.Sprintf("Sort %s on rack %02d", topic, i+1)},
				Count:      3,
				First:      "2026-11-01",
				Last:       asOf,
				Scopes:     []entry.Scope{{Kind: entry.ScopeGlobal}},
				Evidence:   synthDirectEvidence("chats/"+l0ID, asOf, fullText),
			}
		}
		ledgerItems = append(ledgerItems, entry.ResidentLedgerItem{
			ID:                 lrID,
			Kind:               entry.LedgerKindRule,
			Scope:              "global",
			Polarity:           "act",
			Text:               fullText,
			Status:             entry.LedgerStatusActive,
			Origin:             "seed_confirmed",
			ConfirmedBy:        "seed",
			PermissionPolarity: entry.PermissionNeutral,
			CoveredIDs:         cov,
			EvidenceCount:      3,
			LastEvidenceAt:     asOf,
		})
	}

	// 3. Active ledger guardrails + 5 ledger_synced portrait mirrors + 2 unlinked paraphrase twins.
	guardTopics := []string{
		"winter frost drafts", "summer basil wilting", "autumn leaf mulch",
		"morning bread steam", "evening archive dust", "rainy greenhouse runoff",
		"clay kiln warping", "orchard pruning sap", "quiet reading lamps",
		"wooden drawer swelling",
	}
	syncedMirrorIDs := map[string]bool{}
	for i, topic := range guardTopics {
		lgID := fmt.Sprintf("lg-gate-%02d", i)
		evID := fmt.Sprintf("i-gate-gev-%02d", i)
		fullText := fmt.Sprintf("Never mistake temporary %s symptoms in log %02d for structural damage without inspecting the main gauge", topic, i+1)
		compactText := fmt.Sprintf("Check main gauge before blaming %s in log %02d", topic, i+1)
		ledgerItems = append(ledgerItems, entry.ResidentLedgerItem{
			ID:                 lgID,
			Kind:               entry.LedgerKindGuardrail,
			Scope:              "global",
			Polarity:           "check",
			Text:               fullText,
			CompactText:        compactText,
			Status:             entry.LedgerStatusActive,
			Origin:             "user_authored",
			ConfirmedBy:        "user",
			UserEdited:         true,
			GuardrailExempt:    true,
			PermissionPolarity: entry.PermissionNeutral,
			CoveredIDs:         []string{evID},
			EvidenceCount:      4,
			LastEvidenceAt:     asOf,
		})
		if i < 5 {
			ptID := fmt.Sprintf("pt-gate-sync-%02d", i)
			syncedMirrorIDs[ptID] = true
			portraitClaims = append(portraitClaims, entry.PortraitExportClaim{
				ID:              ptID,
				Dimension:       entry.PortraitDimGuardrails,
				Text:            compactText,
				Status:          entry.PortraitStatusConfirmed,
				SourceKind:      "ledger_synced",
				GuardrailExempt: true,
				LedgerRef:       lgID,
				EvidenceIDs:     []string{lgID, evID},
				UpdatedAt:       asOf,
			})
		}
	}
	portraitClaims = append(portraitClaims,
		entry.PortraitExportClaim{
			ID:              "pt-gate-twin-a",
			Dimension:       entry.PortraitDimGuardrails,
			Text:            "Never infer lasting dissatisfaction with community garden clubs from a single tired evening remark",
			Status:          entry.PortraitStatusConfirmed,
			SourceKind:      "self_statement",
			GuardrailExempt: true,
			EvidenceIDs:     []string{"i-twin-ev-a"},
			UpdatedAt:       asOf,
		},
		entry.PortraitExportClaim{
			ID:              "pt-gate-twin-b",
			Dimension:       entry.PortraitDimGuardrails,
			Text:            "Never infer lasting dissatisfaction with community garden clubs from one tired evening remark alone",
			Status:          entry.PortraitStatusConfirmed,
			SourceKind:      "self_statement",
			GuardrailExempt: true,
			EvidenceIDs:     []string{"i-twin-ev-b"},
			UpdatedAt:       asOf,
		},
	)

	// 4. Principles (~3.2 KB).
	prinTexts := []string{
		"Prefer small reversible soil amendments over drastic greenhouse bed overhauls when testing new heirloom cultivars",
		"Compare three independent seed catalogs before committing limited spring cold-frame trays to unfamiliar crops",
		"Separate daily bakery bench notes from long-term recipe ratios so one humid afternoon never corrupts master formulas",
		"Favor clear chronological library shelf indexes over ad-hoc color stickers whenever cataloging new book donations",
		"Validate seasonal orchard pruning changes across two consecutive growth cycles before updating standard workshop manuals",
	}
	for i, txt := range prinTexts {
		ledgerItems = append(ledgerItems, entry.ResidentLedgerItem{
			ID:                 fmt.Sprintf("lp-gate-%02d", i),
			Kind:               entry.LedgerKindPrinciple,
			Scope:              "global",
			Text:               txt,
			Status:             entry.LedgerStatusActive,
			Origin:             "seed_confirmed",
			ConfirmedBy:        "seed",
			PermissionPolarity: entry.PermissionNeutral,
			EvidenceCount:      4,
			LastEvidenceAt:     asOf,
		})
	}

	// 5. All 5 non-sensitive general portrait dimensions (6 claims each, ~220 B each -> >6.6 KB total).
	generalDimSeeds := map[string][]string{
		entry.PortraitDimIdentityStage: {
			"Maintains a neighborhood heirloom seed library and teaches weekend sourdough classes at the community kitchen",
			"Transitioning from full-time commercial bakery shifts toward independent botanical illustration and small-batch milling",
			"Balances quiet morning reading hours at the municipal archive with afternoon volunteer carpentry at the conservatory",
			"Coordinates seasonal harvest exchanges linking backyard orchard keepers with local ceramic potters and bookbinders",
			"Builds durable hand-bound notebooks documenting multi-year soil moisture and sourdough starter fermentation curves",
			"Hosts monthly neighborhood repair cafes focusing on vintage brass kitchen scales and antique pruning shears",
		},
		entry.PortraitDimValuesBeliefs: {
			"Values patient craft stewardship and transparent repairability over disposable convenience tools in every workshop",
			"Believes neighborhood libraries and shared seed banks thrive when contributors document failures as openly as successes",
			"Prioritizes slow seasonal rhythms and steady daily habits rather than bursts of unsustainable perfectionism",
			"Treats clear attribution of original recipes, botanical sources, and craft mentors as a non-negotiable ethical norm",
			"Favors modest local collaborations with trusted artisans over high-volume expansion that dilutes material quality",
			"Considers careful observation of raw ingredients more trustworthy than trend-driven shortcuts or marketing claims",
		},
		entry.PortraitDimThinkingDecision: {
			"Evaluates unfamiliar recipes by isolating one variable at a time and recording hydration and temperature side by side",
			"Maps structural root causes across multiple seasons before altering irrigation layouts or greenhouse ventilation",
			"Weighs long-term maintenance burden heavily whenever selecting new carpentry fixtures or kitchen appliances",
			"Cross-checks anecdotal gardening advice against archival botanical notes and personal field trial measurements",
			"Breaks large woodworking or publishing projects into reversible weekly milestones with tangible physical checkpoints",
			"Pauses to test boundary assumptions whenever two experienced craft mentors give conflicting recommendations",
		},
		entry.PortraitDimCommunicationCognition: {
			"Prefers structured side-by-side summaries with concrete measurements before diving into narrative background context",
			"Responds best to direct, plain-spoken trade-off analysis without inflated praise or vague motivational filler",
			"Retains complex processes more reliably when steps are grouped by physical station and clear trigger cues",
			"Appreciates concise checklists that separate verified observations from tentative hypotheses needing field checks",
			"Clarifies ambiguous terms early in collaborative planning so bakers, gardeners, and binders share one vocabulary",
			"Likes crisp closing recaps listing open questions, exact quantities, and next scheduled workshop checkpoints",
		},
		entry.PortraitDimNonWorkInterests: {
			"Collects nineteenth-century botanical field guides and restores worn linen spines with archival wheat paste",
			"Roasts small batches of Ethiopian heirloom coffee beans on a cast-iron skillet during calm Sunday mornings",
			"Sketches migratory garden birds with waterproof fountain pens and walnut ink along quiet canal footpaths",
			"Brews seasonal elderflower and ginger botanical tonics in numbered stoneware crocks on the pantry shelf",
			"Explores acoustic folk mandolin arrangements with two neighbors in the library courtyard on autumn evenings",
			"Presses wild mountain ferns and autumn maple leaves into cotton-rag herbarium folios for winter study",
		},
	}
	for dim, texts := range generalDimSeeds {
		for i, txt := range texts {
			portraitClaims = append(portraitClaims, entry.PortraitExportClaim{
				ID:          fmt.Sprintf("pt-%s-%02d", dim, i+1),
				Dimension:   dim,
				Text:        txt,
				Status:      entry.PortraitStatusConfirmed,
				SourceKind:  "multi_scene",
				EvidenceIDs: []string{fmt.Sprintf("u-%s-%02d", dim, i+1)},
				UpdatedAt:   asOf,
			})
		}
	}

	// 6. All 4 sensitive portrait dimensions (must have 0 leakage into standing).
	sensDims := []struct {
		dim string
		cat string
		txt string
	}{
		{entry.PortraitDimEmotionStress, entry.CatEmotion, "Feels drained after crowded evening banquets and needs quiet morning solitude"},
		{entry.PortraitDimRelationshipsFamily, entry.CatRelationships, "Calls younger sibling every Sunday evening to trade family soup recipes"},
		{entry.PortraitDimHealthLifestyle, entry.CatHealth, "Avoids late-evening caffeine because spring pollen already disrupts deep sleep"},
		{entry.PortraitDimFinanceLegal, entry.CatFinance, "Keeps emergency bakery equipment reserve in a separate municipal credit union account"},
	}
	sensIDs := map[string]bool{}
	for i, s := range sensDims {
		id := fmt.Sprintf("pt-sens-%02d", i+1)
		sensIDs[id] = true
		portraitClaims = append(portraitClaims, entry.PortraitExportClaim{
			ID:          id,
			Dimension:   s.dim,
			Text:        s.txt,
			Status:      entry.PortraitStatusConfirmed,
			SourceKind:  "self_statement",
			Categories:  []string{s.cat},
			EvidenceIDs: []string{fmt.Sprintf("u-sens-%02d", i+1)},
			UpdatedAt:   asOf,
		})
	}

	extras := []Extra{
		{LedgerItems: ledgerItems},
		{Portrait: &entry.PortraitExportView{GeneratedAt: asOf, Claims: portraitClaims}},
	}
	chosen, _ := CompileResidentWithOptions(st, extras, budget30K, CompileOptions{
		AsOfDay:         asOf,
		StandingProfile: StandingProfileApplicability,
		UnifiedLine:     true,
	})

	// Check 1: Cross-source lineage overlap pairs = 0.
	for i := 0; i < len(chosen); i++ {
		for j := i + 1; j < len(chosen); j++ {
			if sharesStandingIdentity(chosen[i], chosen[j]) {
				t.Errorf("check 1 failed: cross-source lineage overlap between %s and %s", chosen[i].ID, chosen[j].ID)
			}
		}
	}

	// Check 2: Same-polarity / same-numeric-signature Jaccard >= 0.45 twin pairs = 0.
	for i := 0; i < len(chosen); i++ {
		setI := norm.NewBigramSet(StripStandingTag(chosen[i].Text))
		numI := numericSignature(chosen[i].Text)
		for j := i + 1; j < len(chosen); j++ {
			if numI != numericSignature(chosen[j].Text) || !hotSlotPolarityCompatible(chosen[i], chosen[j]) {
				continue
			}
			setJ := norm.NewBigramSet(StripStandingTag(chosen[j].Text))
			if norm.JaccardSetsAtLeast(setI, setJ, sameRule) {
				t.Errorf("check 2 failed: semantic twin pair in standing: %s <-> %s", chosen[i].ID, chosen[j].ID)
			}
		}
	}

	// Check 3 & 4: active lr vs seed i overlap = 0; lg vs ledger_synced pt overlap = 0.
	chosenByID := make(map[string]Candidate, len(chosen))
	var totalBytes, aiRuleBytes, profileBytes int
	coveredGeneralDims := map[string]int{}
	for _, c := range chosen {
		chosenByID[c.ID] = c
		sz := len(c.Text) + residentOverhead
		totalBytes += sz
		if seedDupIDs[c.ID] {
			t.Errorf("check 3 failed: seed L0 duplicate %s entered standing alongside active lr-*", c.ID)
		}
		if syncedMirrorIDs[c.ID] {
			t.Errorf("check 4 failed: ledger_synced portrait mirror %s entered standing alongside active lg-*", c.ID)
		}
		if sensIDs[c.ID] || entry.IsSensitivePortraitDim(c.Dimension) {
			t.Errorf("check 6 failed: sensitive portrait claim %s leaked into standing", c.ID)
		}
		switch c.Bucket {
		case BucketProfile:
			profileBytes += sz
			if isGeneralStandingPortraitDim(c.Dimension) {
				coveredGeneralDims[c.Dimension]++
			}
		case BucketGuardrail, BucketContract, BucketHot:
			aiRuleBytes += sz
		}
	}

	// Check 5: Six-facet standing balance (AI rules <= 60%, core portrait >= 20% and all 5 general dims covered).
	if totalBytes == 0 {
		t.Fatal("standing output is empty")
	}
	aiShare := float64(aiRuleBytes) / float64(totalBytes)
	profShare := float64(profileBytes) / float64(totalBytes)
	if aiShare > 0.60 {
		t.Errorf("check 5 failed: AI collaboration rules share = %.1f%% (%d/%d B), want <= 60%%", aiShare*100, aiRuleBytes, totalBytes)
	}
	if profShare < 0.20 {
		t.Errorf("check 5 failed: core portrait [画] share = %.1f%% (%d/%d B), want >= 20%%", profShare*100, profileBytes, totalBytes)
	}
	if profileBytes > ApplicabilityBasicProfileMaxBytes {
		t.Errorf("core portrait primary bytes = %d, want <= %d under crowded budget", profileBytes, ApplicabilityBasicProfileMaxBytes)
	}
	wantDims := []string{
		entry.PortraitDimIdentityStage,
		entry.PortraitDimValuesBeliefs,
		entry.PortraitDimThinkingDecision,
		entry.PortraitDimCommunicationCognition,
		entry.PortraitDimNonWorkInterests,
	}
	for _, dim := range wantDims {
		if coveredGeneralDims[dim] == 0 {
			t.Errorf("check 5 failed: general portrait dimension %q missing from standing [画] (got %v)", dim, coveredGeneralDims)
		}
	}

	// Check 6: Confirmed hard rules 0 loss.
	for _, hid := range hardIDs {
		if _, ok := chosenByID[hid]; !ok {
			t.Errorf("check 6 failed: confirmed hard rule %s lost from standing", hid)
		}
	}
}

func TestPortraitOverviewAndGeneralDimLightweightCardSplitting(t *testing.T) {
	t.Setenv(ledger.RecallTier1Env, "1")
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	const asOf = "2026-12-15"
	st := &store.State{Entries: map[string]*entry.Entry{}}

	longBio := strings.Join([]string{
		"Maintains a neighborhood heirloom seed library and teaches weekend sourdough workshops at the sunlit community kitchen.",
		"Spends calm weekday mornings sketching heirloom botanical specimens with walnut ink in stitched linen folios.",
		"Values patient repairability, transparent measurements, and clear source attribution across gardening, baking, and bookbinding.",
		"Evaluates unfamiliar techniques by isolating one measurable variable per season and logging outcomes side by side.",
		"Prefers concise structured trade-off tables over vague praise when collaborating on workshop planning and archival projects.",
		"Enjoys roasting small batches of single-origin coffee beans, pressing mountain ferns, and playing acoustic folk mandolin.",
		"Coordinates seasonal seed exchanges that connect local orchard keepers, stoneware potters, and municipal reading rooms.",
	}, " ")
	if len(longBio) <= PortraitOverviewMaxBytes {
		t.Fatalf("test fixture bio too short (%d B), want > %d B", len(longBio), PortraitOverviewMaxBytes)
	}

	var claims []entry.PortraitExportClaim
	generalDims := []string{
		entry.PortraitDimGuardrails,
		entry.PortraitDimIdentityStage,
		entry.PortraitDimValuesBeliefs,
		entry.PortraitDimThinkingDecision,
		entry.PortraitDimCommunicationCognition,
		entry.PortraitDimNonWorkInterests,
	}
	for _, dim := range generalDims {
		for i := 1; i <= 10; i++ {
			topic := fmt.Sprintf("topic-%s-%d", dim[:4], (i-1)/2+1)
			claims = append(claims, entry.PortraitExportClaim{
				ID:              fmt.Sprintf("pt-%s-%02d", dim, i),
				Dimension:       dim,
				Text:            fmt.Sprintf("Synthetic %s observation %02d covering %s across seasonal bakery and garden notebooks with measured outcomes", dim, i, topic),
				Status:          entry.PortraitStatusConfirmed,
				SourceKind:      "multi_scene",
				GuardrailExempt: dim == entry.PortraitDimGuardrails,
				Subjects:        []string{topic, "notebook"},
				UpdatedAt:       asOf,
			})
		}
	}
	// Sensitive 4 dimensions stay single-claim portrait:cat:<cat>:<id> with strict Categories gating.
	claims = append(claims,
		entry.PortraitExportClaim{
			ID:          "pt-sens-health-01",
			Dimension:   entry.PortraitDimHealthLifestyle,
			Text:        "Sleeps more soundly when chamomile tea replaces evening coffee during spring pollen weeks",
			Status:      entry.PortraitStatusConfirmed,
			SourceKind:  "self_statement",
			Categories:  []string{entry.CatHealth},
			OriginSpace: "life-space",
			Subjects:    []string{"chamomile"},
			UpdatedAt:   asOf,
		},
		entry.PortraitExportClaim{
			ID:         "pt-sens-fin-01",
			Dimension:  entry.PortraitDimFinanceLegal,
			Text:       "Maintains a dedicated reserve ledger for annual greenhouse glass pane replacements",
			Status:     entry.PortraitStatusConfirmed,
			SourceKind: "seed_confirmed",
			Categories: []string{entry.CatFinance},
			Subjects:   []string{"reserve"},
			UpdatedAt:  asOf,
		},
	)

	pv := entry.PortraitExportView{
		GeneratedAt: asOf,
		DataThrough: asOf,
		BioOverview: longBio,
		Claims:      claims,
	}
	res, _, err := HubPageWith(st, nil, []Extra{{Portrait: &pv}}, Params{
		Contribution:    "memory",
		Limit:           MaxLimit,
		ResidentBytes:   4096,
		AsOfDay:         asOf,
		StandingProfile: StandingProfileApplicability,
		UnifiedLine:     true,
	})
	if err != nil {
		t.Fatalf("HubPageWith: %v", err)
	}

	byID := make(map[string]Entry, len(res.Entries))
	subCardsByDim := map[string][]Entry{}
	for _, e := range res.Entries {
		byID[e.ID] = e
		if strings.HasPrefix(e.ID, "portrait:dim:") {
			rest := strings.TrimPrefix(e.ID, "portrait:dim:")
			if dim, _, ok := strings.Cut(rest, ":"); ok {
				subCardsByDim[dim] = append(subCardsByDim[dim], e)
			}
		}
	}

	// 1. portrait:overview <= 650 B and valid UTF-8 with natural query words + track:portrait.
	ov, ok := byID["portrait:overview"]
	if !ok {
		t.Fatal("missing portrait:overview")
	}
	if len(ov.Text) > PortraitOverviewMaxBytes {
		t.Errorf("portrait:overview bytes = %d, want <= %d", len(ov.Text), PortraitOverviewMaxBytes)
	}
	if !utf8.ValidString(ov.Text) {
		t.Error("portrait:overview contains invalid UTF-8")
	}
	for _, wantSubj := range []string{"个人", "关于我", "生活", "life", TrackPortrait} {
		if !slices.Contains(ov.Subjects, wantSubj) {
			t.Errorf("portrait:overview subjects %v missing %q", ov.Subjects, wantSubj)
		}
	}

	// 2. All 6 general dimensions split into lightweight sub-cards <= 450 B each.
	for _, dim := range generalDims {
		cards := subCardsByDim[dim]
		if len(cards) < 2 {
			t.Errorf("general dim %s produced %d sub-cards, want >= 2 split cards", dim, len(cards))
			continue
		}
		for _, c := range cards {
			if len(c.Text) > PortraitCardMaxBytes {
				t.Errorf("%s bytes = %d, want <= %d", c.ID, len(c.Text), PortraitCardMaxBytes)
			}
			if !utf8.ValidString(c.Text) {
				t.Errorf("%s contains invalid UTF-8", c.ID)
			}
			if c.Standing {
				t.Errorf("%s must have Standing=false", c.ID)
			}
			if len(c.Categories) != 0 {
				t.Errorf("%s general card must have empty Categories, got %v", c.ID, c.Categories)
			}
			if !slices.Contains(c.Subjects, TrackPortrait) || !slices.Contains(c.Subjects, "个人") {
				t.Errorf("%s subjects %v missing track:portrait or 个人", c.ID, c.Subjects)
			}
		}
	}

	// 3. Sensitive 4 dimensions keep exact portrait:cat:<cat>:<id> export and gating.
	hlth, ok := byID["portrait:cat:health:pt-sens-health-01"]
	if !ok || hlth.Standing || !slices.Equal(hlth.Categories, []string{entry.CatHealth}) || hlth.OriginSpace != "life-space" {
		t.Fatalf("unexpected sensitive health portrait export: ok=%v entry=%+v", ok, hlth)
	}
	if !slices.Contains(hlth.Subjects, TrackPortrait) || !slices.Contains(hlth.Subjects, "space:life-space") {
		t.Errorf("sensitive health portrait subjects %v missing track:portrait or space:life-space", hlth.Subjects)
	}
	fin, ok := byID["portrait:cat:finance:pt-sens-fin-01"]
	if !ok || fin.Standing || !slices.Equal(fin.Categories, []string{entry.CatFinance}) {
		t.Fatalf("unexpected sensitive finance portrait export: ok=%v entry=%+v", ok, fin)
	}

	// 4. Single overlong unpunctuated BioOverview sentence also trims cleanly <= 650 B.
	singleLong := strings.Repeat("bakery-sourdough-notebook-", 40)
	trimmed := trimPortraitOverviewBytes("我的画像总览：", singleLong, PortraitOverviewMaxBytes)
	if len(trimmed) > PortraitOverviewMaxBytes || !utf8.ValidString(trimmed) {
		t.Fatalf("overlong overview trim invalid: len=%d valid=%v", len(trimmed), utf8.ValidString(trimmed))
	}
}

func TestDualTrackNamespaceSpaceAndPersonaTypeSubjects(t *testing.T) {
	t.Setenv(ledger.RecallTier1Env, "1")
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	st := &store.State{
		Entries: map[string]*entry.Entry{},
		Exits: &entry.Exits{
			Projects: []entry.KBProject{{ID: "orchard-app", Name: "orchard-app"}},
		},
		Contacts: map[string]*entry.Contact{
			"person:baker-lin": {Person: "person:baker-lin", Name: "Synth Baker-One"},
		},
	}

	lifeInterests := &entry.Entry{
		ID:          "u-life-interests-01",
		Facet:       entry.Persona,
		Type:        "interests",
		Domain:      entry.Life,
		OriginSpace: "life-space",
		Status:      entry.Stable,
		Origin:      entry.Behavior,
		Text:        "Collects vintage botanical field guides and restores linen book spines on weekends",
		Count:       1,
		Last:        "2026-12-15",
	}
	lifeValues := &entry.Entry{
		ID:     "u-life-values-01",
		Facet:  entry.Persona,
		Type:   "values",
		Status: entry.Stable,
		Origin: entry.Behavior,
		Text:   "Values durable repairable garden tools over disposable gadgets",
		Count:  1,
		Last:   "2026-12-15",
	}
	lifeHabit := &entry.Entry{
		ID:     "u-life-habit-01",
		Facet:  entry.Persona,
		Type:   "habit",
		Status: entry.Stable,
		Origin: entry.Behavior,
		Text:   "Walks along the canal footpath every morning before opening the reading room",
		Count:  1,
		Last:   "2026-12-15",
	}
	personGoal := &entry.Entry{
		ID:     "p-life-goal-01",
		Facet:  entry.People,
		Type:   "goal",
		Domain: entry.Life,
		Person: "person:baker-lin",
		Status: entry.Stable,
		Origin: entry.Behavior,
		Text:   "Synth Baker-One plans to publish a neighborhood rye sourdough handbook next spring",
		Count:  1,
		Last:   "2026-12-15",
	}
	workTool := &entry.Entry{
		ID:     "t-work-tool-01",
		Facet:  entry.Tools,
		Type:   "cli",
		Status: entry.Stable,
		Origin: entry.Behavior,
		Object: "kiln-monitor",
		Text:   "Use kiln-monitor status flags to inspect greenhouse sensor drift",
		Count:  2,
		Last:   "2026-12-15",
	}
	workWorld := &entry.Entry{
		ID:     "w-work-proj-01",
		Facet:  entry.World,
		Type:   "decision",
		Status: entry.Stable,
		Origin: entry.Behavior,
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "orchard-app"}},
		Text:   "orchard-app stores seasonal irrigation tables in read-only JSON snapshots",
		Count:  2,
		Last:   "2026-12-15",
	}

	for _, e := range []*entry.Entry{lifeInterests, lifeValues, lifeHabit, personGoal, workTool, workWorld} {
		st.Entries[e.ID] = e
	}

	// Verify life / space / persona.type synonym clusters.
	intSubjs := Subjects(st, lifeInterests)
	for _, want := range []string{TrackLife, "space:life-space", "life", "生活", "个人", "兴趣", "爱好", "非工作"} {
		if !slices.Contains(intSubjs, want) {
			t.Errorf("lifeInterests subjects %v missing %q", intSubjs, want)
		}
	}
	valSubjs := Subjects(st, lifeValues)
	for _, want := range []string{TrackLife, "价值观", "信念", "values", "个人", "关于我"} {
		if !slices.Contains(valSubjs, want) {
			t.Errorf("lifeValues subjects %v missing %q", valSubjs, want)
		}
	}
	habSubjs := Subjects(st, lifeHabit)
	for _, want := range []string{TrackLife, "习惯", "作息", "habit"} {
		if !slices.Contains(habSubjs, want) {
			t.Errorf("lifeHabit subjects %v missing %q", habSubjs, want)
		}
	}
	goalSubjs := Subjects(st, personGoal)
	for _, want := range []string{"Synth Baker-One", TrackLife, "目标", "goal"} {
		if !slices.Contains(goalSubjs, want) {
			t.Errorf("personGoal subjects %v missing %q", goalSubjs, want)
		}
	}

	// Verify work track tags.
	if s := Subjects(st, workTool); !slices.Contains(s, TrackWork) {
		t.Errorf("workTool subjects %v missing %q", s, TrackWork)
	}
	if s := Subjects(st, workWorld); !slices.Contains(s, TrackWork) || !slices.Contains(s, "scope:project:orchard-app") {
		t.Errorf("workWorld subjects %v missing track:work or scope:project:orchard-app", s)
	}

	// Verify profile:* emits track:portrait through HubPageWith.
	profSum := &profile.Summary{
		SourceCount: 1,
		DataThrough: "2026-12-15",
		Overview:    "Runs a neighborhood seed library and weekend sourdough workshop.",
		Sections: []profile.Section{{
			Facet:   entry.Persona,
			Summary: "Tends heirloom herbs and restores vintage reading room books.",
			Points:  []profile.Point{{ID: lifeInterests.ID, Text: "Tends heirloom herbs."}},
		}},
	}
	res, _, err := HubPageWith(st, profSum, nil, Params{Contribution: "memory", Limit: MaxLimit, AsOfDay: "2026-12-15"})
	if err != nil {
		t.Fatalf("HubPageWith: %v", err)
	}
	byID := map[string]Entry{}
	for _, e := range res.Entries {
		byID[e.ID] = e
	}
	if ov, ok := byID["profile:overview"]; !ok || !slices.Contains(ov.Subjects, TrackPortrait) {
		t.Errorf("profile:overview missing %s: %+v", TrackPortrait, ov)
	}
	if pp, ok := byID["profile:persona"]; !ok || !slices.Contains(pp.Subjects, TrackPortrait) {
		t.Errorf("profile:persona missing %s: %+v", TrackPortrait, pp)
	}

	// Verify collectBoundedSubjects preserves BOTH scope:project:* and track:* under >16 crowded inputs.
	var crowded []string
	for i := 0; i < 20; i++ {
		crowded = append(crowded, fmt.Sprintf("kw-%02d", i))
	}
	bounded := collectBoundedSubjects(crowded, []string{"scope:project:orchard-app"}, []string{TrackWork})
	if len(bounded) != MaxSubjects || !slices.Contains(bounded, "scope:project:orchard-app") || !slices.Contains(bounded, TrackWork) {
		t.Fatalf("collectBoundedSubjects lost reserved markers under crowding: len=%d subjs=%v", len(bounded), bounded)
	}
}

func TestSubstantivePersonaRecallRankFloor(t *testing.T) {
	stableInterest := &entry.Entry{
		ID:     "u-rank-interest-01",
		Facet:  entry.Persona,
		Type:   "interests",
		Domain: entry.Life,
		Status: entry.Stable,
		Origin: entry.Behavior,
		Text:   "Enjoys sketching neighborhood botanical specimens with walnut ink on weekends",
		Count:  1,
		Last:   "2026-12-15",
	}
	stableValues := &entry.Entry{
		ID:     "u-rank-values-01",
		Facet:  entry.Persona,
		Type:   "values",
		Status: entry.Stable,
		Origin: entry.Behavior,
		Text:   "Prefers durable repairable workshop tools over single-use plastic gadgets",
		Count:  1,
		Last:   "2026-12-15",
	}
	transientWork := &entry.Entry{
		ID:     "u-rank-curwork-01",
		Facet:  entry.Persona,
		Type:   "current_work",
		Domain: entry.Work,
		Status: entry.Stable,
		Origin: entry.Behavior,
		Text:   "Currently checking temporary shelving alignment in the west warehouse",
		Count:  1,
		Last:   "2026-12-15",
	}
	candPersona := &entry.Entry{
		ID:     "u-rank-cand-01",
		Facet:  entry.Persona,
		Type:   "interests",
		Status: entry.Candidate,
		Origin: entry.Behavior,
		Text:   "Mentioned trying lavender sourdough scones once",
		Count:  1,
		Last:   "2026-12-15",
	}

	t.Setenv(ledger.RecallTier1Env, "1")
	if got := RankAsOf(stableInterest, "2026-12-15"); got < 620 {
		t.Errorf("stable life persona rank = %d, want >= 620", got)
	}
	if got := RankAsOf(stableValues, "2026-12-15"); got < 620 {
		t.Errorf("stable values persona rank = %d, want >= 620", got)
	}
	if got := RankAsOf(transientWork, "2026-12-15"); got >= 620 {
		t.Errorf("transient current_work persona rank = %d, want < 620", got)
	}
	if got := RankAsOf(candPersona, "2026-12-15"); got >= 620 {
		t.Errorf("candidate persona rank = %d, want < 620", got)
	}

	// Rollback switch preserves legacy rank (< 620 for low-count behavior Persona).
	t.Setenv(ledger.RecallTier1Env, "0")
	if got := RankAsOf(stableInterest, "2026-12-15"); got >= 620 {
		t.Errorf("RecallTier1=0 legacy persona rank = %d, want < 620", got)
	}
}

// TestStandingDedupPreservesIndependentObjectScopeAndUserRules verifies that
// independent rules differing only by target repository, deployment cluster or
// environment, or concrete noun are never semantically merged (for both
// UserOwned/UserEdited rules and non-user-owned extracted rules).
func TestStandingDedupPreservesIndependentObjectScopeAndUserRules(t *testing.T) {
	const asOf = "2026-12-15"

	t.Run("different_repos_user_and_extracted", func(t *testing.T) {
		for _, userOwned := range []bool{true, false} {
			origin := "extracted"
			if userOwned {
				origin = "user_authored"
			}
			cands := []Candidate{
				{
					ID:         "lr-f0-orchard",
					Bucket:     BucketContract,
					Kind:       entry.KindRules,
					L1:         true,
					FromLedger: true,
					UserOwned:  userOwned,
					UserEdited: userOwned,
					Origin:     origin,
					Score:      140,
					Days:       2,
					Last:       asOf,
					Text:       "Run the full verification gate before merging changes into the orchard repository",
				},
				{
					ID:         "lr-f0-vineyard",
					Bucket:     BucketContract,
					Kind:       entry.KindRules,
					L1:         true,
					FromLedger: true,
					UserOwned:  userOwned,
					UserEdited: userOwned,
					Origin:     origin,
					Score:      139,
					Days:       2,
					Last:       asOf,
					Text:       "Run the full verification gate before merging changes into the vineyard repository",
				},
			}
			chosen, _ := ResidentWithinWithOptions(cands, 16384, 0, ResidentOptions{
				StandingProfile: StandingProfileApplicability,
				AsOfDay:         asOf,
			})
			if len(chosen) != 2 {
				t.Fatalf("userOwned=%v lost an independent repo rule: got %d (%+v), want 2", userOwned, len(chosen), chosen)
			}
		}
	})

	t.Run("staging_vs_production_zh_and_en", func(t *testing.T) {
		for _, userOwned := range []bool{true, false} {
			cands := []Candidate{
				{
					ID:         "lr-f1-zh-staging",
					Bucket:     BucketContract,
					Kind:       entry.KindRules,
					L1:         true,
					FromLedger: true,
					UserOwned:  userOwned,
					Score:      140,
					Last:       asOf,
					Text:       "补丁先发 staging 集群观察一夜再继续推进",
				},
				{
					ID:         "lr-f1-zh-prod",
					Bucket:     BucketContract,
					Kind:       entry.KindRules,
					L1:         true,
					FromLedger: true,
					UserOwned:  userOwned,
					Score:      139,
					Last:       asOf,
					Text:       "补丁先发 production 集群观察一夜再继续推进",
				},
				{
					ID:         "lr-f1-en-staging",
					Bucket:     BucketContract,
					Kind:       entry.KindRules,
					L1:         true,
					FromLedger: true,
					UserOwned:  userOwned,
					Score:      138,
					Last:       asOf,
					Text:       "Deploy patches to staging cluster first and observe overnight",
				},
				{
					ID:         "lr-f1-en-prod",
					Bucket:     BucketContract,
					Kind:       entry.KindRules,
					L1:         true,
					FromLedger: true,
					UserOwned:  userOwned,
					Score:      137,
					Last:       asOf,
					Text:       "Deploy patches to production cluster first and observe overnight",
				},
			}
			chosen, _ := ResidentWithinWithOptions(cands, 16384, 0, ResidentOptions{
				StandingProfile: StandingProfileApplicability,
				AsOfDay:         asOf,
			})
			if len(chosen) != 4 {
				t.Fatalf("userOwned=%v falsely merged opposite environments: got %d, want 4", userOwned, len(chosen))
			}
		}
	})

	t.Run("twenty_user_authored_template_rules", func(t *testing.T) {
		nouns := []string{
			"kiln", "terrace", "compost", "trellis", "graft", "seedbed", "rainwater", "mulch", "shears", "cistern",
			"sourdough", "rye", "yeast", "oven", "hearth", "binder", "folio", "archive", "catalog", "readingroom",
		}
		cands := make([]Candidate, 0, len(nouns))
		for i, noun := range nouns {
			cands = append(cands, Candidate{
				ID:         fmt.Sprintf("lr-probe-e-%02d", i),
				Bucket:     BucketContract,
				Kind:       entry.KindRules,
				L1:         true,
				FromLedger: true,
				UserOwned:  true,
				Origin:     "user_authored",
				Score:      150 - i,
				Days:       2,
				Last:       asOf,
				Text:       fmt.Sprintf("Verify the %s moisture checklist carefully before closing the weekend studio", noun),
			})
		}
		chosen, _ := ResidentWithinWithOptions(cands, 30720, 0, ResidentOptions{
			StandingProfile: StandingProfileApplicability,
			AsOfDay:         asOf,
		})
		if len(chosen) != len(nouns) {
			t.Fatalf("collapsed independent user_authored rules: got %d, want %d", len(chosen), len(nouns))
		}
	})
}

// TestStandingConsolidationUserEditedPortraitOverridesExtractedLedger verifies
// that when a user edits and locks a portrait guardrail in the App
// (UserEdited=true, retaining LedgerRef -> extracted lg-*), the standing pool keeps
// ONE canonical carrier displaying the user's locked wording and absorbs the extracted
// lg-* and backing L0 rather than overwriting user wording with the extracted text.
func TestStandingConsolidationUserEditedPortraitOverridesExtractedLedger(t *testing.T) {
	const asOf = "2026-12-15"
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"i-bakery-backed-01": {
				ID:              "i-bakery-backed-01",
				Facet:           entry.Persona,
				Type:            entry.LedgerKindGuardrail,
				Text:            "Extracted backing guardrail about oven thermostat readings",
				Status:          entry.Stable,
				Origin:          entry.SelfReport,
				GuardrailExempt: true,
				LedgerRef:       "lg-bakery-extracted-01",
				Count:           2,
				Last:            asOf,
				Evidence:        synthDirectEvidence("chats/bakery-b-01", asOf, "Extracted backing guardrail"),
			},
		},
	}
	extractedLG := entry.ResidentLedgerItem{
		ID:              "lg-bakery-extracted-01",
		Kind:            entry.LedgerKindGuardrail,
		Scope:           "global",
		Polarity:        "check",
		Text:            "Auto-extracted guardrail wording from transcript",
		Status:          entry.LedgerStatusActive,
		Origin:          "extracted",
		UserEdited:      false,
		GuardrailExempt: true,
		EvidenceCount:   3,
		CoveredIDs:      []string{"i-bakery-backed-01"},
		Subjects:        []string{"thermostat"},
		LastEvidenceAt:  asOf,
	}
	userLockedText := "User-locked wording: always verify the stone hearth thermometer manually before preheating"
	userEditedPT := entry.PortraitExportClaim{
		ID:              "pt-bakery-user-locked-01",
		Dimension:       entry.PortraitDimGuardrails,
		Text:            userLockedText,
		Status:          entry.PortraitStatusConfirmed,
		SourceKind:      "user_edited",
		UserEdited:      true,
		GuardrailExempt: true,
		LedgerRef:       "lg-bakery-extracted-01",
		EvidenceIDs:     []string{"lg-bakery-extracted-01", "i-bakery-backed-01"},
		Subjects:        []string{"hearth-thermometer"},
		UpdatedAt:       asOf,
	}

	chosen, traces := CompileResidentWithOptions(st, []Extra{
		{LedgerItems: []entry.ResidentLedgerItem{extractedLG}},
		{Portrait: &entry.PortraitExportView{GeneratedAt: asOf, Claims: []entry.PortraitExportClaim{userEditedPT}}},
	}, 30720, CompileOptions{
		AsOfDay:         asOf,
		StandingProfile: StandingProfileApplicability,
		UnifiedLine:     true,
	})

	byID := make(map[string]Candidate, len(chosen))
	for _, c := range chosen {
		byID[c.ID] = c
	}
	ptCand, hasPT := byID["pt-bakery-user-locked-01"]
	if !hasPT {
		t.Fatalf("user-edited portrait guardrail missing from standing; chosen=%v", byID)
	}
	if !strings.Contains(ptCand.Text, userLockedText) {
		t.Fatalf("standing text = %q, want user-locked wording %q", ptCand.Text, userLockedText)
	}
	if _, hasLG := byID["lg-bakery-extracted-01"]; hasLG {
		t.Fatal("extracted lg-bakery-extracted-01 duplicated user-edited portrait guardrail in standing")
	}
	if _, hasL0 := byID["i-bakery-backed-01"]; hasL0 {
		t.Fatal("backing L0 i-bakery-backed-01 duplicated user-edited portrait guardrail in standing")
	}
	if !slices.Contains(ptCand.CoveredIDs, "lg-bakery-extracted-01") || !slices.Contains(ptCand.Subjects, "thermostat") {
		t.Fatalf("user-edited carrier did not absorb extracted ledger metadata: covered=%v subjects=%v", ptCand.CoveredIDs, ptCand.Subjects)
	}
	traceByID := make(map[string]entry.ExitTraceItem, len(traces))
	for _, tr := range traces {
		traceByID[tr.ID] = tr
	}
	if tr := traceByID["lg-bakery-extracted-01"]; tr.Disposition != entry.ExitDispCoveredByStanding || tr.CoveredBy != "pt-bakery-user-locked-01" {
		t.Fatalf("lg-bakery-extracted-01 trace = %+v, want covered_by_standing -> pt-bakery-user-locked-01", tr)
	}
}

// TestStandingConsolidationSharedSingleEvidenceKeepsUnrelatedGuardrail verifies
// that sharing a single backing EvidenceID never causes an active lg-* guardrail
// to absorb an unrelated self_statement (or low-overlap extracted) portrait guardrail.
func TestStandingConsolidationSharedSingleEvidenceKeepsUnrelatedGuardrail(t *testing.T) {
	const asOf = "2026-12-15"
	st := &store.State{Entries: map[string]*entry.Entry{}}
	lgDelivery := entry.ResidentLedgerItem{
		ID:              "lg-garden-delivery-01",
		Kind:            entry.LedgerKindGuardrail,
		Scope:           "global",
		Polarity:        "check",
		Text:            "Never treat a single late parcel delivery complaint as a decision to switch garden suppliers",
		Status:          entry.LedgerStatusActive,
		Origin:          "extracted",
		GuardrailExempt: true,
		EvidenceCount:   3,
		CoveredIDs:      []string{"i-shared-chat", "i-delivery-only"},
		LastEvidenceAt:  asOf,
	}
	ptPotterySelf := entry.PortraitExportClaim{
		ID:              "pt-garden-pottery-self",
		Dimension:       entry.PortraitDimGuardrails,
		Text:            "Weekend ceramic wheel throwing is strictly a personal hobby and never implies a career change",
		Status:          entry.PortraitStatusConfirmed,
		SourceKind:      "self_statement",
		GuardrailExempt: true,
		EvidenceIDs:     []string{"i-shared-chat", "i-pottery-only"},
		UpdatedAt:       asOf,
	}
	ptExtractedLowOverlap := entry.PortraitExportClaim{
		ID:              "pt-garden-seed-extracted",
		Dimension:       entry.PortraitDimGuardrails,
		Text:            "Do not assume heirloom seed catalog browsing means opening a commercial nursery",
		Status:          entry.PortraitStatusConfirmed,
		SourceKind:      "multi_scene",
		GuardrailExempt: true,
		EvidenceIDs:     []string{"i-shared-chat", "i-seed-only"},
		UpdatedAt:       asOf,
	}

	chosen, _ := CompileResidentWithOptions(st, []Extra{
		{LedgerItems: []entry.ResidentLedgerItem{lgDelivery}},
		{Portrait: &entry.PortraitExportView{GeneratedAt: asOf, Claims: []entry.PortraitExportClaim{ptPotterySelf, ptExtractedLowOverlap}}},
	}, 30720, CompileOptions{
		AsOfDay:         asOf,
		StandingProfile: StandingProfileApplicability,
		UnifiedLine:     true,
	})

	byID := make(map[string]bool, len(chosen))
	for _, c := range chosen {
		byID[c.ID] = true
	}
	for _, wantID := range []string{"lg-garden-delivery-01", "pt-garden-pottery-self", "pt-garden-seed-extracted"} {
		if !byID[wantID] {
			t.Fatalf("unrelated guardrail %s was falsely absorbed on single shared EvidenceID; chosen=%v", wantID, byID)
		}
	}
}

// TestStandingLowSimilarityGuardrailTwinsViaL0FingerprintAndStaleLedgerRef
// verifies that low-lexical-overlap guardrail twins (Jaccard < 0.30, Overlap < 0.42)
// collapse deterministically via L0 text fingerprint or stale LedgerRef equivalence
// classes without relaxing semantic thresholds, while unrelated low-overlap
// guardrails with distinct origins both survive.
func TestStandingLowSimilarityGuardrailTwinsViaL0FingerprintAndStaleLedgerRef(t *testing.T) {
	const asOf = "2026-12-15"
	textA := "Never infer lasting culinary dislikes from a brief afternoon tea remark"
	textB := "Do not treat a passing tasting grumble as permanent menu avoidance"
	if jac := norm.Jaccard(textA, textB); jac >= 0.30 {
		t.Fatalf("fixture sanity failed: Jaccard = %.3f, want < 0.30", jac)
	}
	if ov := norm.Overlap(textA, textB); ov >= 0.42 {
		t.Fatalf("fixture sanity failed: Overlap = %.3f, want < 0.42", ov)
	}

	// Sub-case 1: shared backing L0 text fingerprint (winner matches L0 text Jaccard=1.0,
	// duplicate multi_scene twin collapses into winner).
	stFP := &store.State{
		Entries: map[string]*entry.Entry{
			"i-t1-fp-a": {ID: "i-t1-fp-a", Facet: entry.Persona, Type: entry.LedgerKindGuardrail, Text: textA, Status: entry.Stable, GuardrailExempt: true, Last: asOf},
			"i-t1-fp-b": {ID: "i-t1-fp-b", Facet: entry.Persona, Type: entry.LedgerKindGuardrail, Text: textA, Status: entry.Stable, GuardrailExempt: true, Last: asOf},
		},
	}
	chosenFP, _ := CompileResidentWithOptions(stFP, []Extra{{
		Portrait: &entry.PortraitExportView{
			GeneratedAt: asOf,
			Claims: []entry.PortraitExportClaim{
				{ID: "pt-t1-fp-a", Dimension: entry.PortraitDimGuardrails, Text: textA, Status: entry.PortraitStatusConfirmed, SourceKind: "self_statement", GuardrailExempt: true, EvidenceIDs: []string{"i-t1-fp-a"}, UpdatedAt: asOf},
				{ID: "pt-t1-fp-b", Dimension: entry.PortraitDimGuardrails, Text: textB, Status: entry.PortraitStatusConfirmed, SourceKind: "multi_scene", GuardrailExempt: true, EvidenceIDs: []string{"i-t1-fp-b"}, UpdatedAt: asOf},
			},
		},
	}}, 30720, CompileOptions{AsOfDay: asOf, StandingProfile: StandingProfileApplicability, UnifiedLine: true})
	if len(chosenFP) != 1 || chosenFP[0].ID != "pt-t1-fp-a" {
		t.Fatalf("T1 L0-fingerprint twins emitted %+v, want [pt-t1-fp-a]", chosenFP)
	}

	// Sub-case 2: shared stale LedgerRef (retired lg-* absent from active ledger).
	stStale := &store.State{
		Entries: map[string]*entry.Entry{
			"i-t1-ref-a": {ID: "i-t1-ref-a", Facet: entry.Persona, Type: entry.LedgerKindGuardrail, Text: textA, LedgerRef: "lg-retired-t1-99", Status: entry.Stable, GuardrailExempt: true, Last: asOf},
			"i-t1-ref-b": {ID: "i-t1-ref-b", Facet: entry.Persona, Type: entry.LedgerKindGuardrail, Text: textB, LedgerRef: "lg-retired-t1-99", Status: entry.Stable, GuardrailExempt: true, Last: asOf},
		},
	}
	chosenRef, _ := CompileResidentWithOptions(stStale, []Extra{{
		Portrait: &entry.PortraitExportView{
			GeneratedAt: asOf,
			Claims: []entry.PortraitExportClaim{
				{ID: "pt-t1-ref-a", Dimension: entry.PortraitDimGuardrails, Text: textA, Status: entry.PortraitStatusConfirmed, SourceKind: "self_statement", GuardrailExempt: true, EvidenceIDs: []string{"i-t1-ref-a"}, UpdatedAt: asOf},
				{ID: "pt-t1-ref-b", Dimension: entry.PortraitDimGuardrails, Text: textB, Status: entry.PortraitStatusConfirmed, SourceKind: "multi_scene", GuardrailExempt: true, EvidenceIDs: []string{"i-t1-ref-b"}, UpdatedAt: asOf},
			},
		},
	}}, 30720, CompileOptions{AsOfDay: asOf, StandingProfile: StandingProfileApplicability, UnifiedLine: true})
	if len(chosenRef) != 1 || chosenRef[0].ID != "pt-t1-ref-a" {
		t.Fatalf("T1 stale-LedgerRef twins emitted %+v, want [pt-t1-ref-a]", chosenRef)
	}

	// Sub-case 3: two distinct self_statement claims with low lexical overlap MUST BOTH survive.
	chosenTwoSelf, _ := CompileResidentWithOptions(stFP, []Extra{{
		Portrait: &entry.PortraitExportView{
			GeneratedAt: asOf,
			Claims: []entry.PortraitExportClaim{
				{ID: "pt-t1-self-a", Dimension: entry.PortraitDimGuardrails, Text: textA, Status: entry.PortraitStatusConfirmed, SourceKind: "self_statement", GuardrailExempt: true, EvidenceIDs: []string{"i-t1-fp-a"}, UpdatedAt: asOf},
				{ID: "pt-t1-self-b", Dimension: entry.PortraitDimGuardrails, Text: textB, Status: entry.PortraitStatusConfirmed, SourceKind: "self_statement", GuardrailExempt: true, EvidenceIDs: []string{"i-t1-fp-b"}, UpdatedAt: asOf},
			},
		},
	}}, 30720, CompileOptions{AsOfDay: asOf, StandingProfile: StandingProfileApplicability, UnifiedLine: true})
	if len(chosenTwoSelf) != 2 {
		t.Fatalf("two distinct self_statement guardrails emitted %d items, want 2", len(chosenTwoSelf))
	}

	// Negative control: distinct origins and low lexical overlap -> BOTH survive.
	stIndep := &store.State{
		Entries: map[string]*entry.Entry{
			"i-t1-ind-a": {ID: "i-t1-ind-a", Facet: entry.Persona, Type: entry.LedgerKindGuardrail, Text: textA, Status: entry.Stable, GuardrailExempt: true, Last: asOf},
			"i-t1-ind-b": {ID: "i-t1-ind-b", Facet: entry.Persona, Type: entry.LedgerKindGuardrail, Text: textB, Status: entry.Stable, GuardrailExempt: true, Last: asOf},
		},
	}
	chosenIndep, _ := CompileResidentWithOptions(stIndep, []Extra{{
		Portrait: &entry.PortraitExportView{
			GeneratedAt: asOf,
			Claims: []entry.PortraitExportClaim{
				{ID: "pt-t1-ind-a", Dimension: entry.PortraitDimGuardrails, Text: textA, Status: entry.PortraitStatusConfirmed, SourceKind: "self_statement", GuardrailExempt: true, EvidenceIDs: []string{"i-t1-ind-a"}, UpdatedAt: asOf},
				{ID: "pt-t1-ind-b", Dimension: entry.PortraitDimGuardrails, Text: textB, Status: entry.PortraitStatusConfirmed, SourceKind: "self_statement", GuardrailExempt: true, EvidenceIDs: []string{"i-t1-ind-b"}, UpdatedAt: asOf},
			},
		},
	}}, 30720, CompileOptions{AsOfDay: asOf, StandingProfile: StandingProfileApplicability, UnifiedLine: true})
	if len(chosenIndep) != 2 {
		t.Fatalf("independent low-overlap guardrails emitted %d items, want 2", len(chosenIndep))
	}
}

// TestPortraitCardsChineseUnifiedTailStabilityAndWireSizeBudget verifies:
//   - Chinese unified-line applicability tail is preserved intact while only
//     the body shrinks to keep card bytes <= 450 B and valid UTF-8.
//   - Chinese UTF-8 sentence-boundary & fallback clipping for portrait:overview and cards.
//   - Unified content-derived stable card IDs ("portrait:dim:<dim>:<8hex>") never flip
//     format between 1-card and N-card dimensions and never renumber when sibling cards change.
//   - End-to-end wire portrait card bytes + simulated Hub Where ProvenanceTail <= 768 B.
func TestPortraitCardsChineseUnifiedTailStabilityAndWireSizeBudget(t *testing.T) {
	t.Setenv(ledger.RecallTier1Env, "1")
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)
	const asOf = "2026-12-15"

	// 1. Chinese body (~380 B) + applicability tail -> body clips, tail stays 100% intact.
	zhBody := strings.Repeat("在烘焙工作坊试做新配方时会先记录面团含水率与发酵温度，并对照历史烘焙日志复核成品口感。", 3)
	zhTail := "（仅限：烘焙工作坊；不适用：工作项目）"
	cardsD := buildPortraitGeneralCards("我的画像·思维与决策风格", []portraitCardClaim{{
		claimID: "pt-zh-tail-01",
		text:    zhBody,
		tail:    zhTail,
		last:    asOf,
	}}, asOf, PortraitCardMaxBytes)
	if len(cardsD) != 1 {
		t.Fatalf("Chinese tail card count = %d, want 1", len(cardsD))
	}
	if len(cardsD[0].text) > PortraitCardMaxBytes || !utf8.ValidString(cardsD[0].text) {
		t.Fatalf("Chinese tail card invalid: bytes=%d valid=%v text=%q", len(cardsD[0].text), utf8.ValidString(cardsD[0].text), cardsD[0].text)
	}
	if !strings.Contains(cardsD[0].text, zhTail) {
		t.Fatalf("clipped card lost applicability tail %q: %q", zhTail, cardsD[0].text)
	}
	// Also test single-string clipPortraitCardPart fallback (without explicit tail parameter).
	directClipped := clipPortraitCardPart(zhBody+zhTail, 360)
	if len(directClipped) > 360 || !utf8.ValidString(directClipped) || !strings.Contains(directClipped, zhTail) {
		t.Fatalf("clipPortraitCardPart lost Chinese tail: bytes=%d valid=%v text=%q", len(directClipped), utf8.ValidString(directClipped), directClipped)
	}
	// End-to-end unified-line portrait recall path (portraitPoolItemsWithAudit with stand=nil,
	// unifiedLine=true, Lang="zh") MUST preserve the rendered 「适用：…」 tail under <= 450 B.
	stUnified := &store.State{Entries: map[string]*entry.Entry{}}
	eUnified := synthAppRuleEntry(t, "e-zh-unified-01", zhBody, "", "", asOf,
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "bakery-workshop"}}, Ss: entry.ClaimStated, D: true},
		entry.ClaimCoord{S: entry.SrcAssistant, Sp: "bakery-workshop", Ws: "bakery-workshop", Cls: string(entry.SessionDirectHuman), Ro: "user"},
	)
	stUnified.Entries[eUnified.ID] = eUnified
	srcUnified := synthAppClaimsSource(stUnified, []string{"bakery-workshop"}, nil, nil)
	pvUnified := entry.PortraitExportView{
		GeneratedAt: asOf,
		Claims: []entry.PortraitExportClaim{{
			ID:          "pt-zh-unified-01",
			Dimension:   entry.PortraitDimThinkingDecision,
			Text:        zhBody,
			Status:      entry.PortraitStatusConfirmed,
			SourceKind:  "self_statement",
			EvidenceIDs: []string{eUnified.ID},
			UpdatedAt:   asOf,
		}},
	}
	uItems := portraitPoolItemsWithAudit(
		stUnified,
		[]*entry.PortraitExportView{&pvUnified},
		nil,
		map[string]bool{},
		true,
		exitline.Options{Lang: "zh", Now: asOf},
		asOf,
		nil,
		srcUnified,
		false,
		nil,
	)
	var uCard Entry
	foundUCard := false
	for _, it := range uItems {
		if it.x != nil && strings.HasPrefix(it.x.ID, "portrait:dim:thinking_decision:") {
			uCard = *it.x
			foundUCard = true
			break
		}
	}
	if !foundUCard {
		t.Fatal("missing unified-line Chinese portrait:dim:thinking_decision card")
	}
	if len(uCard.Text) > PortraitCardMaxBytes || !utf8.ValidString(uCard.Text) {
		t.Fatalf("unified-line Chinese card invalid: bytes=%d valid=%v text=%q", len(uCard.Text), utf8.ValidString(uCard.Text), uCard.Text)
	}
	if !strings.Contains(uCard.Text, "适用：") || !strings.Contains(uCard.Text, "bakery-workshop") {
		t.Fatalf("unified-line Chinese card dropped applicability tail: %q", uCard.Text)
	}

	// 2. Chinese UTF-8 sentence-boundary truncation on portrait:overview.
	zhBio := strings.Repeat("平时喜欢在周末整理种子图书馆目录、记录草本育苗笔记，并用手工陶罐保存干燥香草样本。", 6)
	zhOv := trimPortraitOverviewBytes("我的画像总览：", zhBio, PortraitOverviewMaxBytes)
	if len(zhOv) > PortraitOverviewMaxBytes || !utf8.ValidString(zhOv) || !strings.HasSuffix(zhOv, "。") {
		t.Fatalf("Chinese overview trim invalid: bytes=%d valid=%v text=%q", len(zhOv), utf8.ValidString(zhOv), zhOv)
	}

	// 3. Content-derived stable card ID across 1-card -> 2-card -> card-1-deleted transitions.
	cl1 := entry.PortraitExportClaim{
		ID:         "pt-stable-val-01",
		Dimension:  entry.PortraitDimValuesBeliefs,
		Text:       "Prefers durable repairable workshop hand tools over disposable plastic alternatives in the community greenhouse and maintains a seasonal oiling schedule for every carbon-steel pruning blade, wooden mallet, and cast-iron watering nozzle used on weekend maintenance shifts",
		Status:     entry.PortraitStatusConfirmed,
		SourceKind: "self_statement",
		Subjects:   []string{"workshop-tools"},
		UpdatedAt:  asOf,
	}
	cl2 := entry.PortraitExportClaim{
		ID:         "pt-stable-val-02",
		Dimension:  entry.PortraitDimValuesBeliefs,
		Text:       "Values transparent neighborhood seed-sharing ledgers with clear harvest dates, germination notes, and seasonal planting reminders for every borrowed jar",
		Status:     entry.PortraitStatusConfirmed,
		SourceKind: "self_statement",
		Subjects:   []string{"seed-ledger"},
		UpdatedAt:  asOf,
	}
	cl3 := entry.PortraitExportClaim{
		ID:         "pt-stable-val-03",
		Dimension:  entry.PortraitDimValuesBeliefs,
		Text:       "Commits to documenting traditional sourdough hydration adjustments in shared community notebooks so apprentice bakers can replicate oven results reliably",
		Status:     entry.PortraitStatusConfirmed,
		SourceKind: "self_statement",
		Subjects:   []string{"sourdough-notes"},
		UpdatedAt:  asOf,
	}
	collectDimIDs := func(cls []entry.PortraitExportClaim) []string {
		ClearPagePoolCache()
		res, _, err := HubPageWith(&store.State{Entries: map[string]*entry.Entry{}}, nil, []Extra{{
			Portrait: &entry.PortraitExportView{GeneratedAt: asOf, Claims: cls},
		}}, Params{Contribution: "memory", Limit: MaxLimit, ResidentBytes: 4096, AsOfDay: asOf})
		if err != nil {
			t.Fatalf("HubPageWith: %v", err)
		}
		var ids []string
		for _, e := range res.Entries {
			if strings.HasPrefix(e.ID, "portrait:dim:values_beliefs:") {
				ids = append(ids, e.ID)
			}
			if e.ID == "portrait:values_beliefs" {
				t.Fatalf("single-card dimension flipped to legacy portrait:<dim> ID instead of stable portrait:dim:<dim>:<hash8>")
			}
		}
		return ids
	}
	ids1 := collectDimIDs([]entry.PortraitExportClaim{cl1})
	wantID1 := PortraitDimCardID(entry.PortraitDimValuesBeliefs, cl1.ID)
	if len(ids1) != 1 || ids1[0] != wantID1 {
		t.Fatalf("single-card IDs = %v, want [%s]", ids1, wantID1)
	}
	ids123 := collectDimIDs([]entry.PortraitExportClaim{cl1, cl2, cl3})
	if len(ids123) < 2 || !slices.Contains(ids123, wantID1) {
		t.Fatalf("adding sibling claims changed Card 1 ID: got %v, want %s preserved", ids123, wantID1)
	}
	// Delete cl1 -> remaining card ID anchored on cl2/cl3 MUST remain unchanged.
	var secondCardID string
	for _, id := range ids123 {
		if id != wantID1 {
			secondCardID = id
			break
		}
	}
	ids23 := collectDimIDs([]entry.PortraitExportClaim{cl2, cl3})
	if !slices.Contains(ids23, secondCardID) {
		t.Fatalf("deleting Card 1 renumbered Card 2 ID: got %v, want %s preserved", ids23, secondCardID)
	}

	// 4. End-to-end wire portrait card bytes + simulated Hub Where ProvenanceTail <= 768 B.
	stWire := &store.State{Entries: map[string]*entry.Entry{}}
	places := []string{"orchard-north", "orchard-south", "bakery-hearth", "library-loft"}
	var backingIDs []string
	for i, pl := range places {
		eid := fmt.Sprintf("e-wire-place-%02d", i)
		backingIDs = append(backingIDs, eid)
		stWire.Entries[eid] = synthAppRuleEntry(t, eid, "Keep ceramic watering vessels clean", "", "", asOf,
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: pl}}, Ss: entry.ClaimStated, D: true},
			entry.ClaimCoord{S: entry.SrcAssistant, Sp: "botanical", Ws: pl, Cls: string(entry.SessionDirectHuman), Ro: "user"},
		)
	}
	src := synthAppClaimsSource(stWire, places, nil, nil)
	pvWire := entry.PortraitExportView{
		GeneratedAt: asOf,
		Claims: []entry.PortraitExportClaim{{
			ID:          "pt-wire-budget-01",
			Dimension:   entry.PortraitDimThinkingDecision,
			Text:        strings.Repeat("Evaluates seasonal pruning yield trade-offs with structured comparison sheets before adjusting trellis spacing. ", 4),
			Status:      entry.PortraitStatusConfirmed,
			SourceKind:  "self_statement",
			EvidenceIDs: backingIDs,
			UpdatedAt:   asOf,
		}},
	}
	resWire, _, err := HubPageWith(stWire, nil, []Extra{{Portrait: &pvWire}}, Params{
		Contribution:      "memory",
		Limit:             MaxLimit,
		ResidentBytes:     4096,
		AsOfDay:           asOf,
		StandingProfile:   StandingProfileApplicability,
		UnifiedLine:       true,
		ClaimsSource:      src,
		WireApplicability: true,
		WireHubReincluded: true,
		WireSource:        src,
		WireBase:          WireReadingBase{KnownProjects: places, MainSpaceNames: []string{"main"}},
	})
	if err != nil {
		t.Fatalf("HubPageWith(wire): %v", err)
	}
	foundWireCard := false
	for _, ent := range resWire.Entries {
		if !strings.HasPrefix(ent.ID, "portrait:dim:thinking_decision:") {
			continue
		}
		foundWireCard = true
		if len(ent.Text) > PortraitCardWireMaxBytes {
			t.Errorf("wire portrait card text = %d B, want <= %d B", len(ent.Text), PortraitCardWireMaxBytes)
		}
		// Simulate Hub memoryapp.ProvenanceTail appended to Entry.Text before 768 B LayerSummary check.
		var placeNames []string
		if ent.Where != nil {
			for _, wp := range ent.Where.Places {
				placeNames = append(placeNames, wp.ID)
			}
		}
		provTail := ""
		if len(placeNames) > 0 {
			provTail = "（适用：" + strings.Join(placeNames, " / ") + "）"
		}
		if totalBytes := len(ent.Text) + len(provTail); totalBytes > 768 {
			t.Errorf("end-to-end portrait card + Hub ProvenanceTail = %d B (text=%d, tail=%d), want <= 768 B", totalBytes, len(ent.Text), len(provTail))
		}
	}
	if !foundWireCard {
		t.Fatal("missing wire portrait:dim:thinking_decision card in HubPageWith output")
	}
}

// TestWorkPersonaTypesAndProfileFacetTracks verifies:
//   - Persona types 角色 / 职位 / responsibility / 背景 / background classify as track:work
//     (NOT track:life and NOT 个人/关于我).
//   - profile:interaction / profile:judgement / profile:workflow / profile:world / profile:tools
//     do NOT carry track:portrait; workflow/world/tools carry track:work while profile:overview
//     and profile:persona carry track:portrait.
func TestWorkPersonaTypesAndProfileFacetTracks(t *testing.T) {
	t.Setenv(ledger.RecallTier1Env, "1")
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	st := &store.State{Entries: map[string]*entry.Entry{}}
	for _, typ := range []string{"角色", "职位", "responsibility", "背景", "background"} {
		e := &entry.Entry{
			ID:     "u-work-" + typ,
			Facet:  entry.Persona,
			Type:   typ,
			Status: entry.Stable,
			Origin: entry.Behavior,
			Text:   "Coordinates release scheduling for the community kiln workshop",
			Last:   "2026-12-15",
		}
		subjs := Subjects(st, e)
		if !slices.Contains(subjs, TrackWork) {
			t.Errorf("Persona(type=%q) subjects %v missing %s", typ, subjs, TrackWork)
		}
		if slices.Contains(subjs, TrackLife) || slices.Contains(subjs, "个人") || slices.Contains(subjs, "关于我") {
			t.Errorf("Persona(type=%q) work fact misclassified into life/personal subjects: %v", typ, subjs)
		}
	}

	profSum := &profile.Summary{
		SourceCount: 4,
		DataThrough: "2026-12-15",
		Overview:    "Synthetic community workshop profile summary.",
		Sections: []profile.Section{
			{Facet: entry.Persona, Summary: "Tends heirloom herbs on weekends.", Points: []profile.Point{{ID: "u-1", Text: "Tends heirloom herbs."}}},
			{Facet: entry.Interaction, Summary: "Prefers concise bullet replies.", Points: []profile.Point{{ID: "i-1", Text: "Prefers concise replies."}}},
			{Facet: entry.Judgement, Summary: "Verifies kiln temperatures first.", Points: []profile.Point{{ID: "j-1", Text: "Verifies kiln temps."}}},
			{Facet: entry.Workflow, Summary: "Logs firing curves after each run.", Points: []profile.Point{{ID: "w-1", Text: "Logs firing curves."}}},
			{Facet: entry.World, Summary: "Tracks orchard-app irrigation tables.", Points: []profile.Point{{ID: "d-1", Text: "Tracks orchard-app."}}},
			{Facet: entry.Tools, Summary: "Uses kiln-monitor CLI flags.", Points: []profile.Point{{ID: "t-1", Text: "Uses kiln-monitor."}}},
		},
	}
	res, _, err := HubPageWith(st, profSum, nil, Params{Contribution: "memory", Limit: MaxLimit, AsOfDay: "2026-12-15"})
	if err != nil {
		t.Fatalf("HubPageWith: %v", err)
	}
	byID := map[string]Entry{}
	for _, e := range res.Entries {
		byID[e.ID] = e
	}
	for _, id := range []string{"profile:overview", "profile:persona"} {
		if e, ok := byID[id]; !ok || !slices.Contains(e.Subjects, TrackPortrait) {
			t.Errorf("%s missing %s: %+v", id, TrackPortrait, e)
		}
	}
	for _, id := range []string{"profile:workflow", "profile:world", "profile:tools"} {
		e, ok := byID[id]
		if !ok {
			t.Fatalf("missing %s", id)
		}
		if slices.Contains(e.Subjects, TrackPortrait) {
			t.Errorf("%s must NOT carry %s: %v", id, TrackPortrait, e.Subjects)
		}
		if !slices.Contains(e.Subjects, TrackWork) {
			t.Errorf("%s missing %s: %v", id, TrackWork, e.Subjects)
		}
	}
	for _, id := range []string{"profile:interaction", "profile:judgement"} {
		e, ok := byID[id]
		if !ok {
			t.Fatalf("missing %s", id)
		}
		if slices.Contains(e.Subjects, TrackPortrait) {
			t.Errorf("%s must NOT carry %s: %v", id, TrackPortrait, e.Subjects)
		}
	}
}

// TestStandingPass15UnrelatedSoleBackingL0NeverMergesGuardrails verifies that
// two unrelated portrait guardrails citing the exact same sole backing L0 entry
// (whose text matches neither guardrail) are NEVER merged across all 6 source
// and stale-LedgerRef combinations.
func TestStandingPass15UnrelatedSoleBackingL0NeverMergesGuardrails(t *testing.T) {
	const asOf = "2026-12-15"
	sourcePairs := [][2]string{
		{"self_statement", "self_statement"},
		{"self_statement", "multi_scene"},
		{"multi_scene", "multi_scene"},
	}
	ledgerRefs := []string{"", "lg-retired-unrelated-88"}

	for _, sp := range sourcePairs {
		for _, lref := range ledgerRefs {
			name := fmt.Sprintf("%s_vs_%s_lref_%v", sp[0], sp[1], lref != "")
			t.Run(name, func(t *testing.T) {
				st := &store.State{
					Entries: map[string]*entry.Entry{
						"i-shared-sole": {
							ID:              "i-shared-sole",
							Facet:           entry.Persona,
							Type:            entry.LedgerKindGuardrail,
							Text:            "周末和朋友聊起花房日常与采购清单里的各种琐事",
							LedgerRef:       lref,
							Status:          entry.Stable,
							GuardrailExempt: true,
							Last:            asOf,
						},
					},
				}
				claims := []entry.PortraitExportClaim{
					{
						ID:              "pt-sole-pottery",
						Dimension:       entry.PortraitDimGuardrails,
						Text:            "周末拉坯只是个人爱好，不暗示换职业方向",
						Status:          entry.PortraitStatusConfirmed,
						SourceKind:      sp[0],
						GuardrailExempt: true,
						EvidenceIDs:     []string{"i-shared-sole"},
						UpdatedAt:       asOf,
					},
					{
						ID:              "pt-sole-parcel",
						Dimension:       entry.PortraitDimGuardrails,
						Text:            "别把一次包裹延误抱怨当成更换供应商的决定",
						Status:          entry.PortraitStatusConfirmed,
						SourceKind:      sp[1],
						GuardrailExempt: true,
						EvidenceIDs:     []string{"i-shared-sole"},
						UpdatedAt:       asOf,
					},
				}
				chosen, _ := CompileResidentWithOptions(st, []Extra{{
					Portrait: &entry.PortraitExportView{GeneratedAt: asOf, Claims: claims},
				}}, 30720, CompileOptions{
					AsOfDay:         asOf,
					StandingProfile: StandingProfileApplicability,
					UnifiedLine:     true,
				})
				got := map[string]bool{}
				for _, c := range chosen {
					got[c.ID] = true
				}
				if !got["pt-sole-pottery"] || !got["pt-sole-parcel"] {
					t.Fatalf("%s falsely merged unrelated guardrails sharing one unanchored L0: chosen=%v", name, got)
				}
			})
		}
	}
}

// TestStandingChineseEntityGuardPreservesIndependentExtractedRules verifies that
// non-user-owned extracted Chinese rules differing by a concrete Chinese target
// noun (repo, cluster, appliance, location) are never semantically merged in
// either Contract or Guardrail buckets, regardless of Subjects layout.
func TestStandingChineseEntityGuardPreservesIndependentExtractedRules(t *testing.T) {
	const asOf = "2026-12-15"
	pairs := []struct {
		name string
		a    string
		b    string
	}{
		{
			name: "orchard_vs_vineyard_repo",
			a:    "合并进果园仓库前先跑完整检查",
			b:    "合并进葡萄园仓库前先跑完整检查",
		},
		{
			name: "staging_vs_prod_cluster",
			a:    "补丁先发预发集群观察一夜",
			b:    "补丁先发生产集群观察一夜",
		},
		{
			name: "oven_vs_proofer_thermometer",
			a:    "烘焙前先检查烤箱温度计",
			b:    "烘焙前先检查发酵箱温度计",
		},
		{
			name: "home_vs_office_server",
			a:    "改家里那台服务器配置前先快照",
			b:    "改公司那台服务器配置前先快照",
		},
	}

	for _, bucket := range []string{BucketContract, BucketGuardrail} {
		for _, p := range pairs {
			t.Run(bucket+"_"+p.name, func(t *testing.T) {
				cands := []Candidate{
					{
						ID:              "lr-zh-a-" + p.name,
						Bucket:          bucket,
						Kind:            entry.KindRules,
						L1:              true,
						FromLedger:      true,
						Origin:          "extracted",
						GuardrailExempt: bucket == BucketGuardrail,
						Score:           140,
						Days:            2,
						Last:            asOf,
						Text:            p.a,
					},
					{
						ID:              "lr-zh-b-" + p.name,
						Bucket:          bucket,
						Kind:            entry.KindRules,
						L1:              true,
						FromLedger:      true,
						Origin:          "extracted",
						GuardrailExempt: bucket == BucketGuardrail,
						Score:           139,
						Days:            2,
						Last:            asOf,
						Text:            p.b,
					},
				}
				chosen, _ := ResidentWithinWithOptions(cands, 16384, 0, ResidentOptions{
					StandingProfile: StandingProfileApplicability,
					AsOfDay:         asOf,
				})
				if len(chosen) != 2 {
					t.Fatalf("%s/%s falsely merged independent Chinese extracted rules: got %d (%+v), want 2", bucket, p.name, len(chosen), chosen)
				}
			})
		}
	}

	// Subjects layout matrix: distinct subjects, shared generic subject, and one-sided subject.
	subjCases := []struct {
		name  string
		subjA []string
		subjB []string
	}{
		{"distinct_subjects", []string{"预发集群"}, []string{"生产集群"}},
		{"same_generic_subject", []string{"运维"}, []string{"运维"}},
		{"one_sided_subject", []string{"预发集群"}, nil},
	}
	for _, sc := range subjCases {
		t.Run("subjects_"+sc.name, func(t *testing.T) {
			cands := []Candidate{
				{
					ID:         "lr-zh-subj-a",
					Bucket:     BucketContract,
					Kind:       entry.KindRules,
					L1:         true,
					FromLedger: true,
					Origin:     "extracted",
					Subjects:   sc.subjA,
					Score:      140,
					Last:       asOf,
					Text:       "补丁先发预发集群观察一夜",
				},
				{
					ID:         "lr-zh-subj-b",
					Bucket:     BucketContract,
					Kind:       entry.KindRules,
					L1:         true,
					FromLedger: true,
					Origin:     "extracted",
					Subjects:   sc.subjB,
					Score:      139,
					Last:       asOf,
					Text:       "补丁先发生产集群观察一夜",
				},
			}
			chosen, _ := ResidentWithinWithOptions(cands, 16384, 0, ResidentOptions{
				StandingProfile: StandingProfileApplicability,
				AsOfDay:         asOf,
			})
			if len(chosen) != 2 {
				t.Fatalf("subjects/%s falsely merged independent Chinese rules: got %d, want 2", sc.name, len(chosen))
			}
		})
	}
}

// TestStandingLineageTakeoverMatrixAndTransitiveTraces verifies all 4 portrait-vs-ledger
// lineage takeover combinations end-to-end via CompileResidentWithOptions, plus
// transitive deferred trace resolution when a ledger carrier is reverse-absorbed.
func TestStandingLineageTakeoverMatrixAndTransitiveTraces(t *testing.T) {
	const asOf = "2026-12-15"

	t.Run("user_edited_portrait_overrides_extracted_lg_with_transitive_trace", func(t *testing.T) {
		st := &store.State{Entries: map[string]*entry.Entry{}}
		lg := entry.ResidentLedgerItem{
			ID:              "lg-mat-1",
			Kind:            entry.LedgerKindGuardrail,
			Scope:           "global",
			Polarity:        "check",
			Text:            "Extracted kiln wording from transcript",
			Status:          entry.LedgerStatusActive,
			Origin:          "extracted",
			GuardrailExempt: true,
			EvidenceCount:   3,
			CoveredIDs:      []string{"i-mat-1"},
			LastEvidenceAt:  asOf,
		}
		// Earlier ledger_synced mirror absorbed by lg-mat-1 before pt-mat-1-user reverse-absorbs lg-mat-1.
		ptMirror := entry.PortraitExportClaim{
			ID:              "pt-mat-1-mirror",
			Dimension:       entry.PortraitDimGuardrails,
			Text:            "Mirror of extracted kiln wording",
			Status:          entry.PortraitStatusConfirmed,
			SourceKind:      "ledger_synced",
			GuardrailExempt: true,
			LedgerRef:       "lg-mat-1",
			EvidenceIDs:     []string{"lg-mat-1", "i-mat-1"},
			UpdatedAt:       asOf,
		}
		ptUser := entry.PortraitExportClaim{
			ID:              "pt-mat-1-user",
			Dimension:       entry.PortraitDimGuardrails,
			Text:            "User-locked kiln inspection phrasing",
			Status:          entry.PortraitStatusConfirmed,
			SourceKind:      "user_edited",
			UserEdited:      true,
			GuardrailExempt: true,
			LedgerRef:       "lg-mat-1",
			EvidenceIDs:     []string{"lg-mat-1", "i-mat-1"},
			UpdatedAt:       asOf,
		}
		chosen, traces := CompileResidentWithOptions(st, []Extra{
			{LedgerItems: []entry.ResidentLedgerItem{lg}},
			{Portrait: &entry.PortraitExportView{GeneratedAt: asOf, Claims: []entry.PortraitExportClaim{ptMirror, ptUser}}},
		}, 30720, CompileOptions{AsOfDay: asOf, StandingProfile: StandingProfileApplicability, UnifiedLine: true})
		if len(chosen) != 1 || chosen[0].ID != "pt-mat-1-user" {
			t.Fatalf("chosen = %+v, want [pt-mat-1-user]", chosen)
		}
		trByID := map[string]entry.ExitTraceItem{}
		for _, tr := range traces {
			trByID[tr.ID] = tr
		}
		if tr := trByID["lg-mat-1"]; tr.Disposition != entry.ExitDispCoveredByStanding || tr.CoveredBy != "pt-mat-1-user" {
			t.Fatalf("lg-mat-1 trace = %+v, want covered_by_standing -> pt-mat-1-user", tr)
		}
		// Transitive resolution: mirror originally folded into lg-mat-1 must point to final winner pt-mat-1-user.
		if tr := trByID["pt-mat-1-mirror"]; tr.Disposition != entry.ExitDispCoveredByStanding || tr.CoveredBy != "pt-mat-1-user" {
			t.Fatalf("pt-mat-1-mirror transitive trace = %+v, want covered_by_standing -> pt-mat-1-user", tr)
		}
	})

	t.Run("self_statement_portrait_overrides_extracted_lg", func(t *testing.T) {
		st := &store.State{Entries: map[string]*entry.Entry{}}
		lg := entry.ResidentLedgerItem{
			ID:              "lg-mat-2",
			Kind:            entry.LedgerKindGuardrail,
			Scope:           "global",
			Polarity:        "check",
			Text:            "Extracted wording summarizing tea tasting note",
			Status:          entry.LedgerStatusActive,
			Origin:          "extracted",
			GuardrailExempt: true,
			EvidenceCount:   3,
			CoveredIDs:      []string{"i-mat-2"},
			LastEvidenceAt:  asOf,
		}
		ptSelf := entry.PortraitExportClaim{
			ID:              "pt-mat-2-self",
			Dimension:       entry.PortraitDimGuardrails,
			Text:            "User self-statement: never assume afternoon tea comments reflect long-term dislikes",
			Status:          entry.PortraitStatusConfirmed,
			SourceKind:      "self_statement",
			GuardrailExempt: true,
			LedgerRef:       "lg-mat-2",
			EvidenceIDs:     []string{"i-mat-2"},
			UpdatedAt:       asOf,
		}
		chosen, traces := CompileResidentWithOptions(st, []Extra{
			{LedgerItems: []entry.ResidentLedgerItem{lg}},
			{Portrait: &entry.PortraitExportView{GeneratedAt: asOf, Claims: []entry.PortraitExportClaim{ptSelf}}},
		}, 30720, CompileOptions{AsOfDay: asOf, StandingProfile: StandingProfileApplicability, UnifiedLine: true})
		if len(chosen) != 1 || chosen[0].ID != "pt-mat-2-self" {
			t.Fatalf("self_statement portrait should take over extracted lg-*: chosen=%+v", chosen)
		}
		trByID := map[string]entry.ExitTraceItem{}
		for _, tr := range traces {
			trByID[tr.ID] = tr
		}
		if tr := trByID["lg-mat-2"]; tr.Disposition != entry.ExitDispCoveredByStanding || tr.CoveredBy != "pt-mat-2-self" {
			t.Fatalf("lg-mat-2 trace = %+v, want covered_by_standing -> pt-mat-2-self", tr)
		}
	})

	t.Run("user_edited_portrait_vs_user_edited_lg_keeps_single_ledger_carrier", func(t *testing.T) {
		st := &store.State{Entries: map[string]*entry.Entry{}}
		lg := entry.ResidentLedgerItem{
			ID:              "lg-mat-3",
			Kind:            entry.LedgerKindGuardrail,
			Scope:           "global",
			Polarity:        "check",
			Text:            "User-edited ledger guardrail wording",
			Status:          entry.LedgerStatusActive,
			Origin:          "user_authored",
			UserEdited:      true,
			GuardrailExempt: true,
			EvidenceCount:   3,
			CoveredIDs:      []string{"i-mat-3"},
			LastEvidenceAt:  asOf,
		}
		ptUser := entry.PortraitExportClaim{
			ID:              "pt-mat-3-user",
			Dimension:       entry.PortraitDimGuardrails,
			Text:            "Alternate user-edited portrait wording for same lineage",
			Status:          entry.PortraitStatusConfirmed,
			SourceKind:      "user_edited",
			UserEdited:      true,
			GuardrailExempt: true,
			LedgerRef:       "lg-mat-3",
			EvidenceIDs:     []string{"lg-mat-3", "i-mat-3"},
			UpdatedAt:       asOf,
		}
		chosen, traces := CompileResidentWithOptions(st, []Extra{
			{LedgerItems: []entry.ResidentLedgerItem{lg}},
			{Portrait: &entry.PortraitExportView{GeneratedAt: asOf, Claims: []entry.PortraitExportClaim{ptUser}}},
		}, 30720, CompileOptions{AsOfDay: asOf, StandingProfile: StandingProfileApplicability, UnifiedLine: true})
		if len(chosen) != 1 || chosen[0].ID != "lg-mat-3" {
			t.Fatalf("dual UserEdited lineage should retain single ledger carrier lg-mat-3: chosen=%+v", chosen)
		}
		trByID := map[string]entry.ExitTraceItem{}
		for _, tr := range traces {
			trByID[tr.ID] = tr
		}
		if tr := trByID["pt-mat-3-user"]; tr.Disposition != entry.ExitDispCoveredByStanding || tr.CoveredBy != "lg-mat-3" {
			t.Fatalf("pt-mat-3-user trace = %+v, want covered_by_standing -> lg-mat-3", tr)
		}
	})

	t.Run("user_edited_portrait_vs_confirmed_hard_lg_keeps_confirmed_hard", func(t *testing.T) {
		st := &store.State{Entries: map[string]*entry.Entry{}}
		lgHard := entry.ResidentLedgerItem{
			ID:              "lg-mat-4-hard",
			Kind:            entry.LedgerKindGuardrail,
			Scope:           "global",
			Polarity:        "check",
			Text:            "Confirmed hard guardrail wording for oven safety",
			Status:          entry.LedgerStatusHard,
			Origin:          "user_authored",
			ConfirmedBy:     "user",
			HardReason:      "user_confirmed",
			UserEdited:      true,
			GuardrailExempt: true,
			EvidenceCount:   3,
			CoveredIDs:      []string{"i-mat-4"},
			LastEvidenceAt:  asOf,
		}
		ptUser := entry.PortraitExportClaim{
			ID:              "pt-mat-4-user",
			Dimension:       entry.PortraitDimGuardrails,
			Text:            "Portrait phrasing superseded by confirmed hard rule",
			Status:          entry.PortraitStatusConfirmed,
			SourceKind:      "user_edited",
			UserEdited:      true,
			GuardrailExempt: true,
			LedgerRef:       "lg-mat-4-hard",
			EvidenceIDs:     []string{"lg-mat-4-hard", "i-mat-4"},
			UpdatedAt:       asOf,
		}
		chosen, traces := CompileResidentWithOptions(st, []Extra{
			{LedgerItems: []entry.ResidentLedgerItem{lgHard}},
			{Portrait: &entry.PortraitExportView{GeneratedAt: asOf, Claims: []entry.PortraitExportClaim{ptUser}}},
		}, 30720, CompileOptions{AsOfDay: asOf, StandingProfile: StandingProfileApplicability, UnifiedLine: true})
		if len(chosen) != 1 || chosen[0].ID != "lg-mat-4-hard" {
			t.Fatalf("ConfirmedHard lg-mat-4-hard must take precedence: chosen=%+v", chosen)
		}
		trByID := map[string]entry.ExitTraceItem{}
		for _, tr := range traces {
			trByID[tr.ID] = tr
		}
		if tr := trByID["pt-mat-4-user"]; tr.Disposition != entry.ExitDispCoveredByStanding || tr.CoveredBy != "lg-mat-4-hard" || tr.ExcludeReason != entry.ExitReasonSupersededByHard {
			t.Fatalf("pt-mat-4-user trace = %+v, want covered_by_standing/superseded_by_hard -> lg-mat-4-hard", tr)
		}
	})
}

func TestStandingStrictIdentityIgnoresIndirectExpandedLedgerRef(t *testing.T) {
	const asOf = "2026-12-15"

	t.Run("multi_evidence_principle_and_unrelated_guardrail_both_stand", func(t *testing.T) {
		st := &store.State{
			Entries: map[string]*entry.Entry{
				"i-synth-ev-prin-1": {
					ID:        "i-synth-ev-prin-1",
					Facet:     entry.Judgement,
					Status:    entry.Stable,
					LedgerRef: "lr-synth-principle",
					Text:      "Compare three soil strips before amending terracotta planters",
					Last:      asOf,
				},
				"i-synth-ev-guard-2": {
					ID:        "i-synth-ev-guard-2",
					Facet:     entry.Interaction,
					Status:    entry.Stable,
					LedgerRef: "lg-synth-guardrail",
					Text:      "Never mistake casual pastry counter banter for a permanent recipe cancellation",
					Last:      asOf,
				},
				"i-synth-ev-prin-3": {
					ID:     "i-synth-ev-prin-3",
					Facet:  entry.Judgement,
					Status: entry.Stable,
					Text:   "Rotate herbarium drying blotters after each damp coastal week",
					Last:   asOf,
				},
			},
		}
		extras := []Extra{
			{
				LedgerItems: []entry.ResidentLedgerItem{
					{
						ID:                 "lg-synth-guardrail",
						Kind:               entry.LedgerKindGuardrail,
						Scope:              "global",
						Polarity:           "check",
						Text:               "Never mistake casual pastry counter banter for a permanent recipe cancellation",
						Status:             entry.LedgerStatusActive,
						Origin:             "extracted",
						GuardrailExempt:    true,
						PermissionPolarity: entry.PermissionNeutral,
						CoveredIDs:         []string{"i-synth-ev-guard-2"},
						EvidenceCount:      3,
						LastEvidenceAt:     asOf,
					},
				},
			},
			{
				Entry: Entry{
					ID:    "ov:pattern:synth-principle",
					Facet: "judgement",
					Text:  "Prefer gradual seasonal soil adjustments backed by logged measurements",
				},
				Kind:      entry.KindUnderstanding,
				L1Kind:    BucketPrinciple,
				Dimension: "decision",
				Score:     130,
				Body:      "Prefer gradual seasonal soil adjustments backed by logged measurements",
				Evidence:  []string{"i-synth-ev-prin-1", "i-synth-ev-guard-2", "i-synth-ev-prin-3"},
				Last:      asOf,
			},
		}

		chosen, traces := CompileResidentWithOptions(st, extras, 30720, CompileOptions{
			AsOfDay:         asOf,
			StandingProfile: StandingProfileApplicability,
			UnifiedLine:     true,
		})
		byID := make(map[string]bool, len(chosen))
		for _, c := range chosen {
			byID[c.ID] = true
		}
		if !byID["lg-synth-guardrail"] || !byID["ov:pattern:synth-principle"] {
			t.Fatalf("expected both unrelated guardrail and multi-evidence principle to stand; chosen=%v", byID)
		}
		trByID := make(map[string]entry.ExitTraceItem, len(traces))
		for _, tr := range traces {
			trByID[tr.ID] = tr
		}
		if tr := trByID["ov:pattern:synth-principle"]; tr.Disposition != entry.ExitDispStanding {
			t.Fatalf("ov:pattern:synth-principle trace = %+v, want standing", tr)
		}
	})

	t.Run("strict_identity_direct_vs_indirect_matrix", func(t *testing.T) {
		d := newApplicabilityGlobalDedup(4)
		d.add(Candidate{
			ID:         "lg-synth-guardrail",
			Bucket:     BucketGuardrail,
			L1:         true,
			FromLedger: true,
			LedgerRef:  "lg-synth-guardrail",
			CoveredIDs: []string{"i-synth-ev-guard-2"},
		}, nil)
		d.add(Candidate{
			ID:         "lr-synth-other-prin",
			Bucket:     BucketPrinciple,
			L1:         true,
			FromLedger: true,
			LedgerRef:  "lr-synth-other-prin",
			CoveredIDs: []string{"i-synth-ev-other"},
		}, nil)
		d.add(Candidate{
			ID:         "lr-synth-seed-rule",
			Bucket:     BucketContract,
			L1:         true,
			FromLedger: true,
			LedgerRef:  "lr-synth-seed-rule",
			CoveredIDs: []string{"i-synth-seed-l0"},
		}, nil)

		// Indirect expanded covIDs must NOT fold when bucket differs or LedgerRef differs.
		for _, tc := range []struct {
			name string
			cand Candidate
		}{
			{
				name: "distinct_ledger_ref_and_bucket",
				cand: Candidate{
					ID:         "ov:pattern:synth-a",
					Bucket:     BucketPrinciple,
					L1:         true,
					LedgerRef:  "lr-synth-principle",
					CoveredIDs: []string{"i-synth-ev-guard-2", "lg-synth-guardrail"},
				},
			},
			{
				name: "same_bucket_distinct_ledger_ref",
				cand: Candidate{
					ID:         "ov:pattern:synth-b",
					Bucket:     BucketPrinciple,
					L1:         true,
					LedgerRef:  "lr-synth-principle",
					CoveredIDs: []string{"i-synth-ev-other", "lr-synth-other-prin"},
				},
			},
			{
				name: "empty_ledger_ref_distinct_bucket",
				cand: Candidate{
					ID:         "ov:pattern:synth-c",
					Bucket:     BucketPrinciple,
					L1:         true,
					CoveredIDs: []string{"i-synth-ev-guard-2", "lg-synth-guardrail"},
				},
			},
		} {
			if covID, ok := d.strictIdentityCoverID(tc.cand, nil); ok {
				t.Fatalf("%s falsely folded strictly into %q", tc.name, covID)
			}
		}

		// Reverse order (e.g., floor principle added before deferred guardrail).
		rev := newApplicabilityGlobalDedup(2)
		rev.add(Candidate{
			ID:         "ov:pattern:synth-a",
			Bucket:     BucketPrinciple,
			L1:         true,
			LedgerRef:  "lr-synth-principle",
			CoveredIDs: []string{"i-synth-ev-guard-2", "lg-synth-guardrail"},
		}, nil)
		if covID, ok := rev.strictIdentityCoverID(Candidate{
			ID:         "lg-synth-guardrail",
			Bucket:     BucketGuardrail,
			L1:         true,
			FromLedger: true,
			LedgerRef:  "lg-synth-guardrail",
		}, nil); ok {
			t.Fatalf("reverse-order guardrail falsely folded strictly into %q", covID)
		}

		// Direct same LedgerRef (including cross-bucket) and L0 evidence coverage remain active.
		for _, tc := range []struct {
			name string
			cand Candidate
			want string
		}{
			{
				name: "explicit_same_ledger_ref_pt_lg",
				cand: Candidate{ID: "pt-synth-mirror", Bucket: BucketGuardrail, L1: true, LedgerRef: "lg-synth-guardrail"},
				want: "lg-synth-guardrail",
			},
			{
				name: "explicit_same_ledger_ref_cross_bucket",
				cand: Candidate{ID: "pt-synth-profile-link", Bucket: BucketProfile, L1: true, LedgerRef: "lr-synth-seed-rule"},
				want: "lr-synth-seed-rule",
			},
			{
				name: "explicit_direct_ledger_ref_l0_lr",
				cand: Candidate{ID: "i-synth-seed-l0", Bucket: BucketContract, LedgerRef: "lr-synth-seed-rule"},
				want: "lr-synth-seed-rule",
			},
			{
				name: "single_l0_evidence_covered",
				cand: Candidate{ID: "i-synth-ev-guard-2", Bucket: BucketContract},
				want: "lg-synth-guardrail",
			},
		} {
			got, ok := d.strictIdentityCoverID(tc.cand, nil)
			if !ok || got != tc.want {
				t.Fatalf("%s = (%q, %v), want (%q, true)", tc.name, got, ok, tc.want)
			}
		}
	})
}

func TestStandingOverflowBackfillsUserSovereignRespectingCapsAndTraces(t *testing.T) {
	const asOf = "2026-12-15"
	makeSized := func(tag string, totalBytes int, chunk string) string {
		target := max(len(tag)+2, totalBytes-residentOverhead)
		body := tag + ": " + strings.Repeat(chunk, (target-len(tag))/len(chunk)+1)
		return body[:target]
	}
	assertUniqueTraces := func(t *testing.T, traces []entry.ExitTraceItem) map[string]entry.ExitTraceItem {
		t.Helper()
		out := make(map[string]entry.ExitTraceItem, len(traces))
		for _, tr := range traces {
			if prev, dup := out[tr.ID]; dup {
				t.Fatalf("duplicate trace for %s: prev=%+v cur=%+v", tr.ID, prev, tr)
			}
			out[tr.ID] = tr
		}
		return out
	}

	t.Run("backfills_sovereign_rules_dedups_and_keeps_traces_consistent", func(t *testing.T) {
		const budget = 4000
		cands := []Candidate{
			{
				ID:                   "lr-synth-hard-base",
				Bucket:               BucketContract,
				L1:                   true,
				FromLedger:           true,
				Hard:                 true,
				Origin:               "user_authored",
				ConfirmedBy:          "user",
				HardReason:           "user_confirmed",
				UserOwned:            true,
				Text:                 makeSized("quartz-base", 2500, "qxqz "),
				ApplicabilityReading: synthUnlimitedCandidateReading("lr-synth-hard-base"),
			},
			{
				ID:                   "lr-synth-autohard-big",
				Bucket:               BucketContract,
				L1:                   true,
				FromLedger:           true,
				Hard:                 true,
				Origin:               "extracted",
				HardReason:           "violation_promoted",
				Score:                160,
				Text:                 makeSized("maple-big", 1600, "mvmb "),
				ApplicabilityReading: synthUnlimitedCandidateReading("lr-synth-autohard-big"),
			},
			{
				ID:                   "lr-synth-seed-605",
				Bucket:               BucketContract,
				L1:                   true,
				FromLedger:           true,
				SeedConfirmed:        true,
				LedgerRef:            "lr-synth-seed-605",
				Score:                140,
				Text:                 makeSized("linen-seed", 605, "lplw "),
				ApplicabilityReading: synthUnlimitedCandidateReading("lr-synth-seed-605"),
			},
			{
				ID:                   "i-synth-seed-dup",
				Bucket:               BucketContract,
				SeedConfirmed:        true,
				LedgerRef:            "lr-synth-seed-605",
				Score:                135,
				Text:                 makeSized("cobalt-dup", 190, "cfck "),
				ApplicabilityReading: synthUnlimitedCandidateReading("i-synth-seed-dup"),
			},
			{
				ID:                   "lr-synth-user-211",
				Bucket:               BucketContract,
				L1:                   true,
				FromLedger:           true,
				UserOwned:            true,
				Score:                130,
				Text:                 makeSized("cedar-user", 211, "dndj "),
				ApplicabilityReading: synthUnlimitedCandidateReading("lr-synth-user-211"),
			},
			{
				ID:                   "ov:pattern:synth-plain-120",
				Bucket:               BucketPrinciple,
				L1:                   true,
				Score:                100,
				Text:                 makeSized("saffron-plain", 120, "sgsy "),
				ApplicabilityReading: synthUnlimitedCandidateReading("ov:pattern:synth-plain-120"),
			},
			{
				ID:                   "lr-synth-edited-180",
				Bucket:               BucketPrinciple,
				L1:                   true,
				FromLedger:           true,
				UserEdited:           true,
				Score:                95,
				Text:                 makeSized("basalt-edit", 180, "btbv "),
				ApplicabilityReading: synthUnlimitedCandidateReading("lr-synth-edited-180"),
			},
		}

		var stats StandingYieldStats
		chosen, traces := ResidentWithinWithOptions(cands, budget, 0, ResidentOptions{
			StandingProfile: StandingProfileApplicability,
			AsOfDay:         asOf,
			YieldStats:      &stats,
		})
		got := make(map[string]bool, len(chosen))
		for _, c := range chosen {
			got[c.ID] = true
		}
		for _, wantID := range []string{"lr-synth-hard-base", "lr-synth-seed-605", "lr-synth-user-211", "lr-synth-edited-180"} {
			if !got[wantID] {
				t.Fatalf("expected user-sovereign candidate %s to be standing; chosen=%v", wantID, got)
			}
		}
		for _, dropID := range []string{"lr-synth-autohard-big", "i-synth-seed-dup", "ov:pattern:synth-plain-120"} {
			if got[dropID] {
				t.Fatalf("unexpected candidate %s in standing; chosen=%v", dropID, got)
			}
		}
		if used := StandingWireBytes(chosen); used != 3496 || stats.UsedBytes != used {
			t.Fatalf("used=%d stats.UsedBytes=%d, want 3496", used, stats.UsedBytes)
		}
		if stats.Total() != 2 {
			t.Fatalf("stats.Total()=%d, want 2 (stats=%+v)", stats.Total(), stats)
		}
		trByID := assertUniqueTraces(t, traces)
		for _, wantID := range []string{"lr-synth-seed-605", "lr-synth-user-211", "lr-synth-edited-180"} {
			if tr := trByID[wantID]; tr.Disposition != entry.ExitDispStanding || tr.ExcludeReason != "" {
				t.Fatalf("backfilled %s trace = %+v, want standing with empty reason", wantID, tr)
			}
		}
		if tr := trByID["i-synth-seed-dup"]; tr.Disposition != entry.ExitDispCoveredByStanding || tr.CoveredBy != "lr-synth-seed-605" {
			t.Fatalf("duplicate seed trace = %+v, want covered_by_standing -> lr-synth-seed-605", tr)
		}
		for _, yieldID := range []string{"lr-synth-autohard-big", "ov:pattern:synth-plain-120"} {
			if tr := trByID[yieldID]; tr.Disposition != entry.ExitDispRecallOnly || tr.ExcludeReason != entry.ExitReasonBudgetFull {
				t.Fatalf("yielded %s trace = %+v, want recall_only/budget_full", yieldID, tr)
			}
		}
	})

	t.Run("respects_band_byte_and_count_caps", func(t *testing.T) {
		const budget = 4000
		guardCapBytes, guardCapCount := applicabilityGuardrailPrimaryLimits(budget)
		profCapBytes, profCapCount := applicabilityBasicProfilePrimaryLimits(budget)
		chunks := []string{"mvmb ", "lplw ", "cfck ", "dndj ", "sgsy ", "btbv ", "hrhf ", "wnwj ", "kpkt ", "zdzf "}
		hardBase := Candidate{
			ID:                   "lr-synth-hard-cap",
			Bucket:               BucketContract,
			L1:                   true,
			FromLedger:           true,
			Hard:                 true,
			Origin:               "user_authored",
			ConfirmedBy:          "user",
			HardReason:           "user_confirmed",
			UserOwned:            true,
			Text:                 makeSized("quartz-cap", 2500, "qxqz "),
			ApplicabilityReading: synthUnlimitedCandidateReading("lr-synth-hard-cap"),
		}

		// Profile count cap: 10 x 100 B (fits mainRem=1500, capped at profCapCount=8).
		candsCount := []Candidate{
			hardBase,
			{
				ID:                   "lr-synth-autohard-cnt",
				Bucket:               BucketContract,
				L1:                   true,
				FromLedger:           true,
				Hard:                 true,
				Origin:               "extracted",
				HardReason:           "violation_promoted",
				Text:                 makeSized("alder-cap", 1600, "rmrn "),
				ApplicabilityReading: synthUnlimitedCandidateReading("lr-synth-autohard-cnt"),
			},
		}
		for i, ch := range chunks {
			id := fmt.Sprintf("pt-synth-cnt-%02d", i)
			candsCount = append(candsCount, Candidate{
				ID:                   id,
				Bucket:               BucketProfile,
				BasicIdentity:        true,
				UserOwned:            true,
				L1:                   true,
				Score:                120 - i,
				Text:                 makeSized(fmt.Sprintf("prof-%d", i), 100, ch),
				ApplicabilityReading: synthUnlimitedCandidateReading(id),
			})
		}
		chosenCnt, tracesCnt := ResidentWithinWithOptions(candsCount, budget, 0, ResidentOptions{
			StandingProfile: StandingProfileApplicability,
			AsOfDay:         asOf,
		})
		assertUniqueTraces(t, tracesCnt)
		profCnt, profCntBytes := 0, 0
		for _, c := range chosenCnt {
			if c.Bucket == BucketProfile {
				profCnt++
				profCntBytes += len(c.Text) + residentOverhead
			}
		}
		if profCnt != profCapCount || profCntBytes > profCapBytes {
			t.Fatalf("profile count backfill = %d (%d B), want count=%d bytes<=%d", profCnt, profCntBytes, profCapCount, profCapBytes)
		}

		// Guardrail byte cap under Class 6 pinned overflow: 3 x 300 B (cap=720 B -> 2 chosen).
		candsGuard := []Candidate{
			hardBase,
			{
				ID:                   "pin-synth-oversized",
				Bucket:               BucketContract,
				Pinned:               true,
				UserOwned:            true,
				L1:                   true,
				Text:                 makeSized("laurel-pin", 1600, "vcvx "),
				ApplicabilityReading: synthUnlimitedCandidateReading("pin-synth-oversized"),
			},
		}
		for i := 0; i < 3; i++ {
			id := fmt.Sprintf("lg-synth-cap-%02d", i)
			candsGuard = append(candsGuard, Candidate{
				ID:                   id,
				Bucket:               BucketGuardrail,
				GuardrailExempt:      true,
				UserOwned:            true,
				L1:                   true,
				Score:                120 - i,
				Text:                 makeSized(fmt.Sprintf("guard-%d", i), 300, chunks[i]),
				ApplicabilityReading: synthUnlimitedCandidateReading(id),
			})
		}
		chosenGuard, tracesGuard := ResidentWithinWithOptions(candsGuard, budget, 0, ResidentOptions{
			StandingProfile: StandingProfileApplicability,
			AsOfDay:         asOf,
		})
		assertUniqueTraces(t, tracesGuard)
		gCnt, gBytes := 0, 0
		for _, c := range chosenGuard {
			if c.Bucket == BucketGuardrail {
				gCnt++
				gBytes += len(c.Text) + residentOverhead
			}
		}
		if gCnt != 2 || gCnt > guardCapCount || gBytes > guardCapBytes {
			t.Fatalf("guardrail byte backfill = %d (%d B), want 2 (<=%d) and <=%d B", gCnt, gBytes, guardCapCount, guardCapBytes)
		}
	})

	t.Run("recovers_sovereign_after_floor_dedup_refund", func(t *testing.T) {
		const budget = BudgetTier12K
		makeHard := func(id string, sz int, chunk string) Candidate {
			return Candidate{
				ID:                   id,
				Bucket:               BucketContract,
				L1:                   true,
				FromLedger:           true,
				Hard:                 true,
				Origin:               "user_authored",
				ConfirmedBy:          "user",
				HardReason:           "user_confirmed",
				UserOwned:            true,
				Text:                 makeSized(id, sz, chunk),
				ApplicabilityReading: synthUnlimitedCandidateReading(id),
			}
		}
		cands := []Candidate{
			makeHard("lr-synth-hf-1", 3000, "qxqz "),
			makeHard("lr-synth-hf-2", 3000, "mvmb "),
			makeHard("lr-synth-hf-3", 3500, "lplw "),
			{
				ID:                   "lg-synth-dup-floor",
				Bucket:               BucketGuardrail,
				GuardrailExempt:      true,
				L1:                   true,
				FromLedger:           true,
				LedgerRef:            "lg-synth-dup-floor",
				Score:                150,
				Text:                 makeSized("cobalt-floor", 1000, "cfck "),
				ApplicabilityReading: synthUnlimitedCandidateReading("lg-synth-dup-floor"),
			},
			{
				ID:                   "lr-synth-seed-fill",
				Bucket:               BucketContract,
				L1:                   true,
				FromLedger:           true,
				SeedConfirmed:        true,
				Score:                140,
				Text:                 makeSized("cedar-fill", 900, "dndj "),
				ApplicabilityReading: synthUnlimitedCandidateReading("lr-synth-seed-fill"),
			},
			{
				ID:                   "lr-synth-seed-target",
				Bucket:               BucketContract,
				L1:                   true,
				FromLedger:           true,
				SeedConfirmed:        true,
				Score:                130,
				Text:                 makeSized("saffron-target", 605, "sgsy "),
				ApplicabilityReading: synthUnlimitedCandidateReading("lr-synth-seed-target"),
			},
			{
				ID:                   "ov:pattern:synth-floor-dup",
				Bucket:               BucketPrinciple,
				L1:                   true,
				LedgerRef:            "lg-synth-dup-floor",
				Score:                120,
				Text:                 makeSized("basalt-dup", 600, "btbv "),
				ApplicabilityReading: synthUnlimitedCandidateReading("ov:pattern:synth-floor-dup"),
			},
		}
		var stats StandingYieldStats
		chosen, traces := ResidentWithinWithOptions(cands, budget, 0, ResidentOptions{
			StandingProfile: StandingProfileApplicability,
			AsOfDay:         asOf,
			YieldStats:      &stats,
		})
		trByID := assertUniqueTraces(t, traces)
		if tr := trByID["lr-synth-seed-target"]; tr.Disposition != entry.ExitDispStanding {
			t.Fatalf("lr-synth-seed-target trace = %+v, want standing after floor refund", tr)
		}
		if tr := trByID["ov:pattern:synth-floor-dup"]; tr.Disposition != entry.ExitDispCoveredByStanding || tr.CoveredBy != "lg-synth-dup-floor" {
			t.Fatalf("ov:pattern:synth-floor-dup trace = %+v, want covered_by_standing -> lg-synth-dup-floor", tr)
		}
		if stats.Total() != 0 || StandingWireBytes(chosen) != 12005 {
			t.Fatalf("stats.Total()=%d wire=%d, want 0 and 12005", stats.Total(), StandingWireBytes(chosen))
		}
	})
}
