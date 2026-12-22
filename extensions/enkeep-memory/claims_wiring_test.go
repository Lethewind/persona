package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitaudit"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

func buildAppClaims(t *testing.T, e *entry.Entry, key entry.ClaimKey, rows []entry.ClaimCoord) *entry.Claims {
	t.Helper()
	c := entry.NewClaims()
	day := "2026-12-01"
	unit := "chats/synth-app-" + e.ID
	if len(e.Evidence) > 0 {
		if e.Evidence[0].Day != "" {
			day = e.Evidence[0].Day
		}
		if e.Evidence[0].Ref != "" {
			unit = e.Evidence[0].Ref
		}
	}
	obs, err := entry.NewClaimObs(key, "", "", unit, day, false, rows)
	if err != nil {
		t.Fatalf("NewClaimObs(%s): %v", e.ID, err)
	}
	if err := c.Apply(obs); err != nil {
		t.Fatalf("Apply(%s): %v", e.ID, err)
	}
	c.Seen = entry.ClaimsSeenDigest(e.Evidence)
	return c
}

// TestAppClaimsReadHotReloadAndCacheIsolation verifies that flipping
// claims_read via app.UpdateConfig (off -> shadow -> on -> off) updates every
// wired exit, clears cached portrait/memory views, keeps off and shadow
// byte-identical, responds immediately to applicability-corrections.jsonl
// appends without restart, and never exposes raw text in claims audit output.
func TestAppClaimsReadHotReloadAndCacheIsolation(t *testing.T) {
	t.Setenv(curate.ClaimsReadEnv, "")
	defer func() {
		memsrc.ClearPagePoolCache()
	}()

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	mainRow := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}

	const sentinel = "SYNTH_APP_CLAIMS_SENTINEL_7741"
	expEntry := &entry.Entry{
		ID: "synth-app-exp", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
		Text: "Store winter bulbs in dry sand " + sentinel, Choice: "Store winter bulbs in dry sand " + sentinel,
		Count: 2, First: "2026-12-01", Last: "2026-12-05",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-app-exp", Day: "2026-12-01",
			SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf, Quote: "Store winter bulbs in dry sand " + sentinel,
		}},
	}
	expEntry.Claims = buildAppClaims(t, expEntry,
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-10"}},
		[]entry.ClaimCoord{mainRow},
	)

	actEntry := &entry.Entry{
		ID: "synth-app-act", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
		Text: "Label garden trays before sowing", Choice: "Label garden trays before sowing",
		Count: 3, First: "2026-12-01", Last: "2026-12-12",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-app-act", Day: "2026-12-01",
			SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf, Quote: "Label garden trays before sowing",
		}},
	}
	actEntry.Claims = buildAppClaims(t, actEntry,
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		[]entry.ClaimCoord{mainRow},
	)

	st.S.Entries[expEntry.ID] = expEntry
	st.S.Entries[actEntry.ID] = actEntry
	st.S.ActiveDays = []string{"2026-12-15"}
	if err := st.Save(); err != nil {
		t.Fatalf("st.Save: %v", err)
	}

	a := &app{
		dataDir: dir,
		c: &curate.Curator{
			St:   st,
			Cfg:  curate.Defaults(),
			Loc:  time.UTC,
			Live: &curate.Live{},
		},
	}
	a.c.Publish()
	a.setPortrait(&portrait.Portrait{GeneratedAt: "2026-12-15T00:00:00Z"})

	hasID := func(res memsrc.Result, id string) bool {
		for _, e := range res.Entries {
			if e.ID == id {
				return true
			}
		}
		return false
	}

	pageParams := memsrc.Params{Contribution: memorySourceID, Limit: 50, ResidentBytes: 4096, AsOfDay: "2026-12-15"}

	// 1. Default "off": both entries visible; correctionLogStat performs 0 stat calls (0, 0).
	offRes, _, err := a.memoryPage(pageParams)
	if err != nil {
		t.Fatalf("off memoryPage: %v", err)
	}
	if !hasID(offRes, expEntry.ID) || !hasID(offRes, actEntry.ID) {
		t.Fatalf("off mode must include both entries: %+v", offRes.Entries)
	}
	if sz, mod := a.correctionLogStat(curate.ClaimsReadOff); sz != 0 || mod != 0 {
		t.Fatalf("off correctionLogStat = (%d, %d), want (0, 0)", sz, mod)
	}

	// 2. Hot-reload to "shadow": byte-identical to "off", portraitSnap cleared.
	if err := a.UpdateConfig(json.RawMessage(`{"claims_read":"shadow"}`)); err != nil {
		t.Fatalf("UpdateConfig(shadow): %v", err)
	}
	if a.portraitLoadedSnapshot() != nil {
		t.Fatal("UpdateConfig changing claims_read must drop cached portraitSnap")
	}
	shadowRes, _, err := a.memoryPage(pageParams)
	if err != nil {
		t.Fatalf("shadow memoryPage: %v", err)
	}
	offJSON, _ := json.Marshal(offRes)
	shadowJSON, _ := json.Marshal(shadowRes)
	if string(offJSON) != string(shadowJSON) {
		t.Fatalf("shadow memoryPage must be byte-identical to off:\noff:    %s\nshadow: %s", offJSON, shadowJSON)
	}

	// 3. Hot-reload to "on": expired persisted-claims entry disappears immediately
	// with zero cache bleed.
	if err := a.UpdateConfig(json.RawMessage(`{"claims_read":"on"}`)); err != nil {
		t.Fatalf("UpdateConfig(on): %v", err)
	}
	if got := a.claimsReadMode(); got != curate.ClaimsReadOn {
		t.Fatalf("app.claimsReadMode() = %q, want on", got)
	}
	onRes1, _, err := a.memoryPage(pageParams)
	if err != nil {
		t.Fatalf("on1 memoryPage: %v", err)
	}
	if hasID(onRes1, expEntry.ID) {
		t.Fatal("on mode must omit expired persisted-claims entry synth-app-exp")
	}
	if !hasID(onRes1, actEntry.ID) {
		t.Fatal("on mode must keep active entry synth-app-act")
	}

	// 4. Append a user-grade exclusion to applicability-corrections.jsonl:
	// extrasCacheKey stat changes and memsrc cache key updates immediately.
	exclEv := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-14T00:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Dimension: settle.CorrectionDimensionPlace,
		All:       true,
		Group:     settle.DefaultCorrectionGroupID(actEntry.ID),
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-app-corr", Day: "2026-12-14", N: 1},
	})
	if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{exclEv}); err != nil {
		t.Fatalf("AppendApplicabilityCorrections: %v", err)
	}
	if sz, _ := a.correctionLogStat(curate.ClaimsReadOn); sz <= 0 {
		t.Fatalf("on correctionLogStat expected positive size after append, got %d", sz)
	}
	onRes2, _, err := a.memoryPage(pageParams)
	if err != nil {
		t.Fatalf("on2 memoryPage: %v", err)
	}
	if hasID(onRes2, actEntry.ID) {
		t.Fatal("on mode must omit synth-app-act after user-grade exclusion appended to log")
	}

	// 5. Hot-reload back to "off": byte-identical to original "off" output.
	if err := a.UpdateConfig(json.RawMessage(`{"claims_read":"off"}`)); err != nil {
		t.Fatalf("UpdateConfig(off): %v", err)
	}
	offRes2, _, err := a.memoryPage(pageParams)
	if err != nil {
		t.Fatalf("off2 memoryPage: %v", err)
	}
	off2JSON, _ := json.Marshal(offRes2)
	if string(offJSON) != string(off2JSON) {
		t.Fatalf("hot-reload back to off must be byte-identical to initial off:\ninit: %s\nback: %s", offJSON, off2JSON)
	}

	// 6. E7 claims audit output contains only counts/IDs and zero raw entry text.
	evs, _, err := store.LoadApplicabilityCorrections(dir)
	if err != nil {
		t.Fatalf("LoadApplicabilityCorrections: %v", err)
	}
	auditSum := curate.AuditClaimsState(st.S, evs, curate.ClaimsAuditOptions{
		Now: "2026-12-15",
	})
	auditJSON, err := json.Marshal(auditSum)
	if err != nil {
		t.Fatalf("marshal AuditClaimsState: %v", err)
	}
	if strings.Contains(string(auditJSON), sentinel) {
		t.Fatalf("AuditClaimsState JSON exposed raw entry text: %s", auditJSON)
	}
	if auditSum.TotalLiveEntries != 2 {
		t.Fatalf("AuditClaimsState.TotalLiveEntries = %d, want 2", auditSum.TotalLiveEntries)
	}
}

// TestExitAuditCLIClaimsReadOnZeroContractMismatch verifies runExitAudit honors
// ENKEEP_CLAIMS_READ=on (driving members_contract_mismatch to 0) while leaving
// ENKEEP_CLAIMS_READ=off and shadow byte-identical.
func TestExitAuditCLIClaimsReadOnZeroContractMismatch(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	mainRow := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}

	leaf := &entry.Entry{
		ID: "synth-ea-leaf", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
		Text: "Keep potting soil covered between sessions", Choice: "Keep potting soil covered between sessions",
		Count: 3, First: "2026-12-01", Last: "2026-12-05",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-ea-leaf", Day: "2026-12-01",
			SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf, Quote: "Keep potting soil covered between sessions",
		}},
	}
	leaf.Claims = buildAppClaims(t, leaf,
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		[]entry.ClaimCoord{mainRow},
	)

	cls := &entry.Entry{
		ID: "synth-ea-cls", Facet: entry.Interaction, Kind: entry.KindRule, Grain: entry.Class,
		Status: entry.Stable, Origin: entry.SelfReport,
		Text: "Keep potting tools tidy", Choice: "Keep potting tools tidy",
		Count: 3, First: "2026-12-01", Last: "2026-12-05",
		Scopes:  []entry.Scope{{Kind: entry.ScopeGlobal}},
		Members: []string{leaf.ID},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-ea-cls", Day: "2026-12-01",
			SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf, Quote: "Keep potting tools tidy",
		}},
	}
	st.S.Entries[leaf.ID] = leaf
	st.S.Entries[cls.ID] = cls
	st.S.ActiveDays = []string{"2026-12-07"}
	if err := st.Save(); err != nil {
		t.Fatalf("st.Save: %v", err)
	}
	// Ensure applicability-corrections.jsonl exists with a member-level actor exclusion.
	ev := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-06T00:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Dimension: settle.CorrectionDimensionActor,
		Actor:     settle.ActorMain,
		Group:     settle.DefaultCorrectionGroupID(leaf.ID),
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-ea-corr", Day: "2026-12-06", N: 1},
	})
	if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{ev}); err != nil {
		t.Fatalf("AppendApplicabilityCorrections: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, store.ApplicabilityCorrectionsFile)); err != nil {
		t.Fatalf("expected corrections file: %v", err)
	}

	opts := exitAuditOpts{State: dir, Today: "2026-12-07", Lang: "en", ResidentBytes: 4096, List: memsrc.StandingProfileLegacy}

	t.Setenv(curate.ClaimsReadEnv, curate.ClaimsReadOff)
	offRep, err := runExitAudit(opts)
	if err != nil {
		t.Fatalf("runExitAudit(off): %v", err)
	}
	if offRep.ClaimsRead != curate.ClaimsReadOff || offRep.ClaimsReadSource != claimsReadSourceEnv {
		t.Fatalf("exit-audit(off) mode/source = (%q, %q), want (off, env)", offRep.ClaimsRead, offRep.ClaimsReadSource)
	}
	if offRep.ClaimsAudit == nil || offRep.ClaimsAudit.Status != exitaudit.ClaimsAuditStatusNotApplicable || offRep.ClaimsAudit.Reason != "claims_read=off" {
		t.Fatalf("exit-audit under off must report ClaimsAudit not_applicable (claims_read=off), got %+v", offRep.ClaimsAudit)
	}
	t.Setenv(curate.ClaimsReadEnv, curate.ClaimsReadShadow)
	shadowRep, err := runExitAudit(opts)
	if err != nil {
		t.Fatalf("runExitAudit(shadow): %v", err)
	}
	if shadowRep.ClaimsRead != curate.ClaimsReadShadow || shadowRep.ClaimsReadSource != claimsReadSourceEnv {
		t.Fatalf("exit-audit(shadow) mode/source = (%q, %q), want (shadow, env)", shadowRep.ClaimsRead, shadowRep.ClaimsReadSource)
	}
	if shadowRep.ClaimsAudit == nil || shadowRep.ClaimsAudit.Status != exitaudit.ClaimsAuditStatusNotApplicable || shadowRep.ClaimsAudit.Reason != "claims_read=shadow" || shadowRep.ClaimsAudit.TotalLiveEntries != 2 {
		t.Fatalf("exit-audit under shadow must report ClaimsAudit not_applicable (claims_read=shadow) with 2 live entries, got %+v", shadowRep.ClaimsAudit)
	}
	shadowAuditJSON, _ := json.Marshal(shadowRep.ClaimsAudit)
	if strings.Contains(string(shadowAuditJSON), "potting") {
		t.Fatalf("exit-audit ClaimsAudit JSON exposed raw entry text: %s", shadowAuditJSON)
	}
	offWithoutClaims := *offRep
	offWithoutClaims.ClaimsRead = ""
	offWithoutClaims.ClaimsReadSource = ""
	offWithoutClaims.ClaimsAudit = nil
	shadowWithoutClaims := *shadowRep
	shadowWithoutClaims.ClaimsRead = ""
	shadowWithoutClaims.ClaimsReadSource = ""
	shadowWithoutClaims.ClaimsAudit = nil
	offB, _ := json.Marshal(&offWithoutClaims)
	shadowB, _ := json.Marshal(&shadowWithoutClaims)
	if string(offB) != string(shadowB) {
		t.Fatalf("exit-audit shadow exit checks must be byte-identical to off:\noff:    %s\nshadow: %s", offB, shadowB)
	}

	t.Setenv(curate.ClaimsReadEnv, curate.ClaimsReadOn)
	onRep, err := runExitAudit(opts)
	if err != nil {
		t.Fatalf("runExitAudit(on): %v", err)
	}
	if onRep.MembersContractMismatch != 0 {
		t.Fatalf("exit-audit under claims_read=on must yield MembersContractMismatch == 0, got %d", onRep.MembersContractMismatch)
	}
	if onRep.ClaimsRead != curate.ClaimsReadOn || onRep.ClaimsReadSource != claimsReadSourceEnv {
		t.Fatalf("exit-audit(on) mode/source = (%q, %q), want (on, env)", onRep.ClaimsRead, onRep.ClaimsReadSource)
	}
	if onRep.ClaimsAudit == nil || onRep.ClaimsAudit.Status != exitaudit.ClaimsAuditStatusEvaluated || onRep.ClaimsAudit.TotalLiveEntries != 2 {
		t.Fatalf("exit-audit under on must populate evaluated ClaimsAudit with 2 live entries, got %+v", onRep.ClaimsAudit)
	}
}

// TestSelfCardSlotInputsClaimsReadOnUsesPerGroupValidTime verifies that the
// self-card slot projection (selfCardSlotInputsFromStateWithSharedClaims) routes
// through curate.EntryToSettleRecordWithClaimsSource so claims_read=on honors
// per-group valid-time bounds while off and shadow remain byte-identical.
func TestSelfCardSlotInputsClaimsReadOnUsesPerGroupValidTime(t *testing.T) {
	dir := t.TempDir()
	mainRow := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}
	e := &entry.Entry{
		ID: "synth-w2-slot", Facet: entry.Persona, Type: "role", Kind: entry.KindState, Status: entry.Stable, Origin: entry.SelfReport,
		Predicate: "self|career.level",
		Text:      "Currently coordinating the greenhouse renovation", Choice: "synth-level-b",
		Count: 2, First: "2026-12-01", Last: "2026-12-02",
		// Legacy e.Vt is nil, but persisted Claims ended on 2026-12-10.
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-w2-slot", Day: "2026-12-01",
			SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf, Quote: "Currently coordinating the greenhouse renovation",
		}},
	}
	e.Claims = buildAppClaims(t, e,
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-10"}},
		[]entry.ClaimCoord{mainRow},
	)
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}

	offIn := selfCardSlotInputsFromStateWithSharedClaims(st, dir, "2026-12-15", buildSharedClaimsInput(st, dir, curate.ClaimsReadOff, nil, nil, false), nil)
	shadowIn := selfCardSlotInputsFromStateWithSharedClaims(st, dir, "2026-12-15", buildSharedClaimsInput(st, dir, curate.ClaimsReadShadow, nil, nil, false), nil)
	offB, _ := json.Marshal(offIn)
	shadowB, _ := json.Marshal(shadowIn)
	if string(offB) != string(shadowB) {
		t.Fatalf("self-card slot inputs under shadow must match off:\noff: %s\nshadow: %s", offB, shadowB)
	}
	onIn := selfCardSlotInputsFromStateWithSharedClaims(st, dir, "2026-12-15", buildSharedClaimsInput(st, dir, curate.ClaimsReadOn, nil, nil, false), nil)
	res, ok := curate.ResolveEntrySlot(e)
	if !ok || !res.Core {
		t.Fatalf("precondition failed: entry %s must resolve to a core slot (ok=%v res=%+v)", e.ID, ok, res)
	}
	findCurrent := func(inputs []memsrc.SelfCardSlotInput) int {
		for _, in := range inputs {
			if "self|"+in.Spec.Slot == res.Slot {
				return len(in.Decision.Current)
			}
		}
		t.Fatalf("slot %s not found in self-card slot inputs", res.Slot)
		return -1
	}
	if got := findCurrent(offIn); got != 1 {
		t.Fatalf("precondition failed: expected slot %s to have 1 current value under off/legacy (e.Vt==nil), got %d", res.Slot, got)
	}
	if got := findCurrent(shadowIn); got != 1 {
		t.Fatalf("precondition failed: expected slot %s to have 1 current value under shadow, got %d", res.Slot, got)
	}
	if got := findCurrent(onIn); got != 0 {
		t.Fatalf("expected slot %s expired under claims_read=on, got %d current", res.Slot, got)
	}
}

// TestSharedClaimsInputUnifiesProductionAndOffline verifies that live
// production paths (app.claimsInputForState / memoryPageCtx) and offline audits
// (buildSharedClaimsInput) construct identical KnownProjects, MainSpaceNames,
// and CorrectionsVersion through one constructor, and that KnownProjects is
// actively honored on the production reading path (not empty in production).
func TestSharedClaimsInputUnifiesProductionAndOffline(t *testing.T) {
	t.Setenv(curate.ClaimsReadEnv, "")
	memsrc.ClearPagePoolCache()

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st.S.Exits = &entry.Exits{
		Projects: []entry.KBProject{
			{ID: "kb-herb", Name: "Herb Garden", Aliases: []string{"herbs"}},
		},
	}
	// Entry with project scope "Herb Garden" and NO Evidence.Workspace: binds
	// to TriLimited ONLY when KnownProjects carries "Herb Garden".
	e := &entry.Entry{
		ID: "synth-kp-1", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.Behavior,
		Text: "Trim basil stems above the second leaf node", Choice: "Trim basil stems above the second leaf node",
		Count: 2, First: "2026-12-01", Last: "2026-12-02",
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "Herb Garden"}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-kp-1", Day: "2026-12-01",
			SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf, Quote: "Trim basil stems above the second leaf node",
		}},
	}
	st.S.Entries[e.ID] = e
	st.S.ActiveDays = []string{"2026-12-05"}
	if err := st.Save(); err != nil {
		t.Fatalf("st.Save: %v", err)
	}

	a := &app{
		c:       &curate.Curator{St: st, Cfg: curate.Config{ClaimsRead: curate.ClaimsReadOn}, Live: &curate.Live{}},
		dataDir: dir,
	}
	a.c.Publish()

	prodIn := a.claimsInputForState(st.S)
	offIn := buildSharedClaimsInput(st.S, dir, curate.ClaimsReadOn, nil, nil, true)

	wantProjects := []string{"kb-herb", "Herb Garden", "herbs"}
	wantMain := []string{"main"}
	if !reflect.DeepEqual(prodIn.Base.KnownProjects, wantProjects) {
		t.Fatalf("prod KnownProjects = %v, want %v", prodIn.Base.KnownProjects, wantProjects)
	}
	if !reflect.DeepEqual(offIn.Base.KnownProjects, wantProjects) {
		t.Fatalf("offline KnownProjects = %v, want %v", offIn.Base.KnownProjects, wantProjects)
	}
	if !reflect.DeepEqual(prodIn.Source.KnownProjects, wantProjects) || !reflect.DeepEqual(offIn.Source.KnownProjects, wantProjects) {
		t.Fatalf("Source.KnownProjects mismatch: prod=%v off=%v want=%v", prodIn.Source.KnownProjects, offIn.Source.KnownProjects, wantProjects)
	}
	if !reflect.DeepEqual(prodIn.Base.MainSpaceNames, wantMain) || !reflect.DeepEqual(offIn.Base.MainSpaceNames, wantMain) {
		t.Fatalf("MainSpaceNames mismatch: prod=%v off=%v want=%v", prodIn.Base.MainSpaceNames, offIn.Base.MainSpaceNames, wantMain)
	}
	if prodIn.CorrectionsVersion == "" || prodIn.CorrectionsVersion != offIn.CorrectionsVersion {
		t.Fatalf("CorrectionsVersion mismatch: prod=%q off=%q", prodIn.CorrectionsVersion, offIn.CorrectionsVersion)
	}

	// Production reading via ReadingFromEntriesResolved with prodIn must bind
	// "Herb Garden" to TriLimited (not TriUnstated) using KnownProjects.
	res := exitline.ReadingFromEntriesResolved(prodIn.Source, e.ID, []*entry.Entry{e}, settle.ClaimsContext{})
	if !res.PerEntryCorrections {
		t.Fatal("expected PerEntryCorrections=true on production input under claims_read=on")
	}
	if len(res.Reading.Groups) != 1 || res.Reading.Groups[0].App.Place.Value != settle.TriLimited {
		t.Fatalf("expected TriLimited via KnownProjects on production path, got %+v", res.Reading.Groups)
	}
	herbSess := settle.SessionFacts{Place: settle.Place{System: settle.SystemPersona, Project: "Herb Garden"}, Actor: settle.ActorWorker, Now: "2026-12-05"}
	if m := settle.MatchClaims(res.Reading, herbSess); !m.Shown || m.Cite {
		t.Fatalf("Herb Garden session: got shown=%v cite=%v, want true/false", m.Shown, m.Cite)
	}
	pantrySess := settle.SessionFacts{Place: settle.Place{System: settle.SystemPersona, Project: "project-pantry"}, Actor: settle.ActorWorker, Now: "2026-12-05"}
	if m := settle.MatchClaims(res.Reading, pantrySess); m.Shown || m.Reason != settle.HidePlaceMismatch {
		t.Fatalf("unrelated session: got shown=%v reason=%q, want false/%q", m.Shown, m.Reason, settle.HidePlaceMismatch)
	}
}

// TestCorrectionLogAppendInvalidatesCacheAndChangesReading verifies that
// appending one line to applicability-corrections.jsonl changes
// ClaimsSource.CorrectionsVersion, invalidates production memory.entries caches
// without manual cache clearing or state mutation, and changes the entry's
// resolved reading and served visibility.
func TestCorrectionLogAppendInvalidatesCacheAndChangesReading(t *testing.T) {
	t.Setenv(curate.ClaimsReadEnv, "")
	memsrc.ClearPagePoolCache()

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	mainRow := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}
	makeEntry := func(id, text string) *entry.Entry {
		e := &entry.Entry{
			ID: id, Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
			Text: text, Choice: text, Count: 3, First: "2026-12-01", Last: "2026-12-05",
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/" + id, Day: "2026-12-01",
				SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf, Quote: text,
			}},
		}
		e.Claims = buildAppClaims(t, e,
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
			[]entry.ClaimCoord{mainRow},
		)
		return e
	}
	e1 := makeEntry("synth-append-1", "Label seed envelopes with harvest month")
	e2 := makeEntry("synth-append-2", "Rinse clay saucers weekly")
	st.S.Entries[e1.ID] = e1
	st.S.Entries[e2.ID] = e2
	st.S.ActiveDays = []string{"2026-12-10"}
	if err := st.Save(); err != nil {
		t.Fatalf("st.Save: %v", err)
	}

	a := &app{
		c:       &curate.Curator{St: st, Cfg: curate.Config{ClaimsRead: curate.ClaimsReadOn}, Live: &curate.Live{}},
		dataDir: dir,
	}
	a.c.Publish()

	mainSess := settle.SessionFacts{
		Place: settle.Place{System: settle.SystemPersona}, MainConversation: true, Actor: settle.ActorMain, Now: "2026-12-10",
	}
	hasEntry := func(res memsrc.Result, id string) bool {
		for _, ent := range res.Entries {
			if ent.ID == id {
				return true
			}
		}
		return false
	}

	// 1. Before appending to applicability-corrections.jsonl: both entries are
	// visible via memoryPageCtx and reading of e1 matches mainSess.
	src1 := a.claimsSourceForState(st.S)
	if src1.CorrectionsVersion == "" {
		t.Fatal("expected non-empty CorrectionsVersion before append")
	}
	r1 := exitline.ReadingFromEntriesResolved(src1, e1.ID, []*entry.Entry{e1}, settle.ClaimsContext{})
	if m := settle.MatchClaims(r1.Reading, mainSess); !m.Shown {
		t.Fatalf("before append: e1 must be shown at mainSess, got %+v", m)
	}
	page1, _, err := a.memoryPageCtx(context.Background(), memsrc.Params{
		Contribution: memorySourceID, Limit: 50, ResidentBytes: 4096, AsOfDay: "2026-12-10",
	})
	if err != nil {
		t.Fatalf("memoryPageCtx before append: %v", err)
	}
	if !hasEntry(page1, e1.ID) || !hasEntry(page1, e2.ID) {
		t.Fatalf("before append: expected both %s and %s in page, got %+v", e1.ID, e2.ID, page1.Entries)
	}

	// 2. Append one user-grade exclusion for e1 on disk WITHOUT clearing caches
	// and WITHOUT re-publishing state.
	ev := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-09T00:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Dimension: settle.CorrectionDimensionPlace,
		All:       true,
		Group:     settle.DefaultCorrectionGroupID(e1.ID),
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-corr-append", Day: "2026-12-09", N: 1},
	})
	if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{ev}); err != nil {
		t.Fatalf("AppendApplicabilityCorrections: %v", err)
	}

	// 3. After append on the exact same snapshot: CorrectionsVersion changed,
	// reading of e1 is now hidden (HidePlaceCorrected), and memoryPageCtx drops
	// e1 while retaining e2.
	src2 := a.claimsSourceForState(st.S)
	if src2.CorrectionsVersion == "" || src2.CorrectionsVersion == src1.CorrectionsVersion {
		t.Fatalf("expected CorrectionsVersion to change after append: before=%q after=%q", src1.CorrectionsVersion, src2.CorrectionsVersion)
	}
	r2 := exitline.ReadingFromEntriesResolved(src2, e1.ID, []*entry.Entry{e1}, settle.ClaimsContext{})
	if m := settle.MatchClaims(r2.Reading, mainSess); m.Shown || m.Reason != settle.HidePlaceCorrected {
		t.Fatalf("after append: e1 reading = shown=%v reason=%q, want false/%q", m.Shown, m.Reason, settle.HidePlaceCorrected)
	}
	r2Other := exitline.ReadingFromEntriesResolved(src2, e2.ID, []*entry.Entry{e2}, settle.ClaimsContext{})
	if m := settle.MatchClaims(r2Other.Reading, mainSess); !m.Shown {
		t.Fatalf("after append: unrelated e2 must remain shown, got %+v", m)
	}
	page2, _, err := a.memoryPageCtx(context.Background(), memsrc.Params{
		Contribution: memorySourceID, Limit: 50, ResidentBytes: 4096, AsOfDay: "2026-12-10",
	})
	if err != nil {
		t.Fatalf("memoryPageCtx after append: %v", err)
	}
	if hasEntry(page2, e1.ID) {
		t.Fatalf("after append: cache did not invalidate; %s still present in memoryPageCtx", e1.ID)
	}
	if !hasEntry(page2, e2.ID) {
		t.Fatalf("after append: unrelated %s unexpectedly dropped from memoryPageCtx", e2.ID)
	}
}

// TestMemoryEntriesWireApplicabilityRequiresAllThreeGates verifies end-to-end
// through the full app.memoryPageCtx -> exitline.ReadingFromEntriesResolved
// -> wire_applicability path (no WireReader test stub) that:
//   - when claims_read=on, wire_applicability=on, and Hub advertises
//     memory_applicability, memory.entries really emits hand-written expected
//     where/who/when triples (including per-entry user exclusions and
//     KnownProjects resolution), and appending a correction updates the wire
//     block automatically without manual cache invalidation;
//   - whenever ANY of the three gates is unmet (claims_read=off,
//     claims_read=shadow, wire_applicability=off, or Hub lacks capability),
//     memory.entries output stays byte-for-byte identical to baseline.
func TestMemoryEntriesWireApplicabilityRequiresAllThreeGates(t *testing.T) {
	t.Setenv(curate.ClaimsReadEnv, "")
	t.Setenv(curate.WireApplicabilityEnv, "")
	memsrc.ClearPagePoolCache()

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st.S.Exits = &entry.Exits{
		Projects: []entry.KBProject{
			{ID: "kb-gh", Name: "project-greenhouse"},
			{ID: "project-compost", Name: "project-compost"},
			{ID: "project-shed", Name: "project-shed"},
		},
	}
	mainRow := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}

	// Entry 1: direct-stated global rule with [2026-12-01, 2026-12-20) window
	// (sighting day 2026-11-28 strictly before F so NormalizeClaimKey retains F)
	// plus a user-grade exclusion at project-compost in applicability-corrections.jsonl.
	eGlobal := &entry.Entry{
		ID: "synth-wa-global", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
		Text: "Keep terracotta pots stacked by diameter", Choice: "Keep terracotta pots stacked by diameter",
		Count: 3, First: "2026-11-28", Last: "2026-12-05",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-wa-global", Day: "2026-11-28",
			SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf, Quote: "Keep terracotta pots stacked by diameter",
		}},
	}
	eGlobal.Claims = buildAppClaims(t, eGlobal,
		entry.ClaimKey{
			Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}},
			Ss: entry.ClaimStated,
			D:  true,
			T:  &entry.ClaimTime{F: "2026-12-01", U: "2026-12-20"},
		},
		[]entry.ClaimCoord{mainRow},
	)

	// Entry 2: project-limited rule with no Evidence.Workspace; binds to
	// project-greenhouse only via shared KnownProjects from st.Exits.Projects.
	eProj := &entry.Entry{
		ID: "synth-wa-proj", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.Behavior,
		Text: "Latch roof vents before evening misting", Choice: "Latch roof vents before evening misting",
		Count: 3, First: "2026-12-01", Last: "2026-12-05",
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "project-greenhouse"}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-wa-proj", Day: "2026-12-01",
			SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf, Quote: "Latch roof vents before evening misting",
		}},
	}
	eProj.Claims = buildAppClaims(t, eProj,
		entry.ClaimKey{
			Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-greenhouse"}},
			Ss: entry.ClaimStated,
			D:  true,
		},
		[]entry.ClaimCoord{mainRow},
	)

	st.S.Entries[eGlobal.ID] = eGlobal
	st.S.Entries[eProj.ID] = eProj
	st.S.ActiveDays = []string{"2026-12-10"}
	if err := st.Save(); err != nil {
		t.Fatalf("st.Save: %v", err)
	}

	ev1 := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-06T00:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "project-compost"},
		Group:     settle.DefaultCorrectionGroupID(eGlobal.ID),
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-wa-c1", Day: "2026-12-06", N: 1},
	})
	if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{ev1}); err != nil {
		t.Fatalf("AppendApplicabilityCorrections: %v", err)
	}

	fullCaps := []string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded}
	fixedNow := func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) }
	runPage := func(claimsMode string, wireOn bool, caps []string) (memsrc.Result, memsrc.Counts) {
		t.Helper()
		a := newApp()
		t.Cleanup(a.Close)
		a.dataDir = dir
		a.setHubCapabilities(caps)
		cfg := curate.Defaults()
		cfg.ClaimsRead = claimsMode
		cfg.WireApplicability = wireOn
		a.c = &curate.Curator{St: st, Cfg: cfg, Loc: time.UTC, Live: &curate.Live{}, Now: fixedNow}
		a.c.Publish()
		res, counts, err := a.memoryPageCtx(context.Background(), memsrc.Params{
			Contribution: memorySourceID, Limit: 50, ResidentBytes: 4096, AsOfDay: "2026-12-10",
		})
		if err != nil {
			t.Fatalf("memoryPageCtx(claims=%s, wire=%v, caps=%v): %v", claimsMode, wireOn, caps, err)
		}
		return res, counts
	}

	// Hand-written full JSON literal baseline (matching main 6a9eca7b byte-for-byte,
	// including profile:overview and profile:interaction with zero profile skips).
	const wantBaseJSON = `{"entries":[` +
		`{"id":"synth-wa-global","text":"Keep terracotta pots stacked by diameter","facet":"interaction","status":"active","standing":true,"rank":989,"subjects":["Keep","terracotta","pots","stacked","diameter"]},` +
		`{"id":"synth-wa-proj","text":"Latch roof vents before evening misting","facet":"interaction","status":"active","standing":true,"rank":988,"subjects":["project-greenhouse","scope:project:kb-gh"]},` +
		`{"id":"profile:overview","text":"用户侧写汇总（我是怎样的人）：和 AI 协作：Keep terracotta pots stacked by diameter。","facet":"persona","status":"active","rank":995,"subjects":["用户侧写","我是怎样的人","关于我","profile","summary","个人","生活","life","track:portrait"]},` +
		`{"id":"profile:interaction","text":"用户侧写·和AI交互：Keep terracotta pots stacked by diameter；Latch roof vents before evening misting。","facet":"interaction","status":"active","rank":990,"subjects":["用户侧写","和AI交互","偏好","规矩","interaction","project-greenhouse"]}` +
		`],"tagged":true,"has_more":false}`

	// Under claims_read=off (wire off or on) and claims_read=shadow (wire on + full caps),
	// output MUST match the hand-written full literal byte-for-byte with zero wire triples.
	for _, tc := range []struct {
		name       string
		claimsMode string
		wireOn     bool
		caps       []string
	}{
		{"claims_off_wire_off_caps_nil", curate.ClaimsReadOff, false, nil},
		{"claims_off_wire_on_caps_on", curate.ClaimsReadOff, true, fullCaps},
		{"claims_shadow_wire_on_caps_on", curate.ClaimsReadShadow, true, fullCaps},
	} {
		gotRes, _ := runPage(tc.claimsMode, tc.wireOn, tc.caps)
		for _, ent := range gotRes.Entries {
			if ent.Where != nil || ent.Who != nil || ent.When != nil {
				t.Fatalf("%s must omit wire applicability triples, got %+v", tc.name, ent)
			}
		}
		gotJSON, err := json.Marshal(gotRes)
		if err != nil {
			t.Fatalf("marshal %s: %v", tc.name, err)
		}
		if string(gotJSON) != wantBaseJSON {
			t.Fatalf("%s must match hand-written baseline literal byte-for-byte:\ngot:  %s\nwant: %s", tc.name, gotJSON, wantBaseJSON)
		}
	}

	// Under claims_read=on while wire triples cannot be delivered to Hub
	// (wire_applicability=off OR Hub lacks memory_applicability capability):
	// eGlobal carries a user-grade partial exclusion (NotHere project-compost)
	// and MUST be omitted from BOTH curated entries AND synthesized profile:*
	// items (no profile:* skips!), while eProj remains emitted with zero wire triples.
	const wantOnNoWireJSON = `{"entries":[` +
		`{"id":"synth-wa-proj","text":"Latch roof vents before evening misting","facet":"interaction","status":"active","standing":true,"rank":989,"subjects":["project-greenhouse","scope:project:kb-gh"]},` +
		`{"id":"profile:overview","text":"用户侧写汇总（我是怎样的人）：Latch roof vents before evening misting。","facet":"persona","status":"active","rank":995,"subjects":["用户侧写","我是怎样的人","关于我","profile","summary","个人","生活","life","track:portrait"]},` +
		`{"id":"profile:interaction","text":"用户侧写·和AI交互：Latch roof vents before evening misting。","facet":"interaction","status":"active","rank":990,"subjects":["用户侧写","和AI交互","偏好","规矩","interaction","project-greenhouse"]}` +
		`],"tagged":true,"has_more":false}`
	for _, tc := range []struct {
		name   string
		wireOn bool
		caps   []string
	}{
		{"claims_on_wire_off_caps_on", false, fullCaps},
		{"claims_on_wire_on_caps_missing", true, nil},
	} {
		gotRes, _ := runPage(curate.ClaimsReadOn, tc.wireOn, tc.caps)
		for _, ent := range gotRes.Entries {
			if ent.Where != nil || ent.Who != nil || ent.When != nil {
				t.Fatalf("%s must not attach wire triples when wire delivery is unavailable: %+v", tc.name, ent)
			}
		}
		gotJSON, err := json.Marshal(gotRes)
		if err != nil {
			t.Fatalf("marshal %s: %v", tc.name, err)
		}
		if string(gotJSON) != wantOnNoWireJSON {
			t.Fatalf("%s JSON mismatch (eGlobal must be omitted from curated AND profile:* items):\ngot:  %s\nwant: %s", tc.name, gotJSON, wantOnNoWireJSON)
		}
	}

	// All three gates satisfied on a single live app (no WireReader test stub):
	// memory.entries really emits hand-written expected where/who/when triples
	// for eGlobal and eProj, while synthesized profile:* summaries STILL exclude
	// eGlobal because it carries a user-grade partial exclusion.
	aLive := newApp()
	t.Cleanup(aLive.Close)
	aLive.dataDir = dir
	aLive.setHubCapabilities(fullCaps)
	cfgLive := curate.Defaults()
	cfgLive.ClaimsRead = curate.ClaimsReadOn
	cfgLive.WireApplicability = true
	aLive.c = &curate.Curator{St: st, Cfg: cfgLive, Loc: time.UTC, Live: &curate.Live{}, Now: fixedNow}
	aLive.c.Publish()

	liveRes, liveCounts, err := aLive.memoryPageCtx(context.Background(), memsrc.Params{
		Contribution: memorySourceID, Limit: 50, ResidentBytes: 4096, AsOfDay: "2026-12-10",
	})
	if err != nil {
		t.Fatalf("memoryPageCtx all gates on: %v", err)
	}
	if liveCounts.WireAudit == nil || liveCounts.WireAudit.InactiveNoCorrections || liveCounts.WireAudit.Attached != 2 {
		t.Fatalf("expected active WireAudit with Attached=2, got %+v", liveCounts.WireAudit)
	}
	byID := map[string]memsrc.Entry{}
	for _, ent := range liveRes.Entries {
		byID[ent.ID] = ent
	}
	assertTripleJSON := func(label string, ent memsrc.Entry, wantWhere, wantWho, wantWhen string) {
		t.Helper()
		if ent.Where == nil || ent.Who == nil || ent.When == nil {
			t.Fatalf("%s: expected non-nil where/who/when, got %+v", label, ent)
		}
		gw, _ := json.Marshal(ent.Where)
		gwho, _ := json.Marshal(ent.Who)
		gwhen, _ := json.Marshal(ent.When)
		if string(gw) != wantWhere {
			t.Errorf("%s where mismatch:\n got=%s\nwant=%s", label, gw, wantWhere)
		}
		if string(gwho) != wantWho {
			t.Errorf("%s who mismatch:\n got=%s\nwant=%s", label, gwho, wantWho)
		}
		if string(gwhen) != wantWhen {
			t.Errorf("%s when mismatch:\n got=%s\nwant=%s", label, gwhen, wantWhen)
		}
	}
	assertTripleJSON(
		"synth-wa-global",
		byID[eGlobal.ID],
		`{"mode":"any","excluded":[{"kind":"project","id":"project-compost","name":"project-compost"}]}`,
		`{"mode":"unstated"}`,
		`{"mode":"limited","start":"2026-12-01","end":{"date":"2026-12-19"}}`,
	)
	assertTripleJSON(
		"synth-wa-proj",
		byID[eProj.ID],
		`{"mode":"limited","places":[{"kind":"project","id":"kb-gh","name":"project-greenhouse"}]}`,
		`{"mode":"unstated"}`,
		`{"mode":"unstated"}`,
	)
	if got := byID["profile:overview"].Text; got != "用户侧写汇总（我是怎样的人）：Latch roof vents before evening misting。" {
		t.Fatalf("wire-active profile:overview must still exclude eGlobal, got %q", got)
	}
	if got := byID["profile:interaction"].Text; got != "用户侧写·和AI交互：Latch roof vents before evening misting。" {
		t.Fatalf("wire-active profile:interaction must still exclude eGlobal, got %q", got)
	}

	// Appending a second user-grade exclusion on disk without clearing caches
	// must bust the wire pool cache via CorrectionsVersion and surface both
	// exclusions on the very next memoryPageCtx call.
	ev2 := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-07T00:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "project-shed"},
		Group:     settle.DefaultCorrectionGroupID(eGlobal.ID),
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-wa-c2", Day: "2026-12-07", N: 1},
	})
	if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{ev2}); err != nil {
		t.Fatalf("AppendApplicabilityCorrections(ev2): %v", err)
	}
	liveRes2, _, err := aLive.memoryPageCtx(context.Background(), memsrc.Params{
		Contribution: memorySourceID, Limit: 50, ResidentBytes: 4096, AsOfDay: "2026-12-10",
	})
	if err != nil {
		t.Fatalf("memoryPageCtx after append: %v", err)
	}
	byID2 := map[string]memsrc.Entry{}
	for _, ent := range liveRes2.Entries {
		byID2[ent.ID] = ent
	}
	assertTripleJSON(
		"synth-wa-global-after-append",
		byID2[eGlobal.ID],
		`{"mode":"any","excluded":[{"kind":"project","id":"project-compost","name":"project-compost"},{"kind":"project","id":"project-shed","name":"project-shed"}]}`,
		`{"mode":"unstated"}`,
		`{"mode":"limited","start":"2026-12-01","end":{"date":"2026-12-19"}}`,
	)
}
