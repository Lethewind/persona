package main

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestExitAuditWireApplicability_ClearsPagePoolCache(t *testing.T) {
	memsrc.ClearPagePoolCache()
	const asOf = "2026-12-12"
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"synth-pool-1": {
				ID: "synth-pool-1", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
				Status: entry.Stable, Origin: entry.SelfReport,
				Text: "Always run synthetic preflight checks before release", First: "2026-11-01", Last: asOf, Count: 3,
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/synth-pool-1", Day: asOf,
					Who: entry.WhoSelf, Role: "user",
					SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
				}},
			},
		},
		ActiveDays: []string{"2026-12-11", asOf},
	}
	claimsIn := buildSharedClaimsInputFromLog(st, curate.ClaimsReadOn, nil, []string{"main"}, nil)
	hubCaps, err := parseExitAuditWireHubCaps(exitAuditDefaultWireHubCaps)
	if err != nil {
		t.Fatal(err)
	}
	assumptions, audit := exitAuditWireApplicabilityWithOptions(
		st, nil, asOf, memsrc.ApplicabilityMaxResidentBytes, memsrc.StandingProfileApplicability,
		true, false, claimsIn, hubCaps, nil, nil,
	)
	if assumptions == nil || audit == nil {
		t.Fatalf("expected non-nil wire assumptions and audit, got (%+v, %+v)", assumptions, audit)
	}
	poolRet, standRet, skelRet := memsrc.CacheRetained()
	if poolRet || standRet || skelRet {
		t.Fatalf("expected ClearPagePoolCache after exitAuditWireApplicabilityWithOptions, got retained=(%v,%v,%v)", poolRet, standRet, skelRet)
	}
}

func TestExitAuditEntries_NoColdStoreReusesStateMap(t *testing.T) {
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"synth-nocold-1": {ID: "synth-nocold-1", Facet: entry.Workflow, Status: entry.Stable, Text: "Synthetic hot rule"},
		},
	}
	if st.HasColdStore() {
		t.Fatal("precondition: expected no cold store")
	}
	got := exitAuditEntriesWithLookup(st, nil, nil, nil, nil)
	if reflect.ValueOf(got).Pointer() != reflect.ValueOf(st.Entries).Pointer() {
		t.Fatal("expected exitAuditEntriesWithLookup without cold store to reuse st.Entries without copying")
	}
}

func TestWireUnavailableDropAudit_SinglePassParityWithFullScan(t *testing.T) {
	if exitAuditClaimsReadCacheMaxEntries > 4096 || exitAuditClaimsReadCacheMaxEntries < 1024 {
		t.Fatalf("exitAuditClaimsReadCacheMaxEntries = %d, want in [1024, 4096]", exitAuditClaimsReadCacheMaxEntries)
	}
	const asOf = "2026-12-12"
	mainCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}

	eOk := &entry.Entry{
		ID: "wu-ok-1", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.SelfReport, Text: "Synthetic rule keep output compact",
		First: "2026-11-01", Last: asOf, Count: 2,
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/wu-ok-1", Day: asOf, Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman}},
	}
	eOk.Claims = buildRootApplicabilityClaims(t, eOk, entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true}, mainCoord, asOf)

	eExp := &entry.Entry{
		ID: "wu-exp-1", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.SelfReport, Text: "Synthetic temporary freeze window",
		First: "2026-11-01", Last: "2026-11-05", Count: 2,
		Vt:       &entry.ValidTime{F: "2026-11-01", T: "2026-12-01"},
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/wu-exp-1", Day: "2026-11-05", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman}},
	}
	eExp.Claims = buildRootApplicabilityClaims(t, eExp, entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, T: &entry.ClaimTime{F: "2026-11-01", U: "2026-12-01"}, D: true}, mainCoord, "2026-11-05")

	eExclAll := &entry.Entry{
		ID: "wu-nosend-1", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.SelfReport, Text: "Synthetic rule excluded everywhere",
		First: "2026-11-01", Last: asOf, Count: 2,
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/wu-nosend-1", Day: asOf, Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman}},
	}
	eExclAll.Claims = buildRootApplicabilityClaims(t, eExclAll, entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true}, mainCoord, asOf)

	ePartial := &entry.Entry{
		ID: "wu-partial-1", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.SelfReport, Text: "Synthetic rule excluded in project-harbor",
		First: "2026-11-01", Last: asOf, Count: 2,
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/wu-partial-1", Day: asOf, Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman}},
	}
	ePartial.Claims = buildRootApplicabilityClaims(t, ePartial, entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true}, mainCoord, asOf)

	eRetired := &entry.Entry{
		ID: "wu-retired-1", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Retired, Origin: entry.SelfReport, Text: "Synthetic retired entry",
		First: "2026-10-01", Last: "2026-10-02", Count: 1,
	}

	st := &store.State{
		Entries: map[string]*entry.Entry{
			eOk.ID:      eOk,
			eExp.ID:     eExp,
			eExclAll.ID: eExclAll,
			ePartial.ID: ePartial,
			eRetired.ID: eRetired,
		},
		ActiveDays: []string{"2026-12-11", asOf},
		Exits: &entry.Exits{
			Projects: []entry.KBProject{{ID: "project-harbor", Name: "Harbor"}},
		},
	}

	corrLog := []settle.ApplicabilityLogEvent{
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-05T00:00:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     eExclAll.ID,
			Dimension: settle.CorrectionDimensionPlace,
			All:       true,
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/c1", Day: "2026-12-05", N: 1},
		}),
		settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
			At:        "2026-12-05T00:00:00Z",
			Type:      settle.ApplicabilityNotHere,
			Group:     ePartial.ID,
			Dimension: settle.CorrectionDimensionPlace,
			Place:     &settle.Place{System: settle.SystemPersona, Project: "project-harbor"},
			By:        settle.ApplicabilityByUser,
			Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/c2", Day: "2026-12-05", N: 1},
		}),
	}
	claimsIn := buildSharedClaimsInputFromLog(st, curate.ClaimsReadOn, corrLog, []string{"main"}, nil)
	extras := []memsrc.Extra{
		{
			Entry:    memsrc.Entry{ID: "ov:wu-extra-1", Text: "Synthetic overview carrier"},
			Evidence: []string{ePartial.ID},
		},
		{
			LedgerItems: []entry.ResidentLedgerItem{{
				ID: "lr-wu-ledger-1", Text: "Synthetic ledger carrier", CoveredIDs: []string{eExclAll.ID},
			}},
		},
	}

	wantTotal, wantByReason, wantIDs := memsrc.AuditWireUnavailableDrops(st, extras, asOf, claimsIn.Source)

	wuAudit := memsrc.NewWireUnavailableDropAudit(st, asOf, claimsIn.Source)
	_ = curate.AuditClaimsState(st, corrLog, curate.ClaimsAuditOptions{
		Now:              asOf,
		MainSpaceNames:   claimsIn.Base.MainSpaceNames,
		GroupOf:          claimsIn.Source.GroupOf,
		ClaimsSource:     claimsIn.Source,
		OnEntryEvaluated: wuAudit.RecordEntry,
	})
	gotTotal, gotByReason, gotIDs := wuAudit.FinishExtras(extras)

	if gotTotal != wantTotal || !reflect.DeepEqual(gotByReason, wantByReason) || !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("single-pass WireUnavailableDropAudit diverged:\ngot:  total=%d byReason=%+v ids=%v\nwant: total=%d byReason=%+v ids=%v",
			gotTotal, gotByReason, gotIDs, wantTotal, wantByReason, wantIDs)
	}
	if gotTotal < 5 {
		t.Fatalf("expected >=5 wire-unavailable drops across entries+extras+ledger, got %d (%v)", gotTotal, gotIDs)
	}
}

func TestWireUnavailableDropAudit_EnforcesFalseFoldAssumption(t *testing.T) {
	const asOf = "2026-12-12"
	mainCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}
	e := &entry.Entry{
		ID: "wu-hub-contract", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.SelfReport, Text: "Synthetic rule for fold assumption checks",
		First: "2026-11-01", Last: asOf, Count: 2,
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/wu-hub-contract", Day: asOf,
			Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
		}},
	}
	e.Claims = buildRootApplicabilityClaims(t, e, entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true}, mainCoord, asOf)
	st := &store.State{
		Entries:    map[string]*entry.Entry{e.ID: e},
		ActiveDays: []string{"2026-12-11", asOf},
	}
	claimsIn := buildSharedClaimsInputFromLog(st, curate.ClaimsReadOn, nil, []string{"main"}, nil)

	run := func(hubReincluded bool) (int, map[string]int) {
		t.Helper()
		wuAudit := memsrc.NewWireUnavailableDropAudit(st, asOf, claimsIn.Source)
		evaluated := 0
		_ = curate.AuditClaimsState(st, nil, curate.ClaimsAuditOptions{
			Now:            asOf,
			MainSpaceNames: claimsIn.Base.MainSpaceNames,
			GroupOf:        claimsIn.Source.GroupOf,
			ClaimsSource:   claimsIn.Source,
			HubReincluded:  hubReincluded,
			OnEntryEvaluated: func(entry *entry.Entry, reading settle.ClaimsReading, ownCorr []settle.ClaimsCorrection, w settle.WireApplicability, gotHub bool, hasPartial bool, partialReason string) {
				evaluated++
				if gotHub != hubReincluded {
					t.Fatalf("callback hubReincluded = %v, want %v", gotHub, hubReincluded)
				}
				// Poison the supplied fold. A consumer tied to the false assumption
				// must ignore it and refold when the primary pass used true.
				w.NoSend = true
				w.NoSendReason = "synthetic_untrusted_fold"
				wuAudit.RecordEntry(entry, reading, ownCorr, w, gotHub, hasPartial, partialReason)
			},
		})
		if evaluated != 1 {
			t.Fatalf("evaluated = %d, want 1", evaluated)
		}
		total, byReason, _ := wuAudit.FinishExtras(nil)
		return total, byReason
	}

	if total, byReason := run(true); total != 0 {
		t.Fatalf("true primary fold must be refolded as false before drop accounting: total=%d reasons=%+v", total, byReason)
	}
	if total, byReason := run(false); total != 1 || byReason["synthetic_untrusted_fold"] != 1 {
		t.Fatalf("false primary fold must be consumed directly: total=%d reasons=%+v", total, byReason)
	}
}

func TestReviewBundle_ApplicabilityProfileExitTraceAlignedAndLegacyUnchanged(t *testing.T) {
	memsrc.ClearPagePoolCache()
	t.Setenv(curate.ClaimsReadEnv, curate.ClaimsReadOff)

	const asOf = "2026-12-12"
	const sharedBody = "Always run synthetic smoke tests before tagging releases"
	const secretSentinel = "SYNTH_SECRET_BODY_TRACE_CHECK"
	dir := t.TempDir()
	stH, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	stH.Lock()
	stH.S.ActiveDays = []string{"2026-12-11", asOf}
	stH.S.Digests["chats/synth-dig@2026-12-11"] = &store.Digest{Key: "k1", Chat: "chats/synth-dig", Day: "2026-12-11"}
	stH.S.Entries["rb-ev-1"] = &entry.Entry{
		ID: "rb-ev-1", Facet: entry.Interaction, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.SelfReport,
		Text: sharedBody + " " + secretSentinel, First: "2026-11-01", Last: asOf, Count: 4,
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/rb-ev-1", Day: asOf,
			Who: entry.WhoSelf, Role: "user",
			SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
		}},
	}
	if err := stH.Save(); err != nil {
		stH.Unlock()
		t.Fatal(err)
	}
	stH.Unlock()
	if err := stH.Close(); err != nil {
		t.Fatal(err)
	}

	ls := ledger.NewState()
	ls.Rules["lr-rb-primary"] = &ledger.LedgerRule{
		ID: "lr-rb-primary", Kind: ledger.KindRule, Scope: "global",
		Text: sharedBody, Status: ledger.StatusHard, Origin: ledger.OriginSeedConfirmed,
		ConfirmedBy: "seed", HardReason: "seed_hard",
		EvidenceIDs: []string{"rb-ev-1"}, EvidenceCount: 4, LastEvidenceAt: asOf,
	}
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatal(err)
	}

	ovH, err := overview.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := ovH.Update(func(s *overview.State) (bool, error) {
		s.Patterns["ov:rb-dup-contract"] = &overview.Pattern{
			ID: "ov:rb-dup-contract", Facet: string(entry.Interaction), Kind: overview.KindContract,
			Lifecycle: overview.Core, Text: sharedBody, EvidenceIDs: []string{"rb-ev-1"},
			ScenesCount: 3, UniqueQuotes: 3,
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	readTraceLines := func(path string) []ExitTraceIDLine {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if strings.Contains(string(raw), secretSentinel) || strings.Contains(string(raw), sharedBody) {
			t.Fatalf("trace file %s leaked raw body text", path)
		}
		var out []ExitTraceIDLine
		sc := bufio.NewScanner(strings.NewReader(string(raw)))
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var item ExitTraceIDLine
			if err := json.Unmarshal([]byte(line), &item); err != nil {
				t.Fatalf("decode trace line %q: %v", line, err)
			}
			out = append(out, item)
		}
		return out
	}

	// 1. Legacy profile review-bundle remains unchanged and uses legacy slot tags.
	outLegacy := filepath.Join(t.TempDir(), "legacy")
	if _, err := generateReviewBundleWithProfile(dir, outLegacy, "en", 4096, asOf, "", "off", memsrc.StandingProfileLegacy); err != nil {
		t.Fatalf("legacy review-bundle: %v", err)
	}
	legacyLines := readTraceLines(filepath.Join(outLegacy, exitTraceIDsFile))
	if len(legacyLines) == 0 {
		t.Fatal("expected non-empty legacy exit-trace-ids.jsonl")
	}
	for _, l := range legacyLines {
		if l.Slot == memsrc.ApplicabilitySlot {
			t.Fatalf("legacy review-bundle trace must not use applicability slot: %+v", l)
		}
	}

	// 2. Applicability profile review-bundle uses applicability slot and records absorbed duplicate.
	outApp := filepath.Join(t.TempDir(), "app")
	if _, err := generateReviewBundleWithProfile(dir, outApp, "en", memsrc.ApplicabilityMaxResidentBytes, asOf, "", "off", memsrc.StandingProfileApplicability); err != nil {
		t.Fatalf("applicability review-bundle: %v", err)
	}
	appLines := readTraceLines(filepath.Join(outApp, exitTraceIDsFile))
	byID := map[string]ExitTraceIDLine{}
	for _, l := range appLines {
		byID[l.ID] = l
	}
	prim, ok := byID["lr-rb-primary"]
	if !ok || prim.Disposition != entry.ExitDispStanding || prim.Slot != memsrc.ApplicabilitySlot {
		t.Fatalf("applicability trace primary = %+v (ok=%v), want standing with slot=%s", prim, ok, memsrc.ApplicabilitySlot)
	}
	absorbed, ok := byID["ov:pattern:rb-dup-contract"]
	if !ok || absorbed.Disposition != entry.ExitDispCoveredByStanding || absorbed.CoveredBy != "lr-rb-primary" {
		t.Fatalf("applicability trace absorbed = %+v (ok=%v), want covered_by_standing covered_by=lr-rb-primary", absorbed, ok)
	}

	// 3. exit-audit -trace-out writes the same text-free JSONL format.
	traceOutPath := filepath.Join(t.TempDir(), "audit-trace.jsonl")
	rep, _, err := runExitAuditWithProbe(exitAuditOpts{
		State:       dir,
		ClaimsRead:  curate.ClaimsReadOn,
		Today:       asOf,
		Lang:        "en",
		List:        memsrc.StandingProfileApplicability,
		WireHubCaps: exitAuditDefaultWireHubCaps,
		TraceOut:    traceOutPath,
	})
	if err != nil {
		t.Fatalf("runExitAuditWithProbe(-trace-out): %v", err)
	}
	if rep == nil {
		t.Fatal("expected non-nil exit-audit report")
	}
	auditLines := readTraceLines(traceOutPath)
	traceInfo, err := os.Stat(traceOutPath)
	if err != nil {
		t.Fatalf("stat trace output: %v", err)
	}
	if perm := traceInfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("trace output mode = %04o, want 0600", perm)
	}
	auditByID := map[string]ExitTraceIDLine{}
	for _, l := range auditLines {
		auditByID[l.ID] = l
	}
	if got := auditByID["lr-rb-primary"]; got.Disposition != entry.ExitDispStanding || got.Slot != memsrc.ApplicabilitySlot {
		t.Fatalf("exit-audit -trace-out primary = %+v, want standing with slot=%s", got, memsrc.ApplicabilitySlot)
	}
	if got := auditByID["ov:pattern:rb-dup-contract"]; got.Disposition != entry.ExitDispCoveredByStanding || got.CoveredBy != "lr-rb-primary" {
		t.Fatalf("exit-audit -trace-out absorbed = %+v, want covered_by_standing covered_by=lr-rb-primary", got)
	}
}

func TestProbeYieldedRecall_FollowsMergedIntoAndReportsMissedByReason(t *testing.T) {
	const asOf = "2026-12-12"
	const secretText = "SYNTH_PROBE_SECRET_NEVER_LEAK"

	st := &store.State{
		Entries:    map[string]*entry.Entry{},
		ActiveDays: []string{"2026-12-11", asOf},
		Onboarding: &entry.Onboarding{Use: entry.Work},
	}

	// 1. Merged backing chain: ov:merged-hit -> old-merged-1 -> old-merged-2 -> live-merged-target.
	st.Entries["live-merged-target"] = &entry.Entry{
		ID: "live-merged-target", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.SelfReport,
		Text:  "Always validate ceramic kiln thermometer calibration before firing",
		First: "2026-11-01", Last: asOf, Count: 3,
	}
	st.Entries["old-merged-1"] = &entry.Entry{
		ID: "old-merged-1", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.SelfReport,
		Text: "Superseded kiln calibration wording", MergedInto: "old-merged-2",
		First: "2026-10-01", Last: "2026-10-05", Count: 1,
	}
	st.Entries["old-merged-2"] = &entry.Entry{
		ID: "old-merged-2", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.SelfReport,
		Text: "Intermediate superseded kiln calibration wording", MergedInto: "live-merged-target",
		First: "2026-10-06", Last: "2026-10-10", Count: 1,
	}

	// 2. Category-gated entry (blocked under default Categories=nil probe).
	st.Entries["miss-cat"] = &entry.Entry{
		ID: "miss-cat", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.SelfReport, Categories: []entry.Category{{Name: entry.CatHealth, By: entry.ByModel}},
		Text:  "Category gated synthetic reminder " + secretText,
		First: "2026-11-01", Last: asOf, Count: 2,
	}

	// 3. Ephemeral expired entry (>= 14 days old).
	st.Entries["miss-ephem"] = &entry.Entry{
		ID: "miss-ephem", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.SelfReport, MemoryClassV06: entry.ClassEphemeral,
		Text:  "Temporary conference badge pickup " + secretText,
		First: "2026-11-01", Last: "2026-11-10", Count: 1,
	}

	// 4. Private people inferred entry.
	st.Entries["miss-private"] = &entry.Entry{
		ID: "miss-private", Facet: entry.People, Part: entry.PartInferred, Inferred: true,
		Status: entry.Stable, Origin: entry.Behavior,
		Text:  "Inferred collaboration style note " + secretText,
		First: "2026-11-01", Last: asOf, Count: 2,
	}

	// 5. Work-only life domain entry.
	st.Entries["miss-life"] = &entry.Entry{
		ID: "miss-life", Facet: entry.Workflow, Domain: entry.Life,
		Status: entry.Stable, Origin: entry.SelfReport,
		Text:  "Weekend botanical garden watering checklist " + secretText,
		First: "2026-11-01", Last: asOf, Count: 2,
	}

	// 6. Weak relation entry filtered by the shared recall admission gate.
	st.Entries["miss-weak"] = &entry.Entry{
		ID: "miss-weak", Facet: entry.World, Predicate: "about",
		Status: entry.Stable, Origin: entry.SelfReport,
		Text:  "Synthetic weak relation note " + secretText,
		First: "2026-11-01", Last: asOf, Count: 1,
	}

	// 7. Merge cycle must terminate without resolving to a live survivor.
	st.Entries["cycle-a"] = &entry.Entry{
		ID: "cycle-a", Facet: entry.Workflow, Status: entry.Stable, MergedInto: "cycle-b",
		Text: "Synthetic merge cycle A", First: "2026-10-01", Last: "2026-10-02", Count: 1,
	}
	st.Entries["cycle-b"] = &entry.Entry{
		ID: "cycle-b", Facet: entry.Workflow, Status: entry.Stable, MergedInto: "cycle-a",
		Text: "Synthetic merge cycle B", First: "2026-10-01", Last: "2026-10-02", Count: 1,
	}

	// 8. Multi-hop merge chain ending at a category-gated survivor.
	st.Entries["old-cat-1"] = &entry.Entry{
		ID: "old-cat-1", Facet: entry.Workflow, Status: entry.Stable, MergedInto: "old-cat-2",
		Text: "Superseded category wording one", First: "2026-10-01", Last: "2026-10-02", Count: 1,
	}
	st.Entries["old-cat-2"] = &entry.Entry{
		ID: "old-cat-2", Facet: entry.Workflow, Status: entry.Stable, MergedInto: "miss-cat",
		Text: "Superseded category wording two", First: "2026-10-03", Last: "2026-10-04", Count: 1,
	}

	ov := &overview.State{
		Patterns: map[string]*overview.Pattern{
			"ov:pattern:merged-hit": {
				ID: "ov:pattern:merged-hit", Facet: string(entry.Workflow), Kind: overview.KindContract,
				Lifecycle: overview.Core, Text: "Kiln thermometer calibration rule",
				EvidenceIDs: []string{"old-merged-1"},
			},
			"ov:pattern:dead-backing": {
				ID: "ov:pattern:dead-backing", Facet: string(entry.Workflow), Kind: overview.KindContract,
				Lifecycle: overview.Core, Text: "Orphan overview rule",
				EvidenceIDs: []string{"nonexistent-entry-id"},
			},
			"ov:pattern:merge-cycle": {
				ID: "ov:pattern:merge-cycle", Facet: string(entry.Workflow), Kind: overview.KindContract,
				Lifecycle: overview.Core, Text: "Cyclic merge overview rule",
				EvidenceIDs: []string{"cycle-a"},
			},
			"ov:pattern:merged-category": {
				ID: "ov:pattern:merged-category", Facet: string(entry.Workflow), Kind: overview.KindContract,
				Lifecycle: overview.Core, Text: "Category-gated merged overview rule",
				EvidenceIDs: []string{"old-cat-1"},
			},
		},
	}

	ys := &memsrc.StandingYieldStats{
		NoEvidenceHere: 9,
		YieldedIDsByTier: map[string][]string{
			memsrc.YieldTierNoEvidenceHere: {
				"ov:pattern:merged-hit",
				"ov:pattern:dead-backing",
				"ov:pattern:merge-cycle",
				"ov:pattern:merged-category",
				"miss-cat",
				"miss-ephem",
				"miss-private",
				"miss-life",
				"miss-weak",
			},
		},
	}

	probe := probeYieldedRecall(st, offlineExitSources{Overview: ov}, sharedClaimsInput{}, asOf, ys)
	if probe.Probed != 9 || probe.Hit != 1 {
		t.Fatalf("probe = %+v, want probed=9 hit=1 (merged-hit)", probe)
	}
	wantMissed := []string{
		"miss-cat", "miss-ephem", "miss-life", "miss-private", "miss-weak",
		"ov:pattern:dead-backing", "ov:pattern:merge-cycle", "ov:pattern:merged-category",
	}
	if !slices.Equal(probe.MissedIDs, wantMissed) {
		t.Fatalf("MissedIDs = %v, want %v", probe.MissedIDs, wantMissed)
	}
	wantReasons := map[string]int{
		probeMissNoLiveBacking:    2,
		probeMissCategoryGated:    2,
		probeMissEphemeralExpired: 1,
		probeMissPrivatePeople:    1,
		probeMissWorkOnlyLife:     1,
		probeMissRecallFiltered:   1,
	}
	if !reflect.DeepEqual(probe.MissedByReason, wantReasons) {
		t.Fatalf("MissedByReason = %+v, want %+v", probe.MissedByReason, wantReasons)
	}
	raw, err := json.Marshal(probe)
	if err != nil {
		t.Fatalf("marshal probe: %v", err)
	}
	if strings.Contains(string(raw), secretText) {
		t.Fatalf("probe JSON leaked raw entry text: %s", raw)
	}
}
