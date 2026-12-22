package overview

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	settlepkg "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func synthOverviewUnifiedFixture() (*State, *store.State) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	st.Entries["ov-e-global"] = &entry.Entry{
		ID:     "ov-e-global",
		Facet:  entry.Workflow,
		Status: entry.Stable,
		Origin: entry.SelfReport,
		Choice: "修剪果枝前先用酒精擦拭剪刀",
		Count:  1,
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAbout,
			Ref:    "about/orchard-notes",
			Day:    "2026-11-05",
			N:      1,
		}},
	}
	st.Entries["ov-e-unstated"] = &entry.Entry{
		ID:        "ov-e-unstated",
		Facet:     entry.Workflow,
		Status:    entry.Stable,
		Origin:    entry.Behavior,
		Choice:    "修剪果枝前先用酒精擦拭剪刀",
		Situation: "修剪柑橘幼树时",
		Count:     1,
		Scopes:    []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/orchard-east",
			Day:          "2026-11-08",
			N:            1,
			Space:        "orchard",
			Workspace:    "citrus-row",
			SessionClass: entry.SessionCodingAgent,
		}},
	}
	st.Entries["ov-e-lib"] = &entry.Entry{
		ID:        "ov-e-lib",
		Facet:     entry.Judgement,
		Status:    entry.Stable,
		Origin:    entry.Behavior,
		Choice:    "新到图书先核对馆藏目录再贴标签",
		Exception: "赠阅期刊直接入阅览架",
		Count:     1,
		Scopes:    []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/lib-cat",
			Day:          "2026-11-10",
			N:            1,
			Space:        "library",
			Workspace:    "catalog-room",
			SessionClass: entry.SessionCodingAgent,
		}},
	}

	ov := &State{
		Patterns: map[string]*Pattern{
			"ov:p001": {
				ID:           "ov:p001",
				Facet:        string(entry.Workflow),
				Kind:         KindPrinciple,
				Lifecycle:    Core,
				Text:         "修剪果枝前先用酒精擦拭剪刀",
				EvidenceIDs:  []string{"ov-e-global"},
				ScenesCount:  2,
				SourcesCount: 2,
				LastEvidence: "2026-11-05",
			},
			"ov:p002": {
				ID:           "ov:p002",
				Facet:        string(entry.Workflow),
				Kind:         KindPrinciple,
				Lifecycle:    Core,
				Text:         "修剪果枝前先用酒精擦拭剪刀",
				Exception:    "干枯死枝除外",
				EvidenceIDs:  []string{"ov-e-unstated"},
				ScenesCount:  2,
				SourcesCount: 2,
				LastEvidence: "2026-11-08",
			},
			"ov:p003": {
				ID:           "ov:p003",
				Facet:        string(entry.Judgement),
				Kind:         KindPrinciple,
				Lifecycle:    Core,
				Text:         "新到图书先核对馆藏目录再贴标签",
				Exception:    "赠阅期刊直接入阅览架",
				Poles:        []Pole{{When: "孤本", Choice: "手写索引卡"}, {When: "复本", Choice: "自动套打条码"}},
				EvidenceIDs:  []string{"ov-e-lib"},
				ScenesCount:  2,
				SourcesCount: 2,
				LastEvidence: "2026-11-10",
			},
		},
	}
	return ov, st
}

func TestOverviewUnifiedLineOffByteIdentical(t *testing.T) {
	t.Setenv(ApplicabilityMergeEnv, "")
	SetExitApplicabilityMerge(ApplicabilityMergeOff)
	t.Cleanup(func() { SetExitApplicabilityMerge(ApplicabilityMergeOff) })

	ov, st := synthOverviewUnifiedFixture()
	if got := ExitStateFor(st, false); got != nil {
		t.Fatalf("ExitStateFor must return nil when both applicability_merge and unifiedLine are off")
	}

	legacy := Exits(ov)
	off := ExitsWithOptions(st, ov, ExitOptions{UnifiedLine: false})
	lb, _ := json.Marshal(legacy)
	ob, _ := json.Marshal(off)
	if string(lb) != string(ob) {
		t.Fatalf("off-mode ExitsWithOptions differs from legacy:\nlegacy=%s\noff=%s", lb, ob)
	}

	legacyRO := ExitsRecallOnly(nil, ov)
	offRO := ExitsWithOptions(st, ov, ExitOptions{UnifiedLine: false, RecallOnly: true})
	lrb, _ := json.Marshal(legacyRO)
	orb, _ := json.Marshal(offRO)
	if string(lrb) != string(orb) {
		t.Fatalf("off-mode RecallOnly differs from legacy:\nlegacy=%s\noff=%s", lrb, orb)
	}
}

func TestOverviewCarrierEmitsRawFieldsWhenUnifiedOn(t *testing.T) {
	t.Setenv(ApplicabilityMergeEnv, "")
	SetExitApplicabilityMerge(ApplicabilityMergeOff)
	t.Cleanup(func() { SetExitApplicabilityMerge(ApplicabilityMergeOff) })

	ov, st := synthOverviewUnifiedFixture()
	if got := ExitStateFor(st, true); got != st {
		t.Fatalf("ExitStateFor must return st when unifiedLine is true")
	}

	extras := ExitsWithOptions(st, ov, ExitOptions{UnifiedLine: true})
	if len(extras) != 3 {
		t.Fatalf("carrier export must preserve all 3 patterns unmerged for downstream formatting, got %d", len(extras))
	}
	var libFound bool
	for _, x := range extras {
		if strings.Contains(x.Body, "〔出自") || strings.Contains(x.Body, "适用：") || strings.Contains(x.Body, "例外：") {
			t.Fatalf("upstream overview carrier must keep raw Body without pre-formatted clauses or tails: %q", x.Body)
		}
		if x.Suffix != "" {
			t.Fatalf("upstream overview carrier must leave Suffix empty when raw fields are carried: %q", x.Suffix)
		}
		if x.Body == "新到图书先核对馆藏目录再贴标签" {
			libFound = true
			if x.Prefix != "跨事模式（默认判断）：" {
				t.Fatalf("expected raw overview Prefix from overview facet table, got %q", x.Prefix)
			}
			if x.Exception != "赠阅期刊直接入阅览架" {
				t.Fatalf("expected raw Exception preserved on carrier, got %q", x.Exception)
			}
			if len(x.Poles) != 2 || x.Poles[0].Context != "孤本" || x.Poles[1].Context != "复本" {
				t.Fatalf("expected raw Poles preserved on carrier, got %+v", x.Poles)
			}
		}
	}
	if !libFound {
		t.Fatalf("expected library pattern in raw carrier extras: %+v", extras)
	}
}

func TestOverviewFormatPatternLinesMergeAndAudit(t *testing.T) {
	t.Setenv(ApplicabilityMergeEnv, "")
	SetExitApplicabilityMerge(ApplicabilityMergeOff)
	t.Cleanup(func() { SetExitApplicabilityMerge(ApplicabilityMergeOff) })

	ov, st := synthOverviewUnifiedFixture()
	var audit exitline.AuditStats
	lines := FormatPatternLines(st, ov, ExitOptions{
		UnifiedLine: true,
		LineOptions: exitline.Options{Now: "2026-12-01"},
		Audit:       &audit,
	})
	if len(lines) != 2 {
		t.Fatalf("expected same-body same-lane orchard patterns merged into 2 total lines, got %d: %+v", len(lines), lines)
	}
	if audit.MergedGroups != 1 || audit.Emitted != 2 {
		t.Fatalf("unexpected overview unified audit stats: %+v", audit)
	}

	var orchardText, libText string
	for _, fp := range lines {
		if strings.Contains(fp.Line.Text, "修剪果枝前先用酒精擦拭剪刀") {
			orchardText = fp.Line.Text
		}
		if strings.Contains(fp.Line.Text, "新到图书先核对馆藏目录再贴标签") {
			libText = fp.Line.Text
		}
	}
	if strings.Contains(orchardText, "〔出自") {
		t.Fatalf("merged pattern with unlimited member must not carry citation tail: %q", orchardText)
	}
	if !strings.Contains(orchardText, "干枯死枝除外") || !strings.Contains(orchardText, "修剪柑橘幼树时") {
		t.Fatalf("merged pattern must preserve differing condition and exception: %q", orchardText)
	}
	for _, want := range []string{"孤本时→手写索引卡；复本时→自动套打条码", "赠阅期刊直接入阅览架", "〔出自"} {
		if !strings.Contains(libText, want) {
			t.Fatalf("unified overview line missing %q: %q", want, libText)
		}
	}
	if !strings.HasSuffix(libText, "〕") {
		t.Fatalf("citation tail must appear last: %q", libText)
	}

	// Over-budget omits full pattern and increments OverBudgetDropped.
	var tightAudit exitline.AuditStats
	tight := FormatPatternLines(st, ov, ExitOptions{
		UnifiedLine: true,
		LineOptions: exitline.Options{Now: "2026-12-01", MaxBytes: 30},
		Audit:       &tightAudit,
	})
	if len(tight) != 0 || tightAudit.OverBudgetDropped == 0 {
		t.Fatalf("expected over-budget overview lines omitted, got len=%d audit=%+v", len(tight), tightAudit)
	}
}

func TestOverviewFormatPatternLinesStrongestIdentityAndLaneIsolation(t *testing.T) {
	t.Setenv(ApplicabilityMergeEnv, "")
	SetExitApplicabilityMerge(ApplicabilityMergeOff)
	t.Cleanup(func() { SetExitApplicabilityMerge(ApplicabilityMergeOff) })

	st := &store.State{Entries: map[string]*entry.Entry{}}
	st.Entries["ev-normal"] = &entry.Entry{
		ID:     "ev-normal",
		Facet:  entry.Interaction,
		Status: entry.Stable,
		Origin: entry.Behavior,
		Choice: "烤炉熄火前必须复查燃气总阀",
		Count:  1,
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant,
			Ref:    "chats/bakery-1",
			Day:    "2026-11-10",
			N:      1,
			Space:  "bakery",
		}},
	}
	st.Entries["ev-hard"] = &entry.Entry{
		ID:     "ev-hard",
		Facet:  entry.Interaction,
		Status: entry.Stable,
		Origin: entry.SelfReport,
		Choice: "烤炉熄火前必须复查燃气总阀",
		Count:  2,
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAbout,
			Ref:    "about/bakery-safety",
			Day:    "2026-11-11",
			N:      1,
		}},
	}
	st.Entries["ev-guard"] = &entry.Entry{
		ID:              "ev-guard",
		Facet:           entry.Persona,
		Type:            entry.LedgerKindGuardrail,
		Status:          entry.Stable,
		Origin:          entry.SelfReport,
		Choice:          "不要把休眠期花盆误判为废弃器具",
		GuardrailExempt: true,
		Count:           2,
		Scopes:          []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAbout,
			Ref:    "about/greenhouse-guard",
			Day:    "2026-11-12",
			N:      1,
		}},
	}

	ov := &State{
		Patterns: map[string]*Pattern{
			// Same contract lane: normal listed earlier (higher ScenesCount*SourcesCount) + Hard listed later -> Hard must win primary.
			"ov:a-normal": {
				ID:           "ov:a-normal",
				Facet:        string(entry.Interaction),
				Kind:         KindContract,
				Lifecycle:    Core,
				Text:         "烤炉熄火前必须复查燃气总阀",
				Hard:         false,
				EvidenceIDs:  []string{"ev-normal"},
				ScenesCount:  4,
				SourcesCount: 4,
				LastEvidence: "2026-11-10",
			},
			"ov:b-hard": {
				ID:           "ov:b-hard",
				Facet:        string(entry.Interaction),
				Kind:         KindContract,
				Lifecycle:    Core,
				Text:         "烤炉熄火前必须复查燃气总阀",
				Hard:         true,
				EvidenceIDs:  []string{"ev-hard"},
				ScenesCount:  2,
				SourcesCount: 2,
				LastEvidence: "2026-11-11",
			},
			// Different lanes with identical body: sensitive (OriginSpace) vs guardrail -> must NOT merge.
			"ov:c-sens": {
				ID:           "ov:c-sens",
				Facet:        string(entry.Persona),
				Kind:         KindProfileCore,
				Lifecycle:    Core,
				Text:         "不要把休眠期花盆误判为废弃器具",
				OriginSpace:  "greenhouse-private",
				EvidenceIDs:  []string{"ev-normal"},
				ScenesCount:  4,
				SourcesCount: 4,
				LastEvidence: "2026-11-12",
			},
			"ov:d-guard": {
				ID:           "ov:d-guard",
				Facet:        string(entry.Persona),
				Kind:         KindProfileCore,
				RuleType:     entry.LedgerKindGuardrail,
				Lifecycle:    Core,
				Text:         "不要把休眠期花盆误判为废弃器具",
				OriginSpace:  "greenhouse-private",
				EvidenceIDs:  []string{"ev-guard"},
				ScenesCount:  2,
				SourcesCount: 2,
				LastEvidence: "2026-11-12",
			},
		},
	}

	lines := FormatPatternLines(st, ov, ExitOptions{
		UnifiedLine: true,
		LineOptions: exitline.Options{Now: "2026-12-01"},
	})
	if len(lines) != 3 {
		t.Fatalf("expected 1 merged contract + 2 separate sensitive/guardrail lines = 3, got %d: %+v", len(lines), lines)
	}
	var foundHardContract, foundSens, foundGuard bool
	for _, fp := range lines {
		switch fp.Primary.ID {
		case "ov:b-hard":
			foundHardContract = true
			if !fp.Primary.Hard || fp.Line.Identity.Tier != exitline.IdentityHard {
				t.Fatalf("expected Hard contract primary to retain Hard identity, got %+v", fp)
			}
			if len(fp.Line.MergedIDs) != 2 {
				t.Fatalf("expected normal contract merged into Hard primary, got merged=%v", fp.Line.MergedIDs)
			}
		case "ov:c-sens":
			foundSens = true
			if fp.Class != ExitClassSensitive {
				t.Fatalf("expected sensitive class, got %q", fp.Class)
			}
		case "ov:d-guard":
			foundGuard = true
			if fp.Class != ExitClassGuardrail {
				t.Fatalf("expected guardrail class, got %q", fp.Class)
			}
		}
	}
	if !foundHardContract || !foundSens || !foundGuard {
		t.Fatalf("expected hard contract (%v), sensitive (%v), and guardrail (%v) to remain intact", foundHardContract, foundSens, foundGuard)
	}
}

func TestExitStateForGuardrailInRestrictedSpaceUnderMergeOn(t *testing.T) {
	t.Setenv(ApplicabilityMergeEnv, "")
	SetExitApplicabilityMerge(ApplicabilityMergeOn)
	t.Cleanup(func() { SetExitApplicabilityMerge(ApplicabilityMergeOff) })

	st := &store.State{Entries: map[string]*entry.Entry{}}
	st.Entries["guard-restricted"] = &entry.Entry{
		ID:              "guard-restricted",
		Facet:           entry.Persona,
		Type:            entry.LedgerKindGuardrail,
		Status:          entry.Stable,
		Origin:          entry.SelfReport,
		Choice:          "不要把温室休眠期剪枝误当成枯死清理",
		GuardrailExempt: true,
		Count:           2,
		Evidence: []entry.Evidence{{
			Source: entry.SrcAbout,
			Ref:    "about/greenhouse-guard",
			Day:    "2026-11-12",
			Space:  "greenhouse-private",
			N:      1,
		}},
	}
	ov := &State{
		Patterns: map[string]*Pattern{
			"ov:guard1": {
				ID:           "ov:guard1",
				Facet:        string(entry.Persona),
				Kind:         KindProfileCore,
				RuleType:     "guardrail",
				Lifecycle:    Core,
				Text:         "不要把温室休眠期剪枝误当成枯死清理",
				OriginSpace:  "greenhouse-private",
				EvidenceIDs:  []string{"guard-restricted"},
				ScenesCount:  2,
				SourcesCount: 2,
				LastEvidence: "2026-11-12",
			},
		},
	}

	// With applicability_merge=on, ExitStateFor returns st so backing GuardrailExempt entry lets the guardrail export.
	if got := ExitStateFor(st, false); got != st {
		t.Fatalf("ExitStateFor must return st under applicability_merge=on")
	}
	extras := ExitsWithState(ExitStateFor(st, false), ov)
	if len(extras) != 1 || !strings.HasPrefix(extras[0].Entry.ID, "ov:guardrail:") || !extras[0].GuardrailExempt {
		t.Fatalf("expected guardrail-exempt pattern in restricted space to export as ov:guardrail under merge=on, got %+v", extras)
	}
}

func TestOverviewPatternToExitItemFlags(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{
		"ev-g": {
			ID: "ev-g", Facet: entry.Persona, Type: entry.LedgerKindGuardrail,
			Status: entry.Stable, Origin: entry.SelfReport, GuardrailExempt: true,
			Choice: "Do not infer outage severity from test alerts",
		},
	}}
	cases := []struct {
		name      string
		pat       *Pattern
		wantSynth bool
		wantProt  bool
		wantConf  bool
	}{
		{
			name: "hard_pattern",
			pat: &Pattern{
				ID: "ov:hard", Facet: string(entry.Workflow), Kind: KindContract,
				Lifecycle: Core, Hard: true, Text: "Verify migration script before cutover",
			},
			wantSynth: true, wantProt: true, wantConf: false,
		},
		{
			name: "guardrail_exempt_pattern",
			pat: &Pattern{
				ID: "ov:guard", Facet: string(entry.Persona), Kind: KindProfileCore,
				RuleType: "guardrail", Lifecycle: Core, Text: "Do not infer outage severity from test alerts",
				EvidenceIDs: []string{"ev-g"},
			},
			wantSynth: true, wantProt: true, wantConf: false,
		},
		{
			name: "normal_principle_pattern",
			pat: &Pattern{
				ID: "ov:norm", Facet: string(entry.Workflow), Kind: KindPrinciple,
				Lifecycle: Core, Text: "Tag release commits with build metadata",
			},
			wantSynth: true, wantProt: false, wantConf: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			it := patternToExitItem(st, tc.pat, patternPrefix(tc.pat, ""), settlepkg.ClaimsContext{})
			if it.IsSynthesizedCarrier != tc.wantSynth || it.ProtectedCore != tc.wantProt || it.IsConfirmedHard != tc.wantConf {
				t.Fatalf("patternToExitItem(%s) = (synth=%v prot=%v conf=%v), want (%v %v %v)",
					tc.name, it.IsSynthesizedCarrier, it.ProtectedCore, it.IsConfirmedHard,
					tc.wantSynth, tc.wantProt, tc.wantConf)
			}
		})
	}
}
