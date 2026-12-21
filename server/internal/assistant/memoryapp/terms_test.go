package memoryapp

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTermEquivalence(t *testing.T) {
	for _, sample := range []string{"the THE and", "ABC a1 B2 00 åßï", "東京京都東京 提案任务 小さい カタカナ", "oneONE2中文a12旅途", "a b AI ai A0", "abc\xffxyz", strings.Repeat("same same 重复", 500)} {
		for _, acronyms := range []bool{true, false} {
			want := slices.Sorted(maps.Keys(referenceTerms(sample, acronyms)))
			if got := splitTerms(sample, acronyms); !slices.Equal(got, want) {
				t.Fatalf("terms %v, want %v", got, want)
			}
		}
	}
	for _, tc := range []struct {
		query, text string
		hit         bool
	}{
		{"京都 京都", "京都京都", false}, {"京都 鉄道", "京都京都 鉄道", true}, {"AI", "ai", false}, {"AI", "AI", true}, {"Alpha", "ALPHA", true},
	} {
		if got := bodyMatch(sceneTerms(tc.query), Entry{record: wire.MemoryEntry{Text: tc.text}}); got != tc.hit {
			t.Errorf("query %q text %q: %v", tc.query, tc.text, got)
		}
	}
	e := proto.AssistantEntry{Text: "alpha alpha", Tag: []string{"alpha", "beta"}}
	if !EntryRelevant(e, "alpha beta") || EntryRelevant(e, "alpha gamma") {
		t.Fatal("tag deduplication")
	}
}

// Reference implementation for the unordered set used before streaming.
func referenceTerms(text string, allowAcronyms bool) map[string]bool {
	out := map[string]bool{}
	var word, cjk []rune
	flush := func() {
		if w := strings.ToLower(string(word)); len(word) >= 3 && !memoryStopwords[w] {
			out[w] = true
		} else if allowAcronyms && acronym(word) {
			out[string(word)] = true
		}
		for i := 0; i+1 < len(cjk); i++ {
			out[string(cjk[i:i+2])] = true
		}
		word, cjk = word[:0], cjk[:0]
	}
	for _, r := range text {
		switch {
		case unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana):
			if len(word) > 0 {
				flush()
			}
			cjk = append(cjk, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if len(cjk) > 0 {
				flush()
			}
			word = append(word, r)
		default:
			flush()
		}
	}
	flush()
	return out
}
