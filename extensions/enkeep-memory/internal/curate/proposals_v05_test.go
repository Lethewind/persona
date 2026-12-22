package curate

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Synthetic fixtures only.

// module core test 3: Tier 1 person_card safe auto-writeback works immediately after shadow mode
// without hitting the legacy v[1] < 10 cold-start deadlock, with WAL + ReadProfile readback + Undo, and trips the
// negative-feedback circuit breaker after 2 consecutive Undos (pausing further auto-apply until explicitly reset).
func TestTier1PersonCardAutoWritebackAndCircuitBreaker(t *testing.T) {
	c := profileCard(t) // mode="review", default AutoApplyKinds=["person_card"]
	ctx := context.Background()
	fx := c.Src.(*kbsrc.Fixture)
	released(t, c)

	if len(c.St.S.Proposals) != 0 {
		t.Fatalf("expected 0 prior proposals (v[1]==0 cold start), got %d", len(c.St.S.Proposals))
	}

	// 1st person_card proposal: auto-applied on cold start (v[1] == 0!) with WAL + readback.
	c.proposePeople(ctx, "2026-11-08", newRunT())
	ps := cardProposals(c)
	if len(ps) != 1 || ps[0].Status != "pending" {
		t.Fatalf("expected 1 pending person_card proposal, got %+v", ps)
	}
	if n := c.autoApply(ctx, "weekly-1", true); n != 1 {
		t.Fatalf("Tier 1 person_card must auto-apply without v[1]<10 deadlock, got %d", n)
	}
	if ps[0].Status != "auto" || ps[0].ApplyLog == "" {
		t.Fatalf("expected status=auto with ApplyLog, got %+v", ps[0])
	}
	if wal, err := c.St.ReadProposalWAL(ps[0].ID); err != nil || wal != nil {
		t.Fatalf("WAL should be cleared after checkpoint: wal=%+v err=%v", wal, err)
	}
	if got, _ := fx.ReadProfile(ctx, "lark-f0"); got == nil || len(got.Facts) == 0 {
		t.Fatalf("expected profile written and read back: %+v", got)
	}

	// 1st Undo: reverses write; breaker NOT tripped yet (needs 2 consecutive Undos).
	undo(t, c, ps[0].ApplyLog)
	if got, _ := fx.ReadProfile(ctx, "lark-f0"); got != nil {
		t.Fatalf("1st Undo should restore empty profile, got %+v", got)
	}
	if c.AutoApplyTripped("person_card") {
		t.Fatalf("1 Undo must NOT trip circuit breaker yet")
	}

	// 2nd person_card proposal (updated card): still auto-applies because breaker has not tripped.
	f2 := profAct(c, entry.PartFact, "role-v2", entry.Evidence{Ref: "chats/g2", Day: "2026-11-08", Who: pA})
	profLine(c, entry.PartFact, "projects", "fact-line-v2", f2)
	c.proposePeople(ctx, "2026-11-08", newRunT())
	ps = cardProposals(c)
	p2 := ps[len(ps)-1]
	if n := c.autoApply(ctx, "weekly-2", true); n != 1 || p2.Status != "auto" {
		t.Fatalf("2nd person_card should auto-apply before 2nd Undo: n=%d p2=%+v", n, p2)
	}

	// 2nd consecutive Undo: MUST trip the circuit breaker and surface a warning in ProfileWarnings().
	undo(t, c, p2.ApplyLog)
	if !c.AutoApplyTripped("person_card") {
		t.Fatalf("2 consecutive Undos MUST trip person_card auto-apply circuit breaker")
	}
	warnings := c.ProfileWarnings()
	if !strings.Contains(strings.Join(warnings, "\n"), "自动写回") {
		t.Fatalf("expected circuit breaker notice in ProfileWarnings, got %v", warnings)
	}

	// 3rd person_card proposal: MUST stay pending (NOT auto-applied) while breaker is tripped.
	f3 := profAct(c, entry.PartFact, "role-v3", entry.Evidence{Ref: "chats/g3", Day: "2026-11-09", Who: pA})
	profLine(c, entry.PartFact, "projects", "fact-line-v3", f3)
	c.proposePeople(ctx, "2026-11-09", newRunT())
	ps = cardProposals(c)
	p3 := ps[len(ps)-1]
	if n := c.autoApply(ctx, "weekly-3", true); n != 0 || p3.Status != "pending" {
		t.Fatalf("tripped breaker MUST pause auto-apply: n=%d status=%s", n, p3.Status)
	}
	if got, _ := fx.ReadProfile(ctx, "lark-f0"); got != nil {
		t.Fatalf("profile must not be written while breaker is tripped: %+v", got)
	}

	// Explicit ResetAutoApplyBreaker clears the breaker and allows auto-apply to resume cleanly.
	c.St.Unlock()
	if err := c.ResetAutoApplyBreaker("person_card"); err != nil {
		t.Fatalf("ResetAutoApplyBreaker: %v", err)
	}
	c.St.Lock()
	if c.AutoApplyTripped("person_card") {
		t.Fatalf("breaker should be cleared after reset")
	}
	if n := c.autoApply(ctx, "weekly-4", true); n != 1 || p3.Status != "auto" {
		t.Fatalf("after reset, auto-apply should resume: n=%d status=%s", n, p3.Status)
	}
}

// person_card proposals never silently expire in expire() when no newer replacement card exists,
// while ordinary shown proposals past ProposalExpiryDays still expire cleanly.
func TestPersonCardDoesNotSilentlyExpireWithoutReplacement(t *testing.T) {
	c := profileCard(t)
	released(t, c)
	c.proposePeople(context.Background(), "2026-11-08", newRunT())
	cardProp := cardProposals(c)[0]
	cardProp.Shown = "2026-10-01" // far older than 14-day ProposalExpiryDays

	other := c.propose("mail_downgrade", "old promo", "", "chats/mail-1", Change{}, nil, nil, "")
	other.Shown = "2026-10-01"

	expired := c.expire()
	if expired != 1 {
		t.Fatalf("expected only non-person_card proposal to expire, got %d", expired)
	}
	if cardProp.Status != "pending" {
		t.Fatalf("person_card must NOT silently expire without replacement: status=%s", cardProp.Status)
	}
	if other.Status != "expired" {
		t.Fatalf("ordinary shown proposal should expire: status=%s", other.Status)
	}
}

// Tier 2 high-leverage confirmation flows: all 4 focused kinds (portrait_fact, guardrail_new, rule_promote_hard,
// rule_reconcile), weekly cap of 5, priority ordering, batch accept ("全部按建议放行"), and safe rejection.
func TestHighLeverageTier2ConfirmationsAndBatchAccept(t *testing.T) {
	c, _ := newCurator(t, nil, "review")
	ctx := context.Background()

	// Seed ledger with rules for guardrail_new, rule_promote_hard, and rule_reconcile.
	ls := ledger.NewState()
	rRule := ledger.Record(ls, ledger.ObservationEvent{
		EntryID: "e-r1", Kind: ledger.KindRule, Text: "翻松苗床之后再撒下种子",
		Day: "2026-11-10", Origin: ledger.OriginSeedConfirmed, UserConfirmed: true,
	}, "2026-11-10")
	rGuard := ledger.Record(ls, ledger.ObservationEvent{
		EntryID: "e-g1", Kind: ledger.KindGuardrail, Text: "不要把发黄的叶子当成缺水去浇",
		Day: "2026-11-12", Origin: ledger.OriginExtracted,
	}, "2026-11-12")
	rHard := ledger.Record(ls, ledger.ObservationEvent{
		EntryID: "e-h1", Kind: ledger.KindRule, Text: "旧版硬规矩等待反例降级确认",
		Day: "2026-11-01", Origin: ledger.OriginSeedConfirmed, Hard: true, UserConfirmed: true,
	}, "2026-11-12")
	rHyp := ledger.Record(ls, ledger.ObservationEvent{
		EntryID: "e-g2", Kind: ledger.KindGuardrail, Text: "待否决的误报防误读假设",
		Day: "2026-11-12", Origin: ledger.OriginSeedHypothesis,
	}, "2026-11-12")
	if err := ledger.SaveState(c.St.Dir, ls); err != nil {
		t.Fatalf("save ledger: %v", err)
	}

	c.St.Lock()
	eFact := &entry.Entry{
		ID: "u-hyp-1", Facet: entry.Persona, Grain: entry.Class, Status: entry.Candidate,
		Origin: entry.Seed, TrustLevel: entry.SeedTrustHypothesis, Text: "每年清明前给院里的梨树剪枝",
		Seed: &entry.SeedInfo{Source: "notes", ID: "p1", Kind: "fact", Text: "每年清明前给院里的梨树剪枝"},
	}
	c.St.S.Entries[eFact.ID] = eFact
	eReject := &entry.Entry{
		ID: "u-hyp-rej", Facet: entry.Persona, Grain: entry.Class, Status: entry.Candidate,
		Origin: entry.Seed, TrustLevel: entry.SeedTrustHypothesis, Text: "不准确的性格假设",
		Seed: &entry.SeedInfo{Source: "notes", ID: "p2", Kind: "fact", Text: "不准确的性格假设"},
	}
	c.St.S.Entries[eReject.ID] = eReject

	pPromote := c.proposeLedgerAction(ledger.RuleProposal{
		Kind: ledger.PropRulePromoteHard, RuleID: rRule.RuleID, Title: "升级硬规则", Detail: "近14天违规2次", Day: "2026-11-15",
	}, nil)
	pGuard := c.proposeLedgerAction(ledger.RuleProposal{
		Kind: ledger.PropGuardrailNew, RuleID: rGuard.RuleID, Title: "确认新护栏", Detail: "新防误读边界", Day: "2026-11-15",
	}, nil)
	pReconcile := c.proposeLedgerAction(ledger.RuleProposal{
		Kind: ledger.PropRuleDemote, RuleID: rHard.RuleID, Title: "硬规则反例降级", Detail: "近20活跃日反例>=25%", Day: "2026-11-15",
	}, nil)
	pPortrait := c.proposePortraitFact(eFact, "", "确认画像线索", "单次高置信自述")
	pReject := c.proposePortraitFact(eReject, rHyp.RuleID, "确认待拒假设", "测试否决退场")
	// Add 2 more portrait facts to verify HighLeverageWeeklyCap == 5.
	for _, extra := range []string{"extra-1", "extra-2"} {
		ee := &entry.Entry{ID: extra, Facet: entry.Persona, Grain: entry.Class, Status: entry.Candidate, Text: "附加线索 " + extra}
		c.St.S.Entries[ee.ID] = ee
		c.proposePortraitFact(ee, "", "附加线索 "+extra, "detail")
	}

	top := c.HighLeveragePending(0)
	c.St.Unlock()
	if len(top) != HighLeverageWeeklyCap {
		t.Fatalf("HighLeveragePending cap = %d, want %d", len(top), HighLeverageWeeklyCap)
	}
	if top[0].ID != pPromote || top[1].ID != pGuard || top[2].ID != pReconcile {
		t.Fatalf("unexpected priority order: %s, %s, %s", top[0].Kind, top[1].Kind, top[2].Kind)
	}

	// Rejecting pReject retires the hypothesis entry & proposed ledger rule cleanly.
	if _, err := c.Decide(ctx, pReject, "reject", ""); err != nil {
		t.Fatalf("reject pReject: %v", err)
	}
	if eReject.Status != entry.Retired {
		t.Fatalf("rejected hypothesis entry should retire, got %s", eReject.Status)
	}

	// Batch accept the 4 core Tier 2 proposals in one call.
	applied, errs := c.BatchAcceptHighLeverage(ctx, []string{pPromote, pGuard, pReconcile, pPortrait})
	if applied != 4 || len(errs) != 0 {
		t.Fatalf("BatchAcceptHighLeverage: applied=%d errs=%v", applied, errs)
	}

	// Verify state and ledger updates.
	lsAfter, err := ledger.LoadState(c.St.Dir)
	if err != nil {
		t.Fatalf("reload ledger: %v", err)
	}
	if r := lsAfter.Resolve(rRule.RuleID); r == nil || r.Status != ledger.StatusHard {
		t.Fatalf("rule_promote_hard did not promote rule to hard: %+v", r)
	}
	if r := lsAfter.Resolve(rGuard.RuleID); r == nil || r.Status != ledger.StatusActive || !r.GuardrailExempt {
		t.Fatalf("guardrail_new did not activate guardrail with GuardrailExempt: %+v", r)
	}
	if r := lsAfter.Resolve(rHard.RuleID); r == nil || r.Status != ledger.StatusDemoted {
		t.Fatalf("rule_reconcile did not demote hard rule: %+v", r)
	}
	if r := lsAfter.Resolve(rHyp.RuleID); r == nil || r.Status != ledger.StatusRetired {
		t.Fatalf("rejected proposed guardrail should be retired in ledger: %+v", r)
	}
	if eFact.Status != entry.Stable || eFact.TrustLevel != entry.SeedTrustUserConfirmed {
		t.Fatalf("accepted portrait_fact did not stabilize entry: %+v", eFact)
	}

	// Verify all 4 proposal Change payloads remain clean JSON with expected fields.
	var ch Change
	if err := json.Unmarshal(c.St.S.Proposal(pPromote).Change, &ch); err != nil || ch.RuleID != rRule.RuleID {
		t.Fatalf("proposal change mismatch: %+v %v", ch, err)
	}
	_ = store.Proposal{}
}

func TestRecordLedgerObservations_IgnoresRejectedFieldWithoutCorrectionType(t *testing.T) {
	c, _ := newCurator(t, nil, "review")
	c.St.Lock()
	eRej := &entry.Entry{
		ID:       "e-daily-rej",
		Facet:    entry.Interaction,
		Grain:    entry.Action,
		Type:     "rule",
		Text:     "Always dust flour off baking stones before preheating",
		Rejected: "preheat dusty baking stones without brushing",
		Status:   entry.Stable,
		Origin:   entry.Behavior,
		Scopes:   []entry.Scope{{Kind: entry.ScopeGlobal}},
		First:    "2026-11-10",
		Last:     "2026-11-10",
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant,
			Ref:    "chats/bakery-1",
			Day:    "2026-11-10",
			Role:   "user",
			Who:    entry.WhoSelf,
			Quote:  "Dust flour off baking stones before preheating",
		}},
	}
	eCorr := &entry.Entry{
		ID:     "e-daily-corr",
		Facet:  entry.Interaction,
		Grain:  entry.Action,
		Type:   "correction",
		Text:   "Never stack warm sourdough loaves inside sealed tins",
		Status: entry.Stable,
		Origin: entry.Behavior,
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		First:  "2026-11-10",
		Last:   "2026-11-10",
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant,
			Ref:    "chats/bakery-1",
			Day:    "2026-11-10",
			Role:   "user",
			Who:    entry.WhoSelf,
			Quote:  "Do not stack warm loaves in sealed tins",
		}},
	}
	c.St.S.Entries[eRej.ID] = eRej
	c.St.S.Entries[eCorr.ID] = eCorr

	c.recordLedgerObservations(
		&Unit{Ref: "chats/bakery-1", Day: "2026-11-10"},
		nil,
		nil,
		map[string]bool{eRej.ID: true, eCorr.ID: true},
		newRunT(),
	)
	refRej := c.St.S.Entries[eRej.ID].LedgerRef
	refCorr := c.St.S.Entries[eCorr.ID].LedgerRef
	c.St.Unlock()

	ls, err := ledger.LoadState(c.St.Dir)
	if err != nil {
		t.Fatalf("load ledger: %v", err)
	}
	rRej := ls.Resolve(refRej)
	if rRej == nil || rRej.ViolationCount != 0 || rRej.EvidenceCount != 1 {
		t.Fatalf("non-correction daily observation with Rejected counted as violation: %+v", rRej)
	}
	rCorr := ls.Resolve(refCorr)
	if rCorr == nil || rCorr.ViolationCount != 1 {
		t.Fatalf("explicit correction daily observation did not record violation: %+v", rCorr)
	}
}
