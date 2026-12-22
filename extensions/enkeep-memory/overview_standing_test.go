package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ovmigrate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// All fixtures in this file are 100% synthetic, neutral English placeholders with zero production or personal data.

func buildSynthetic1107StrictFixture() (*store.State, *ledger.State, *overview.State, string) {
	day := "2026-10-28"
	leafID := "i-synth-1107-leaf"
	ruleID := "lr-synth-1107-strict"

	st := &store.State{
		Version:    store.Version,
		ActiveDays: []string{"2026-10-12", "2026-10-19", "2026-10-26", "2026-10-27", day},
		Entries: map[string]*entry.Entry{
			leafID: {
				ID:        leafID,
				Facet:     entry.Interaction,
				Grain:     entry.Action,
				Type:      "correction",
				Text:      "Always archive verification logs before closing a ticket",
				Status:    entry.Stable,
				Origin:    entry.Behavior,
				Count:     4,
				First:     "2026-10-12",
				Last:      "2026-10-27",
				LedgerRef: ruleID,
				Tagged:    true,
				Evidence: []entry.Evidence{
					{
						Source:    entry.SrcAssistant,
						Ref:       "chats/persona-alpha",
						Day:       "2026-10-12",
						N:         1,
						Who:       entry.WhoSelf,
						Authority: entry.AuthDirectSelfCorrection,
						Quote:     "Please archive verification logs before closing any ticket",
					},
					{
						Source:    entry.SrcAgent,
						Ref:       "agents/host-a/sess-1",
						Day:       "2026-10-19",
						N:         2,
						Who:       entry.WhoSelf,
						Authority: entry.AuthDirectSelfCorrection,
						Quote:     "Do not close tickets without archiving verification logs first",
					},
					{
						Source:    entry.SrcAssistant,
						Ref:       "chats/persona-beta",
						Day:       "2026-10-26",
						N:         3,
						Who:       entry.WhoSelf,
						Authority: entry.AuthDirectSelfCorrection,
						Quote:     "Stop closing tickets before verification logs are archived",
					},
					{
						Source:    entry.SrcAgent,
						Ref:       "agents/host-a/sess-2",
						Day:       "2026-10-27",
						N:         4,
						Who:       entry.WhoSelf,
						Authority: entry.AuthDirectSelfCorrection,
						Quote:     "Again, archive verification logs prior to ticket closure",
					},
				},
			},
		},
	}

	ls := ledger.NewState()
	ls.Rules[ruleID] = &ledger.LedgerRule{
		ID:                 ruleID,
		Kind:               ledger.KindRule,
		Scope:              "global",
		Text:               "Always archive verification logs before closing a ticket",
		Status:             ledger.StatusActive,
		Origin:             ledger.OriginExtracted,
		PermissionPolarity: ledger.PermissionRestrictOrVerify,
		EvidenceIDs:        []string{leafID},
		EvidenceCount:      4,
		DistinctDays:       []string{"2026-10-12", "2026-10-19", "2026-10-26", "2026-10-27"},
		FirstSeen:          "2026-10-12",
		LastEvidenceAt:     "2026-10-27",
		PromotionBasis: &ledger.PromotionBasis{
			ISOWeeks:   3,
			SceneTypes: []string{"assistant", "agent"},
			QuoteIDs:   []string{"q1", "q2", "q3", "q4"},
			Method:     ledger.PromotionMethod1107Strict,
		},
	}

	// Overview contract pattern sharing leafID lineage, with deliberately dissimilar wording
	// (below J=0.40/O=0.60 wording coverage) and high violation count that would otherwise
	// synthesize a competing [硬] rule if Migrate fell back to shadow policy.
	ov := &overview.State{
		Version: 1,
		Patterns: map[string]*overview.Pattern{
			"ov:synth-contract-01": {
				ID:             "ov:synth-contract-01",
				Kind:           overview.KindContract,
				Facet:          string(entry.Interaction),
				Lifecycle:      overview.Core,
				Text:           "Never finalize delivery handoffs without attaching concrete checksum evidence",
				EvidenceIDs:    []string{leafID},
				Created:        "2026-10-12",
				LastEvidence:   "2026-10-27",
				ScenesCount:    3,
				SourcesCount:   3,
				UniqueQuotes:   4,
				ViolationCount: 4,
			},
		},
	}
	return st, ls, ov, day
}

// TestRunShadowStanding_ActivePolicyDoesNotSwallow1107Strict verifies P1:
// RunShadowStanding propagates in.Policy to ovmigrate.Migrate so an existing 1107_strict active
// rule enters the lineage index under standing_auto_promote=active instead of being swallowed by
// a newly synthesized [硬] overview rule.
func TestRunShadowStanding_ActivePolicyDoesNotSwallow1107Strict(t *testing.T) {
	st, ls, ov, day := buildSynthetic1107StrictFixture()
	pol := ledger.DefaultPolicy()
	pol.StandingAutoPromoteMode = ledger.StandingAutoPromoteActive
	pol = pol.Normalized()

	// Sanity check: the synthetic rule is StandingQualified under active, and NOT under shadow.
	shadowPol := ledger.DefaultPolicy()
	r := ls.Rules["lr-synth-1107-strict"]
	if !ls.StandingQualified(r, st, day, pol) {
		t.Fatalf("fixture setup invalid: expected %s to be StandingQualified under active policy", r.ID)
	}
	if ls.StandingQualified(r, st, day, shadowPol) {
		t.Fatalf("fixture setup invalid: expected %s to be excluded under shadow policy", r.ID)
	}

	run := RunShadowStanding(ShadowInput{
		St:         st,
		Overview:   ov,
		Ledger:     ls,
		Policy:     pol,
		Room:       16384,
		Mode:       curate.OverviewStandingShadow,
		Day:        day,
		Thresholds: ledger.DefaultClassThresholds(),
	})

	if run.Report.Checks.SchemeASwallowedNew != 0 {
		t.Fatalf("SchemeASwallowedNew = %d, want 0 (checks=%+v)", run.Report.Checks.SchemeASwallowedNew, run.Report.Checks)
	}
	if !run.Report.ChecksOK {
		t.Fatalf("ChecksOK = false, want true (checks=%+v)", run.Report.Checks)
	}
	if run.Migration.Stats.CoveredExisting != 1 {
		t.Fatalf("CoveredExisting = %d, want 1 (stats=%+v, outcomes=%+v)", run.Migration.Stats.CoveredExisting, run.Migration.Stats, run.Migration.Outcomes)
	}
	if run.Migration.Stats.RulesHard != 0 {
		t.Fatalf("RulesHard = %d, want 0 (stats=%+v)", run.Migration.Stats.RulesHard, run.Migration.Stats)
	}
	if run.Migration.Stats.RulesNew != 0 {
		t.Fatalf("RulesNew = %d, want 0 (stats=%+v)", run.Migration.Stats.RulesNew, run.Migration.Stats)
	}
	if len(run.Migration.Outcomes) != 1 || run.Migration.Outcomes[0].Target != ovmigrate.TargetCovered || run.Migration.Outcomes[0].CoveredBy != "lineage" {
		t.Fatalf("unexpected migration outcomes: %+v", run.Migration.Outcomes)
	}

	foundInNewC := false
	for _, c := range run.NewC {
		if c.ID == r.ID {
			foundInNewC = true
			break
		}
	}
	if !foundInNewC {
		var ids []string
		for _, c := range run.NewC {
			ids = append(ids, c.ID)
		}
		t.Fatalf("existing 1107_strict rule %s missing from run.NewC: %v", r.ID, ids)
	}
}

// TestSyncOverviewSingleSource_ActivePolicyPropagates verifies P1:
// syncOverviewSingleSource reads a.ledgerPolicy() outside h.Update and passes it to ovmigrate.Migrate
// so weekly/monthly sync under overview_standing=single + standing_auto_promote=active does not
// synthesize duplicate OriginOverviewSynth rules on top of existing 1107_strict rules.
func TestSyncOverviewSingleSource_ActivePolicyPropagates(t *testing.T) {
	t.Setenv(curate.StandingAutoPromoteEnv, "")
	t.Setenv(curate.OverviewStandingEnv, "")

	dir := t.TempDir()
	stData, lsData, ovData, _ := buildSynthetic1107StrictFixture()

	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st.S.ActiveDays = stData.ActiveDays
	st.S.Entries = stData.Entries
	if err := st.Save(); err != nil {
		t.Fatalf("store.Save: %v", err)
	}
	if err := ledger.SaveState(dir, lsData); err != nil {
		t.Fatalf("ledger.SaveState: %v", err)
	}
	ovRaw, err := json.Marshal(ovData)
	if err != nil {
		t.Fatalf("marshal overview: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, overview.File), ovRaw, 0o600); err != nil {
		t.Fatalf("write overview: %v", err)
	}

	cfg := curate.Defaults()
	cfg.OverviewStanding = curate.OverviewStandingSingle
	cfg.StandingAutoPromote = ledger.StandingAutoPromoteActive

	a := newApp()
	a.pubDebounce = -1
	t.Cleanup(func() { a.Close() })
	a.c = &curate.Curator{
		St:   st,
		Cfg:  cfg,
		Loc:  time.UTC,
		Live: &curate.Live{},
	}
	a.openOverview(dir)
	a.openLedger(dir)

	a.syncOverviewSingleSource(st.S)

	after := a.ledgerSnapshot()
	if after == nil {
		t.Fatal("ledger snapshot is nil after syncOverviewSingleSource")
	}
	if after.Rules["lr-synth-1107-strict"] == nil {
		t.Fatal("existing 1107_strict rule disappeared after syncOverviewSingleSource")
	}
	for id, r := range after.Rules {
		if r != nil && r.Origin == ledger.OriginOverviewSynth {
			t.Fatalf("syncOverviewSingleSource unexpectedly synthesized duplicate overview rule %s (%q) despite active policy", id, r.Text)
		}
	}

	// Ensure compiled standing under single-source still keeps the existing 1107_strict rule.
	cands, _ := memsrc.CompileResident(st.S, []memsrc.Extra{{LedgerItems: after.ExportResidentWithPolicy(st.S, "2026-10-28", a.ledgerPolicy())}}, 16384)
	found := false
	for _, c := range cands {
		if c.ID == "lr-synth-1107-strict" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("existing 1107_strict rule missing from compiled standing after sync: %+v", cands)
	}
}
