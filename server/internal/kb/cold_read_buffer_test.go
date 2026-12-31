package kb

import (
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// What lets a text of these runes skip folding in any order: each is its own lower case and its own composed form, and
// each begins a new segment, so nothing written before it can combine with it.
func TestCaselessStartersFoldToThemselves(t *testing.T) {
	n := 0
	for r := rune(0); r <= utf8.MaxRune; r++ {
		if !caselessStarter(r) {
			continue
		}
		n++
		s := string(r)
		if p := norm.NFC.PropertiesString(s); unicode.ToLower(r) != r || norm.NFC.String(s) != s || !p.BoundaryBefore() || p.CCC() != 0 {
			t.Errorf("%U is folded or combines with the text before it", r)
		}
		text := "Z" + s + "A" + s
		if n, upper := asciiFoldPrefix(text); n != len(text) || upper != 1|1<<25 {
			t.Errorf("%U beside ASCII: %d of %d bytes, capitals %b", r, n, len(text), upper)
		}
	}
	for _, r := range "\u4e2d\u3042\u30ab\u3001\uff0c\u2014\u201c" {
		if !caselessStarter(r) {
			t.Errorf("%U is common and always folded in full", r)
		}
	}
	if n < 27_000 {
		t.Errorf("only %d runes skip folding", n)
	}
}

// An idle read buffer holds nothing of the files read through it, and a very large file's is not kept.
func TestIdleReadBuffersAreBlankAndBounded(t *testing.T) {
	paths, _ := coldReadFiles(t)
	c := &findCache{}
	seen := 0
	for range 20 {
		for _, p := range paths {
			if _, _, ok := c.text(p, 1); !ok {
				t.Fatal("not read", p)
			}
			dropText(c, p)
			buf, _ := c.readBuf.Get().(*[]byte)
			if buf == nil {
				continue // the pool may drop one at any time
			}
			seen++
			if len(*buf) != 0 || cap(*buf) > findReadBufBytes {
				t.Fatalf("idle buffer of %d bytes, capacity %d", len(*buf), cap(*buf))
			}
			if all := (*buf)[:cap(*buf)]; slices.ContainsFunc(all, func(b byte) bool { return b != 0 }) {
				t.Fatalf("idle buffer still holds %q", strings.Trim(string(all), "\x00"))
			}
			c.readBuf.Put(buf)
		}
	}
	if seen == 0 {
		t.Fatal("no buffer was ever kept for the next read")
	}
}
