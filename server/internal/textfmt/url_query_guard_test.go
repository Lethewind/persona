package textfmt

import (
	"slices"
	"testing"
)

func TestExtractHTTPURLs(t *testing.T) {
	tests := []struct {
		name string
		text string
		want []string
	}{
		{
			name: "plain and markdown and trailing punctuation",
			text: "See [issue](https://tracker.example.com/item?id=42&tab=details), and (https://docs.example.test/doc/abc?sheet=s1).",
			want: []string{
				"https://tracker.example.com/item?id=42&tab=details",
				"https://docs.example.test/doc/abc?sheet=s1",
			},
		},
		{
			name: "chinese markdown link followed immediately by cjk text",
			text: "请看[需求单](https://tracker.example.com/item)确认一下",
			want: []string{
				"https://tracker.example.com/item",
			},
		},
		{
			name: "two adjacent markdown links joined by cjk text",
			text: "[A](https://tracker.example.com/a)和[B](https://tracker.example.com/b)都看看",
			want: []string{
				"https://tracker.example.com/a",
				"https://tracker.example.com/b",
			},
		},
		{
			name: "balanced parens preserved inside url and markdown link with cjk suffix",
			text: "Wiki https://wiki.example.com/Page_(v2)?tab=diff. Also [doc](https://wiki.example.com/Spec_(final))确认.",
			want: []string{
				"https://wiki.example.com/Page_(v2)?tab=diff",
				"https://wiki.example.com/Spec_(final)",
			},
		},
		{
			name: "balanced braces in query preserved while wrapping braces split cleanly",
			text: "API https://api.example.com/search?filter={status:open} and {https://tracker.example.com/item}",
			want: []string{
				"https://api.example.com/search?filter={status:open}",
				"https://tracker.example.com/item",
			},
		},
		{
			name: "markdown emphasis bold strike italic and table pipe and json escape",
			text: "**https://tracker.example.com/bold** ~~https://tracker.example.com/strike~~ *https://tracker.example.com/em* |https://tracker.example.com/cell|done| \\\"https://tracker.example.com/json\\\"",
			want: []string{
				"https://tracker.example.com/bold",
				"https://tracker.example.com/strike",
				"https://tracker.example.com/em",
				"https://tracker.example.com/cell",
				"https://tracker.example.com/json",
			},
		},
		{
			name: "unicode spaces nbsp ideographic space zwsp bom terminate urls",
			text: "a\u00a0https://tracker.example.com/a\u3000请看\u200bhttps://tracker.example.com/b\ufeff结束",
			want: []string{
				"https://tracker.example.com/a",
				"https://tracker.example.com/b",
			},
		},
		{
			name: "cjk prose and punctuation without ascii spaces",
			text: "请确认链接https://tracker.example.com/item，以及（https://docs.example.test/doc/abc?sheet=s1）。",
			want: []string{
				"https://tracker.example.com/item",
				"https://docs.example.test/doc/abc?sheet=s1",
			},
		},
		{
			name: "backticks quotes brackets and deduplication",
			text: "Check `https://tracker.example.com/item`, \"https://tracker.example.com/item\", and [https://tracker.example.com/item?id=1].",
			want: []string{
				"https://tracker.example.com/item",
				"https://tracker.example.com/item?id=1",
			},
		},
		{
			name: "embedded redirect url not double extracted",
			text: "Login: https://auth.example.com/login?next=https://tracker.example.com/item?id=42",
			want: []string{
				"https://auth.example.com/login?next=https://tracker.example.com/item?id=42",
			},
		},
		{
			name: "ignores mid-word non-boundary and invalid schemes",
			text: "foohttps://bad.example.com ftp://files.example.com/a https://",
			want: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ExtractHTTPURLs(tc.text)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("ExtractHTTPURLs() = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestCanonicalURLBase(t *testing.T) {
	tests := []struct {
		raw  string
		want string
		ok   bool
	}{
		{"HTTPS://Tracker.Example.COM:443/item/?id=42#top", "https://tracker.example.com/item", true},
		{"http://Tracker.Example.COM:80/item/", "http://tracker.example.com/item", true},
		{"https://tracker.example.com:8443/item/", "https://tracker.example.com:8443/item", true},
		{"https://tracker.example.com", "https://tracker.example.com/", true},
		{"https://tracker.example.com/", "https://tracker.example.com/", true},
		{"https://[::1]:443/api/v1/", "https://[::1]/api/v1", true},
		{"https://[::1]:8443/api/v1", "https://[::1]:8443/api/v1", true},
		{"not-a-url", "", false},
	}
	for _, tc := range tests {
		got, ok := CanonicalURLBase(tc.raw)
		if ok != tc.ok || got != tc.want {
			t.Errorf("CanonicalURLBase(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
}

func TestIsTrackingQueryParam(t *testing.T) {
	ignored := []struct {
		key  string
		vals []string
	}{
		{"utm_source", []string{"chat"}},
		{"UTM_CAMPAIGN", []string{"launch"}},
		{"spm", []string{"a.b.c"}},
		{"share_token", []string{"tok123"}},
		{"ref", []string{"nav"}},
		{"fbclid", []string{"abc"}},
		{"gclid", []string{"abc"}},
		{"dclid", []string{"abc"}},
		{"msclkid", []string{"abc"}},
		{"yclid", []string{"abc"}},
		{"igshid", []string{"abc"}},
		{"mc_cid", []string{"1"}},
		{"mc_eid", []string{"2"}},
		{"si", []string{"xyz"}},
		{"_hsenc", []string{"h1"}},
		{"_hsmi", []string{"h2"}},
		{"mkt_tok", []string{"m1"}},
		{"from", []string{"from_copylink"}},
		{"FROM", []string{"copylink"}},
		{"from", []string{"lark_share"}},
		{"from", []string{"copy_link"}},
		{"from", []string{"share"}},
	}
	for _, tc := range ignored {
		if !IsTrackingQueryParam(tc.key, tc.vals) {
			t.Errorf("IsTrackingQueryParam(%q, %v) = false, want true", tc.key, tc.vals)
		}
	}

	substantive := []struct {
		key  string
		vals []string
	}{
		{"id", []string{"98765"}},
		{"view", []string{"detail"}},
		{"sheet", []string{"s1"}},
		{"tab", []string{"overview"}},
		{"from", []string{"2026-12-01"}},
		{"from", []string{"item-42"}},
		{"from", []string{"from_copylink", "2026-12-01"}},
	}
	for _, tc := range substantive {
		if IsTrackingQueryParam(tc.key, tc.vals) {
			t.Errorf("IsTrackingQueryParam(%q, %v) = true, want false", tc.key, tc.vals)
		}
	}
}

func TestFindTruncatedURLs(t *testing.T) {
	t.Run("detects bare and partial truncation with trust order and cap 3", func(t *testing.T) {
		sourceA := []string{
			"https://tracker.example.com/item?id=101&view=detail&utm_source=lark",
			"https://tracker.example.com/item?id=101&view=detail",
			"https://tracker.example.com/item?id=102&view=detail",
		}
		sourceB := []string{
			"https://tracker.example.com/item?id=103&view=detail",
			"https://tracker.example.com/item?id=104&view=detail",
		}
		matches := FindTruncatedURLs("Please check https://tracker.example.com/item before noon.", sourceA, sourceB)
		if len(matches) != 1 {
			t.Fatalf("len(matches) = %d, want 1 (%+v)", len(matches), matches)
		}
		m := matches[0]
		if m.URL() != "https://tracker.example.com/item" {
			t.Fatalf("URL = %q", m.URL())
		}
		if wantKeys := []string{"id", "view"}; !slices.Equal(m.MissingQueryKeys(), wantKeys) {
			t.Fatalf("MissingQueryKeys = %v, want %v", m.MissingQueryKeys(), wantKeys)
		}
		wantAuth := []string{
			"https://tracker.example.com/item?id=101&view=detail",
			"https://tracker.example.com/item?id=102&view=detail",
			"https://tracker.example.com/item?id=103&view=detail",
		}
		if !slices.Equal(m.AuthoritativeURLs(), wantAuth) {
			t.Fatalf("AuthoritativeURLs = %v, want %v", m.AuthoritativeURLs(), wantAuth)
		}
	})

	t.Run("lower-trust historical partial url cannot blind higher-trust accepted full url", func(t *testing.T) {
		sourceA := []string{"https://tracker.example.com/item?id=101&view=detail"}
		sourceB := []string{"https://tracker.example.com/item?id=101"}
		matches := FindTruncatedURLs("Check https://tracker.example.com/item?id=101", sourceA, sourceB)
		if len(matches) != 1 {
			t.Fatalf("Source B partial URL must not blind Source A full URL: got %+v", matches)
		}
		if !slices.Equal(matches[0].MissingQueryKeys(), []string{"view"}) {
			t.Fatalf("MissingQueryKeys = %v, want [view]", matches[0].MissingQueryKeys())
		}
	})

	t.Run("preserves fragment when preferring tracking-free duplicate", func(t *testing.T) {
		sourceA := []string{"https://docs.example.test/doc/a?sheet=s1&utm_source=lark#secA"}
		sourceB := []string{"https://docs.example.test/doc/a?sheet=s1#secB"}
		matches := FindTruncatedURLs("See https://docs.example.test/doc/a", sourceA, sourceB)
		if len(matches) != 1 || len(matches[0].AuthoritativeURLs()) != 1 {
			t.Fatalf("unexpected matches: %+v", matches)
		}
		if got := matches[0].AuthoritativeURLs()[0]; got != sourceA[0] {
			t.Fatalf("Source B fragment overwrote Source A: got %q, want %q", got, sourceA[0])
		}
	})

	t.Run("authoritative entry with trailing cjk or prose punctuation is cleanly extracted", func(t *testing.T) {
		auth := []string{"https://tracker.example.com/item?id=42。", "https://docs.example.test/doc/x?sheet=s1)"}
		matches := FindTruncatedURLs("Check https://tracker.example.com/item and https://docs.example.test/doc/x", auth)
		if len(matches) != 2 {
			t.Fatalf("expected 2 matches, got %+v", matches)
		}
		if matches[0].AuthoritativeURLs()[0] != "https://tracker.example.com/item?id=42" {
			t.Fatalf("trailing CJK punctuation leaked into authoritative URL: %v", matches[0].AuthoritativeURLs())
		}
		if matches[1].AuthoritativeURLs()[0] != "https://docs.example.test/doc/x?sheet=s1" {
			t.Fatalf("trailing paren leaked into authoritative URL: %v", matches[1].AuthoritativeURLs())
		}
	})

	t.Run("whitespace-only query value is ignored", func(t *testing.T) {
		auth := []string{"https://metrics.example.com/report?from=%20"}
		if got := FindTruncatedURLs("Report: https://metrics.example.com/report", auth); len(got) != 0 {
			t.Fatalf("whitespace-only query param must not trigger truncation: %+v", got)
		}
		if q, ok := SubstantiveQueryParams("https://metrics.example.com/report?from=%20"); !ok || len(q) != 0 {
			t.Fatalf("SubstantiveQueryParams whitespace-only = (%v, %v), want empty", q, ok)
		}
	})

	t.Run("detects partial truncation when overlapping key matches", func(t *testing.T) {
		auth := []string{"https://tracker.example.com/item?id=101&view=detail&tab=logs"}
		matches := FindTruncatedURLs("Link: https://tracker.example.com/item?id=101", auth)
		if len(matches) != 1 {
			t.Fatalf("len(matches) = %d, want 1", len(matches))
		}
		if want := []string{"tab", "view"}; !slices.Equal(matches[0].MissingQueryKeys(), want) {
			t.Fatalf("MissingQueryKeys = %v, want %v", matches[0].MissingQueryKeys(), want)
		}
	})

	t.Run("no false positive when only tracking params stripped", func(t *testing.T) {
		auth := []string{"https://docs.example.test/doc/abc?sheet=s1&utm_source=chat&from=from_copylink&spm=1.2"}
		if got := FindTruncatedURLs("Doc: https://docs.example.test/doc/abc?sheet=s1", auth); len(got) != 0 {
			t.Fatalf("unexpected truncation match on tracking strip: %+v", got)
		}
		authTrackingOnly := []string{"https://docs.example.test/doc/xyz?utm_medium=share&from=copylink"}
		if got := FindTruncatedURLs("Doc: https://docs.example.test/doc/xyz", authTrackingOnly); len(got) != 0 {
			t.Fatalf("unexpected truncation match when authoritative only has tracking params: %+v", got)
		}
	})

	t.Run("substantive from value is protected", func(t *testing.T) {
		auth := []string{"https://metrics.example.com/report?from=2026-12-01&to=2026-12-10"}
		matches := FindTruncatedURLs("Report: https://metrics.example.com/report?to=2026-12-10", auth)
		if len(matches) != 1 || !slices.Equal(matches[0].MissingQueryKeys(), []string{"from"}) {
			t.Fatalf("expected missing [from], got %+v", matches)
		}
		if got := FindTruncatedURLs("Report: https://metrics.example.com/report?from=2026-12-05&to=2026-12-10", auth); len(got) != 0 {
			t.Fatalf("distinct substantive from value should not trigger: %+v", got)
		}
	})

	t.Run("no false positive on distinct item id or same-tier exact substantive match or superset", func(t *testing.T) {
		auth := []string{
			"https://tracker.example.com/item?id=111&view=detail",
			"https://tracker.example.com/item?id=111",
		}
		if got := FindTruncatedURLs("Item 222: https://tracker.example.com/item?id=222", auth); len(got) != 0 {
			t.Fatalf("distinct id should not trigger: %+v", got)
		}
		if got := FindTruncatedURLs("Exact auth item: https://tracker.example.com/item?id=111", auth); len(got) != 0 {
			t.Fatalf("exact match to same-tier non-empty authoritative url should not trigger: %+v", got)
		}
		if got := FindTruncatedURLs("Superset: https://tracker.example.com/item?id=111&view=detail&extra=1", auth); len(got) != 0 {
			t.Fatalf("superset should not trigger: %+v", got)
		}
	})

	t.Run("canonical scheme host default port and trailing slash normalization", func(t *testing.T) {
		auth := []string{"HTTPS://Tracker.Example.COM:443/item/?id=42&tab=details"}
		matches := FindTruncatedURLs("Check https://tracker.example.com/item", auth)
		if len(matches) != 1 {
			t.Fatalf("expected canonical match, got %+v", matches)
		}
		// Non-default port must not collide.
		if got := FindTruncatedURLs("Check https://tracker.example.com:8443/item", auth); len(got) != 0 {
			t.Fatalf("non-default port should not collide: %+v", got)
		}
	})

	t.Run("malformed percent escape in query does not drop valid keys", func(t *testing.T) {
		auth := []string{"https://tracker.example.com/item?id=42&note=100%ZZ"}
		matches := FindTruncatedURLs("Check https://tracker.example.com/item", auth)
		if len(matches) != 1 || !slices.Equal(matches[0].MissingQueryKeys(), []string{"id", "note"}) {
			t.Fatalf("expected [id note] missing, got %+v", matches)
		}
	})
}

func TestFilterTruncatedMemoryLinks(t *testing.T) {
	accepted := []string{
		"https://tracker.example.com/item?id=98765&view=detail",
		"https://docs.example.test/doc/bare",
	}

	t.Run("drops truncated url when accepted full url exists", func(t *testing.T) {
		got := FilterTruncatedMemoryLinks(
			[]string{
				"https://tracker.example.com/item",
				"https://tracker.example.com/item?id=98765",
				"https://other.example.com/page",
			},
			accepted,
			nil,
		)
		want := []string{"https://other.example.com/page"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("preserves distinct full url and bare-to-full upgrade", func(t *testing.T) {
		got := FilterTruncatedMemoryLinks(
			[]string{
				"https://tracker.example.com/item?id=55555&view=detail",
				"https://docs.example.test/doc/bare?sheet=s2",
			},
			accepted,
			nil,
		)
		want := []string{
			"https://tracker.example.com/item?id=55555&view=detail",
			"https://docs.example.test/doc/bare?sheet=s2",
		}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("superseding accepted record preserves full url instead of downgrading", func(t *testing.T) {
		got := FilterTruncatedMemoryLinks(
			[]string{"https://tracker.example.com/item"},
			accepted,
			[]string{"https://tracker.example.com/item?id=98765&view=detail"},
		)
		want := []string{"https://tracker.example.com/item?id=98765&view=detail"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("drops bare duplicate within same incoming batch when full url is present", func(t *testing.T) {
		got := FilterTruncatedMemoryLinks(
			[]string{
				"https://tracker.example.com/new",
				"https://tracker.example.com/new?id=10&tab=summary",
			},
			nil,
			nil,
		)
		want := []string{"https://tracker.example.com/new?id=10&tab=summary"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("preserves tracking-stripped full url", func(t *testing.T) {
		got := FilterTruncatedMemoryLinks(
			[]string{"https://tracker.example.com/item?id=98765&view=detail"},
			[]string{"https://tracker.example.com/item?id=98765&view=detail&utm_source=lark&from=from_copylink"},
			nil,
		)
		want := []string{"https://tracker.example.com/item?id=98765&view=detail"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})
}
