package main

// v0.6 light UI: the promotion basis of a rule, distinct badges for user/seed [硬] and
// [硬·再犯升格] (violation_promoted) with a one-tap step-down, and the standing_auto_promote shadow-mode state.

import (
	"fmt"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
)

// isViolationPromotedHard reports whether r is a [硬] the engine escalated by itself (not a user/seed red line).
func isViolationPromotedHard(r *ledger.LedgerRule) bool {
	return r != nil && r.Status == ledger.StatusHard && r.HardReason == ledger.HardViolationPromoted
}

// ledgerRuleTag is the ledger page's tag of r: an automatic adjustment after repeated
// corrections for an engine escalation, else the kind tag.
func (t tr) ledgerRuleTag(r *ledger.LedgerRule) string {
	if isViolationPromotedHard(r) {
		return t.s("[多次纠正后调整]", "[Adjusted after repeated corrections]")
	}
	return t.ledgerKindTag(r.Kind, r.Status)
}

// promotionBasisText summarizes r's PromotionBasis: ISO weeks, scene types, non-S6 quotes and the method.
func (t tr) promotionBasisText(r *ledger.LedgerRule) string {
	if r == nil || r.PromotionBasis == nil {
		return ""
	}
	b := r.PromotionBasis
	src := t.s("非 S6", "non-S6")
	if r.Origin == ledger.OriginCorroboratedClue {
		src = t.s("S6 佐证", "S6 corroborated")
	}
	method := b.Method
	switch b.Method {
	case ledger.PromotionMethod1107Strict:
		method = t.s("严格自动晋升", "strict auto-promotion")
	case ledger.PromotionMethod2w2sRelaxed:
		method = t.s("2周2会话 自动", "2w2s auto")
	case ledger.PromotionMethodUser:
		method = t.s("用户确认", "user")
	case ledger.PromotionMethodSeed:
		method = t.s("种子确认", "seed")
	}
	return t.f("依据 %d 周 · %d 类场景 · 原话 %d · %s · %s", "basis %d weeks · %d scene types · %d quotes · %s · %s",
		b.ISOWeeks, len(b.SceneTypes), len(b.QuoteIDs), src, method)
}

// standingPromoteMode is the effective standing_auto_promote mode ("shadow" | "active").
func (a *app) standingPromoteMode() string {
	return ledger.NormalizeStandingAutoPromoteMode(a.ledgerPolicy().StandingAutoPromoteMode)
}

// shadowStatusRow shows the standing_auto_promote mode and, in shadow mode, how many rules wait for the gate to open.
// It evaluates the ledger alone (hydrated sets, no state scan), so it stays cheap on every render.
func (a *app) shadowStatusRow(t tr, ls *ledger.State) wire.Component {
	if a.standingPromoteMode() == ledger.StandingAutoPromoteActive {
		return wire.Component{Type: wire.ComponentRow,
			Title:    t.s("自动提高要求：已开启", "Automatic promotion: on"),
			Subtitle: t.s("通过全部安全检查的规则按严格条件生效", "Rules passing every safety check take effect under strict conditions"),
			Badge:    &wire.Badge{Text: t.s("已开启", "On"), Tone: wire.ToneCaution}}
	}
	standing, hard, hot := 0, 0, 0
	if ls != nil {
		standing, hard, hot = ls.ShadowPending(nil, a.localDay())
	}
	return wire.Component{Type: wire.ComponentRow,
		Title: t.s("仅记录建议，暂不自动生效", "Preview only"),
		Subtitle: t.f("有 %d 条建议正在观察（常规 %d · 必须遵守 %d · 高频 %d），只记录、不改变助手行为",
			"%d suggestions are being watched (regular %d · required %d · frequent %d); recorded only, no behaviour change",
			standing+hard+hot, standing, hard, hot),
		Badge: &wire.Badge{Text: t.s("预览", "Preview"), Tone: wire.ToneNeutral}}
}

// hardBadge distinguishes a user/seed required rule from an automatic adjustment.
func hardBadge(t tr, r *ledger.LedgerRule, standing bool) *wire.Badge {
	if isViolationPromotedHard(r) {
		text := t.s("多次纠正后调整", "Adjusted after corrections")
		if standing {
			text += t.s("·生效中", "·Active")
		}
		return &wire.Badge{Text: text, Tone: wire.ToneCaution}
	}
	if standing {
		return &wire.Badge{Text: t.s("必须遵守·生效中", "Required·Active"), Tone: wire.TonePositive}
	}
	return &wire.Badge{Text: t.ledgerStatusLabel(r.Status), Tone: wire.TonePositive}
}

// hardOriginLine explains where a required rule came from on the detail page.
func (t tr) hardOriginLine(r *ledger.LedgerRule) string {
	if r == nil || r.Status != ledger.StatusHard {
		return ""
	}
	if isViolationPromotedHard(r) {
		return t.s("因近期多次不符合而自动调整为必须遵守，不是你明确确认的要求；可以一键改回日常要求。",
			"Adjusted to required after repeated mismatches; this is not a requirement you confirmed explicitly. Change it back to everyday in one tap.")
	}
	who := strings.TrimSpace(r.HardReason)
	if who == "" {
		who = "user_confirmed"
	}
	return fmt.Sprintf("%s（%s）", t.s("必须遵守：你或初始设置确认的要求", "Required: confirmed by you or the initial setup"), who)
}
