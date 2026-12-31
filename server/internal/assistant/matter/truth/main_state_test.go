package truth

import (
	"html"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/prompts"
)

func TestMainStateOrderAndLocalDay(t *testing.T) {
	now := time.Date(2026, 6, 2, 0, 30, 0, 0, time.FixedZone("owner", 3600))
	var s MainState
	if got := s.Summary(); got != "" {
		t.Fatalf("empty state: %q", got)
	}
	s.Today(now, now.Add(-time.Hour).UTC(), "old", "yesterday")
	s.Today(now, now.Add(time.Hour), "future", "future")
	s.Today(now, now.Add(-time.Minute).UTC(), "active", "verify")
	s.Followup(now.Add(3*time.Hour), "later", "later")
	s.Followup(now.Add(time.Hour), "soon", "soon")
	s.Followup(now.Add(2*time.Hour), "next", "next")
	s.Decision(now, "b", "second")
	s.Decision(now.Add(-time.Minute), "c", "older")
	s.Decision(now, "a", "first")
	s.Concern(now, "a", "  check\nagain ")
	const want = "[user decision] first\n[user decision] second\n[open concern] check again\n[follow-up] 2026-06-02T01:30:00+01:00 soon\n[follow-up] 2026-06-02T02:30:00+01:00 next\n[today] verify"
	if got := s.Summary(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestMainStateBoundedAfterEscaping(t *testing.T) {
	now := time.Unix(100, 0)
	var s MainState
	for _, id := range []string{"a", "b", "c"} {
		text := id + strings.Repeat("🍃<&", 2000)
		s.Decision(now, id, text)
		s.Concern(now, id, text)
		s.Followup(now, id, text)
		s.Today(now, now, id, text)
	}
	state := s.Summary()
	escaped := html.EscapeString(state)
	if !utf8.ValidString(state) || len(escaped) > 1024 || strings.Count(state, "…") != 8 {
		t.Fatalf("invalid state: %q", state)
	}
	for _, line := range strings.Split(escaped, "\n") {
		if len(line) > 120 {
			t.Errorf("oversized line: %q", line)
		}
	}
	data := prompts.CompactRecovery{MainState: state, State: []prompts.RecoveryEntry{{Source: "project", Text: strings.Repeat("x", 5000)}}}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		got := Assemble(lang, "checkpoint", data, compactRecoveryBytes, false)
		if len(got) > compactRecoveryBytes || strings.Count(got, escaped) != 1 {
			t.Errorf("%s recovery: %q", lang, got)
		}
	}
}
