// Package textfmt is the small text formatting the ported reader uses when clipping a sqlite3 error line. Cut and
// runePrefix are copied verbatim from nwverse/persona's server/internal/textfmt/textfmt.go at the commit pinned in
// ../../port.json; the rest of that package (OneLine, time words, agent labels, …) is hub-side and is ported with
// the hub program in later slices if needed.
package textfmt

import "unicode/utf8"

// Cut is s cut to its first n runes, without an ellipsis; a string of at most n runes comes back as it is, without a
// copy.
func Cut(s string, n int) string {
	head, _ := runePrefix(s, n)
	return head
}

// runePrefix is s's first n runes, and whether that left anything off. Ranging over s steps through the same runes as
// []rune(s) (one U+FFFD per invalid byte), so the cut lands where string([]rune(s)[:n]) puts it: a valid prefix is cut
// at its byte offset, and one with invalid bytes still has them replaced. An uncut s is kept as it is, invalid bytes
// and all.
func runePrefix(s string, n int) (string, bool) {
	if len(s) <= n { // n bytes are at most n runes
		return s, false
	}
	runes := 0
	for i := range s {
		if runes == n { // rune n+1 starts at i
			if utf8.ValidString(s[:i]) {
				return s[:i], true
			}
			return string([]rune(s[:i])), true
		}
		runes++
	}
	return s, false
}
