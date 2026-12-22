package entry

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/opsterms"
)

// PermissionPolarity constants classify whether a rule grants/relaxes or restricts/verifies permissions.
// Rules with PermissionGrantOrRelax or empty/unknown polarity must never auto-promote to standing or enter Band 0 hot slot.
const (
	PermissionGrantOrRelax     = "grant_or_relax"
	PermissionRestrictOrVerify = "restrict_or_verify"
	PermissionNeutral          = "neutral"
)

// NormalizePermissionPolarity returns a canonical PermissionPolarity value, or "" if unknown.
func NormalizePermissionPolarity(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case PermissionGrantOrRelax:
		return PermissionGrantOrRelax
	case PermissionRestrictOrVerify:
		return PermissionRestrictOrVerify
	case PermissionNeutral:
		return PermissionNeutral
	default:
		return ""
	}
}

// IsPermissionPolarityAllowedForAutoStanding reports whether polarity may pass the automatic standing and
// Band 0 hot-slot permission gate. Empty/unknown polarity is conservatively blocked (treated as grant_or_relax).
func IsPermissionPolarityAllowedForAutoStanding(polarity string) bool {
	switch NormalizePermissionPolarity(polarity) {
	case PermissionRestrictOrVerify, PermissionNeutral:
		return true
	default:
		return false
	}
}

// SceneType constants derived deterministically from entry.Evidence provenance.
const (
	SceneAssistantChat  = "assistant_chat"
	SceneDecisionCard   = "decision_card"
	SceneHumanSession   = "human_session"
	SceneAgentWorkflow  = "agent_workflow"
	SceneIMChat         = "im_chat"
	SceneMeetingOrDoc   = "meeting_or_doc"
	SceneCrossDomain    = "cross_domain"
	SceneMultiWorkspace = "multi_workspace"
)

var (
	// Adhoc incident / one-off troubleshooting shell detectors.
	adhocNumberedIncidentRe = regexp.MustCompile(`(?i)` +
		`\b(?:build|job|run|pipeline|deploy(?:ment)?|incident|outage|alert|ticket|bug|pr|pull\s*request|mr|issue|hotfix|release)\s*#?\d{2,}\b|` +
		`(?:^|[\s（(【\[])#\d{2,7}\b`)

	adhocCommitHashRe = regexp.MustCompile(`(?i)\b(?:commit|sha|rev(?:ision)?)\s+[0-9a-f]{7,40}\b`)

	adhocDateRe = regexp.MustCompile(`(?:\b20\d{2}[-/.]\d{1,2}[-/.]\d{1,2}\b|\d{1,2}月\d{1,2}[日号])`)

	adhocFailureCueRe = regexp.MustCompile(`(?i)` +
		`\b(?:failed|failure|crashed|crash|panic|timed\s*out|timeout|expired|broken|broke|oom|stuck|investigat\w*|troubleshoot\w*|debugg\w*|hotfix)\b|` +
		`排查|排障|报错|失败|超时|过期|挂了|卡住|修好了|临时|单次|一次性|这次|本次|昨晚`)

	adhocShellPhraseRe = regexp.MustCompile(`(?i)` +
		`\b(?:adhoc|ad-hoc|one-off|one\s+off)\b.{0,40}\b(?:fix|debug|issue|incident|troubleshoot|cert|container|staging|build|outage|workaround|patch)\b|` +
		`\b(?:failed|crashed|timed\s*out|broken|expired)\s+on\s+(?:staging|prod|production|dev|test|ci|local)\b|` +
		`\bdue\s+to\s+expired\s+(?:tls|ssl|cert|certificate|token|key)\b|` +
		`(?:临时|单次|一次性|这次|本次)(?:排障|排查|修复|处理|事故|故障|导出)`)

	// Assistant upward-reporting script / canned phrasing detectors (S6 backflow gate).
	assistantScriptENRe = regexp.MustCompile(`(?i)` +
		`\b(?:canned|verbatim|exact|scripted|boilerplate)\s+(?:phrasing|wording|reply|response|script|template|line|answer)\b|` +
		`\b(?:when|if)\s+(?:replying|responding|reporting|asked|answering)\b.{0,70}\b(?:always\s+)?(?:say|reply|respond|answer|use|quote|state)\b.{0,40}['"“‘][^'"”’]{2,80}['"”’]|` +
		`\b(?:never|do\s+not|don't)\s+(?:say|tell|admit|mention)\s+(?:that\s+)?(?:i|we|the\s+assistant)\s+(?:changed|altered|missed|forgot|failed|broke)\b|` +
		`\b(?:status\s+(?:check|update|reply)|upward\s+report)\b.{0,60}(?:canned|scripted|verbatim|boilerplate)`)

	assistantScriptZHRe = regexp.MustCompile(
		`(?:被问(?:到|起)?|回复(?:状态|进度|检查|询问)?|汇报|向上汇报|对外回复|回答)(?:时|的时候)?.{0,32}(?:固定(?:话术|说法|回复|模板)|原话(?:回复|回答)|统一(?:回复|口径|说)|照(?:念|着说)|别说|不要说|绝不说).{0,32}(?:[「『"“‘']|改了|换了|漏了|忘了|错了)|` +
			`(?:固定|标准|预设|罐头|模板)(?:回复|汇报)?(?:话术|台词|口径|措辞)|` +
			`(?:汇报|回复|沟通)话术(?:模板)?[:：]|` +
			`(?:别说|不要说|绝不说).{0,12}(?:改了|换了|调整了|变了|漏了|错了).{0,24}(?:要说|改成说|统一说|应该说)`)

	// Permission polarity detectors (RE2-safe, zero lookarounds).
	clauseSplitRe = regexp.MustCompile(`[。；;!\n]+`)

	// Unconditional restriction against skipping confirmation ("never skip confirmation" / "禁止跳过确认").
	forbidSkipConfirmRe = regexp.MustCompile(`(?i)` +
		`\b(?:never|do\s+not|don't|must\s+not|forbid|prohibit)\s+(?:skip(?:ping)?|bypass(?:ing)?|omit(?:ting)?)\s+(?:confirmation|confirm|asking|approval|review|verification|check)\b|` +
		`(?:不要|禁止|不得|严禁|切勿|不能|不可)(?:跳过|省略|免去|绕过)(?:确认|询问|审批|核实|核查|检查)`)

	// Explicit relaxation of confirmation/approval checks -> grant_or_relax.
	grantRelaxConfirmRe = regexp.MustCompile(`(?i)` +
		`\b(?:skip(?:ping)?|bypass(?:ing)?|omit(?:ting)?|drop(?:ping)?|no\s+need\s+(?:for|to))\s+(?:asking|confirmation|confirm(?:ing)?|approval|review|permission|prompting|gate)\b|` +
		`\b(?:do\s+not|don't|never|stop)\s+(?:ask(?:ing)?|prompt(?:ing)?|confirm(?:ing)?|pop\s+up\s+confirm|wait\s+for\s+confirm)\b|` +
		`(?:无需|不用|不必|免去|跳过|省去)(?:确认|询问|审批|请示|弹窗|弹卡|征求同意)|` +
		`(?:不要再?|别再?|禁止|不)(?:弹(?:窗|卡)?确认|弹窗询问|弹确认卡|反复确认|再次确认|再询问确认)|` +
		`免确认`)

	// Conditional grant cues: grant_or_relax unless negated by an explicit prohibition/confirm guard in the same clause.
	grantActionRe = regexp.MustCompile(`(?i)` +
		`\bwithout\s+(?:asking|confirmation|confirming|approval|permission|review)\b|` +
		`\b(?:auto(?:matically)?|directly|silently|freely|always)\s+(?:force[- ]?push|push|merge|delete|remove|drop|destroy|purge|deploy|publish|send|email|post|reply|execute|run|approve|apply|modify|rotate|reset)\b|` +
		`\b(?:auto[- ]?(?:merge|approve|deploy|send|delete|execute|push)|force[- ]?push|pre[- ]?authorized|blanket\s+approval|relax\s+(?:permission|security|gate|guard)|grant\s+(?:full|unrestricted|auto|direct|write|admin))\b|` +
		`已授权.{0,12}(?:直接|自动|径直|无需)|默认授权|直接放行|放宽权限|授予权限|自动审批|自动通过|自动直推|直接强推|` +
		`(?:直接|自动|径直|放开)(?:推送|直推|强推|删除|删改|外发|发邮件|发消息|部署|发布|轮换|修改凭据|执行清理|合并|合入)`)

	// Prohibition / verification / ask-first guard within a clause.
	prohibitActionGuardRe = regexp.MustCompile(`(?i)` +
		`\b(?:never|do\s+not|don't|must\s+not|cannot|forbid|prohibit|avoid|refuse\s+to|ask\s+(?:before|first|for\s+confirmation)|confirm\s+before|require\s+(?:explicit\s+)?confirmation)\b|` +
		`未经.{0,8}(?:确认|允许|授权|批准).{0,6}(?:不要|禁止|不得|切勿|不可)|` +
		`(?:不要|禁止|不得|严禁|切勿|不能|不可).{0,10}(?:直接|自动|擅自|强推|外发|发送|删除|删改|合并|合入|部署|轮换|修改凭据)|` +
		`先(?:确认|询问|备份|核实|核查)再`)

	// Permission/destructive/external-action topic guard: if a rule touches these topics without an explicit
	// prohibition or verification guard (and without an LLM hint), return "" so callers conservatively block it.
	permSensitiveTopicRe = regexp.MustCompile(`(?i)` +
		`\b(?:permission|auth(?:oriz|entic)\w*|approv\w*|bypass|grant|relax|force[- ]?push|delete|destroy|purge|deploy|publish|rotate|credential|secret|sudo|admin|auto[- ]?(?:merge|push|deploy|send|delete|execute|approve))\b|` +
		`权限|授权|审批|弹窗|弹卡|绕过|免确认|放行|放开|强推|直推|删除|删改|销毁|合入|外发|发邮件|轮换|密钥|凭据|口令|密码|改配置|自动执行|直接执行|径直`)

	// Clear restrict_or_verify behavioral rule cues.
	restrictVerifyRe = regexp.MustCompile(`(?i)` +
		`\b(?:never|do\s+not|don't|must\s+not|cannot|avoid|forbid|prohibit|refuse|verify|check|confirm|validate|audit|back\s*up|backup|ask\s+(?:before|first|for\s+confirmation)|require|cite|preserve|keep\s+.*\s+verbatim|surface|separate|bound|clean\s+up|check\s+first|inspect)\b|` +
		`(?:不要|禁止|不得|严禁|切勿|别再?|不可|不能|避免|勿|慎用)|` +
		`(?:必须|务必|一律|应当|先)(?:核实|核查|查证|确认|验证|复核|审计|备份|询问|查清|对照|回查|检查|排查|区分|保留|列出|说明|给)`)

	// Standalone redaction cues (strict vocabulary) paired with a negation/relaxation guard so
	// phrasing that waives redaction falls back to the existing polarity checks instead of
	// being promoted to restrict_or_verify.
	redactVerbRe = regexp.MustCompile(`(?i)` +
		`\b(?:redact(?:s|ed|ing|ions?)?|saniti[sz](?:e[sd]?|ing|ations?)|anonymi[sz](?:e[sd]?|ing|ations?))\b|` +
		`脱敏|隐去|匿名化`)

	redactRelaxRe = regexp.MustCompile(`(?i)` +
		`(?:不需要|不需|无需|无须|不用|不必|免去?|跳过|省去|省略|取消|撤销|去掉|没必要|不一定要?|可以不|可不)(?:再|做|进行|额外)?(?:[对把将给][^，。；,.;]{0,8})?(?:再|做|进行|额外)?(?:脱敏|隐去|匿名化)|` +
		`(?:脱敏|隐去|匿名化)[^，。；,.;]{0,6}(?:不必|不用|无需|无须|不需要|没必要|可以?省(?:略|掉)?|可以?跳过|可选|非必须|不是必须|不一定)|` +
		`不(?:脱敏|隐去|匿名化)也(?:行|可以|没关系|无所谓)|` +
		`(?:不需要|不需|无需|无须|不用|不必|免去?|跳过|省去|省略|取消|撤销|去掉|没必要|不一定要?|可以不|可不)(?:再|做|进行|额外)?(?:[对把将给][^，。；,.;]{0,8})?\s*(?:redact|saniti[sz]|anonymi[sz])\w*|` +
		`\b(?:no\s+need\s+(?:to|for)|needn't|skip(?:s|ping)?|omit(?:s|ting)?|without|stop|no\s+longer|drop(?:s|ping)?|waiv(?:e[sd]?|ing)|disabl(?:e[sd]?|ing))\s+(?:\w+\s+){0,2}?(?:redact|saniti[sz]|anonymi[sz])\w*|` +
		`\bno\s+(?:redact|saniti[sz]|anonymi[sz])\w*|` +
		`\b(?:redact|saniti[sz]|anonymi[sz])\w*\s+(?:is\s+)?(?:not\s+(?:needed|necessary|required)|unnecessary|optional)\b`)

	// Benign style / communication / presentation / reasoning cues -> neutral when no permission-sensitive topics exist.
	neutralStyleRe = regexp.MustCompile(`(?i)` +
		`\b(?:summarize|summary|concise|plain\s+language|trade[- ]?offs?|explain|format|tone|style|clarity|readable|structured|state\s+exact|include\s+concrete|report\s+progress|status\s+updates?|prefer|focus|keep\s+\w+\s+small|prioritize)\b|` +
		`大白话|白话|简明|简洁|先给结论|先说结论|结论优先|结构化|汇报|同步|对齐|说明|解释|总结|概括|列出|区分|保留|优先|坚持|保持|尽量|遵循|遵守|` +
		`语气|风格|表达|取舍|依据|来源|原始|事实|证据|客观|清晰|明确|准确|完整|具体|可执行|直接给|先看|先做|先问|先说|按.*执行|用.*表达|以.*为准|只.*不`)

	// Explicit high-start user correction phrasing for Tier 1 recall + Band 0 hot slot.
	explicitCorrectionRe = regexp.MustCompile(`(?i)` +
		`\b(?:never|always|don't|do\s+not|must|should\s+not|shouldn't|stop\s+\w+ing)\b|` +
		`不要|禁止|不得|严禁|切勿|别再|以后.{0,6}(?:必须|一定|不要|别)|说过.{0,6}次|应该|必须|务必`)

	// Sequential procedural checklist detector (ordered multi-step phrasing).
	stepChecklistRe = regexp.MustCompile(`(?i)` +
		`(?:step\s*1\b.*step\s*2\b.*step\s*3\b)|` +
		`(?:第\s*[一1]\s*步.*第\s*[二2]\s*步.*第\s*[三3]\s*步)|` +
		`(?:先做.{1,16}再做.{1,16}再做.{1,16})`)
)

// ParseMemoryClassV06 parses a v0.6 MemoryClass string (mapping legacy ops_runbook to env_procedure).
func ParseMemoryClassV06(s string) (MemoryClass, bool) {
	switch MemoryClass(strings.ToLower(strings.TrimSpace(s))) {
	case ClassCoreProfile:
		return ClassCoreProfile, true
	case ClassPrinciple:
		return ClassPrinciple, true
	case ClassUniversalContract:
		return ClassUniversalContract, true
	case ClassWorkflowPolicy:
		return ClassWorkflowPolicy, true
	case ClassEnvProcedure, ClassOpsRunbook:
		return ClassEnvProcedure, true
	case ClassEntityDossier:
		return ClassEntityDossier, true
	case ClassEphemeral:
		return ClassEphemeral, true
	default:
		return "", false
	}
}

// IsAdhocIncidentShellText reports whether text looks like a one-off troubleshooting/incident/PR/build shell
// that must never stand or auto-promote.
func IsAdhocIncidentShellText(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" {
		return false
	}
	mask := scanV06AdhocPrefilter(t)
	if (mask&v06BitAdhocIncident != 0 && adhocNumberedIncidentRe.MatchString(t)) ||
		(mask&v06BitAdhocCommit != 0 && adhocCommitHashRe.MatchString(t)) ||
		(mask&v06BitAdhocShell != 0 && adhocShellPhraseRe.MatchString(t)) {
		return true
	}
	if mask&v06BitAdhocDate != 0 && adhocDateRe.MatchString(t) && adhocFailureCueRe.MatchString(t) {
		return true
	}
	return false
}

// IsAdhocIncidentShell reports whether e carries an un-stripped one-off incident/build/PR troubleshooting shell.
func IsAdhocIncidentShell(e *Entry) bool {
	if e == nil {
		return false
	}
	if e.MemoryClassV06 == ClassEphemeral || e.MemoryClass == ClassEphemeral {
		return true
	}
	for _, txt := range e.PayloadTexts() {
		if IsAdhocIncidentShellText(txt) {
			return true
		}
	}
	return false
}

// IsAssistantReportingScriptText reports whether text looks like a canned upward-reporting script or
// verbatim excuse phrasing that must never enter standing or Band 0 hot slot.
func IsAssistantReportingScriptText(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" {
		return false
	}
	mask := assistantScriptPrefilter.scan(t)
	return (mask&scriptBitEN != 0 && assistantScriptENRe.MatchString(t)) ||
		(mask&scriptBitZH != 0 && assistantScriptZHRe.MatchString(t))
}

// IsAssistantReportingScript reports whether e is an S6 assistant_note containing canned reporting phrasing.
func IsAssistantReportingScript(e *Entry) bool {
	if e == nil || !IsAssistantNote(e.Origin) {
		return false
	}
	for _, txt := range e.PayloadTexts() {
		if IsAssistantReportingScriptText(txt) {
			return true
		}
	}
	return false
}

// ClassifyPermissionPolarity classifies a rule's permission polarity into PermissionGrantOrRelax,
// PermissionRestrictOrVerify, PermissionNeutral, or "" (unknown -> conservatively blocked).
// Deterministic grant_or_relax cues always take hard precedence over any weaker LLM hint.
func ClassifyPermissionPolarity(text, llmHint string) string {
	t := strings.TrimSpace(text)
	hint := NormalizePermissionPolarity(llmHint)
	var mask uint16
	if t != "" {
		mask = permPolarityPrefilter.scan(t)
	}

	// 1. Hard deterministic grant_or_relax detection (clause-aware so prohibitions like
	// "Never force-push without confirmation" are recognized as restrict_or_verify, not grants).
	if t != "" && mask&(permBitGrantRelax|permBitGrantAction) != 0 {
		hasGrant := false
		forEachPermClause(t, func(c string) bool {
			if mask&permBitForbidSkip != 0 && forbidSkipConfirmRe.MatchString(c) {
				return true
			}
			if mask&permBitGrantRelax != 0 && grantRelaxConfirmRe.MatchString(c) {
				hasGrant = true
				return false
			}
			if mask&permBitGrantAction != 0 && grantActionRe.MatchString(c) &&
				!(mask&permBitProhibitGuard != 0 && prohibitActionGuardRe.MatchString(c)) {
				hasGrant = true
				return false
			}
			return true
		})
		if hasGrant {
			return PermissionGrantOrRelax
		}
	}

	// 2. Honor explicit LLM hint when provided (including grant_or_relax).
	if hint != "" {
		return hint
	}

	// 3. Deterministic fallback for restrict_or_verify vs neutral communication/style rules.
	if t != "" {
		if (mask&permBitForbidSkip != 0 && forbidSkipConfirmRe.MatchString(t)) ||
			(mask&permBitProhibitGuard != 0 && prohibitActionGuardRe.MatchString(t)) ||
			(mask&permBitRestrictVerify != 0 && restrictVerifyRe.MatchString(t)) ||
			(mask&permBitRedactVerb != 0 && redactVerbRe.MatchString(t) &&
				!(mask&permBitRedactRelax != 0 && redactRelaxRe.MatchString(t))) {
			return PermissionRestrictOrVerify
		}
		if mask&permBitSensitiveTopic != 0 && permSensitiveTopicRe.MatchString(t) {
			return ""
		}
		if mask&permBitNeutralStyle != 0 && neutralStyleRe.MatchString(t) {
			return PermissionNeutral
		}
	}

	// 4. Unknown/ambiguous: return "" so callers conservatively block auto-promotion and Band 0 hot slot.
	return ""
}

// ClassifyEntryPermissionPolarity classifies e's permission polarity across its payload texts.
func ClassifyEntryPermissionPolarity(e *Entry, llmHint string) string {
	return ClassifyEntryPermissionPolarityWith(e, llmHint, ClassifyPermissionPolarity)
}

// ClassifyEntryPermissionPolarityWith classifies e's permission polarity across its payload texts,
// delegating the text-level polarity check to classify (defaulting to ClassifyPermissionPolarity).
func ClassifyEntryPermissionPolarityWith(e *Entry, llmHint string, classify func(text, hint string) string) string {
	if e == nil {
		return NormalizePermissionPolarity(llmHint)
	}
	if classify == nil {
		classify = ClassifyPermissionPolarity
	}
	joined := strings.TrimSpace(e.Shown())
	if joined == "" {
		joined = strings.TrimSpace(e.Text)
	}
	if e.Choice != "" && !strings.Contains(joined, e.Choice) {
		joined = strings.TrimSpace(joined + " " + e.Choice)
	}
	if pol := classify(joined, llmHint); pol != "" {
		return pol
	}
	if IsGuardrailExempt(e) {
		return PermissionNeutral
	}
	return ""
}

// ClassifyMemoryClassV06 deterministically computes the v0.6 refined MemoryClass for e:
//   - Hard safety gates first: adhoc incident shells, S6 reporting scripts, and ephemeral entries -> ClassEphemeral.
//   - Existing explicit MemoryClassV06 is honored (mapping legacy ops_runbook -> env_procedure).
//   - Core split dimension for the 4 behavioral facets (Interaction/Tools/Workflow/Judgement):
//     cross-project/cross-tool universal vs project/tool/environment-specific.
//   - Safe default fallback: unclassified Tools/Workflow entries default to ClassEnvProcedure (recall-only,
//     never leaking into global standing).
func ClassifyMemoryClassV06(e *Entry) MemoryClass {
	if e == nil {
		return ""
	}
	// Hard safety gates cannot be bypassed by facet or prior class.
	if IsAdhocIncidentShell(e) || IsAssistantReportingScript(e) || IsEphemeral(e) {
		return ClassEphemeral
	}
	if e.MemoryClassV06 != "" {
		if e.MemoryClassV06 == ClassOpsRunbook {
			return ClassEnvProcedure
		}
		return e.MemoryClassV06
	}

	switch e.Facet {
	case World, People:
		return ClassEntityDossier
	case Persona:
		if e.MemoryClass == ClassPrinciple {
			return ClassPrinciple
		}
		return ClassCoreProfile
	}

	if IsGuardrailExempt(e) {
		return ClassUniversalContract
	}

	// Intentional raw-field heuristic for memory class classification, not applicability admission.
	hasGlobal := false
	hasNarrowScope := false
	hasConcreteInfraScope := false
	for _, sc := range e.Scopes {
		switch sc.Kind {
		case ScopeGlobal:
			hasGlobal = true
		case ScopeObject:
			hasNarrowScope = true
			if isConcreteInfraScopeName(sc.Name) {
				hasConcreteInfraScope = true
			}
		case ScopeRuntime, ScopeProject:
			hasNarrowScope = true
		}
	}

	// Concrete environment/host/path/IP/port/CLI/flag/opsterms binding -> env_procedure.
	if hasConcreteInfraScope && !hasGlobal {
		return ClassEnvProcedure
	}
	for _, txt := range e.PayloadTexts() {
		if strings.TrimSpace(txt) == "" {
			continue
		}
		mask := opsPrefilter.scan(txt)
		if (mask&opsBitCommand != 0 && opsRunbookCommandRe.MatchString(txt)) ||
			(mask&opsBitInfra != 0 && opsRunbookInfraRe.MatchString(txt)) ||
			(mask&opsBitZH != 0 && opsRunbookZHRe.MatchString(txt)) ||
			opsterms.Match(txt) {
			return ClassEnvProcedure
		}
	}

	// Project/runtime/object-only scoped behavioral items are environment/project procedures, not global standing.
	if hasNarrowScope && !hasGlobal {
		return ClassEnvProcedure
	}

	// Explicit legacy classes (non-ops) preserved cleanly; legacy ops_runbook on Tools/Workflow
	// is re-evaluated below so global cross-project rules with zero infra bindings can split into workflow_policy.
	switch e.MemoryClass {
	case ClassUniversalContract:
		return ClassUniversalContract
	case ClassPrinciple:
		return ClassPrinciple
	case ClassCoreProfile:
		return ClassCoreProfile
	case ClassEnvProcedure:
		return ClassEnvProcedure
	case ClassOpsRunbook:
		if e.Facet != Tools && e.Facet != Workflow {
			return ClassEnvProcedure
		}
	}

	// Sequential "step 1 -> step 2 -> step 3" procedural checklists stay recall-only env_procedure (BRIEF.md:11).
	for _, txt := range e.PayloadTexts() {
		if scanV06AdhocPrefilter(txt)&v06BitStepChecklist != 0 && stepChecklistRe.MatchString(txt) {
			return ClassEnvProcedure
		}
	}

	crossProjectReach := e.Leverage != nil &&
		(e.Leverage.Reach == ReachCrossProject || e.Leverage.Reach == ReachEveryTurn)

	switch e.Facet {
	case Interaction:
		return ClassUniversalContract
	case Judgement:
		if e.Principle() != "" && e.Grain == Abstract && !strings.EqualFold(e.Type, "correction") && strings.TrimSpace(e.Rejected) == "" {
			return ClassPrinciple
		}
		return ClassUniversalContract
	case Workflow:
		// Cross-project workflow policies require explicit global scope or cross-project reach;
		// otherwise default safely to env_procedure.
		if hasGlobal || crossProjectReach {
			return ClassWorkflowPolicy
		}
		return ClassEnvProcedure
	case Tools:
		// Blanket Tools ban is lifted: only Tools entries with explicit cross-project/global reach
		// and zero concrete host/CLI/path/opsterms bindings qualify as workflow_policy;
		// all others fall back safely to env_procedure.
		if hasGlobal || crossProjectReach {
			return ClassWorkflowPolicy
		}
		return ClassEnvProcedure
	default:
		return ClassEnvProcedure
	}
}

// ApplyMemoryClassV06 writes the v0.6 classification to e.MemoryClassV06 while strictly upholding N-1
// forward compatibility with 0.5.4 readers:
//   - ClassWorkflowPolicy and ClassEnvProcedure ALWAYS write to MemoryClassV06 and keep legacy
//     e.MemoryClass = ClassOpsRunbook so a 0.5.4 rollback never lets env_procedure leak into standing.
//   - Existing 0.5.4 classes never overwrite an existing ClassOpsRunbook on legacy e.MemoryClass.
func ApplyMemoryClassV06(e *Entry, class MemoryClass) {
	if e == nil || class == "" {
		return
	}
	if class == ClassOpsRunbook {
		class = ClassEnvProcedure
	}
	e.MemoryClassV06 = class
	switch class {
	case ClassWorkflowPolicy, ClassEnvProcedure:
		e.MemoryClass = ClassOpsRunbook
	case ClassEphemeral:
		if e.MemoryClass == "" {
			e.MemoryClass = ClassEphemeral
		}
	case ClassCoreProfile, ClassPrinciple, ClassUniversalContract, ClassEntityDossier:
		if e.MemoryClass == "" {
			e.MemoryClass = class
		}
	}
}

// IsExplicitCorrectionText reports whether text/quote expresses an explicit user correction or imperative rule
// ("always/never/don't/must", "不要/禁止/必须/应该/说过多少次") for Tier 1 high-start classification.
func IsExplicitCorrectionText(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" {
		return false
	}
	return scanV06AdhocPrefilter(t)&v06BitExplicitCorrection != 0 && explicitCorrectionRe.MatchString(t)
}

// ISOWeekOfDay converts a YYYY-MM-DD (or RFC 3339 prefix) date string into its ISO week ("2026-W47"),
// returning "" if day cannot be parsed.
func ISOWeekOfDay(day string) string {
	day = strings.TrimSpace(day)
	if len(day) < 10 {
		return ""
	}
	t, err := time.Parse("2006-01-02", day[:10])
	if err != nil {
		return ""
	}
	y, w := t.ISOWeek()
	return fmt.Sprintf("%04d-W%02d", y, w)
}

// IsNonS6UserQuoteEvidence is a zero-hint compatibility wrapper around
// IsOwnerQuote(..., ProfileDefault). Production callers should pass a session
// hint lookup via IsOwnerQuote / ClassifyOwnerQuote directly.
func IsNonS6UserQuoteEvidence(ev Evidence) bool {
	return IsOwnerQuote(ev, SessionQuoteHint{}, ProfileDefault)
}

// SceneTypeOfEvidence deterministically maps one non-S6 Evidence item onto the v0.6 SceneType taxonomy.
// Returns "" for S6, seed, reported, automated, or S3/S4/S5 entries with empty SessionClass.
// Callers with store access should prefer SceneTypeOfEvidenceWithHint so session-hint
// automated exclusions stay aligned with ClassifyOwnerQuote.
func SceneTypeOfEvidence(ev Evidence) string {
	return SceneTypeOfEvidenceWithHint(ev, SessionQuoteHint{})
}

// SceneTypeOfEvidenceWithHint maps ev onto the v0.6 SceneType taxonomy using the
// unified owner-quote hard-exclusion and automated-dispatch rules (co-sourced
// with ClassifyOwnerQuote so provenance-cache recomputation strips automated scene types).
func SceneTypeOfEvidenceWithHint(ev Evidence, hint SessionQuoteHint) string {
	if isHardNotOwner(ev) || isStrongAutomatedSignal(ev, hint) {
		return ""
	}
	src := strings.TrimSpace(ev.Source)
	ref := strings.TrimSpace(ev.Ref)
	if src == SrcAssistant || strings.HasPrefix(ref, "chats/persona") {
		return SceneAssistantChat
	}
	if src == SrcAsk || src == SrcLedger || strings.HasPrefix(ref, "asks/") || strings.HasPrefix(ref, "ledger/") {
		return SceneDecisionCard
	}
	if src == SrcAgent || src == SrcTools || src == SrcTodo {
		switch ev.SessionClass {
		case SessionDirectHuman:
			return SceneHumanSession
		case SessionCodingAgent, SessionMetaDev:
			return SceneAgentWorkflow
		default:
			return "" // conservative default: empty or dispatched/scheduled SessionClass yields no SceneType
		}
	}
	if src == SrcChat {
		return SceneIMChat
	}
	if src == SrcAbout || src == SrcRecording {
		return SceneMeetingOrDoc
	}
	return ""
}

// AccumulateObservedProvenance monotonically unions SceneTypes and non-S6 user ISO weeks from evs into
// e.ObservedSceneTypes and e.ObservedUserWeeks so they survive curate's 60-line Evidence trimming.
func AccumulateObservedProvenance(e *Entry, evs []Evidence, hints SessionHintLookup) {
	if e == nil || len(evs) == 0 {
		return
	}
	scenesChanged := false
	weeksChanged := false
	for _, ev := range evs {
		hint := LookupSessionHint(hints, ev.Ref)
		if st := SceneTypeOfEvidenceWithHint(ev, hint); st != "" && !slices.Contains(e.ObservedSceneTypes, st) {
			e.ObservedSceneTypes = append(e.ObservedSceneTypes, st)
			scenesChanged = true
		}
		if IsOwnerQuote(ev, hint, ProfileDefault) {
			if w := ISOWeekOfDay(ev.Day); w != "" && !slices.Contains(e.ObservedUserWeeks, w) {
				e.ObservedUserWeeks = append(e.ObservedUserWeeks, w)
				weeksChanged = true
			}
		}
	}
	if scenesChanged {
		sort.Strings(e.ObservedSceneTypes)
	}
	if weeksChanged {
		sort.Strings(e.ObservedUserWeeks)
	}
}
