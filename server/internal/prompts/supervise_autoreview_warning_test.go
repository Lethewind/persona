package prompts_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
)

func TestRenderSuperviseAutoReviewWarnings(t *testing.T) {
	t.Run("failed keeps verbatim phrase and appends strong warning", func(t *testing.T) {
		got := prompts.RenderSupervise(prompts.Supervise{
			Entries: []prompts.SuperviseEntry{{
				ID: "todo_1", Title: "Fix parser", Kind: "review",
				Review: &prompts.SuperviseReviewed{State: "failed", Error: "timeout"},
			}},
		})
		for _, want := range []string{
			"\u6ca1\u8bc4\u5ba1\u6210\uff08timeout\uff09",
			"WARNING: independent automatic review did NOT complete; do NOT treat this as passed or self-merge. Re-run review in an isolated worktree or commission an independent heterogeneous review before merge/acceptance.",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("missing %q in:\n%s", want, got)
			}
		}
		if strings.Contains(got, "same-model self-review") {
			t.Fatalf("unexpected same-model warning:\n%s", got)
		}
	})

	for _, state := range []string{"clean", "blocking"} {
		t.Run("same_model_warning on "+state, func(t *testing.T) {
			got := prompts.RenderSupervise(prompts.Supervise{
				Entries: []prompts.SuperviseEntry{{
					ID: "todo_2", Title: "Refactor auth", Kind: "review",
					Review: &prompts.SuperviseReviewed{
						State:            state,
						Count:            1,
						Blocking:         1,
						SameModelWarning: true,
						ReviewerModel:    "claude (claude-opus-5-5)",
						WorkerModel:      "claude (claude-opus-5-5)",
					},
				}},
			})
			want := "WARNING: same-model self-review: claude (claude-opus-5-5) matches worker claude (claude-opus-5-5); no heterogeneous fallback candidate was available — verify independently before merge/acceptance."
			if !strings.Contains(got, want) {
				t.Fatalf("missing %q in:\n%s", want, got)
			}
		})
	}

	t.Run("failed with same_model_warning avoids duplicate WARNING prefix", func(t *testing.T) {
		got := prompts.RenderSupervise(prompts.Supervise{
			Entries: []prompts.SuperviseEntry{{
				ID: "todo_2b", Title: "Fix gate", Kind: "review",
				Review: &prompts.SuperviseReviewed{
					State:            "failed",
					Error:            "timeout",
					SameModelWarning: true,
					ReviewerModel:    "claude (claude-opus-5-5)",
					WorkerModel:      "claude (claude-opus-5-5)",
				},
			}},
		})
		if strings.Count(got, "WARNING:") != 1 {
			t.Fatalf("expected exactly one WARNING prefix, got:\n%s", got)
		}
		for _, want := range []string{
			"\u6ca1\u8bc4\u5ba1\u6210\uff08timeout\uff09",
			"WARNING: independent automatic review did NOT complete",
			"Note: same-model self-review: claude (claude-opus-5-5) matches worker claude (claude-opus-5-5); no heterogeneous fallback candidate was available",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("missing %q in:\n%s", want, got)
			}
		}
	})

	t.Run("same_model_warning falls back to same launcher wording when models empty", func(t *testing.T) {
		got := prompts.RenderSupervise(prompts.Supervise{
			Entries: []prompts.SuperviseEntry{{
				ID: "todo_3", Title: "Tighten check", Kind: "review",
				Review: &prompts.SuperviseReviewed{State: "clean", SameModelWarning: true},
			}},
		})
		want := "WARNING: same-model self-review: same launcher matches worker; no heterogeneous fallback candidate was available — verify independently before merge/acceptance."
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	})

	t.Run("clean without SameModelWarning matches supervise.digest.golden review line verbatim", func(t *testing.T) {
		got := prompts.RenderSupervise(prompts.Supervise{
			Entries: []prompts.SuperviseEntry{{
				ID: "todo_1", Title: "Fix", Kind: "review",
				Review: &prompts.SuperviseReviewed{State: "clean", Count: 1, Findings: "1. P2 minor"},
			}},
		})
		if strings.Contains(got, "WARNING:") || strings.Contains(got, "same-model self-review") {
			t.Fatalf("unexpected warning in clean heterogeneous review:\n%s", got)
		}
		var reviewLine string
		for _, line := range strings.Split(got, "\n") {
			if strings.Contains(line, "\u72ec\u7acb\u8bc4\u5ba1") {
				reviewLine = line
				break
			}
		}
		if reviewLine == "" {
			t.Fatalf("rendered output missing review line:\n%s", got)
		}
		goldenBytes, err := os.ReadFile(filepath.Join("..", "assistant", "testdata", "prompts", "supervise.digest.golden"))
		if err != nil {
			t.Fatalf("read supervise.digest.golden: %v", err)
		}
		if !strings.Contains(string(goldenBytes), "\n"+reviewLine+"\n") {
			t.Fatalf("rendered review line %q not found verbatim in supervise.digest.golden", reviewLine)
		}
	})
}
