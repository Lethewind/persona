package voice

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/voice/internal/lazyre"
)

// Streaming sentence chunker for the TTS bridge (issue #17843).
//
// Accumulates streamed text deltas from a realtime model and emits plain-text pieces for
// speech synthesis. The first piece of a turn cuts early at a weak pause once it holds
// about 6 CJK characters or a few English words (minimizing time-to-first-audio). Later
// pieces cut at sentence ends and newlines, growing: the second holds at least secondMinUnits
// before a sentence end cuts it, later ones laterMinUnits, so a speech endpoint that charges a
// fixed cost per request (and may synthesize slower than real time) gets fewer, longer pieces once
// the first audio is on its way. An upper length bound splits cleanly at the last sentence end,
// else on a weak pause, word boundary, or character boundary, never inside a word or number.
// Decimals, numeric punctuation, common abbreviations, and URLs are not split, and light Markdown
// cleanup keeps syntax characters from being read aloud.
//
// For an endpoint that answers whole pieces (whole: nothing plays until a piece is synthesized in
// full, so the first piece's length is the wait before the first sound), the first piece is
// smaller, cut at the first weak pause after about 4 CJK characters or 2 words and at most about
// 10 CJK characters or 5 words, and the second grows from it, to about 1.5 times its weight but
// never under about 8 CJK characters, so the endpoint ramps up without the first audio waiting on
// a long piece. An endpoint that streams audio within a piece keeps the shape above.

// ttsChunkerConfig tunes streaming text-to-sentence boundaries.
// Speech units count 1 per CJK character and 2 per non-CJK word so Chinese and English
// thresholds scale consistently.
type ttsChunkerConfig struct {
	// firstWeakMinUnits is the minimum speech weight before a weak pause (，,；;：:、—)
	// flushes the first piece of a turn (default 6: ~6 CJK chars or 3 English words).
	firstWeakMinUnits int
	// firstMaxUnits is the upper speech-weight bound for the first piece without punctuation.
	firstMaxUnits int
	// firstMaxRunes is the hard rune cap for the first piece (handles unspaced non-CJK runs).
	firstMaxRunes int
	// maxUnits is the upper speech-weight bound for the second piece without a sentence end.
	maxUnits int
	// secondMinUnits is the speech weight the second piece reaches before a sentence end cuts it.
	secondMinUnits int
	// laterMinUnits is the speech weight later pieces reach before a sentence end cuts them.
	laterMinUnits int
	// laterMaxUnits is the upper speech-weight bound for the third piece on.
	laterMaxUnits int
	// maxRunes is the hard rune cap for subsequent pieces.
	maxRunes int

	// For an endpoint that answers whole pieces (ttsChunker.whole):
	// wholeFirstWeakMinUnits is the speech weight before a weak pause cuts the first piece (default 4).
	wholeFirstWeakMinUnits int
	// wholeFirstMaxUnits is the most speech weight the first piece holds without a pause (default 10:
	// 10 CJK characters or 5 words); the piece ends before the character or word that would pass it.
	wholeFirstMaxUnits int
	// wholeSecondPercent is the second piece's weight, in percent of the first's, before a sentence end
	// or weak pause cuts it (default 150).
	wholeSecondPercent int
	// wholeSecondMinUnits is the least weight the second piece reaches before a sentence end or weak
	// pause cuts it (default 8), so a very short first piece ("OK.", a heading) is not followed by a
	// fragment that costs a request of its own and leaves the third piece to carry the rest.
	wholeSecondMinUnits int
}

const (
	ttsChunkerHardBytes         = 2048 // safety cap for malformed/unclosed Markdown links or huge tokens
	ttsMaxPendingLinkLabelBytes = 256  // max unclosed "[..." bytes held while waiting for "]("
)

func defaultTTSChunkerConfig() ttsChunkerConfig {
	return ttsChunkerConfig{
		firstWeakMinUnits: 6,
		firstMaxUnits:     24,
		firstMaxRunes:     120,
		maxUnits:          60,
		secondMinUnits:    12,
		laterMinUnits:     30,
		laterMaxUnits:     90,
		maxRunes:          240,

		wholeFirstWeakMinUnits: 4,
		wholeFirstMaxUnits:     10,
		wholeSecondPercent:     150,
		wholeSecondMinUnits:    8,
	}
}

func (c ttsChunkerConfig) normalized() ttsChunkerConfig {
	def := defaultTTSChunkerConfig()
	if c.firstWeakMinUnits <= 0 {
		c.firstWeakMinUnits = def.firstWeakMinUnits
	}
	if c.firstMaxUnits <= 0 {
		c.firstMaxUnits = def.firstMaxUnits
	}
	if c.firstMaxRunes <= 0 {
		c.firstMaxRunes = def.firstMaxRunes
	}
	if c.maxUnits <= 0 {
		c.maxUnits = def.maxUnits
	}
	if c.maxRunes <= 0 {
		c.maxRunes = def.maxRunes
	}
	if c.secondMinUnits <= 0 {
		c.secondMinUnits = def.secondMinUnits
	}
	if c.laterMinUnits <= 0 {
		c.laterMinUnits = def.laterMinUnits
	}
	if c.laterMaxUnits <= 0 {
		c.laterMaxUnits = max(def.laterMaxUnits, c.maxUnits)
	}
	if c.wholeFirstWeakMinUnits <= 0 {
		c.wholeFirstWeakMinUnits = def.wholeFirstWeakMinUnits
	}
	if c.wholeFirstMaxUnits <= 0 {
		c.wholeFirstMaxUnits = def.wholeFirstMaxUnits
	}
	if c.wholeSecondPercent <= 0 {
		c.wholeSecondPercent = def.wholeSecondPercent
	}
	if c.wholeSecondMinUnits <= 0 {
		c.wholeSecondMinUnits = def.wholeSecondMinUnits
	}
	return c
}

// ttsChunker accumulates streamed text deltas and emits speakable sentences.
// Not safe for concurrent use; callers (ttsBridge) serialize calls under a lock.
type ttsChunker struct {
	cfg        ttsChunkerConfig
	whole      bool // the endpoint answers whole pieces: a smaller first piece, a second grown from it
	buf        strings.Builder
	emitted    int
	firstUnits int  // speech weight of the turn's first piece
	lineStart  bool // whether the start of buf begins a new line
}

func newTTSChunker(cfg ttsChunkerConfig) *ttsChunker {
	return &ttsChunker{cfg: cfg.normalized(), lineStart: true}
}

// Push appends delta and returns zero or more speakable pieces ready for synthesis.
func (c *ttsChunker) Push(delta string) []string {
	if delta == "" {
		return nil
	}
	delta = strings.ReplaceAll(delta, "\r\n", "\n")
	delta = strings.ReplaceAll(delta, "\r", "\n")
	c.buf.WriteString(delta)
	return c.drain(false)
}

// Flush emits any remaining buffered speakable text at the end of a turn.
func (c *ttsChunker) Flush() []string {
	return c.drain(true)
}

// Reset discards buffered text and restarts first-clause detection for a new turn.
func (c *ttsChunker) Reset() {
	c.buf.Reset()
	c.emitted = 0
	c.firstUnits = 0
	c.lineStart = true
}

func (c *ttsChunker) drain(eof bool) []string {
	var out []string
	for {
		s := c.buf.String()
		if s == "" {
			break
		}
		if strings.TrimSpace(s) == "" {
			if eof {
				c.buf.Reset()
				c.lineStart = true
			}
			break
		}
		cut := c.findCut(s, eof)
		if cut <= 0 {
			break
		}
		rawPiece := s[:cut]
		rest := s[cut:]
		c.lineStart = strings.HasSuffix(rawPiece, "\n")
		piece := cleanTTSMarkdown(rawPiece)
		c.buf.Reset()
		c.buf.WriteString(rest)
		if piece != "" {
			if c.emitted == 0 {
				c.firstUnits = ttsSpeechUnits(piece)
			}
			out = append(out, piece)
			c.emitted++
		}
	}
	return out
}

func (c *ttsChunker) findCut(s string, eof bool) int {
	if eof {
		return len(s)
	}
	first := c.emitted == 0
	firstWeakMin, firstMaxUnits := c.cfg.firstWeakMinUnits, c.cfg.firstMaxUnits
	if c.whole {
		firstWeakMin, firstMaxUnits = c.cfg.wholeFirstWeakMinUnits, c.cfg.wholeFirstMaxUnits
	}
	minUnits, maxUnits := 0, c.cfg.maxUnits
	// secondWeak: the second piece for an endpoint that answers whole pieces also ends at a weak pause
	// once it has grown to its share of the first, so it stays near that size.
	secondWeak := false
	switch {
	case c.emitted == 1 && c.whole:
		grown := (c.firstUnits*c.cfg.wholeSecondPercent + 99) / 100
		minUnits = min(maxUnits, max(c.cfg.wholeSecondMinUnits, grown))
		secondWeak = true
	case c.emitted == 1:
		minUnits = c.cfg.secondMinUnits
	case c.emitted > 1:
		minUnits, maxUnits = c.cfg.laterMinUnits, c.cfg.laterMaxUnits
	}
	lastStrong := -1
	units := 0
	runes := 0
	inWord := false
	wordStart := 0 // byte index where the current word began (while inWord)
	inLinkTarget := false
	linkLabelEnd := -1
	urlEnd := -1
	lastSpace := -1
	lastWeak := -1
	atLineStart := c.lineStart
	lineStartIdx := 0

	// hardCut is where a piece that outgrew its bound without a pause ends at the rune s[i:next]. It is
	// never inside a word or number (glued ones such as "foo_bar", "2026/12/11" or "me@example.com" included),
	// never between a word and the symbols stuck to it (an opening bracket or quote, "$" or "#" before
	// it; a closing bracket or quote or "%" after it) and never inside an emoji sequence. A word in
	// progress ends the piece before it (before its glued run, or, when that run starts the piece,
	// between two of its words); else the piece ends before the rune with before set (it then holds at
	// most its bound), or after it, once what follows the rune has arrived (0: not yet). Only a single
	// word longer than the rune cap is cut inside.
	hardCut := func(i, next int, before bool) int {
		cut := forwardOverTrailing(s, next)
		switch {
		case inWord:
			if c := backOverLeading(s, gluedWordStart(s, wordStart)); c > 0 {
				cut = c
			} else if c := backOverLeading(s, wordStart); c > 0 {
				cut = c // the glued run starts the piece: end it between two of its words, not inside one
			}
		case before && i > 0:
			if c := backOverLeading(s, i); c > 0 {
				cut = c
			}
		}
		if cut = graphemeEnd(s, cut); cut >= len(s) {
			return 0 // a closing bracket or a joined emoji may still come with the next delta
		}
		return cut
	}

	for i := 0; i < len(s); {
		r, sz := utf8.DecodeRuneInString(s[i:])
		next := i + sz
		runes++

		if r == '\n' {
			inWord = false
			inLinkTarget = false
			linkLabelEnd = -1
			urlEnd = -1
			atLineStart = true
			lineStartIdx = next
			return next
		}

		// Track Markdown link targets "](...)" so URLs/paths inside them never cause splits
		// or inflate speech weight.
		if inLinkTarget {
			if r == ')' {
				inLinkTarget = false
			}
			if next >= ttsChunkerHardBytes {
				return next
			}
			i = next
			continue
		}
		if r == ']' && next < len(s) && s[next] == '(' {
			inWord = false
			linkLabelEnd = -1
			inLinkTarget = true
			i = next + 1
			runes++
			continue
		}
		if r == '[' && i > linkLabelEnd {
			if end, ok := scanLinkLabelClose(s, i); ok {
				linkLabelEnd = end
			}
		}
		inLinkLabel := i <= linkLabelEnd

		// Track bare URLs (http://, https://, ftp://, www.) so colons, dots, and query marks
		// inside a URL never split the sentence.
		if !inLinkLabel && i >= urlEnd && isURLStart(s, i) {
			urlEnd = scanURLEnd(s, i)
			// Count a bare URL as one word for weight tracking.
			units += 2
			inWord = false
			atLineStart = false
		}
		if i < urlEnd {
			// If a URL reaches the very end of the current buffer, wait for whitespace or EOF
			// unless the safety byte cap is exceeded.
			if urlEnd == len(s) && next >= ttsChunkerHardBytes {
				return next
			}
			i = next
			continue
		}

		// Skip leading Markdown ordered/unordered list markers ("- ", "1. ", "12) ") for speech
		// weight and sentence-end detection.
		if atLineStart && !unicode.IsSpace(r) {
			if end := matchListMarkerPrefix(s, lineStartIdx); end > i {
				for p := i; p < end; {
					_, psz := utf8.DecodeRuneInString(s[p:])
					p += psz
					if p > next {
						runes++
					}
				}
				atLineStart = false
				i = end
				continue
			}
			atLineStart = false
		}

		// Update speech weight: 1 per CJK rune, 2 per non-CJK alphanumeric word.
		switch {
		case isCJK(r):
			units++
			inWord = false
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if !inWord {
				units += 2
				inWord = true
				wordStart = i
			}
		case (r == '\'' || r == '-' || r == '\u2019' || r == '.' || r == ',' || r == ':') && inWord && next < len(s):
			nr, _ := utf8.DecodeRuneInString(s[next:])
			if !unicode.IsLetter(nr) && !unicode.IsDigit(nr) {
				inWord = false
			}
		default:
			inWord = false
		}

		if inLinkLabel {
			if next >= ttsChunkerHardBytes {
				return next
			}
			i = next
			continue
		}

		if unicode.IsSpace(r) {
			if (!first && units >= 10) || (first && units >= firstWeakMin) {
				lastSpace = next
			}
		}

		if isStrongPunct(r) {
			if shouldSkipDot(s, i, next, lineStartIdx, c.lineStart, i == urlEnd, r) {
				i = next
				continue
			}
			end := consumeClosers(s, next)
			if units >= minUnits {
				return end
			}
			lastStrong = end
			i = next
			continue
		}

		if isWeakPunct(r) {
			if shouldSkipWeakPunct(s, i, next, r) {
				i = next
				continue
			}
			end := consumeClosers(s, next)
			if first && units >= firstWeakMin {
				return end
			}
			if secondWeak && units >= minUnits {
				return end
			}
			if (first && units >= 4) || (!first && units >= 12) {
				lastWeak = end
			}
		}

		if first && (units > firstMaxUnits || runes >= c.cfg.firstMaxRunes) {
			if lastWeak > 0 {
				return lastWeak
			}
			if lastSpace > 0 {
				return lastSpace
			}
			return hardCut(i, next, c.whole)
		}
		if !first && (units > maxUnits || runes >= c.cfg.maxRunes) {
			if lastStrong > 0 {
				return lastStrong
			}
			if lastWeak > 0 {
				return lastWeak
			}
			if lastSpace > 0 {
				return lastSpace
			}
			return hardCut(i, next, false)
		}

		i = next
	}
	return 0
}

// scanLinkLabelClose reports whether '[' at openIdx starts a Markdown link or image label "[...]("
// (or an in-progress streamed prefix of one near the end of s) and returns the inclusive byte index
// through which splits and fallback cut points should be suppressed.
func scanLinkLabelClose(s string, openIdx int) (int, bool) {
	for k := openIdx + 1; k < len(s); k++ {
		switch s[k] {
		case '\n', '[':
			return -1, false
		case ']':
			if k+1 < len(s) {
				if s[k+1] == '(' {
					return k, true
				}
				return -1, false
			}
			return k, true
		}
	}
	if len(s)-openIdx <= ttsMaxPendingLinkLabelBytes {
		return len(s), true
	}
	return -1, false
}

// shouldSkipDot reports whether '.' at index i (ending at next) should not end a sentence:
// decimals (3.14), domains/versions (v1.0, example.com), streamed digit-dot ("3."),
// line-start list markers ("1."), or common abbreviations (Dr., Mr., e.g., U.S.).
func shouldSkipDot(s string, i, next, lineStartIdx int, bufAtLineStart, afterURL bool, r rune) bool {
	if r != '.' {
		return false
	}
	// Followed by digit or letter: decimal (3.14), version (v1.0), domain (a.com), acronym (e.g.).
	if next < len(s) {
		nr, _ := utf8.DecodeRuneInString(s[next:])
		if unicode.IsDigit(nr) || unicode.IsLetter(nr) {
			return true
		}
	}
	// Preceded by a digit at the end of the current buffer: could be a streamed decimal ("3." + "14")
	// or a streamed ordered list marker ("1." + " item").
	if i > 0 {
		pr, _ := utf8.DecodeLastRuneInString(s[:i])
		if unicode.IsDigit(pr) && next == len(s) {
			return true
		}
	}
	// Ordered list marker at start of a real line ("1. ", "12. ").
	if (lineStartIdx > 0 || bufAtLineStart) && isLineStartListDot(s, lineStartIdx, i) {
		return true
	}
	// Common abbreviations and single-letter initials (Dr., Mr., e.g., U.S., J.),
	// except when the dot directly closes a URL token.
	if !afterURL && isAbbreviationBeforeDot(s, i) {
		return true
	}
	return false
}

// shouldSkipWeakPunct skips ',' or ':' inside numbers/times (1,000, 14:30), ':' before "//", and
// the ':' of a streamed URL scheme that has not reached "//" yet ("https:" or "https:/" at the end).
func shouldSkipWeakPunct(s string, i, next int, r rune) bool {
	if r == ':' && strings.HasPrefix(s[next:], "//") {
		return true
	}
	if r == ':' && (next == len(s) || s[next:] == "/") && isURLSchemeColon(s, i) {
		return true
	}
	if r != ',' && r != ':' {
		return false
	}
	if i == 0 {
		return false
	}
	pr, _ := utf8.DecodeLastRuneInString(s[:i])
	if !unicode.IsDigit(pr) {
		return false
	}
	if next == len(s) {
		// Wait one delta so streamed "1," + "000" or "14:" + "30" is not split.
		return true
	}
	nr, _ := utf8.DecodeRuneInString(s[next:])
	return unicode.IsDigit(nr)
}

// isURLSchemeColon reports whether the ':' at i ends a URL scheme ("http", "https" or "ftp", in any
// case, not the end of a longer word), so a streamed "https:" or "https:/" may still become a URL.
func isURLSchemeColon(s string, i int) bool {
	for _, scheme := range []string{"https", "http", "ftp"} {
		start := i - len(scheme)
		if start < 0 || !strings.EqualFold(s[start:i], scheme) {
			continue
		}
		if start == 0 {
			return true
		}
		pr, _ := utf8.DecodeLastRuneInString(s[:start])
		return !isASCIILetterOrDigit(pr)
	}
	return false
}

func isASCIILetterOrDigit(r rune) bool {
	return r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r))
}

// isWordRune is a rune of a non-CJK word or number.
func isWordRune(r rune) bool { return (unicode.IsLetter(r) || unicode.IsDigit(r)) && !isCJK(r) }

// gluedWordStart is where the word starting at start begins when the words before it are glued to
// it with no space ("foo_bar", "2026/12/11", "me@example.com", "v1.2"), so a hard cut keeps them together.
func gluedWordStart(s string, start int) int {
	for start > 0 {
		gr, gsz := utf8.DecodeLastRuneInString(s[:start])
		if !strings.ContainsRune("_/@.,:-'\u2019", gr) || start-gsz <= 0 {
			return start
		}
		pr, _ := utf8.DecodeLastRuneInString(s[:start-gsz])
		if !isWordRune(pr) {
			return start
		}
		start -= gsz
		for start > 0 {
			pr, psz := utf8.DecodeLastRuneInString(s[:start])
			if !isWordRune(pr) {
				break
			}
			start -= psz
		}
	}
	return start
}

// backOverLeading moves a cut at pos back over the symbols stuck to the front of what follows it (an
// opening bracket or quote, a currency sign, "#", "@", "+", "-" or "~"), so they stay with it.
func backOverLeading(s string, pos int) int {
	for pos > 0 {
		pr, psz := utf8.DecodeLastRuneInString(s[:pos])
		if !isLeadingSymbol(s, pos-psz, pr) {
			break
		}
		pos -= psz
	}
	return pos
}

// forwardOverTrailing moves a cut at pos forward over the symbols stuck to the end of what precedes it
// (a closing bracket or quote, "%" or "‰") that have already arrived.
func forwardOverTrailing(s string, pos int) int {
	for pos < len(s) {
		r, sz := utf8.DecodeRuneInString(s[pos:])
		if !unicode.Is(unicode.Pe, r) && !unicode.Is(unicode.Pf, r) && r != '%' && r != '‰' && (r != '"' || !quoteCloses(s, pos)) {
			break
		}
		pos += sz
	}
	return pos
}

func isLeadingSymbol(s string, i int, r rune) bool {
	switch {
	case unicode.Is(unicode.Ps, r), unicode.Is(unicode.Pi, r), unicode.Is(unicode.Sc, r):
		return true
	case r == '"':
		return !quoteCloses(s, i)
	}
	return strings.ContainsRune("#@+-~", r)
}

// quoteCloses says whether the straight double quote at i closes a quotation: an odd number of them
// come before it.
func quoteCloses(s string, i int) bool { return strings.Count(s[:i], `"`)%2 == 1 }

// graphemeEnd moves a cut at pos forward past what still belongs to the character before it: a
// zero-width joiner and the character it joins, variation selectors, emoji modifiers, combining marks
// and emoji tags, so an emoji sequence is never split.
func graphemeEnd(s string, pos int) int {
	for pos > 0 && pos < len(s) {
		r, sz := utf8.DecodeRuneInString(s[pos:])
		pr, _ := utf8.DecodeLastRuneInString(s[:pos])
		switch {
		case pr == '\u200d':
			pos += sz // the character a joiner joins
		case r == '\u200d' || (r >= '\ufe00' && r <= '\ufe0f') || (r >= 0x1f3fb && r <= 0x1f3ff) ||
			(r >= 0xe0020 && r <= 0xe007f) || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r):
			pos += sz
		default:
			return pos
		}
	}
	return pos
}

func isLineStartListDot(s string, lineStart, dotIdx int) bool {
	p := lineStart
	for p < dotIdx && (s[p] == ' ' || s[p] == '\t') {
		p++
	}
	digits := dotIdx - p
	if digits < 1 || digits > 3 {
		return false
	}
	for k := p; k < dotIdx; k++ {
		if s[k] < '0' || s[k] > '9' {
			return false
		}
	}
	return true
}

func matchListMarkerPrefix(s string, lineStart int) int {
	p := lineStart
	for p < len(s) && (s[p] == ' ' || s[p] == '\t') {
		p++
	}
	if p >= len(s) {
		return 0
	}
	// Unordered list marker: "- ", "* ", "+ "
	if (s[p] == '-' || s[p] == '*' || s[p] == '+') && p+1 < len(s) && (s[p+1] == ' ' || s[p+1] == '\t') {
		return p + 2
	}
	// Ordered list marker: 1-3 digits followed by '.' or ')' and space.
	d := p
	for d < len(s) && d-p < 3 && s[d] >= '0' && s[d] <= '9' {
		d++
	}
	if d > p && d+1 < len(s) && (s[d] == '.' || s[d] == ')') && (s[d+1] == ' ' || s[d+1] == '\t') {
		return d + 2
	}
	return 0
}

func isURLStart(s string, i int) bool {
	if i > 0 {
		// A URL may follow CJK text with no space ("打开https://…"), not the end of a longer word.
		pr, _ := utf8.DecodeLastRuneInString(s[:i])
		if isASCIILetterOrDigit(pr) {
			return false
		}
	}
	rest := s[i:]
	return hasPrefixFold(rest, "https://") ||
		hasPrefixFold(rest, "http://") ||
		hasPrefixFold(rest, "ftp://") ||
		hasPrefixFold(rest, "www.")
}

// hasPrefixFold is strings.HasPrefix ignoring case, for ASCII prefixes.
func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

// scanURLEnd returns the exclusive byte end of the URL starting at start.
// Sentence-ending punctuation immediately before whitespace is excluded so a URL at the end
// of a sentence still lets the trailing period split the sentence.
func scanURLEnd(s string, start int) int {
	end := start
	for end < len(s) {
		r, sz := utf8.DecodeRuneInString(s[end:])
		if unicode.IsSpace(r) || r > 0x7F || strings.ContainsRune(`<>()"'[]{}`, r) {
			break
		}
		end += sz
	}
	// If the URL ended before the buffer end (followed by whitespace or closing bracket),
	// strip trailing sentence punctuation that belongs to the surrounding sentence.
	if end < len(s) {
		for end > start && strings.ContainsRune(".,;:!?", rune(s[end-1])) {
			end--
		}
	}
	return end
}

var ttsAbbreviations = map[string]bool{
	"mr": true, "mrs": true, "ms": true, "dr": true, "prof": true,
	"sr": true, "jr": true, "st": true, "ave": true, "rd": true,
	"blvd": true, "mt": true, "ft": true, "vs": true, "etc": true,
	"e.g": true, "i.e": true, "eg": true, "ie": true, "fig": true,
	"no": true, "vol": true, "ch": true, "sec": true, "approx": true,
	"est": true, "dept": true, "inc": true, "ltd": true, "corp": true,
	"co": true, "gov": true, "gen": true, "col": true, "lt": true,
	"sgt": true, "capt": true, "rev": true, "hon": true, "pres": true,
	"sen": true, "rep": true, "jan": true, "feb": true, "mar": true,
	"apr": true, "jun": true, "jul": true, "aug": true, "sep": true,
	"sept": true, "oct": true, "nov": true, "dec": true,
	"a.m": true, "p.m": true, "u.s": true, "u.k": true, "u.s.a": true,
	"ph.d": true, "m.d": true, "b.a": true, "m.a": true, "al": true,
}

func isAbbreviationBeforeDot(s string, dotIdx int) bool {
	// Walk backwards over ASCII letters and internal dots (e.g. "e.g", "U.S", "Dr").
	start := dotIdx
	for start > 0 {
		b := s[start-1]
		if (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || b == '.' {
			start--
			continue
		}
		break
	}
	word := strings.TrimLeft(s[start:dotIdx], ".")
	if word == "" {
		return false
	}
	// If preceded immediately by a non-space, non-opening-punct word char (e.g. CJK or digit),
	// don't treat as an English abbreviation.
	if start > 0 {
		pr, _ := utf8.DecodeLastRuneInString(s[:start])
		if unicode.IsLetter(pr) || unicode.IsDigit(pr) {
			return false
		}
	}
	// Single uppercase letter initial like "J." in "J. K. Rowling" or "U." in "U.S."
	if len(word) == 1 && word[0] >= 'A' && word[0] <= 'Z' {
		return true
	}
	// Multi-letter dotted acronym like "U.N." or "D.C."
	if strings.Contains(word, ".") {
		parts := strings.Split(word, ".")
		allShort := true
		for _, p := range parts {
			if len(p) != 1 {
				allShort = false
				break
			}
		}
		if allShort {
			return true
		}
	}
	return ttsAbbreviations[strings.ToLower(word)]
}

func consumeClosers(s string, pos int) int {
	for pos < len(s) {
		r, sz := utf8.DecodeRuneInString(s[pos:])
		if strings.ContainsRune(`”’"'）】》」』.!！?？…`, r) { // i18n-ignore: CJK and ASCII closing quotes/brackets/punctuation for sentence chunking
			pos += sz
			continue
		}
		break
	}
	return pos
}

func isStrongPunct(r rune) bool {
	return strings.ContainsRune("。！？.!?\n…", r) // i18n-ignore: CJK and ASCII sentence-ending punctuation for chunking
}

func isWeakPunct(r rune) bool {
	return strings.ContainsRune("，,；;：:、—", r) // i18n-ignore: CJK and ASCII weak-pause punctuation for early first-clause chunking
}

func isCJK(r rune) bool {
	return unicode.Is(unicode.Han, r) ||
		unicode.Is(unicode.Hiragana, r) ||
		unicode.Is(unicode.Katakana, r) ||
		unicode.Is(unicode.Hangul, r)
}

var (
	ttsFenceRe      = lazyre.New("^\\s{0,3}(?:`{3,}|~{3,}).*$")
	ttsRuleRe       = lazyre.New(`^\s{0,3}(?:(?:-\s*){3,}|(?:\*\s*){3,}|(?:_\s*){3,})$`)
	ttsHeadingRe    = lazyre.New(`^\s{0,3}#{1,6}\s+`)
	ttsQuoteRe      = lazyre.New(`^\s{0,3}(?:>\s?)+`)
	ttsListRe       = lazyre.New(`^\s*(?:[-*+]|\d{1,3}[.)])\s+(?:\[[ xX]\]\s+)?`)
	ttsImageRe      = lazyre.New(`!\[([^\]\n]*)\]\([^)\n]*\)`)
	ttsLinkRe       = lazyre.New(`\[([^\]\n]+)\]\([^)\s]+(?:\s+"[^"\n]*")?\)`)
	ttsUnderBoldRe  = lazyre.New(`(^|[^\w])__([^\n_]+?)__($|[^\w])`)
	ttsUnderEmRe    = lazyre.New(`(^|[^\w])_([^_\s][^_\n]*?)_($|[^\w])`)
	ttsMultiSpaceRe = lazyre.New(`\s+`)
)

// cleanTTSMarkdown removes light Markdown syntax (bold, italic, backticks, headings,
// list markers, blockquotes, links) so TTS never reads formatting symbols aloud.
// Returns "" if no speakable letter or digit remains.
func cleanTTSMarkdown(s string) string {
	lines := strings.Split(s, "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		if ttsFenceRe.MatchString(line) || ttsRuleRe.MatchString(line) {
			continue
		}
		line = ttsHeadingRe.ReplaceAllString(line, "")
		line = ttsQuoteRe.ReplaceAllString(line, "")
		line = ttsListRe.ReplaceAllString(line, "")
		line = ttsImageRe.ReplaceAllString(line, "$1")
		line = ttsLinkRe.ReplaceAllString(line, "$1")
		line = strings.NewReplacer("**", "", "~~", "", "`", "").Replace(line)
		line = ttsUnderBoldRe.ReplaceAllString(line, "$1$2$3")
		line = ttsUnderEmRe.ReplaceAllString(line, "$1$2$3")
		line = stripEmphasisStars(line)
		if t := strings.TrimSpace(line); t != "" {
			kept = append(kept, t)
		}
	}
	out := strings.TrimSpace(ttsMultiSpaceRe.ReplaceAllString(strings.Join(kept, " "), " "))
	if !hasTTSSpeakableRune(out) {
		return ""
	}
	return out
}

// stripEmphasisStars removes '*' Markdown emphasis markers (including unpaired '*' left
// when a clause splits inside italic text) while preserving spaced arithmetic like "2 * 3".
func stripEmphasisStars(s string) string {
	if !strings.ContainsRune(s, '*') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '*' {
			prevSpace := i > 0 && s[i-1] == ' '
			nextSpace := i+1 < len(s) && s[i+1] == ' '
			if prevSpace && nextSpace {
				b.WriteByte('*')
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func hasTTSSpeakableRune(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
	}
	return false
}
