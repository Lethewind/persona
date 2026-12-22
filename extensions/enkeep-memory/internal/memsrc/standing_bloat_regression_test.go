package memsrc

import (
	"bytes"
	"fmt"
	"log"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func synthUnlimitedCandidateReading(id string) *settle.ClaimsReading {
	return &settle.ClaimsReading{
		ID: id,
		Groups: []settle.ClaimGroupReading{{
			Group: entry.ClaimGroup{
				K: entry.ClaimKey{
					Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}},
					Ss: entry.ClaimStated,
					D:  true,
				},
			},
			App: settle.Applicability{
				Place: settle.PlaceApplicability{Value: settle.TriUnlimited},
				Actor: settle.ActorApplicability{Value: settle.TriUnlimited},
				Time:  settle.TimeApplicability{Value: settle.TriUnlimited},
			},
		}},
	}
}

func synthSizedLine(id string, totalWithOverhead int) string {
	target := max(len(id)+2, totalWithOverhead-residentOverhead)
	return id + ": " + strings.Repeat("k", target-len(id)-2)
}

func TestStandingWireNoSendPreExcludedAndHubReincludedAndAudit(t *testing.T) {
	const asOf = "2026-12-14"
	activeSrc := &exitline.ClaimsSource{
		Mode:              exitline.ClaimsReadOn,
		CorrectionsLoaded: true,
	}

	t.Run("direct_resident_pre_excludes_no_send_dedups_id_and_respects_hub_reincluded", func(t *testing.T) {
		actorCorrs := []settle.ClaimsCorrection{{
			Event: settle.ApplicabilityCorrection{
				ID:         "corr-synth-actor",
				At:         "2026-12-10",
				Type:       settle.ApplicabilityNotHere,
				Dimension:  settle.CorrectionDimensionActor,
				Actor:      settle.ActorBackground,
				DirectUser: true,
			},
		}}
		actorEntry := synthWireEntry(
			"synth-nosend-actor",
			"Confirm kiln vent latch before unloading stoneware",
			entry.ScopeGlobal, "",
			[]entry.Evidence{{Source: entry.SrcAbout, Ref: "about/kiln-actor", Day: "2026-12-01"}},
		)
		actorEntry.Origin = entry.SelfReport
		actorReading := exitline.ReadingFromEntries(actorEntry.ID, []*entry.Entry{actorEntry}, settle.ClaimsContext{ID: actorEntry.ID, Corrections: actorCorrs})

		actorNoSend := Candidate{
			ID:                       actorEntry.ID,
			Bucket:                   BucketContract,
			L1:                       true,
			FromLedger:               true,
			Hard:                     true,
			Origin:                   "user_authored",
			UserOwned:                true,
			Score:                    100,
			Last:                     asOf,
			Text:                     HardTag + synthSizedLine(actorEntry.ID, 800-len(HardTag)),
			ApplicabilityReading:     &actorReading,
			ApplicabilityCorrections: actorCorrs,
		}
		// Duplicate-ID hot candidate must not double-count WireNoSend.
		actorNoSendHot := actorNoSend
		actorNoSendHot.Bucket = BucketHot

		reincCorrs := []settle.ClaimsCorrection{
			{
				Event: settle.ApplicabilityCorrection{
					ID:         "corr-synth-space-excl",
					At:         "2026-12-10",
					Type:       settle.ApplicabilityNotHere,
					Dimension:  settle.CorrectionDimensionPlace,
					Place:      &settle.Place{System: settle.SystemPersona, Space: "botanical"},
					DirectUser: true,
				},
			},
			{
				Event: settle.ApplicabilityCorrection{
					ID:         "corr-synth-proj-reinc",
					At:         "2026-12-11",
					Type:       settle.ApplicabilityHereToo,
					Dimension:  settle.CorrectionDimensionPlace,
					Place:      &settle.Place{System: settle.SystemPersona, Space: "botanical", Project: "orchard-alpha"},
					DirectUser: true,
				},
			},
		}
		reincEntry := synthWireEntry(
			"synth-nosend-reinc",
			"Measure potting soil moisture before misting seedlings",
			entry.ScopeGlobal, "",
			[]entry.Evidence{{Source: entry.SrcAbout, Ref: "about/botanical-01", Day: "2026-12-01"}},
		)
		reincEntry.Origin = entry.SelfReport
		reincReading := exitline.ReadingFromEntries(reincEntry.ID, []*entry.Entry{reincEntry}, settle.ClaimsContext{ID: reincEntry.ID, Corrections: reincCorrs})

		reincCand := Candidate{
			ID:                       reincEntry.ID,
			Bucket:                   BucketContract,
			L1:                       true,
			FromLedger:               true,
			Hard:                     true,
			Origin:                   "user_authored",
			UserOwned:                true,
			Score:                    95,
			Last:                     asOf,
			Text:                     HardTag + synthSizedLine(reincEntry.ID, 800-len(HardTag)),
			ApplicabilityReading:     &reincReading,
			ApplicabilityCorrections: reincCorrs,
		}
		keepCand := Candidate{
			ID:                   "synth-keep-kiln",
			Bucket:               BucketContract,
			L1:                   true,
			FromLedger:           true,
			Hard:                 true,
			Origin:               "user_authored",
			UserOwned:            true,
			Score:                50,
			Last:                 asOf,
			Text:                 HardTag + "Check kiln vent damper before starting glaze cycle",
			ApplicabilityReading: synthUnlimitedCandidateReading("synth-keep-kiln"),
		}
		cands := []Candidate{actorNoSendHot, actorNoSend, reincCand, keepCand}

		var logBuf bytes.Buffer
		prevOut := log.Writer()
		log.SetOutput(&logBuf)
		t.Cleanup(func() { log.SetOutput(prevOut) })

		var statsOff StandingYieldStats
		chosenOff, traceOff := ResidentWithinWithOptions(cands, 1600, 0, ResidentOptions{
			StandingProfile:         StandingProfileApplicability,
			AsOfDay:                 asOf,
			UnifiedLine:             true,
			ClaimsSource:            activeSrc,
			WireApplicabilityActive: true,
			WireFoldOptions:         &WireFoldOptions{Now: asOf, HubReincluded: false, Source: activeSrc, UnifiedLine: true},
			YieldStats:              &statsOff,
		})
		if len(chosenOff) != 1 || chosenOff[0].ID != keepCand.ID {
			t.Fatalf("HubReincluded=false chosen=%+v, want only %s", chosenOff, keepCand.ID)
		}
		if statsOff.WireNoSend != 2 {
			t.Fatalf("HubReincluded=false WireNoSend=%d, want 2 (deduplicated by ID)", statsOff.WireNoSend)
		}
		if wantUsed := len(keepCand.Text) + residentOverhead; statsOff.UsedBytes != wantUsed {
			t.Fatalf("HubReincluded=false UsedBytes=%d, want %d (NoSend must consume zero budget)", statsOff.UsedBytes, wantUsed)
		}
		if strings.Contains(logBuf.String(), "hard_absent_alert") {
			t.Fatalf("pre-excluded wire NoSend rules must not emit hard_absent_alert: %s", logBuf.String())
		}
		traceByID := map[string]entry.ExitTraceItem{}
		for _, tr := range traceOff {
			traceByID[tr.ID] = tr
		}
		for _, id := range []string{actorNoSend.ID, reincCand.ID} {
			tr := traceByID[id]
			if tr.Disposition != entry.ExitDispExcluded || tr.ExcludeReason != entry.ExitReasonApplicabilityNoSend {
				t.Fatalf("trace[%s] = (%q, %q), want (%q, %q)", id, tr.Disposition, tr.ExcludeReason, entry.ExitDispExcluded, entry.ExitReasonApplicabilityNoSend)
			}
		}

		// With HubReincluded=true, reincCand is expressible and must NOT be pre-excluded.
		var statsOn StandingYieldStats
		chosenOn, _ := ResidentWithinWithOptions(cands, 1600, 0, ResidentOptions{
			StandingProfile:         StandingProfileApplicability,
			AsOfDay:                 asOf,
			UnifiedLine:             true,
			ClaimsSource:            activeSrc,
			WireApplicabilityActive: true,
			WireFoldOptions:         &WireFoldOptions{Now: asOf, HubReincluded: true, Source: activeSrc, UnifiedLine: true},
			YieldStats:              &statsOn,
		})
		gotIDs := make([]string, 0, len(chosenOn))
		for _, c := range chosenOn {
			gotIDs = append(gotIDs, c.ID)
		}
		if statsOn.WireNoSend != 1 {
			t.Fatalf("HubReincluded=true WireNoSend=%d, want 1", statsOn.WireNoSend)
		}
		if !slices.Contains(gotIDs, reincCand.ID) || !slices.Contains(gotIDs, keepCand.ID) || slices.Contains(gotIDs, actorNoSend.ID) {
			t.Fatalf("HubReincluded=true chosen IDs = %v, want [%s, %s] without %s", gotIDs, reincCand.ID, keepCand.ID, actorNoSend.ID)
		}

		// Without an active ClaimsSource with CorrectionsLoaded=true, pre-exclusion stays inert (matches export).
		for _, tc := range []struct {
			name string
			src  *exitline.ClaimsSource
			wo   *WireFoldOptions
		}{
			{name: "nil_src_and_nil_wo", src: nil, wo: nil},
			{name: "nil_src_with_wo", src: nil, wo: &WireFoldOptions{Now: asOf, UnifiedLine: true}},
			{name: "corrections_not_loaded", src: &exitline.ClaimsSource{Mode: exitline.ClaimsReadOn, CorrectionsLoaded: false}, wo: &WireFoldOptions{Now: asOf, UnifiedLine: true}},
		} {
			var stInert StandingYieldStats
			chosenInert, _ := ResidentWithinWithOptions([]Candidate{actorNoSend, keepCand}, 1600, 0, ResidentOptions{
				StandingProfile:         StandingProfileApplicability,
				AsOfDay:                 asOf,
				UnifiedLine:             true,
				ClaimsSource:            tc.src,
				WireApplicabilityActive: true,
				WireFoldOptions:         tc.wo,
				YieldStats:              &stInert,
			})
			if stInert.WireNoSend != 0 || len(chosenInert) != 2 {
				t.Fatalf("%s: expected pre-exclusion inert, got WireNoSend=%d chosen=%d", tc.name, stInert.WireNoSend, len(chosenInert))
			}
		}
	})

	t.Run("end_to_end_hub_page_and_standing_entries_parity_with_wire_audit", func(t *testing.T) {
		ClearPagePoolCache()
		mainCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}
		globalKey := entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true}

		noSendEntry := synthAppRuleEntry(t, "synth-e2e-nosend",
			"Inspect orchard drip manifolds before frost: "+strings.Repeat("valve-check ", 56),
			"", "", "2026-12-13", globalKey, mainCoord)
		noSendEntry.Pinned = true
		noSendEntry.Count = 5

		keepEntry := synthAppRuleEntry(t, "synth-e2e-keep",
			"Label cedar seed trays with harvest month before storing",
			"", "", "2026-12-10", globalKey, mainCoord)
		keepEntry.Pinned = true
		keepEntry.Count = 3

		st := &store.State{
			Entries:    map[string]*entry.Entry{noSendEntry.ID: noSendEntry, keepEntry.ID: keepEntry},
			ActiveDays: []string{"2026-12-10", "2026-12-13", asOf},
			Exits: &entry.Exits{
				Projects: []entry.KBProject{{ID: "proj-orchard", Name: "Orchard"}},
			},
		}
		corrLog := []settle.ApplicabilityLogEvent{
			settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
				At:        "2026-12-13T10:00:00Z",
				Type:      settle.ApplicabilityNotHere,
				Group:     noSendEntry.ID,
				Dimension: settle.CorrectionDimensionPlace,
				Place:     &settle.Place{System: settle.SystemPersona, Project: "proj-unknown-shed"},
				By:        settle.ApplicabilityByUser,
				Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-u", Day: "2026-12-13", N: 1},
			}),
		}
		known := []string{"proj-orchard", "proj-unknown-shed"}
		src := synthAppClaimsSource(st, known, corrLog, nil)
		placeIdx := BuildWirePlaceIndex(st.Exits.Projects, nil, nil, nil)

		var audit WireApplicabilityAudit
		params := Params{
			Contribution:      "enkeep",
			Limit:             50,
			ResidentBytes:     MinResidentBytes,
			AsOfDay:           asOf,
			StandingProfile:   StandingProfileApplicability,
			UnifiedLine:       true,
			ClaimsSource:      src,
			WireApplicability: true,
			WireSource:        src,
			WirePlaceIndex:    placeIdx,
			WireAudit:         &audit,
			WireBase: WireReadingBase{
				KnownProjects:  known,
				MainSpaceNames: []string{"main"},
			},
		}
		pageRes, _, err := HubPageWith(st, nil, nil, params)
		if err != nil {
			t.Fatalf("HubPageWith error: %v", err)
		}
		var pageStandingIDs []string
		for _, e := range pageRes.Entries {
			if e.ID == noSendEntry.ID {
				t.Fatalf("unaligned NoSend entry %s surfaced in HubPageWith", noSendEntry.ID)
			}
			if e.Standing {
				pageStandingIDs = append(pageStandingIDs, e.ID)
			}
		}
		if !slices.Equal(pageStandingIDs, []string{keepEntry.ID}) {
			t.Fatalf("HubPageWith standing IDs = %v, want [%s]", pageStandingIDs, keepEntry.ID)
		}
		if audit.NoSend != 1 || !slices.Contains(audit.NoSendIDs, noSendEntry.ID) {
			t.Fatalf("HubPageWith WireAudit must count pre-excluded NoSend entry: %+v", audit)
		}

		// StandingEntriesWith must also record pre-excluded NoSend entries in its non-nil WireAudit.
		var standAudit WireApplicabilityAudit
		paramsStand := params
		paramsStand.WireAudit = &standAudit
		standEntries, err := StandingEntriesWith(st, nil, nil, paramsStand)
		if err != nil {
			t.Fatalf("StandingEntriesWith error: %v", err)
		}
		standIDs := make([]string, 0, len(standEntries))
		for _, e := range standEntries {
			standIDs = append(standIDs, e.ID)
		}
		if !slices.Equal(standIDs, pageStandingIDs) {
			t.Fatalf("StandingEntriesWith IDs = %v, want parity with HubPageWith %v", standIDs, pageStandingIDs)
		}
		if standAudit.NoSend != 1 || !slices.Contains(standAudit.NoSendIDs, noSendEntry.ID) || len(standAudit.NoSendReasons) == 0 {
			t.Fatalf("StandingEntriesWith WireAudit missing pre-excluded NoSend: %+v", standAudit)
		}

		// When every candidate is pre-excluded (empty standingItems), StandingEntriesWith still populates WireAudit.
		ClearPagePoolCache()
		stOnly := &store.State{
			Entries:    map[string]*entry.Entry{noSendEntry.ID: noSendEntry},
			ActiveDays: []string{"2026-12-13", asOf},
			Exits:      st.Exits,
		}
		srcOnly := synthAppClaimsSource(stOnly, known, corrLog, nil)
		var emptyStandAudit WireApplicabilityAudit
		paramsOnly := paramsStand
		paramsOnly.ClaimsSource = srcOnly
		paramsOnly.WireSource = srcOnly
		paramsOnly.WireAudit = &emptyStandAudit
		gotOnly, err := StandingEntriesWith(stOnly, nil, nil, paramsOnly)
		if err != nil {
			t.Fatalf("StandingEntriesWith(all NoSend) error: %v", err)
		}
		if len(gotOnly) != 0 || emptyStandAudit.NoSend != 1 || !slices.Contains(emptyStandAudit.NoSendIDs, noSendEntry.ID) {
			t.Fatalf("all-NoSend StandingEntriesWith = (len=%d audit=%+v), want len=0 NoSend=1", len(gotOnly), emptyStandAudit)
		}
	})

	t.Run("dead_backing_only_matches_export_no_backing_no_send_false", func(t *testing.T) {
		ClearPagePoolCache()
		mainCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}
		globalKey := entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true}

		child := synthAppRuleEntry(t, "synth-child-live",
			"Check cedar bench latch before closing greenhouse",
			"", "", "2026-12-12", globalKey, mainCoord)
		deadContainer := synthAppRuleEntry(t, "synth-dead-parent",
			"Check cedar bench latch before closing greenhouse",
			"", "", "2026-12-11", globalKey, mainCoord)
		deadContainer.Status = entry.Retired
		deadContainer.Members = []string{child.ID}

		st := &store.State{
			Entries:    map[string]*entry.Entry{child.ID: child, deadContainer.ID: deadContainer},
			ActiveDays: []string{"2026-12-11", "2026-12-12", asOf},
		}
		corrLog := []settle.ApplicabilityLogEvent{
			settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
				At:        "2026-12-12T10:00:00Z",
				Type:      settle.ApplicabilityNotHere,
				Group:     child.ID,
				Dimension: settle.CorrectionDimensionActor,
				Actor:     settle.ActorBackground,
				By:        settle.ApplicabilityByUser,
				Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-dead", Day: "2026-12-12", N: 1},
			}),
		}
		extras := []Extra{{
			LedgerItems: []entry.ResidentLedgerItem{{
				ID:             "synth-ledger-dead-bk",
				Kind:           entry.LedgerKindRule,
				Scope:          "global",
				Polarity:       "check",
				Text:           "Verify cedar bench latch before closing greenhouse",
				CompactText:    "Verify cedar bench latch before closing greenhouse",
				Status:         entry.LedgerStatusHard,
				Origin:         "user_authored",
				ConfirmedBy:    "user",
				HardReason:     "user_confirmed",
				EvidenceCount:  1,
				CoveredIDs:     []string{deadContainer.ID},
				LastEvidenceAt: "2026-12-12",
				UserEdited:     true,
			}},
		}}
		src := synthAppClaimsSource(st, nil, corrLog, nil)
		placeIdx := BuildWirePlaceIndex(nil, nil, nil, nil)
		var ys StandingYieldStats
		cands, _ := CompileResidentWithOptions(st, extras, ApplicabilityMaxResidentBytes, CompileOptions{
			StandingProfile:         StandingProfileApplicability,
			AsOfDay:                 asOf,
			UnifiedLine:             true,
			ClaimsSource:            src,
			WireApplicabilityActive: true,
			WireFoldOptions:         &WireFoldOptions{Now: asOf, Source: src, UnifiedLine: true, PlaceIndex: placeIdx},
			YieldStats:              &ys,
		})
		foundLedger := false
		for _, c := range cands {
			if c.ID == "synth-ledger-dead-bk" {
				foundLedger = true
			}
		}
		if !foundLedger {
			t.Fatalf("ledger rule whose raw CoveredIDs are all retired must not be pre-excluded (export returns NoBacking): cands=%+v", cands)
		}
	})
}

func TestStandingByteCapVsRecallRuneCapEndToEnd(t *testing.T) {
	cjk2000 := strings.Repeat("确", 2000)

	// Recall options enforce protocol 4,096 runes only (MaxUTF8Bytes=0).
	recallOpts := recallUnifiedLineOptions("2026-12-14", nil)
	if recallOpts.MaxBytes != MaxText || recallOpts.MaxUTF8Bytes != 0 {
		t.Fatalf("recallUnifiedLineOptions = %+v, want MaxBytes=%d MaxUTF8Bytes=0", recallOpts, MaxText)
	}
	resRecall := exitline.FormatLine(exitline.Item{ID: "synth-rec", Body: cjk2000}, recallOpts)
	if resRecall.Dropped || resRecall.Text != cjk2000 {
		t.Fatalf("recall formatter dropped 2,000-rune CJK line: dropped=%v len=%d", resRecall.Dropped, len(resRecall.Text))
	}

	// Standing merge enforces both MaxText runes and MaxText UTF-8 bytes without dropping non-protected or non-confirmed protected lines.
	cands := []Candidate{
		{ID: "synth-st-reg", Bucket: BucketPrinciple, Text: cjk2000, Score: 10, Last: "2026-12-14"},
		{ID: "synth-st-guard", Bucket: BucketGuardrail, GuardrailExempt: true, Text: GuardrailTag + "Keep kiln log", Score: 20, Last: "2026-12-14"},
	}
	itemsByKey := map[string]exitline.Item{
		itemLaneKey("synth-st-reg", BucketPrinciple): {
			ID:   "synth-st-reg",
			Lane: BucketPrinciple,
			Body: cjk2000,
		},
		itemLaneKey("synth-st-guard", BucketGuardrail): {
			ID:                   "synth-st-guard",
			Lane:                 BucketGuardrail,
			Identity:             exitline.Identity{Tier: exitline.IdentityGuardrail, Status: exitline.StatusActive},
			Prefix:               GuardrailTag + " ",
			Body:                 "Keep kiln log",
			Exception:            cjk2000,
			IsSynthesizedCarrier: true,
			ProtectedCore:        true,
		},
	}
	out := mergeUnifiedCandidates(cands, itemsByKey, CompileOptions{UnifiedLine: true}, "2026-12-14", func(entry.ExitTraceItem) {})
	if len(out) != 2 {
		t.Fatalf("standing merge dropped byte-only overflow candidates: got %d, want 2", len(out))
	}
	for _, c := range out {
		if len(c.Text) > MaxText || !utf8.ValidString(c.Text) {
			t.Fatalf("standing candidate %s exceeded %d UTF-8 bytes or split rune: len=%d valid=%v", c.ID, MaxText, len(c.Text), utf8.ValidString(c.Text))
		}
	}
}

func TestApplicabilityTailPackingSkipsOversizedAndCapsConsecutiveSkips(t *testing.T) {
	const asOf = "2026-12-14"
	makePrinciple := func(id string, score int, size int) Candidate {
		return Candidate{
			ID:                   id,
			Bucket:               BucketPrinciple,
			Score:                score,
			Last:                 asOf,
			Text:                 synthSizedLine(id, size),
			ApplicabilityReading: synthUnlimitedCandidateReading(id),
		}
	}

	t.Run("skips_oversized_and_preserves_relative_order", func(t *testing.T) {
		cands := []Candidate{
			makePrinciple("synth-big-1", 90, 600),
			makePrinciple("synth-oversized", 80, 500),
			makePrinciple("synth-small-a", 70, 150),
			makePrinciple("synth-small-b", 60, 150),
			makePrinciple("synth-small-c", 50, 150),
		}
		var stats StandingYieldStats
		chosen, _ := ResidentWithinWithOptions(cands, 1000, 0, ResidentOptions{
			StandingProfile: StandingProfileApplicability,
			AsOfDay:         asOf,
			YieldStats:      &stats,
		})
		gotIDs := make([]string, 0, len(chosen))
		for _, c := range chosen {
			gotIDs = append(gotIDs, c.ID)
		}
		wantIDs := []string{"synth-big-1", "synth-small-a", "synth-small-b"}
		if !slices.Equal(gotIDs, wantIDs) {
			t.Fatalf("chosen IDs = %v, want %v", gotIDs, wantIDs)
		}
		if stats.UsedBytes != 900 || stats.Total() != 2 {
			t.Fatalf("unexpected stats: used=%d yielded=%d", stats.UsedBytes, stats.Total())
		}
	})

	t.Run("caps_consecutive_skips_at_limit", func(t *testing.T) {
		cands := []Candidate{makePrinciple("synth-head", 500, 900)}
		for i := 0; i < applicabilityMaxTailSkips+2; i++ {
			id := fmt.Sprintf("synth-skip-%02d", i)
			cands = append(cands, makePrinciple(id, 400-i, 200))
		}
		cands = append(cands, makePrinciple("synth-tail-after-cap", 10, 50))

		var stats StandingYieldStats
		chosen, _ := ResidentWithinWithOptions(cands, 1000, 0, ResidentOptions{
			StandingProfile: StandingProfileApplicability,
			AsOfDay:         asOf,
			YieldStats:      &stats,
		})
		for _, c := range chosen {
			if c.ID == "synth-tail-after-cap" {
				t.Fatalf("tail candidate past applicabilityMaxTailSkips=%d should not be packed", applicabilityMaxTailSkips)
			}
		}
		if len(chosen) != 1 || chosen[0].ID != "synth-head" {
			t.Fatalf("unexpected chosen set: %+v", chosen)
		}
		if stats.Total() != applicabilityMaxTailSkips+3 {
			t.Fatalf("yielded = %d, want %d", stats.Total(), applicabilityMaxTailSkips+3)
		}
	})

	t.Run("does_not_cross_into_lower_importance_class", func(t *testing.T) {
		cands := []Candidate{
			{
				ID:                   "synth-cls3-fit",
				Bucket:               BucketContract,
				UserOwned:            true,
				Score:                100,
				Last:                 asOf,
				Text:                 synthSizedLine("synth-cls3-fit", 700),
				ApplicabilityReading: synthUnlimitedCandidateReading("synth-cls3-fit"),
			},
			{
				ID:                   "synth-cls3-overflow",
				Bucket:               BucketContract,
				UserOwned:            true,
				Score:                90,
				Last:                 asOf,
				Text:                 synthSizedLine("synth-cls3-overflow", 400),
				ApplicabilityReading: synthUnlimitedCandidateReading("synth-cls3-overflow"),
			},
			makePrinciple("synth-cls1-small", 50, 100),
		}
		chosen, _ := ResidentWithinWithOptions(cands, 1000, 0, ResidentOptions{
			StandingProfile: StandingProfileApplicability,
			AsOfDay:         asOf,
		})
		if len(chosen) != 1 || chosen[0].ID != "synth-cls3-fit" {
			t.Fatalf("lower importance class must not steal leftover budget after higher class overflows: chosen=%+v", chosen)
		}
	})
}
