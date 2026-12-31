package livereply

import (
	"strings"
	"testing"
)

func TestUnlanded(t *testing.T) {
	long := strings.Repeat("Line of a long reply.\n", 30)
	for _, c := range []struct {
		name, live string
		words      [][]Landed
		prev       string
		want       string
		over       bool
	}{
		{name: "nothing landed", live: "Line 1.\nLine 2.\n", want: "Line 1.\nLine 2.\n"},
		{name: "all of it landed", live: "Line 1.\nLine 2.\n", words: [][]Landed{{{text: "Line 1.\nLine 2.\nLine 3."}}}},
		{name: "landed whole, the final batch too", live: "Line 1.\nLine 2.", words: [][]Landed{{{text: "Line 1.\nLine 2."}}}},
		{name: "an earlier message only", live: "Next 1.\n", words: [][]Landed{{{text: "Line 1.\nLine 2."}}}, prev: "Line 1.\nLine 2.", want: "Next 1.\n"},
		{name: "its first block landed", live: "Block one.\n\nBlock two.\n", words: [][]Landed{{{text: "Block one."}}}, want: "Block two.\n"},
		{name: "both blocks landed", live: "Block one.Block two.", words: [][]Landed{{{text: "Block one."}, {text: "Block two."}}}},
		{name: "a later message landed after it", live: "Line 1.\n", words: [][]Landed{{{text: "Line 1.\nLine 2."}}, {{text: "Next."}}}, over: true},
		// the message before begins alike: its words land first, and are not this one's
		{name: "begins like the one before", live: "I'll update the names.\n", words: [][]Landed{{{text: "I'll update the names.\nThen I'll run the tests."}}},
			prev: "I'll update the names.\nThen I'll run the tests.", want: "I'll update the names.\n"},
		{name: "the one before said the same", live: "Done.", words: [][]Landed{{{text: "Done."}}}, prev: "Done.", want: "Done."},
		{name: "the same, both landed", live: "Done.", words: [][]Landed{{{text: "Done."}}, {{text: "Done."}}}, prev: "Done."},
		// an item is the start of the live text only where a word ends
		{name: "not in the middle of a word", live: "好的，测试已通过。\n", words: [][]Landed{{{text: "好的"}}}, want: "好的，测试已通过。\n"},
		{name: "not in the middle of a word, the one before unknown", live: "OK, the tests pass.\n", words: [][]Landed{{{text: "OK"}}}, want: "OK, the tests pass.\n"},
		// a cut item holds its whole block (size bytes): only what goes past it is still to come
		{name: "a cut item holds what it was cut from", live: long, words: [][]Landed{{{text: long[:40], size: len(long) - 1}}}},
		{name: "past a cut item", live: long + "\nAnother block.\n", words: [][]Landed{{{text: long[:40], size: len(long)}}}, want: "Another block.\n"},
		{name: "blank", live: "\n\n"},
		{name: "as it came while nothing landed", live: "\n\nLine 1.\n", want: "\n\nLine 1.\n"},
	} {
		if got, over := Unlanded(c.live, c.words, c.prev); got != c.want || over != c.over {
			t.Errorf("%s: %q over %v, want %q over %v", c.name, got, over, c.want, c.over)
		}
	}
}
