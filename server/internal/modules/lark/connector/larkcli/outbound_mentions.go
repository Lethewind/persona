package larkcli

import (
	"context"
	"html"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
)

const maxLarkCLIMentionNameRunes = 80

var (
	larkCLIExactAtTagRe = lazyre.New(`^<at\s+user_id="([^"]+)">([^<]*)</at>$`)
	larkCLIXMLEscaper   = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;")
)

type outboundRawLine struct {
	start int
	end   int
	body  string
	eol   string
}

func splitOutboundLines(text string) []outboundRawLine {
	var lines []outboundRawLine
	for start := 0; start < len(text); {
		i := start
		for i < len(text) && text[i] != '\n' && text[i] != '\r' {
			i++
		}
		if i >= len(text) {
			lines = append(lines, outboundRawLine{start: start, end: len(text), body: text[start:]})
			break
		}
		eol := text[i : i+1]
		next := i + 1
		if text[i] == '\r' && i+1 < len(text) && text[i+1] == '\n' {
			eol = "\r\n"
			next = i + 2
		}
		lines = append(lines, outboundRawLine{start: start, end: next, body: text[start:i], eol: eol})
		start = next
	}
	return lines
}

type outboundSpan struct {
	start int
	end   int
	isAt  bool
}

func parseMentionFenceOpen(line string) (fenceChar byte, fenceLen int, ok bool) {
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	if i >= len(line) || (line[i] != '`' && line[i] != '~') {
		return 0, 0, false
	}
	ch := line[i]
	start := i
	for i < len(line) && line[i] == ch {
		i++
	}
	n := i - start
	if n < 3 {
		return 0, 0, false
	}
	if ch == '`' && strings.IndexByte(line[i:], '`') >= 0 {
		return 0, 0, false
	}
	return ch, n, true
}

func isMentionFenceClose(line string, fenceChar byte, fenceLen int) bool {
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	start := i
	for i < len(line) && line[i] == fenceChar {
		i++
	}
	if i-start < fenceLen {
		return false
	}
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	return i == len(line)
}

func matchHTTPSchemeLen(s string, idx int) int {
	rem := len(s) - idx
	if rem >= 8 &&
		(s[idx] == 'h' || s[idx] == 'H') &&
		(s[idx+1] == 't' || s[idx+1] == 'T') &&
		(s[idx+2] == 't' || s[idx+2] == 'T') &&
		(s[idx+3] == 'p' || s[idx+3] == 'P') &&
		(s[idx+4] == 's' || s[idx+4] == 'S') &&
		s[idx+5] == ':' && s[idx+6] == '/' && s[idx+7] == '/' {
		return 8
	}
	if rem >= 7 &&
		(s[idx] == 'h' || s[idx] == 'H') &&
		(s[idx+1] == 't' || s[idx+1] == 'T') &&
		(s[idx+2] == 't' || s[idx+2] == 'T') &&
		(s[idx+3] == 'p' || s[idx+3] == 'P') &&
		s[idx+4] == ':' && s[idx+5] == '/' && s[idx+6] == '/' {
		return 7
	}
	return 0
}

func isASCIIWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

func indexCaseFoldCloseAt(s string, from int) int {
	for i := from; i+5 <= len(s); i++ {
		if s[i] == '<' && s[i+1] == '/' &&
			(s[i+2] == 'a' || s[i+2] == 'A') &&
			(s[i+3] == 't' || s[i+3] == 'T') &&
			s[i+4] == '>' {
			return i
		}
	}
	return -1
}

// scanNonFencedOutboundSpans matches assistant/outboundtext/mentions.go: linear O(N)
// scan for inline code spans (1+ backticks), single-level balanced Markdown
// HTTP(S) links, bare HTTP(S) URLs, and existing <at ...>...</at> tags.
func scanNonFencedOutboundSpans(text string, chunkStart, chunkEnd int, dst []outboundSpan) []outboundSpan {
	if chunkEnd <= chunkStart {
		return dst
	}
	chunk := text[chunkStart:chunkEnd]
	noBacktickClose := map[int]int{}
	noGtFrom := -1
	noAtCloseFrom := -1

	for i := 0; i < len(chunk); {
		switch chunk[i] {
		case '`':
			ticks := 1
			for i+ticks < len(chunk) && chunk[i+ticks] == '`' {
				ticks++
			}
			if endLine, failed := noBacktickClose[ticks]; failed && i < endLine {
				i += ticks
				continue
			}
			k := i + ticks
			found := -1
			for k < len(chunk) && chunk[k] != '\r' && chunk[k] != '\n' {
				if chunk[k] == '`' {
					runLen := 1
					for k+runLen < len(chunk) && chunk[k+runLen] == '`' {
						runLen++
					}
					if runLen == ticks && k > i+ticks {
						found = k + runLen
						break
					}
					k += runLen
					continue
				}
				k++
			}
			if found > 0 {
				dst = append(dst, outboundSpan{start: chunkStart + i, end: chunkStart + found, isAt: false})
				i = found
				continue
			}
			noBacktickClose[ticks] = k
			i += ticks

		case '[':
			depth := 1
			k := i + 1
			for k < len(chunk) && chunk[k] != '\r' && chunk[k] != '\n' {
				if chunk[k] == '[' {
					if depth == 1 {
						depth = 2
					} else {
						depth = -1
						break
					}
				} else if chunk[k] == ']' {
					depth--
					if depth == 0 {
						break
					}
				}
				k++
			}
			if depth == 0 && k > i+1 && k+1 < len(chunk) && chunk[k+1] == '(' {
				urlStart := k + 2
				if schemeLen := matchHTTPSchemeLen(chunk, urlStart); schemeLen > 0 {
					schemeEnd := urlStart + schemeLen
					u := schemeEnd
					parenDepth := 0
					linkEnd := -1
					for u < len(chunk) {
						b := chunk[u]
						if b <= 0x20 || b == 0x7f || b == '<' || b == '>' {
							break
						}
						if b == '(' {
							if parenDepth == 0 {
								parenDepth = 1
							} else {
								break
							}
						} else if b == ')' {
							if parenDepth == 1 {
								parenDepth = 0
							} else {
								if u > schemeEnd {
									linkEnd = u + 1
								}
								break
							}
						}
						u++
					}
					if linkEnd > 0 {
						dst = append(dst, outboundSpan{start: chunkStart + i, end: chunkStart + linkEnd, isAt: false})
						i = linkEnd
						continue
					}
				}
			}
			i++

		case 'h', 'H':
			if schemeLen := matchHTTPSchemeLen(chunk, i); schemeLen > 0 {
				schemeEnd := i + schemeLen
				u := schemeEnd
				parenDepth := 0
				openParen := -1
				for u < len(chunk) {
					b := chunk[u]
					if b <= 0x20 || b >= 0x7f || b == '<' || b == '>' || b == '"' || b == '\'' || b == ',' || b == ';' || b == '!' {
						break
					}
					if b == '(' {
						if parenDepth == 0 {
							parenDepth = 1
							openParen = u
						} else {
							break
						}
					} else if b == ')' {
						if parenDepth == 1 {
							parenDepth = 0
							openParen = -1
						} else {
							break
						}
					}
					u++
				}
				if parenDepth > 0 && openParen >= schemeEnd {
					u = openParen
				}
				for u > schemeEnd && (chunk[u-1] == '.' || chunk[u-1] == '?' || chunk[u-1] == ':') {
					u--
				}
				if u > schemeEnd {
					dst = append(dst, outboundSpan{start: chunkStart + i, end: chunkStart + u, isAt: false})
					i = u
					continue
				}
			}
			i++

		case '<':
			if i+3 < len(chunk) &&
				(chunk[i+1] == 'a' || chunk[i+1] == 'A') &&
				(chunk[i+2] == 't' || chunk[i+2] == 'T') &&
				(chunk[i+3] == '>' || isASCIIWhitespace(chunk[i+3])) {
				openEnd := -1
				if noGtFrom < 0 || i+3 < noGtFrom {
					if rel := strings.IndexByte(chunk[i+3:], '>'); rel >= 0 {
						openEnd = i + 3 + rel
					} else {
						noGtFrom = i + 3
					}
				}
				if openEnd >= 0 {
					closeIdx := -1
					if noAtCloseFrom < 0 || openEnd+1 < noAtCloseFrom {
						closeIdx = indexCaseFoldCloseAt(chunk, openEnd+1)
						if closeIdx < 0 {
							noAtCloseFrom = openEnd + 1
						}
					}
					if closeIdx >= 0 {
						end := closeIdx + 5
						dst = append(dst, outboundSpan{start: chunkStart + i, end: chunkStart + end, isAt: true})
						i = end
						continue
					}
				}
			}
			i++

		default:
			i++
		}
	}
	return dst
}

func findProtectedOutboundSpans(text string) []outboundSpan {
	if text == "" {
		return nil
	}
	lines := splitOutboundLines(text)
	var spans []outboundSpan
	chunkStart := 0
	for i := 0; i < len(lines); {
		if fenceChar, fenceLen, ok := parseMentionFenceOpen(lines[i].body); ok {
			j := i + 1
			for j < len(lines) && !isMentionFenceClose(lines[j].body, fenceChar, fenceLen) {
				j++
			}
			if j < len(lines) {
				spans = scanNonFencedOutboundSpans(text, chunkStart, lines[i].start, spans)
				spans = append(spans, outboundSpan{start: lines[i].start, end: lines[j].end, isAt: false})
				chunkStart = lines[j].end
				i = j + 1
				continue
			}
		}
		i++
	}
	spans = scanNonFencedOutboundSpans(text, chunkStart, len(text), spans)
	return spans
}

func isEmailLocalChar(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' ||
		b == '.' || b == '_' || b == '%' || b == '+' || b == '-'
}

func isOutboundCJK(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

func isMentionLeadingBoundaryPrefix(prefix string) bool {
	if prefix == "" {
		return true
	}
	last := prefix[len(prefix)-1]
	if last < utf8.RuneSelf {
		return !isEmailLocalChar(last)
	}
	r, _ := utf8.DecodeLastRuneInString(prefix)
	if isOutboundCJK(r) {
		return true
	}
	return !(unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r))
}

func isMentionLeadingBoundary(text string, atIdx int) bool {
	if atIdx <= 0 {
		return true
	}
	return isMentionLeadingBoundaryPrefix(text[:atIdx])
}

func isMentionTrailingBoundary(rest string) bool {
	if rest == "" {
		return true
	}
	r, _ := utf8.DecodeRuneInString(rest)
	if isOutboundCJK(r) {
		return true
	}
	return !(unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) || r == '_' || r == '-')
}

func isAllMentionLabel(label string) bool {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "all", "everyone", "所有人", "全体成员", "全員": // i18n-ignore: matches Feishu/Lark localized @all mention labels
		return true
	}
	return false
}

func matchAllMentionGuard(rest, fullTail string) int {
	for _, label := range []string{"全体成员", "everyone", "所有人", "全員", "all"} { // i18n-ignore: localized @all guard tokens
		if len(rest) >= len(label) && strings.EqualFold(rest[:len(label)], label) &&
			isMentionTrailingBoundary(fullTail[len(label):]) {
			return len(label)
		}
	}
	return 0
}

func isCleanMentionName(name string) bool {
	if name == "" || strings.TrimSpace(name) != name || !utf8.ValidString(name) ||
		strings.Contains(name, "@") || utf8.RuneCountInString(name) > maxLarkCLIMentionNameRunes {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == 0x2028 || r == 0x2029 || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}

func isAllMentionRef(ref string) bool {
	return ref != "" && strings.TrimSpace(ref) == ref && strings.EqualFold(ref, "all")
}

func stripDisambiguatedRefSuffix(name, ref string) (string, bool) {
	if ref == "" || name == "" {
		return "", false
	}
	suffix := " (" + ref + ")"
	if !strings.HasSuffix(name, suffix) {
		return "", false
	}
	base := name
	for strings.HasSuffix(base, suffix) {
		base = strings.TrimSuffix(base, suffix)
	}
	return strings.TrimSpace(base), true
}

type chatMemberIndex struct {
	uniqueByExact map[string]string
	blockedNames  map[string]struct{}
}

// buildChatMemberIndex indexes the complete union of users[] and bots[].
// A member name resolves ONLY when exactly one distinct member across both
// buckets matches under Unicode case-folding (strings.EqualFold) AND carries a
// valid "ou_..." open_id. Every other roster name (collisions across users/bots,
// case-folding conflicts, or missing/non-ou_ IDs) is placed in blockedNames so
// bare @Name scanning can never prefix-hijack a shorter member name.
func buildChatMemberIndex(members adapter.ChatMembers) chatMemberIndex {
	idx := chatMemberIndex{
		uniqueByExact: map[string]string{},
		blockedNames:  map[string]struct{}{},
	}
	if members.Incomplete {
		return idx
	}
	type rosterEntry struct {
		name   string
		openID string
	}
	var roster []rosterEntry
	seen := map[string]struct{}{}
	addMember := func(m adapter.ChatMember) {
		name := strings.TrimSpace(m.Name)
		if name == "" {
			return
		}
		openID := ""
		if rawID := string(m.OpenID); adapter.ValidOpenID(rawID) {
			openID = rawID
		}
		if openID != "" {
			key := "ou:" + openID + "\x00" + name
			if _, dup := seen[key]; dup {
				return
			}
			seen[key] = struct{}{}
		} else if appID := string(m.AppID); appID != "" {
			key := "app:" + appID + "\x00" + name
			if _, dup := seen[key]; dup {
				return
			}
			seen[key] = struct{}{}
		}
		roster = append(roster, rosterEntry{name: name, openID: openID})
	}
	for _, u := range members.Users {
		addMember(u)
	}
	for _, b := range members.Bots {
		addMember(b)
	}
	if len(roster) == 0 {
		return idx
	}
	checked := make(map[string]struct{}, len(roster))
	for _, e := range roster {
		if _, done := checked[e.name]; done {
			continue
		}
		checked[e.name] = struct{}{}
		count := 0
		var sole rosterEntry
		for _, other := range roster {
			if strings.EqualFold(other.name, e.name) {
				count++
				sole = other
				if count > 1 {
					break
				}
			}
		}
		if !isCleanMentionName(e.name) {
			continue
		}
		if count == 1 && sole.name == e.name && sole.openID != "" && !isAllMentionLabel(e.name) {
			idx.uniqueByExact[e.name] = sole.openID
		} else {
			idx.blockedNames[e.name] = struct{}{}
		}
	}
	return idx
}

type mentionCandidate struct {
	name       string
	targetID   string // "ou_...", "all", or "" (blocked: emit verbatim plain text)
	structured bool
}

type evaluatedMentions struct {
	candidates []mentionCandidate
	degraded   []string
}

func evaluateStructuredMentions(mentions []connectorwire.OutboundMention, isGroup, isDM bool, idx chatMemberIndex, membersOK bool) evaluatedMentions {
	var res evaluatedMentions
	if len(mentions) == 0 {
		return res
	}
	canonRef := func(ref string) string {
		if isAllMentionRef(ref) {
			return "all"
		}
		return ref
	}
	exactConflicted := make([]bool, len(mentions))
	foldConflicted := make([]bool, len(mentions))
	for i := range mentions {
		ni := strings.TrimSpace(mentions[i].Name)
		if ni == "" {
			continue
		}
		ri := canonRef(mentions[i].Ref)
		for j := i + 1; j < len(mentions); j++ {
			nj := strings.TrimSpace(mentions[j].Name)
			if nj == "" {
				continue
			}
			if canonRef(mentions[j].Ref) != ri {
				if ni == nj {
					exactConflicted[i] = true
					exactConflicted[j] = true
				}
				if strings.EqualFold(ni, nj) {
					foldConflicted[i] = true
					foldConflicted[j] = true
				}
			}
		}
	}

	seenDegraded := make(map[string]struct{}, len(mentions))
	addDegraded := func(m connectorwire.OutboundMention) {
		name := sanitizeLarkCLIMentionLabel(m.Name)
		if name == "" {
			name = sanitizeLarkCLIMentionLabel(m.Ref)
		}
		if name == "" {
			return
		}
		label := "@" + strings.TrimPrefix(name, "@")
		if _, dup := seenDegraded[label]; dup {
			return
		}
		seenDegraded[label] = struct{}{}
		res.degraded = append(res.degraded, label)
	}
	addBlocked := func(name string) {
		if isCleanMentionName(name) {
			res.candidates = append(res.candidates, mentionCandidate{name: name, targetID: "", structured: true})
		}
	}

	for i, m := range mentions {
		switch {
		case adapter.ValidOpenID(m.Ref):
			if !exactConflicted[i] && isCleanMentionName(m.Name) {
				res.candidates = append(res.candidates, mentionCandidate{name: m.Name, targetID: m.Ref, structured: true})
			} else {
				addBlocked(m.Name)
			}
		case isAllMentionRef(m.Ref):
			if isDM {
				addDegraded(m)
				addBlocked(m.Name)
			} else if isGroup {
				if !exactConflicted[i] && isCleanMentionName(m.Name) {
					res.candidates = append(res.candidates, mentionCandidate{name: m.Name, targetID: "all", structured: true})
				} else {
					addBlocked(m.Name)
				}
			}
		default:
			baseName, disambig := stripDisambiguatedRefSuffix(m.Name, m.Ref)
			if disambig {
				addDegraded(m)
				addBlocked(m.Name)
				addBlocked(baseName)
				continue
			}
			if isGroup && membersOK && !foldConflicted[i] && isCleanMentionName(m.Name) {
				if ou, ok := idx.uniqueByExact[m.Name]; ok {
					res.candidates = append(res.candidates, mentionCandidate{name: m.Name, targetID: ou, structured: true})
					continue
				}
			}
			addDegraded(m)
			addBlocked(m.Name)
		}
	}
	return res
}

func degradeAtAllTag(rawTag string) (string, bool) {
	m := larkCLIExactAtTagRe.FindStringSubmatch(rawTag)
	if m == nil || !strings.EqualFold(m[1], "all") {
		return "", false
	}
	body := strings.TrimSpace(html.UnescapeString(m[2]))
	if body != "" {
		return "@" + body, true
	}
	return "@all", true
}

func hasAtTagPrefix(text string) bool {
	for i := 0; i+3 < len(text); i++ {
		if text[i] == '<' &&
			(text[i+1] == 'a' || text[i+1] == 'A') &&
			(text[i+2] == 't' || text[i+2] == 'T') &&
			(text[i+3] == '>' || isASCIIWhitespace(text[i+3])) {
			return true
		}
	}
	return false
}

func hasProseAtAllTag(text string) bool {
	if !hasAtTagPrefix(text) {
		return false
	}
	for _, sp := range findProtectedOutboundSpans(text) {
		if sp.isAt {
			if _, isAll := degradeAtAllTag(text[sp.start:sp.end]); isAll {
				return true
			}
		}
	}
	return false
}

func hasUnboundStructuredMention(mentions []connectorwire.OutboundMention) bool {
	for _, m := range mentions {
		if !isLarkCLIAtTagRef(m.Ref) {
			return true
		}
	}
	return false
}

func hasNativeStructuredMention(mentions []connectorwire.OutboundMention) bool {
	for _, m := range mentions {
		if isLarkCLIAtTagRef(m.Ref) {
			return true
		}
	}
	return false
}

// hasBareProseAtCandidate reports whether text contains any prose '@' outside
// code blocks, inline code, links, bare URLs, emails, and existing <at> tags
// that could start a bare @Name mention (skipping standalone @all labels).
func hasBareProseAtCandidate(text string) bool {
	if !strings.ContainsRune(text, '@') {
		return false
	}
	spans := findProtectedOutboundSpans(text)
	checkGap := func(segStart, segEnd int) bool {
		if segEnd <= segStart {
			return false
		}
		seg := text[segStart:segEnd]
		if !strings.ContainsRune(seg, '@') {
			return false
		}
		for i := 0; i < len(seg); i++ {
			if seg[i] != '@' || !isMentionLeadingBoundary(text, segStart+i) {
				continue
			}
			rest := seg[i+1:]
			if rest == "" {
				continue
			}
			r, _ := utf8.DecodeRuneInString(rest)
			if unicode.IsSpace(r) {
				continue
			}
			if allLen := matchAllMentionGuard(rest, text[segStart+i+1:]); allLen > 0 {
				// Skip standalone @all / @所有人 only when nothing further on the
				// same line could extend it into a longer member name (e.g. "@all team").
				tail := rest[allLen:]
				if tail == "" || strings.TrimSpace(tail) == "" {
					i += allLen
					continue
				}
				nextR, _ := utf8.DecodeRuneInString(tail)
				if nextR == '\n' || nextR == '\r' || unicode.IsPunct(nextR) {
					i += allLen
					continue
				}
			}
			return true
		}
		return false
	}
	pos := 0
	for _, sp := range spans {
		if checkGap(pos, sp.start) {
			return true
		}
		pos = sp.end
	}
	return checkGap(pos, len(text))
}

func rewriteOutboundMentions(text string, mentions []connectorwire.OutboundMention, isGroup, isDM bool, idx chatMemberIndex, membersOK bool) string {
	if text == "" {
		return text
	}
	eval := evaluateStructuredMentions(mentions, isGroup, isDM, idx, membersOK)

	byName := map[string]mentionCandidate{}
	for _, c := range eval.candidates {
		if prev, exists := byName[c.name]; exists {
			if prev.targetID == "" || c.targetID == "" || prev.targetID != c.targetID {
				byName[c.name] = mentionCandidate{name: c.name, targetID: "", structured: true}
			}
			continue
		}
		byName[c.name] = c
	}
	if isGroup && membersOK {
		for name := range idx.blockedNames {
			if _, exists := byName[name]; !exists {
				byName[name] = mentionCandidate{name: name, targetID: "", structured: false}
			}
		}
		for name, ou := range idx.uniqueByExact {
			if _, exists := byName[name]; !exists {
				byName[name] = mentionCandidate{name: name, targetID: ou, structured: false}
			}
		}
	}

	candidates := make([]mentionCandidate, 0, len(byName))
	for _, c := range byName {
		candidates = append(candidates, c)
	}
	sort.Slice(candidates, func(i, j int) bool {
		if len(candidates[i].name) != len(candidates[j].name) {
			return len(candidates[i].name) > len(candidates[j].name)
		}
		if candidates[i].structured != candidates[j].structured {
			return candidates[i].structured
		}
		if (candidates[i].targetID == "") != (candidates[j].targetID == "") {
			return candidates[i].targetID == ""
		}
		return candidates[i].name < candidates[j].name
	})

	spans := findProtectedOutboundSpans(text)
	var b strings.Builder
	b.Grow(len(text))

	writeGap := func(segStart, segEnd int) {
		if segEnd <= segStart {
			return
		}
		seg := text[segStart:segEnd]
		if len(candidates) == 0 || !strings.ContainsRune(seg, '@') {
			b.WriteString(seg)
			return
		}
		for i := 0; i < len(seg); {
			if seg[i] == '@' && isMentionLeadingBoundary(text, segStart+i) {
				rest := seg[i+1:]
				fullTail := text[segStart+i+1:]
				allLen := matchAllMentionGuard(rest, fullTail)
				matchedIdx := -1
				var rejectedPrefixes []string
				for ci, c := range candidates {
					if !strings.HasPrefix(rest, c.name) {
						continue
					}
					if !isMentionTrailingBoundary(fullTail[len(c.name):]) {
						rejectedPrefixes = append(rejectedPrefixes, c.name)
						continue
					}
					blockedByLonger := false
					for _, rp := range rejectedPrefixes {
						if strings.HasPrefix(rp, c.name) {
							blockedByLonger = true
							break
						}
					}
					if blockedByLonger {
						continue
					}
					matchedIdx = ci
					break
				}
				if allLen > 0 && (matchedIdx < 0 || (!candidates[matchedIdx].structured && allLen >= len(candidates[matchedIdx].name))) {
					b.WriteString(seg[i : i+1+allLen])
					i += 1 + allLen
					continue
				}
				if matchedIdx >= 0 {
					c := candidates[matchedIdx]
					if c.targetID != "" {
						b.WriteString(`<at user_id="`)
						b.WriteString(c.targetID)
						b.WriteString(`">`)
						b.WriteString(larkCLIXMLEscaper.Replace(c.name))
						b.WriteString(`</at>`)
					} else {
						b.WriteString(seg[i : i+1+len(c.name)])
					}
					i += 1 + len(c.name)
					continue
				}
			}
			b.WriteByte(seg[i])
			i++
		}
	}

	pos := 0
	for _, sp := range spans {
		writeGap(pos, sp.start)
		raw := text[sp.start:sp.end]
		if isDM && sp.isAt {
			if plain, ok := degradeAtAllTag(raw); ok {
				b.WriteString(plain)
			} else {
				b.WriteString(raw)
			}
		} else {
			b.WriteString(raw)
		}
		pos = sp.end
	}
	writeGap(pos, len(text))
	return b.String()
}

// prepareChatMembersTimeout bounds the optional ListChatMembersAs lookup during
// PrepareOutbound so a slow group-roster fetch degrades mention hints cleanly
// without starving the prepare budget or disabling an otherwise valid option.
// Variable so tests can tighten it deterministically without sleeping.
var prepareChatMembersTimeout = 3 * time.Second

// prepareOptionDegradedMentions returns ONLY those structured mentions that
// cannot be bound natively as <at> tags for opt under opt.OptionKey's own
// identity. Excluded chats never reach here; DM and unknown-scope options make
// zero member queries; group options query ListChatMembersAs only for "bot" or
// "user" when non-ou_ mentions are present and strictly fail closed on
// incomplete/error rosters. For "bot_invite" (where the bot is not in the chat
// yet), this intentionally skips ListChatMembersAs rather than hitting 230002
// as "bot" or borrowing the "user" roster across permission/visibility
// boundaries; post-invite SendOutbound resolves mentions strictly as "bot".
func (c *Connector) prepareOptionDegradedMentions(ctx context.Context, opt connectorwire.OutboundOption, target string, mentions []connectorwire.OutboundMention) []string {
	if len(mentions) == 0 || opt.Disabled {
		return nil
	}
	switch opt.ChatScope {
	case connectorwire.OutboundChatScopeOwnerDM, connectorwire.OutboundChatScopeBotDM:
		return evaluateStructuredMentions(mentions, false, true, chatMemberIndex{}, false).degraded
	case connectorwire.OutboundChatScopeGroup:
		if !hasUnboundStructuredMention(mentions) {
			return nil
		}
		var (
			idx       chatMemberIndex
			membersOK bool
		)
		if c != nil && c.runner != nil && (opt.OptionKey == "bot" || opt.OptionKey == "user") {
			membersCtx, cancel := context.WithTimeout(ctx, prepareChatMembersTimeout)
			members, err := c.runner.ListChatMembersAs(membersCtx, opt.OptionKey, target)
			cancel()
			if err == nil && !members.Incomplete {
				idx = buildChatMemberIndex(members)
				membersOK = true
			}
		}
		return evaluateStructuredMentions(mentions, true, false, idx, membersOK).degraded
	default:
		return evaluateStructuredMentions(mentions, false, false, chatMemberIndex{}, false).degraded
	}
}

// classifyOutboundChat determines whether target is a group or direct chat
// using the same chat-type sources as PrepareOutbound so user sends never
// silently drop real mentions or DM @all stripping when GetChatAs("user")
// lacks im:chat:read or fails transiently. Only chat type is shared here;
// ListChatMembersAs always runs strictly under the caller's own identity.
func (c *Connector) classifyOutboundChat(ctx context.Context, identity, target string) (isGroup, isDM bool) {
	if c == nil {
		return false, false
	}
	now := c.currentTime()
	c.recordsMu.Lock()
	rec, ok := c.chatRecords[target]
	c.recordsMu.Unlock()
	if ok && now.Before(rec.until) {
		switch rec.kind {
		case "group":
			return true, false
		case "dm":
			return false, true
		}
	}
	if c.runner == nil {
		return false, false
	}
	classify := func(chat adapter.Chat) (bool, bool, bool) {
		direct, known, consistent := replyDirectChatType(chat.ChatType, chat.ChatMode, chat.IsGroup)
		if !consistent || !known {
			return false, false, false
		}
		return !direct, direct, true
	}
	if chat, err := c.runner.GetChatAs(ctx, identity, target); err == nil {
		if g, d, ok := classify(chat); ok {
			return g, d
		}
	}
	if identity == "user" {
		if chat, err := c.runner.GetChatAs(ctx, "bot", target); err == nil {
			if g, d, ok := classify(chat); ok {
				return g, d
			}
		}
	} else if identity == "bot" {
		if rec := c.conversationChat(ctx, target); rec.kind != "" {
			return rec.kind == "group", rec.kind == "dm"
		}
	}
	return false, false
}

// resolveOutboundTextMentions resolves eligible mentions in text for an
// approved non-excluded lark-cli send or inbox reply strictly under identity
// ("bot" or "user"). It never blocks sending on member-lookup failure, never
// borrows member rosters across identities, skips member lookups on DM/unknown
// scope, degrades <at user_id="all"> on DM, and fails closed on incomplete/ambiguous
// rosters. For an approved "bot_invite" send, SendOutbound invites the bot and
// invalidates the chat/member cache first, then calls this strictly as "bot"
// (sharing the same app-scoped open_id namespace as user tokens of auth.AppID).
func (c *Connector) resolveOutboundTextMentions(ctx context.Context, identity, target, text string, mentions []connectorwire.OutboundMention) string {
	if text == "" || c == nil || c.runner == nil || (identity != "bot" && identity != "user") {
		return text
	}
	hasAtAll := hasProseAtAllTag(text)
	hasAtRune := strings.ContainsRune(text, '@')
	if !hasAtAll && !hasAtRune {
		return text
	}
	hasBareAt := hasBareProseAtCandidate(text)
	hasUnbound := hasUnboundStructuredMention(mentions)
	hasNative := hasNativeStructuredMention(mentions)
	if !hasAtAll && !hasBareAt && !(hasAtRune && (hasUnbound || hasNative)) {
		return text
	}
	needsLookup := hasUnbound || hasBareAt
	isGroup, isDM := c.classifyOutboundChat(ctx, identity, target)
	var (
		idx       chatMemberIndex
		membersOK bool
	)
	if isGroup && needsLookup {
		if members, err := c.runner.ListChatMembersAs(ctx, identity, target); err == nil && !members.Incomplete {
			idx = buildChatMemberIndex(members)
			membersOK = true
		}
	}
	return rewriteOutboundMentions(text, mentions, isGroup, isDM, idx, membersOK)
}
