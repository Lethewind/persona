package kb

import (
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// CJK-aware query tokenization and paragraph/nearby-line proximity matching for kb_search (#26414).
//
// Whitespace-only splitting (words) keeps exact same-line AND semantics for Find, Matches and the primary
// tier of kb_search. When an exact same-line match returns zero hits, kb_search decomposes mixed CJK/ASCII
// spans, punctuation-separated phrases and unspaced CJK compounds (length >= 3 runes -> overlapping CJK
// bigrams), then tries paragraph/nearby-line proximity AND before falling back to ranked OR.

const (
	// proximityWindow bounds how many consecutive non-empty, non-skipped lines form a proximity block
	// (e.g. a heading + bullets, adjacent bullets, or consecutive messages in one conversation burst).
	proximityWindow = 4
	// relaxedWindowRadius is how many non-empty lines on each side contribute to a relaxed hit's
	// surrounding-context coverage score.
	relaxedWindowRadius = 2
)

func isCJKRune(r rune) bool {
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) ||
		unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r)
}

func isCJKQuerySeparator(r rune) bool {
	if unicode.IsSpace(r) {
		return true
	}
	switch r {
	case '、', '，', '。', '：', '；', '！', '？', '（', '）', '【', '】', '「', '」', '『', '』', '《', '》', '·', '—', '～', '\u3000':
		return true
	}
	return false
}

// scriptTokens splits a folded query on whitespace, CJK punctuation, and boundaries between CJK and
// non-CJK scripts (e.g. "iOS卡顿" -> ["ios", "卡顿"], "发布、灰度" -> ["发布", "灰度"]). Pure ASCII
// tokens with hyphens/dots/slashes (e.g. "2026-01-15", "zzz-absent-one") stay intact.
func scriptTokens(query string) []string {
	folded := fold(query)
	var out []string
	var cur strings.Builder
	curKind := 0 // 0=none, 1=cjk, 2=other
	flush := func() {
		if cur.Len() == 0 {
			return
		}
		tok := cur.String()
		cur.Reset()
		curKind = 0
		if !slices.Contains(out, tok) {
			out = append(out, tok)
		}
	}
	for _, r := range folded {
		if isCJKQuerySeparator(r) {
			flush()
			continue
		}
		kind := 2
		if isCJKRune(r) {
			kind = 1
		}
		if curKind != 0 && curKind != kind {
			flush()
		}
		cur.WriteRune(r)
		curKind = kind
	}
	flush()
	return out
}

func isCodeIdentifierSep(r rune) bool {
	if isCJKQuerySeparator(r) {
		return true
	}
	switch r {
	case '_', '/', '.', '-', ':', '@':
		return true
	}
	return !unicode.IsLetter(r) && !unicode.IsNumber(r)
}

func isCamelSplit(run []rune, i, curRunStart int) bool {
	prev, curr := run[i-1], run[i]
	var next rune
	if i+1 < len(run) {
		next = run[i+1]
	}
	if unicode.IsUpper(curr) {
		if unicode.IsDigit(prev) {
			return true
		}
		if unicode.IsLower(prev) && (i-curRunStart >= 2 || (next != 0 && unicode.IsLower(next))) {
			return true
		}
		if unicode.IsUpper(prev) && next != 0 && unicode.IsLower(next) {
			return true
		}
	}
	return false
}

func hasCamelCase(raw string) bool {
	nfkc := norm.NFKC.String(raw)
	var run []rune
	check := func() bool {
		if len(run) < 2 {
			run = run[:0]
			return false
		}
		for i := 1; i < len(run); i++ {
			if isCamelSplit(run, i, 0) {
				return true
			}
		}
		run = run[:0]
		return false
	}
	for _, r := range nfkc {
		if isCodeIdentifierSep(r) || isCJKRune(r) {
			if check() {
				return true
			}
			continue
		}
		run = append(run, r)
	}
	return check()
}

// codeIdentifierTokens decomposes CamelCase symbols and separator-joined identifiers/paths
// (_, /, ., -, :) into deduplicated lowercase tokens, filtering out 1-char tokens (len(tok) < 2)
// so .search/ wordClause range pruning is never defeated.
func codeIdentifierTokens(raw string) []string {
	nfkc := norm.NFKC.String(raw)
	var out []string
	add := func(tok string) {
		tok = fold(tok)
		if len(tok) < 2 || slices.Contains(out, tok) {
			return
		}
		out = append(out, tok)
	}

	var run []rune
	cjk := false
	flush := func() {
		if len(run) == 0 {
			return
		}
		if cjk {
			add(string(run))
			run = run[:0]
			cjk = false
			return
		}
		start := 0
		for i := 1; i < len(run); i++ {
			if isCamelSplit(run, i, start) {
				add(string(run[start:i]))
				start = i
			}
		}
		add(string(run[start:]))
		run = run[:0]
	}

	for _, r := range nfkc {
		if isCodeIdentifierSep(r) {
			flush()
			continue
		}
		rCJK := isCJKRune(r)
		if len(run) > 0 && rCJK != cjk {
			flush()
		}
		cjk = rCJK
		run = append(run, r)
	}
	flush()
	return out
}

func isAllCJK(s string) bool {
	hasAny := false
	for _, r := range s {
		hasAny = true
		if !isCJKRune(r) {
			return false
		}
	}
	return hasAny
}

// expandCJKTerms expands any pure CJK token of 3 or more runes into overlapping 2-rune bigrams
// (e.g. "知识库检索" -> ["知识", "识库", "库检", "检索"]), while keeping 1-2 rune CJK tokens and
// non-CJK tokens intact. Deduplicated in order.
func expandCJKTerms(tokens []string) []string {
	var out []string
	add := func(t string) {
		if t != "" && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	for _, tok := range tokens {
		if isAllCJK(tok) {
			rs := []rune(tok)
			if len(rs) >= 3 {
				for i := 0; i+1 < len(rs); i++ {
					add(string(rs[i : i+2]))
				}
				continue
			}
		}
		add(tok)
	}
	return out
}

// cjkAnchorTerms returns non-overlapping 2-rune boundary anchors for a single unspaced CJK compound
// of 4+ runes (e.g. "知识库检索" -> ["知识", "检索"], "性能瓶颈" -> ["性能", "瓶颈"]), so exact-phrase
// misses can try same-line/paragraph proximity AND before degrading to loose bigram OR.
func cjkAnchorTerms(tokens []string) []string {
	if len(tokens) != 1 || !isAllCJK(tokens[0]) {
		return nil
	}
	rs := []rune(tokens[0])
	if len(rs) < 4 {
		return nil
	}
	first := string(rs[:2])
	last := string(rs[len(rs)-2:])
	if first == last {
		return nil
	}
	return []string{first, last}
}

type scannedLine struct {
	number  int
	trimmed string
	folded  string
}

// nonEmptyLines collects trimmed, non-empty, non-skipped lines of t along with their folded text.
func nonEmptyLines(t *findText, skips []func(line string) bool) []scannedLine {
	rawLines := strings.Split(t.raw, "\n")
	lines := make([]scannedLine, 0, len(rawLines))
	for i, l := range rawLines {
		tr := strings.TrimSpace(l)
		if tr == "" || lineSkipped(l, skips) {
			continue
		}
		fl := tr
		if !t.same {
			fl = fold(tr)
		}
		lines = append(lines, scannedLine{number: i + 1, trimmed: tr, folded: fl})
	}
	return lines
}

type proximitySnippet struct {
	start, end int
	text       string
}

// proximitySnippets finds minimal windows of at most proximityWindow consecutive non-empty lines that
// together contain every term in terms. Each matching window yields one compact snippet combining the
// contributing lines (" | "), clipped to 300 runes.
func proximitySnippets(lines []scannedLine, terms []string, maxHits int) []proximitySnippet {
	if len(terms) < 2 || maxHits <= 0 {
		return nil
	}
	if len(lines) < 2 {
		return nil
	}
	lineHits := make([][]int, len(lines))
	for i, ln := range lines {
		for ti, term := range terms {
			if strings.Contains(ln.folded, term) {
				lineHits[i] = append(lineHits[i], ti)
			}
		}
	}

	var out []proximitySnippet
	counts := make([]int, len(terms))
	covered := 0
	start := 0

	addLine := func(idx int) {
		for _, ti := range lineHits[idx] {
			if counts[ti] == 0 {
				covered++
			}
			counts[ti]++
		}
	}
	removeLine := func(idx int) {
		for _, ti := range lineHits[idx] {
			counts[ti]--
			if counts[ti] == 0 {
				covered--
			}
		}
	}

	for end := range lines {
		addLine(end)
		for end-start+1 > proximityWindow {
			removeLine(start)
			start++
		}
		if covered < len(terms) {
			continue
		}
		// Tighten the left edge to the minimal covering span inside the window.
		for start < end {
			canDrop := true
			for _, ti := range lineHits[start] {
				if counts[ti] <= 1 {
					canDrop = false
					break
				}
			}
			if !canDrop {
				break
			}
			removeLine(start)
			start++
		}
		// Emit the contributing lines of [start..end].
		var parts []string
		for k := start; k <= end; k++ {
			if len(lineHits[k]) > 0 {
				parts = append(parts, lines[k].trimmed)
			}
		}
		if len(parts) > 0 {
			out = append(out, proximitySnippet{lines[start].number, lines[end].number, clip(strings.Join(parts, " | "), 300)})
			if len(out) >= maxHits {
				return out
			}
		}
		// Advance past this matched window to avoid emitting overlapping duplicates.
		for start <= end {
			removeLine(start)
			start++
		}
	}
	return out
}

// windowWordHits counts how many distinct terms appear across lines[lo..hi].
func windowWordHits(lines []scannedLine, center int, terms []string) int {
	lo := max(0, center-relaxedWindowRadius)
	hi := min(len(lines)-1, center+relaxedWindowRadius)
	n := 0
	for _, term := range terms {
		for i := lo; i <= hi; i++ {
			if strings.Contains(lines[i].folded, term) {
				n++
				break
			}
		}
	}
	return n
}
