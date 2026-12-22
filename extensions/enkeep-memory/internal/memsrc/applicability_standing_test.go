package memsrc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func synthAppRuleEntry(t *testing.T, id, choice, sit, exc, lastDay string, key entry.ClaimKey, coord entry.ClaimCoord) *entry.Entry {
	t.Helper()
	e := &entry.Entry{
		ID:        id,
		Facet:     entry.Interaction,
		Kind:      entry.KindRule,
		Status:    entry.Stable,
		Origin:    entry.SelfReport,
		Text:      choice,
		Choice:    choice,
		Situation: sit,
		Exception: exc,
		Count:     3,
		First:     "2026-08-01",
		Last:      lastDay,
		Scopes:    []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source:       coord.S,
			Ref:          "chats/" + id,
			Day:          lastDay,
			Space:        coord.Sp,
			Workspace:    coord.Ws,
			SessionClass: entry.SessionClass(coord.Cls),
			Role:         coord.Ro,
			Who:          entry.WhoSelf,
			Quote:        choice,
		}},
	}
	e.Claims = buildMemsrcClaims(t, e, struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{
		key:  key,
		unit: "chats/" + id,
		day:  lastDay,
		rows: []entry.ClaimCoord{coord},
	})
	return e
}

func synthAppClaimsSource(st *store.State, knownProjects []string, corrs []settle.ApplicabilityLogEvent, pairs []exitline.SideBySidePair) *exitline.ClaimsSource {
	return &exitline.ClaimsSource{
		Mode:              exitline.ClaimsReadOn,
		Lookup:            store.EntryLookup(st),
		Corrections:       corrs,
		CorrectionIndex:   settle.NewApplicabilityCorrectionIndex(corrs),
		CorrectionsLoaded: true,
		GroupOf:           settle.DefaultCorrectionGroupID,
		KnownProjects:     knownProjects,
		MainSpaceNames:    []string{"main"},
		Pairs:             pairs,
	}
}

func TestApplicabilityStandingSelectionAndIronLaws(t *testing.T) {
	ClearPagePoolCache()
	asOf := "2026-12-09"
	mainCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}
	legacyCoord := entry.ClaimCoord{S: "legacy-archive", RK: "notes", Ws: "old-shed", Ro: "user"}

	// 1. Active unlimited workflow_policy entry older than 90 days (legacy 60-day quiet decay must NOT drop it).
	oldWorkflow := synthAppRuleEntry(t, "synth-old-wf",
		"Label ceramic glaze batches with kiln firing numbers before stacking shelves",
		"when glazing studio test tiles", "", "2026-08-15",
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		mainCoord,
	)
	oldWorkflow.MemoryClassV06 = entry.ClassWorkflowPolicy

	// 2. Expired entry (valid until 2026-12-01 < 2026-12-09) -> omitted.
	expiredRule := synthAppRuleEntry(t, "synth-expired",
		"Cover citrus saplings with frost cloth during November cold snap",
		"", "", "2026-11-20",
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-01"}},
		mainCoord,
	)

	// 3. Foreign-system-only entry (limited solely to legacy-archive) -> omitted from Persona standing.
	foreignOnly := synthAppRuleEntry(t, "synth-foreign",
		"Export weekly greenhouse temperature charts to legacy-archive CSV dropbox",
		"", "", "2026-12-01",
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "old-shed"}}, Ss: entry.ClaimStated, D: true},
		legacyCoord,
	)
	foreignOnly.Scopes = []entry.Scope{{Kind: entry.ScopeProject, Name: "old-shed"}}

	// 4. Core-profile entry backing a ledger rule -> eligible under applicability, excluded under legacy.
	coreBacking := &entry.Entry{
		ID: "synth-core-bk", Facet: entry.Persona, Type: "role", Status: entry.Stable, Origin: entry.SelfReport,
		Text: "Runs a small botanical dye studio on Saturdays", Count: 2, First: "2026-11-01", Last: "2026-12-05",
		Evidence: []entry.Evidence{{Source: entry.SrcAbout, Ref: "about/dye-studio", Day: "2026-11-01", Role: "user", Who: entry.WhoSelf, Quote: "Runs a small botanical dye studio on Saturdays"}},
	}

	// 5. Safety iron-law entries that MUST stay out of standing.
	sensitiveEntry := &entry.Entry{
		ID: "synth-sens", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
		Text: "Keep private clinic ledger notes strictly inside health space", Choice: "Keep private clinic ledger notes strictly inside health space",
		Categories: []entry.Category{{Name: entry.CatHealth}}, Count: 3, First: "2026-11-01", Last: "2026-12-05",
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/synth-sens", Day: "2026-12-05", Role: "user", Who: entry.WhoSelf, Quote: "Keep private clinic ledger notes strictly inside health space"}},
	}
	adhocShell := &entry.Entry{
		ID: "synth-adhoc", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
		Text: "One-off fix for synthetic demo build #0000 after expired test cert", Choice: "One-off fix for synthetic demo build #0000 after expired test cert",
		Count: 2, First: "2026-12-01", Last: "2026-12-05",
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/synth-adhoc", Day: "2026-12-05", Role: "user", Who: entry.WhoSelf, Quote: "One-off fix for synthetic demo build #0000 after expired test cert"}},
	}
	unconfirmedRelax := &entry.Entry{
		ID: "synth-relax", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.Behavior,
		Text: "Can freely delete draft pottery catalog pages without asking", Choice: "Can freely delete draft pottery catalog pages without asking",
		Count: 3, First: "2026-11-01", Last: "2026-12-05",
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/synth-relax", Day: "2026-12-05"}},
	}

	st := &store.State{Entries: map[string]*entry.Entry{
		oldWorkflow.ID:      oldWorkflow,
		expiredRule.ID:      expiredRule,
		foreignOnly.ID:      foreignOnly,
		coreBacking.ID:      coreBacking,
		sensitiveEntry.ID:   sensitiveEntry,
		adhocShell.ID:       adhocShell,
		unconfirmedRelax.ID: unconfirmedRelax,
	}}

	// Ledger rule whose MemoryClassV06 was pre-marked ephemeral by legacy exporter, backed solely by coreBacking.
	coreLedger := entry.ResidentLedgerItem{
		ID:             "lr-synth-core",
		Kind:           entry.LedgerKindRule,
		Scope:          "global",
		Polarity:       "communicate",
		Text:           "Mention natural mordant ratios before suggesting dye bath temperatures",
		Status:         entry.LedgerStatusActive,
		Origin:         "user_authored",
		UserEdited:     true,
		EvidenceCount:  2,
		CoveredIDs:     []string{coreBacking.ID},
		LastEvidenceAt: "2026-12-05",
		MemoryClassV06: string(entry.ClassEphemeral),
	}
	hypSeedLedger := entry.ResidentLedgerItem{
		ID:             "lr-synth-hyp",
		Kind:           entry.LedgerKindRule,
		Scope:          "global",
		Text:           "Hypothesis seed that must stay ui_only",
		Status:         entry.LedgerStatusActive,
		Origin:         "seed_hypothesis",
		EvidenceCount:  1,
		LastEvidenceAt: "2026-12-05",
	}
	extras := []Extra{{
		LedgerItems: []entry.ResidentLedgerItem{coreLedger, hypSeedLedger},
	}}

	src := synthAppClaimsSource(st, nil, nil, nil)
	cands, _ := CompileResidentWithOptions(st, extras, ApplicabilityMaxResidentBytes, CompileOptions{
		AsOfDay:                 asOf,
		StandingProfile:         StandingProfileApplicability,
		UnifiedLine:             true,
		WireApplicabilityActive: true,
		ClaimsSource:            src,
		UnifiedLineContext:      settle.ClaimsContext{MainSpaceNames: []string{"main"}},
	})

	got := map[string]string{}
	for _, c := range cands {
		got[c.ID] = c.Text
	}
	if _, ok := got[oldWorkflow.ID]; !ok {
		t.Fatalf("old workflow_policy entry %s must remain standing under applicability (no 60d quiet decay); got IDs=%v", oldWorkflow.ID, mapKeys(got))
	}
	if _, ok := got[coreLedger.ID]; !ok {
		t.Fatalf("core_profile-backed ledger rule %s must enter standing under applicability; got IDs=%v", coreLedger.ID, mapKeys(got))
	}
	for _, forbidden := range []string{expiredRule.ID, foreignOnly.ID, sensitiveEntry.ID, adhocShell.ID, unconfirmedRelax.ID, hypSeedLedger.ID} {
		if _, ok := got[forbidden]; ok {
			t.Fatalf("forbidden/excluded entry %s unexpectedly entered standing: %q", forbidden, got[forbidden])
		}
	}

	// Verify legacy still excludes the ephemeral-tagged coreLedger (with non-empty floor).
	legacyCands, _ := CompileResidentWithOptions(st, extras, MaxResidentBytes, CompileOptions{
		AsOfDay:         asOf,
		StandingProfile: StandingProfileLegacy,
	})
	if len(legacyCands) == 0 {
		t.Fatal("legacy standing candidates must be non-empty before checking coreLedger exclusion")
	}
	for _, c := range legacyCands {
		if c.ID == coreLedger.ID {
			t.Fatalf("legacy profile must keep excluding ephemeral-classified %s", coreLedger.ID)
		}
	}
}

func TestApplicabilityStandingNeverTruncatesConditionsAndSideBySide(t *testing.T) {
	ClearPagePoolCache()
	asOf := "2026-12-09"
	mainCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}
	legacyCoord := entry.ClaimCoord{S: "legacy-archive", RK: "notes", Ws: "old-loft", Ro: "user"}

	longBody := "Keep a complete inventory sheet of every experimental botanical pigment jar along with batch date and drying humidity reading"
	longSit := "whenever preparing seasonal watercolor swatches for outdoor botanical field kits across coastal and highland trips"
	longExc := "except single-day indoor test cards under five samples where a quick margin date suffices"

	longRule := synthAppRuleEntry(t, "synth-long-cond", longBody, longSit, longExc, "2026-12-05",
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		mainCoord,
	)
	partnerRule := synthAppRuleEntry(t, "synth-partner",
		"Use minimal three-word tags when sketching quick garden layouts",
		"", "", "2026-12-05",
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		mainCoord,
	)
	unstatedLegacy := synthAppRuleEntry(t, "synth-unstated-ext",
		"Store dried lavender bundles in cedar drawers away from south windows",
		"", "", "2026-12-05",
		entry.ClaimKey{Ss: entry.ClaimStated, D: true},
		legacyCoord,
	)
	unstatedLegacy.Scopes = nil
	userExclRule := synthAppRuleEntry(t, "synth-user-excl",
		"Measure soil acidity before planting highland blueberry cuttings",
		"", "", "2026-12-05",
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		mainCoord,
	)

	st := &store.State{Entries: map[string]*entry.Entry{
		longRule.ID:       longRule,
		partnerRule.ID:    partnerRule,
		unstatedLegacy.ID: unstatedLegacy,
		userExclRule.ID:   userExclRule,
	}}

	corrs := []settle.ApplicabilityLogEvent{
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-06T10:00:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     userExclRule.ID,
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/excl-1", Day: "2026-12-06", N: 1},
		}),
	}
	pairs := []exitline.SideBySidePair{{
		A:    longRule.ID,
		B:    partnerRule.ID,
		Note: "boundary unstated between full catalog and quick sketches",
	}}
	src := synthAppClaimsSource(st, []string{"project-orchard"}, corrs, pairs)

	// Wire active (Session == nil): full conditions + side-by-side note kept without truncation;
	// unstated tail suppressed on wire because Hub renders it once; user-excluded entry stays because Hub enforces wire triple.
	wireCands, _ := CompileResidentWithOptions(st, nil, ApplicabilityMaxResidentBytes, CompileOptions{
		AsOfDay:                 asOf,
		StandingProfile:         StandingProfileApplicability,
		UnifiedLine:             true,
		WireApplicabilityActive: true,
		ClaimsSource:            src,
		UnifiedLineContext:      settle.ClaimsContext{KnownProjects: []string{"project-orchard"}, MainSpaceNames: []string{"main"}},
		UnifiedLineOptions:      &exitline.Options{Now: asOf, Lang: "en"},
	})
	wireByID := map[string]string{}
	for _, c := range wireCands {
		wireByID[c.ID] = c.Text
	}
	gotLong := wireByID[longRule.ID]
	if gotLong == "" {
		t.Fatalf("long rule %s missing from standing", longRule.ID)
	}
	if strings.Contains(gotLong, "…") {
		t.Fatalf("applicability profile must never truncate line/conditions: %q", gotLong)
	}
	for _, want := range []string{longBody, longSit, longExc, "boundary unstated between full catalog and quick sketches"} {
		if !strings.Contains(gotLong, want) {
			t.Fatalf("long rule missing %q in %q", want, gotLong)
		}
	}
	if gotUnstated := wireByID[unstatedLegacy.ID]; gotUnstated == "" {
		t.Fatalf("unstated external entry %s missing", unstatedLegacy.ID)
	} else if strings.Contains(gotUnstated, "legacy-archive") || strings.Contains(gotUnstated, "old-loft") {
		t.Fatalf("wire_applicability=true should suppress duplicate unstated tail on wire: %q", gotUnstated)
	}
	if _, ok := wireByID[userExclRule.ID]; !ok {
		t.Fatalf("with wire_applicability=true, %s should remain standing", userExclRule.ID)
	}

	// Wire unavailable (Session == nil): unstated tail renders in text, AND user-partial-excluded rule is omitted.
	noWireCands, _ := CompileResidentWithOptions(st, nil, ApplicabilityMaxResidentBytes, CompileOptions{
		AsOfDay:                 asOf,
		StandingProfile:         StandingProfileApplicability,
		UnifiedLine:             true,
		WireApplicabilityActive: false,
		ClaimsSource:            src,
		UnifiedLineContext:      settle.ClaimsContext{KnownProjects: []string{"project-orchard"}, MainSpaceNames: []string{"main"}},
		UnifiedLineOptions:      &exitline.Options{Now: asOf, Lang: "en"},
	})
	noWireByID := map[string]string{}
	for _, c := range noWireCands {
		noWireByID[c.ID] = c.Text
	}
	if _, ok := noWireByID[userExclRule.ID]; ok {
		t.Fatalf("with claims_read=on and wire unavailable, user partial-exclusion entry %s must be omitted", userExclRule.ID)
	}
	if gotUnstated := noWireByID[unstatedLegacy.ID]; !strings.Contains(gotUnstated, "legacy-archive") {
		t.Fatalf("without wire suppression, unstated external entry must carry citation tail: %q", gotUnstated)
	}
}

func TestApplicabilityStanding32KCeilingAndThreeTierYieldingToRecall(t *testing.T) {
	ClearPagePoolCache()
	asOf := "2026-12-09"
	mainCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}
	shedCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Ws: "project-shed", Cls: string(entry.SessionCodingAgent), Ro: "user"}
	orchardCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Ws: "project-orchard", Cls: string(entry.SessionCodingAgent), Ro: "user"}
	extCoord := entry.ClaimCoord{S: "legacy-archive", RK: "notes", Ws: "old-barn", Ro: "user"}

	st := &store.State{Entries: map[string]*entry.Entry{}}
	// Build a synthetic pool exceeding 32768 bytes across all 3 evidence tiers:
	//   - 42 evidence_here entries (~485 B each = ~20.4 KB)
	//   - 15 no_evidence_here same-system entries (~485 B each = ~7.3 KB; cumulative ~27.7 KB < 32K)
	//   - 15 no_evidence_here external-system entries (~485 B each = ~7.3 KB; cumulative ~35.0 KB > 32K)
	//   - 20 primarily_elsewhere project-orchard entries (~485 B each = ~9.7 KB; total ~44.7 KB > 32K)
	pad := strings.Repeat("synthetic-botanical-verification-clause ", 11)
	var tier3IDs, tier2SameIDs, tier2ExtIDs, tier1IDs []string

	for i := 0; i < 42; i++ {
		id := fmt.Sprintf("synth-t3-%02d", i)
		text := fmt.Sprintf("Evidence-here terrace rule %02d: %s", i, pad)
		st.Entries[id] = synthAppRuleEntry(t, id, text, "", "", "2026-12-05",
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
			mainCoord,
		)
		tier3IDs = append(tier3IDs, id)
	}
	for i := 0; i < 15; i++ {
		id := fmt.Sprintf("synth-t2s-%02d", i)
		text := fmt.Sprintf("Unstated same-system rule %02d: %s", i, pad)
		e := synthAppRuleEntry(t, id, text, "", "", "2026-12-05",
			entry.ClaimKey{Ss: entry.ClaimStated, D: true},
			shedCoord,
		)
		e.Scopes = nil
		st.Entries[id] = e
		tier2SameIDs = append(tier2SameIDs, id)
	}
	for i := 0; i < 15; i++ {
		id := fmt.Sprintf("synth-t2e-%02d", i)
		text := fmt.Sprintf("Unstated external-system rule %02d: %s", i, pad)
		e := synthAppRuleEntry(t, id, text, "", "", "2026-12-05",
			entry.ClaimKey{Ss: entry.ClaimStated, D: true},
			extCoord,
		)
		e.Scopes = nil
		st.Entries[id] = e
		tier2ExtIDs = append(tier2ExtIDs, id)
	}
	for i := 0; i < 20; i++ {
		id := fmt.Sprintf("synth-t1-%02d", i)
		text := fmt.Sprintf("Orchard-only standing rule %02d: %s", i, pad)
		e := synthAppRuleEntry(t, id, text, "", "", "2026-12-05",
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-orchard"}}, Ss: entry.ClaimStated, D: true},
			orchardCoord,
		)
		// Clear legacy Scopes to prove recall subject enrichment also reads Claims LimitedTo.
		e.Scopes = nil
		st.Entries[id] = e
		tier1IDs = append(tier1IDs, id)
	}

	knownProjects := []string{"project-orchard", "project-shed"}
	src := synthAppClaimsSource(st, knownProjects, nil, nil)

	// Also add a project-scoped ledger rule (Tier 1 primarily_elsewhere) to verify yielded ledger
	// rules also remain in entity-triggered recall with project subjects intact.
	orchardLedger := entry.ResidentLedgerItem{
		ID:             "lr-synth-orchard-1",
		Kind:           entry.LedgerKindRule,
		Scope:          "project:project-orchard",
		Polarity:       "check",
		Text:           "Orchard ledger guardrail: check graft tape tension on pear saplings: " + pad,
		Status:         entry.LedgerStatusActive,
		Origin:         "user_authored",
		UserEdited:     true,
		EvidenceCount:  2,
		LastEvidenceAt: "2026-12-05",
	}
	extras := []Extra{{LedgerItems: []entry.ResidentLedgerItem{orchardLedger}}}

	// 1. At 32768 B ceiling: exceeds legacy 16384 B, fits within 32768 B, and yields primarily_elsewhere FIRST.
	var stats32K StandingYieldStats
	cands32K, _ := CompileResidentWithOptions(st, extras, ApplicabilityMaxResidentBytes, CompileOptions{
		AsOfDay:                 asOf,
		StandingProfile:         StandingProfileApplicability,
		UnifiedLine:             true,
		WireApplicabilityActive: true,
		ClaimsSource:            src,
		UnifiedLineContext:      settle.ClaimsContext{KnownProjects: knownProjects, MainSpaceNames: []string{"main"}},
		YieldStats:              &stats32K,
	})
	wire32K := StandingWireBytes(cands32K)
	if wire32K <= MaxResidentBytes || wire32K > ApplicabilityMaxResidentBytes {
		t.Fatalf("32K standing wire bytes = %d, want in (%d, %d]", wire32K, MaxResidentBytes, ApplicabilityMaxResidentBytes)
	}
	if stats32K.PrimarilyElsewhere != 21 {
		t.Fatalf("32K PrimarilyElsewhere yielded = %d, want all 21 (20 entries + 1 scoped ledger rule) yielded before higher tiers (stats=%+v)", stats32K.PrimarilyElsewhere, stats32K)
	}
	if stats32K.EvidenceHere != 0 {
		t.Fatalf("32K EvidenceHere yielded = %d, want 0 (stats=%+v)", stats32K.EvidenceHere, stats32K)
	}
	chosen32K := map[string]bool{}
	for _, c := range cands32K {
		chosen32K[c.ID] = true
	}
	for _, id := range tier3IDs {
		if !chosen32K[id] {
			t.Fatalf("evidence_here entry %s should not be yielded at 32K", id)
		}
	}
	for _, id := range tier1IDs {
		if chosen32K[id] {
			t.Fatalf("primarily_elsewhere entry %s should have yielded before higher tiers", id)
		}
	}
	// Within tier 2 at 32768 B: all 15 same-system entries (26946 B combined with tier 3) must survive,
	// 12 of 15 external-system entries survive (32658 B <= 32768 B), and exactly 3 external-system entries yield.
	keptT2Same, keptT2Ext := 0, 0
	for _, id := range tier2SameIDs {
		if chosen32K[id] {
			keptT2Same++
		}
	}
	for _, id := range tier2ExtIDs {
		if chosen32K[id] {
			keptT2Ext++
		}
	}
	if keptT2Same != 15 || keptT2Ext != 12 {
		t.Fatalf("32K tier2 survivors = (same=%d, ext=%d), want exact (15, 12) (wire=%d)", keptT2Same, keptT2Ext, wire32K)
	}
	if stats32K.NoEvidenceHere != 3 {
		t.Fatalf("32K NoEvidenceHere yielded = %d, want exact 3 (stats=%+v)", stats32K.NoEvidenceHere, stats32K)
	}

	// 2. At a tighter 22000 B ceiling: ALL 21 primarily_elsewhere + ALL 15 external-system no_evidence_here
	// + 11 of 15 same-system no_evidence_here yield (exact 26), while 4 same-system tier2 and ALL 42 evidence_here survive.
	var stats22K StandingYieldStats
	cands22K, _ := CompileResidentWithOptions(st, extras, 22000, CompileOptions{
		AsOfDay:                 asOf,
		StandingProfile:         StandingProfileApplicability,
		UnifiedLine:             true,
		WireApplicabilityActive: true,
		ClaimsSource:            src,
		UnifiedLineContext:      settle.ClaimsContext{KnownProjects: knownProjects, MainSpaceNames: []string{"main"}},
		YieldStats:              &stats22K,
	})
	if StandingWireBytes(cands22K) > 22000 {
		t.Fatalf("22K standing wire bytes = %d, want <= 22000", StandingWireBytes(cands22K))
	}
	if stats22K.PrimarilyElsewhere != 21 || stats22K.NoEvidenceHere != 26 || stats22K.EvidenceHere != 0 {
		t.Fatalf("22K yield stats = %+v, want exact {PrimarilyElsewhere:21 NoEvidenceHere:26 EvidenceHere:0}", stats22K)
	}
	chosen22K := map[string]bool{}
	for _, c := range cands22K {
		chosen22K[c.ID] = true
	}
	for _, id := range tier2ExtIDs {
		if chosen22K[id] {
			t.Fatalf("external-system tier2 %s should have yielded before same-system tier2 at 22K", id)
		}
	}
	for _, id := range tier3IDs {
		if !chosen22K[id] {
			t.Fatalf("evidence_here %s should survive at 22K while tier2 yields", id)
		}
	}

	// 3. Verify live memory.entries (HubPageWith): declares StandingBytes=32768 AND keeps EVERY yielded
	// primarily_elsewhere entry AND yielded project-scoped ledger rule in non-standing recall (Standing=false)
	// with project-orchard subjects intact!
	res, _, err := HubPageWith(st, nil, extras, Params{
		Contribution:      "memory",
		Limit:             MaxLimit,
		ResidentBytes:     ApplicabilityMaxResidentBytes,
		AsOfDay:           asOf,
		StandingProfile:   StandingProfileApplicability,
		UnifiedLine:       true,
		ClaimsSource:      src,
		WireApplicability: true,
		WireSource:        src,
		WireBase:          WireReadingBase{KnownProjects: knownProjects, MainSpaceNames: []string{"main"}},
	})
	if err != nil {
		t.Fatalf("HubPageWith(applicability): %v", err)
	}
	if res.StandingBytes != ApplicabilityMaxResidentBytes {
		t.Fatalf("res.StandingBytes = %d, want %d", res.StandingBytes, ApplicabilityMaxResidentBytes)
	}
	entriesByID := map[string]Entry{}
	for _, e := range res.Entries {
		entriesByID[e.ID] = e
	}
	for _, id := range append(slices.Clone(tier1IDs), orchardLedger.ID) {
		ent, ok := entriesByID[id]
		if !ok {
			t.Fatalf("yielded primarily_elsewhere item %s disappeared from memory.entries recall", id)
		}
		if ent.Standing {
			t.Fatalf("yielded item %s should have Standing=false in memory.entries", id)
		}
		if ent.Status != "active" {
			t.Fatalf("yielded item %s status = %q, want active", id, ent.Status)
		}
		if !slices.Contains(ent.Subjects, "project-orchard") || !slices.Contains(ent.Subjects, "scope:project:project-orchard") {
			t.Fatalf("yielded item %s missing project recall subjects: got %v", id, ent.Subjects)
		}
	}
}

func TestApplicabilityStandingPersonalDetailsRetentionGate(t *testing.T) {
	ClearPagePoolCache()
	asOf := "2026-12-09"
	// Include both PortraitExportView claims AND standalone curated L0 Persona entries
	// (one basic identity role entry + one personal-detail hobby entry) to verify the
	// retention gate applies consistently across both carriers.
	st := &store.State{Entries: map[string]*entry.Entry{
		"synth-l0-id": {
			ID: "synth-l0-id", Facet: entry.Persona, Type: "role", Status: entry.Stable, Origin: entry.SelfReport,
			Text: "Curates a synthetic coastal lighthouse archive", Count: 2, First: "2026-11-01", Last: "2026-12-05",
			Evidence: []entry.Evidence{{Source: entry.SrcAbout, Ref: "about/lighthouse", Day: "2026-11-01", Role: "user", Who: entry.WhoSelf, Quote: "Curates a synthetic coastal lighthouse archive"}},
		},
		"synth-l0-detail": {
			ID: "synth-l0-detail", Facet: entry.Persona, Type: "habit", Status: entry.Stable, Origin: entry.SelfReport,
			Text: "Prefers sketching sea glass patterns with charcoal pencils on Sunday mornings", Count: 2, First: "2026-11-01", Last: "2026-12-05",
			Evidence: []entry.Evidence{{Source: entry.SrcAbout, Ref: "about/charcoal", Day: "2026-11-01", Role: "user", Who: entry.WhoSelf, Quote: "Prefers sketching sea glass patterns with charcoal pencils on Sunday mornings"}},
		},
	}}

	// 1 basic identity + 6 confirmed non-sensitive personal details (exceeding legacy 400B/350B caps)
	// + 1 sensitive health_lifestyle claim that must NEVER enter standing.
	pv := &entry.PortraitExportView{
		GeneratedAt: "2026-12-08",
		Claims: []entry.PortraitExportClaim{
			{ID: "pc-id-1", Dimension: entry.PortraitDimIdentityStage, Text: "Synthetic botanical illustrator designing field handbooks", Status: entry.PortraitStatusConfirmed, SourceKind: "self_statement", UpdatedAt: "2026-12-05"},
			{ID: "pc-comm-1", Dimension: entry.PortraitDimCommunicationCognition, Text: "Prefers concise bullet summaries with clear section dividers and explicit assumptions stated first", Status: entry.PortraitStatusConfirmed, SourceKind: "self_statement", UpdatedAt: "2026-12-05"},
			{ID: "pc-comm-2", Dimension: entry.PortraitDimCommunicationCognition, Text: "Likes color-coded tables when comparing botanical drying schedules across humid coastal climates", Status: entry.PortraitStatusConfirmed, SourceKind: "self_statement", UpdatedAt: "2026-12-05"},
			{ID: "pc-val-1", Dimension: entry.PortraitDimValuesBeliefs, Text: "Values reproducible botanical specimen labels over decorative studio posters", Status: entry.PortraitStatusConfirmed, SourceKind: "self_statement", UpdatedAt: "2026-12-05"},
			{ID: "pc-think-1", Dimension: entry.PortraitDimThinkingDecision, Text: "Tests new ceramic kiln schedules on three small clay tiles before firing full batches", Status: entry.PortraitStatusConfirmed, SourceKind: "self_statement", UpdatedAt: "2026-12-05"},
			{ID: "pc-int-1", Dimension: entry.PortraitDimNonWorkInterests, Text: "Collects vintage brass compasses and handmade linen sketchbooks on weekend hikes", Status: entry.PortraitStatusConfirmed, SourceKind: "self_statement", UpdatedAt: "2026-12-05"},
			{ID: "pc-int-2", Dimension: entry.PortraitDimNonWorkInterests, Text: "Builds miniature wooden greenhouse models during winter evenings", Status: entry.PortraitStatusConfirmed, SourceKind: "self_statement", UpdatedAt: "2026-12-05"},
			{ID: "pc-sens-1", Dimension: entry.PortraitDimHealthLifestyle, Text: "Sensitive synthetic pollen sleep note that must never enter standing", Status: entry.PortraitStatusConfirmed, SourceKind: "self_statement", Categories: []string{entry.CatHealth}, UpdatedAt: "2026-12-05"},
		},
	}
	extras := []Extra{{Portrait: pv}}

	// Before non-main entity recall is verified (default false): keep basic identity + all 6 personal details.
	beforeCands, _ := CompileResidentWithOptions(st, extras, ApplicabilityMaxResidentBytes, CompileOptions{
		AsOfDay:                     asOf,
		StandingProfile:             StandingProfileApplicability,
		UnifiedLine:                 true,
		NonMainEntityRecallVerified: false,
	})
	beforeSet := map[string]bool{}
	for _, c := range beforeCands {
		beforeSet[c.ID] = true
	}
	for _, wantID := range []string{"pc-id-1", "pc-comm-1", "pc-comm-2", "pc-val-1", "pc-think-1", "pc-int-1", "pc-int-2", "synth-l0-id", "synth-l0-detail"} {
		if !beforeSet[wantID] {
			t.Fatalf("with NonMainEntityRecallVerified=false, %s must remain standing; got=%v", wantID, mapKeysBool(beforeSet))
		}
	}
	if beforeSet["pc-sens-1"] {
		t.Fatal("sensitive portrait dimension claim must never enter standing")
	}

	// After non-main entity recall is verified (true): basic identity stays standing; personal details move to recall_only.
	afterCands, afterTraces := CompileResidentWithOptions(st, extras, ApplicabilityMaxResidentBytes, CompileOptions{
		AsOfDay:                     asOf,
		StandingProfile:             StandingProfileApplicability,
		UnifiedLine:                 true,
		NonMainEntityRecallVerified: true,
	})
	afterSet := map[string]bool{}
	for _, c := range afterCands {
		afterSet[c.ID] = true
	}
	for _, keepID := range []string{"pc-id-1", "synth-l0-id"} {
		if !afterSet[keepID] {
			t.Fatalf("basic identity %s must stay standing after verification; got=%v", keepID, mapKeysBool(afterSet))
		}
	}
	for _, movedID := range []string{"pc-comm-1", "pc-comm-2", "pc-val-1", "pc-think-1", "pc-int-1", "pc-int-2", "synth-l0-detail"} {
		if afterSet[movedID] {
			t.Fatalf("personal detail %s should move out of standing when NonMainEntityRecallVerified=true", movedID)
		}
	}
	traceByID := map[string]entry.ExitTraceItem{}
	for _, tr := range afterTraces {
		traceByID[tr.ID] = tr
	}
	if tr := traceByID["pc-val-1"]; tr.Disposition != entry.ExitDispRecallOnly {
		t.Fatalf("moved personal detail trace disposition = %q, want recall_only", tr.Disposition)
	}

	// Verify moved personal details remain available in non-standing recall (portrait:<dim>).
	res, _, err := HubPageWith(st, nil, extras, Params{
		Contribution:                "memory",
		Limit:                       MaxLimit,
		ResidentBytes:               ApplicabilityMaxResidentBytes,
		AsOfDay:                     asOf,
		StandingProfile:             StandingProfileApplicability,
		UnifiedLine:                 true,
		NonMainEntityRecallVerified: true,
	})
	if err != nil {
		t.Fatalf("HubPageWith(verified): %v", err)
	}
	foundValuesRecall := false
	for _, e := range res.Entries {
		if strings.HasPrefix(e.ID, "portrait:dim:"+entry.PortraitDimValuesBeliefs+":") && !e.Standing && strings.Contains(e.Text, "reproducible botanical specimen labels") {
			foundValuesRecall = true
		}
	}
	if !foundValuesRecall {
		t.Fatalf("moved personal detail must remain in non-standing recall portrait:%s", entry.PortraitDimValuesBeliefs)
	}
}

func TestApplicabilityStandingRetainsPinnedAndConfirmedGuardrailWithoutMainProvenance(t *testing.T) {
	ClearPagePoolCache()
	asOf := "2026-12-09"
	mainCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}
	shedCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Ws: "project-shed", Cls: string(entry.SessionCodingAgent), Ro: "user"}
	orchardCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Ws: "project-orchard", Cls: string(entry.SessionCodingAgent), Ro: "user"}
	extCoord := entry.ClaimCoord{S: "legacy-archive", RK: "notes", Ws: "old-barn", Ro: "user"}

	// 1. Pinned user guardrail with unstated reach and NO main-conversation provenance (subordinate shed origin).
	pinnedGuardrail := synthAppRuleEntry(t, "synth-pinned-guardrail",
		"Never label unverified botanical specimens as museum archival stock",
		"", "", "2026-12-05",
		entry.ClaimKey{Ss: entry.ClaimStated, D: true},
		shedCoord,
	)
	pinnedGuardrail.Scopes = nil
	pinnedGuardrail.Pinned = true
	pinnedGuardrail.GuardrailExempt = true

	// 2. Unpinned user-confirmed guardrail backed by external-system unstated origin (no main-conversation provenance).
	grBacking := synthAppRuleEntry(t, "synth-gr-bk",
		"Do not infer greenhouse soil drainage rates from decorative pot color",
		"", "", "2026-12-05",
		entry.ClaimKey{Ss: entry.ClaimStated, D: true},
		extCoord,
	)
	grBacking.Facet = entry.Judgement
	grBacking.Kind = ""
	grBacking.Origin = entry.Behavior
	grBacking.Count = 1
	grBacking.Scopes = nil

	// 3. Pinned guardrail positively limited to a subordinate project must remain Tier 1 (primarily_elsewhere).
	limitedGuardrail := synthAppRuleEntry(t, "synth-limited-guardrail",
		"Never prune grafted pear branches inside orchard nursery blocks during winter frost",
		"", "", "2026-12-05",
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-orchard"}}, Ss: entry.ClaimStated, D: true},
		orchardCoord,
	)
	limitedGuardrail.Scopes = nil
	limitedGuardrail.Pinned = true
	limitedGuardrail.GuardrailExempt = true

	st := &store.State{Entries: map[string]*entry.Entry{
		pinnedGuardrail.ID:  pinnedGuardrail,
		grBacking.ID:        grBacking,
		limitedGuardrail.ID: limitedGuardrail,
	}}

	// 4. Six ordinary Tier 3 (evidence_here) principles (~383 B each).
	// Budget = 1950 B fits both unconfined guardrails (~148 B) + 4 principles (~1532 B) = ~1680 B,
	// while overflowing with 5 principles (~2063 B). Ordinary principles must yield, not the guardrails.
	pad := strings.Repeat("botanical-garden-principle-padding ", 10)
	for i := 0; i < 6; i++ {
		id := fmt.Sprintf("synth-prin-%02d", i)
		text := fmt.Sprintf("Ordinary terrace principle %02d: %s", i, pad)
		p := synthAppRuleEntry(t, id, text, "", "", "2026-12-05",
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
			mainCoord,
		)
		p.Facet = entry.Judgement
		p.Kind = ""
		st.Entries[id] = p
	}

	confirmedGuardrail := entry.ResidentLedgerItem{
		ID:              "lr-synth-guardrail",
		Kind:            entry.LedgerKindGuardrail,
		Scope:           "global",
		Polarity:        "check",
		Text:            "Do not infer greenhouse soil drainage rates from decorative pot color",
		Status:          entry.LedgerStatusActive,
		Origin:          "user_authored",
		UserEdited:      true,
		GuardrailExempt: true,
		EvidenceCount:   2,
		CoveredIDs:      []string{grBacking.ID},
		LastEvidenceAt:  "2026-12-05",
	}
	extras := []Extra{{LedgerItems: []entry.ResidentLedgerItem{confirmedGuardrail}}}
	knownProjects := []string{"project-orchard", "project-shed"}
	src := synthAppClaimsSource(st, knownProjects, nil, nil)

	var stats StandingYieldStats
	chosen, _ := CompileResidentWithOptions(st, extras, 1950, CompileOptions{
		AsOfDay:                 asOf,
		StandingProfile:         StandingProfileApplicability,
		UnifiedLine:             true,
		WireApplicabilityActive: true,
		ClaimsSource:            src,
		UnifiedLineContext:      settle.ClaimsContext{KnownProjects: knownProjects, MainSpaceNames: []string{"main"}},
		YieldStats:              &stats,
	})

	gotIDs := make([]string, 0, len(chosen))
	for _, c := range chosen {
		gotIDs = append(gotIDs, c.ID)
	}
	// Under importance-first ordering: Pinned (class 6: synth-pinned-guardrail tier 2,
	// synth-limited-guardrail tier 1) and ConfirmedGuardrail (class 5: lr-synth-guardrail tier 3)
	// outrank ordinary Tier-3 principles (class 1), so principles yield first.
	wantIDs := []string{
		"synth-pinned-guardrail",
		"synth-limited-guardrail",
		"lr-synth-guardrail",
		"synth-prin-00",
		"synth-prin-01",
		"synth-prin-02",
		"synth-prin-03",
	}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("chosen IDs = %v, want %v (stats=%+v, wireBytes=%d)", gotIDs, wantIDs, stats, StandingWireBytes(chosen))
	}
	if stats.PrimarilyElsewhere != 0 || stats.NoEvidenceHere != 0 || stats.EvidenceHere != 2 || stats.HardYielded != 0 {
		t.Fatalf("yield stats counts = %+v, want {PrimarilyElsewhere:0 NoEvidenceHere:0 EvidenceHere:2 HardYielded:0}", stats)
	}
	if stats.UsedBytes != StandingWireBytes(chosen) {
		t.Fatalf("yield stats UsedBytes = %d, want %d", stats.UsedBytes, StandingWireBytes(chosen))
	}
	wantYielded := []string{"synth-prin-04", "synth-prin-05"}
	if !slices.Equal(stats.YieldedIDsByTier[YieldTierEvidenceHere], wantYielded) {
		t.Fatalf("yielded evidence_here IDs = %v, want %v", stats.YieldedIDsByTier[YieldTierEvidenceHere], wantYielded)
	}
}

func TestApplicabilityWireRankAndHubBudgetSimulation(t *testing.T) {
	ClearPagePoolCache()
	asOf := "2026-12-09"
	mainCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}
	shedCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Ws: "project-shed", Cls: string(entry.SessionCodingAgent), Ro: "user"}
	orchardCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Ws: "project-orchard", Cls: string(entry.SessionCodingAgent), Ro: "user"}
	extCoord := entry.ClaimCoord{S: "legacy-archive", RK: "notes", Ws: "old-barn", Ro: "user"}

	// Tier 3 (evidence_here) entries in strictly descending retention priority:
	// 1. Pinned user guardrail without main-conversation provenance (bucket rank 6).
	pinnedGr := synthAppRuleEntry(t, "synth-rank-pinned-gr",
		"Never label unverified botanical specimens as museum archival stock",
		"", "", "2026-12-08",
		entry.ClaimKey{Ss: entry.ClaimStated, D: true},
		shedCoord,
	)
	pinnedGr.Scopes = nil
	pinnedGr.Pinned = true
	pinnedGr.GuardrailExempt = true

	// 2. Unpinned user-confirmed guardrail without main-conversation provenance (importance class 5).
	grBk := synthAppRuleEntry(t, "synth-rank-gr-bk",
		"Do not infer greenhouse soil drainage rates from decorative pot color",
		"", "", "2026-12-08",
		entry.ClaimKey{Ss: entry.ClaimStated, D: true},
		extCoord,
	)
	grBk.Facet = entry.Judgement
	grBk.Kind = ""
	grBk.Origin = entry.Behavior
	grBk.Count = 1
	grBk.Scopes = nil

	// 3. Unlimited rule ("applies everywhere", bucket rank 3, Count=4, Last=2026-12-08).
	anyRule := synthAppRuleEntry(t, "synth-rank-any",
		"Log kiln pyrometer readings before starting evening glaze firings",
		"", "", "2026-12-08",
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		mainCoord,
	)
	anyRule.Count = 4

	// 4. Basic identity entry without main provenance (bucket rank 3, Count=2, Last=2026-12-01).
	basicID := &entry.Entry{
		ID: "synth-rank-id", Facet: entry.Persona, Type: "role", Status: entry.Stable, Origin: entry.SelfReport,
		Text: "Runs a weekend ceramic glaze test workshop", Count: 2, First: "2026-11-01", Last: "2026-12-01",
		Evidence: []entry.Evidence{{
			Source: extCoord.S, Ref: "notes/synth-rank-id", Day: "2026-12-01",
			Workspace: extCoord.Ws, Role: "user", Who: entry.WhoSelf, Quote: "Runs a weekend ceramic glaze test workshop",
		}},
	}
	basicID.Claims = buildMemsrcClaims(t, basicID, struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{
		key:  entry.ClaimKey{Ss: entry.ClaimStated, D: true},
		unit: "notes/synth-rank-id",
		day:  "2026-12-01",
		rows: []entry.ClaimCoord{extCoord},
	})

	// Tier 2b (no_evidence_here, same-system unstated) & Tier 2a (external-system unstated).
	t2Same := synthAppRuleEntry(t, "synth-rank-t2s",
		"Keep cedar seed trays dry on upper shed racks between mistings",
		"", "", "2026-12-08",
		entry.ClaimKey{Ss: entry.ClaimStated, D: true},
		shedCoord,
	)
	t2Same.Scopes = nil
	t2Ext := synthAppRuleEntry(t, "synth-rank-t2e",
		"Archive dried lavender bundle counts in seasonal studio ledger",
		"", "", "2026-12-08",
		entry.ClaimKey{Ss: entry.ClaimStated, D: true},
		extCoord,
	)
	t2Ext.Scopes = nil

	// Tier 1 (primarily_elsewhere, project-orchard limited): ~245 B each so Hub budget skips them first.
	t1Pad := strings.Repeat("orchard-trellis-check ", 8)
	t1A := synthAppRuleEntry(t, "synth-rank-t1-a",
		"Orchard nursery check A for project-orchard: "+t1Pad,
		"", "", "2026-12-08",
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-orchard"}}, Ss: entry.ClaimStated, D: true},
		orchardCoord,
	)
	t1A.Scopes = nil
	t1B := synthAppRuleEntry(t, "synth-rank-t1-b",
		"Orchard nursery check B for project-orchard: "+t1Pad,
		"", "", "2026-12-07",
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-orchard"}}, Ss: entry.ClaimStated, D: true},
		orchardCoord,
	)
	t1B.Scopes = nil

	st := &store.State{Entries: map[string]*entry.Entry{
		pinnedGr.ID: pinnedGr,
		grBk.ID:     grBk,
		anyRule.ID:  anyRule,
		basicID.ID:  basicID,
		t2Same.ID:   t2Same,
		t2Ext.ID:    t2Ext,
		t1A.ID:      t1A,
		t1B.ID:      t1B,
	}}
	confirmedGr := entry.ResidentLedgerItem{
		ID:              "lr-rank-guardrail",
		Kind:            entry.LedgerKindGuardrail,
		Scope:           "global",
		Polarity:        "check",
		Text:            "Do not infer greenhouse soil drainage rates from decorative pot color",
		Status:          entry.LedgerStatusActive,
		Origin:          "user_authored",
		UserEdited:      true,
		GuardrailExempt: true,
		EvidenceCount:   2,
		CoveredIDs:      []string{grBk.ID},
		LastEvidenceAt:  "2026-12-08",
	}
	extras := []Extra{{LedgerItems: []entry.ResidentLedgerItem{confirmedGr}}}
	knownProjects := []string{"project-orchard", "project-shed"}
	src := synthAppClaimsSource(st, knownProjects, nil, nil)

	// Extension compiles at 4096 B so all 8 entries fit in standing (~1050 B).
	res, _, err := HubPageWith(st, nil, extras, Params{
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
		WireBase:          WireReadingBase{KnownProjects: knownProjects, MainSpaceNames: []string{"main"}},
	})
	if err != nil {
		t.Fatalf("HubPageWith(rank-sim): %v", err)
	}
	if res.StandingBytes != ApplicabilityMaxResidentBytes {
		t.Fatalf("StandingBytes = %d, want %d", res.StandingBytes, ApplicabilityMaxResidentBytes)
	}

	var standing []Entry
	for _, e := range res.Entries {
		if e.Standing {
			standing = append(standing, e)
		}
	}
	wantOrder := []string{
		"synth-rank-pinned-gr",
		"lr-rank-guardrail",
		"synth-rank-any",
		"synth-rank-id",
		"synth-rank-t2s",
		"synth-rank-t2e",
		"synth-rank-t1-a",
		"synth-rank-t1-b",
	}
	wantRanks := []int{990, 989, 988, 987, 986, 985, 984, 983}
	gotIDs := make([]string, 0, len(standing))
	gotRanks := make([]int, 0, len(standing))
	for _, e := range standing {
		gotIDs = append(gotIDs, e.ID)
		gotRanks = append(gotRanks, e.Rank)
	}
	if !slices.Equal(gotIDs, wantOrder) {
		t.Fatalf("wire standing send order = %v, want %v", gotIDs, wantOrder)
	}
	if !slices.Equal(gotRanks, wantRanks) {
		t.Fatalf("wire standing ranks = %v, want strictly descending %v", gotRanks, wantRanks)
	}

	// Simulate Hub's standing selection when Hub's effective budget (750 B) is smaller than
	// compiled bytes + Hub-rendered citation tails: standing first, descending Rank, tie-break
	// by send order, skipping whole entries that exceed remaining budget and continuing.
	type hubItem struct {
		ent     Entry
		sendIdx int
	}
	hubPool := make([]hubItem, 0, len(res.Entries))
	for i, e := range res.Entries {
		hubPool = append(hubPool, hubItem{ent: e, sendIdx: i})
	}
	slices.SortStableFunc(hubPool, func(a, b hubItem) int {
		if a.ent.Standing != b.ent.Standing {
			if a.ent.Standing {
				return -1
			}
			return 1
		}
		if a.ent.Rank != b.ent.Rank {
			if a.ent.Rank > b.ent.Rank {
				return -1
			}
			return 1
		}
		return a.sendIdx - b.sendIdx
	})
	const hubBudget = 750
	const simulatedHubTailBytes = 40
	used := 0
	var hubKept, hubSkipped []string
	for _, hi := range hubPool {
		if !hi.ent.Standing {
			continue
		}
		sz := len(hi.ent.Text) + residentOverhead
		if hi.ent.Where != nil && hi.ent.Where.Mode == settle.WireModeUnstated && len(hi.ent.Where.Places) > 0 {
			sz += simulatedHubTailBytes
		}
		if used+sz > hubBudget {
			hubSkipped = append(hubSkipped, hi.ent.ID)
			continue
		}
		used += sz
		hubKept = append(hubKept, hi.ent.ID)
	}
	wantKept := []string{
		"synth-rank-pinned-gr",
		"lr-rank-guardrail",
		"synth-rank-any",
		"synth-rank-id",
		"synth-rank-t2s",
		"synth-rank-t2e",
	}
	wantSkipped := []string{
		"synth-rank-t1-a",
		"synth-rank-t1-b",
	}
	if !slices.Equal(hubKept, wantKept) {
		t.Fatalf("hub kept = %v, want %v (used=%d, skipped=%v)", hubKept, wantKept, used, hubSkipped)
	}
	if !slices.Equal(hubSkipped, wantSkipped) {
		t.Fatalf("hub skipped = %v, want only tier-1 %v", hubSkipped, wantSkipped)
	}
}

func mapKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func mapKeysBool(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func TestApplicabilityTierUnstatedSingleGroupVsNilReading(t *testing.T) {
	asOf := "2026-12-11"
	mainNames := []string{"main"}

	// Non-hard contract with a single unstated claim group (zero-group fallback
	// representation without relying on any external fallback constant) falls into
	// Tier 2 (no_evidence_here).
	candA := Candidate{
		ID:     "synth-unstated-grp",
		Bucket: BucketContract,
		Kind:   entry.KindRules,
		Text:   "Keep hand-glazed pottery labels legible after kiln cooling",
		Scope:  "global",
		ApplicabilityReading: &settle.ClaimsReading{
			ID: "synth-unstated-grp",
			Groups: []settle.ClaimGroupReading{{
				Group: entry.ClaimGroup{},
				App: settle.Applicability{
					Place: settle.PlaceApplicability{Value: settle.TriUnstated},
				},
			}},
		},
	}
	tierA, subA, keyA := applicabilityEvictionTier(candA, asOf, mainNames)
	if tierA != 2 || subA != 1 || keyA != YieldTierNoEvidenceHere {
		t.Fatalf("unstated single-group contract = (%d, %d, %q), want (2, 1, %q)", tierA, subA, keyA, YieldTierNoEvidenceHere)
	}

	// Non-hard contract with nil ApplicabilityReading and global scope remains Tier 3 (evidence_here).
	candB := Candidate{
		ID:                   "synth-nil-global",
		Bucket:               BucketContract,
		Kind:                 entry.KindRules,
		Text:                 "Store extra kiln cones in a dry tin box near the bench",
		Scope:                "global",
		ApplicabilityReading: nil,
	}
	tierB, subB, keyB := applicabilityEvictionTier(candB, asOf, mainNames)
	if tierB != 3 || subB != 1 || keyB != YieldTierEvidenceHere {
		t.Fatalf("nil-reading global contract = (%d, %d, %q), want (3, 1, %q)", tierB, subB, keyB, YieldTierEvidenceHere)
	}

	// Non-hard contract with nil ApplicabilityReading and subordinate project scope remains Tier 1.
	candC := Candidate{
		ID:                   "synth-nil-project",
		Bucket:               BucketContract,
		Kind:                 entry.KindRules,
		Text:                 "Record orchard pruning cuts in the seasonal notebook",
		Scope:                "project:project-orchard",
		ApplicabilityReading: nil,
	}
	tierC, subC, keyC := applicabilityEvictionTier(candC, asOf, mainNames)
	if tierC != 1 || subC != 0 || keyC != YieldTierPrimarilyElsewhere {
		t.Fatalf("nil-reading project contract = (%d, %d, %q), want (1, 0, %q)", tierC, subC, keyC, YieldTierPrimarilyElsewhere)
	}

	// Evidence tier no longer artificially elevates pinned or basic-identity candidates
	// to Tier 3 when their reading is unstated with no main-root provenance. A confirmed
	// guardrail does receive the explicit-authority Tier 3 floor unless it is positively
	// limited elsewhere.
	for _, tc := range []struct {
		name     string
		cand     Candidate
		wantTier int
		wantKey  string
	}{
		{
			name:     "pinned",
			cand:     Candidate{ID: "synth-pin-t2", Bucket: BucketContract, Pinned: true, ApplicabilityReading: candA.ApplicabilityReading},
			wantTier: 2,
			wantKey:  YieldTierNoEvidenceHere,
		},
		{
			name:     "confirmed_guardrail",
			cand:     Candidate{ID: "synth-gr-t2", Bucket: BucketGuardrail, UserOwned: true, GuardrailExempt: true, ApplicabilityReading: candA.ApplicabilityReading},
			wantTier: 3,
			wantKey:  YieldTierEvidenceHere,
		},
		{
			name:     "basic_identity",
			cand:     Candidate{ID: "synth-id-t2", Bucket: BucketProfile, BasicIdentity: true, ApplicabilityReading: candA.ApplicabilityReading},
			wantTier: 2,
			wantKey:  YieldTierNoEvidenceHere,
		},
	} {
		tier, _, key := applicabilityEvictionTier(tc.cand, asOf, mainNames)
		if tier != tc.wantTier || key != tc.wantKey {
			t.Errorf("%s unstated without main root = (tier=%d, key=%q), want (%d, %q)", tc.name, tier, key, tc.wantTier, tc.wantKey)
		}
	}
}

func TestApplicabilityPortraitTombstoneDoesNotBlockConfirmedHard(t *testing.T) {
	asOf := "2026-12-11"
	lrHard := Candidate{
		ID:          "lr-hard",
		Bucket:      BucketContract,
		Kind:        entry.KindRules,
		L1:          true,
		FromLedger:  true,
		Hard:        true,
		Origin:      "seed_confirmed",
		ConfirmedBy: "seed",
		HardReason:  "seed_hard",
		LedgerRef:   "lr-hard",
		EvidenceIDs: []string{"ev-shared-1"},
		CoveredIDs:  []string{"ev-shared-1"},
		Score:       180,
		Text:        "[硬] Verify stoneware kiln vent latches before every evening firing",
	}
	ptOther := Candidate{
		ID:          "pt-shared-1",
		Bucket:      BucketProfile,
		Kind:        entry.KindUnderstanding,
		L1:          true,
		EvidenceIDs: []string{"ev-shared-1"},
		CoveredIDs:  []string{"ev-shared-1"},
		Score:       120,
		Text:        "[画] Prefers stoneware mugs with iron speckled glazes",
	}

	portraitTS := entry.LineageTombstone{
		LedgerRef:       "lr-hard",
		EvidenceIDs:     []string{"ev-shared-1"},
		TextFingerprint: lrHard.Text,
		MarkedBy:        "portrait_reject",
		MarkedAt:        "2026-12-10",
		Reason:          "portrait claim rejected",
	}

	chosen, traces := ResidentWithinWithOptions([]Candidate{lrHard, ptOther}, ApplicabilityMaxResidentBytes, 100, ResidentOptions{
		StandingProfile: StandingProfileApplicability,
		AsOfDay:         asOf,
		Tombstones:      []entry.LineageTombstone{portraitTS},
	})
	chosenSet := map[string]bool{}
	for _, c := range chosen {
		chosenSet[c.ID] = true
	}
	if !chosenSet["lr-hard"] {
		t.Fatalf("portrait tombstone sharing EvidenceIDs must not block confirmed-hard lr-hard; chosen=%v", mapKeysBool(chosenSet))
	}
	if chosenSet["pt-shared-1"] {
		t.Fatal("non-hard portrait candidate sharing tombstoned EvidenceIDs should be blocked")
	}
	traceByID := map[string]entry.ExitTraceItem{}
	for _, tr := range traces {
		traceByID[tr.ID] = tr
	}
	if tr := traceByID["pt-shared-1"]; tr.Disposition != entry.ExitDispExcluded || tr.ExcludeReason != entry.ExitReasonDemotedByCounter {
		t.Fatalf("pt-shared-1 trace = %+v, want excluded/demoted_by_counter", tr)
	}

	// Explicit ledger_retire tombstone targeting lr-hard DOES exclude it cleanly without emitting an absence alert.
	var logBuf bytes.Buffer
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(&logBuf)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
	}()

	retireTS := entry.LineageTombstone{
		LedgerRef: "lr-hard",
		MarkedBy:  "ledger_retire",
		MarkedAt:  "2026-12-10",
		Reason:    "explicit rule retirement",
	}
	chosenRet, tracesRet := ResidentWithinWithOptions([]Candidate{lrHard}, ApplicabilityMaxResidentBytes, 100, ResidentOptions{
		StandingProfile: StandingProfileApplicability,
		AsOfDay:         asOf,
		Tombstones:      []entry.LineageTombstone{retireTS},
	})
	if len(chosenRet) != 0 {
		t.Fatalf("explicit ledger_retire tombstone should exclude lr-hard, got %+v", chosenRet)
	}
	if len(tracesRet) != 1 || tracesRet[0].ExcludeReason != entry.ExitReasonLedgerTombstoned {
		t.Fatalf("retired lr-hard trace = %+v, want ledger_tombstoned", tracesRet)
	}
	if strings.TrimSpace(logBuf.String()) != "" {
		t.Fatalf("whitelisted ledger_retire exclusion must not emit hard_absent_alert: %q", logBuf.String())
	}
}

func TestApplicabilityImportanceFirst32KOverflowAndYieldStatsClone(t *testing.T) {
	asOf := "2026-12-11"
	tier3Reading := func(id string) *settle.ClaimsReading {
		return &settle.ClaimsReading{
			ID: id,
			Groups: []settle.ClaimGroupReading{{
				Group: entry.ClaimGroup{},
				App:   settle.Applicability{Place: settle.PlaceApplicability{Value: settle.TriUnlimited}},
			}},
		}
	}
	tier2Reading := func(id string) *settle.ClaimsReading {
		return &settle.ClaimsReading{
			ID: id,
			Groups: []settle.ClaimGroupReading{{
				Group: entry.ClaimGroup{},
				App:   settle.Applicability{Place: settle.PlaceApplicability{Value: settle.TriUnstated}},
			}},
		}
	}

	var cands []Candidate
	var confirmedHardIDs, confirmedGuardIDs, unconfirmedGuardIDs, seedContractIDs []string

	// 5 confirmed-hard ledger rules (Step 0, never enter tail yield).
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("lr-ch-%02d", i)
		confirmedHardIDs = append(confirmedHardIDs, id)
		cands = append(cands, Candidate{
			ID:                   id,
			Bucket:               BucketContract,
			Kind:                 entry.KindRules,
			L1:                   true,
			FromLedger:           true,
			Hard:                 true,
			Origin:               "user_authored",
			ConfirmedBy:          "user",
			HardReason:           "user_confirmed",
			UserOwned:            true,
			Score:                180 - i,
			Days:                 3,
			Last:                 "2026-12-10",
			Text:                 fmt.Sprintf("[硬] Confirmed kiln safety check %02d before firing ceramic test tiles", i),
			ApplicabilityReading: tier2Reading(id),
		})
	}

	// 6 confirmed guardrails (4 Tier-2, 2 Tier-3) -> importance class 5.
	for i := 0; i < 6; i++ {
		id := fmt.Sprintf("gr-conf-%02d", i)
		confirmedGuardIDs = append(confirmedGuardIDs, id)
		rd := tier2Reading(id)
		if i >= 4 {
			rd = tier3Reading(id)
		}
		c := Candidate{
			ID:                   id,
			Bucket:               BucketGuardrail,
			Kind:                 entry.KindRules,
			L1:                   true,
			Score:                140 - i,
			Days:                 2,
			Last:                 "2026-12-10",
			Text:                 fmt.Sprintf("[界] Confirmed botanical labeling guardrail %02d against specimen mix-ups", i),
			ApplicabilityReading: rd,
		}
		switch i % 3 {
		case 0:
			c.UserOwned = true
		case 1:
			c.SeedConfirmed = true
		case 2:
			c.GuardrailExempt = true
		}
		if got := standingImportanceClass(c); got != 5 {
			t.Fatalf("confirmed guardrail %s importance class = %d, want 5", id, got)
		}
		cands = append(cands, c)
	}

	// 2 unconfirmed proposal guardrails -> importance class 1 (must NOT enter class 4).
	for i := 0; i < 2; i++ {
		id := fmt.Sprintf("gr-unconf-%02d", i)
		unconfirmedGuardIDs = append(unconfirmedGuardIDs, id)
		c := Candidate{
			ID:                   id,
			Bucket:               BucketGuardrail,
			Kind:                 entry.KindRules,
			L1:                   true,
			UserOwned:            false,
			SeedConfirmed:        false,
			GuardrailExempt:      false,
			Score:                10,
			Days:                 1,
			Last:                 "2026-12-01",
			Text:                 fmt.Sprintf("[界] Unconfirmed proposal guardrail %02d awaiting user review", i),
			ApplicabilityReading: tier2Reading(id),
		}
		if got := standingImportanceClass(c); got != 1 {
			t.Fatalf("unconfirmed proposal guardrail %s importance class = %d, want 1", id, got)
		}
		cands = append(cands, c)
	}

	// 12 Tier-2 seed-confirmed non-hard contracts -> importance class 3.
	for i := 0; i < 12; i++ {
		id := fmt.Sprintf("ct-seed-%02d", i)
		seedContractIDs = append(seedContractIDs, id)
		c := Candidate{
			ID:                   id,
			Bucket:               BucketContract,
			Kind:                 entry.KindRules,
			L1:                   true,
			SeedConfirmed:        true,
			Hard:                 false,
			Score:                130 - i,
			Days:                 2,
			Last:                 "2026-12-09",
			Text:                 fmt.Sprintf("Seed-confirmed studio workflow contract %02d for seasonal pigment cataloging", i),
			ApplicabilityReading: tier2Reading(id),
		}
		if got := standingImportanceClass(c); got != 3 {
			t.Fatalf("seed-confirmed contract %s importance class = %d, want 3", id, got)
		}
		cands = append(cands, c)
	}

	// 600 Tier-3 ordinary principles -> importance class 1 (~100 B each -> ~60 KB >> 32768 B).
	for i := 0; i < 600; i++ {
		id := fmt.Sprintf("pr-ord-%03d", i)
		cands = append(cands, Candidate{
			ID:                   id,
			Bucket:               BucketPrinciple,
			Kind:                 entry.KindUnderstanding,
			L1:                   true,
			Score:                100 - (i % 50),
			Days:                 2,
			Last:                 "2026-12-08",
			Text:                 fmt.Sprintf("[原] Ordinary terrace pottery principle %03d about balancing glaze thickness and clay shrinkage", i),
			ApplicabilityReading: tier3Reading(id),
		})
	}

	var stats StandingYieldStats
	chosen, _ := ResidentWithinWithOptions(cands, ApplicabilityMaxResidentBytes, 1000, ResidentOptions{
		StandingProfile: StandingProfileApplicability,
		AsOfDay:         asOf,
		YieldStats:      &stats,
	})

	used := StandingWireBytes(chosen)
	if used > ApplicabilityMaxResidentBytes {
		t.Fatalf("standing wire bytes = %d, want <= %d", used, ApplicabilityMaxResidentBytes)
	}
	if stats.UsedBytes != used {
		t.Fatalf("stats.UsedBytes = %d, want %d", stats.UsedBytes, used)
	}
	if stats.HardYielded != 0 {
		t.Fatalf("stats.HardYielded = %d, want 0", stats.HardYielded)
	}
	if stats.Total() == 0 {
		t.Fatal("expected 600-principle overflow fixture to yield tail entries")
	}

	posByID := make(map[string]int, len(chosen))
	for i, c := range chosen {
		posByID[c.ID] = i
	}
	// 1. All 5 confirmed-hard rules survive 100% at the very front (Step 0).
	for _, id := range confirmedHardIDs {
		pos, ok := posByID[id]
		if !ok {
			t.Fatalf("confirmed-hard rule %s was not retained", id)
		}
		if pos >= len(confirmedHardIDs) {
			t.Fatalf("confirmed-hard rule %s at position %d, want < %d (Step 0 head)", id, pos, len(confirmedHardIDs))
		}
	}
	// 2. Find first ordinary principle position; every confirmed guardrail and seed-confirmed
	//    contract must survive 100% and precede every ordinary principle.
	firstPrinciplePos := len(chosen)
	for i, c := range chosen {
		if strings.HasPrefix(c.ID, "pr-ord-") {
			firstPrinciplePos = i
			break
		}
	}
	for _, id := range confirmedGuardIDs {
		pos, ok := posByID[id]
		if !ok || pos >= firstPrinciplePos {
			t.Fatalf("confirmed guardrail %s ok=%v pos=%d, want retained ahead of first principle pos=%d", id, ok, pos, firstPrinciplePos)
		}
	}
	for _, id := range seedContractIDs {
		pos, ok := posByID[id]
		if !ok || pos >= firstPrinciplePos {
			t.Fatalf("seed-confirmed contract %s ok=%v pos=%d, want retained ahead of first principle pos=%d", id, ok, pos, firstPrinciplePos)
		}
	}
	// 3. The 2 unconfirmed Tier-2 proposal guardrails (class 1, tier 2) yield ahead of Tier-3 principles (class 1, tier 3).
	for _, id := range unconfirmedGuardIDs {
		if _, ok := posByID[id]; ok {
			t.Fatalf("unconfirmed Tier-2 proposal guardrail %s should have yielded under class 1 before Tier-3 principles", id)
		}
	}
	if !slices.Equal(stats.YieldedIDsByTier[YieldTierNoEvidenceHere], unconfirmedGuardIDs) {
		t.Fatalf("yielded no_evidence_here IDs = %v, want %v", stats.YieldedIDsByTier[YieldTierNoEvidenceHere], unconfirmedGuardIDs)
	}
	if len(stats.YieldedIDsByTier[YieldTierEvidenceHere]) != stats.EvidenceHere || stats.EvidenceHere == 0 {
		t.Fatalf("yielded evidence_here IDs len=%d vs count=%d", len(stats.YieldedIDsByTier[YieldTierEvidenceHere]), stats.EvidenceHere)
	}
	if !slices.IsSorted(stats.YieldedIDsByTier[YieldTierEvidenceHere]) {
		t.Fatalf("YieldedIDsByTier[evidence_here] is not sorted: %v", stats.YieldedIDsByTier[YieldTierEvidenceHere])
	}

	// 4. Verify Clone() deep-copies YieldedIDsByTier so mutating the clone never mutates the original.
	cloned := stats.Clone()
	origFirst := stats.YieldedIDsByTier[YieldTierEvidenceHere][0]
	cloned.YieldedIDsByTier[YieldTierEvidenceHere][0] = "mutated-id"
	cloned.YieldedIDsByTier["synthetic_extra"] = []string{"x"}
	if stats.YieldedIDsByTier[YieldTierEvidenceHere][0] != origFirst {
		t.Fatalf("Clone() aliased slice backing array: got %q, want %q", stats.YieldedIDsByTier[YieldTierEvidenceHere][0], origFirst)
	}
	if _, leaked := stats.YieldedIDsByTier["synthetic_extra"]; leaked {
		t.Fatal("Clone() aliased YieldedIDsByTier map")
	}
}

func TestApplicabilityConfirmedHardLimitedKeptExplicitExcludedAndBudgetOverflowAlert(t *testing.T) {
	asOf := "2026-12-11"

	// Part 1: Confirmed-hard rule inferred as WireModeLimited(project:project-foo) stays in
	// the main standing set with its reading preserved, while explicit excluded_everywhere
	// excludes even a confirmed-hard rule without emitting an absence alert.
	limitedReading := &settle.ClaimsReading{
		ID: "lr-1",
		Groups: []settle.ClaimGroupReading{{
			Group: entry.ClaimGroup{},
			App: settle.Applicability{
				Place: settle.PlaceApplicability{
					Value:     settle.TriLimited,
					LimitedTo: []settle.Place{{System: settle.SystemPersona, Project: "project-foo"}},
				},
			},
		}},
	}
	excludedEverywhereReading := &settle.ClaimsReading{
		ID: "lr-excl-all",
		Groups: []settle.ClaimGroupReading{{
			Group: entry.ClaimGroup{},
			App: settle.Applicability{
				Place: settle.PlaceApplicability{
					Value:      settle.TriUnstated,
					ExcludeAll: true,
				},
			},
		}},
	}

	lrLimited := Candidate{
		ID:                   "lr-1",
		Bucket:               BucketContract,
		Kind:                 entry.KindRules,
		L1:                   true,
		FromLedger:           true,
		Hard:                 true,
		Origin:               "user_authored",
		ConfirmedBy:          "user",
		HardReason:           "user_confirmed",
		UserOwned:            true,
		Score:                180,
		Text:                 "[硬] Check kiln damper seal before starting reduction atmosphere",
		ApplicabilityReading: limitedReading,
	}
	lrExclAll := Candidate{
		ID:                   "lr-excl-all",
		Bucket:               BucketContract,
		Kind:                 entry.KindRules,
		L1:                   true,
		FromLedger:           true,
		Hard:                 true,
		Origin:               "user_authored",
		ConfirmedBy:          "user",
		HardReason:           "user_confirmed",
		UserOwned:            true,
		Score:                175,
		Text:                 "[硬] Explicitly excluded everywhere synthetic rule",
		ApplicabilityReading: excludedEverywhereReading,
	}

	var logBuf bytes.Buffer
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(&logBuf)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
	}()

	chosen, traces := ResidentWithinWithOptions([]Candidate{lrLimited, lrExclAll}, ApplicabilityMaxResidentBytes, 100, ResidentOptions{
		StandingProfile: StandingProfileApplicability,
		AsOfDay:         asOf,
	})
	if len(chosen) != 1 || chosen[0].ID != "lr-1" {
		t.Fatalf("chosen = %+v, want only lr-1", chosen)
	}
	if chosen[0].ApplicabilityReading == nil || len(chosen[0].ApplicabilityReading.Groups) != 1 {
		t.Fatalf("lr-1 lost its ApplicabilityReading annotation: %+v", chosen[0].ApplicabilityReading)
	}
	traceByID := map[string]entry.ExitTraceItem{}
	for _, tr := range traces {
		traceByID[tr.ID] = tr
	}
	if tr := traceByID["lr-excl-all"]; tr.Disposition != entry.ExitDispExcluded || tr.ExcludeReason != entry.ExitReasonApplicabilityNoSend {
		t.Fatalf("lr-excl-all trace = %+v, want excluded/applicability_no_send", tr)
	}
	if strings.TrimSpace(logBuf.String()) != "" {
		t.Fatalf("explicit excluded_everywhere must not trigger hard_absent_alert: %q", logBuf.String())
	}

	// Part 2: Total budget smaller than the sum of 3 confirmed-hard rules packs strictly in
	// sortContracts order and emits a text-free hard_absent_alert for any rule that cannot fit.
	logBuf.Reset()
	secretBody := "SYNTHETIC_SECRET_BODY_MUST_NOT_LEAK_TO_AUDIT_LOG"
	c1 := Candidate{
		ID: "lr-fit-1", Bucket: BucketContract, Kind: entry.KindRules, L1: true, FromLedger: true,
		Hard: true, Origin: "user_authored", ConfirmedBy: "user", HardReason: "user_confirmed",
		Score: 200, Text: "[硬] " + strings.Repeat("A", 310),
	}
	c2 := Candidate{
		ID: "lr-fit-2", Bucket: BucketContract, Kind: entry.KindRules, L1: true, FromLedger: true,
		Hard: true, Origin: "seed_confirmed", ConfirmedBy: "seed", HardReason: "seed_hard",
		Score: 180, Text: "[硬] " + strings.Repeat("B", 310),
	}
	c3 := Candidate{
		ID: "lr-overflow-3", Bucket: BucketContract, Kind: entry.KindRules, L1: true, FromLedger: true,
		Hard: true, Origin: "seed_confirmed", ConfirmedBy: "seed", HardReason: "seed_hard",
		Score: 120, Text: "[硬] " + secretBody + " " + strings.Repeat("C", 280),
	}

	var stats StandingYieldStats
	// MinResidentBytes (800 B) fits c1 (~319 B) + c2 (~319 B) = 638 B, forcing c3 out.
	chosenSmall, _ := ResidentWithinWithOptions([]Candidate{c3, c1, c2}, MinResidentBytes, 10, ResidentOptions{
		StandingProfile: StandingProfileApplicability,
		AsOfDay:         asOf,
		YieldStats:      &stats,
	})
	if len(chosenSmall) != 2 || chosenSmall[0].ID != "lr-fit-1" || chosenSmall[1].ID != "lr-fit-2" {
		t.Fatalf("small-budget chosen = %+v, want [lr-fit-1, lr-fit-2] in sortContracts order", chosenSmall)
	}
	if stats.HardYielded != 1 {
		t.Fatalf("stats.HardYielded = %d, want 1", stats.HardYielded)
	}
	rawLog := strings.TrimSpace(logBuf.String())
	if rawLog == "" {
		t.Fatal("expected text-free hard_absent_alert for lr-overflow-3")
	}
	if strings.Contains(rawLog, secretBody) {
		t.Fatalf("hard_absent_alert leaked rule text: %q", rawLog)
	}
	lines := strings.Split(rawLog, "\n")
	if len(lines) != 1 || !strings.HasPrefix(lines[0], entry.HardAuditLogPrefix) {
		t.Fatalf("unexpected audit log output: %q", rawLog)
	}
	var ev entry.HardAuditEvent
	if err := json.Unmarshal([]byte(strings.TrimPrefix(lines[0], entry.HardAuditLogPrefix)), &ev); err != nil {
		t.Fatalf("invalid audit JSON %q: %v", lines[0], err)
	}
	if ev.Layer != "memsrc" || ev.ID != "lr-overflow-3" || ev.Op != "hard_absent_alert" || !ev.HardBefore || !ev.HardAfter || ev.Reason != entry.ExitReasonBudgetFull {
		t.Fatalf("unexpected hard_absent_alert event: %+v", ev)
	}

	// Part 3: A confirmed-hard rule excluded by isForeignSystemOnlyReading must still emit
	// a text-free hard_absent_alert rather than being silently swallowed by sensitive_scene_gated.
	logBuf.Reset()
	foreignSecret := "SYNTHETIC_FOREIGN_HARD_BODY_MUST_NOT_LEAK"
	foreignOnlyReading := &settle.ClaimsReading{
		ID: "lr-foreign-only",
		Groups: []settle.ClaimGroupReading{{
			Group: entry.ClaimGroup{},
			App: settle.Applicability{
				Place: settle.PlaceApplicability{
					Value:     settle.TriLimited,
					LimitedTo: []settle.Place{{System: "external_system", Project: "studio-ext"}},
				},
			},
		}},
	}
	lrForeign := Candidate{
		ID:                   "lr-foreign-only",
		Bucket:               BucketContract,
		Kind:                 entry.KindRules,
		L1:                   true,
		FromLedger:           true,
		Hard:                 true,
		Origin:               "user_authored",
		ConfirmedBy:          "user",
		HardReason:           "user_confirmed",
		UserOwned:            true,
		Score:                190,
		Text:                 "[硬] " + foreignSecret + " keep kiln damper records",
		ApplicabilityReading: foreignOnlyReading,
	}
	chosenForeign, _ := ResidentWithinWithOptions([]Candidate{lrForeign}, ApplicabilityMaxResidentBytes, 100, ResidentOptions{
		StandingProfile: StandingProfileApplicability,
		AsOfDay:         asOf,
	})
	if len(chosenForeign) != 0 {
		t.Fatalf("foreign-only confirmed-hard rule should be excluded from standing, got %+v", chosenForeign)
	}
	rawForeignLog := strings.TrimSpace(logBuf.String())
	if rawForeignLog == "" {
		t.Fatal("expected text-free hard_absent_alert for foreign-system-only confirmed-hard rule")
	}
	if strings.Contains(rawForeignLog, foreignSecret) {
		t.Fatalf("foreign-only hard_absent_alert leaked rule text: %q", rawForeignLog)
	}
	foreignLines := strings.Split(rawForeignLog, "\n")
	if len(foreignLines) != 1 || !strings.HasPrefix(foreignLines[0], entry.HardAuditLogPrefix) {
		t.Fatalf("unexpected foreign-only audit log output: %q", rawForeignLog)
	}
	var foreignEv entry.HardAuditEvent
	if err := json.Unmarshal([]byte(strings.TrimPrefix(foreignLines[0], entry.HardAuditLogPrefix)), &foreignEv); err != nil {
		t.Fatalf("invalid foreign-only audit JSON %q: %v", foreignLines[0], err)
	}
	if foreignEv.Layer != "memsrc" || foreignEv.ID != "lr-foreign-only" || foreignEv.Op != "hard_absent_alert" || !foreignEv.HardBefore || !foreignEv.HardAfter || foreignEv.Reason != "foreign_system_only" {
		t.Fatalf("unexpected foreign-only hard_absent_alert event: %+v", foreignEv)
	}
}

func TestApplicabilitySuppressGuardrailsByConfirmedHard(t *testing.T) {
	asOf := "2026-12-11"
	lrHard := Candidate{
		ID:          "lr-1",
		Bucket:      BucketContract,
		Kind:        entry.KindRules,
		L1:          true,
		FromLedger:  true,
		Hard:        true,
		Origin:      "user_authored",
		ConfirmedBy: "user",
		HardReason:  "user_confirmed",
		LedgerRef:   "lr-1",
		EvidenceIDs: []string{"ev-g-1"},
		CoveredIDs:  []string{"ev-g-1"},
		Score:       180,
		Text:        "[硬] Never glaze stoneware rims before bisque inspection",
	}
	ptDup := Candidate{
		ID:              "pt-1",
		Bucket:          BucketGuardrail,
		Kind:            entry.KindRules,
		L1:              true,
		FromLedger:      false,
		GuardrailExempt: true,
		LedgerRef:       "lr-1",
		EvidenceIDs:     []string{"ev-g-1"},
		CoveredIDs:      []string{"ev-g-1"},
		Score:           140,
		Text:            "[界] Avoid glazing rims before bisque check",
	}
	ptDistinct := Candidate{
		ID:              "pt-keep",
		Bucket:          BucketGuardrail,
		Kind:            entry.KindRules,
		L1:              true,
		FromLedger:      false,
		GuardrailExempt: true,
		EvidenceIDs:     []string{"ev-g-2"},
		Score:           135,
		Text:            "[界] Do not mistake sample clay tiles for archival pieces",
	}

	chosen, traces := ResidentWithinWithOptions([]Candidate{lrHard, ptDup, ptDistinct}, ApplicabilityMaxResidentBytes, 100, ResidentOptions{
		StandingProfile: StandingProfileApplicability,
		AsOfDay:         asOf,
	})
	chosenSet := map[string]bool{}
	for _, c := range chosen {
		chosenSet[c.ID] = true
	}
	if !chosenSet["lr-1"] || !chosenSet["pt-keep"] {
		t.Fatalf("expected lr-1 and pt-keep to remain standing; got %v", mapKeysBool(chosenSet))
	}
	if chosenSet["pt-1"] {
		t.Fatal("non-ledger guardrail pt-1 sharing identity with confirmed-hard lr-1 must be suppressed")
	}
	traceByID := map[string]entry.ExitTraceItem{}
	for _, tr := range traces {
		traceByID[tr.ID] = tr
	}
	if tr := traceByID["pt-1"]; tr.Disposition != entry.ExitDispCoveredByStanding || tr.ExcludeReason != entry.ExitReasonSupersededByHard || tr.CoveredBy != "lr-1" {
		t.Fatalf("suppressed guardrail pt-1 trace = %+v, want covered_by_standing/superseded_by_hard/lr-1", tr)
	}
}

func syntheticPlaceReading(id string, place settle.PlaceApplicability) *settle.ClaimsReading {
	return &settle.ClaimsReading{
		ID: id,
		Groups: []settle.ClaimGroupReading{{
			Group: entry.ClaimGroup{},
			App:   settle.Applicability{Place: place},
		}},
	}
}

func TestApplicabilityConfirmedGuardrailsOutrankHotBurst(t *testing.T) {
	const asOf = "2026-12-13"

	confirmedGuard := Candidate{ID: "gr-amber-class", Bucket: BucketGuardrail, UserOwned: true}
	pinned := Candidate{ID: "pin-amber-class", Bucket: BucketHot, Pinned: true, UserOwned: true}
	autoHard := Candidate{ID: "hard-amber-class", Bucket: BucketContract, Hard: true}
	confirmedContract := Candidate{ID: "ct-amber-class", Bucket: BucketContract, UserOwned: true}
	hot := Candidate{ID: "hot-amber-class", Bucket: BucketHot}
	confirmedHotContract := Candidate{ID: "ct-hot-amber-class", Bucket: BucketHot, UserOwned: true}
	seedHotContract := Candidate{ID: "ct-seed-hot-amber-class", Bucket: BucketHot, SeedConfirmed: true}
	basicIdentityHot := Candidate{ID: "id-hot-amber-class", Bucket: BucketHot, BasicIdentity: true}
	fastHotHard := Candidate{ID: "fast-hot-amber-class", Bucket: BucketHot, Hard: true}
	ledgerAutoHardHot := Candidate{
		ID: "lr-auto-hot-amber-class", Bucket: BucketHot, FromLedger: true, Hard: true, HardReason: "violation_promoted",
	}
	for _, tc := range []struct {
		name string
		c    Candidate
		want int
	}{
		{"pinned", pinned, 6},
		{"confirmed_guardrail", confirmedGuard, 5},
		{"auto_hard", autoHard, 4},
		{"ledger_auto_hard_hot", ledgerAutoHardHot, 4},
		{"confirmed_contract", confirmedContract, 3},
		{"confirmed_hot_contract", confirmedHotContract, 3},
		{"seed_confirmed_hot_contract", seedHotContract, 3},
		{"basic_identity_hot", basicIdentityHot, 3},
		{"hot", hot, 2},
		{"fast_hot_hard", fastHotHard, 2},
	} {
		if got := standingImportanceClass(tc.c); got != tc.want {
			t.Fatalf("%s importance class = %d, want %d", tc.name, got, tc.want)
		}
	}
	if standingImportanceClass(hot) >= standingImportanceClass(confirmedGuard) {
		t.Fatal("unconfirmed hot observations must rank below confirmed guardrails")
	}
	if isConfirmedGuardrail(Candidate{ID: "gr-proposed-hot", Bucket: BucketHot, GuardrailExempt: true, Hard: true}) {
		t.Fatal("an unpinned proposed hot guardrail must not receive confirmed-guardrail authority")
	}
	if isConfirmedGuardrail(Candidate{ID: "profile-exempt", Bucket: BucketProfile, GuardrailExempt: true}) {
		t.Fatal("an exempt non-guardrail profile boundary must not receive confirmed-guardrail authority")
	}

	unstated := settle.PlaceApplicability{Value: settle.TriUnstated}
	var cands []Candidate
	var guardIDs []string
	for i := 0; i < 6; i++ {
		id := fmt.Sprintf("gr-amber-%02d", i)
		guardIDs = append(guardIDs, id)
		c := Candidate{
			ID:                   id,
			Bucket:               BucketGuardrail,
			Kind:                 entry.KindRules,
			L1:                   true,
			Score:                150 - i,
			Text:                 fmt.Sprintf("[界] Confirm amber kiln specimen label %02d before handling", i),
			ApplicabilityReading: syntheticPlaceReading(id, unstated),
		}
		switch i % 3 {
		case 0:
			c.UserOwned = true
		case 1:
			c.SeedConfirmed = true
		case 2:
			c.GuardrailExempt = true
		}
		cands = append(cands, c)
	}
	for i := 0; i < 48; i++ {
		id := fmt.Sprintf("hot-amber-%02d", i)
		cands = append(cands, Candidate{
			ID:                   id,
			Bucket:               BucketHot,
			Kind:                 entry.KindRules,
			Score:                140 - i,
			Text:                 fmt.Sprintf("Recent amber kiln observation %02d awaiting confirmation", i),
			ApplicabilityReading: syntheticPlaceReading(id, unstated),
		})
	}

	const budget = 1500
	run := func() ([]Candidate, []entry.ExitTraceItem, StandingYieldStats) {
		var stats StandingYieldStats
		chosen, traces := ResidentWithinWithOptions(cands, budget, 0, ResidentOptions{
			StandingProfile: StandingProfileApplicability,
			AsOfDay:         asOf,
			YieldStats:      &stats,
		})
		return chosen, traces, stats
	}
	chosen, traces, stats := run()
	chosenIDs := make([]string, 0, len(chosen))
	posByID := map[string]int{}
	firstHotPos := len(chosen)
	for i, c := range chosen {
		chosenIDs = append(chosenIDs, c.ID)
		posByID[c.ID] = i
		if c.Bucket == BucketHot && firstHotPos == len(chosen) {
			firstHotPos = i
		}
	}
	for _, id := range guardIDs {
		pos, ok := posByID[id]
		if !ok {
			t.Fatalf("confirmed guardrail %s was yielded under a hot burst; chosen=%v stats=%+v", id, chosenIDs, stats)
		}
		if pos >= firstHotPos {
			t.Fatalf("confirmed guardrail %s at %d follows first hot entry at %d", id, pos, firstHotPos)
		}
	}
	if firstHotPos == len(chosen) {
		t.Fatal("expected the tight budget to retain at least one lower-ranked hot observation")
	}
	if used := StandingWireBytes(chosen); used > budget {
		t.Fatalf("standing wire bytes = %d, want <= %d", used, budget)
	}
	if stats.NoEvidenceHere == 0 {
		t.Fatalf("expected excess hot observations to yield, stats=%+v", stats)
	}

	chosenAgain, tracesAgain, _ := run()
	againIDs := make([]string, 0, len(chosenAgain))
	for _, c := range chosenAgain {
		againIDs = append(againIDs, c.ID)
	}
	if !slices.Equal(chosenIDs, againIDs) || !slices.Equal(traces, tracesAgain) {
		t.Fatalf("hot-burst selection is not deterministic:\nfirst=%v\nagain=%v", chosenIDs, againIDs)
	}

	traceByID := map[string]entry.ExitTraceItem{}
	for _, tr := range traces {
		traceByID[tr.ID] = tr
	}
	for _, id := range guardIDs {
		if tr := traceByID[id]; tr.Disposition != entry.ExitDispStanding {
			t.Fatalf("confirmed guardrail %s trace = %+v, want standing", id, tr)
		}
	}
}

func TestApplicabilityConfirmedGuardrailElsewhereAndExcludedStayDownstream(t *testing.T) {
	const asOf = "2026-12-13"
	mainNames := []string{"main"}

	unstated := Candidate{
		ID:                   "gr-amber-unstated",
		Bucket:               BucketGuardrail,
		UserOwned:            true,
		ApplicabilityReading: syntheticPlaceReading("gr-amber-unstated", settle.PlaceApplicability{Value: settle.TriUnstated}),
	}
	if tier, sub, key := applicabilityEvictionTier(unstated, asOf, mainNames); tier != 3 || sub != 1 || key != YieldTierEvidenceHere {
		t.Fatalf("unstated confirmed guardrail tier = (%d,%d,%q), want (3,1,%q)", tier, sub, key, YieldTierEvidenceHere)
	}
	pinnedExempt := unstated
	pinnedExempt.ID = "gr-amber-pinned-hot"
	pinnedExempt.Bucket = BucketHot
	pinnedExempt.Pinned = true
	pinnedExempt.GuardrailExempt = true
	if tier, _, key := applicabilityEvictionTier(pinnedExempt, asOf, mainNames); tier != 3 || key != YieldTierEvidenceHere {
		t.Fatalf("pinned hot-bucket guardrail tier = (%d,%q), want (3,%q)", tier, key, YieldTierEvidenceHere)
	}

	for _, tc := range []struct {
		name  string
		place settle.Place
	}{
		{name: "subordinate_project", place: settle.Place{System: settle.SystemPersona, Project: "project-amber-kiln"}},
		{name: "other_system", place: settle.Place{System: "external_archive", Project: "amber-kiln"}},
	} {
		c := Candidate{
			ID:            "gr-amber-elsewhere-" + tc.name,
			Bucket:        BucketGuardrail,
			SeedConfirmed: true,
			ApplicabilityReading: syntheticPlaceReading("gr-amber-elsewhere-"+tc.name, settle.PlaceApplicability{
				Value:     settle.TriLimited,
				LimitedTo: []settle.Place{tc.place},
			}),
		}
		if tier, sub, key := applicabilityEvictionTier(c, asOf, mainNames); tier != 1 || sub != 0 || key != YieldTierPrimarilyElsewhere {
			t.Fatalf("%s confirmed guardrail tier = (%d,%d,%q), want (1,0,%q)", tc.name, tier, sub, key, YieldTierPrimarilyElsewhere)
		}
	}

	excludedReading := syntheticPlaceReading("gr-amber-excluded", settle.PlaceApplicability{
		Value:      settle.TriUnstated,
		ExcludeAll: true,
	})
	excluded := Candidate{
		ID:                   "gr-amber-excluded",
		Bucket:               BucketGuardrail,
		UserOwned:            true,
		Text:                 "[界] Synthetic amber kiln guardrail explicitly excluded everywhere",
		ApplicabilityReading: excludedReading,
	}
	rawTier, rawSub, rawKey := applicabilityEvictionTierRaw(excluded, asOf, mainNames, nil, nil)
	if tier, sub, key := applicabilityEvictionTier(excluded, asOf, mainNames); tier != rawTier || sub != rawSub || key != rawKey || tier == 3 {
		t.Fatalf("excluded-everywhere guardrail tier = (%d,%d,%q), want unchanged raw (%d,%d,%q) without the Tier 3 floor",
			tier, sub, key, rawTier, rawSub, rawKey)
	}

	chosen, traces := ResidentWithinWithOptions([]Candidate{excluded}, 800, 0, ResidentOptions{
		StandingProfile: StandingProfileApplicability,
		AsOfDay:         asOf,
	})
	if len(chosen) != 0 {
		t.Fatalf("explicitly excluded guardrail must not enter standing, got %+v", chosen)
	}
	for _, tr := range traces {
		if tr.ID != excluded.ID {
			continue
		}
		if tr.Disposition != entry.ExitDispExcluded || tr.ExcludeReason != entry.ExitReasonApplicabilityNoSend {
			t.Fatalf("excluded guardrail trace = %+v, want excluded/%s", tr, entry.ExitReasonApplicabilityNoSend)
		}
		return
	}
	t.Fatalf("missing trace for %s", excluded.ID)
}

func TestApplicabilityCoveredOverviewFoldsBeforeBudget(t *testing.T) {
	const asOf = "2026-12-13"
	const overviewCore = "Verify amber kiln vent clearance before every evening firing and record the damper position in the shift log"
	hardText := "[硬] " + overviewCore + ". " +
		"Confirm the emergency shutoff remains accessible, inspect the burner ports for residue, and note any unusual flame behavior before leaving the workshop. " +
		"Report any damaged gasket to the maintainer and keep the firing log open until the final temperature reading is recorded."
	nextText := "Cobalt ledger reconciles sealed pigment jars each Friday; batch cards match weighed ochre stocks; missing labels trigger supply orders; " +
		"dried paste enters discard trays; fresh umber moves into sunproof cabinets; seasonal lists receive final counts; studio mail receives concise summaries. " +
		"Keep cobalt and ochre batches grouped by pigment family and storage temperature."

	hard := Candidate{
		ID:          "lr-amber-hard",
		Bucket:      BucketContract,
		Kind:        entry.KindRules,
		L1:          true,
		FromLedger:  true,
		Hard:        true,
		Origin:      "user_authored",
		ConfirmedBy: "user",
		HardReason:  "user_confirmed",
		UserOwned:   true,
		Score:       200,
		Text:        hardText,
		// The ledger rule only names L0 backing evidence. It does not contain the
		// overview ID, matching the real migration shape.
		EvidenceIDs: []string{"ev-amber-l0"},
		CoveredIDs:  []string{"ev-amber-l0"},
	}
	overview := Candidate{
		ID:          "ov:pattern:amber-legacy-hard",
		Bucket:      BucketContract,
		Kind:        entry.KindRules,
		L1:          true,
		Hard:        true,
		HardReason:  "legacy_grandfathered",
		Score:       140,
		Text:        overviewCore,
		EvidenceIDs: []string{"ev-overview-backing"},
		CoveredIDs:  []string{"ev-overview-backing"},
	}
	next := Candidate{
		ID:     "ct-amber-next",
		Bucket: BucketContract,
		Kind:   entry.KindRules,
		Score:  100,
		Text:   nextText,
	}

	size := func(c Candidate) int { return len(c.Text) + residentOverhead }
	// Without folding, hard + overview consume enough of the budget that next
	// misses the prefix boundary. Folding the overview frees its whole line.
	budget := size(hard) + size(overview) + size(next) - 1
	if budget < MinResidentBytes {
		t.Fatalf("test budget = %d, want >= %d", budget, MinResidentBytes)
	}

	run := func() ([]Candidate, []entry.ExitTraceItem, StandingYieldStats) {
		var stats StandingYieldStats
		chosen, traces := ResidentWithinWithOptions([]Candidate{overview, next, hard}, budget, 0, ResidentOptions{
			StandingProfile: StandingProfileApplicability,
			AsOfDay:         asOf,
			YieldStats:      &stats,
		})
		return chosen, traces, stats
	}
	chosen, traces, stats := run()
	gotIDs := make([]string, 0, len(chosen))
	for _, c := range chosen {
		gotIDs = append(gotIDs, c.ID)
	}
	wantIDs := []string{hard.ID, next.ID}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("chosen IDs = %v, want %v (budget=%d stats=%+v)", gotIDs, wantIDs, budget, stats)
	}
	if wantUsed := size(hard) + size(next); stats.UsedBytes != wantUsed {
		t.Fatalf("stats.UsedBytes = %d, want %d (covered overview must not consume budget)", stats.UsedBytes, wantUsed)
	}
	if stats.Total() != 0 {
		t.Fatalf("covered overview must not count as a budget yield: %+v", stats)
	}

	traceByID := map[string]entry.ExitTraceItem{}
	for _, tr := range traces {
		traceByID[tr.ID] = tr
	}
	tr, ok := traceByID[overview.ID]
	if !ok {
		t.Fatalf("missing trace for covered overview %s", overview.ID)
	}
	if tr.Disposition != entry.ExitDispCoveredByStanding || tr.CoveredBy != hard.ID {
		t.Fatalf("covered overview trace = %+v, want %s with CoveredBy=%s", tr, entry.ExitDispCoveredByStanding, hard.ID)
	}
	if tr.CoveredBy == "" {
		t.Fatal("covered overview trace has empty CoveredBy")
	}
	if hardTrace := traceByID[hard.ID]; hardTrace.Disposition != entry.ExitDispStanding {
		t.Fatalf("Step 0 confirmed-hard rule trace = %+v, want standing", hardTrace)
	}

	chosenAgain, tracesAgain, _ := run()
	againIDs := make([]string, 0, len(chosenAgain))
	for _, c := range chosenAgain {
		againIDs = append(againIDs, c.ID)
	}
	if !slices.Equal(gotIDs, againIDs) || !slices.Equal(traces, tracesAgain) {
		t.Fatalf("covered-overview selection is not deterministic: first=%v again=%v", gotIDs, againIDs)
	}
}

func TestApplicabilityHardCoverageExemptsLedgerGuardrailsAndPinned(t *testing.T) {
	const asOf = "2026-12-13"
	hard := Candidate{
		ID: "lr-amber-shared-hard", Bucket: BucketContract, Kind: entry.KindRules, L1: true,
		FromLedger: true, Hard: true, Origin: "user_authored", ConfirmedBy: "user", HardReason: "user_confirmed",
		UserOwned: true, Score: 200, Text: "[硬] Verify amber kiln vent clearance before evening firing",
		EvidenceIDs: []string{"ev-shared-l0"}, CoveredIDs: []string{"ev-shared-l0"},
	}
	ledgerGuard := Candidate{
		ID: "lg-amber-seed-guard", Bucket: BucketGuardrail, Kind: entry.KindRules, L1: true,
		FromLedger: true, SeedConfirmed: true, GuardrailExempt: true, LedgerRef: "lg-amber-seed-guard",
		Score: 150, Text: "[界] Do not infer glaze fit from decorative jar color",
		EvidenceIDs: []string{"ev-shared-l0"}, CoveredIDs: []string{"ev-shared-l0"},
	}
	pinned := Candidate{
		ID: "entry-amber-pinned", Bucket: BucketHot, Pinned: true, UserOwned: true,
		Score: 140, Text: "Pinned synthetic rule for checking kiln logs",
		EvidenceIDs: []string{"ev-shared-l0"}, CoveredIDs: []string{"ev-shared-l0"},
	}

	chosen, traces := ResidentWithinWithOptions([]Candidate{hard, ledgerGuard, pinned}, 4096, 0, ResidentOptions{
		StandingProfile: StandingProfileApplicability,
		AsOfDay:         asOf,
	})
	chosenSet := map[string]bool{}
	for _, c := range chosen {
		chosenSet[c.ID] = true
	}
	for _, id := range []string{hard.ID, ledgerGuard.ID, pinned.ID} {
		if !chosenSet[id] {
			t.Fatalf("%s must not be folded through shared backing lineage; chosen=%v", id, mapKeysBool(chosenSet))
		}
	}
	for _, tr := range traces {
		switch tr.ID {
		case ledgerGuard.ID, pinned.ID:
			if tr.Disposition != entry.ExitDispStanding {
				t.Fatalf("%s trace = %+v, want standing rather than covered_by_standing", tr.ID, tr)
			}
		}
	}
}

func TestApplicabilityHardCoverageDoesNotAbsorbIndependentSemantics(t *testing.T) {
	const asOf = "2026-12-13"
	hardText := "[硬] Verify amber kiln vent clearance before every evening firing and record the damper position in the shift log"
	hard := Candidate{
		ID: "lr-amber-cover-source", Bucket: BucketContract, Kind: entry.KindRules, L1: true,
		FromLedger: true, Hard: true, Origin: "user_authored", ConfirmedBy: "user", HardReason: "user_confirmed",
		UserOwned: true, Score: 200, Text: hardText,
		EvidenceIDs: []string{"ev-cover-source"}, CoveredIDs: []string{"ev-cover-source"},
	}
	independentOverview := Candidate{
		ID: "ov:pattern:amber-independent", Bucket: BucketContract, Kind: entry.KindRules, L1: true,
		Hard: true, HardReason: "legacy_grandfathered", Score: 150,
		Text:        "Lichenometry specimen protocol",
		EvidenceIDs: []string{"ev-independent-overview"}, CoveredIDs: []string{"ev-independent-overview"},
	}
	ledgerPromoted := Candidate{
		ID: "lr-amber-violation-promoted", Bucket: BucketContract, Kind: entry.KindRules, L1: true,
		FromLedger: true, Hard: true, Origin: "evidence_auto", ConfirmedBy: "evidence_auto",
		HardReason: "violation_promoted", LedgerRef: "lr-amber-violation-promoted", Score: 140, Text: hardText,
		EvidenceIDs: []string{"ev-promoted-rule"}, CoveredIDs: []string{"ev-promoted-rule"},
	}

	chosen, traces := ResidentWithinWithOptions([]Candidate{hard, independentOverview, ledgerPromoted}, 4096, 0, ResidentOptions{
		StandingProfile: StandingProfileApplicability,
		AsOfDay:         asOf,
	})
	chosenSet := map[string]bool{}
	for _, c := range chosen {
		chosenSet[c.ID] = true
	}
	for _, id := range []string{hard.ID, independentOverview.ID, ledgerPromoted.ID} {
		if !chosenSet[id] {
			t.Fatalf("%s must not be semantically absorbed without an explicit duplicate relationship; chosen=%v", id, mapKeysBool(chosenSet))
		}
	}
	for _, tr := range traces {
		if tr.ID == independentOverview.ID || tr.ID == ledgerPromoted.ID {
			if tr.Disposition != entry.ExitDispStanding {
				t.Fatalf("%s trace = %+v, want standing", tr.ID, tr)
			}
		}
	}
}

func TestApplicabilityHotBucketAuthorityDoesNotInvert(t *testing.T) {
	const asOf = "2026-12-13"
	unstated := syntheticPlaceReading("ct-amber-hot-conf", settle.PlaceApplicability{Value: settle.TriUnstated})
	unlimited := settle.PlaceApplicability{Value: settle.TriUnlimited}

	hotConfirmed := Candidate{
		ID: "ct-amber-hot-conf", Bucket: BucketHot, Kind: entry.KindRules, UserOwned: true,
		Score: 120, Text: "Confirmed amber kiln logging contract transported in the hot lane",
		ApplicabilityReading: unstated,
	}
	contractCopy := hotConfirmed
	contractCopy.Bucket = BucketContract
	ordinary := Candidate{
		ID: "ct-amber-ordinary", Bucket: BucketContract, Kind: entry.KindRules, Score: 999,
		Text:                 "Ordinary amber pigment cataloging contract with broad reach",
		ApplicabilityReading: syntheticPlaceReading("ct-amber-ordinary", unlimited),
	}
	fastEntry := synthAppRuleEntry(t, "entry-amber-fast-hard",
		"Temporary fast-path amber kiln correction awaiting durable confirmation", "", "", asOf,
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"},
	)
	entry.SetFastHot(fastEntry, asOf)
	fastEntry.Flags = append(fastEntry.Flags, "durable")
	fastState := &store.State{Entries: map[string]*entry.Entry{fastEntry.ID: fastEntry}}
	now, err := time.Parse("2006-01-02", asOf)
	if err != nil {
		t.Fatal(err)
	}
	fastHotHard, ok := HotSlotCandidate(fastState, fastEntry, nil, now)
	if !ok {
		t.Fatal("synthetic fast-path entry did not produce a real HotSlotCandidate")
	}
	if fastHotHard.Bucket != BucketHot || !fastHotHard.Hard || fastHotHard.FromLedger {
		t.Fatalf("real fast-hot candidate shape = %+v, want BucketHot/Hard/non-ledger", fastHotHard)
	}
	if got := standingImportanceClass(fastHotHard); got != 2 {
		t.Fatalf("real fast-hot candidate importance = %d, want 2", got)
	}

	chosen, _ := ResidentWithinWithOptions([]Candidate{hotConfirmed, contractCopy, ordinary, fastHotHard}, 4096, 0, ResidentOptions{
		StandingProfile: StandingProfileApplicability,
		AsOfDay:         asOf,
	})
	if len(chosen) != 3 {
		t.Fatalf("chosen len = %d, want 3 (duplicate ID projected once): %v", len(chosen), chosen)
	}
	if chosen[0].ID != hotConfirmed.ID {
		t.Fatalf("first chosen = %s, want confirmed hot-lane contract %s at class 3", chosen[0].ID, hotConfirmed.ID)
	}
	pos := map[string]int{}
	for i, c := range chosen {
		pos[c.ID] = i
	}
	if pos[fastHotHard.ID] <= pos[hotConfirmed.ID] {
		t.Fatalf("temporary fast-path hard hot entry pos=%d must follow confirmed contract pos=%d", pos[fastHotHard.ID], pos[hotConfirmed.ID])
	}
}
