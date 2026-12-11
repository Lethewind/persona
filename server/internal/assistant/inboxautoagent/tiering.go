package inboxautoagent

import (
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

var (
	reWorkIssueRef = regexp.MustCompile(`(?i)(?:^|[\s(\[（【])(?:#\d{2,}|(?:pr|mr)\s*[!#]?\d+)`) // i18n-ignore: matches full-width brackets before issue/PR refs
	reWorkFileExt  = regexp.MustCompile(`(?i)[a-z0-9_/-]\.(?:go|ts|tsx|js|jsx|py|rb|rs|java|kt|cpp|cc|h|sql|json|yaml|yml|toml|md|csv|xlsx|xls|pdf|log|sh|proto|thrift)\b`)

	workResearchSignals = []string{
		// URLs, attachments, media, and document links
		"http://", "https://", "[image:", "[file:",
		"[图片]", "[文件]", "[文档]", // i18n-ignore: matches Chinese attachment placeholders in incoming chat messages
		"feishu.cn/", "larkoffice.com/", "github.com/",
		// English engineering / investigation / knowledge-work cues
		"pull request", "merge request", "stack trace", "traceback", "coredump",
		"sql", "grafana", "kibana", "datadog", "prometheus", "oncall", "incident",
		"outage", "regression", "rollback", "deploy", "deployment", "pipeline",
		"ci failed", "build failed", "test failed", "endpoint", "schema", "migration",
		"benchmark", "latency", "throughput", "error rate", "p99", "p95",
		"spreadsheet", "dashboard", "investigate", "diagnose", "debug", "troubleshoot",
		"root cause", "analyze", "analysis", "review the pr", "review pr", "code review",
		"check logs", "check the log", "pull metrics", "query the", "documentation",
		"knowledge base", "wiki", "ticket", "jira", "bug report",
		// Chinese work / lookup / research cues
		"查一下", "帮查", "帮忙查", "帮我查", "帮我看", "帮忙看", "排查", "定位", // i18n-ignore: matches Chinese work/lookup cues to guard against false L0
		"报错", "异常", "故障", "告警", "日志", "代码", "接口", "脚本", // i18n-ignore: matches Chinese engineering cues to guard against false L0
		"报表", "数据", "指标", "文档", "飞书文档", "知识库", "表格", "多维表格", // i18n-ignore: matches Chinese doc/data cues to guard against false L0
		"方案", "评审", "合入", "发布", "上线", "回滚", "压测", "排期", // i18n-ignore: matches Chinese release/review cues to guard against false L0
		"进展", "进度", "总结", "整理", "汇总", "核对", "对账", "分析", // i18n-ignore: matches Chinese status/analysis cues to guard against false L0
		"调研", "对比", "审批", "工单", "需求", "缺陷", "监控", "查询", // i18n-ignore: matches Chinese research/ticket cues to guard against false L0
		"链接", "截图", "附件", "资料", // i18n-ignore: matches Chinese artifact/link cues to guard against false L0
		// Japanese work / lookup / research cues
		"調査", "調べて", "確認して", "ログ", "エラー", "障害", "コード", "レビュー", // i18n-ignore: matches Japanese work/lookup cues to guard against false L0
		"ドキュメント", "分析", "集計", "スクリプト", "デプロイ", "リリース", "チケット", // i18n-ignore: matches Japanese engineering cues to guard against false L0
	}

	heavyAgentWorkSignals = []string{
		// English multi-step / code / log / script / artifact / doc-update cues
		"code", "codebase", "repo", "repository", "git", "diff", "branch", "commit",
		"patch", "pull request", "merge request", "log", "logs", "trace", "stack",
		"coredump", "script", "python", "bash", "shell", "sql", "query", "database",
		"metric", "metrics", "benchmark", "test", "build", "compile", "debug",
		"diagnose", "root cause", "file", "csv", "excel", "xlsx", "spreadsheet",
		"table", "chart", "report", "markdown", "doc", "document", "edit",
		"write a", "generate", "export", "artifact", "implement", "fix", "refactor",
		"investigate", "audit", "verify", "compare", "reconcile", "multi-step", "step by step",
		// Chinese heavy work cues
		"代码", "仓库", "分支", "提交", "补丁", "日志", "堆栈", "崩溃", // i18n-ignore: matches Chinese code/log cues in Agent task instructions
		"脚本", "执行", "运行", "数据库", "指标", "监控", "单测", "测试", // i18n-ignore: matches Chinese script/data cues in Agent task instructions
		"编译", "构建", "排查", "定位", "根因", "调试", "文件", "表格", // i18n-ignore: matches Chinese debug/artifact cues in Agent task instructions
		"多维表格", "报表", "报告", "产出", "生成", "导出", "更新文档", "修改文档", // i18n-ignore: matches Chinese artifact/doc-edit cues in Agent task instructions
		"编辑文档", "写文档", "修改", "修复", "实现", "重构", "深查", "深度", // i18n-ignore: matches Chinese edit/deep-work cues in Agent task instructions
		"分析", "对账", "比对", "对比", "核验", "验证", "压测", // i18n-ignore: matches Chinese analysis/verification cues in Agent task instructions
		// Japanese heavy work cues
		"コード", "リポジトリ", "ログ", "スクリプト", "実行", "テスト", "ビルド", "デバッグ", // i18n-ignore: matches Japanese code/log cues in Agent task instructions
		"原因", "ファイル", "表", "レポート", "ドキュメント", "生成", "更新", "修正", // i18n-ignore: matches Japanese artifact/edit cues in Agent task instructions
		"実装", "調査", "分析", "検証", // i18n-ignore: matches Japanese deep-work cues in Agent task instructions
	}

	shallowLookupAgentCues = []string{
		// English shallow lookup-only cues
		"search the kb", "check the kb", "look up in kb", "check knowledge base",
		"search knowledge base", "search chat", "check chat history", "read chat history",
		"check recent messages", "search web", "web search", "look up online",
		"draft a reply", "draft reply", "write a reply",
		// Chinese shallow lookup-only cues
		"查知识库", "搜知识库", "查一下知识库", "搜一下知识库", // i18n-ignore: matches Chinese shallow KB lookup cues in Agent task instructions
		"查聊天记录", "看聊天记录", "翻聊天记录", "查一下聊天记录", // i18n-ignore: matches Chinese shallow chat lookup cues in Agent task instructions
		"搜索网页", "搜一下网页", "查一下网页", // i18n-ignore: matches Chinese shallow web lookup cues in Agent task instructions
		"直接回复", "起草回复", "草拟回复", // i18n-ignore: matches Chinese reply-only cues in Agent task instructions
		// Japanese shallow lookup-only cues
		"ナレッジベースを検索", "ナレッジベースを確認", // i18n-ignore: matches Japanese shallow KB lookup cues in Agent task instructions
		"チャット履歴を確認", "チャット履歴を検索", // i18n-ignore: matches Japanese shallow chat lookup cues in Agent task instructions
		"ウェブ検索", "返信を作成", // i18n-ignore: matches Japanese shallow web/reply cues in Agent task instructions
	}

	errDirectReplyForbidsAgent   = errors.New("this item is classified as direct-reply / notify-only (L1/L0): answer directly with kind=\"reply\" (or kind=\"conclusion\" if no reply is needed) instead of launching a downstream Agent, unless the owner explicitly instructs you to run an Agent")
	errShallowLookupForbidsAgent = errors.New("simple knowledge-base, chat-history, or web lookups must be answered directly with kind=\"reply\" instead of launching a downstream Agent; reserve kind=\"agent\" for multi-step investigation, code/log inspection, scripts, local files/tables, or document updates")
)

// NormalizeResponseTier parses a model-supplied response_tier string into a canonical InboxResponseTier,
// returning "" for empty or unrecognized values.
func NormalizeResponseTier(raw string) assistantwire.InboxResponseTier {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(assistantwire.ResponseTierNotifyOnly), "l0":
		return assistantwire.ResponseTierNotifyOnly
	case string(assistantwire.ResponseTierDirectReply), "l1":
		return assistantwire.ResponseTierDirectReply
	case string(assistantwire.ResponseTierAgentEligible), "l2":
		return assistantwire.ResponseTierAgentEligible
	default:
		return ""
	}
}

// ContainsWorkResearchSignal reports whether any provided message text contains cues indicating
// a work/research/lookup request that must not be downgraded to L0 notify-only.
func ContainsWorkResearchSignal(parts ...string) bool {
	for _, raw := range parts {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if reWorkIssueRef.MatchString(s) || reWorkFileExt.MatchString(s) {
			return true
		}
		lower := strings.ToLower(s)
		for _, sig := range workResearchSignals {
			if strings.Contains(lower, sig) {
				return true
			}
		}
	}
	return false
}

// ResolveTriageResponseTier validates and clamps a model-supplied response_tier for an item.
// Non-action items always clear response_tier. To avoid missing real work requests, notify_only (L0)
// is conservatively upgraded to direct_reply (L1) when document/moment context or work/research signals are present.
func ResolveTriageResponseTier(
	tier, rawResponseTier string,
	title, summary, preview, contextText string,
	hasDoc, hasMail, hasMoment bool,
) assistantwire.InboxResponseTier {
	if tier != "action" {
		return ""
	}
	rt := NormalizeResponseTier(rawResponseTier)
	if rt == "" {
		return ""
	}
	if rt == assistantwire.ResponseTierNotifyOnly {
		if hasDoc || hasMoment || ContainsWorkResearchSignal(title, summary, preview, contextText) {
			return assistantwire.ResponseTierDirectReply
		}
	}
	_ = hasMail
	return rt
}

// ShouldAutoEscalate reports whether an open item should automatically queue an AI twin conversation.
// L0 (notify_only) items stay in "Needs you" for the owner to reply directly or manually trigger "AI draft",
// unless an active handling conversation already owns the item, a scoped manual/recovery pass targets it,
// or an explicit TwinFirst policy applies.
func ShouldAutoEscalate(responseTier assistantwire.InboxResponseTier, policyTwin string, handlesNewMessages, scopedOnly bool) bool {
	if handlesNewMessages || scopedOnly || policyTwin == "first" {
		return true
	}
	return responseTier != assistantwire.ResponseTierNotifyOnly
}

// ResponseTierAllowsAutoStart reports whether responseTier permits automatic downstream Agent startup.
// L0 (notify_only) and L1 (direct_reply) never auto-start downstream Agents; L2 (agent_eligible) and
// legacy empty response tiers defer to global/per-item auto-start policy.
func ResponseTierAllowsAutoStart(responseTier assistantwire.InboxResponseTier) bool {
	return responseTier != assistantwire.ResponseTierDirectReply && responseTier != assistantwire.ResponseTierNotifyOnly
}

// AllowsAutoStartForTierAt combines ResponseTierAllowsAutoStart with AllowsAutoStartAt.
func AllowsAutoStartForTierAt(
	cfg assistantwire.InboxAgentConfig,
	policyAutoAgent string,
	responseTier assistantwire.InboxResponseTier,
	now time.Time,
	loc *time.Location,
) (allowed bool, pauseReason string) {
	if !ResponseTierAllowsAutoStart(responseTier) {
		return false, ""
	}
	return AllowsAutoStartAt(cfg, policyAutoAgent, now, loc)
}

// PlanScheduleForTier combines ResponseTierAllowsAutoStart with PlanSchedule.
func PlanScheduleForTier(
	cfg assistantwire.InboxAgentConfig,
	policyAutoAgent string,
	responseTier assistantwire.InboxResponseTier,
	kind string,
	handback, fromHandoff, itemOpen bool,
	itemLast, lastAutoStartOf string,
	now time.Time,
	loc *time.Location,
) (autoStartAt *time.Time, pauseReason string) {
	if !ResponseTierAllowsAutoStart(responseTier) {
		return nil, ""
	}
	return PlanSchedule(cfg, policyAutoAgent, kind, handback, fromHandoff, itemOpen, itemLast, lastAutoStartOf, now, loc)
}

// PromptAutoStartDelayForTier returns the effective auto-start flag and wait duration shown to the AI twin,
// disabling auto-start advertising for L0/L1 items.
func PromptAutoStartDelayForTier(
	cfg assistantwire.InboxAgentConfig,
	policyAutoAgent string,
	responseTier assistantwire.InboxResponseTier,
	now time.Time,
	loc *time.Location,
) (bool, int, int) {
	if !ResponseTierAllowsAutoStart(responseTier) {
		sec := int(EffectiveDelayAt(cfg, now, loc) / time.Second)
		return false, sec / 60, sec
	}
	return PromptAutoStartDelay(cfg, policyAutoAgent, now, loc)
}

// IsShallowLookupOnlyAgentInstruction detects instructions that ask a downstream Agent solely to perform
// a lightweight KB/chat/web lookup and draft a reply without any code/log/script/artifact/doc-update work.
func IsShallowLookupOnlyAgentInstruction(text string) bool {
	s := strings.TrimSpace(text)
	if s == "" {
		return false
	}
	if reWorkIssueRef.MatchString(s) || reWorkFileExt.MatchString(s) {
		return false
	}
	lower := strings.ToLower(s)
	hasShallowCue := false
	for _, cue := range shallowLookupAgentCues {
		if strings.Contains(lower, cue) {
			hasShallowCue = true
			break
		}
	}
	if !hasShallowCue {
		return false
	}
	for _, heavy := range heavyAgentWorkSignals {
		if strings.Contains(lower, heavy) {
			return false
		}
	}
	return true
}

// CheckAgentTierAdmission enforces the L1 vs L2 boundary when the AI twin proposes kind="agent".
// Handbacks, handed-off conversations, continuations of an existing Agent session, and explicit owner
// instructions remain allowed; L0/L1 items and unmistakably shallow lookup-only instructions are rejected
// so the twin answers directly with kind="reply".
func CheckAgentTierAdmission(
	responseTier assistantwire.InboxResponseTier,
	kind, text, session, cwd string,
	handback, fromHandoff, ownerInstructed bool,
) error {
	if kind != "agent" || handback || fromHandoff || strings.TrimSpace(session) != "" || ownerInstructed {
		return nil
	}
	if responseTier == assistantwire.ResponseTierDirectReply || responseTier == assistantwire.ResponseTierNotifyOnly {
		return errDirectReplyForbidsAgent
	}
	if strings.TrimSpace(cwd) == "" && IsShallowLookupOnlyAgentInstruction(text) {
		return errShallowLookupForbidsAgent
	}
	return nil
}

// TriagedChainKey selects the localized inbox chain key for a triaged item, distinguishing L0 notify-only
// actions from standard actions while preserving urgent precedence.
func TriagedChainKey(tier string, urgent bool, responseTier assistantwire.InboxResponseTier) string {
	if tier == "action" {
		if urgent {
			return "assistant-inbox_chain.triaged_urgent"
		}
		if responseTier == assistantwire.ResponseTierNotifyOnly {
			return "assistant-inbox_chain.triaged_notify_only"
		}
	}
	return "assistant-inbox_chain.triaged"
}
