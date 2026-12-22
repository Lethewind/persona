package curate

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func readJSONLLines[T any](t *testing.T, path string) []T {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	var out []T
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 16*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var v T
		if err := json.Unmarshal([]byte(line), &v); err != nil {
			t.Fatalf("unmarshal %s: %v", path, err)
		}
		out = append(out, v)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan %s: %v", path, err)
	}
	return out
}

func assertMode0600(t *testing.T, path string) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("%s perm = %#o, want 0600", path, perm)
	}
}

func TestApplicabilityMergeSwitchResolution(t *testing.T) {
	t.Setenv(ApplicabilityMergeEnv, "")
	if got := Defaults().ApplicabilityMergeMode(); got != ApplicabilityMergeOff {
		t.Fatalf("default mode = %q, want off", got)
	}
	if got := NormalizeApplicabilityMerge("on"); got != ApplicabilityMergeOn {
		t.Fatalf("NormalizeApplicabilityMerge(on) = %q, want on for direct callers", got)
	}
	cfg := Defaults()
	cfg.ApplicabilityMerge = "unknown-mode"
	if got := cfg.ApplicabilityMergeMode(); got != ApplicabilityMergeOff {
		t.Fatalf("unknown mode = %q, want off", got)
	}
	cfg.ApplicabilityMerge = "shadow"
	if got := cfg.ApplicabilityMergeMode(); got != ApplicabilityMergeShadow {
		t.Fatalf("shadow mode = %q, want shadow", got)
	}
	cfg.ApplicabilityMerge = "on"
	if got := cfg.ApplicabilityMergeMode(); got != ApplicabilityMergeOn {
		t.Fatalf("direct Config.ApplicabilityMerge=on (no env) = %q, want on for unit tests", got)
	}

	// Environment override "on" MUST coerce to shadow (both Config and nil Curator) and increment warning counter.
	before := ApplicabilityMergeOnCoercedCount()
	t.Setenv(ApplicabilityMergeEnv, "on")
	if got := cfg.ApplicabilityMergeMode(); got != ApplicabilityMergeShadow {
		t.Fatalf("env=on override = %q, want shadow", got)
	}
	var nilCurator *Curator
	if got := nilCurator.applicabilityMergeMode(); got != ApplicabilityMergeShadow {
		t.Fatalf("nil curator env=on override = %q, want shadow", got)
	}
	if got := ApplicabilityMergeOnCoercedCount(); got != before+2 {
		t.Fatalf("ApplicabilityMergeOnCoercedCount = %d, want %d", got, before+2)
	}
}

func TestApplicabilityMergeScopeAndSettle(t *testing.T) {
	t.Setenv(ApplicabilityMergeEnv, "")
	fixedNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	seedWS := func(id, ws string) *entry.Entry {
		return &entry.Entry{
			ID: id, Facet: entry.Interaction, Grain: entry.Action,
			Text: "Keep handbook notes", Status: entry.Stable, Origin: entry.Seed,
			Seed:     &entry.SeedInfo{Source: "archive", ID: "S-" + id, Kind: "rule"},
			Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: ws}},
			First:    "2026-11-01",
			Last:     "2026-11-01",
			Count:    1,
			Evidence: []entry.Evidence{{Source: "seed", Ref: "seed/archive/S-" + id, Day: "2026-11-01", Workspace: ws, Quote: "Keep handbook notes"}},
		}
	}
	behaviorWS := func(id, ws string) *entry.Entry {
		return &entry.Entry{
			ID: id, Facet: entry.Interaction, Grain: entry.Action,
			Text: "Keep handbook notes", Status: entry.Stable, Origin: entry.Behavior,
			Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: ws}},
			First:    "2026-11-01",
			Last:     "2026-11-01",
			Count:    1,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/" + id, Day: "2026-11-01", Workspace: ws, Who: entry.WhoSelf, Role: "user", Quote: "Keep handbook notes"}},
		}
	}
	defaultedGlobal := func(id string) *entry.Entry {
		return &entry.Entry{
			ID: id, Facet: entry.Interaction, Grain: entry.Action,
			Text: "Keep handbook notes", Status: entry.Candidate, Origin: entry.Behavior, OriginVersion: "daily/21@ruleset",
			Scopes:         []entry.Scope{{Kind: entry.ScopeGlobal}},
			ScopeDefaulted: true,
			First:          "2026-12-01",
			Last:           "2026-12-01",
			Count:          1,
			Evidence:       []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/" + id, Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", Quote: "Keep handbook notes"}},
		}
	}
	legacyBehaviorGlobal := func(id string) *entry.Entry {
		return &entry.Entry{
			ID: id, Facet: entry.Interaction, Grain: entry.Action,
			Text: "Keep handbook notes", Status: entry.Candidate, Origin: entry.Behavior, OriginVersion: "daily/20@ruleset",
			Scopes:         []entry.Scope{{Kind: entry.ScopeGlobal}},
			ScopeDefaulted: false,
			First:          "2026-10-01",
			Last:           "2026-10-01",
			Count:          1,
			Evidence:       []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/" + id, Day: "2026-10-01", Who: entry.WhoSelf, Role: "user", Quote: "Keep handbook notes"}},
		}
	}
	historyGlobal := func(id string) *entry.Entry {
		return &entry.Entry{
			ID: id, Facet: entry.Interaction, Grain: entry.Action,
			Text: "Keep handbook notes", Status: entry.Candidate, Origin: entry.Behavior,
			Scopes:         []entry.Scope{{Kind: entry.ScopeGlobal}},
			ScopeDefaulted: false,
			First:          "2024-05-10",
			Last:           "2024-05-10",
			Count:          1,
			Evidence:       []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/" + id, Day: "2024-05-10", Era: entry.EraHistory, Who: entry.WhoSelf, Role: "user", Quote: "Keep handbook notes"}},
		}
	}
	explicitGlobal := func(id string) *entry.Entry {
		return &entry.Entry{
			ID: id, Facet: entry.Interaction, Grain: entry.Action,
			Text: "Verify state everywhere before reporting", Status: entry.Stable, Origin: entry.SelfReport,
			Scopes:         []entry.Scope{{Kind: entry.ScopeGlobal}},
			ScopeDefaulted: false,
			First:          "2026-12-02",
			Last:           "2026-12-02",
			Count:          1,
			Evidence:       []entry.Evidence{{Source: entry.SrcAbout, Ref: "about/" + id, Day: "2026-12-02", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement, Quote: "Everywhere, verify state before reporting"}},
		}
	}

	// 1. DecideApplicabilityMerge keeps Limited + Unstated and Limited + Unlimited separate.
	for _, tc := range []struct {
		name string
		a, b *entry.Entry
	}{
		{"behavior_ws_then_defaulted", behaviorWS("a1", "WorkspaceAlpha"), defaultedGlobal("b1")},
		{"defaulted_then_behavior_ws", defaultedGlobal("b2"), behaviorWS("a2", "WorkspaceAlpha")},
		{"behavior_ws_then_legacy20", behaviorWS("a3", "WorkspaceBeta"), legacyBehaviorGlobal("b3")},
		{"seed_ws_then_history", seedWS("a4", "WorkspaceBeta"), historyGlobal("b4")},
		{"behavior_ws_then_explicit", behaviorWS("a5", "ProjectAlpha"), explicitGlobal("b5")},
		{"explicit_then_behavior_ws", explicitGlobal("b6"), behaviorWS("a6", "ProjectAlpha")},
	} {
		if dec := DecideApplicabilityMerge(tc.a, tc.b, ApplicabilityMergeOptions{}); dec.Merge {
			t.Fatalf("%s: DecideApplicabilityMerge approved incompatible merge: %+v", tc.name, dec)
		}
	}

	// 2. Direct unit-test accumulateScopesForMode(on) never widens concrete scope with non-explicit global.
	for _, tc := range []struct {
		name  string
		a, b  *entry.Entry
		wantP string
	}{
		{"ws_and_defaulted", behaviorWS("s1", "WorkspaceAlpha"), defaultedGlobal("s2"), "WorkspaceAlpha"},
		{"ws_and_legacy20", behaviorWS("s3", "WorkspaceBeta"), legacyBehaviorGlobal("s4"), "WorkspaceBeta"},
		{"seed_and_history", seedWS("s5", "WorkspaceBeta"), historyGlobal("s6"), "WorkspaceBeta"},
	} {
		scopes, _ := accumulateScopesForMode(ApplicabilityMergeOn, scopePartyOf(tc.a), scopePartyOf(tc.b))
		if hasGlobalScope(scopes) || len(scopes) != 1 || scopes[0].Name != tc.wantP {
			t.Fatalf("%s: accumulateScopesForMode(on) = %+v, want [%s]", tc.name, scopes, tc.wantP)
		}
	}

	// Standalone legacy daily/20 global keeps ScopeDefaulted=false while settle reads TriUnstated.
	{
		alone := legacyBehaviorGlobal("b3-alone")
		if alone.ScopeDefaulted {
			t.Fatalf("legacy behavior global ScopeDefaulted must stay false")
		}
		appAlone := settle.ComputeApplicability(settle.ApplicabilityFromEntry(alone, EntryLegacyDefaultGlobal(alone), nil, nil))
		if appAlone.Place.Value != settle.TriUnstated {
			t.Fatalf("legacy behavior global alone Place = %q, want unstated", appAlone.Place.Value)
		}
	}

	// 3. Limited(Alpha) + Limited(Beta) on same system merges into union [project:Alpha, project:Beta] (Row 4).
	{
		c, _ := newCurator(t, nil, "shadow")
		c.Cfg.Language = "en"
		c.Cfg.ApplicabilityMerge = ApplicabilityMergeOn
		c.Now = func() time.Time { return fixedNow }
		into, from := behaviorWS("l1", "WorkspaceAlpha"), behaviorWS("l2", "WorkspaceBeta")
		c.St.S.Entries[into.ID] = into
		c.St.S.Entries[from.ID] = from
		if err := c.Merge(from.ID, into.ID, "synthetic merge", "run-on"); err != nil {
			t.Fatalf("Limited+Limited same-system merge failed: %v", err)
		}
		got := c.St.S.Entries[into.ID]
		if hasGlobalScope(got.Scopes) || len(got.Scopes) != 2 {
			t.Fatalf("Limited+Limited scopes = %+v, want 2 project scopes", got.Scopes)
		}
		app := settle.ComputeApplicability(settle.ApplicabilityFromEntry(got, EntryLegacyDefaultGlobal(got), nil, []string{"WorkspaceAlpha", "WorkspaceBeta"}))
		if app.Place.Value != settle.TriLimited || len(app.Place.LimitedTo) != 2 {
			t.Fatalf("Limited+Limited Place = %+v, want TriLimited with 2 places", app.Place)
		}
	}

	// 4. ExplicitGlobal (SelfReport) + Unstated (Row 3) merges symmetrically into TriUnlimited via DecideApplicabilityMerge.
	for _, tc := range []struct {
		name string
		a, b *entry.Entry
	}{
		{"explicit_then_defaulted", explicitGlobal("u1"), defaultedGlobal("u2")},
		{"defaulted_then_explicit", defaultedGlobal("u3"), explicitGlobal("u4")},
	} {
		dec := DecideApplicabilityMerge(tc.a, tc.b, ApplicabilityMergeOptions{})
		if !dec.Merge || !hasGlobalScope(dec.MergedScopes) || dec.MergedScopeDefaulted || dec.CandidateLegacyDefaultGlobal {
			t.Fatalf("%s: unexpected decision %+v", tc.name, dec)
		}
		app := settle.ComputeApplicability(settle.ApplicabilityFromEntry(dec.Candidate, dec.CandidateLegacyDefaultGlobal, nil, nil))
		if app.Place.Value != settle.TriUnlimited {
			t.Fatalf("%s: Place.Value = %q, want unlimited", tc.name, app.Place.Value)
		}
	}

	// 5. Shadow Observe on incompatible scopes keeps legacy merge effective, creates NO -ap1 sibling,
	//    writes ZERO applies:* flags, and records a shadow scope-diff snapshot.
	{
		c, _ := newCurator(t, nil, "shadow")
		c.Cfg.Language = "en"
		c.Cfg.ApplicabilityMerge = ApplicabilityMergeShadow
		c.Now = func() time.Time { return fixedNow }
		id1 := c.Observe(&entry.Entry{
			Facet: entry.Interaction, Grain: entry.Action, Text: "Attach rollback steps before config edits",
			Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "WorkspaceAlpha"}},
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/obs-1", Day: "2026-11-10", Workspace: "WorkspaceAlpha", Who: entry.WhoSelf, Role: "user", Quote: "Attach rollback steps"}},
		}, "run-obs-1")
		id2 := c.Observe(&entry.Entry{
			Facet: entry.Interaction, Grain: entry.Action, Text: "Attach rollback steps before config edits",
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true, OriginVersion: "daily/21@ruleset",
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/obs-2", Day: "2026-12-01", Workspace: "WorkspaceBeta", Who: entry.WhoSelf, Role: "user", Quote: "Attach rollback steps"}},
		}, "run-obs-2")
		if id1 != id2 {
			t.Fatalf("shadow Observe must keep single legacy entry ID: id1=%q id2=%q", id1, id2)
		}
		run := &store.Run{ID: "run-obs-2", Counts: map[string]int{}}
		c.FlushShadowRun(run)
		if got, ok := run.Counts["shadow_decision_panic"]; !ok || got != 0 {
			t.Fatalf("expected run.Counts[shadow_decision_panic]=0, got %+v", run.Counts)
		}
		snaps := readJSONLLines[CurateShadowSnapshot](t, filepath.Join(c.St.Dir, ApplicabilityMergeShadowFile))
		if len(snaps) == 0 || snaps[len(snaps)-1].Kind != "run_summary" || snaps[len(snaps)-1].ScopeMergeDiffs != 1 {
			t.Fatalf("expected shadow run_summary with scope_merge_diffs=1, got %+v", snaps)
		}
		if snaps[len(snaps)-1].ShadowDecisionPanics == nil || *snaps[len(snaps)-1].ShadowDecisionPanics != 0 {
			t.Fatalf("expected shadow_decision_panic=0 in summary, got %+v", snaps[len(snaps)-1])
		}
	}
}

func TestApplicabilityMergeLeverageScopedAndShadowDiff(t *testing.T) {
	t.Setenv(ApplicabilityMergeEnv, "")
	fixedNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	// 1. Pure MergeLeverageScoped / DecideApplicabilityMerge: non-binding reaches merge
	//    symmetrically in fixed order [task_kind -> cross_project -> every_turn], horizon takes shorter.
	eA := &entry.Entry{Leverage: &entry.Leverage{Reach: entry.ReachTaskKind, Horizon: entry.HorizonWeeks}}
	eA.MergeLeverageScoped(&entry.Leverage{Reach: entry.ReachEveryTurn, Horizon: entry.HorizonLasting})
	eB := &entry.Entry{Leverage: &entry.Leverage{Reach: entry.ReachEveryTurn, Horizon: entry.HorizonLasting}}
	eB.MergeLeverageScoped(&entry.Leverage{Reach: entry.ReachTaskKind, Horizon: entry.HorizonWeeks})
	if eA.Leverage.Reach != entry.ReachTaskKind || eB.Leverage.Reach != entry.ReachTaskKind ||
		eA.Leverage.Horizon != entry.HorizonWeeks || eB.Leverage.Horizon != entry.HorizonWeeks {
		t.Fatalf("symmetric non-binding MergeLeverageScoped mismatch: A=%+v B=%+v", eA.Leverage, eB.Leverage)
	}

	// Binding reach (project) vs non-binding reach (cross_project) stays separate in DecideApplicabilityMerge.
	mkLevEntry := func(id string, lv *entry.Leverage) *entry.Entry {
		return &entry.Entry{
			ID: id, Facet: entry.Interaction, Grain: entry.Action, Text: "Check rollout state first",
			Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "WorkspaceAlpha"}},
			Leverage: lv,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/" + id, Day: "2026-11-10", Workspace: "WorkspaceAlpha", Who: entry.WhoSelf, Role: "user"}},
		}
	}
	pEnt := mkLevEntry("lo-p", &entry.Leverage{Reach: entry.ReachProject, Horizon: entry.HorizonWeeks})
	cpEnt := mkLevEntry("lo-cp", &entry.Leverage{Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting})
	if d := DecideApplicabilityMerge(pEnt, cpEnt, ApplicabilityMergeOptions{}); d.Merge || d.Reason != KeepSeparateReachMismatch {
		t.Fatalf("project vs cross_project must stay separate: %+v", d)
	}
	if d := DecideApplicabilityMerge(cpEnt, pEnt, ApplicabilityMergeOptions{}); d.Merge || d.Reason != KeepSeparateReachMismatch {
		t.Fatalf("cross_project vs project must stay separate: %+v", d)
	}

	// 2. Shadow Observe records LeverageMergeDiffs while leaving legacy merge intact.
	c, _ := newCurator(t, nil, "shadow")
	c.Cfg.Language = "en"
	c.Cfg.ApplicabilityMerge = ApplicabilityMergeShadow
	c.Now = func() time.Time { return fixedNow }
	id1 := c.Observe(&entry.Entry{
		Facet: entry.Interaction, Grain: entry.Action, Text: "Check rollout state first",
		Leverage: &entry.Leverage{Reach: entry.ReachProject, Horizon: entry.HorizonWeeks},
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/lo-1", Day: "2026-11-10", Workspace: "WorkspaceAlpha", Who: entry.WhoSelf, Role: "user", Quote: "Check rollout state first"}},
	}, "r1")
	id2 := c.Observe(&entry.Entry{
		Facet: entry.Interaction, Grain: entry.Action, Text: "Check rollout state first",
		Leverage: &entry.Leverage{Reach: entry.ReachEveryTurn, Horizon: entry.HorizonLasting},
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/lo-2", Day: "2026-11-15", Workspace: "WorkspaceAlpha", Who: entry.WhoSelf, Role: "user", Quote: "Check rollout state first"}},
	}, "r2")
	if id1 != id2 {
		t.Fatalf("shadow Observe must keep single legacy entry ID: %q vs %q", id1, id2)
	}
	run := &store.Run{ID: "r2", Counts: map[string]int{}}
	c.FlushShadowRun(run)
	if got, ok := run.Counts["shadow_decision_panic"]; !ok || got != 0 {
		t.Fatalf("expected run.Counts[shadow_decision_panic]=0, got %+v", run.Counts)
	}
	snaps := readJSONLLines[CurateShadowSnapshot](t, filepath.Join(c.St.Dir, ApplicabilityMergeShadowFile))
	if len(snaps) == 0 || snaps[len(snaps)-1].Kind != "run_summary" || snaps[len(snaps)-1].LeverageMergeDiffs != 1 {
		t.Fatalf("expected leverage shadow run_summary, got %+v", snaps)
	}
}

func TestApplicabilityMergeWeeklyNonMutatingSidecarsAndHistory(t *testing.T) {
	t.Setenv(ApplicabilityMergeEnv, "")
	fixedNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	c, _ := newCurator(t, applicabilityBaselineStubModel{}, "shadow")
	c.Cfg.Language = "en"
	c.Cfg.ApplicabilityMerge = ApplicabilityMergeOn
	c.Now = func() time.Time { return fixedNow }
	c.St.S.ActiveDays = []string{"2026-11-10", "2026-11-20", "2026-12-01", "2026-12-06"}

	c.St.S.Entries["cls-m1"] = &entry.Entry{
		ID: "cls-m1", Facet: entry.Interaction, Grain: entry.Class, Type: "merge_check",
		Text: "Check rollback notes before merging in ProjectAlpha", Situation: "Merging in ProjectAlpha",
		Status: entry.Stable, Origin: entry.Behavior, Count: 3, First: "2026-11-10", Last: "2026-12-01",
		Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/w1", Day: "2026-11-10", Workspace: "ProjectAlpha", Who: entry.WhoSelf, Role: "user", Quote: "Check rollback notes before merging"}},
	}
	c.St.S.Entries["cls-m2"] = &entry.Entry{
		ID: "cls-m2", Facet: entry.Interaction, Grain: entry.Class, Type: "merge_check",
		Text: "Confirm rollback notes prior to merge", Situation: "Prior to code merge",
		Status: entry.Stable, Origin: entry.Behavior, Count: 2, First: "2026-11-20", Last: "2026-12-01",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true, OriginVersion: "daily/21@ruleset",
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/w2", Day: "2026-11-20", Who: entry.WhoSelf, Role: "user", Quote: "Confirm rollback notes prior to merge"}},
	}
	// History-only classes under Workflow facet: must emit evidence but ZERO suggestions.
	c.St.S.Entries["cls-h1"] = &entry.Entry{
		ID: "cls-h1", Facet: entry.Workflow, Grain: entry.Class, Type: "hist_check",
		Text: "Archive old release notes in ProjectLegacy", Situation: "Legacy release",
		Status: entry.Stable, Origin: entry.Behavior, Count: 2, First: "2024-03-01", Last: "2024-03-05",
		Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectLegacy"}},
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/h1", Day: "2024-03-01", Era: entry.EraHistory, Who: entry.WhoSelf, Role: "user", Quote: "Archive old release notes"}},
	}
	c.St.S.Entries["cls-h2"] = &entry.Entry{
		ID: "cls-h2", Facet: entry.Workflow, Grain: entry.Class, Type: "hist_check",
		Text: "Store legacy release notes after deploy", Situation: "Legacy deploy",
		Status: entry.Stable, Origin: entry.Behavior, Count: 2, First: "2024-03-02", Last: "2024-03-06",
		Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectLegacy"}},
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/h2", Day: "2024-03-02", Era: entry.EraHistory, Who: entry.WhoSelf, Role: "user", Quote: "Store legacy release notes"}},
	}
	for _, e := range []*entry.Entry{
		{
			ID: "cls-a1", Facet: entry.Judgement, Grain: entry.Class, Type: "release",
			Text: "Run a narrow pilot before full rollout", Situation: "Release planning", Choice: "Start with a pilot",
			Status: entry.Stable, Origin: entry.Behavior, Count: 2, First: "2026-11-10", Last: "2026-11-20",
			ActiveDays: []string{"2026-11-10", "2026-11-20"}, Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/a1", Day: "2026-11-10", Who: entry.WhoSelf, Role: "user", Quote: "Run a narrow pilot first"}},
		},
		{
			ID: "cls-a2", Facet: entry.Judgement, Grain: entry.Class, Type: "release",
			Text: "Verify staging telemetry before wide deployment", Situation: "Release verification", Choice: "Check staging metrics",
			Status: entry.Stable, Origin: entry.Behavior, Count: 2, First: "2026-11-10", Last: "2026-11-20",
			ActiveDays: []string{"2026-11-10", "2026-11-20"}, Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectBeta"}},
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/a2", Day: "2026-11-20", Who: entry.WhoSelf, Role: "user", Quote: "Check staging metrics first"}},
		},
		{
			ID: "cls-a3", Facet: entry.Judgement, Grain: entry.Class, Type: "config",
			Text: "Stage configuration changes on one node first", Situation: "Config updates", Choice: "Canary one node",
			Status: entry.Stable, Origin: entry.Behavior, Count: 2, First: "2026-11-20", Last: "2026-12-01",
			ActiveDays: []string{"2026-11-20", "2026-12-01"}, Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/a3", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", Quote: "Canary one node first"}},
		},
		{
			ID: "abs-existing", Facet: entry.Judgement, Grain: entry.Abstract,
			Text: "Prefer reversible validation steps before broad rollout", Default: "Apply changes everywhere immediately",
			Situations: []string{"release_planning"}, Status: entry.Stable, Origin: entry.Behavior,
			Members: []string{"cls-a1"}, First: "2026-11-10", Last: "2026-11-20",
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
		},
	} {
		c.St.S.Entries[e.ID] = e
	}

	beforeJSON, _ := json.Marshal(c.St.S.Entries)
	beforeProps := len(c.St.S.Proposals)

	run := &store.Run{ID: "weekly-2026-W49", Kind: "weekly", Period: "2026-W49", Counts: map[string]int{}}
	if err := c.runMergeClasses(context.Background(), applicabilityBaselineStubModel{}, "2026-12-06", run, nil, false); err != nil {
		t.Fatalf("runMergeClasses: %v", err)
	}
	if err := c.runLiftAbstracts(context.Background(), applicabilityBaselineStubModel{}, "2026-12-06", run, nil, false); err != nil {
		t.Fatalf("runLiftAbstracts: %v", err)
	}
	if err := c.runReviewImpact(context.Background(), applicabilityBaselineStubModel{}, "2026-12-06", run, nil, false); err != nil {
		t.Fatalf("runReviewImpact: %v", err)
	}

	afterJSON, _ := json.Marshal(c.St.S.Entries)
	if string(beforeJSON) != string(afterJSON) {
		t.Fatalf("weekly pass mutated existing entries under applicability_merge=on")
	}
	if len(c.St.S.Proposals) != beforeProps {
		t.Fatalf("weekly pass wrote state.Proposals under applicability_merge=on: %d -> %d", beforeProps, len(c.St.S.Proposals))
	}

	evPath := filepath.Join(c.St.Dir, PeriodicEvidenceFile)
	sugPath := filepath.Join(c.St.Dir, PeriodicSuggestionsFile)
	assertMode0600(t, evPath)
	assertMode0600(t, sugPath)

	evs := readJSONLLines[PeriodicEvidenceRecord](t, evPath)
	sugs := readJSONLLines[PeriodicSuggestionRecord](t, sugPath)
	if len(evs) == 0 {
		t.Fatal("expected periodic-evidence.jsonl records")
	}
	if len(sugs) == 0 {
		t.Fatal("expected periodic-suggestions.jsonl records")
	}

	// Re-running the same weekly pass on unchanged evidence MUST NOT duplicate lines.
	run2 := &store.Run{ID: "weekly-2026-W49-retry", Kind: "weekly", Period: "2026-W49", Counts: map[string]int{}}
	if err := c.runMergeClasses(context.Background(), applicabilityBaselineStubModel{}, "2026-12-06", run2, nil, false); err != nil {
		t.Fatalf("runMergeClasses retry: %v", err)
	}
	if err := c.runReviewImpact(context.Background(), applicabilityBaselineStubModel{}, "2026-12-06", run2, nil, false); err != nil {
		t.Fatalf("runReviewImpact retry: %v", err)
	}
	if gotEvs := len(readJSONLLines[PeriodicEvidenceRecord](t, evPath)); gotEvs != len(evs) {
		t.Fatalf("periodic evidence duplicated on retry: %d -> %d", len(evs), gotEvs)
	}
	if gotSugs := len(readJSONLLines[PeriodicSuggestionRecord](t, sugPath)); gotSugs != len(sugs) {
		t.Fatalf("periodic suggestions duplicated on retry: %d -> %d", len(sugs), gotSugs)
	}

	sawHistoryEvidence := false
	for _, ev := range evs {
		if ev.SourceTier != SourceTierPeriodic || ev.Period != "2026-W49" || ev.Day != "2026-12-06" || ev.TargetID == "" {
			t.Fatalf("incomplete periodic evidence record: %+v", ev)
		}
		if ev.TargetID == "cls-h1" || ev.TargetID == "cls-h2" {
			sawHistoryEvidence = true
		}
	}
	if !sawHistoryEvidence {
		t.Fatal("expected history-only classes to still emit provenance evidence")
	}
	for _, sg := range sugs {
		if sg.SourceTier != SourceTierPeriodic || sg.Period != "2026-W49" || sg.Day != "2026-12-06" || sg.Action == "" || sg.TargetID == "" {
			t.Fatalf("incomplete periodic suggestion record: %+v", sg)
		}
		if sg.TargetID == "cls-h1" || sg.TargetID == "cls-h2" {
			t.Fatalf("history-only entry must never generate suggestions: %+v", sg)
		}
	}

	// Rollback to off must retain sidecar files untouched.
	c.Cfg.ApplicabilityMerge = ApplicabilityMergeOff
	if _, err := os.Stat(evPath); err != nil {
		t.Fatalf("evidence sidecar lost after rollback to off: %v", err)
	}
	if _, err := os.Stat(sugPath); err != nil {
		t.Fatalf("suggestions sidecar lost after rollback to off: %v", err)
	}
}

func TestApplicabilityMergeThresholdsAndShadowReport(t *testing.T) {
	t.Setenv(ApplicabilityMergeEnv, "")
	fixedNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	var activeDays []string
	startDay := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 200; i++ {
		activeDays = append(activeDays, startDay.AddDate(0, 0, i).Format("2006-01-02"))
	}
	activeDays = append(activeDays, "2026-12-06")

	makeState := func() *store.State {
		st := &store.State{ActiveDays: slices.Clone(activeDays), Entries: map[string]*entry.Entry{}}
		entries := []*entry.Entry{
			{
				ID: "th-guard-exp", Facet: entry.Interaction, Grain: entry.Action, Type: "guardrail",
				Text: "Freeze billing scripts during November", Status: entry.Stable,
				Origin: entry.Behavior, Clock: entry.ClockGuardrail, GuardrailExempt: true,
				First: "2026-11-01", Last: "2026-11-05", Count: 2,
				Vt:       &entry.ValidTime{F: "2026-11-01", T: "2026-12-01", P: entry.VTPrecDay, B: entry.VTBasisStated},
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/t1", Day: "2026-11-01", Who: entry.WhoSelf, Role: "user", Quote: "Freeze until Dec 1"}},
			},
			{
				ID: "th-guard-open", Facet: entry.Interaction, Grain: entry.Action, Type: "guardrail",
				Text: "Never fabricate citations", Status: entry.Stable,
				Origin: entry.Behavior, Clock: entry.ClockGuardrail, GuardrailExempt: true,
				First: "2026-05-05", Last: "2026-05-05", Count: 1,
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/t2", Day: "2026-05-05", Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "Never fabricate citations"}},
			},
			{
				ID: "th-ephem-quiet", Facet: entry.Workflow, Grain: entry.Action, Type: "task_note",
				Text: "Check staging queue twice daily", Status: entry.Stable,
				Origin: entry.Behavior, Clock: entry.ClockEphemeral, MemoryClass: entry.ClassEphemeral,
				First: "2026-09-25", Last: "2026-10-01", Count: 3,
				Evidence: []entry.Evidence{
					{Source: entry.SrcAssistant, Ref: "chats/t3a", Day: "2026-09-25", Who: entry.WhoSelf, Role: "user", Quote: "Check staging queue"},
					{Source: entry.SrcAssistant, Ref: "chats/t3b", Day: "2026-10-01", Who: entry.WhoSelf, Role: "user", Quote: "Check staging queue"},
				},
			},
			{
				ID: "th-ephem-cand", Facet: entry.Workflow, Grain: entry.Action, Type: "task_note",
				Text: "Inspect nightly queue lag once", Status: entry.Candidate,
				Origin: entry.Behavior, Clock: entry.ClockEphemeral, MemoryClass: entry.ClassEphemeral,
				First: "2026-10-01", Last: "2026-10-01", Count: 1,
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/t3c", Day: "2026-10-01", Who: entry.WhoSelf, Role: "user", Quote: "Inspect nightly queue lag"}},
			},
			{
				ID: "th-seed-recent", Facet: entry.Persona, Grain: entry.Action, Type: "focus",
				Text: "Ramping on distributed tracing", Status: entry.Stable,
				Origin: entry.Seed, TrustLevel: entry.SeedTrustUserConfirmed,
				Seed:  &entry.SeedInfo{Source: "archive", ID: "S-40", Confirmed: "2026-05-10", Expiring: "recent"},
				First: "2026-05-10", Last: "2026-05-10", Count: 1,
			},
			{
				ID: "th-future-vt", Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
				Text: "Use v2 release checklist starting Dec 20", Status: entry.Candidate,
				Origin: entry.SelfReport, First: "2026-12-01", Last: "2026-12-01", Count: 1,
				Vt: &entry.ValidTime{F: "2026-12-20", P: entry.VTPrecDay, B: entry.VTBasisStated},
			},
			{
				ID: "th-workflow-exp", Facet: entry.Workflow, Grain: entry.Action, Type: "process",
				Text: "Freeze schema migrations until Dec 1", Status: entry.Stable,
				Origin: entry.SelfReport, First: "2026-11-01", Last: "2026-11-01", Count: 1,
				Vt: &entry.ValidTime{F: "2026-11-01", T: "2026-12-01", P: entry.VTPrecDay, B: entry.VTBasisStated},
			},
			{
				ID: "th-validto-exp", Facet: entry.Workflow, Grain: entry.Action, Type: "process",
				Text: "Legacy ValidTo migration freeze until Dec 1", Status: entry.Stable,
				Origin: entry.SelfReport, First: "2026-11-01", Last: "2026-11-01", Count: 1,
				ValidFrom: "2026-11-01", ValidTo: "2026-12-01",
			},
			{
				ID: "th-long-rule", Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
				Text: "Present rollback summary before config edits", Status: entry.Stable,
				Origin: entry.Behavior, Kind: entry.KindRule,
				First: "2026-05-05", Last: "2026-05-10", Count: 3,
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/t7", Day: "2026-05-10", Who: entry.WhoSelf, Role: "user", Quote: "Present rollback summary"}},
			},
		}
		for _, e := range entries {
			st.Entries[e.ID] = e
		}
		return st
	}

	st := makeState()
	checkOn := func(id string, want entry.Status) {
		t.Helper()
		e := st.Entries[id]
		dec, _ := SettleWithMode(st, e, tally(st, e), "2026-12-06", ApplicabilityMergeOn)
		if dec.Status != want {
			t.Fatalf("%s on mode = %q (%s), want %q", id, dec.Status, dec.Why, want)
		}
	}
	checkOn("th-guard-exp", entry.Retired)
	checkOn("th-workflow-exp", entry.Retired)
	checkOn("th-validto-exp", entry.Retired)
	checkOn("th-future-vt", entry.Candidate)
	checkOn("th-guard-open", entry.Stable)
	checkOn("th-ephem-quiet", entry.Stable)
	checkOn("th-ephem-cand", entry.Candidate)
	checkOn("th-seed-recent", entry.Stable)
	checkOn("th-long-rule", entry.Stable)

	// Long-term rule count without explicit end under on >= off.
	noEndIDs := []string{"th-guard-open", "th-ephem-quiet", "th-seed-recent", "th-long-rule"}
	stableOff, stableOn := 0, 0
	for _, id := range noEndIDs {
		e := st.Entries[id]
		if d, _ := SettleWithMode(st, e, tally(st, e), "2026-12-06", ApplicabilityMergeOff); d.Status == entry.Stable {
			stableOff++
		}
		if d, _ := SettleWithMode(st, e, tally(st, e), "2026-12-06", ApplicabilityMergeOn); d.Status == entry.Stable {
			stableOn++
		}
	}
	if stableOn < stableOff {
		t.Fatalf("stable count on (%d) < off (%d)", stableOn, stableOff)
	}

	// Shadow mode: keeps legacy effective AND appends per-run snapshots (no cross-run accumulation; includes Candidate).
	c, _ := newCurator(t, nil, "shadow")
	c.Cfg.Language = "en"
	c.Cfg.ApplicabilityMerge = ApplicabilityMergeShadow
	c.Now = func() time.Time { return fixedNow }
	c.St.S = makeState()
	run1 := &store.Run{ID: "daily-shadow-1", Counts: map[string]int{}}
	run2 := &store.Run{ID: "daily-shadow-2", Counts: map[string]int{}}
	c.settleAll("2026-12-06", run1)
	c.settleAll("2026-12-06", run2)
	for _, r := range []*store.Run{run1, run2} {
		if got, ok := r.Counts["shadow_decision_panic"]; !ok || got != 0 {
			t.Fatalf("run %s: expected shadow_decision_panic=0, got %+v", r.ID, r.Counts)
		}
	}

	if c.St.S.Entries["th-ephem-quiet"].Status != entry.Dormant {
		t.Fatalf("shadow mode must keep legacy Dormant effective, got %q", c.St.S.Entries["th-ephem-quiet"].Status)
	}
	if c.St.S.Entries["th-ephem-cand"].Status != entry.Dormant {
		t.Fatalf("shadow mode must keep legacy candidate Dormant effective, got %q", c.St.S.Entries["th-ephem-cand"].Status)
	}
	if c.St.S.Entries["th-seed-recent"].Status != entry.Dormant {
		t.Fatalf("shadow mode must keep legacy seed Dormant effective, got %q", c.St.S.Entries["th-seed-recent"].Status)
	}
	shadowPath := filepath.Join(c.St.Dir, ApplicabilityMergeShadowFile)
	assertMode0600(t, shadowPath)
	snaps := readJSONLLines[CurateShadowSnapshot](t, shadowPath)
	if len(snaps) != 2 {
		t.Fatalf("expected 2 per-run shadow snapshots, got %d", len(snaps))
	}
	for i, sn := range snaps {
		if sn.QuietDormancyPreventedTotal != 3 {
			t.Fatalf("snapshot %d: expected quiet_dormancy_prevented_total=3 (stable+candidate+seed), got %+v", i, sn)
		}
		if sn.QuietDormancyPreventedByCategory["ephemeral_30d"] != 2 {
			t.Fatalf("snapshot %d: expected ephemeral_30d=2 (stable+candidate), got %+v", i, sn.QuietDormancyPreventedByCategory)
		}
		if sn.QuietDormancyPreventedByCategory["seed_recent"] != 1 {
			t.Fatalf("snapshot %d: expected seed_recent=1, got %+v", i, sn.QuietDormancyPreventedByCategory)
		}
		if sn.ExplicitEndRetiredAdded < 2 || sn.FutureStartKeptCandidate < 1 {
			t.Fatalf("snapshot %d: expected explicit_end_retired_added>=2 and future_start_kept_candidate>=1, got %+v", i, sn)
		}
		if sn.Kind != "run_summary" || sn.ShadowDecisionPanics == nil || *sn.ShadowDecisionPanics != 0 {
			t.Fatalf("snapshot %d: expected run_summary with shadow_decision_panic=0, got %+v", i, sn)
		}
	}
	if snaps[0].QuietDormancyPreventedTotal != snaps[1].QuietDormancyPreventedTotal {
		t.Fatalf("shadow snapshot counts must not accumulate across runs: %d vs %d", snaps[0].QuietDormancyPreventedTotal, snaps[1].QuietDormancyPreventedTotal)
	}
}

func TestApplicabilityMergeLegacyStateRoundTripAndNoEveryTurn(t *testing.T) {
	// 1. runtime store.Open + Save byte-for-byte state.json round-trip under off mode.
	dir := t.TempDir()
	st0, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open init: %v", err)
	}
	st0.S.Entries["e-old"] = &entry.Entry{
		ID: "e-old", Facet: entry.Interaction, Grain: entry.Action,
		Text: "Verify state first", Status: entry.Stable, Origin: entry.Behavior,
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
		First:  "2026-10-01", Last: "2026-10-01", Count: 1,
	}
	if err := st0.Save(); err != nil {
		t.Fatalf("store.Save init: %v", err)
	}
	statePath := filepath.Join(dir, "state.json")
	beforeBytes, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read initial state.json: %v", err)
	}
	_ = st0.Close()

	st1, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open reload: %v", err)
	}
	if err := st1.Save(); err != nil {
		t.Fatalf("store.Save reload: %v", err)
	}
	afterBytes, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read reloaded state.json: %v", err)
	}
	_ = st1.Close()
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Fatalf("real store.Open+Save round-trip drifted:\nbefore: %s\nafter:  %s", string(beforeBytes), string(afterBytes))
	}

	// 2. Old Config JSON without applicability_merge defaults cleanly to off.
	cfg, err := ParseConfig(json.RawMessage(`{"language":"en"}`))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	t.Setenv(ApplicabilityMergeEnv, "")
	if cfg.ApplicabilityMergeMode() != ApplicabilityMergeOff {
		t.Fatalf("legacy config mode = %q, want off", cfg.ApplicabilityMergeMode())
	}

	// 3. Non-tautological check: under off, a gate-passing abstract lift creates a new
	//    Abstract with Impact.Moment=="every_turn"; under on, no new abstract is created
	//    and constructed proposals never carry Impact.Moment=="every_turn".
	setupAbstractCurator := func(mode string) *Curator {
		c, _ := newCurator(t, curateExtraAbstractStubModel{}, "shadow")
		c.Cfg.Language = "en"
		c.Cfg.ApplicabilityMerge = mode
		c.St.S.ActiveDays = []string{"2026-11-10", "2026-11-20", "2026-11-22", "2026-12-01", "2026-12-02", "2026-12-06"}
		for _, e := range []*entry.Entry{
			{
				ID: "cls-j1", Facet: entry.Judgement, Grain: entry.Class, Type: "release",
				Text: "Run a narrow pilot before full rollout", Situation: "Release planning", Choice: "Start with a pilot",
				Status: entry.Stable, Origin: entry.Behavior, Count: 2, First: "2026-11-10", Last: "2026-11-20",
				ActiveDays: []string{"2026-11-10", "2026-11-20"}, Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/j1", Day: "2026-11-10", Who: entry.WhoSelf, Role: "user", Quote: "Run a narrow pilot first"}},
			},
			{
				ID: "cls-j2", Facet: entry.Judgement, Grain: entry.Class, Type: "release",
				Text: "Verify staging telemetry before wide deployment", Situation: "Release verification", Choice: "Check staging metrics",
				Status: entry.Stable, Origin: entry.Behavior, Count: 2, First: "2026-11-10", Last: "2026-11-20",
				ActiveDays: []string{"2026-11-10", "2026-11-20"}, Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectBeta"}},
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/j2", Day: "2026-11-20", Who: entry.WhoSelf, Role: "user", Quote: "Check staging metrics first"}},
			},
			{
				ID: "cls-j3", Facet: entry.Judgement, Grain: entry.Class, Type: "config",
				Text: "Stage configuration changes on one node first", Situation: "Config updates", Choice: "Canary one node",
				Status: entry.Stable, Origin: entry.Behavior, Count: 2, First: "2026-11-20", Last: "2026-12-01",
				ActiveDays: []string{"2026-11-20", "2026-12-01"}, Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/j3", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", Quote: "Canary one node first"}},
			},
			{
				ID: "cls-j4", Facet: entry.Judgement, Grain: entry.Class, Type: "deploy",
				Text: "Verify rollback checklist before production rollout", Situation: "Production deploy", Choice: "Confirm rollback steps",
				Status: entry.Stable, Origin: entry.Behavior, Count: 2, First: "2026-11-22", Last: "2026-12-02",
				ActiveDays: []string{"2026-11-22", "2026-12-02"}, Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true,
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/j4", Day: "2026-12-02", Who: entry.WhoSelf, Role: "user", Quote: "Confirm rollback steps first"}},
			},
			{
				ID: "abs-ext", Facet: entry.Judgement, Grain: entry.Abstract,
				Text: "Prefer reversible validation steps before broad rollout", Default: "Apply changes everywhere immediately",
				Situations: []string{"release_planning"}, Status: entry.Stable, Origin: entry.Behavior,
				Members: []string{"cls-j1"}, First: "2026-11-10", Last: "2026-11-20",
				Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
			},
		} {
			c.St.S.Entries[e.ID] = e
		}
		return c
	}

	cOff := setupAbstractCurator(ApplicabilityMergeOff)
	runOff := &store.Run{ID: "w-abs-off", Kind: "weekly", Period: "2026-W49", Counts: map[string]int{}}
	if err := cOff.runLiftAbstracts(context.Background(), curateExtraAbstractStubModel{}, "2026-12-06", runOff, nil, false); err != nil {
		t.Fatalf("runLiftAbstracts off: %v", err)
	}
	if runOff.Counts["abstract_new"] < 1 {
		t.Fatalf("expected off mode to create >=1 abstract, got %+v", runOff.Counts)
	}
	sawOffEveryTurn := false
	for _, e := range cOff.St.S.Entries {
		if e.Grain == entry.Abstract && e.ID != "abs-ext" && e.Impact.Moment == "every_turn" {
			sawOffEveryTurn = true
		}
	}
	if !sawOffEveryTurn {
		t.Fatal("expected off mode new abstract to carry Impact.Moment=every_turn")
	}

	cOn := setupAbstractCurator(ApplicabilityMergeOn)
	runOn := &store.Run{ID: "w-abs-on", Kind: "weekly", Period: "2026-W49", Counts: map[string]int{}}
	if err := cOn.runLiftAbstracts(context.Background(), curateExtraAbstractStubModel{}, "2026-12-06", runOn, nil, false); err != nil {
		t.Fatalf("runLiftAbstracts on: %v", err)
	}
	if runOn.Counts["abstract_new"] != 0 || runOn.Counts["periodic_abstract_evidence"] < 2 {
		t.Fatalf("expected on mode to avoid creating abstracts and emit periodic evidence, got %+v", runOn.Counts)
	}
	for _, e := range cOn.St.S.Entries {
		if e.Impact.Moment == "every_turn" {
			t.Fatalf("unexpected every_turn impact on %s under applicability_merge=on", e.ID)
		}
	}
}
