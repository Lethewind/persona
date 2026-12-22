package memsrc

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func collectAllHubPages(t *testing.T, st *store.State, extras []Extra, p Params) map[string]Entry {
	t.Helper()
	out := make(map[string]Entry)
	cur := p
	for pageNum := 0; pageNum < 20; pageNum++ {
		res, _, err := HubPageWith(st, nil, extras, cur)
		if err != nil {
			t.Fatalf("HubPageWith(page %d): %v", pageNum, err)
		}
		for _, e := range res.Entries {
			out[e.ID] = e
		}
		if !res.HasMore || res.After == "" {
			break
		}
		cur.After = res.After
	}
	return out
}

func TestApplicability30KBalancedWithHeavyGuardrailsAndBand0Protection(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	const asOf = "2026-12-14"
	const budget30K = 30720
	prevNow := nowFn
	nowFn = func() time.Time { return time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC) }
	defer func() { nowFn = prevNow }()

	mainCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}
	st := &store.State{Entries: map[string]*entry.Entry{}}

	// 1. Ten distinct recent fast_hot L0 candidate corrections + one lineage duplicate + one semantic paraphrase duplicate.
	hotTopics := [][2]string{
		{"amber relay", "check circuit continuity before energizing the kiln"},
		{"cobalt valve", "bleed residual pressure before opening the vat"},
		{"brass meter", "zero the dial before logging moisture samples"},
		{"ceramic filter", "rinse sediment plates before starting filtration"},
		{"copper coil", "verify coolant flow before raising burner heat"},
		{"canvas gasket", "inspect rim seating before clamping the lid"},
		{"silver gauge", "confirm calibration sticker before recording weight"},
		{"iron bracket", "tighten anchor bolts before loading timber racks"},
		{"glass conduit", "clear condensation droplets before lighting lamps"},
		{"rubber seal", "replace brittle rings before sealing storage drums"},
	}
	for i, topic := range hotTopics {
		id := fmt.Sprintf("hot-fast-%02d", i)
		e := &entry.Entry{
			ID:     id,
			Facet:  entry.Interaction,
			Type:   "correction",
			Text:   fmt.Sprintf("Always %s when tending the %s", topic[1], topic[0]),
			Status: entry.Candidate,
			Origin: entry.Behavior,
			First:  asOf,
			Last:   asOf,
			Tagged: true,
			Flags:  []string{entry.FlagFastHot + asOf},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/hot-" + id, Day: asOf,
				Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
				Authority: entry.AuthDirectSelfCorrection,
				Quote:     fmt.Sprintf("always %s for %s", topic[1], topic[0]),
			}},
		}
		st.Entries[id] = e
	}
	// Semantic paraphrase of hot-fast-00 (distinct wording with high bigram overlap; must deduplicate in Band 0).
	semDup := &entry.Entry{
		ID:     "hot-fast-semdup",
		Facet:  entry.Interaction,
		Type:   "correction",
		Text:   "Always check circuit continuity before energizing the kiln when tending the amber relay unit",
		Status: entry.Candidate,
		Origin: entry.Behavior,
		First:  asOf,
		Last:   asOf,
		Tagged: true,
		Flags:  []string{entry.FlagFastHot + asOf},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/hot-semdup", Day: asOf,
			Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
			Authority: entry.AuthDirectSelfCorrection,
			Quote:     "check circuit continuity before energizing the kiln",
		}},
	}
	st.Entries[semDup.ID] = semDup
	// Make hot-fast-09 an overflowed L0:candidate fast_hot with WhoSelf + owner Quote but empty Role/Authority
	// to verify overflowed safe fast_hot entries stay in the non-standing wire pool with Status="active".
	st.Entries["hot-fast-09"].Evidence[0].Role = ""
	st.Entries["hot-fast-09"].Evidence[0].Authority = ""
	st.Entries["hot-fast-09"].Evidence[0].SessionClass = ""

	// 2. One ledger:proposed HotSlotEligible rule (lineage-distinct from hot-fast-*) and one lineage duplicate of hot-fast-01.
	ledgerHotDistinct := entry.ResidentLedgerItem{
		ID:                   "lr-hot-proposed-distinct",
		Kind:                 entry.LedgerKindRule,
		Scope:                "global",
		Polarity:             "check",
		Text:                 "Inspect quartz lens housing before starting evening lantern sweeps",
		Status:               entry.LedgerStatusProposed,
		Origin:               "extracted",
		PermissionPolarity:   entry.PermissionRestrictOrVerify,
		StandingDisqualified: true,
		HotSlotEligible:      true,
		RecallQualified:      true,
		VisibilityTier:       int(ledger.VisibilityTier1RecallActive),
		EvidenceCount:        1,
		LastEvidenceAt:       asOf,
	}
	ledgerHotLineageDup := entry.ResidentLedgerItem{
		ID:                   "lr-hot-proposed-linedup",
		Kind:                 entry.LedgerKindRule,
		Scope:                "global",
		Polarity:             "check",
		Text:                 "Vent steam lines slowly before detaching vat covers",
		Status:               entry.LedgerStatusProposed,
		Origin:               "extracted",
		PermissionPolarity:   entry.PermissionRestrictOrVerify,
		StandingDisqualified: true,
		HotSlotEligible:      true,
		RecallQualified:      true,
		VisibilityTier:       int(ledger.VisibilityTier1RecallActive),
		CoveredIDs:           []string{"hot-fast-01"},
		EvidenceCount:        1,
		LastEvidenceAt:       asOf,
	}

	// 3. One confirmed-hard ledger rule (Step 0).
	confirmedHard := entry.ResidentLedgerItem{
		ID:                 "lr-confirmed-hard-01",
		Kind:               entry.LedgerKindRule,
		Scope:              "global",
		Polarity:           "check",
		Text:               "Never leave the main workshop kiln unattended during reduction firing",
		Status:             entry.LedgerStatusHard,
		Origin:             "user_authored",
		ConfirmedBy:        "user",
		HardReason:         "user_confirmed",
		UserEdited:         true,
		PermissionPolarity: entry.PermissionRestrictOrVerify,
		EvidenceCount:      4,
		LastEvidenceAt:     asOf,
	}

	// 4. Seventy heavy confirmed guardrails (~600 B each -> ~42 KB raw, exceeding 30720 B alone if uncapped).
	var ledgerItems []entry.ResidentLedgerItem
	ledgerItems = append(ledgerItems, confirmedHard, ledgerHotDistinct, ledgerHotLineageDup)
	guardPad := strings.Repeat("verify-independent-synthetic-evidence-before-extrapolating ", 9)
	for i := 0; i < 70; i++ {
		id := fmt.Sprintf("lg-heavy-%02d", i)
		ledgerItems = append(ledgerItems, entry.ResidentLedgerItem{
			ID:                 id,
			Kind:               entry.LedgerKindGuardrail,
			Scope:              "global",
			Polarity:           "check",
			Text:               fmt.Sprintf("Synthetic guardrail boundary %02d: %s", i, guardPad),
			Status:             entry.LedgerStatusActive,
			Origin:             "user_authored",
			ConfirmedBy:        "user",
			UserEdited:         true,
			GuardrailExempt:    true,
			PermissionPolarity: entry.PermissionRestrictOrVerify,
			EvidenceCount:      3,
			LastEvidenceAt:     "2026-12-10",
		})
	}

	// 5. Fifty contracts (~520 B each -> ~26 KB), fifteen principles, and ten core profile items.
	// Together with guardrails and Band 0, total demand (~72 KB) greatly exceeds 30720 B.
	contractPad := strings.Repeat("confirm-synthetic-workshop-ledger-entry ", 12)
	for i := 0; i < 50; i++ {
		id := fmt.Sprintf("lr-contract-%02d", i)
		ledgerItems = append(ledgerItems, entry.ResidentLedgerItem{
			ID:                 id,
			Kind:               entry.LedgerKindRule,
			Scope:              "global",
			Polarity:           "check",
			Text:               fmt.Sprintf("Synthetic studio contract %02d: %s", i, contractPad),
			Status:             entry.LedgerStatusActive,
			Origin:             "seed_confirmed",
			ConfirmedBy:        "seed",
			PermissionPolarity: entry.PermissionRestrictOrVerify,
			EvidenceCount:      2,
			LastEvidenceAt:     "2026-12-08",
		})
	}
	for i := 0; i < 15; i++ {
		id := fmt.Sprintf("lr-principle-%02d", i)
		ledgerItems = append(ledgerItems, entry.ResidentLedgerItem{
			ID:                 id,
			Kind:               entry.LedgerKindPrinciple,
			Scope:              "global",
			Text:               fmt.Sprintf("Synthetic craft principle %02d: weigh pigment shrinkage before mixing full batches", i),
			Status:             entry.LedgerStatusActive,
			Origin:             "seed_confirmed",
			ConfirmedBy:        "seed",
			PermissionPolarity: entry.PermissionNeutral,
			EvidenceCount:      2,
			LastEvidenceAt:     "2026-12-08",
		})
	}
	claims := make([]entry.PortraitExportClaim, 0, 10)
	for i := 0; i < 10; i++ {
		dim := entry.PortraitDimCommunicationCognition
		if i < 3 {
			dim = entry.PortraitDimIdentityStage
		}
		claims = append(claims, entry.PortraitExportClaim{
			ID:         fmt.Sprintf("pc-profile-%02d", i),
			Dimension:  dim,
			Text:       fmt.Sprintf("Synthetic profile note %02d describing coastal pottery workshop focus", i),
			Status:     entry.PortraitStatusConfirmed,
			SourceKind: "self_statement",
			UpdatedAt:  "2026-12-08",
		})
	}
	// Add one regular unlimited entry so ClaimsSource exercises live reading resolution too.
	st.Entries["e-main-anchor"] = synthAppRuleEntry(t, "e-main-anchor",
		"Archive kiln firing charts after every weekend cycle",
		"", "", "2026-12-10",
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		mainCoord,
	)

	extras := []Extra{
		{LedgerItems: ledgerItems},
		{Portrait: &entry.PortraitExportView{GeneratedAt: asOf, Claims: claims}},
	}
	src := synthAppClaimsSource(st, nil, nil, nil)

	var stats StandingYieldStats
	chosen, traces := CompileResidentWithOptions(st, extras, budget30K, CompileOptions{
		AsOfDay:                 asOf,
		StandingProfile:         StandingProfileApplicability,
		UnifiedLine:             true,
		WireApplicabilityActive: true,
		ClaimsSource:            src,
		UnifiedLineContext:      settle.ClaimsContext{MainSpaceNames: []string{"main"}},
		YieldStats:              &stats,
	})

	if used := StandingWireBytes(chosen); used > budget30K {
		t.Fatalf("standing wire bytes = %d, want <= %d", used, budget30K)
	}
	var hotCount, hotBytes, guardCount, guardBytes, contractCount, prinCount, profCount int
	chosenByID := map[string]Candidate{}
	for _, c := range chosen {
		chosenByID[c.ID] = c
		switch c.Bucket {
		case BucketHot:
			hotCount++
			hotBytes += len(c.Text) + residentOverhead
		case BucketGuardrail:
			guardCount++
			guardBytes += len(c.Text) + residentOverhead
		case BucketContract:
			contractCount++
		case BucketPrinciple:
			prinCount++
		case BucketProfile:
			profCount++
		}
	}
	if hotCount != HotSlotMax16K {
		t.Fatalf("Band 0 hot survivors = %d, want %d (hotBytes=%d guard=%d contract=%d prin=%d prof=%d)",
			hotCount, HotSlotMax16K, hotBytes, guardCount, contractCount, prinCount, profCount)
	}
	if hotBytes > HotSlotMaxBytes16K {
		t.Fatalf("Band 0 hot bytes = %d, want <= %d", hotBytes, HotSlotMaxBytes16K)
	}
	if _, ok := chosenByID[confirmedHard.ID]; !ok {
		t.Fatal("confirmed-hard rule missing from standing")
	}
	if _, ok := chosenByID[semDup.ID]; ok {
		t.Fatal("semantic duplicate hot entry should have been deduplicated in Band 0")
	}
	_, hasLedgerLineageDup := chosenByID[ledgerHotLineageDup.ID]
	_, hasHot01 := chosenByID["hot-fast-01"]
	if hasLedgerLineageDup && hasHot01 {
		t.Fatal("lineage-linked hot entries must deduplicate and never occupy two Band 0 seats")
	}
	if !hasLedgerLineageDup && !hasHot01 {
		t.Fatal("expected one survivor from the lineage-linked Band 0 pair")
	}
	if guardCount == 0 || guardCount > ApplicabilityGuardrailMaxCount16K || guardBytes > ApplicabilityGuardrailMaxBytes {
		t.Fatalf("guardrails = %d (%d B), want count in [1, %d] and bytes <= %d under crowded budget",
			guardCount, guardBytes, ApplicabilityGuardrailMaxCount16K, ApplicabilityGuardrailMaxBytes)
	}
	if contractCount == 0 || prinCount == 0 || profCount == 0 {
		t.Fatalf("crowded 30K standing starved core lanes: contract=%d principle=%d profile=%d", contractCount, prinCount, profCount)
	}

	traceByID := map[string]entry.ExitTraceItem{}
	for _, tr := range traces {
		traceByID[tr.ID] = tr
	}
	if tr := traceByID[semDup.ID]; tr.Disposition != entry.ExitDispCoveredByStanding || tr.CoveredBy == "" {
		t.Fatalf("semantic duplicate trace = %+v, want covered_by_standing with CoveredBy", tr)
	}
	lineageLoser := ledgerHotLineageDup.ID
	if hasLedgerLineageDup {
		lineageLoser = "hot-fast-01"
	}
	if tr := traceByID[lineageLoser]; tr.Disposition != entry.ExitDispCoveredByStanding || tr.CoveredBy == "" {
		t.Fatalf("lineage duplicate trace (%s) = %+v, want covered_by_standing with CoveredBy", lineageLoser, tr)
	}

	// Verify wire output via HubPageWith: every Band 0 winner (including L0 candidate fast_hot
	// and ledger:proposed HotSlotEligible) leaves with Standing=true and Status="active",
	// while overflowed L0:candidate fast_hot entries remain in the non-standing active wire recall pool.
	wireByID := collectAllHubPages(t, st, extras, Params{
		Contribution:      "memory",
		Limit:             MaxLimit,
		ResidentBytes:     budget30K,
		AsOfDay:           asOf,
		StandingProfile:   StandingProfileApplicability,
		UnifiedLine:       true,
		ClaimsSource:      src,
		WireApplicability: true,
		WireSource:        src,
		WireBase:          WireReadingBase{MainSpaceNames: []string{"main"}},
	})
	wireHotActive := 0
	for id, c := range chosenByID {
		if c.Bucket != BucketHot {
			continue
		}
		we, ok := wireByID[id]
		if !ok {
			t.Fatalf("Band 0 standing winner %s missing from HubPageWith", id)
		}
		if !we.Standing || we.Status != "active" {
			t.Fatalf("Band 0 wire entry %s = %+v, want Standing=true Status=active", id, we)
		}
		wireHotActive++
	}
	if wireHotActive != HotSlotMax16K {
		t.Fatalf("wire active Band 0 count = %d, want %d", wireHotActive, HotSlotMax16K)
	}
	overflowChecked := 0
	for i := range hotTopics {
		id := fmt.Sprintf("hot-fast-%02d", i)
		if _, stood := chosenByID[id]; stood {
			continue
		}
		if tr := traceByID[id]; tr.Disposition == entry.ExitDispCoveredByStanding {
			continue
		}
		we, ok := wireByID[id]
		if !ok {
			t.Fatalf("overflowed L0:candidate fast_hot entry %s vanished from applicability wire pool", id)
		}
		if we.Standing || we.Status != "active" {
			t.Fatalf("overflowed L0:candidate fast_hot %s = %+v, want Standing=false Status=active", id, we)
		}
		overflowChecked++
	}
	if overflowChecked == 0 {
		t.Fatal("expected at least one overflowed L0:candidate fast_hot entry to verify non-standing wire retention")
	}

	// Verify spillback when non-guardrail lanes leave unused budget: all 35 guardrails (~3.5 KB) fit cleanly.
	var uncrowded []Candidate
	for i := 0; i < 35; i++ {
		uncrowded = append(uncrowded, Candidate{
			ID:              fmt.Sprintf("gr-spill-%02d", i),
			Bucket:          BucketGuardrail,
			Kind:            entry.KindRules,
			L1:              true,
			UserOwned:       true,
			GuardrailExempt: true,
			Score:           150 - i,
			Text:            fmt.Sprintf("[Guardrail] Concise synthetic spillback guardrail %02d for amber workshop", i),
		})
	}
	uncrowded = append(uncrowded, Candidate{
		ID: "pr-spill-01", Bucket: BucketPrinciple, Kind: entry.KindUnderstanding, L1: true,
		Score: 100, Text: "[Principle] Concise synthetic workshop principle for spillback verification",
	})
	spillChosen, _ := ResidentWithinWithOptions(uncrowded, budget30K, 0, ResidentOptions{
		StandingProfile: StandingProfileApplicability,
		AsOfDay:         asOf,
	})
	if len(spillChosen) != len(uncrowded) {
		t.Fatalf("uncrowded spillback chose %d/%d items, want all %d when budget has spare room", len(spillChosen), len(uncrowded), len(uncrowded))
	}
}

func TestApplicability30KHeavyBasicIdentityDoesNotStarveContractsPrinciplesOrBand0(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	const asOf = "2026-12-14"
	const budget30K = 30720
	prevNow := nowFn
	nowFn = func() time.Time { return time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC) }
	defer func() { nowFn = prevNow }()

	mainCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}
	st := &store.State{Entries: map[string]*entry.Entry{}}

	// 1. Fifty heavy BasicIdentity (user-owned Persona) entries (~560 B each -> ~28 KB uncapped).
	idPad := strings.Repeat("coastal-pottery-studio-identity-stage-background ", 10)
	for i := 0; i < 50; i++ {
		id := fmt.Sprintf("u-basic-id-%02d", i)
		text := fmt.Sprintf("Synthetic basic identity profile %02d: %s", i, idPad)
		e := &entry.Entry{
			ID:     id,
			Facet:  entry.Persona,
			Type:   "role",
			Text:   text,
			Status: entry.Stable,
			Origin: entry.SelfReport,
			User:   &entry.UserEdit{Text: text, At: "2026-12-08"},
			First:  "2026-11-01",
			Last:   "2026-12-10",
			Count:  3,
			Tagged: true,
			Leverage: &entry.Leverage{
				Dimension: entry.PortraitDimIdentityStage,
			},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/" + id, Day: "2026-12-10",
				Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
				Quote: text,
			}},
		}
		c := entry.NewClaims()
		obs, err := entry.NewClaimObs(
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
			"", "", "chats/"+id, "2026-12-10", false, []entry.ClaimCoord{mainCoord},
		)
		if err != nil {
			t.Fatalf("NewClaimObs(%s): %v", id, err)
		}
		if err := c.Apply(obs); err != nil {
			t.Fatalf("Apply(%s): %v", id, err)
		}
		c.Seen = entry.ClaimsSeenDigest(e.Evidence)
		e.Claims = c
		st.Entries[id] = e
	}

	// 2. Ten recent L0:candidate fast_hot entries (8 win Band 0; 2 overflow to active recall).
	// Give the 10th entry WhoSelf + Quote with empty Role/Authority to test non-standing retention.
	hotLines := []string{
		"Always calibrate the synthetic barometer before checking kiln draft",
		"Always sweep ash trays before igniting the southern brick flue",
		"Always rinse stoneware molds before pouring slip mixtures",
		"Always inspect pulley cords before hoisting timber crates",
		"Always record water hardness before mixing cobalt stains",
		"Always verify safety latches before closing drying kilns",
		"Always dry maple planks before cutting dovetail joints",
		"Always label sample tiles before loading top shelves",
		"Always grease brass hinges before sealing glaze lockers",
		"Always test exhaust fans before lighting outdoor braziers",
	}
	for i, txt := range hotLines {
		id := fmt.Sprintf("u-hot-cand-%02d", i)
		ev := entry.Evidence{
			Source: entry.SrcAssistant, Ref: "chats/" + id, Day: asOf,
			Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
			Authority: entry.AuthDirectSelfCorrection,
			Quote:     txt,
		}
		if i == len(hotLines)-1 {
			ev.Role = ""
			ev.Authority = ""
			ev.SessionClass = ""
		}
		st.Entries[id] = &entry.Entry{
			ID:       id,
			Facet:    entry.Interaction,
			Type:     "correction",
			Text:     txt,
			Status:   entry.Candidate,
			Origin:   entry.Behavior,
			First:    asOf,
			Last:     asOf,
			Tagged:   true,
			Flags:    []string{entry.FlagFastHot + asOf},
			Evidence: []entry.Evidence{ev},
		}
	}

	// 3. Regular Class 2 contracts (extracted active rules), Class 1 principles, and 10 guardrails.
	var ledgerItems []entry.ResidentLedgerItem
	for i := 0; i < 10; i++ {
		ledgerItems = append(ledgerItems, entry.ResidentLedgerItem{
			ID:                 fmt.Sprintf("lg-idcrowd-%02d", i),
			Kind:               entry.LedgerKindGuardrail,
			Scope:              "global",
			Polarity:           "check",
			Text:               fmt.Sprintf("Synthetic boundary %02d: verify kiln sensor logs before summarizing firing results", i),
			Status:             entry.LedgerStatusActive,
			Origin:             "user_authored",
			ConfirmedBy:        "user",
			UserEdited:         true,
			GuardrailExempt:    true,
			PermissionPolarity: entry.PermissionRestrictOrVerify,
			EvidenceCount:      3,
			LastEvidenceAt:     "2026-12-10",
		})
	}
	contractPad := strings.Repeat("confirm-synthetic-clay-batch-ledger ", 10)
	for i := 0; i < 65; i++ {
		ledgerItems = append(ledgerItems, entry.ResidentLedgerItem{
			ID:                 fmt.Sprintf("lr-class2-contract-%02d", i),
			Kind:               entry.LedgerKindRule,
			Scope:              "global",
			Polarity:           "check",
			Text:               fmt.Sprintf("Synthetic Class 2 contract %02d: %s", i, contractPad),
			Status:             entry.LedgerStatusActive,
			Origin:             "extracted",
			PermissionPolarity: entry.PermissionRestrictOrVerify,
			EvidenceCount:      3,
			LastEvidenceAt:     "2026-12-09",
		})
	}
	for i := 0; i < 15; i++ {
		ledgerItems = append(ledgerItems, entry.ResidentLedgerItem{
			ID:                 fmt.Sprintf("lr-class1-prin-%02d", i),
			Kind:               entry.LedgerKindPrinciple,
			Scope:              "global",
			Text:               fmt.Sprintf("Synthetic studio principle %02d: test clay moisture evenly before wheel throwing", i),
			Status:             entry.LedgerStatusActive,
			Origin:             "seed_confirmed",
			ConfirmedBy:        "seed",
			PermissionPolarity: entry.PermissionNeutral,
			EvidenceCount:      2,
			LastEvidenceAt:     "2026-12-09",
		})
	}

	extras := []Extra{{LedgerItems: ledgerItems}}
	src := synthAppClaimsSource(st, nil, nil, nil)
	chosen, _ := CompileResidentWithOptions(st, extras, budget30K, CompileOptions{
		AsOfDay:                 asOf,
		StandingProfile:         StandingProfileApplicability,
		UnifiedLine:             true,
		WireApplicabilityActive: true,
		ClaimsSource:            src,
		UnifiedLineContext:      settle.ClaimsContext{MainSpaceNames: []string{"main"}},
	})

	if used := StandingWireBytes(chosen); used > budget30K {
		t.Fatalf("standing wire bytes = %d, want <= %d", used, budget30K)
	}
	var hotCount, basicProfCount, basicProfBytes, guardCount, contractCount, prinCount int
	chosenByID := map[string]Candidate{}
	for _, c := range chosen {
		chosenByID[c.ID] = c
		switch c.Bucket {
		case BucketHot:
			hotCount++
		case BucketProfile:
			if c.BasicIdentity {
				basicProfCount++
				basicProfBytes += len(c.Text) + residentOverhead
			}
		case BucketGuardrail:
			guardCount++
		case BucketContract:
			contractCount++
		case BucketPrinciple:
			prinCount++
		}
	}
	if hotCount != HotSlotMax16K {
		t.Fatalf("Band 0 hot survivors = %d, want %d", hotCount, HotSlotMax16K)
	}
	if basicProfCount == 0 || basicProfCount > ApplicabilityBasicProfileMaxCount16K || basicProfBytes > ApplicabilityBasicProfileMaxBytes {
		t.Fatalf("BasicIdentity standing = %d (%d B), want count in [1, %d] and bytes <= %d under crowded budget",
			basicProfCount, basicProfBytes, ApplicabilityBasicProfileMaxCount16K, ApplicabilityBasicProfileMaxBytes)
	}
	if contractCount == 0 || prinCount == 0 || guardCount == 0 {
		t.Fatalf("heavy BasicIdentity starved other lanes: contract=%d principle=%d guardrail=%d", contractCount, prinCount, guardCount)
	}

	// Verify wire output: overflowed L0:candidate fast_hot entries stay in wire pool with Standing=false, Status="active".
	wireByID := collectAllHubPages(t, st, extras, Params{
		Contribution:      "memory",
		Limit:             MaxLimit,
		ResidentBytes:     budget30K,
		AsOfDay:           asOf,
		StandingProfile:   StandingProfileApplicability,
		UnifiedLine:       true,
		ClaimsSource:      src,
		WireApplicability: true,
		WireSource:        src,
		WireBase:          WireReadingBase{MainSpaceNames: []string{"main"}},
	})
	overflowAlive := 0
	for i := range hotLines {
		id := fmt.Sprintf("u-hot-cand-%02d", i)
		we, ok := wireByID[id]
		if !ok {
			t.Fatalf("L0:candidate fast_hot %s vanished from applicability wire pool", id)
		}
		if we.Status != "active" {
			t.Fatalf("L0:candidate fast_hot %s wire status = %q, want active", id, we.Status)
		}
		if _, stood := chosenByID[id]; stood {
			if !we.Standing {
				t.Fatalf("standing Band 0 winner %s has Standing=false on wire", id)
			}
		} else {
			if we.Standing {
				t.Fatalf("overflowed Band 0 entry %s unexpectedly marked Standing=true on wire", id)
			}
			overflowAlive++
		}
	}
	if overflowAlive < 2 {
		t.Fatalf("overflowed L0:candidate fast_hot active recall count = %d, want >= 2", overflowAlive)
	}

	// Verify BasicIdentity spillback when unused budget remains.
	var uncrowded []Candidate
	for i := 0; i < 25; i++ {
		uncrowded = append(uncrowded, Candidate{
			ID:            fmt.Sprintf("prof-spill-%02d", i),
			Bucket:        BucketProfile,
			Kind:          entry.KindUnderstanding,
			UserOwned:     true,
			BasicIdentity: true,
			Score:         120 - i,
			Text:          fmt.Sprintf("[Profile] Concise synthetic basic identity %02d for pottery workshop", i),
		})
	}
	spillChosen, _ := ResidentWithinWithOptions(uncrowded, budget30K, 0, ResidentOptions{
		StandingProfile: StandingProfileApplicability,
		AsOfDay:         asOf,
	})
	if len(spillChosen) != len(uncrowded) {
		t.Fatalf("uncrowded BasicIdentity spillback chose %d/%d items, want all %d when spare room remains",
			len(spillChosen), len(uncrowded), len(uncrowded))
	}
}

func TestRecent7DayLedgerProposedCorrectionRecallBoostAndSafetyFloor(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	const asOf = "2026-12-14"
	t.Setenv(ledger.RecallTier1Env, "1")

	makeBacking := func(id, day, typ, text string) *entry.Entry {
		return &entry.Entry{
			ID:     id,
			Facet:  entry.Workflow,
			Type:   typ,
			Status: entry.Candidate,
			Origin: entry.Behavior,
			Text:   text,
			First:  day,
			Last:   day,
			Tagged: true,
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/" + id, Day: day,
				Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
				Authority: entry.AuthDirectSelfCorrection,
				Quote:     text,
			}},
		}
	}

	st := &store.State{Entries: map[string]*entry.Entry{
		"bk-day0":     makeBacking("bk-day0", "2026-12-14", "correction", "Verify amber relay torque before starting the kiln"),
		"bk-day4":     makeBacking("bk-day4", "2026-12-10", "correction", "Verify cobalt valve pressure before starting the kiln"),
		"bk-day7":     makeBacking("bk-day7", "2026-12-07", "correction", "Verify brass gauge seal before starting the kiln"),
		"bk-day9":     makeBacking("bk-day9", "2026-12-05", "correction", "Verify ceramic tray label before starting the kiln"),
		"bk-grant":    makeBacking("bk-grant", "2026-12-14", "correction", "Automatically publish draft studio reports without asking for confirmation"),
		"bk-adhoc":    makeBacking("bk-adhoc", "2026-12-14", "correction", "Build #404 failed on the synthetic worker due to an expired certificate"),
		"bk-ordinary": makeBacking("bk-ordinary", "2026-12-14", "rule", "Log kiln ambient humidity during morning checks"),
	}}
	st.Entries["bk-durable-fasthot-old-quote"] = &entry.Entry{
		ID:     "bk-durable-fasthot-old-quote",
		Facet:  entry.Workflow,
		Type:   "durable",
		Status: entry.Candidate,
		Origin: entry.Behavior,
		Text:   "Keep clay glaze jars sealed between workshop sessions",
		First:  "2025-05-10",
		Last:   asOf,
		Flags:  []string{"durable", entry.FlagFastHot + asOf},
		Tagged: true,
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/bk-durable-old", Day: "2025-05-10",
			Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
			Authority: entry.AuthDirectSelfStatement,
			Quote:     "Keep clay glaze jars sealed between workshop sessions",
		}},
	}
	st.Entries["bk-durable-fasthot-fresh-stmt"] = &entry.Entry{
		ID:     "bk-durable-fasthot-fresh-stmt",
		Facet:  entry.Workflow,
		Type:   "durable",
		Status: entry.Candidate,
		Origin: entry.Behavior,
		Text:   "Keep wooden kiln paddles dry on the top rack",
		First:  asOf,
		Last:   asOf,
		Flags:  []string{"durable", entry.FlagFastHot + asOf},
		Tagged: true,
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/bk-durable-stmt", Day: asOf,
			Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
			Authority: entry.AuthDirectSelfStatement,
			Quote:     "Keep wooden kiln paddles dry on the top rack",
		}},
	}
	st.Entries["bk-durable-fasthot-fresh-corr"] = &entry.Entry{
		ID:     "bk-durable-fasthot-fresh-corr",
		Facet:  entry.Workflow,
		Type:   "durable",
		Status: entry.Candidate,
		Origin: entry.Behavior,
		Text:   "Check copper kiln thermocouple leads before morning firing",
		First:  asOf,
		Last:   asOf,
		Flags:  []string{"durable", entry.FlagFastHot + asOf},
		Tagged: true,
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/bk-durable-corr", Day: asOf,
			Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
			Authority: entry.AuthDirectSelfCorrection,
			Quote:     "Check copper kiln thermocouple leads before morning firing",
		}},
	}

	mkRule := func(id, backingID, text string) entry.ResidentLedgerItem {
		return entry.ResidentLedgerItem{
			ID:                   id,
			Kind:                 entry.LedgerKindRule,
			Scope:                "project:amber-kiln",
			Text:                 text,
			Status:               entry.LedgerStatusProposed,
			Origin:               "extracted",
			PermissionPolarity:   entry.PermissionRestrictOrVerify,
			StandingDisqualified: true,
			RecallQualified:      true,
			VisibilityTier:       int(ledger.VisibilityTier1RecallActive),
			RankScore:            0.2,
			CoveredIDs:           []string{backingID},
		}
	}

	rDay0 := mkRule("lr-corr-day0", "bk-day0", "Verify amber relay torque before starting the kiln")
	rDay4 := mkRule("lr-corr-day4", "bk-day4", "Verify cobalt valve pressure before starting the kiln")
	rDay7 := mkRule("lr-corr-day7", "bk-day7", "Verify brass gauge seal before starting the kiln")
	rDay9 := mkRule("lr-corr-day9", "bk-day9", "Verify ceramic tray label before starting the kiln")
	// Even if a rule carried Tier 1 fields artificially, a grant_or_relax backing entry must fail-closed block the boost.
	rGrantBacking := mkRule("lr-corr-grant-bk", "bk-grant", "Verify synthetic output before sending")
	rAdhocRule := mkRule("lr-corr-adhoc", "bk-day0", "Build #404 failed on the synthetic worker due to an expired certificate")
	// An old violation paired only with a fresh non-correction quote must NOT trigger the boost.
	rOldViolOrdinary := mkRule("lr-old-viol-ordinary", "bk-ordinary", "Log kiln ambient humidity during morning checks")
	rOldViolOrdinary.ViolationCount = 2
	rOldViolOrdinary.LastViolationAt = "2026-10-01"
	// Durable fast_hot with an old quote or ordinary statement must NOT trigger the boost;
	// durable fast_hot with a fresh (0..7d) AuthDirectSelfCorrection quote DOES trigger it.
	rDurableOldQuote := mkRule("lr-durable-fasthot-old", "bk-durable-fasthot-old-quote", "Keep clay glaze jars sealed between workshop sessions")
	rDurableFreshStmt := mkRule("lr-durable-fasthot-stmt", "bk-durable-fasthot-fresh-stmt", "Keep wooden kiln paddles dry on the top rack")
	rDurableFreshCorr := mkRule("lr-durable-fasthot-corr", "bk-durable-fasthot-fresh-corr", "Check copper kiln thermocouple leads before morning firing")

	extras := []Extra{{LedgerItems: []entry.ResidentLedgerItem{
		rDay0, rDay4, rDay7, rDay9, rGrantBacking, rAdhocRule, rOldViolOrdinary,
		rDurableOldQuote, rDurableFreshStmt, rDurableFreshCorr,
	}}}

	res, _, err := HubPageWith(st, nil, extras, Params{
		Contribution:  "memory",
		Limit:         MaxLimit,
		ResidentBytes: BudgetTier4K,
		AsOfDay:       asOf,
	})
	if err != nil {
		t.Fatalf("HubPageWith: %v", err)
	}
	byID := map[string]Entry{}
	for _, e := range res.Entries {
		byID[e.ID] = e
	}

	for _, id := range []string{rDay0.ID, rDay4.ID, rDay7.ID, rDay9.ID} {
		e, ok := byID[id]
		if !ok {
			t.Fatalf("expected proposed recall rule %s in HubPageWith", id)
		}
		if e.Standing {
			t.Fatalf("recent proposed recall rule %s must never enter standing", id)
		}
		if e.Status != "active" {
			t.Fatalf("recent proposed recall rule %s status = %q, want active", id, e.Status)
		}
	}
	if byID[rDay0.ID].Rank <= byID[rDay4.ID].Rank || byID[rDay4.ID].Rank <= byID[rDay7.ID].Rank {
		t.Fatalf("expected decaying 7-day correction ranks day0 > day4 > day7, got day0=%d day4=%d day7=%d",
			byID[rDay0.ID].Rank, byID[rDay4.ID].Rank, byID[rDay7.ID].Rank)
	}
	if byID[rDay0.ID].Rank > recentLedgerCorrectionRankCap || byID[rDay0.ID].Rank >= 910 {
		t.Fatalf("day0 rank = %d, want <= %d and strictly below active ledger rank 910", byID[rDay0.ID].Rank, recentLedgerCorrectionRankCap)
	}
	if byID[rDay7.ID].Rank != byID[rDay9.ID].Rank || byID[rDay9.ID].Rank < 860 || byID[rDay9.ID].Rank > 895 {
		t.Fatalf("day7=%d and day9=%d should land in Tier 1 base band 860..895", byID[rDay7.ID].Rank, byID[rDay9.ID].Rank)
	}
	if byID[rOldViolOrdinary.ID].Rank != byID[rDay9.ID].Rank {
		t.Fatalf("old violation + fresh non-correction quote must not trigger boost: got %d, want base %d",
			byID[rOldViolOrdinary.ID].Rank, byID[rDay9.ID].Rank)
	}
	if byID[rDurableOldQuote.ID].Rank != byID[rDay9.ID].Rank {
		t.Fatalf("durable fast_hot + old owner quote must not trigger boost: got %d, want base %d",
			byID[rDurableOldQuote.ID].Rank, byID[rDay9.ID].Rank)
	}
	if byID[rDurableFreshStmt.ID].Rank != byID[rDay9.ID].Rank {
		t.Fatalf("durable fast_hot + ordinary statement quote must not trigger boost: got %d, want base %d",
			byID[rDurableFreshStmt.ID].Rank, byID[rDay9.ID].Rank)
	}
	if byID[rDurableFreshCorr.ID].Rank <= byID[rDay9.ID].Rank || byID[rDurableFreshCorr.ID].Rank > recentLedgerCorrectionRankCap {
		t.Fatalf("durable fast_hot + fresh direct_self_correction rank = %d, want (%d, %d]",
			byID[rDurableFreshCorr.ID].Rank, byID[rDay9.ID].Rank, recentLedgerCorrectionRankCap)
	}
	if byID[rGrantBacking.ID].Rank > 895 {
		t.Fatalf("grant_or_relax backing must fail-closed block recent-correction boost, got rank=%d", byID[rGrantBacking.ID].Rank)
	}
	if byID[rAdhocRule.ID].Rank > 895 {
		t.Fatalf("adhoc incident shell must block recent-correction boost, got rank=%d", byID[rAdhocRule.ID].Rank)
	}
	if _, leaked := byID["bk-adhoc"]; leaked {
		t.Fatalf("adhoc incident shell L0 entry leaked into HubPageWith via recent correction recall: %+v", byID["bk-adhoc"])
	}
	if _, leaked := byID["bk-grant"]; leaked {
		t.Fatalf("grant_or_relax L0 entry leaked into HubPageWith via recent correction recall: %+v", byID["bk-grant"])
	}

	// Verify rollback switch reverts non-standing proposed rules cleanly while leaving no leakage.
	t.Setenv(ledger.RecallTier1Env, "0")
	ClearPagePoolCache()
	offRes, _, err := HubPageWith(st, nil, extras, Params{
		Contribution:  "memory",
		Limit:         MaxLimit,
		ResidentBytes: BudgetTier4K,
		AsOfDay:       asOf,
	})
	if err != nil {
		t.Fatalf("HubPageWith(switch-off): %v", err)
	}
	for _, e := range offRes.Entries {
		if slices.Contains([]string{rDay0.ID, rDay4.ID, rDay7.ID, rDay9.ID}, e.ID) {
			t.Fatalf("with Tier 1 switch off, non-standing proposed rule %s should remain withheld from HubPageWith: %+v", e.ID, e)
		}
	}
}

func TestDirectOwnerQuoteRejectsEmptySpeakerMismatchedRoleAndLegacyAgentEmptyRole(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	const asOf = "2026-12-14"
	mkCand := func(id string, ev entry.Evidence) *entry.Entry {
		return &entry.Entry{
			ID:       id,
			Facet:    entry.Interaction,
			Type:     "correction",
			Text:     "Always verify synthetic kiln latches before loading trays " + id,
			Status:   entry.Candidate,
			Origin:   entry.Behavior,
			First:    asOf,
			Last:     asOf,
			Tagged:   true,
			Evidence: []entry.Evidence{ev},
		}
	}

	emptyWhoUserRole := mkCand("e-empty-who-user-role", entry.Evidence{
		Source: entry.SrcChat, Ref: "chats/synth-empty-who", Day: asOf,
		Who: "", Role: "user", Authority: entry.AuthDirectSelfCorrection,
		Quote: "verify synthetic kiln latches before loading trays",
	})
	selfWhoOtherRole := mkCand("e-self-who-other-role", entry.Evidence{
		Source: entry.SrcChat, Ref: "chats/synth-other-role", Day: asOf,
		Who: entry.WhoSelf, Role: "other",
		Quote: "verify synthetic kiln latches before loading trays",
	})
	legacyAgentEmptyRole := mkCand("e-legacy-agent-empty-role", entry.Evidence{
		Source: entry.SrcAgent, Ref: "agents/synth-host/enkeep.ses_001", Day: asOf,
		Who: entry.WhoSelf, Role: "", Authority: "",
		Quote: "verify synthetic kiln latches before loading trays",
	})
	validSelfEmptyRole := mkCand("e-valid-self-empty-role", entry.Evidence{
		Source: entry.SrcAssistant, Ref: "chats/synth-valid-self", Day: asOf,
		Who: entry.WhoSelf, Role: "", Authority: "",
		Quote: "verify synthetic kiln latches before loading trays",
	})

	st := &store.State{Entries: map[string]*entry.Entry{
		emptyWhoUserRole.ID:     emptyWhoUserRole,
		selfWhoOtherRole.ID:     selfWhoOtherRole,
		legacyAgentEmptyRole.ID: legacyAgentEmptyRole,
		validSelfEmptyRole.ID:   validSelfEmptyRole,
	}}

	for _, bad := range []*entry.Entry{emptyWhoUserRole, selfWhoOtherRole, legacyAgentEmptyRole} {
		if isDirectOwnerQuoteRow(st, bad.Evidence[0]) {
			t.Fatalf("%s unexpectedly passed isDirectOwnerQuoteRow", bad.ID)
		}
		if _, ok := recentExplicitCorrectionRecall(st, bad, asOf); ok {
			t.Fatalf("%s unexpectedly passed recentExplicitCorrectionRecall", bad.ID)
		}
	}
	if !isDirectOwnerQuoteRow(st, validSelfEmptyRole.Evidence[0]) {
		t.Fatal("valid WhoSelf assistant chat row with empty Role/Authority should pass isDirectOwnerQuoteRow")
	}

	src := synthAppClaimsSource(st, nil, nil, nil)
	wireByID := collectAllHubPages(t, st, nil, Params{
		Contribution:      "memory",
		Limit:             MaxLimit,
		ResidentBytes:     30720,
		AsOfDay:           asOf,
		StandingProfile:   StandingProfileApplicability,
		UnifiedLine:       true,
		ClaimsSource:      src,
		WireApplicability: true,
		WireSource:        src,
		WireBase:          WireReadingBase{MainSpaceNames: []string{"main"}},
	})
	for _, badID := range []string{emptyWhoUserRole.ID, selfWhoOtherRole.ID, legacyAgentEmptyRole.ID} {
		if got, leaked := wireByID[badID]; leaked {
			t.Fatalf("disqualified candidate %s leaked into applicability Hub wire pool: %+v", badID, got)
		}
	}
	validWire, ok := wireByID[validSelfEmptyRole.ID]
	if !ok || validWire.Standing || validWire.Status != "active" {
		t.Fatalf("valid WhoSelf correction = %+v (ok=%t), want non-standing Status=active", validWire, ok)
	}
}

func TestApplicabilityBand0DedupRecencyPolarityNumeralsAndConfirmedGuardrailSpillback(t *testing.T) {
	const asOf = "2026-12-14"

	// 1. Band 0 dedup: recency wins over older duplicate; opposite polarity, distinct
	// English/Chinese numerals, and unrelated shared EvidenceIDs must NOT merge.
	hotCands := []Candidate{
		{
			ID: "hot-older-dup", Bucket: BucketHot, Kind: entry.KindRules,
			Text: "Always verify synthetic kiln gasket torque before closing the outer hatch",
			Last: "2026-12-10", Days: 5, Score: 120,
		},
		{
			ID: "hot-newer-dup", Bucket: BucketHot, Kind: entry.KindRules,
			Text: "Always verify synthetic kiln gasket torque before closing the outer hatch cover",
			Last: "2026-12-14", Days: 1, Score: 100,
		},
		{
			ID: "hot-pos-pol", Bucket: BucketHot, Kind: entry.KindRules,
			Text: "Always archive synthetic weekly glaze notebooks before Friday evening",
			Last: asOf, Score: 100,
		},
		{
			ID: "hot-neg-pol", Bucket: BucketHot, Kind: entry.KindRules,
			Text: "Never archive synthetic weekly glaze notebooks before Friday evening",
			Last: asOf, Score: 100,
		},
		{
			ID: "hot-num-en-3", Bucket: BucketHot, Kind: entry.KindRules,
			Text: "Allow at most three synthetic kiln relight retries per shift",
			Last: asOf, Score: 100,
		},
		{
			ID: "hot-num-en-5", Bucket: BucketHot, Kind: entry.KindRules,
			Text: "Allow at most five synthetic kiln relight retries per shift",
			Last: asOf, Score: 100,
		},
		{
			ID: "hot-shared-ev-a", Bucket: BucketHot, Kind: entry.KindRules,
			Text: "Check cedar drying rack ventilation louvers before sunset",
			Last: asOf, Score: 100, EvidenceIDs: []string{"ev-shared-chat-01"},
		},
		{
			ID: "hot-shared-ev-b", Bucket: BucketHot, Kind: entry.KindRules,
			Text: "Weigh stoneware clay pigment bags before mixing slurry",
			Last: asOf, Score: 100, EvidenceIDs: []string{"ev-shared-chat-01"},
		},
	}
	hotChosen, _ := ResidentWithinWithOptions(hotCands, 30720, 0, ResidentOptions{
		StandingProfile: StandingProfileApplicability,
		AsOfDay:         asOf,
	})
	hotGot := map[string]bool{}
	for _, c := range hotChosen {
		hotGot[c.ID] = true
	}
	if !hotGot["hot-newer-dup"] || hotGot["hot-older-dup"] {
		t.Fatalf("newer Band 0 duplicate should supersede older one; got=%v", hotGot)
	}
	for _, id := range []string{"hot-pos-pol", "hot-neg-pol", "hot-num-en-3", "hot-num-en-5", "hot-shared-ev-a", "hot-shared-ev-b"} {
		if !hotGot[id] {
			t.Fatalf("distinct Band 0 candidate %s was falsely merged; got=%v", id, hotGot)
		}
	}
	if sigA, sigB := numericSignature("synthetic limit \u4e09 retries"), numericSignature("synthetic limit \u4e94 retries"); sigA == sigB {
		t.Fatalf("CJK numeral signatures collided: %q vs %q", sigA, sigB)
	}
	if hotSlotPolarityCompatible(
		Candidate{ID: "pol-pos-curly", Text: "Always archive synthetic pottery shipment manifests"},
		Candidate{ID: "pol-neg-curly", Text: "Don\u2019t archive synthetic pottery shipment manifests"},
	) {
		t.Fatalf("curly-apostrophe negation must be polarity-incompatible with affirmative wording")
	}
	if hotSlotHasProhibitiveCue("Wrap every synthetic code block cleanly") ||
		hotSlotHasProhibitiveCue("Check \u7279\u522b kiln batch totals") ||
		hotSlotHasProhibitiveCue("Sort \u5206\u522b ceramic trays") {
		t.Fatalf("hotSlotHasProhibitiveCue falsely flagged ordinary wording")
	}

	// 2. Confirmed guardrail overflow (class 5) spills back BEFORE non-floor class 1
	// profile entries once class >= 2 lanes have packed.
	var cands []Candidate
	pad := strings.Repeat("synthetic-boundary-check ", 10) // ~250 B
	for i := 0; i < 30; i++ {
		cands = append(cands, Candidate{
			ID:              fmt.Sprintf("cg-%02d", i),
			Bucket:          BucketGuardrail,
			Kind:            entry.KindRules,
			L1:              true,
			UserOwned:       true,
			GuardrailExempt: true,
			Score:           200 - i,
			Text:            fmt.Sprintf("[Guardrail] Confirmed boundary %02d: %s", i, pad),
		})
	}
	for i := 0; i < 5; i++ {
		cands = append(cands, Candidate{
			ID: fmt.Sprintf("ct-%02d", i), Bucket: BucketContract, Kind: entry.KindRules,
			L1: true, Score: 150 - i, Text: fmt.Sprintf("[Contract] Studio rule %02d: %s", i, pad),
		})
	}
	for i := 0; i < 30; i++ {
		cands = append(cands, Candidate{
			ID: fmt.Sprintf("nbp-%02d", i), Bucket: BucketProfile, Kind: entry.KindUnderstanding,
			L1: true, BasicIdentity: false, Score: 100 - i,
			Text: fmt.Sprintf("[Profile] Non-basic hobby detail %02d: %s", i, pad),
		})
	}
	// Budget = 12288 B (~40 lines): fits 5 contracts (~1.4 KB) + all 30 confirmed guardrails (~8.7 KB)
	// before admitting non-basic profile claims with the remaining ~2 KB.
	chosenSpill, _ := ResidentWithinWithOptions(cands, BudgetTier12K, 0, ResidentOptions{
		StandingProfile: StandingProfileApplicability,
		AsOfDay:         asOf,
	})
	var gotCG, gotCT, gotNBP int
	for _, c := range chosenSpill {
		switch {
		case strings.HasPrefix(c.ID, "cg-"):
			gotCG++
		case strings.HasPrefix(c.ID, "ct-"):
			gotCT++
		case strings.HasPrefix(c.ID, "nbp-"):
			gotNBP++
		}
	}
	if gotCT != 5 {
		t.Fatalf("contracts = %d, want all 5 class-2 contracts preserved", gotCT)
	}
	if gotCG != 30 {
		t.Fatalf("confirmed guardrails = %d, want all 30 to spill back ahead of non-basic class-1 profile (nbp=%d)", gotCG, gotNBP)
	}
}
