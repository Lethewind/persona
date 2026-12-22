package ledger

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Synthetic fixtures only.

type stubMapModel struct {
	calls int
	fn    func(attempt int, r model.Request) (any, error)
}

func (m *stubMapModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	m.calls++
	ans, err := m.fn(m.calls, r)
	if err != nil {
		return model.Response{}, err
	}
	b, _ := json.Marshal(ans)
	return model.Response{Text: string(b), Model: "stub-ledger"}, nil
}

// Missing ledger-state.json initializes smoothly with zero error; atomic save/reload preserves all fields.
func TestStoreMissingInitAndAtomicRoundTrip(t *testing.T) {
	dir := t.TempDir()
	h, err := Open(dir)
	if err != nil {
		t.Fatalf("Open missing file failed: %v", err)
	}
	if len(h.Snapshot().Rules) != 0 || h.Digest(80) != "" || len(h.ExportResident()) != 0 {
		t.Fatalf("expected empty initial ledger state, got %+v", h.Snapshot())
	}

	var ruleID string
	err = h.Update(func(s *State) (bool, error) {
		res := Record(s, ObservationEvent{
			EntryID:         "e-guard-1",
			Kind:            KindGuardrail,
			Scope:           "global",
			Text:            "不要把苹果表皮的自然褐斑误读为腐烂",
			CompactText:     "苹果自然褐斑≠腐烂",
			Day:             "2026-11-20",
			Origin:          OriginSeedConfirmed,
			GuardrailExempt: true,
			UserConfirmed:   true,
		}, "2026-11-20")
		ruleID = res.RuleID
		return res.Created, nil
	})
	if err != nil {
		t.Fatalf("Update failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, File)); err != nil {
		t.Fatalf("ledger-state.json not written: %v", err)
	}

	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen failed: %v", err)
	}
	r := reopened.Snapshot().Rules[ruleID]
	if r == nil || r.Kind != KindGuardrail || r.Status != StatusActive || !r.GuardrailExempt || r.CompactText != "苹果自然褐斑≠腐烂" {
		t.Fatalf("unexpected reloaded rule: %+v", r)
	}
	if h.Snapshot().Hash() != reopened.Snapshot().Hash() {
		t.Fatalf("hash mismatch after reload")
	}
}

// Across 5 distinct days, repeated corrections referencing ledger_ref fold into
// 1 LedgerRule (EvidenceCount=5, ViolationCount=3, 0 fragmentation), do NOT
// auto-promote on day 2 (legacy >=2-day auto-promotion was replaced by the v0.6
// corroboration gate), and emit rule_promote_hard once RecentViol14d >= 2.
func TestMultiDayAccumulationAndPromoteHardProposal(t *testing.T) {
	s := NewState()

	// Day 1: initial rule observation (proposed).
	r1 := Record(s, ObservationEvent{
		EntryID:  "e-day1",
		Rel:      RelReinforce,
		Kind:     KindRule,
		Scope:    "global",
		Polarity: PolarityCheck,
		Text:     "给番茄浇水前先检查盆土的干湿",
		Day:      "2026-11-10",
		Scene:    "chats/persona-1",
		Quote:    "先摸摸盆土再决定浇不浇",
	}, "2026-11-10")
	if !r1.Created || r1.RuleID == "" {
		t.Fatalf("day 1 expected created rule, got %+v", r1)
	}
	if s.Rules[r1.RuleID].Status != StatusProposed {
		t.Fatalf("day 1 status = %s, want proposed", s.Rules[r1.RuleID].Status)
	}

	// Day 2: reinforce via ledger_ref -> distinct days == 2 -> MUST stay proposed (legacy >=2d auto-promotion removed).
	r2 := Record(s, ObservationEvent{
		EntryID:   "e-day2",
		LedgerRef: r1.RuleID,
		Rel:       RelReinforce,
		Day:       "2026-11-12",
		Scene:     "chats/persona-2",
		Quote:     "还是先检查盆土再拿水壶",
	}, "2026-11-12")
	if !r2.Matched || r2.Promoted || s.Rules[r1.RuleID].Status != StatusProposed {
		t.Fatalf("day 2 must stay proposed under v0.6 corroboration gate, got res=%+v rule=%+v", r2, s.Rules[r1.RuleID])
	}

	// Day 3: 1st violation within 14d (not yet >= 2 -> no promote_hard proposal).
	r3 := Record(s, ObservationEvent{
		EntryID:   "e-day3",
		LedgerRef: r1.RuleID,
		Rel:       RelViolation,
		Day:       "2026-11-15",
		Scene:     "agents/dev-1",
		Quote:     "你又没摸盆土就直接浇下去了",
	}, "2026-11-15")
	if len(r3.Proposals) != 0 {
		t.Fatalf("1st violation should not trigger promote_hard yet: %+v", r3.Proposals)
	}

	// Day 4: 2nd violation within 14d -> MUST emit rule_promote_hard proposal.
	r4 := Record(s, ObservationEvent{
		EntryID:   "e-day4",
		LedgerRef: r1.RuleID,
		Rel:       RelViolation,
		Day:       "2026-11-18",
		Scene:     "chats/persona-3",
		Quote:     "说过多少次先摸土再浇水",
	}, "2026-11-18")
	if !hasProposalKind(r4.Proposals, PropRulePromoteHard) {
		t.Fatalf("2nd violation within 14d must emit rule_promote_hard, got %+v", r4.Proposals)
	}

	// Day 5: 3rd violation within 14d -> still folded into same single LedgerRule.
	r5 := Record(s, ObservationEvent{
		EntryID:   "e-day5",
		LedgerRef: r1.RuleID,
		Rel:       RelViolation,
		Day:       "2026-11-20",
		Scene:     "chats/persona-4",
		Quote:     "再次没摸盆土就浇水了",
	}, "2026-11-20")
	if !hasProposalKind(r5.Proposals, PropRulePromoteHard) {
		t.Fatalf("3rd violation expected rule_promote_hard, got %+v", r5.Proposals)
	}

	// Replaying day 5 with the exact same EntryID must be idempotent (no double-counting).
	Record(s, ObservationEvent{
		EntryID:   "e-day5",
		LedgerRef: r1.RuleID,
		Rel:       RelViolation,
		Day:       "2026-11-20",
		Scene:     "chats/persona-4",
		Quote:     "再次没摸盆土就浇水了",
	}, "2026-11-20")

	if len(s.Rules) != 1 {
		t.Fatalf("expected 0 fragmentation (1 rule), got %d rules", len(s.Rules))
	}
	rule := s.Rules[r1.RuleID]
	if rule.EvidenceCount != 5 || rule.ViolationCount != 3 || rule.RecentViol14d != 3 || rule.LastViolationAt != "2026-11-20" || rule.LastViolated() != "2026-11-20" {
		t.Fatalf("unexpected accumulators: ev=%d viol=%d recent14d=%d lastViol=%q",
			rule.EvidenceCount, rule.ViolationCount, rule.RecentViol14d, rule.LastViolationAt)
	}
	if len(rule.DistinctDays) != 5 || len(rule.ViolationDays) != 3 {
		t.Fatalf("unexpected day sets: days=%v violDays=%v", rule.DistinctDays, rule.ViolationDays)
	}

	// Promoting to hard and violating >=2 more times within 14d emits rule_sharpen.
	if !s.PromoteHard(r1.RuleID, HardViolationPromoted, "2026-11-20") || rule.Status != StatusHard {
		t.Fatalf("PromoteHard failed: %+v", rule)
	}
	r6 := Record(s, ObservationEvent{
		EntryID:   "e-day6",
		LedgerRef: r1.RuleID,
		Rel:       RelViolation,
		Day:       "2026-11-21",
		Scene:     "chats/persona-5",
		Quote:     "已经设成硬规则怎么还漏摸土",
	}, "2026-11-21")
	if !hasProposalKind(r6.Proposals, PropRuleSharpen) {
		t.Fatalf("hard rule with recent violations >=2 must emit rule_sharpen, got %+v", r6.Proposals)
	}
}

// Clock A: quiet days never make a rule dormant; >=3 counters & >=25% demotes active rules but only proposes
// reconciliation for hard rules without auto-demoting them.
func TestClockACounterDemotionAndHardProtection(t *testing.T) {
	s := NewState()
	activeRes := Record(s, ObservationEvent{
		EntryID: "a1", Text: "腌菜坛每一层都先撒一把盐", Day: "2026-03-01", Origin: OriginSeedConfirmed, UserConfirmed: true,
	}, "2026-03-01")
	hardRes := Record(s, ObservationEvent{
		EntryID: "h1", Text: "烤酸面包前必须检查酵种活性", Day: "2026-03-01", Origin: OriginSeedConfirmed, Hard: true, UserConfirmed: true,
	}, "2026-03-01")

	// Even 260 days later with zero new evidence, both remain active/hard (never time-dormant).
	exported := s.ExportResidentAsOf("2026-11-25")
	if len(exported) != 2 {
		t.Fatalf("Clock A rules must never go time-dormant: exported=%d", len(exported))
	}

	// Record 3 counters within recent window for both rules.
	for i, d := range []string{"2026-11-20", "2026-11-22", "2026-11-24"} {
		Record(s, ObservationEvent{EntryID: "ac-" + d, LedgerRef: activeRes.RuleID, Rel: RelCounter, Day: d}, "2026-11-25")
		Record(s, ObservationEvent{EntryID: "hc-" + d, LedgerRef: hardRes.RuleID, Rel: RelCounter, Day: d}, "2026-11-25")
		_ = i
	}
	activeDays := []string{"2026-11-18", "2026-11-20", "2026-11-22", "2026-11-24", "2026-11-25"}
	demoted, prop := EvaluateCounters(s.Rules[activeRes.RuleID], activeDays, "2026-11-25")
	if !demoted || prop != nil || s.Rules[activeRes.RuleID].Status != StatusDemoted {
		t.Fatalf("active rule with >=3 counters (>=25%%) must demote: demoted=%v prop=%+v status=%s",
			demoted, prop, s.Rules[activeRes.RuleID].Status)
	}
	demotedHard, propHard := EvaluateCounters(s.Rules[hardRes.RuleID], activeDays, "2026-11-25")
	if demotedHard || propHard == nil || propHard.Kind != PropRuleReconcile || s.Rules[hardRes.RuleID].Status != StatusHard {
		t.Fatalf("hard rule must NOT auto-demote, only propose rule_reconcile: demoted=%v prop=%+v status=%s",
			demotedHard, propHard, s.Rules[hardRes.RuleID].Status)
	}
}

// Digest excludes non-exempt sensitive rules, includes guardrail-exempt and active/hard rules in compact format,
// and ExportResident strictly projects Stage 0 ResidentLedgerItem (excluding proposed/demoted/retired).
func TestDigestAndExportResidentContract(t *testing.T) {
	s := NewState()
	g := AbsorbSeed(s, "seed-g1", "guardrail", "不要因为月季叶片发黄就假设根系腐烂", "global", PolarityCommunicate, "2026-11-01", "seed:notes/g1", false, false, nil, "2026-11-20")
	h := AbsorbSeed(s, "seed-r1", "rule", "给果树剪枝时按树形留好主枝，不要只剪外围细枝", "global", PolarityCommunicate, "2026-11-01", "seed:notes/r1", true, false, nil, "2026-11-20")
	hyp := AbsorbSeed(s, "seed-hyp", "rule", "假设规则未确认前绝不进入常驻", "global", PolarityAct, "", "seed:notes/hyp", true, true, nil, "2026-11-20")
	sens := Record(s, ObservationEvent{
		EntryID: "e-sens", Kind: KindRule, Text: "体检后追踪占位健康事项的私人规则", Day: "2026-11-18",
		Origin: OriginSeedConfirmed, UserConfirmed: true, Categories: []string{entry.CatHealth},
	}, "2026-11-20")
	s.Rules[h.RuleID].CompactText = "剪枝按树形留主枝，禁只剪细枝"
	// Digest sensitivity is tested independently: observation categories no longer propagate to rule rows.
	sensRule := s.Resolve(sens.RuleID)
	if sensRule == nil {
		t.Fatalf("sensitive rule %q not found", sens.RuleID)
	}
	sensRule.Categories = []string{entry.CatHealth}

	digest := s.Digest(80)
	if !strings.Contains(digest, g.RuleID) || !strings.Contains(digest, h.RuleID) || !strings.Contains(digest, "剪枝按树形留主枝") {
		t.Fatalf("digest missing expected rules:\n%s", digest)
	}
	if strings.Contains(digest, sens.RuleID) {
		t.Fatalf("digest leaked sensitive non-exempt rule:\n%s", digest)
	}

	items := ExportResident(s)
	ids := map[string]entry.ResidentLedgerItem{}
	for _, it := range items {
		ids[it.ID] = it
	}
	if _, ok := ids[hyp.RuleID]; ok {
		t.Fatalf("hypothesis (StatusProposed) must NOT appear in ExportResident: %+v", ids[hyp.RuleID])
	}
	gi, ok := ids[g.RuleID]
	if !ok || gi.Kind != entry.LedgerKindGuardrail || gi.Status != entry.LedgerStatusActive || !gi.GuardrailExempt || len(gi.Categories) != 0 {
		t.Fatalf("guardrail export wrong: %+v", gi)
	}
	hi, ok := ids[h.RuleID]
	if !ok || hi.Status != entry.LedgerStatusHard || hi.HardReason != HardSeedHard || hi.EffectiveText() != "剪枝按树形留主枝，禁只剪细枝" || !slices.Contains(hi.CoveredIDs, "seed-r1") {
		t.Fatalf("hard rule export wrong: %+v", hi)
	}

	// ExportAll includes proposed hypothesis so ExitTrace can report pending_user_confirm.
	all := s.ExportAll()
	foundHyp := false
	for _, it := range all {
		if it.ID == hyp.RuleID && it.Status == entry.LedgerStatusProposed {
			foundHyp = true
		}
	}
	if !foundHyp {
		t.Fatalf("ExportAll should include proposed hypothesis for ExitTrace: %+v", all)
	}
}

// Map builds initial ledger from high-stability rules + corroborated S6 clues, merges overlaps, generates
// CompactText, protects UserEdited T0 locks, and retries/falls back on foreign script contamination.
func TestMapWithModelPurityGuardAndS6Backflow(t *testing.T) {
	st := &store.State{
		ActiveDays: []string{"2026-11-10", "2026-11-12", "2026-11-15", "2026-11-18"},
		Entries: map[string]*entry.Entry{
			"e-int-1": {
				ID: "e-int-1", Facet: entry.Interaction, Grain: entry.Class, Type: "correction",
				Text: "果酱熬煮期间要定时搅拌保持不粘", Status: entry.Stable, Origin: entry.Behavior,
				Count: 4, First: "2026-11-10", Last: "2026-11-18", Updated: "2026-11-18T00:00:00Z",
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/p1", Day: "2026-11-18", Who: entry.WhoSelf, Quote: "熬久了就搅一下锅"}},
			},
			"e-s6-high": {
				ID: "e-s6-high", Facet: entry.Interaction, Grain: entry.Class, Type: "rule",
				Text: "盆栽换土时优先铺一层碎陶片", Status: entry.Candidate, Origin: entry.OriginAssistantNote,
				Count: 6, ActiveDays: []string{"2026-11-10", "2026-11-12", "2026-11-15"},
				First: "2026-11-10", Last: "2026-11-15", Updated: "2026-11-15T00:00:00Z",
				Evidence: []entry.Evidence{
					{Source: entry.SrcMemory, Ref: "memory/rules.md", Day: "2026-11-10", Quote: "换土先铺陶片"},
					{Source: entry.SrcAssistant, Ref: "chats/p2", Day: "2026-11-15", Who: entry.WhoSelf, Role: "user", Quote: "换土时必须优先铺碎陶片"},
				},
			},
			"e-s6-no-quote": {
				ID: "e-s6-no-quote", Facet: entry.Interaction, Grain: entry.Class, Type: "rule",
				Text: "仅有助手笔记无用户原话佐证的高频规则必须拦截", Status: entry.Candidate, Origin: entry.OriginAssistantNote,
				Count: 8, ActiveDays: []string{"2026-11-10", "2026-11-12", "2026-11-15", "2026-11-18"},
				First: "2026-11-10", Last: "2026-11-18", Updated: "2026-11-18T00:00:00Z",
				Evidence: []entry.Evidence{{Source: entry.SrcMemory, Ref: "memory/rules.md", Day: "2026-11-18", Quote: "仅助手笔记"}},
			},
			"e-s6-weak": {
				ID: "e-s6-weak", Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
				Text: "一次性弱助手笔记不应进入账本", Status: entry.Candidate, Origin: entry.OriginAssistantNote,
				Count: 1, ActiveDays: []string{"2026-11-15"},
				First: "2026-11-15", Last: "2026-11-15", Updated: "2026-11-15T00:00:00Z",
			},
		},
	}

	s := NewState()
	locked := Record(s, ObservationEvent{
		EntryID: "e-locked", Text: "用户手写锁定规则", Day: "2026-11-01", Origin: OriginUserAuthored, UserConfirmed: true,
	}, "2026-11-18")
	s.EditRuleText(locked.RuleID, "用户手写锁定规则原文", "2026-11-01")

	m := &stubMapModel{fn: func(attempt int, _ model.Request) (any, error) {
		if attempt == 1 {
			// Inject Cyrillic contamination on attempt 1 to verify automatic purity retry.
			return mapOutput{
				Mappings: []mapAssignment{{
					EntryID: "e-int-1", Action: "new", Kind: "rule", Polarity: "communicate",
					Text: "果酱熬煮必须按时搅拌锅底不област糊锅", CompactText: "果酱定时搅锅底",
				}},
				Merges:   []mapMerge{},
				Compacts: []mapCompact{{RuleID: locked.RuleID, CompactText: "企图覆盖用户手写"}},
			}, nil
		}
		return mapOutput{
			Mappings: []mapAssignment{
				{
					EntryID: "e-int-1", Action: "new", Kind: "rule", Polarity: "communicate",
					Text: "果酱熬煮期间定时搅拌保持锅底不粘", CompactText: "果酱定时搅拌防粘",
				},
				{
					EntryID: "e-s6-high", Action: "new", Kind: "rule", Polarity: "check",
					Text: "盆栽换土时必须优先铺好碎陶片", CompactText: "换土必先铺陶片",
				},
			},
			Merges:   []mapMerge{},
			Compacts: []mapCompact{{RuleID: locked.RuleID, CompactText: "企图覆盖用户手写"}},
		}, nil
	}}

	res, err := Map(context.Background(), st, s, MapOptions{
		Model:   m,
		Lang:    "zh-Hans",
		AsOfDay: "2026-11-18",
	})
	if err != nil {
		t.Fatalf("Map failed: %v", err)
	}
	if m.calls != 2 || res.ScriptContaminated != 1 || res.Created != 2 {
		t.Fatalf("expected 1 retry for script contamination and 2 created rules: calls=%d res=%+v", m.calls, res)
	}
	if s.Rules[locked.RuleID].CompactText != "用户手写锁定规则原文" {
		t.Fatalf("UserEdited T0 lock was overwritten: %q", s.Rules[locked.RuleID].CompactText)
	}
	if st.Entries["e-int-1"].LedgerRef == "" || st.Entries["e-s6-high"].LedgerRef == "" {
		t.Fatalf("expected LedgerRef backfilled on mapped entries: int=%q s6=%q",
			st.Entries["e-int-1"].LedgerRef, st.Entries["e-s6-high"].LedgerRef)
	}
	if st.Entries["e-s6-weak"].LedgerRef != "" || st.Entries["e-s6-no-quote"].LedgerRef != "" {
		t.Fatalf("uncorroborated S6 notes should not be mapped: weak=%q noQuote=%q",
			st.Entries["e-s6-weak"].LedgerRef, st.Entries["e-s6-no-quote"].LedgerRef)
	}
	if s.Rules[st.Entries["e-s6-high"].LedgerRef].Origin != OriginCorroboratedClue {
		t.Fatalf("corroborated S6 origin = %q, want %q", s.Rules[st.Entries["e-s6-high"].LedgerRef].Origin, OriginCorroboratedClue)
	}

	// Second Map call with unchanged inputs must skip model calls.
	res2, err := Map(context.Background(), st, s, MapOptions{Model: m, Lang: "zh-Hans", AsOfDay: "2026-11-18"})
	if err != nil || !res2.SkippedUnchanged || m.calls != 2 {
		t.Fatalf("expected unchanged signature skip: res2=%+v calls=%d err=%v", res2, m.calls, err)
	}
}

// Offline deterministic Map (Model==nil) still absorbs unmapped entries and generates CompactText.
func TestMapDeterministicOfflineFallback(t *testing.T) {
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"e-1": {
				ID: "e-1", Facet: entry.Interaction, Grain: entry.Class, Type: "correction",
				Text: "晾晒果干时摊成完整的一整层，不要只晒半边", Status: entry.Stable, Origin: entry.SelfReport,
				Count: 2, First: "2026-11-10", Last: "2026-11-12", Updated: "2026-11-12T00:00:00Z",
			},
		},
	}
	s := NewState()
	res, err := Map(context.Background(), st, s, MapOptions{AsOfDay: "2026-11-18"})
	if err != nil || res.Created != 1 || res.Compacted != 1 || res.Calls != 0 {
		t.Fatalf("offline Map failed: res=%+v err=%v", res, err)
	}
	if len(ExportResident(s)) != 1 || ExportResident(s)[0].CompactText == "" {
		t.Fatalf("expected active rule with CompactText: %+v", ExportResident(s))
	}
}

func hasProposalKind(ps []RuleProposal, kind string) bool {
	for _, p := range ps {
		if p.Kind == kind {
			return true
		}
	}
	return false
}
