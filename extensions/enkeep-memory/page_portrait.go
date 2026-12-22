package main

// "My Portrait" page (Open: "portrait" and Open: "pt:<claimID>"):
//   - Header meta (confirmed / anti-misread guardrails / private dims / updated time) + "Refresh portrait" button;
//   - 1. Anti-misread guardrails (pinned at top) with standing/pending status badges;
//   - 2. Who I am (pure BioOverview + 5 general dimensions), each claim tappable for provenance & Right/Wrong/Edit;
//   - 3. Pending portrait clues with one-tap "Confirm all high-confidence self-statements" + inline Right/Wrong;
//   - 4. Controlled private dimensions (4 categories) with strict scene-gating footer.

import (
	"fmt"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	portraitGeneralClaimsCap   = 6
	portraitGuardrailsCap      = 12
	portraitPendingClaimsCap   = 15
	portraitSensitiveClaimsCap = 6
)

func (a *app) portraitPage(t tr, st *store.State) *wire.View {
	pt := a.portraitSnapshot(st)
	if pt == nil {
		pt = portrait.New(a.prefLang())
	}
	v := &wire.View{Title: t.s("我的画像", "My portrait")}

	// Header meta & immediate refresh button.
	updated := t.s("尚未生成", "not generated yet")
	if len(pt.GeneratedAt) >= 16 {
		updated = strings.Replace(pt.GeneratedAt[:16], "T", " ", 1) + " UTC"
	} else if pt.DataThrough != "" {
		updated = pt.DataThrough
	}
	modeLabel := t.s("条目直出", "deterministic")
	if pt.Mode == portrait.ModeModel {
		modeLabel = t.s("模型综述", "synthesized")
	}
	meta := t.f("已确认 %d 条 · 防误读边界 %d 条 · 私人维度 %d 条 · %s · 更新于 %s",
		"%d confirmed · %d guardrails · %d private · %s · updated %s",
		pt.ConfirmedCount, pt.GuardrailCount, pt.SensitiveCount, modeLabel, updated)
	if pt.DataThrough != "" {
		meta += t.f("（数据至 %s）", " (data through %s)", pt.DataThrough)
	}
	v.Sections = append(v.Sections, wire.Section{
		Items: []wire.Component{
			secondary(meta),
			button(t.s("立即刷新画像", "Refresh portrait now"), "portrait:refresh", ""),
		},
	})

	// 1. Anti-misread guardrails (pinned at top).
	v.Sections = append(v.Sections, a.portraitGuardrailsSection(t, pt))

	// 2. Who I am (BioOverview + 5 general dimensions).
	var bioItems []wire.Component
	if strings.TrimSpace(pt.BioOverview) != "" {
		bioItems = append(bioItems, text(short(pt.BioOverview, 1900)))
	} else {
		bioItems = append(bioItems, empty(t.s("还没有足够的已确认画像线索来生成「我是谁」总览", "Not enough confirmed portrait claims for a \"Who I am\" overview yet")),
			secondary(t.s("无需外部导入：随着你在对话里的直接自述或确认下方画像线索，这里会自然长出关于你是谁的综述。",
				"No external import needed: as you share direct self-statements or confirm clues below, your overview grows here.")))
	}
	v.Sections = append(v.Sections, wire.Section{
		Title: t.s("我是谁（总览）", "Who I am (overview)"),
		Footer: t.s("纯人像综述，不包含 AI 协作规矩、工具命令或私人敏感事实。",
			"Pure personal overview; excludes AI collaboration rules, tool commands, and private sensitive facts."),
		Items: bioItems,
	})

	for _, dim := range portrait.GeneralDims {
		sec, ok := pt.Section(dim)
		var items []wire.Component
		if ok && strings.TrimSpace(sec.Summary) != "" {
			items = append(items, secondary(short(sec.Summary, 400)))
		}
		shown := 0
		totalConfirmed := 0
		if ok {
			for _, cl := range sec.Claims {
				if cl.Status != entry.PortraitStatusConfirmed {
					continue
				}
				totalConfirmed++
				if shown >= portraitGeneralClaimsCap {
					continue
				}
				shown++
				items = append(items, portraitClaimRow(t, cl, false))
			}
		}
		if totalConfirmed > shown {
			items = append(items, secondary(t.f("还有 %d 条已确认线索", "%d more confirmed claims", totalConfirmed-shown)))
		}
		if len(items) == 0 {
			items = append(items, secondary(t.s("这一维还没有已确认条目，留空不填泛泛默认。",
				"No confirmed claims in this dimension yet; left blank instead of generic defaults.")))
		}
		v.Sections = append(v.Sections, wire.Section{
			Title: t.portraitDimLabel(dim),
			Footer: t.s("点开任意一条可展开原话出处，并进行「对 / 不对 / 改」。",
				"Open any claim to inspect original quotes and mark Right, Wrong, or Edit."),
			Items: items,
		})
	}

	// 3. Pending portrait clues with one-tap batch confirm for high-confidence self-statements.
	pending := pt.PendingClaims()
	var highSelf int
	for _, cl := range pending {
		if cl.SourceKind == portrait.SourceSelfStatement && cl.Confidence == portrait.ConfidenceHigh {
			highSelf++
		}
	}
	var pendItems []wire.Component
	if highSelf > 0 {
		pendItems = append(pendItems, button(
			t.f("确认全部高置信自述（%d 条）", "Confirm all high-confidence self-statements (%d)", highSelf),
			"portrait:confirm_all_high", "",
		))
	}
	if len(pending) == 0 {
		pendItems = append(pendItems, secondary(t.s("当前没有待确认的画像线索。", "No pending portrait clues right now.")))
	} else {
		shown := 0
		for _, cl := range pending {
			if shown >= portraitPendingClaimsCap {
				pendItems = append(pendItems, secondary(t.f("还有 %d 条待确认线索", "%d more pending clues", len(pending)-shown)))
				break
			}
			shown++
			subParts := []string{t.portraitDimLabel(cl.Dimension), t.portraitSourceLabel(cl.SourceKind)}
			if len(cl.Quotes) > 0 && strings.TrimSpace(cl.Quotes[0].Text) != "" {
				q := cl.Quotes[0]
				quoteMeta := strings.Join(nonEmpty(q.Source, q.Day), " ")
				if quoteMeta != "" {
					subParts = append(subParts, fmt.Sprintf("「%s」（%s）", short(q.Text, 80), quoteMeta))
				} else {
					subParts = append(subParts, fmt.Sprintf("「%s」", short(q.Text, 80)))
				}
			}
			pendItems = append(pendItems,
				row(short(cl.Shown(), 100), short(strings.Join(subParts, " · "), 300),
					&wire.Badge{Text: t.s("待确认", "Pending"), Tone: wire.ToneCaution},
					ext.Open("open:pt:"+cl.ID, "", page{Tab: tabStart, Open: "pt:" + cl.ID}, short(cl.Shown(), 20))),
				button(t.s("对 · 确认入画像", "Right · Confirm"), "portrait:confirm:"+cl.ID, ""),
				button(t.s("不对 · 移出", "Wrong · Remove"), "portrait:reject:"+cl.ID, ""),
			)
		}
	}
	v.Sections = append(v.Sections, wire.Section{
		Title: t.f("待你确认的画像线索（%d）", "Portrait clues awaiting confirmation (%d)", len(pending)),
		Footer: t.s("单次高置信自述与历史假设先停留在这里，不直接写进常驻；确认后立即生效。",
			"Single high-confidence self-statements and imported hypotheses stay here out of standing memory until you confirm them."),
		Items: pendItems,
	})

	// 4. Controlled private dimensions (4 categories, strict scene-gating footer).
	var sensItems []wire.Component
	for _, dim := range portrait.SensitiveDims {
		sec, ok := pt.Section(dim)
		var live []portrait.PortraitClaim
		if ok {
			for _, cl := range sec.Claims {
				if cl.Status != entry.PortraitStatusRejected {
					live = append(live, cl)
				}
			}
		}
		if len(live) == 0 {
			sensItems = append(sensItems, row(t.portraitDimLabel(dim), t.s("暂无条目", "No items yet"),
				&wire.Badge{Text: t.s("0 条", "0"), Tone: wire.ToneNeutral}, nil))
			continue
		}
		sensItems = append(sensItems, secondary(fmt.Sprintf("%s（%d）", t.portraitDimLabel(dim), len(live))))
		for i, cl := range live {
			if i >= portraitSensitiveClaimsCap {
				sensItems = append(sensItems, secondary(t.f("还有 %d 条", "%d more", len(live)-i)))
				break
			}
			sensItems = append(sensItems, portraitClaimRow(t, cl, true))
		}
	}
	v.Sections = append(v.Sections, wire.Section{
		Title: t.s("私人维度（按场景分级）", "Private dimensions (scene-gated)"),
		Footer: t.s("永不进全局常驻；在对外回复、Agent 派活、锁屏与第三方场景中严格屏蔽。",
			"Never enters global standing memory; strictly withheld in outbound replies, Agent dispatch, lockscreen, and third-party scenes."),
		Items: sensItems,
	})

	return v
}

func (a *app) portraitGuardrailsSection(t tr, pt *portrait.Portrait) wire.Section {
	sec, ok := pt.Section(entry.PortraitDimGuardrails)
	var items []wire.Component
	if ok {
		shown := 0
		var live []portrait.PortraitClaim
		for _, cl := range sec.Claims {
			if cl.Status != entry.PortraitStatusRejected {
				live = append(live, cl)
			}
		}
		for _, cl := range live {
			if shown >= portraitGuardrailsCap {
				items = append(items, secondary(t.f("还有 %d 条防误读边界", "%d more guardrails", len(live)-shown)))
				break
			}
			shown++
			badge := &wire.Badge{Text: t.s("常驻生效", "Standing"), Tone: wire.TonePositive}
			if cl.Status != entry.PortraitStatusConfirmed {
				badge = &wire.Badge{Text: t.s("待确认", "Pending"), Tone: wire.ToneCaution}
			}
			subParts := []string{t.portraitSourceLabel(cl.SourceKind)}
			if len(cl.Quotes) > 0 && strings.TrimSpace(cl.Quotes[0].Text) != "" {
				subParts = append(subParts, "「"+short(cl.Quotes[0].Text, 70)+"」")
			}
			if cl.UserEdit != nil {
				subParts = append(subParts, t.s("你改过", "edited by you"))
			}
			items = append(items, row(
				short(cl.Shown(), 110),
				short(strings.Join(subParts, " · "), 300),
				badge,
				ext.Open("open:pt:"+cl.ID, "", page{Tab: tabStart, Open: "pt:" + cl.ID}, short(cl.Shown(), 20)),
			))
		}
	}
	if len(items) == 0 {
		items = append(items, secondary(t.s("还没有防误读边界：当你纠正 AI 对你措辞、语气或沟通方式的误读时，边界会置顶记在这里并优先保底常驻。",
			"No anti-misread guardrails yet: when you correct how the AI misreads your tone or phrasing, guardrails are pinned here and reserved in standing memory.")))
	}
	return wire.Section{
		Title: t.s("防误读边界（置顶）", "Anti-misread guardrails (pinned)"),
		Footer: t.s("纯沟通边界不因讨论压力/情绪词被敏感误杀，已确认项优先进入常驻 [界] 保底槽；点开可看原话出处、编辑、确认或移出。",
			"Pure interaction guardrails are exempt from sensitive-word eviction and prioritized in the standing guardrail slot; open any item to inspect quotes, edit, confirm, or remove."),
		Items: items,
	}
}

func portraitClaimRow(t tr, cl portrait.PortraitClaim, sensitive bool) wire.Component {
	badge := &wire.Badge{Text: t.portraitStatusLabel(cl.Status), Tone: wire.TonePositive}
	if cl.Status == entry.PortraitStatusProposed {
		badge.Tone = wire.ToneCaution
	} else if sensitive {
		badge = &wire.Badge{Text: t.categoryLabels(cl.Categories), Tone: wire.ToneCaution}
	}
	subParts := []string{t.portraitSourceLabel(cl.SourceKind)}
	if cl.UserEdit != nil {
		subParts = append(subParts, t.s("你改过", "edited by you"))
	}
	if len(cl.Quotes) > 0 && strings.TrimSpace(cl.Quotes[0].Text) != "" {
		subParts = append(subParts, "「"+short(cl.Quotes[0].Text, 64)+"」")
	}
	if sensitive && cl.OriginSpace != "" {
		subParts = append(subParts, t.f("空间：%s", "space: %s", cl.OriginSpace))
	}
	return row(
		short(cl.Shown(), 100),
		short(strings.Join(subParts, " · "), 300),
		badge,
		ext.Open("open:pt:"+cl.ID, "", page{Tab: tabStart, Open: "pt:" + cl.ID}, short(cl.Shown(), 20)),
	)
}

func findPortraitClaim(pt *portrait.Portrait, id string) (*portrait.PortraitClaim, *portrait.DimensionSection) {
	if pt == nil || id == "" {
		return nil, nil
	}
	for i := range pt.Sections {
		for j := range pt.Sections[i].Claims {
			if pt.Sections[i].Claims[j].ID == id {
				return &pt.Sections[i].Claims[j], &pt.Sections[i]
			}
		}
	}
	return nil, nil
}

// portraitClaimPage renders one portrait claim with editable text, original quote provenance,
// linked L0 entries, and Right/Wrong/Edit actions (Open: "pt:<claimID>").
func (a *app) portraitClaimPage(t tr, st *store.State, id string) *wire.View {
	pt := a.portraitSnapshot(st)
	cl, sec := findPortraitClaim(pt, id)
	if cl == nil || sec == nil {
		return &wire.View{Title: t.s("不见了", "Gone"), Sections: []wire.Section{{Items: []wire.Component{empty(t.s("这条画像线索不见了", "This portrait claim is gone"))}}}}
	}
	v := &wire.View{Title: t.portraitDimLabel(cl.Dimension)}

	info := []wire.Component{
		{Type: wire.ComponentField, Name: "text", Label: t.portraitDimLabel(cl.Dimension), Kind: wire.FieldKindMultiline, Value: short(cl.Shown(), 1900)},
	}
	meta := []string{
		t.portraitStatusLabel(cl.Status),
		t.portraitSourceLabel(cl.SourceKind),
	}
	if cl.GuardrailExempt {
		meta = append(meta, t.s("常驻边界保底（免敏感误杀）", "guardrail exempt (standing priority)"))
	}
	if len(cl.Categories) > 0 {
		meta = append(meta, t.s("敏感分类：", "categories: ")+t.categoryLabels(cl.Categories))
	}
	if cl.OriginSpace != "" {
		meta = append(meta, t.f("空间：%s", "space: %s", cl.OriginSpace))
	}
	if cl.UpdatedAt != "" {
		meta = append(meta, t.s("更新 ", "updated ")+short(cl.UpdatedAt, 19))
	}
	info = append(info, secondary(strings.Join(meta, " · ")))
	if cl.UserEdit != nil {
		info = append(info, secondary(t.s("这是你亲手改过的表述，刷新画像不会覆盖它。", "Edited by you; refreshing the portrait will not overwrite your wording.")))
	}
	if sec.Group == portrait.GroupSensitive {
		info = append(info, toned(t.s("此条目属于私人维度：永不进全局常驻；在对外回复、Agent 派活、锁屏与第三方场景中严格屏蔽。",
			"Private dimension: never enters global standing memory; strictly withheld in outbound, Agent dispatch, lockscreen, and third-party scenes."), wire.ToneCaution))
	}
	v.Sections = append(v.Sections, wire.Section{Items: info})

	acts := []wire.Component{
		{Type: wire.ComponentButton, Title: t.s("改 · 保存我的表述", "Edit · Save my wording"), Action: &wire.Action{ID: "portrait:edit:" + cl.ID, Submit: true}},
	}
	if cl.Status != entry.PortraitStatusConfirmed {
		acts = append(acts, button(t.s("对 · 确认生效", "Right · Confirm"), "portrait:confirm:"+cl.ID, ""))
	}
	if cl.Status != entry.PortraitStatusRejected {
		acts = append(acts, button(t.s("不对 · 移出画像", "Wrong · Remove"), "portrait:reject:"+cl.ID,
			t.s("移出后不再展示在画像或出口中；确定移出？", "Removed from your portrait and exits. Sure?")))
	}
	v.Sections = append(v.Sections, wire.Section{Title: t.s("操作", "Actions"), Items: acts})

	var quotes []wire.Component
	for i, q := range cl.Quotes {
		if i >= 10 {
			break
		}
		if strings.TrimSpace(q.Text) == "" {
			continue
		}
		sub := strings.Join(nonEmpty(q.Source, q.Day, q.Ref), " · ")
		quotes = append(quotes, row("「"+short(q.Text, 160)+"」", short(sub, 200), nil, nil))
	}
	if len(quotes) == 0 {
		quotes = append(quotes, secondary(t.s("暂无原话引文", "No verbatim quotes attached")))
	}
	v.Sections = append(v.Sections, wire.Section{Title: t.s("原话出处", "Original quotes"), Items: quotes})

	if len(cl.EvidenceIDs) > 0 && st != nil {
		var refs []wire.Component
		for _, eid := range cl.EvidenceIDs {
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
