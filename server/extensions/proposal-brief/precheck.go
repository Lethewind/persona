package proposalbrief

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	docPrecheckBackgroundFallbackRunes = 1500
	docPrecheckStaleThreshold          = 7 * 24 * time.Hour
	docPrecheckMaxBareIDFindings       = 8
	docPrecheckMaxCodenameFindings     = 8
	docPrecheckMaxDecisionFindings     = 6
)

// --- DocPrecheckCode closed enum ---

const (
	docPrecheckInvalid uint8 = iota
	docPrecheckBareIDInBackground
	docPrecheckUndefinedCodename
	docPrecheckDecisionMissingRationale
	docPrecheckStaleAgentDoc
)

// DocPrecheckCode is a closed anonymous finding identifier emitted by zero-RPC local proposal
// document prechecks.
type DocPrecheckCode struct{ value uint8 }

var (
	DocPrecheckBareIDInBackground       = DocPrecheckCode{value: docPrecheckBareIDInBackground}
	DocPrecheckUndefinedCodename        = DocPrecheckCode{value: docPrecheckUndefinedCodename}
	DocPrecheckDecisionMissingRationale = DocPrecheckCode{value: docPrecheckDecisionMissingRationale}
	DocPrecheckStaleAgentDoc            = DocPrecheckCode{value: docPrecheckStaleAgentDoc}
)

var docPrecheckCodeNames = [...]string{
	docPrecheckBareIDInBackground:       "bare_id_in_background",
	docPrecheckUndefinedCodename:        "undefined_codename",
	docPrecheckDecisionMissingRationale: "decision_missing_rationale",
	docPrecheckStaleAgentDoc:            "stale_agent_doc_gt_7d",
}

func AllDocPrecheckCodes() []DocPrecheckCode {
	return []DocPrecheckCode{
		DocPrecheckBareIDInBackground,
		DocPrecheckUndefinedCodename,
		DocPrecheckDecisionMissingRationale,
		DocPrecheckStaleAgentDoc,
	}
}

func ParseDocPrecheckCode(raw string) (DocPrecheckCode, bool) {
	norm := asciiLower(strings.TrimSpace(raw))
	for i := docPrecheckBareIDInBackground; i <= docPrecheckStaleAgentDoc; i++ {
		if docPrecheckCodeNames[i] == norm {
			return DocPrecheckCode{value: i}, true
		}
	}
	return DocPrecheckCode{}, false
}

func (c DocPrecheckCode) Valid() bool {
	return c.value >= docPrecheckBareIDInBackground && c.value <= docPrecheckStaleAgentDoc
}

func (c DocPrecheckCode) String() string {
	if !c.Valid() {
		return ""
	}
	return docPrecheckCodeNames[c.value]
}

func (c DocPrecheckCode) MarshalJSON() ([]byte, error) {
	return marshalClosedEnum("DocPrecheckCode", c.Valid(), c.String())
}

func (c *DocPrecheckCode) UnmarshalJSON(data []byte) error {
	return unmarshalClosedEnum("DocPrecheckCode", data, ParseDocPrecheckCode, c)
}

// --- Immutable precheck value records (zero exported fields) ---

// DocOrigin identifies who authored a document write. The neutral outbound
// observe contract does not carry origin, so the extension ledger records
// doc_write observations as agent writes (the Core producer only emits them
// for agent node writes); the value exists to keep the stale rule faithful.
type DocOrigin struct{ value uint8 }

const (
	docOriginInvalid uint8 = iota
	docOriginAgent
	docOriginHuman
)

var (
	DocOriginAgent = DocOrigin{value: docOriginAgent}
	DocOriginHuman = DocOrigin{value: docOriginHuman}
)

var docOriginNames = [...]string{
	docOriginAgent: "agent",
	docOriginHuman: "human",
}

func ParseDocOrigin(raw string) (DocOrigin, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "agent":
		return DocOriginAgent, true
	case "human":
		return DocOriginHuman, true
	default:
		return DocOrigin{}, false
	}
}

func (o DocOrigin) Valid() bool { return o.value >= docOriginAgent && o.value <= docOriginHuman }
func (o DocOrigin) String() string {
	if !o.Valid() {
		return ""
	}
	return docOriginNames[o.value]
}

// DocWriteRecord is an immutable local write-ledger entry recording when a document was last
// written and by whom (agent vs human), enabling zero-RPC staleness checks without fetching remote
// document metadata.
type DocWriteRecord struct {
	docKey        string
	lastWrittenAt time.Time
	revision      string
	origin        DocOrigin
	tool          string
}

// NewDocWriteRecord constructs an immutable DocWriteRecord.
func NewDocWriteRecord(
	docKey string,
	lastWrittenAt time.Time,
	revision string,
	origin DocOrigin,
	tool string,
) DocWriteRecord {
	var ts time.Time
	if !lastWrittenAt.IsZero() {
		ts = lastWrittenAt.UTC()
	}
	return DocWriteRecord{
		docKey:        strings.TrimSpace(docKey),
		lastWrittenAt: ts,
		revision:      strings.TrimSpace(revision),
		origin:        origin,
		tool:          strings.TrimSpace(tool),
	}
}

func (r DocWriteRecord) DocKey() string { return r.docKey }
func (r DocWriteRecord) LastWrittenAt() time.Time {
	return r.lastWrittenAt
}
func (r DocWriteRecord) Revision() string  { return r.revision }
func (r DocWriteRecord) Origin() DocOrigin { return r.origin }
func (r DocWriteRecord) Tool() string      { return r.tool }
func (r DocWriteRecord) Valid() bool {
	return r.docKey != "" && !r.lastWrittenAt.IsZero() && r.origin.Valid()
}

// DocPrecheckFinding is one immutable deterministic precheck observation on a proposal document.
type DocPrecheckFinding struct {
	code     DocPrecheckCode
	token    string
	section  string
	guidance string
}

// NewDocPrecheckFinding constructs an immutable DocPrecheckFinding.
func NewDocPrecheckFinding(code DocPrecheckCode, token, section, guidance string) DocPrecheckFinding {
	return DocPrecheckFinding{
		code:     code,
		token:    sanitizeText(token, 64),
		section:  strings.TrimSpace(section),
		guidance: sanitizeText(guidance, 180),
	}
}

func (f DocPrecheckFinding) Code() DocPrecheckCode { return f.code }
func (f DocPrecheckFinding) Token() string         { return f.token }
func (f DocPrecheckFinding) Section() string       { return f.section }
func (f DocPrecheckFinding) Guidance() string      { return f.guidance }
func (f DocPrecheckFinding) Valid() bool           { return f.code.Valid() }

// DocPrecheckReport is the immutable aggregate output of PrecheckProposalDoc.
type DocPrecheckReport struct {
	findings              []DocPrecheckFinding
	flaggedBareIDs        []string
	undefinedCodenames    []string
	missingRationaleCount int
	staleAgentDoc         bool
	staleDays             int
}

func (r DocPrecheckReport) Findings() []DocPrecheckFinding { return slices.Clone(r.findings) }
func (r DocPrecheckReport) HasFindings() bool              { return len(r.findings) > 0 }
func (r DocPrecheckReport) FlaggedBareIDs() []string       { return slices.Clone(r.flaggedBareIDs) }
func (r DocPrecheckReport) UndefinedCodenames() []string   { return slices.Clone(r.undefinedCodenames) }
func (r DocPrecheckReport) MissingRationaleCount() int     { return r.missingRationaleCount }
func (r DocPrecheckReport) StaleAgentDoc() bool            { return r.staleAgentDoc }
func (r DocPrecheckReport) StaleDays() int                 { return r.staleDays }

// Codes returns sorted, deduplicated anonymous DocPrecheckCode strings suitable for zero-PII
// telemetry.
func (r DocPrecheckReport) Codes() []string {
	if len(r.findings) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(r.findings))
	out := make([]string, 0, len(r.findings))
	for _, f := range r.findings {
		if !f.code.Valid() {
			continue
		}
		code := f.code.String()
		if _, dup := seen[code]; dup {
			continue
		}
		seen[code] = struct{}{}
		out = append(out, code)
	}
	slices.Sort(out)
	return out
}

// PrecheckProposalDoc executes Persona's zero-RPC deterministic proposal-doc prechecks using only
// docText, in-scope humanCorpus (H), and an optional local DocWriteRecord:
//  1. Bare >=7-digit numeric IDs in the Background/Opening section (excluding dates, versions/decimals,
//     unit-quantified metrics, and IDs paired with a parenthesized business label).
//  2. Undefined internal codenames (architecture/track labels and non-standard uppercase tokens)
//     that are BOTH absent from humanCorpus AND never defined in docText.
//  3. Pending decision / sign-off items lacking rationale or trade-off cues.
//  4. Agent-authored documents unchanged for > 7 days per localRecord (human or unrecorded docs
//     never trigger).
func PrecheckProposalDoc(
	docText string,
	humanCorpus []string,
	localRecord *DocWriteRecord,
	now time.Time,
) DocPrecheckReport {
	norm := normalizeLF(docText)
	var report DocPrecheckReport

	// 1. Bare >=7-digit IDs in Background/Opening section.
	if strings.TrimSpace(norm) != "" {
		bg := extractBackgroundSection(norm)
		bgClean := stripDocNonProse(bg)
		bareIDs := findBareIDsInBackground(bgClean)
		if len(bareIDs) > docPrecheckMaxBareIDFindings {
			bareIDs = bareIDs[:docPrecheckMaxBareIDFindings]
		}
		report.flaggedBareIDs = bareIDs
		for _, id := range bareIDs {
			report.findings = append(report.findings, NewDocPrecheckFinding(
				DocPrecheckBareIDInBackground,
				id,
				"background",
				"bare numeric ID in background opening without business label",
			))
		}

		// 2. Undefined internal codenames (absent in H and undefined in doc).
		// A nil corpus means conversation history was not supplied (the neutral
		// outbound.prepare contract carries none), so the rule cannot tell
		// "never mentioned" from "corpus unavailable". Skip it rather than raise
		// a false undefined_codename that pushes the model to rewrite a real term.
		// A non-nil corpus — even an explicitly empty one — is an available,
		// checked vocabulary and keeps the detection behavior.
		if humanCorpus != nil {
			fullClean := stripDocNonProse(norm)
			codenames := findUndefinedCodenames(norm, fullClean, humanCorpus)
			if len(codenames) > docPrecheckMaxCodenameFindings {
				codenames = codenames[:docPrecheckMaxCodenameFindings]
			}
			report.undefinedCodenames = codenames
			for _, cn := range codenames {
				report.findings = append(report.findings, NewDocPrecheckFinding(
					DocPrecheckUndefinedCodename,
					cn,
					"body",
					"internal codename absent from human conversation history and undefined in document",
				))
			}
		}

		// 3. Pending decisions / sign-off items lacking rationale or trade-off cues.
		missingItems := findDecisionsMissingRationale(norm)
		report.missingRationaleCount = len(missingItems)
		limit := min(len(missingItems), docPrecheckMaxDecisionFindings)
		for i := 0; i < limit; i++ {
			report.findings = append(report.findings, NewDocPrecheckFinding(
				DocPrecheckDecisionMissingRationale,
				missingItems[i],
				"decisions",
				"decision or sign-off item lacks explicit rationale or trade-off",
			))
		}
	}

	// 4. Stale agent-authored doc (> 7d unchanged in local write ledger; human/unrecorded never flagged).
	if localRecord != nil &&
		localRecord.Origin() == DocOriginAgent &&
		!localRecord.LastWrittenAt().IsZero() &&
		!now.IsZero() {
		age := now.Sub(localRecord.LastWrittenAt())
		if age > docPrecheckStaleThreshold {
			days := int(age / (24 * time.Hour))
			if days < 7 {
				days = 7
			}
			report.staleAgentDoc = true
			report.staleDays = days
			report.findings = append(report.findings, NewDocPrecheckFinding(
				DocPrecheckStaleAgentDoc,
				fmt.Sprintf("%dd", days),
				"freshness",
				"agent-drafted document unchanged for more than 7 days in local ledger",
			))
		}
	}

	return report
}

// --- Rule 1 helpers: background extraction & bare >=7-digit ID scanning ---

func extractBackgroundSection(norm string) string {
	lines := strings.Split(norm, "\n")
	var (
		inFence       bool
		fenceChar     byte
		fenceLen      int
		h2Count       int
		inNamedBgSec  bool
		namedBgLevel  int
		openingLines  []string
		namedBgLines  []string
		hasNamedBgSec bool
	)
	for _, line := range lines {
		if ch, n, ok := parseFenceLine(line); ok {
			if !inFence {
				inFence, fenceChar, fenceLen = true, ch, n
			} else if ch == fenceChar && n >= fenceLen && strings.TrimSpace(strings.TrimLeft(strings.TrimLeft(line, " \t"), string(ch))) == "" {
				inFence = false
			}
			if h2Count < 2 {
				openingLines = append(openingLines, line)
			} else if inNamedBgSec {
				namedBgLines = append(namedBgLines, line)
			}
			continue
		}
		if !inFence {
			if level, title, isH := parseMarkdownHeading(line); isH {
				if level == 2 {
					h2Count++
				}
				if inNamedBgSec && level <= namedBgLevel {
					inNamedBgSec = false
				}
				if level >= 2 && level <= 3 && isBackgroundHeading(title) {
					hasNamedBgSec = true
					if h2Count >= 2 {
						inNamedBgSec = true
						namedBgLevel = level
					}
				}
			}
		}
		if h2Count < 2 {
			openingLines = append(openingLines, line)
		} else if inNamedBgSec {
			namedBgLines = append(namedBgLines, line)
		}
	}
	opening := strings.Join(openingLines, "\n")
	if h2Count == 0 {
		return clipPrefixRunes(norm, docPrecheckBackgroundFallbackRunes)
	}
	if !hasNamedBgSec && h2Count == 1 {
		opening = clipPrefixRunes(opening, docPrecheckBackgroundFallbackRunes)
	}
	if len(namedBgLines) == 0 {
		return opening
	}
	return opening + "\n\n" + strings.Join(namedBgLines, "\n")
}

func isBackgroundHeading(title string) bool {
	low := asciiLower(strings.TrimSpace(title))
	for _, kw := range []string{
		"background", "overview", "context", "motivation", "problem",
		"背景", "概述", "引言", "目标",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func clipPrefixRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}

func parseFenceLine(line string) (ch byte, n int, ok bool) {
	trimmed := strings.TrimLeft(line, " \t")
	if len(trimmed) < 3 {
		return 0, 0, false
	}
	if trimmed[0] != '`' && trimmed[0] != '~' {
		return 0, 0, false
	}
	c := trimmed[0]
	i := 0
	for i < len(trimmed) && trimmed[i] == c {
		i++
	}
	if i < 3 {
		return 0, 0, false
	}
	// CommonMark backtick fences cannot contain backticks in the info string (inline code spans).
	if c == '`' && strings.ContainsRune(trimmed[i:], '`') {
		return 0, 0, false
	}
	return c, i, true
}

func parseMarkdownHeading(line string) (level int, title string, ok bool) {
	trimmed := strings.TrimLeft(line, " \t")
	if !strings.HasPrefix(trimmed, "#") {
		return 0, "", false
	}
	i := 0
	for i < len(trimmed) && trimmed[i] == '#' {
		i++
	}
	if i == 0 || i > 6 || i >= len(trimmed) || (trimmed[i] != ' ' && trimmed[i] != '\t') {
		return 0, "", false
	}
	t := strings.TrimSpace(trimmed[i:])
	t = strings.TrimRight(t, "# \t")
	return i, strings.TrimSpace(t), true
}

func stripDocNonProse(norm string) string {
	s := stripFencedCodeBlocks(norm)
	s = stripInlineCodeSpans(s)
	s = stripMarkdownLinks(s)
	s = stripHTTPURLsKeepLines(s)
	return s
}

func stripFencedCodeBlocks(norm string) string {
	lines := strings.Split(norm, "\n")
	var (
		inFence   bool
		fenceChar byte
		fenceLen  int
	)
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if ch, n, ok := parseFenceLine(line); ok {
			if !inFence {
				inFence, fenceChar, fenceLen = true, ch, n
				out = append(out, "")
				continue
			}
			if ch == fenceChar && n >= fenceLen && strings.TrimSpace(strings.TrimLeft(strings.TrimLeft(line, " \t"), string(ch))) == "" {
				inFence = false
				out = append(out, "")
				continue
			}
		}
		if inFence {
			out = append(out, "")
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func stripInlineCodeSpans(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	n := len(s)
	for i := 0; i < n; {
		if s[i] != '`' {
			b.WriteByte(s[i])
			i++
			continue
		}
		start := i
		for i < n && s[i] == '`' {
			i++
		}
		delim := s[start:i]
		closeRel := strings.Index(s[i:], delim)
		if closeRel >= 0 && !strings.ContainsRune(s[i:i+closeRel], '\n') {
			b.WriteByte(' ')
			i += closeRel + len(delim)
			continue
		}
		b.WriteString(delim)
	}
	return b.String()
}

// stripMarkdownLinks replaces [label](url) spans (single-line) with a single space while leaving
// non-link brackets untouched.
func stripMarkdownLinks(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	n := len(s)
	for i := 0; i < n; {
		if s[i] == '[' {
			closeBracket := findSameLineCloseBracket(s, i+1)
			if closeBracket > i && closeBracket+1 < n && s[closeBracket+1] == '(' {
				closeParen := findBalancedSameLineParen(s, closeBracket+2)
				if closeParen > closeBracket+1 {
					inner := strings.TrimSpace(s[closeBracket+2 : closeParen])
					if inner != "" && !strings.ContainsAny(inner, "\n\r") {
						b.WriteByte(' ')
						i = closeParen + 1
						continue
					}
				}
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func findSameLineCloseBracket(s string, from int) int {
	for i := from; i < len(s); i++ {
		if s[i] == '\n' || s[i] == '[' {
			return -1
		}
		if s[i] == ']' {
			return i
		}
	}
	return -1
}

func findBalancedSameLineParen(s string, from int) int {
	depth := 1
	for i := from; i < len(s); i++ {
		switch s[i] {
		case '\n':
			return -1
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func stripHTTPURLsKeepLines(s string) string {
	low := asciiLower(s)
	var b strings.Builder
	b.Grow(len(s))
	n := len(s)
	for i := 0; i < n; {
		if (i == 0 || !isASCIILetter(s[i-1])) &&
			((n-i >= 8 && low[i:i+8] == "https://") || (n-i >= 7 && low[i:i+7] == "http://")) {
			for i < n {
				r, size := utf8.DecodeRuneInString(s[i:])
				if isURLTerminatorRune(r) {
					break
				}
				i += size
			}
			b.WriteByte(' ')
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func findBareIDsInBackground(cleaned string) []string {
	var out []string
	seen := make(map[string]struct{})
	n := len(cleaned)
	for i := 0; i < n; {
		if cleaned[i] < '0' || cleaned[i] > '9' {
			i++
			continue
		}
		j := i
		for j < n && cleaned[j] >= '0' && cleaned[j] <= '9' {
			j++
		}
		digits := cleaned[i:j]
		if len(digits) < 7 {
			i = j
			continue
		}
		// Exclude decimals and dotted versions (e.g. 1.2345678, 1234567.89), while still
		// flagging sentence-ending bare IDs (e.g. "mismatch on 73829104.").
		dotBefore := i >= 2 && cleaned[i-1] == '.' && cleaned[i-2] >= '0' && cleaned[i-2] <= '9'
		dotAfter := j+1 < n && cleaned[j] == '.' && cleaned[j+1] >= '0' && cleaned[j+1] <= '9'
		if dotBefore || dotAfter {
			i = j
			continue
		}
		// Exclude embedded substrings inside long hex/alphanumeric tokens (both sides ASCII letters).
		if i > 0 && isASCIILetter(cleaned[i-1]) && j < n && isASCIILetter(cleaned[j]) {
			i = j
			continue
		}
		// Exclude valid 8-digit calendar dates (19900101..20991231).
		if isValid8DigitDate(digits) {
			i = j
			continue
		}
		// Exclude unit-quantified metrics (ms, s, 次, 行, 条, KB, MB, GB, %, etc.).
		if hasMetricUnitAfter(cleaned, j) {
			i = j
			continue
		}
		// Exclude IDs accompanied by a parenthesized business label in either direction.
		if hasParenthesizedBusinessLabel(cleaned, i, j) {
			i = j
			continue
		}
		if _, dup := seen[digits]; !dup {
			seen[digits] = struct{}{}
			out = append(out, digits)
		}
		i = j
	}
	return out
}

func isValid8DigitDate(digits string) bool {
	if len(digits) != 8 {
		return false
	}
	year, errY := strconv.Atoi(digits[0:4])
	month, errM := strconv.Atoi(digits[4:6])
	day, errD := strconv.Atoi(digits[6:8])
	if errY != nil || errM != nil || errD != nil {
		return false
	}
	if year < 1990 || year > 2099 || month < 1 || month > 12 || day < 1 || day > 31 {
		return false
	}
	t := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
	return t.Year() == year && int(t.Month()) == month && t.Day() == day
}

func hasMetricUnitAfter(s string, pos int) bool {
	if pos >= len(s) {
		return false
	}
	p := pos
	if s[p] == ' ' {
		p++
	}
	if p >= len(s) {
		return false
	}
	rest := s[p:]
	// Symbol and unambiguous multi-rune CJK units.
	for _, u := range []string{"%", "毫秒", "字节", "分钟", "小时", "人次", "条数", "行数"} {
		if strings.HasPrefix(rest, u) {
			return true
		}
	}
	// Single-rune CJK measure units require a non-Han boundary after so phrases like
	// "73829104 分析" or "73829104 人工" are still flagged as bare IDs.
	for _, u := range []string{"次", "行", "条", "个", "件", "笔", "元", "人", "秒", "分", "天"} {
		if strings.HasPrefix(rest, u) {
			after := len(u)
			if after == len(rest) {
				return true
			}
			nextR, _ := utf8.DecodeRuneInString(rest[after:])
			if !unicode.Is(unicode.Han, nextR) {
				return true
			}
		}
	}
	// ASCII units (case-insensitive via bounded asciiLower, requiring non-ident boundary after).
	lowRest := asciiLower(rest[:min(len(rest), 16)])
	for _, u := range []string{"ms", "us", "ns", "kb", "mb", "gb", "tb", "qps", "rps", "bps", "px", "s", "b"} {
		if strings.HasPrefix(lowRest, u) {
			after := len(u)
			if after == len(lowRest) || !isASCIIIdentChar(lowRest[after]) {
				return true
			}
		}
	}
	return false
}

func hasParenthesizedBusinessLabel(s string, start, end int) bool {
	// Case A: ID immediately followed by parenthesized descriptive label, e.g. `73829104（结算工单）` or `73829104 (billing ticket)`.
	p := end
	for p < len(s) && (s[p] == ' ' || s[p] == '\t') {
		p++
	}
	if p < len(s) {
		openR, openSz := utf8.DecodeRuneInString(s[p:])
		if openR == '(' || openR == '（' {
			closeChar := ')'
			if openR == '（' {
				closeChar = '）'
			}
			innerStart := p + openSz
			if rel := strings.IndexRune(s[innerStart:], closeChar); rel > 0 && !strings.ContainsRune(s[innerStart:innerStart+rel], '\n') {
				if looksLikeBusinessLabel(s[innerStart : innerStart+rel]) {
					return true
				}
			}
		}
	}

	// Case B: ID inside parens preceded by business label, e.g. `结算工单（73829104）` or `Billing Ticket (ID: 73829104)`.
	lineStart := strings.LastIndexByte(s[:start], '\n') + 1
	before := s[lineStart:start]
	openIdx := -1
	var closeWant rune
	for idx := len(before); idx > 0; {
		r, sz := utf8.DecodeLastRuneInString(before[:idx])
		idx -= sz
		if r == ')' || r == '）' {
			break
		}
		if r == '(' {
			openIdx = lineStart + idx
			closeWant = ')'
			break
		}
		if r == '（' {
			openIdx = lineStart + idx
			closeWant = '）'
			break
		}
	}
	if openIdx >= lineStart {
		// Verify closing paren exists on the same line after end.
		lineEnd := strings.IndexByte(s[end:], '\n')
		tail := s[end:]
		if lineEnd >= 0 {
			tail = s[end : end+lineEnd]
		}
		if closeRel := strings.IndexRune(tail, closeWant); closeRel >= 0 && !strings.ContainsAny(tail[:closeRel], "(（") {
			// Check the text inside the parens before the ID is just optional whitespace/tag (`ID:`, `#`, `No.`),
			// OR contains a descriptive business label itself.
			_, openSz := utf8.DecodeRuneInString(s[openIdx:])
			insideBefore := strings.TrimSpace(s[openIdx+openSz : start])
			if looksLikeBusinessLabel(insideBefore) {
				return true
			}
			prefixOutside := strings.TrimRight(s[lineStart:openIdx], " \t")
			if tailLabelHasBusinessName(prefixOutside) {
				return true
			}
		}
	}
	return false
}

func looksLikeBusinessLabel(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	hanCount := 0
	for _, r := range trimmed {
		if unicode.Is(unicode.Han, r) {
			hanCount++
			if hanCount >= 2 {
				return true
			}
		}
	}
	low := asciiLower(trimmed)
	for _, w := range strings.FieldsFunc(low, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'))
	}) {
		if len(w) >= 3 && !isGenericIDTag(w) && !isAllDigits(w) {
			return true
		}
	}
	return false
}

func tailLabelHasBusinessName(prefix string) bool {
	if prefix == "" {
		return false
	}
	// Grab the trailing phrase immediately before the opening parenthesis.
	cut := strings.LastIndexAny(prefix, "，。；：、,.;:!?！？\n\t|")
	phrase := prefix
	if cut >= 0 {
		_, sz := utf8.DecodeRuneInString(prefix[cut:])
		phrase = prefix[cut+sz:]
	}
	return looksLikeBusinessLabel(strings.TrimSpace(phrase))
}

func isGenericIDTag(word string) bool {
	switch word {
	case "id", "ids", "no", "num", "number", "ref", "code", "key", "uid", "gid", "tid", "pid", "cid", "oid":
		return true
	}
	return false
}

// --- Rule 2 helpers: undefined internal codenames ---

var englishCodenamePrefixes = [...]string{
	"chain", "track", "module", "lane", "region", "pipeline",
	"stream", "tier", "cluster", "cohort", "model",
}

var cjkCodenamePrefixes = [...]string{
	"链路", "机型", "模块", "通道",
}

var standardAcronymsAndHeaders = map[string]struct{}{
	// Standard technical acronyms from spec + common engineering standards.
	"HTTP": {}, "HTTPS": {}, "JSON": {}, "JSONL": {}, "YAML": {}, "TOML": {}, "HTML": {},
	"GRPC": {}, "SQL": {}, "API": {}, "RPC": {}, "DAU": {}, "MAU": {}, "QPS": {}, "RPS": {},
	"SLA": {}, "SLO": {}, "P95": {}, "P99": {}, "UTC": {}, "TTL": {}, "URL": {}, "URI": {},
	"SHA": {}, "SHA1": {}, "SHA256": {}, "SDK": {}, "CLI": {}, "PR": {}, "MR": {}, "CI": {},
	"CD": {}, "TBD": {}, "WIP": {}, "TODO": {}, "EOF": {}, "OOM": {}, "DNS": {}, "TCP": {},
	"UDP": {}, "TLS": {}, "SSL": {}, "IAM": {}, "ACL": {}, "PII": {}, "LLM": {}, "UUID": {},
	"HMAC": {}, "UTF8": {}, "ASCII": {}, "POSIX": {}, "SQLITE": {}, "POSTGRES": {}, "REDIS": {},
	"KAFKA": {}, "MYSQL": {}, "REST": {}, "CRUD": {}, "AUTH": {}, "RBAC": {}, "CORS": {},
	"CSRF": {}, "OAUTH": {}, "SAML": {}, "SMTP": {}, "IMAP": {}, "MIME": {}, "BASE64": {},
	"IPV4": {}, "IPV6": {}, "CIDR": {}, "IOPS": {}, "SIMD": {}, "LLVM": {}, "WASM": {},
	"UNIX": {}, "LINUX": {}, "MACOS": {}, "ANDROID": {}, "HTTP2": {}, "HTTPS2": {}, "REGEX": {},
	"MTLS": {}, "OIDC": {}, "JWKS": {}, "GDPR": {}, "MTTR": {}, "RTO": {}, "RPO": {},
	"FIFO": {}, "LIFO": {}, "PROD": {}, "STAGE": {},
	// Common ALL-CAPS prose / RFC / status / section headers that are not internal codenames.
	"MUST": {}, "SHOULD": {}, "NEVER": {}, "ONLY": {},
	"TRUE": {}, "FALSE": {}, "NULL": {}, "NONE": {}, "NOTE": {}, "WARN": {}, "INFO": {},
	"DEBUG": {}, "ERROR": {}, "FATAL": {}, "PASS": {}, "FAIL": {}, "SKIP": {}, "DIFF": {},
	"PATCH": {}, "POST": {}, "HEAD": {}, "DELETE": {}, "SELECT": {}, "INSERT": {}, "UPDATE": {},
	"FROM": {}, "WHERE": {}, "JOIN": {}, "LIMIT": {}, "ORDER": {}, "GROUP": {}, "INDEX": {},
	"TABLE": {}, "SCHEMA": {}, "SYNC": {}, "ASYNC": {}, "DOCS": {}, "WIKI": {}, "DRAFT": {},
	"FINAL": {}, "BRIEF": {}, "SUMMARY": {}, "STATUS": {}, "OWNER": {}, "SCOPE": {}, "RISK": {},
	"RISKS": {}, "COST": {}, "PLAN": {}, "SPEC": {}, "GOAL": {}, "NEXT": {}, "OPEN": {}, "DONE": {},
	"LGTM": {}, "ASAP": {}, "TLDR": {}, "OPTION": {}, "OPTIONS": {}, "BACKGROUND": {}, "OVERVIEW": {},
	"CONTEXT": {}, "PROBLEM": {}, "DECISION": {}, "DECISIONS": {}, "RATIONALE": {}, "APPROVAL": {}, "PROPOSAL": {},
	"APPENDIX": {}, "TIMELINE": {}, "ROLLOUT": {}, "MIGRATION": {}, "METRIC": {}, "METRICS": {}, "TESTING": {},
	"SECURITY": {}, "PRIVACY": {}, "FALLBACK": {}, "BASELINE": {}, "REQUIRED": {}, "OPTIONAL": {},
	"DEFAULT": {}, "ENABLED": {}, "DISABLED": {}, "SHADOW": {}, "ENFORCE": {}, "VERIFY": {},
	"CHECK": {}, "REVIEW": {}, "SIGNOFF": {}, "TARGET": {}, "SOURCE": {}, "OUTPUT": {}, "INPUT": {},
	"FORMAT": {}, "CONFIG": {}, "POLICY": {}, "BUDGET": {}, "GUARD": {}, "AUDIT": {}, "README": {},
	"CHANGELOG": {}, "LICENSE": {}, "NOTICE": {}, "WARNING": {}, "CAUTION": {}, "IMPORTANT": {},
}

func findUndefinedCodenames(rawNorm, cleaned string, humanCorpus []string) []string {
	candidates := extractCodenameCandidates(cleaned)
	if len(candidates) == 0 {
		return nil
	}
	lowerCorpus := make([]string, 0, len(humanCorpus))
	for _, msg := range humanCorpus {
		if trimmed := strings.TrimSpace(msg); trimmed != "" {
			lowerCorpus = append(lowerCorpus, asciiLower(trimmed))
		}
	}
	// Strip fenced code blocks only (keeping bold/tables/inline prose) for definition lookup.
	defDoc := stripFencedCodeBlocks(rawNorm)
	defDocLower := asciiLower(defDoc)

	var out []string
	for _, cand := range candidates {
		if codenameInCorpus(cand, lowerCorpus) {
			continue
		}
		if codenameDefinedInDoc(cand, defDoc, defDocLower) {
			continue
		}
		out = append(out, cand)
	}
	return out
}

func extractCodenameCandidates(cleaned string) []string {
	var out []string
	seen := make(map[string]struct{})
	add := func(raw string) {
		t := strings.TrimSpace(raw)
		if t == "" {
			return
		}
		key := normalizeCodenameKey(t)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, t)
	}

	low := asciiLower(cleaned)
	n := len(cleaned)

	// 1. Architecture / track codenames (English prefixes: "Chain 1", "Track B", "Region-A", ...).
	for i := 0; i < n; i++ {
		if i > 0 && isASCIIIdentChar(cleaned[i-1]) {
			continue
		}
		for _, pref := range englishCodenamePrefixes {
			pl := len(pref)
			if i+pl+2 > n || low[i:i+pl] != pref {
				continue
			}
			sep := cleaned[i+pl]
			if sep != ' ' && sep != '-' {
				continue
			}
			tagStart := i + pl + 1
			tagEnd, ok := scanCodenameSuffix(cleaned, tagStart)
			if !ok {
				continue
			}
			add(cleaned[i:tagEnd])
		}
	}

	// 2. CJK architecture / track codenames ("链路 1", "链路1", "机型 X", "模块 B", "通道 2").
	for i := 0; i < n; {
		matched := false
		for _, pref := range cjkCodenamePrefixes {
			if strings.HasPrefix(cleaned[i:], pref) {
				p := i + len(pref)
				if p < n && (cleaned[p] == ' ' || cleaned[p] == '-') {
					p++
				}
				if tagEnd, ok := scanCodenameSuffix(cleaned, p); ok {
					add(cleaned[i:tagEnd])
					i = tagEnd
					matched = true
					break
				}
			}
		}
		if !matched {
			_, sz := utf8.DecodeRuneInString(cleaned[i:])
			i += sz
		}
	}

	// 3. Non-standard uppercase tokens `[A-Z][A-Z0-9_]{3,12}` at ASCII word boundaries.
	for i := 0; i < n; {
		if cleaned[i] < 'A' || cleaned[i] > 'Z' {
			i++
			continue
		}
		if i > 0 && isASCIIIdentChar(cleaned[i-1]) {
			for i < n && isASCIIIdentChar(cleaned[i]) {
				i++
			}
			continue
		}
		j := i + 1
		letters := 1
		for j < n && ((cleaned[j] >= 'A' && cleaned[j] <= 'Z') || (cleaned[j] >= '0' && cleaned[j] <= '9') || cleaned[j] == '_') {
			if cleaned[j] >= 'A' && cleaned[j] <= 'Z' {
				letters++
			}
			j++
		}
		// Must end on an ASCII word boundary (reject mixed-case identifiers like `CamelCase` or `HTTPServer`).
		if j < n && isASCIIIdentChar(cleaned[j]) {
			for j < n && isASCIIIdentChar(cleaned[j]) {
				j++
			}
			i = j
			continue
		}
		tok := cleaned[i:j]
		if len(tok) >= 4 && len(tok) <= 13 && letters >= 2 && !strings.HasSuffix(tok, "_") {
			if _, std := standardAcronymsAndHeaders[tok]; !std {
				add(tok)
			}
		}
		i = j
	}
	return out
}

// scanCodenameSuffix scans a concise track/lane/model identifier tag after a codename prefix:
// single uppercase letter (`A`, `B`, `X`), 1–2 digits with optional single uppercase letter (`1`, `2B`),
// or uppercase letter + 1–2 digits (`V2`, `A1`), bounded by non-ident on the right.
func scanCodenameSuffix(s string, start int) (int, bool) {
	if start >= len(s) {
		return start, false
	}
	j := start
	for j < len(s) && isASCIIIdentChar(s[j]) {
		j++
	}
	tag := s[start:j]
	if len(tag) == 0 || len(tag) > 3 {
		return start, false
	}
	// Reject slash pairs like "track A/B" or "stream I/O".
	if j+1 < len(s) && s[j] == '/' && isASCIIIdentChar(s[j+1]) {
		return start, false
	}
	// Single uppercase letter (e.g. A, B, X). Exclude English first-person pronoun "I" in
	// phrases like "the model I tested" or "the track I'm updating".
	if len(tag) == 1 && tag[0] >= 'A' && tag[0] <= 'Z' {
		if tag[0] == 'I' {
			if j < len(s) && s[j] == '\'' {
				return start, false
			}
			k := j
			for k < len(s) && (s[k] == ' ' || s[k] == '\t') {
				k++
			}
			if k > j && k < len(s) && s[k] >= 'a' && s[k] <= 'z' {
				return start, false
			}
		}
		return j, true
	}
	// 1–2 digits optionally followed by a single uppercase letter (e.g. 1, 2, 12, 2B);
	// lowercase unit suffixes such as 5s, 2s, 3d, 4h are excluded.
	if tag[0] >= '0' && tag[0] <= '9' {
		d := 0
		for d < len(tag) && tag[d] >= '0' && tag[d] <= '9' {
			d++
		}
		if d <= 2 && (d == len(tag) || (d+1 == len(tag) && tag[d] >= 'A' && tag[d] <= 'Z')) {
			return j, true
		}
		return start, false
	}
	// Uppercase letter + 1–2 digits (e.g. V2, A1, M12).
	if tag[0] >= 'A' && tag[0] <= 'Z' && len(tag) >= 2 && isAllDigits(tag[1:]) {
		return j, true
	}
	return start, false
}

func normalizeCodenameKey(cand string) string {
	low := asciiLower(strings.TrimSpace(cand))
	// Normalize hyphen/space variants so "Region-A" and "Region A" or "链路 1" and "链路1" match consistently.
	if hasHanRune(low) {
		low = strings.ReplaceAll(low, " ", "")
		low = strings.ReplaceAll(low, "-", "")
		return low
	}
	return strings.ReplaceAll(low, "-", " ")
}

func hasHanRune(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func codenameVariantsLower(cand string) []string {
	low := asciiLower(strings.TrimSpace(cand))
	out := []string{low}
	if hasHanRune(low) {
		compact := strings.ReplaceAll(strings.ReplaceAll(low, " ", ""), "-", "")
		if compact != low {
			out = append(out, compact)
		}
		// Also space-separated variant for CJK prefix + tag.
		for _, pref := range cjkCodenamePrefixes {
			if strings.HasPrefix(compact, pref) && len(compact) > len(pref) {
				spaced := pref + " " + compact[len(pref):]
				if !slices.Contains(out, spaced) {
					out = append(out, spaced)
				}
			}
		}
		return out
	}
	if strings.Contains(low, " ") {
		out = append(out, strings.ReplaceAll(low, " ", "-"))
	} else if strings.Contains(low, "-") {
		out = append(out, strings.ReplaceAll(low, "-", " "))
	}
	return out
}

func codenameInCorpus(cand string, lowerCorpus []string) bool {
	if len(lowerCorpus) == 0 {
		return false
	}
	variants := codenameVariantsLower(cand)
	for _, msg := range lowerCorpus {
		for _, v := range variants {
			if matchCodenameBounded(msg, v) {
				return true
			}
		}
	}
	return false
}

func matchCodenameBounded(lowerHaystack, lowerNeedle string) bool {
	if lowerNeedle == "" {
		return false
	}
	firstASCII := lowerNeedle[0] < utf8.RuneSelf && isASCIIIdentChar(lowerNeedle[0])
	lastASCII := lowerNeedle[len(lowerNeedle)-1] < utf8.RuneSelf && isASCIIIdentChar(lowerNeedle[len(lowerNeedle)-1])
	for offset := 0; offset < len(lowerHaystack); {
		rel := strings.Index(lowerHaystack[offset:], lowerNeedle)
		if rel < 0 {
			return false
		}
		start := offset + rel
		end := start + len(lowerNeedle)
		beforeOK := !firstASCII || start == 0 || !isASCIIIdentChar(lowerHaystack[start-1])
		afterOK := !lastASCII || end == len(lowerHaystack) || !isASCIIIdentChar(lowerHaystack[end])
		if beforeOK && afterOK {
			return true
		}
		offset = start + 1
	}
	return false
}

func codenameDefinedInDoc(cand, doc, docLower string) bool {
	variants := codenameVariantsLower(cand)
	// Check line by line for glossary tables and inline definitions.
	lines := strings.Split(doc, "\n")
	lowLines := strings.Split(docLower, "\n")
	for li, line := range lines {
		lowLine := lowLines[li]
		if isCodenameDefinedInTableLine(line, lowLine, variants) {
			return true
		}
		for _, v := range variants {
			if isCodenameDefinedInLine(line, lowLine, v) {
				return true
			}
		}
	}
	return false
}

func isCodenameDefinedInTableLine(line, lowLine string, variants []string) bool {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "|") || strings.Count(trimmed, "|") < 3 {
		return false
	}
	cells := strings.Split(strings.Trim(trimmed, "|"), "|")
	if len(cells) < 2 {
		return false
	}
	for ci, rawCell := range cells {
		cell := strings.TrimSpace(rawCell)
		cell = strings.Trim(cell, "*_` ")
		cellLow := asciiLower(cell)
		for _, v := range variants {
			if cellLow == v {
				// Require at least one other non-empty, non-separator cell in the same row.
				for oi, other := range cells {
					if oi == ci {
						continue
					}
					o := strings.Trim(strings.TrimSpace(other), "-: ")
					if o != "" {
						return true
					}
				}
			}
		}
	}
	_ = lowLine
	return false
}

func isCodenameDefinedInLine(line, lowLine, lowerNeedle string) bool {
	firstASCII := lowerNeedle[0] < utf8.RuneSelf && isASCIIIdentChar(lowerNeedle[0])
	lastASCII := lowerNeedle[len(lowerNeedle)-1] < utf8.RuneSelf && isASCIIIdentChar(lowerNeedle[len(lowerNeedle)-1])
	for offset := 0; offset < len(lowLine); {
		rel := strings.Index(lowLine[offset:], lowerNeedle)
		if rel < 0 {
			return false
		}
		start := offset + rel
		end := start + len(lowerNeedle)
		beforeOK := !firstASCII || start == 0 || !isASCIIIdentChar(lowLine[start-1])
		afterOK := !lastASCII || end == len(lowLine) || !isASCIIIdentChar(lowLine[end])
		if beforeOK && afterOK {
			// Skip optional closing emphasis/code markers right after token: **X**, `X`, _X_.
			afterPos := end
			for afterPos < len(line) && (line[afterPos] == '*' || line[afterPos] == '`' || line[afterPos] == '_') {
				afterPos++
			}
			after := strings.TrimLeft(line[afterPos:], " \t")
			afterLow := asciiLower(after)

			// 1. Parenthetical explanation right after X: X（...） or X(...)
			if strings.HasPrefix(after, "（") {
				if closeRel := strings.Index(after[len("（"):], "）"); closeRel > 0 && looksLikeBusinessLabel(after[len("（"):len("（")+closeRel]) {
					return true
				}
			}
			if strings.HasPrefix(after, "(") {
				if closeRel := strings.IndexByte(after[1:], ')'); closeRel > 0 && looksLikeBusinessLabel(after[1:1+closeRel]) {
					return true
				}
			}

			// 2. Colon / equals / dash definition: X：... / X:... / X = ... / X — ...
			if strings.HasPrefix(after, "：") && strings.TrimSpace(after[len("："):]) != "" {
				return true
			}
			if strings.HasPrefix(after, ":") && strings.TrimSpace(after[1:]) != "" {
				return true
			}
			if (strings.HasPrefix(after, "=") || strings.HasPrefix(after, ":=") || strings.HasPrefix(after, "—") || strings.HasPrefix(after, "–")) &&
				strings.TrimSpace(strings.TrimLeft(after, "=:—– \t")) != "" {
				return true
			}
			if strings.HasPrefix(line[afterPos:], " - ") && strings.TrimSpace(line[afterPos+3:]) != "" {
				return true
			}

			// 3. CJK defining verbs: X 指/是指/负责/表示/代表/用于/即
			for _, verb := range []string{"是指", "指", "负责", "表示", "代表", "用于", "即"} {
				if strings.HasPrefix(after, verb) && strings.TrimSpace(after[len(verb):]) != "" {
					return true
				}
			}

			// 4. English defining verbs: X means / refers to / handles / represents / denotes / is the
			for _, verb := range []string{"means ", "refers to ", "handles ", "represents ", "denotes ", "stands for ", "is the ", "is a ", "is an "} {
				if strings.HasPrefix(afterLow, verb) && strings.TrimSpace(afterLow[len(verb):]) != "" {
					return true
				}
			}

			// 5. Reverse parenthetical definition: `<business description>（X）` or `<business description> (X)`
			beforePos := start
			for beforePos > 0 && (line[beforePos-1] == '*' || line[beforePos-1] == '`' || line[beforePos-1] == '_') {
				beforePos--
			}
			beforeTrim := strings.TrimRight(line[:beforePos], " \t")
			if strings.HasSuffix(beforeTrim, "（") && strings.HasPrefix(after, "）") {
				if tailLabelHasBusinessName(strings.TrimRight(beforeTrim[:len(beforeTrim)-len("（")], " \t")) {
					return true
				}
			}
			if strings.HasSuffix(beforeTrim, "(") && strings.HasPrefix(after, ")") {
				if tailLabelHasBusinessName(strings.TrimRight(beforeTrim[:len(beforeTrim)-1], " \t")) {
					return true
				}
			}
		}
		offset = start + 1
	}
	return false
}

// --- Rule 3 helpers: decision / sign-off items lacking rationale ---

type decisionItemBlock struct {
	head string
	full string
}

func findDecisionsMissingRationale(norm string) []string {
	lines := strings.Split(norm, "\n")
	var (
		inFence        bool
		fenceChar      byte
		fenceLen       int
		inDecisionSec  bool
		decisionSecLvl int
		tableHasRatCol bool
		tableRatColIdx int
		inTable        bool
		missing        []string
	)

	i := 0
	for i < len(lines) {
		line := lines[i]
		if ch, n, ok := parseFenceLine(line); ok {
			if !inFence {
				inFence, fenceChar, fenceLen = true, ch, n
			} else if ch == fenceChar && n >= fenceLen && strings.TrimSpace(strings.TrimLeft(strings.TrimLeft(line, " \t"), string(ch))) == "" {
				inFence = false
			}
			inTable = false
			i++
			continue
		}
		if inFence {
			i++
			continue
		}

		if level, title, isH := parseMarkdownHeading(line); isH {
			inTable = false
			tableHasRatCol = false
			tableRatColIdx = -1
			if inDecisionSec && level <= decisionSecLvl {
				inDecisionSec = false
			}
			if isDecisionHeading(title) {
				inDecisionSec = true
				decisionSecLvl = level
			}
			i++
			continue
		}

		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			inTable = false
			i++
			continue
		}

		// Handle markdown tables inside decision sections.
		if inDecisionSec && strings.HasPrefix(trimmed, "|") && strings.Count(trimmed, "|") >= 2 {
			cells := splitTableRow(trimmed)
			if !inTable {
				// Header row: check if there is a rationale column.
				inTable = true
				tableHasRatCol = false
				tableRatColIdx = -1
				for ci, cell := range cells {
					if hasRationaleCue(cell) {
						tableHasRatCol = true
						tableRatColIdx = ci
						break
					}
				}
				i++
				continue
			}
			if isMarkdownTableSeparator(cells) {
				i++
				continue
			}
			rowText := strings.Join(cells, " ")
			hasRat := hasRationaleCue(rowText)
			if !hasRat && tableHasRatCol && tableRatColIdx >= 0 && tableRatColIdx < len(cells) {
				val := asciiLower(strings.TrimSpace(cells[tableRatColIdx]))
				switch val {
				case "", "-", "—", "--", "tbd", "n/a", "na", "none", "无", "待补充", "待定", "暂无":
				default:
					hasRat = true
				}
			}
			if !hasRat {
				missing = append(missing, clipPrefixRunes(strings.TrimSpace(cells[0]), 60))
			}
			i++
			continue
		}
		inTable = false

		// Check list items (bullet or numbered) both inside decision sections and outside with sign-off cues.
		if indent, body, isBullet := parseListItem(line); isBullet {
			blockLines := []string{body}
			seenAttrs := map[string]bool{}
			if cat, ok := decisionAttributeCategory(body); ok {
				seenAttrs[cat] = true
			}
			j := i + 1
			for j < len(lines) {
				next := lines[j]
				if _, _, isF := parseFenceLine(next); isF {
					break
				}
				if _, _, isH := parseMarkdownHeading(next); isH {
					break
				}
				nextTrim := strings.TrimSpace(next)
				if nextTrim == "" {
					// Peek ahead: if next non-empty line is more indented, keep consuming.
					if j+1 < len(lines) && leadingIndentWidth(lines[j+1]) > indent && strings.TrimSpace(lines[j+1]) != "" {
						j++
						continue
					}
					break
				}
				nextIndent := leadingIndentWidth(next)
				if nextIndent > indent {
					blockLines = append(blockLines, nextTrim)
					j++
					continue
				}
				if nextIndent, nextBody, nextBullet := parseListItem(next); nextBullet {
					// Group consecutive sibling structured decision attribute bullets
					// (Options / Recommendation / Rationale / Cost / Risk) under the same decision item,
					// but start a new decision item when a sibling repeats a category already seen in this block.
					if nextIndent == indent {
						if cat, ok := decisionAttributeCategory(nextBody); ok && !seenAttrs[cat] {
							seenAttrs[cat] = true
							blockLines = append(blockLines, nextBody)
							j++
							continue
						}
					}
					break
				}
				// Same-indent non-bullet continuation line directly under this bullet.
				blockLines = append(blockLines, nextTrim)
				j++
			}
			block := decisionItemBlock{
				head: body,
				full: strings.Join(blockLines, "\n"),
			}
			if inDecisionSec || hasExplicitSignoffCue(block.full) {
				if !hasRationaleCue(block.full) {
					missing = append(missing, clipPrefixRunes(block.head, 60))
				}
			}
			i = j
			continue
		}

		// Standalone non-bullet paragraph inside a decision section with explicit sign-off ask.
		if inDecisionSec && hasExplicitSignoffCue(trimmed) && !hasRationaleCue(trimmed) {
			missing = append(missing, clipPrefixRunes(trimmed, 60))
		}
		i++
	}
	return missing
}

func isDecisionHeading(title string) bool {
	low := asciiLower(strings.TrimSpace(title))
	for _, kw := range []string{
		"待拍板", "待决策", "拍板", "决策", "签核", "待确认",
		"decisions", "decision", "sign-off", "signoff", "approval",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func decisionAttributeCategory(body string) (string, bool) {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return "", false
	}
	colonIdx := strings.IndexAny(trimmed, ":：")
	if colonIdx <= 0 || colonIdx > 48 {
		return "", false
	}
	label := strings.TrimSpace(strings.Trim(trimmed[:colonIdx], "*_` \t"))
	if label == "" {
		return "", false
	}
	switch asciiLower(label) {
	case "option", "options", "alternative", "alternatives", "选项", "選項", "备选", "備選", "方案":
		return "options", true
	case "recommendation", "recommended", "recommend", "建议", "建議", "推荐", "推薦", "建议与理由", "建議與理由":
		return "recommendation", true
	case "rationale", "reason", "reasons", "why", "理由", "依据", "依據", "原因":
		return "rationale", true
	case "trade-off", "tradeoff", "trade off", "权衡", "權衡", "取舍":
		return "tradeoff", true
	case "risk", "risks", "风险", "風險":
		return "risk", true
	case "cost", "cost of wrong choice", "代价", "代價", "错选代价", "錯選代價":
		return "cost", true
	case "consequence", "impact", "后果", "後果", "影响", "影響":
		return "consequence", true
	case "owner", "负责人", "負責人":
		return "owner", true
	case "deadline", "截止时间", "截止時間":
		return "deadline", true
	case "status":
		return "status", true
	case "decision", "结论", "結論":
		return "decision", true
	}
	return "", false
}

func isPastTenseCompletedSignoff(text string) bool {
	for _, cjk := range []string{"已拍板", "已签字", "已签核", "已审批", "已批准", "已通过", "上次拍板", "此前已确认"} {
		if strings.Contains(text, cjk) {
			return true
		}
	}
	low := asciiLower(text)
	for _, phrase := range []string{
		"gave sign-off", "gave sign off", "signed off",
		"was approved", "were approved", "already approved", "has been approved", "had been approved",
		"received approval", "got approval", "obtained approval",
		"approved by", "approved in", "approved on", "previously approved",
	} {
		if hasASCIIPhraseWordBounded(low, phrase) {
			return true
		}
	}
	return false
}

func hasExplicitSignoffCue(text string) bool {
	if isPastTenseCompletedSignoff(text) {
		return false
	}
	for _, cjk := range []string{"拍板", "签字", "无异议", "建议采用", "默认采用", "确认是否"} {
		if strings.Contains(text, cjk) {
			return true
		}
	}
	low := asciiLower(text)
	for _, phrase := range []string{"sign off", "sign-off", "is recommended", "are recommended"} {
		if hasASCIIPhraseWordBounded(low, phrase) {
			return true
		}
	}
	if strings.Contains(low, "recommended:") {
		return true
	}
	for _, word := range []string{"recommend", "approve", "approval"} {
		if hasASCIIWord(low, word) {
			return true
		}
	}
	return false
}

func hasRationaleCue(text string) bool {
	for _, cjk := range []string{
		"理由", "依据", "原因", "因为", "由于", "权衡", "取舍",
		"风险", "代价", "对比", "相比", "优势", "劣势", "否则", "如果选",
	} {
		if strings.Contains(text, cjk) {
			return true
		}
	}
	low := asciiLower(text)
	for _, phrase := range []string{"trade-off", "trade off", "compared to", "instead of"} {
		if hasASCIIPhraseWordBounded(low, phrase) {
			return true
		}
	}
	for _, word := range []string{"rationale", "because", "reason", "reasons", "tradeoff", "tradeoffs", "why", "risk", "risks", "cost", "costs", "otherwise"} {
		if hasASCIIWord(low, word) {
			return true
		}
	}
	return false
}

func leadingIndentWidth(line string) int {
	w := 0
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case ' ':
			w++
		case '\t':
			w += 4
		default:
			return w
		}
	}
	return w
}

func parseListItem(line string) (indent int, body string, ok bool) {
	indent = leadingIndentWidth(line)
	trimmed := strings.TrimLeft(line, " \t")
	if len(trimmed) < 2 {
		return 0, "", false
	}
	if (trimmed[0] == '-' || trimmed[0] == '*' || trimmed[0] == '+') && (trimmed[1] == ' ' || trimmed[1] == '\t') {
		return indent, strings.TrimSpace(trimmed[2:]), true
	}
	// Numbered list item: `1. `, `1) `, `1、`
	d := 0
	for d < len(trimmed) && trimmed[d] >= '0' && trimmed[d] <= '9' {
		d++
	}
	if d > 0 && d <= 3 && d < len(trimmed) {
		rest := trimmed[d:]
		if strings.HasPrefix(rest, ". ") || strings.HasPrefix(rest, ") ") {
			return indent, strings.TrimSpace(rest[2:]), true
		}
		if strings.HasPrefix(rest, "、") {
			return indent, strings.TrimSpace(rest[len("、"):]), true
		}
	}
	return 0, "", false
}

func splitTableRow(trimmed string) []string {
	inner := strings.Trim(trimmed, "|")
	parts := strings.Split(inner, "|")
	out := make([]string, len(parts))
	for i, p := range parts {
		out[i] = strings.TrimSpace(p)
	}
	return out
}

func isMarkdownTableSeparator(cells []string) bool {
	if len(cells) == 0 {
		return false
	}
	for _, c := range cells {
		stripped := strings.Trim(c, "-: ")
		if stripped != "" || !strings.Contains(c, "-") {
			return false
		}
	}
	return true
}
