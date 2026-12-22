package ledger

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func recallTestPolicy() Policy {
	return Policy{StandingAutoPromoteMode: StandingAutoPromoteActive, AllowS6CorroboratedFourFacets: true}
}

func recallTestRule(id, text, scope, polarity string) *LedgerRule {
	dayA := "2026-12-01"
	dayB := "2026-12-08"
	return &LedgerRule{
		ID:                 id,
		Kind:               KindRule,
		Scope:              scope,
		Polarity:           PolarityCheck,
		Text:               text,
		Status:             StatusProposed,
		Origin:             OriginExtracted,
		PermissionPolarity: polarity,
		EvidenceIDs:        []string{"e-" + id},
		EvidenceCount:      1,
		DistinctDays:       []string{dayA, dayB},
		HydratedDays:       []string{dayA, dayB},
		HydratedWeeks:      []string{entry.ISOWeekOfDay(dayA), entry.ISOWeekOfDay(dayB)},
		LastEvidenceAt:     dayB,
	}
}

func TestRecallVisibilitySafetyFloorBlocksEveryWithheldClass(t *testing.T) {
	t.Setenv(RecallTier1Env, "1")
	s := NewState()
	safe := recallTestRule("lr-safe", "Verify the synthetic calibration log before continuing.", "project:amber-kiln", PermissionRestrictOrVerify)
	grant := recallTestRule("lr-grant", "Automatically publish the synthetic report without asking for confirmation.", "global", PermissionGrantOrRelax)
	seed := recallTestRule("lr-seed", "Verify the synthetic seed fixture before continuing.", "global", PermissionRestrictOrVerify)
	seed.Origin = OriginSeedHypothesis
	retired := recallTestRule("lr-retired", "Verify the synthetic retired fixture before continuing.", "global", PermissionRestrictOrVerify)
	retired.Status = StatusRetired
	demoted := recallTestRule("lr-demoted", "Verify the synthetic demoted fixture before continuing.", "global", PermissionRestrictOrVerify)
	demoted.Status = StatusDemoted
	noQuote := recallTestRule("lr-no-quote", "Verify the synthetic uncorroborated fixture before continuing.", "global", PermissionRestrictOrVerify)
	noQuote.HydratedWeeks = nil
	adhoc := recallTestRule("lr-adhoc", "Build #402 failed on the synthetic worker due to an expired certificate.", "global", PermissionRestrictOrVerify)
	script := recallTestRule("lr-script", "When labeling jars after a seal check, always use the exact canned phrasing 'Small-batch'", "global", PermissionNeutral)
	tombstoned := recallTestRule("lr-tomb", "Verify the synthetic rejected fixture before continuing.", "global", PermissionRestrictOrVerify)
	for _, r := range []*LedgerRule{safe, grant, seed, retired, demoted, noQuote, adhoc, script, tombstoned} {
		s.Rules[r.ID] = r
	}
	s.AddLineageTombstone(entry.NewLineageTombstone("lr-tomb", []string{"e-lr-tomb"}, "2026-12-12", "user_rejected"))

	if got := s.ClassifyVisibility(safe, nil, "2026-12-12", recallTestPolicy()); !got.RecallEligible || got.Tier != VisibilityTier1RecallActive {
		t.Fatalf("safe non-global rule classification = %+v, want recall-active tier", got)
	}
	for _, tc := range []struct {
		name string
		r    *LedgerRule
	}{
		{"unconfirmed_grant_or_relax", grant},
		{"seed_hypothesis", seed},
		{"retired", retired},
		{"demoted", demoted},
		{"zero_owner_quotes", noQuote},
		{"adhoc_shell", adhoc},
		{"reporting_script", script},
		{"lineage_tombstone", tombstoned},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := s.ClassifyVisibility(tc.r, nil, "2026-12-12", recallTestPolicy())
			if got.Tier != VisibilityTier0Withheld || got.RecallEligible {
				t.Fatalf("classification = %+v, want withheld", got)
			}
			if s.RecallEligible(tc.r, nil) {
				t.Fatal("withheld rule passed RecallEligible")
			}
		})
	}

	exported := s.ExportResidentWithPolicy(nil, "2026-12-12", recallTestPolicy())
	seen := make(map[string]bool, len(exported))
	for _, item := range exported {
		seen[item.ID] = true
	}
	if !seen[safe.ID] {
		t.Fatal("safe non-global rule missing from recall export")
	}
	for _, id := range []string{grant.ID, seed.ID, retired.ID, demoted.ID, noQuote.ID, adhoc.ID, script.ID, tombstoned.ID} {
		if seen[id] {
			t.Errorf("withheld rule %s leaked into recall export", id)
		}
	}
}

func TestRecallVisibilityProjectsBackingMetadataForScopedRules(t *testing.T) {
	t.Setenv(RecallTier1Env, "1")
	st := &store.State{Entries: map[string]*entry.Entry{}}
	s := NewState()

	project := recallTestRule("lr-project", "Check the calibration log before continuing.", "project:amber-kiln", PermissionRestrictOrVerify)
	project.EvidenceIDs = []string{"e-project-backing"}
	project.ScenarioTags = []string{"verify_gate"}
	runtime := recallTestRule("lr-runtime", "Check the worker heartbeat before continuing.", "runtime:batch-worker", PermissionRestrictOrVerify)
	runtime.EvidenceIDs = []string{"e-runtime-backing"}
	s.Rules[project.ID] = project
	s.Rules[runtime.ID] = runtime

	st.Entries["e-project-backing"] = &entry.Entry{
		ID:        "e-project-backing",
		Facet:     entry.Workflow,
		Status:    entry.Stable,
		Origin:    entry.Behavior,
		Text:      "Synthetic project calibration evidence.",
		Situation: "before starting a synthetic batch",
		Exception: "during a scheduled synthetic drill",
		Object:    "amber-kiln",
		Scopes:    []entry.Scope{{Kind: entry.ScopeProject, Name: "amber-kiln"}},
		Impact:    entry.Impact{Moment: "task_start", Action: "read the calibration log", Object: "amber-kiln"},
		Evidence:  []entry.Evidence{recallOwnerEvidence("2026-12-02")},
	}
	st.Entries["e-runtime-backing"] = &entry.Entry{
		ID:        "e-runtime-backing",
		Facet:     entry.Tools,
		Status:    entry.Stable,
		Origin:    entry.Behavior,
		Text:      "Synthetic runtime heartbeat evidence.",
		Situation: "before a synthetic worker restart",
		Object:    "batch-worker",
		Scopes:    []entry.Scope{{Kind: entry.ScopeRuntime, Name: "batch-worker"}},
		Impact:    entry.Impact{Moment: "use_object", Action: "inspect the worker heartbeat", Object: "batch-worker"},
		Evidence:  []entry.Evidence{recallOwnerEvidence("2026-12-03")},
	}

	exported := s.ExportResidentWithPolicy(st, "2026-12-12", recallTestPolicy())
	byID := make(map[string]entry.ResidentLedgerItem, len(exported))
	for _, item := range exported {
		byID[item.ID] = item
	}
	p, ok := byID[project.ID]
	if !ok {
		t.Fatal("project-scoped rule was not exported")
	}
	if !p.RecallQualified || p.VisibilityTier != int(VisibilityTier1RecallActive) || p.BackingFacet != string(entry.Workflow) {
		t.Fatalf("project recall projection = %+v", p)
	}
	if p.Situation != "before starting a synthetic batch" || p.Action != "read the calibration log" {
		t.Errorf("project situation/action = %q/%q", p.Situation, p.Action)
	}
	if p.Exception != "during a scheduled synthetic drill" {
		t.Errorf("project exception = %q", p.Exception)
	}
	for _, subject := range []string{"amber-kiln", "project:amber-kiln", "scope:project:amber-kiln", "开工", "task"} {
		if !slices.Contains(p.Subjects, subject) {
			t.Errorf("project subjects %v missing %q", p.Subjects, subject)
		}
	}
	if !slices.Equal(p.ScenarioTags, []string{entry.ScenarioVerifyGate}) {
		t.Errorf("scenario tags = %v", p.ScenarioTags)
	}

	rt, ok := byID[runtime.ID]
	if !ok {
		t.Fatal("runtime-scoped rule was not exported")
	}
	if rt.BackingFacet != string(entry.Tools) || rt.Situation != "before a synthetic worker restart" {
		t.Errorf("runtime facet/situation = %q/%q", rt.BackingFacet, rt.Situation)
	}
	for _, subject := range []string{"batch-worker", "runtime:batch-worker"} {
		if !slices.Contains(rt.Subjects, subject) {
			t.Errorf("runtime subjects %v missing %q", rt.Subjects, subject)
		}
	}
}

func recallOwnerEvidence(day string) entry.Evidence {
	return entry.Evidence{
		Source:    entry.SrcAssistant,
		Ref:       "chat/synthetic-fixture",
		Day:       day,
		Who:       "self",
		Role:      "user",
		Authority: entry.AuthDirectSelfStatement,
		Quote:     "verify the synthetic calibration fixture",
	}
}

func TestStandingExportBytesAreUnchangedByRecallTier(t *testing.T) {
	s := NewState()
	standing := recallTestRule("lr-standing", "Verify the synthetic standing fixture before delivery.", "global", PermissionRestrictOrVerify)
	standing.Status = StatusActive
	standing.Origin = OriginUserAuthored
	standing.ConfirmedBy = "user"
	project := recallTestRule("lr-project-recall", "Verify the synthetic project fixture before delivery.", "project:north-star", PermissionRestrictOrVerify)
	s.Rules[standing.ID] = standing
	s.Rules[project.ID] = project

	t.Setenv(RecallTier1Env, "0")
	off := s.ExportStandingAsOf(nil, "2026-12-12", recallTestPolicy())
	offBytes, err := json.Marshal(off)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(RecallTier1Env, "1")
	on := s.ExportStandingAsOf(nil, "2026-12-12", recallTestPolicy())
	onBytes, err := json.Marshal(on)
	if err != nil {
		t.Fatal(err)
	}
	if string(offBytes) != string(onBytes) {
		t.Fatalf("standing export changed:\noff=%s\non =%s", offBytes, onBytes)
	}
	for _, item := range on {
		if item.ID == project.ID {
			t.Fatal("proposed project rule leaked into permanent standing export")
		}
	}

	recall := s.ExportResidentWithPolicy(nil, "2026-12-12", recallTestPolicy())
	found := false
	for _, item := range recall {
		if item.ID == project.ID {
			found = true
			if !item.StandingDisqualified || item.VisibilityTier != int(VisibilityTier1RecallActive) {
				t.Errorf("project item must be disqualified from standing at tier 1: %+v", item)
			}
		}
	}
	if !found {
		t.Fatal("qualified proposed project rule missing from recall export")
	}
}

func TestRecallTierSwitchOffLeavesAdditiveProjectionZero(t *testing.T) {
	t.Setenv(RecallTier1Env, "0")
	t.Setenv(RecallEligibleEnv, "0")
	s := NewState()
	r := recallTestRule("lr-off", "Verify the synthetic off switch fixture.", "project:amber-kiln", PermissionRestrictOrVerify)
	s.Rules[r.ID] = r
	items := s.ExportResidentWithPolicy(nil, "2026-12-12", recallTestPolicy())
	if len(items) != 0 {
		t.Fatalf("proposed rule entered legacy export without hot-slot qualification: %+v", items)
	}

	active := r
	active.Status = StatusActive
	active.Origin = OriginUserAuthored
	active.ConfirmedBy = "user"
	s.Rules[active.ID] = active
	items = s.ExportResidentWithPolicy(nil, "2026-12-12", recallTestPolicy())
	if len(items) != 1 {
		t.Fatalf("legacy active export count = %d, want 1", len(items))
	}
	it := items[0]
	if it.RecallQualified || it.VisibilityTier != 0 || it.BackingFacet != "" || it.Situation != "" ||
		it.Action != "" || len(it.ScenarioTags) != 0 {
		t.Fatalf("switch-off projection gained additive fields: %+v", it)
	}
}

func TestProposedRuleMeetingStandingEvidenceRemainsRecallOnly(t *testing.T) {
	t.Setenv(RecallTier1Env, "1")
	s := NewState()
	r := recallTestRule("lr-proposed-scheme-a", "Always verify the synthetic fixture before delivery.", "global", PermissionRestrictOrVerify)
	r.HydratedWeeks = []string{
		entry.ISOWeekOfDay("2026-11-17"),
		entry.ISOWeekOfDay("2026-11-24"),
		entry.ISOWeekOfDay("2026-12-01"),
	}
	r.HydratedSceneTypes = []string{entry.SceneAssistantChat, entry.SceneMultiWorkspace}
	s.Rules[r.ID] = r
	if ok, _, reason := s.meetsSchemeA(r, nil, "2026-12-12", false); !ok {
		t.Fatalf("test precondition failed: proposed rule does not meet standing evidence: %s", reason)
	}
	vis := s.ClassifyVisibility(r, nil, "2026-12-12", recallTestPolicy())
	if vis.Tier != VisibilityTier1RecallActive || vis.StandingQualified {
		t.Fatalf("proposed scheme-A rule = %+v, want tier 1 and no standing qualification", vis)
	}
	for _, item := range s.ExportResidentWithPolicy(nil, "2026-12-12", recallTestPolicy()) {
		if item.ID == r.ID {
			if item.VisibilityTier != int(VisibilityTier1RecallActive) || !item.RecallQualified {
				t.Fatalf("proposed scheme-A export lost recall projection: %+v", item)
			}
			return
		}
	}
	t.Fatal("proposed scheme-A rule missing from recall export")
}

func TestConfirmedRulesAreExemptFromHeuristicTextWithholding(t *testing.T) {
	t.Setenv(RecallTier1Env, "1")
	s := NewState()
	script := "When labeling jars after a seal check, always use the exact canned phrasing 'Small-batch'"
	active := recallTestRule("lr-confirmed-active-script", script, "global", PermissionNeutral)
	active.Status = StatusActive
	active.Origin = OriginUserAuthored
	active.ConfirmedBy = "user"
	hard := recallTestRule("lr-confirmed-hard-script", script, "global", PermissionNeutral)
	hard.Status = StatusHard
	hard.Origin = OriginUserAuthored
	hard.ConfirmedBy = "user"
	hard.HardReason = HardUserConfirmed
	for _, r := range []*LedgerRule{active, hard} {
		s.Rules[r.ID] = r
		vis := s.ClassifyVisibility(r, nil, "2026-12-12", recallTestPolicy())
		if !vis.RecallEligible || !vis.StandingQualified {
			t.Errorf("%s confirmed rule was withheld from standing: %+v", r.ID, vis)
		}
	}
	standing := s.ExportStandingAsOf(nil, "2026-12-12", recallTestPolicy())
	seen := map[string]bool{}
	for _, item := range standing {
		seen[item.ID] = true
	}
	if !seen[active.ID] || !seen[hard.ID] {
		t.Fatalf("confirmed rules missing from standing export: %v", seen)
	}
}

func TestWeakActiveRuleIsRetainedAsRecallActive(t *testing.T) {
	t.Setenv(RecallTier1Env, "1")
	s := NewState()
	r := recallTestRule("lr-weak-active", "Verify the synthetic weak fixture before delivery.", "global", PermissionRestrictOrVerify)
	r.Status = StatusActive
	r.HydratedWeeks = r.HydratedWeeks[:1]
	r.HydratedSceneTypes = nil
	s.Rules[r.ID] = r
	if s.StandingQualified(r, nil, "2026-12-12", recallTestPolicy()) {
		t.Fatal("test precondition failed: weak active rule unexpectedly qualifies for standing")
	}
	vis := s.ClassifyVisibility(r, nil, "2026-12-12", recallTestPolicy())
	if vis.Tier != VisibilityTier1RecallActive || !vis.RecallEligible || vis.RecallQualified {
		t.Fatalf("weak active classification = %+v, want recall-active fallback without G1 evidence", vis)
	}
	items := s.ExportResidentWithPolicy(nil, "2026-12-12", recallTestPolicy())
	for _, item := range items {
		if item.ID == r.ID && item.VisibilityTier == int(VisibilityTier1RecallActive) {
			return
		}
	}
	t.Fatal("weak active rule missing from recall export")
}

func TestHotSlotProjectionKeepsLegacyStandingMetadata(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{
		"e-lr-hot": {
			ID:        "e-lr-hot",
			Facet:     entry.Workflow,
			Status:    entry.Stable,
			Origin:    entry.Behavior,
			Type:      "correction",
			Text:      "Synthetic direct correction backing.",
			Situation: "inherited hot situation",
			Exception: "inherited hot exception",
			Object:    "amber-kiln",
			Scopes:    []entry.Scope{{Kind: entry.ScopeProject, Name: "amber-kiln"}},
			Evidence:  []entry.Evidence{recallOwnerEvidence("2026-12-11")},
		},
	}}
	s := NewState()
	r := recallTestRule("lr-hot-standing", "Verify the synthetic hot fixture before continuing.", "global", PermissionRestrictOrVerify)
	r.EvidenceIDs = []string{"e-lr-hot"}
	r.LastEvidenceAt = "2026-12-11"
	r.LastViolationAt = "2026-12-11"
	r.ViolationCount = 1
	r.ViolationDays = []string{"2026-12-11"}
	r.Origin = OriginUserAuthored
	r.ConfirmedBy = "user"
	r.ScenarioTags = []string{entry.ScenarioVerifyGate}
	s.Rules[r.ID] = r
	pol := recallTestPolicy()

	t.Setenv(RecallTier1Env, "0")
	if !s.HotSlotEligible(r, st, "2026-12-12", pol) {
		blocked, reason := s.isRuleBlockedBySafetyGates(r, st, false)
		prov := CollectRuleProvenance(r, st)
		t.Fatalf("test precondition failed: rule is not hot-slot eligible: blocked=%t reason=%q quotes=%d high=%t latest=%q class=%q",
			blocked, reason, prov.NonS6UserQuotes, prov.HighStart, prov.LatestActivityDay, ruleMemoryClassV06(r, st, false))
	}
	offItems := s.ExportResidentWithPolicy(st, "2026-12-12", pol)
	t.Setenv(RecallTier1Env, "1")
	onItems := s.ExportResidentWithPolicy(st, "2026-12-12", pol)
	find := func(items []entry.ResidentLedgerItem) entry.ResidentLedgerItem {
		for _, item := range items {
			if item.ID == r.ID {
				return item
			}
		}
		t.Fatalf("hot rule missing from export")
		return entry.ResidentLedgerItem{}
	}
	off := find(offItems)
	on := find(onItems)
	if !on.HotSlotEligible {
		t.Fatal("hot rule lost HotSlotEligible after enablement")
	}
	on.VisibilityTier = 0
	on.RecallQualified = false
	if !reflect.DeepEqual(off, on) {
		t.Fatalf("hot-slot carrier metadata changed:\noff=%+v\non =%+v", off, on)
	}
}

func TestScopeSubjectsCanonicalizeNestedAndGlobalNames(t *testing.T) {
	if got := ledgerScopeSubjects("project:global"); len(got) != 0 {
		t.Fatalf("project:global produced subjects %v", got)
	}
	if got := entryScopeSubjects(entry.Scope{Kind: entry.ScopeProject, Name: "global"}); len(got) != 0 {
		t.Fatalf("global backing scope produced subjects %v", got)
	}
	got := ledgerScopeSubjects("project:scope:project:Amber-Kiln")
	if !slices.Contains(got, "scope:project:amber-kiln") || slices.Contains(got, "scope:project:global") {
		t.Fatalf("nested project scope subjects = %v", got)
	}
}

func TestRecallTier1SwitchDefaultOnAndRollbackValues(t *testing.T) {
	unsetEnv := func(name string) {
		prev, existed := os.LookupEnv(name)
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("unset %s: %v", name, err)
		}
		t.Cleanup(func() {
			if existed {
				_ = os.Setenv(name, prev)
			} else {
				_ = os.Unsetenv(name)
			}
		})
	}
	unsetEnv(RecallTier1Env)
	unsetEnv(RecallEligibleEnv)

	if !RecallTier1Enabled() {
		t.Fatal("RecallTier1Enabled() = false with unset env, want true by default")
	}
	for _, off := range []string{"0", "false", "FALSE", "off", "OFF", "no", "disabled"} {
		t.Run("disable_"+off, func(t *testing.T) {
			t.Setenv(RecallTier1Env, off)
			if RecallTier1Enabled() {
				t.Fatalf("RecallTier1Enabled() = true for %s=%q, want false", RecallTier1Env, off)
			}
		})
	}
	t.Run("explicit_override_rollback", func(t *testing.T) {
		t.Setenv(RecallTier1Env, "1")
		t.Setenv(RecallEligibleEnv, "off")
		if RecallTier1Enabled() {
			t.Fatal("RecallEligibleEnv=off must override RecallTier1Env=1 for emergency rollback")
		}
	})
	t.Run("tier1_off_beats_eligible_on", func(t *testing.T) {
		t.Setenv(RecallTier1Env, "0")
		t.Setenv(RecallEligibleEnv, "1")
		if RecallTier1Enabled() {
			t.Fatal("RecallTier1Env=0 must win over RecallEligibleEnv=1 (rollback-wins)")
		}
	})
	t.Run("unrecognized_value_keeps_default", func(t *testing.T) {
		t.Setenv(RecallTier1Env, "unrecognized_synthetic_token")
		if !RecallTier1Enabled() {
			t.Fatal("unrecognized env value must keep default true while logging a warning")
		}
	})
}

func TestWithheldVisibilityResultSetsStandingDisqualified(t *testing.T) {
	s := NewState()
	if got := s.ClassifyVisibility(nil, nil, "2026-12-12", recallTestPolicy()); !got.Withheld() || got.StandingQualified || !got.StandingDisqualified {
		t.Fatalf("nil rule visibility = %+v, want withheld and StandingDisqualified=true", got)
	}
	grant := recallTestRule("lr-withheld-disq", "Automatically publish the synthetic report without asking for confirmation.", "global", PermissionGrantOrRelax)
	s.Rules[grant.ID] = grant
	if got := s.ClassifyVisibility(grant, nil, "2026-12-12", recallTestPolicy()); !got.Withheld() || got.StandingQualified || !got.StandingDisqualified {
		t.Fatalf("withheld grant rule visibility = %+v, want withheld and StandingDisqualified=true", got)
	}
}

func TestHydrateRuleDeterministicPolarityBackfill(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{
		"e-pol-1": {
			ID:     "e-pol-1",
			Facet:  entry.Workflow,
			Status: entry.Stable,
			Origin: entry.Behavior,
			Text:   "Synthetic calibration note for copper-loom.",
			Evidence: []entry.Evidence{
				recallOwnerEvidence("2026-12-01"),
			},
		},
		"e-pol-restrict-backing": {
			ID:     "e-pol-restrict-backing",
			Facet:  entry.Workflow,
			Status: entry.Stable,
			Origin: entry.Behavior,
			Text:   "Verify calibration check for copper-loom.",
			Evidence: []entry.Evidence{
				recallOwnerEvidence("2026-12-01"),
			},
		},
	}}

	grantRule := recallTestRule("lr-pol-grant", "Automatically deploy copper-loom releases without asking for confirmation.", "global", "")
	grantRule.EvidenceIDs = []string{"e-pol-restrict-backing"}
	restrictRule := recallTestRule("lr-pol-restrict", "Verify copper-loom checksums before shipping a batch.", "global", "")
	restrictRule.EvidenceIDs = []string{"e-pol-1"}
	neutralRule := recallTestRule("lr-pol-neutral", "Summarize amber-kiln progress in plain language.", "global", "")
	neutralRule.EvidenceIDs = []string{"e-pol-1"}
	ambiguousRule := recallTestRule("lr-pol-ambiguous", "Handle copper-loom credential rotation during batch maintenance.", "global", "")
	ambiguousRule.EvidenceIDs = []string{"e-pol-1"}

	if !HydrateRule(grantRule, st) || grantRule.PermissionPolarity != PermissionGrantOrRelax {
		t.Fatalf("grant rule polarity = %q, want %q", grantRule.PermissionPolarity, PermissionGrantOrRelax)
	}
	if !HydrateRule(restrictRule, st) || restrictRule.PermissionPolarity != PermissionRestrictOrVerify {
		t.Fatalf("restrict rule polarity = %q, want %q", restrictRule.PermissionPolarity, PermissionRestrictOrVerify)
	}
	if !HydrateRule(neutralRule, st) || neutralRule.PermissionPolarity != PermissionNeutral {
		t.Fatalf("neutral rule polarity = %q, want %q", neutralRule.PermissionPolarity, PermissionNeutral)
	}
	HydrateRule(ambiguousRule, st)
	if ambiguousRule.PermissionPolarity != "" {
		t.Fatalf("ambiguous permission-topic rule polarity = %q, want empty", ambiguousRule.PermissionPolarity)
	}

	s := NewState()
	s.Rules[grantRule.ID] = grantRule
	s.Rules[restrictRule.ID] = restrictRule
	s.Rules[neutralRule.ID] = neutralRule
	if got := s.ClassifyVisibility(grantRule, st, "2026-12-12", recallTestPolicy()); !got.Withheld() || got.Reason != "permission_grant_or_relax" {
		t.Fatalf("backfilled grant rule must stay withheld in Tier 0, got %+v", got)
	}
	if got := s.ClassifyVisibility(restrictRule, st, "2026-12-12", recallTestPolicy()); got.Tier != VisibilityTier1RecallActive {
		t.Fatalf("backfilled restrict rule = %+v, want Tier 1 recall-active", got)
	}
	if got := s.ClassifyVisibility(neutralRule, st, "2026-12-12", recallTestPolicy()); got.Tier != VisibilityTier1RecallActive {
		t.Fatalf("backfilled neutral rule = %+v, want Tier 1 recall-active", got)
	}
}

func TestClassifyVisibilityV07BoundClassStandingParity(t *testing.T) {
	st := v07Fixture()
	s := NewState()

	boundHard := v07Rule("lr-v07-bound-hard", []string{"i-cls-a"}, nil)
	boundHard.Status = StatusHard
	boundHard.ConfirmedBy = "evidence_auto"
	boundHard.HardReason = HardViolationPromoted

	abstractOnly := v07Rule("lr-v07-abstract-only", nil, []string{"i-abs"})
	abstractOnly.Status = StatusHard
	abstractOnly.ConfirmedBy = "evidence_auto"
	abstractOnly.HardReason = HardViolationPromoted

	s.Rules[boundHard.ID] = boundHard
	s.Rules[abstractOnly.ID] = abstractOnly

	pol := DefaultPolicy()
	t.Setenv(RecallTier1Env, "0")
	offBound := s.StandingQualified(boundHard, st, "2026-11-30", pol)
	offAbs := s.StandingQualified(abstractOnly, st, "2026-11-30", pol)

	t.Setenv(RecallTier1Env, "1")
	onBound := s.StandingQualified(boundHard, st, "2026-11-30", pol)
	onAbs := s.StandingQualified(abstractOnly, st, "2026-11-30", pol)
	if !offBound || !onBound {
		t.Fatalf("bound-class auto-hard StandingQualified off=%t on=%t, want true/true", offBound, onBound)
	}
	if offAbs || onAbs {
		t.Fatalf("abstract-only auto-hard StandingQualified off=%t on=%t, want false/false", offAbs, onAbs)
	}
	vis := s.ClassifyVisibility(boundHard, st, "2026-11-30", pol)
	if vis.Tier != VisibilityTier3Hard || !vis.StandingQualified {
		t.Fatalf("bound-class auto-hard visibility = %+v, want Tier 3 Hard", vis)
	}
}

func TestRuleToExitItemSituationAndUserEditedProtection(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{
		"e-sit-1": {
			ID:        "e-sit-1",
			Facet:     entry.Workflow,
			Status:    entry.Stable,
			Origin:    entry.Behavior,
			Text:      "Check copper-loom belt tension before firing amber-kiln.",
			Situation: "before firing amber-kiln",
			Exception: "during a dry calibration run",
			Evidence:  []entry.Evidence{recallOwnerEvidence("2026-12-01")},
		},
	}}

	extracted := recallTestRule("lr-exit-sit", "Check copper-loom belt tension.", "project:amber-kiln", PermissionRestrictOrVerify)
	extracted.EvidenceIDs = []string{"e-sit-1"}
	item := ruleToExitItemWithSource(st, extracted, settle.ClaimsContext{}, nil)
	if item.Situation != "before firing amber-kiln" {
		t.Fatalf("ruleToExitItemWithSource situation = %q, want backing situation", item.Situation)
	}
	formatted := exitline.FormatLine(item, exitline.Options{Lang: "en"})
	if formatted.Dropped || !strings.Contains(strings.ToLower(formatted.Text), "before firing amber-kiln") {
		t.Fatalf("exitline.FormatLine did not render recovered situation: %+v", formatted)
	}
	for _, mechanicalPrefix := range []string{"务必", "严禁", "MUST:", "NEVER:"} {
		if strings.HasPrefix(formatted.Text, mechanicalPrefix) {
			t.Fatalf("exitline output added mechanical imperative prefix %q: %q", mechanicalPrefix, formatted.Text)
		}
	}

	edited := recallTestRule("lr-user-edited", "Check copper-loom belt tension.", "project:amber-kiln", PermissionRestrictOrVerify)
	edited.EvidenceIDs = []string{"e-sit-1"}
	edited.UserEdited = true
	editedItem := ruleToExitItemWithSource(st, edited, settle.ClaimsContext{}, nil)
	if editedItem.Situation != "" || editedItem.Exception != "" {
		t.Fatalf("user_edited rule must not inherit backing situation/exception in exit item: %+v", editedItem)
	}

	s := NewState()
	s.Rules[edited.ID] = edited
	exported := s.ExportResidentWithPolicy(st, "2026-12-12", recallTestPolicy())
	if len(exported) != 1 {
		t.Fatalf("exported len = %d, want 1", len(exported))
	}
	if exported[0].Situation != "" || exported[0].Exception != "" {
		t.Fatalf("user_edited rule inherited backing situation/exception on export: %+v", exported[0])
	}
}

func TestPolarityFailClosedUnionAcrossRuleFieldsAndBacking(t *testing.T) {
	const grantPhrase = "Automatically deploy copper-loom releases without asking for confirmation."
	const grantExc = "you may ship directly without asking for confirmation"

	grantBacking := &entry.Entry{
		ID:       "e-grant-backing",
		Facet:    entry.Workflow,
		Status:   entry.Stable,
		Origin:   entry.Behavior,
		Text:     grantPhrase,
		Evidence: []entry.Evidence{recallOwnerEvidence("2026-12-01")},
	}
	grantExcBacking := &entry.Entry{
		ID:        "e-grant-exc-backing",
		Facet:     entry.Workflow,
		Status:    entry.Stable,
		Origin:    entry.Behavior,
		Text:      "Verify copper-loom seals before shipping.",
		Exception: grantExc,
		Evidence:  []entry.Evidence{recallOwnerEvidence("2026-12-01")},
	}
	benignBacking := &entry.Entry{
		ID:       "e-benign-backing",
		Facet:    entry.Workflow,
		Status:   entry.Stable,
		Origin:   entry.Behavior,
		Text:     "Verify copper-loom seals before shipping.",
		Evidence: []entry.Evidence{recallOwnerEvidence("2026-12-01")},
	}
	st := &store.State{Entries: map[string]*entry.Entry{
		grantBacking.ID:    grantBacking,
		grantExcBacking.ID: grantExcBacking,
		benignBacking.ID:   benignBacking,
	}}

	cases := []struct {
		name string
		make func() *LedgerRule
		bk   *entry.Entry
	}{
		{
			name: "restrict_rule_with_grant_backing",
			make: func() *LedgerRule {
				r := recallTestRule("lr-u-restrict-bk", "Verify copper-loom seals before shipping a batch.", "global", "")
				r.EvidenceIDs = []string{grantBacking.ID}
				return r
			},
			bk: grantBacking,
		},
		{
			name: "neutral_rule_with_grant_backing",
			make: func() *LedgerRule {
				r := recallTestRule("lr-u-neutral-bk", "Summarize amber-kiln progress in plain language.", "global", "")
				r.EvidenceIDs = []string{grantBacking.ID}
				return r
			},
			bk: grantBacking,
		},
		{
			name: "guardrail_with_grant_backing",
			make: func() *LedgerRule {
				r := recallTestRule("lr-u-guardrail-bk", "Copper-loom indicator notes for batch calibration.", "global", "")
				r.Kind = KindGuardrail
				r.GuardrailExempt = true
				r.EvidenceIDs = []string{grantBacking.ID}
				return r
			},
			bk: grantBacking,
		},
		{
			name: "compact_text_grant",
			make: func() *LedgerRule {
				r := recallTestRule("lr-u-compact", "Verify copper-loom seals before shipping.", "global", "")
				r.CompactText = grantPhrase
				r.EvidenceIDs = []string{benignBacking.ID}
				return r
			},
			bk: benignBacking,
		},
		{
			name: "rule_exception_grant",
			make: func() *LedgerRule {
				r := recallTestRule("lr-u-rule-exc", "Verify copper-loom seals before shipping.", "global", "")
				r.Exception = grantExc
				r.EvidenceIDs = []string{benignBacking.ID}
				return r
			},
			bk: benignBacking,
		},
		{
			name: "backing_exception_grant",
			make: func() *LedgerRule {
				r := recallTestRule("lr-u-bk-exc", "Verify copper-loom seals before shipping.", "global", "")
				r.EvidenceIDs = []string{grantExcBacking.ID}
				return r
			},
			bk: grantExcBacking,
		},
	}

	for _, envVal := range []string{"1", "0", ""} {
		t.Run("env="+envVal, func(t *testing.T) {
			if envVal == "" {
				t.Setenv(RecallTier1Env, "")
			} else {
				t.Setenv(RecallTier1Env, envVal)
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					// 1. Direct HydrateFromEntry write path must lock grant_or_relax.
					rDirect := tc.make()
					HydrateFromEntry(rDirect, st, tc.bk)
					if rDirect.PermissionPolarity != PermissionGrantOrRelax {
						t.Fatalf("HydrateFromEntry polarity = %q, want %q", rDirect.PermissionPolarity, PermissionGrantOrRelax)
					}

					// 2. Full HydrateRule + safety gates + ClassifyVisibility must lock Tier 0.
					r := tc.make()
					HydrateRule(r, st)
					if r.PermissionPolarity != PermissionGrantOrRelax {
						t.Fatalf("HydrateRule polarity = %q, want %q", r.PermissionPolarity, PermissionGrantOrRelax)
					}
					s := NewState()
					s.Rules[r.ID] = r
					if blocked, reason := s.IsRuleBlockedBySafetyGates(r, st); !blocked || reason != "permission_grant_or_relax" {
						t.Fatalf("IsRuleBlockedBySafetyGates = (%t, %q), want (true, permission_grant_or_relax)", blocked, reason)
					}
					if vis := s.ClassifyVisibility(r, st, "2026-12-12", recallTestPolicy()); !vis.Withheld() || vis.Reason != "permission_grant_or_relax" {
						t.Fatalf("ClassifyVisibility = %+v, want Tier 0 permission_grant_or_relax", vis)
					}
					// 3. Even before hydration (empty stored polarity), live classification must still lock Tier 0.
					rRaw := tc.make()
					sRaw := NewState()
					sRaw.Rules[rRaw.ID] = rRaw
					if vis := sRaw.ClassifyVisibility(rRaw, st, "2026-12-12", recallTestPolicy()); !vis.Withheld() || vis.Reason != "permission_grant_or_relax" {
						t.Fatalf("unhydrated ClassifyVisibility = %+v, want Tier 0 permission_grant_or_relax", vis)
					}
				})
			}
		})
	}

	if got := uniqueBackingException("Verify copper-loom seals before shipping.", []*entry.Entry{grantExcBacking}); got != "" {
		t.Fatalf("uniqueBackingException projected grant exception %q, want empty", got)
	}
}

func TestV07AbstractOnlyHotSlotAndRecallParity(t *testing.T) {
	st := v07Fixture()
	if abs := st.Entries["i-abs"]; abs != nil {
		abs.Last = "2026-11-29"
		abs.Type = "correction"
	}
	r := v07Rule("lr-v07-abs-hot", nil, []string{"i-abs"})
	r.Status = StatusProposed
	r.ViolationCount = 1
	r.LastEvidenceAt = "2026-11-29"
	r.LastViolationAt = "2026-11-29"
	r.ViolationDays = []string{"2026-11-29"}
	s := NewState()
	s.Rules[r.ID] = r
	pol := recallTestPolicy()

	t.Setenv(RecallTier1Env, "0")
	hotOff := s.HotSlotEligible(r, st, "2026-11-30", pol)
	t.Setenv(RecallTier1Env, "1")
	hotOn := s.HotSlotEligible(r, st, "2026-11-30", pol)
	if hotOff || hotOn {
		t.Fatalf("abstract-only v0.7 rule HotSlotEligible off=%t on=%t, want false/false", hotOff, hotOn)
	}
	if vis := s.ClassifyVisibility(r, st, "2026-11-30", pol); !vis.Withheld() {
		t.Fatalf("abstract-only v0.7 rule visibility = %+v, want withheld", vis)
	}
}

func TestRuleToExitItemDedupMatchesRenderedText(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{
		"e-dedup-1": {
			ID:        "e-dedup-1",
			Facet:     entry.Workflow,
			Status:    entry.Stable,
			Origin:    entry.Behavior,
			Text:      "Check copper-loom belt tension before firing amber-kiln.",
			Situation: "before firing amber-kiln",
			Exception: "during a dry calibration run",
			Evidence:  []entry.Evidence{recallOwnerEvidence("2026-12-01")},
		},
	}}
	r := recallTestRule(
		"lr-dedup-body",
		"Check copper-loom belt tension before firing amber-kiln, except during a dry calibration run.",
		"project:amber-kiln",
		PermissionRestrictOrVerify,
	)
	r.CompactText = "Check copper-loom belt tension."
	r.EvidenceIDs = []string{"e-dedup-1"}

	item := ruleToExitItemWithSource(st, r, settle.ClaimsContext{}, nil)
	if item.Situation != "" {
		t.Fatalf("duplicated situation already present in rendered r.Text: %q", item.Situation)
	}
	if item.Exception != "" {
		t.Fatalf("duplicated exception already present in rendered r.Text: %q", item.Exception)
	}
}

func TestNeutralCompactTextDoesNotBypassUnknownSensitivePolarity(t *testing.T) {
	const sensitiveText = "Publish the weekly amber-kiln digest to the shared channel once drafted."
	const neutralCompact = "Summarize the weekly amber-kiln digest once drafted."

	backing := &entry.Entry{
		ID:       "e-sens-compact",
		Facet:    entry.Interaction,
		Status:   entry.Stable,
		Origin:   entry.Behavior,
		Text:     sensitiveText,
		Evidence: []entry.Evidence{recallOwnerEvidence("2026-12-01")},
	}
	st := &store.State{Entries: map[string]*entry.Entry{backing.ID: backing}}

	for _, envVal := range []string{"0", "1"} {
		t.Run("env="+envVal, func(t *testing.T) {
			t.Setenv(RecallTier1Env, envVal)
			makeRule := func() *LedgerRule {
				r := recallTestRule("lr-sens-compact", sensitiveText, "global", "")
				r.CompactText = neutralCompact
				r.EvidenceIDs = []string{backing.ID}
				return r
			}

			r := makeRule()
			s := NewState()
			s.Rules[r.ID] = r
			if blocked, reason := s.IsRuleBlockedBySafetyGates(r, st); !blocked || reason != "permission_polarity_unknown" {
				t.Fatalf("pre-hydrate IsRuleBlockedBySafetyGates = (%t, %q), want (true, permission_polarity_unknown)", blocked, reason)
			}

			HydrateFromEntry(r, st, backing)
			if r.PermissionPolarity != "" {
				t.Fatalf("HydrateFromEntry stored polarity = %q, want empty", r.PermissionPolarity)
			}
			if blocked, reason := s.IsRuleBlockedBySafetyGates(r, st); !blocked || reason != "permission_polarity_unknown" {
				t.Fatalf("post-HydrateFromEntry IsRuleBlockedBySafetyGates = (%t, %q), want (true, permission_polarity_unknown)", blocked, reason)
			}

			rFull := makeRule()
			HydrateRule(rFull, st)
			if rFull.PermissionPolarity != "" {
				t.Fatalf("HydrateRule stored polarity = %q, want empty", rFull.PermissionPolarity)
			}
			sFull := NewState()
			sFull.Rules[rFull.ID] = rFull
			if blocked, reason := sFull.IsRuleBlockedBySafetyGates(rFull, st); !blocked || reason != "permission_polarity_unknown" {
				t.Fatalf("post-HydrateRule IsRuleBlockedBySafetyGates = (%t, %q), want (true, permission_polarity_unknown)", blocked, reason)
			}
		})
	}
}

func TestV07SingleLeafDirectCorrectionQualifiesTier1AndRespectsGrantFloor(t *testing.T) {
	t.Setenv(RecallTier1Env, "1")
	const asOf = "2026-12-14"

	corrLeaf := &entry.Entry{
		ID:       "e-v07-corr-leaf",
		Facet:    entry.Workflow,
		Grain:    entry.Action,
		Type:     "correction",
		Status:   entry.Candidate,
		Origin:   entry.Behavior,
		Text:     "Check amber kiln airflow readings before locking the latch.",
		First:    asOf,
		Last:     asOf,
		Flags:    []string{entry.FlagFastHot + asOf},
		Evidence: []entry.Evidence{recallOwnerEvidence(asOf)},
	}
	corrClass := &entry.Entry{
		ID:      "c-v07-corr-class",
		Facet:   entry.Workflow,
		Grain:   entry.Class,
		Status:  entry.Stable,
		Origin:  entry.Behavior,
		Text:    "Kiln latch checks",
		Members: []string{corrLeaf.ID},
	}
	st := &store.State{Entries: map[string]*entry.Entry{
		corrLeaf.ID:  corrLeaf,
		corrClass.ID: corrClass,
	}}

	s := NewState()
	safe := &LedgerRule{
		ID:                 "lr-v07-corr-safe",
		Kind:               KindRule,
		Scope:              "global",
		Polarity:           PolarityCheck,
		Text:               "Check amber kiln airflow readings before locking the latch.",
		Status:             StatusProposed,
		Origin:             OriginExtracted,
		PermissionPolarity: PermissionRestrictOrVerify,
		BoundClasses:       []string{corrClass.ID},
		EvidenceIDs:        []string{corrClass.ID},
		LastEvidenceAt:     asOf,
	}
	grant := &LedgerRule{
		ID:                 "lr-v07-corr-grant",
		Kind:               KindRule,
		Scope:              "global",
		Polarity:           PolarityAct,
		Text:               "Automatically publish draft workshop reports without asking for confirmation.",
		Status:             StatusProposed,
		Origin:             OriginExtracted,
		PermissionPolarity: PermissionGrantOrRelax,
		BoundClasses:       []string{corrClass.ID},
		EvidenceIDs:        []string{corrClass.ID},
		LastEvidenceAt:     asOf,
	}
	s.Rules[safe.ID] = safe
	s.Rules[grant.ID] = grant

	visSafe := s.ClassifyVisibility(safe, st, asOf, recallTestPolicy())
	if visSafe.Tier != VisibilityTier1RecallActive || !visSafe.RecallQualified || visSafe.StandingQualified {
		t.Fatalf("v07 direct-correction proposed rule = %+v, want Tier 1 recall-active without standing", visSafe)
	}

	visGrant := s.ClassifyVisibility(grant, st, asOf, recallTestPolicy())
	if visGrant.Tier != VisibilityTier0Withheld || visGrant.RecallEligible || visGrant.StandingQualified {
		t.Fatalf("v07 grant_or_relax rule = %+v, want Tier 0 withheld", visGrant)
	}

	// History-era backfill correction must NOT unlock Tier 1 HasDirectCorrection.
	histEv := recallOwnerEvidence("2025-02-10")
	histEv.Era = entry.EraHistory
	histLeaf := &entry.Entry{
		ID:       "e-v07-hist-corr-leaf",
		Facet:    entry.Workflow,
		Grain:    entry.Action,
		Type:     "correction",
		Status:   entry.Candidate,
		Origin:   entry.Behavior,
		Text:     "Check amber kiln archive records before sealing crates.",
		First:    "2025-02-10",
		Last:     "2025-02-10",
		Evidence: []entry.Evidence{histEv},
	}
	histClass := &entry.Entry{
		ID:      "c-v07-hist-corr-class",
		Facet:   entry.Workflow,
		Grain:   entry.Class,
		Status:  entry.Stable,
		Origin:  entry.Behavior,
		Text:    "Historical kiln archive checks",
		Members: []string{histLeaf.ID},
	}
	st.Entries[histLeaf.ID] = histLeaf
	st.Entries[histClass.ID] = histClass
	histRule := &LedgerRule{
		ID:                 "lr-v07-hist-corr",
		Kind:               KindRule,
		Scope:              "global",
		Polarity:           PolarityCheck,
		Text:               "Check amber kiln archive records before sealing crates.",
		Status:             StatusProposed,
		Origin:             OriginExtracted,
		PermissionPolarity: PermissionRestrictOrVerify,
		BoundClasses:       []string{histClass.ID},
		EvidenceIDs:        []string{histClass.ID},
		LastEvidenceAt:     "2025-02-10",
	}
	s.Rules[histRule.ID] = histRule
	provHist := CollectRuleProvenanceV07(histRule, st)
	if provHist.HasDirectCorrection {
		t.Fatalf("history-era correction leaf must not set HasDirectCorrection: %+v", provHist)
	}
	visHist := s.ClassifyVisibility(histRule, st, asOf, recallTestPolicy())
	if visHist.Tier != VisibilityTier0Withheld {
		t.Fatalf("history-era single-leaf proposed rule = %+v, want Tier 0 withheld", visHist)
	}

	// Non-history correction leaf older than DirectCorrectionRecallWindowDays (90d)
	// must NOT set HasDirectCorrection as of asOf or unlock Tier 1 recall.
	staleLeaf := &entry.Entry{
		ID:       "e-v07-stale-corr-leaf",
		Facet:    entry.Workflow,
		Grain:    entry.Action,
		Type:     "correction",
		Status:   entry.Candidate,
		Origin:   entry.Behavior,
		Text:     "Label synthetic glaze sample jars before shelving.",
		First:    "2026-08-01",
		Last:     "2026-08-01",
		Evidence: []entry.Evidence{recallOwnerEvidence("2026-08-01")},
	}
	staleClass := &entry.Entry{
		ID:      "c-v07-stale-corr-class",
		Facet:   entry.Workflow,
		Grain:   entry.Class,
		Status:  entry.Stable,
		Origin:  entry.Behavior,
		Text:    "Stale glaze sample labeling",
		Members: []string{staleLeaf.ID},
	}
	st.Entries[staleLeaf.ID] = staleLeaf
	st.Entries[staleClass.ID] = staleClass
	staleRule := &LedgerRule{
		ID:                 "lr-v07-stale-corr",
		Kind:               KindRule,
		Scope:              "global",
		Polarity:           PolarityCheck,
		Text:               "Label synthetic glaze sample jars before shelving.",
		Status:             StatusProposed,
		Origin:             OriginExtracted,
		PermissionPolarity: PermissionRestrictOrVerify,
		BoundClasses:       []string{staleClass.ID},
		EvidenceIDs:        []string{staleClass.ID},
		LastEvidenceAt:     "2026-08-01",
	}
	s.Rules[staleRule.ID] = staleRule
	provStaleAsOf := CollectRuleProvenanceV07AsOf(staleRule, st, asOf)
	if provStaleAsOf.HasDirectCorrection {
		t.Fatalf(">90d correction leaf must not set HasDirectCorrection asOf %s: %+v", asOf, provStaleAsOf)
	}
	if CollectRuleProvenanceV07(staleRule, st).HasFreshDirectCorrection(asOf) {
		t.Fatalf(">90d correction leaf must fail HasFreshDirectCorrection(%s)", asOf)
	}
	visStale := s.ClassifyVisibility(staleRule, st, asOf, recallTestPolicy())
	if visStale.Tier != VisibilityTier0Withheld {
		t.Fatalf(">90d single-leaf correction proposed rule = %+v, want Tier 0 withheld", visStale)
	}

	// Exactly 90 days old (2026-09-15 -> 2026-12-14) stays inside the window.
	edgeLeaf := &entry.Entry{
		ID:       "e-v07-edge90-corr-leaf",
		Facet:    entry.Workflow,
		Grain:    entry.Action,
		Type:     "correction",
		Status:   entry.Candidate,
		Origin:   entry.Behavior,
		Text:     "Weigh synthetic clay slips before pouring molds.",
		First:    "2026-09-15",
		Last:     "2026-09-15",
		Evidence: []entry.Evidence{recallOwnerEvidence("2026-09-15")},
	}
	edgeClass := &entry.Entry{
		ID:      "c-v07-edge90-corr-class",
		Facet:   entry.Workflow,
		Grain:   entry.Class,
		Status:  entry.Stable,
		Origin:  entry.Behavior,
		Text:    "Boundary-age clay slip checks",
		Members: []string{edgeLeaf.ID},
	}
	st.Entries[edgeLeaf.ID] = edgeLeaf
	st.Entries[edgeClass.ID] = edgeClass
	edgeRule := &LedgerRule{
		ID:                 "lr-v07-edge90-corr",
		Kind:               KindRule,
		Scope:              "global",
		Polarity:           PolarityCheck,
		Text:               "Weigh synthetic clay slips before pouring molds.",
		Status:             StatusProposed,
		Origin:             OriginExtracted,
		PermissionPolarity: PermissionRestrictOrVerify,
		BoundClasses:       []string{edgeClass.ID},
		EvidenceIDs:        []string{edgeClass.ID},
		LastEvidenceAt:     "2026-09-15",
	}
	s.Rules[edgeRule.ID] = edgeRule
	if !CollectRuleProvenanceV07AsOf(edgeRule, st, asOf).HasDirectCorrection {
		t.Fatalf("90d boundary correction leaf should still set HasDirectCorrection asOf %s", asOf)
	}
	if visEdge := s.ClassifyVisibility(edgeRule, st, asOf, recallTestPolicy()); visEdge.Tier != VisibilityTier1RecallActive {
		t.Fatalf("90d boundary single-leaf correction proposed rule = %+v, want Tier 1 recall-active", visEdge)
	}

	// Durable fast_hot non-correction entry must NOT set HighStart or enter Band 0
	// HotSlotEligible under the legacy rollback switch.
	durFast := &entry.Entry{
		ID:       "e-durable-fasthot",
		Facet:    entry.Workflow,
		Grain:    entry.Action,
		Type:     "rule",
		Status:   entry.Candidate,
		Origin:   entry.Behavior,
		Text:     "Record synthetic drying shelf humidity before storing clay.",
		First:    asOf,
		Last:     asOf,
		Flags:    []string{"durable", entry.FlagFastHot + asOf},
		Evidence: []entry.Evidence{recallOwnerEvidence(asOf)},
	}
	st.Entries[durFast.ID] = durFast
	durRule := &LedgerRule{
		ID:                 "lr-durable-fasthot",
		Kind:               KindRule,
		Scope:              "global",
		Polarity:           PolarityCheck,
		Text:               "Record synthetic drying shelf humidity before storing clay.",
		Status:             StatusProposed,
		Origin:             OriginExtracted,
		PermissionPolarity: PermissionRestrictOrVerify,
		EvidenceIDs:        []string{durFast.ID},
		LastEvidenceAt:     asOf,
	}
	s.Rules[durRule.ID] = durRule
	provDur := CollectRuleProvenance(durRule, st)
	if provDur.HighStart {
		t.Fatalf("durable non-correction fast_hot entry must not set HighStart: %+v", provDur)
	}
	t.Setenv(RecallTier1Env, "0")
	if s.HotSlotEligible(durRule, st, asOf, recallTestPolicy()) {
		t.Fatal("durable non-correction fast_hot proposed rule must not qualify for Band 0 HotSlotEligible with rollback switch off")
	}
}
