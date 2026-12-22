package voicelint

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Supported remote read-back content formats and anonymous warning codes for VerifyReadback.
const (
	ReadbackFormatMarkdown = "markdown"
	ReadbackFormatXML      = "xml"

	WarningCodeUnexpectedStrikethrough = "UNEXPECTED_STRIKETHROUGH"
	WarningCodeMissingURL              = "MISSING_URL"
	WarningCodeMissingHeading          = "MISSING_HEADING"
	WarningCodeMissingCodeBlock        = "MISSING_CODE_BLOCK"
	WarningCodeListItemDrop            = "LIST_ITEM_DROP"
	WarningCodeMissingNegationAnchor   = "MISSING_NEGATION_ANCHOR"
)

// ReadbackOption configures VerifyReadback without exposing an exported option record.
type ReadbackOption func(*readbackOptions)

type readbackOptions struct {
	title string
}

// WithReadbackTitle sets the external document title so a matching leading H1 heading
// in localMD is ignored during MISSING_HEADING verification.
func WithReadbackTitle(title string) ReadbackOption {
	return func(o *readbackOptions) { o.title = title }
}

// ReadbackWarning describes a single anonymous, non-blocking integrity diff emitted by VerifyReadback.
type ReadbackWarning struct {
	code        string
	localCount  int
	remoteCount int
	missing     int
}

// Code returns the anonymous warning code string.
func (w ReadbackWarning) Code() string { return w.code }

// LocalCount returns the item count extracted from the local Markdown input.
func (w ReadbackWarning) LocalCount() int { return w.localCount }

// RemoteCount returns the matching or extracted item count from the remote read-back content.
func (w ReadbackWarning) RemoteCount() int { return w.remoteCount }

// Missing returns the number of missing items (zero for UNEXPECTED_STRIKETHROUGH).
func (w ReadbackWarning) Missing() int { return w.missing }

// ReadbackResult holds anonymous structured read-back integrity diff results.
type ReadbackResult struct {
	warnings []ReadbackWarning
}

// OK reports whether all six read-back integrity invariants passed with zero warnings.
func (r ReadbackResult) OK() bool { return len(r.warnings) == 0 }

// WarningCount returns the number of triggered read-back warnings.
func (r ReadbackResult) WarningCount() int { return len(r.warnings) }

// Warnings returns a copy of the read-back warnings in deterministic invariant order.
func (r ReadbackResult) Warnings() []ReadbackWarning {
	return slices.Clone(r.warnings)
}

// WarningCodes returns the triggered warning codes in deterministic invariant order.
func (r ReadbackResult) WarningCodes() []string {
	if len(r.warnings) == 0 {
		return nil
	}
	out := make([]string, len(r.warnings))
	for i, w := range r.warnings {
		out[i] = w.code
	}
	return out
}

// VerifyReadback runs a pure, zero-IO structured read-back integrity diff comparing localMD
// against remoteContent (format: ReadbackFormatMarkdown or ReadbackFormatXML). It returns an
// error for any unsupported format. All emitted warnings are strictly non-blocking and anonymous
// (no document prose or URLs are retained).
func VerifyReadback(localMD, remoteContent, format string, opts ...ReadbackOption) (ReadbackResult, error) {
	var isXML bool
	switch strings.ToLower(strings.TrimSpace(format)) {
	case ReadbackFormatMarkdown:
		isXML = false
	case ReadbackFormatXML:
		isXML = true
	default:
		return ReadbackResult{}, fmt.Errorf("unsupported readback format %q (want %q or %q)", format, ReadbackFormatMarkdown, ReadbackFormatXML)
	}
	var cfg readbackOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	localScan := scanProtected(localMD)

	var warnings []ReadbackWarning

	// 1. UNEXPECTED_STRIKETHROUGH
	localStruck := len(localScan.doubleTilde)
	var remoteStruck int
	if isXML {
		remoteStruck = countXMLStrikethrough(remoteContent)
	} else {
		remoteStruck = countDoubleTildeSpans(remoteContent)
	}
	if remoteStruck > localStruck {
		warnings = append(warnings, ReadbackWarning{
			code:        WarningCodeUnexpectedStrikethrough,
			localCount:  localStruck,
			remoteCount: remoteStruck,
		})
	}

	// 2. MISSING_URL
	localURLs := uniqueNormalizedURLs(localMD)
	if len(localURLs) > 0 {
		remoteURLs := uniqueNormalizedURLs(remoteContent)
		remoteSet := make(map[string]bool, len(remoteURLs))
		for _, u := range remoteURLs {
			remoteSet[u] = true
		}
		missingURLs := 0
		for _, u := range localURLs {
			if !remoteSet[u] {
				missingURLs++
			}
		}
		if missingURLs > 0 {
			warnings = append(warnings, ReadbackWarning{
				code:        WarningCodeMissingURL,
				localCount:  len(localURLs),
				remoteCount: len(localURLs) - missingURLs,
				missing:     missingURLs,
			})
		}
	}

	// 3. MISSING_HEADING (H1-H3 outside code blocks)
	localHeadings := extractLocalHeadingsH1ToH3(localMD, localScan.blockMasked, cfg.title)
	if len(localHeadings) > 0 {
		remoteLines := extractNormalizedRemoteLines(remoteContent, isXML)
		missingHeadings := 0
		for _, h := range localHeadings {
			if !remoteLines[h] {
				missingHeadings++
			}
		}
		if missingHeadings > 0 {
			warnings = append(warnings, ReadbackWarning{
				code:        WarningCodeMissingHeading,
				localCount:  len(localHeadings),
				remoteCount: len(localHeadings) - missingHeadings,
				missing:     missingHeadings,
			})
		}
	}

	// 4. MISSING_CODE_BLOCK
	localBlocks := len(localScan.fenced)
	if localBlocks > 0 {
		var remoteBlocks int
		if isXML {
			remoteBlocks = countXMLCodeBlocks(remoteContent)
		} else {
			remoteBlocks = len(findFencedCodeBlocks(remoteContent))
		}
		if remoteBlocks < localBlocks {
			warnings = append(warnings, ReadbackWarning{
				code:        WarningCodeMissingCodeBlock,
				localCount:  localBlocks,
				remoteCount: remoteBlocks,
				missing:     localBlocks - remoteBlocks,
			})
		}
	}

	// 5. LIST_ITEM_DROP (local >= 5 and remote < 70% via exact integer arithmetic)
	localListItems := countMarkdownListItemsWithMask(localMD, localScan.blockMasked)
	if localListItems >= 5 {
		var remoteListItems int
		if isXML {
			remoteListItems = max(countXMLListItems(remoteContent), countMarkdownListItemsOutsideXMLCode(remoteContent))
		} else {
			remoteListItems = countMarkdownListItems(remoteContent)
		}
		if remoteListItems*10 < localListItems*7 {
			warnings = append(warnings, ReadbackWarning{
				code:        WarningCodeListItemDrop,
				localCount:  localListItems,
				remoteCount: remoteListItems,
				missing:     localListItems - remoteListItems,
			})
		}
	}

	// 6. MISSING_NEGATION_ANCHOR
	localProse := stripFencedAndInlineFormatting(localMD, localScan.blockMasked)
	var remoteProse string
	if isXML {
		remoteProse = xmlToPlainText(remoteContent, true)
	} else {
		remoteProse = stripFencedAndInlineFormatting(remoteContent, scanProtected(remoteContent).blockMasked)
	}
	localAnchors, missingAnchors := countMissingNegationAnchors(localProse, remoteProse)
	if missingAnchors > 0 {
		warnings = append(warnings, ReadbackWarning{
			code:        WarningCodeMissingNegationAnchor,
			localCount:  localAnchors,
			remoteCount: localAnchors - missingAnchors,
			missing:     missingAnchors,
		})
	}

	return ReadbackResult{warnings: warnings}, nil
}

var xmlAmpReplacer = strings.NewReplacer(
	"&amp;", "&",
	"&AMP;", "&",
	"&#38;", "&",
	"&#x26;", "&",
	"&#X26;", "&",
)

var xmlEntityReplacer = strings.NewReplacer(
	"&amp;", "&",
	"&AMP;", "&",
	"&lt;", "<",
	"&LT;", "<",
	"&gt;", ">",
	"&GT;", ">",
	"&quot;", `"`,
	"&QUOT;", `"`,
	"&apos;", "'",
	"&#39;", "'",
	"&#x27;", "'",
	"&#38;", "&",
	"&#x26;", "&",
	"&#X26;", "&",
	"&nbsp;", " ",
)

func normalizeReadbackURL(raw string) string {
	u := xmlAmpReplacer.Replace(strings.TrimSpace(raw))
	u = strings.TrimRight(u, urlTrailChars+"<>\"'")
	u = strings.TrimRight(u, "/")
	return u
}

func uniqueNormalizedURLs(s string) []string {
	raw := extractURLs(s)
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, u := range raw {
		norm := normalizeReadbackURL(u)
		if norm == "" || seen[norm] {
			continue
		}
		seen[norm] = true
		out = append(out, norm)
	}
	return out
}

func countXMLStrikethrough(s string) int {
	n := len(s)
	count := 0
	var noClose [3]bool
	for i := 0; i < n; {
		if s[i] != '<' {
			i++
			continue
		}
		if strings.HasPrefix(s[i:], "<!--") {
			if rel := strings.Index(s[i+4:], "-->"); rel >= 0 {
				i = i + 4 + rel + 3
				continue
			}
			break
		}
		name, tagEnd, isClose, selfClose, ok := parseXMLTagAt(s, i)
		if !ok {
			i++
			continue
		}
		if !isClose && !selfClose && (isXMLCodeBlockTag(name) || name == "script" || name == "style") {
			if closeEnd := findClosingHTMLTag(s, tagEnd, name); closeEnd >= 0 {
				i = closeEnd
				continue
			}
			break
		}
		if !isClose && !selfClose && (name == "del" || name == "s" || name == "strike") {
			slot := 0
			if name == "s" {
				slot = 1
			} else if name == "strike" {
				slot = 2
			}
			if !noClose[slot] {
				closeIdx := findClosingHTMLTagStart(s, tagEnd, name)
				if closeIdx < 0 {
					noClose[slot] = true
				} else {
					inner := xmlToPlainText(s[tagEnd:closeIdx], false)
					if strings.TrimSpace(inner) != "" {
						count++
					}
					closeEnd := findClosingHTMLTag(s, closeIdx, name)
					if closeEnd > closeIdx {
						i = closeEnd
						continue
					}
				}
			}
		}
		i = tagEnd
	}
	return count
}

func countXMLCodeBlocks(s string) int {
	n := len(s)
	count := 0
	inlineDepth := 0
	var outside strings.Builder
	outside.Grow(n)
	for i := 0; i < n; {
		if s[i] != '<' {
			outside.WriteByte(s[i])
			i++
			continue
		}
		if strings.HasPrefix(s[i:], "<!--") {
			if rel := strings.Index(s[i+4:], "-->"); rel >= 0 {
				i = i + 4 + rel + 3
				continue
			}
			break
		}
		name, tagEnd, isClose, selfClose, ok := parseXMLTagAt(s, i)
		if !ok {
			outside.WriteByte(s[i])
			i++
			continue
		}
		if !isClose && isXMLAlwaysCodeBlockTag(name) {
			count++
			outside.WriteByte('\n')
			if selfClose {
				i = tagEnd
				continue
			}
			if closeEnd := findClosingHTMLTag(s, tagEnd, name); closeEnd >= 0 {
				i = closeEnd
				continue
			}
			break
		}
		if !isClose && name == "code" {
			if inlineDepth == 0 || xmlTagHasLangAttr(s[i:tagEnd]) {
				count++
				outside.WriteByte('\n')
			} else {
				outside.WriteByte(' ')
			}
			if selfClose {
				i = tagEnd
				continue
			}
			if closeEnd := findClosingHTMLTag(s, tagEnd, name); closeEnd >= 0 {
				i = closeEnd
				continue
			}
			break
		}
		if isXMLInlineTextContainer(name) {
			if !isClose && !selfClose {
				inlineDepth++
			} else if isClose && inlineDepth > 0 {
				inlineDepth--
			}
		}
		outside.WriteByte('\n')
		i = tagEnd
	}
	count += len(findFencedCodeBlocks(outside.String()))
	return count
}

func isXMLAlwaysCodeBlockTag(lowerName string) bool {
	return lowerName == "pre" || lowerName == "codeblock" || lowerName == "code_block" || lowerName == "code-block"
}

func isXMLInlineTextContainer(lowerName string) bool {
	switch lowerName {
	case "p", "li", "list-item", "list_item", "bullet", "ordered", "todo",
		"h1", "h2", "h3", "h4", "h5", "h6", "td", "th":
		return true
	}
	return false
}

func xmlTagHasLangAttr(rawTag string) bool {
	n := len(rawTag)
	j := 1
	for j < n && isHTMLTagNameByte(rawTag[j]) {
		j++
	}
	for j < n {
		wsStart := j
		for j < n && isASCIISpace(rawTag[j]) {
			j++
		}
		if j >= n || rawTag[j] == '>' || rawTag[j] == '/' || j == wsStart {
			return false
		}
		nameStart := j
		for j < n && isHTMLAttrNameByte(rawTag[j]) {
			j++
		}
		if j == nameStart {
			return false
		}
		attrName := rawTag[nameStart:j]
		afterName := j
		for j < n && isASCIISpace(rawTag[j]) {
			j++
		}
		if j >= n || rawTag[j] != '=' {
			j = afterName
			continue
		}
		if strings.EqualFold(attrName, "lang") || strings.EqualFold(attrName, "language") {
			return true
		}
		j++
		for j < n && isASCIISpace(rawTag[j]) {
			j++
		}
		if j < n && (rawTag[j] == '"' || rawTag[j] == '\'') {
			q := rawTag[j]
			j++
			for j < n && rawTag[j] != q {
				j++
			}
			if j < n {
				j++
			}
		} else {
			for j < n && !isASCIISpace(rawTag[j]) && rawTag[j] != '>' && rawTag[j] != '/' {
				j++
			}
		}
	}
	return false
}

func isXMLCodeBlockTag(lowerName string) bool {
	return isXMLAlwaysCodeBlockTag(lowerName) || lowerName == "code"
}

func isXMLListItemTag(lowerName string) bool {
	switch lowerName {
	case "li", "list-item", "list_item", "bullet", "ordered", "todo":
		return true
	}
	return false
}

func countXMLListItems(s string) int {
	n := len(s)
	count := 0
	for i := 0; i < n; {
		if s[i] != '<' {
			i++
			continue
		}
		if strings.HasPrefix(s[i:], "<!--") {
			if rel := strings.Index(s[i+4:], "-->"); rel >= 0 {
				i = i + 4 + rel + 3
				continue
			}
			break
		}
		name, tagEnd, isClose, selfClose, ok := parseXMLTagAt(s, i)
		if !ok {
			i++
			continue
		}
		if !isClose && !selfClose && (isXMLCodeBlockTag(name) || name == "script" || name == "style") {
			if closeEnd := findClosingHTMLTag(s, tagEnd, name); closeEnd >= 0 {
				i = closeEnd
				continue
			}
			break
		}
		if !isClose && isXMLListItemTag(name) {
			count++
		}
		i = tagEnd
	}
	return count
}

func countMarkdownListItemsOutsideXMLCode(s string) int {
	return countMarkdownListItems(xmlToPlainText(s, true))
}

func parseXMLTagAt(s string, start int) (lowerName string, tagEnd int, isClose, selfClose, ok bool) {
	n := len(s)
	if start+2 >= n || s[start] != '<' {
		return "", 0, false, false, false
	}
	j := start + 1
	if s[j] == '/' {
		isClose = true
		j++
	}
	if j >= n || !isASCIILetter(s[j]) {
		return "", 0, false, false, false
	}
	nameStart := j
	for j < n && isHTMLTagNameByte(s[j]) {
		j++
	}
	if j >= n || (s[j] != '>' && s[j] != '/' && !isASCIISpace(s[j])) {
		return "", 0, false, false, false
	}
	lowerName = strings.ToLower(s[nameStart:j])
	var quote byte
	for k := j; k < n; k++ {
		ch := s[k]
		if quote != 0 {
			if ch == quote {
				quote = 0
			}
			continue
		}
		switch ch {
		case '"', '\'':
			quote = ch
		case '<':
			return "", 0, false, false, false
		case '>':
			return lowerName, k + 1, isClose, !isClose && k > j && s[k-1] == '/', true
		}
	}
	return "", 0, false, false, false
}

func findClosingHTMLTagStart(s string, from int, lowerName string) int {
	n := len(s)
	tLen := len(lowerName)
	for i := from; i+tLen+2 < n; i++ {
		if s[i] != '<' || s[i+1] != '/' {
			continue
		}
		if !hasFoldPrefix(s[i+2:], lowerName) {
			continue
		}
		j := skipHorizontalSpaces(s, i+2+tLen)
		if j < n && s[j] == '>' {
			return i
		}
	}
	return -1
}

var xmlInlineTags = map[string]bool{
	"a": true, "b": true, "strong": true, "i": true, "em": true,
	"u": true, "s": true, "del": true, "strike": true, "code": true,
	"span": true, "mark": true, "sub": true, "sup": true, "font": true,
	"small": true, "abbr": true, "ins": true, "kbd": true, "var": true,
}

func xmlToPlainText(s string, skipCodeBlocks bool) string {
	n := len(s)
	var b strings.Builder
	b.Grow(n)
	inlineDepth := 0
	for i := 0; i < n; {
		if s[i] != '<' {
			b.WriteByte(s[i])
			i++
			continue
		}
		if strings.HasPrefix(s[i:], "<!--") {
			if rel := strings.Index(s[i+4:], "-->"); rel >= 0 {
				i = i + 4 + rel + 3
				continue
			}
			break
		}
		name, tagEnd, isClose, selfClose, ok := parseXMLTagAt(s, i)
		if !ok {
			b.WriteByte(s[i])
			i++
			continue
		}
		if skipCodeBlocks && !isClose && (isXMLAlwaysCodeBlockTag(name) || name == "script" || name == "style" ||
			(name == "code" && (inlineDepth == 0 || xmlTagHasLangAttr(s[i:tagEnd])))) {
			b.WriteByte('\n')
			if selfClose {
				i = tagEnd
				continue
			}
			if closeEnd := findClosingHTMLTag(s, tagEnd, name); closeEnd >= 0 {
				i = closeEnd
				continue
			}
			break
		}
		if isXMLInlineTextContainer(name) {
			if !isClose && !selfClose {
				inlineDepth++
			} else if isClose && inlineDepth > 0 {
				inlineDepth--
			}
		}
		if !xmlInlineTags[name] {
			b.WriteByte('\n')
		}
		i = tagEnd
	}
	return xmlEntityReplacer.Replace(b.String())
}

func extractLocalHeadingsH1ToH3(localMD string, blockMasked []bool, title string) []string {
	normTitle := ""
	if strings.TrimSpace(title) != "" {
		normTitle = normalizeHeadingText(title)
	}
	n := len(localMD)
	seen := map[string]bool{}
	var out []string
	sawNonBlank := false
	skippedTitle := false

	for pos := 0; pos < n; {
		lineStart, lineEnd, nextPos := nextLineBounds(localMD, pos)
		pos = nextPos
		if lineStart < len(blockMasked) && blockMasked[lineStart] {
			sawNonBlank = true
			continue
		}
		line := localMD[lineStart:lineEnd]
		_, off := stripBlockquotePrefix(line, -1)
		inner := line[off:]
		cols, contentOff := measureLeadingIndent(inner)
		if contentOff == len(inner) {
			continue
		}
		isLeading := !sawNonBlank
		sawNonBlank = true
		rest := inner[contentOff:]
		if cols > 3 || rest[0] != '#' {
			continue
		}
		level := 0
		for level < len(rest) && rest[level] == '#' {
			level++
		}
		if level < 1 || level > 3 {
			continue
		}
		if level < len(rest) && rest[level] != ' ' && rest[level] != '\t' {
			continue
		}
		body := strings.Trim(rest[level:], " \t")
		// Strip optional CommonMark closing '#' sequence preceded by whitespace.
		trimmedHash := strings.TrimRight(body, "#")
		if len(trimmedHash) < len(body) && (trimmedHash == "" || trimmedHash[len(trimmedHash)-1] == ' ' || trimmedHash[len(trimmedHash)-1] == '\t') {
			body = strings.TrimRight(trimmedHash, " \t")
		}
		norm := normalizeHeadingText(body)
		if norm == "" {
			continue
		}
		if !skippedTitle && isLeading && level == 1 && normTitle != "" && norm == normTitle {
			skippedTitle = true
			continue
		}
		if !seen[norm] {
			seen[norm] = true
			out = append(out, norm)
		}
	}
	return out
}

func extractNormalizedRemoteLines(remoteContent string, isXML bool) map[string]bool {
	lines := map[string]bool{}
	if isXML {
		plain := xmlToPlainText(remoteContent, true)
		for _, ln := range strings.Split(plain, "\n") {
			if norm := normalizeHeadingText(ln); norm != "" {
				lines[norm] = true
			}
		}
		return lines
	}
	scan := scanProtected(remoteContent)
	n := len(remoteContent)
	for pos := 0; pos < n; {
		lineStart, lineEnd, nextPos := nextLineBounds(remoteContent, pos)
		pos = nextPos
		if lineStart < len(scan.blockMasked) && scan.blockMasked[lineStart] {
			continue
		}
		rawLine := remoteContent[lineStart:lineEnd]
		_, bqOff := stripBlockquotePrefix(rawLine, -1)
		ln := strings.TrimSpace(rawLine[bqOff:])
		if ln == "" {
			continue
		}
		// Strip optional ATX heading prefix and optional closing '#'.
		if ln[0] == '#' {
			k := 0
			for k < len(ln) && ln[k] == '#' {
				k++
			}
			if k <= 6 && (k == len(ln) || ln[k] == ' ' || ln[k] == '\t') {
				body := strings.TrimSpace(ln[k:])
				trimmedHash := strings.TrimRight(body, "#")
				if len(trimmedHash) < len(body) && (trimmedHash == "" || trimmedHash[len(trimmedHash)-1] == ' ' || trimmedHash[len(trimmedHash)-1] == '\t') {
					body = strings.TrimRight(trimmedHash, " \t")
				}
				ln = body
			}
		}
		if norm := normalizeHeadingText(ln); norm != "" {
			lines[norm] = true
		}
	}
	return lines
}

func normalizeHeadingText(s string) string {
	// Strip inline XML/HTML tags, decode entities, strip Markdown inline wrappers, collapse whitespace.
	if strings.ContainsRune(s, '<') {
		s = xmlToPlainText(s, false)
	} else {
		s = xmlEntityReplacer.Replace(s)
	}
	s = stripInlineMarkdownSyntax(s)
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return ""
	}
	return strings.ToLower(strings.Join(fields, " "))
}

func stripInlineMarkdownSyntax(s string) string {
	n := len(s)
	var b strings.Builder
	b.Grow(n)
	var noMask []bool
	noCloseBracket := false
	for i := 0; i < n; {
		ch := s[i]
		if ch == '\\' && i+1 < n && isASCIIPunct(s[i+1]) {
			b.WriteByte(s[i+1])
			i += 2
			continue
		}
		// Markdown link [label](dest) or image ![alt](dest) -> label/alt.
		if ch == '!' && i+1 < n && s[i+1] == '[' {
			i++
			continue
		}
		if ch == '[' && !noCloseBracket {
			closeBracket := strings.IndexByte(s[i+1:], ']')
			if closeBracket < 0 {
				noCloseBracket = true
			} else {
				rb := i + 1 + closeBracket
				if rb+1 < n && s[rb+1] == '(' {
					if noMask == nil {
						noMask = make([]bool, n)
					}
					if endParen, ok := scanInlineLinkParens(s, rb+1, noMask); ok {
						b.WriteString(stripInlineMarkdownSyntax(s[i+1 : rb]))
						i = endParen
						continue
					}
				}
			}
		}
		if ch == '`' {
			i++
			continue
		}
		if (ch == '*' || ch == '_' || ch == '~') && i+1 < n && s[i+1] == ch {
			i += 2
			continue
		}
		if ch == '*' || (ch == '_' && (i == 0 || i+1 == n || !isASCIIWordByte(s[i-1]) || !isASCIIWordByte(s[i+1]))) {
			i++
			continue
		}
		r, sz := utf8.DecodeRuneInString(s[i:])
		if sz <= 0 {
			i++
			continue
		}
		b.WriteRune(r)
		i += sz
	}
	return b.String()
}

func countMarkdownListItems(s string) int {
	if s == "" {
		return 0
	}
	return countMarkdownListItemsWithMask(s, scanProtected(s).blockMasked)
}

func countMarkdownListItemsWithMask(s string, blockMasked []bool) int {
	n := len(s)
	count := 0
	for pos := 0; pos < n; {
		lineStart, lineEnd, nextPos := nextLineBounds(s, pos)
		pos = nextPos
		if lineStart < len(blockMasked) && blockMasked[lineStart] {
			continue
		}
		line := s[lineStart:lineEnd]
		_, off := stripBlockquotePrefix(line, -1)
		inner := line[off:]
		cols, contentOff := measureLeadingIndent(inner)
		if contentOff >= len(inner) {
			continue
		}
		rest := inner[contentOff:]
		if isThematicBreak(rest) {
			continue
		}
		if _, ok := matchListMarkerAt(inner, cols, contentOff); ok {
			// Require actual content after marker (or a trailing space/tab) so stray "-" isn't miscounted.
			if hasListItemContent(rest) {
				count++
			}
		}
	}
	return count
}

func hasListItemContent(rest string) bool {
	if len(rest) < 2 {
		return false
	}
	if rest[0] == '-' || rest[0] == '*' || rest[0] == '+' {
		return (rest[1] == ' ' || rest[1] == '\t') && strings.TrimFunc(rest[1:], unicode.IsSpace) != ""
	}
	j := scanDigitsFwd(rest, 0)
	if j > 0 && j+1 < len(rest) && (rest[j] == '.' || rest[j] == ')') && (rest[j+1] == ' ' || rest[j+1] == '\t') {
		return strings.TrimFunc(rest[j+1:], unicode.IsSpace) != ""
	}
	return false
}

func stripFencedAndInlineFormatting(s string, blockMasked []bool) string {
	if s == "" {
		return ""
	}
	n := len(s)
	var b strings.Builder
	b.Grow(n)
	for i := 0; i < n; {
		if i < len(blockMasked) && blockMasked[i] {
			for i < n && i < len(blockMasked) && blockMasked[i] {
				i++
			}
			b.WriteByte('\n')
			continue
		}
		start := i
		for i < n && !(i < len(blockMasked) && blockMasked[i]) {
			i++
		}
		b.WriteString(s[start:i])
	}
	// Strip Markdown bold/italic wrappers while keeping URLs and inline code stripped by splitClauses.
	cleaned := stripProtected(b.String())
	return stripInlineMarkdownSyntax(cleaned)
}

func countMissingNegationAnchors(localProse, remoteProse string) (total, missing int) {
	anchors := extractNegationAnchors(localProse)
	if len(anchors) == 0 {
		return 0, 0
	}
	remoteClauses := splitClauses(remoteProse)
	remoteLower := make([]string, len(remoteClauses))
	remoteHasNeg := make([]bool, len(remoteClauses))
	for i, rc := range remoteClauses {
		remoteLower[i] = strings.ToLower(rc)
		remoteHasNeg[i] = clauseHasNeg(rc)
	}
	seenAnchor := map[string]bool{}
	for _, anc := range anchors {
		var validTerms []string
		for _, term := range anc.terms {
			if utf8.RuneCountInString(term) >= 2 {
				validTerms = append(validTerms, term)
			}
		}
		if len(validTerms) == 0 {
			continue
		}
		key := anc.neg + "\x00" + validTerms[0]
		if seenAnchor[key] {
			continue
		}
		seenAnchor[key] = true
		total++
		preserved := false
		for _, term := range validTerms {
			for i := range remoteClauses {
				if !remoteHasNeg[i] {
					continue
				}
				if strings.Contains(remoteLower[i], term) {
					preserved = true
					break
				}
			}
			if preserved {
				break
			}
		}
		if !preserved {
			missing++
		}
	}
	return total, missing
}
