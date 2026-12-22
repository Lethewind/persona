package memsrc

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestSovereignPriorityOverNonSovereignPrincipleFloor(t *testing.T) {
	// Tight 12 KB applicability budget where non-sovereign principle floor candidates
	// compete against class >= 3 user-sovereign entries. Non-sovereign prinFloor must
	// NEVER preempt user-sovereign entries.
	var cands []Candidate

	// Fill ~10,500 B with confirmed hard rules so remaining budget is tight (~1,500 B).
	for i := 0; i < 40; i++ {
		cands = append(cands, Candidate{
			ID:          fmt.Sprintf("hard-base-%02d", i),
			Text:        fmt.Sprintf("[硬] Greenhouse safety rule %02d: %s", i, strings.Repeat("check valve gauge ", 11)),
			Bucket:      BucketContract,
			Hard:        true,
			HardReason:  "user_confirmed",
			ConfirmedBy: "user",
			UserOwned:   true,
			Score:       100,
			Days:        10,
			Last:        "2026-12-10",
		})
	}

	// Add 2 user-sovereign seed rules (~300 B total).
	cands = append(cands,
		Candidate{
			ID:            "sov-seed-alpha",
			Text:          "Always log greenhouse soil temperature before planting seedlings.",
			Bucket:        BucketContract,
			UserOwned:     true,
			SeedConfirmed: true,
			Score:         85,
			Days:          5,
			Last:          "2026-12-10",
		},
		Candidate{
			ID:            "sov-seed-beta",
			Text:          "Verify library catalog numbers before lending archival maps.",
			Bucket:        BucketContract,
			UserOwned:     true,
			SeedConfirmed: true,
			Score:         84,
			Days:          5,
			Last:          "2026-12-10",
		},
	)

	// Add abundant non-sovereign principle floor candidates (~2,000 B total).
	for i := 0; i < 12; i++ {
		cands = append(cands, Candidate{
			ID:     fmt.Sprintf("prin-nonsov-%02d", i),
			Text:   fmt.Sprintf("[原] Extracted non-sovereign principle %02d: %s", i, strings.Repeat("document carefully ", 6)),
			Bucket: BucketPrinciple,
			Score:  95 - i,
			Days:   20,
			Last:   "2026-12-10",
		})
	}

	chosen, _ := ResidentWithinWithOptions(cands, BudgetTier12K, 200, ResidentOptions{
		StandingProfile: StandingProfileApplicability,
		AsOfDay:         "2026-12-10",
	})
	chosenIDs := make(map[string]bool, len(chosen))
	for _, c := range chosen {
		chosenIDs[c.ID] = true
	}
	if !chosenIDs["sov-seed-alpha"] || !chosenIDs["sov-seed-beta"] {
		t.Fatalf("user-sovereign seeds preempted by non-sovereign prinFloor: alpha=%v beta=%v", chosenIDs["sov-seed-alpha"], chosenIDs["sov-seed-beta"])
	}
}

func TestNucleus4KSovereignOverflowBackfillsBeforeSeg3Principles(t *testing.T) {
	// User-sovereign entries totaling ~1200 B (> Seg 2's 900 B nominal slice) plus
	// 600 B of non-sovereign Seg 3 principles: ALL sovereign entries must be admitted
	// into remaining contentBudget ahead of non-sovereign Seg 3 principles.
	var cands []Candidate
	for i := 0; i < 12; i++ {
		cands = append(cands, Candidate{
			ID:            fmt.Sprintf("sov-core-%02d", i),
			Text:          fmt.Sprintf("User-confirmed archival directive %02d: verify greenhouse moisture logs carefully before evening lockup.", i),
			Bucket:        BucketContract,
			UserOwned:     true,
			SeedConfirmed: true,
			Domain:        WireDomainGeneral,
			Score:         90 - i,
			Days:          8,
			Last:          "2026-12-10",
		})
	}
	for i := 0; i < 6; i++ {
		cands = append(cands, Candidate{
			ID:     fmt.Sprintf("prin-gen-%02d", i),
			Text:   fmt.Sprintf("[原] General non-sovereign principle %02d: prefer concise structured notes for seasonal reviews.", i),
			Bucket: BucketPrinciple,
			Domain: WireDomainGeneral,
			Score:  95 - i,
			Days:   12,
			Last:   "2026-12-10",
		})
	}

	// Tight total budget (~1500 B) where sovereign entries (~1260 B) + principles (~600 B)
	// cannot both fit: every sovereign entry must win over non-sovereign principles.
	chosen, _ := ResidentWithinWithOptions(cands, 1500, 100, ResidentOptions{
		StandingProfile: StandingProfileNucleus4K,
		AsOfDay:         "2026-12-10",
	})
	chosenIDs := make(map[string]bool, len(chosen))
	for _, c := range chosen {
		chosenIDs[c.ID] = true
	}
	for i := 0; i < 12; i++ {
		id := fmt.Sprintf("sov-core-%02d", i)
		if !chosenIDs[id] {
			t.Fatalf("sovereign entry %s was dropped while non-sovereign principles competed; chosen=%d", id, len(chosen))
		}
	}
}

func TestHotSlotOverflowFlowsToMainPoolInsteadOfDroppingSovereignSeeds(t *testing.T) {
	// Create 12 user-sovereign BucketHot candidates (exceeding hotCapCount=8 at 12 KB).
	// Overflows flow into Step 2 main pool and survive into standing while budget permits.
	var cands []Candidate
	for i := 0; i < 12; i++ {
		cands = append(cands, Candidate{
			ID:            fmt.Sprintf("hot-sov-%02d", i),
			Text:          fmt.Sprintf("User-confirmed seasonal greenhouse rule number %02d for misting control.", i),
			Bucket:        BucketHot,
			UserOwned:     true,
			SeedConfirmed: true,
			Score:         90 - i,
			Days:          4,
			Last:          "2026-12-10",
		})
	}

	// Test under applicability.
	chosenApp, _ := ResidentWithinWithOptions(cands, BudgetTier12K, 100, ResidentOptions{
		StandingProfile: StandingProfileApplicability,
		AsOfDay:         "2026-12-10",
	})
	if len(chosenApp) != 12 {
		t.Fatalf("applicability dropped hot-slot sovereign overflows: got %d, want 12", len(chosenApp))
	}

	// Test under nucleus4k: overflow from Seg 1 (1800 B) flows into Seg 2 and unused contentBudget.
	var nucCands []Candidate
	for i := 0; i < 16; i++ {
		nucCands = append(nucCands, Candidate{
			ID:            fmt.Sprintf("nuc-hot-sov-%02d", i),
			Text:          fmt.Sprintf("Sovereign greenhouse directive %02d: %s", i, strings.Repeat("check humidity sensors ", 5)),
			Bucket:        BucketHot,
			UserOwned:     true,
			SeedConfirmed: true,
			Domain:        WireDomainGeneral,
			Score:         90 - i,
			Days:          4,
			Last:          "2026-12-10",
		})
	}
	chosenNuc, _ := ResidentWithinWithOptions(nucCands, Nucleus4KContentBudgetBytes, 100, ResidentOptions{
		StandingProfile: StandingProfileNucleus4K,
		AsOfDay:         "2026-12-10",
	})
	var totalBytes int
	for _, c := range chosenNuc {
		totalBytes += len(c.Text) + residentOverhead
	}
	if totalBytes <= Nucleus4KSeg1HardHotBytes {
		t.Fatalf("expected nucleus4k Seg 1 sovereign overflow to spill into Seg 2 (>%d B), got %d B (%d items)",
			Nucleus4KSeg1HardHotBytes, totalBytes, len(chosenNuc))
	}
	if totalBytes > Nucleus4KContentBudgetBytes {
		t.Fatalf("nucleus4k bytes %d exceeded content budget %d", totalBytes, Nucleus4KContentBudgetBytes)
	}
}

func TestCanonicalConsolidationAttachesFallbackShortAndUsesItUnderTightBudget(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	longLedger := Candidate{
		ID:            "lr-greenhouse-long",
		Text:          "[硬] " + strings.Repeat("Detailed greenhouse ventilation and archival moisture calibration procedure ", 12),
		Bucket:        BucketContract,
		FromLedger:    true,
		LedgerStatus:  entry.LedgerStatusHard,
		Hard:          true,
		HardReason:    "user_confirmed",
		ConfirmedBy:   "user",
		UserOwned:     true,
		SeedConfirmed: true,
		CoveredIDs:    []string{"e-seed-short"},
		EvidenceIDs:   []string{"e-seed-short"},
		Domain:        WireDomainGeneral,
		Score:         95,
		Last:          "2026-12-10",
	}
	shortSeed := Candidate{
		ID:            "e-seed-short",
		Text:          "Check greenhouse vents before noon.",
		Bucket:        BucketContract,
		UserOwned:     true,
		SeedConfirmed: true,
		LedgerRef:     "lr-greenhouse-long",
		Domain:        WireDomainGeneral,
		Score:         80,
		Last:          "2026-12-10",
	}

	consolidated, _ := consolidateCanonicalLineageCarriers(
		st,
		[]Candidate{longLedger, shortSeed},
		map[string]exitline.Item{},
		CompileOptions{StandingProfile: StandingProfileNucleus4K},
		"2026-12-10",
	)
	if len(consolidated) != 1 {
		t.Fatalf("expected 1 canonical carrier after consolidation, got %d", len(consolidated))
	}
	if consolidated[0].FallbackShort == nil {
		t.Fatalf("expected FallbackShort to be attached during consolidation")
	}
	if consolidated[0].FallbackShort.ID != "e-seed-short" {
		t.Fatalf("FallbackShort.ID = %q, want e-seed-short", consolidated[0].FallbackShort.ID)
	}

	// Place this sovereign candidate under a tight total budget (1500 B) where a ~1100 B
	// filler leaves ~400 B: the ~900 B long carrier cannot fit, so its ~35 B short
	// fallback occupies the standing seat while the long carrier remains in recall.
	longSov := consolidated[0]
	longSov.Hard = false
	longSov.HardReason = ""
	longSov.LedgerStatus = entry.LedgerStatusActive

	filler := Candidate{
		ID:            "sov-filler-1",
		Text:          strings.Repeat("Confirm orchard harvest labels before boxing produce. ", 20),
		Bucket:        BucketContract,
		UserOwned:     true,
		SeedConfirmed: true,
		Domain:        WireDomainGeneral,
		Score:         99,
		Last:          "2026-12-10",
	}

	chosen, _ := ResidentWithinWithOptions([]Candidate{filler, longSov}, 1500, 50, ResidentOptions{
		StandingProfile: StandingProfileNucleus4K,
		AsOfDay:         "2026-12-10",
	})
	chosenIDs := make(map[string]bool, len(chosen))
	for _, c := range chosen {
		chosenIDs[c.ID] = true
	}
	if !chosenIDs["e-seed-short"] {
		t.Fatalf("expected short lineage fallback e-seed-short to enter nucleus4k standing when long carrier overflowed; got %+v", chosen)
	}
	if chosenIDs["lr-greenhouse-long"] {
		t.Fatalf("long carrier should remain in dynamic recall while short fallback holds standing seat")
	}
}

func TestApplicabilityAutoHardHotOverflowDoesNotCrowdSeedsOrPrinciples(t *testing.T) {
	// Tight 12 KB applicability budget:
	// Step 0 consumes most of the budget with confirmed hard rules, leaving tight room.
	// Six non-sovereign evidence_auto auto-hard entries in BucketHot
	// exceed hotCap; excess entries must yield at hotCap instead of spilling into
	// Step 2 or inflating sovereignDemand, so user-sovereign seeds, confirmed_by=user
	// rules, and non-sovereign [原] principles all survive into standing.
	var cands []Candidate
	for i := 0; i < 36; i++ {
		cands = append(cands, Candidate{
			ID:          fmt.Sprintf("hard-confirmed-%02d", i),
			Text:        fmt.Sprintf("[硬] Conservatory boiler check %02d: %s", i, strings.Repeat("inspect pressure dial ", 11)),
			Bucket:      BucketContract,
			FromLedger:  true,
			Hard:        true,
			Origin:      "user_authored",
			ConfirmedBy: "user",
			HardReason:  "user_confirmed",
			UserOwned:   true,
			Score:       100,
			Days:        10,
			Last:        "2026-12-10",
		})
	}

	autoHardTopics := []string{
		"orchard cider barrel siphon valve calibration",
		"library microfiche reel humidity cabinet seal",
		"botanical herbarium press linen blotter cycle",
		"pottery kiln pyrometer thermocouple drift log",
		"apiary honey extractor centrifuge balance pin",
		"observatory dome shutter counterweight winch",
	}
	for i, topic := range autoHardTopics {
		c := Candidate{
			ID:             fmt.Sprintf("lr-auto-hard-hot-%02d", i),
			Text:           fmt.Sprintf("[硬] Automatic rule %d0%d for %s: %s", i+1, i+2, topic, strings.Repeat(fmt.Sprintf("step-%d-verify ", i+1), 28)),
			Bucket:         BucketHot,
			FromLedger:     true,
			Hard:           true,
			Origin:         "extracted",
			ConfirmedBy:    "evidence_auto",
			HardReason:     "violation_promoted",
			ViolationCount: 6 - i,
			Score:          95 - i,
			Days:           5,
			Last:           "2026-12-10",
		}
		if got := standingImportanceClass(c); got != 4 {
			t.Fatalf("auto-hard %s importance class = %d, want 4", c.ID, got)
		}
		if isUserSovereignStanding(c) {
			t.Fatalf("evidence_auto auto-hard %s must not be user-sovereign", c.ID)
		}
		cands = append(cands, c)
	}

	// User-sovereign confirmed seeds (class 3) + an extracted rule explicitly
	// confirmed by user (ConfirmedBy="user", without UserOwned/UserEdited).
	cands = append(cands,
		Candidate{
			ID:            "sov-seed-orchard",
			Text:          "Record orchard frost dates in the almanac before winter pruning.",
			Bucket:        BucketContract,
			FromLedger:    true,
			Origin:        "seed_confirmed",
			ConfirmedBy:   "seed",
			SeedConfirmed: true,
			Score:         85,
			Days:          5,
			Last:          "2026-12-10",
		},
		Candidate{
			ID:            "sov-seed-library",
			Text:          "Tag antique botanical atlases with cotton ribbons before shelving.",
			Bucket:        BucketContract,
			FromLedger:    true,
			Origin:        "seed_confirmed",
			ConfirmedBy:   "seed",
			SeedConfirmed: true,
			Score:         84,
			Days:          5,
			Last:          "2026-12-10",
		},
		Candidate{
			ID:          "sov-confirmed-user-active",
			Text:        "Confirm kiln shelf wash thickness before loading stoneware bowls.",
			Bucket:      BucketContract,
			FromLedger:  true,
			Origin:      "extracted",
			ConfirmedBy: "user",
			Score:       83,
			Days:        5,
			Last:        "2026-12-10",
		},
	)

	// Non-sovereign [原] principles that rely on prinFloor remaining available.
	for i, text := range []string{
		"[原] Compare direct soil moisture readings against forecast notes before watering.",
		"[原] Label every herbarium specimen folder with collection elevation and date.",
		"[原] Prefer slow natural timber drying over rushed kiln cycles for tool handles.",
	} {
		cands = append(cands, Candidate{
			ID:     fmt.Sprintf("prin-nonsov-%02d", i),
			Text:   text,
			Bucket: BucketPrinciple,
			Score:  90 - i,
			Days:   12,
			Last:   "2026-12-10",
		})
	}

	var yieldStats StandingYieldStats
	chosen, traces := ResidentWithinWithOptions(cands, BudgetTier12K, 200, ResidentOptions{
		StandingProfile: StandingProfileApplicability,
		AsOfDay:         "2026-12-10",
		YieldStats:      &yieldStats,
	})
	chosenIDs := make(map[string]bool, len(chosen))
	autoHardChosen := 0
	autoHardBytes := 0
	usedBytes := 0
	for _, c := range chosen {
		chosenIDs[c.ID] = true
		usedBytes += len(c.Text) + residentOverhead
		if strings.HasPrefix(c.ID, "lr-auto-hard-hot-") {
			autoHardChosen++
			autoHardBytes += len(c.Text) + residentOverhead
		}
	}
	hotCapBytes, _ := hotSlotLimits(BudgetTier12K)
	if autoHardBytes > hotCapBytes {
		t.Fatalf("evidence_auto auto-hard overflowed hotCap: bytes=%d > hotCap=%d (count=%d)", autoHardBytes, hotCapBytes, autoHardChosen)
	}
	autoHardYielded := len(autoHardTopics) - autoHardChosen
	if autoHardYielded <= 0 {
		t.Fatalf("expected excess evidence_auto auto-hard rules to yield at hotCap, got chosen=%d/%d", autoHardChosen, len(autoHardTopics))
	}
	if yieldStats.UsedBytes != usedBytes {
		t.Fatalf("YieldStats.UsedBytes = %d, want %d", yieldStats.UsedBytes, usedBytes)
	}
	if yieldStats.AutoHardYielded != autoHardYielded || yieldStats.HardYielded != autoHardYielded || yieldStats.ConfirmedHardYielded != 0 || yieldStats.Total() != autoHardYielded {
		t.Fatalf("YieldStats mismatch: got %+v, want AutoHardYielded=%d HardYielded=%d ConfirmedHardYielded=0 Total=%d",
			yieldStats, autoHardYielded, autoHardYielded, autoHardYielded)
	}
	yieldedIDs := make(map[string]bool)
	for _, ids := range yieldStats.YieldedIDsByTier {
		for _, id := range ids {
			yieldedIDs[id] = true
		}
	}
	traceByID := make(map[string]entry.ExitTraceItem, len(traces))
	for _, tr := range traces {
		traceByID[tr.ID] = tr
	}
	for i := range autoHardTopics {
		id := fmt.Sprintf("lr-auto-hard-hot-%02d", i)
		tr, ok := traceByID[id]
		if !ok {
			t.Fatalf("missing ExitTrace for %s", id)
		}
		if chosenIDs[id] {
			if tr.Disposition != entry.ExitDispStanding {
				t.Fatalf("standing auto-hard %s trace = %+v, want standing", id, tr)
			}
			if yieldedIDs[id] {
				t.Fatalf("standing auto-hard %s unexpectedly recorded in YieldStats.YieldedIDsByTier", id)
			}
			continue
		}
		if !yieldedIDs[id] {
			t.Fatalf("yielded auto-hard %s missing from YieldStats.YieldedIDsByTier", id)
		}
		if tr.Disposition != entry.ExitDispRecallOnly || tr.ExcludeReason != entry.ExitReasonBudgetFull {
			t.Fatalf("yielded auto-hard %s trace = %+v, want recall_only/%s", id, tr, entry.ExitReasonBudgetFull)
		}
	}
	for _, wantID := range []string{
		"sov-seed-orchard",
		"sov-seed-library",
		"sov-confirmed-user-active",
		"prin-nonsov-00",
		"prin-nonsov-01",
		"prin-nonsov-02",
	} {
		if !chosenIDs[wantID] {
			t.Fatalf("expected %s to enter standing when non-sovereign auto-hard stays within hotCap; autoHardChosen=%d chosenCount=%d", wantID, autoHardChosen, len(chosen))
		}
	}

	t.Run("user_sovereign_hot_overflow_and_short_fallback", func(t *testing.T) {
		var sub []Candidate
		// Fill most of the 12 KB budget with confirmed hard rules, leaving tight Step 2 room.
		for i := 0; i < 39; i++ {
			sub = append(sub, Candidate{
				ID:          fmt.Sprintf("sub-hard-%02d", i),
				Text:        fmt.Sprintf("[硬] Archive vault latch check %02d: %s", i, strings.Repeat("verify brass hinge ", 12)),
				Bucket:      BucketContract,
				FromLedger:  true,
				Hard:        true,
				Origin:      "user_authored",
				ConfirmedBy: "user",
				HardReason:  "user_confirmed",
				UserOwned:   true,
				Score:       100,
				Days:        10,
				Last:        "2026-12-10",
			})
		}
		// Fill hotCap with higher-ranked evidence_auto hot rules so
		// subsequent BucketHot candidates exceed hotCap.
		for i := 0; i < 3; i++ {
			sub = append(sub, Candidate{
				ID:             fmt.Sprintf("sub-hot-filler-%02d", i),
				Text:           fmt.Sprintf("[硬] Auto hot filler %d9%d for greenhouse misting line: %s", i+1, i+3, strings.Repeat(fmt.Sprintf("gauge-%d-ok ", i+1), 39)),
				Bucket:         BucketHot,
				FromLedger:     true,
				Hard:           true,
				Origin:         "extracted",
				ConfirmedBy:    "evidence_auto",
				HardReason:     "violation_promoted",
				ViolationCount: 12 - i,
				Score:          100 - i,
				Days:           6,
				Last:           "2026-12-10",
			})
		}
		// 1) A confirmed_by=user active rule in BucketHot overflows hotCap
		//    and must flow into Step 2 via isUserSovereignStanding.
		sub = append(sub, Candidate{
			ID:          "hot-sov-user-confirmed",
			Text:        "Always confirm lantern fuel levels before evening garden tours: " + strings.Repeat("check glass chimney ", 10),
			Bucket:      BucketHot,
			FromLedger:  true,
			Origin:      "extracted",
			ConfirmedBy: "user",
			Score:       60,
			Days:        3,
			Last:        "2026-12-10",
		})
		// 2) An oversized seed-confirmed hot rule overflows hotCap and
		//    exceeds the remaining Step 2 budget, so its FallbackShort must be admitted.
		shortCarrier := Candidate{
			ID:            "e-hot-seed-short",
			Text:          "Keep seed vault humidity below forty percent.",
			Bucket:        BucketContract,
			Origin:        "seed_confirmed",
			ConfirmedBy:   "seed",
			SeedConfirmed: true,
			Score:         55,
			Days:          3,
			Last:          "2026-12-10",
		}
		sub = append(sub, Candidate{
			ID:            "hot-sov-oversized-seed",
			Text:          "Long seed vault atmospheric protocol: " + strings.Repeat("log hygrometer calibration curve and desiccant tray weight ", 16),
			Bucket:        BucketHot,
			FromLedger:    true,
			Origin:        "seed_confirmed",
			ConfirmedBy:   "seed",
			SeedConfirmed: true,
			FallbackShort: &shortCarrier,
			Score:         55,
			Days:          3,
			Last:          "2026-12-10",
		})

		subChosen, _ := ResidentWithinWithOptions(sub, BudgetTier12K, 200, ResidentOptions{
			StandingProfile: StandingProfileApplicability,
			AsOfDay:         "2026-12-10",
		})
		subIDs := make(map[string]bool, len(subChosen))
		for _, c := range subChosen {
			subIDs[c.ID] = true
		}
		if !subIDs["hot-sov-user-confirmed"] {
			t.Fatalf("confirmed_by=user BucketHot overflow must enter Step 2 standing")
		}
		if !subIDs["e-hot-seed-short"] {
			t.Fatalf("oversized sovereign BucketHot overflow must fall back to FallbackShort e-hot-seed-short")
		}
		if subIDs["hot-sov-oversized-seed"] {
			t.Fatalf("oversized primary carrier should yield to dynamic recall when FallbackShort holds standing seat")
		}
	})
}

func TestApplicability12KGuardrailProfileAndPrinciplesCoexist(t *testing.T) {
	// Tight 12 KB applicability budget where confirmed hard rules, overflowing
	// evidence_auto hot rules, user-sovereign guardrails (exceeding their primary
	// band cap), core portrait profile lines, and non-sovereign general principles
	// all compete together. Band caps plus strict user-sovereign hot-overflow
	// gating must allow guardrails, core profile, and general principles to coexist
	// without crowding each other out.
	var cands []Candidate
	for i := 0; i < 22; i++ {
		cands = append(cands, Candidate{
			ID:          fmt.Sprintf("coex-hard-%02d", i),
			Text:        fmt.Sprintf("[硬] Botanical cellar seal check %02d: %s", i, strings.Repeat("inspect gasket latch ", 11)),
			Bucket:      BucketContract,
			FromLedger:  true,
			Hard:        true,
			Origin:      "user_authored",
			ConfirmedBy: "user",
			HardReason:  "user_confirmed",
			UserOwned:   true,
			Score:       100,
			Days:        10,
			Last:        "2026-12-10",
		})
	}
	hotTopics := []string{
		"cider press brass pressure gauge calibration",
		"herbarium cedar drawer humidity strip replacement",
		"pottery glaze mixing basin temperature probe",
		"orchard frost fan shutter alignment pin",
		"library atlas folio cotton tie inspection",
		"observatory lens dew heater resistor balance",
	}
	for i, topic := range hotTopics {
		cands = append(cands, Candidate{
			ID:             fmt.Sprintf("coex-auto-hot-%02d", i),
			Text:           fmt.Sprintf("[硬] Automatic hot check %d1%d for %s: %s", i+1, i+4, topic, strings.Repeat(fmt.Sprintf("dial-%d-ok ", i+1), 28)),
			Bucket:         BucketHot,
			FromLedger:     true,
			Hard:           true,
			Origin:         "extracted",
			ConfirmedBy:    "evidence_auto",
			HardReason:     "violation_promoted",
			ViolationCount: 8 - i,
			Score:          96 - i,
			Days:           6,
			Last:           "2026-12-10",
		})
	}
	guardTopics := []string{
		"pruning shears sharpening angle boundary",
		"greenhouse skylight crank torque limit",
		"compost bin aeration baffle clearance",
		"seed packet ink waterproof smear rule",
		"kiln peephole mica cover inspection",
		"rainwater cistern mesh strainer flush",
		"grafting wax melting pot thermostat stop",
		"root cellar cedar slat airflow spacing",
		"beehive entrance reducer seasonal timing",
		"cold frame hinge pin corrosion check",
	}
	for i, topic := range guardTopics {
		cands = append(cands, Candidate{
			ID:          fmt.Sprintf("coex-guard-%02d", i),
			Text:        fmt.Sprintf("[界] Guardrail %d2%d on %s: %s", i+1, i+5, topic, strings.Repeat(fmt.Sprintf("bound-%d-hold ", i+1), 21)),
			Bucket:      BucketGuardrail,
			FromLedger:  true,
			Origin:      "user_authored",
			ConfirmedBy: "user",
			UserOwned:   true,
			Score:       90 - i,
			Days:        8,
			Last:        "2026-12-10",
		})
	}
	profileLines := []string{
		"Maintains a seasonal botanical conservatory with hand-logged temperature books and cedar staging benches.",
		"Prefers concise structural diagrams before step-by-step repair instructions during workshop maintenance.",
		"Keeps handwritten orchard graft ledgers organized by rootstock lineage and spring bloom week.",
		"Reviews archival herbarium plates in quiet morning sessions using daylight-balanced bench lamps.",
		"Schedules kiln firings around weekend drying windows so stoneware cools undisturbed overnight.",
		"Tracks regional frost dates across alpine and valley plots before ordering winter cover seeds.",
	}
	for i, line := range profileLines {
		cands = append(cands, Candidate{
			ID:            fmt.Sprintf("coex-prof-%02d", i),
			Text:          fmt.Sprintf("Core profile %d3%d: %s %s", i+1, i+2, line, strings.Repeat(fmt.Sprintf("note-%d ", i+1), 10)),
			Bucket:        BucketProfile,
			BasicIdentity: true,
			UserOwned:     true,
			Score:         85 - i,
			Days:          9,
			Last:          "2026-12-10",
		})
	}
	principles := []string{
		"[原] Compare direct physical gauge readings against secondhand notes before adjusting equipment.",
		"[原] Label every specimen folder with elevation, season, and collection method on intake.",
		"[原] Favor reversible small-batch trials before changing a full-season greenhouse schedule.",
	}
	for i, text := range principles {
		cands = append(cands, Candidate{
			ID:     fmt.Sprintf("coex-prin-%02d", i),
			Text:   text,
			Bucket: BucketPrinciple,
			Score:  88 - i,
			Days:   12,
			Last:   "2026-12-10",
		})
	}

	var yieldStats StandingYieldStats
	chosen, traces := ResidentWithinWithOptions(cands, BudgetTier12K, 200, ResidentOptions{
		StandingProfile: StandingProfileApplicability,
		AsOfDay:         "2026-12-10",
		YieldStats:      &yieldStats,
	})
	hotCapBytes, _ := hotSlotLimits(BudgetTier12K)
	var autoHardBytes, guardChosen, profileChosen, prinChosen, usedBytes int
	chosenIDs := make(map[string]bool, len(chosen))
	for _, c := range chosen {
		chosenIDs[c.ID] = true
		sz := len(c.Text) + residentOverhead
		usedBytes += sz
		switch {
		case strings.HasPrefix(c.ID, "coex-auto-hot-"):
			autoHardBytes += sz
		case strings.HasPrefix(c.ID, "coex-guard-"):
			guardChosen++
		case strings.HasPrefix(c.ID, "coex-prof-"):
			profileChosen++
		case strings.HasPrefix(c.ID, "coex-prin-"):
			prinChosen++
		}
	}
	if usedBytes > BudgetTier12K {
		t.Fatalf("standing used %d B > 12 KB budget %d B", usedBytes, BudgetTier12K)
	}
	if yieldStats.UsedBytes != usedBytes {
		t.Fatalf("YieldStats.UsedBytes = %d, want %d", yieldStats.UsedBytes, usedBytes)
	}
	if autoHardBytes > hotCapBytes {
		t.Fatalf("evidence_auto auto-hard overflowed hotCap: %d > %d", autoHardBytes, hotCapBytes)
	}
	if guardChosen == 0 || profileChosen == 0 || prinChosen != len(principles) {
		t.Fatalf("12K lanes must coexist without crowding out: guard=%d profile=%d prin=%d/%d (used=%d)",
			guardChosen, profileChosen, prinChosen, len(principles), usedBytes)
	}
	traceByID := make(map[string]entry.ExitTraceItem, len(traces))
	for _, tr := range traces {
		traceByID[tr.ID] = tr
	}
	for id := range chosenIDs {
		if tr := traceByID[id]; tr.Disposition != entry.ExitDispStanding {
			t.Fatalf("chosen candidate %s trace = %+v, want standing", id, tr)
		}
	}
}
