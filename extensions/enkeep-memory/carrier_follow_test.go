package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

func synthFollowEntry(t *testing.T, id, text string, facet entry.Facet, kind entry.EntryKind, pinned bool) *entry.Entry {
	t.Helper()
	ev := []entry.Evidence{{
		Source:       entry.SrcAssistant,
		Ref:          "chats/synth-" + id,
		Day:          "2026-12-06",
		Who:          entry.WhoSelf,
		Role:         "user",
		SessionClass: entry.SessionDirectHuman,
		Quote:        text,
	}}
	return &entry.Entry{
		ID:       id,
		Facet:    facet,
		Grain:    entry.Class,
		Kind:     kind,
		Status:   entry.Stable,
		Origin:   entry.Behavior,
		Pinned:   pinned,
		Tagged:   true,
		Text:     text,
		Count:    3,
		First:    "2026-11-20",
		Last:     "2026-12-06",
		Evidence: ev,
		Claims:   synthNonDirectClaims(t, "chats/synth-"+id, "2026-12-06", ev),
	}
}

// TestEntryMergedIntoUserExclusionFollowsToSuccessor verifies that a
// user-grade exclusion recorded on a curated entry group still applies to its
// live successor after entry-level class merging (Entry.MergedInto), across
// per-turn standing compilation, hub memory.entries wire delivery, and offline
// exit-audit.
func TestEntryMergedIntoUserExclusionFollowsToSuccessor(t *testing.T) {
	t.Setenv(curate.ClaimsReadEnv, "")
	t.Setenv(curate.WireApplicabilityEnv, "")
	t.Setenv(curate.OverviewStandingEnv, "")
	memsrc.ClearPagePoolCache()
	const today = "2026-12-07"
	dir := t.TempDir()

	stH, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	projects := []entry.KBProject{{ID: "project-orchard", Name: "Orchard"}}
	stH.S.Exits = &entry.Exits{Projects: projects}
	stH.S.ActiveDays = []string{today}
	oldE := synthFollowEntry(t, "e-synth-old", "Keep greenhouse watering notes short.", entry.Persona, entry.KindTrait, false)
	oldE.Status = "merged"
	oldE.MergedInto = "e-synth-succ"
	succE := synthFollowEntry(t, "e-synth-succ", "Keep greenhouse watering notes short.", entry.Persona, entry.KindTrait, true)
	stH.S.Entries[oldE.ID] = oldE
	stH.S.Entries[succE.ID] = succE
	if err := stH.Save(); err != nil {
		t.Fatal(err)
	}

	ev := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-06T10:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     oldE.ID,
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-u-merge", Day: "2026-12-06"},
	})
	if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{ev}); err != nil {
		t.Fatal(err)
	}

	a := &app{
		c:       &curate.Curator{St: stH, Cfg: curate.Config{ClaimsRead: curate.ClaimsReadOn, WireApplicability: true, ResidentBytes: memsrc.ResidentBytes}, Live: &curate.Live{}},
		dataDir: dir,
	}
	a.setHubCapabilities([]string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded})
	a.c.Publish()

	// Path 1: Per-turn standing compilation via production app claims input.
	claimsIn := a.claimsInputForState(stH.S)
	orchSess := settle.SessionFacts{Place: settle.Place{System: settle.SystemPersona, Project: "project-orchard"}, Actor: settle.ActorWorker, Now: today}
	opts := newResidentCompileOptions(today, "", claimsIn)
	opts.UnifiedLineOptions = &exitline.Options{Session: &orchSess}
	orchCands, _ := memsrc.CompileResidentWithOptions(stH.S, nil, memsrc.ResidentBytes, opts)
	for _, c := range orchCands {
		if c.ID == succE.ID {
			t.Fatalf("merged successor %s leaked into user-excluded project-orchard standing list", succE.ID)
		}
	}

	// Path 2: Hub memory.entries wire delivery via production memoryPageCtx.
	res, _, err := a.memoryPageCtx(context.Background(), memsrc.Params{
		Contribution:   memorySourceID,
		Limit:          200,
		ResidentBytes:  memsrc.ResidentBytes,
		AsOfDay:        today,
		WirePlaceIndex: memsrc.BuildWirePlaceIndex(projects, nil, nil, nil),
	})
	if err != nil {
		t.Fatalf("memoryPageCtx: %v", err)
	}
	wantExcl := []settle.WirePlace{{Kind: settle.WirePlaceProject, ID: "project-orchard", Name: "project-orchard"}}
	var found bool
	for _, ent := range res.Entries {
		if ent.ID == succE.ID {
			found = true
			if ent.Where == nil || !slices.Equal(ent.Where.Excluded, wantExcl) {
				t.Fatalf("wire entry %s Where = %+v, want excluded %+v", succE.ID, ent.Where, wantExcl)
			}
		}
	}
	if !found {
		t.Fatalf("successor entry %s missing from wire memory.entries", succE.ID)
	}

	// Path 3: Offline exit-audit recognizes merged entry group and verifies regression.
	auditRep, err := runExitAudit(exitAuditOpts{State: dir, ClaimsRead: curate.ClaimsReadOn, Today: today, ResidentBytes: memsrc.ResidentBytes})
	if err != nil {
		t.Fatalf("runExitAudit: %v", err)
	}
	if len(auditRep.Log.MissingGroups) != 0 || len(auditRep.Regression.Unverifiable) != 0 {
		t.Fatalf("merged entry group must not fail missing/unverifiable: missing=%+v unverifiable=%+v",
			auditRep.Log.MissingGroups, auditRep.Regression.Unverifiable)
	}

	// Offline audit keeps its pre-existing semantics under claims_read=off:
	// direct groups and aliases are still used for regression probes even
	// though runtime off does not read the correction log.
	offAudit, err := runExitAudit(exitAuditOpts{State: dir, ClaimsRead: curate.ClaimsReadOff, Today: today, ResidentBytes: memsrc.ResidentBytes})
	if err != nil {
		t.Fatalf("runExitAudit off: %v", err)
	}
	if len(offAudit.Log.MissingGroups) != 0 || len(offAudit.Regression.Violations) != 0 || len(offAudit.Regression.Unverifiable) != 0 {
		t.Fatalf("off audit must follow the entry merge without missing/violation/unverifiable: missing=%+v violations=%+v unverifiable=%+v",
			offAudit.Log.MissingGroups, offAudit.Regression.Violations, offAudit.Regression.Unverifiable)
	}
}

// TestRuntimeCarrierFollowPerTurnAndMemoryReadEndToEnd exercises both online
// production paths (per-turn standing compilation and hub memory.entries via
// memoryPageCtx) after ledger many-to-one merge, overview exit-class change,
// and overview primary category change, plus claims_read=off/shadow parity.
func TestRuntimeCarrierFollowPerTurnAndMemoryReadEndToEnd(t *testing.T) {
	t.Setenv(curate.ClaimsReadEnv, "")
	t.Setenv(curate.WireApplicabilityEnv, "")
	t.Setenv(curate.OverviewStandingEnv, "")
	memsrc.ClearPagePoolCache()
	const today = "2026-12-07"
	dir := t.TempDir()

	stH, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	projects := []entry.KBProject{{ID: "project-orchard", Name: "Orchard"}}
	stH.S.Exits = &entry.Exits{Projects: projects}
	stH.S.ActiveDays = []string{today}
	eLed := synthFollowEntry(t, "e-synth-led", "Always run valve dry-run checks before opening the greenhouse line.", entry.Interaction, entry.KindRule, false)
	eLedReopen := synthFollowEntry(t, "e-synth-led-reopen", "Check soil moisture gauges before watering beds.", entry.Interaction, entry.KindRule, false)
	eOv1 := synthFollowEntry(t, "e-synth-ov1", "Never assume silence means approval when reviewing greenhouse schedules.", entry.Interaction, entry.KindRule, false)
	eOv2 := synthFollowEntry(t, "e-synth-ov2", "Archive greenhouse pump logs weekly.", entry.Workflow, entry.KindTrait, false)
	stH.S.Entries[eLed.ID] = eLed
	stH.S.Entries[eLedReopen.ID] = eLedReopen
	stH.S.Entries[eOv1.ID] = eOv1
	stH.S.Entries[eOv2.ID] = eOv2
	if err := stH.Save(); err != nil {
		t.Fatal(err)
	}

	// Ledger many-to-one merge: lr-old-a and lr-old-b both merged into live lr-succ.
	// Also lr-old-reopen merged into live lr-reopen where lr-reopen itself later writes applies_here_too.
	ls := ledger.NewState()
	ls.Rules["lr-succ"] = &ledger.LedgerRule{
		ID:                 "lr-succ",
		Kind:               ledger.KindRule,
		Scope:              "global",
		Polarity:           ledger.PolarityCheck,
		Text:               "Always run valve dry-run checks before opening the greenhouse line.",
		Status:             ledger.StatusHard,
		Origin:             ledger.OriginUserAuthored,
		ConfirmedBy:        "user",
		HardReason:         ledger.HardUserConfirmed,
		PermissionPolarity: entry.PermissionRestrictOrVerify,
		EvidenceIDs:        []string{eLed.ID},
		EvidenceCount:      3,
		DistinctDays:       []string{"2026-11-20", "2026-12-01", "2026-12-06"},
		DistinctScenes:     []string{"chats", "agents"},
		FirstSeen:          "2026-11-20",
		LastEvidenceAt:     "2026-12-06",
	}
	ls.Rules["lr-old-a"] = &ledger.LedgerRule{ID: "lr-old-a", Status: ledger.StatusRetired, MergedInto: "lr-succ", EvidenceIDs: []string{eLed.ID}}
	ls.Rules["lr-old-b"] = &ledger.LedgerRule{ID: "lr-old-b", Status: ledger.StatusRetired, MergedInto: "lr-succ", EvidenceIDs: []string{eLed.ID}}
	ls.Rules["lr-reopen"] = &ledger.LedgerRule{
		ID:                 "lr-reopen",
		Kind:               ledger.KindRule,
		Scope:              "global",
		Polarity:           ledger.PolarityCheck,
		Text:               "Check soil moisture gauges before watering beds.",
		Status:             ledger.StatusHard,
		Origin:             ledger.OriginUserAuthored,
		ConfirmedBy:        "user",
		HardReason:         ledger.HardUserConfirmed,
		PermissionPolarity: entry.PermissionRestrictOrVerify,
		EvidenceIDs:        []string{eLedReopen.ID},
		EvidenceCount:      3,
		DistinctDays:       []string{"2026-11-20", "2026-12-01", "2026-12-06"},
		DistinctScenes:     []string{"chats", "agents"},
		FirstSeen:          "2026-11-20",
		LastEvidenceAt:     "2026-12-06",
	}
	ls.Rules["lr-old-reopen"] = &ledger.LedgerRule{ID: "lr-old-reopen", Status: ledger.StatusRetired, MergedInto: "lr-reopen", EvidenceIDs: []string{eLedReopen.ID}}
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatal(err)
	}

	// Overview 1-to-1 transitions:
	// - ov:pat1 now exports as ov:guardrail:pat1 (class_changed from ov:pattern:pat1)
	// - ov:cat1 now exports as ov:cat:greenhouse:cat1 (category_changed from ov:cat:garden:cat1)
	ovH, err := overview.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := ovH.Update(func(s *overview.State) (bool, error) {
		s.Patterns["ov:pat1"] = &overview.Pattern{
			ID:           "ov:pat1",
			Facet:        string(entry.Interaction),
			Kind:         overview.KindPrinciple,
			RuleType:     entry.LedgerKindGuardrail,
			Lifecycle:    overview.Core,
			Text:         "Never assume silence means approval when reviewing greenhouse schedules.",
			EvidenceIDs:  []string{eOv1.ID},
			ScenesCount:  3,
			SourcesCount: 4,
			UniqueQuotes: 3,
			LastEvidence: "2026-12-06",
		}
		s.Patterns["ov:cat1"] = &overview.Pattern{
			ID:           "ov:cat1",
			Facet:        string(entry.Workflow),
			Kind:         overview.KindPrinciple,
			Lifecycle:    overview.Core,
			Text:         "Archive greenhouse pump logs weekly.",
			Categories:   []string{"greenhouse"},
			EvidenceIDs:  []string{eOv2.ID},
			ScenesCount:  3,
			SourcesCount: 4,
			UniqueQuotes: 3,
			LastEvidence: "2026-12-06",
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	// Corrections written on pre-transition IDs:
	// 1. lr-old-a: user excludes project-orchard + reading excludes actor=main
	// 2. lr-old-b: LATER user applies_here_too project-orchard (must NOT override lr-old-a on many-to-one merge)
	// 3. lr-old-reopen: user excludes project-orchard, then lr-reopen ITSELF writes user applies_here_too (successor wins by log order)
	// 4. ov:pattern:pat1: reading excludes actor=main (1-to-1 class_changed MUST inherit)
	// 5. ov:cat:garden:cat1: user excludes project-orchard (1-to-1 category_changed MUST inherit)
	evs := []settle.ApplicabilityLogEvent{
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-06T10:00:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     "lr-old-a",
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-u1", Day: "2026-12-06"},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-06T10:01:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     "lr-old-a",
			Dimension: settle.CorrectionDimensionActor,
			Actor:     settle.ActorMain,
			By:        settle.ApplicabilityByReading,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Ref: "draft/synth-r1", Day: "2026-12-06"},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-06T10:05:00Z",
			Type:      settle.ApplicabilityHereToo,
			Group:     "lr-old-b",
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-u2", Day: "2026-12-06"},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-06T10:05:30Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     "lr-old-reopen",
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-u2a", Day: "2026-12-06"},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-06T10:05:45Z",
			Type:      settle.ApplicabilityHereToo,
			Group:     "lr-reopen",
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-u2b", Day: "2026-12-06"},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-06T10:06:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     "ov:pattern:pat1",
			Dimension: settle.CorrectionDimensionActor,
			Actor:     settle.ActorMain,
			By:        settle.ApplicabilityByReading,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Ref: "draft/synth-r2", Day: "2026-12-06"},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-06T10:07:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     "ov:cat:garden:cat1",
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-u3", Day: "2026-12-06"},
		}),
	}
	if _, _, err := store.AppendApplicabilityCorrections(dir, evs); err != nil {
		t.Fatal(err)
	}

	ledH, err := ledger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	newApp := func(mode string, wireOn bool) *app {
		a := &app{
			c:       &curate.Curator{St: stH, Cfg: curate.Config{ClaimsRead: mode, WireApplicability: wireOn, ResidentBytes: memsrc.ResidentBytes}, Live: &curate.Live{}},
			ov:      ovH,
			led:     ledH,
			dataDir: dir,
		}
		if wireOn {
			a.setHubCapabilities([]string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded})
		}
		a.c.Publish()
		return a
	}

	// claims_read=off and shadow must keep empty CorrectionsVersion and byte-identical output.
	offApp := newApp(curate.ClaimsReadOff, false)
	shadowApp := newApp(curate.ClaimsReadShadow, false)
	offIn := offApp.claimsInputForState(stH.S)
	shadowIn := shadowApp.claimsInputForState(stH.S)
	if offIn.CorrectionsVersion != "" || shadowIn.CorrectionsVersion != "" {
		t.Fatalf("off/shadow must keep empty CorrectionsVersion, got off=%q shadow=%q", offIn.CorrectionsVersion, shadowIn.CorrectionsVersion)
	}
	offRes, _, err := offApp.memoryPageCtx(context.Background(), memsrc.Params{Contribution: memorySourceID, Limit: 200, ResidentBytes: memsrc.ResidentBytes, AsOfDay: today})
	if err != nil {
		t.Fatalf("off memoryPageCtx: %v", err)
	}
	shadowRes, _, err := shadowApp.memoryPageCtx(context.Background(), memsrc.Params{Contribution: memorySourceID, Limit: 200, ResidentBytes: memsrc.ResidentBytes, AsOfDay: today})
	if err != nil {
		t.Fatalf("shadow memoryPageCtx: %v", err)
	}
	offJSON, _ := json.Marshal(offRes)
	shadowJSON, _ := json.Marshal(shadowRes)
	if string(offJSON) != string(shadowJSON) {
		t.Fatalf("off vs shadow memoryPageCtx output diverged:\noff:    %s\nshadow: %s", offJSON, shadowJSON)
	}

	// claims_read=on + wire_applicability=true: test BOTH production paths.
	onApp := newApp(curate.ClaimsReadOn, true)
	claimsIn := onApp.claimsInputForState(stH.S)
	extras := onApp.buildExtrasWithClaims(stH.S, false, today, false, false, onApp.memCacheGeneration(), claimsIn)

	hasCand := func(cs []memsrc.Candidate, id string) bool {
		for _, c := range cs {
			if c.ID == id {
				return true
			}
		}
		return false
	}

	// Path 1: Per-turn standing compilation.
	compileAt := func(sess settle.SessionFacts) []memsrc.Candidate {
		opts := newResidentCompileOptions(today, "", claimsIn)
		opts.UnifiedLineOptions = &exitline.Options{Session: &sess}
		cs, _ := memsrc.CompileResidentWithOptions(stH.S, extras, memsrc.ResidentBytes, opts)
		return cs
	}
	orchCands := compileAt(settle.SessionFacts{Place: settle.Place{System: settle.SystemPersona, Project: "project-orchard"}, Actor: settle.ActorWorker, Now: today})
	if hasCand(orchCands, "lr-succ") {
		t.Fatalf("lr-succ must be hidden in user-excluded project-orchard (predB applies_here_too must NOT override predA exclusion)")
	}
	if !hasCand(orchCands, "lr-reopen") {
		t.Fatalf("lr-reopen must appear in project-orchard (successor own later applies_here_too overrides predecessor exclusion)")
	}
	if !hasCand(orchCands, "ov:guardrail:pat1") {
		t.Fatalf("ov:guardrail:pat1 must appear in worker occasion")
	}
	mainCands := compileAt(settle.SessionFacts{Place: settle.Place{System: settle.SystemPersona}, MainConversation: true, Actor: settle.ActorMain, Now: today})
	if !hasCand(mainCands, "lr-succ") {
		t.Fatalf("lr-succ must appear in main conversation (reading-grade actor exclusion from lr-old-a widens on many-to-one merge)")
	}
	if hasCand(mainCands, "ov:guardrail:pat1") {
		t.Fatalf("ov:guardrail:pat1 must be hidden in main conversation (1-to-1 class_changed inherits reading-grade exclusion)")
	}

	// Path 2: Hub memory.entries via memoryPageCtx.
	memsrc.ClearPagePoolCache()
	wireRes, _, err := onApp.memoryPageCtx(context.Background(), memsrc.Params{
		Contribution:   memorySourceID,
		Limit:          200,
		ResidentBytes:  memsrc.ResidentBytes,
		AsOfDay:        today,
		WirePlaceIndex: memsrc.BuildWirePlaceIndex(projects, nil, nil, nil),
	})
	if err != nil {
		t.Fatalf("on memoryPageCtx: %v", err)
	}
	byID := map[string]memsrc.Entry{}
	for _, ent := range wireRes.Entries {
		byID[ent.ID] = ent
	}
	wantOrchExcl := []settle.WirePlace{{Kind: settle.WirePlaceProject, ID: "project-orchard", Name: "project-orchard"}}
	gotLed, ok := byID["lr-succ"]
	if !ok {
		t.Fatalf("lr-succ missing from wire memoryPageCtx entries")
	}
	if gotLed.Where == nil || !slices.Equal(gotLed.Where.Excluded, wantOrchExcl) {
		t.Fatalf("lr-succ wire Where = %+v, want excluded %+v", gotLed.Where, wantOrchExcl)
	}
	if gotLed.Who != nil && gotLed.Who.Mode == settle.WireModeLimited {
		t.Fatalf("lr-succ wire Who = %+v, must NOT inherit reading-grade actor restriction on merge", gotLed.Who)
	}
	gotCat, ok := byID["ov:cat:greenhouse:cat1"]
	if !ok {
		t.Fatalf("ov:cat:greenhouse:cat1 missing from wire memoryPageCtx entries")
	}
	if gotCat.Where == nil || !slices.Equal(gotCat.Where.Excluded, wantOrchExcl) {
		t.Fatalf("ov:cat:greenhouse:cat1 wire Where = %+v, want excluded %+v", gotCat.Where, wantOrchExcl)
	}
}

// TestAuditTransitionedCarriersDoNotFailMissingGroup verifies that offline
// exit-audit routes chained merged ledger rules, reconciled-merged overview
// patterns, class-changed overview patterns, and non-overlapping retired
// carriers out of hard missing-group/unverifiable failures.
func TestAuditTransitionedCarriersDoNotFailMissingGroup(t *testing.T) {
	const today = "2026-12-07"
	dir := t.TempDir()

	stH, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	stH.S.Exits = &entry.Exits{Projects: []entry.KBProject{{ID: "project-orchard", Name: "Orchard"}}}
	stH.S.ActiveDays = []string{today}
	eLed := synthFollowEntry(t, "e-synth-led", "Always run valve dry-run checks before opening the greenhouse line.", entry.Interaction, entry.KindRule, false)
	eRet := synthFollowEntry(t, "e-synth-ret", "Separate retired rule backing.", entry.Interaction, entry.KindRule, false)
	eOv1 := synthFollowEntry(t, "e-synth-ov1", "Prefer ceramic pots when repotting winter ferns.", entry.Judgement, entry.KindTrait, false)
	eOv2 := synthFollowEntry(t, "e-synth-ov2", "Never assume silence means approval when checking schedules.", entry.Interaction, entry.KindRule, false)
	stH.S.Entries[eLed.ID] = eLed
	stH.S.Entries[eRet.ID] = eRet
	stH.S.Entries[eOv1.ID] = eOv1
	stH.S.Entries[eOv2.ID] = eOv2
	if err := stH.Save(); err != nil {
		t.Fatal(err)
	}

	ls := ledger.NewState()
	ls.Rules["lr-live"] = &ledger.LedgerRule{
		ID:            "lr-live",
		Kind:          ledger.KindRule,
		Scope:         "global",
		Text:          "Always run valve dry-run checks before opening the greenhouse line.",
		Status:        ledger.StatusActive,
		Origin:        ledger.OriginExtracted,
		EvidenceIDs:   []string{eLed.ID},
		EvidenceCount: 2,
	}
	ls.Rules["lr-h1"] = &ledger.LedgerRule{ID: "lr-h1", Status: ledger.StatusRetired, MergedInto: "lr-h2", EvidenceIDs: []string{eLed.ID}}
	ls.Rules["lr-h2"] = &ledger.LedgerRule{ID: "lr-h2", Status: ledger.StatusRetired, MergedInto: "lr-h3", EvidenceIDs: []string{eLed.ID}}
	ls.Rules["lr-h3"] = &ledger.LedgerRule{ID: "lr-h3", Status: ledger.StatusRetired, MergedInto: "lr-live", EvidenceIDs: []string{eLed.ID}}
	ls.Rules["lr-retired-clean"] = &ledger.LedgerRule{ID: "lr-retired-clean", Status: ledger.StatusRetired, EvidenceIDs: []string{eRet.ID}}
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatal(err)
	}

	ovH, err := overview.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := ovH.Update(func(s *overview.State) (bool, error) {
		s.Patterns["ov:pat1"] = &overview.Pattern{
			ID:           "ov:pat1",
			Facet:        string(entry.Judgement),
			Kind:         overview.KindPrinciple,
			Lifecycle:    overview.Core,
			Text:         "Prefer ceramic pots when repotting winter ferns.",
			EvidenceIDs:  []string{eOv1.ID},
			ScenesCount:  3,
			SourcesCount: 4,
			UniqueQuotes: 3,
			LastEvidence: "2026-12-06",
		}
		s.Patterns["ov:reconciled"] = &overview.Pattern{
			ID:          "ov:reconciled",
			Facet:       string(entry.Judgement),
			Kind:        overview.KindPrinciple,
			Lifecycle:   overview.Retired,
			Reason:      "reconciled: merged into ov:pat1",
			EvidenceIDs: []string{eOv1.ID},
		}
		s.Patterns["ov:pat2"] = &overview.Pattern{
			ID:           "ov:pat2",
			Facet:        string(entry.Interaction),
			Kind:         overview.KindPrinciple,
			RuleType:     entry.LedgerKindGuardrail,
			Lifecycle:    overview.Core,
			Text:         "Never assume silence means approval when checking schedules.",
			EvidenceIDs:  []string{eOv2.ID},
			ScenesCount:  3,
			SourcesCount: 4,
			UniqueQuotes: 3,
			LastEvidence: "2026-12-06",
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	evs := []settle.ApplicabilityLogEvent{
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-06T10:00:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     "lr-h1",
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-a1", Day: "2026-12-06"},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-06T10:01:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     "ov:pattern:reconciled",
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
			By:        settle.ApplicabilityByReading,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Ref: "draft/synth-a2", Day: "2026-12-06"},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-06T10:02:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     "ov:pattern:pat2",
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-a3", Day: "2026-12-06"},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-06T10:03:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     "lr-retired-clean",
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-a4", Day: "2026-12-06"},
		}),
	}
	if _, _, err := store.AppendApplicabilityCorrections(dir, evs); err != nil {
		t.Fatal(err)
	}

	rep, err := runExitAudit(exitAuditOpts{State: dir, ClaimsRead: curate.ClaimsReadOn, Today: today, ResidentBytes: memsrc.ResidentBytes})
	if err != nil {
		t.Fatalf("runExitAudit: %v", err)
	}
	if len(rep.Log.MissingGroups) != 0 {
		t.Fatalf("transitioned/retired carriers must not appear in MissingGroups: %+v", rep.Log.MissingGroups)
	}
	if len(rep.Regression.Unverifiable) != 0 {
		t.Fatalf("transitioned/retired carriers must not fail Regression.Unverifiable: %+v", rep.Regression.Unverifiable)
	}
}

// TestApplicabilityImportAutoBackupOnFirstWholeSystem verifies that -apply
// creates a 0600 pre-import backup copy of applicability-corrections.jsonl
// before writing the first whole_system: true (origin="import") line.
func TestApplicabilityImportAutoBackupOnFirstWholeSystem(t *testing.T) {
	fixedImportClock(t)
	dir := buildApplicabilityImportFixture(t)

	// Seed one existing regular correction line before importing whole_system.
	seed := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-06T09:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     "synth-3",
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-seed", Day: "2026-12-06"},
	})
	if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{seed}); err != nil {
		t.Fatal(err)
	}
	preBytes, err := os.ReadFile(store.ApplicabilityCorrectionsPath(dir))
	if err != nil {
		t.Fatal(err)
	}

	in := map[string]any{
		"events": []map[string]any{{
			"label":        "whole-sys",
			"entry":        "synth-60",
			"type":         "not_applicable_here",
			"dimension":    "place",
			"place":        map[string]any{"system": "persona"},
			"whole_system": true,
			"by":           "user",
			"basis":        userBasis("chats/synth-ws-1"),
			"reason":       "explicit whole-system exclusion",
		}},
	}
	if _, err := runApplicabilityImport(applicabilityImportOpts{
		StateDir:   dir,
		ClaimsRead: curate.ClaimsReadOn,
		Apply:      true,
		InputPath:  writeSynthJSON(t, in),
	}); err != nil {
		t.Fatalf("applicability-import whole_system failed: %v", err)
	}

	bakPath := filepath.Join(dir, "applicability-corrections.pre-import.bak.jsonl")
	info, err := os.Stat(bakPath)
	if err != nil {
		t.Fatalf("expected automatic pre-import backup at %s: %v", bakPath, err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("backup perm = %o, want 0600", perm)
	}
	gotBak, err := os.ReadFile(bakPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotBak) != string(preBytes) {
		t.Fatalf("backup bytes mismatch:\nwant: %s\ngot:  %s", preBytes, gotBak)
	}
}

// TestApplicabilityImportBatchSkippedRevokeNote verifies that when a batch -in
// skips a revoke_applicability event because its target is inactive, the import
// report surfaces an explicit note pointing operators to -revoke <id>.
func TestApplicabilityImportBatchSkippedRevokeNote(t *testing.T) {
	fixedImportClock(t)
	dir := buildApplicabilityImportFixture(t)

	ls := ledger.NewState()
	ls.Rules["lr-ret-rev"] = &ledger.LedgerRule{ID: "lr-ret-rev", Status: ledger.StatusRetired, EvidenceIDs: []string{"synth-3"}}
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatal(err)
	}
	seed := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-06T09:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     "lr-ret-rev",
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-ret-seed", Day: "2026-12-06"},
	})
	if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{seed}); err != nil {
		t.Fatal(err)
	}

	in := map[string]any{
		"events": []map[string]any{{
			"label":   "skip-rev",
			"entry":   "lr-ret-rev",
			"type":    "revoke_applicability",
			"revokes": seed.ID,
			"by":      "user",
			"basis":   userBasis("chats/synth-ret-rev"),
			"reason":  "revoke on retired carrier",
		}},
	}
	rep, err := runApplicabilityImport(applicabilityImportOpts{
		StateDir:   dir,
		ClaimsRead: curate.ClaimsReadOn,
		DryRun:     true,
		InputPath:  writeSynthJSON(t, in),
	})
	if err != nil {
		t.Fatalf("runApplicabilityImport: %v", err)
	}
	var hasRevokeNote bool
	for _, note := range rep.Notes {
		if strings.Contains(note, "revoke") && strings.Contains(note, "-revoke") {
			hasRevokeNote = true
			break
		}
	}
	if !hasRevokeNote {
		t.Fatalf("expected explicit note for skipped batch revoke pointing to -revoke, got notes=%+v", rep.Notes)
	}
}

// TestRuntimeCarrierAliasCacheDeterministicAndSingleSnapshot verifies:
//  1. Alias resolution is cached O(1) across repeated requests without rebuilding.
//  2. The alias fingerprint appended to CorrectionsVersion is deterministic across
//     independent app instances and omitted when zero transitions exist or when
//     claims_read is off/shadow.
//  3. Mutating overview mid-request (via onAfterClaimsSnapshot) does not produce
//     split-brain "new overview + old aliases": both alias resolution and extras
//     rendering read from the single pre-captured (ov, led) snapshot pair, and
//     the following request invalidates the cache and serves the transitioned ID
//     with its alias attached.
func TestRuntimeCarrierAliasCacheDeterministicAndSingleSnapshot(t *testing.T) {
	t.Setenv(curate.ClaimsReadEnv, "")
	t.Setenv(curate.WireApplicabilityEnv, "")
	t.Setenv(curate.OverviewStandingEnv, "")
	memsrc.ClearPagePoolCache()
	const today = "2026-12-07"
	dir := t.TempDir()

	stH, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	projects := []entry.KBProject{{ID: "project-orchard", Name: "Orchard"}}
	stH.S.Exits = &entry.Exits{Projects: projects}
	stH.S.ActiveDays = []string{today}
	eOv := synthFollowEntry(t, "e-synth-snap", "Never assume silence means approval when reviewing schedules.", entry.Interaction, entry.KindRule, false)
	stH.S.Entries[eOv.ID] = eOv
	if err := stH.Save(); err != nil {
		t.Fatal(err)
	}

	ovH, err := overview.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := ovH.Update(func(s *overview.State) (bool, error) {
		s.Patterns["ov:pat1"] = &overview.Pattern{
			ID:           "ov:pat1",
			Facet:        string(entry.Interaction),
			Kind:         overview.KindPrinciple,
			Lifecycle:    overview.Core,
			Text:         "Never assume silence means approval when reviewing schedules.",
			EvidenceIDs:  []string{eOv.ID},
			ScenesCount:  3,
			SourcesCount: 4,
			UniqueQuotes: 3,
			LastEvidence: "2026-12-06",
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	// Correction recorded on active ov:pattern:pat1 (zero transitions initially).
	ev := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-06T10:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     "ov:pattern:pat1",
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-snap", Day: "2026-12-06"},
	})
	if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{ev}); err != nil {
		t.Fatal(err)
	}

	a := &app{
		c:       &curate.Curator{St: stH, Cfg: curate.Config{ClaimsRead: curate.ClaimsReadOn, WireApplicability: true, ResidentBytes: memsrc.ResidentBytes}, Live: &curate.Live{}},
		ov:      ovH,
		dataDir: dir,
	}
	a.setHubCapabilities([]string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded})
	a.c.Publish()

	// Zero transitions: CorrectionsVersion has no "|ca:" suffix and matches bare buildSharedClaimsInput.
	bareIn := buildSharedClaimsInput(stH.S, dir, curate.ClaimsReadOn, nil, nil, false)
	initIn := a.claimsInputForState(stH.S)
	if strings.Contains(initIn.CorrectionsVersion, "|ca:") || initIn.CorrectionsVersion != bareIn.CorrectionsVersion {
		t.Fatalf("zero-transition CorrectionsVersion = %q, want bare %q", initIn.CorrectionsVersion, bareIn.CorrectionsVersion)
	}
	if initIn.Source.CarrierAliases != nil {
		t.Fatalf("zero-transition CarrierAliases = %+v, want nil", initIn.Source.CarrierAliases)
	}
	if a.memCache.aliasBuilds != 1 {
		t.Fatalf("aliasBuilds after first call = %d, want 1", a.memCache.aliasBuilds)
	}
	// Second call on identical snapshots hits cache without rebuilding.
	_ = a.claimsInputForState(stH.S)
	if a.memCache.aliasBuilds != 1 {
		t.Fatalf("aliasBuilds after cached hit = %d, want 1", a.memCache.aliasBuilds)
	}

	// Single-snapshot consistency: mutate ovH to guardrail mid-request right after claims snapshot.
	mutated := false
	a.onAfterClaimsSnapshot = func() {
		if mutated {
			return
		}
		mutated = true
		if err := ovH.Update(func(s *overview.State) (bool, error) {
			s.Patterns["ov:pat1"].RuleType = entry.LedgerKindGuardrail
			return true, nil
		}); err != nil {
			t.Errorf("mid-request ovH.Update: %v", err)
		}
	}
	wantExcl := []settle.WirePlace{{Kind: settle.WirePlaceProject, ID: "project-orchard", Name: "project-orchard"}}
	res1, _, err := a.memoryPageCtx(context.Background(), memsrc.Params{
		Contribution:   memorySourceID,
		Limit:          200,
		ResidentBytes:  memsrc.ResidentBytes,
		AsOfDay:        today,
		WirePlaceIndex: memsrc.BuildWirePlaceIndex(projects, nil, nil, nil),
	})
	if err != nil {
		t.Fatalf("mid-mutation memoryPageCtx: %v", err)
	}
	// Request 1 must consistently serve the pre-mutation ov:pattern:pat1 (NOT split-brain ov:guardrail:pat1 without alias).
	var sawOld, sawNew bool
	for _, ent := range res1.Entries {
		if ent.ID == "ov:pattern:pat1" {
			sawOld = true
			if ent.Where == nil || !slices.Equal(ent.Where.Excluded, wantExcl) {
				t.Fatalf("request 1 ov:pattern:pat1 Where = %+v, want excluded %+v", ent.Where, wantExcl)
			}
		}
		if ent.ID == "ov:guardrail:pat1" {
			sawNew = true
		}
	}
	if !sawOld || sawNew {
		t.Fatalf("request 1 must serve consistent pre-mutation snapshot (sawOld=%v sawNew=%v)", sawOld, sawNew)
	}
	buildsAfterRes1 := a.memCache.aliasBuilds

	// Request 2 sees the new ovH snapshot, invalidates alias cache, appends deterministic |ca:<fp>,
	// and delivers ov:guardrail:pat1 with its inherited exclusion intact.
	a.onAfterClaimsSnapshot = nil
	res2, _, err := a.memoryPageCtx(context.Background(), memsrc.Params{
		Contribution:   memorySourceID,
		Limit:          200,
		ResidentBytes:  memsrc.ResidentBytes,
		AsOfDay:        today,
		WirePlaceIndex: memsrc.BuildWirePlaceIndex(projects, nil, nil, nil),
	})
	if err != nil {
		t.Fatalf("post-mutation memoryPageCtx: %v", err)
	}
	var gotNew memsrc.Entry
	var foundNew bool
	for _, ent := range res2.Entries {
		if ent.ID == "ov:guardrail:pat1" {
			gotNew = ent
			foundNew = true
		}
	}
	if !foundNew {
		t.Fatalf("request 2 missing transitioned ov:guardrail:pat1")
	}
	if gotNew.Where == nil || !slices.Equal(gotNew.Where.Excluded, wantExcl) {
		t.Fatalf("request 2 ov:guardrail:pat1 Where = %+v, want excluded %+v", gotNew.Where, wantExcl)
	}
	if a.memCache.aliasBuilds != buildsAfterRes1+1 {
		t.Fatalf("aliasBuilds after ov transition = %d, want %d", a.memCache.aliasBuilds, buildsAfterRes1+1)
	}
	// Request 3 on the same post-transition snapshots must hit the alias cache (no rebuild).
	if _, _, err := a.memoryPageCtx(context.Background(), memsrc.Params{
		Contribution:   memorySourceID,
		Limit:          200,
		ResidentBytes:  memsrc.ResidentBytes,
		AsOfDay:        today,
		WirePlaceIndex: memsrc.BuildWirePlaceIndex(projects, nil, nil, nil),
	}); err != nil {
		t.Fatalf("cached post-mutation memoryPageCtx: %v", err)
	}
	if a.memCache.aliasBuilds != buildsAfterRes1+1 {
		t.Fatalf("aliasBuilds after cached post-transition read = %d, want %d", a.memCache.aliasBuilds, buildsAfterRes1+1)
	}

	// Determinism across fresh app instances.
	inA := a.claimsInputForState(stH.S)
	if !strings.Contains(inA.CorrectionsVersion, "|ca:") {
		t.Fatalf("transitioned CorrectionsVersion = %q, want |ca:<fp> suffix", inA.CorrectionsVersion)
	}
	b := &app{
		c:       &curate.Curator{St: stH, Cfg: curate.Config{ClaimsRead: curate.ClaimsReadOn, ResidentBytes: memsrc.ResidentBytes}, Live: &curate.Live{}},
		ov:      ovH,
		dataDir: dir,
	}
	b.c.Publish()
	inB := b.claimsInputForState(stH.S)
	if inA.CorrectionsVersion != inB.CorrectionsVersion {
		t.Fatalf("alias fingerprint not deterministic across apps: A=%q B=%q", inA.CorrectionsVersion, inB.CorrectionsVersion)
	}

	// claims_read=off and shadow must keep aliasBuilds=0 and empty CorrectionsVersion.
	for _, mode := range []string{curate.ClaimsReadOff, curate.ClaimsReadShadow} {
		other := &app{
			c:       &curate.Curator{St: stH, Cfg: curate.Config{ClaimsRead: mode, ResidentBytes: memsrc.ResidentBytes}, Live: &curate.Live{}},
			ov:      ovH,
			dataDir: dir,
		}
		other.c.Publish()
		in := other.claimsInputForState(stH.S)
		if in.CorrectionsVersion != "" || in.Source.CarrierAliases != nil || other.memCache.aliasBuilds != 0 {
			t.Fatalf("mode=%s must skip alias work: ver=%q aliases=%+v builds=%d", mode, in.CorrectionsVersion, in.Source.CarrierAliases, other.memCache.aliasBuilds)
		}
	}
}

// TestApplicabilityStripImportCLIEndToEnd exercises runApplicabilityStrip
// preview and -apply end-to-end against a real applicability-import batch
// containing whole_system: true lines plus regular non-import lines.
func TestApplicabilityStripImportCLIEndToEnd(t *testing.T) {
	fixedImportClock(t)
	dir := buildApplicabilityImportFixture(t)

	reg := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-06T09:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     "synth-3",
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-reg", Day: "2026-12-06"},
	})
	if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{reg}); err != nil {
		t.Fatal(err)
	}
	in := map[string]any{
		"events": []map[string]any{{
			"label":        "ws-u",
			"entry":        "synth-60",
			"type":         "not_applicable_here",
			"dimension":    "place",
			"place":        map[string]any{"system": "persona"},
			"whole_system": true,
			"by":           "user",
			"basis":        userBasis("chats/synth-ws-cli"),
			"reason":       "explicit whole-system exclusion",
		}},
	}
	impRep, err := runApplicabilityImport(applicabilityImportOpts{
		StateDir:   dir,
		ClaimsRead: curate.ClaimsReadOn,
		Apply:      true,
		InputPath:  writeSynthJSON(t, in),
	})
	if err != nil {
		t.Fatalf("runApplicabilityImport: %v", err)
	}
	if impRep.BackupPath == "" {
		t.Fatalf("expected BackupPath populated on first whole_system import")
	}

	if _, err := runApplicabilityStrip(applicabilityStripOpts{StateDir: dir, Apply: true, DryRun: true}); err == nil {
		t.Fatalf("expected error when both -apply and -dry-run are passed")
	}
	preview, err := runApplicabilityStrip(applicabilityStripOpts{StateDir: dir})
	if err != nil {
		t.Fatalf("runApplicabilityStrip preview: %v", err)
	}
	if preview.Mode != "dry_run" || preview.StrippedTotal != 1 || preview.StrippedUserByGroup["synth-60"] != 1 || preview.Warning == "" {
		t.Fatalf("unexpected strip preview: %+v", preview)
	}
	applied, err := runApplicabilityStrip(applicabilityStripOpts{StateDir: dir, Apply: true})
	if err != nil {
		t.Fatalf("runApplicabilityStrip apply: %v", err)
	}
	if applied.Mode != "apply" || applied.KeptLines != 1 || applied.StrippedTotal != 1 {
		t.Fatalf("unexpected strip apply report: %+v", applied)
	}
	evs, issues, ok, err := store.LoadApplicabilityCorrectionsStrict(dir)
	if err != nil || !ok || len(issues) != 0 || len(evs) != 1 || evs[0].ID != reg.ID {
		t.Fatalf("post-strip log = ok:%v issues:%+v evs:%+v err:%v", ok, issues, evs, err)
	}
}
