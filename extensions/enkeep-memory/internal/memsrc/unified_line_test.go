package memsrc

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func synthUnifiedFixture() (*store.State, []Extra) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	st.Entries["g-global"] = &entry.Entry{
		ID:        "g-global",
		Facet:     entry.Interaction,
		Status:    entry.Stable,
		Origin:    entry.SelfReport,
		Text:      "浇水前先核对湿度计读数",
		Choice:    "浇水前先核对湿度计读数",
		Situation: "晴天午后巡检花房时",
		Exception: "刚移栽超过七十个字说明仍然完整的幼苗育苗盘在移栽后的前三天必须按单独喷雾表执行并且不能省略这一条例外说明",
		Count:     2,
		First:     "2026-11-01",
		Last:      "2026-11-20",
		Scopes:    []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAbout,
			Ref:    "about/garden-log",
			Day:    "2026-11-01",
			N:      1,
		}, {
			Source: entry.SrcAbout,
			Ref:    "about/garden-log-2",
			Day:    "2026-11-20",
			N:      1,
		}},
	}
	st.Entries["g-unstated"] = &entry.Entry{
		ID:        "g-unstated",
		Facet:     entry.Workflow,
		Status:    entry.Stable,
		Origin:    entry.Behavior,
		Text:      "浇水前先核对湿度计读数",
		Choice:    "浇水前先核对湿度计读数",
		Situation: "温室北翼换盆后",
		Count:     3,
		First:     "2026-11-05",
		Last:      "2026-11-22",
		Scopes:    []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/garden-north",
			Day:          "2026-11-22",
			N:            1,
			Space:        "garden",
			Workspace:    "north-wing",
			SessionClass: entry.SessionCodingAgent,
		}},
	}
	st.Entries["lib-unstated"] = &entry.Entry{
		ID:        "lib-unstated",
		Facet:     entry.Interaction,
		Status:    entry.Stable,
		Origin:    entry.Behavior,
		Text:      "借阅登记簿按索书号升序整理",
		Choice:    "借阅登记簿按索书号升序整理",
		Situation: "每晚闭馆前整理柜台时",
		Exception: "古籍特藏柜单独登记",
		Count:     3,
		First:     "2026-11-02",
		Last:      "2026-11-25",
		Scopes:    []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/lib-desk",
			Day:          "2026-11-25",
			N:            1,
			Space:        "library",
			Workspace:    "east-wing",
			SessionClass: entry.SessionCodingAgent,
		}},
	}

	extras := []Extra{{
		LedgerItems: []entry.ResidentLedgerItem{{
			// Active rule listed BEFORE the Hard rule with identical body in the same BucketContract lane.
			ID:             "lr-g-active",
			Kind:           entry.LedgerKindRule,
			Scope:          "global",
			Polarity:       "check",
			Text:           "浇水前先核对湿度计读数",
			Status:         entry.LedgerStatusActive,
			Origin:         "user_authored",
			EvidenceCount:  3,
			CoveredIDs:     []string{"g-unstated"},
			LastEvidenceAt: "2026-11-22",
			UserEdited:     true,
		}, {
			ID:             "lr-g-hard",
			Kind:           entry.LedgerKindRule,
			Scope:          "global",
			Polarity:       "check",
			Text:           "浇水前先核对湿度计读数",
			Exception:      st.Entries["g-global"].Exception,
			Status:         entry.LedgerStatusHard,
			Origin:         "user_authored",
			EvidenceCount:  2,
			CoveredIDs:     []string{"g-global"},
			LastEvidenceAt: "2026-11-20",
			UserEdited:     true,
		}, {
			ID:             "lr-lib-1",
			Kind:           entry.LedgerKindRule,
			Scope:          "global",
			Polarity:       "check",
			Text:           "借阅登记簿按索书号升序整理",
			CompactText:    "",
			Exception:      "古籍特藏柜单独登记",
			Status:         entry.LedgerStatusHard,
			Origin:         "user_authored",
			EvidenceCount:  3,
			CoveredIDs:     []string{"lib-unstated"},
			LastEvidenceAt: "2026-11-25",
			UserEdited:     true,
		}},
	}}
	return st, extras
}

// TestUnifiedLineOffByteIdentical verifies internal switch-default consistency
// (explicit UnifiedLine: false matches zero-value CompileOptions and Params).
// Byte-identical preservation of the off-mode path against the pre-change
// baseline is guaranteed by the unmodified existing replay and exit tests
// passing unchanged.
func TestUnifiedLineOffByteIdentical(t *testing.T) {
	ClearPagePoolCache()
	st, extras := synthUnifiedFixture()

	legacyCands, legacyTraces := CompileResident(st, extras, ResidentBytes)
	offCands, offTraces := CompileResidentWithOptions(st, extras, ResidentBytes, CompileOptions{
		UnifiedLine: false,
	})
	lb, _ := json.Marshal(legacyCands)
	ob, _ := json.Marshal(offCands)
	if string(lb) != string(ob) {
		t.Fatalf("off-mode CompileResidentWithOptions differs from default:\ndefault=%s\noff=%s", lb, ob)
	}
	ltb, _ := json.Marshal(legacyTraces)
	otb, _ := json.Marshal(offTraces)
	if string(ltb) != string(otb) {
		t.Fatalf("off-mode traces differ from default:\ndefault=%s\noff=%s", ltb, otb)
	}

	ClearPagePoolCache()
	pLegacy, _, err := PageWithContext(context.Background(), st, nil, extras, Params{Limit: 50, AsOfDay: "2026-12-01"})
	if err != nil {
		t.Fatalf("default Page: %v", err)
	}
	ClearPagePoolCache()
	pOff, _, err := PageWithContext(context.Background(), st, nil, extras, Params{Limit: 50, AsOfDay: "2026-12-01", UnifiedLine: false})
	if err != nil {
		t.Fatalf("off Page: %v", err)
	}
	plb, _ := json.Marshal(pLegacy)
	pob, _ := json.Marshal(pOff)
	if string(plb) != string(pob) {
		t.Fatalf("off-mode Page differs from default:\ndefault=%s\noff=%s", plb, pob)
	}
}

func TestUnifiedLineOnFormattingMergeAndAudit(t *testing.T) {
	ClearPagePoolCache()
	st, extras := synthUnifiedFixture()
	longExc := st.Entries["g-global"].Exception

	var audit exitline.AuditStats
	cands, _ := CompileResidentWithOptions(st, extras, MaxResidentBytes, CompileOptions{
		AsOfDay:          "2026-12-01",
		UnifiedLine:      true,
		UnifiedLineAudit: &audit,
	})
	if audit.Total == 0 || audit.Emitted == 0 {
		t.Fatalf("expected non-empty unified audit stats, got %+v", audit)
	}

	var foundGarden Candidate
	var foundLib string
	gardenCount := 0
	for _, c := range cands {
		if strings.Contains(c.Text, "浇水前先核对湿度计读数") {
			foundGarden = c
			gardenCount++
		}
		if strings.Contains(c.Text, "借阅登记簿按索书号升序整理") {
			foundLib = c.Text
		}
	}
	// Same-bucket active + hard rules merge into ONE line, Hard wins primary and keeps [硬],
	// unlimited member suppresses citation tail, differing conditions stay side-by-side, and
	// the >60-rune exception is never truncated.
	if gardenCount != 1 || foundGarden.Text == "" {
		t.Fatalf("expected 1 merged garden line in unified standing, got count=%d cands=%+v", gardenCount, cands)
	}
	if !foundGarden.Hard || !strings.HasPrefix(foundGarden.Text, HardTag) {
		t.Fatalf("expected Hard rule to win primary and keep [硬] prefix, got %+v", foundGarden)
	}
	if audit.MergedGroups < 1 {
		t.Fatalf("expected MergedGroups >= 1, got %+v", audit)
	}
	if !strings.Contains(foundGarden.Text, longExc) {
		t.Fatalf("long exception was truncated or dropped in unified mode: %q", foundGarden.Text)
	}
	if !strings.Contains(foundGarden.Text, "晴天午后巡检花房时") || !strings.Contains(foundGarden.Text, "温室北翼换盆后") {
		t.Fatalf("expected both differing conditions preserved side-by-side: %q", foundGarden.Text)
	}
	if strings.Contains(foundGarden.Text, "〔出自") {
		t.Fatalf("merged line with unlimited member must not carry citation tail: %q", foundGarden.Text)
	}
	// Unstated ledger rule backed by east-wing entry carries full text, exception, and citation tail at the end.
	if foundLib == "" {
		t.Fatalf("expected library ledger rule in unified standing, got %+v", cands)
	}
	if !strings.Contains(foundLib, "古籍特藏柜单独登记") || !strings.Contains(foundLib, "〔出自") || !strings.HasSuffix(foundLib, "〕") {
		t.Fatalf("expected full exception and trailing citation on unstated ledger rule: %q", foundLib)
	}
}

func TestUnifiedLineMergeRespectsBucketLaneAndStrongestIdentity(t *testing.T) {
	body := "烘烤前先校对烤炉温度探头"
	cands := []Candidate{
		// Same BucketContract lane: normal listed first, Hard listed second -> Hard must win primary.
		{ID: "c-normal", Bucket: BucketContract, Text: "[契]" + body, Hard: false},
		{ID: "c-hard", Bucket: BucketContract, Text: HardTag + body, Hard: true},
		// Different BucketGuardrail lane with identical body -> must NOT merge with BucketContract.
		{ID: "g-same", Bucket: BucketGuardrail, Text: GuardrailTag + body, GuardrailExempt: true},
	}
	items := map[string]exitline.Item{
		itemLaneKey("c-normal", BucketContract): {
			ID:       "c-normal",
			Lane:     BucketContract,
			Identity: candidateIdentity(cands[0]),
			Prefix:   "[契]",
			Body:     body,
		},
		itemLaneKey("c-hard", BucketContract): {
			ID:       "c-hard",
			Lane:     BucketContract,
			Identity: candidateIdentity(cands[1]),
			Prefix:   HardTag,
			Body:     body,
		},
		itemLaneKey("g-same", BucketGuardrail): {
			ID:       "g-same",
			Lane:     BucketGuardrail,
			Identity: candidateIdentity(cands[2]),
			Prefix:   GuardrailTag,
			Body:     body,
		},
	}

	merged := mergeUnifiedCandidates(cands, items, CompileOptions{UnifiedLine: true}, "2026-12-01", func(entry.ExitTraceItem) {})
	if len(merged) != 2 {
		t.Fatalf("expected 1 merged contract + 1 separate guardrail = 2 candidates, got %d: %+v", len(merged), merged)
	}
	var gotContract, gotGuard bool
	for _, c := range merged {
		switch c.Bucket {
		case BucketContract:
			gotContract = true
			if c.ID != "c-hard" || !c.Hard || !strings.HasPrefix(c.Text, HardTag) {
				t.Fatalf("expected Hard candidate to win same-bucket merge and retain [硬], got %+v", c)
			}
		case BucketGuardrail:
			gotGuard = true
			if c.ID != "g-same" || !c.GuardrailExempt || !strings.HasPrefix(c.Text, GuardrailTag) {
				t.Fatalf("different bucket guardrail must stay separate, got %+v", c)
			}
		}
	}
	if !gotContract || !gotGuard {
		t.Fatalf("expected both contract (%v) and guardrail (%v) candidates", gotContract, gotGuard)
	}
}

func TestUnifiedLineTraceDropReasons(t *testing.T) {
	ClearPagePoolCache()

	// 1. Over-budget drop of a non-protected active rule must be recorded as ExitDispExcluded + ExitReasonLineOverBudget (never budget_full).
	stOver := &store.State{Entries: map[string]*entry.Entry{}}
	extrasOver := []Extra{{
		LedgerItems: []entry.ResidentLedgerItem{{
			ID:             "lr-active-over",
			Kind:           entry.LedgerKindRule,
			Scope:          "global",
			Polarity:       "check",
			Text:           "借阅登记簿按索书号升序整理并逐项核对借还签收记录",
			Exception:      "古籍特藏柜单独登记并附馆员复核签章",
			Status:         entry.LedgerStatusActive,
			Origin:         "user_authored",
			EvidenceCount:  3,
			LastEvidenceAt: "2026-11-25",
			UserEdited:     true,
		}},
	}}
	var overAudit exitline.AuditStats
	tightCands, tightTraces := CompileResidentWithOptions(stOver, extrasOver, ResidentBytes, CompileOptions{
		AsOfDay:            "2026-12-01",
		UnifiedLine:        true,
		UnifiedLineOptions: &exitline.Options{MaxBytes: 20},
		UnifiedLineAudit:   &overAudit,
	})
	if len(tightCands) != 0 || overAudit.OverBudgetDropped == 0 {
		t.Fatalf("expected over-budget active line dropped, got cands=%d audit=%+v", len(tightCands), overAudit)
	}
	if !slices.Equal(overAudit.OverBudgetOtherIDs, []string{"lr-active-over"}) {
		t.Fatalf("expected lr-active-over in OverBudgetOtherIDs, got %+v", overAudit.OverBudgetOtherIDs)
	}
	foundOverTrace := false
	for _, tr := range tightTraces {
		if tr.ID == "lr-active-over" {
			foundOverTrace = true
			if tr.Disposition != entry.ExitDispExcluded || tr.ExcludeReason != ExitReasonLineOverBudget {
				t.Fatalf("over-budget drop must use ExitDispExcluded + %q, got %+v", ExitReasonLineOverBudget, tr)
			}
			if tr.ExcludeReason == entry.ExitReasonBudgetFull {
				t.Fatalf("over-budget drop must never be labeled budget_full: %+v", tr)
			}
		}
	}
	if !foundOverTrace {
		t.Fatalf("expected trace record for over-budget lr-active-over, got traces=%+v", tightTraces)
	}

	// 2. Reading-hidden drops (expired & place_mismatch) must carry the exact reading HideReason with ExitDispExcluded.
	stHide := &store.State{Entries: map[string]*entry.Entry{
		"e-expired": {
			ID:     "e-expired",
			Facet:  entry.Interaction,
			Status: entry.Stable,
			Origin: entry.SelfReport,
			Text:   "花展期间每日中午增开通风天窗",
			Choice: "花展期间每日中午增开通风天窗",
			Count:  2,
			First:  "2026-11-01",
			Last:   "2026-11-10",
			Vt:     &entry.ValidTime{F: "2026-11-01", T: "2026-11-15"},
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAbout,
				Ref:    "about/flower-show",
				Day:    "2026-11-01",
				N:      1,
			}},
		},
		"e-scoped": {
			ID:     "e-scoped",
			Facet:  entry.Interaction,
			Status: entry.Stable,
			Origin: entry.SelfReport,
			Text:   "南区果园采收前先核对果筐编号",
			Choice: "南区果园采收前先核对果筐编号",
			Count:  2,
			First:  "2026-11-05",
			Last:   "2026-11-12",
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "orchard-south"}},
			Evidence: []entry.Evidence{{
				Source:    entry.SrcAbout,
				Ref:       "about/orchard-south",
				Day:       "2026-11-05",
				Workspace: "orchard-south",
				N:         1,
			}},
		},
	}}
	extrasHide := []Extra{{
		LedgerItems: []entry.ResidentLedgerItem{
			{
				ID:             "lr-expired",
				Kind:           entry.LedgerKindRule,
				Scope:          "global",
				Polarity:       "check",
				Text:           "花展期间每日中午增开通风天窗",
				Status:         entry.LedgerStatusHard,
				Origin:         "user_authored",
				EvidenceCount:  2,
				CoveredIDs:     []string{"e-expired"},
				LastEvidenceAt: "2026-11-10",
				UserEdited:     true,
			},
			{
				ID:             "lr-scoped",
				Kind:           entry.LedgerKindRule,
				Scope:          "global",
				Polarity:       "check",
				Text:           "南区果园采收前先核对果筐编号",
				Status:         entry.LedgerStatusHard,
				Origin:         "user_authored",
				EvidenceCount:  2,
				CoveredIDs:     []string{"e-scoped"},
				LastEvidenceAt: "2026-11-12",
				UserEdited:     true,
			},
		},
	}}

	var hideAudit exitline.AuditStats
	hideCands, hideTraces := CompileResidentWithOptions(stHide, extrasHide, ResidentBytes, CompileOptions{
		AsOfDay:     "2026-12-01",
		UnifiedLine: true,
		UnifiedLineOptions: &exitline.Options{
			Now: "2026-12-01",
			Session: &settle.SessionFacts{
				Place: settle.Place{System: settle.SystemPersona, Space: "library", Project: "catalog-room"},
				Actor: settle.ActorWorker,
				Now:   "2026-12-01",
			},
		},
		UnifiedLineAudit: &hideAudit,
	})
	if len(hideCands) != 0 || hideAudit.Hidden < 2 {
		t.Fatalf("expected expired and place_mismatch rules hidden, got cands=%+v audit=%+v", hideCands, hideAudit)
	}
	byID := make(map[string]entry.ExitTraceItem, len(hideTraces))
	for _, tr := range hideTraces {
		byID[tr.ID] = tr
	}
	if tr, ok := byID["lr-expired"]; !ok || tr.Disposition != entry.ExitDispExcluded || tr.ExcludeReason != entry.ExitReasonApplicabilityExpired {
		t.Fatalf("expected lr-expired trace Excluded/%q, got ok=%v tr=%+v", entry.ExitReasonApplicabilityExpired, ok, tr)
	}
	if tr, ok := byID["lr-scoped"]; !ok || tr.Disposition != entry.ExitDispExcluded || tr.ExcludeReason != entry.ExitReasonPlaceMismatch {
		t.Fatalf("expected lr-scoped trace Excluded/%q, got ok=%v tr=%+v", entry.ExitReasonPlaceMismatch, ok, tr)
	}

	// 3. Verify every exitline/settle drop reason maps cleanly into entry.ExitReason*.
	reasonMap := map[string]string{
		exitline.DropOverBudget:           entry.ExitReasonLineOverBudget,
		exitline.DropEmptyBody:            entry.ExitReasonEmptyBody,
		string(settle.HideExpired):        entry.ExitReasonApplicabilityExpired,
		string(settle.HidePlaceMismatch):  entry.ExitReasonPlaceMismatch,
		string(settle.HidePlaceCorrected): entry.ExitReasonPlaceCorrected,
		string(settle.HideActorMismatch):  entry.ExitReasonActorMismatch,
		string(settle.HideActorCorrected): entry.ExitReasonActorCorrected,
		string(settle.HideUserRejected):   entry.ExitReasonNoGroupUserRejected,
		exitline.DropNoSend:               entry.ExitReasonApplicabilityNoSend,
		"unknown_future_reason":           entry.ExitReasonApplicabilityNoSend,
	}
	for in, want := range reasonMap {
		if got := mapUnifiedDropReason(in); got != want {
			t.Fatalf("mapUnifiedDropReason(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestUnifiedLineLedgerRawPolesWithSemicolonAndStrippedScope(t *testing.T) {
	ClearPagePoolCache()
	st := &store.State{Entries: map[string]*entry.Entry{}}
	poles := []entry.LedgerPole{
		{When: "清汤", Choice: "先撇浮油；再留半指缝"},
		{When: "浓汤", Choice: "转最小火；盖严保温"},
	}
	extras := []Extra{{
		LedgerItems: []entry.ResidentLedgerItem{
			{
				ID:             "lr-semi-standing",
				Kind:           entry.LedgerKindRule,
				Scope:          "global",
				Polarity:       "check",
				Text:           "炖汤转小火后按汤型处理锅盖",
				CompactText:    "炖汤按汤型控盖",
				Poles:          poles,
				Status:         entry.LedgerStatusHard,
				Origin:         "user_authored",
				EvidenceCount:  2,
				LastEvidenceAt: "2026-11-20",
				UserEdited:     true,
			},
			{
				ID:             "lr-semi-scoped",
				Kind:           entry.LedgerKindRule,
				Scope:          "project:orchard-east",
				Polarity:       "check",
				Text:           "果园育苗期按天气调整棚盖",
				CompactText:    "育苗期按天气控盖",
				Poles:          poles,
				Status:         entry.LedgerStatusHard,
				Origin:         "user_authored",
				EvidenceCount:  2,
				LastEvidenceAt: "2026-11-21",
				UserEdited:     true,
			},
		},
	}}

	// Global standing rule carries raw structured Poles with embedded semicolons intact.
	cands, _ := CompileResidentWithOptions(st, extras, MaxResidentBytes, CompileOptions{
		AsOfDay:     "2026-12-01",
		UnifiedLine: true,
	})
	if len(cands) != 1 || cands[0].ID != "lr-semi-standing" {
		t.Fatalf("expected 1 global standing candidate lr-semi-standing, got %d: %+v", len(cands), cands)
	}
	wantPoles := "清汤时→先撇浮油；再留半指缝；浓汤时→转最小火；盖严保温"
	if !strings.Contains(cands[0].Text, wantPoles) {
		t.Fatalf("memsrc standing line missing raw poles with semicolons %q: %q", wantPoles, cands[0].Text)
	}

	// Project-scoped rule stays in on-demand recall, preserves embedded semicolons, and strips internal project: prefix.
	page, _, err := PageWithContext(context.Background(), st, nil, extras, Params{
		Limit:         50,
		ResidentBytes: MaxResidentBytes,
		AsOfDay:       "2026-12-01",
		UnifiedLine:   true,
	})
	if err != nil {
		t.Fatalf("PageWithContext unified: %v", err)
	}
	var scopedText string
	for _, e := range page.Entries {
		if e.ID == "lr-semi-scoped" {
			scopedText = e.Text
			break
		}
	}
	if scopedText == "" {
		t.Fatalf("expected project-scoped recall entry lr-semi-scoped in page, got %+v", page.Entries)
	}
	if strings.Contains(scopedText, "project:") {
		t.Fatalf("internal project: scope prefix leaked into memsrc recall line: %q", scopedText)
	}
	for _, want := range []string{"orchard-east", wantPoles} {
		if !strings.Contains(scopedText, want) {
			t.Fatalf("memsrc recall line missing %q: %q", want, scopedText)
		}
	}
}

func TestUnifiedLinePageCacheIsolation(t *testing.T) {
	ClearPagePoolCache()
	st, extras := synthUnifiedFixture()

	legacyPage, _, err := PageWithContext(context.Background(), st, nil, extras, Params{Limit: 50, AsOfDay: "2026-12-01", UnifiedLine: false})
	if err != nil {
		t.Fatalf("legacy Page: %v", err)
	}
	unifiedPage, _, err := PageWithContext(context.Background(), st, nil, extras, Params{Limit: 50, AsOfDay: "2026-12-01", UnifiedLine: true})
	if err != nil {
		t.Fatalf("unified Page: %v", err)
	}
	sessPage, _, err := PageWithContext(context.Background(), st, nil, extras, Params{
		Limit:       50,
		AsOfDay:     "2026-12-01",
		UnifiedLine: true,
		UnifiedLineSession: &settle.SessionFacts{
			Place: settle.Place{System: settle.SystemPersona, Space: "library", Project: "east-wing"},
			Actor: settle.ActorWorker,
			Now:   "2026-12-01",
		},
	})
	if err != nil {
		t.Fatalf("session Page: %v", err)
	}
	// Legacy page must remain identical even after unified pages were cached.
	legacyAgain, _, err := PageWithContext(context.Background(), st, nil, extras, Params{Limit: 50, AsOfDay: "2026-12-01", UnifiedLine: false})
	if err != nil {
		t.Fatalf("legacy Page again: %v", err)
	}
	b1, _ := json.Marshal(legacyPage)
	b2, _ := json.Marshal(legacyAgain)
	if string(b1) != string(b2) {
		t.Fatalf("cache leaked unified mode into legacy page")
	}
	// In unified static page, east-wing library rule has citation tail; in east-wing session, evidenced_here suppresses tail.
	findStanding := func(res Result, id string) string {
		for _, e := range res.Entries {
			if e.ID == id {
				return e.Text
			}
		}
		return ""
	}
	staticLib := findStanding(unifiedPage, "lr-lib-1")
	sessLib := findStanding(sessPage, "lr-lib-1")
	if !strings.Contains(staticLib, "〔出自") {
		t.Fatalf("expected citation tail in static unified page: %q", staticLib)
	}
	if strings.Contains(sessLib, "〔出自") {
		t.Fatalf("expected citation tail suppressed at evidenced session: %q", sessLib)
	}
}

func TestClaimsDropReasonNoGroupClassificationAndStandingInvariants(t *testing.T) {
	mainSess := &settle.SessionFacts{
		Place:            settle.Place{System: settle.SystemPersona},
		MainConversation: true,
		Actor:            settle.ActorMain,
		Now:              "2026-12-15",
	}

	// 1. claimsDropReason distinguishes NoGroupUserRejected, NoGroupExpired,
	// and NoGroupUnstated in both session-agnostic and session-aware modes.
	rejRes := exitline.ResolvedReading{
		Reading: settle.ClaimsReading{ID: "lr-rej", NoGroupReason: settle.NoGroupUserRejected},
	}
	if got := claimsDropReason(rejRes, "2026-12-15", nil, true, nil, "lr-rej"); got != entry.ExitReasonNoGroupUserRejected {
		t.Fatalf("claimsDropReason(user_rejected, nil sess) = %q, want %q", got, entry.ExitReasonNoGroupUserRejected)
	}
	if got := claimsDropReason(rejRes, "2026-12-15", mainSess, true, nil, "lr-rej"); got != entry.ExitReasonNoGroupUserRejected {
		t.Fatalf("claimsDropReason(user_rejected, main sess) = %q, want %q", got, entry.ExitReasonNoGroupUserRejected)
	}

	expRes := exitline.ResolvedReading{
		Reading: settle.ClaimsReading{ID: "lr-exp", NoGroupReason: settle.NoGroupExpired},
	}
	if got := claimsDropReason(expRes, "2026-12-15", nil, true, nil, "lr-exp"); got != entry.ExitReasonApplicabilityExpired {
		t.Fatalf("claimsDropReason(expired, nil sess) = %q, want %q", got, entry.ExitReasonApplicabilityExpired)
	}
	if got := claimsDropReason(expRes, "2026-12-15", mainSess, true, nil, "lr-exp"); got != entry.ExitReasonApplicabilityExpired {
		t.Fatalf("claimsDropReason(expired, main sess) = %q, want %q", got, entry.ExitReasonApplicabilityExpired)
	}

	unstatedReading := settle.ReadClaimsMembers([]settle.ClaimsMember{{ID: "synth-live-empty"}}, settle.ClaimsContext{ID: "lr-unstated"})
	unstatedRes := exitline.ResolvedReading{Reading: unstatedReading}
	if got := claimsDropReason(unstatedRes, "2026-12-15", nil, true, nil, "lr-unstated"); got != "" {
		t.Fatalf("claimsDropReason(unstated, nil sess) = %q, want empty (allow)", got)
	}
	if got := claimsDropReason(unstatedRes, "2026-12-15", mainSess, true, nil, "lr-unstated"); got != "" {
		t.Fatalf("claimsDropReason(unstated, main sess) = %q, want empty (allow)", got)
	}

	// 2. Legacy standing invariant: claims_read=off stays unchanged, and shared
	// IDs between claims_read=off and claims_read=on have byte-identical Text.
	ClearPagePoolCache()
	evLive := []entry.Evidence{{
		Source: entry.SrcAssistant, Ref: "chats/synth-inv-live", Day: "2026-12-01",
		Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
		Authority: entry.AuthDirectSelfStatement,
	}}
	cLive := entry.NewClaims()
	obs, err := entry.NewClaimObs(
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}}, Ss: entry.ClaimStated, D: true},
		"", "", "chats/synth-inv-live", "2026-12-01", false,
		[]entry.ClaimCoord{{S: entry.SrcAssistant, Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cLive.Observe(obs); err != nil {
		t.Fatal(err)
	}
	cLive.SetSeen(evLive)

	actLive := &entry.Entry{
		ID: "synth-inv-act", Facet: entry.Interaction, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.Behavior, Text: "Confirm checklist before running backups.",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, Evidence: evLive, Claims: cLive,
	}
	clsLive := &entry.Entry{
		ID: "synth-inv-cls", Facet: entry.Interaction, Kind: entry.KindRule, Grain: entry.Class,
		Status: entry.Stable, Origin: entry.Behavior, Text: "Backup checklist class.",
		Members: []string{actLive.ID},
	}
	absLive := &entry.Entry{
		ID: "synth-inv-abs", Facet: entry.Interaction, Kind: entry.KindRule, Grain: entry.Abstract,
		Status: entry.Stable, Origin: entry.Behavior, Text: "Backup discipline abstract.",
		Members: []string{clsLive.ID},
	}
	emptyClaims := entry.NewClaims()
	emptyClaims.SetSeen(nil)
	liveNoClaims := &entry.Entry{
		ID: "synth-inv-unstated", Facet: entry.Interaction, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.Behavior, Text: "Label jars with harvest dates.",
		Claims: emptyClaims,
	}
	wrongMember := &entry.Entry{
		ID: "synth-inv-wrong", Facet: entry.Interaction, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.Behavior, Text: "Rejected member.",
		Verdicts: []entry.Verdict{{Mark: "wrong", At: "2026-12-05T00:00:00Z", By: "user"}},
	}
	rejectedCls := &entry.Entry{
		ID: "synth-inv-rej-cls", Facet: entry.Interaction, Kind: entry.KindRule, Grain: entry.Class,
		Status: entry.Stable, Origin: entry.SelfReport, Text: "Rejected container.",
		Scopes:  []entry.Scope{{Kind: entry.ScopeGlobal}},
		Members: []string{wrongMember.ID},
	}

	st := &store.State{
		Entries: map[string]*entry.Entry{
			actLive.ID:      actLive,
			clsLive.ID:      clsLive,
			absLive.ID:      absLive,
			liveNoClaims.ID: liveNoClaims,
			wrongMember.ID:  wrongMember,
			rejectedCls.ID:  rejectedCls,
		},
	}
	extras := []Extra{{
		LedgerItems: []entry.ResidentLedgerItem{
			{
				ID: "lr-inv-3lvl", Kind: entry.LedgerKindRule, Scope: "global", Polarity: "check",
				Text: "Confirm checklist before running backups.", CompactText: "Confirm checklist before running backups.",
				Status: entry.LedgerStatusHard, Origin: "user_authored", EvidenceCount: 3,
				CoveredIDs: []string{absLive.ID}, LastEvidenceAt: "2026-12-01", UserEdited: true,
			},
			{
				ID: "lr-inv-unstated", Kind: entry.LedgerKindRule, Scope: "global", Polarity: "act",
				Text: "Label jars with harvest dates.", CompactText: "Label jars with harvest dates.",
				Status: entry.LedgerStatusHard, Origin: "user_authored", EvidenceCount: 2,
				CoveredIDs: []string{liveNoClaims.ID}, LastEvidenceAt: "2026-12-01", UserEdited: true,
			},
			{
				ID: "lr-inv-rej", Kind: entry.LedgerKindRule, Scope: "global", Polarity: "act",
				Text: "Rejected container rule.", CompactText: "Rejected container rule.",
				Status: entry.LedgerStatusHard, Origin: "user_authored", EvidenceCount: 2,
				CoveredIDs: []string{rejectedCls.ID}, LastEvidenceAt: "2026-12-01", UserEdited: true,
			},
		},
	}}

	lookup := func(id string) *entry.Entry { return st.Entries[id] }
	offCands, _ := CompileResidentWithOptions(st, extras, ResidentBytes, CompileOptions{
		AsOfDay:      "2026-12-15",
		ClaimsSource: &exitline.ClaimsSource{Mode: exitline.ClaimsReadOff, Lookup: lookup},
	})
	onCands, onTraces := CompileResidentWithOptions(st, extras, ResidentBytes, CompileOptions{
		AsOfDay:      "2026-12-15",
		ClaimsSource: &exitline.ClaimsSource{Mode: exitline.ClaimsReadOn, Lookup: lookup, CorrectionsLoaded: true},
	})

	offText := map[string]string{}
	for _, c := range offCands {
		offText[c.ID] = c.Text
	}
	onText := map[string]string{}
	for _, c := range onCands {
		onText[c.ID] = c.Text
	}
	if _, ok := onText["lr-inv-3lvl"]; !ok {
		t.Fatalf("claims_read=on must retain 3-level container rule lr-inv-3lvl: got %+v", onText)
	}
	if _, ok := onText["lr-inv-unstated"]; !ok {
		t.Fatalf("claims_read=on must retain NoGroupUnstated rule lr-inv-unstated: got %+v", onText)
	}
	if _, ok := onText["lr-inv-rej"]; ok {
		t.Fatalf("claims_read=on must exclude user-rejected container rule lr-inv-rej: got %+v", onText)
	}
	for id, textOn := range onText {
		if textOff, shared := offText[id]; shared && textOn != textOff {
			t.Fatalf("shared standing ID %s text diverged between off and on:\noff: %q\non:  %q", id, textOff, textOn)
		}
	}
	traceByID := map[string]entry.ExitTraceItem{}
	for _, tr := range onTraces {
		traceByID[tr.ID] = tr
	}
	if tr := traceByID["lr-inv-rej"]; tr.Disposition != entry.ExitDispExcluded || tr.ExcludeReason != entry.ExitReasonNoGroupUserRejected {
		t.Fatalf("lr-inv-rej trace = %+v, want Excluded/%q", tr, entry.ExitReasonNoGroupUserRejected)
	}
}

func TestMemsrcExitItemConstructionFlagsAllFiveSites(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}

	// Site 1: L0 entryToExitItem.
	ePin := &entry.Entry{ID: "e-pin", Facet: entry.Workflow, Status: entry.Stable, Choice: "Keep build logs archived", Pinned: true}
	itPin := entryToExitItem(ePin, BucketHot, "", exitline.Identity{}, settle.ClaimsContext{})
	if itPin.IsSynthesizedCarrier || !itPin.ProtectedCore || itPin.IsConfirmedHard {
		t.Fatalf("pinned L0 flags = (%v,%v,%v), want (false,true,false)", itPin.IsSynthesizedCarrier, itPin.ProtectedCore, itPin.IsConfirmedHard)
	}
	eNorm := &entry.Entry{ID: "e-norm", Facet: entry.Workflow, Status: entry.Stable, Choice: "Keep build logs archived"}
	itNorm := entryToExitItem(eNorm, BucketPrinciple, "", exitline.Identity{}, settle.ClaimsContext{})
	if itNorm.IsSynthesizedCarrier || itNorm.ProtectedCore || itNorm.IsConfirmedHard {
		t.Fatalf("normal L0 flags = (%v,%v,%v), want (false,false,false)", itNorm.IsSynthesizedCarrier, itNorm.ProtectedCore, itNorm.IsConfirmedHard)
	}

	// Site 2: ledgerItemToExitItem.
	lConfHard := ledgerItemToExitItem(st, "lr-ch", BucketContract, HardTag, entry.ResidentLedgerItem{
		ID: "lr-ch", Kind: entry.LedgerKindRule, Status: entry.LedgerStatusHard, Origin: "user_authored", UserEdited: true, Text: "Verify checksums",
	}, nil, settle.ClaimsContext{})
	if !lConfHard.IsSynthesizedCarrier || !lConfHard.ProtectedCore || !lConfHard.IsConfirmedHard {
		t.Fatalf("confirmed hard ledger flags = (%v,%v,%v), want (true,true,true)", lConfHard.IsSynthesizedCarrier, lConfHard.ProtectedCore, lConfHard.IsConfirmedHard)
	}
	lAutoHard := ledgerItemToExitItem(st, "lr-ah", BucketContract, HardTag, entry.ResidentLedgerItem{
		ID: "lr-ah", Kind: entry.LedgerKindRule, Status: entry.LedgerStatusHard, Origin: "extracted", HardReason: "violation_promoted", Text: "Verify backups",
	}, nil, settle.ClaimsContext{})
	if !lAutoHard.IsSynthesizedCarrier || !lAutoHard.ProtectedCore || lAutoHard.IsConfirmedHard {
		t.Fatalf("auto hard ledger flags = (%v,%v,%v), want (true,true,false)", lAutoHard.IsSynthesizedCarrier, lAutoHard.ProtectedCore, lAutoHard.IsConfirmedHard)
	}
	lGuard := ledgerItemToExitItem(st, "lg-1", BucketGuardrail, GuardrailTag, entry.ResidentLedgerItem{
		ID: "lg-1", Kind: entry.LedgerKindGuardrail, Status: entry.LedgerStatusActive, Text: "Do not confuse test logs with prod alerts",
	}, nil, settle.ClaimsContext{})
	if !lGuard.IsSynthesizedCarrier || !lGuard.ProtectedCore || lGuard.IsConfirmedHard {
		t.Fatalf("guardrail ledger flags = (%v,%v,%v), want (true,true,false)", lGuard.IsSynthesizedCarrier, lGuard.ProtectedCore, lGuard.IsConfirmedHard)
	}
	lAct := ledgerItemToExitItem(st, "lr-act", BucketContract, "", entry.ResidentLedgerItem{
		ID: "lr-act", Kind: entry.LedgerKindRule, Status: entry.LedgerStatusActive, Text: "Sort metrics alphabetically",
	}, nil, settle.ClaimsContext{})
	if !lAct.IsSynthesizedCarrier || lAct.ProtectedCore || lAct.IsConfirmedHard {
		t.Fatalf("active ledger flags = (%v,%v,%v), want (true,false,false)", lAct.IsSynthesizedCarrier, lAct.ProtectedCore, lAct.IsConfirmedHard)
	}

	// Site 3: portraitClaimToExitItem.
	pGuardConf := portraitClaimToExitItem(st, "pc-g", BucketGuardrail, GuardrailTag, entry.PortraitExportClaim{
		ID: "pc-g", Dimension: entry.PortraitDimGuardrails, Status: entry.PortraitStatusConfirmed, Text: "Avoid false severity tags",
	}, nil, settle.ClaimsContext{})
	if !pGuardConf.IsSynthesizedCarrier || !pGuardConf.ProtectedCore || pGuardConf.IsConfirmedHard {
		t.Fatalf("confirmed portrait guardrail flags = (%v,%v,%v), want (true,true,false)", pGuardConf.IsSynthesizedCarrier, pGuardConf.ProtectedCore, pGuardConf.IsConfirmedHard)
	}
	pGuardProp := portraitClaimToExitItem(st, "pc-gp", BucketGuardrail, GuardrailTag, entry.PortraitExportClaim{
		ID: "pc-gp", Dimension: entry.PortraitDimGuardrails, Status: entry.PortraitStatusProposed, Text: "Proposed boundary",
	}, nil, settle.ClaimsContext{})
	if !pGuardProp.IsSynthesizedCarrier || pGuardProp.ProtectedCore || pGuardProp.IsConfirmedHard {
		t.Fatalf("proposed portrait guardrail flags = (%v,%v,%v), want (true,false,false)", pGuardProp.IsSynthesizedCarrier, pGuardProp.ProtectedCore, pGuardProp.IsConfirmedHard)
	}
	pIdent := portraitClaimToExitItem(st, "pc-id", BucketProfile, ProfileTag, entry.PortraitExportClaim{
		ID: "pc-id", Dimension: entry.PortraitDimIdentityStage, Status: entry.PortraitStatusConfirmed, Text: "Synthetic tooling engineer",
	}, nil, settle.ClaimsContext{})
	if !pIdent.IsSynthesizedCarrier || !pIdent.ProtectedCore || pIdent.IsConfirmedHard {
		t.Fatalf("identity portrait flags = (%v,%v,%v), want (true,true,false)", pIdent.IsSynthesizedCarrier, pIdent.ProtectedCore, pIdent.IsConfirmedHard)
	}

	// Site 4: overviewExtraToExitItem.
	ovHard := overviewExtraToExitItem(st, "ov:h", BucketContract, "", Extra{Body: "Verify release checksums", Hard: true}, nil, settle.ClaimsContext{})
	if !ovHard.IsSynthesizedCarrier || !ovHard.ProtectedCore || ovHard.IsConfirmedHard {
		t.Fatalf("hard overview flags = (%v,%v,%v), want (true,true,false)", ovHard.IsSynthesizedCarrier, ovHard.ProtectedCore, ovHard.IsConfirmedHard)
	}
	ovGuard := overviewExtraToExitItem(st, "ov:g", BucketGuardrail, "", Extra{Body: "Keep dry-run separated", GuardrailExempt: true}, nil, settle.ClaimsContext{})
	if !ovGuard.IsSynthesizedCarrier || !ovGuard.ProtectedCore || ovGuard.IsConfirmedHard {
		t.Fatalf("guardrail overview flags = (%v,%v,%v), want (true,true,false)", ovGuard.IsSynthesizedCarrier, ovGuard.ProtectedCore, ovGuard.IsConfirmedHard)
	}
	ovNorm := overviewExtraToExitItem(st, "ov:n", BucketPrinciple, "", Extra{Body: "Prefer small commits"}, nil, settle.ClaimsContext{})
	if !ovNorm.IsSynthesizedCarrier || ovNorm.ProtectedCore || ovNorm.IsConfirmedHard {
		t.Fatalf("normal overview flags = (%v,%v,%v), want (true,false,false)", ovNorm.IsSynthesizedCarrier, ovNorm.ProtectedCore, ovNorm.IsConfirmedHard)
	}

	// Site 5: mergeUnifiedCandidates candidate fallback populates all 3 flags onto itemsByKey.
	itemsByKey := map[string]exitline.Item{}
	fallbackCands := []Candidate{
		{
			ID: "fb-conf-hard", Bucket: BucketContract, L1: true, FromLedger: true,
			Hard: true, Origin: "user_authored", UserOwned: true, Text: HardTag + "Always verify schema migrations",
		},
		{
			ID: "fb-guard", Bucket: BucketGuardrail, L1: true,
			GuardrailExempt: true, Text: GuardrailTag + "Do not alert on synthetic test probes",
		},
		{
			ID: "fb-basic-id", Bucket: BucketProfile, L1: false,
			BasicIdentity: true, Text: ProfileTag + "Maintains build infrastructure",
		},
		{
			ID: "fb-plain", Bucket: BucketPrinciple, L1: false,
			Text: "Keep logs structured",
		},
	}
	_ = mergeUnifiedCandidates(fallbackCands, itemsByKey, CompileOptions{UnifiedLine: true}, "2026-12-10", func(entry.ExitTraceItem) {})
	checkFallback := func(id, bucket string, wantSynth, wantProt, wantConf bool) {
		it, ok := itemsByKey[itemLaneKey(id, bucket)]
		if !ok {
			t.Fatalf("missing fallback item %s", id)
		}
		if it.IsSynthesizedCarrier != wantSynth || it.ProtectedCore != wantProt || it.IsConfirmedHard != wantConf {
			t.Fatalf("fallback %s flags = (%v,%v,%v), want (%v,%v,%v)",
				id, it.IsSynthesizedCarrier, it.ProtectedCore, it.IsConfirmedHard,
				wantSynth, wantProt, wantConf)
		}
	}
	checkFallback("fb-conf-hard", BucketContract, true, true, true)
	checkFallback("fb-guard", BucketGuardrail, true, true, false)
	checkFallback("fb-basic-id", BucketProfile, false, true, false)
	checkFallback("fb-plain", BucketPrinciple, false, false, false)
}

func TestMemsrcHardLineProtectedTrimmedAuditLogAndStats(t *testing.T) {
	uExcl1 := "排外域甲-" + strings.Repeat("甲", 240)
	uExcl2 := "排外域乙-" + strings.Repeat("乙", 240)
	cExc1 := "特例条款一-" + strings.Repeat("一", 280)
	cExc2 := "特例条款二-" + strings.Repeat("二", 280)
	cExc3 := "特例条款三-" + strings.Repeat("三", 280)
	const secretSentinel = "SYNTH_SECRET_BODY_TOKEN_9481"

	r := settle.ClaimsReading{
		ID: "lr-trim-audit",
		Groups: []settle.ClaimGroupReading{{
			App: settle.Applicability{
				Place: settle.PlaceApplicability{
					Value: settle.TriUnlimited,
					NotApplicableAt: []settle.Place{
						{System: settle.SystemPersona, Project: uExcl1},
						{System: settle.SystemPersona, Project: uExcl2},
					},
				},
				Actor: settle.ActorApplicability{Value: settle.TriUnlimited},
				Time:  settle.TimeApplicability{Value: settle.TriUnlimited},
			},
		}},
	}
	cands := []Candidate{{
		ID: "lr-trim-audit", Bucket: BucketContract, L1: true, FromLedger: true,
		Hard: true, Origin: "user_authored", UserOwned: true,
		Text: HardTag + "发布前执行双人核对 " + secretSentinel,
	}}
	itemsByKey := map[string]exitline.Item{
		itemLaneKey("lr-trim-audit", BucketContract): {
			ID:                   "lr-trim-audit",
			Lane:                 BucketContract,
			Identity:             candidateIdentity(cands[0]),
			Prefix:               HardTag,
			Body:                 "发布前执行双人核对 " + secretSentinel,
			Exception:            strings.Join([]string{cExc1, cExc2, cExc3}, "；"),
			Reading:              &r,
			IsSynthesizedCarrier: true,
			ProtectedCore:        true,
			IsConfirmedHard:      true,
		},
	}

	var logBuf bytes.Buffer
	prevOut := log.Writer()
	prevFlags := log.Flags()
	log.SetOutput(&logBuf)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
	})

	var audit exitline.AuditStats
	out := mergeUnifiedCandidates(cands, itemsByKey, CompileOptions{
		UnifiedLine:      true,
		UnifiedLineAudit: &audit,
	}, "2026-12-10", func(entry.ExitTraceItem) {})

	if len(out) != 1 {
		t.Fatalf("confirmed-hard rule must still emit within 4096 runes, got %d candidates", len(out))
	}
	if n := len(out[0].Text); n > MaxText || !utf8.ValidString(out[0].Text) {
		t.Fatalf("emitted confirmed-hard line exceeded MaxText UTF-8 bytes or split rune: got len=%d > %d valid=%v", n, MaxText, utf8.ValidString(out[0].Text))
	}
	if !strings.Contains(out[0].Text, "另有 1 条例外未列，完整内容见规则页") {
		t.Fatalf("expected omission marker on trimmed confirmed-hard line")
	}
	if !slices.Equal(audit.HardProtectedTrimmedIDs, []string{"lr-trim-audit"}) {
		t.Fatalf("HardProtectedTrimmedIDs = %v, want [lr-trim-audit]", audit.HardProtectedTrimmedIDs)
	}

	rawLog := logBuf.String()
	if strings.Contains(rawLog, secretSentinel) || strings.Contains(rawLog, "特例条款") {
		t.Fatalf("hard_line_protected_trimmed audit log leaked raw text: %s", rawLog)
	}
	var foundEvent *entry.HardAuditEvent
	for _, line := range strings.Split(strings.TrimSpace(rawLog), "\n") {
		if !strings.HasPrefix(line, entry.HardAuditLogPrefix) {
			continue
		}
		var ev entry.HardAuditEvent
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, entry.HardAuditLogPrefix)), &ev); err != nil {
			t.Fatalf("unmarshal audit log line %q: %v", line, err)
		}
		if ev.Op == "hard_line_protected_trimmed" {
			foundEvent = &ev
		}
	}
	if foundEvent == nil {
		t.Fatalf("expected hard_line_protected_trimmed audit log line, got:\n%s", rawLog)
	}
	if foundEvent.Layer != "memsrc" || foundEvent.ID != "lr-trim-audit" || !foundEvent.HardBefore || !foundEvent.HardAfter || foundEvent.Reason != "protected_clauses_exceed_4096" {
		t.Fatalf("unexpected hard_line_protected_trimmed event: %+v", foundEvent)
	}
}
