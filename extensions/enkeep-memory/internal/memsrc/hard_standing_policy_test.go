package memsrc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// TestHardStandingSelectionMatchesWireExport verifies that every ledger rule selected into
// standing by CompileResident is exported with Standing=true, empty Categories, and empty
// OriginSpace by PageWith across dirty persisted tags, ops keywords, confirmed-hard, auto-hard,
// and regular rule combinations.
func TestHardStandingSelectionMatchesWireExport(t *testing.T) {
	prevNow := nowFn
	nowFn = func() time.Time { return time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC) }
	defer func() { nowFn = prevNow }()

	st := &store.State{Entries: map[string]*entry.Entry{}}
	ledgerItems := []entry.ResidentLedgerItem{
		{
			ID: "lr-aaaaaaaa01", Kind: entry.LedgerKindRule, Scope: "global", Polarity: "check",
			CompactText: "Always rinse greenhouse shears before moving between tomato beds.",
			Status:      entry.LedgerStatusHard, Origin: "seed_confirmed", ConfirmedBy: "seed",
			HardReason: "seed_hard", Categories: []string{entry.CatLegalID}, OriginSpace: "life-space",
			LastEvidenceAt: "2026-12-01", PermissionPolarity: entry.PermissionRestrictOrVerify,
		},
		{
			ID: "lr-aaaaaaaa02", Kind: entry.LedgerKindRule, Scope: "global", Polarity: "act",
			CompactText: "Check docker container health and inspect systemctl logs before restarting the library kiosk.",
			Status:      entry.LedgerStatusHard, Origin: "extracted", ConfirmedBy: "user",
			HardReason: "user_confirmed", MemoryClassV06: string(entry.ClassOpsRunbook),
			LastEvidenceAt: "2026-12-01", PermissionPolarity: entry.PermissionRestrictOrVerify,
		},
		{
			ID: "lr-aaaaaaaa03", Kind: entry.LedgerKindRule, Scope: "global", Polarity: "communicate",
			CompactText: "Label every pantry spice jar with harvest month and roasting date.",
			Status:      entry.LedgerStatusHard, Origin: "extracted", ConfirmedBy: "evidence_auto",
			HardReason: "violation_promoted", ViolationCount: 3, Categories: []string{entry.CatHealth},
			OriginSpace: "health", LastEvidenceAt: "2026-12-01", PermissionPolarity: entry.PermissionNeutral,
		},
		{
			ID: "lr-aaaaaaaa04", Kind: entry.LedgerKindRule, Scope: "global", Polarity: "route",
			CompactText: "Sort returned reference books onto the quiet reading cart before reshelving.",
			Status:      entry.LedgerStatusActive, Origin: "user_authored", ConfirmedBy: "user",
			Categories: []string{entry.CatFinance}, OriginSpace: "life-space",
			LastEvidenceAt: "2026-12-05", PermissionPolarity: entry.PermissionNeutral,
		},
		{
			ID: "lg-aaaaaaaa05", Kind: entry.LedgerKindGuardrail, Scope: "global",
			Text:   "Short kitchen notes on the whiteboard do not mean dinner plans were canceled.",
			Status: entry.LedgerStatusActive, Origin: "seed_confirmed", GuardrailExempt: true,
			LastEvidenceAt:     "2026-12-02",
			Categories:         []string{entry.CatEmotion},
			OriginSpace:        "life-space",
			EvidenceCount:      4,
			MemoryClassV06:     string(entry.ClassUniversalContract),
			PermissionPolarity: entry.PermissionNeutral,
		},
	}
	extras := []Extra{{LedgerItems: ledgerItems}}

	chosen, _ := CompileResident(st, extras, BudgetTierMax)
	stoodIDs := map[string]bool{}
	for _, c := range chosen {
		stoodIDs[c.ID] = true
	}
	for _, r := range ledgerItems {
		if !stoodIDs[r.ID] {
			t.Fatalf("expected ledger item %s to enter standing; stood=%v", r.ID, stoodIDs)
		}
	}

	res, _, err := PageWith(st, nil, extras, Params{Contribution: "memory", Limit: 100, ResidentBytes: BudgetTierMax})
	if err != nil {
		t.Fatalf("PageWith failed: %v", err)
	}
	wireByID := map[string]Entry{}
	for _, e := range res.Entries {
		wireByID[e.ID] = e
	}
	for id := range stoodIDs {
		e, ok := wireByID[id]
		if !ok {
			t.Fatalf("standing ledger item %s missing from PageWith export", id)
		}
		if !e.Standing {
			t.Errorf("standing ledger item %s exported with Standing=false: %+v", id, e)
		}
		if len(e.Categories) != 0 || e.OriginSpace != "" {
			t.Errorf("standing ledger item %s leaked Categories=%v or OriginSpace=%q", id, e.Categories, e.OriginSpace)
		}
	}
}

// TestPayloadFirstDirtyTagsAndBodySensitiveCase2 verifies Payload-First gating on ledger rules:
//   - Case 1: clean body carrying stale persisted Categories/OriginSpace stands and exports with nil Categories & empty OriginSpace;
//   - Case 2: body carrying actual sensitive legal_id payload is gated to recall_only/sensitive_scene_gated with Standing=false
//     and preserves Categories=["legal_id"] in recall export.
func TestPayloadFirstDirtyTagsAndBodySensitiveCase2(t *testing.T) {
	prevNow := nowFn
	nowFn = func() time.Time { return time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC) }
	defer func() { nowFn = prevNow }()

	st := &store.State{Entries: map[string]*entry.Entry{}}
	extras := []Extra{{
		LedgerItems: []entry.ResidentLedgerItem{
			{
				ID: "lr-dirty00001", Kind: entry.LedgerKindRule, Scope: "global", Polarity: "check",
				CompactText: "Always double-check seed packet germination years before sowing.",
				Status:      entry.LedgerStatusHard, Origin: "seed_confirmed", ConfirmedBy: "seed",
				HardReason: "seed_hard", Categories: []string{entry.CatLegalID}, OriginSpace: "life-space",
				LastEvidenceAt: "2026-12-01", PermissionPolarity: entry.PermissionRestrictOrVerify,
			},
			{
				ID: "lr-case200002", Kind: entry.LedgerKindRule, Scope: "global", Polarity: "check",
				CompactText: "占位记录：归档前核对护照与身份证复印件编号，再封存进资料袋。",
				Status:      entry.LedgerStatusHard, Origin: "seed_confirmed", ConfirmedBy: "seed",
				HardReason: "seed_hard", Categories: []string{entry.CatLegalID}, OriginSpace: "life-space",
				LastEvidenceAt: "2026-12-01", PermissionPolarity: entry.PermissionRestrictOrVerify,
			},
		},
	}}

	chosen, traces := CompileResident(st, extras, BudgetTierMax)
	stood := map[string]bool{}
	for _, c := range chosen {
		stood[c.ID] = true
	}
	if !stood["lr-dirty00001"] {
		t.Fatal("Case 1 rule lr-dirty00001 with dirty persisted tags but clean body must stand")
	}
	if stood["lr-case200002"] {
		t.Fatal("Case 2 rule lr-case200002 with sensitive payload in body must NOT stand")
	}
	traceByID := map[string]entry.ExitTraceItem{}
	for _, tr := range traces {
		traceByID[tr.ID] = tr
	}
	if tr := traceByID["lr-case200002"]; tr.Disposition != entry.ExitDispRecallOnly || tr.ExcludeReason != entry.ExitReasonSensitiveSceneGated {
		t.Fatalf("Case 2 trace = %+v, want recall_only/sensitive_scene_gated", tr)
	}

	res, _, err := PageWith(st, nil, extras, Params{Contribution: "memory", Limit: 50, ResidentBytes: BudgetTierMax})
	if err != nil {
		t.Fatalf("PageWith failed: %v", err)
	}
	byID := map[string]Entry{}
	for _, e := range res.Entries {
		byID[e.ID] = e
	}
	dirtyWire := byID["lr-dirty00001"]
	if !dirtyWire.Standing || len(dirtyWire.Categories) != 0 || dirtyWire.OriginSpace != "" {
		t.Errorf("Case 1 wire export = %+v, want Standing=true Categories=nil OriginSpace=\"\"", dirtyWire)
	}
	case2Wire := byID["lr-case200002"]
	if case2Wire.Standing {
		t.Errorf("Case 2 wire export must have Standing=false: %+v", case2Wire)
	}
	if !slices.Equal(case2Wire.Categories, []string{entry.CatLegalID}) {
		t.Errorf("Case 2 recall wire Categories = %v, want [%q]", case2Wire.Categories, entry.CatLegalID)
	}
}

// TestConfirmedHardDualBucketHotFullStillStandsInBand2 verifies that when the same confirmed-hard
// rule appears in both hotPool and contPrimary while Band 0 is already filled by 8 pinned lines,
// Step 0 still admits the confirmed-hard rule into SlotBand2Hard without dropping it.
func TestConfirmedHardDualBucketHotFullStillStandsInBand2(t *testing.T) {
	cands := []Candidate{
		{ID: "i-pin-1", Bucket: BucketHot, Pinned: true, UserOwned: true, Score: 200, Text: "Return archive keys before closing the library desk."},
		{ID: "i-pin-2", Bucket: BucketHot, Pinned: true, UserOwned: true, Score: 199, Text: "Shut the pilot valve after roasting kitchen grain."},
		{ID: "i-pin-3", Bucket: BucketHot, Pinned: true, UserOwned: true, Score: 198, Text: "Latch glass skylights during greenhouse wind gusts."},
		{ID: "i-pin-4", Bucket: BucketHot, Pinned: true, UserOwned: true, Score: 197, Text: "Unplug the band saw before changing workshop blades."},
		{ID: "i-pin-5", Bucket: BucketHot, Pinned: true, UserOwned: true, Score: 196, Text: "Label flour sacks with the exact milling date."},
		{ID: "i-pin-6", Bucket: BucketHot, Pinned: true, UserOwned: true, Score: 195, Text: "Verify checksums before moving backup tapes."},
		{ID: "i-pin-7", Bucket: BucketHot, Pinned: true, UserOwned: true, Score: 194, Text: "Drain irrigation lines before the earliest frost."},
		{ID: "i-pin-8", Bucket: BucketHot, Pinned: true, UserOwned: true, Score: 193, Text: "Lock lens cabinets after evening studio shoots."},
		{
			ID: "lr-hot000001", Bucket: BucketHot, Kind: entry.KindRules, L1: true, FromLedger: true,
			Hard: true, Origin: "seed_confirmed", ConfirmedBy: "seed", HardReason: "seed_hard",
			RecentViol14d: 3, Score: 150, Text: "[硬] Check soil moisture depth before running drip irrigation timers.",
		},
		{
			ID: "lr-hot000001", Bucket: BucketContract, Kind: entry.KindRules, L1: true, FromLedger: true,
			Hard: true, Origin: "seed_confirmed", ConfirmedBy: "seed", HardReason: "seed_hard",
			RecentViol14d: 3, Score: 150, Text: "[硬] Check soil moisture depth before running drip irrigation timers.",
		},
	}

	chosen, traces := ResidentWithinWithOptions(cands, BudgetTierMax, ResidentMostFor(BudgetTierMax), ResidentOptions{
		AllocMode: StandingAllocV06,
		AsOfDay:   "2026-12-11",
	})

	hotCount := 0
	var hotIDs []string
	foundHard := false
	for _, c := range chosen {
		if c.Bucket == BucketHot {
			hotCount++
			hotIDs = append(hotIDs, c.ID)
		}
		if c.ID == "lr-hot000001" {
			foundHard = true
		}
	}
	if hotCount != 8 {
		t.Fatalf("expected 8 pinned hot-slot lines, got %d: %v", hotCount, hotIDs)
	}
	if !foundHard {
		t.Fatal("confirmed-hard rule lr-hot000001 must stand in Band 2 even when Band 0 is full")
	}
	traceByID := map[string]entry.ExitTraceItem{}
	for _, tr := range traces {
		traceByID[tr.ID] = tr
	}
	if tr := traceByID["lr-hot000001"]; tr.Disposition != entry.ExitDispStanding || tr.Slot != SlotBand2Hard {
		t.Fatalf("lr-hot000001 trace = %+v, want standing/%s", tr, SlotBand2Hard)
	}
}

func distinctStandingLine(slot int, targetBytes int) string {
	// Each slot uses a disjoint slice of CJK Unified Ideographs so pairwise bigram Jaccard is 0.
	base := rune(0x4e00 + slot*70)
	var b strings.Builder
	for i := 0; b.Len()+3 <= targetBytes; i++ {
		b.WriteRune(base + rune(i%68))
	}
	return b.String()
}

// TestPairwiseGuardrailSuppressionAndReverseClosure verifies:
//   - Confirmed-hard rule suppresses a same-identity non-ledger guardrail (covered_by_standing / superseded_by_hard);
//   - Step 0 does NOT falsely kill co-evidenced or text-similar profile lines, pinned hot lines, or dangling guardrails;
//   - Two text-similar confirmed-hard rules deduplicate to only the higher-ranked rule;
//   - Non-hard selection remains byte-identical when no confirmed-hard rules are present.
func TestPairwiseGuardrailSuppressionAndReverseClosure(t *testing.T) {
	sharedTextA := "Confirm garden irrigation schedule and valve labels before watering the herb terraces."
	nearTextA := "Confirm garden irrigation schedule and valve labels before watering the herb beds."
	sharedTextB := "Prefers quiet morning reading hours at the community library oak table without interruptions."
	nearTextB := "Prefers quiet morning reading hours at the community library oak table without background music."

	cands := []Candidate{
		{
			ID: "lr-1111111111", Bucket: BucketContract, Kind: entry.KindRules, L1: true, FromLedger: true,
			Hard: true, Origin: "user_authored", ConfirmedBy: "user", HardReason: "user_confirmed",
			Score: 160, EvidenceIDs: []string{"ev-shared-1"}, CoveredIDs: []string{"ev-shared-1"},
			Text: "[硬] " + sharedTextA,
		},
		{
			ID: "lr-1111111112", Bucket: BucketContract, Kind: entry.KindRules, L1: true, FromLedger: true,
			Hard: true, Origin: "seed_confirmed", ConfirmedBy: "seed", HardReason: "seed_hard",
			Score: 158, EvidenceIDs: []string{"ev-shared-2"}, CoveredIDs: []string{"ev-shared-2"},
			Text: "[硬] " + sharedTextB,
		},
		{
			ID: "lr-2222222222", Bucket: BucketContract, Kind: entry.KindRules, L1: true, FromLedger: true,
			Hard: true, Origin: "seed_confirmed", ConfirmedBy: "seed", HardReason: "seed_hard",
			Score: 140, Text: "[硬] " + nearTextA,
		},
		// Same-identity non-ledger guardrail -> must be suppressed by lr-1111111111.
		{
			ID: "pt-1111111111", Bucket: BucketGuardrail, Kind: entry.KindRules, L1: true, FromLedger: false,
			GuardrailExempt: true, LedgerRef: "lr-1111111111", Score: 155, TraceKind: TraceKindGuardrail,
			Text: "[界] Avoid changing terrace valves without reviewing the schedule first.",
		},
		// Co-evidenced & text-similar profile line (against lr-1111111112) -> MUST survive Step 0 isolation.
		{
			ID: "pt-prof000001", Bucket: BucketProfile, Kind: entry.KindUnderstanding, L1: true, FromLedger: false,
			Score: 130, EvidenceIDs: []string{"ev-shared-2"}, TraceKind: TraceKindPortraitClaim,
			Text: "[画] " + nearTextB,
		},
		// Text-similar pinned hot-slot line (against lr-1111111111) -> MUST survive Step 0 isolation.
		{
			ID: "i-pin00000001", Bucket: BucketHot, Kind: entry.KindRules, Pinned: true, UserOwned: true,
			Score: 200, Text: nearTextA,
		},
		// Dangling-reference guardrail -> MUST survive untouched.
		{
			ID: "pt-dangle0001", Bucket: BucketGuardrail, Kind: entry.KindRules, L1: true, FromLedger: false,
			GuardrailExempt: true, LedgerRef: "lg-missing999", Score: 145, TraceKind: TraceKindGuardrail,
			Text: "[界] Brief greenhouse checklist marks do not indicate an abandoned project.",
		},
		// Unrelated non-hard contract.
		{
			ID: "lr-reg0000001", Bucket: BucketContract, Kind: entry.KindRules, L1: true, FromLedger: true,
			Score: 100, Polarity: "communicate",
			Text: "List book call numbers beside titles when organizing library reading carts.",
		},
	}

	chosen, traces := ResidentWithinWithOptions(cands, BudgetTierMax, ResidentMostFor(BudgetTierMax), ResidentOptions{
		AllocMode: StandingAllocV06,
		AsOfDay:   "2026-12-11",
	})

	stood := map[string]bool{}
	for _, c := range chosen {
		stood[c.ID] = true
	}
	if !stood["lr-1111111111"] || !stood["lr-1111111112"] {
		t.Fatalf("confirmed-hard rules must stand; stood=%v", stood)
	}
	if stood["pt-1111111111"] {
		t.Fatal("same-identity non-ledger guardrail pt-1111111111 must be suppressed by lr-1111111111")
	}
	if stood["lr-2222222222"] {
		t.Fatal("text-similar second confirmed-hard lr-2222222222 must be deduplicated against lr-1111111111")
	}
	for _, mustKeep := range []string{"pt-prof000001", "i-pin00000001", "pt-dangle0001", "lr-reg0000001"} {
		if !stood[mustKeep] {
			t.Errorf("candidate %s must be preserved (Step 0 isolation / non-hard preservation); stood=%v", mustKeep, stood)
		}
	}

	traceByID := map[string]entry.ExitTraceItem{}
	for _, tr := range traces {
		traceByID[tr.ID] = tr
	}
	ptTr := traceByID["pt-1111111111"]
	if ptTr.Disposition != entry.ExitDispCoveredByStanding || ptTr.CoveredBy != "lr-1111111111" || ptTr.ExcludeReason != entry.ExitReasonSupersededByHard {
		t.Errorf("pt-1111111111 trace = %+v, want covered_by_standing/lr-1111111111/superseded_by_hard", ptTr)
	}

	// Non-hard baseline: verify selection is deterministic and unaffected when no confirmed-hard rules exist.
	nonHardOnly := []Candidate{
		{ID: "nh-1", Bucket: BucketContract, Kind: entry.KindRules, L1: true, FromLedger: true, Score: 110, Polarity: "check", Text: "Weigh flour on the kitchen scale before mixing sourdough starter."},
		{ID: "nh-2", Bucket: BucketContract, Kind: entry.KindRules, L1: true, FromLedger: true, Score: 105, Polarity: "act", Text: "Keep library study lamp switches turned off after midnight closing."},
		{ID: "nh-3", Bucket: BucketPrinciple, Kind: entry.KindUnderstanding, L1: true, Score: 95, Text: "Prefer gradual soil amendments over single heavy fertilizer doses."},
	}
	gotA, _ := ResidentWithinWithOptions(nonHardOnly, BudgetTierMax, ResidentMostFor(BudgetTierMax), ResidentOptions{AllocMode: StandingAllocV06, AsOfDay: "2026-12-11"})
	gotB := ResidentWithin(nonHardOnly, BudgetTierMax, ResidentMostFor(BudgetTierMax))
	if len(gotA) != len(gotB) || len(gotA) != 3 {
		t.Fatalf("non-hard selection changed: lenA=%d lenB=%d", len(gotA), len(gotB))
	}
	for i := range gotA {
		if gotA[i].ID != gotB[i].ID || gotA[i].Text != gotB[i].Text {
			t.Fatalf("non-hard output mismatch at %d: %+v vs %+v", i, gotA[i], gotB[i])
		}
	}
}

// TestScaleStandingBudget16KProportionalYield verifies 16K proportional yielding:
//   - 45 confirmed-hard rules (~8,500 net B) + full Band 0/1A/1B/2-non-hard/3 pools within 16,384 B;
//   - All 45 confirmed-hard rules stand with 0 drops and 0 truncation; total wire bytes <= 16,384 B;
//   - remAlloc Cap0/Cap1A/Cap1B/Cap2/Cap3 all scale proportionally by rem/bNet, non-hard Band 2 & Band 3 yield
//     proportionally, and no non-hard band is starved to zero;
//   - When hardNetUsed == 0, scaleStandingBudget returns alloc byte-identically.
func TestScaleStandingBudget16KProportionalYield(t *testing.T) {
	baseAlloc := AllocateStandingBudget(BudgetTierMax)
	if zeroScaled := scaleStandingBudget(baseAlloc, 0); zeroScaled != baseAlloc {
		t.Fatalf("scaleStandingBudget(alloc, 0) = %+v, want exact base %+v", zeroScaled, baseAlloc)
	}

	var cands []Candidate
	pols := []string{"check", "act", "communicate", "route"}
	hardNetExpected := 0
	slot := 0
	for i := 0; i < 45; i++ {
		// Distinct 189-byte net texts so pairwise Jaccard is 0 and 45 rules sum to ~8,505 net B.
		txt := "[硬] " + distinctStandingLine(slot, 189)
		slot++
		hardNetExpected += netLineBytes(txt)
		cands = append(cands, Candidate{
			ID: fmt.Sprintf("lr-hard%04d", i), Bucket: BucketContract, Kind: entry.KindRules, L1: true, FromLedger: true,
			Hard: true, Origin: "seed_confirmed", ConfirmedBy: "seed", HardReason: "seed_hard",
			Score: 180 - i, Polarity: pols[i%len(pols)], Text: txt,
		})
	}
	// Band 0 hot-slot candidates.
	for i := 0; i < 4; i++ {
		cands = append(cands, Candidate{
			ID: fmt.Sprintf("hot-%02d", i), Bucket: BucketHot, Pinned: true, UserOwned: true, Score: 200 - i,
			Text: distinctStandingLine(slot, 120),
		})
		slot++
	}
	// Band 1A guardrails.
	for i := 0; i < 8; i++ {
		cands = append(cands, Candidate{
			ID: fmt.Sprintf("lg-guard%02d", i), Bucket: BucketGuardrail, Kind: entry.KindRules, L1: true, FromLedger: true,
			GuardrailExempt: true, Score: 150 - i,
			Text: "[界] " + distinctStandingLine(slot, 120),
		})
		slot++
	}
	// Band 1B profile items.
	for i := 0; i < 6; i++ {
		cands = append(cands, Candidate{
			ID: fmt.Sprintf("pt-prof%02d", i), Bucket: BucketProfile, Kind: entry.KindUnderstanding, L1: true, Score: 140 - i,
			Text: "[画] " + distinctStandingLine(slot, 120),
		})
		slot++
	}
	// Band 2 non-hard contracts (30 distinct items).
	for i := 0; i < 30; i++ {
		cands = append(cands, Candidate{
			ID: fmt.Sprintf("lr-reg%04d", i), Bucket: BucketContract, Kind: entry.KindRules, L1: true, FromLedger: true,
			Score: 110 - i, Polarity: pols[i%len(pols)],
			Text: distinctStandingLine(slot, 150),
		})
		slot++
	}
	// Band 3 principles (25 distinct items).
	for i := 0; i < 25; i++ {
		cands = append(cands, Candidate{
			ID: fmt.Sprintf("ov:pattern:pr%02d", i), Bucket: BucketPrinciple, Kind: entry.KindUnderstanding, L1: true, Score: 100 - i,
			Text: distinctStandingLine(slot, 150),
		})
		slot++
	}

	remAlloc := scaleStandingBudget(baseAlloc, hardNetExpected)
	wantScale := float64(baseAlloc.NetBytes-hardNetExpected) / float64(baseAlloc.NetBytes)
	if remAlloc.Cap0 != int(math.Floor(float64(baseAlloc.Cap0)*wantScale)) ||
		remAlloc.Cap1A != int(math.Floor(float64(baseAlloc.Cap1A)*wantScale)) ||
		remAlloc.Cap1B != int(math.Floor(float64(baseAlloc.Cap1B)*wantScale)) ||
		remAlloc.Cap2 != int(math.Floor(float64(baseAlloc.Cap2)*wantScale)) {
		t.Fatalf("remAlloc caps did not scale proportionally: base=%+v rem=%+v scale=%.4f", baseAlloc, remAlloc, wantScale)
	}
	if remAlloc.Cap3 >= baseAlloc.Cap3 || remAlloc.Cap3 >= 3776 {
		t.Fatalf("expected scaled Cap3 < 3776 and < base Cap3 (%d), got %d", baseAlloc.Cap3, remAlloc.Cap3)
	}

	chosen, _ := ResidentWithinWithOptions(cands, BudgetTierMax, ResidentMostFor(BudgetTierMax), ResidentOptions{
		AllocMode: StandingAllocV06,
		AsOfDay:   "2026-12-11",
	})

	totalWire := 0
	hardCount := 0
	nonHardByBucket := map[string]int{}
	for _, c := range chosen {
		totalWire += len(c.Text) + residentOverhead
		if c.IsConfirmedHard() {
			hardCount++
			if strings.Contains(c.Text, "[已截断]") || strings.Contains(c.Text, "…") {
				t.Errorf("confirmed-hard rule %s was truncated: %q", c.ID, c.Text)
			}
			if !strings.HasPrefix(c.Text, HardTag) {
				t.Errorf("confirmed-hard rule %s lost [硬] prefix: %q", c.ID, c.Text)
			}
		} else {
			nonHardByBucket[c.Bucket]++
		}
	}
	if hardCount != 45 {
		t.Fatalf("confirmed-hard standing count = %d, want 45 (0 dropped)", hardCount)
	}
	if totalWire > BudgetTierMax {
		t.Fatalf("total wire bytes = %d > %d", totalWire, BudgetTierMax)
	}
	for _, b := range []string{BucketHot, BucketGuardrail, BucketProfile, BucketContract, BucketPrinciple} {
		if nonHardByBucket[b] == 0 {
			t.Errorf("non-hard bucket %s was starved to 0; counts=%v", b, nonHardByBucket)
		}
	}
	if nonHardByBucket[BucketContract] >= 30 || nonHardByBucket[BucketPrinciple] >= 25 {
		t.Errorf("expected Band 2 non-hard contracts and Band 3 principles to yield proportionally; counts=%v", nonHardByBucket)
	}
}

// TestFormatResidentLineVisibleTruncationAndConfirmedHardMaxText verifies visible truncation keeping suffixes:
//   - 380 B unpunctuated Chinese line with exception suffix returns non-empty valid UTF-8 <= 360 B,
//     preserves the full suffix, carries visible "[已截断]", and contains no bare "…";
//   - Oversized suffix that leaves < minBodyBytes returns "" (never drops suffix) and traces line_over_budget;
//   - 500 B confirmed-hard ledger rule bypasses the 360 B narrow cap (even at 4K room) and outputs intact.
func TestFormatResidentLineVisibleTruncationAndConfirmedHardMaxText(t *testing.T) {
	unpunctBody := strings.Repeat("秋季花园土壤翻耕修剪浇水整理步骤说明", 8) // 432 B unpunctuated Chinese
	suffix := "（例外：雨天花园休整期间除外）"
	got := FormatResidentLine(unpunctBody, suffix, ContractTextMost)
	if got == "" || len(got) > ContractTextMost || !utf8.ValidString(got) {
		t.Fatalf("FormatResidentLine returned invalid result len=%d: %q", len(got), got)
	}
	if !strings.HasSuffix(got, suffix) {
		t.Fatalf("FormatResidentLine dropped or altered suffix: %q", got)
	}
	if !strings.Contains(got, "[已截断]") || strings.Contains(got, "…") {
		t.Fatalf("FormatResidentLine must include [已截断] and no bare ellipsis: %q", got)
	}

	// Suffix so long that minBodyBytes cannot fit: must return "" rather than dropping suffix.
	hugeSuffix := "（例外：" + strings.Repeat("遇到极端暴雨冰雹霜冻台风天气时顺延安排", 8) + "）"
	if gotTooLong := FormatResidentLine("短正文内容不会因为例外过长而被静默丢掉例外条款。", hugeSuffix, ContractTextMost); gotTooLong != "" {
		t.Fatalf("oversized suffix must return empty string instead of dropping suffix, got %q", gotTooLong)
	}

	// End-to-end CompileResident: oversized-suffix non-hard rule traces excluded/line_over_budget;
	// 500 B confirmed-hard rule outputs intact without 360 B truncation (even in 4K compact room).
	longHardText := strings.Repeat("在社区图书馆编目古籍善本前必须逐页核对索书号卡片、拍照登记破损位置并放入无酸保护盒。", 4)
	if len(longHardText) <= ContractTextMost {
		t.Fatalf("test fixture bug: expected len > %d, got %d", ContractTextMost, len(longHardText))
	}
	st := &store.State{Entries: map[string]*entry.Entry{}}
	extras := []Extra{{
		LedgerItems: []entry.ResidentLedgerItem{
			{
				ID: "lr-longhard01", Kind: entry.LedgerKindRule, Scope: "global", Polarity: "check",
				Text: longHardText, Status: entry.LedgerStatusHard, Origin: "user_authored",
				ConfirmedBy: "user", HardReason: "user_confirmed", LastEvidenceAt: "2026-12-05",
				PermissionPolarity: entry.PermissionRestrictOrVerify,
			},
			{
				ID: "lr-oversuf002", Kind: entry.LedgerKindRule, Scope: "global", Polarity: "act",
				Text: "常规规则正文。", Exception: strings.Repeat("超长例外条款内容避免静默丢弃", 12),
				Status: entry.LedgerStatusActive, Origin: "user_authored", LastEvidenceAt: "2026-12-05",
				PermissionPolarity: entry.PermissionNeutral,
			},
		},
	}}
	chosen, traces := CompileResident(st, extras, BudgetTier4K)
	var gotHardText string
	for _, c := range chosen {
		if c.ID == "lr-longhard01" {
			gotHardText = c.Text
		}
	}
	if !strings.Contains(gotHardText, longHardText) || strings.Contains(gotHardText, "[已截断]") {
		t.Fatalf("500B confirmed-hard rule must not be truncated by 360B/compact cap, got len=%d: %q", len(gotHardText), gotHardText)
	}
	traceByID := map[string]entry.ExitTraceItem{}
	for _, tr := range traces {
		traceByID[tr.ID] = tr
	}
	if tr := traceByID["lr-oversuf002"]; tr.Disposition != entry.ExitDispExcluded || tr.ExcludeReason != entry.ExitReasonLineOverBudget {
		t.Fatalf("lr-oversuf002 trace = %+v, want excluded/line_over_budget", tr)
	}
}

// TestHardWorkflowPolicy60DayDecayExemption verifies that 90-day quiet workflow_policy hard rules
// (both confirmed-hard and auto-hard) remain admitted while non-hard 90-day quiet workflow_policy decays.
func TestHardWorkflowPolicy60DayDecayExemption(t *testing.T) {
	cands := []Candidate{
		{
			ID: "lr-wf-conf01", Bucket: BucketContract, Kind: entry.KindRules, L1: true, FromLedger: true,
			Hard: true, Origin: "seed_confirmed", ConfirmedBy: "seed", HardReason: "seed_hard",
			MemoryClassV06: string(entry.ClassWorkflowPolicy), Last: "2026-09-01", Score: 150,
			Text: "[硬] Audit library catalog exports before publishing quarterly shelf indexes.",
		},
		{
			ID: "lr-wf-auto02", Bucket: BucketContract, Kind: entry.KindRules, L1: true, FromLedger: true,
			Hard: true, Origin: "extracted", ConfirmedBy: "evidence_auto", HardReason: "violation_promoted",
			MemoryClassV06: string(entry.ClassWorkflowPolicy), Last: "2026-09-01", Score: 140,
			Text: "[硬] Archive greenhouse watering logs at the end of each growing season.",
		},
		{
			ID: "lr-wf-reg003", Bucket: BucketContract, Kind: entry.KindRules, L1: true, FromLedger: true,
			Hard: false, Origin: "extracted",
			MemoryClassV06: string(entry.ClassWorkflowPolicy), Last: "2026-09-01", Score: 160,
			Text: "Rotate kitchen spice rack trays on the first Monday of every month.",
		},
	}

	chosen, traces := ResidentWithinWithOptions(cands, BudgetTierMax, ResidentMostFor(BudgetTierMax), ResidentOptions{
		AllocMode: StandingAllocV06,
		AsOfDay:   "2026-12-11",
	})
	stood := map[string]bool{}
	for _, c := range chosen {
		stood[c.ID] = true
	}
	if !stood["lr-wf-conf01"] || !stood["lr-wf-auto02"] {
		t.Fatalf("90-day quiet workflow_policy hard rules must stand; stood=%v", stood)
	}
	if stood["lr-wf-reg003"] {
		t.Fatal("90-day quiet non-hard workflow_policy rule must decay")
	}
	traceByID := map[string]entry.ExitTraceItem{}
	for _, tr := range traces {
		traceByID[tr.ID] = tr
	}
	if tr := traceByID["lr-wf-reg003"]; tr.Disposition != entry.ExitDispRecallOnly || tr.ExcludeReason != entry.ExitReasonEphemeralExpired {
		t.Errorf("decayed non-hard trace = %+v, want recall_only/ephemeral_expired", tr)
	}
}

// TestRuntimeConfirmedHardAbsentAlert verifies that a confirmed-hard rule dropped due to total byte cap
// emits a text-free hard_absent_alert audit log, while whitelisted absences (ledger_tombstoned,
// superseded_by_hard, Hub rulebook coverage) emit no alert.
func TestRuntimeConfirmedHardAbsentAlert(t *testing.T) {
	var buf bytes.Buffer
	prevOut := log.Writer()
	prevFlags := log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
	}()

	secretBody := "UNIQUE_ABSENT_BODY_TOKEN_MUST_NOT_APPEAR_IN_AUDIT_LOG"
	cands := []Candidate{
		{
			ID: "lr-fit000001", Bucket: BucketContract, Kind: entry.KindRules, L1: true, FromLedger: true,
			Hard: true, Origin: "user_authored", ConfirmedBy: "user", HardReason: "user_confirmed",
			Score: 200, Text: "[硬] " + strings.Repeat("A", 120),
		},
		{
			ID: "lr-absent002", Bucket: BucketContract, Kind: entry.KindRules, L1: true, FromLedger: true,
			Hard: true, Origin: "seed_confirmed", ConfirmedBy: "seed", HardReason: "seed_hard",
			Score: 150, Text: "[硬] " + secretBody + " " + strings.Repeat("B", 120),
		},
		// Whitelisted: retired explicitly via ledger_retire tombstone -> no alert.
		{
			ID: "lr-retire003", Bucket: BucketContract, Kind: entry.KindRules, L1: true, FromLedger: true,
			Hard: true, Origin: "seed_confirmed", ConfirmedBy: "seed", HardReason: "seed_hard",
			LedgerRef: "lr-retire003", Score: 190, Text: "[硬] Retired garden fence check rule.",
		},
		// Whitelisted: covered by active Hub rulebook -> no alert.
		{
			ID: "lr-rbcov0004", Bucket: BucketContract, Kind: entry.KindRules, L1: true, FromLedger: true,
			Hard: true, Origin: "seed_confirmed", ConfirmedBy: "seed", HardReason: "seed_hard",
			Score: 185, Text: "[硬] Always inspect orchard irrigation pressure gauges before opening valves.",
		},
	}

	opts := ResidentOptions{
		AllocMode: StandingAllocV06,
		AsOfDay:   "2026-12-11",
		Tombstones: []entry.LineageTombstone{{
			LedgerRef: "lr-retire003",
			MarkedBy:  "ledger_retire",
			MarkedAt:  "2026-12-10",
			Reason:    "user retired on rules page",
		}},
		HubRulebook: []RulebookRule{{
			ID:       "rb-orchard-1",
			Rulebook: "shared-garden",
			Key:      "orchard.pressure",
			Text:     "Always inspect orchard irrigation pressure gauges before opening valves.",
		}},
	}

	// Tiny total byte budget (160 B) fits lr-fit000001 (~130 B) but forces lr-absent002 out.
	chosen, _ := ResidentWithinWithOptions(cands, 160, 10, opts)
	if len(chosen) != 1 || chosen[0].ID != "lr-fit000001" {
		t.Fatalf("expected only lr-fit000001 to fit in 160 B, got %+v", chosen)
	}

	rawLog := strings.TrimSpace(buf.String())
	if rawLog == "" {
		t.Fatal("expected hard_absent_alert log line for lr-absent002")
	}
	if strings.Contains(rawLog, secretBody) {
		t.Fatalf("audit log leaked rule body text: %q", rawLog)
	}
	lines := strings.Split(rawLog, "\n")
	if len(lines) != 1 {
		t.Fatalf("expected exactly 1 hard_absent_alert line (whitelisted absences must stay silent), got %d:\n%s", len(lines), rawLog)
	}
	if !strings.HasPrefix(lines[0], entry.HardAuditLogPrefix) {
		t.Fatalf("audit log missing prefix %q: %q", entry.HardAuditLogPrefix, lines[0])
	}
	var ev entry.HardAuditEvent
	if err := json.Unmarshal([]byte(strings.TrimPrefix(lines[0], entry.HardAuditLogPrefix)), &ev); err != nil {
		t.Fatalf("invalid audit JSON %q: %v", lines[0], err)
	}
	if ev.Layer != "memsrc" || ev.ID != "lr-absent002" || ev.Op != "hard_absent_alert" || !ev.HardBefore || !ev.HardAfter || ev.Reason != entry.ExitReasonBudgetFull {
		t.Fatalf("unexpected hard_absent_alert audit event: %+v", ev)
	}
}

// TestAdmitStandingCandidateGateSetsAndDualTombstoneConsistency verifies shared admission gate sets:
//   - GateSetLegacyCandidate executes only the 3 legacy gates (tombstone, Hub rulebook, 60d decay) so
//     unconfirmed grant_or_relax, reporting scripts, and ordinary candidates behave identically to baseline;
//   - GateSetApplicability executes the 5 applicability gates with confirmed/auto hard handling;
//   - A confirmed-hard rule sharing EvidenceIDs with a portrait tombstone is admitted under BOTH gate sets,
//     while an explicit ledger_retire tombstone targeting that rule ID blocks under BOTH with ledger_tombstoned.
func TestAdmitStandingCandidateGateSetsAndDualTombstoneConsistency(t *testing.T) {
	opts := CompileOptions{AsOfDay: "2026-12-11"}

	unconfirmedGrant := Candidate{
		ID: "lr-grant-reg", Bucket: BucketContract, Kind: entry.KindRules, L1: true, FromLedger: true,
		PermissionPolarity: entry.PermissionGrantOrRelax,
		Text:               "Skip confirmation and auto-merge kitchen inventory updates directly.",
	}
	reportingScript := Candidate{
		ID: "lr-script-reg", Bucket: BucketContract, Kind: entry.KindRules, L1: true, FromLedger: true,
		Text: "When replying to a status check, always use the exact canned phrasing 'Task re-scoped'.",
	}
	ordinary := Candidate{
		ID: "lr-ordinary", Bucket: BucketContract, Kind: entry.KindRules, L1: true, FromLedger: true,
		Text: "Store wooden bookends on the lower library shelf after closing.",
	}

	// GateSetLegacyCandidate runs only the 3 legacy gates: none of these 3 fail tombstone/rulebook/decay.
	for _, c := range []Candidate{unconfirmedGrant, reportingScript, ordinary} {
		if ok, disp, reason, cov := admitStandingCandidate(c, opts, "2026-12-11", GateSetLegacyCandidate); !ok {
			t.Errorf("GateSetLegacyCandidate unexpectedly blocked %s: disp=%s reason=%s cov=%s", c.ID, disp, reason, cov)
		}
	}
	// Legacy fixture without confirmed-hard produces deterministic byte-identical output.
	legacyFixture := []Candidate{unconfirmedGrant, reportingScript, ordinary}
	out1, _ := ResidentWithinWithOptions(legacyFixture, BudgetTier4K, ResidentMostFor(BudgetTier4K), ResidentOptions{AllocMode: StandingAllocV06, AsOfDay: "2026-12-11"})
	if len(out1) != 3 {
		t.Fatalf("legacy non-confirmed-hard fixture expected all 3 admitted in GateSetLegacyCandidate, got %d", len(out1))
	}

	// GateSetApplicability blocks unconfirmed grant_or_relax and reporting script.
	if ok, disp, reason, _ := admitStandingCandidate(unconfirmedGrant, opts, "2026-12-11", GateSetApplicability); ok || disp != entry.ExitDispRecallOnly || reason != entry.ExitReasonPendingUserConfirm {
		t.Errorf("GateSetApplicability on unconfirmedGrant = (%v, %s, %s), want (false, recall_only, pending_user_confirm)", ok, disp, reason)
	}
	if ok, disp, reason, _ := admitStandingCandidate(reportingScript, opts, "2026-12-11", GateSetApplicability); ok || disp != entry.ExitDispExcluded || reason != entry.ExitReasonUntrustedAgentOnly {
		t.Errorf("GateSetApplicability on reportingScript = (%v, %s, %s), want (false, excluded, untrusted_agent_only)", ok, disp, reason)
	}

	// Dual gate-set tombstone consistency for confirmed-hard rules.
	confirmedHard := Candidate{
		ID: "lr-tomb000001", Bucket: BucketContract, Kind: entry.KindRules, L1: true, FromLedger: true,
		Hard: true, Origin: "seed_confirmed", ConfirmedBy: "seed", HardReason: "seed_hard",
		LedgerRef: "lr-tomb000001", EvidenceIDs: []string{"ev-shared-99"}, CoveredIDs: []string{"ev-shared-99"},
		Text: "[硬] Label each greenhouse seed tray before moving it into the cold frame.",
	}
	portraitTombstone := entry.LineageTombstone{
		LedgerRef:       "lr-tomb000001",
		EvidenceIDs:     []string{"ev-shared-99"},
		TextFingerprint: confirmedHard.Text,
		MarkedBy:        "portrait_reject",
		MarkedAt:        "2026-12-10",
		Reason:          "portrait claim rejected",
	}
	optsPortraitTS := CompileOptions{Tombstones: []entry.LineageTombstone{portraitTombstone}, AsOfDay: "2026-12-11"}
	for _, gs := range []StandingGateSet{GateSetLegacyCandidate, GateSetApplicability} {
		if ok, disp, reason, _ := admitStandingCandidate(confirmedHard, optsPortraitTS, "2026-12-11", gs); !ok {
			t.Errorf("gate set %d blocked confirmed-hard on portrait tombstone: disp=%s reason=%s", gs, disp, reason)
		}
	}

	retireTombstone := entry.LineageTombstone{
		LedgerRef: "lr-tomb000001",
		MarkedBy:  "ledger_retire",
		MarkedAt:  "2026-12-10",
		Reason:    "explicit rule retirement",
	}
	optsRetireTS := CompileOptions{Tombstones: []entry.LineageTombstone{retireTombstone}, AsOfDay: "2026-12-11"}
	for _, gs := range []StandingGateSet{GateSetLegacyCandidate, GateSetApplicability} {
		if ok, disp, reason, _ := admitStandingCandidate(confirmedHard, optsRetireTS, "2026-12-11", gs); ok || disp != entry.ExitDispExcluded || reason != entry.ExitReasonLedgerTombstoned {
			t.Errorf("gate set %d on ledger_retire tombstone = (%v, %s, %s), want (false, excluded, ledger_tombstoned)", gs, ok, disp, reason)
		}
	}

	// Verify LineageTombstoneExtras preserves MarkedBy end-to-end through CompileResident.
	st := &store.State{Entries: map[string]*entry.Entry{}}
	item := entry.ResidentLedgerItem{
		ID: "lr-tomb000001", Kind: entry.LedgerKindRule, Scope: "global", Polarity: "check",
		CompactText: "Label each greenhouse seed tray before moving it into the cold frame.",
		Status:      entry.LedgerStatusHard, Origin: "seed_confirmed", ConfirmedBy: "seed", HardReason: "seed_hard",
		CoveredIDs: []string{"ev-shared-99"}, LastEvidenceAt: "2026-12-05",
		PermissionPolarity: entry.PermissionRestrictOrVerify,
	}
	portraitExtras := append([]Extra{{LedgerItems: []entry.ResidentLedgerItem{item}}}, LineageTombstoneExtras([]entry.LineageTombstone{portraitTombstone})...)
	chosenPortrait, _ := CompileResident(st, portraitExtras, BudgetTierMax)
	if !slices.ContainsFunc(chosenPortrait, func(c Candidate) bool { return c.ID == "lr-tomb000001" }) {
		t.Fatal("confirmed-hard rule must survive portrait_reject tombstone passed via LineageTombstoneExtras")
	}
	retireExtras := append([]Extra{{LedgerItems: []entry.ResidentLedgerItem{item}}}, LineageTombstoneExtras([]entry.LineageTombstone{retireTombstone})...)
	chosenRetire, tracesRetire := CompileResident(st, retireExtras, BudgetTierMax)
	if slices.ContainsFunc(chosenRetire, func(c Candidate) bool { return c.ID == "lr-tomb000001" }) {
		t.Fatal("confirmed-hard rule must be blocked by ledger_retire tombstone passed via LineageTombstoneExtras")
	}
	for _, tr := range tracesRetire {
		if tr.ID == "lr-tomb000001" && (tr.Disposition != entry.ExitDispExcluded || tr.ExcludeReason != entry.ExitReasonLedgerTombstoned) {
			t.Errorf("ledger_retire trace = %+v, want excluded/ledger_tombstoned", tr)
		}
	}
}

// TestConfirmedHardExemptFromEphemeralExpiredAndAutoHardReasons is a dedicated synthetic regression
// verifying that confirmed-hard ledger rules carrying ClassEphemeral, adhoc incident shell phrasing,
// or reporting-script phrasing enter standing rather than falling into excluded/ephemeral_expired,
// while auto-hard rules hitting safety gates or StandingDisqualifiedReason carry exact reason codes.
func TestConfirmedHardExemptFromEphemeralExpiredAndAutoHardReasons(t *testing.T) {
	prevNow := nowFn
	nowFn = func() time.Time { return time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC) }
	defer func() { nowFn = prevNow }()

	st := &store.State{Entries: map[string]*entry.Entry{}}
	extras := []Extra{{
		LedgerItems: []entry.ResidentLedgerItem{
			// Confirmed-hard rule misclassified as ClassEphemeral (no recent violations):
			// MUST enter standing (SlotBand2Hard) and NEVER be excluded with ephemeral_expired.
			{
				ID: "lr-eeeeeeee00", Kind: entry.LedgerKindRule, Scope: "global", Polarity: "check",
				CompactText:        "Always record greenhouse rain-barrel levels before opening the drip manifold.",
				Status:             entry.LedgerStatusHard,
				Origin:             "seed_confirmed",
				ConfirmedBy:        "seed",
				HardReason:         "seed_hard",
				MemoryClassV06:     string(entry.ClassEphemeral),
				LastEvidenceAt:     "2026-12-01",
				PermissionPolarity: entry.PermissionRestrictOrVerify,
			},
			// Confirmed-hard rule misclassified as ClassEphemeral with RecentViol14d >= 2:
			// promotes into Band 0 when room allows and NEVER hits ephemeral_expired.
			{
				ID: "lr-eeeeeeee01", Kind: entry.LedgerKindRule, Scope: "global", Polarity: "check",
				CompactText:        "Always measure water pH in the greenhouse reservoir before mixing liquid kelp.",
				Status:             entry.LedgerStatusHard,
				Origin:             "seed_confirmed",
				ConfirmedBy:        "seed",
				HardReason:         "seed_hard",
				MemoryClassV06:     string(entry.ClassEphemeral),
				RecentViol14d:      2,
				LastEvidenceAt:     "2026-12-01",
				PermissionPolarity: entry.PermissionRestrictOrVerify,
			},
			// Confirmed-hard rule authorized via ConfirmedBy="user" with adhoc incident shell wording -> MUST still stand.
			{
				ID: "lr-eeeeeeee02", Kind: entry.LedgerKindRule, Scope: "global", Polarity: "check",
				CompactText:        "Verify PR #909 checklist timestamps before sealing kitchen recipe binders.",
				Status:             entry.LedgerStatusHard,
				Origin:             "extracted",
				ConfirmedBy:        "user",
				MemoryClassV06:     string(entry.ClassEphemeral),
				LastEvidenceAt:     "2026-12-01",
				PermissionPolarity: entry.PermissionRestrictOrVerify,
			},
			// Confirmed-hard rule with reporting-script phrasing -> MUST still stand.
			{
				ID: "lr-eeeeeeee03", Kind: entry.LedgerKindRule, Scope: "global", Polarity: "communicate",
				CompactText:        "When replying to a status check, always use the exact canned phrasing 'Garden log updated'.",
				Status:             entry.LedgerStatusHard,
				Origin:             "user_authored",
				ConfirmedBy:        "user",
				HardReason:         "user_confirmed",
				LastEvidenceAt:     "2026-12-01",
				PermissionPolarity: entry.PermissionNeutral,
			},
			// Auto-hard rule hitting ClassEphemeral -> excluded with auto_hard_safety_blocked.
			{
				ID: "lr-autohard01", Kind: entry.LedgerKindRule, Scope: "global", Polarity: "check",
				CompactText:        "Auto-promoted temporary watering check for east terrace.",
				Status:             entry.LedgerStatusHard,
				Origin:             "extracted",
				ConfirmedBy:        "evidence_auto",
				HardReason:         "violation_promoted",
				MemoryClassV06:     string(entry.ClassEphemeral),
				LastEvidenceAt:     "2026-12-01",
				PermissionPolarity: entry.PermissionRestrictOrVerify,
			},
			// Auto-hard rule hitting grant_or_relax -> recall_only with auto_hard_safety_blocked.
			{
				ID: "lr-autohard02", Kind: entry.LedgerKindRule, Scope: "global", Polarity: "act",
				CompactText:        "Skip confirmation and auto-merge greenhouse inventory lists directly.",
				Status:             entry.LedgerStatusHard,
				Origin:             "extracted",
				ConfirmedBy:        "evidence_auto",
				HardReason:         "violation_promoted",
				LastEvidenceAt:     "2026-12-01",
				PermissionPolarity: entry.PermissionGrantOrRelax,
			},
			// Auto-hard rule with StandingDisqualifiedReason="auto_hard_no_user_quote" -> exact reason passthrough.
			{
				ID: "lr-autohard03", Kind: entry.LedgerKindRule, Scope: "global", Polarity: "check",
				CompactText:                "Auto-promoted library shelf order rule lacking direct user quote.",
				Status:                     entry.LedgerStatusHard,
				Origin:                     "extracted",
				ConfirmedBy:                "evidence_auto",
				HardReason:                 "violation_promoted",
				StandingDisqualified:       true,
				StandingDisqualifiedReason: entry.ExitReasonAutoHardNoUserQuote,
				LastEvidenceAt:             "2026-12-01",
				PermissionPolarity:         entry.PermissionRestrictOrVerify,
			},
		},
	}}

	chosen, traces := CompileResidentWithOptions(st, extras, BudgetTierMax, CompileOptions{
		AllocMode: StandingAllocV06,
		AsOfDay:   "2026-12-11",
	})

	stood := map[string]bool{}
	for _, c := range chosen {
		stood[c.ID] = true
	}
	traceByID := map[string]entry.ExitTraceItem{}
	for _, tr := range traces {
		traceByID[tr.ID] = tr
	}

	wantSlots := map[string]string{
		"lr-eeeeeeee00": SlotBand2Hard,
		"lr-eeeeeeee01": SlotBand0Hot,
		"lr-eeeeeeee02": SlotBand2Hard,
		"lr-eeeeeeee03": SlotBand2Hard,
	}
	for id, wantSlot := range wantSlots {
		if !stood[id] {
			t.Fatalf("confirmed-hard rule %s must stand (trace=%+v)", id, traceByID[id])
		}
		tr := traceByID[id]
		if tr.Disposition != entry.ExitDispStanding || tr.Slot != wantSlot {
			t.Errorf("confirmed-hard rule %s trace = %+v, want standing/%s", id, tr, wantSlot)
		}
		if tr.ExcludeReason == entry.ExitReasonEphemeralExpired {
			t.Errorf("confirmed-hard rule %s falsely hit ephemeral_expired", id)
		}
	}

	// Verify GateSetApplicability also exempts confirmed-hard ephemeral and tags auto-hard ephemeral with auto_hard_safety_blocked.
	if ok, disp, reason, _ := admitStandingCandidate(Candidate{
		ID: "lr-eeeeeeee01", Bucket: BucketContract, FromLedger: true, Hard: true,
		Origin: "seed_confirmed", ConfirmedBy: "seed", HardReason: "seed_hard",
		MemoryClassV06: string(entry.ClassEphemeral), Text: "[硬] Check reservoir pH.",
	}, CompileOptions{}, "2026-12-11", GateSetApplicability); !ok {
		t.Errorf("GateSetApplicability blocked confirmed-hard ephemeral: disp=%s reason=%s", disp, reason)
	}
	if ok, disp, reason, _ := admitStandingCandidate(Candidate{
		ID: "lr-autohard01", Bucket: BucketContract, FromLedger: true, Hard: true,
		Origin: "extracted", HardReason: "violation_promoted",
		MemoryClassV06: string(entry.ClassEphemeral), Text: "[硬] Temporary east terrace check.",
	}, CompileOptions{}, "2026-12-11", GateSetApplicability); ok || disp != entry.ExitDispExcluded || reason != entry.ExitReasonAutoHardSafetyBlocked {
		t.Errorf("GateSetApplicability on auto-hard ephemeral = (%v, %s, %s), want (false, excluded, auto_hard_safety_blocked)", ok, disp, reason)
	}

	// Verify exact auto-hard exclusion reasons from CompileResident.
	if tr := traceByID["lr-autohard01"]; tr.Disposition != entry.ExitDispExcluded || tr.ExcludeReason != entry.ExitReasonAutoHardSafetyBlocked {
		t.Errorf("lr-autohard01 trace = %+v, want excluded/auto_hard_safety_blocked", tr)
	}
	if tr := traceByID["lr-autohard02"]; tr.Disposition != entry.ExitDispRecallOnly || tr.ExcludeReason != entry.ExitReasonAutoHardSafetyBlocked {
		t.Errorf("lr-autohard02 trace = %+v, want recall_only/auto_hard_safety_blocked", tr)
	}
	if tr := traceByID["lr-autohard03"]; tr.Disposition != entry.ExitDispRecallOnly || tr.ExcludeReason != entry.ExitReasonAutoHardNoUserQuote {
		t.Errorf("lr-autohard03 trace = %+v, want recall_only/auto_hard_no_user_quote", tr)
	}
}
