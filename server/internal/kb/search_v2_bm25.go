package kb

import (
	"cmp"
	"encoding/json"
	"math"
	"path"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

const (
	v2FlagLowerDiff uint8 = 1 << iota
	v2FlagNormDiff
	v2FlagPrivate
	v2FlagHasAliases
)

// v2Line is pointer-free so Go allocates []v2Line in a noscan span.
type v2Line struct {
	rawOff, rawLen     uint32
	textOff, textLen   uint32
	lowerOff, lowerLen uint32
	normOff, normLen   uint32
	lengths            [v2LexFieldCount]uint16
	flags              uint8
}

// v2Row is pointer-free (8 bytes) and references a line inside a snapshot's files slice.
type v2Row struct {
	fileIdx uint16
	lineIdx uint32
}

type v2Rank struct {
	id    int
	score float64
}

func sortV2(hits []v2Rank) {
	slices.SortFunc(hits, func(a, b v2Rank) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.id, b.id))
	})
}

func v2Normalize(s string) string { return strings.ToLower(norm.NFKC.String(s)) }

var v2ASCIIAlnum [128]bool

func init() {
	for c := 'a'; c <= 'z'; c++ {
		v2ASCIIAlnum[c] = true
	}
	for c := 'A'; c <= 'Z'; c++ {
		v2ASCIIAlnum[c] = true
	}
	for c := '0'; c <= '9'; c++ {
		v2ASCIIAlnum[c] = true
	}
}

func v2IsASCIISpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n' || b == '\v' || b == '\f'
}

// v2ParseFastLine performs normalization check, token counting, and private/alias
// pre-filtering in a single linear byte pass for lines composed of ASCII,
// CJK Unified Ideographs (U+4E00..U+9FFF), and NFKC-invariant CJK punctuation.
// Any other non-ASCII rune falls back to the exact Unicode NFC/NFKC/ToLower path.
func v2ParseFastLine(text string, needTokenCount bool) (lower, normal string, lowerDiff, normDiff bool, tokenCount int, mayPrivate, mayDecl bool) {
	hasUpperASCII := false
	hasComplex := false
	inASCII := false
	cjkRunes := 0
	n := len(text)
	for i := 0; i < n; {
		b := text[i]
		if b < utf8.RuneSelf {
			if cjkRunes > 0 {
				tokenCount += 2*cjkRunes - 1
				cjkRunes = 0
			}
			if v2ASCIIAlnum[b] {
				if b >= 'A' && b <= 'Z' {
					hasUpperASCII = true
				}
				if !inASCII {
					tokenCount++
					inASCII = true
				}
				if !mayDecl {
					switch b | 0x20 {
					case 'a':
						if (i+2 < n && (text[i+1]|0x20) == 'k' && (text[i+2]|0x20) == 'a') ||
							(i+4 < n && (((text[i+1]|0x20) == 'l' && (text[i+2]|0x20) == 'i' && (text[i+3]|0x20) == 'a' && (text[i+4]|0x20) == 's') ||
								(text[i+1] == '.' && (text[i+2]|0x20) == 'k' && text[i+3] == '.' && (text[i+4]|0x20) == 'a'))) {
							mayDecl = true
						}
					case 'k':
						if i+7 < n && (text[i+1]|0x20) == 'n' && (text[i+2]|0x20) == 'o' && (text[i+3]|0x20) == 'w' && (text[i+4]|0x20) == 'n' &&
							text[i+5] == ' ' && (text[i+6]|0x20) == 'a' && (text[i+7]|0x20) == 's' {
							mayDecl = true
						}
					case 'c':
						if i+7 < n && (text[i+1]|0x20) == 'o' && (text[i+2]|0x20) == 'd' && (text[i+3]|0x20) == 'e' && (text[i+4]|0x20) == 'n' &&
							(text[i+5]|0x20) == 'a' && (text[i+6]|0x20) == 'm' && (text[i+7]|0x20) == 'e' {
							mayDecl = true
						}
					}
				}
			} else {
				inASCII = false
				if b == '=' || b == '(' {
					mayDecl = true
				}
			}
			i++
			continue
		}
		// Fast-path NFKC-invariant punctuation: '·' (C2 B7), '—' (E2 80 94),
		// ‘/’/‚/‛/“/” (E2 80 98..9D, excluding '…' E2 80 A6), '、'/'。' (E3 80 81..82),
		// and 《/》/「/」/『/』/【/】 (E3 80 8A..91).
		if b == 0xC2 && i+1 < n && text[i+1] == 0xB7 {
			if cjkRunes > 0 {
				tokenCount += 2*cjkRunes - 1
				cjkRunes = 0
			}
			inASCII = false
			i += 2
			continue
		}
		if b == 0xE2 && i+2 < n && text[i+1] == 0x80 {
			b2 := text[i+2]
			if b2 == 0x94 || (b2 >= 0x98 && b2 <= 0x9D) {
				if cjkRunes > 0 {
					tokenCount += 2*cjkRunes - 1
					cjkRunes = 0
				}
				inASCII = false
				i += 3
				continue
			}
		}
		if b == 0xE3 && i+2 < n && text[i+1] == 0x80 {
			b2 := text[i+2]
			if b2 == 0x81 || b2 == 0x82 || (b2 >= 0x8A && b2 <= 0x91) {
				if cjkRunes > 0 {
					tokenCount += 2*cjkRunes - 1
					cjkRunes = 0
				}
				inASCII = false
				i += 3
				continue
			}
		}
		// Fast check for UTF-8 encoding of U+4E00..U+9FFF (E4 B8 80 .. E9 BF BF).
		if b >= 0xE4 && b <= 0xE9 && i+2 < n {
			b1, b2 := text[i+1], text[i+2]
			if b2 >= 0x80 && b2 <= 0xBF && b1 <= 0xBF && (b1 >= 0xB8 || (b > 0xE4 && b1 >= 0x80)) {
				inASCII = false
				cjkRunes++
				// Check private profile triggers ('用'=E7 94 A8, '推'=E6 8E A8) and
				// CJK alias triggers ('名'=E5 90 8D, '叫'=E5 8F AB, '号'=E5 8F B7, '称'=E7 A7 B0).
				switch b {
				case 0xE5:
					if (b1 == 0x90 && b2 == 0x8D) || (b1 == 0x8F && (b2 == 0xAB || b2 == 0xB7)) {
						mayDecl = true
					}
				case 0xE6:
					if b1 == 0x8E && b2 == 0xA8 {
						mayPrivate = true
					}
				case 0xE7:
					if b1 == 0x94 && b2 == 0xA8 {
						mayPrivate = true
					} else if b1 == 0xA7 && b2 == 0xB0 {
						mayDecl = true
					}
				}
				i += 3
				continue
			}
		}
		hasComplex = true
		break
	}
	if !hasComplex {
		if cjkRunes > 0 {
			tokenCount += 2*cjkRunes - 1
		}
		if !hasUpperASCII {
			return text, text, false, false, tokenCount, mayPrivate, mayDecl
		}
		buf := make([]byte, n)
		for i := 0; i < n; i++ {
			b := text[i]
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			buf[i] = b
		}
		s := string(buf)
		return s, s, true, false, tokenCount, mayPrivate, mayDecl
	}
	lower = fold(text)
	normal = norm.NFKC.String(lower)
	if normal != lower {
		normal = strings.ToLower(normal)
	}
	if needTokenCount {
		tokenCount = v2CountTokens(normal)
	}
	return lower, normal, lower != text, normal != lower, tokenCount, true, true
}

func (p *v2Parsed) lineRaw(i int) string {
	l := &p.lines[i]
	return p.raw[l.rawOff : l.rawOff+l.rawLen]
}

func (p *v2Parsed) lineText(i int) string {
	l := &p.lines[i]
	return p.raw[l.textOff : l.textOff+l.textLen]
}

func (p *v2Parsed) lineLower(i int) string {
	l := &p.lines[i]
	if l.flags&v2FlagLowerDiff != 0 {
		return p.lowerBuf[l.lowerOff : l.lowerOff+l.lowerLen]
	}
	return p.raw[l.textOff : l.textOff+l.textLen]
}

func (p *v2Parsed) lineNormal(i int) string {
	l := &p.lines[i]
	if l.flags&v2FlagNormDiff != 0 {
		return p.normBuf[l.normOff : l.normOff+l.normLen]
	}
	return p.lineLower(i)
}

func (p *v2Parsed) linePrivate(i int) bool {
	return p.lines[i].flags&v2FlagPrivate != 0
}

func (p *v2Parsed) lineAliases(i int) []v2Pair {
	if p.lines[i].flags&v2FlagHasAliases == 0 {
		return nil
	}
	return p.lineAliasMap[uint32(i)]
}

func (p *v2Parsed) parse(rel string) bool {
	p.readNames(rel)
	p.isJSON = strings.HasSuffix(rel, ".json")
	switch path.Base(rel) {
	case "summary.md", "minutes.md", "recap.md":
		p.baseField = v2LexSummary
	default:
		p.baseField = v2LexBody
	}
	var lowerB, normB strings.Builder

	pos := 0
	rawLenTotal := len(p.raw)
	i := 0
	for {
		nl := strings.IndexByte(p.raw[pos:], '\n')
		end := rawLenTotal
		if nl >= 0 {
			end = pos + nl
		}
		lineLen := end - pos
		if lineLen > 64<<10 {
			return false
		}
		l := &p.lines[i]
		l.rawOff = uint32(pos)
		l.rawLen = uint32(lineLen)

		// Trim whitespace with fast ASCII boundary scan.
		ts, te := pos, end
		for ts < te && p.raw[ts] < utf8.RuneSelf && v2IsASCIISpace(p.raw[ts]) {
			ts++
		}
		for te > ts && p.raw[te-1] < utf8.RuneSelf && v2IsASCIISpace(p.raw[te-1]) {
			te--
		}
		if ts < te && (p.raw[ts] >= utf8.RuneSelf || p.raw[te-1] >= utf8.RuneSelf) {
			trimmed := strings.TrimSpace(p.raw[ts:te])
			if len(trimmed) != te-ts {
				if len(trimmed) == 0 {
					ts, te = pos, pos
				} else {
					delta := strings.Index(p.raw[ts:te], trimmed)
					ts += delta
					te = ts + len(trimmed)
				}
			}
		}
		l.textOff = uint32(ts)
		l.textLen = uint32(te - ts)

		if ts < te {
			text := p.raw[ts:te]
			isJSONLine := p.isJSON && (text[0] == '{' || text[0] == '"')
			lower, normal, lowerDiff, normDiff, tokenCount, mayPrivate, mayDecl := v2ParseFastLine(text, !isJSONLine)
			if lowerDiff {
				if lowerB.Len() > 0 {
					lowerB.WriteByte('\n')
				}
				l.lowerOff = uint32(lowerB.Len())
				l.lowerLen = uint32(len(lower))
				lowerB.WriteString(lower)
				l.flags |= v2FlagLowerDiff
			}
			if normDiff {
				if normB.Len() > 0 {
					normB.WriteByte('\n')
				}
				l.normOff = uint32(normB.Len())
				l.normLen = uint32(len(normal))
				normB.WriteString(normal)
				l.flags |= v2FlagNormDiff
			}

			if mayPrivate && PrivateProfileLine(p.raw[pos:end]) {
				l.flags |= v2FlagPrivate
				if p.private == nil {
					p.private = make([]bool, len(p.lines))
				}
				p.private[i] = true
			} else if mayDecl {
				if pairs := v2Declarations(normal); len(pairs) > 0 {
					if p.lineAliasMap == nil {
						p.lineAliasMap = make(map[uint32][]v2Pair)
					}
					p.lineAliasMap[uint32(i)] = pairs
					l.flags |= v2FlagHasAliases
				}
			}

			if p.isJSON && (normal[0] == '{' || normal[0] == '"') {
				var counts [v2LexFieldCount]int
				v2ForEachFieldToken(rel, p.isJSON, p.baseField, normal, func(field int, _ string) {
					counts[field]++
				})
				for f, c := range counts {
					l.lengths[f] = uint16(c)
					p.tokens += c
				}
			} else {
				field := int(p.baseField)
				if normal[0] == '#' && strings.HasPrefix(strings.TrimLeft(normal, "#"), " ") {
					field = v2LexTitle
				}
				if isJSONLine {
					tokenCount = v2CountTokens(normal)
				}
				l.lengths[field] = uint16(tokenCount)
				p.tokens += tokenCount
			}
			if p.tokens > v2MaxTokens {
				return false
			}
		}

		i++
		if nl < 0 {
			break
		}
		pos = end + 1
	}
	if lowerB.Len() > 0 {
		p.lowerBuf = lowerB.String()
	}
	if normB.Len() > 0 {
		p.normBuf = normB.String()
	}
	p.hasAliases = len(p.aliases) > 0 || len(p.lineAliasMap) > 0
	p.memBytes = int64(len(p.raw)) + int64(len(p.lowerBuf)) + int64(len(p.normBuf)) + int64(len(p.lines))*40 + int64(len(p.private))
	return true
}

// Both retrievers share one deterministic, deduplicated query.
type v2Query struct {
	normal string
	terms  []string
}

func prepareV2Query(raw string) v2Query {
	normal := v2Normalize(raw)
	terms := v2LexTokens(nil, normal, false)
	slices.Sort(terms)
	return v2Query{normal, slices.Compact(terms)}
}

// v2ForEachToken visits every lexical token of s without allocating intermediate slices.
// Index individual CJK characters as well when index is true, so a one-character query
// can find a compound without broadening every multi-character query.
func v2ForEachToken(s string, index bool, fn func(tok string)) {
	start := -1
	wide := false
	flush := func(end int) {
		if start < 0 {
			return
		}
		if wide {
			run := s[start:end]
			prev := 0
			for i, r := range run {
				next := i + utf8.RuneLen(r)
				if index || (i == 0 && next == len(run)) {
					fn(run[i:next])
				}
				if i > 0 {
					fn(run[prev:next])
				}
				prev = i
			}
		} else {
			fn(s[start:end])
		}
		start = -1
	}
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			if !v2ASCIIAlnum[b] {
				if start >= 0 {
					flush(i)
				}
				i++
				continue
			}
			if start >= 0 && wide {
				flush(i)
			}
			if start < 0 {
				start, wide = i, false
			}
			i++
			continue
		}
		// Fast path for CJK Unified Ideographs U+4E00..U+9FFF (always 3-byte Han letters).
		if b >= 0xE4 && b <= 0xE9 && i+2 < len(s) {
			b1, b2 := s[i+1], s[i+2]
			if b2 >= 0x80 && b2 <= 0xBF && b1 <= 0xBF && (b1 >= 0xB8 || (b > 0xE4 && b1 >= 0x80)) {
				if start >= 0 && !wide {
					flush(i)
				}
				if start < 0 {
					start, wide = i, true
				}
				i += 3
				continue
			}
		}
		r, sz := utf8.DecodeRuneInString(s[i:])
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) {
			if start >= 0 {
				flush(i)
			}
			i += sz
			continue
		}
		cjk := unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
		if start >= 0 && cjk != wide {
			flush(i)
		}
		if start < 0 {
			start, wide = i, cjk
		}
		i += sz
	}
	flush(len(s))
}

// v2CountTokens returns the exact number of tokens v2ForEachToken(..., true, ...) would emit.
func v2CountTokens(s string) int {
	count := 0
	inASCII := false
	cjkRunes := 0
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			if cjkRunes > 0 {
				count += 2*cjkRunes - 1
				cjkRunes = 0
			}
			if v2ASCIIAlnum[b] {
				if !inASCII {
					count++
					inASCII = true
				}
			} else {
				inASCII = false
			}
			i++
			continue
		}
		// Fast check for CJK Unified Ideographs U+4E00..U+9FFF (all are unicode.Han letters).
		if b >= 0xE4 && b <= 0xE9 && i+2 < len(s) {
			b1, b2 := s[i+1], s[i+2]
			if b2 >= 0x80 && b2 <= 0xBF && b1 <= 0xBF && (b1 >= 0xB8 || (b > 0xE4 && b1 >= 0x80)) {
				inASCII = false
				cjkRunes++
				i += 3
				continue
			}
		}
		r, sz := utf8.DecodeRuneInString(s[i:])
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) {
			inASCII = false
			if cjkRunes > 0 {
				count += 2*cjkRunes - 1
				cjkRunes = 0
			}
			i += sz
			continue
		}
		if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) {
			inASCII = false
			cjkRunes++
		} else {
			if cjkRunes > 0 {
				count += 2*cjkRunes - 1
				cjkRunes = 0
			}
			if !inASCII {
				count++
				inASCII = true
			}
		}
		i += sz
	}
	if cjkRunes > 0 {
		count += 2*cjkRunes - 1
	}
	return count
}

func v2LexTokens(dst []string, s string, index bool) []string {
	v2ForEachToken(s, index, func(tok string) {
		dst = append(dst, tok)
	})
	return dst
}

const (
	v2LexBody = iota
	v2LexSummary
	v2LexTitle
	v2LexFieldCount
)

// v2ForEachFieldToken visits every (field, token) pair of a normalized line.
// Both indented metadata (one key per line) and compact objects occur in the KB.
func v2ForEachFieldToken(rel string, isJSON bool, baseField uint8, line string, fn func(field int, tok string)) {
	if line == "" {
		return
	}
	if isJSON && (line[0] == '{' || line[0] == '"') {
		object := strings.TrimSuffix(line, ",")
		if object[0] == '"' {
			object = "{" + object + "}"
		}
		var values map[string]json.RawMessage
		if json.Unmarshal([]byte(object), &values) == nil {
			for key, raw := range values {
				field := v2LexBody
				var value string
				if len(raw) > 0 && raw[0] == '"' && json.Unmarshal(raw, &value) == nil {
					switch key {
					case "title", "name":
						field = v2LexTitle
					case "summary", "minutes", "one_line":
						field = v2LexSummary
					}
				} else {
					value = string(raw)
				}
				v2ForEachToken(v2Normalize(value), true, func(tok string) {
					fn(field, tok)
				})
			}
			return
		}
	}
	field := int(baseField)
	if line[0] == '#' && strings.HasPrefix(strings.TrimLeft(line, "#"), " ") {
		field = v2LexTitle
	}
	v2ForEachToken(line, true, func(tok string) {
		fn(field, tok)
	})
}

// Keep both adjustments small. Old and undated material remains searchable,
// and a timestamp in the future gets at most the boost of a fresh row.
func v2LexBoost(rel string, at, now time.Time) float64 {
	kind, _, _ := strings.Cut(rel, "/")
	// A curated source gets one step, a fresh date up to two.
	const step = 0.075
	boost := 1.0
	switch kind {
	case "docs", "projects", "meetings":
		boost += step
	}
	if !at.IsZero() {
		days := max(0, now.Sub(at).Hours()/24)
		boost += 2 * step / (1 + days/30)
	}
	return boost
}

const (
	v2LexShards           = 8
	v2PostingMulti        = uint16(0xC000)
	v2PostingTFMask       = uint16(0x3FFF)
	v2PostingMaxFast      = uint16(0x3FFF)
	v2PostingMultiOverIdx = uint16(0x3FFF)
)

// v2CompactPosting packs row ID and field TF into 4 pointer-free bytes.
// When fieldAndTF < 0xC000, top 2 bits are field (0..2) and low 14 bits are tf (1..16383).
// When fieldAndTF >= 0xC000, low 14 bits index into shard.multi (or multiOverflow if 0x3FFF).
type v2CompactPosting struct {
	row        uint16
	fieldAndTF uint16
}

type v2MultiTF struct {
	tf [v2LexFieldCount]uint16
}

type v2MultiKey struct {
	term string
	row  uint16
}

// v2LexSpan references a posting list in shard.pool.
// When len == 1, off directly holds the packed uint32(row)<<16 | uint32(fieldAndTF).
type v2LexSpan struct {
	off uint32
	len uint32
}

type v2LexShard struct {
	postings      map[string]v2LexSpan
	pool          []v2CompactPosting
	multi         []v2MultiTF
	multiOverflow map[v2MultiKey]v2MultiTF // allocated only if a shard exceeds 0x3FFE multi-field postings
}

// Field statistics and document frequencies belong to the visible view.
// Store counts, then normalize only the lists the query actually visits.
type v2Lex struct {
	snap         *v2Snapshot
	shards       [v2LexShards]v2LexShard
	count, total [v2LexFieldCount]int
	memBytes     int64
}

func v2ShardHash(s string) int {
	var h uint32 = 2166136261
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= 16777619
	}
	return int(h & (v2LexShards - 1))
}

func v2PackPosting(p v2CompactPosting) uint32 {
	return uint32(p.row)<<16 | uint32(p.fieldAndTF)
}

func v2UnpackPosting(u uint32) v2CompactPosting {
	return v2CompactPosting{row: uint16(u >> 16), fieldAndTF: uint16(u)}
}

func (sh *v2LexShard) postingTF(term string, p v2CompactPosting) [v2LexFieldCount]uint16 {
	if p.fieldAndTF < v2PostingMulti {
		var out [v2LexFieldCount]uint16
		out[p.fieldAndTF>>14] = p.fieldAndTF & v2PostingTFMask
		return out
	}
	idx := p.fieldAndTF & v2PostingTFMask
	if idx == v2PostingMultiOverIdx {
		return sh.multiOverflow[v2MultiKey{term: term, row: p.row}].tf
	}
	return sh.multi[idx].tf
}

func (sh *v2LexShard) forEach(sp v2LexSpan, fn func(p v2CompactPosting)) {
	if sp.len == 1 {
		fn(v2UnpackPosting(sp.off))
		return
	}
	for _, p := range sh.pool[sp.off : sp.off+sp.len] {
		fn(p)
	}
}

func (lex *v2Lex) lookup(term string) (*v2LexShard, v2LexSpan, bool) {
	sh := &lex.shards[v2ShardHash(term)]
	sp, ok := sh.postings[term]
	return sh, sp, ok
}

type v2BuildSlot struct {
	first uint32
	head  int32 // <0 means single posting stored inline in first; >=0 indexes w.extra[s][head]
}

type v2BuildWorker struct {
	local         [v2LexShards]map[string]v2BuildSlot
	extra         [v2LexShards][][]v2CompactPosting
	multi         [v2LexShards][]v2MultiTF
	multiOverflow [v2LexShards]map[v2MultiKey]v2MultiTF
	count         [v2LexFieldCount]int
	total         [v2LexFieldCount]int
}

func (w *v2BuildWorker) add(s int, term string, row uint16, field int) {
	m := w.local[s]
	if m == nil {
		m = make(map[string]v2BuildSlot, 256)
		w.local[s] = m
	}
	bump := func(p *v2CompactPosting) {
		if p.fieldAndTF < v2PostingMulti {
			f := int(p.fieldAndTF >> 14)
			tf := p.fieldAndTF & v2PostingTFMask
			if f == field && tf < v2PostingMaxFast {
				p.fieldAndTF++
				return
			}
			var mt v2MultiTF
			mt.tf[f] = tf
			if mt.tf[field] < math.MaxUint16 {
				mt.tf[field]++
			}
			idx := len(w.multi[s])
			if idx < int(v2PostingMultiOverIdx) {
				w.multi[s] = append(w.multi[s], mt)
				p.fieldAndTF = v2PostingMulti | uint16(idx)
				return
			}
			if w.multiOverflow[s] == nil {
				w.multiOverflow[s] = make(map[v2MultiKey]v2MultiTF)
			}
			w.multiOverflow[s][v2MultiKey{term: term, row: row}] = mt
			p.fieldAndTF = v2PostingMulti | v2PostingMultiOverIdx
			return
		}
		idx := p.fieldAndTF & v2PostingTFMask
		if idx == v2PostingMultiOverIdx {
			key := v2MultiKey{term: term, row: row}
			mt := w.multiOverflow[s][key]
			if mt.tf[field] < math.MaxUint16 {
				mt.tf[field]++
			}
			w.multiOverflow[s][key] = mt
			return
		}
		tf := &w.multi[s][idx].tf[field]
		if *tf < math.MaxUint16 {
			*tf++
		}
	}
	slot, exists := m[term]
	if !exists {
		p := v2CompactPosting{row: row, fieldAndTF: uint16(field)<<14 | 1}
		m[term] = v2BuildSlot{first: v2PackPosting(p), head: -1}
		return
	}
	if slot.head < 0 {
		p := v2UnpackPosting(slot.first)
		if p.row == row {
			bump(&p)
			slot.first = v2PackPosting(p)
			m[term] = slot
			return
		}
		head := len(w.extra[s])
		list := make([]v2CompactPosting, 2, 8)
		list[0] = p
		list[1] = v2CompactPosting{row: row, fieldAndTF: uint16(field)<<14 | 1}
		w.extra[s] = append(w.extra[s], list)
		slot.head = int32(head)
		m[term] = slot
		return
	}
	list := w.extra[s][slot.head]
	last := &list[len(list)-1]
	if last.row == row {
		bump(last)
		return
	}
	w.extra[s][slot.head] = append(list, v2CompactPosting{row: row, fieldAndTF: uint16(field)<<14 | 1})
}

func buildV2Lex(snap *v2Snapshot) *v2Lex {
	lex := &v2Lex{snap: snap}
	nRows := len(snap.rows)
	if nRows == 0 {
		return lex
	}
	workers := min(8, runtime.GOMAXPROCS(0))
	if nRows <= 256 {
		workers = 1
	}
	if workers > nRows {
		workers = nRows
	}

	ws := make([]v2BuildWorker, workers)
	chunk := (nRows + workers - 1) / workers
	each(workers, workers, func(wi int) {
		lo := wi * chunk
		hi := min(lo+chunk, nRows)
		if lo >= hi {
			return
		}
		w := &ws[wi]
		for id := lo; id < hi; id++ {
			r := snap.rows[id]
			f := &snap.files[r.fileIdx]
			p := f.parsed
			li := int(r.lineIdx)
			l := &p.lines[li]
			for field, n := range l.lengths {
				if n > 0 {
					w.total[field] += int(n)
					w.count[field]++
				}
			}
			if l.textLen == 0 {
				continue
			}
			normal := p.lineNormal(li)
			rowID := uint16(id)
			if p.isJSON && (normal[0] == '{' || normal[0] == '"') {
				v2ForEachFieldToken(f.rel, true, p.baseField, normal, func(field int, tok string) {
					w.add(v2ShardHash(tok), tok, rowID, field)
				})
			} else {
				field := int(p.baseField)
				if normal[0] == '#' && strings.HasPrefix(strings.TrimLeft(normal, "#"), " ") {
					field = v2LexTitle
				}
				v2ForEachToken(normal, true, func(tok string) {
					w.add(v2ShardHash(tok), tok, rowID, field)
				})
			}
		}
	})

	for wi := range ws {
		for field := range v2LexFieldCount {
			lex.total[field] += ws[wi].total[field]
			lex.count[field] += ws[wi].count[field]
		}
	}

	// Merge each shard independently in parallel while preserving strictly ascending row order.
	mergeWorkers := min(workers, v2LexShards)
	var shardMem [v2LexShards]int64
	each(v2LexShards, mergeWorkers, func(s int) {
		sh := &lex.shards[s]
		multiBase := make([]int, workers)
		totalMulti := 0
		hasOverflow := false
		maxTerms := 0
		for wi := range ws {
			multiBase[wi] = totalMulti
			totalMulti += len(ws[wi].multi[s])
			if len(ws[wi].multiOverflow[s]) > 0 {
				hasOverflow = true
			}
			if n := len(ws[wi].local[s]); n > maxTerms {
				maxTerms = n
			}
		}
		inlineCap := min(totalMulti, int(v2PostingMultiOverIdx))
		if inlineCap > 0 {
			sh.multi = make([]v2MultiTF, 0, inlineCap)
			for wi := range ws {
				if len(sh.multi) >= inlineCap {
					break
				}
				src := ws[wi].multi[s]
				take := min(len(src), inlineCap-len(sh.multi))
				sh.multi = append(sh.multi, src[:take]...)
			}
		}
		if maxTerms == 0 {
			return
		}
		// Estimate unique terms cleanly to reduce map growth.
		estTerms := maxTerms
		if workers > 1 {
			sum := 0
			for wi := range ws {
				sum += len(ws[wi].local[s])
			}
			estTerms = min(sum, maxTerms*workers)
		}
		postings := make(map[string]v2LexSpan, estTerms)
		remap := func(wi int, term string, p v2CompactPosting) v2CompactPosting {
			if p.fieldAndTF < v2PostingMulti {
				return p
			}
			localIdx := p.fieldAndTF & v2PostingTFMask
			if localIdx == v2PostingMultiOverIdx {
				key := v2MultiKey{term: term, row: p.row}
				if sh.multiOverflow == nil {
					sh.multiOverflow = make(map[v2MultiKey]v2MultiTF)
				}
				sh.multiOverflow[key] = ws[wi].multiOverflow[s][key]
				return p
			}
			globalIdx := multiBase[wi] + int(localIdx)
			if globalIdx < int(v2PostingMultiOverIdx) {
				p.fieldAndTF = v2PostingMulti | uint16(globalIdx)
				return p
			}
			if sh.multiOverflow == nil {
				sh.multiOverflow = make(map[v2MultiKey]v2MultiTF)
			}
			sh.multiOverflow[v2MultiKey{term: term, row: p.row}] = ws[wi].multi[s][localIdx]
			p.fieldAndTF = v2PostingMulti | v2PostingMultiOverIdx
			return p
		}
		for wi := range ws {
			for term, slot := range ws[wi].local[s] {
				sp := postings[term]
				if slot.head < 0 {
					if sp.len == 0 {
						p := remap(wi, term, v2UnpackPosting(slot.first))
						postings[term] = v2LexSpan{off: v2PackPosting(p), len: 1}
						continue
					}
					sp.len++
					postings[term] = sp
					continue
				}
				sp.len += uint32(len(ws[wi].extra[s][slot.head]))
				postings[term] = sp
			}
		}
		poolTotal := 0
		for term, sp := range postings {
			if sp.len > 1 {
				sp.off = uint32(poolTotal)
				poolTotal += int(sp.len)
				postings[term] = sp
			}
		}
		if poolTotal > 0 {
			pool := make([]v2CompactPosting, poolTotal)
			for wi := range ws {
				fastCopy := multiBase[wi] == 0 && !hasOverflow && totalMulti <= int(v2PostingMultiOverIdx)
				for term, slot := range ws[wi].local[s] {
					sp := postings[term]
					if sp.len == 1 {
						continue
					}
					off := sp.off
					if slot.head < 0 {
						pool[off] = remap(wi, term, v2UnpackPosting(slot.first))
						sp.off = off + 1
					} else {
						src := ws[wi].extra[s][slot.head]
						if fastCopy {
							copy(pool[off:], src)
						} else {
							for j, p := range src {
								pool[off+uint32(j)] = remap(wi, term, p)
							}
						}
						sp.off = off + uint32(len(src))
					}
					postings[term] = sp
				}
			}
			for term, sp := range postings {
				if sp.len > 1 {
					sp.off -= sp.len
					postings[term] = sp
				}
			}
			sh.pool = pool
		}
		sh.postings = postings
		// Conservative byte estimate: map buckets (~40B/entry) + pool (4B/entry) + multi (6B/entry) + overflow (~48B/entry).
		shardMem[s] = int64(len(postings))*40 + int64(len(sh.pool))*4 + int64(len(sh.multi))*6 + int64(len(sh.multiOverflow))*48
	})
	for _, b := range shardMem {
		lex.memBytes += b
	}
	return lex
}

func (lex *v2Lex) scores(terms []string, minMatches int) []v2Rank {
	return lex.scoresFiltered(terms, minMatches, nil, nil)
}

// scoresForExact computes exact BM25 restricted to exact matching rows.
func (lex *v2Lex) scoresForExact(terms []string, exact []int) []v2Rank {
	if len(exact) == 0 || len(terms) == 0 {
		return nil
	}
	if len(exact) < 64 {
		allowedMap := make(map[uint16]struct{}, len(exact))
		for _, id := range exact {
			allowedMap[uint16(id)] = struct{}{}
		}
		return lex.scoresFiltered(terms, 1, nil, allowedMap)
	}
	bits := make([]uint64, (len(lex.snap.rows)+63)/64)
	for _, id := range exact {
		bits[id>>6] |= 1 << (id & 63)
	}
	return lex.scoresFiltered(terms, 1, bits, nil)
}

func (lex *v2Lex) scoresFiltered(terms []string, minMatches int, allowBits []uint64, allowMap map[uint16]struct{}) []v2Rank {
	const k1, b = 1.2, 0.65
	nRows := len(lex.snap.rows)
	if nRows == 0 || len(terms) == 0 {
		return nil
	}
	upper := 0
	for _, term := range terms {
		if _, sp, ok := lex.lookup(term); ok {
			upper += int(sp.len)
		}
	}
	if upper == 0 {
		return nil
	}
	if allowMap != nil && len(allowMap) < upper {
		upper = len(allowMap)
	}
	var dense []int32
	var sparse map[uint16]int
	if upper >= nRows/8 && allowMap == nil {
		dense = make([]int32, nRows)
	} else {
		sparse = make(map[uint16]int, min(upper, nRows))
	}
	hits := make([]v2Rank, 0, min(upper, nRows))
	var matches []int
	if minMatches > 1 {
		matches = make([]int, 0, cap(hits))
	}
	var invAvg [v2LexFieldCount]float64
	for field := range v2LexFieldCount {
		if lex.total[field] > 0 {
			invAvg[field] = float64(lex.count[field]) / float64(lex.total[field])
		}
	}
	rows := lex.snap.rows
	files := lex.snap.files
	for _, term := range terms {
		sh, sp, ok := lex.lookup(term)
		if !ok {
			continue
		}
		df := int(sp.len)
		idf := math.Log1p((float64(nRows-df) + 0.5) / (float64(df) + 0.5))
		scorePosting := func(p v2CompactPosting) {
			if allowBits != nil && allowBits[p.row>>6]&(1<<(p.row&63)) == 0 {
				return
			}
			if allowMap != nil {
				if _, ok := allowMap[p.row]; !ok {
					return
				}
			}
			r := rows[p.row]
			l := &files[r.fileIdx].parsed.lines[r.lineIdx]
			var tf float64
			if p.fieldAndTF < v2PostingMulti {
				field := int(p.fieldAndTF >> 14)
				n := int(p.fieldAndTF & v2PostingTFMask)
				relative := float64(l.lengths[field]) * invAvg[field]
				tf = float64(n<<field) / (1 - b + b*max(0.5, relative))
			} else {
				tfArr := sh.postingTF(term, p)
				for field, n := range tfArr {
					if n == 0 {
						continue
					}
					relative := float64(l.lengths[field]) * invAvg[field]
					// Keep the existing 1:2:4 body, summary and title priorities.
					tf += float64(int(n)<<field) / (1 - b + b*max(0.5, relative))
				}
			}
			var pos int
			if dense != nil {
				pos = int(dense[p.row])
			} else {
				pos = sparse[p.row]
			}
			if pos == 0 {
				hits = append(hits, v2Rank{id: int(p.row)})
				pos = len(hits)
				if dense != nil {
					dense[p.row] = int32(pos)
				} else {
					sparse[p.row] = pos
				}
				if minMatches > 1 {
					matches = append(matches, 0)
				}
			}
			hits[pos-1].score += idf * (k1 + 1) * tf / (k1 + tf)
			if minMatches > 1 {
				matches[pos-1]++
			}
		}
		sh.forEach(sp, scorePosting)
	}
	now := time.Now()
	fileBoost := make([]float64, len(files))
	for i := range files {
		fileBoost[i] = v2LexBoost(files[i].rel, files[i].at, now)
	}
	kept := hits[:0]
	for i, h := range hits {
		if minMatches > 1 && matches[i] < minMatches {
			continue
		}
		h.score *= fileBoost[rows[h.id].fileIdx]
		kept = append(kept, h)
	}
	hits = kept
	sortV2(hits)
	return hits
}
