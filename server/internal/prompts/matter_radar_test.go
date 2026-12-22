package prompts

import (
	"strings"
	"testing"
)

func TestMatterRadarGoldens(t *testing.T) {
	const want = "Open matters 1, unassigned 0, overdue handoffs 0, background jobs 2 (alerts 0)"
	for _, lang := range []string{"English", "", "日本語"} {
		r := MatterRadar{Language: lang, Matters: 1, Jobs: 2}
		if got := RenderMatterRadar(r, false); got != want {
			t.Fatalf("%q: %q", lang, got)
		}
		if got := RenderMatterRadar(r, true); got != "" {
			t.Fatal(got)
		}
		r.Alerts = 1
		for range 20 {
			r.Items = append(r.Items, MatterAlert{Kind: "job", Title: strings.Repeat("a", 70)})
		}
		if got := RenderMatterRadar(r, true); len(got) > 1200 || !strings.Contains(got, "- job") {
			t.Fatal(got)
		}
	}
}

func TestMatterWakeGoldens(t *testing.T) {
	for _, tc := range []struct{ lang, notice, main string }{
		{"English", "This task has no active next step. Check progress and arrange a continuation. Use English for owner-facing text.", "2 open tasks still have no next step after 30 minutes. Check with their supervisors. Use English for owner-facing text."},
		{"", "This task has no active next step. Check progress and arrange a continuation. Use Simplified Chinese for owner-facing text.", "2 open tasks still have no next step after 30 minutes. Check with their supervisors. Use Simplified Chinese for owner-facing text."},
		{"日本語", "This task has no active next step. Check progress and arrange a continuation. Use Japanese for owner-facing text.", "2 open tasks still have no next step after 30 minutes. Check with their supervisors. Use Japanese for owner-facing text."},
	} {
		if got := RenderMatterWake(tc.lang, 1, false); got != tc.notice {
			t.Fatal(got)
		}
		if got := RenderMatterWake(tc.lang, 2, true); got != tc.main {
			t.Fatal(got)
		}
	}
}
