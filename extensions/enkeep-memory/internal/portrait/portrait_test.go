package portrait

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// All fixtures in this file are strictly synthetic placeholders.

type seqModel struct {
	resps []string
	errs  []error
	calls int
	reqs  []model.Request
}

func (m *seqModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	idx := m.calls
	m.calls++
	m.reqs = append(m.reqs, r)
	if idx < len(m.errs) && m.errs[idx] != nil {
		return model.Response{}, m.errs[idx]
	}
	if idx < len(m.resps) {
		return model.Response{Text: m.resps[idx]}, nil
	}
	if len(m.resps) > 0 {
		return model.Response{Text: m.resps[len(m.resps)-1]}, nil
	}
	return model.Response{Text: `{}`}, nil
}

func syntheticPortraitState() *store.State {
	return &store.State{
		Entries: map[string]*entry.Entry{
			// 1. Guardrail (anti-misread boundary) with spurious sensitive category: MUST stay GuardrailExempt and non-sensitive.
			"g-1": {
				ID: "g-1", Facet: entry.Persona, Grain: entry.Class, Type: "guardrail",
				Text:            "不要把梨树叶片自然卷边误判为缺水或虫害",
				Status:          entry.Stable,
				Count:           3,
				Last:            "2026-11-28",
				Origin:          entry.SelfReport,
				GuardrailExempt: true,
				Categories:      []entry.Category{{Name: entry.CatEmotion, By: entry.ByModel}},
				Evidence: []entry.Evidence{{
					Source: entry.SrcAbout, Ref: "about/me", Day: "2026-11-28",
					Who: entry.WhoSelf, Role: "user", Quote: "梨叶天生卷边，不要误判为缺水",
					Authority: entry.AuthDirectSelfStatement,
				}},
			},
			// 2. General 5 dimensions (confirmed).
			"id-1": {
				ID: "id-1", Facet: entry.Persona, Grain: entry.Class, Type: "role",
				Text:   "占位岗位甲，目前职责是占位模块演进",
				Status: entry.Stable, Count: 4, Kinds: []string{"S1", "S3"}, Last: "2026-11-28",
				Origin: entry.Behavior,
				Evidence: []entry.Evidence{{
					Source: entry.SrcAgent, Ref: "agents/host-a/ses-1", Day: "2026-11-28",
					Who: entry.WhoSelf, Role: "user", Quote: "我目前负责占位模块演进",
					SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
				}},
			},
			"val-1": {
				ID: "val-1", Facet: entry.Persona, Grain: entry.Class, Type: "values",
				Text:   "苹果园长期挂果靠深翻土壤与轮施基肥，拒绝临时催熟",
				Status: entry.Stable, Count: 3, Kinds: []string{"S1", "S8"}, Last: "2026-11-27",
				Origin: entry.Behavior,
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/persona-1", Day: "2026-11-27",
					Who: entry.WhoSelf, Role: "user", Quote: "苹果园靠深翻土壤和轮施基肥挂果",
					SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
				}},
			},
			"think-1-leaf": {
				ID: "think-1-leaf", Facet: entry.Judgement, Grain: entry.Action, Type: "decision",
				Text: "嫁接前先看砧木粗细和接穗芽眼", Status: entry.Candidate, Count: 1, Last: "2026-11-26",
				Origin: entry.Behavior,
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/persona-2", Day: "2026-11-26",
					Who: entry.WhoSelf, Role: "user", Quote: "嫁接先看砧木粗细、接穗芽眼和刀口斜面",
				}},
			},
			"think-1": {
				ID: "think-1", Facet: entry.Judgement, Grain: entry.Abstract, Type: "decision",
				Text:   "果树嫁接时注重砧木粗细匹配、接穗芽眼饱满与刀口斜面平整",
				Status: entry.Stable, Count: 5, Kinds: []string{"S1", "S8"}, Last: "2026-11-26",
				Origin:  entry.Behavior,
				Members: []string{"think-1-leaf"},
				Leverage: &entry.Leverage{
					Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting, Dimension: "thinking",
				},
			},
			"comm-1": {
				ID: "comm-1", Facet: entry.Interaction, Grain: entry.Class, Type: entry.LedgerKindCognitivePattern,
				Text:   "面包房揉面讲究高水量面团与低温长时间发酵",
				Status: entry.Stable, Count: 4, Kinds: []string{"S1"}, Last: "2026-11-25",
				Origin: entry.Behavior,
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/persona-3", Day: "2026-11-25",
					Who: entry.WhoSelf, Role: "user", Quote: "面团水量要高，低温慢发最稳当",
					Authority: entry.AuthDirectSelfStatement,
				}},
			},
			"life-1": {
				ID: "life-1", Facet: entry.Persona, Grain: entry.Class, Type: "interests", Domain: entry.Life,
				Text:   "业余偏好占位兴趣甲和周末占位活动乙",
				Status: entry.Stable, Count: 2, Kinds: []string{"S1"}, Last: "2026-11-24",
				Origin: entry.Behavior,
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/persona-4", Day: "2026-11-24",
					Who: entry.WhoSelf, Role: "user", Quote: "周末一般做占位活动乙，平时做占位兴趣甲",
					Authority: entry.AuthDirectSelfStatement,
				}},
			},
			"lg-1-backing": {
				ID: "lg-1-backing", Facet: entry.Interaction, Grain: entry.Action, Type: "guardrail",
				Text: "花圃没浇透水时不撒颗粒肥", Status: entry.Candidate, Count: 1, Last: "2026-11-28",
				Origin: entry.Behavior, LedgerRef: "lg-1",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/persona-5", Day: "2026-11-28",
					Who: entry.WhoSelf, Role: "user", Quote: "没浇透水时花圃里别撒颗粒肥",
				}},
			},
			// 3. Single high-confidence direct self-statement (Count=1, Candidate, Reach=one_off):
			// MUST NOT be killed by IsUnreliableOneOff, MUST land in proposed (not confirmed).
			"oneoff-self": {
				ID: "oneoff-self", Facet: entry.Persona, Grain: entry.Action, Type: "values",
				Text:   "温室番茄清晨先打顶再浇水",
				Status: entry.Candidate, Count: 1, Last: "2026-11-29",
				Origin:   entry.Behavior,
				Leverage: &entry.Leverage{Reach: entry.ReachOneOff, Horizon: entry.HorizonMonths},
				Evidence: []entry.Evidence{{
					Source: entry.SrcAgent, Ref: "agents/host-a/ses-2", Day: "2026-11-29",
					Who: entry.WhoSelf, Role: "user", Quote: "温室番茄清晨先打顶再浇水，雷打不动",
					SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
				}},
			},
			// 4. Low-confidence sighting: MUST be filtered out.
			"low-conf": {
				ID: "low-conf", Facet: entry.Persona, Grain: entry.Action, Type: "values",
				Text:   "低置信误抽条目",
				Status: entry.Stable, Count: 1, Last: "2026-11-28",
				Flags:  []string{entry.FlagLowConfidence},
				Origin: entry.Behavior,
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/persona-1", Day: "2026-11-28",
					Who: entry.WhoSelf, Role: "user", Quote: "低置信原话",
					SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
				}},
			},
			// 5. Untrusted dispatched agent hallucination: MUST be filtered out.
			"dispatched-halluc": {
				ID: "dispatched-halluc", Facet: entry.Persona, Grain: entry.Class, Type: "role",
				Text:   "用户担任占位岗位乙总负责人",
				Status: entry.Stable, Count: 5, Last: "2026-11-28",
				Origin: entry.Behavior,
				Evidence: []entry.Evidence{{
					Source: entry.SrcAgent, Ref: "agents/host-a/ses-9", Day: "2026-11-28",
					Who: entry.WhoSelf, Role: "user", Quote: "占位模板",
					SessionClass: entry.SessionDispatchedTask, Authority: entry.AuthAutomatedDispatch,
				}},
			},
			// 6. Ops runbook & ordinary AI collaboration rule: MUST NOT enter portrait or BioOverview.
			"ops-rule": {
				ID: "ops-rule", Facet: entry.Tools, Grain: entry.Class,
				Text:   "图书目录每晚的定时任务归档前先备份配置",
				Status: entry.Stable, Count: 8, Last: "2026-11-29",
				Origin: entry.Behavior, MemoryClass: entry.ClassOpsRunbook,
			},
			"collab-rule": {
				ID: "collab-rule", Facet: entry.Interaction, Grain: entry.Class, Type: "rule",
				Text:   "不要擅自修改花圃的嫁接标签，温室每十分钟喷一次雾",
				Status: entry.Stable, Count: 6, Last: "2026-11-29",
				Origin: entry.Behavior,
			},
			// 7. Sensitive 4 dimensions: strictly isolated from general dims, BioOverview, and model prompt.
			"sens-emo": {
				ID: "sens-emo", Facet: entry.Persona, Grain: entry.Class,
				Text:   "连续三天赶摘苹果后容易出现情绪耗竭",
				Status: entry.Stable, Count: 2, Last: "2026-11-26",
				Origin:     entry.Behavior,
				Categories: []entry.Category{{Name: entry.CatEmotion, By: entry.ByModel}},
			},
			"sens-rel": {
				ID: "sens-rel", Facet: entry.Persona, Grain: entry.Class,
				Text:   "周末与占位亲友去果园摘梨",
				Status: entry.Stable, Count: 2, Last: "2026-11-25",
				Origin:     entry.Behavior,
				Categories: []entry.Category{{Name: entry.CatRelationships, By: entry.ByModel}},
			},
			"sens-health": {
				ID: "sens-health", Facet: entry.Persona, Grain: entry.Class,
				Text:   "近期体检提示占位健康事项，正在规律复查并调整作息",
				Status: entry.Stable, Count: 2, Last: "2026-11-27",
				Origin:      entry.Behavior,
				OriginSpace: "health",
				Categories:  []entry.Category{{Name: entry.CatHealth, By: entry.ByModel}},
			},
			"sens-fin": {
				ID: "sens-fin", Facet: entry.Persona, Grain: entry.Class,
				Text:   "每月按占位计划存一笔",
				Status: entry.Stable, Count: 2, Last: "2026-11-24",
				Origin:     entry.Behavior,
				Categories: []entry.Category{{Name: entry.CatFinance, By: entry.ByModel}},
			},
			// 8. Hypothesis seed: MUST stay proposed.
			"seed-hyp": {
				ID: "seed-hyp", Facet: entry.Persona, Grain: entry.Class, Type: "thinking",
				Text:   "果酱在糖度未测准前暂缓封罐装箱",
				Status: entry.Candidate, Count: 1, Last: "2026-11-20",
				Origin:     entry.Seed,
				TrustLevel: entry.SeedTrustHypothesis,
				Seed:       &entry.SeedInfo{Source: "legacy", ID: "S-1", Kind: "fact", Text: "果酱在糖度未测准前暂缓封罐装箱"},
			},
		},
	}
}

func TestBuildTenDimensionsStrictSeparationAndOneOffSelfStatement(t *testing.T) {
	now := time.Date(2026, 11, 30, 8, 30, 0, 0, time.UTC)
	st := syntheticPortraitState()

	ledgerItems := []entry.ResidentLedgerItem{
		{
			ID: "lg-1", Kind: entry.LedgerKindGuardrail, Status: entry.LedgerStatusActive,
			Text: "未把花圃浇透水时不要撒颗粒肥", GuardrailExempt: true,
			EvidenceCount: 2, LastEvidenceAt: "2026-11-28",
			CoveredIDs: []string{"lg-1-backing"},
		},
		{
			// Ordinary collaboration rule from ledger must NOT enter portrait.json.
			ID: "lr-1", Kind: entry.LedgerKindRule, Status: entry.LedgerStatusHard,
			Text: "整理图书角前必须跑完占位 CI 门禁", EvidenceCount: 5, LastEvidenceAt: "2026-11-29",
		},
	}

	p := Build(st, BuildOptions{Now: now, Lang: "zh-Hans", DataThrough: "2026-11-29", LedgerItems: ledgerItems})

	// 1. All 10 canonical dimensions present in fixed order.
	if len(p.Sections) != 10 {
		t.Fatalf("sections = %d, want 10", len(p.Sections))
	}
	for i, dim := range entry.PortraitDimensions {
		if p.Sections[i].Dimension != dim {
			t.Fatalf("section[%d] = %s, want %s", i, p.Sections[i].Dimension, dim)
		}
	}
	if p.Day != "2026-11-30" || p.DataThrough != "2026-11-29" {
		t.Fatalf("day=%q data_through=%q", p.Day, p.DataThrough)
	}

	// 2. Guardrails are pinned, GuardrailExempt=true, and carry 0 sensitive categories.
	gSec, ok := p.Section(entry.PortraitDimGuardrails)
	if !ok || len(gSec.Claims) != 2 {
		t.Fatalf("guardrails = %+v, want 2 claims", gSec)
	}
	for _, cl := range gSec.Claims {
		if !cl.GuardrailExempt || len(cl.Categories) != 0 {
			t.Errorf("guardrail %+v must be GuardrailExempt=true and Categories=nil", cl)
		}
	}

	// 3. General 5 dimensions each populated and carry 0 sensitive categories.
	for _, dim := range GeneralDims {
		sec, ok := p.Section(dim)
		if !ok || len(sec.Claims) == 0 {
			t.Fatalf("general dim %s should be populated", dim)
		}
		for _, cl := range sec.Claims {
			if len(cl.Categories) != 0 || cl.GuardrailExempt {
				t.Errorf("general claim %+v leaked sensitive categories or guardrail flag", cl)
			}
		}
	}

	// 4. Sensitive 4 dimensions each populated with exact categories and strictly excluded from BioOverview.
	wantSensCat := map[string]string{
		entry.PortraitDimEmotionStress:       entry.CatEmotion,
		entry.PortraitDimRelationshipsFamily: entry.CatRelationships,
		entry.PortraitDimHealthLifestyle:     entry.CatHealth,
		entry.PortraitDimFinanceLegal:        entry.CatFinance,
	}
	for dim, wantCat := range wantSensCat {
		sec, ok := p.Section(dim)
		if !ok || len(sec.Claims) != 1 {
			t.Fatalf("sensitive dim %s = %+v, want 1 claim", dim, sec)
		}
		if !slices.Contains(sec.Claims[0].Categories, wantCat) || sec.Claims[0].GuardrailExempt {
			t.Errorf("sensitive dim %s claim %+v missing category %s", dim, sec.Claims[0], wantCat)
		}
	}

	// 5. BioOverview is 100% "who I am": zero sensitive facts, zero ops/collab rules, zero unconfirmed proposed clues, zero hallucinations.
	if p.BioOverview == "" {
		t.Fatal("BioOverview should be non-empty")
	}
	for _, forbidden := range []string{
		"情绪耗竭", "占位亲友", "占位健康事项", "占位计划",
		"图书目录", "定时任务", "擅自修改花圃", "CI 门禁",
		"低置信误抽", "占位岗位乙总负责人",
		"清晨先打顶再浇水", "暂缓封罐装箱",
	} {
		if strings.Contains(p.BioOverview, forbidden) {
			t.Errorf("BioOverview leaked forbidden content %q: %s", forbidden, p.BioOverview)
		}
	}

	// 6. Single high-confidence AuthDirectSelfStatement survived IsUnreliableOneOff and entered status="proposed".
	foundOneOff := false
	foundSeedHyp := false
	for _, cl := range p.PendingClaims() {
		if strings.Contains(cl.Text, "清晨先打顶") {
			foundOneOff = true
			if cl.Status != entry.PortraitStatusProposed || cl.SourceKind != SourceSelfStatement || cl.Confidence != ConfidenceHigh {
				t.Errorf("one-off self statement has unexpected metadata: %+v", cl)
			}
		}
		if strings.Contains(cl.Text, "暂缓封罐装箱") {
			foundSeedHyp = true
			if cl.SourceKind != SourceSeedHypothesis {
				t.Errorf("seed hypothesis has unexpected source_kind: %+v", cl)
			}
		}
	}
	if !foundOneOff {
		t.Fatal("single high-confidence AuthDirectSelfStatement was dropped instead of entering proposed")
	}
	if !foundSeedHyp {
		t.Fatal("hypothesis seed missing from proposed claims")
	}

	// 7. ConfirmAllHighConfidenceSelfStatements confirms high-confidence self-statement but leaves hypothesis seed proposed.
	nConfirmed := p.ConfirmAllHighConfidenceSelfStatements("2026-11-30T09:00:00Z")
	if nConfirmed != 1 {
		t.Fatalf("confirmed = %d, want 1", nConfirmed)
	}
	for _, cl := range p.PendingClaims() {
		if strings.Contains(cl.Text, "清晨先打顶") {
			t.Error("high-confidence self statement still pending after confirmation")
		}
	}

	// 8. ExportView strictly matches Stage 0 frozen contract.
	view := p.ExportView()
	if view.BioOverview != p.BioOverview || view.DataThrough != "2026-11-29" || len(view.Claims) == 0 {
		t.Fatalf("ExportView mismatch: %+v", view)
	}
	for _, ec := range view.Claims {
		if ec.Dimension == entry.PortraitDimGuardrails {
			if !ec.GuardrailExempt || len(ec.Categories) != 0 {
				t.Errorf("ExportView guardrail invariant broken: %+v", ec)
			}
		} else if entry.IsSensitivePortraitDim(ec.Dimension) {
			if ec.GuardrailExempt || len(ec.Categories) == 0 {
				t.Errorf("ExportView sensitive dim invariant broken: %+v", ec)
			}
		} else {
			if ec.GuardrailExempt || len(ec.Categories) != 0 {
				t.Errorf("ExportView general dim invariant broken: %+v", ec)
			}
		}
	}
}

func TestSynthIsolatesSensitiveAndGuardsScriptContamination(t *testing.T) {
	st := syntheticPortraitState()
	now := func() time.Time { return time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC) }

	t.Run("retry cleans stray cyrillic and never sends sensitive dims", func(t *testing.T) {
		dir := t.TempDir()
		fm := &seqModel{
			resps: []string{
				// Attempt 1: stray Cyrillic contamination ("област").
				`{"bio_overview":"用户是占位岗位甲，在果园област嫁接中注重砧木粗细。","dimension_summaries":{"identity_stage":"负责占位模块演进。"}}`,
				// Attempt 2 (retry): clean Chinese.
				`{"bio_overview":"用户是一位负责占位模块演进的占位岗位甲。苹果园长期挂果靠深翻土壤与轮施基肥，果树嫁接时注重砧木粗细与接穗芽眼。面包房揉面讲究高水量面团与低温长时间发酵，业余偏好占位兴趣甲与占位活动乙。","dimension_summaries":{"identity_stage":"负责占位模块演进。","values_beliefs":"苹果园长期挂果靠深翻土壤与轮施基肥。"}}`,
			},
		}
		p, err := Refresh(context.Background(), st, dir, RefreshOptions{Model: fm, Lang: "zh-Hans", Now: now})
		if err != nil {
			t.Fatal(err)
		}
		if fm.calls != 2 {
			t.Fatalf("expected 2 model calls (1 contaminated + 1 clean retry), got %d", fm.calls)
		}
		if p.Mode != ModeModel || p.ScriptContaminated != 1 {
			t.Fatalf("mode=%s script_contaminated=%d", p.Mode, p.ScriptContaminated)
		}
		if norm.HasScriptContamination(p.BioOverview, "zh-Hans") {
			t.Fatalf("BioOverview still contaminated: %s", p.BioOverview)
		}
		// Verify NONE of the sensitive 4 dimensions ever entered ANY model prompt!
		for i, req := range fm.reqs {
			for _, secret := range []string{"情绪耗竭", "占位亲友", "占位健康事项", "占位计划", "清晨先打顶", "图书目录", "擅自修改花圃"} {
				if strings.Contains(req.User, secret) {
					t.Errorf("request[%d] leaked %q into BioOverview synth prompt: %s", i, secret, req.User)
				}
			}
		}
		if !strings.Contains(fm.reqs[1].User, "retry_notice") {
			t.Errorf("retry request missing retry_notice: %s", fm.reqs[1].User)
		}
	})

	t.Run("persistent contamination falls back deterministically", func(t *testing.T) {
		dir := t.TempDir()
		fm := &seqModel{
			resps: []string{
				`{"bio_overview":"梨树枝条област修剪得很整齐。","dimension_summaries":{}}`,
				`{"bio_overview":"苹果园привет每年深翻一次。","dimension_summaries":{}}`,
			},
		}
		p, err := Refresh(context.Background(), st, dir, RefreshOptions{Model: fm, Lang: "zh-Hans", Now: now})
		if err != nil {
			t.Fatal(err)
		}
		if fm.calls != 2 || p.Mode != ModeDeterministic || p.ScriptContaminated != 2 {
			t.Fatalf("calls=%d mode=%s contaminated=%d", fm.calls, p.Mode, p.ScriptContaminated)
		}
		if norm.HasScriptContamination(p.BioOverview, "zh-Hans") || p.BioOverview == "" {
			t.Fatalf("deterministic fallback BioOverview invalid: %q", p.BioOverview)
		}
	})

	t.Run("ops rule bleed in model BioOverview is rejected", func(t *testing.T) {
		dir := t.TempDir()
		fm := &seqModel{
			resps: []string{
				`{"bio_overview":"用户要求图书目录的定时任务归档前先备份配置，不要擅自修改花圃的嫁接标签。","dimension_summaries":{}}`,
				`{"bio_overview":"用户要求先运行 git rebase 并触发 CI 门禁。","dimension_summaries":{}}`,
			},
		}
		p, err := Refresh(context.Background(), st, dir, RefreshOptions{Model: fm, Lang: "zh-Hans", Now: now})
		if err != nil {
			t.Fatal(err)
		}
		if p.Mode != ModeDeterministic || strings.Contains(p.BioOverview, "定时任务") || strings.Contains(p.BioOverview, "CI 门禁") {
			t.Fatalf("ops bleed was not blocked: mode=%s bio=%q", p.Mode, p.BioOverview)
		}
	})
}

func TestPersistenceSmoothInitAtomicSaveAndUserDecisions(t *testing.T) {
	dir := t.TempDir()

	// Missing portrait.json initializes smoothly with 10 empty dimensions and no error.
	initP, err := Load(dir)
	if err != nil {
		t.Fatalf("Load on missing file returned error: %v", err)
	}
	if len(initP.Sections) != 10 || initP.ConfirmedCount != 0 {
		t.Fatalf("unexpected initialized portrait: %+v", initP)
	}

	st := syntheticPortraitState()
	now := func() time.Time { return time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC) }
	p, err := Refresh(context.Background(), st, dir, RefreshOptions{Lang: "zh-Hans", Now: now, SkipModel: true})
	if err != nil {
		t.Fatal(err)
	}

	// Edit one claim and reject another; verify Save + Load + Refresh preserves both T0 decisions.
	var editID, rejectID string
	for _, cl := range p.AllClaims() {
		if strings.Contains(cl.Text, "占位兴趣甲") {
			editID = cl.ID
		}
		if strings.Contains(cl.Text, "清晨先打顶") {
			rejectID = cl.ID
		}
	}
	if editID == "" || rejectID == "" {
		t.Fatalf("missing test claims edit=%q reject=%q", editID, rejectID)
	}
	if !p.EditClaim(editID, "业余偏好占位兴趣甲与占位活动乙（用户修订）", "2026-11-30T10:05:00Z") {
		t.Fatal("EditClaim failed")
	}
	if !p.RejectClaim(rejectID, "2026-11-30T10:06:00Z") {
		t.Fatal("RejectClaim failed")
	}
	if err := Save(dir, p); err != nil {
		t.Fatal(err)
	}

	// Reload from disk and verify JSON file exists cleanly.
	loaded, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(loaded)
	if err != nil || !strings.Contains(string(raw), "用户修订") {
		t.Fatalf("reloaded portrait missing user edit: %v", err)
	}
	if filepath.Base(filepath.Join(dir, FileName)) != FileName {
		t.Fatal("unexpected file name")
	}

	// Force rebuild: user edit and rejection MUST survive.
	rebuilt, err := Refresh(context.Background(), st, dir, RefreshOptions{Lang: "zh-Hans", Now: now, SkipModel: true, Force: true})
	if err != nil {
		t.Fatal(err)
	}
	view := rebuilt.ExportView()
	foundEdited := false
	for _, ec := range view.Claims {
		if ec.ID == rejectID {
			t.Errorf("rejected claim %s leaked into ExportView", rejectID)
		}
		if ec.ID == editID && ec.Text == "业余偏好占位兴趣甲与占位活动乙（用户修订）" {
			foundEdited = true
		}
	}
	if !foundEdited {
		t.Fatal("user-edited claim text did not survive Refresh")
	}
}

func TestBuildSkipsTier1NonHotProposedLedgerItems(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	p := Build(st, BuildOptions{
		Now:         now,
		Lang:        "en",
		DataThrough: "2026-12-12",
		LedgerItems: []entry.ResidentLedgerItem{
			{
				ID:                   "lg-tier1-proposed",
				Kind:                 entry.LedgerKindGuardrail,
				Scope:                "global",
				Text:                 "Do not equate quiet copper-loom sensors with idle kilns.",
				Status:               entry.LedgerStatusProposed,
				StandingDisqualified: true,
				RecallQualified:      true,
				VisibilityTier:       1,
				HotSlotEligible:      false,
				LastEvidenceAt:       "2026-12-10",
			},
			{
				ID:              "lg-band0-hot",
				Kind:            entry.LedgerKindGuardrail,
				Scope:           "global",
				Text:            "Do not treat amber-kiln preheat pause as completion.",
				Status:          entry.LedgerStatusProposed,
				VisibilityTier:  1,
				HotSlotEligible: true,
				LastEvidenceAt:  "2026-12-11",
			},
			{
				ID:             "lg-active-guard",
				Kind:           entry.LedgerKindGuardrail,
				Scope:          "global",
				Text:           "Do not assume dry glaze dust means the batch is cured.",
				Status:         entry.LedgerStatusActive,
				LastEvidenceAt: "2026-12-09",
			},
		},
	})
	var texts []string
	for _, cl := range p.AllClaims() {
		texts = append(texts, cl.Text)
	}
	joined := strings.Join(texts, "\n")
	if strings.Contains(joined, "quiet copper-loom sensors") {
		t.Fatalf("non-hot Tier 1 proposed guardrail leaked into portrait: %v", texts)
	}
	if !strings.Contains(joined, "amber-kiln preheat pause") {
		t.Errorf("Band 0 hot-slot guardrail missing from portrait: %v", texts)
	}
	if !strings.Contains(joined, "dry glaze dust") {
		t.Errorf("confirmed active guardrail missing from portrait: %v", texts)
	}
}
