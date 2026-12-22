package main

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ovmigrate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func synthOverviewStateFixture(t *testing.T) (*store.State, *overview.Holder, *overview.State) {
	t.Helper()
	st := &store.State{Entries: map[string]*entry.Entry{}}
	st.Entries["e-guard-gh"] = &entry.Entry{
		ID:              "e-guard-gh",
		Facet:           entry.Persona,
		Type:            entry.LedgerKindGuardrail,
		Status:          entry.Stable,
		Origin:          entry.SelfReport,
		Choice:          "不要把花房冬季休眠枝条误当成枯枝丢弃",
		GuardrailExempt: true,
		Count:           2,
		First:           "2026-11-01",
		Last:            "2026-11-15",
		Evidence: []entry.Evidence{{
			Source: entry.SrcAbout,
			Ref:    "about/greenhouse-guard",
			Day:    "2026-11-15",
			Space:  "greenhouse-restricted",
			N:      1,
		}},
	}
	st.Entries["e-untrusted-lib"] = &entry.Entry{
		ID:     "e-untrusted-lib",
		Facet:  entry.Persona,
		Status: entry.Stable,
		Origin: entry.Behavior,
		Choice: "图书室北侧书架偏向按颜色摆放",
		Count:  2,
		First:  "2026-11-02",
		Last:   "2026-11-16",
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAgent,
			Ref:          "agents/lib-shelf",
			Day:          "2026-11-16",
			SessionClass: entry.SessionCodingAgent,
			N:            1,
		}},
	}
	st.Entries["e-kitchen-core"] = &entry.Entry{
		ID:     "e-kitchen-core",
		Facet:  entry.Workflow,
		Status: entry.Stable,
		Origin: entry.SelfReport,
		Choice: "面团发酵前先核对室温温度计",
		Count:  2,
		First:  "2026-11-03",
		Last:   "2026-11-17",
		Evidence: []entry.Evidence{{
			Source: entry.SrcAbout,
			Ref:    "about/bakery-notes",
			Day:    "2026-11-17",
			N:      1,
		}},
	}

	ovH, err := overview.Open(t.TempDir())
	if err != nil {
		t.Fatalf("overview.Open: %v", err)
	}
	if err := ovH.Update(func(s *overview.State) (bool, error) {
		s.Patterns["ov:guardgh"] = &overview.Pattern{
			ID:           "ov:guardgh",
			Facet:        string(entry.Persona),
			Kind:         overview.KindProfileCore,
			RuleType:     "guardrail",
			Lifecycle:    overview.Core,
			Text:         "不要把花房冬季休眠枝条误当成枯枝丢弃",
			OriginSpace:  "greenhouse-restricted",
			EvidenceIDs:  []string{"e-guard-gh"},
			ScenesCount:  2,
			SourcesCount: 2,
			LastEvidence: "2026-11-15",
		}
		s.Patterns["ov:untrusted"] = &overview.Pattern{
			ID:           "ov:untrusted",
			Facet:        string(entry.Persona),
			Kind:         overview.KindProfileCore,
			Lifecycle:    overview.Core,
			Text:         "图书室北侧书架偏向按颜色摆放",
			EvidenceIDs:  []string{"e-untrusted-lib"},
			ScenesCount:  2,
			SourcesCount: 2,
			LastEvidence: "2026-11-16",
		}
		s.Patterns["ov:kitchen"] = &overview.Pattern{
			ID:           "ov:kitchen",
			Facet:        string(entry.Workflow),
			Kind:         overview.KindPrinciple,
			Lifecycle:    overview.Core,
			Text:         "面团发酵前先核对室温温度计",
			EvidenceIDs:  []string{"e-kitchen-core"},
			ScenesCount:  2,
			SourcesCount: 2,
			LastEvidence: "2026-11-17",
		}
		return true, nil
	}); err != nil {
		t.Fatalf("ovH.Update: %v", err)
	}
	return st, ovH, ovH.Snapshot()
}

func TestOverviewExitStateOffByteIdenticalAcrossLiveAndEvalEntries(t *testing.T) {
	t.Setenv(curate.OverviewStandingEnv, "")
	t.Setenv(overview.ApplicabilityMergeEnv, "")
	overview.SetExitApplicabilityMerge(overview.ApplicabilityMergeOff)
	t.Cleanup(func() { overview.SetExitApplicabilityMerge(overview.ApplicabilityMergeOff) })
	memsrc.ClearPagePoolCache()

	st, ovH, ov := synthOverviewStateFixture(t)
	legacyExtras := overview.Exits(ov)
	legacyRecallOnly := overview.ExitsRecallOnly(nil, ov)

	// 1. Live online entry (memory_source.go: buildExtras) in default mode.
	a := &app{ov: ovH}
	liveExtras := a.buildExtras(st, false, "2026-12-01")
	gotLive, _ := json.Marshal(liveExtras)
	wantLive, _ := json.Marshal(legacyExtras)
	if string(gotLive) != string(wantLive) {
		t.Fatalf("live buildExtras (off) differs from stateless legacy:\ngot=%s\nwant=%s", gotLive, wantLive)
	}

	// 2. Live online entry in single-source recall-only mode.
	aSingle := &app{
		ov: ovH,
		c:  &curate.Curator{Cfg: curate.Config{OverviewStanding: curate.OverviewStandingSingle}},
	}
	liveSingleExtras := aSingle.buildExtras(st, false, "2026-12-01")
	gotSingle, _ := json.Marshal(liveSingleExtras)
	wantSingle, _ := json.Marshal(legacyRecallOnly)
	if string(gotSingle) != string(wantSingle) {
		t.Fatalf("live buildExtras single-source (off) differs from stateless legacy:\ngot=%s\nwant=%s", gotSingle, wantSingle)
	}

	// 3. Offline exits_cli.go entry (collectStandingEntries).
	cliStanding, err := collectStandingEntries(st, ov, nil, memsrc.ResidentBytes)
	if err != nil {
		t.Fatalf("collectStandingEntries: %v", err)
	}
	wantCLIStanding, err := collectStandingEntriesWithExtrasAndClaims(st, nil, legacyExtras, memsrc.ResidentBytes, "", sharedClaimsInput{})
	if err != nil {
		t.Fatalf("collectStandingEntriesWithExtrasAndClaims: %v", err)
	}
	gotCLI, _ := json.Marshal(cliStanding)
	wantCLI, _ := json.Marshal(wantCLIStanding)
	if string(gotCLI) != string(wantCLI) {
		t.Fatalf("exits_cli collectStandingEntries (off) differs from stateless legacy:\ngot=%s\nwant=%s", gotCLI, wantCLI)
	}

	// 4. Hardeval entry (hardeval.go: buildHeV05DayBundle).
	heBundle := buildHeV05DayBundle(st, ov, heFilter{}, "", "2026-12-01", heV05Options{})
	gotHE, _ := json.Marshal(heBundle.extras)
	wantHE, _ := json.Marshal(legacyExtras)
	if string(gotHE) != string(wantHE) {
		t.Fatalf("hardeval buildHeV05DayBundle (off) differs from stateless legacy:\ngot=%s\nwant=%s", gotHE, wantHE)
	}

	// 5. Hardeval collab entry (hardeval_collab.go: collabHubPage1).
	collabGot := collabHubPage1(st, ov, heFilter{}, "2026-12-01", memsrc.ResidentBytes)
	cleanOv := &overview.State{Patterns: map[string]*overview.Pattern{}}
	for id, p := range ov.Patterns {
		if p != nil && p.Used() && len(p.Categories) == 0 && p.OriginSpace == "" {
			cleanOv.Patterns[id] = p
		}
	}
	daySt := &store.State{Entries: map[string]*entry.Entry{}}
	for id, e := range st.Entries {
		if len(e.Cats()) == 0 && e.OriginSpace == "" {
			daySt.Entries[id] = e
		}
	}
	wantCollabPage, _, err := memsrc.PageWith(daySt, nil, overview.Exits(cleanOv), memsrc.Params{
		Limit:         memsrc.MaxLimit,
		ResidentBytes: memsrc.ResidentBytes,
	})
	if err != nil {
		t.Fatalf("baseline collab PageWith: %v", err)
	}
	gotCollab, _ := json.Marshal(collabGot)
	wantCollab, _ := json.Marshal(wantCollabPage.Entries)
	if string(gotCollab) != string(wantCollab) {
		t.Fatalf("hardeval_collab collabHubPage1 (off) differs from stateless legacy:\ngot=%s\nwant=%s", gotCollab, wantCollab)
	}

	// 6. ovmigrate/shadow.go entry (both standing and SingleSource).
	migExtras := ovmigrate.Extras(ovmigrate.CompileInput{St: st, Overview: ov, SingleSource: false})
	gotMig, _ := json.Marshal(migExtras)
	if string(gotMig) != string(wantLive) {
		t.Fatalf("ovmigrate.Extras (off) differs from stateless legacy:\ngot=%s\nwant=%s", gotMig, wantLive)
	}
	migSingle := ovmigrate.Extras(ovmigrate.CompileInput{St: st, Overview: ov, SingleSource: true})
	gotMigSingle, _ := json.Marshal(migSingle)
	if string(gotMigSingle) != string(wantSingle) {
		t.Fatalf("ovmigrate.Extras single-source (off) differs from stateless legacy:\ngot=%s\nwant=%s", gotMigSingle, wantSingle)
	}
}

func TestGuardrailInRestrictedSpaceExportsUnderApplicabilityMergeOn(t *testing.T) {
	t.Setenv(curate.OverviewStandingEnv, "")
	t.Setenv(overview.ApplicabilityMergeEnv, "")
	overview.SetExitApplicabilityMerge(overview.ApplicabilityMergeOn)
	t.Cleanup(func() { overview.SetExitApplicabilityMerge(overview.ApplicabilityMergeOff) })
	memsrc.ClearPagePoolCache()

	st, ovH, ov := synthOverviewStateFixture(t)

	// Confirm the counterexample: without state, RuleType is ignored under merge=on so the guardrail
	// in a restricted space loses its exemption and falls back to ov:cat:space:.
	stateless := overview.Exits(ov)
	for _, x := range stateless {
		if strings.HasPrefix(x.Entry.ID, "ov:guardrail:") {
			t.Fatalf("stateless overview.Exits should not grant guardrail exemption under merge=on: %+v", x)
		}
	}

	hasGuardrail := func(extras []memsrc.Extra) bool {
		for _, x := range extras {
			if strings.HasPrefix(x.Entry.ID, "ov:guardrail:") && x.GuardrailExempt {
				return true
			}
		}
		return false
	}

	// Live online entry (memory_source.go: standing and single-source recall-only).
	a := &app{ov: ovH}
	if ex := a.buildExtras(st, false, "2026-12-01"); !hasGuardrail(ex) {
		t.Fatalf("live buildExtras under merge=on failed to export restricted-space guardrail: %+v", ex)
	}
	aSingle := &app{
		ov: ovH,
		c:  &curate.Curator{Cfg: curate.Config{OverviewStanding: curate.OverviewStandingSingle}},
	}
	if ex := aSingle.buildExtras(st, false, "2026-12-01"); !hasGuardrail(ex) {
		t.Fatalf("live buildExtras single-source under merge=on failed to export restricted-space guardrail: %+v", ex)
	}

	// Offline exits_cli.go entry.
	cliStanding, err := collectStandingEntries(st, ov, nil, memsrc.ResidentBytes)
	if err != nil {
		t.Fatalf("collectStandingEntries under merge=on: %v", err)
	}
	foundCLI := false
	for _, e := range cliStanding {
		if strings.HasPrefix(e.ID, "ov:guardrail:") {
			foundCLI = true
			break
		}
	}
	if !foundCLI {
		t.Fatalf("exits_cli collectStandingEntries under merge=on failed to export restricted-space guardrail: %+v", cliStanding)
	}

	// Hardeval entry (hardeval.go: buildHeV05DayBundle).
	heBundle := buildHeV05DayBundle(st, ov, heFilter{}, "", "2026-12-01", heV05Options{})
	if !hasGuardrail(heBundle.extras) {
		t.Fatalf("hardeval buildHeV05DayBundle under merge=on failed to export restricted-space guardrail: %+v", heBundle.extras)
	}

	// ovmigrate/shadow.go entry (both standing and SingleSource).
	if ex := ovmigrate.Extras(ovmigrate.CompileInput{St: st, Overview: ov, SingleSource: false}); !hasGuardrail(ex) {
		t.Fatalf("ovmigrate.Extras under merge=on failed to export restricted-space guardrail: %+v", ex)
	}
	if ex := ovmigrate.Extras(ovmigrate.CompileInput{St: st, Overview: ov, SingleSource: true}); !hasGuardrail(ex) {
		t.Fatalf("ovmigrate.Extras single-source under merge=on failed to export restricted-space guardrail: %+v", ex)
	}
}

func TestEndToEndBuildExtrasToPageUnifiedLine(t *testing.T) {
	t.Setenv(curate.OverviewStandingEnv, "")
	t.Setenv(overview.ApplicabilityMergeEnv, "")
	overview.SetExitApplicabilityMerge(overview.ApplicabilityMergeOff)
	t.Cleanup(func() { overview.SetExitApplicabilityMerge(overview.ApplicabilityMergeOff) })
	memsrc.ClearPagePoolCache()

	st := &store.State{Entries: map[string]*entry.Entry{
		"e-orchard-global": {
			ID:        "e-orchard-global",
			Facet:     entry.Interaction,
			Status:    entry.Stable,
			Origin:    entry.SelfReport,
			Text:      "修剪果枝前先用酒精擦拭剪刀",
			Choice:    "修剪果枝前先用酒精擦拭剪刀",
			Situation: "晴天巡检花房时",
			Exception: "暴雨天暂停外棚作业",
			Count:     1,
			First:     "2026-11-18",
			Last:      "2026-11-18",
			Scopes:    []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAbout,
				Ref:    "about/orchard-care",
				Day:    "2026-11-18",
				N:      1,
			}},
		},
		"e-orchard-unstated": {
			ID:        "e-orchard-unstated",
			Facet:     entry.Interaction,
			Status:    entry.Stable,
			Origin:    entry.Behavior,
			Text:      "修剪果枝前先用酒精擦拭剪刀",
			Choice:    "修剪果枝前先用酒精擦拭剪刀",
			Situation: "修剪幼苗分枝时",
			Count:     3,
			First:     "2026-11-03",
			Last:      "2026-11-20",
			Scopes:    []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{{
				Source:       entry.SrcAssistant,
				Ref:          "chats/orchard-west",
				Day:          "2026-11-20",
				N:            1,
				Space:        "orchard",
				Workspace:    "west-row",
				SessionClass: entry.SessionCodingAgent,
			}},
		},
		"e-lib-unstated": {
			ID:        "e-lib-unstated",
			Facet:     entry.Interaction,
			Status:    entry.Stable,
			Origin:    entry.Behavior,
			Text:      "新到图书先核对馆藏目录再贴标签",
			Choice:    "新到图书先核对馆藏目录再贴标签",
			Exception: "赠阅期刊直接入阅览架",
			Count:     3,
			First:     "2026-11-04",
			Last:      "2026-11-21",
			Scopes:    []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{{
				Source:       entry.SrcAssistant,
				Ref:          "chats/lib-catalog",
				Day:          "2026-11-21",
				N:            1,
				Space:        "library",
				Workspace:    "catalog-desk",
				SessionClass: entry.SessionCodingAgent,
			}},
		},
		"e-bakery-unstated": {
			ID:        "e-bakery-unstated",
			Facet:     entry.Workflow,
			Status:    entry.Stable,
			Origin:    entry.Behavior,
			Text:      "烘烤前先校对炉膛温度计读数",
			Choice:    "烘烤前先校对炉膛温度计读数",
			Situation: "清晨预热烤炉时",
			Exception: "电烤盘无需检查气压",
			Count:     3,
			First:     "2026-11-05",
			Last:      "2026-11-22",
			Scopes:    []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{{
				Source:       entry.SrcAssistant,
				Ref:          "chats/bakery-oven",
				Day:          "2026-11-22",
				N:            1,
				Space:        "bakery",
				Workspace:    "oven-bay",
				SessionClass: entry.SessionCodingAgent,
			}},
		},
		"e-bakery-pan": {
			ID:        "e-bakery-pan",
			Facet:     entry.Workflow,
			Status:    entry.Stable,
			Origin:    entry.Behavior,
			Text:      "烤盘清洗后擦干水渍再归位",
			Choice:    "烤盘清洗后擦干水渍再归位",
			Exception: "硅胶烤垫自然晾干",
			Count:     2,
			First:     "2026-11-05",
			Last:      "2026-11-22",
			Scopes:    []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{{
				Source:       entry.SrcAssistant,
				Ref:          "chats/bakery-wash",
				Day:          "2026-11-22",
				N:            1,
				Space:        "bakery",
				Workspace:    "wash-sink",
				SessionClass: entry.SessionCodingAgent,
			}},
		},
		"e-tea-unstated": {
			ID:        "e-tea-unstated",
			Facet:     entry.Persona,
			Status:    entry.Stable,
			Origin:    entry.Behavior,
			Text:      "茶叶罐开封后当日标明开封日期",
			Choice:    "茶叶罐开封后当日标明开封日期",
			Exception: "试饮散茶不受编号约束",
			Count:     3,
			First:     "2026-11-06",
			Last:      "2026-11-23",
			Scopes:    []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{{
				Source:       entry.SrcAssistant,
				Ref:          "chats/tea-storage",
				Day:          "2026-11-23",
				N:            1,
				Space:        "tearoom",
				Workspace:    "storage-shelf",
				SessionClass: entry.SessionCodingAgent,
			}},
		},
	}}

	ovH, err := overview.Open(t.TempDir())
	if err != nil {
		t.Fatalf("overview.Open: %v", err)
	}
	if err := ovH.Update(func(s *overview.State) (bool, error) {
		s.Patterns["ov:bakery"] = &overview.Pattern{
			ID:           "ov:bakery",
			Facet:        string(entry.Workflow),
			Kind:         overview.KindPrinciple,
			Lifecycle:    overview.Core,
			Text:         "烘烤前先校对炉膛温度计读数",
			Situation:    "清晨预热烤炉时",
			Exception:    "电烤盘无需检查气压",
			EvidenceIDs:  []string{"e-bakery-unstated"},
			ScenesCount:  2,
			SourcesCount: 2,
			LastEvidence: "2026-11-22",
		}
		s.Patterns["ov:bakery-rec"] = &overview.Pattern{
			ID:           "ov:bakery-rec",
			Facet:        string(entry.Workflow),
			Kind:         overview.KindPrinciple,
			Lifecycle:    overview.Core,
			Text:         "烤盘清洗后擦干水渍再归位",
			Exception:    "硅胶烤垫自然晾干",
			OriginSpace:  "bakery-restricted",
			EvidenceIDs:  []string{"e-bakery-pan"},
			ScenesCount:  2,
			SourcesCount: 2,
			LastEvidence: "2026-11-22",
		}
		return true, nil
	}); err != nil {
		t.Fatalf("ovH.Update: %v", err)
	}

	ledH, err := ledger.Open(t.TempDir())
	if err != nil {
		t.Fatalf("ledger.Open: %v", err)
	}
	if err := ledH.Update(func(s *ledger.State) (bool, error) {
		s.Rules["lr-orchard-active"] = &ledger.LedgerRule{
			ID:             "lr-orchard-active",
			Kind:           ledger.KindRule,
			Scope:          "global",
			Polarity:       "check",
			Text:           "修剪果枝前先用酒精擦拭剪刀",
			Status:         ledger.StatusActive,
			Origin:         "user_authored",
			ConfirmedBy:    "user",
			UserEdited:     true,
			EvidenceIDs:    []string{"e-orchard-unstated"},
			EvidenceCount:  3,
			FirstSeen:      "2026-11-03",
			LastEvidenceAt: "2026-11-20",
		}
		s.Rules["lr-orchard-hard"] = &ledger.LedgerRule{
			ID:             "lr-orchard-hard",
			Kind:           ledger.KindRule,
			Scope:          "global",
			Polarity:       "check",
			Text:           "修剪果枝前先用酒精擦拭剪刀",
			Exception:      "暴雨天暂停外棚作业",
			Status:         ledger.StatusHard,
			Origin:         "user_authored",
			ConfirmedBy:    "user",
			HardReason:     "user_confirmed",
			UserEdited:     true,
			EvidenceIDs:    []string{"e-orchard-global"},
			EvidenceCount:  2,
			FirstSeen:      "2026-11-01",
			LastEvidenceAt: "2026-11-18",
		}
		s.Rules["lr-lib-poles"] = &ledger.LedgerRule{
			ID:             "lr-lib-poles",
			Kind:           ledger.KindRule,
			Scope:          "global",
			Polarity:       "check",
			Text:           "新到图书先核对馆藏目录再贴标签",
			Exception:      "赠阅期刊直接入阅览架",
			Poles:          []ledger.Pole{{When: "孤本", Choice: "手写索引卡"}, {When: "复本", Choice: "自动套打条码"}},
			Status:         ledger.StatusHard,
			Origin:         "user_authored",
			ConfirmedBy:    "user",
			HardReason:     "user_confirmed",
			UserEdited:     true,
			EvidenceIDs:    []string{"e-lib-unstated"},
			EvidenceCount:  3,
			FirstSeen:      "2026-11-04",
			LastEvidenceAt: "2026-11-21",
		}
		return true, nil
	}); err != nil {
		t.Fatalf("ledH.Update: %v", err)
	}

	pt := &portrait.Portrait{
		Version:     portrait.CurrentVersion,
		GeneratedAt: "2026-12-01T00:00:00Z",
		DataThrough: "2026-11-30",
		Sections: []portrait.DimensionSection{
			{
				Dimension: entry.PortraitDimIdentityStage,
				Group:     portrait.GroupGeneral,
				Claims: []portrait.PortraitClaim{{
					ID:          "pc-tea-stand",
					Dimension:   entry.PortraitDimIdentityStage,
					Text:        "茶叶罐开封后当日标明开封日期",
					Status:      entry.PortraitStatusConfirmed,
					SourceKind:  portrait.SourceSelfStatement,
					Confidence:  portrait.ConfidenceHigh,
					EvidenceIDs: []string{"e-tea-unstated"},
					UpdatedAt:   "2026-11-23",
				}},
			},
			{
				Dimension: entry.PortraitDimValuesBeliefs,
				Group:     portrait.GroupGeneral,
				Claims: []portrait.PortraitClaim{{
					ID:          "pc-tea-recall",
					Dimension:   entry.PortraitDimValuesBeliefs,
					Text:        "茶叶罐开封后当日标明开封日期",
					Status:      entry.PortraitStatusConfirmed,
					SourceKind:  portrait.SourceSelfStatement,
					Confidence:  portrait.ConfidenceHigh,
					EvidenceIDs: []string{"e-tea-unstated"},
					UpdatedAt:   "2026-11-23",
				}},
			},
		},
	}

	a := &app{ov: ovH, led: ledH, portraitSnap: pt}
	extras := a.buildExtrasWithUnifiedLine(st, false, "2026-12-01", true)

	// Upstream carriers must stay raw (no pre-baked condition blocks or citation tails).
	for _, x := range extras {
		if strings.Contains(x.Body, "〔出自") || strings.Contains(x.Body, "适用：") {
			t.Fatalf("upstream overview carrier pre-formatted Body: %q", x.Body)
		}
		for _, r := range x.LedgerItems {
			if strings.Contains(r.Text, "〔出自") || strings.Contains(r.Text, "适用：") {
				t.Fatalf("upstream ledger carrier pre-formatted Text: %q", r.Text)
			}
			if r.ID == "lr-lib-poles" && len(r.Poles) != 2 {
				t.Fatalf("upstream ledger carrier must carry raw structured Poles: %+v", r)
			}
		}
		if x.Portrait != nil {
			for _, cl := range x.Portrait.Claims {
				if strings.Contains(cl.Text, "〔出自") || strings.Contains(cl.Text, "适用：") {
					t.Fatalf("upstream portrait carrier pre-formatted Text: %q", cl.Text)
				}
			}
		}
	}

	page, _, err := memsrc.PageWithContext(context.Background(), st, nil, extras, memsrc.Params{
		Limit:         100,
		ResidentBytes: memsrc.MaxResidentBytes,
		AsOfDay:       "2026-12-01",
		UnifiedLine:   true,
	})
	if err != nil {
		t.Fatalf("PageWithContext unified: %v", err)
	}

	// No entry (standing or recall) may ever be double-formatted.
	orchardStanding := 0
	var orchardText, libText, bakeryStandText, bakeryRecallText, teaStandText, teaRecallText string
	for _, e := range page.Entries {
		if c := strings.Count(e.Text, "适用："); c > 1 {
			t.Fatalf("entry %s has duplicate condition block (%d): %q", e.ID, c, e.Text)
		}
		if c := strings.Count(e.Text, "〔出自"); c > 1 {
			t.Fatalf("entry %s has duplicate citation tail (%d): %q", e.ID, c, e.Text)
		}
		if c := strings.Count(e.Text, "例外："); c > 1 {
			t.Fatalf("entry %s has duplicate exception block (%d): %q", e.ID, c, e.Text)
		}
		if c := strings.Count(e.Text, "两端："); c > 1 {
			t.Fatalf("entry %s has duplicate poles block (%d): %q", e.ID, c, e.Text)
		}
		if e.Standing {
			if strings.Contains(e.Text, "修剪果枝前先用酒精擦拭剪刀") {
				orchardStanding++
				orchardText = e.Text
			}
			if strings.Contains(e.Text, "新到图书先核对馆藏目录再贴标签") {
				libText = e.Text
			}
			if strings.Contains(e.Text, "烘烤前先校对炉膛温度计读数") {
				bakeryStandText = e.Text
			}
			if strings.Contains(e.Text, "茶叶罐开封后当日标明开封日期") {
				teaStandText = e.Text
			}
		} else {
			if strings.HasPrefix(e.ID, "ov:") && strings.Contains(e.Text, "烤盘清洗后擦干水渍再归位") {
				bakeryRecallText = e.Text
			}
			if strings.HasPrefix(e.ID, "portrait:dim:values_beliefs:") && strings.Contains(e.Text, "茶叶罐开封后当日标明开封日期") {
				teaRecallText = e.Text
			}
		}
	}

	// 1. Same-body orchard rules merged into ONE standing line keeping [硬], differing conditions, exception, and no tail.
	if orchardStanding != 1 {
		t.Fatalf("expected 1 merged standing orchard line, got %d (entries=%+v)", orchardStanding, page.Entries)
	}
	if !strings.HasPrefix(orchardText, memsrc.HardTag) {
		t.Fatalf("expected merged orchard standing line to keep [硬]: %q", orchardText)
	}
	if strings.Contains(orchardText, "〔出自") {
		t.Fatalf("merged orchard line with unlimited member must omit citation tail: %q", orchardText)
	}
	for _, want := range []string{"晴天巡检花房时", "修剪幼苗分枝时", "暴雨天暂停外棚作业"} {
		if !strings.Contains(orchardText, want) {
			t.Fatalf("merged orchard line missing %q: %q", want, orchardText)
		}
	}

	// 2. Library ledger rule with raw poles + exception formatted once at memsrc exit.
	for _, want := range []string{"孤本时→手写索引卡；复本时→自动套打条码", "赠阅期刊直接入阅览架", "〔出自"} {
		if !strings.Contains(libText, want) {
			t.Fatalf("standing library rule missing %q: %q", want, libText)
		}
	}
	if !strings.HasSuffix(libText, "〕") {
		t.Fatalf("standing library rule citation tail must be last: %q", libText)
	}

	// 3. Overview standing & recall entries formatted once.
	for _, want := range []string{"清晨预热烤炉时", "电烤盘无需检查气压", "〔出自"} {
		if !strings.Contains(bakeryStandText, want) {
			t.Fatalf("standing overview bakery entry missing %q: %q", want, bakeryStandText)
		}
	}
	for _, want := range []string{"跨事模式（做事方式）：", "硅胶烤垫自然晾干", "〔出自"} {
		if !strings.Contains(bakeryRecallText, want) {
			t.Fatalf("recall overview bakery entry missing %q: %q", want, bakeryRecallText)
		}
	}

	// 4. Portrait standing & recall entries formatted once.
	for _, want := range []string{"试饮散茶不受编号约束", "〔出自"} {
		if !strings.Contains(teaStandText, want) {
			t.Fatalf("standing portrait tea entry missing %q: %q", want, teaStandText)
		}
		if !strings.Contains(teaRecallText, want) {
			t.Fatalf("recall portrait tea entry missing %q: %q", want, teaRecallText)
		}
	}
}

func TestEndToEndPersonFactProjectScopeCarriedAcrossProjectsUnifiedLine(t *testing.T) {
	t.Setenv(curate.OverviewStandingEnv, "")
	t.Setenv(overview.ApplicabilityMergeEnv, "")
	overview.SetExitApplicabilityMerge(overview.ApplicabilityMergeOff)
	t.Cleanup(func() { overview.SetExitApplicabilityMerge(overview.ApplicabilityMergeOff) })
	memsrc.ClearPagePoolCache()

	coreE := &entry.Entry{
		ID:             "e-core-orchard",
		Facet:          entry.Workflow,
		MemoryClass:    entry.ClassCoreProfile,
		MemoryClassV06: entry.ClassCoreProfile,
		Status:         entry.Stable,
		Origin:         entry.Behavior,
		Text:           "花房日常记录统一按公历日期编号",
		Choice:         "花房日常记录统一按公历日期编号",
		Count:          1,
		First:          "2026-11-18",
		Last:           "2026-11-18",
		Scopes:         []entry.Scope{{Kind: entry.ScopeProject, Name: "orchard-alpha"}},
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/orchard-alpha-1",
			Day:          "2026-11-18",
			Workspace:    "orchard-alpha",
			SessionClass: entry.SessionDirectHuman,
			Role:         "user",
			N:            1,
		}},
	}
	plainE := &entry.Entry{
		ID:     "e-plain-orchard",
		Facet:  entry.Workflow,
		Status: entry.Stable,
		Origin: entry.Behavior,
		Text:   "南区果园采收前先核对果筐编号",
		Choice: "南区果园采收前先核对果筐编号",
		Count:  1,
		First:  "2026-11-18",
		Last:   "2026-11-18",
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "orchard-alpha"}},
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/orchard-alpha-2",
			Day:          "2026-11-18",
			Workspace:    "orchard-alpha",
			SessionClass: entry.SessionDirectHuman,
			Role:         "user",
			N:            1,
		}},
	}
	st := &store.State{Entries: map[string]*entry.Entry{
		coreE.ID:  coreE,
		plainE.ID: plainE,
	}}

	otherProjectSession := &settle.SessionFacts{
		Place: settle.Place{System: settle.SystemPersona, Project: "library-gamma"},
		Actor: settle.ActorWorker,
		Now:   "2026-12-01",
	}

	// Single-entry L0 path: settle derives person-fact status from the entry itself even
	// with zero ClaimsContext.PersonFact, carrying the entry into another project without
	// adding an extraneous citation tail or project restriction.
	l0Res := memsrc.ResidentTextUnified(coreE, "", settle.ClaimsContext{}, exitline.Options{
		Session: otherProjectSession,
		Now:     "2026-12-01",
	})
	if l0Res.Dropped || !strings.Contains(l0Res.Text, "花房日常记录统一按公历日期编号") {
		t.Fatalf("expected person-fact entry carried into another project, got %+v", l0Res)
	}
	if l0Res.Cite || strings.Contains(l0Res.Text, "〔出自") || strings.Contains(l0Res.Text, "仅限") {
		t.Fatalf("person-fact entry in another project must not carry extraneous tail or place limit: %+v", l0Res)
	}

	// End-to-end buildExtrasWithUnifiedLine -> PageWithContext path in another project.
	pt := &portrait.Portrait{
		Version:     portrait.CurrentVersion,
		GeneratedAt: "2026-12-01T00:00:00Z",
		DataThrough: "2026-11-30",
		Sections: []portrait.DimensionSection{{
			Dimension: entry.PortraitDimIdentityStage,
			Group:     portrait.GroupGeneral,
			Claims: []portrait.PortraitClaim{
				{
					ID:          "pc-core-orchard",
					Dimension:   entry.PortraitDimIdentityStage,
					Text:        "花房日常记录统一按公历日期编号",
					Status:      entry.PortraitStatusConfirmed,
					SourceKind:  portrait.SourceSelfStatement,
					Confidence:  portrait.ConfidenceHigh,
					EvidenceIDs: []string{coreE.ID},
					UpdatedAt:   "2026-11-18",
				},
				{
					ID:          "pc-plain-orchard",
					Dimension:   entry.PortraitDimIdentityStage,
					Text:        "南区果园采收前先核对果筐编号",
					Status:      entry.PortraitStatusConfirmed,
					SourceKind:  portrait.SourceSelfStatement,
					Confidence:  portrait.ConfidenceHigh,
					EvidenceIDs: []string{plainE.ID},
					UpdatedAt:   "2026-11-18",
				},
			},
		}},
	}

	a := &app{portraitSnap: pt}
	extras := a.buildExtrasWithUnifiedLine(st, false, "2026-12-01", true)
	page, _, err := memsrc.PageWithContext(context.Background(), st, nil, extras, memsrc.Params{
		Limit:              100,
		ResidentBytes:      memsrc.MaxResidentBytes,
		AsOfDay:            "2026-12-01",
		UnifiedLine:        true,
		UnifiedLineSession: otherProjectSession,
	})
	if err != nil {
		t.Fatalf("PageWithContext unified person-fact: %v", err)
	}

	var foundCoreStanding bool
	var coreText string
	for _, e := range page.Entries {
		if e.ID == "pc-core-orchard" && e.Standing {
			foundCoreStanding = true
			coreText = e.Text
		}
		if e.ID == "pc-plain-orchard" || e.ID == plainE.ID || strings.Contains(e.Text, "南区果园采收前先核对果筐编号") {
			t.Fatalf("ordinary project-scoped entry must be hidden in another project, got %+v", e)
		}
	}
	if !foundCoreStanding {
		t.Fatalf("expected person-fact claim pc-core-orchard standing in another project, entries=%+v", page.Entries)
	}
	if !strings.Contains(coreText, "花房日常记录统一按公历日期编号") {
		t.Fatalf("unexpected person-fact standing text: %q", coreText)
	}
	if strings.Contains(coreText, "〔出自") || strings.Contains(coreText, "仅限") {
		t.Fatalf("person-fact standing line must omit citation tail and project restriction: %q", coreText)
	}
}

func TestEndToEndMultiMemberPersonFactCarriedAcrossProjectsUnifiedLine(t *testing.T) {
	t.Setenv(curate.OverviewStandingEnv, "")
	t.Setenv(overview.ApplicabilityMergeEnv, "")
	overview.SetExitApplicabilityMerge(overview.ApplicabilityMergeOff)
	t.Cleanup(func() { overview.SetExitApplicabilityMerge(overview.ApplicabilityMergeOff) })
	memsrc.ClearPagePoolCache()

	coreMember := &entry.Entry{
		ID:             "e-mm-core",
		Facet:          entry.Workflow,
		MemoryClass:    entry.ClassCoreProfile,
		MemoryClassV06: entry.ClassCoreProfile,
		Status:         entry.Stable,
		Origin:         entry.Behavior,
		Text:           "果园育苗记录按播种批次编号",
		Choice:         "果园育苗记录按播种批次编号",
		Count:          1,
		First:          "2026-11-18",
		Last:           "2026-11-18",
		Scopes:         []entry.Scope{{Kind: entry.ScopeProject, Name: "orchard-alpha"}},
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/orchard-mm-1",
			Day:          "2026-11-18",
			Workspace:    "orchard-alpha",
			SessionClass: entry.SessionDirectHuman,
			Role:         "user",
			N:            1,
		}},
	}
	plainMemberA := &entry.Entry{
		ID:     "e-mm-plain-a",
		Facet:  entry.Workflow,
		Status: entry.Stable,
		Origin: entry.Behavior,
		Text:   "果园育苗记录按播种批次编号",
		Choice: "果园育苗记录按播种批次编号",
		Count:  1,
		First:  "2026-11-19",
		Last:   "2026-11-19",
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "orchard-alpha"}},
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/orchard-mm-2",
			Day:          "2026-11-19",
			Workspace:    "orchard-alpha",
			SessionClass: entry.SessionDirectHuman,
			Role:         "user",
			N:            1,
		}},
	}
	// Negative-control member with the same orchard-alpha scope and evidence coordinates, distinct wording, and no ClassCoreProfile tag.
	plainMemberB := &entry.Entry{
		ID:     "e-mm-plain-b",
		Facet:  entry.Workflow,
		Status: entry.Stable,
		Origin: entry.Behavior,
		Text:   "果园施肥记录按园区编号",
		Choice: "果园施肥记录按园区编号",
		Count:  1,
		First:  "2026-11-18",
		Last:   "2026-11-18",
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "orchard-alpha"}},
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/orchard-mm-3",
			Day:          "2026-11-18",
			Workspace:    "orchard-alpha",
			SessionClass: entry.SessionDirectHuman,
			Role:         "user",
			N:            1,
		}},
	}
	st := &store.State{Entries: map[string]*entry.Entry{
		coreMember.ID:   coreMember,
		plainMemberA.ID: plainMemberA,
		plainMemberB.ID: plainMemberB,
	}}

	ovH, err := overview.Open(t.TempDir())
	if err != nil {
		t.Fatalf("overview.Open: %v", err)
	}
	if err := ovH.Update(func(s *overview.State) (bool, error) {
		s.Patterns["ov:mm-person"] = &overview.Pattern{
			ID:           "ov:mm-person",
			Facet:        string(entry.Workflow),
			Kind:         overview.KindPrinciple,
			Lifecycle:    overview.Core,
			Text:         "温室灌溉管线每周检查一次接口",
			EvidenceIDs:  []string{plainMemberA.ID, coreMember.ID},
			ScenesCount:  2,
			SourcesCount: 2,
			LastEvidence: "2026-11-19",
		}
		s.Patterns["ov:mm-plain"] = &overview.Pattern{
			ID:           "ov:mm-plain",
			Facet:        string(entry.Workflow),
			Kind:         overview.KindPrinciple,
			Lifecycle:    overview.Core,
			Text:         "果园工具箱每月清点一次备件",
			EvidenceIDs:  []string{plainMemberA.ID, plainMemberB.ID},
			ScenesCount:  2,
			SourcesCount: 2,
			LastEvidence: "2026-11-19",
		}
		return true, nil
	}); err != nil {
		t.Fatalf("ovH.Update: %v", err)
	}

	pt := &portrait.Portrait{
		Version:     portrait.CurrentVersion,
		GeneratedAt: "2026-12-01T00:00:00Z",
		DataThrough: "2026-11-30",
		Sections: []portrait.DimensionSection{{
			Dimension: entry.PortraitDimIdentityStage,
			Group:     portrait.GroupGeneral,
			Claims: []portrait.PortraitClaim{
				{
					ID:          "pc-mm-with-person",
					Dimension:   entry.PortraitDimIdentityStage,
					Text:        "果园育苗记录按播种批次编号",
					Status:      entry.PortraitStatusConfirmed,
					SourceKind:  portrait.SourceSelfStatement,
					Confidence:  portrait.ConfidenceHigh,
					EvidenceIDs: []string{plainMemberA.ID, coreMember.ID},
					UpdatedAt:   "2026-11-19",
				},
				{
					ID:          "pc-mm-without-person",
					Dimension:   entry.PortraitDimIdentityStage,
					Text:        "果园施肥记录按园区编号",
					Status:      entry.PortraitStatusConfirmed,
					SourceKind:  portrait.SourceSelfStatement,
					Confidence:  portrait.ConfidenceHigh,
					EvidenceIDs: []string{plainMemberA.ID, plainMemberB.ID},
					UpdatedAt:   "2026-11-19",
				},
			},
		}},
	}

	otherProjectSession := &settle.SessionFacts{
		Place: settle.Place{System: settle.SystemPersona, Project: "library-gamma"},
		Actor: settle.ActorWorker,
		Now:   "2026-12-01",
	}

	a := &app{ov: ovH, portraitSnap: pt}
	extras := a.buildExtrasWithUnifiedLine(st, false, "2026-12-01", true)
	page, _, err := memsrc.PageWithContext(context.Background(), st, nil, extras, memsrc.Params{
		Limit:              100,
		ResidentBytes:      memsrc.MaxResidentBytes,
		AsOfDay:            "2026-12-01",
		UnifiedLine:        true,
		UnifiedLineSession: otherProjectSession,
	})
	if err != nil {
		t.Fatalf("PageWithContext multi-member person-fact: %v", err)
	}

	var portraitText, overviewText string
	for _, e := range page.Entries {
		if e.ID == "pc-mm-with-person" && e.Standing {
			portraitText = e.Text
		}
		if e.ID == "ov:pattern:mm-person" && e.Standing {
			overviewText = e.Text
		}
		if e.ID == "pc-mm-without-person" || e.ID == "ov:pattern:mm-plain" ||
			strings.Contains(e.Text, "果园施肥记录按园区编号") || strings.Contains(e.Text, "果园工具箱每月清点一次备件") {
			t.Fatalf("multi-member item without any person-fact member must be hidden in another project, got %+v", e)
		}
	}
	if portraitText == "" {
		t.Fatalf("expected multi-member portrait claim pc-mm-with-person standing in another project, entries=%+v", page.Entries)
	}
	if strings.Contains(portraitText, "〔出自") || strings.Contains(portraitText, "仅限") {
		t.Fatalf("multi-member portrait person-fact line must omit citation tail and project restriction: %q", portraitText)
	}
	if overviewText == "" {
		t.Fatalf("expected multi-member overview pattern ov:pattern:mm-person standing in another project, entries=%+v", page.Entries)
	}
	if strings.Contains(overviewText, "〔出自") || strings.Contains(overviewText, "仅限") {
		t.Fatalf("multi-member overview person-fact line must omit citation tail and project restriction: %q", overviewText)
	}

	// Verify the negative controls are explicitly traced as Excluded / ExitReasonPlaceMismatch.
	_, traces := memsrc.CompileResidentWithOptions(st, extras, memsrc.MaxResidentBytes, memsrc.CompileOptions{
		AsOfDay:     "2026-12-01",
		UnifiedLine: true,
		UnifiedLineOptions: &exitline.Options{
			Now:     "2026-12-01",
			Session: otherProjectSession,
		},
	})
	traceByID := make(map[string]entry.ExitTraceItem, len(traces))
	for _, tr := range traces {
		traceByID[tr.ID] = tr
	}
	for _, hiddenID := range []string{"pc-mm-without-person", "ov:pattern:mm-plain"} {
		tr, ok := traceByID[hiddenID]
		if !ok || tr.Disposition != entry.ExitDispExcluded || tr.ExcludeReason != entry.ExitReasonPlaceMismatch {
			t.Fatalf("expected %s traced as Excluded/%q, got ok=%v tr=%+v", hiddenID, entry.ExitReasonPlaceMismatch, ok, tr)
		}
	}
}

func TestExitReasonLabelsCoverAllEnumConstants(t *testing.T) {
	dir := filepath.Join("internal", "entry")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", dir, err)
	}
	fset := token.NewFileSet()
	found := make(map[string]string)
	for _, de := range entries {
		name := de.Name()
		if de.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatalf("ParseFile(%s): %v", name, err)
		}
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, ident := range vs.Names {
					if !strings.HasPrefix(ident.Name, "ExitReason") || i >= len(vs.Values) {
						continue
					}
					lit, ok := vs.Values[i].(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						t.Fatalf("constant %s must be a string literal", ident.Name)
					}
					val, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatalf("Unquote(%s): %v", ident.Name, err)
					}
					found[ident.Name] = val
				}
			}
		}
	}
	if len(found) < 16 {
		t.Fatalf("expected at least 16 entry.ExitReason* constants discovered from AST, got %d: %+v", len(found), found)
	}

	zhTr := tr{en: false}
	enTr := tr{en: true}
	for constName, val := range found {
		zh := strings.TrimSpace(zhTr.exitReasonLabel(val))
		en := strings.TrimSpace(enTr.exitReasonLabel(val))
		if zh == "" || zh == "—" || zh == val {
			t.Fatalf("%s (%q) missing Chinese label in l10n.exitReasonLabel: got %q", constName, val, zh)
		}
		if en == "" || en == "—" || en == val {
			t.Fatalf("%s (%q) missing English label in l10n.exitReasonLabel: got %q", constName, val, en)
		}
		if zh == en {
			t.Fatalf("%s (%q) Chinese and English labels must differ: %q", constName, val, zh)
		}
	}
}
