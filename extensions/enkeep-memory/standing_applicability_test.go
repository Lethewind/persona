package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitaudit"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

func buildRootApplicabilityClaims(t *testing.T, e *entry.Entry, key entry.ClaimKey, coord entry.ClaimCoord, day string) *entry.Claims {
	t.Helper()
	c := entry.NewClaims()
	obs, err := entry.NewClaimObs(key, "", "", "chats/"+e.ID, day, false, []entry.ClaimCoord{coord})
	if err != nil {
		t.Fatalf("NewClaimObs(%s): %v", e.ID, err)
	}
	if err := c.Apply(obs); err != nil {
		t.Fatalf("Apply(%s): %v", e.ID, err)
	}
	c.Seen = entry.ClaimsSeenDigest(e.Evidence)
	return c
}

// buildLargeApplicabilityAuditFixture builds a synthetic state directory whose
// applicability standing output exceeds 16384 B and 32768 B (forcing Tier-1
// yielding at 32K and budget_skipped > 0 at 16K), plus a core_profile-only
// ledger rule and an active side-by-side pair.
func buildLargeApplicabilityAuditFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.S.ActiveDays = []string{"2026-12-08", "2026-12-09"}
	st.S.Exits = &entry.Exits{
		Projects: []entry.KBProject{
			{ID: "project-orchard", Name: "Orchard"},
			{ID: "project-shed", Name: "Shed"},
		},
	}

	mainCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}
	orchardCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Ws: "project-orchard", Cls: string(entry.SessionCodingAgent), Ro: "user"}
	pad := strings.Repeat("botanical-catalog-check ", 16)

	// 42 evidence_here main entries (~420 B each -> ~18 KB; fits well inside 32K, exceeds 16K).
	for i := 0; i < 42; i++ {
		id := fmt.Sprintf("synth-main-%02d", i)
		text := fmt.Sprintf("Record ceramic glaze batch %02d before kiln loading: %s", i, pad)
		e := &entry.Entry{
			ID: id, Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
			Text: text, Choice: text, Count: 3, First: "2026-11-01", Last: "2026-12-08",
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/" + id, Day: "2026-12-08",
				SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf, Quote: text,
			}},
		}
		e.Claims = buildRootApplicabilityClaims(t, e,
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
			mainCoord, "2026-12-08",
		)
		st.S.Entries[id] = e
	}

	// 45 primarily_elsewhere persona-project entries (~420 B each -> ~19 KB; combined ~37 KB > 32768 B).
	// Under MainConversation=true these still match the main conversation (main governs persona projects)
	// and yield FIRST (Tier 1) when total exceeds 32768 B!
	for i := 0; i < 45; i++ {
		id := fmt.Sprintf("synth-orch-%02d", i)
		text := fmt.Sprintf("Orchard trellis pruning rule %02d for project-orchard: %s", i, pad)
		e := &entry.Entry{
			ID: id, Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
			Text: text, Choice: text, Count: 3, First: "2026-11-01", Last: "2026-12-08",
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "project-orchard"}},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/" + id, Day: "2026-12-08",
				Workspace: "project-orchard", SessionClass: entry.SessionCodingAgent, Role: "user", Who: entry.WhoSelf, Quote: text,
			}},
		}
		e.Claims = buildRootApplicabilityClaims(t, e,
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-orchard"}}, Ss: entry.ClaimStated, D: true},
			orchardCoord, "2026-12-08",
		)
		st.S.Entries[id] = e
	}

	// Core-profile backing entry + ledger rule backed solely by core_profile.
	coreEntry := &entry.Entry{
		ID: "synth-core-bk", Facet: entry.Persona, Type: "role", Status: entry.Stable, Origin: entry.SelfReport,
		Text: "Runs a weekend ceramic glaze test studio", Count: 2, First: "2026-11-01", Last: "2026-12-08",
		Evidence: []entry.Evidence{{
			Source: entry.SrcAbout, Ref: "about/glaze-studio", Day: "2026-11-01",
			Role: "user", Who: entry.WhoSelf, Quote: "Runs a weekend ceramic glaze test studio",
		}},
	}
	coreEntry.Claims = buildRootApplicabilityClaims(t, coreEntry,
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		entry.ClaimCoord{S: entry.SrcAbout, RK: "about", Ro: "user"}, "2026-11-01",
	)
	st.S.Entries[coreEntry.ID] = coreEntry

	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	ls := &ledger.State{
		Rules: map[string]*ledger.LedgerRule{
			"lr-synth-core": {
				ID:             "lr-synth-core",
				Kind:           ledger.KindRule,
				Scope:          "global",
				Polarity:       ledger.PolarityCommunicate,
				Text:           "Mention glaze cone ratings before proposing firing schedules",
				Status:         ledger.StatusActive,
				Origin:         ledger.OriginUserAuthored,
				EvidenceCount:  2,
				EvidenceIDs:    []string{coreEntry.ID},
				LastEvidenceAt: "2026-12-08",
				UserEdited:     true,
			},
		},
	}
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatal(err)
	}

	pt := &portrait.Portrait{
		Version:     portrait.CurrentVersion,
		GeneratedAt: "2026-12-08",
		Sections: []portrait.DimensionSection{
			{
				Dimension: entry.PortraitDimIdentityStage,
				Group:     portrait.GroupGeneral,
				Claims: []portrait.PortraitClaim{{
					ID: "pc-id-1", Dimension: entry.PortraitDimIdentityStage,
					Text: "Ceramic glaze hobbyist keeping studio notebooks", Status: entry.PortraitStatusConfirmed,
					SourceKind: portrait.SourceSelfStatement, EvidenceIDs: []string{coreEntry.ID}, UpdatedAt: "2026-12-08",
				}},
			},
			{
				Dimension: entry.PortraitDimNonWorkInterests,
				Group:     portrait.GroupGeneral,
				Claims: []portrait.PortraitClaim{{
					ID: "pc-int-1", Dimension: entry.PortraitDimNonWorkInterests,
					Text: "Collects stoneware bowls from coastal craft fairs", Status: entry.PortraitStatusConfirmed,
					SourceKind: portrait.SourceSelfStatement, EvidenceIDs: []string{coreEntry.ID}, UpdatedAt: "2026-12-08",
				}},
			},
		},
	}
	if err := portrait.Save(dir, pt); err != nil {
		t.Fatal(err)
	}

	pair := store.FinalizeApplicabilityPairEvent(store.ApplicabilityPairEvent{
		At:     "2026-12-08T10:00:00Z",
		Type:   store.ApplicabilityPairType,
		A:      "synth-main-00",
		B:      "synth-main-01",
		By:     settle.ApplicabilityByUser,
		Reason: "boundary unstated between stoneware and porcelain batches",
		Basis:  settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/pair-1", Day: "2026-12-08", N: 1},
	})
	if _, _, err := store.AppendApplicabilityPairs(dir, []store.ApplicabilityPairEvent{pair}); err != nil {
		t.Fatal(err)
	}

	return dir
}

func TestLegacyDefaultsAndByteIdenticalUnselectedProfile(t *testing.T) {
	t.Setenv(memsrc.StandingProfileEnv, "")
	memsrc.ClearPagePoolCache()

	// 1. Defaults in curate.Defaults() and manifest remain legacy + 1400 B (max 32768 B).
	defs := curate.Defaults()
	if defs.StandingProfile != memsrc.StandingProfileLegacy || defs.ResidentBytes != memsrc.ResidentBytes {
		t.Fatalf("curate.Defaults() = (profile=%q resident=%d), want (legacy, 1400)", defs.StandingProfile, defs.ResidentBytes)
	}
	var manifest map[string]any
	if err := json.Unmarshal(authorManifest, &manifest); err != nil {
		t.Fatalf("parse manifest: %v", err)
	}
	props := manifest["configuration"].(map[string]any)["properties"].(map[string]any)
	rb := props["resident_bytes"].(map[string]any)
	if rb["default"] != float64(1400) || rb["maximum"] != float64(32768) {
		t.Fatalf("manifest resident_bytes = (default=%v max=%v), want (1400, 32768)", rb["default"], rb["maximum"])
	}
	sp := props["standing_profile"].(map[string]any)
	if sp["default"] != memsrc.StandingProfileLegacy {
		t.Fatalf("manifest standing_profile default = %v, want legacy", sp["default"])
	}
	if desc, _ := sp["description"].(string); !strings.Contains(strings.ToLower(desc), "deprecated") {
		t.Fatalf("standing_profile description must mark core15 deprecated: %q", desc)
	}

	// 2. When standing_profile is unset vs explicit "legacy", memory.entries and exit-audit JSON
	// are byte-identical and omit all applicability-only per_turn fields.
	dir := buildLargeApplicabilityAuditFixture(t)
	st, err := readState(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	src, err := loadOfflineExitSources(dir)
	if err != nil {
		t.Fatal(err)
	}
	legacyExtras := offlineExitExtras(st, src, nil, "2026-12-09", ledger.DefaultPolicy())
	resEmpty, _, err := memsrc.HubPageWith(st, nil, legacyExtras, memsrc.Params{
		Contribution: memorySourceID, Limit: 200, ResidentBytes: 4096, AsOfDay: "2026-12-09", StandingProfile: "",
	})
	if err != nil {
		t.Fatalf("HubPageWith(empty): %v", err)
	}
	resLegacy, _, err := memsrc.HubPageWith(st, nil, legacyExtras, memsrc.Params{
		Contribution: memorySourceID, Limit: 200, ResidentBytes: 4096, AsOfDay: "2026-12-09", StandingProfile: memsrc.StandingProfileLegacy,
	})
	if err != nil {
		t.Fatalf("HubPageWith(legacy): %v", err)
	}
	if resEmpty.StandingBytes != 0 || resLegacy.StandingBytes != 0 {
		t.Fatalf("legacy must not set StandingBytes: empty=%d legacy=%d", resEmpty.StandingBytes, resLegacy.StandingBytes)
	}
	jEmpty, _ := json.Marshal(resEmpty)
	jLegacy, _ := json.Marshal(resLegacy)
	if string(jEmpty) != string(jLegacy) {
		t.Fatalf("empty profile vs legacy profile differ:\nempty:  %s\nlegacy: %s", jEmpty, jLegacy)
	}
	// Legacy must still emit standing entries while excluding the core_profile-only ledger rule and non_work_interests portrait claim.
	legacyStandingCount := 0
	for _, e := range resLegacy.Entries {
		if e.Standing {
			legacyStandingCount++
		}
		if e.Standing && (e.ID == "lr-synth-core" || e.ID == "pc-int-1") {
			t.Fatalf("legacy standing unexpectedly included %s", e.ID)
		}
	}
	if len(resLegacy.Entries) == 0 || legacyStandingCount == 0 {
		t.Fatalf("legacy response must carry standing entries before checking exclusions: total=%d standing=%d", len(resLegacy.Entries), legacyStandingCount)
	}

	// 3. exit-audit -list legacy produces exact legacy per_turn JSON with zero new keys.
	legacyAudit, err := runExitAudit(exitAuditOpts{
		State:         dir,
		Today:         "2026-12-09",
		ResidentBytes: 4096,
		List:          memsrc.StandingProfileLegacy,
		ClaimsRead:    curate.ClaimsReadOff,
	})
	if err != nil {
		t.Fatalf("runExitAudit(legacy): %v", err)
	}
	ptJSON, _ := json.Marshal(legacyAudit.PerTurn)
	const wantLegacyPerTurn = `{"list":"legacy","room":4096}`
	if string(ptJSON) != wantLegacyPerTurn {
		t.Fatalf("legacy per_turn JSON = %s, want exact %s", ptJSON, wantLegacyPerTurn)
	}

	// 4. Default exits command (without -list) does NOT write standing-per-turn.md.
	outDefault := t.TempDir()
	if err := exitsCmd([]string{"-state", filepath.Join(dir, "state.json"), "-out", outDefault}); err != nil {
		t.Fatalf("exitsCmd(default): %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDefault, "standing-per-turn.md")); !os.IsNotExist(err) {
		t.Fatalf("default exits without -list must not write standing-per-turn.md (err=%v)", err)
	}
}

func TestExitAuditApplicabilityYieldStatsAndCeilingMismatchGuard(t *testing.T) {
	// The yielded-recall probe this exit audit runs classifies entries with regexps, which the race detector slows
	// many times over (about 85 s against 5 s); scripts/ci.sh's limits step runs it without -race instead.
	if raceEnabled {
		t.Skip("race detector on: checked by scripts/ci.sh's limits step without -race")
	}
	memsrc.ClearPagePoolCache()
	dir := buildLargeApplicabilityAuditFixture(t)

	// 1. Hub ceiling matches target 32768 B: passes exit 0, reports exact 3-tier yield counts,
	// and reports budget_skipped == 0 explicitly in JSON.
	rep32K, err := runExitAudit(exitAuditOpts{
		State:         dir,
		Today:         "2026-12-09",
		Lang:          "en",
		ResidentBytes: 32768,
		List:          memsrc.StandingProfileApplicability,
		ClaimsRead:    curate.ClaimsReadOn,
	})
	if err != nil {
		t.Fatalf("runExitAudit(applicability 32K): %v", err)
	}
	if !rep32K.Pass {
		t.Fatalf("exit-audit applicability 32K failed: failures=%+v exits[0]=%+v", rep32K.Failures, rep32K.Exits[0])
	}
	if rep32K.PerTurn.List != memsrc.StandingProfileApplicability || rep32K.PerTurn.Room != 32768 || rep32K.PerTurn.TargetCeiling != 32768 {
		t.Fatalf("per_turn header = %+v, want list=applicability room=32768 target=32768", rep32K.PerTurn)
	}
	if rep32K.PerTurn.WireBytes <= 16384 || rep32K.PerTurn.WireBytes > 32768 {
		t.Fatalf("per_turn wire_bytes = %d, want in (16384, 32768]", rep32K.PerTurn.WireBytes)
	}
	if rep32K.PerTurn.YieldedByTier == nil {
		t.Fatal("per_turn.yielded_by_tier must be populated for applicability")
	}
	// Under six-facet balanced applicability ordering, general non-sensitive portrait claim
	// pc-int-1 (non_work_interests, class 3, tier 3 evidence_here) is retained in the core
	// portrait band while subordinate-place contracts yield first (PrimarilyElsewhere > 0,
	// NoEvidenceHere == 0, EvidenceHere == 0).
	if rep32K.PerTurn.YieldedByTier.PrimarilyElsewhere <= 0 || rep32K.PerTurn.YieldedByTier.NoEvidenceHere != 0 ||
		rep32K.PerTurn.YieldedByTier.EvidenceHere != 0 {
		t.Fatalf("unexpected yielded_by_tier at 32K: %+v (want primarily_elsewhere>0, no_evidence_here=0, evidence_here=0)", rep32K.PerTurn.YieldedByTier)
	}
	if rep32K.PerTurn.YieldedByTier.HardYielded != 0 || rep32K.PerTurn.YieldedByTier.UsedBytes != rep32K.PerTurn.WireBytes {
		t.Fatalf("unexpected yielded_by_tier totals at 32K: %+v (wire_bytes=%d)", rep32K.PerTurn.YieldedByTier, rep32K.PerTurn.WireBytes)
	}
	if rep32K.PerTurn.BudgetSkipped == nil || *rep32K.PerTurn.BudgetSkipped != 0 {
		t.Fatalf("per_turn.budget_skipped = %v, want explicit 0", rep32K.PerTurn.BudgetSkipped)
	}
	raw32K, _ := json.Marshal(rep32K.PerTurn)
	if !strings.Contains(string(raw32K), `"budget_skipped":0`) {
		t.Fatalf("applicability per_turn JSON must serialize budget_skipped:0, got %s", raw32K)
	}
	if !rep32K.LineStatsProvided {
		t.Fatal("applicability exit-audit must provide unified line formatter stats")
	}

	// 2. Hub ceiling is still 16384 B (< actual applicability output): MUST fail non-zero
	// with per_turn_budget_skipped so hub tail-skipping never happens silently!
	rep16K, err := runExitAudit(exitAuditOpts{
		State:         dir,
		Today:         "2026-12-09",
		Lang:          "en",
		ResidentBytes: 16384,
		List:          memsrc.StandingProfileApplicability,
		ClaimsRead:    curate.ClaimsReadOn,
	})
	if err != nil {
		t.Fatalf("runExitAudit(applicability 16K): %v", err)
	}
	if rep16K.Pass {
		t.Fatalf("exit-audit must FAIL when -resident-bytes (16384) < actual output (%d)", rep16K.PerTurn.WireBytes)
	}
	if rep16K.PerTurn.BudgetSkipped == nil || *rep16K.PerTurn.BudgetSkipped < 25 || *rep16K.PerTurn.BudgetSkipped > 50 {
		t.Fatalf("per_turn.budget_skipped = %v, want in [25, 50] for >32K compiled output at 16384 B room (wire=%d)", rep16K.PerTurn.BudgetSkipped, rep16K.PerTurn.WireBytes)
	}
	foundBudgetFail := false
	for _, f := range rep16K.Failures {
		if f.Check == exitaudit.CheckBudgetSkipped {
			if f.Count != *rep16K.PerTurn.BudgetSkipped {
				t.Fatalf("per_turn_budget_skipped failure count = %d, want per_turn.budget_skipped %d", f.Count, *rep16K.PerTurn.BudgetSkipped)
			}
			foundBudgetFail = true
		}
	}
	if !foundBudgetFail {
		t.Fatalf("failures %+v missing %s", rep16K.Failures, exitaudit.CheckBudgetSkipped)
	}
	cmdErr := exitAuditCmd([]string{
		"-state", dir,
		"-today", "2026-12-09",
		"-lang", "en",
		"-list", memsrc.StandingProfileApplicability,
		"-resident-bytes", "16384",
		"-claims-read", curate.ClaimsReadOn,
	})
	if !errors.Is(cmdErr, ErrExitAuditFailed) {
		t.Fatalf("exitAuditCmd at mismatched 16K ceiling err = %v, want ErrExitAuditFailed", cmdErr)
	}

	// 3. Small state whose applicability output fits within 16384 B passes at -resident-bytes 16384
	// with budget_skipped == 0 (the guard fails strictly when actual output exceeds Hub's ceiling).
	smallDir := t.TempDir()
	smallStore, err := store.Open(smallDir)
	if err != nil {
		t.Fatal(err)
	}
	smallStore.S.ActiveDays = []string{"2026-12-09"}
	smallEntry := &entry.Entry{
		ID: "synth-small-1", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
		Text: "Use linen towels to dry stoneware cups", Choice: "Use linen towels to dry stoneware cups",
		Count: 2, First: "2026-12-01", Last: "2026-12-08",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-small-1", Day: "2026-12-08",
			SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf, Quote: "Use linen towels to dry stoneware cups",
		}},
	}
	smallEntry.Claims = buildRootApplicabilityClaims(t, smallEntry,
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}, "2026-12-08",
	)
	smallStore.S.Entries[smallEntry.ID] = smallEntry
	if err := smallStore.Save(); err != nil {
		t.Fatal(err)
	}
	smallRep, err := runExitAudit(exitAuditOpts{
		State:         smallDir,
		Today:         "2026-12-09",
		Lang:          "en",
		ResidentBytes: 16384,
		List:          memsrc.StandingProfileApplicability,
		ClaimsRead:    curate.ClaimsReadOn,
	})
	if err != nil {
		t.Fatalf("runExitAudit(small 16K): %v", err)
	}
	if !smallRep.Pass || smallRep.PerTurn.BudgetSkipped == nil || *smallRep.PerTurn.BudgetSkipped != 0 {
		t.Fatalf("small applicability audit at 16K should pass with budget_skipped=0: pass=%v skipped=%v failures=%+v",
			smallRep.Pass, smallRep.PerTurn.BudgetSkipped, smallRep.Failures)
	}
}

func TestReviewBundleAndCLIValidationForApplicability(t *testing.T) {
	memsrc.ClearPagePoolCache()
	dir := buildLargeApplicabilityAuditFixture(t)

	// 1. review-bundle supports -list applicability -resident-bytes 32768.
	outBundle := t.TempDir()
	if err := reviewBundleCmd([]string{
		"-state", dir,
		"-out", outBundle,
		"-lang", "en",
		"-today", "2026-12-09",
		"-list", memsrc.StandingProfileApplicability,
		"-resident-bytes", "32768",
	}); err != nil {
		t.Fatalf("reviewBundleCmd(applicability 32K): %v", err)
	}
	sumRaw, err := os.ReadFile(filepath.Join(outBundle, "summary-v04.json"))
	if err != nil {
		t.Fatalf("read summary-v04.json: %v", err)
	}
	var sum ReviewBundleSummary
	if err := json.Unmarshal(sumRaw, &sum); err != nil {
		t.Fatalf("unmarshal summary-v04.json: %v", err)
	}
	if sum.ResidentBytesLimit != 32768 || sum.ResidentBytesActual <= 16384 || sum.ResidentBytesActual > 32768 {
		t.Fatalf("review-bundle applicability summary = (limit=%d actual=%d), want limit=32768 actual in (16384, 32768]",
			sum.ResidentBytesLimit, sum.ResidentBytesActual)
	}

	// 2. CLI rejects unknown -list and negative -resident-bytes.
	if err := exitsCmd([]string{"-state", filepath.Join(dir, "state.json"), "-out", t.TempDir(), "-list", "unknown"}); err == nil {
		t.Fatal("exitsCmd accepted unknown -list")
	}
	if err := exitsCmd([]string{"-state", filepath.Join(dir, "state.json"), "-out", t.TempDir(), "-list", "applicability", "-resident-bytes", "-1"}); err == nil {
		t.Fatal("exitsCmd accepted negative -resident-bytes")
	}
	if got, err := exitAuditRoom(memsrc.StandingProfileApplicability, 0); err != nil || got != 32768 {
		t.Fatalf("exitAuditRoom(applicability, 0) = (%d, %v), want (32768, nil)", got, err)
	}
	if got, err := exitAuditRoom(memsrc.StandingProfileApplicability, 99999); err != nil || got != 32768 {
		t.Fatalf("exitAuditRoom(applicability, 99999) = (%d, %v), want (32768, nil)", got, err)
	}
	if got, err := exitAuditRoom("", 32768); err != nil || got != 16384 {
		t.Fatalf("exitAuditRoom(legacy, 32768) = (%d, %v), want (16384, nil)", got, err)
	}

	// 3. Deprecated core15 remains functional with its 8192 B / <=15 rules contract.
	// The shared fixture carries no line core15 can take. Its rule entries are longer
	// than memsrc.HotTextMost with no sentence or clause break before that limit, so
	// memsrc.ResidentText is empty and the cold-start path never makes them candidates.
	// Its only ledger rule is backed by a core-profile entry alone and is excluded as
	// ephemeral outside applicability, and its portrait claims are profile lines, which
	// core15 does not select. Add one user-authored active ledger rule backed by an
	// ordinary rule entry to this test's own state.
	coreLedger, err := ledger.LoadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	coreLedger.Rules["lr-synth-core15"] = &ledger.LedgerRule{
		ID: "lr-synth-core15", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityCheck,
		Text:   "Check kiln shelf supports for cracks before each glaze firing",
		Status: ledger.StatusActive, Origin: ledger.OriginUserAuthored, UserEdited: true,
		EvidenceIDs: []string{"synth-main-00"}, EvidenceCount: 2, LastEvidenceAt: "2026-12-08",
	}
	if err := ledger.SaveState(dir, coreLedger); err != nil {
		t.Fatal(err)
	}
	st, err := readState(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	coreSrc, err := loadOfflineExitSources(dir)
	if err != nil {
		t.Fatal(err)
	}
	coreExtras := offlineExitExtras(st, coreSrc, nil, "2026-12-09", ledger.DefaultPolicy())
	resCore, _, err := memsrc.HubPageWith(st, nil, coreExtras, memsrc.Params{
		Contribution: memorySourceID, Limit: 200, ResidentBytes: 8192, AsOfDay: "2026-12-09", StandingProfile: memsrc.StandingProfileCore15,
	})
	if err != nil {
		t.Fatalf("HubPageWith(core15): %v", err)
	}
	if resCore.StandingBytes != memsrc.Core15TotalBudgetBytes {
		t.Fatalf("core15 StandingBytes = %d, want %d", resCore.StandingBytes, memsrc.Core15TotalBudgetBytes)
	}
	standCount := 0
	core15RuleStanding := false
	for _, e := range resCore.Entries {
		if e.Standing {
			standCount++
			core15RuleStanding = core15RuleStanding || e.ID == "lr-synth-core15"
		}
	}
	if !core15RuleStanding {
		t.Fatal("core15 standing set is missing the user-authored active ledger rule lr-synth-core15")
	}
	if standCount < 1 || standCount > memsrc.Core15MaxRules {
		t.Fatalf("core15 standing count = %d, want in [1, %d]", standCount, memsrc.Core15MaxRules)
	}
}

func TestExitsCLIApplicabilityListAndUpdateConfigHotApply(t *testing.T) {
	t.Setenv(memsrc.StandingProfileEnv, "")
	memsrc.ClearPagePoolCache()
	dir := buildLargeApplicabilityAuditFixture(t)

	// 1. exits CLI with -list applicability -resident-bytes 32768 writes standing-per-turn.md up to 32K.
	outApp := t.TempDir()
	if err := exitsCmd([]string{
		"-state", filepath.Join(dir, "state.json"),
		"-out", outApp,
		"-lang", "en",
		"-today", "2026-12-09",
		"-list", memsrc.StandingProfileApplicability,
		"-resident-bytes", "32768",
		"-claims-read", curate.ClaimsReadOn,
	}); err != nil {
		t.Fatalf("exitsCmd(applicability): %v", err)
	}
	standBytes, err := os.ReadFile(filepath.Join(outApp, "standing-per-turn.md"))
	if err != nil {
		t.Fatalf("read standing-per-turn.md: %v", err)
	}
	if len(standBytes) <= 16384 || len(standBytes) > 32768 {
		t.Fatalf("standing-per-turn.md length = %d, want in (16384, 32768]", len(standBytes))
	}
	if !strings.Contains(string(standBytes), "Mention glaze cone ratings before proposing firing schedules") {
		t.Fatal("standing-per-turn.md missing core_profile-backed ledger rule")
	}
	if !strings.Contains(string(standBytes), "boundary unstated between stoneware and porcelain batches") {
		t.Fatal("standing-per-turn.md missing side-by-side pair note")
	}

	// 2. app.UpdateConfig hot-applies standing_profile=applicability + resident_bytes=32768
	// and cleanly rolls back to legacy.
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ledH, err := ledger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	pt, err := portrait.LoadExisting(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := &curate.Curator{
		St:   st,
		Cfg:  curate.Defaults(),
		Loc:  time.UTC,
		Live: &curate.Live{},
	}
	c.Publish()
	a := &app{
		c:            c,
		dataDir:      dir,
		led:          ledH,
		portraitSnap: pt,
	}

	if err := a.UpdateConfig(json.RawMessage(`{"standing_profile":"applicability","resident_bytes":32768,"claims_read":"on"}`)); err != nil {
		t.Fatalf("UpdateConfig(applicability): %v", err)
	}
	if a.standingProfile() != memsrc.StandingProfileApplicability || a.standingAllocMode() != memsrc.StandingProfileApplicability {
		t.Fatalf("standing profile/alloc after UpdateConfig = (%q, %q)", a.standingProfile(), a.standingAllocMode())
	}
	if gotRB := a.cfg().ResidentBytes; gotRB != 32768 {
		t.Fatalf("ResidentBytes after UpdateConfig = %d, want 32768", gotRB)
	}
	resApp, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 200, AsOfDay: "2026-12-09"})
	if err != nil {
		t.Fatalf("memoryPage(applicability): %v", err)
	}
	if resApp.StandingBytes != 32768 {
		t.Fatalf("memoryPage(applicability) StandingBytes = %d, want 32768", resApp.StandingBytes)
	}
	foundCoreRule := false
	for _, e := range resApp.Entries {
		if e.ID == "lr-synth-core" && e.Standing {
			foundCoreRule = true
		}
	}
	if !foundCoreRule {
		t.Fatal("live memoryPage(applicability) missing core_profile-backed standing ledger rule lr-synth-core")
	}

	// Roll back via UpdateConfig(legacy).
	if err := a.UpdateConfig(json.RawMessage(`{"standing_profile":"legacy","resident_bytes":4096,"claims_read":"off"}`)); err != nil {
		t.Fatalf("UpdateConfig(legacy): %v", err)
	}
	resBack, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 200, AsOfDay: "2026-12-09"})
	if err != nil {
		t.Fatalf("memoryPage(legacy rollback): %v", err)
	}
	if resBack.StandingBytes != 0 {
		t.Fatalf("memoryPage(legacy rollback) StandingBytes = %d, want 0", resBack.StandingBytes)
	}
	backStandingCount := 0
	for _, e := range resBack.Entries {
		if e.Standing {
			backStandingCount++
		}
		if e.Standing && e.ID == "lr-synth-core" {
			t.Fatal("after rollback to legacy, core_profile-backed rule must return to legacy behavior")
		}
	}
	if len(resBack.Entries) == 0 || backStandingCount == 0 {
		t.Fatalf("after rollback to legacy, response must still carry standing entries: total=%d standing=%d", len(resBack.Entries), backStandingCount)
	}
}

func TestExitAuditApplicabilityPassesWithCarrierCorrectionsAndWholeSystemExclusion(t *testing.T) {
	memsrc.ClearPagePoolCache()
	const today = "2026-12-09"
	dir := t.TempDir()

	stH, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	mainCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}
	makeEntry := func(id, text string, origin entry.Origin, count int, direct bool) *entry.Entry {
		e := &entry.Entry{
			ID: id, Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: origin,
			Text: text, Choice: text, Count: count, First: "2026-11-01", Last: "2026-12-08",
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/" + id, Day: "2026-12-08",
				SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf, Quote: text,
			}},
		}
		ss := entry.ClaimDefaulted
		if direct {
			ss = entry.ClaimStated
		}
		e.Claims = buildRootApplicabilityClaims(t, e,
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: ss, D: direct},
			mainCoord, "2026-12-08",
		)
		return e
	}

	stH.S.ActiveDays = []string{"2026-12-08", today}
	stH.S.Entries["synth-keep-main"] = makeEntry("synth-keep-main", "Keep botanical drying trays labeled by harvest week", entry.SelfReport, 3, true)
	stH.S.Entries["synth-bk-ledger-user"] = makeEntry("synth-bk-ledger-user", "Archive legacy kiln logs to old workshop drawer", entry.Behavior, 1, false)
	stH.S.Entries["synth-bk-ledger-read"] = makeEntry("synth-bk-ledger-read", "Sort legacy slip samples by old shelf number", entry.Behavior, 1, false)
	stH.S.Entries["synth-bk-ov-read"] = makeEntry("synth-bk-ov-read", "Sketch studio floor plans in graphite before ink", entry.Behavior, 1, false)
	if err := stH.Save(); err != nil {
		t.Fatal(err)
	}

	ls := ledger.NewState()
	ls.Rules["lr-synth-user-ws"] = &ledger.LedgerRule{
		ID: "lr-synth-user-ws", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityCheck,
		Text: "Archive legacy kiln logs to old workshop drawer", Status: ledger.StatusActive,
		Origin: ledger.OriginUserAuthored, UserEdited: true,
		EvidenceIDs: []string{"synth-bk-ledger-user"}, EvidenceCount: 2, LastEvidenceAt: "2026-12-08",
	}
	ls.Rules["lr-synth-read-ws"] = &ledger.LedgerRule{
		ID: "lr-synth-read-ws", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityCheck,
		Text: "Sort legacy slip samples by old shelf number", Status: ledger.StatusActive,
		Origin: ledger.OriginUserAuthored, UserEdited: true,
		EvidenceIDs: []string{"synth-bk-ledger-read"}, EvidenceCount: 2, LastEvidenceAt: "2026-12-08",
	}
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatal(err)
	}

	ovH, err := overview.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := ovH.Update(func(s *overview.State) (bool, error) {
		s.Patterns["ov:1020304050"] = &overview.Pattern{
			ID: "ov:1020304050", Facet: string(entry.Judgement), Kind: overview.KindPrinciple,
			Lifecycle: overview.Core, Text: "Sketch studio floor plans in graphite before ink",
			EvidenceIDs: []string{"synth-bk-ov-read"}, ScenesCount: 3, SourcesCount: 4, UniqueQuotes: 3, LastEvidence: "2026-12-08",
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	evLedgerUserWS := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At: "2026-12-08T10:00:00Z", Type: settle.ApplicabilityNotHere, Group: "lr-synth-user-ws",
		Dimension: settle.CorrectionDimensionPlace, Place: &settle.Place{System: settle.SystemPersona},
		By:     settle.ApplicabilityByUser,
		Origin: settle.OriginImport,
		Basis:  settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-ws-u1", Day: "2026-12-08"},
	})
	evLedgerReadWS := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At: "2026-12-08T10:01:00Z", Type: settle.ApplicabilityNotHere, Group: "lr-synth-read-ws",
		Dimension: settle.CorrectionDimensionPlace, Place: &settle.Place{System: settle.SystemPersona},
		By:     settle.ApplicabilityByReading,
		Origin: settle.OriginImport,
		Basis:  settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Ref: "draft/synth-ws-r1", Day: "2026-12-08"},
	})
	evOvReadMain := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At: "2026-12-08T10:02:00Z", Type: settle.ApplicabilityNotHere, Group: "ov:pattern:1020304050",
		Dimension: settle.CorrectionDimensionPlace, Place: &settle.Place{System: settle.SystemPersona, Space: "main"},
		By:    settle.ApplicabilityByReading,
		Basis: settle.ApplicabilityBasis{Kind: settle.BasisDraftRuling, Ref: "draft/synth-ov-r1", Day: "2026-12-08"},
	})
	if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{evLedgerUserWS, evLedgerReadWS, evOvReadMain}); err != nil {
		t.Fatal(err)
	}

	// 1. Under -list applicability with Hub wire applicability enabled (default -wire-hub-caps):
	// exit-audit must pass completely with zero mismatches, zero missing carrier groups,
	// zero regression violations, and budget_skipped == 0.
	rep, err := runExitAudit(exitAuditOpts{
		State:         dir,
		Today:         today,
		Lang:          "en",
		ResidentBytes: 32768,
		List:          memsrc.StandingProfileApplicability,
		ClaimsRead:    curate.ClaimsReadOn,
	})
	if err != nil {
		t.Fatalf("runExitAudit(applicability carrier+whole_system): %v", err)
	}
	if !rep.Pass || len(rep.Failures) != 0 {
		t.Fatalf("exit-audit applicability must pass cleanly: pass=%v failures=%+v per_turn=%+v log=%+v reg=%+v",
			rep.Pass, rep.Failures, rep.Exits[0], rep.Log, rep.Regression)
	}
	if rep.Log.ImportedWholeSystemExclusions != 2 || len(rep.Log.MissingGroups) != 0 {
		t.Fatalf("log report = %+v, want ImportedWholeSystemExclusions=2 MissingGroups=0", rep.Log)
	}
	if len(rep.Regression.Violations) != 0 || len(rep.Regression.Unverifiable) != 0 {
		t.Fatalf("regression report = %+v, want zero violations/unverifiable", rep.Regression)
	}
	if len(rep.Exits) == 0 || rep.Exits[0].Name != exitAuditPerTurn || rep.Exits[0].Lines == 0 {
		t.Fatalf("per_turn exit missing or empty: %+v", rep.Exits)
	}
	if len(rep.Exits[0].Mismatch) != 0 || len(rep.Exits[0].Expired) != 0 || len(rep.Exits[0].ConditionDropped) != 0 {
		t.Fatalf("per_turn exit had findings: %+v", rep.Exits[0])
	}
	if rep.PerTurn.BudgetSkipped == nil || *rep.PerTurn.BudgetSkipped != 0 {
		t.Fatalf("per_turn.budget_skipped = %v, want 0", rep.PerTurn.BudgetSkipped)
	}

	// 2. Verify live production non-session boundary:
	// - Without wire_applicability (Session == nil, WireApplicabilityActive == false), the user-grade
	//   whole-system excluded carrier (lr-synth-user-ws) is omitted by the extension, whereas
	//   reading-grade carrier restrictions take effect only when wire_applicability=on and the hub
	//   filters per session.
	st, err := readState(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	src, err := loadOfflineExitSources(dir)
	if err != nil {
		t.Fatal(err)
	}
	claimsIn := buildSharedClaimsInput(st, dir, curate.ClaimsReadOn, nil, nil, true)
	extras := offlineExitExtrasWithOptions(st, src, nil, today, ledger.DefaultPolicy(), true, true, claimsIn)

	noWireOpts := newResidentCompileOptions(today, memsrc.StandingProfileApplicability, claimsIn)
	noWireOpts.UnifiedLine = true
	noWireOpts.WireApplicabilityActive = false
	noWireCands, _ := memsrc.CompileResidentWithOptions(st, extras, memsrc.ApplicabilityMaxResidentBytes, noWireOpts)
	noWireIDs := map[string]bool{}
	for _, c := range noWireCands {
		noWireIDs[c.ID] = true
	}
	if noWireIDs["lr-synth-user-ws"] {
		t.Fatal("user-grade whole-system excluded carrier lr-synth-user-ws must be omitted when wire is unavailable")
	}
	if !noWireIDs["synth-keep-main"] {
		t.Fatal("active global entry synth-keep-main missing from standing")
	}
	if !noWireIDs["lr-synth-read-ws"] || !noWireIDs["ov:pattern:1020304050"] {
		t.Fatalf("reading-grade carrier restrictions should stay on non-session wire-off path (enforced by hub when wire_applicability=on); got=%v", noWireIDs)
	}

	// With wire_applicability enabled on memory.entries (Session == nil), the reading-grade carriers
	// carry wire where.excluded so the hub filters them out per session.
	wireRes, _, err := memsrc.HubPageWith(st, nil, extras, memsrc.Params{
		Contribution:      memorySourceID,
		Limit:             200,
		ResidentBytes:     memsrc.ApplicabilityMaxResidentBytes,
		AsOfDay:           today,
		StandingProfile:   memsrc.StandingProfileApplicability,
		UnifiedLine:       true,
		ClaimsSource:      claimsIn.Source,
		WireApplicability: true,
		WireHubReincluded: true,
		WireSource:        claimsIn.Source,
		WireBase: memsrc.WireReadingBase{
			KnownProjects:  claimsIn.Base.KnownProjects,
			MainSpaceNames: claimsIn.Base.MainSpaceNames,
		},
	})
	if err != nil {
		t.Fatalf("HubPageWith(wire on): %v", err)
	}
	wireByID := map[string]memsrc.Entry{}
	for _, e := range wireRes.Entries {
		wireByID[e.ID] = e
	}
	wantWireExcl := map[string]settle.WirePlace{
		"lr-synth-user-ws":      {Kind: settle.WirePlaceSystem, ID: settle.HubSystemPersona},
		"lr-synth-read-ws":      {Kind: settle.WirePlaceSystem, ID: settle.HubSystemPersona},
		"ov:pattern:1020304050": {Kind: settle.WirePlaceSpace, ID: "main"},
	}
	for id, wantPlace := range wantWireExcl {
		ent, ok := wireByID[id]
		if !ok {
			t.Fatalf("wire memory.entries missing carrier %s", id)
		}
		if ent.Where == nil || len(ent.Where.Excluded) != 1 || ent.Where.Excluded[0].Kind != wantPlace.Kind || ent.Where.Excluded[0].ID != wantPlace.ID {
			t.Fatalf("wire memory.entries carrier %s where = %+v, want excluded [%+v]", id, ent.Where, wantPlace)
		}
	}
}

func buildAppApplicabilityE2EFixture(t *testing.T) (string, *app) {
	t.Helper()
	dir := buildLargeApplicabilityAuditFixture(t)
	stH, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	mainCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}
	shedCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Ws: "project-shed", Cls: string(entry.SessionCodingAgent), Ro: "user"}

	// 1. User-grade partially excluded rule (excluded in project-orchard).
	exclEntry := &entry.Entry{
		ID: "synth-e2e-excl", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
		Text:   "Measure greenhouse tray humidity before watering winter fern cuttings",
		Choice: "Measure greenhouse tray humidity before watering winter fern cuttings",
		Count:  3, First: "2026-11-01", Last: "2026-12-08",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-e2e-excl", Day: "2026-12-08",
			SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf,
			Quote: "Measure greenhouse tray humidity before watering winter fern cuttings",
		}},
	}
	exclEntry.Claims = buildRootApplicabilityClaims(t, exclEntry,
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		mainCoord, "2026-12-08",
	)
	stH.S.Entries[exclEntry.ID] = exclEntry

	// 2. Pinned user guardrail with NO main-conversation provenance (subordinate shed origin).
	pinnedGr := &entry.Entry{
		ID: "synth-e2e-pinned-gr", Facet: entry.Interaction, Kind: entry.KindRule, Status: entry.Stable, Origin: entry.SelfReport,
		Text:   "Never label unverified botanical specimens as museum archival stock",
		Choice: "Never label unverified botanical specimens as museum archival stock",
		Pinned: true, GuardrailExempt: true,
		Count: 3, First: "2026-11-01", Last: "2026-12-08",
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-e2e-pinned-gr", Day: "2026-12-08",
			Workspace: "project-shed", SessionClass: entry.SessionCodingAgent, Role: "user", Who: entry.WhoSelf,
			Quote: "Never label unverified botanical specimens as museum archival stock",
		}},
	}
	pinnedGr.Claims = buildRootApplicabilityClaims(t, pinnedGr,
		entry.ClaimKey{Ss: entry.ClaimStated, D: true},
		shedCoord, "2026-12-08",
	)
	stH.S.Entries[pinnedGr.ID] = pinnedGr

	if err := stH.Save(); err != nil {
		t.Fatal(err)
	}

	evExcl := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At: "2026-12-08T11:00:00Z", Type: settle.ApplicabilityNotHere, Group: exclEntry.ID,
		Dimension: settle.CorrectionDimensionPlace, Place: &settle.Place{System: settle.SystemPersona, Project: "project-orchard"},
		By:    settle.ApplicabilityByUser,
		Basis: settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-e2e-u1", Day: "2026-12-08", N: 1},
	})
	if _, _, err := store.AppendApplicabilityCorrections(dir, []settle.ApplicabilityLogEvent{evExcl}); err != nil {
		t.Fatal(err)
	}

	ledH, err := ledger.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ovH, err := overview.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	pt, err := portrait.LoadExisting(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := &curate.Curator{
		St:   stH,
		Cfg:  curate.Defaults(),
		Loc:  time.UTC,
		Live: &curate.Live{},
	}
	c.Publish()
	a := &app{
		c:            c,
		dataDir:      dir,
		ov:           ovH,
		led:          ledH,
		portraitSnap: pt,
	}
	return dir, a
}

func TestAppApplicabilityEndToEndProductionPath(t *testing.T) {
	t.Setenv(memsrc.StandingProfileEnv, "")
	memsrc.ClearPagePoolCache()
	dir, a := buildAppApplicabilityE2EFixture(t)

	// Configure Hub capabilities and apply the full target switch combination via one UpdateConfig call.
	a.setHubCapabilities([]string{
		wire.HubCapabilityMemoryApplicability,
		wire.HubCapabilityMemoryApplicabilityReincluded,
	})
	if err := a.UpdateConfig(json.RawMessage(`{"claims_read":"on","wire_applicability":true,"standing_profile":"applicability","resident_bytes":32768}`)); err != nil {
		t.Fatalf("UpdateConfig(full applicability+wire+claims): %v", err)
	}

	// Page through memoryPage with Limit=25 so yielded items appear on subsequent pages.
	type seenEntry struct {
		ent     memsrc.Entry
		pageIdx int
	}
	seen := map[string]seenEntry{}
	var page0StandingBytes int
	cursor := ""
	totalPages := 0
	for pageIdx := 0; pageIdx < 20; pageIdx++ {
		res, _, err := a.memoryPage(memsrc.Params{
			Contribution: memorySourceID,
			Limit:        25,
			After:        cursor,
			AsOfDay:      "2026-12-09",
		})
		if err != nil {
			t.Fatalf("memoryPage(page=%d): %v", pageIdx, err)
		}
		if pageIdx == 0 {
			page0StandingBytes = res.StandingBytes
		}
		totalPages++
		for _, e := range res.Entries {
			seen[e.ID] = seenEntry{ent: e, pageIdx: pageIdx}
		}
		if !res.HasMore {
			break
		}
		cursor = res.After
	}

	// 1. Declared standing_bytes is 32768.
	if page0StandingBytes != 32768 {
		t.Fatalf("page0 StandingBytes = %d, want 32768", page0StandingBytes)
	}
	if totalPages < 2 {
		t.Fatalf("expected multi-page memoryPage walk (>=2 pages), got %d", totalPages)
	}

	// 2. User-grade excluded entry carries where.excluded for project-orchard AND does not appear in project-orchard.
	excl, ok := seen["synth-e2e-excl"]
	if !ok {
		t.Fatal("synth-e2e-excl missing from memoryPage entries")
	}
	if !excl.ent.Standing {
		t.Fatal("synth-e2e-excl should remain standing with wire exclusion carried for hub filtering")
	}
	if excl.ent.Where == nil || len(excl.ent.Where.Excluded) != 1 ||
		excl.ent.Where.Excluded[0].Kind != settle.WirePlaceProject ||
		excl.ent.Where.Excluded[0].ID != "project-orchard" {
		t.Fatalf("synth-e2e-excl where = %+v, want excluded [{project project-orchard}]", excl.ent.Where)
	}
	// Verify the same reading hides synth-e2e-excl in project-orchard while showing it in main.
	st, err := readState(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	claimsIn := buildSharedClaimsInput(st, dir, curate.ClaimsReadOn, nil, nil, true)
	exclReading := exitline.ReadingFromEntriesResolved(claimsIn.Source, "synth-e2e-excl", []*entry.Entry{st.Entries["synth-e2e-excl"]}, claimsIn.Base).Reading
	orchSess := settle.SessionFacts{Place: settle.Place{System: settle.SystemPersona, Project: "project-orchard"}, Actor: settle.ActorMain, Now: "2026-12-09"}
	mainSess := settle.SessionFacts{Place: settle.Place{System: settle.SystemPersona}, MainConversation: true, Actor: settle.ActorMain, Now: "2026-12-09"}
	if settle.MatchClaims(exclReading, orchSess).Shown {
		t.Fatal("synth-e2e-excl must NOT appear in excluded place project-orchard")
	}
	if !settle.MatchClaims(exclReading, mainSess).Shown {
		t.Fatal("synth-e2e-excl must still appear in main conversation")
	}

	// 3. Pinned user guardrail without main-conversation provenance stays in the standing list.
	pinned, ok := seen["synth-e2e-pinned-gr"]
	if !ok || !pinned.ent.Standing {
		t.Fatalf("pinned guardrail without main provenance must stay standing; got ok=%v standing=%v", ok, pinned.ent.Standing)
	}

	// 4. Yielded Tier-1 project-orchard entries appear on subsequent pages with standing:false and project subjects intact.
	yieldedSubsequentCount := 0
	for i := 0; i < 45; i++ {
		id := fmt.Sprintf("synth-orch-%02d", i)
		se, ok := seen[id]
		if !ok {
			t.Fatalf("tier-1 entry %s missing from paged memory.entries", id)
		}
		if !se.ent.Standing {
			if se.pageIdx < 1 {
				t.Fatalf("yielded non-standing entry %s appeared on page 0 instead of subsequent page", id)
			}
			if !slices.Contains(se.ent.Subjects, "project-orchard") || !slices.Contains(se.ent.Subjects, "scope:project:project-orchard") {
				t.Fatalf("yielded entry %s missing project recall subjects: %v", id, se.ent.Subjects)
			}
			yieldedSubsequentCount++
		}
	}
	if yieldedSubsequentCount < 10 {
		t.Fatalf("expected >=10 yielded tier-1 entries on subsequent pages, got %d", yieldedSubsequentCount)
	}
}

func TestAppApplicabilityWithClaimsOffShadowAndWarnings(t *testing.T) {
	t.Setenv(memsrc.StandingProfileEnv, "")
	memsrc.ClearPagePoolCache()
	dir, a := buildAppApplicabilityE2EFixture(t)
	a.setHubCapabilities([]string{
		wire.HubCapabilityMemoryApplicability,
		wire.HubCapabilityMemoryApplicabilityReincluded,
	})

	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origOut)

	// 1. claims_read=off + standing_profile=applicability: uses legacy reading, no corrections, no error, logs warning.
	for _, mode := range []string{curate.ClaimsReadOff, curate.ClaimsReadShadow} {
		logBuf.Reset()
		cfgJSON := fmt.Sprintf(`{"claims_read":%q,"wire_applicability":true,"standing_profile":"applicability","resident_bytes":32768}`, mode)
		if err := a.UpdateConfig(json.RawMessage(cfgJSON)); err != nil {
			t.Fatalf("UpdateConfig(%s+applicability): %v", mode, err)
		}
		res, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 200, AsOfDay: "2026-12-09"})
		if err != nil {
			t.Fatalf("memoryPage(%s+applicability): %v", mode, err)
		}
		if res.StandingBytes != 32768 || len(res.Entries) == 0 {
			t.Fatalf("(%s+applicability) StandingBytes=%d len=%d, want 32768 and >0", mode, res.StandingBytes, len(res.Entries))
		}
		foundExcl := false
		for _, e := range res.Entries {
			if e.ID == "synth-e2e-excl" {
				foundExcl = true
				if e.Where != nil {
					t.Fatalf("(%s+applicability) must not attach wire where when claims_read=%s: %+v", mode, mode, e.Where)
				}
			}
		}
		if !foundExcl {
			t.Fatalf("(%s+applicability) missing synth-e2e-excl in memoryPage output", mode)
		}
		wantWarn := fmt.Sprintf("standing_profile=applicability active with claims_read=%s", mode)
		if !strings.Contains(logBuf.String(), wantWarn) {
			t.Fatalf("(%s+applicability) missing warning %q in log: %q", mode, wantWarn, logBuf.String())
		}
	}

	// 2. Switching to applicability while resident_bytes stays at 1400 still declares standing_bytes=32768 and logs warning.
	logBuf.Reset()
	if err := a.UpdateConfig(json.RawMessage(`{"claims_read":"on","wire_applicability":true,"standing_profile":"applicability","resident_bytes":1400}`)); err != nil {
		t.Fatalf("UpdateConfig(applicability+1400): %v", err)
	}
	res1400, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 200, AsOfDay: "2026-12-09"})
	if err != nil {
		t.Fatalf("memoryPage(applicability+1400): %v", err)
	}
	if res1400.StandingBytes != 32768 {
		t.Fatalf("applicability+1400 StandingBytes = %d, want fixed 32768", res1400.StandingBytes)
	}
	if !strings.Contains(logBuf.String(), "resident_bytes=1400") {
		t.Fatalf("expected resident_bytes=1400 warning in log, got %q", logBuf.String())
	}

	// 3. claims_read=on + applicability with unreadable applicability-corrections.jsonl: degrades cleanly and logs warning.
	corrPath := filepath.Join(dir, store.ApplicabilityCorrectionsFile)
	if err := os.WriteFile(corrPath, []byte("{corrupt-json-line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	logBuf.Reset()
	if err := a.UpdateConfig(json.RawMessage(`{"claims_read":"on","wire_applicability":true,"standing_profile":"applicability","resident_bytes":32768}`)); err != nil {
		t.Fatalf("UpdateConfig(corrupt log): %v", err)
	}
	resCorrupt, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 200, AsOfDay: "2026-12-09"})
	if err != nil {
		t.Fatalf("memoryPage(corrupt log): %v", err)
	}
	if len(resCorrupt.Entries) == 0 {
		t.Fatal("memoryPage(corrupt log) returned empty entries")
	}
	for _, e := range resCorrupt.Entries {
		if e.ID == "synth-e2e-excl" && e.Where != nil {
			t.Fatalf("corrupt correction log must degrade and withhold wire where: %+v", e.Where)
		}
	}
	if !strings.Contains(logBuf.String(), "applicability-corrections.jsonl is unreadable") {
		t.Fatalf("expected unreadable correction log warning, got %q", logBuf.String())
	}
}
