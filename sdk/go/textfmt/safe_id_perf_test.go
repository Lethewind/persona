package textfmt

import (
	"math/rand"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

var safeIDOracleUnsafe = regexp.MustCompile(`[^\p{L}\p{N}._@+-]+`)

func safeIDOracle(s string) string {
	s = safeIDOracleUnsafe.ReplaceAllString(s, "_")
	s = strings.Trim(s, "._")
	if len(s) > 120 {
		s = strings.ToValidUTF8(s[:120], "")
		s = strings.TrimRight(s, "._")
	}
	return s
}

func checkSafeIDOracle(t *testing.T, in string) {
	t.Helper()
	if got, want := SafeID(in), safeIDOracle(in); got != want {
		t.Fatalf("SafeID(%q) = %q, want %q", in, got, want)
	}
}

// Runes go in batches that stay under the 120-byte cut, each one followed by a letter so that runs do not merge.
func TestSafeIDMatchesOracleForEveryRune(t *testing.T) {
	var b strings.Builder
	for r := rune(0); r <= utf8.MaxRune; r++ {
		b.WriteRune(r)
		b.WriteByte('a')
		if b.Len() > 110 || r == utf8.MaxRune {
			checkSafeIDOracle(t, b.String())
			b.Reset()
		}
	}
}

func TestSafeIDMatchesOracleAtEdges(t *testing.T) {
	pieces := []string{
		"", "a", ".", "_", "-", " ", "  ", " _ ", "_ _", ". .", "$1", "\x00",
		"\xff", "\xff\xfe", "\xc0\xaf", "\xe4\xb8", "\xed\xa0\x80",
		"\xed\xbf\xbf", "\xf4\x90\x80\x80", "\ufffd", "\ufffd\xff",
		"e\u0301", "\u0301", "\u4e2d", "\u00b2", "\u216b", "\U00020000", "\U0001f642", "\u200d", "\u2028",
	}
	for _, x := range pieces {
		for _, y := range pieces {
			checkSafeIDOracle(t, x+y)
			checkSafeIDOracle(t, x+"a"+y)
			checkSafeIDOracle(t, x+"\u4e2d"+y+"b"+x)
			// The cut counts bytes after the trim and the replacement, so it can land anywhere in x and y.
			for n := 112; n <= 121; n++ {
				checkSafeIDOracle(t, strings.Repeat("a", n)+x+y+"b")
				checkSafeIDOracle(t, x+strings.Repeat("a", n)+y+"b")
			}
		}
	}
}

func TestSafeIDMatchesOracleForRandomStrings(t *testing.T) {
	pieces := []string{
		"a", "Z", "9", ".", "_", "-", "@", "+", " ", "/", "\x00", "\xff", "\xe4\xb8", "\xed\xa0\x80", "\ufffd",
		"\u77e5", "\u00e9", "e\u0301", "\u00b2", "\u216b", "\U0001f642", "\u2028", "\U00020000",
	}
	r := rand.New(rand.NewSource(1))
	for range 10_000 {
		var b strings.Builder
		for n := r.Intn(80); n > 0; n-- {
			if r.Intn(8) == 0 {
				b.WriteByte(byte(r.Intn(256)))
			} else {
				b.WriteString(pieces[r.Intn(len(pieces))])
			}
		}
		checkSafeIDOracle(t, b.String())
	}
}

func TestSafeIDDoesNotAllocateForCleanIDs(t *testing.T) {
	for _, id := range []string{
		"", "oc_5ad11d72b830411d72b836c20a1b2c3d", "user+tag@example-1.com", "\u9879\u76ee-2026", strings.Repeat("a", 120),
	} {
		var got string
		if n := testing.AllocsPerRun(100, func() { got = SafeID(id) }); n != 0 {
			t.Errorf("SafeID(%q) allocates %v times", id, n)
		}
		if got != id {
			t.Errorf("SafeID(%q) = %q, want it unchanged", id, got)
		}
	}
}
