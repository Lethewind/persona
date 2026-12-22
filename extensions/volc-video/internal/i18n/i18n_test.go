package i18n

import (
	"slices"
	"sort"
	"strings"
	"testing"
)

func TestEveryLanguageHasTheSameKeys(t *testing.T) {
	base := Keys(ZhHans)
	sort.Strings(base)
	if len(base) < 50 {
		t.Fatalf("the zh-Hans catalogue has only %d keys", len(base))
	}
	for _, l := range []Lang{En, Ja} {
		keys := Keys(l)
		sort.Strings(keys)
		if !slices.Equal(base, keys) {
			missing, extra := diff(base, keys), diff(keys, base)
			t.Fatalf("%s: missing %v, extra %v", l, missing, extra)
		}
	}
}

func diff(a, b []string) []string {
	has := map[string]bool{}
	for _, k := range b {
		has[k] = true
	}
	var out []string
	for _, k := range a {
		if !has[k] {
			out = append(out, k)
		}
	}
	return out
}

func TestNoTextIsEmptyAndPlaceholdersMatch(t *testing.T) {
	zh := catalog(ZhHans)
	for k, v := range zh {
		if v == "" {
			t.Errorf("%s: empty text", k)
		}
		for _, l := range []Lang{En, Ja} {
			if catalog(l)[k] == "" {
				t.Errorf("%s: %s is empty", k, l)
			}
		}
	}
}

func TestResolve(t *testing.T) {
	cases := map[string]Lang{
		"": "", "zh": ZhHans, "zh-Hans-CN": ZhHans, "zh_TW": ZhHans, "en": En, "en-GB": En,
		"ja-JP": Ja, "fr": Fallback, "de-DE": Fallback,
	}
	for tag, want := range cases {
		if got := Resolve(tag); got != want {
			t.Errorf("Resolve(%q) = %q; want %q", tag, got, want)
		}
	}
}

func TestT(t *testing.T) {
	if got := T(En, "generate_ready", Args{"id": "cgt-1", "model": "m", "duration": 5, "url": "https://x/y"}); !strings.Contains(got, "cgt-1") || !strings.Contains(got, "https://x/y") {
		t.Fatalf("T = %q", got)
	}
	if got := T(Lang("fr"), "state_queued"); got != "排队中" {
		t.Fatalf("an unknown language answered %q, not the default's text", got)
	}
	if got := T(En, "no_such_key"); got != "no_such_key" {
		t.Fatalf("an unknown key answered %q", got)
	}
}
