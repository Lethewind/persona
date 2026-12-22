package main

// Rule & Guardrail Ledger page (Open: "ledger" and Open: "lr:<ruleID>"):
//   - Displays [硬] / [界] / [契] / [画] rules with evidence counts, ViolationCount, RecentViol14d,
//     and live ExitTrace standing/excluded disposition;
//   - Displays ExitTrace Top-20 non-standing important items with explicit exclusion reasons;
//   - Detail page closes the loop with confirm / promote-hard / demote / edit (T0 lock) / retire actions.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const ledgerRowsShown = 60

func ledgerCounts(ls *ledger.State) (hard, active, proposed, demoted, promoteDue int) {
	if ls == nil {
		return 0, 0, 0, 0, 0
	}
	for _, r := range ls.Rules {
		if r == nil || r.MergedInto != "" || r.Status == ledger.StatusRetired {
			continue
		}
		switch r.Status {
		case ledger.StatusHard:
			hard++
		case ledger.StatusActive:
			active++
		case ledger.StatusProposed:
			proposed++
		case ledger.StatusDemoted:
			demoted++
		}
		if r.Status != ledger.StatusHard && r.Status.Live() && rulePendingHardPromotion(r) {
			promoteDue++
		}
	}
	return
}

func rulePendingHardPromotion(r *ledger.LedgerRule) bool {
	if r == nil || r.Status == ledger.StatusHard {
		return false
	}
	return ledger.MeetsHardViolationThreshold(r, time.Now().UTC().Format("2006-01-02"))
}

func (a *app) ledgerPage(t tr, st *store.State) *wire.View {
	return a.ledgerPageCtx(context.Background(), t, st)
}

func (a *app) ledgerPageCtx(ctx context.Context, t tr, st *store.State) *wire.View {
	v := &wire.View{Title: t.s("规则与边界账本", "Rule & guardrail ledger")}
	v.Sections = append(v.Sections, a.rulebooksLedgerEntrySection(ctx, t))
	ls := a.ledgerSnapshot()
	if ls == nil {
		ls = ledger.NewState()
	}
	hard, active, proposed, demoted, promoteDue := ledgerCounts(ls)
	cands, traces := a.exitTraces(st)
	traceByID := make(map[string]entry.ExitTraceItem, len(traces))
	for _, trItem := range traces {
		traceByID[trItem.ID] = trItem
	}

	meta := t.f("必须遵守 %d · 日常要求 %d · 待确认 %d · 暂停 %d · 建议改为必须遵守 %d · 常驻记忆共 %d 条",
		"Required %d · Everyday %d · To confirm %d · Paused %d · Promotion due %d · Standing total %d",
		hard, active, proposed, demoted, promoteDue, len(cands))
	if ls.MappedAt != "" {
		meta += t.f(" · 最近映射 %s", " · last mapped %s", ls.MappedAt)
	}
	if ls.MappedRefused > 0 {
		meta += t.f(" · 映射拒答 %d 批", " · map refused %d", ls.MappedRefused)
	}
	v.Sections = append(v.Sections, wire.Section{
		Items: []wire.Component{
			secondary(meta),
			a.shadowStatusRow(t, ls),
			button(t.s("立即刷新账本映射", "Refresh ledger mapping"), "ledger:map", ""),
		},
	})

	rules := ls.Sorted(func(r *ledger.LedgerRule) bool {
		return r != nil && r.MergedInto == "" && r.Status != ledger.StatusRetired
	})
	var ruleRows []wire.Component
	for i, r := range rules {
		if i >= ledgerRowsShown {
			ruleRows = append(ruleRows, secondary(t.f("还有 %d 条规则", "%d more rules", len(rules)-i)))
			break
		}
		tag := t.ledgerRuleTag(r)
		title := fmt.Sprintf("%s %s", tag, short(r.EffectiveText(), 96))
		subParts := []string{
			t.ledgerStatusLabel(r.Status),
			t.f("证据 %d", "ev %d", r.EvidenceCount),
		}
		if r.ViolationCount > 0 || r.RecentViol14d > 0 {
			subParts = append(subParts, t.f("不符合 %d（近14天 %d）", "mismatches %d (14d %d)", r.ViolationCount, r.RecentViol14d))
		}
		if r.CounterCount > 0 {
			subParts = append(subParts, t.f("反例 %d", "counter %d", r.CounterCount))
		}
		if r.Scope != "" && r.Scope != "global" {
			subParts = append(subParts, r.Scope)
		}
		if ti, ok := traceByID[r.ID]; ok {
			slotText := t.exitDispLabel(ti.Disposition)
			if ti.Slot != "" {
				slotText += " (" + ti.Slot + ")"
			} else if ti.ExcludeReason != "" {
				slotText += " · " + t.exitReasonLabel(ti.ExcludeReason)
			}
			subParts = append(subParts, slotText)
		}
		if basis := t.promotionBasisText(r); basis != "" {
			subParts = append(subParts, basis)
		}
		if r.UserEdited {
			subParts = append(subParts, t.s("你改过", "edited"))
		}
		badge := ledgerRuleBadge(t, r, traceByID[r.ID])
		ruleRows = append(ruleRows, row(
			title,
			short(strings.Join(subParts, " · "), 300),
			badge,
			ext.Open("open:lr:"+r.ID, "", page{Tab: tabStart, Open: "lr:" + r.ID}, short(r.EffectiveText(), 20)),
		))
	}
	if len(ruleRows) == 0 {
		ruleRows = append(ruleRows, empty(t.s("账本里还没有规则：随着日常纠正、防误读边界沉淀或导入种子，规则会按 Clock A 自动入账。",
			"No rules in the ledger yet: corrections, anti-misread guardrails, and seeds accumulate here on Clock A.")))
	}
	v.Sections = append(v.Sections, wire.Section{
		Title: t.f("规则与边界账本（%d）", "Rules & guardrails (%d)", len(rules)),
		Footer: t.s("规则不会因为最近没提到而自动失效；点开任意一条可以确认、改为必须遵守、暂停、编辑锁定或标记有误。",
			"Rules do not expire just because they are not mentioned recently; open any rule to confirm, mark required, pause, edit/lock, or retire it."),
		Items: ruleRows,
	})

	// ExitTrace Top-20 non-standing important items & exclusion reasons.
	topExcl := memsrc.TopExcludedTraces(traces, 20)
	var traceRows []wire.Component
	for _, ti := range topExcl {
		subParts := []string{
			ti.ID,
			ti.Kind,
			t.exitDispLabel(ti.Disposition),
		}
		if ti.ExcludeReason != "" {
			subParts = append(subParts, t.exitReasonLabel(ti.ExcludeReason))
		}
		if ti.CoveredBy != "" {
			subParts = append(subParts, t.s("覆盖项：", "covered by ")+ti.CoveredBy)
		}
		var act *wire.Action
		if ls.Rules[ti.ID] != nil {
			act = ext.Open("open:trace:"+hashKey(ti.ID), "", page{Tab: tabStart, Open: "lr:" + ti.ID}, short(ti.Text, 20))
		} else if st != nil && st.Entries[ti.ID] != nil {
			e := st.Entries[ti.ID]
			act = ext.Open("open:trace:"+hashKey(ti.ID), "", page{Tab: tabFacets, Facet: string(e.Facet), Open: "e:" + ti.ID}, short(ti.Text, 20))
		}
		title := short(ti.Text, 96)
		if title == "" {
			title = ti.ID
		}
		traceRows = append(traceRows, row(
			title,
			short(strings.Join(subParts, " · "), 300),
			&wire.Badge{Text: t.exitDispLabel(ti.Disposition), Tone: wire.ToneNeutral},
			act,
		))
	}
	if len(traceRows) == 0 {
		traceRows = append(traceRows, secondary(t.s("当前没有被排除在常驻之外的重要条目。", "No important non-standing items to report right now.")))
	}
	v.Sections = append(v.Sections, wire.Section{
		Title: t.f("没有放进常驻记忆的重要条目（已展示 %d 条，最多 20 条）", "Important items left out of standing memory (showing %d, up to 20)", len(topExcl)),
		Footer: t.s("说明每条重要规则、画像或人物条目为什么没有进入本轮常驻记忆（篇幅、使用场景限制、反例、待确认等）。",
			"Explains why important rules, portrait claims, or person portraits are not in the standing block (length, scene limits, counter-evidence, pending confirm, etc.)."),
		Items: traceRows,
	})
	return v
}

func ledgerRuleBadge(t tr, r *ledger.LedgerRule, ti entry.ExitTraceItem) *wire.Badge {
	if rulePendingHardPromotion(r) {
		return &wire.Badge{Text: t.s("建议改为必须遵守", "Make required?"), Tone: wire.ToneDanger}
	}
	if ti.Disposition == entry.ExitDispStanding {
		if r.Status == ledger.StatusHard {
			return hardBadge(t, r, true)
		}
		return &wire.Badge{Text: t.s("常驻生效", "Standing"), Tone: wire.TonePositive}
	}
	switch r.Status {
	case ledger.StatusHard:
		return hardBadge(t, r, false)
	case ledger.StatusActive:
		return &wire.Badge{Text: t.ledgerStatusLabel(r.Status), Tone: wire.TonePositive}
	case ledger.StatusProposed:
		return &wire.Badge{Text: t.s("待确认", "Proposed"), Tone: wire.ToneCaution}
	case ledger.StatusDemoted:
		return &wire.Badge{Text: t.ledgerStatusLabel(r.Status), Tone: wire.ToneCaution}
	default:
		return &wire.Badge{Text: t.ledgerStatusLabel(r.Status), Tone: wire.ToneNeutral}
	}
}

// ledgerRulePage renders one ledger rule with editable wording, counters, ExitTrace disposition,
// quotes, and full confirm/promote/demote/edit/retire actions (Open: "lr:<ruleID>").
func (a *app) ledgerRulePage(t tr, st *store.State, id string) *wire.View {
	ls := a.ledgerSnapshot()
	var r *ledger.LedgerRule
	if ls != nil {
		r = ls.Resolve(id)
	}
	if r == nil {
		return &wire.View{Title: t.s("不见了", "Gone"), Sections: []wire.Section{{Items: []wire.Component{empty(t.s("这条账本规则不见了", "This ledger rule is gone"))}}}}
	}
	v := &wire.View{Title: fmt.Sprintf("%s %s", t.ledgerRuleTag(r), r.ID)}

	info := []wire.Component{
		{Type: wire.ComponentField, Name: "text", Label: t.ledgerKindLabel(r.Kind), Kind: wire.FieldKindMultiline, Value: short(r.Text, 1900)},
	}
	if r.CompactText != "" && r.CompactText != r.Text {
		info = append(info, secondary(t.s("常驻精简表述：", "Standing compact text: ")+short(r.CompactText, 500)))
	}
	facts := []string{
		t.ledgerKindLabel(r.Kind),
		t.ledgerStatusLabel(r.Status),
		t.s("范围 ", "scope ") + r.Scope,
		t.f("累计证据 %d（%d 天）", "evidence %d (%d days)", r.EvidenceCount, len(r.DistinctDays)),
		t.f("不符合 %d（近14天 %d）", "mismatches %d (14d %d)", r.ViolationCount, r.RecentViol14d),
		t.f("反例 %d", "counters %d", r.CounterCount),
	}
	if r.Polarity != "" {
		facts = append(facts, t.s("极性 ", "polarity ")+r.Polarity)
	}
	if r.FirstSeen != "" {
		facts = append(facts, r.FirstSeen+" → "+r.LastEvidenceAt)
	}
	info = append(info, secondary(strings.Join(facts, " · ")))
	if basis := t.promotionBasisText(r); basis != "" {
		info = append(info, secondary(basis))
	}
	if line := t.hardOriginLine(r); line != "" {
		info = append(info, secondary(line))
	}

	if r.Exception != "" {
		info = append(info, secondary(t.s("例外：", "Exception: ")+short(r.Exception, 400)))
	}
	for _, pole := range r.Poles {
		info = append(info, secondary(t.f("张力：当「%s」→ %s", "Pole: when \"%s\" -> %s", pole.When, pole.Choice)))
	}
	if r.UserEdited {
		info = append(info, secondary(t.s("已由你编辑锁定，后续自动整理不会覆盖正文。", "Locked by your edit; automated passes will not overwrite it.")))
	}
	if rulePendingHardPromotion(r) {
		info = append(info, toned(t.s("最近多次没有按这条要求做，可以把它设为必须遵守，回答时会优先考虑。",
			"Repeated mismatches recently; consider marking this required so it takes priority in answers."), wire.ToneDanger))
	}
	_, traces := a.exitTraces(st)
	for _, ti := range traces {
		if ti.ID == r.ID {
			line := t.s("常驻落点：", "Exit placement: ") + t.exitDispLabel(ti.Disposition)
			if ti.Slot != "" {
				line += " (" + ti.Slot + ")"
			}
			if ti.ExcludeReason != "" {
				line += " · " + t.exitReasonLabel(ti.ExcludeReason)
			}
			if ti.CoveredBy != "" {
				line += " · " + t.s("覆盖项：", "covered by ") + ti.CoveredBy
			}
			info = append(info, secondary(line))
			break
		}
	}
	v.Sections = append(v.Sections, wire.Section{Items: info})

	acts := []wire.Component{
		{Type: wire.ComponentButton, Title: t.s("保存编辑（锁定表述）", "Save edit (lock wording)"), Action: &wire.Action{ID: "ledger:edit:" + r.ID, Submit: true}},
	}
	if r.Status == ledger.StatusProposed || r.Status == ledger.StatusDemoted {
		acts = append(acts, button(t.s("确认生效", "Confirm active"), "ledger:confirm:"+r.ID, ""))
	}
	if r.Status != ledger.StatusHard && r.Status != ledger.StatusRetired {
		acts = append(acts, button(t.s("设为必须遵守", "Mark as required"), "ledger:promote:"+r.ID, ""))
	}
	if r.Status == ledger.StatusHard {
		if isViolationPromotedHard(r) {
			acts = append(acts, button(t.s("改回日常要求（撤销自动调整）", "Back to everyday (undo automatic adjustment)"), "ledger:unhard:"+r.ID, ""))
		} else {
			acts = append(acts, button(t.s("取消必须遵守（回到日常要求）", "Remove required status (back to everyday)"), "ledger:unhard:"+r.ID, ""))
		}
	}
	if r.Status == ledger.StatusActive || r.Status == ledger.StatusHard {
		acts = append(acts, button(t.s("暂停使用（移出优先记忆）", "Pause (out of priority memory)"), "ledger:demote:"+r.ID, ""))
	}
	if r.Status != ledger.StatusRetired {
		acts = append(acts, button(t.s("标错 / 移出账本", "Mark wrong / Retire"), "ledger:retire:"+r.ID,
			t.s("标错后立即撤出常驻并退役，确定？", "Retiring withdraws it from standing immediately. Sure?")))
	}
	v.Sections = append(v.Sections, wire.Section{Title: t.s("规则操作", "Rule actions"), Items: acts})

	if len(r.ViolationEvents) > 0 {
		var rows []wire.Component
		for i := len(r.ViolationEvents) - 1; i >= 0 && len(rows) < 8; i-- {
			ev := r.ViolationEvents[i]
			q := ev.Quote
			if q == "" {
				q = ev.ID
			}
			rows = append(rows, row("「"+short(q, 140)+"」", ev.Day, nil, nil))
		}
		v.Sections = append(v.Sections, wire.Section{Title: t.f("违规 / 纠正记录（%d）", "Violation sightings (%d)", r.ViolationCount), Items: rows})
	}
	if len(r.CounterEvents) > 0 {
		var rows []wire.Component
		for i := len(r.CounterEvents) - 1; i >= 0 && len(rows) < 8; i-- {
			ev := r.CounterEvents[i]
			q := ev.Quote
			if q == "" {
				q = ev.ID
			}
			rows = append(rows, row("「"+short(q, 140)+"」", ev.Day, nil, nil))
		}
		v.Sections = append(v.Sections, wire.Section{Title: t.f("反例记录（%d）", "Counter-examples (%d)", r.CounterCount), Items: rows})
	}
	if len(r.EvidenceIDs) > 0 && st != nil {
		var refs []wire.Component
		for _, eid := range r.EvidenceIDs {
			if e := st.Entries[eid]; e != nil {
				refs = append(refs, entryRow(t, e, nil, page{Tab: tabFacets, Facet: string(e.Facet)}))
				if len(refs) >= 10 {
					break
				}
			}
		}
		if len(refs) > 0 {
			v.Sections = append(v.Sections, wire.Section{Title: t.s("关联原始条目", "Backing entries"), Items: refs})
		}
	}
	return v
}
