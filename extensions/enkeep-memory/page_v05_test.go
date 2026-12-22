package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Placeholder data only (user-a, user-b, project-x): nothing from real records.

func v05UIApp(t *testing.T) (*app, string, string) {
	t.Helper()
	a := v4App(t)
	a.openOverview(a.c.St.Dir)
	a.openLedger(a.c.St.Dir)
	a.c.OnPublish = a.onPublish

	seed(a)
	a.c.St.Lock()
	st := a.c.St.S
	st.ActiveDays = []string{"2026-11-28", "2026-11-29", "2026-11-30"}
	st.Contacts["person:lark-u2"].Aliases = []string{"AlphaNick", "老甲"}
	st.Contacts["person:lark-u2"].PortraitTier = entry.PortraitTierFocus
	st.Contacts["person:lark-u2"].Score = 80
	st.Contacts["person:lark-u2"].Last = "2026-11-29"
	st.Contacts["person:lark-u3"].Score = 2
	st.Contacts["person:lark-u3"].First = "2026-07-01"
	st.Contacts["person:lark-u3"].Last = "2026-08-01"
	st.Contacts["person:lark-u3"].PortraitTier = entry.PortraitTierExcluded
	st.Rhythm["person:lark-u2"] = &people.Rhythm{
		Days: 6, ByUser: 4, ByThem: 2, UserGaps: []int{5, 10}, TheirGaps: []int{3, 8},
	}
	// Add portrait summary, user eval, deep inferred, and overdue commitment on person:lark-u2.
	a.c.Observe(&entry.Entry{
		Facet: entry.People, Person: "person:lark-u2", Part: people.PartPortraitSummary,
		Text:   "user-a 是 project-x 的占位岗位甲，常在院子里修自行车，先给链条上油。",
		Status: entry.Stable, Count: 3, Last: "2026-11-29",
		Evidence: ev(entry.SrcChat, "2026-11-29", "这件事我来跟进"),
	}, "test")
	a.c.Observe(&entry.Entry{
		Facet: entry.People, Person: "person:lark-u2", Part: entry.PartUserEval,
		Text:   "果酱熬得稳，糖度火候掐得很准",
		Status: entry.Stable, Count: 2, Last: "2026-11-29",
		Evidence: ev(entry.SrcAssistant, "2026-11-29", "user-a 的果酱熬得稳"),
	}, "test")
	a.c.Observe(&entry.Entry{
		Facet: entry.People, Person: "person:lark-u2", Part: entry.PartInferred, Type: "decision_style", Inferred: true,
		Text:   "修自行车时习惯先查链条张力再调变速",
		Status: entry.Stable, Count: 3, Last: "2026-11-29",
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/g", Day: "2026-11-25", Who: "person:lark-u2", Quote: "先查链条"},
			{Source: entry.SrcChat, Ref: "chats/g", Day: "2026-11-27", Who: "person:lark-u2", Quote: "查张力再调"},
			{Source: entry.SrcChat, Ref: "chats/g", Day: "2026-11-29", Who: "person:lark-u2", Quote: "先拧半圈"},
		},
	}, "test")
	a.c.Observe(&entry.Entry{
		Facet: entry.People, Person: "person:lark-u2", Part: entry.PartCommitment,
		Text:       "周五前同步发布清单",
		Status:     entry.Stable,
		Count:      1,
		Last:       "2026-11-25",
		Flags:      []string{curate.PossiblyOverdue},
		Commitment: &entry.Commitment{From: "person:lark-u2", To: entry.WhoSelf, What: "周五前同步发布清单", Due: "2026-11-28"},
		Evidence:   ev(entry.SrcChat, "2026-11-25", "我周五前把发布清单发你"),
	}, "test")

	// Add an S3 read-issue session & dirty recording for health page coverage.
	if st.SeenSessions == nil {
		st.SeenSessions = map[string]*store.SeenSession{}
	}
	st.SeenSessions["m1/s-err"] = &store.SeenSession{Title: "errored session", Last: "2026-11-29", ReadErr: "hub timeout"}
	curate.MarkRecordingDirty(st, "rec-99", "kb.changed:updated")

	// Add a Tier 2 high-leverage pending proposal for tabReview batch confirm.
	chRaw, _ := json.Marshal(curate.Change{RuleID: "lr-promote-1", Action: "promote_hard"})
	st.Proposals = append(st.Proposals, &store.Proposal{
		ID: "K-0099", Kind: "rule_promote_hard", Risk: "medium", Status: "pending",
		Title: "升级为硬规则：先松土再播种", Target: "ledger/lr-promote-1", Change: chRaw, Created: "2026-11-29",
	})
	st.NextProp = 99
	a.c.Publish()
	a.c.St.Unlock()
	a.DrainPublish()

	// Populate ledger rules.
	ruleID := "lr-promote-1"
	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		ls.Rules["lg-guard-1"] = &ledger.LedgerRule{
			ID: "lg-guard-1", Kind: ledger.KindGuardrail, Scope: "global",
			Text:            "不要把清晨叶片上的露水误认为夜里下过雨",
			CompactText:     "清晨露水并非夜雨，按雨量计记录",
			Status:          ledger.StatusHard,
			Origin:          ledger.OriginUserAuthored,
			GuardrailExempt: true,
			EvidenceCount:   4,
			DistinctDays:    []string{"2026-11-20", "2026-11-25"},
			FirstSeen:       "2026-11-20",
			LastEvidenceAt:  "2026-11-29",
		}
		ls.Rules[ruleID] = &ledger.LedgerRule{
			ID: ruleID, Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityCommunicate,
			Text:           "播种前必须先给苗床松土与浇透水，再撒下种子",
			Status:         ledger.StatusActive,
			Origin:         ledger.OriginExtracted,
			EvidenceCount:  3,
			ViolationCount: 3,
			RecentViol14d:  2,
			ViolationDays:  []string{"2026-11-26", "2026-11-28"},
			ViolationEvents: []ledger.SightingEvent{
				{ID: "v1", Day: "2026-11-26", Quote: "怎么又没松土就先撒种子"},
				{ID: "v2", Day: "2026-11-28", Quote: "先松土和浇水"},
			},
			DistinctDays:   []string{"2026-11-20", "2026-11-26", "2026-11-28"},
			FirstSeen:      "2026-11-20",
			LastEvidenceAt: "2026-11-28",
		}
		ls.Rules["lr-prop-1"] = &ledger.LedgerRule{
			ID: "lr-prop-1", Kind: ledger.KindRule, Scope: "project:project-x",
			Text:          "修改配置前先保留旧版本备份",
			Status:        ledger.StatusProposed,
			Origin:        ledger.OriginSeedHypothesis,
			EvidenceCount: 1,
			FirstSeen:     "2026-11-29",
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	// Populate portrait.json with guardrails, BioOverview, general dims, pending self-statement, and sensitive dims.
	pt := portrait.New("zh-Hans")
	pt.GeneratedAt = "2026-11-30T08:00:00Z"
	pt.DataThrough = "2026-11-30"
	pt.Mode = portrait.ModeModel
	pt.BioOverview = "一位耐心的社区果园修枝人，熟悉嫁接与堆肥，常在清晨巡园并记下每棵果树的长势与花期。"
	claimID := "pt-pend-self"
	if sec, ok := pt.Section(entry.PortraitDimGuardrails); ok {
		sec.Claims = append(sec.Claims, portrait.PortraitClaim{
			ID: "pt-guard-1", Dimension: entry.PortraitDimGuardrails,
			Text: "叶片上的一层白霜不是虫害，按天气记录即可", Status: entry.PortraitStatusConfirmed,
			SourceKind: portrait.SourceUserEdited, Confidence: portrait.ConfidenceHigh, GuardrailExempt: true,
			Quotes: []portrait.PortraitQuote{{Text: "那只是一层白霜，别当成虫害", Source: "S1", Day: "2026-11-28"}},
		})
	}
	if sec, ok := pt.Section(entry.PortraitDimThinkingDecision); ok {
		sec.Summary = "倾向以分批嫁接与生长日志降低果树换种的不确定性。"
		sec.Claims = append(sec.Claims,
			portrait.PortraitClaim{
				ID: "pt-think-1", Dimension: entry.PortraitDimThinkingDecision,
				Text: "习惯用手绘地图和标记木牌规划果园分区", Status: entry.PortraitStatusConfirmed,
				SourceKind: portrait.SourceMultiScene, Confidence: portrait.ConfidenceHigh,
				Quotes: []portrait.PortraitQuote{{Text: "先把木牌插好再分区", Source: "S1", Day: "2026-11-28"}},
			},
			portrait.PortraitClaim{
				ID: claimID, Dimension: entry.PortraitDimThinkingDecision,
				Text: "偏好上午集中给葡萄架绑枝条", Status: entry.PortraitStatusProposed,
				SourceKind: portrait.SourceSelfStatement, Confidence: portrait.ConfidenceHigh,
				Quotes: []portrait.PortraitQuote{{Text: "我上午手最稳，适合给葡萄架绑枝条", Source: "S1", Day: "2026-11-29"}},
			},
		)
	}
	if sec, ok := pt.Section(entry.PortraitDimHealthLifestyle); ok {
		sec.Claims = append(sec.Claims, portrait.PortraitClaim{
			ID: "pt-health-1", Dimension: entry.PortraitDimHealthLifestyle,
			Text: "工作日尽量保持傍晚给番茄浇一次水", Status: entry.PortraitStatusConfirmed,
			SourceKind: portrait.SourceSelfStatement, Confidence: portrait.ConfidenceHigh,
			Categories: []string{entry.CatHealth}, OriginSpace: "health",
		})
	}
	pt.Normalize()
	if err := portrait.Save(a.c.St.Dir, pt); err != nil {
		t.Fatal(err)
	}
	a.setPortrait(pt)
	return a, claimID, ruleID
}

func TestV05StartPortraitLedgerPeoplePagesBothLanguages(t *testing.T) {
	a, claimID, ruleID := v05UIApp(t)

	// 1. Verify the redesigned 4-tab barTabs invariant.
	if got := barTabs(trOf("zh-Hans")); len(got) != 4 {
		t.Fatalf("barTabs must be the four top-level tabs, got %d", len(got))
	}

	// 2. Render all v0.5 pages in zh-Hans & en and verify wire.CheckView passes on every single one.
	allPages := []page{
		{Tab: tabStart},
		{Tab: tabStart, Open: "portrait"},
		{Tab: tabStart, Open: "pt:" + claimID},
		{Tab: tabStart, Open: "ledger"},
		{Tab: tabStart, Open: "lr:" + ruleID},
		{Tab: tabStart, Open: "profile"},
		{Tab: tabPeople},
		{Tab: tabPeople, Query: "AlphaNick"},
		{Tab: tabPeople, Open: "people:manage"},
		{Tab: tabPeople, Open: "card:person:lark-u2"},
		{Tab: tabPeople, Open: "card:person:lark-u2", Show: "reported"},
		{Tab: tabReview},
	}
	for _, p := range allPages {
		_, zh := render(t, a, p, "zh-Hans")
		_, en := render(t, a, p, "en")
		if p.Tab != tabReview && zh == en {
			t.Errorf("page %+v identical across zh-Hans and en", p)
		}
	}

	// 3. Redesigned home: summary header and the two primary entry cards.
	_, startZH := render(t, a, page{Tab: tabStart}, "zh-Hans")
	for _, want := range []string{
		"助手如何理解我",
		"一位耐心的社区果园修枝人",
		"我的画像",
		"助手规则",
		"近期回顾",
		"管理记忆",
	} {
		if !strings.Contains(startZH, want) {
			t.Errorf("start tab missing %q", want)
		}
	}
	// The old engineering-wording hero stack must no longer be on the home page.
	for _, gone := range []string{"我的画像（我是谁与防误读边界）", "协作规矩与定期总览", "硬规则 1 · 生效 1", "违规待转硬", "定期跨事总览（Overview）"} {
		if strings.Contains(startZH, gone) {
			t.Errorf("start tab still shows old wording/section %q", gone)
		}
	}
	// 4. Portrait page 4-block structure & scene-gating footer.
	_, portZH := render(t, a, page{Tab: tabStart, Open: "portrait"}, "zh-Hans")
	for _, want := range []string{
		"立即刷新画像",
		"防误读边界（置顶）",
		"常驻生效",
		"我是谁（总览）",
		"身份与转型处境",
		"价值观与信念",
		"思维与决策风格",
		"沟通与认知模式",
		"非工作特质与兴趣",
		"确认全部高置信自述",
		"私人维度（按场景分级）",
		"永不进全局常驻；在对外回复、Agent 派活、锁屏与第三方场景中严格屏蔽",
	} {
		if !strings.Contains(portZH, want) {
			t.Errorf("portrait page missing %q", want)
		}
	}

	// 5. Ledger page shows rules, violation counts, and ExitTrace Top-20.
	_, ledZH := render(t, a, page{Tab: tabStart, Open: "ledger"}, "zh-Hans")
	for _, want := range []string{
		"[必须]",
		"不符合 3（近14天 2）",
		"没有放进常驻记忆的重要条目",
		"lr-prop-1",
	} {
		if !strings.Contains(ledZH, want) {
			t.Errorf("ledger page missing %q", want)
		}
	}

	// 6. People tab honest status bar, Focus/Standard groups, alias search, and 7-block card with [转述 · 来自 ...].
	_, pplZH := render(t, a, page{Tab: tabPeople}, "zh-Hans")
	for _, want := range []string{
		"重点画像 1 人 · 已写入知识库人物页 0 人 · 待确认 0 人 · 自动写回：",
		"立即同步人物页",
		"添加人物 / 绑定别名",
		"重点人物画像 · Focus",
		"其他交集联系人 · Standard",
		"加入重点",
	} {
		if !strings.Contains(pplZH, want) {
			t.Errorf("people tab missing %q", want)
		}
	}
	_, searchZH := render(t, a, page{Tab: tabPeople, Query: "AlphaNick"}, "zh-Hans")
	if !strings.Contains(searchZH, "user-a") {
		t.Errorf("alias search did not match user-a: %s", searchZH)
	}

	// Card 7-block structure & module reported attribution.
	_, cardFolded := render(t, a, page{Tab: tabPeople, Open: "card:person:lark-u2"}, "zh-Hans")
	for _, want := range []string{
		"人物档案与写回状态",
		"互动节奏：",
		"综合画像总览（仅供参考）",
		"事实 · 身份关系与共同事项",
		"推断的侧写 · 沟通与决策风格（仅供参考）",
		"决策偏好",
		"我的原话评价",
		"双向承诺",
		"可能逾期",
		"他人转述线索 · 只来自转述（默认折叠）",
	} {
		if !strings.Contains(cardFolded, want) {
			t.Errorf("card page missing %q", want)
		}
	}
	if strings.Contains(cardFolded, "据说周五去集市卖果酱") {
		t.Error("folded card leaked reported-only quote")
	}
	_, cardOpen := render(t, a, page{Tab: tabPeople, Open: "card:person:lark-u2", Show: "reported"}, "zh-Hans")
	if !strings.Contains(cardOpen, "[转述 · 来自 user-b · chats/g 2026-11-05]") || !strings.Contains(cardOpen, "据说周五去集市卖果酱") {
		t.Errorf("unfolded card missing mandatory reported attribution: %s", cardOpen)
	}

	// 7. Health page includes v0.5 diagnostics & ExitTrace table.
	hv, err := a.health(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-Hans", UIVersion: 6}})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(hv); err != nil {
		t.Fatalf("health view failed CheckView: %v", err)
	}
	hb, _ := json.Marshal(hv)
	for _, want := range []string{"待重读的更新录音：1 条", "S3 会话读取异常或空读：1 条", "ExitTrace"} {
		if !strings.Contains(string(hb), want) {
			t.Errorf("health page missing %q", want)
		}
	}
}

func TestV05UIActionLoops(t *testing.T) {
	a, claimID, ruleID := v05UIApp(t)

	// Portrait actions: confirm_all_high, edit, reject, refresh.
	res, _ := act(t, a, page{Tab: tabStart, Open: "portrait"}, "portrait:confirm_all_high", nil, "zh-Hans")
	if !strings.Contains(res.Toast, "已确认 1 条") {
		t.Fatalf("portrait:confirm_all_high toast = %q", res.Toast)
	}
	res, _ = act(t, a, page{Tab: tabStart, Open: "pt:" + claimID}, "portrait:edit:"+claimID, map[string]string{"text": "上午集中给葡萄架绑新枝"}, "zh-Hans")
	if !strings.Contains(res.Toast, "锁定你的表述") {
		t.Fatalf("portrait:edit toast = %q", res.Toast)
	}
	if pt := a.portraitLoadedSnapshot(); pt == nil {
		t.Fatal("portrait snapshot missing after edit")
	} else if cl, _ := findPortraitClaim(pt, claimID); cl == nil || cl.Shown() != "上午集中给葡萄架绑新枝" || cl.UserEdit == nil {
		t.Fatalf("portrait edit not persisted: %+v", cl)
	}
	res, next := act(t, a, page{Tab: tabStart, Open: "pt:" + claimID}, "portrait:reject:"+claimID, nil, "zh-Hans")
	if !strings.Contains(res.Toast, "已移出") || next.Open != "portrait" {
		t.Fatalf("portrait:reject: toast=%q next=%+v", res.Toast, next)
	}
	res, _ = act(t, a, page{Tab: tabStart, Open: "portrait"}, "portrait:refresh", nil, "zh-Hans")
	if !strings.Contains(res.Toast, "刷新我的画像") {
		t.Fatalf("portrait:refresh toast = %q", res.Toast)
	}

	// Ledger actions: promote, edit, demote, confirm, retire, map.
	res, _ = act(t, a, page{Tab: tabStart, Open: "lr:" + ruleID}, "ledger:promote:"+ruleID, nil, "zh-Hans")
	if !strings.Contains(res.Toast, "必须遵守") {
		t.Fatalf("ledger:promote toast = %q", res.Toast)
	}
	if r := a.ledgerSnapshot().Rules[ruleID]; r == nil || r.Status != ledger.StatusHard {
		t.Fatalf("rule not promoted to hard: %+v", r)
	}
	res, _ = act(t, a, page{Tab: tabStart, Open: "lr:" + ruleID}, "ledger:edit:"+ruleID, map[string]string{"text": "先给苗床松土与浇透水，再撒种子"}, "zh-Hans")
	if !strings.Contains(res.Toast, "锁定") {
		t.Fatalf("ledger:edit toast = %q", res.Toast)
	}
	res, _ = act(t, a, page{Tab: tabStart, Open: "lr:" + ruleID}, "ledger:demote:"+ruleID, nil, "zh-Hans")
	if a.ledgerSnapshot().Rules[ruleID].Status != ledger.StatusDemoted {
		t.Fatalf("rule not demoted: %q", res.Toast)
	}
	res, _ = act(t, a, page{Tab: tabStart, Open: "lr:" + ruleID}, "ledger:confirm:"+ruleID, nil, "zh-Hans")
	if a.ledgerSnapshot().Rules[ruleID].Status != ledger.StatusActive {
		t.Fatalf("rule not re-confirmed: %q", res.Toast)
	}
	res, next = act(t, a, page{Tab: tabStart, Open: "lr:lr-prop-1"}, "ledger:retire:lr-prop-1", nil, "zh-Hans")
	if next.Open != "ledger" || a.ledgerSnapshot().Rules["lr-prop-1"].Status != ledger.StatusRetired {
		t.Fatalf("rule not retired: toast=%q next=%+v", res.Toast, next)
	}
	res, _ = act(t, a, page{Tab: tabStart, Open: "ledger"}, "ledger:map", nil, "zh-Hans")
	if !strings.Contains(res.Toast, "账本") {
		t.Fatalf("ledger:map toast = %q", res.Toast)
	}

	// People actions: search, focus, unfocus, alias, create_local, sync.
	_, next = act(t, a, page{Tab: tabPeople}, "people:search", map[string]string{"q": "user-b"}, "zh-Hans")
	if next.Query != "user-b" {
		t.Fatalf("people:search did not update Query: %+v", next)
	}
	res, _ = act(t, a, page{Tab: tabPeople}, "people:focus:person:lark-u3", nil, "zh-Hans")
	if !strings.Contains(res.Toast, "加入重点") || a.c.St.S.Contacts["person:lark-u3"].PortraitTier != entry.PortraitTierFocus {
		t.Fatalf("people:focus failed: toast=%q ct=%+v", res.Toast, a.c.St.S.Contacts["person:lark-u3"])
	}
	res, _ = act(t, a, page{Tab: tabPeople, Open: "card:person:lark-u3"}, "people:unfocus:person:lark-u3", nil, "zh-Hans")
	if !strings.Contains(res.Toast, "移出重点") || a.c.St.S.Contacts["person:lark-u3"].PortraitTier != entry.PortraitTierExcluded {
		t.Fatalf("people:unfocus failed: toast=%q ct=%+v", res.Toast, a.c.St.S.Contacts["person:lark-u3"])
	}
	res, _ = act(t, a, page{Tab: tabPeople, Open: "card:person:lark-u2"}, "people:alias:person:lark-u2", map[string]string{"alias_text": "BetaAlias"}, "zh-Hans")
	if !strings.Contains(res.Toast, "绑定别名") || !strings.Contains(strings.Join(a.c.St.S.Contacts["person:lark-u2"].Aliases, ","), "BetaAlias") {
		t.Fatalf("people:alias failed: toast=%q aliases=%v", res.Toast, a.c.St.S.Contacts["person:lark-u2"].Aliases)
	}
	res, next = act(t, a, page{Tab: tabPeople, Open: "people:manage"}, "people:create_local", map[string]string{"local_name": "local-partner", "local_aliases": "LP, 搭档"}, "zh-Hans")
	if !strings.HasPrefix(next.Open, "card:person:local-") || !strings.Contains(res.Toast, "local-partner") {
		t.Fatalf("people:create_local failed: toast=%q next=%+v", res.Toast, next)
	}
	res, _ = act(t, a, page{Tab: tabPeople}, "people:sync", nil, "zh-Hans")
	if !strings.Contains(res.Toast, "人物页同步完成") {
		t.Fatalf("people:sync failed: toast=%q", res.Toast)
	}

	// Tier 2 batch high-leverage confirmation action.
	res, _ = act(t, a, page{Tab: tabReview}, "review:batch_high_leverage", nil, "zh-Hans")
	if !strings.Contains(res.Toast, "已按建议放行") {
		t.Fatalf("review:batch_high_leverage toast = %q", res.Toast)
	}
	if a.ledgerSnapshot().Rules[ruleID].Status != ledger.StatusHard {
		t.Fatalf("batch high-leverage accept did not promote rule in ledger: %+v", a.ledgerSnapshot().Rules[ruleID])
	}
}
