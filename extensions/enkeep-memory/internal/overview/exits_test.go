package overview

import (
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// TestExitsWithStateAuthorityCoverageAndGuardrailExempt verifies module overview/exits.go alignment:
//   - Uses entry.IsUntrustedAgentOnly: blocks Persona/ProfileCore backed solely by coding/dispatched S3 evidence,
//     while allowing SessionDirectHuman S3 direct self-statements.
//   - Pure interaction guardrails with GuardrailExempt route to memsrc.BucketGuardrail (ov:guardrail:*) and stay
//     exempt from non-user sensitive eviction, while genuine sensitive patterns stay ov:cat:*.
//   - CoveredIDs expands to include p.CoveredIDs + p.EvidenceIDs + live class members for L1 semantic coverage.
func TestExitsWithStateAuthorityCoverageAndGuardrailExempt(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{
		"p-untrusted": {
			ID: "p-untrusted", Facet: entry.Persona, Origin: entry.Behavior, Status: entry.Stable,
			Text: "用户担任占位岗位甲的总负责人", Last: "2026-11-28", Tagged: true,
			Evidence: []entry.Evidence{{Source: entry.SrcAgent, SessionClass: entry.SessionDispatchedTask, Authority: entry.AuthAIInferred, Day: "2026-11-28", Who: entry.WhoSelf}},
		},
		"p-direct-human": {
			ID: "p-direct-human", Facet: entry.Persona, Origin: entry.Behavior, Status: entry.Stable,
			Text: "用户在修剪果树时偏好先剪掉枯枝再整理树形", Last: "2026-11-28", Tagged: true,
			Evidence: []entry.Evidence{{Source: entry.SrcAgent, SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement, Day: "2026-11-28", Who: entry.WhoSelf}},
		},
		"g-exempt": {
			ID: "g-exempt", Facet: entry.Persona, Origin: entry.SelfReport, Status: entry.Stable,
			Text: "不要把弯曲的黄瓜误读为缺水", GuardrailExempt: true, Last: "2026-11-28", Tagged: true,
		},
		"c-class": {
			ID: "c-class", Facet: entry.Interaction, Grain: entry.Class, Origin: entry.Behavior, Status: entry.Stable,
			Text: "收货前逐箱核对果苗数量并附照片", Members: []string{"c-act-1", "c-act-2"}, Last: "2026-11-28", Tagged: true,
		},
		"c-act-1": {
			ID: "c-act-1", Facet: entry.Interaction, Grain: entry.Action, Origin: entry.Behavior, Status: entry.Stable,
			Text: "还书前逐页核对并附照片", Last: "2026-11-27", Tagged: true,
		},
		"c-act-2": {
			ID: "c-act-2", Facet: entry.Interaction, Grain: entry.Action, Origin: entry.Behavior, Status: entry.Retired,
			Text: "已退役旧动作", Last: "2026-11-20", Tagged: true,
		},
	}}

	s := newState()
	s.Patterns["ov:bad01"] = &Pattern{
		ID: "ov:bad01", Facet: string(entry.Persona), Kind: KindProfileCore, Lifecycle: Core,
		Text: "用户担任占位岗位甲的总负责人", EvidenceIDs: []string{"p-untrusted"},
		ScenesCount: 2, SourcesCount: 3, LastEvidence: "2026-11-28",
	}
	s.Patterns["ov:good01"] = &Pattern{
		ID: "ov:good01", Facet: string(entry.Persona), Kind: KindProfileCore, Lifecycle: Core,
		Text: "用户在修剪果树时偏好先剪掉枯枝再整理树形", EvidenceIDs: []string{"p-direct-human"},
		ScenesCount: 2, SourcesCount: 3, LastEvidence: "2026-11-28",
	}
	s.Patterns["ov:guard01"] = &Pattern{
		ID: "ov:guard01", Facet: string(entry.Persona), Kind: KindProfileCore, Lifecycle: Core,
		RuleType: entry.LedgerKindGuardrail, Text: "不要把弯曲的黄瓜误读为缺水",
		Categories: []string{entry.CatEmotion}, EvidenceIDs: []string{"g-exempt"},
		ScenesCount: 2, SourcesCount: 2, LastEvidence: "2026-11-28",
	}
	s.Patterns["ov:sens01"] = &Pattern{
		ID: "ov:sens01", Facet: string(entry.Persona), Kind: KindPrinciple, Lifecycle: Core,
		Text: "占位健康事项需要固定作息窗口", Categories: []string{entry.CatHealth},
		ScenesCount: 2, SourcesCount: 3, LastEvidence: "2026-11-28",
	}
	s.Patterns["ov:cont01"] = &Pattern{
		ID: "ov:cont01", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
		Hard: true, Polarity: PolarityCheck, ViolationCount: 4,
		Text: "收货前逐箱核对果苗数量并附照片", CoveredIDs: []string{"c-user-0"}, EvidenceIDs: []string{"c-class"},
		ScenesCount: 3, SourcesCount: 5, LastEvidence: "2026-11-28",
	}

	ex := ExitsWithState(st, s)
	byID := map[string]memsrc.Extra{}
	for _, x := range ex {
		byID[x.Entry.ID] = x
	}

	if _, ok := byID["ov:profile:bad01"]; ok {
		t.Error("untrusted dispatched-agent-only persona pattern must be excluded by ExitsWithState")
	}
	if gp, ok := byID["ov:profile:good01"]; !ok || gp.L1Kind != memsrc.BucketProfile {
		t.Errorf("SessionDirectHuman persona pattern must pass ExitsWithState: %+v", gp)
	}
	if gr, ok := byID["ov:guardrail:guard01"]; !ok || !gr.GuardrailExempt || gr.L1Kind != memsrc.BucketGuardrail || len(gr.Entry.Categories) != 0 {
		t.Errorf("pure guardrail pattern must route to BucketGuardrail with GuardrailExempt=true and no sensitive categories: %+v", gr)
	}
	if sp, ok := byID["ov:cat:health:sens01"]; !ok || sp.Kind != "" || sp.L1Kind != "" || !slices.Contains(sp.Entry.Categories, entry.CatHealth) {
		t.Errorf("genuine sensitive pattern must remain ov:cat:health:* non-standing: %+v", sp)
	}
	cont, ok := byID["ov:pattern:cont01"]
	if !ok {
		t.Fatalf("missing contract ov:pattern:cont01 in %v", ex)
	}
	if cont.ViolationCount != 4 {
		t.Errorf("ViolationCount = %d, want 4", cont.ViolationCount)
	}
	for _, wantCov := range []string{"c-user-0", "c-class", "c-act-1"} {
		if !slices.Contains(cont.CoveredIDs, wantCov) {
			t.Errorf("CoveredIDs = %v, missing %q", cont.CoveredIDs, wantCov)
		}
	}
	if slices.Contains(cont.CoveredIDs, "c-act-2") {
		t.Errorf("retired member c-act-2 should not be included in CoveredIDs: %v", cont.CoveredIDs)
	}
}

func TestOverviewSubjectsUseBaseSubjectsAndUnanimousProjectScope(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{
		"e-ov-1": {
			ID:     "e-ov-1",
			Facet:  entry.Workflow,
			Status: entry.Stable,
			Origin: entry.Behavior,
			Text:   "Check garden-bed watering schedule before planting rose-bed seedlings.",
			Flags:  []string{entry.FlagScenarioPrefix + entry.ScenarioVerifyGate},
			Scopes: []entry.Scope{
				{Kind: entry.ScopeProject, Name: "rose-garden"},
				{Kind: entry.ScopeObject, Name: "obj-01"},
				{Kind: entry.ScopeObject, Name: "obj-02"},
				{Kind: entry.ScopeObject, Name: "obj-03"},
				{Kind: entry.ScopeObject, Name: "obj-04"},
				{Kind: entry.ScopeObject, Name: "obj-05"},
				{Kind: entry.ScopeObject, Name: "obj-06"},
				{Kind: entry.ScopeObject, Name: "obj-07"},
				{Kind: entry.ScopeObject, Name: "obj-08"},
				{Kind: entry.ScopeObject, Name: "obj-09"},
				{Kind: entry.ScopeObject, Name: "obj-10"},
				{Kind: entry.ScopeObject, Name: "obj-11"},
				{Kind: entry.ScopeObject, Name: "obj-12"},
				{Kind: entry.ScopeObject, Name: "obj-13"},
			},
		},
		"e-ov-2": {
			ID:     "e-ov-2",
			Facet:  entry.Workflow,
			Status: entry.Stable,
			Origin: entry.Behavior,
			Text:   "Inspect bread-oven thermometer on rye-bakery batches.",
			Scopes: []entry.Scope{
				{Kind: entry.ScopeProject, Name: "rye-bakery"},
				{Kind: entry.ScopeObject, Name: "obj-14"},
			},
		},
		"e-ov-1b": {
			ID:     "e-ov-1b",
			Facet:  entry.Workflow,
			Status: entry.Stable,
			Origin: entry.Behavior,
			Text:   "Log compost moisture for rose-garden beds.",
			Scopes: []entry.Scope{
				{Kind: entry.ScopeProject, Name: "rose-garden"},
				{Kind: entry.ScopeObject, Name: "obj-15"},
				{Kind: entry.ScopeObject, Name: "obj-16"},
			},
		},
		"e-ov-unscoped": {
			ID:     "e-ov-unscoped",
			Facet:  entry.Workflow,
			Status: entry.Stable,
			Origin: entry.Behavior,
			Text:   "Always wipe shears clean after pruning.",
			Scopes: []entry.Scope{
				{Kind: entry.ScopeObject, Name: "shears"},
			},
		},
		"e-ov-multi": {
			ID:     "e-ov-multi",
			Facet:  entry.Workflow,
			Status: entry.Stable,
			Origin: entry.Behavior,
			Text:   "Share herb clippings between garden and bakery.",
			Scopes: []entry.Scope{
				{Kind: entry.ScopeProject, Name: "rose-garden"},
				{Kind: entry.ScopeProject, Name: "rye-bakery"},
			},
		},
	}}

	t.Run("cross_project_strips_project_scopes_and_keeps_base_only", func(t *testing.T) {
		got := subjects(st, []string{"e-ov-1", "e-ov-2"})
		if len(got) > memsrc.MaxSubjects {
			t.Fatalf("overview subjects len = %d, want <= %d", len(got), memsrc.MaxSubjects)
		}
		for _, forbidden := range []string{"garden-bed", "bread-oven", "verify", "验收", "scope:project:rose-garden", "scope:project:rye-bakery"} {
			if slices.Contains(got, forbidden) {
				t.Errorf("cross-project overview subjects %v unexpectedly included %q", got, forbidden)
			}
		}
		if !slices.Contains(got, "rose-garden") || !slices.Contains(got, "rye-bakery") {
			t.Errorf("cross-project overview subjects %v lost bare project names", got)
		}
	})

	t.Run("unanimous_single_project_inherits_and_reserves_slot", func(t *testing.T) {
		got := subjects(st, []string{"e-ov-1", "e-ov-1b"})
		if len(got) > memsrc.MaxSubjects {
			t.Fatalf("overview subjects len = %d, want <= %d", len(got), memsrc.MaxSubjects)
		}
		if !slices.Contains(got, "scope:project:rose-garden") {
			t.Errorf("unanimous single-project subjects %v lost reserved scope:project:rose-garden", got)
		}
		for _, forbidden := range []string{"garden-bed", "verify", "验收"} {
			if slices.Contains(got, forbidden) {
				t.Errorf("unanimous subjects %v unexpectedly absorbed recall enrichment %q", got, forbidden)
			}
		}
	})

	t.Run("mixed_scoped_and_unscoped_strips_project_scope", func(t *testing.T) {
		got := subjects(st, []string{"e-ov-1", "e-ov-unscoped"})
		if slices.Contains(got, "scope:project:rose-garden") {
			t.Errorf("mixed scoped+unscoped subjects %v must not lock pattern to rose-garden", got)
		}
		if !slices.Contains(got, "shears") {
			t.Errorf("mixed scoped+unscoped subjects %v lost unscoped member subject", got)
		}
	})

	t.Run("member_with_multiple_project_scopes_fails_closed", func(t *testing.T) {
		got := subjects(st, []string{"e-ov-multi"})
		for _, s := range got {
			if len(s) >= len(memsrc.ProjectScopePrefix) && s[:len(memsrc.ProjectScopePrefix)] == memsrc.ProjectScopePrefix {
				t.Errorf("multi-project member subjects %v must not emit project scope %q", got, s)
			}
		}
	})

	t.Run("nil_state_and_missing_members_are_safe", func(t *testing.T) {
		if got := subjects(nil, []string{"e-ov-1"}); got != nil {
			t.Errorf("subjects(nil, ...) = %v, want nil", got)
		}
		if got := subjects(st, []string{"missing-id"}); got != nil {
			t.Errorf("subjects(st, [missing-id]) = %v, want nil", got)
		}
		got := subjects(st, []string{"missing-id", "e-ov-1b"})
		if !slices.Contains(got, "scope:project:rose-garden") {
			t.Errorf("subjects with missing member + single scoped member = %v, want scope:project:rose-garden", got)
		}
	})

	t.Run("case_insensitive_unanimity_and_reserved_slot_under_saturation", func(t *testing.T) {
		sat := &store.State{Entries: map[string]*entry.Entry{
			"e-lib-1": {
				ID:     "e-lib-1",
				Facet:  entry.Workflow,
				Status: entry.Stable,
				Origin: entry.Behavior,
				Text:   "Check library return bins every afternoon.",
				Scopes: []entry.Scope{
					{Kind: entry.ScopeObject, Name: "shelf-01"},
					{Kind: entry.ScopeObject, Name: "shelf-02"},
					{Kind: entry.ScopeObject, Name: "shelf-03"},
					{Kind: entry.ScopeObject, Name: "shelf-04"},
					{Kind: entry.ScopeObject, Name: "shelf-05"},
					{Kind: entry.ScopeObject, Name: "shelf-06"},
					{Kind: entry.ScopeObject, Name: "shelf-07"},
					{Kind: entry.ScopeObject, Name: "shelf-08"},
					{Kind: entry.ScopeObject, Name: "shelf-09"},
					{Kind: entry.ScopeObject, Name: "shelf-10"},
					{Kind: entry.ScopeObject, Name: "shelf-11"},
					{Kind: entry.ScopeObject, Name: "shelf-12"},
					{Kind: entry.ScopeObject, Name: "shelf-13"},
					{Kind: entry.ScopeObject, Name: "shelf-14"},
					{Kind: entry.ScopeObject, Name: "shelf-15"},
					{Kind: entry.ScopeProject, Name: "Oak-Library"},
				},
			},
			"e-lib-2": {
				ID:     "e-lib-2",
				Facet:  entry.Workflow,
				Status: entry.Stable,
				Origin: entry.Behavior,
				Text:   "Stamp returned oak-library books before shelving.",
				Scopes: []entry.Scope{
					{Kind: entry.ScopeProject, Name: "oak-library"},
				},
			},
		}}
		got := subjects(sat, []string{"e-lib-1", "e-lib-2"})
		if len(got) > memsrc.MaxSubjects {
			t.Fatalf("saturated subjects len = %d, want <= %d", len(got), memsrc.MaxSubjects)
		}
		if !slices.Contains(got, "scope:project:oak-library") {
			t.Errorf("saturated unanimous subjects %v lost reserved scope:project:oak-library", got)
		}
	})
}

func TestOverviewProjectScopeKeyCaseAndBoundaries(t *testing.T) {
	cases := []struct {
		in     string
		wantK  string
		wantOK bool
	}{
		{in: "scope:project:rose-garden", wantK: "scope:project:rose-garden", wantOK: true},
		{in: "SCOPE:PROJECT:Rose-Garden", wantK: "scope:project:rose-garden", wantOK: true},
		{in: "  Scope:Project:  Oak-Library  ", wantK: "scope:project:oak-library", wantOK: true},
		{in: "scope:project:", wantK: "", wantOK: true},
		{in: "SCOPE:PROJECT:   ", wantK: "", wantOK: true},
		{in: "rose-garden", wantK: "", wantOK: false},
		{in: "project:rose-garden", wantK: "", wantOK: false},
		{in: "", wantK: "", wantOK: false},
	}
	for _, tc := range cases {
		gotK, gotOK := overviewProjectScopeKey(tc.in)
		if gotK != tc.wantK || gotOK != tc.wantOK {
			t.Errorf("overviewProjectScopeKey(%q) = (%q, %v), want (%q, %v)",
				tc.in, gotK, gotOK, tc.wantK, tc.wantOK)
		}
	}
}
