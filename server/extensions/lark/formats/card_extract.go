package formats

import (
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// Card coverage classifications aligned with connectorwire.ContentCoverage.
const (
	CardCoverageFull    = "full"
	CardCoveragePartial = "partial"
	CardCoverageOpaque  = "opaque"
)

// Card coverage reason codes for partial or opaque extractions.
const (
	CardReasonTruncated     = "card_truncated"
	CardReasonTitleOnly     = "card_title_only"
	CardReasonPartialBlocks = "card_partial_blocks"
	CardReasonOpaque        = "card_opaque"
	CardReasonEmpty         = "card_empty"
	CardReasonMediaOnly     = "media_only"
)

const (
	maxCardExtractDepth = 16
	maxCardExtractRunes = 4000
)

var (
	cardXMLOpenRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`<card(?:\s+title="([^"]*)")?\s*/?>`)
	})
	cardXMLCloseRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`</card>`)
	})
	bareCardPlaceholderRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)^(?:\[(?:卡片|card|カード)\]\s*)+$`)
	})
	postEmbeddedMediaRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)<img\b[^>]*>|\[(?:image|图片|画像|video|视频|動画|audio|语音|音频|音声|file|文件|ファイル)\]`)
	})
	upgradeFallbackLeadingPlaceholderRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)^(?:\s*\[(?:图片|文件|视频|语音|卡片|card|image|file|video|audio|カード)(?:\s+\d+)?\])+`) // i18n-ignore: Feishu third-party card upgrade fallback placeholder
	})
	upgradeFallbackBarePlaceholderRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)^\[(?:图片|文件|视频|语音|卡片|card|image|file|video|audio|カード)(?:\s+\d+)?\]$`) // i18n-ignore: Feishu third-party card upgrade fallback placeholder
	})
	upgradeFallbackZHRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^请升级至最新版本(?:客户端)?(?:[，,]\s*(?:以)?查看(?:内容)?)?[。.!！]?$`) // i18n-ignore: Feishu third-party card upgrade fallback
	})
	upgradeFallbackENRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)^please upgrade (?:to the latest version(?: of (?:the )?(?:client|lark|feishu))?|your client)(?: to view(?: the)? content)?[.!]?$`)
	})
)

// CardText turns lark-cli's XML rendering of an interactive card (`<card title="…">body</card>`)
// into plain text while leaving plain strings without `<card` untouched.
func CardText(s string) string {
	text, _, _ := ExtractCardXML(s)
	return text
}

// ExtractCardXML parses lark-cli's `<card title="…">body</card>` (or self-closing `<card title="…"/>`)
// projection into visible text and classifies coverage (`full`, `partial`, or `opaque`) with a reason.
func ExtractCardXML(s string) (text, coverage, reason string) {
	if !strings.Contains(s, "<card") {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			return "", CardCoverageOpaque, CardReasonEmpty
		}
		if bareCardPlaceholderRe().MatchString(trimmed) {
			return trimmed, CardCoverageOpaque, CardReasonOpaque
		}
		clippedText, clipped := clipCardRunes(s, maxCardExtractRunes)
		if clipped {
			return clippedText, CardCoveragePartial, CardReasonTruncated
		}
		return clippedText, CardCoverageFull, ""
	}

	var lines []string
	hasTitle, hasBody := false, false
	addBody := func(seg string) {
		seg = cardXMLCloseRe().ReplaceAllString(seg, "\n")
		seg = html.UnescapeString(seg)
		for _, line := range strings.Split(seg, "\n") {
			if t := strings.TrimSpace(line); t != "" {
				hasBody = true
				lines = append(lines, t)
			}
		}
	}
	pos := 0
	for _, loc := range cardXMLOpenRe().FindAllStringSubmatchIndex(s, -1) {
		if loc[0] > pos {
			addBody(s[pos:loc[0]])
		}
		if loc[2] >= 0 && loc[3] >= 0 {
			if t := strings.TrimSpace(html.UnescapeString(s[loc[2]:loc[3]])); t != "" {
				hasTitle = true
				lines = append(lines, t)
			}
		}
		pos = loc[1]
	}
	if pos < len(s) {
		addBody(s[pos:])
	}
	if len(lines) == 0 {
		return "", CardCoverageOpaque, CardReasonEmpty
	}

	joined := strings.Join(lines, "\n")
	clippedText, clipped := clipCardRunes(joined, maxCardExtractRunes)
	switch {
	case clipped:
		return clippedText, CardCoveragePartial, CardReasonTruncated
	case hasTitle && !hasBody:
		return clippedText, CardCoveragePartial, CardReasonTitleOnly
	default:
		return clippedText, CardCoverageFull, ""
	}
}

// ExtractMessageCoverage classifies how much of a single message's visible content was extracted
// across interactive cards, rich posts, plain text, and media-only messages.
func ExtractMessageCoverage(msgType string, raw json.RawMessage) (coverage, reason string) {
	switch strings.ToLower(strings.TrimSpace(msgType)) {
	case "interactive":
		_, cov, r := ExtractCardText(raw)
		return cov, r
	case "post":
		return extractPostCoverage(raw)
	case "text":
		txt := rawPlainTextForCoverage(raw)
		trimmed := strings.TrimSpace(txt)
		if trimmed == "" {
			return "", ""
		}
		if bareCardPlaceholderRe().MatchString(trimmed) {
			return CardCoverageOpaque, CardReasonOpaque
		}
		if utf8.RuneCountInString(txt) > maxCardExtractRunes {
			return CardCoveragePartial, CardReasonTruncated
		}
		return CardCoverageFull, ""
	case "image", "file", "audio", "media", "video", "sticker":
		if strings.TrimSpace(ExtractMessageText(raw)) == "" {
			return CardCoverageOpaque, CardReasonMediaOnly
		}
		return CardCoveragePartial, CardReasonPartialBlocks
	default:
		return "", ""
	}
}

// MergeContentCoverage combines two message coverages by keeping the worst visibility
// (`opaque` > `partial` > `full` > `""`) and preserving the first matching worst reason.
func MergeContentCoverage(covA, reasonA, covB, reasonB string) (string, string) {
	if coverageSeverityRank(covB) > coverageSeverityRank(covA) {
		return covB, reasonB
	}
	return covA, reasonA
}

func coverageSeverityRank(cov string) int {
	switch cov {
	case CardCoverageOpaque:
		return 3
	case CardCoveragePartial:
		return 2
	case CardCoverageFull:
		return 1
	default:
		return 0
	}
}

func rawPlainTextForCoverage(raw json.RawMessage) string {
	val, str, isStr, ok := unwrapCardJSON(raw)
	if !ok {
		return ""
	}
	if isStr {
		return str
	}
	if m, ok := val.(map[string]any); ok {
		if s, ok := m["text"].(string); ok {
			return s
		}
	}
	return ExtractMessageText(raw)
}

func extractPostCoverage(raw json.RawMessage) (coverage, reason string) {
	val, str, isStr, ok := unwrapCardJSON(raw)
	if !ok {
		return CardCoverageOpaque, CardReasonMediaOnly
	}
	if isStr {
		trimmed := strings.TrimSpace(str)
		if trimmed == "" {
			return CardCoverageOpaque, CardReasonMediaOnly
		}
		if bareCardPlaceholderRe().MatchString(trimmed) {
			return CardCoverageOpaque, CardReasonOpaque
		}
		if postEmbeddedMediaRe().MatchString(str) {
			remaining := strings.TrimSpace(postEmbeddedMediaRe().ReplaceAllString(str, ""))
			if remaining == "" {
				return CardCoverageOpaque, CardReasonMediaOnly
			}
			return CardCoveragePartial, CardReasonPartialBlocks
		}
		if utf8.RuneCountInString(str) > maxCardExtractRunes {
			return CardCoveragePartial, CardReasonTruncated
		}
		return CardCoverageFull, ""
	}
	m, ok := val.(map[string]any)
	if !ok {
		return CardCoverageOpaque, CardReasonMediaOnly
	}
	post, ok := unwrapPostObject(m)
	if !ok {
		_, cov, r := ExtractCardMap(m)
		return cov, r
	}
	w := newCardWalker()
	if title, ok := post["title"].(string); ok {
		w.emit(title, false)
	}
	if paras, ok := post["content"].([]any); ok {
		for _, p := range paras {
			if elems, ok := p.([]any); ok {
				w.walkInlineSlice(elems, 1)
			}
		}
	}
	if len(w.parts) == 0 {
		return CardCoverageOpaque, CardReasonMediaOnly
	}
	switch {
	case w.truncated:
		return CardCoveragePartial, CardReasonTruncated
	case w.skippedUnsupported:
		return CardCoveragePartial, CardReasonPartialBlocks
	default:
		return CardCoverageFull, ""
	}
}

// ExtractCardText extracts visible text in deterministic reading order from a raw interactive
// card payload (XML projection, Schema 2.0, Schema 1.0, or compact received card JSON).
func ExtractCardText(raw json.RawMessage) (text, coverage, reason string) {
	return extractCardTextOpts(raw, nil, true)
}

func extractCardTextOpts(raw json.RawMessage, mentionByID map[string]string, includeCardLink bool) (text, coverage, reason string) {
	val, str, isStr, ok := unwrapCardJSON(raw)
	if !ok {
		return "", CardCoverageOpaque, CardReasonEmpty
	}
	if isStr {
		return ExtractCardXML(str)
	}
	if m, ok := val.(map[string]any); ok {
		return extractCardMapOpts(m, mentionByID, includeCardLink)
	}
	w := newCardWalkerWithMentions(mentionByID)
	w.walkNode(val, 0, false)
	return w.result()
}

// ExtractCardMap extracts visible text in deterministic reading order from an already-unmarshaled
// interactive card object.
func ExtractCardMap(card map[string]any) (text, coverage, reason string) {
	return extractCardMapOpts(card, nil, true)
}

func extractCardMapOpts(card map[string]any, mentionByID map[string]string, includeCardLink bool) (text, coverage, reason string) {
	if len(card) == 0 {
		return "", CardCoverageOpaque, CardReasonEmpty
	}
	inner, outerLink := unwrapUserDSLMap(card)
	w := newCardWalkerWithMentions(mentionByID)
	w.walkCardRoot(inner, true, includeCardLink, outerLink)
	return w.result()
}

// ExtractCardBodyText extracts only the visible body lines (excluding header) from an
// already-unmarshaled interactive card object in deterministic slice order.
// Table row cells are emitted on separate lines (omitting column header labels) so
// line-anchored structured scanners preserve per-cell boundaries.
func ExtractCardBodyText(card map[string]any) string {
	if len(card) == 0 {
		return ""
	}
	inner, _ := unwrapUserDSLMap(card)
	w := newCardWalker()
	w.splitTableCells = true
	w.walkCardRoot(inner, false, false, nil)
	text, _, _ := w.result()
	return text
}

// IsCardUpgradeFallback reports whether raw represents only Feishu/Lark's downgraded
// "please upgrade your client" placeholder card rather than substantive authored content.
func IsCardUpgradeFallback(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	text, _, _ := extractCardTextOpts(json.RawMessage(trimmed), nil, false)
	if strings.TrimSpace(text) == "" {
		return false
	}
	matched := false
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || upgradeFallbackBarePlaceholderRe().MatchString(line) {
			continue
		}
		rest := strings.TrimSpace(upgradeFallbackLeadingPlaceholderRe().ReplaceAllString(line, ""))
		if rest == "" {
			continue
		}
		if !upgradeFallbackZHRe().MatchString(rest) && !upgradeFallbackENRe().MatchString(rest) {
			return false
		}
		matched = true
	}
	return matched
}

// HasCardLink reports whether a raw card JSON payload already carries a usable root card_link URL.
func HasCardLink(raw string) bool {
	return extractRawCardLinkURL(raw) != ""
}

func extractRawCardLinkURL(raw string) string {
	m, ok := parseCardJSONMap(raw)
	if !ok {
		return ""
	}
	inner, outerLink := unwrapUserDSLMap(m)
	if u := extractCardLinkURL(inner["card_link"]); u != "" {
		return u
	}
	return extractCardLinkURL(outerLink)
}

func hasVisibleCardContent(raw string, mentionByID map[string]string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	text, _, _ := extractCardTextOpts(json.RawMessage(trimmed), mentionByID, false)
	trimmedText := strings.TrimSpace(text)
	return trimmedText != "" && !IsCardUpgradeFallback(trimmedText)
}

// MergeCardLink preserves the root card_link from a simplified Format A payload on top of a
// user_card_content Format B payload when Format B omits or leaves card_link unusable.
func MergeCardLink(formatB, formatA string) string {
	if strings.TrimSpace(formatB) == "" || strings.TrimSpace(formatA) == "" {
		return formatB
	}
	mapA, ok := parseCardJSONMap(formatA)
	if !ok {
		return formatB
	}
	innerA, outerLinkA := unwrapUserDSLMap(mapA)
	linkA := innerA["card_link"]
	if extractCardLinkURL(linkA) == "" {
		linkA = outerLinkA
	}
	if extractCardLinkURL(linkA) == "" {
		return formatB
	}
	mapB, ok := parseCardJSONMap(formatB)
	if !ok {
		return formatB
	}
	innerB, outerLinkB := unwrapUserDSLMap(mapB)
	if extractCardLinkURL(innerB["card_link"]) != "" || extractCardLinkURL(outerLinkB) != "" {
		return formatB
	}
	cloned := make(map[string]any, len(mapB)+1)
	for k, v := range mapB {
		cloned[k] = v
	}
	cloned["card_link"] = linkA
	b, err := json.Marshal(cloned)
	if err != nil {
		return formatB
	}
	return string(b)
}

// ResolveCardText extracts readable text for an interactive card by preferring Format B
// (user_card_content) complemented with Format A's card_link, and falling back to Format A
// when Format B is absent, empty, wordless, or a pure client-upgrade placeholder.
func ResolveCardText(formatB, formatA string) string {
	return resolveCardTextWithMentionMap(formatB, formatA, nil)
}

func resolveCardTextWithMentionMap(formatB, formatA string, mentionByID map[string]string) string {
	if hasVisibleCardContent(formatB, mentionByID) {
		merged := MergeCardLink(formatB, formatA)
		text, _, _ := extractCardTextOpts(json.RawMessage(merged), mentionByID, true)
		if trimmed := strings.TrimSpace(text); trimmed != "" {
			return trimmed
		}
	}
	if hasVisibleCardContent(formatA, mentionByID) {
		mergedA := MergeCardLink(formatA, formatB)
		textA, _, _ := extractCardTextOpts(json.RawMessage(mergedA), mentionByID, true)
		if trimmedA := strings.TrimSpace(textA); trimmedA != "" {
			if linkB := extractRawCardLinkURL(formatB); linkB != "" && !strings.Contains(trimmedA, linkB) && !HasCardLink(formatA) {
				return trimmedA + "\n" + linkB
			}
			return trimmedA
		}
	}
	if strings.TrimSpace(formatB) != "" && !IsCardUpgradeFallback(formatB) {
		merged := MergeCardLink(formatB, formatA)
		text, _, _ := extractCardTextOpts(json.RawMessage(merged), mentionByID, true)
		if trimmed := strings.TrimSpace(text); trimmed != "" && !IsCardUpgradeFallback(trimmed) {
			return trimmed
		}
	}
	if strings.TrimSpace(formatA) == "" {
		return ""
	}
	mergedA := MergeCardLink(formatA, formatB)
	textA, _, _ := extractCardTextOpts(json.RawMessage(mergedA), mentionByID, true)
	return strings.TrimSpace(textA)
}

// ReplaceMentionKeys substitutes Feishu mention placeholder keys (such as @_user_1) with
// "@<name>" on whole-key boundaries so @_user_1 does not corrupt @_user_10.
func ReplaceMentionKeys(text string, pairs [][2]string) string {
	if text == "" || len(pairs) == 0 {
		return text
	}
	var b strings.Builder
	done := 0
	for i := 0; i < len(text); i++ {
		for _, pair := range pairs {
			key, name := pair[0], pair[1]
			if key == "" || name == "" || !strings.HasPrefix(text[i:], key) {
				continue
			}
			if end := i + len(key); end < len(text) && text[end] >= '0' && text[end] <= '9' {
				continue
			}
			b.WriteString(text[done:i])
			b.WriteByte('@')
			b.WriteString(strings.TrimPrefix(name, "@"))
			done = i + len(key)
			i = done - 1
			break
		}
	}
	if done == 0 {
		return text
	}
	b.WriteString(text[done:])
	return b.String()
}

// ExtractMessageText extracts visible text from any raw Lark message content (plain text,
// rich post, XML card, or JSON interactive card) in deterministic order.
func ExtractMessageText(raw json.RawMessage) string {
	return extractMessageTextWithMentions(raw, nil)
}

func extractMessageTextWithMentions(raw json.RawMessage, mentions [][4]string) string {
	mentionByID := buildMentionByID(mentions)
	val, str, isStr, ok := unwrapCardJSON(raw)
	if !ok {
		return ""
	}
	if isStr {
		return CardText(str)
	}
	m, isMap := val.(map[string]any)
	if !isMap {
		w := newCardWalkerWithMentions(mentionByID)
		w.walkNode(val, 0, false)
		text, _, _ := w.result()
		return text
	}
	if isCardObject(m) {
		text, _, _ := extractCardMapOpts(m, mentionByID, true)
		return text
	}
	if text, ok := m["text"].(string); ok {
		return CardText(text)
	}
	if post, ok := unwrapPostObject(m); ok {
		return extractPostTextWithMentions(post, mentionByID)
	}
	w := newCardWalkerWithMentions(mentionByID)
	w.walkFallbackMap(m, 0)
	text, _, _ := w.result()
	return text
}

// unwrapCardJSON unwraps a JSON string encoding nested JSON object/array at most once.
func unwrapCardJSON(raw json.RawMessage) (val any, str string, isStr bool, ok bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, "", false, false
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		inner := strings.TrimSpace(s)
		if strings.HasPrefix(inner, "{") || strings.HasPrefix(inner, "[") {
			var nested any
			if json.Unmarshal([]byte(inner), &nested) == nil {
				switch nested.(type) {
				case map[string]any, []any:
					return nested, "", false, true
				}
			}
		}
		return nil, s, true, true
	}
	var parsed any
	if json.Unmarshal(raw, &parsed) != nil {
		return nil, trimmed, true, true
	}
	if parsed == nil {
		return nil, "", false, false
	}
	if ps, ok := parsed.(string); ok {
		return nil, ps, true, true
	}
	return parsed, "", false, true
}

func isCardObject(m map[string]any) bool {
	for _, k := range []string{"schema", "header", "body", "elements", "i18n_elements", "user_dsl", "card_link"} {
		if _, ok := m[k]; ok {
			return true
		}
	}
	return false
}

func parseCardJSONMap(raw string) (map[string]any, bool) {
	val, _, isStr, ok := unwrapCardJSON(json.RawMessage(raw))
	if !ok || isStr {
		return nil, false
	}
	m, ok := val.(map[string]any)
	return m, ok
}

// unwrapUserDSLMap unwraps Feishu's user_card_content {"user_dsl": "..."} wrapper when
// present, returning the inner card map alongside any outer card_link preserved by MergeCardLink.
func unwrapUserDSLMap(card map[string]any) (map[string]any, any) {
	outerLink := card["card_link"]
	rawDSL, ok := card["user_dsl"].(string)
	if !ok || strings.TrimSpace(rawDSL) == "" {
		return card, nil
	}
	var inner map[string]any
	if json.Unmarshal([]byte(rawDSL), &inner) != nil || len(inner) == 0 {
		return card, nil
	}
	return inner, outerLink
}

func unwrapPostObject(m map[string]any) (map[string]any, bool) {
	if _, ok := m["content"].([]any); ok {
		return m, true
	}
	// Match the incoming post parser so quotes and attachments use the same edition.
	for _, lang := range []string{"zh_cn", "en_us", "ja_jp"} {
		inner, _ := m[lang].(map[string]any)
		if _, ok := inner["content"].([]any); ok {
			return inner, true
		}
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if inner, ok := m[k].(map[string]any); ok {
			if _, ok := inner["content"].([]any); ok {
				return inner, true
			}
		}
	}
	return nil, false
}

func extractPostTextWithMentions(m map[string]any, mentionByID map[string]string) string {
	w := newCardWalkerWithMentions(mentionByID)
	if title, ok := m["title"].(string); ok {
		w.emit(title, true)
	}
	if paras, ok := m["content"].([]any); ok {
		for _, p := range paras {
			if elems, ok := p.([]any); ok {
				w.walkInlineSlice(elems, 1)
			}
		}
	}
	text, _, _ := w.result()
	return text
}

func buildMentionByID(mentions [][4]string) map[string]string {
	if len(mentions) == 0 {
		return nil
	}
	byID := make(map[string]string, len(mentions)*2)
	for _, m := range mentions {
		name := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(m[3]), "@"))
		if name == "" {
			continue
		}
		if id := strings.TrimSpace(m[1]); id != "" {
			byID[id] = name
		}
		if key := strings.TrimSpace(m[0]); key != "" {
			byID[key] = name
		}
	}
	if len(byID) == 0 {
		return nil
	}
	return byID
}

type cardWalker struct {
	parts              []string
	runes              int
	hasHeaderText      bool
	hasBodyText        bool
	skippedUnsupported bool
	truncated          bool
	splitTableCells    bool
	mentionByID        map[string]string
}

func newCardWalker() *cardWalker {
	return &cardWalker{}
}

func newCardWalkerWithMentions(mentionByID map[string]string) *cardWalker {
	return &cardWalker{mentionByID: mentionByID}
}

func (w *cardWalker) emit(text string, isHeader bool) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return
	}
	if w.truncated {
		return
	}
	add := utf8.RuneCountInString(trimmed)
	sep := 0
	if len(w.parts) > 0 {
		sep = 1
	}
	if w.runes+sep+add > maxCardExtractRunes {
		rem := maxCardExtractRunes - w.runes - sep
		if rem > 0 {
			clipped, _ := clipCardRunes(trimmed, rem)
			if clipped != "" {
				w.parts = append(w.parts, clipped)
				w.runes += sep + utf8.RuneCountInString(clipped)
				if isHeader {
					w.hasHeaderText = true
				} else {
					w.hasBodyText = true
				}
			}
		}
		w.truncated = true
		return
	}
	w.parts = append(w.parts, trimmed)
	w.runes += sep + add
	if isHeader {
		w.hasHeaderText = true
	} else {
		w.hasBodyText = true
	}
}

func (w *cardWalker) result() (text, coverage, reason string) {
	text = strings.Join(w.parts, "\n")
	if text == "" {
		if w.skippedUnsupported {
			return "", CardCoverageOpaque, CardReasonOpaque
		}
		return "", CardCoverageOpaque, CardReasonEmpty
	}
	switch {
	case w.truncated:
		return text, CardCoveragePartial, CardReasonTruncated
	case w.skippedUnsupported:
		return text, CardCoveragePartial, CardReasonPartialBlocks
	case w.hasHeaderText && !w.hasBodyText:
		return text, CardCoveragePartial, CardReasonTitleOnly
	default:
		return text, CardCoverageFull, ""
	}
}

func (w *cardWalker) containsSubstring(needle string) bool {
	if needle == "" {
		return true
	}
	for _, p := range w.parts {
		if strings.Contains(p, needle) {
			return true
		}
	}
	return false
}

func (w *cardWalker) walkCardRoot(m map[string]any, includeHeader, includeCardLink bool, outerCardLink any) {
	if includeHeader {
		if title := cardTextField(m["title"]); title != "" {
			w.emit(title, true)
		}
		if header, ok := m["header"].(map[string]any); ok {
			w.walkHeader(header)
		}
	}
	if body, ok := m["body"].(map[string]any); ok {
		if elems, ok := body["elements"].([]any); ok {
			w.walkElements(elems, 1)
		}
	}
	if elems, ok := m["elements"].([]any); ok {
		w.walkElements(elems, 1)
	} else if i18nElems, ok := m["i18n_elements"].(map[string]any); ok {
		w.walkI18nElements(i18nElems, 1)
	}
	if includeHeader && includeCardLink {
		link := extractCardLinkURL(m["card_link"])
		if link == "" {
			link = extractCardLinkURL(outerCardLink)
		}
		if link != "" && !w.containsSubstring(link) {
			w.emit(link, false)
		}
	}
}

func (w *cardWalker) walkHeader(header map[string]any) {
	if title := cardTextField(header["title"]); title != "" {
		w.emit(title, true)
	}
	if subtitle := cardTextField(header["subtitle"]); subtitle != "" {
		w.emit(subtitle, true)
	}
	if tags, ok := header["text_tag_list"].([]any); ok {
		for _, rawTag := range tags {
			tagMap, ok := rawTag.(map[string]any)
			if !ok {
				continue
			}
			if txt := cardTextField(tagMap["text"]); txt != "" {
				w.emit(txt, true)
			}
		}
	}
}

func (w *cardWalker) walkI18nElements(m map[string]any, depth int) {
	for _, pref := range []string{"zh_cn", "en_us", "ja_jp"} {
		if elems, ok := m[pref].([]any); ok && len(elems) > 0 {
			w.walkElements(elems, depth)
			return
		}
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if elems, ok := m[k].([]any); ok && len(elems) > 0 {
			w.walkElements(elems, depth)
			return
		}
	}
}

func (w *cardWalker) walkElements(elems []any, depth int) {
	if depth > maxCardExtractDepth {
		w.truncated = true
		return
	}
	for _, item := range elems {
		if w.truncated {
			return
		}
		w.walkNode(item, depth, false)
	}
}

func (w *cardWalker) walkNode(v any, depth int, isHeader bool) {
	if w.truncated {
		return
	}
	if depth > maxCardExtractDepth {
		w.truncated = true
		return
	}
	switch x := v.(type) {
	case []any:
		w.walkInlineSlice(x, depth+1)
	case map[string]any:
		w.walkElementMap(x, depth, isHeader)
	case string:
		w.emit(x, isHeader)
	}
}

func (w *cardWalker) walkElementMap(m map[string]any, depth int, isHeader bool) {
	tag := strings.ToLower(strings.TrimSpace(stringField(m, "tag")))
	if tag == "button" {
		if linked := formatButtonLink(m); linked != "" {
			w.emit(linked, isHeader)
		}
		return
	}
	if tag == "action" {
		if actions, ok := m["actions"].([]any); ok {
			for _, raw := range actions {
				if am, ok := raw.(map[string]any); ok && strings.EqualFold(stringField(am, "tag"), "button") {
					if linked := formatButtonLink(am); linked != "" {
						w.emit(linked, isHeader)
					}
				}
			}
		}
		return
	}
	if isInteractiveControlTag(tag) {
		return
	}
	if isUnsupportedVisualTag(tag) {
		w.skippedUnsupported = true
		return
	}
	switch tag {
	case "markdown", "lark_md", "plain_text", "text", "md", "code_block":
		w.emit(firstNonEmptyStr(stringField(m, "content"), stringField(m, "text")), isHeader)
	case "a":
		w.emit(formatLinkNode(m), isHeader)
	case "at":
		w.emit(w.formatAtNode(m), isHeader)
	case "emotion":
		if et := stringField(m, "emoji_type"); et != "" {
			w.emit(":"+et+":", isHeader)
		}
	case "person":
		if name := firstNonEmptyStr(stringField(m, "user_name"), stringField(m, "name"), w.lookupMentionName(m)); name != "" {
			w.emit(name, isHeader)
		}
	case "person_list":
		if list, ok := m["persons"].([]any); ok {
			var names []string
			for _, p := range list {
				if pm, ok := p.(map[string]any); ok {
					if name := firstNonEmptyStr(stringField(pm, "user_name"), stringField(pm, "name"), w.lookupMentionName(pm)); name != "" {
						names = append(names, name)
					}
				}
			}
			if len(names) > 0 {
				w.emit(strings.Join(names, ", "), isHeader)
			}
		}
	case "div":
		// Emit div text and fields strictly in slice order; ignore callback/hidden div.extra
		// payloads while preserving open-URL link buttons if present.
		if txt := cardTextField(m["text"]); txt != "" {
			w.emit(txt, isHeader)
		}
		if fields, ok := m["fields"].([]any); ok {
			for _, f := range fields {
				if fm, ok := f.(map[string]any); ok {
					if txt := cardTextField(fm["text"]); txt != "" {
						w.emit(txt, isHeader)
					}
				}
			}
		}
		if extra, ok := m["extra"].(map[string]any); ok && strings.EqualFold(stringField(extra, "tag"), "button") {
			if linked := formatButtonLink(extra); linked != "" {
				w.emit(linked, isHeader)
			}
		}
	case "note":
		if elems, ok := m["elements"].([]any); ok {
			w.walkInlineSlice(elems, depth+1)
		}
	case "column_set":
		if cols, ok := m["columns"].([]any); ok {
			for _, col := range cols {
				w.walkNode(col, depth+1, isHeader)
			}
		}
	case "column":
		if elems, ok := m["elements"].([]any); ok {
			w.walkElements(elems, depth+1)
		}
	case "collapsible_panel":
		if hdr, ok := m["header"].(map[string]any); ok {
			if title := cardTextField(hdr["title"]); title != "" {
				w.emit(title, isHeader)
			}
			if subtitle := cardTextField(hdr["subtitle"]); subtitle != "" {
				w.emit(subtitle, isHeader)
			}
		}
		if elems, ok := m["elements"].([]any); ok {
			w.walkElements(elems, depth+1)
		}
	case "interactive_container":
		if elems, ok := m["elements"].([]any); ok {
			w.walkElements(elems, depth+1)
		}
		if href := buttonLinkURL(m); href != "" && !w.containsSubstring(href) {
			w.emit(href, isHeader)
		}
	case "form":
		if elems, ok := m["elements"].([]any); ok {
			w.walkElements(elems, depth+1)
		}
	case "chart":
		w.walkChart(m, isHeader)
	case "table":
		w.walkTable(m, depth)
	case "":
		w.walkUntaggedMap(m, depth, isHeader)
	default:
		// Unknown tag: traverse explicit visible sub-elements if present, otherwise mark unsupported.
		before := len(w.parts)
		if elems, ok := m["elements"].([]any); ok {
			w.walkElements(elems, depth+1)
		} else if txt := firstNonEmptyStr(cardTextField(m["text"]), cardTextField(m["content"])); txt != "" {
			w.emit(txt, isHeader)
		}
		if len(w.parts) == before && !w.truncated {
			w.skippedUnsupported = true
		}
	}
}

func (w *cardWalker) walkUntaggedMap(m map[string]any, depth int, isHeader bool) {
	if txt := firstNonEmptyStr(cardTextField(m["title"]), cardTextField(m["subtitle"])); txt != "" {
		w.emit(txt, isHeader)
	}
	if txt := firstNonEmptyStr(cardTextField(m["content"]), cardTextField(m["text"])); txt != "" {
		w.emit(txt, isHeader)
	}
	if elems, ok := m["elements"].([]any); ok {
		w.walkElements(elems, depth+1)
	}
	if fields, ok := m["fields"].([]any); ok {
		for _, f := range fields {
			w.walkNode(f, depth+1, isHeader)
		}
	}
	if cols, ok := m["columns"].([]any); ok {
		for _, col := range cols {
			w.walkNode(col, depth+1, isHeader)
		}
	}
}

func (w *cardWalker) walkFallbackMap(m map[string]any, depth int) {
	if depth > maxCardExtractDepth || w.truncated {
		if depth > maxCardExtractDepth {
			w.truncated = true
		}
		return
	}
	tag := strings.ToLower(strings.TrimSpace(stringField(m, "tag")))
	switch tag {
	case "chart":
		w.walkChart(m, false)
		return
	case "table":
		w.walkTable(m, depth)
		return
	case "form":
		if elems, ok := m["elements"].([]any); ok {
			w.walkElements(elems, depth+1)
		}
		return
	}
	for _, k := range []string{"title", "text", "content"} {
		if s, ok := m[k].(string); ok {
			w.emit(s, k == "title")
		}
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		if isHiddenCardKey(k) {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		switch child := m[k].(type) {
		case map[string]any:
			w.walkFallbackMap(child, depth+1)
		case []any:
			for _, item := range child {
				if cm, ok := item.(map[string]any); ok {
					w.walkFallbackMap(cm, depth+1)
				}
			}
		}
	}
}

func (w *cardWalker) walkInlineSlice(elems []any, depth int) {
	if depth > maxCardExtractDepth {
		w.truncated = true
		return
	}
	var line strings.Builder
	for _, item := range elems {
		if w.truncated {
			return
		}
		m, ok := item.(map[string]any)
		if !ok {
			if sub, ok := item.([]any); ok {
				if line.Len() > 0 {
					w.emit(line.String(), false)
					line.Reset()
				}
				w.walkInlineSlice(sub, depth+1)
			}
			continue
		}
		tag := strings.ToLower(strings.TrimSpace(stringField(m, "tag")))
		if tag == "button" {
			if piece := formatButtonLink(m); piece != "" {
				if line.Len() > 0 && needsInlineSpace(line.String(), piece) {
					line.WriteByte(' ')
				}
				line.WriteString(piece)
			}
			continue
		}
		if isInteractiveControlTag(tag) {
			continue
		}
		if isUnsupportedVisualTag(tag) {
			w.skippedUnsupported = true
			continue
		}
		var piece string
		switch tag {
		case "text", "plain_text", "lark_md", "markdown", "md", "code_block":
			piece = firstNonEmptyStr(stringField(m, "content"), stringField(m, "text"))
		case "a":
			piece = formatLinkNode(m)
		case "at":
			piece = w.formatAtNode(m)
		case "emotion":
			if et := stringField(m, "emoji_type"); et != "" {
				piece = ":" + et + ":"
			}
		case "person":
			piece = firstNonEmptyStr(stringField(m, "user_name"), stringField(m, "name"), w.lookupMentionName(m))
		default:
			if line.Len() > 0 {
				w.emit(line.String(), false)
				line.Reset()
			}
			w.walkElementMap(m, depth, false)
			continue
		}
		if piece == "" {
			continue
		}
		if line.Len() > 0 && needsInlineSpace(line.String(), piece) {
			line.WriteByte(' ')
		}
		line.WriteString(piece)
	}
	if line.Len() > 0 {
		w.emit(line.String(), false)
	}
}

type tableColumnDef struct {
	name         string
	label        string
	dataType     string
	optionLabels map[string]string
}

func (w *cardWalker) walkChart(m map[string]any, isHeader bool) {
	w.skippedUnsupported = true
	for _, title := range extractChartTitles(m) {
		w.emit(title, isHeader)
	}
}

func extractChartTitles(chart map[string]any) []string {
	var titles []string
	seen := make(map[string]struct{}, 4)
	add := func(raw string) {
		txt := strings.TrimSpace(raw)
		if txt == "" {
			return
		}
		if _, dup := seen[txt]; dup {
			return
		}
		seen[txt] = struct{}{}
		titles = append(titles, txt)
	}
	appendChartTitleValue(chart["title"], add)
	for _, specKey := range []string{"chart_spec", "vchart_spec"} {
		if spec, ok := chart[specKey].(map[string]any); ok {
			appendChartTitleValue(spec["title"], add)
		}
	}
	return titles
}

func appendChartTitleValue(v any, add func(string)) {
	switch x := v.(type) {
	case string:
		add(x)
	case map[string]any:
		if vis, ok := x["visible"].(bool); ok && !vis {
			return
		}
		if s := cardTextField(x); s != "" {
			add(s)
		} else if items, ok := x["text"].([]any); ok {
			for _, item := range items {
				add(cardTextField(item))
			}
		}
		if sub, ok := x["subtext"]; ok {
			if subMap, ok := sub.(map[string]any); ok {
				if vis, ok := subMap["visible"].(bool); ok && !vis {
					return
				}
			}
			if s := cardTextField(sub); s != "" {
				add(s)
			} else if items, ok := sub.([]any); ok {
				for _, item := range items {
					add(cardTextField(item))
				}
			}
		}
	}
}

func (w *cardWalker) walkTable(m map[string]any, depth int) {
	rawCols, _ := m["columns"].([]any)
	cols := make([]tableColumnDef, 0, len(rawCols))
	headers := make([]string, 0, len(rawCols))
	for _, rc := range rawCols {
		cm, ok := rc.(map[string]any)
		if !ok {
			continue
		}
		name := stringField(cm, "name")
		label := firstNonEmptyStr(cardTextField(cm["display_name"]), name)
		dataType := strings.ToLower(strings.TrimSpace(stringField(cm, "data_type")))
		var optLabels map[string]string
		if dataType == "options" {
			optLabels = parseTableColumnOptions(cm["options"])
		}
		cols = append(cols, tableColumnDef{
			name:         name,
			label:        label,
			dataType:     dataType,
			optionLabels: optLabels,
		})
		if label != "" {
			headers = append(headers, label)
		}
	}
	if !w.splitTableCells && len(headers) > 0 {
		w.emit(strings.Join(headers, " | "), false)
	}
	rawRows, _ := m["rows"].([]any)
	for _, rr := range rawRows {
		if w.truncated {
			return
		}
		rm, ok := rr.(map[string]any)
		if !ok {
			continue
		}
		if w.splitTableCells {
			if len(cols) > 0 {
				for _, col := range cols {
					if w.truncated {
						return
					}
					w.emitTableCell(rm[col.name], col, depth+1)
				}
			} else {
				keys := make([]string, 0, len(rm))
				for k := range rm {
					if !isHiddenCardKey(k) {
						keys = append(keys, k)
					}
				}
				sort.Strings(keys)
				for _, k := range keys {
					if w.truncated {
						return
					}
					w.emitTableCell(rm[k], tableColumnDef{}, depth+1)
				}
			}
			continue
		}
		cells := make([]string, 0, len(cols))
		if len(cols) > 0 {
			for _, col := range cols {
				if cell := w.formatTableCellForColumn(rm[col.name], col, depth+1); cell != "" {
					cells = append(cells, cell)
				}
			}
		} else {
			keys := make([]string, 0, len(rm))
			for k := range rm {
				if !isHiddenCardKey(k) {
					keys = append(keys, k)
				}
			}
			sort.Strings(keys)
			for _, k := range keys {
				if cell := w.formatTableCellForColumn(rm[k], tableColumnDef{}, depth+1); cell != "" {
					cells = append(cells, cell)
				}
			}
		}
		if len(cells) > 0 {
			w.emit(strings.Join(cells, " | "), false)
		}
	}
}

func parseTableColumnOptions(raw any) map[string]string {
	switch opts := raw.(type) {
	case []any:
		if len(opts) == 0 {
			return nil
		}
		labels := make(map[string]string, len(opts))
		for _, item := range opts {
			optMap, ok := item.(map[string]any)
			if !ok {
				continue
			}
			label := firstNonEmptyStr(
				cardTextField(optMap["text"]),
				cardTextField(optMap["label"]),
				cardTextField(optMap["content"]),
			)
			if label == "" {
				continue
			}
			for _, keyField := range []string{"name", "value", "key", "id"} {
				if k := tableOptionKey(optMap[keyField]); k != "" {
					labels[k] = label
				}
			}
		}
		if len(labels) == 0 {
			return nil
		}
		return labels
	case map[string]any:
		if len(opts) == 0 {
			return nil
		}
		labels := make(map[string]string, len(opts))
		keys := make([]string, 0, len(opts))
		for k := range opts {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			trimmedKey := strings.TrimSpace(k)
			if trimmedKey == "" {
				continue
			}
			v := opts[k]
			var label string
			if optMap, ok := v.(map[string]any); ok {
				label = firstNonEmptyStr(
					cardTextField(optMap["text"]),
					cardTextField(optMap["label"]),
					cardTextField(optMap),
				)
				if label != "" {
					for _, keyField := range []string{"name", "value", "key", "id"} {
						if subKey := tableOptionKey(optMap[keyField]); subKey != "" {
							labels[subKey] = label
						}
					}
				}
			} else {
				label = cardTextField(v)
			}
			if label != "" {
				labels[trimmedKey] = label
			}
		}
		if len(labels) == 0 {
			return nil
		}
		return labels
	default:
		return nil
	}
}

func tableOptionKey(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	default:
		return ""
	}
}

func (w *cardWalker) emitTableCell(v any, col tableColumnDef, depth int) {
	if w.truncated {
		return
	}
	if depth > maxCardExtractDepth {
		w.truncated = true
		return
	}
	switch x := v.(type) {
	case []any:
		for _, item := range x {
			if w.truncated {
				return
			}
			w.emitTableCell(item, col, depth+1)
		}
	default:
		if cell := w.formatTableCellForColumn(v, col, depth); cell != "" {
			w.emit(cell, false)
		}
	}
}

func (w *cardWalker) formatTableCellForColumn(v any, col tableColumnDef, depth int) string {
	if depth > maxCardExtractDepth {
		w.truncated = true
		return ""
	}
	switch col.dataType {
	case "persons":
		return w.formatPersonsTableCell(v, depth)
	case "options":
		return w.formatOptionsTableCell(v, col.optionLabels, depth)
	default:
		return w.formatTableCell(v, depth)
	}
}

func (w *cardWalker) formatPersonsTableCell(v any, depth int) string {
	if depth > maxCardExtractDepth {
		w.truncated = true
		return ""
	}
	switch x := v.(type) {
	case string:
		if len(w.mentionByID) == 0 {
			return ""
		}
		id := strings.TrimSpace(x)
		if id == "" {
			return ""
		}
		return strings.TrimSpace(w.mentionByID[id])
	case map[string]any:
		if name := w.lookupMentionName(x); name != "" {
			return name
		}
		if idMap, ok := x["id"].(map[string]any); ok {
			return w.lookupMentionName(idMap)
		}
		return ""
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			if s := w.formatPersonsTableCell(item, depth+1); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, ", ")
	default:
		return ""
	}
}

func (w *cardWalker) formatOptionsTableCell(v any, optionLabels map[string]string, depth int) string {
	if depth > maxCardExtractDepth {
		w.truncated = true
		return ""
	}
	switch x := v.(type) {
	case string:
		trimmed := strings.TrimSpace(x)
		if trimmed == "" {
			return ""
		}
		if label, ok := optionLabels[x]; ok {
			return label
		}
		if label, ok := optionLabels[trimmed]; ok {
			return label
		}
		return trimmed
	case float64:
		s := strconv.FormatFloat(x, 'f', -1, 64)
		if label, ok := optionLabels[s]; ok {
			return label
		}
		return s
	case bool:
		s := strconv.FormatBool(x)
		if label, ok := optionLabels[s]; ok {
			return label
		}
		return s
	case map[string]any:
		tag := strings.ToLower(strings.TrimSpace(stringField(x, "tag")))
		if isInteractiveControlTag(tag) || isUnsupportedVisualTag(tag) {
			return ""
		}
		if txt := firstNonEmptyStr(
			cardTextField(x["text"]),
			cardTextField(x["label"]),
			cardTextField(x["content"]),
		); txt != "" {
			return txt
		}
		for _, keyField := range []string{"name", "value", "key", "id"} {
			if k := tableOptionKey(x[keyField]); k != "" {
				if label, ok := optionLabels[k]; ok {
					return label
				}
			}
		}
		return ""
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			if s := w.formatOptionsTableCell(item, optionLabels, depth+1); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, ", ")
	default:
		return ""
	}
}

func (w *cardWalker) formatTableCell(v any, depth int) string {
	if depth > maxCardExtractDepth {
		w.truncated = true
		return ""
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	case map[string]any:
		tag := strings.ToLower(strings.TrimSpace(stringField(x, "tag")))
		if isInteractiveControlTag(tag) || isUnsupportedVisualTag(tag) {
			return ""
		}
		if tag == "chart" {
			w.skippedUnsupported = true
			return strings.Join(extractChartTitles(x), " - ")
		}
		if tag == "form" {
			return ""
		}
		if tag == "at" {
			return w.formatAtNode(x)
		}
		return firstNonEmptyStr(cardTextField(x), stringField(x, "user_name"), stringField(x, "name"), w.lookupMentionName(x))
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			if s := w.formatTableCell(item, depth+1); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, ", ")
	case nil:
		return ""
	default:
		return strings.TrimSpace(fmt.Sprint(x))
	}
}

func isInteractiveControlTag(tag string) bool {
	switch tag {
	case "action", "button",
		"select_static", "select_person", "multi_select_static", "multi_select_person",
		"picker_datetime", "date_picker", "picker_time",
		"overflow", "input", "checker",
		"hr", "divider", "standard_icon":
		return true
	}
	return false
}

func isUnsupportedVisualTag(tag string) bool {
	switch tag {
	case "img", "image", "img_combination", "video", "audio", "file", "media":
		return true
	}
	return false
}

func isHiddenCardKey(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "value", "extra", "behaviors", "callback", "confirm", "actions", "icon", "ud_icon", "style", "config", "hover_tips", "chart_spec", "vchart_spec":
		return true
	}
	return false
}

func cardTextField(v any) string {
	return cardTextFieldDepth(v, 0)
}

func cardTextFieldDepth(v any, depth int) string {
	if depth > 4 {
		return ""
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case map[string]any:
		if s := firstNonEmptyStr(stringField(x, "content"), stringField(x, "text")); s != "" {
			return s
		}
		if sub, ok := x["text"].(map[string]any); ok {
			if s := cardTextFieldDepth(sub, depth+1); s != "" {
				return s
			}
		}
		if sub, ok := x["content"].(map[string]any); ok {
			if s := cardTextFieldDepth(sub, depth+1); s != "" {
				return s
			}
		}
		if i18nMap, ok := x["i18n"].(map[string]any); ok {
			for _, pref := range []string{"zh_cn", "en_us", "ja_jp"} {
				if s := cardTextFieldDepth(i18nMap[pref], depth+1); s != "" {
					return s
				}
			}
			keys := make([]string, 0, len(i18nMap))
			for k := range i18nMap {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				if s := cardTextFieldDepth(i18nMap[k], depth+1); s != "" {
					return s
				}
			}
		}
		return ""
	default:
		return ""
	}
}

func stringField(m map[string]any, key string) string {
	if s, ok := m[key].(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func formatLinkNode(m map[string]any) string {
	text := firstNonEmptyStr(stringField(m, "text"), stringField(m, "content"))
	href := stringField(m, "href")
	return formatLabelURL(text, href)
}

func formatLabelURL(label, href string) string {
	label = strings.TrimSpace(label)
	href = strings.TrimSpace(href)
	if label != "" && href != "" && href != label {
		return label + " (" + href + ")"
	}
	return firstNonEmptyStr(label, href)
}

func normalizeCardLinkURL(v any) string {
	s, ok := v.(string)
	if !ok {
		return ""
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return ""
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return ""
	}
	return s
}

func firstValidCardLinkURL(candidates ...any) string {
	for _, c := range candidates {
		if u := normalizeCardLinkURL(c); u != "" {
			return u
		}
	}
	return ""
}

func extractCardLinkURL(v any) string {
	if s := normalizeCardLinkURL(v); s != "" {
		return s
	}
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	return firstValidCardLinkURL(m["default_url"], m["url"], m["pc_url"], m["android_url"], m["ios_url"])
}

func buttonLinkURL(m map[string]any) string {
	if behaviors, ok := m["behaviors"].([]any); ok {
		for _, raw := range behaviors {
			bm, ok := raw.(map[string]any)
			if !ok || !strings.EqualFold(stringField(bm, "type"), "open_url") {
				continue
			}
			if u := firstValidCardLinkURL(bm["default_url"], bm["url"], bm["pc_url"], bm["android_url"], bm["ios_url"]); u != "" {
				return u
			}
		}
	}
	if u := normalizeCardLinkURL(m["url"]); u != "" {
		return u
	}
	return extractCardLinkURL(m["multi_url"])
}

func formatButtonLink(m map[string]any) string {
	href := buttonLinkURL(m)
	if href == "" {
		return ""
	}
	label := firstNonEmptyStr(cardTextField(m["text"]), cardTextField(m["content"]))
	return formatLabelURL(label, href)
}

func (w *cardWalker) lookupMentionName(m map[string]any) string {
	if len(w.mentionByID) == 0 {
		return ""
	}
	for _, field := range []string{"user_id", "open_id", "union_id", "id", "key"} {
		if id := stringField(m, field); id != "" {
			if resolved := strings.TrimSpace(w.mentionByID[id]); resolved != "" {
				return resolved
			}
		}
	}
	return ""
}

func (w *cardWalker) formatAtNode(m map[string]any) string {
	for _, field := range []string{"user_id", "open_id", "id"} {
		if strings.EqualFold(stringField(m, field), "all") {
			return "@all"
		}
	}
	name := firstNonEmptyStr(stringField(m, "user_name"), stringField(m, "name"), w.lookupMentionName(m))
	name = strings.TrimSpace(strings.TrimPrefix(name, "@"))
	if name == "" {
		return ""
	}
	return "@" + name
}

func needsInlineSpace(prev, next string) bool {
	if prev == "" || next == "" {
		return false
	}
	last, _ := utf8.DecodeLastRuneInString(prev)
	first, _ := utf8.DecodeRuneInString(next)
	if strings.ContainsRune(" \t\n([{\"'（【", last) || strings.ContainsRune(" \t\n.,;:!?)]}\"'，。！？；：）】", first) {
		return false
	}
	return true
}

func clipCardRunes(s string, limit int) (string, bool) {
	if limit <= 0 || utf8.RuneCountInString(s) <= limit {
		return s, false
	}
	i := 0
	for count := 0; count < limit && i < len(s); count++ {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	return strings.TrimSpace(s[:i]), true
}
