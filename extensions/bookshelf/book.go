package main

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Book is a parsed book: its chapters in reading order, each as plain-text paragraphs.
type Book struct {
	Title    string
	Author   string
	Format   string // "epub" or "txt"
	Chapters []Chapter
}

// Chapter is a titled run of paragraphs. Positions inside a chapter are rune offsets into Text().
type Chapter struct {
	Title      string
	Paragraphs []string
}

// Runes is the chapter's length in runes, paragraphs counted with one separator each.
func (c Chapter) Runes() int {
	n := 0
	for _, p := range c.Paragraphs {
		n += utf8.RuneCountInString(p) + 1
	}
	return n
}

// TotalRunes is the whole book's length.
func (b *Book) TotalRunes() int {
	n := 0
	for _, c := range b.Chapters {
		n += c.Runes()
	}
	return n
}

// Percent is how far into the book a position is, 0…1.
func (b *Book) Percent(chapter, offset int) float64 {
	total := b.TotalRunes()
	if total == 0 {
		return 0
	}
	before := 0
	for i := 0; i < chapter && i < len(b.Chapters); i++ {
		before += b.Chapters[i].Runes()
	}
	return min(1, float64(before+offset)/float64(total))
}

// Measure is how a page is laid out: about LineChars CJK characters to a line (a guess at the column's width; a Latin
// letter or a space counts half) and Lines lines to a page. Pages are filled by lines, not characters, so a page of
// short lines of dialogue is as tall as a page of long paragraphs.
type Measure struct {
	LineChars int
	Lines     int
}

// MeasureFor is the layout for pages of about chars characters in lines of lineChars.
func MeasureFor(chars, lineChars int) Measure {
	lineChars = max(lineChars, 10)
	return Measure{LineChars: lineChars, Lines: max(4, (chars+lineChars/2)/lineChars)}
}

// Page is one screen of a chapter: its paragraphs (a long paragraph may be cut across pages), where it starts, and how
// many lines it takes.
type Page struct {
	Start      int
	Paragraphs []string
	// Cont: the first paragraph goes on from the page before (it is not indented).
	Cont bool
	// Lines: how many lines the page takes (at most Measure.Lines; fewer only on a chapter's last page, or by a few
	// characters where a cut found a sentence end).
	Lines int
}

// indent is a paragraph's first-line indent: two full-width spaces before Chinese and Japanese text, none before Latin.
const indent = "\u3000\u3000"

func indented(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return wideOnPage(r)
}

// wideOnPage: a character drawn a full character wide in Chinese text, CJK quotes and dashes too.
func wideOnPage(r rune) bool {
	switch r {
	case '“', '”', '‘', '’', '…', '—':
		return true
	}
	return isWide(r)
}

// Text is the page as one block: a paragraph a line, the ones that begin here indented when they are CJK.
func (p Page) Text() string {
	var b strings.Builder
	for i, s := range p.Paragraphs {
		if i > 0 {
			b.WriteByte('\n')
		}
		if i == 0 && p.Cont {
			s = strings.TrimLeftFunc(s, unicode.IsSpace) // a Latin paragraph cut after a sentence goes on without its space
		} else if indented(s) {
			b.WriteString(indent)
		}
		b.WriteString(s)
	}
	return b.String()
}

// width is a rune's width in half-character units: CJK 2, the rest 1.
func width(r rune) int {
	if wideOnPage(r) {
		return 2
	}
	return 1
}

// lines is how many lines n units take in lines of w units (an empty paragraph takes one).
func lines(n, w int) int { return max(1, (n+w-1)/w) }

// fit is how many runes of rs fit in units.
func fit(rs []rune, units int) int {
	used := 0
	for i, r := range rs {
		if used += width(r); used > units {
			return i
		}
	}
	return len(rs)
}

// Paginate cuts a chapter into pages of m.Lines lines: paragraphs follow each other on a page, and one that does not
// fit on what is left of it is cut there (after a sentence end when there is one on its last line) and goes on on the
// next page, so every page but the chapter's last is full to within a line. A chapter always has a page.
func Paginate(c Chapter, m Measure) []Page {
	w := max(m.LineChars, 10) * 2 // units to a line
	most := max(m.Lines, 4)
	var pages []Page
	cur := Page{}
	pos := 0
	for _, p := range c.Paragraphs {
		rs := []rune(p)
		first := true
		for {
			if cur.Lines >= most {
				pages = append(pages, cur)
				cur = Page{Start: pos, Cont: !first}
			}
			ind := 0
			if first && indented(p) {
				ind = 4
			}
			units := ind
			for _, r := range rs {
				units += width(r)
			}
			if n := lines(units, w); cur.Lines+n <= most {
				cur.Paragraphs = append(cur.Paragraphs, string(rs))
				cur.Lines += n
				pos += len(rs)
				break
			}
			// what is left of the page takes the paragraph's head; the page is then full
			if k := fit(rs, (most-cur.Lines)*w-ind); k > 0 {
				k = cutAt(rs, k, fit(rs, w)/2)
				cur.Paragraphs = append(cur.Paragraphs, string(rs[:k]))
				pos += k
				rs = rs[k:]
				first = false
			}
			cur.Lines = most
		}
		pos++ // the paragraph separator
	}
	if len(cur.Paragraphs) > 0 {
		pages = append(pages, cur)
	}
	if len(pages) == 0 {
		pages = []Page{{Start: 0, Paragraphs: []string{"（本章没有文字）"}, Lines: 1}}
	}
	return pages
}

// cutAt is where to cut rs to fit in room runes: after the last sentence end, or else space, in the last slack runes
// before room, else at room.
func cutAt(rs []rune, room, slack int) int {
	if room < 1 {
		room = 1
	}
	if room >= len(rs) {
		return len(rs)
	}
	floor := max(0, room-max(slack, 1))
	for i := room; i > floor; i-- {
		switch rs[i-1] {
		case '。', '！', '？', '；', '…', '.', '!', '?', ';', '”', '」', '，', '、', ',':
			return i
		}
	}
	for i := room; i > floor; i-- {
		if unicode.IsSpace(rs[i-1]) {
			return i
		}
	}
	return room
}

// PageOf is the index of the page that holds offset.
func PageOf(pages []Page, offset int) int {
	idx := 0
	for i, p := range pages {
		if p.Start <= offset {
			idx = i
		}
	}
	return idx
}

// cleanParagraph collapses whitespace runs into one space, and drops a run that held a line break between two CJK
// characters (a hard-wrapped line in Chinese has no space there). Leading and trailing whitespace goes.
func cleanParagraph(s string) string {
	var b strings.Builder
	var prev rune
	inSpace, newline := false, false
	for _, r := range s {
		if unicode.IsSpace(r) || r == '\u3000' {
			inSpace = true
			newline = newline || r == '\n' || r == '\r'
			continue
		}
		if inSpace && b.Len() > 0 && !(newline && isWide(prev) && isWide(r)) {
			b.WriteByte(' ')
		}
		inSpace, newline = false, false
		b.WriteRune(r)
		prev = r
	}
	return b.String()
}

// isWide: CJK characters and full-width punctuation, which take no space between them.
func isWide(r rune) bool {
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) ||
		unicode.Is(unicode.Hangul, r) || (r >= 0x3000 && r <= 0x303F) || (r >= 0xFF00 && r <= 0xFFEF)
}
