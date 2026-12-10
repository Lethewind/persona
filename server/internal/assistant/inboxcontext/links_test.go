package inboxcontext

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestResolveSuggestionLinksExplicitAndAliases(t *testing.T) {
	longTitle := strings.Repeat("A", 110)
	explicit := []assistantwire.InboxSuggestionLink{
		{Title: "  Rollout\nSheet  ", URL: "https://docs.example.com/sheets/s1"},
		{Title: "Duplicate", URL: "HTTPS://DOCS.EXAMPLE.COM/sheets/s1"},
		{Title: "Unsafe JS", URL: "javascript:alert(1)"},
		{Title: "Unsafe File", URL: "file:///etc/passwd"},
		{Title: "Creds", URL: "https://user:pass@example.com/secret"},
		{Title: "Control", URL: "https://example.com/bad\x07path"},
		{Title: "", URL: "http://status.example.com/runs/42"},
		{Title: longTitle, URL: "https://github.com/org/repo/pull/99"},
	}
	aliases := []assistantwire.InboxSuggestionLink{
		{Title: "PR 100", URL: "https://github.com/org/repo/pull/100"},
		{Title: "Board", URL: "https://board.example.com/q4"},
		{Title: "Sixth dropped", URL: "https://board.example.com/q5"},
	}

	got := ResolveSuggestionLinks(explicit, aliases, "https://ignored-when-explicit.example.com/x", "")
	if len(got) != MaxSuggestionLinks {
		t.Fatalf("len = %d, want %d: %+v", len(got), MaxSuggestionLinks, got)
	}
	if got[0] != (assistantwire.InboxSuggestionLink{Title: "Rollout Sheet", URL: "https://docs.example.com/sheets/s1"}) {
		t.Errorf("got[0] = %+v", got[0])
	}
	if got[1] != (assistantwire.InboxSuggestionLink{Title: "status.example.com/runs/42", URL: "http://status.example.com/runs/42"}) {
		t.Errorf("got[1] = %+v", got[1])
	}
	if utf8.RuneCountInString(got[2].Title) != MaxSuggestionLinkTitleRunes {
		t.Errorf("got[2].Title runes = %d, want %d", utf8.RuneCountInString(got[2].Title), MaxSuggestionLinkTitleRunes)
	}
	if got[3].URL != "https://github.com/org/repo/pull/100" || got[4].URL != "https://board.example.com/q4" {
		t.Errorf("unexpected alias links: %+v", got[3:])
	}
}

func TestResolveSuggestionLinksFallbackFromUntruncatedNoteAndText(t *testing.T) {
	// Place artifact links past 600 runes in note to verify extraction runs before note clipping.
	prefix := strings.Repeat("Summary context detail. ", 30) // > 700 chars
	note := prefix +
		"Artifacts: [Release Tracker](https://docs.example.com/base/tracker_1), " +
		"wiki https://en.wikipedia.org/wiki/Canary_(deployment)，" +
		"insecure http://plain.example.com/skip-in-fallback, " +
		"PR https://github.com/org/repo/pull/123. " +
		"Dup https://docs.example.com/base/tracker_1."
	text := "Shared the tracker: https://docs.example.com/doc/spec_2) and " +
		"[Dashboard](https://metrics.example.com/d/1) plus " +
		"https://metrics.example.com/d/2 and https://metrics.example.com/d/3"

	got := ResolveSuggestionLinks(nil, nil, text, note)
	want := []assistantwire.InboxSuggestionLink{
		{Title: "Release Tracker", URL: "https://docs.example.com/base/tracker_1"},
		{Title: "en.wikipedia.org/wiki/Canary_(deployment)", URL: "https://en.wikipedia.org/wiki/Canary_(deployment)"},
		{Title: "github.com/pull/123", URL: "https://github.com/org/repo/pull/123"},
		{Title: "Dashboard", URL: "https://metrics.example.com/d/1"},
		{Title: "docs.example.com/doc/spec_2", URL: "https://docs.example.com/doc/spec_2"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("fallback links =\n%+v\nwant\n%+v", got, want)
	}
}

func TestResolveSuggestionLinksRejectsOversizedAndEmpty(t *testing.T) {
	tooLong := "https://example.com/" + strings.Repeat("x", MaxSuggestionLinkURLBytes)
	got := ResolveSuggestionLinks([]assistantwire.InboxSuggestionLink{{Title: "Big", URL: tooLong}}, nil, "no urls here", "still none")
	if got != nil {
		t.Fatalf("expected nil, got %+v", got)
	}
}
