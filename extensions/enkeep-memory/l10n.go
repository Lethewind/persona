package main

import (
	"fmt"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
)

// tr is the page's language: the request's (ui.render carries the user's language), else the hub's, else Chinese
// (the hub's default). Every page text of the v4 pages is written in both languages side by side (zh, en): there is
// no l10n table in this extension, and keeping the two next to each other keeps them saying the same thing.
type tr struct{ en bool }

// trOf picks the language of a locale ("zh-Hans", "en", "en-US", "ja"…): Chinese for zh, English for anything else
// that is set (the hub falls back to English for languages it has no text in); empty is the hub's default, Chinese.
func trOf(locales ...string) tr {
	for _, l := range locales {
		l = strings.ToLower(strings.TrimSpace(l))
		if l == "" {
			continue
		}
		return tr{en: !strings.HasPrefix(l, "zh")}
	}
	return tr{}
}

// s is the text in the page's language.
func (t tr) s(zh, en string) string {
	if t.en {
		return en
	}
	return zh
}

// f formats the text in the page's language.
func (t tr) f(zh, en string, args ...any) string { return fmt.Sprintf(t.s(zh, en), args...) }

// code is the language code written into entries made from the page (the first-run answers).
func (t tr) code() string { return map[bool]string{true: "en", false: "zh"}[t.en] }

// facetLabel names a facet with its number (①…⑥, ⑤′).
func (t tr) facetLabel(f entry.Facet) string {
	switch f {
	case entry.Interaction:
		return t.s("① 和 AI 的交互", "① Working with the AI")
	case entry.Tools:
		return t.s("② AI 和工具", "② The AI and its tools")
	case entry.Judgement:
		return t.s("③ 默认判断", "③ Default judgements")
	case entry.Workflow:
		return t.s("④ 处理方式", "④ Ways of handling things")
	case entry.World:
		return t.s("⑤ 人、项目和事实", "⑤ People, projects and facts")
	case entry.People:
		return t.s("⑤′ 有来往的人", "⑤′ People you deal with")
	case entry.Persona:
		return t.s("⑥ 关于你", "⑥ About you")
	}
	return string(f)
}

// facetShort is the facet's number alone, for compact controls.
func facetShort(f entry.Facet) string {
	return map[entry.Facet]string{entry.Interaction: "①", entry.Tools: "②", entry.Judgement: "③", entry.Workflow: "④",
		entry.World: "⑤", entry.People: "⑤′", entry.Persona: "⑥"}[f]
}

func (t tr) grainLabel(g entry.Grain) string {
	switch g {
	case entry.Abstract:
		return t.s("抽象", "Abstract")
	case entry.Class:
		return t.s("一类", "Kinds of situations")
	case entry.Action:
		return t.s("具体", "Specific")
	}
	return string(g)
}

func (t tr) statusLabel(s entry.Status) string {
	switch s {
	case entry.Candidate:
		return t.s("正在攒", "collecting")
	case entry.Stable:
		return t.s("稳定", "stable")
	case entry.Shifting:
		return t.s("在变", "shifting")
	case entry.Dormant:
		return t.s("休眠", "dormant")
	case entry.Retired:
		return t.s("废弃", "retired")
	}
	return string(s)
}

func (t tr) markLabel(m string) string {
	switch m {
	case "right":
		return t.s("对", "Right")
	case "wrong":
		return t.s("不对", "Wrong")
	case "unsure":
		return t.s("说不清", "Not sure")
	case "unsupported":
		return t.s("出处不支持", "Not in the source")
	}
	return m
}

// sourceLabel names a source on the sources card: its code's kind, and the connector for messages.
func (t tr) sourceLabel(code, name string) string {
	switch code {
	case entry.SrcAssistant:
		return t.s("Persona 助手对话", "Persona assistant chats")
	case entry.SrcAsk:
		return t.s("请示卡片的问答", "Questions the AI asked you (cards)")
	case entry.SrcAgent:
		return t.s("Agent 会话", "Agent sessions")
	case entry.SrcTools:
		return t.s("工具调用片段（按不顺信号挖）", "Tool-call segments (dug on friction signals)")
	case entry.SrcTodo:
		return t.s("待办和决定", "To-dos and decisions")
	case entry.SrcMemory:
		return t.s("助手的手写记忆", "The assistant's hand-written memory")
	case entry.SrcAbout:
		return t.s("「关于我」", "\"About me\"")
	case entry.SrcChat:
		return t.s("消息来源 · ", "Messages · ") + name
	case entry.SrcKB:
		return t.s("知识库", "Knowledge base")
	case entry.SrcRecording:
		return t.s("录音和纪要", "Recordings and minutes")
	case entry.SrcLedger:
		return t.s("助手台账", "Assistant ledger")
	case entry.SrcSent:
		return t.s("已发消息溯源", "Sent messages provenance")
	}
	if name != "" {
		return code + " " + name
	}
	return code
}

// missingLabel says why a source is not there (entry.SourceStatus.Missing), in plain words.
func (t tr) missingLabel(st *entry.SourceStatus) string {
	switch st.Missing {
	case "no_scope":
		return t.s("没授权", "not granted")
	case "waiting_hub":
		return t.f("等 hub（%s）", "waiting for the hub (%s)", st.Waiting)
	case "offline":
		return t.s("助手电脑离线", "the assistant's computer is offline")
	case "not_connected":
		return t.s("没接", "not connected")
	case "empty":
		return t.s("还没有内容", "nothing in it yet")
	case "off":
		return t.s("你关掉了", "turned off by you")
	case "error":
		return t.s("读取出错", "could not be read")
	}
	if st.Waiting != "" {
		return t.f("等 hub（%s）", "waiting for the hub (%s)", st.Waiting)
	}
	return st.Missing
}

func (t tr) exitLabel(x string) string {
	switch x {
	case "A":
		return t.s("A 每轮说明块", "A per-turn instructions")
	case "B":
		return t.s("B 技能", "B skills")
	case "C":
		return t.s("C 知识库", "C knowledge base")
	case "D":
		return t.s("D Agent 项目背景", "D agent project context")
	case "E":
		return t.s("E 收件箱分拣和起草", "E inbox triage and drafting")
	case "F":
		return t.s("F 请示时附建议", "F suggestions on questions")
	}
	return x
}

func (t tr) partLabel(p string) string {
	switch p {
	case entry.PartFact:
		return t.s("事实", "Facts")
	case entry.PartUserEval:
		return t.s("你说过的评价（原话）", "What you said about them (your words)")
	case entry.PartInferred:
		return t.s("推断的侧写", "Inferred profile")
	case entry.PartCommitment:
		return t.s("承诺", "Commitments")
	}
	return p
}

func (t tr) sensitiveLabel(c string) string {
	switch c {
	case entry.SensEmotion:
		return t.s("情感", "emotions")
	case entry.SensFinance:
		return t.s("财务", "money")
	case entry.SensHealth:
		return t.s("健康", "health")
	case entry.SensFamily:
		return t.s("家庭", "family")
	case entry.CatRelationships:
		return t.s("关系", "relationships")
	case entry.CatLegalID:
		return t.s("证件与法律", "papers and legal")
	}
	return c
}

// categoryLabels names categories for the page, joined.
func (t tr) categoryLabels(cs []string) string {
	var out []string
	for _, c := range cs {
		out = append(out, t.sensitiveLabel(c))
	}
	return strings.Join(out, t.s("、", ", "))
}

func (t tr) tieLabel(k string) string {
	switch k {
	case "dm":
		return t.s("私聊", "direct chats")
	case "group":
		return t.s("群里来回", "group exchanges")
	case "mail":
		return t.s("邮件", "mail")
	case "meeting":
		return t.s("同会", "meetings")
	case "commitment":
		return t.s("承诺", "commitments")
	}
	return k
}

func (t tr) portraitDimLabel(dim string) string {
	if spec, ok := portrait.DimSpecOf(dim); ok {
		return t.s(spec.TitleZH, spec.TitleEN)
	}
	return dim
}

func (t tr) portraitStatusLabel(st string) string {
	switch st {
	case entry.PortraitStatusConfirmed:
		return t.s("已确认", "Confirmed")
	case entry.PortraitStatusProposed:
		return t.s("待确认", "Pending")
	case entry.PortraitStatusRejected:
		return t.s("已移出", "Removed")
	}
	return st
}

func (t tr) portraitSourceLabel(src string) string {
	switch src {
	case portrait.SourceSelfStatement:
		return t.s("本人自述", "direct self-statement")
	case portrait.SourceSeedConfirmed:
		return t.s("已确认种子", "confirmed seed")
	case portrait.SourceSeedHypothesis:
		return t.s("历史假设种子", "hypothesis seed")
	case portrait.SourceMultiScene:
		return t.s("跨场景印证", "multi-scene evidence")
	case portrait.SourceUserEdited:
		return t.s("你亲自修改", "edited by you")
	case portrait.SourceLedgerSynced:
		return t.s("来自规则账本", "synced from ledger")
	}
	return src
}

// ledgerKindTag is the short status prefix shown on rule rows. The exported assistant
// instructions keep their own [硬]/[界] markers; these are the page-facing words.
func (t tr) ledgerKindTag(k ledger.RuleKind, status ledger.RuleStatus) string {
	if status == ledger.StatusHard {
		return t.s("[必须]", "[Required]")
	}
	switch k {
	case ledger.KindGuardrail:
		return t.s("[边界]", "[Boundary]")
	case ledger.KindCognitivePattern:
		return t.s("[习惯]", "[Habit]")
	case ledger.KindPrinciple:
		return t.s("[原则]", "[Principle]")
	default:
		return t.s("[要求]", "[Rule]")
	}
}

func (t tr) ledgerKindLabel(k ledger.RuleKind) string {
	switch k {
	case ledger.KindGuardrail:
		return t.s("容易误解我的地方", "Common misunderstandings")
	case ledger.KindCognitivePattern:
		return t.s("沟通和思考习惯", "Communication and thinking habits")
	case ledger.KindPrinciple:
		return t.s("处理事情的原则", "Principles for handling things")
	default:
		return t.s("协作要求", "Collaboration requirement")
	}
}

func (t tr) ledgerStatusLabel(st ledger.RuleStatus) string {
	switch st {
	case ledger.StatusHard:
		return t.s("必须遵守", "Required")
	case ledger.StatusActive:
		return t.s("日常要求", "Everyday")
	case ledger.StatusProposed:
		return t.s("待确认", "To confirm")
	case ledger.StatusDemoted:
		return t.s("暂停使用", "Paused")
	case ledger.StatusRetired:
		return t.s("已停用", "Retired")
	}
	return string(st)
}

func (t tr) exitDispLabel(d string) string {
	switch d {
	case entry.ExitDispStanding:
		return t.s("常驻生效", "Standing")
	case entry.ExitDispCoveredByStanding:
		return t.s("已被常驻覆盖", "Covered by standing")
	case entry.ExitDispRecallOnly:
		return t.s("按需召回", "Recall only")
	case entry.ExitDispKBProfile:
		return t.s("知识库人物页", "KB profile")
	case entry.ExitDispUIOnly:
		return t.s("仅页面可见", "UI only")
	case entry.ExitDispExcluded:
		return t.s("未进常驻", "Excluded")
	}
	return d
}

func (t tr) exitReasonLabel(r string) string {
	switch r {
	case entry.ExitReasonBudgetFull:
		return t.s("常驻预算已满", "resident budget full")
	case entry.ExitReasonLineOverBudget:
		return t.s("单行超长整行略去", "line over byte budget")
	case entry.ExitReasonEmptyBody:
		return t.s("正文为空略去", "empty line body")
	case entry.ExitReasonSensitiveSceneGated:
		return t.s("敏感分类按场景隔离", "sensitive scene-gated")
	case entry.ExitReasonOpsRunbookRecallOnly:
		return t.s("运维/项目手册仅按需召回", "ops runbook recall-only")
	case entry.ExitReasonDemotedByCounter:
		return t.s("反例或降级", "demoted by counter-examples")
	case entry.ExitReasonSupersededByHard:
		return t.s("已被必须遵守的规则覆盖", "covered by a required rule")
	case entry.ExitReasonPendingUserConfirm:
		return t.s("待你确认", "pending user confirmation")
	case entry.ExitReasonUntrustedAgentOnly:
		return t.s("仅来自未授信 Agent 会话", "untrusted agent session only")
	case entry.ExitReasonEphemeralExpired:
		return t.s("短期动态已过期", "ephemeral expired")
	case entry.ExitReasonApplicabilityNoSend:
		return t.s("适用条件不放行", "not sendable under applicability")
	case entry.ExitReasonApplicabilityExpired:
		return t.s("已过适用期", "applicability window expired")
	case entry.ExitReasonPlaceMismatch:
		return t.s("不在适用地点", "outside applicable place")
	case entry.ExitReasonPlaceCorrected:
		return t.s("已被纠正为此处不适用", "corrected not applicable here")
	case entry.ExitReasonActorMismatch:
		return t.s("执行者不符", "outside applicable actor")
	case entry.ExitReasonActorCorrected:
		return t.s("已被纠正为此执行者不适用", "corrected not applicable for actor")
	case entry.ExitReasonSupersededByAuthority:
		return t.s("已被更高权威规则覆盖", "superseded by a higher-authority rule")
	case entry.ExitReasonLedgerTombstoned:
		return t.s("已被账本移除记录屏蔽", "blocked by a ledger retirement record")
	case entry.ExitReasonAutoHardSafetyBlocked:
		return t.s("自动建议的必须遵守规则未通过安全检查", "automatic required rule blocked by safety checks")
	case entry.ExitReasonAutoHardNoUserQuote:
		return t.s("自动建议的必须遵守规则缺少原话依据", "automatic required rule lacks user-quote backing")
	case entry.ExitReasonNoGroupUserRejected:
		return t.s("支持成员已被本人标错或删除", "supporting members marked wrong or deleted by user")
	}
	if r == "" {
		return "—"
	}
	return r
}

func (t tr) peopleDimLabel(dim string) string {
	switch strings.ToLower(strings.TrimSpace(dim)) {
	case "communication_style":
		return t.s("沟通风格", "Communication style")
	case "thinking_style":
		return t.s("思维方式", "Thinking style")
	case "decision_style":
		return t.s("决策偏好", "Decision style")
	case "cares_about":
		return t.s("关注点", "Cares about")
	case "how_to_collaborate":
		return t.s("协作建议", "How to collaborate")
	case "reliability":
		return t.s("兑现与可靠度", "Reliability")
	case "role":
		return t.s("角色", "Role")
	case "responsibility":
		return t.s("职责", "Responsibility")
	case "relation":
		return t.s("关系", "Relation")
	case "projects":
		return t.s("共同项目", "Projects")
	case "shared_focus":
		return t.s("共同事项", "Shared focus")
	case "background":
		return t.s("背景", "Background")
	case "collaboration":
		return t.s("协作方式", "Collaboration")
	case "responsiveness":
		return t.s("响应节奏", "Responsiveness")
	case "disagreement":
		return t.s("分歧点", "Disagreement")
	}
	return dim
}
