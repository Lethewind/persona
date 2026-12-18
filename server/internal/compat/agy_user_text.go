package compat

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Match the exact whitespace used by JavaScript's \s and String.prototype.trim in cleanUserText.
const agyJSWhitespace = `\x09-\x0D\x20\x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}`
const agySpace = `[` + agyJSWhitespace + `]`

const (
	agyContextLabelPrefix  = "Content of persona-context://"
	agyTypedLabelLF        = "Content of persona-context:///typed.txt:\n"
	agyTypedLabelCRLF      = "Content of persona-context:///typed.txt:\r\n"
	agyVirtualSnapshotRefs = "@[/.persona-snapshot]@[/.persona-snapshot (editor contents)]"
	agyViewErrorsOpen      = "<persona-view-errors"
	agyViewErrorsClose     = "</persona-view-errors"
	agyAttachedOpen        = "<attached_images>"
	agyAttachedClose       = "</attached_images>"
)

var (
	agyQuoteKinds = []string{"quote", "quoted-message", "forward"}
	// The only attributed <persona-context> kinds injected into Antigravity params.context by
	// server/internal/node/assistant_runtime.go (emitted as persona-context:///typed.txt).
	agyTypedContextKinds = []string{"compaction-recovery", "skill-instructions"}
)

var (
	agyContextLabelRe      = lazy(`Content of persona-context://[^` + agyJSWhitespace + `<>]+:\r?\n`)
	agyContextLabelStartRe = lazy(`^Content of persona-context://[^` + agyJSWhitespace + `<>]+:\r?\n`)
	agyTruncatedRe         = lazy(`<truncated \d+ bytes>`)
	agyTruncatedStartRe    = lazy(`^<` + agyASCIIFoldPattern("truncated") + ` \d+ ` + agyASCIIFoldPattern("bytes") + `>`)
	agyRefusedImgStartRe   = lazy(`^\[\d+ ` + agyASCIIFoldPattern("attached picture") + `[sS]? (?:` + agyASCIIFoldPattern("was") + `|` + agyASCIIFoldPattern("were") + `) ` + agyASCIIFoldPattern("incomplete or damaged") + `[^\r\n\]]*\]`)
)

// agyASCIIFoldPattern turns ASCII letters into explicit [aA] character classes so Go RE2 never folds
// non-ASCII Unicode characters like Kelvin (U+212A) or long-s (U+017F), matching JS non-/u RegExp.
func agyASCIIFoldPattern(lit string) string {
	var b strings.Builder
	for i := range len(lit) {
		c := lit[i]
		switch {
		case c >= 'a' && c <= 'z':
			b.WriteByte('[')
			b.WriteByte(c)
			b.WriteByte(c - 'a' + 'A')
			b.WriteByte(']')
		case c >= 'A' && c <= 'Z':
			b.WriteByte('[')
			b.WriteByte(c + 'a' - 'A')
			b.WriteByte(c)
			b.WriteByte(']')
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	return b.String()
}

func agyStripLeadingSnapshotEnds(s string) string {
	pos := 0
	lastMatchedEnd := 0
	n := len(s)
	names := ContextNames()
	for {
		for pos < n {
			r, size := utf8.DecodeRuneInString(s[pos:])
			if !isJSSpace(r) {
				break
			}
			pos += size
		}
		if pos+2 >= n || s[pos] != '<' || s[pos+1] != '/' {
			break
		}
		matched := 0
		for _, name := range names {
			end := pos + 2 + len(name)
			if end < n && s[end] == '>' && agyASCIIEqualFold(s[pos+2:end], name) {
				matched = end + 1
				break
			}
		}
		if matched == 0 {
			break
		}
		pos = matched
		for pos < n {
			r, size := utf8.DecodeRuneInString(s[pos:])
			if !isJSSpace(r) {
				break
			}
			pos += size
		}
		lastMatchedEnd = pos
	}
	if lastMatchedEnd > 0 {
		return s[lastMatchedEnd:]
	}
	return s
}

func agyTrimJSSpace(s string) string {
	return strings.TrimFunc(s, isJSSpace)
}

func agyIsBareContextName(name string) bool {
	return slices.Contains(ContextNames(), name)
}

func agyIsTypedContextResource(labelText string, openTag agyContextTag) bool {
	return (labelText == agyTypedLabelLF || labelText == agyTypedLabelCRLF) &&
		agyIsBareContextName(openTag.rawName) &&
		agyHasContextKind(openTag.attrs, agyTypedContextKinds, true)
}

func agyExtractUserRequest(raw string) (string, bool) {
	const openTag = "<USER_REQUEST>"
	const closeTag = "</USER_REQUEST>"
	open := strings.Index(raw, openTag)
	if open < 0 {
		return "", false
	}
	start := open + len(openTag)
	rel := strings.Index(raw[start:], closeTag)
	if rel < 0 {
		return "", false
	}
	return agyTrimJSSpace(raw[start : start+rel]), true
}

func agyStripPhantomCompactTail(body string) string {
	if !strings.HasSuffix(body, "/compact") {
		return body
	}
	end := len(body) - len("/compact")
	if end >= 1 && body[end-1] == '\n' {
		cut := end - 1
		if cut >= 1 && body[cut-1] == '\r' {
			cut--
		}
		return agyTrimJSSpace(body[:cut])
	}
	if end >= len(agyAttachedClose) && strings.HasSuffix(body[:end], agyAttachedClose) {
		return agyTrimJSSpace(body[:end])
	}
	const bytesSuffix = " bytes>"
	const truncPrefix = "<truncated "
	if end >= len(truncPrefix)+1+len(bytesSuffix) && strings.HasSuffix(body[:end], bytesSuffix) {
		d := end - len(bytesSuffix)
		digits := 0
		for d > 0 && body[d-1] >= '0' && body[d-1] <= '9' {
			d--
			digits++
		}
		if digits > 0 && d >= len(truncPrefix) && body[d-len(truncPrefix):d] == truncPrefix {
			return agyTrimJSSpace(body[:end])
		}
	}
	return body
}

// CleanAgyUserText extracts visible user text from an Antigravity USER_INPUT step, matching the
// Antigravity companion's cleanUserText projection: it unwraps <USER_REQUEST>, strips complete
// leading/trailing persona-context resource envelopes (including zero-separator fused trailing
// snapshots inside <USER_REQUEST>), trailing and well-formed <persona-view-errors>, bare snapshot
// blocks, and agy's phantom trailing /compact.
func CleanAgyUserText(raw string) string {
	if strings.IndexByte(raw, '<') < 0 {
		return agyTrimJSSpace(raw)
	}
	body := raw
	wrapped := false
	phantomCompact := false
	if inner, ok := agyExtractUserRequest(raw); ok {
		wrapped = true
		phantomCompact = strings.HasSuffix(inner, "/compact") &&
			(strings.Contains(inner[:len(inner)-len("/compact")], "/compact") || agyTruncatedRe().MatchString(inner))
		body = inner
	}
	for {
		clean := agyStripContextResources(body, wrapped, phantomCompact)
		clean = agyStripLeadingSnapshotEnds(clean)
		clean = agyStripViewErrors(clean)
		clean = StripSnapshotBlocksUnicode(clean)
		clean = agyStripLeadingSnapshotEnds(clean)
		if clean == body {
			break
		}
		body = clean
	}
	if phantomCompact {
		body = agyStripPhantomCompactTail(agyTrimJSSpace(body))
	}
	// Old references in a handoff must not consume the current turn's pair.
	// Older exports put it before the request instead of after it.
	if wrapped {
		if text, ok := strings.CutSuffix(body, agyVirtualSnapshotRefs); ok {
			body = text
		} else {
			body = strings.TrimPrefix(body, agyVirtualSnapshotRefs)
		}
	}
	return agyTrimJSSpace(body)
}

// CleanAgyHandoffUserText also handles history that older companions already
// unwrapped but left with the virtual editor pair at the end of the turn.
func CleanAgyHandoffUserText(raw string) string {
	text := CleanAgyUserText(raw)
	if strings.Contains(raw, "<USER_REQUEST>") {
		return text
	}
	return strings.TrimSuffix(text, agyVirtualSnapshotRefs)
}

type agyContextTag struct {
	start   int
	end     int
	isClose bool
	bare    bool
	rawName string
	attrs   string
}

type agyContextTagIndex struct {
	tags             []agyContextTag
	tagAt            map[int]int
	closeMatch       []int
	firstNestedClose []int
}

func agyIndexContextTags(text string) agyContextTagIndex {
	rawTags := scanContextTags(text, true, true)
	n := len(rawTags)
	tags := make([]agyContextTag, n)
	tagAt := make(map[int]int, n/2)
	for i, t := range rawTags {
		if t.isClose {
			tags[i] = agyContextTag{
				start:   t.start,
				end:     t.end,
				isClose: true,
				rawName: t.rawName,
			}
			continue
		}
		bare := agyIsBareContextName(t.rawName) && agyTrimJSSpace(t.attrs) == ""
		tagAt[t.start] = i
		tags[i] = agyContextTag{
			start:   t.start,
			end:     t.end,
			bare:    bare,
			rawName: t.rawName,
			attrs:   t.attrs,
		}
	}
	closeMatch := make([]int, n)
	firstNestedClose := make([]int, n)
	for i := range n {
		closeMatch[i] = -1
		firstNestedClose[i] = -1
	}
	stack := make([]int, 0, 8)
	for i, tag := range tags {
		if !tag.isClose {
			stack = append(stack, i)
			continue
		}
		if len(stack) == 0 {
			continue
		}
		openIdx := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		closeMatch[openIdx] = i
		if len(stack) > 0 {
			parent := stack[len(stack)-1]
			if firstNestedClose[parent] < 0 {
				firstNestedClose[parent] = i
			}
		}
	}
	return agyContextTagIndex{
		tags:             tags,
		tagAt:            tagAt,
		closeMatch:       closeMatch,
		firstNestedClose: firstNestedClose,
	}
}

type agyUserParagraphIndex struct {
	prevStarts []int
	currStarts []int
}

// agyBuildUserParagraphIndex precomputes sorted (prevLineStart, currLineStart) pairs where a
// blank line immediately precedes a non-tag line so nested-span paragraph checks stay O(log n).
func agyBuildUserParagraphIndex(text string) agyUserParagraphIndex {
	var prevStarts, currStarts []int
	blank := false
	blankStart := -1
	for pos := 0; pos <= len(text); {
		nl := strings.IndexByte(text[pos:], '\n')
		lineEnd := len(text)
		if nl >= 0 {
			lineEnd = pos + nl
		}
		p := pos
		for p < lineEnd {
			r, size := utf8.DecodeRuneInString(text[p:lineEnd])
			if !isJSSpace(r) {
				break
			}
			p += size
		}
		if p == lineEnd {
			blank = true
			blankStart = pos
		} else {
			if blank && text[p] != '<' {
				prevStarts = append(prevStarts, blankStart)
				currStarts = append(currStarts, pos)
			}
			blank = false
		}
		if nl < 0 {
			break
		}
		pos = lineEnd + 1
	}
	return agyUserParagraphIndex{prevStarts: prevStarts, currStarts: currStarts}
}

func (idx agyUserParagraphIndex) hasInRange(nestedEnd, fullEnd int) bool {
	lo, hi := 0, len(idx.prevStarts)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if idx.prevStarts[mid] <= nestedEnd {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo < len(idx.prevStarts) && idx.currStarts[lo] < fullEnd
}

func agyStripContextResources(text string, allowFusedTrailing, allowTrailingCompact bool) string {
	if !strings.Contains(text, agyContextLabelPrefix) {
		return text
	}
	idx := agyIndexContextTags(text)
	tailMemoStrict := make(map[int]bool)
	tailMemoLoose := make(map[int]bool)
	var paraIndex agyUserParagraphIndex
	hasParaIndex := false
	var viewErrorsEnd map[int]int

	viewErrorsEndAt := func(pos int) (int, bool) {
		if viewErrorsEnd == nil {
			spans := agyFindViewErrorsSpans(text)
			viewErrorsEnd = make(map[int]int, len(spans))
			for _, sp := range spans {
				viewErrorsEnd[sp.start] = sp.end
			}
		}
		end, ok := viewErrorsEnd[pos]
		return end, ok
	}

	isTrailingTail := func(startPos int, allowQuoted bool) bool {
		memo := tailMemoStrict
		if allowQuoted {
			memo = tailMemoLoose
		}
		var visited []int
		p := startPos
		result := false
		for {
			for p < len(text) {
				r, size := utf8.DecodeRuneInString(text[p:])
				if !isJSSpace(r) {
					break
				}
				p += size
			}
			if p >= len(text) || (allowFusedTrailing && text[p:] == agyVirtualSnapshotRefs) {
				result = true
				break
			}
			if cached, ok := memo[p]; ok {
				result = cached
				break
			}
			visited = append(visited, p)
			labelLoc := agyContextLabelStartRe().FindStringIndex(text[p:])
			hasLabel := labelLoc != nil
			o := p
			if hasLabel {
				o = p + labelLoc[1]
			}
			if openIdx, ok := idx.tagAt[o]; ok {
				closeIdx := idx.closeMatch[openIdx]
				if closeIdx < 0 {
					result = false
					break
				}
				openTag := idx.tags[openIdx]
				closeTag := idx.tags[closeIdx]
				sameName := openTag.rawName == closeTag.rawName
				valid := false
				if hasLabel {
					valid = (openTag.bare || agyIsTypedContextResource(text[p:o], openTag)) && sameName
				} else {
					valid = sameName && (allowQuoted || openTag.bare || !agyHasQuoteAttr(openTag.attrs))
				}
				if !valid {
					result = false
					break
				}
				p = closeTag.end
				continue
			}
			if hasLabel {
				result = false
				break
			}
			if p+1 < len(text) && text[p] == '<' && (text[p+1] == 'p' || text[p+1] == 'P') {
				if next, ok := viewErrorsEndAt(p); ok {
					p = next
					continue
				}
			}
			if next, ok := agyMatchTrailingTagAt(text, p); ok {
				p = next
				continue
			}
			result = allowTrailingCompact && text[p:] == "/compact"
			break
		}
		for _, v := range visited {
			memo[v] = result
		}
		return result
	}

	var out []string
	prevCut := 0
	visScan := 0
	chunkVisible := false
	hasVisibleBefore := false
	stripped := false
	for start := 0; start < len(text); {
		label := agyContextLabelRe().FindStringIndex(text[start:])
		if label == nil {
			break
		}
		at := start + label[0]
		openAt := start + label[1]
		fused := at > prevCut && text[at-1] != '\n'
		if fused && !allowFusedTrailing {
			start = openAt
			continue
		}
		openIdx, ok := idx.tagAt[openAt]
		if !ok {
			start = openAt
			continue
		}
		closeIdx := idx.closeMatch[openIdx]
		if closeIdx < 0 {
			start = openAt
			continue
		}
		if !hasVisibleBefore && !chunkVisible {
			for visScan < at {
				r, size := utf8.DecodeRuneInString(text[visScan:at])
				if !isJSSpace(r) {
					chunkVisible = true
					break
				}
				visScan += size
			}
		}
		precededByUserText := hasVisibleBefore || chunkVisible
		openTag := idx.tags[openIdx]
		closeTag := idx.tags[closeIdx]
		if (fused || precededByUserText) && ((!openTag.bare && !agyIsTypedContextResource(text[at:openAt], openTag)) || openTag.rawName != closeTag.rawName) {
			start = openAt
			continue
		}
		fullEnd := closeTag.end
		trailing := isTrailingTail(fullEnd, !fused)
		if fused && !trailing {
			start = openAt
			continue
		}
		end := fullEnd
		if !fused && !trailing && idx.firstNestedClose[openIdx] >= 0 && precededByUserText {
			nestedEnd := idx.tags[idx.firstNestedClose[openIdx]].end
			if !hasParaIndex {
				paraIndex = agyBuildUserParagraphIndex(text)
				hasParaIndex = true
			}
			if paraIndex.hasInRange(nestedEnd, fullEnd) {
				end = nestedEnd
			}
		}
		chunk := strings.TrimRight(text[prevCut:at], "\r\n")
		if chunk != "" {
			out = append(out, chunk)
			if precededByUserText {
				hasVisibleBefore = true
			}
		}
		stripped = true
		prevCut = end
		for prevCut < len(text) && (text[prevCut] == '\r' || text[prevCut] == '\n') {
			prevCut++
		}
		visScan = prevCut
		chunkVisible = false
		start = prevCut
	}
	if !stripped {
		return text
	}
	if tail := text[prevCut:]; tail != "" {
		out = append(out, tail)
	}
	return strings.Join(out, "\n\n")
}

func agyASCIIEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		ca, cb := a[i], b[i]
		if ca == cb {
			continue
		}
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

func agyHasPrefix(s, prefix string, fold bool) bool {
	if len(s) < len(prefix) {
		return false
	}
	if fold {
		return agyASCIIEqualFold(s[:len(prefix)], prefix)
	}
	return s[:len(prefix)] == prefix
}

func agyIsWordByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_'
}

type agyByteSpan struct {
	start int
	end   int
}

func agyASCIILower(s string) string {
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			if b.Len() == 0 {
				b.Grow(len(s))
				b.WriteString(s[:i])
			}
			b.WriteByte(c + ('a' - 'A'))
		} else if b.Len() > 0 {
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return s
	}
	return b.String()
}

func agyHasQuoteAttr(attrs string) bool {
	return agyHasContextKind(attrs, agyQuoteKinds, false)
}

func agyHasContextKind(attrs string, targets []string, firstOnly bool) bool {
	n := len(attrs)
	for i := 0; i < n; {
		for i < n {
			r, size := utf8.DecodeRuneInString(attrs[i:])
			if !isJSSpace(r) {
				break
			}
			i += size
		}
		if i >= n {
			break
		}
		ns := i
		for i < n {
			r, size := utf8.DecodeRuneInString(attrs[i:])
			if isJSSpace(r) || r == '=' || r == '/' {
				break
			}
			i += size
		}
		name := attrs[ns:i]
		if name == "" {
			i++
			continue
		}
		leadOk := ns == 0
		if !leadOk {
			rPrev, _ := utf8.DecodeLastRuneInString(attrs[:ns])
			leadOk = isJSSpace(rPrev)
		}
		for i < n {
			r, size := utf8.DecodeRuneInString(attrs[i:])
			if !isJSSpace(r) {
				break
			}
			i += size
		}
		isKind := agyASCIILower(name) == "kind"
		if i >= n || attrs[i] != '=' {
			if isKind && firstOnly {
				return false
			}
			continue
		}
		i++
		for i < n {
			r, size := utf8.DecodeRuneInString(attrs[i:])
			if !isJSSpace(r) {
				break
			}
			i += size
		}
		if i >= n {
			break
		}
		ch := attrs[i]
		if ch == '"' || ch == '\'' {
			rel := strings.IndexByte(attrs[i+1:], ch)
			if rel < 0 {
				return false
			}
			val := attrs[i+1 : i+1+rel]
			i += rel + 2
			trailOk := i >= n
			if !trailOk {
				rNext, _ := utf8.DecodeRuneInString(attrs[i:])
				trailOk = isJSSpace(rNext)
			}
			if isKind {
				if firstOnly && (!leadOk || !trailOk) {
					return false
				}
				hit := slices.Contains(targets, agyASCIILower(val))
				if hit || firstOnly {
					return hit
				}
			}
		} else {
			for i < n {
				r, size := utf8.DecodeRuneInString(attrs[i:])
				if isJSSpace(r) {
					break
				}
				i += size
			}
			if isKind && firstOnly {
				return false
			}
		}
	}
	return false
}

// agyFindViewErrorsSpans locates all matched <persona-view-errors>...</persona-view-errors>
// blocks (ASCII case-insensitive, including nested pairs and quoted attribute values) and their
// trailing JS whitespace in a single linear O(n) pass without ever crossing an unclosed outer or
// malformed tag.
func agyFindViewErrorsSpans(s string) []agyByteSpan {
	if !strings.ContainsRune(s, '<') {
		return nil
	}
	n := len(s)
	lastSq := strings.LastIndexByte(s, '\'')
	lastDq := strings.LastIndexByte(s, '"')
	var stack []int
	var spans []agyByteSpan
	for i := 0; i < n; {
		rel := strings.IndexByte(s[i:], '<')
		if rel < 0 {
			break
		}
		p := i + rel
		if agyHasPrefix(s[p:], agyViewErrorsClose, true) {
			after := p + len(agyViewErrorsClose)
			q := after
			for q < n {
				r, size := utf8.DecodeRuneInString(s[q:])
				if !isJSSpace(r) {
					break
				}
				q += size
			}
			if q < n && s[q] == '>' {
				ce := q + 1
				if len(stack) > 0 {
					os := stack[len(stack)-1]
					stack = stack[:len(stack)-1]
					end := ce
					for end < n {
						r, size := utf8.DecodeRuneInString(s[end:])
						if !isJSSpace(r) {
							break
						}
						end += size
					}
					for len(spans) > 0 && spans[len(spans)-1].start >= os {
						spans = spans[:len(spans)-1]
					}
					if len(spans) > 0 && spans[len(spans)-1].end >= os {
						spans[len(spans)-1].end = end
					} else {
						spans = append(spans, agyByteSpan{start: os, end: end})
					}
					i = end
				} else {
					i = ce
				}
				continue
			}
			if after >= n || !agyIsWordByte(s[after]) {
				stack = stack[:0]
				i = q
				continue
			}
		} else if agyHasPrefix(s[p:], agyViewErrorsOpen, true) {
			after := p + len(agyViewErrorsOpen)
			if after < n {
				r, size := utf8.DecodeRuneInString(s[after:])
				if s[after] == '>' || isJSSpace(r) {
					q := after
					if s[q] != '>' {
						q += size
						var quote byte
						afterEq := false
						for q < n {
							ch := s[q]
							if quote != 0 {
								if ch == quote {
									quote = 0
								}
								q++
								continue
							}
							if ch == '=' {
								afterEq = true
								q++
								continue
							}
							if afterEq && (ch == '\'' && q < lastSq || ch == '"' && q < lastDq) {
								quote = ch
								afterEq = false
								q++
								continue
							}
							if ch == '>' || ch == '<' {
								break
							}
							if afterEq {
								r2, sz := utf8.DecodeRuneInString(s[q:])
								if !isJSSpace(r2) {
									afterEq = false
								}
								q += sz
								continue
							}
							q++
						}
					}
					if q < n && s[q] == '>' {
						if s[q-1] != '/' {
							stack = append(stack, p)
						} else {
							stack = stack[:0]
						}
						i = q + 1
						continue
					}
					stack = stack[:0]
					i = q
					continue
				}
			}
			if after >= n || !agyIsWordByte(s[after]) {
				stack = stack[:0]
				i = after
				continue
			}
		}
		i = p + 1
	}
	return spans
}

// agyStripViewErrors removes every matched <persona-view-errors> block and its trailing JS
// whitespace in a single linear O(n) pass, matching stripViewErrors in runtime-sdk/lib/compat.js.
func agyStripViewErrors(s string) string {
	spans := agyFindViewErrorsSpans(s)
	if len(spans) == 0 {
		return s
	}
	var out strings.Builder
	out.Grow(len(s))
	prev := 0
	for _, sp := range spans {
		out.WriteString(s[prev:sp.start])
		prev = sp.end
	}
	out.WriteString(s[prev:])
	return out.String()
}

func agyMatchTrailingTagAt(s string, p int) (int, bool) {
	if agyHasPrefix(s[p:], agyAttachedOpen, true) {
		for j := p + len(agyAttachedOpen); j < len(s); j++ {
			if s[j] != '<' {
				continue
			}
			if agyHasPrefix(s[j:], agyAttachedClose, true) {
				return j + len(agyAttachedClose), true
			}
			if agyHasPrefix(s[j:], agyAttachedOpen, true) {
				return 0, false
			}
		}
		return 0, false
	}
	if loc := agyRefusedImgStartRe().FindStringIndex(s[p:]); loc != nil {
		return p + loc[1], true
	}
	if loc := agyTruncatedStartRe().FindStringIndex(s[p:]); loc != nil {
		return p + loc[1], true
	}
	return 0, false
}
