package budget

import (
	"strings"
	"testing"
	"unicode"
)

func TestEnglishBudgetAndSpikeAlerts(t *testing.T) {
	f := Open("")
	f.SetLocale("en-US")
	if err := f.Set(Budget{Span: Daily, Limit: 1000}); err != nil {
		t.Fatal(err)
	}
	now := nowAt("2026-11-13 12:00")

	// 80% warning in English
	got, err := f.Alerts(stateWith("2026-11-13 09 alpha 850"), now, loc)
	if err != nil || len(got) != 1 {
		t.Fatalf("80%% alert: %+v %v", got, err)
	}
	if got[0].Title != "Today's budget for all models is 80% used" {
		t.Errorf("80%% title = %q", got[0].Title)
	}
	if got[0].Body != "Used 850 / 1,000 tokens today." {
		t.Errorf("80%% body = %q", got[0].Body)
	}

	// 100% reached in English
	got, err = f.Alerts(stateWith("2026-11-13 09 alpha 1200"), now, loc)
	if err != nil || len(got) != 1 {
		t.Fatalf("100%% alert: %+v %v", got, err)
	}
	if got[0].Title != "Today's budget for all models reached" {
		t.Errorf("100%% title = %q", got[0].Title)
	}

	// Spike alert in English
	st := stateWith(
		"2026-11-12 12 alpha 200",
		"2026-11-13 12 alpha 2000",
	)
	got, err = f.AlertsForLocale(st, now, loc, "en")
	if err != nil || len(got) != 1 {
		t.Fatalf("spike alert: %+v %v", got, err)
	}
	if got[0].Title != "Unusual hourly usage for model alpha" {
		t.Errorf("spike title = %q", got[0].Title)
	}
	if !strings.Contains(got[0].Body, "2,000 tokens this hour") || !strings.Contains(got[0].Body, "10x the 7-day average") {
		t.Errorf("spike body = %q", got[0].Body)
	}
	for _, r := range got[0].Title + got[0].Body {
		if unicode.Is(unicode.Han, r) {
			t.Errorf("English spike alert contains Chinese: %q / %q", got[0].Title, got[0].Body)
			break
		}
	}
}
