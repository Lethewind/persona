package secondopinion

import (
	"encoding/json"
	"testing"
)

func TestParseModelReviewPrioritizesBlockingAndFiltersEmpty(t *testing.T) {
	t.Run("6th blocking finding is preserved over lower-severity items", func(t *testing.T) {
		payload := map[string]any{
			"outcome": "no_blocking_found",
			"summary": "Review summary",
			"findings": []map[string]string{
				{"severity": "note", "title": "Note 1", "detail": "d1"},
				{"severity": "concern", "title": "Concern 1", "detail": "d2"},
				{"severity": "note", "title": "Note 2", "detail": "d3"},
				{"severity": "concern", "title": "Concern 2", "detail": "d4"},
				{"severity": "note", "title": "Note 3", "detail": "d5"},
				{"severity": "blocking", "title": "Blocker 6", "detail": "Critical data loss"},
			},
			"uncovered_scope": []string{"runtime"},
		}
		raw, _ := json.Marshal(payload)
		outcome, _, findings, _, err := parseModelReview(string(raw), "en")
		if err != nil {
			t.Fatalf("parseModelReview: %v", err)
		}
		if outcome != SecondOpinionBlockingFound {
			t.Fatalf("outcome = %q, want blocking_found", outcome)
		}
		if len(findings) != 5 {
			t.Fatalf("len(findings) = %d, want 5", len(findings))
		}
		if findings[0].Severity != FindingSeverityBlocking || findings[0].Title != "Blocker 6" {
			t.Fatalf("findings[0] = %+v, want Blocker 6 first", findings[0])
		}
		// Stable ordering within same severity: Concern 1 before Concern 2, Note 1 before Note 2.
		if findings[1].Title != "Concern 1" || findings[2].Title != "Concern 2" || findings[3].Title != "Note 1" || findings[4].Title != "Note 2" {
			t.Fatalf("unexpected stable ordering: %+v", findings)
		}
	})

	t.Run("empty blocking item does not emit blocking_found with empty findings", func(t *testing.T) {
		raw := `{"outcome":"blocking_found","summary":"ok","findings":[{"severity":"blocking","title":"  ","detail":""}],"uncovered_scope":[]}`
		outcome, _, findings, uncovered, err := parseModelReview(raw, "en")
		if err != nil {
			t.Fatalf("parseModelReview: %v", err)
		}
		if len(findings) != 0 {
			t.Fatalf("expected 0 findings, got %+v", findings)
		}
		if outcome != SecondOpinionNoBlockingFound {
			t.Fatalf("outcome = %q, want no_blocking_found", outcome)
		}
		if len(uncovered) == 0 {
			t.Fatal("expected non-empty uncovered_scope fallback when no_blocking_found")
		}
	})
}

func TestParseModelReviewExtractsJSONWithProseBracesAndInlineFences(t *testing.T) {
	t.Run("prose containing braces before and after JSON", func(t *testing.T) {
		raw := "Reviewed {config.go, main.go}:\n```json\n" +
			`{"outcome":"blocking_found","summary":"Guard missing","findings":[{"severity":"blocking","title":"Missing nil check","detail":"Check ctx before deref"}],"uncovered_scope":["runtime"]}` +
			"\n```\nNote: also verify {err} propagation."
		outcome, summary, findings, uncovered, err := parseModelReview(raw, "en")
		if err != nil {
			t.Fatalf("parseModelReview failed on prose with braces: %v", err)
		}
		if outcome != SecondOpinionBlockingFound || summary != "Guard missing" || len(findings) != 1 || len(uncovered) != 1 {
			t.Fatalf("unexpected result: outcome=%q summary=%q findings=%+v uncovered=%v", outcome, summary, findings, uncovered)
		}
	})

	t.Run("unclosed outer fence with inline code fence inside finding detail", func(t *testing.T) {
		raw := "```json\n" +
			`{"outcome":"blocking_found","summary":"Nil deref","findings":[{"severity":"blocking","title":"Guard nil","detail":"Fix:\n` + "```go\\nif x == nil { return }\\n```" + `"}],"uncovered_scope":[]}`
		outcome, summary, findings, _, err := parseModelReview(raw, "en")
		if err != nil {
			t.Fatalf("parseModelReview failed on inline code fence inside JSON string: %v", err)
		}
		if outcome != SecondOpinionBlockingFound || summary != "Nil deref" || len(findings) != 1 {
			t.Fatalf("unexpected result: outcome=%q summary=%q findings=%+v", outcome, summary, findings)
		}
	})

	t.Run("incidental JSON object in preamble before review payload", func(t *testing.T) {
		raw := "With payload {\"id\": 42} the handler crashes.\n\n" +
			`{"outcome":"blocking_found","summary":"Crash on id=42","findings":[{"severity":"blocking","title":"Panic","detail":"Nil map write"}],"uncovered_scope":["load"]}`
		outcome, summary, findings, _, err := parseModelReview(raw, "en")
		if err != nil {
			t.Fatalf("parseModelReview failed with incidental JSON snippet in prose: %v", err)
		}
		if outcome != SecondOpinionBlockingFound || summary != "Crash on id=42" || len(findings) != 1 {
			t.Fatalf("unexpected result: outcome=%q summary=%q findings=%+v", outcome, summary, findings)
		}
	})

	t.Run("truncated invalid JSON still returns error", func(t *testing.T) {
		raw := "```json\n{\"outcome\":\"blocking_found\",\"summary\":\"cut off"
		if _, _, _, _, err := parseModelReview(raw, "en"); err == nil {
			t.Fatal("expected error for truncated JSON")
		}
	})
}
