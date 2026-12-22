package voice

import (
	"strings"
	"testing"

	proto "github.com/nwverse/persona-extensions/extensions/voice/internal/hubapi"
)

func TestSessionReviewCardSpeaksConciseSummaryAndResolvesFullKey(t *testing.T) {
	fullQuestion := "Independent review\n2 findings · 1 blocking · codex (gpt-5)\n\n1. P0 `login.go:11` Long markdown diff body that should not be read aloud"
	reviewIx := proto.Interaction{
		ID:        "review_v1",
		MachineID: "m",
		SessionID: "a1",
		Kind:      proto.IxQuestion,
		ToolName:  sessionReviewTool,
		Format:    "markdown",
		Summary:   "2 findings · 1 blocking · codex (gpt-5)",
		Questions: []proto.Question{{
			Question: fullQuestion,
			Header:   "Review complete",
			Options: []proto.QuestionOption{
				{Label: "Send to agent"},
				{Label: "Dismiss", Action: proto.QuestionOptionDefer},
			},
		}},
	}

	// Snapshot cardOf uses concise summary, not the long markdown body.
	vc := cardOf(reviewIx)
	if vc.Text != "2 findings · 1 blocking · codex (gpt-5)" {
		t.Fatalf("cardOf.Text = %q, want concise summary", vc.Text)
	}

	// Voice ask reads concise summary (never the long markdown body) and resolves using the full q.Question key.
	hub := agentHub(t)
	hub.sessions["a1"].status = "working"
	up := boundUpstream(t, false)
	pl := testPlugin(t, liveProvider(up), hub.server(t))
	a := dialApp(t, pl, boundStart("a1", nil))
	a.until(ofType("ready"))
	hub.subscribed("a1")
	hub.raise(reviewIx)

	asked := content(up.nextMatch(saying("2 findings")))
	if strings.Contains(asked, "Long markdown diff body") {
		t.Fatalf("voice read full markdown report aloud: %s", asked)
	}
	if !strings.Contains(asked, "Send to agent") || !strings.Contains(asked, "Dismiss") {
		t.Fatalf("voice prompt missing options: %s", asked)
	}
	a.until(askFrom("review_v1", askAsking, ""))

	a.send(map[string]any{"type": "text", "text": "第一个"})
	a.until(askFrom("review_v1", askAnswered, byVoice))
	res := hub.resolutions()
	if len(res) != 1 || res[0].ID != "review_v1" || res[0].Res.Answers[fullQuestion] != "Send to agent" {
		t.Fatalf("resolved = %+v, want full question key mapped to Send to agent", res)
	}
}

func TestSessionReviewEmptySummarySafeFallback(t *testing.T) {
	t.Run("empty summary uses header and never reads long markdown body", func(t *testing.T) {
		ix := proto.Interaction{
			ID:       "review_v2",
			Kind:     proto.IxQuestion,
			ToolName: sessionReviewTool,
			Summary:  "   ",
			Questions: []proto.Question{{
				Question: "Independent review\n\n## Finding 1\nLONG_SECRET_DIFF_BODY",
				Header:   "Review complete",
			}},
		}
		vc := cardOf(ix)
		if vc.Text != "Review complete" || strings.Contains(vc.Text, "LONG_SECRET_DIFF_BODY") {
			t.Fatalf("cardOf.Text = %q, want Review complete without body", vc.Text)
		}
	})

	t.Run("empty summary and empty header with blank leading lines uses first non-empty line only", func(t *testing.T) {
		ix := proto.Interaction{
			ID:       "review_v3",
			Kind:     proto.IxQuestion,
			ToolName: sessionReviewTool,
			Questions: []proto.Question{{
				Question: "  \r\n\nIndependent review\r\n\nLONG_MARKDOWN_REPORT_BODY",
			}},
		}
		vc := cardOf(ix)
		if vc.Text != "Independent review" || strings.Contains(vc.Text, "LONG_MARKDOWN_REPORT_BODY") {
			t.Fatalf("cardOf.Text = %q, want Independent review without body", vc.Text)
		}
	})

	t.Run("plan and decision second opinion keep concise single-sentence summary", func(t *testing.T) {
		for _, kind := range []proto.ReviewKind{proto.ReviewKindPlan, proto.ReviewKindDecision} {
			ix := proto.Interaction{
				ID:                "so_v_" + string(kind),
				Kind:              proto.IxQuestion,
				ToolName:          sessionReviewTool,
				ReviewKind:        kind,
				ReviewContentHash: "sha256:" + strings.Repeat("b", 64),
				Summary:           "No blocking issues found; check uncovered scope.",
				ReviewReport:      "### Uncovered Scope\n- LONG_MARKDOWN_SECOND_OPINION_BODY",
				Questions: []proto.Question{{
					Question: "Second opinion\n\n### Findings\nLONG_MARKDOWN_SECOND_OPINION_BODY",
					Header:   "Second opinion",
				}},
			}
			vc := cardOf(ix)
			if vc.Text != ix.Summary || strings.Contains(vc.Text, "LONG_MARKDOWN_SECOND_OPINION_BODY") {
				t.Fatalf("%s: cardOf.Text = %q, want concise summary %q", kind, vc.Text, ix.Summary)
			}
		}
	})
}
