package memsrc

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestNucleus4KSegmentBudgetsAndGenericAdmission(t *testing.T) {
	var cands []Candidate

	// Segment 0: Core identity candidates exceeding 500 B in aggregate.
	for i := 0; i < 10; i++ {
		cands = append(cands, Candidate{
			ID:            fmt.Sprintf("id-core-%02d", i),
			Text:          fmt.Sprintf("[画] Botanical archivist focusing on greenhouse records and seasonal catalog number %02d.", i),
			Bucket:        BucketProfile,
			BasicIdentity: true,
			Facet:         string(entry.Persona),
			Domain:        WireDomainWork, // Core identity is allowed even when tagged work.
			Score:         90 - i,
			Days:          10,
			Last:          "2026-12-10",
		})
	}

	// Segment 1: Cross-scene hard redlines + hot slot exceeding 1800 B in aggregate.
	for i := 0; i < 25; i++ {
		cands = append(cands, Candidate{
			ID:          fmt.Sprintf("hard-rule-%02d", i),
			Text:        fmt.Sprintf("[硬] Always double-check greenhouse moisture gauges and archive checklist item %02d before sealing.", i),
			Bucket:      BucketContract,
			Hard:        true,
			HardReason:  "user_confirmed",
			ConfirmedBy: "user",
			UserOwned:   true,
			Facet:       string(entry.Workflow),
			Domain:      WireDomainGeneral,
			Score:       100 - i,
			Days:        12,
			Last:        "2026-12-10",
		})
	}

	// Segment 2: User-sovereign core (class >= 3) fitting within 900 B (so Seg 3 still gets its own room).
	for i := 0; i < 6; i++ {
		cands = append(cands, Candidate{
			ID:            fmt.Sprintf("sov-seed-%02d", i),
			Text:          fmt.Sprintf("Keep botanical field summaries concise and structured for review item %02d.", i),
			Bucket:        BucketContract,
			UserOwned:     true,
			SeedConfirmed: true,
			Facet:         string(entry.Interaction),
			Domain:        WireDomainGeneral,
			Score:         80 - i,
			Days:          8,
			Last:          "2026-12-10",
		})
	}

	// Segment 3: General meta-principles exceeding 600 B in aggregate.
	for i := 0; i < 15; i++ {
		cands = append(cands, Candidate{
			ID:     fmt.Sprintf("prin-meta-%02d", i),
			Text:   fmt.Sprintf("[原] Prefer direct measurements over assumptions during seasonal review %02d.", i),
			Bucket: BucketPrinciple,
			Facet:  string(entry.Judgement),
			Domain: WireDomainGeneral,
			Score:  70 - i,
			Days:   6,
			Last:   "2026-12-10",
		})
	}

	// Generic exclusions (must NEVER enter nucleus4k standing):
	// 1. facet == tools
	cands = append(cands, Candidate{
		ID:        "excl-tools-1",
		Text:      "Run greenhouse sensor diagnostic script before starting pump.",
		Bucket:    BucketContract,
		Hard:      true,
		UserOwned: true,
		Facet:     string(entry.Tools),
		Domain:    WireDomainGeneral,
		Score:     999,
		Last:      "2026-12-10",
	})
	// 2. non-general domain (work) on non-identity rule
	cands = append(cands, Candidate{
		ID:        "excl-work-domain-1",
		Text:      "[硬] Log every greenhouse shipment in the warehouse binder.",
		Bucket:    BucketContract,
		Hard:      true,
		UserOwned: true,
		Facet:     string(entry.Workflow),
		Domain:    WireDomainWork,
		Score:     999,
		Last:      "2026-12-10",
	})
	// 3. synthetic candidate with empty Domain but track:life subject
	cands = append(cands, Candidate{
		ID:        "excl-synth-life-1",
		Text:      "[硬] Keep kitchen herb pots watered on Sundays.",
		Bucket:    BucketContract,
		Hard:      true,
		UserOwned: true,
		Facet:     string(entry.Workflow),
		Subjects:  []string{"track:life", "kitchen"},
		Score:     999,
		Last:      "2026-12-10",
	})
	// 4. health domain even on identity candidate
	cands = append(cands, Candidate{
		ID:            "excl-health-1",
		Text:          "[画] Daily allergy medication reminder.",
		Bucket:        BucketProfile,
		BasicIdentity: true,
		Facet:         string(entry.Persona),
		Subjects:      []string{"track:health"},
		Score:         999,
		Last:          "2026-12-10",
	})
	// 5. personal detail item (must stay in entity recall, not 4 KB nucleus)
	cands = append(cands, Candidate{
		ID:             "excl-personal-detail-1",
		Text:           "[画] Prefers oolong tea during afternoon reading.",
		Bucket:         BucketProfile,
		PersonalDetail: true,
		UserOwned:      true,
		Facet:          string(entry.Persona),
		Domain:         WireDomainGeneral,
		Score:          999,
		Last:           "2026-12-10",
	})
	// 6. scoped via production Scope field
	cands = append(cands, Candidate{
		ID:        "excl-scoped-field-1",
		Text:      "[硬] Label library return carts by call number prefix.",
		Bucket:    BucketContract,
		Hard:      true,
		UserOwned: true,
		Facet:     string(entry.Workflow),
		Domain:    WireDomainGeneral,
		Scope:     "project:library",
		Score:     999,
		Last:      "2026-12-10",
	})
	// 7. limited where via production ApplicabilityReading fold path
	limitedReading := settle.ReadEntryClaims(&entry.Entry{
		ID:     "excl-limited-fold-1",
		Status: entry.Stable,
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "greenhouse"}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/gh-1", Day: "2026-12-10", N: 1,
			Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: "Lock greenhouse skylights during storms.",
		}},
	}, nil, "", settle.ClaimsContext{KnownProjects: []string{"greenhouse"}})
	cands = append(cands, Candidate{
		ID:                   "excl-limited-fold-1",
		Text:                 "[硬] Keep conservatory skylights locked during storms.",
		Bucket:               BucketContract,
		Hard:                 true,
		UserOwned:            true,
		Facet:                string(entry.Workflow),
		Domain:               WireDomainGeneral,
		ApplicabilityReading: &limitedReading,
		Score:                999,
		Last:                 "2026-12-10",
	})

	chosen, traces := ResidentWithinWithOptions(cands, Nucleus4KContentBudgetBytes, 100, ResidentOptions{
		StandingProfile: StandingProfileNucleus4K,
		AsOfDay:         "2026-12-10",
	})

	var totalBytes, seg0Bytes, seg1Bytes, seg2Bytes, seg3Bytes int
	chosenIDs := make(map[string]bool, len(chosen))
	for _, c := range chosen {
		chosenIDs[c.ID] = true
		sz := len(c.Text) + residentOverhead
		totalBytes += sz
		switch {
		case strings.HasPrefix(c.ID, "id-core-"):
			seg0Bytes += sz
		case strings.HasPrefix(c.ID, "hard-rule-"):
			seg1Bytes += sz
		case strings.HasPrefix(c.ID, "sov-seed-"):
			seg2Bytes += sz
		case strings.HasPrefix(c.ID, "prin-meta-"):
			seg3Bytes += sz
		}
	}

	if totalBytes > Nucleus4KContentBudgetBytes {
		t.Fatalf("total standing bytes %d exceeded Nucleus4KContentBudgetBytes (%d)", totalBytes, Nucleus4KContentBudgetBytes)
	}
	if seg0Bytes == 0 || seg0Bytes > Nucleus4KSeg0IdentityBytes {
		t.Fatalf("seg0 bytes = %d, want in (0, %d]", seg0Bytes, Nucleus4KSeg0IdentityBytes)
	}
	if seg1Bytes == 0 || seg1Bytes > Nucleus4KSeg1HardHotBytes {
		t.Fatalf("seg1 bytes = %d, want in (0, %d]", seg1Bytes, Nucleus4KSeg1HardHotBytes)
	}
	if seg2Bytes == 0 || seg2Bytes > Nucleus4KSeg2SovereignBytes {
		t.Fatalf("seg2 bytes = %d, want in (0, %d]", seg2Bytes, Nucleus4KSeg2SovereignBytes)
	}
	if seg3Bytes == 0 || seg3Bytes > Nucleus4KSeg3PrincipleBytes {
		t.Fatalf("seg3 bytes = %d, want in (0, %d]", seg3Bytes, Nucleus4KSeg3PrincipleBytes)
	}

	for _, forbidden := range []string{
		"excl-tools-1",
		"excl-work-domain-1",
		"excl-synth-life-1",
		"excl-health-1",
		"excl-personal-detail-1",
		"excl-scoped-field-1",
		"excl-limited-fold-1",
	} {
		if chosenIDs[forbidden] {
			t.Fatalf("generic admission filter failed: %s must not enter nucleus4k standing", forbidden)
		}
	}
	if len(traces) == 0 {
		t.Fatal("expected non-empty ExitTrace under nucleus4k")
	}
}

func TestNucleus4KZeroLossFromApplicability32KBaselineAndDemotedRankFloor(t *testing.T) {
	st := &store.State{
		Entries: map[string]*entry.Entry{},
	}
	for i := 0; i < 30; i++ {
		id := fmt.Sprintf("e-rule-%02d", i)
		dom := ""
		facet := entry.Workflow
		if i%3 == 1 {
			dom = entry.Work
		} else if i%3 == 2 {
			facet = entry.Tools
		}
		st.Entries[id] = &entry.Entry{
			ID:     id,
			Facet:  facet,
			Grain:  entry.Action,
			Type:   "rule",
			Text:   fmt.Sprintf("Verify greenhouse watering valve checklist step %02d before closing the conservatory doors.", i),
			Status: entry.Stable,
			Pinned: i < 4,
			Origin: entry.SelfReport,
			Domain: dom,
			Object: "greenhouse",
			Last:   "2026-12-10",
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{{
				Source: entry.SrcChat, Ref: "chats/gh-main", Day: "2026-12-10", N: i + 1,
				Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: fmt.Sprintf("Check valve step %02d.", i),
			}},
		}
	}

	// Build a 32 KB applicability baseline.
	appRes, _, err := HubPageWith(st, nil, nil, Params{
		Contribution:    "memory",
		Limit:           200,
		AsOfDay:         "2026-12-10",
		StandingProfile: StandingProfileApplicability,
		ResidentBytes:   ApplicabilityMaxResidentBytes,
		UnifiedLine:     true,
	})
	if err != nil {
		t.Fatalf("applicability baseline: %v", err)
	}
	var baselineStandingIDs []string
	for _, e := range appRes.Entries {
		if e.Standing {
			baselineStandingIDs = append(baselineStandingIDs, e.ID)
		}
	}
	if len(baselineStandingIDs) == 0 {
		t.Fatal("expected non-empty applicability standing baseline")
	}

	// Compile full nucleus4k pool.
	nucRes, _, err := HubPageWith(st, nil, nil, Params{
		Contribution:    "memory",
		Limit:           200,
		AsOfDay:         "2026-12-10",
		StandingProfile: StandingProfileNucleus4K,
		ResidentBytes:   Nucleus4KContentBudgetBytes,
		UnifiedLine:     true,
	})
	if err != nil {
		t.Fatalf("nucleus4k page: %v", err)
	}
	if nucRes.StandingBytes != Nucleus4KTotalBudgetBytes {
		t.Fatalf("nucleus4k StandingBytes = %d, want %d", nucRes.StandingBytes, Nucleus4KTotalBudgetBytes)
	}

	// Verify 100% zero-loss invariants.
	rep := VerifyZeroLossPool(baselineStandingIDs, nucRes.Entries, nil)
	if !rep.Pass || rep.CoverageRate != 1.0 || len(rep.LostIDs) != 0 || len(rep.LowRankMigratedIDs) != 0 {
		t.Fatalf("zero-loss verification failed: %+v", rep)
	}
	if rep.Nucleus4KStandingBytes > Nucleus4KContentBudgetBytes {
		t.Fatalf("standing bytes %d > %d", rep.Nucleus4KStandingBytes, Nucleus4KContentBudgetBytes)
	}

	// Migrated active items must remain in dynamic recall with guaranteed rank 760..880.
	byID := make(map[string]Entry, len(nucRes.Entries))
	for _, e := range nucRes.Entries {
		byID[e.ID] = e
	}
	checkedDemoted := 0
	for _, id := range baselineStandingIDs {
		e, ok := byID[id]
		if !ok {
			t.Fatalf("baseline ID %s missing from nucleus4k pool", id)
		}
		if !e.Standing {
			checkedDemoted++
			if e.Status != "active" {
				t.Fatalf("migrated entry %s has status %q, want active", id, e.Status)
			}
			if e.Rank < Nucleus4KDemotedRankMin || e.Rank > Nucleus4KDemotedRankMax {
				t.Fatalf("migrated entry %s rank = %d, want in [%d, %d]", id, e.Rank, Nucleus4KDemotedRankMin, Nucleus4KDemotedRankMax)
			}
		}
	}
	if checkedDemoted == 0 {
		t.Fatal("expected at least one baseline entry to migrate from standing to dynamic recall")
	}
}

func TestStripStandingScopeParensPreservesBodyConditions(t *testing.T) {
	// 1. Conditional permission rules written inside the rule body MUST NEVER
	// have their parenthesized conditions stripped (prevents widening grants).
	grantZH := "[硬] 可以直接推送到主分支（仅在用户明确授权后）"
	if got := exitline.StripStandingScopeParens(grantZH, grantZH); got != grantZH {
		t.Fatalf("conditional grant body must be preserved verbatim: got %q want %q", got, grantZH)
	}
	grantEN := "[硬] May push directly to main (only after explicit user confirmation)"
	if got := exitline.StripStandingScopeParens(grantEN, grantEN); got != grantEN {
		t.Fatalf("conditional grant body (EN) must be preserved verbatim: got %q want %q", got, grantEN)
	}
	// Body-level scope parenthetical is also part of the user rule body and must stay untouched.
	bodyScoped := "[硬] 归档温室记录前先核对日期（仅在温室项目生效）"
	if got := exitline.StripStandingScopeParens(bodyScoped, bodyScoped); got != bodyScoped {
		t.Fatalf("rule body parenthetical must remain intact: got %q want %q", got, bodyScoped)
	}

	// 2. Only fixed machine provenance or pending-verification tags in an exitline-appended
	// tail are stripped; user condition sections ("适用：", "情境：", "例外：", "两端：", "并排：")
	// are preserved 100% verbatim.
	core := "[硬] 归档温室记录前先核对日期"
	pureMachineTail := grantZH + "（适用范围待核实；适用对象待核实；来源：chats/c1）〔出自 greenhouse-a〕"
	if got := exitline.StripStandingScopeParens(pureMachineTail, grantZH); got != grantZH {
		t.Fatalf("expected only fixed machine tags stripped while body condition kept: got %q want %q", got, grantZH)
	}

	// 3. Nested parentheses in appended tail: balanced depth matching must preserve
	// outer and inner clauses verbatim without swallowing preceding text.
	nestedTail := core + "（适用：发布前；例外：紧急修复（需事后补审））"
	if got := exitline.StripStandingScopeParens(nestedTail, core); got != nestedTail {
		t.Fatalf("nested parenthetical tail must be preserved intact: got %q want %q", got, nestedTail)
	}
	nestedWithMachine := core + "（适用：发布前；例外：紧急修复（需事后补审）；适用范围待核实）"
	if got := exitline.StripStandingScopeParens(nestedWithMachine, core); got != nestedTail {
		t.Fatalf("nested paren tail should drop only machine tag: got %q want %q", got, nestedTail)
	}
	// Non-empty prefix text before trailing paren ("before") must be strictly preserved.
	withBefore := core + " 补充说明（来源：chats/c1）"
	if got := exitline.StripStandingScopeParens(withBefore, core); got != core+" 补充说明" {
		t.Fatalf("before-paren tail text must be preserved: got %q want %q", got, core+" 补充说明")
	}
	// Unbalanced parentheses must be returned untouched.
	unbalanced := core + "（适用：发布前（未闭合）"
	if got := exitline.StripStandingScopeParens(unbalanced, core); got != unbalanced {
		t.Fatalf("unbalanced paren tail must be returned verbatim: got %q want %q", got, unbalanced)
	}

	// 4. Situation clause containing "在项目" must NEVER be dropped by substring matching.
	situationTail := core + "（情境：在项目上线前核对清单；适用范围待核实）"
	wantSituation := core + "（情境：在项目上线前核对清单）"
	if got := exitline.StripStandingScopeParens(situationTail, core); got != wantSituation {
		t.Fatalf("situation clause containing '在项目' must be preserved: got %q want %q", got, wantSituation)
	}

	// 5. Multi-clause exception tail (sub-clauses after semicolon without repeated prefix)
	// plus poles/side-notes must remain intact while fixed provenance tags are stripped.
	multiExcTail := core + "（例外：夜间维护窗口除外；在项目紧急修复时除外；来源：chats/c1）"
	wantMultiExc := core + "（例外：夜间维护窗口除外；在项目紧急修复时除外）"
	if got := exitline.StripStandingScopeParens(multiExcTail, core); got != wantMultiExc {
		t.Fatalf("multi-clause exception tail must be preserved: got %q want %q", got, wantMultiExc)
	}
	polesAndNotes := core + "（两端：干燥→缓慢喷雾；湿润→暂停；并排：冬季隔日检查；〔出自 greenhouse-a〕）"
	wantPolesAndNotes := core + "（两端：干燥→缓慢喷雾；湿润→暂停；并排：冬季隔日检查）"
	if got := exitline.StripStandingScopeParens(polesAndNotes, core); got != wantPolesAndNotes {
		t.Fatalf("poles and side-notes must be preserved: got %q want %q", got, wantPolesAndNotes)
	}
}

func TestNucleus4KSeg3AcceptsOnlyMetaPrinciples(t *testing.T) {
	cands := []Candidate{
		{
			ID:     "prin-valid-1",
			Text:   "[原] Prefer direct measurements over assumptions during seasonal review.",
			Bucket: BucketPrinciple,
			Facet:  string(entry.Judgement),
			Domain: WireDomainGeneral,
			Score:  60,
			Days:   4,
			Last:   "2026-12-10",
		},
		{
			ID:     "soft-non-sovereign-1",
			Text:   "Keep desk stationery arranged neatly by color.",
			Bucket: BucketContract,
			Facet:  string(entry.Workflow),
			Domain: WireDomainGeneral,
			Score:  95,
			Days:   3,
			Last:   "2026-12-10",
		},
		{
			ID:     "world-fact-1",
			Text:   "Greenhouse east wing holds twelve cedar benches.",
			Bucket: BucketContract,
			Facet:  string(entry.World),
			Domain: WireDomainGeneral,
			Score:  99,
			Days:   5,
			Last:   "2026-12-10",
		},
	}

	chosen, traces := ResidentWithinWithOptions(cands, Nucleus4KContentBudgetBytes, 20, ResidentOptions{
		StandingProfile: StandingProfileNucleus4K,
		AsOfDay:         "2026-12-10",
	})
	chosenIDs := make(map[string]bool, len(chosen))
	for _, c := range chosen {
		chosenIDs[c.ID] = true
	}
	if !chosenIDs["prin-valid-1"] {
		t.Fatalf("expected general meta-principle to enter Seg 3, got chosen=%+v", chosenIDs)
	}
	if chosenIDs["soft-non-sovereign-1"] || chosenIDs["world-fact-1"] {
		t.Fatalf("non-principle soft/fact candidates must NOT fall through into Seg 3: chosen=%+v", chosenIDs)
	}
	traceByID := make(map[string]entry.ExitTraceItem, len(traces))
	for _, tr := range traces {
		traceByID[tr.ID] = tr
	}
	for _, id := range []string{"soft-non-sovereign-1", "world-fact-1"} {
		tr := traceByID[id]
		if tr.Disposition != entry.ExitDispRecallOnly || tr.ExcludeReason != "nucleus4k_non_nucleus_recall_only" {
			t.Fatalf("expected %s to stay recall_only/nucleus4k_non_nucleus_recall_only, got %+v", id, tr)
		}
	}
}

func TestNucleus4KAutoHardHotOverflowDoesNotStarveSeg2OrSeg3AndZeroLoss(t *testing.T) {
	// Part 1: Direct nucleus4k allocator verification — excess evidence_auto auto-hard
	// rules in BucketHot exceeding Seg 1's 1800 B cap must yield to dynamic recall,
	// never spill into Seg 2 or starve Seg 3 general meta-principles.
	var cands []Candidate
	cands = append(cands, Candidate{
		ID:          "seg1-confirmed-hard",
		Text:        "[硬] Always verify botanical vault lock seals before closing: " + strings.Repeat("check latch plate ", 38),
		Bucket:      BucketContract,
		FromLedger:  true,
		Hard:        true,
		Origin:      "user_authored",
		ConfirmedBy: "user",
		HardReason:  "user_confirmed",
		UserOwned:   true,
		Domain:      WireDomainGeneral,
		Score:       100,
		Days:        10,
		Last:        "2026-12-10",
	})
	autoHardNouns := []string{
		"orchard irrigation manifold",
		"library map drawer rollers",
		"greenhouse misting solenoid",
		"pottery glaze mixing vat",
	}
	for i, noun := range autoHardNouns {
		cands = append(cands, Candidate{
			ID:             fmt.Sprintf("seg1-auto-hard-%02d", i),
			Text:           fmt.Sprintf("[硬] Auto hard rule %d0%d for %s: %s", i+1, i+5, noun, strings.Repeat(fmt.Sprintf("check-%d-valve ", i+1), 40)),
			Bucket:         BucketHot,
			FromLedger:     true,
			Hard:           true,
			Origin:         "extracted",
			ConfirmedBy:    "evidence_auto",
			HardReason:     "violation_promoted",
			Domain:         WireDomainGeneral,
			ViolationCount: 8 - i,
			Score:          95 - i,
			Days:           6,
			Last:           "2026-12-10",
		})
	}
	// Seg 2 user-sovereign seeds + confirmed_by=user active rule.
	cands = append(cands,
		Candidate{
			ID:            "seg2-seed-1",
			Text:          "Keep seasonal orchard harvest logs dated by picking row.",
			Bucket:        BucketContract,
			FromLedger:    true,
			Origin:        "seed_confirmed",
			ConfirmedBy:   "seed",
			SeedConfirmed: true,
			Domain:        WireDomainGeneral,
			Score:         80,
			Days:          5,
			Last:          "2026-12-10",
		},
		Candidate{
			ID:          "seg2-confirmed-user-1",
			Text:        "Double-check herbarium specimen tags before archiving trays.",
			Bucket:      BucketContract,
			FromLedger:  true,
			Origin:      "extracted",
			ConfirmedBy: "user",
			Domain:      WireDomainGeneral,
			Score:       79,
			Days:        5,
			Last:        "2026-12-10",
		},
	)
	// Seg 3 general meta-principles.
	for i, text := range []string{
		"[原] Favor direct physical measurements over secondhand estimates during audits.",
		"[原] Keep seasonal checklists concise enough to scan before starting work.",
	} {
		cands = append(cands, Candidate{
			ID:     fmt.Sprintf("seg3-prin-%02d", i),
			Text:   text,
			Bucket: BucketPrinciple,
			Facet:  string(entry.Judgement),
			Domain: WireDomainGeneral,
			Score:  70 - i,
			Days:   6,
			Last:   "2026-12-10",
		})
	}

	chosen, traces := ResidentWithinWithOptions(cands, Nucleus4KContentBudgetBytes, 100, ResidentOptions{
		StandingProfile: StandingProfileNucleus4K,
		AsOfDay:         "2026-12-10",
	})
	chosenIDs := make(map[string]bool, len(chosen))
	seg1Bytes := 0
	autoHardStanding := 0
	for _, c := range chosen {
		chosenIDs[c.ID] = true
		if strings.HasPrefix(c.ID, "seg1-") {
			seg1Bytes += len(c.Text) + residentOverhead
		}
		if strings.HasPrefix(c.ID, "seg1-auto-hard-") {
			autoHardStanding++
		}
	}
	if seg1Bytes > Nucleus4KSeg1HardHotBytes {
		t.Fatalf("Seg 1 bytes %d exceeded cap %d (auto-hard spilled out of Seg 1)", seg1Bytes, Nucleus4KSeg1HardHotBytes)
	}
	if autoHardStanding >= len(autoHardNouns) {
		t.Fatalf("expected excess evidence_auto auto-hard rules to yield at Seg 1 cap, got %d/%d standing", autoHardStanding, len(autoHardNouns))
	}
	for _, wantID := range []string{"seg2-seed-1", "seg2-confirmed-user-1", "seg3-prin-00", "seg3-prin-01"} {
		if !chosenIDs[wantID] {
			t.Fatalf("expected %s in nucleus4k standing (must not be starved by evidence_auto auto-hard)", wantID)
		}
	}
	traceByID := make(map[string]entry.ExitTraceItem, len(traces))
	for _, tr := range traces {
		traceByID[tr.ID] = tr
	}
	for i := range autoHardNouns {
		id := fmt.Sprintf("seg1-auto-hard-%02d", i)
		if chosenIDs[id] {
			continue
		}
		tr := traceByID[id]
		if tr.Disposition != entry.ExitDispRecallOnly || tr.ExcludeReason != entry.ExitReasonBudgetFull {
			t.Fatalf("overflowed auto-hard %s trace = %+v, want recall_only/budget_full", id, tr)
		}
	}

	// Part 2: End-to-end HubPageWith check confirming overflowed evidence_auto
	// auto-hard rules remain in the dynamic recall pool (standing=false, status=active,
	// zero loss) while Seg 3 general meta-principles stay standing.
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"e-backing-hard": {
				ID: "e-backing-hard", Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
				Text: "Verify botanical vault lock seals before closing.", Status: entry.Stable,
				Origin: entry.SelfReport, Last: "2026-12-10", Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
				Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/vault", Day: "2026-12-10", N: 1, Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: "Check vault seals."}},
			},
			"e-prin-meta": {
				ID: "e-prin-meta", Facet: entry.Judgement, Grain: entry.Class, Type: "principle",
				Text: "Prefer direct greenhouse readings over memory during weekly reviews.", Status: entry.Stable,
				Origin: entry.Behavior, Last: "2026-12-10", Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
				Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/review", Day: "2026-12-10", N: 1, Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: "Use direct readings."}},
			},
		},
	}
	var ledgerItems []entry.ResidentLedgerItem
	ledgerItems = append(ledgerItems, entry.ResidentLedgerItem{
		ID: "lr-confirmed-vault", Kind: entry.LedgerKindRule, Scope: "global", Polarity: "check",
		Text:           "Always verify botanical vault lock seals before closing: " + strings.Repeat("check latch plate ", 38),
		Status:         entry.LedgerStatusHard,
		Origin:         "user_authored",
		ConfirmedBy:    "user",
		HardReason:     "user_confirmed",
		EvidenceCount:  3,
		CoveredIDs:     []string{"e-backing-hard"},
		LastEvidenceAt: "2026-12-10",
	})
	for i, noun := range autoHardNouns {
		eid := fmt.Sprintf("e-auto-backing-%02d", i)
		st.Entries[eid] = &entry.Entry{
			ID: eid, Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
			Text: fmt.Sprintf("Check %s sensor reading.", noun), Status: entry.Stable,
			Origin: entry.Behavior, Last: "2026-12-10", Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: fmt.Sprintf("chats/s-%d", i), Day: "2026-12-10", N: 1, Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: fmt.Sprintf("Inspect %s.", noun)}},
		}
		ledgerItems = append(ledgerItems, entry.ResidentLedgerItem{
			ID:                   fmt.Sprintf("lr-auto-hot-%02d", i),
			Kind:                 entry.LedgerKindRule,
			Scope:                "global",
			Polarity:             "check",
			Text:                 fmt.Sprintf("Auto hard directive %d0%d for %s: %s", i+1, i+7, noun, strings.Repeat(fmt.Sprintf("verify-%d-gauge ", i+1), 40)),
			Status:               entry.LedgerStatusHard,
			Origin:               "extracted",
			ConfirmedBy:          "evidence_auto",
			HardReason:           "violation_promoted",
			StandingDisqualified: true,
			HotSlotEligible:      true,
			EvidenceCount:        4,
			ViolationCount:       6 - i,
			RecentViol14d:        2,
			CoveredIDs:           []string{eid},
			LastEvidenceAt:       "2026-12-10",
			LastViolationAt:      "2026-12-10",
		})
	}
	extras := []Extra{
		{
			LedgerItems: ledgerItems,
		},
		{
			Entry: Entry{
				ID:     "ov:pattern:meta01",
				Facet:  string(entry.Judgement),
				Text:   "[原] Favor direct physical measurements over secondhand estimates during audits.",
				Status: "active",
			},
			Last:     "2026-12-10",
			Score:    75,
			Kind:     entry.KindUnderstanding,
			L1Kind:   "principle",
			Evidence: []string{"e-prin-meta"},
			Body:     "Favor direct physical measurements over secondhand estimates during audits.",
			Prefix:   PrincipleTag,
		},
	}

	res, _, err := HubPageWith(st, nil, extras, Params{
		Contribution:    "memory",
		Limit:           200,
		AsOfDay:         "2026-12-10",
		StandingProfile: StandingProfileNucleus4K,
		ResidentBytes:   Nucleus4KContentBudgetBytes,
		UnifiedLine:     true,
	})
	if err != nil {
		t.Fatalf("HubPageWith nucleus4k: %v", err)
	}
	byID := make(map[string]Entry, len(res.Entries))
	for _, e := range res.Entries {
		byID[e.ID] = e
	}
	if e, ok := byID["ov:pattern:meta01"]; !ok || !e.Standing {
		t.Fatalf("expected Seg 3 general meta-principle ov:pattern:meta01 to be standing, got ok=%v standing=%v", ok, e.Standing)
	}
	demotedAutoHard := 0
	for i := range autoHardNouns {
		id := fmt.Sprintf("lr-auto-hot-%02d", i)
		e, ok := byID[id]
		if !ok {
			t.Fatalf("auto-hard %s missing from nucleus4k pool (zero-loss violated)", id)
		}
		if e.Status != "active" {
			t.Fatalf("auto-hard %s status = %q, want active", id, e.Status)
		}
		if !e.Standing {
			demotedAutoHard++
			if e.Rank < Nucleus4KDemotedRankMin || e.Rank > Nucleus4KDemotedRankMax {
				t.Fatalf("demoted auto-hard %s rank = %d, want in [%d, %d]", id, e.Rank, Nucleus4KDemotedRankMin, Nucleus4KDemotedRankMax)
			}
		}
	}
	if demotedAutoHard == 0 {
		t.Fatalf("expected at least one overflowed evidence_auto auto-hard rule to yield into dynamic recall")
	}
}

func TestNucleus4KFallbackShortEnforcesPhase0Admission(t *testing.T) {
	// Tight 1500 B budget where a large sovereign filler leaves room only for
	// short fallbacks: oversized general primary carriers cannot fit, so tryAdmit
	// evaluates FallbackShort. Non-general (domain=work), tools, scoped,
	// personal-detail, retired-source, tombstoned, and Hub-rulebook-covered short
	// carriers MUST be rejected, while a Phase-0-clean general short carrier MUST
	// be admitted.
	filler := Candidate{
		ID:            "sov-filler-general",
		Text:          strings.Repeat("Confirm orchard harvest tags before crating apples. ", 20),
		Bucket:        BucketContract,
		UserOwned:     true,
		SeedConfirmed: true,
		Domain:        WireDomainGeneral,
		Score:         99,
		Last:          "2026-12-10",
	}
	makeOversized := func(id string, score int, fb Candidate) Candidate {
		fbCopy := fb
		return Candidate{
			ID:            id,
			Text:          fmt.Sprintf("Oversized general protocol %s: %s", id, strings.Repeat("document seasonal conservatory calibration readings carefully ", 10)),
			Bucket:        BucketContract,
			UserOwned:     true,
			SeedConfirmed: true,
			Domain:        WireDomainGeneral,
			FallbackShort: &fbCopy,
			Score:         score,
			Last:          "2026-12-10",
		}
	}

	cands := []Candidate{
		filler,
		makeOversized("lr-gen-with-work-short", 97, Candidate{
			ID:            "e-short-work",
			Text:          "Log warehouse shipping manifests on Friday.",
			Bucket:        BucketContract,
			UserOwned:     true,
			SeedConfirmed: true,
			Domain:        WireDomainWork,
		}),
		makeOversized("lr-gen-with-tools-short", 96, Candidate{
			ID:            "e-short-tools",
			Text:          "Run pump diagnostic script before watering.",
			Bucket:        BucketContract,
			Facet:         string(entry.Tools),
			UserOwned:     true,
			SeedConfirmed: true,
			Domain:        WireDomainGeneral,
		}),
		makeOversized("lr-gen-with-scoped-short", 95, Candidate{
			ID:            "e-short-scoped",
			Text:          "Lock west annex skylight during hailstorms.",
			Bucket:        BucketContract,
			Scope:         "project:west-annex",
			UserOwned:     true,
			SeedConfirmed: true,
			Domain:        WireDomainGeneral,
		}),
		makeOversized("lr-gen-with-personal-short", 94, Candidate{
			ID:             "e-short-personal",
			Text:           "Prefers jasmine tea during afternoon reading.",
			Bucket:         BucketContract,
			PersonalDetail: true,
			UserOwned:      true,
			SeedConfirmed:  true,
			Domain:         WireDomainGeneral,
		}),
		makeOversized("lr-gen-with-retired-short", 93, Candidate{
			ID:            "e-short-retired",
			Text:          "Sync checklists with docs/retired-orchard-log.md weekly.",
			Bucket:        BucketContract,
			UserOwned:     true,
			SeedConfirmed: true,
			Domain:        WireDomainGeneral,
		}),
		makeOversized("lr-gen-with-tombstoned-short", 92, Candidate{
			ID:            "e-short-tombstoned",
			Text:          "Verify orchard frost blankets before dusk.",
			Bucket:        BucketContract,
			UserOwned:     true,
			SeedConfirmed: true,
			Domain:        WireDomainGeneral,
		}),
		makeOversized("lr-gen-with-rulebook-short", 91, Candidate{
			ID:            "e-short-rulebook-dup",
			Text:          "Keep glasshouse storm shutters latched overnight.",
			Bucket:        BucketContract,
			UserOwned:     true,
			SeedConfirmed: true,
			Domain:        WireDomainGeneral,
		}),
		makeOversized("lr-gen-with-general-short", 90, Candidate{
			ID:            "e-short-general-ok",
			Text:          "Check greenhouse vents before noon.",
			Bucket:        BucketContract,
			UserOwned:     true,
			SeedConfirmed: true,
			Domain:        WireDomainGeneral,
		}),
	}

	chosen, _ := ResidentWithinWithOptions(cands, 1500, 50, ResidentOptions{
		StandingProfile: StandingProfileNucleus4K,
		AsOfDay:         "2026-12-10",
		ActiveSources: map[string]bool{
			"docs/active-orchard-log.md":  true,
			"docs/retired-orchard-log.md": false,
		},
		Tombstones: []entry.LineageTombstone{{
			LedgerRef: "e-short-tombstoned",
			MarkedBy:  "user",
			MarkedAt:  "2026-12-10",
			Reason:    "rejected_short_carrier",
		}},
		HubRulebook: []RulebookRule{{
			ID:       "rb-storm-01",
			Rulebook: "conservatory-ops",
			Key:      "storm.shutters",
			Text:     "Keep glasshouse storm shutters latched overnight.",
		}},
	})
	chosenIDs := make(map[string]bool, len(chosen))
	for _, c := range chosen {
		chosenIDs[c.ID] = true
	}
	for _, forbidden := range []string{
		"e-short-work",
		"e-short-tools",
		"e-short-scoped",
		"e-short-personal",
		"e-short-retired",
		"e-short-tombstoned",
		"e-short-rulebook-dup",
	} {
		if chosenIDs[forbidden] {
			t.Fatalf("Phase 0 admission must reject FallbackShort %s from nucleus4k standing", forbidden)
		}
	}
	if !chosenIDs["e-short-general-ok"] {
		t.Fatalf("expected Phase-0-clean general FallbackShort e-short-general-ok to enter nucleus4k standing; got %+v", chosenIDs)
	}
}
