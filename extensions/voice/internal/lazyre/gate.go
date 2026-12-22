package lazyre

import (
	"regexp/syntax"
	"slices"
	"strings"
)

// gateMost is how many literals a gate looks for at most; a pattern with more is matched without one.
const gateMost = 256

// gateLiterals is the gate of src: strings one of which every match starts with, none inside another; nil when
// there is none to look for.
func gateLiterals(src string) []string {
	re, err := syntax.Parse(src, syntax.Perl)
	if err != nil {
		return nil
	}
	set, _ := prefixes(re.Simplify())
	if len(set) == 0 || len(set) > gateMost || slices.Contains(set, "") {
		return nil
	}
	// Shortest first, and one that holds a shorter one dropped: a text holding it holds the shorter one too.
	slices.SortFunc(set, func(a, b string) int { return len(a) - len(b) })
	var out []string
	for _, s := range set {
		if !slices.ContainsFunc(out, func(o string) bool { return strings.Contains(s, o) }) {
			out = append(out, s)
		}
	}
	return out
}

// prefixes is a set of strings one of which every match of re starts with, and whether each is a whole match of re
// (so what follows re in a concatenation may lengthen them). A part it cannot tell about ends the strings there.
func prefixes(re *syntax.Regexp) ([]string, bool) {
	switch re.Op {
	case syntax.OpLiteral:
		if re.Flags&syntax.FoldCase != 0 {
			return []string{""}, false
		}
		return []string{string(re.Rune)}, true
	case syntax.OpEmptyMatch, syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText,
		syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return []string{""}, true
	case syntax.OpCapture:
		return prefixes(re.Sub[0])
	case syntax.OpCharClass:
		var out []string
		for i := 0; i+1 < len(re.Rune); i += 2 {
			for c := re.Rune[i]; c <= re.Rune[i+1]; c++ {
				if len(out) == 8 {
					return []string{""}, false
				}
				out = append(out, string(c))
			}
		}
		if len(out) == 0 {
			return []string{""}, false
		}
		return out, true
	case syntax.OpAlternate:
		var out []string
		whole := true
		for _, sub := range re.Sub {
			set, w := prefixes(sub)
			out, whole = append(out, set...), whole && w
		}
		return out, whole
	case syntax.OpConcat:
		out := []string{""}
		for _, sub := range re.Sub {
			set, whole := prefixes(sub)
			if len(out)*len(set) > gateMost {
				return out, false
			}
			next := make([]string, 0, len(out)*len(set))
			for _, a := range out {
				for _, b := range set {
					next = append(next, a+b)
				}
			}
			if out = next; !whole {
				return out, false
			}
		}
		return out, true
	}
	return []string{""}, false
}

// gate is what a gated pattern looks for in a text before matching it: one of lits.
type gate struct {
	lits []string
	// first is lits by their first byte, and second, for each first byte, the set of bytes that follow it in those
	// lits (a bit per byte; every byte for a one-byte literal): for a gate with many, one pass over the text's bytes,
	// comparing a literal only where the text has its first two bytes.
	first  *[256][]string
	second *[256][4]uint64
}

// fewLits is how many literals a gate looks for one at a time (strings.Contains is fast for each).
const fewLits = 8

// newGate is src's gate; nil when it has none.
func newGate(src string) *gate {
	lits := gateLiterals(src)
	if lits == nil {
		return nil
	}
	g := &gate{lits: lits}
	if len(lits) > fewLits {
		g.first, g.second = new([256][]string), new([256][4]uint64)
		for _, l := range lits {
			g.first[l[0]] = append(g.first[l[0]], l)
			if len(l) == 1 {
				g.second[l[0]] = [4]uint64{^uint64(0), ^uint64(0), ^uint64(0), ^uint64(0)}
			} else {
				g.second[l[0]][l[1]>>6] |= 1 << (l[1] & 63)
			}
		}
	}
	return g
}

// open: s holds one of the gate's literals, so the pattern may match it.
func (g *gate) open(s string) bool {
	if g.first == nil {
		for _, l := range g.lits {
			if strings.Contains(s, l) {
				return true
			}
		}
		return false
	}
	// A literal starts on a rune's first byte, which is never a continuation byte: looking at every byte finds every
	// place one can start, in invalid UTF-8 too.
	for i := 0; i < len(s); i++ {
		ls := g.first[s[i]]
		if ls == nil {
			continue
		}
		if i+1 < len(s) {
			if c := s[i+1]; g.second[s[i]][c>>6]&(1<<(c&63)) == 0 {
				continue
			}
		}
		for _, l := range ls {
			if strings.HasPrefix(s[i:], l) {
				return true
			}
		}
	}
	return false
}
