package proposalbrief

// Decision Brief engine migrated from server/internal/outboundcompose/doc_brief.go.
//
// The extension keeps the deterministic core of the loop: eligibility, bounded
// excerpt construction, prompt rendering, one hub.ModelComplete call, strict
// post-guards and marker/envelope assembly. It deliberately does NOT copy the
// Core circuit breaker, scoped dedup map, telemetry sink or visiblewrite airlock:
// the hub re-runs its authoritative visible-write validation before adopting any
// candidate, and the extension's process-local ledger is already the bounded
// anonymous dedup state. A missing model, a provider error or a rejected
// candidate all fail open: the deterministic precheck annotations and guard codes
// are still returned and no call is ever blocked.

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// docBriefMarker is the idempotency sentinel prepended above a generated brief.
	docBriefMarker = "<!-- persona:decision-brief -->"

	docBriefMaxTokens     = 1200
	docBriefMaxInputRunes = 12000
	docBriefMinRunes      = 300
	docBriefMaxRunes      = 1150
	// docBriefTemperature matches Core's DefaultTemperature for the brief loop.
	docBriefTemperature = 0.3
	docBriefTimeout     = 30 * time.Second
)

// modelCompleter is the narrow model seam. *ext.Hub satisfies it; tests inject
// a fake. A nil completer means the extension runs without a configured model.
type modelCompleter interface {
	ModelComplete(ctx context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error)
}

// composeOutcome is the engine's result. finalText is the assembled envelope
// (marker + brief + separator + untouched body); it is empty when no brief was
// produced.
type composeOutcome struct {
	finalText  string
	briefText  string
	model      string
	guardCodes []string
	composed   bool
}

type documentBriefEngine struct {
	drain    ext.DrainGate
	complete modelCompleter
}

func newDocumentBriefEngine(complete modelCompleter) *documentBriefEngine {
	return &documentBriefEngine{complete: complete}
}

// compose runs the single-pass Decision Brief loop. It never returns an error:
// every model/guard failure degrades to an empty candidate so Prepare can still
// answer with deterministic findings.
func (e *documentBriefEngine) compose(
	ctx context.Context,
	p wire.OutboundPrepareParams,
	body string,
	report DocPrecheckReport,
) composeOutcome {
	if e == nil || e.complete == nil {
		return composeOutcome{}
	}
	if eligible, _ := briefGenerationEligible(p, body); !eligible {
		return composeOutcome{}
	}

	finish, ok := e.drain.Begin()
	if !ok {
		return composeOutcome{}
	}
	defer finish()
	excerpt, truncated := BuildDocBriefExcerpt(body, docBriefMaxInputRunes)
	title := extractDocFirstHeadingTitle(body)
	executive := briefExecutiveRegister(p.Audience)
	system := renderDocBriefSystem(docBriefSystem{
		Executive:              executive,
		HasPrecheckConstraints: report.HasFindings(),
	})
	user := renderDocBriefInput(docBriefInput{
		AudienceRegister:    briefRegisterName(executive),
		DocTitle:            sanitizeText(title, 120),
		Ask:                 strings.TrimSpace(p.Ask),
		Truncated:           truncated,
		FlaggedBareIDs:      report.FlaggedBareIDs(),
		UndefinedCodenames:  report.UndefinedCodenames(),
		HasMissingRationale: report.MissingRationaleCount() > 0,
		StaleAgentDoc:       report.StaleAgentDoc(),
		DocExcerpt:          excerpt,
	})

	temp := docBriefTemperature
	callCtx, cancel := context.WithTimeout(ctx, docBriefTimeout)
	defer cancel()
	resp, err := e.complete.ModelComplete(callCtx, wire.ModelCompleteParams{
		System:         system,
		Messages:       []wire.ModelMessage{{Role: wire.ModelRoleUser, Content: user}},
		MaxTokens:      docBriefMaxTokens,
		Temperature:    &temp,
		TimeoutSeconds: int(docBriefTimeout.Seconds()),
		Label:          "proposal_brief",
	})
	if err != nil {
		return composeOutcome{}
	}
	candidate := strings.TrimSpace(normalizeLF(resp.Text))
	if candidate == "" {
		return composeOutcome{model: resp.Model}
	}

	guardCodes := validateBriefCandidate(body, title, p.Ask, candidate, report)
	if len(guardCodes) > 0 {
		return composeOutcome{model: resp.Model, guardCodes: guardCodes}
	}

	finalText := docBriefMarker + "\n" + candidate + "\n\n---\n\n" + strings.TrimSpace(body)
	return composeOutcome{
		finalText: finalText,
		briefText: candidate,
		model:     resp.Model,
		composed:  true,
	}
}

// briefGenerationEligible is the wire-adapted form of Core's
// CheckDocBriefEligibility. The neutral contract carries no operation and the
// extension is already scoped to surface=document, so a document prepare is
// treated as a full-draft/new document. Decision-oriented intents map to Core's
// proposal_review gate; owner-private scope and verbatim requests stay closed.
func briefGenerationEligible(p wire.OutboundPrepareParams, body string) (bool, string) {
	switch strings.ToLower(strings.TrimSpace(p.Purpose)) {
	case "review", "signoff", "proposal_review":
	default:
		return false, "non_decision_review_purpose"
	}
	if strings.EqualFold(strings.TrimSpace(p.PrivacyScope), "owner_private") {
		return false, "owner_private_scope"
	}
	if hasVerbatimSignal(p.Ask) {
		return false, "verbatim_requested"
	}
	trimmed := strings.TrimSpace(normalizeLF(body))
	if trimmed == "" {
		return false, "empty_doc"
	}
	if isRawCodeOrLogDoc(trimmed) {
		return false, "raw_code_block"
	}
	if isTableDominatedDoc(trimmed) {
		return false, "table_dominated"
	}
	if hasExistingDecisionBrief(trimmed) {
		return false, "already_has_decision_brief"
	}
	return true, ""
}

// briefExecutiveRegister maps the neutral audience vocabulary onto the prompt
// register. An empty audience keeps Core's executive default; explicit
// engineering audiences select the technical register.
func briefExecutiveRegister(audience string) bool {
	low := asciiLower(strings.TrimSpace(audience))
	if low == "" {
		return true
	}
	for _, kw := range []string{"engineer", "engineering", "technical", "developer", "dev", "staff"} {
		if hasASCIIWord(low, kw) {
			return false
		}
	}
	return true
}

func briefRegisterName(executive bool) string {
	if executive {
		return "executive"
	}
	return "technical"
}

// BuildDocBriefExcerpt builds a deterministic bounded excerpt (<= maxRunes) from
// opening prose, the heading outline, decision sections and closing text.
func BuildDocBriefExcerpt(rawBody string, maxRunes int) (excerpt string, truncated bool) {
	if maxRunes <= 0 {
		maxRunes = docBriefMaxInputRunes
	}
	norm := normalizeLF(rawBody)
	if utf8.RuneCountInString(norm) <= maxRunes {
		return norm, false
	}
	openBudget := maxRunes * 40 / 100
	headingsBudget := maxRunes * 15 / 100
	decisionBudget := maxRunes * 30 / 100
	closeBudget := maxRunes - openBudget - headingsBudget - decisionBudget
	if closeBudget < 200 {
		closeBudget = 200
	}

	opening := clipPrefixRunes(norm, openBudget)
	headings := clipPrefixRunes(extractDocHeadingsOutline(norm), headingsBudget)
	decisions := clipPrefixRunes(extractDocDecisionSections(norm), decisionBudget)
	closing := clipSuffixRunes(norm, closeBudget)

	var parts []string
	parts = append(parts, strings.TrimSpace(opening))
	if strings.TrimSpace(headings) != "" {
		parts = append(parts, "[... section outline ...]\n"+strings.TrimSpace(headings))
	}
	if strings.TrimSpace(decisions) != "" {
		parts = append(parts, "[... decision sections ...]\n"+strings.TrimSpace(decisions))
	}
	if strings.TrimSpace(closing) != "" {
		parts = append(parts, "[... closing ...]\n"+strings.TrimSpace(closing))
	}
	joined := strings.Join(parts, "\n\n")
	if utf8.RuneCountInString(joined) > maxRunes {
		joined = clipPrefixRunes(joined, maxRunes)
	}
	return joined, true
}

func extractDocHeadingsOutline(norm string) string {
	lines := strings.Split(norm, "\n")
	var (
		inFence   bool
		fenceChar byte
		fenceLen  int
		out       []string
	)
	for _, line := range lines {
		if ch, n, ok := parseFenceLine(line); ok {
			if !inFence {
				inFence, fenceChar, fenceLen = true, ch, n
			} else if ch == fenceChar && n >= fenceLen &&
				strings.TrimSpace(strings.TrimLeft(strings.TrimLeft(line, " \t"), string(ch))) == "" {
				inFence = false
			}
			continue
		}
		if inFence {
			continue
		}
		if level, title, isH := parseMarkdownHeading(line); isH && level <= 4 && title != "" {
			out = append(out, strings.Repeat("#", level)+" "+title)
		}
	}
	return strings.Join(out, "\n")
}

func extractDocDecisionSections(norm string) string {
	lines := strings.Split(norm, "\n")
	var (
		inFence   bool
		fenceChar byte
		fenceLen  int
		inSec     bool
		secLevel  int
		out       []string
	)
	for _, line := range lines {
		if ch, n, ok := parseFenceLine(line); ok {
			if !inFence {
				inFence, fenceChar, fenceLen = true, ch, n
			} else if ch == fenceChar && n >= fenceLen &&
				strings.TrimSpace(strings.TrimLeft(strings.TrimLeft(line, " \t"), string(ch))) == "" {
				inFence = false
			}
			continue
		}
		if inFence {
			continue
		}
		if level, title, isH := parseMarkdownHeading(line); isH {
			if inSec && level <= secLevel {
				inSec = false
			}
			if isDecisionHeading(title) {
				inSec = true
				secLevel = level
				out = append(out, line)
			}
			continue
		}
		if inSec {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

func clipSuffixRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	total := utf8.RuneCountInString(s)
	if total <= maxRunes {
		return s
	}
	skip := total - maxRunes
	seen := 0
	for i := range s {
		if seen == skip {
			return s[i:]
		}
		seen++
	}
	return ""
}

// isRawCodeOrLogDoc reports an essentially code/log document. Illustrative
// fenced snippets inside a proposal stay eligible.
func isRawCodeOrLogDoc(trimmed string) bool {
	lines := strings.Split(trimmed, "\n")
	if len(lines) == 0 {
		return false
	}
	if ch, n, ok := parseFenceLine(lines[0]); ok {
		closedAt := -1
		for i := 1; i < len(lines); i++ {
			if c2, n2, ok2 := parseFenceLine(lines[i]); ok2 && c2 == ch && n2 >= n &&
				strings.TrimSpace(strings.TrimLeft(strings.TrimLeft(lines[i], " \t"), string(c2))) == "" {
				closedAt = i
				break
			}
		}
		if closedAt == -1 || closedAt == len(lines)-1 {
			return true
		}
	}
	var (
		inFence   bool
		fenceChar byte
		fenceLen  int
		nonEmpty  int
		codeOrLog int
	)
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if ch, n, ok := parseFenceLine(raw); ok {
			if !inFence {
				inFence, fenceChar, fenceLen = true, ch, n
				nonEmpty++
				codeOrLog++
				continue
			}
			if ch == fenceChar && n >= fenceLen &&
				strings.TrimSpace(strings.TrimLeft(strings.TrimLeft(raw, " \t"), string(ch))) == "" {
				inFence = false
				nonEmpty++
				codeOrLog++
				continue
			}
		}
		if line == "" {
			continue
		}
		nonEmpty++
		if inFence || looksLikeCommandOrLogLine(line) {
			codeOrLog++
		}
	}
	return nonEmpty >= 3 && codeOrLog*10 >= nonEmpty*7
}

func isTableDominatedDoc(norm string) bool {
	lines := strings.Split(norm, "\n")
	nonEmpty := 0
	tableLines := 0
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		nonEmpty++
		if isMarkdownTableLine(line) {
			tableLines++
		}
	}
	return nonEmpty >= 3 && tableLines*10 > nonEmpty*6
}

func isMarkdownTableLine(trimmed string) bool {
	if strings.HasPrefix(trimmed, "|") && strings.Count(trimmed, "|") >= 2 {
		return true
	}
	return strings.Count(trimmed, "|") >= 2 && strings.Contains(trimmed, " | ")
}

func hasExistingDecisionBrief(trimmed string) bool {
	if strings.HasPrefix(trimmed, docBriefMarker) {
		return true
	}
	lines := strings.Split(trimmed, "\n")
	var (
		inFence   bool
		fenceChar byte
		fenceLen  int
		checked   int
	)
	for _, raw := range lines {
		if ch, n, ok := parseFenceLine(raw); ok {
			if !inFence {
				inFence, fenceChar, fenceLen = true, ch, n
			} else if ch == fenceChar && n >= fenceLen &&
				strings.TrimSpace(strings.TrimLeft(strings.TrimLeft(raw, " \t"), string(ch))) == "" {
				inFence = false
			}
			continue
		}
		if inFence {
			continue
		}
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if line == docBriefMarker || strings.HasPrefix(line, docBriefMarker) {
			return true
		}
		if level, title, isH := parseMarkdownHeading(line); isH && level <= 3 && isDecisionBriefBannerHeading(title) {
			return true
		}
		checked++
		if checked >= 20 {
			break
		}
	}
	return false
}

// validateBriefCandidate applies the lightweight deterministic post-guards.
// It returns stable guard codes; the hub's visiblewrite airlock remains the
// authoritative integrity check.
func validateBriefCandidate(rawBody, docTitle, ask, candidate string, precheck DocPrecheckReport) []string {
	if containsFencedCodeBlock(candidate) {
		return []string{"unexpected_code_fence"}
	}
	if strings.Contains(candidate, docBriefMarker) {
		return []string{"embedded_brief_marker"}
	}
	if strings.ContainsAny(candidate, "\u27e6\u27e7") {
		return []string{"unrendered_slot_placeholder"}
	}
	if hasDisallowedInvisibleOrControl(rawBody, candidate) {
		return []string{"invisible_control_chars"}
	}

	briefRunes := utf8.RuneCountInString(candidate)
	if briefRunes < docBriefMinRunes {
		return []string{"brief_too_short"}
	}
	if briefRunes > docBriefMaxRunes {
		return []string{"brief_too_long"}
	}

	banner, secs, structCode := parseAndValidateBriefSections(candidate)
	if structCode != "" {
		return []string{structCode}
	}

	allowedContext := rawBody
	if t := strings.TrimSpace(docTitle); t != "" {
		allowedContext += "\n" + t
	}
	if a := strings.TrimSpace(ask); a != "" {
		allowedContext += "\n" + a
	}
	if hasInventedLongNumericID(candidate, rawBody, allowedContext) {
		return []string{"invented_long_numeric_id"}
	}
	if hasInventedURL(candidate, allowedContext) {
		return []string{"invented_url"}
	}
	if hasRawNativeTag(candidate) {
		return []string{"raw_native_tag"}
	}
	openingSurface := banner + "\n" + secs[0].title + "\n" + secs[0].body
	if sectionEchoesFlaggedBareID(openingSurface, precheck.FlaggedBareIDs()) {
		return []string{"bare_id_echoed_in_section_1"}
	}
	return nil
}

type briefSection struct {
	title string
	body  string
}

func parseAndValidateBriefSections(candidate string) (banner string, sections []briefSection, errCode string) {
	lines := strings.Split(candidate, "\n")
	secLevel := 0
	curIdx := -1
	for _, raw := range lines {
		level, title, isH := parseMarkdownHeading(raw)
		if len(sections) == 0 {
			if strings.TrimSpace(raw) == "" {
				continue
			}
			if isH {
				if banner == "" && level <= 2 && isDecisionBriefBannerHeading(title) {
					banner = title
					continue
				}
				if level >= 2 && level <= 4 {
					secLevel = level
					sections = append(sections, briefSection{title: title})
					curIdx = 0
					continue
				}
			}
			return "", nil, "unexpected_brief_preamble"
		}
		if isH {
			if level <= secLevel {
				sections = append(sections, briefSection{title: title})
				curIdx = len(sections) - 1
				continue
			}
		}
		if curIdx >= 0 {
			if sections[curIdx].body == "" {
				sections[curIdx].body = raw
			} else {
				sections[curIdx].body += "\n" + raw
			}
		}
	}
	if len(sections) < 4 {
		return "", nil, "missing_brief_sections"
	}
	if len(sections) > 4 {
		return "", nil, "extra_brief_sections"
	}
	for i := 0; i < 4; i++ {
		sections[i].body = strings.TrimSpace(sections[i].body)
		if sections[i].body == "" || countBriefProseRunes(sections[i].body) < 10 {
			return "", nil, "empty_brief_section_" + strconv.Itoa(i+1)
		}
	}
	if !matchesBriefSection1Heading(sections[0].title) ||
		!matchesBriefSection2Heading(sections[1].title) ||
		!matchesBriefSection3Heading(sections[2].title) ||
		!matchesBriefSection4Heading(sections[3].title) {
		return "", nil, "invalid_brief_section_headings"
	}
	if !section3HasDecisionStructure(sections[2].body) {
		return "", nil, "missing_decision_structure"
	}
	return banner, sections, ""
}

func countBriefProseRunes(s string) int {
	n := 0
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			n++
		}
	}
	return n
}

func isDecisionBriefBannerHeading(title string) bool {
	low := asciiLower(strings.TrimSpace(title))
	for _, kw := range []string{
		"decision brief",
		"决策摘要", "决策简报",
		"決策摘要", "決策簡報",
		"意思決定ブリーフ", "決定ブリーフ", "意思決定サマリー", "決裁サマリー",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func matchesBriefSection1Heading(title string) bool {
	low := asciiLower(strings.TrimSpace(title))
	for _, kw := range []string{
		"problem", "background", "context", "overview",
		"问题", "問題", "背景", "目标", "目標", "摘要",
		"課題", "概要",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func matchesBriefSection2Heading(title string) bool {
	low := asciiLower(strings.TrimSpace(title))
	for _, kw := range []string{
		"status", "done", "progress", "completed",
		"现状", "現狀", "已完成", "进展", "進展", "当前状态", "當前狀態",
		"完了", "進捗", "ステータス",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func matchesBriefSection3Heading(title string) bool {
	low := asciiLower(strings.TrimSpace(title))
	for _, kw := range []string{
		"decision", "sign-off", "signoff", "pending", "approval",
		"拍板", "决策", "決策", "待确认", "待確認",
		"意思決定", "判断", "承認", "決定事項", "決裁",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func matchesBriefSection4Heading(title string) bool {
	low := asciiLower(strings.TrimSpace(title))
	for _, kw := range []string{
		"skip", "optional", "details",
		"可跳过", "可跳過", "跳过", "跳過", "选读", "選讀", "略读", "略讀",
		"スキップ", "省略", "読み飛ば",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// section3HasDecisionStructure requires at least three distinct decision
// elements across options, recommendation, rationale and cost of wrong choice.
func section3HasDecisionStructure(body string) bool {
	low := asciiLower(body)
	cues := 0
	if containsAnyCue(body, low,
		[]string{"选项", "選項", "备选", "備選", "二选一", "二選一", "方案A", "方案B", "方案 A", "方案 B", "選択肢", "案A", "案B", "案 A", "案 B"},
		[]string{"option", "options", "choice", "choices", "alternative", "alternatives"},
	) {
		cues++
	}
	if containsAnyCue(body, low,
		[]string{"建议", "建議", "推荐", "推薦", "倾向", "傾向", "推奨", "提案"},
		[]string{"recommend", "recommendation", "recommended"},
	) {
		cues++
	}
	if containsAnyCue(body, low,
		[]string{"理由", "依据", "依據", "权衡", "權衡", "原因", "因为", "因為", "未说明", "未說明", "未提供", "待补充", "待補充", "根拠", "トレードオフ", "記載なし", "未記載"},
		[]string{"rationale", "reason", "reasons", "trade-off", "tradeoff", "because", "not provided", "not specified", "missing rationale"},
	) {
		cues++
	}
	if containsAnyCue(body, low,
		[]string{"代价", "代價", "风险", "風險", "误选", "誤選", "错选", "錯選", "后果", "後果", "否则", "否則", "リスク", "コスト", "影響", "誤った場合"},
		[]string{"cost", "wrong choice", "risk", "risks", "consequence", "otherwise"},
	) {
		cues++
	}
	return cues >= 3
}

func containsAnyCue(raw, low string, cjk, ascii []string) bool {
	for _, k := range cjk {
		if strings.Contains(raw, k) {
			return true
		}
	}
	for _, k := range ascii {
		if strings.Contains(k, " ") || strings.Contains(k, "-") {
			if hasASCIIPhraseWordBounded(low, k) {
				return true
			}
		} else if hasASCIIWord(low, k) {
			return true
		}
	}
	return false
}

func extractAllLongDigitRuns(s string) []string {
	var out []string
	seen := make(map[string]struct{})
	n := len(s)
	for i := 0; i < n; {
		if s[i] < '0' || s[i] > '9' {
			i++
			continue
		}
		j := i
		for j < n && s[j] >= '0' && s[j] <= '9' {
			j++
		}
		if j-i >= 7 {
			tok := s[i:j]
			if _, dup := seen[tok]; !dup {
				seen[tok] = struct{}{}
				out = append(out, tok)
			}
		}
		i = j
	}
	return out
}

func hasInventedLongNumericID(candidate, rawBody, allowedContext string) bool {
	candIDs := extractAllLongDigitRuns(candidate)
	if len(candIDs) == 0 {
		return false
	}
	allowed := make(map[string]struct{})
	for _, id := range extractAllLongDigitRuns(rawBody) {
		allowed[id] = struct{}{}
	}
	for _, id := range extractAllLongDigitRuns(allowedContext) {
		allowed[id] = struct{}{}
	}
	for _, id := range candIDs {
		if _, ok := allowed[id]; !ok {
			return true
		}
	}
	return false
}

// hasInventedURL rejects http(s) URLs in the brief that are not grounded in the
// source document or the title/ask context. The Core visiblewrite airlock runs
// the authoritative version; this is the extension's lightweight first guard.
func hasInventedURL(candidate, allowedContext string) bool {
	candURLs := extractHTTPURLs(candidate)
	if len(candURLs) == 0 {
		return false
	}
	allowed := make(map[string]struct{})
	for _, u := range extractHTTPURLs(allowedContext) {
		if norm := normalizeGroundedURL(u); norm != "" {
			allowed[norm] = struct{}{}
		}
	}
	for _, u := range candURLs {
		norm := normalizeGroundedURL(u)
		if norm == "" {
			continue
		}
		if _, ok := allowed[norm]; !ok {
			return true
		}
	}
	return false
}

func normalizeGroundedURL(u string) string {
	return strings.TrimRight(strings.TrimRight(u, ".,;:!?)"), "/")
}

func extractHTTPURLs(s string) []string {
	var out []string
	n := len(s)
	for i := 0; i < n; {
		if (i == 0 || !isASCIIAlphaByte(s[i-1])) &&
			((n-i >= 8 && strings.EqualFold(s[i:i+8], "https://")) ||
				(n-i >= 7 && strings.EqualFold(s[i:i+7], "http://"))) {
			start := i
			for i < n {
				r, sz := utf8.DecodeRuneInString(s[i:])
				if isURLTerminatorRune(r) {
					break
				}
				i += sz
			}
			out = append(out, strings.TrimRight(s[start:i], ".,;:!?)"))
			continue
		}
		i++
	}
	return out
}

// hasRawNativeTag rejects raw native mention/markup tags such as <at ...> that
// the model must not invent.
func hasRawNativeTag(candidate string) bool {
	low := asciiLower(candidate)
	return strings.Contains(low, "<at ") || strings.Contains(low, "<at>") ||
		strings.Contains(low, "<atuser") || strings.Contains(low, "<mention")
}

func sectionEchoesFlaggedBareID(sectionBody string, flaggedBareIDs []string) bool {
	if len(flaggedBareIDs) == 0 || strings.TrimSpace(sectionBody) == "" {
		return false
	}
	flagged := make(map[string]struct{}, len(flaggedBareIDs))
	for _, id := range flaggedBareIDs {
		if id != "" {
			flagged[id] = struct{}{}
		}
	}
	for _, id := range extractAllLongDigitRuns(sectionBody) {
		if _, bad := flagged[id]; bad {
			return true
		}
	}
	return false
}

func extractDocFirstHeadingTitle(rawBody string) string {
	for _, line := range strings.Split(normalizeLF(rawBody), "\n") {
		if level, title, isH := parseMarkdownHeading(line); isH && level == 1 && title != "" {
			return title
		}
	}
	return ""
}

// sortedUniqueCodes returns the stable sorted union of codes.
func sortedUniqueCodes(groups ...[]string) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, group := range groups {
		for _, c := range group {
			if c == "" {
				continue
			}
			if _, dup := seen[c]; dup {
				continue
			}
			seen[c] = struct{}{}
			out = append(out, c)
		}
	}
	sort.Strings(out)
	return out
}
