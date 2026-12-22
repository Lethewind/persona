package i18n

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

var placeholder = regexp.MustCompile(`\{[a-z_]+\}`)

// Every language has every key, with the same placeholders, and no text links anywhere.
func TestCatalogsAgree(t *testing.T) {
	base := Keys(En)
	if len(base) < 100 {
		t.Fatalf("only %d keys", len(base))
	}
	for _, l := range Langs {
		if keys := Keys(l); !slices.Equal(keys, base) {
			t.Errorf("%s keys differ from en", l)
		}
		for _, k := range base {
			text := T(l, k)
			if strings.TrimSpace(text) == "" {
				t.Errorf("%s %s is empty", l, k)
			}
			want := placeholder.FindAllString(T(En, k), -1)
			got := placeholder.FindAllString(text, -1)
			slices.Sort(want)
			slices.Sort(got)
			if !slices.Equal(slices.Compact(want), slices.Compact(got)) {
				t.Errorf("%s %s placeholders %v, en has %v", l, k, got, want)
			}
			if strings.Contains(text, "http") {
				t.Errorf("%s %s has a link", l, k)
			}
		}
	}
}

func TestResolveAndFallback(t *testing.T) {
	for tag, want := range map[string]Lang{"zh-Hans-CN": ZhHans, "zh_TW": ZhHans, "ja-JP": Ja, "en-GB": En, "fr": En, "": ""} {
		if got := Resolve(tag); got != want {
			t.Errorf("Resolve(%q) = %q, want %q", tag, got, want)
		}
	}
	if T(Ja, "no_such_key") != "no_such_key" {
		t.Error("a missing key is the key")
	}
	if got := T(ZhHans, "scope_only", Args{"scope": "语音里"}); got != "（只在语音里）" {
		t.Errorf("args: %q", got)
	}
	if !Has("title") || Has("no_such_key") {
		t.Error("Has")
	}
}
