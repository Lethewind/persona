package curate

// Pre-change baseline recording test for applicability_merge (recorded on
// unmodified origin/main before any applicability_merge changes). Captures
// byte-identical legacy behavior for scope merging, leverage merging, weekly
// class merge / abstract lift / impact review, and thresholds.Settle. Synthetic
// English fixtures only, zero real model calls.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

type applicabilityBaselineStubModel struct{}

func (applicabilityBaselineStubModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	switch r.Step {
	case "merge":
		var in mergeInput
		_ = json.Unmarshal([]byte(r.User), &in)
		var ids []string
		for _, cl := range in.Classes {
			ids = append(ids, cl.ID)
		}
		sort.Strings(ids)
		out := mergeOutput{}
		if len(ids) >= 2 {
			out.Kinds = []mergeKind{{
				Situation: "Before merging code changes in any repository",
				Text:      "Always verify rollback notes before merging changes",
				Classes:   ids,
				Reason:    "synthetic weekly class merge",
			}}
		}
		b, _ := json.Marshal(out)
		return model.Response{Text: string(b), Model: "stub-baseline"}, nil
	case "abstract":
		var in absInput
		_ = json.Unmarshal([]byte(r.User), &in)
		if len(in.Classes) < 3 {
			return model.Response{Text: `{"abstracts":[]}`, Model: "stub-baseline"}, nil
		}
		sort.Slice(in.Classes, func(i, j int) bool { return in.Classes[i].ID < in.Classes[j].ID })
		sort.Slice(in.Abstracts, func(i, j int) bool { return in.Abstracts[i].ID < in.Abstracts[j].ID })
		propNew := absProposal{
			Text:    "Validate assumptions with small reversible pilots before broad changes",
			Default: "Roll out broad changes directly without a small pilot",
			Situations: []absSituation{
				{Name: "release_planning", Members: []string{in.Classes[0].ID, in.Classes[1].ID}},
				{Name: "config_updates", Members: []string{in.Classes[2].ID}},
			},
			Exception: "Emergency security patches bypass staged pilots",
			Reason:    "synthetic abstract lift",
		}
		props := []absProposal{propNew}
		if len(in.Abstracts) > 0 {
			props = append(props, absProposal{
				Extends: in.Abstracts[0].ID,
				Text:    in.Abstracts[0].Text,
				Default: in.Abstracts[0].Default,
				Situations: []absSituation{
					{Name: "release_planning", Members: []string{in.Classes[0].ID, in.Classes[1].ID}},
					{Name: "config_updates", Members: []string{in.Classes[2].ID}},
				},
				Reason: "synthetic abstract extend",
			})
		}
		b, _ := json.Marshal(absOutput{Abstracts: props})
		return model.Response{Text: string(b), Model: "stub-baseline"}, nil
	case "review":
		var in reviewInput
		_ = json.Unmarshal([]byte(r.User), &in)
		out := reviewOutput{}
		if in.Question == "anyone" {
			f := false
			for _, it := range in.Items {
				out.Answers = append(out.Answers, reviewAnswer{ID: it.ID, Anyone: &f, Reason: "distinct preference"})
			}
		} else {
			for i, it := range in.Items {
				if i%2 == 0 {
					out.Answers = append(out.Answers, reviewAnswer{ID: it.ID, Moment: "none", Reason: "no clear action"})
				} else {
					out.Answers = append(out.Answers, reviewAnswer{ID: it.ID, Moment: "report", Action: "include risk summary", Reason: "report risk"})
				}
			}
		}
		b, _ := json.Marshal(out)
		return model.Response{Text: string(b), Model: "stub-baseline"}, nil
	default:
		return model.Response{Text: `{}`, Model: "stub-baseline"}, nil
	}
}

type curateMergeBaselineSnapshot struct {
	ScopeMerges     map[string]scopeMergeSnap      `json:"scope_merges"`
	LeverageMerges  map[string]*entry.Leverage     `json:"leverage_merges"`
	WeeklyEntries   []weeklyEntrySnap              `json:"weekly_entries"`
	WeeklyCounts    map[string]int                 `json:"weekly_counts"`
	ThresholdChecks map[string]thresholdResultSnap `json:"threshold_checks"`
}

type scopeMergeSnap struct {
	Scopes         []entry.Scope `json:"scopes"`
	ScopeDefaulted bool          `json:"scope_defaulted"`
}

type weeklyEntrySnap struct {
	ID             string          `json:"id"`
	Grain          entry.Grain     `json:"grain"`
	Facet          entry.Facet     `json:"facet"`
	Text           string          `json:"text"`
	Situation      string          `json:"situation,omitempty"`
	Exception      string          `json:"exception,omitempty"`
	Status         entry.Status    `json:"status"`
	Parent         string          `json:"parent,omitempty"`
	Members        []string        `json:"members,omitempty"`
	MergedInto     string          `json:"merged_into,omitempty"`
	Scopes         []entry.Scope   `json:"scopes,omitempty"`
	ScopeDefaulted bool            `json:"scope_defaulted,omitempty"`
	Impact         entry.Impact    `json:"impact"`
	Leverage       *entry.Leverage `json:"leverage,omitempty"`
	Flags          []string        `json:"flags,omitempty"`
}

type thresholdResultSnap struct {
	Status entry.Status `json:"status"`
	Why    string       `json:"why"`
	Ask    bool         `json:"ask"`
}

func compareBaselineGolden(t *testing.T, tag, relPath string, got []byte) {
	t.Helper()
	want, err := os.ReadFile(relPath)
	if err != nil {
		t.Fatalf("read golden %s: %v", relPath, err)
	}
	if string(want) != string(got) {
		t.Fatalf("%s baseline mismatch (got %d bytes, want %d bytes)", tag, len(got), len(want))
	}
}

func TestApplicabilityMergeCurateBaselineGolden(t *testing.T) {
	fixedNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	snap := curateMergeBaselineSnapshot{
		ScopeMerges:     map[string]scopeMergeSnap{},
		LeverageMerges:  map[string]*entry.Leverage{},
		ThresholdChecks: map[string]thresholdResultSnap{},
	}

	// 1. Scope merges via Curator.Merge and Curator.Observe.
	runMergePair := func(name string, into, from *entry.Entry) {
		c, _ := newCurator(t, nil, "shadow")
		c.Cfg.Language = "en"
		c.Now = func() time.Time { return fixedNow }
		c.St.S.Entries[into.ID] = into
		c.St.S.Entries[from.ID] = from
		if err := c.Merge(from.ID, into.ID, "synthetic merge", "run-scope-"+name); err != nil {
			t.Fatalf("merge %s: %v", name, err)
		}
		got := c.St.S.Entries[into.ID]
		snap.ScopeMerges[name] = scopeMergeSnap{Scopes: got.Scopes, ScopeDefaulted: got.ScopeDefaulted}
	}

	runMergePair("seed_ws_plus_defaulted_global",
		&entry.Entry{
			ID: "m-into-1", Facet: entry.Interaction, Grain: entry.Action,
			Text: "Keep notes in WorkspaceAlpha handbook", Status: entry.Stable, Origin: entry.Seed,
			Seed:   &entry.SeedInfo{Source: "archive", ID: "S-10", Kind: "rule"},
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "WorkspaceAlpha"}},
			First:  "2026-11-01", Last: "2026-11-01", Count: 1,
			Evidence: []entry.Evidence{{Source: "seed", Ref: "seed/archive/S-10", Day: "2026-11-01", Workspace: "WorkspaceAlpha", Quote: "Keep notes in WorkspaceAlpha handbook"}},
		},
		&entry.Entry{
			ID: "m-from-1", Facet: entry.Interaction, Grain: entry.Action,
			Text: "Keep notes in handbook", Status: entry.Candidate, Origin: entry.Behavior,
			OriginVersion: "daily/21@ruleset",
			Scopes:        []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true,
			First: "2026-12-01", Last: "2026-12-01", Count: 1,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/synth-1", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", Quote: "Keep notes in handbook"}},
		},
	)

	runMergePair("seed_ws_plus_history_global",
		&entry.Entry{
			ID: "m-into-2", Facet: entry.Interaction, Grain: entry.Action,
			Text: "Use WorkspaceBeta format", Status: entry.Stable, Origin: entry.Seed,
			Seed:   &entry.SeedInfo{Source: "archive", ID: "S-11", Kind: "rule"},
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "WorkspaceBeta"}},
			First:  "2026-11-02", Last: "2026-11-02", Count: 1,
			Evidence: []entry.Evidence{{Source: "seed", Ref: "seed/archive/S-11", Day: "2026-11-02", Workspace: "WorkspaceBeta", Quote: "Use WorkspaceBeta format"}},
		},
		&entry.Entry{
			ID: "m-from-2", Facet: entry.Interaction, Grain: entry.Action,
			Text: "Use standard format", Status: entry.Candidate, Origin: entry.Behavior,
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: false,
			First: "2024-05-10", Last: "2024-05-10", Count: 1,
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/old-1", Day: "2024-05-10", Era: entry.EraHistory, Who: entry.WhoSelf, Role: "user", Quote: "Use standard format"}},
		},
	)

	runMergePair("project_plus_explicit_global",
		&entry.Entry{
			ID: "m-into-3", Facet: entry.Interaction, Grain: entry.Action,
			Text: "Verify state before reporting", Status: entry.Stable, Origin: entry.Behavior,
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
			First:  "2026-11-05", Last: "2026-11-05", Count: 1,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/synth-2", Day: "2026-11-05", Workspace: "ProjectAlpha", Who: entry.WhoSelf, Role: "user", Quote: "Verify state before reporting"}},
		},
		&entry.Entry{
			ID: "m-from-3", Facet: entry.Interaction, Grain: entry.Action,
			Text: "Verify state everywhere before reporting", Status: entry.Stable, Origin: entry.Behavior,
			OriginVersion: "daily/21@ruleset",
			Scopes:        []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: false,
			First: "2026-12-02", Last: "2026-12-02", Count: 1,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/synth-3", Day: "2026-12-02", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement, Quote: "Everywhere, verify state before reporting"}},
		},
	)

	runMergePair("two_projects",
		&entry.Entry{
			ID: "m-into-4", Facet: entry.Interaction, Grain: entry.Action,
			Text: "Show diff summary first", Status: entry.Stable, Origin: entry.Behavior,
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
			First:  "2026-11-05", Last: "2026-11-05", Count: 1,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/synth-4", Day: "2026-11-05", Workspace: "ProjectAlpha", Quote: "Show diff summary first"}},
		},
		&entry.Entry{
			ID: "m-from-4", Facet: entry.Interaction, Grain: entry.Action,
			Text: "Show diff summary first in beta", Status: entry.Stable, Origin: entry.Behavior,
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectBeta"}},
			First:  "2026-11-06", Last: "2026-11-06", Count: 1,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/synth-5", Day: "2026-11-06", Workspace: "ProjectBeta", Quote: "Show diff summary first"}},
		},
	)

	{
		c, _ := newCurator(t, nil, "shadow")
		c.Cfg.Language = "en"
		c.Now = func() time.Time { return fixedNow }
		id1 := c.Observe(&entry.Entry{
			Facet: entry.Interaction, Grain: entry.Action, Text: "Attach rollback steps before config edits",
			Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "WorkspaceAlpha"}},
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/obs-1", Day: "2026-11-10", Workspace: "WorkspaceAlpha", Who: entry.WhoSelf, Role: "user", Quote: "Attach rollback steps before config edits"}},
		}, "run-obs-1")
		id2 := c.Observe(&entry.Entry{
			Facet: entry.Interaction, Grain: entry.Action, Text: "Attach rollback steps before config edits",
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true, OriginVersion: "daily/21@ruleset",
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/obs-2", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", Quote: "Attach rollback steps before config edits"}},
		}, "run-obs-2")
		if id1 == "" || id1 != id2 {
			t.Fatalf("expected same observed entry ID: %q vs %q", id1, id2)
		}
		got := c.St.S.Entries[id1]
		snap.ScopeMerges["observe_sighting_ws_plus_defaulted_global"] = scopeMergeSnap{Scopes: got.Scopes, ScopeDefaulted: got.ScopeDefaulted}
	}

	// 2. Leverage merges.
	runLev := func(name string, a, b *entry.Leverage) {
		e := &entry.Entry{Leverage: a}
		e.MergeLeverage(b)
		snap.LeverageMerges[name] = e.Leverage
	}
	runLev("project_plus_cross_project",
		&entry.Leverage{Reach: entry.ReachProject, Horizon: entry.HorizonWeeks, Principle: "keep reversible steps", PrincipleInferred: true},
		&entry.Leverage{Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting, Principle: "always preserve rollback"},
	)
	runLev("one_off_plus_every_turn",
		&entry.Leverage{Reach: entry.ReachOneOff, Horizon: entry.HorizonDays},
		&entry.Leverage{Reach: entry.ReachEveryTurn, Horizon: entry.HorizonMonths},
	)
	runLev("cross_project_plus_project",
		&entry.Leverage{Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting},
		&entry.Leverage{Reach: entry.ReachProject, Horizon: entry.HorizonWeeks},
	)

	// 3. Weekly class merge, abstract lift, and impact review.
	{
		c, _ := newCurator(t, applicabilityBaselineStubModel{}, "shadow")
		c.Cfg.Language = "en"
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
		c.St.S.Entries["cls-a1"] = &entry.Entry{
			ID: "cls-a1", Facet: entry.Judgement, Grain: entry.Class, Type: "release",
			Text: "Run a narrow pilot before full rollout", Situation: "Release planning", Choice: "Start with a pilot",
			Status: entry.Stable, Origin: entry.Behavior, Count: 2, First: "2026-11-10", Last: "2026-11-20",
			ActiveDays: []string{"2026-11-10", "2026-11-20"},
			Scopes:     []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
			Evidence:   []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/a1", Day: "2026-11-10", Who: entry.WhoSelf, Role: "user", Quote: "Run a narrow pilot first"}},
		}
		c.St.S.Entries["cls-a2"] = &entry.Entry{
			ID: "cls-a2", Facet: entry.Judgement, Grain: entry.Class, Type: "release",
			Text: "Verify staging telemetry before wide deployment", Situation: "Release verification", Choice: "Check staging metrics",
			Status: entry.Stable, Origin: entry.Behavior, Count: 2, First: "2026-11-10", Last: "2026-11-20",
			ActiveDays: []string{"2026-11-10", "2026-11-20"},
			Scopes:     []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectBeta"}},
			Evidence:   []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/a2", Day: "2026-11-20", Who: entry.WhoSelf, Role: "user", Quote: "Check staging metrics first"}},
		}
		c.St.S.Entries["cls-a3"] = &entry.Entry{
			ID: "cls-a3", Facet: entry.Judgement, Grain: entry.Class, Type: "config",
			Text: "Stage configuration changes on one node first", Situation: "Config updates", Choice: "Canary one node",
			Status: entry.Stable, Origin: entry.Behavior, Count: 2, First: "2026-11-20", Last: "2026-12-01",
			ActiveDays: []string{"2026-11-20", "2026-12-01"},
			Scopes:     []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
			Evidence:   []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/a3", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", Quote: "Canary one node first"}},
		}
		c.St.S.Entries["abs-existing"] = &entry.Entry{
			ID: "abs-existing", Facet: entry.Judgement, Grain: entry.Abstract,
			Text: "Prefer reversible validation steps before broad rollout", Default: "Apply changes everywhere immediately",
			Situations: []string{"release_planning"}, Status: entry.Stable, Origin: entry.Behavior,
			Members: []string{"cls-a1"}, First: "2026-11-10", Last: "2026-11-20",
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
		}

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
		snap.WeeklyCounts = run.Counts
		ids := make([]string, 0, len(c.St.S.Entries))
		for id := range c.St.S.Entries {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			e := c.St.S.Entries[id]
			snap.WeeklyEntries = append(snap.WeeklyEntries, weeklyEntrySnap{
				ID: e.ID, Grain: e.Grain, Facet: e.Facet, Text: e.Text, Situation: e.Situation,
				Exception: e.Exception, Status: e.Status, Parent: e.Parent, Members: e.Members,
				MergedInto: e.MergedInto, Scopes: e.Scopes, ScopeDefaulted: e.ScopeDefaulted,
				Impact: e.Impact, Leverage: e.Leverage, Flags: e.Flags,
			})
		}
	}

	// 4. Thresholds / retirement checks.
	{
		var activeDays []string
		startDay := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
		for i := 0; i < 200; i++ {
			activeDays = append(activeDays, startDay.AddDate(0, 0, i).Format("2006-01-02"))
		}
		activeDays = append(activeDays, "2026-12-06")
		st := &store.State{ActiveDays: activeDays, Entries: map[string]*entry.Entry{}}

		cases := map[string]*entry.Entry{
			"guardrail_expired_vt": {
				ID: "th-1", Facet: entry.Interaction, Grain: entry.Action, Type: "guardrail",
				Text: "Do not modify billing scripts during November freeze", Status: entry.Stable,
				Origin: entry.Behavior, Clock: entry.ClockGuardrail, GuardrailExempt: true,
				First: "2026-11-01", Last: "2026-11-05", Count: 2,
				Vt:       &entry.ValidTime{F: "2026-11-01", T: "2026-12-01", P: entry.VTPrecDay, B: entry.VTBasisStated},
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/th-1", Day: "2026-11-01", Who: entry.WhoSelf, Role: "user", Quote: "Freeze billing scripts until Dec 1"}},
			},
			"guardrail_no_end_quiet": {
				ID: "th-2", Facet: entry.Interaction, Grain: entry.Action, Type: "guardrail",
				Text: "Never fabricate citations or measurements", Status: entry.Stable,
				Origin: entry.Behavior, Clock: entry.ClockGuardrail, GuardrailExempt: true,
				First: "2026-05-05", Last: "2026-05-05", Count: 1,
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/th-2", Day: "2026-05-05", Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "Never fabricate citations"}},
			},
			"ephemeral_quiet_no_end": {
				ID: "th-3", Facet: entry.Workflow, Grain: entry.Action, Type: "task_note",
				Text: "Check staging queue twice daily", Status: entry.Stable,
				Origin: entry.Behavior, Clock: entry.ClockEphemeral, MemoryClass: entry.ClassEphemeral,
				First: "2026-10-01", Last: "2026-10-01", Count: 3,
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/th-3", Day: "2026-10-01", Who: entry.WhoSelf, Role: "user", Quote: "Check staging queue twice daily"}},
			},
			"seed_recent_quiet_no_end": {
				ID: "th-4", Facet: entry.Persona, Grain: entry.Action, Type: "focus",
				Text: "Currently ramping on distributed tracing", Status: entry.Stable,
				Origin: entry.Seed, TrustLevel: entry.SeedTrustUserConfirmed,
				Seed:  &entry.SeedInfo{Source: "archive", ID: "S-40", Confirmed: "2026-05-10", Expiring: "recent"},
				First: "2026-05-10", Last: "2026-05-10", Count: 1,
			},
			"lasting_rule_quiet": {
				ID: "th-5", Facet: entry.Interaction, Grain: entry.Class, Type: "rule",
				Text: "Show rollback plan before touching shared configs", Status: entry.Stable,
				Origin: entry.Behavior, Kind: entry.KindRule, Flags: []string{"durable"},
				Leverage: &entry.Leverage{Reach: entry.ReachProject, Horizon: entry.HorizonLasting},
				First:    "2026-05-05", Last: "2026-05-10", Count: 3, ActiveDays: []string{"2026-05-05", "2026-05-10"},
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/th-5", Day: "2026-05-10", Who: entry.WhoSelf, Role: "user", Quote: "Show rollback plan"}},
			},
			"future_start_vt": {
				ID: "th-6", Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
				Text: "Use v2 release checklist starting December 20", Status: entry.Candidate,
				Origin: entry.SelfReport, First: "2026-12-01", Last: "2026-12-01", Count: 1,
				Vt: &entry.ValidTime{F: "2026-12-20", P: entry.VTPrecDay, B: entry.VTBasisStated},
			},
			"workflow_expired_vt": {
				ID: "th-7", Facet: entry.Workflow, Grain: entry.Action, Type: "process",
				Text: "Freeze schema migrations until end of November", Status: entry.Stable,
				Origin: entry.SelfReport, First: "2026-11-01", Last: "2026-11-01", Count: 1,
				Vt: &entry.ValidTime{F: "2026-11-01", T: "2026-12-01", P: entry.VTPrecDay, B: entry.VTBasisStated},
			},
		}
		for _, e := range cases {
			st.Entries[e.ID] = e
		}
		names := make([]string, 0, len(cases))
		for k := range cases {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			e := cases[k]
			dec, ask := Settle(st, e, tally(st, e), "2026-12-06")
			snap.ThresholdChecks[k] = thresholdResultSnap{Status: dec.Status, Why: dec.Why, Ask: ask}
		}
	}

	got, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	compareBaselineGolden(t, "curate", filepath.Join("testdata", "applicability_merge_curate_baseline.json"), got)
}
