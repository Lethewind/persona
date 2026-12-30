package book

import (
	"context"
	"testing"

	"pgregory.net/rapid"
)

func TestReviewOutcomeEscalation(t *testing.T) {
	var outcome ReviewOutcome
	outcome.Record("work", ReviewNeedsUser, false)
	if quiet, promote := outcome.Visibility(t.Context(), nil); quiet || !promote {
		t.Fatalf("escalation got quiet=%t promote=%t", quiet, promote)
	}
}

func TestReviewOutcomeVisibility(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		verdict := rapid.SampledFrom([]string{ReviewAccepted, ReviewNeedsUser, ReviewCancelled, ReviewRework, ReviewParked}).Draw(rt, "verdict")
		check := rapid.Bool().Draw(rt, "check")
		internal := rapid.Bool().Draw(rt, "internal")
		var outcome ReviewOutcome
		outcome.Record("work", verdict, check)
		quiet, promote := outcome.Visibility(t.Context(), func(_ context.Context, id string, requiresOwner bool) bool {
			if id != "work" || requiresOwner != check || verdict != ReviewAccepted {
				rt.Fatal("wrong review passed to quiet policy")
			}
			return internal && !requiresOwner
		})
		wantQuiet := verdict == ReviewAccepted && internal && !check
		wantPromote := verdict == ReviewNeedsUser || verdict == ReviewAccepted && !wantQuiet
		if quiet != wantQuiet || promote != wantPromote {
			rt.Fatalf("quiet=%t promote=%t", quiet, promote)
		}
	})
}
