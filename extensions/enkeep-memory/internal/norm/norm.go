// Package norm holds the text rules every check in the curator shares: how a quote is compared with the message
// it cites, how a knowledge-base message line splits into time, speaker and body, and how text is sized in tokens.
//
// The comparison is deliberately forgiving about form and strict about content: width, case, spaces, punctuation
// and invisible characters are ignored, but every remaining character of the quote must appear, in order, in the
// one line it cites.
package norm

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

func isFastDropBMP(r rune) bool {
	return r == 0x3000 || r == 0x3001 || r == 0x3002 ||
		(r >= 0x3008 && r <= 0x3011) ||
		(r >= 0x3014 && r <= 0x301B) ||
		(r >= 0xFF01 && r <= 0xFF0F) ||
		(r >= 0xFF1A && r <= 0xFF20) ||
		(r >= 0xFF3B && r <= 0xFF40) ||
		(r >= 0xFF5B && r <= 0xFF5E)
}

func qSlow(s string) string {
	s = norm.NFKC.String(s)
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case unicode.Is(unicode.Cf, r): // zero-width characters, BOM and other invisible format characters
		case unicode.IsSpace(r), unicode.IsPunct(r), unicode.IsSymbol(r), unicode.IsControl(r):
		default:
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

// Q is the canonical form for comparing a quote with its source: NFKC, lower case, with white space, punctuation,
// symbols and zero-width characters removed.
func Q(s string) string {
	n := len(s)
	if n == 0 {
		return ""
	}
	var stack [256]byte
	var buf []byte
	unchanged := true
	for i := 0; i < n; {
		b := s[i]
		if b < 0x80 {
			if (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') {
				if !unchanged {
					buf = append(buf, b)
				}
				i++
				continue
			}
			if b >= 'A' && b <= 'Z' {
				if unchanged {
					if n <= len(stack) {
						buf = append(stack[:0], s[:i]...)
					} else {
						buf = make([]byte, i, n)
						copy(buf, s[:i])
					}
					unchanged = false
				}
				buf = append(buf, b+('a'-'A'))
				i++
				continue
			}
			// All other ASCII bytes are control, space, punct, or symbol -> drop.
			if unchanged {
				if n <= len(stack) {
					buf = append(stack[:0], s[:i]...)
				} else {
					buf = make([]byte, i, n)
					copy(buf, s[:i])
				}
				unchanged = false
			}
			i++
			continue
		}
		r, sz := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && sz == 1 {
			return qSlow(s)
		}
		if r >= 0x4E00 && r <= 0x9FFF {
			if !unchanged {
				buf = append(buf, s[i:i+sz]...)
			}
			i += sz
			continue
		}
		if isFastDropBMP(r) {
			if unchanged {
				if n <= len(stack) {
					buf = append(stack[:0], s[:i]...)
				} else {
					buf = make([]byte, i, n)
					copy(buf, s[:i])
				}
				unchanged = false
			}
			i += sz
			continue
		}
		return qSlow(s)
	}
	if unchanged {
		return s
	}
	if len(buf) == 0 {
		return ""
	}
	return string(buf)
}

// HasCanonicalContent reports whether Q(s) is non-empty without allocating a
// canonical string for common ASCII and CJK inputs.
func HasCanonicalContent(s string) bool {
	n := len(s)
	for i := 0; i < n; {
		b := s[i]
		if b < 0x80 {
			if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') {
				return true
			}
			i++
			continue
		}
		r, sz := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && sz == 1 {
			return qSlow(s) != ""
		}
		if r >= 0x4E00 && r <= 0x9FFF {
			return true
		}
		if isFastDropBMP(r) {
			i += sz
			continue
		}
		return qSlow(s) != ""
	}
	return false
}

// ellipsis splits a quote that skips part of its line ("A……B", "A...B", "A…B").
var ellipsis = regexp.MustCompile(`……|…|\.\.\.+|\[\.\.\.\]`)

// MinFragment is the shortest fragment (in canonical runes) a quote may consist of, unless the fragment is the
// whole line: a two-character quote matches almost anything.
const MinFragment = 4

// Match says whether quote is in line: every fragment of the quote (split at an ellipsis) is in the canonical
// line, in order, without overlapping. A fragment shorter than MinFragment counts only when it is the whole line.
// partial is true when the quote used an ellipsis.
func Match(quote, line string) (ok, partial bool) {
	frags := ellipsis.Split(quote, -1)
	canon := Q(line)
	at := 0
	used := 0
	for _, f := range frags {
		qf := Q(f)
		if qf == "" {
			continue
		}
		if utf8.RuneCountInString(qf) < MinFragment && qf != canon {
			return false, false
		}
		i := strings.Index(canon[at:], qf)
		if i < 0 {
			return false, false
		}
		at += i + len(qf)
		used++
	}
	return used > 0, used > 1
}

// Line is a knowledge-base message line ("14:03 SynthPol: text", as kb.day gives it without the leading "- ").
type Line struct {
	N       int
	Time    string
	Speaker string
	Body    string
}

var lineRe = regexp.MustCompile(`^(\d{1,2}:\d{2}) ([^:\n]{1,80}?): ?(?s)(.*)$`)

// Parse splits a message line. A line in another shape keeps its text as the body, with no speaker.
func Parse(n int, text string) Line {
	if m := lineRe.FindStringSubmatch(text); m != nil {
		return Line{N: n, Time: m[1], Speaker: strings.TrimSpace(m[2]), Body: m[3]}
	}
	return Line{N: n, Body: text}
}

// Me is the speaker name the knowledge base writes for the owner's own messages.
const Me = "我"

// Tokens estimates the model tokens of a text: about 1.1 a CJK character and one per 3.5 other characters, the
// conservative estimate for mixed Chinese and English text.
func Tokens(s string) int {
	han, other := 0, 0
	for _, r := range s {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
			han++
		} else {
			other++
		}
	}
	return (han*11)/10 + (other*2)/7
}

// Contains says whether the canonical forms of s and sub contain one another (s ⊇ sub), for names in text.
func Contains(s, sub string) bool {
	q := Q(sub)
	return q != "" && strings.Contains(Q(s), q)
}

// BigramSet holds the canonical form and sorted, deduplicated packed rune bigrams of a text.
// Precomputing a BigramSet once avoids repeated normalization and map allocations during pairwise comparisons.
type BigramSet struct {
	canon   string
	bigrams []uint64
}

// singleRuneBigramMask distinguishes a single-rune canonical text from any 2-rune pair (all valid Unicode runes <= 0x10FFFF).
const singleRuneBigramMask = uint64(0xFFFFFFFF)

// NewBigramSet computes the canonical BigramSet of s.
func NewBigramSet(s string) BigramSet {
	q := Q(s)
	if q == "" {
		return BigramSet{}
	}
	rs := []rune(q)
	if len(rs) == 1 {
		return BigramSet{
			canon:   q,
			bigrams: []uint64{uint64(uint32(rs[0]))<<32 | singleRuneBigramMask},
		}
	}
	bg := make([]uint64, len(rs)-1)
	for i := 0; i+1 < len(rs); i++ {
		bg[i] = uint64(uint32(rs[i]))<<32 | uint64(uint32(rs[i+1]))
	}
	slices.Sort(bg)
	bg = slices.Compact(bg)
	return BigramSet{canon: q, bigrams: bg}
}

// Len returns the number of unique canonical bigrams in b.
func (b BigramSet) Len() int { return len(b.bigrams) }

// Values returns the sorted, deduplicated packed canonical bigrams of b.
func (b BigramSet) Values() []uint64 { return b.bigrams }

// Canon returns the canonicalized string Q(s) of b.
func (b BigramSet) Canon() string { return b.canon }

// SharedSets returns the number of shared unique canonical bigrams between a and b.
func SharedSets(a, b BigramSet) int {
	as, bs := a.bigrams, b.bigrams
	i, j, inter := 0, 0, 0
	for i < len(as) && j < len(bs) {
		av, bv := as[i], bs[j]
		if av == bv {
			inter++
			i++
			j++
		} else if av < bv {
			i++
		} else {
			j++
		}
	}
	return inter
}

// JaccardSets returns the bigram Jaccard similarity of two precomputed BigramSets, bit-identical to Jaccard.
func JaccardSets(a, b BigramSet) float64 {
	if len(a.bigrams) == 0 || len(b.bigrams) == 0 {
		if a.canon == b.canon {
			return 1
		}
		return 0
	}
	inter := SharedSets(a, b)
	return float64(inter) / float64(len(a.bigrams)+len(b.bigrams)-inter)
}

// JaccardSetsAtLeast reports whether JaccardSets(a, b) >= minJ using an exact O(1) length-ratio short-circuit.
func JaccardSetsAtLeast(a, b BigramSet, minJ float64) bool {
	la, lb := len(a.bigrams), len(b.bigrams)
	if la == 0 || lb == 0 {
		if a.canon == b.canon {
			return 1 >= minJ
		}
		return 0 >= minJ
	}
	lo, hi := la, lb
	if lo > hi {
		lo, hi = hi, lo
	}
	// Since inter <= lo and la + lb - inter >= hi, Jaccard <= lo / hi.
	if float64(lo)/float64(hi) < minJ {
		return false
	}
	inter := SharedSets(a, b)
	return float64(inter)/float64(la+lb-inter) >= minJ
}

// OverlapSets returns the Szymkiewicz–Simpson overlap coefficient of two precomputed BigramSets, bit-identical to Overlap.
func OverlapSets(a, b BigramSet) float64 {
	if len(a.bigrams) == 0 || len(b.bigrams) == 0 {
		if a.canon == b.canon {
			return 1
		}
		return 0
	}
	inter := SharedSets(a, b)
	return float64(inter) / float64(min(len(a.bigrams), len(b.bigrams)))
}

// Jaccard is the similarity of two texts' character bigrams (canonical form), 0–1.
func Jaccard(a, b string) float64 {
	return JaccardSets(NewBigramSet(a), NewBigramSet(b))
}

// Shared is how many character bigrams (canonical form) two texts have in common.
func Shared(a, b string) int {
	return SharedSets(NewBigramSet(a), NewBigramSet(b))
}

// Overlap is the Szymkiewicz–Simpson overlap coefficient of two texts' character bigrams (canonical form),
// |A ∩ B| / min(|A|, |B|), 0–1. Unlike Jaccard, it detects when a short clause is largely contained in a longer line.
func Overlap(a, b string) float64 {
	return OverlapSets(NewBigramSet(a), NewBigramSet(b))
}
