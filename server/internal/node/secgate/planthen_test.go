package secgate

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestPlanThenStateHelpers(t *testing.T) {
	t.Run("preserve_on_plan_and_clear_on_nonplan", func(t *testing.T) {
		got, changed := PreserveOrClearPlanThen(proto.ModeBypass, "", "", proto.ModePlan, false)
		if !changed || got != proto.ModeBypass {
			t.Fatalf("PreserveOrClearPlanThen(bypass->plan) = (%q, %v), want (%q, true)", got, changed, proto.ModeBypass)
		}
		got, changed = PreserveOrClearPlanThen("", "", "acceptEdits", proto.ModePlan, false)
		if !changed || got != "acceptEdits" {
			t.Fatalf("PreserveOrClearPlanThen(fallback acceptEdits->plan) = (%q, %v)", got, changed)
		}
		got, changed = PreserveOrClearPlanThen(proto.ModePlan, proto.ModeBypass, "", "acceptEdits", false)
		if !changed || got != "" {
			t.Fatalf("PreserveOrClearPlanThen(plan->acceptEdits) = (%q, %v), want empty clear", got, changed)
		}
		got, changed = PreserveOrClearPlanThen("", proto.ModeBypass, proto.ModePlan, "acceptEdits", false)
		if !changed || got != "" {
			t.Fatalf("PreserveOrClearPlanThen(fallback plan->acceptEdits) = (%q, %v), want empty clear", got, changed)
		}
	})

	t.Run("readonly_and_invalid_values", func(t *testing.T) {
		if got := ExitPlanThen(true, proto.ModeBypass, proto.ModeBypass); got != "" {
			t.Fatalf("ExitPlanThen(readonly) = %q, want empty", got)
		}
		if got := ExitPlanThen(false, "", proto.ModeBypass); got != proto.ModeBypass {
			t.Fatalf("ExitPlanThen(appMode fallback) = %q, want %q", got, proto.ModeBypass)
		}
		if got := ExitPlanThen(false, "stale_unknown", "acceptEdits"); got != "stale_unknown" {
			t.Fatalf("ExitPlanThen(raw PlanThen) = %q, want stale_unknown", got)
		}
		if got := ResolvedPlanAfterMode("stale_unknown", "acceptEdits", proto.ModeDefault, false); got != "acceptEdits" {
			t.Fatalf("ResolvedPlanAfterMode(stale PlanThen) = %q, want acceptEdits", got)
		}
		if got, changed := PreserveOrClearPlanThen(proto.ModeBypass, "", "", proto.ModePlan, true); changed || got != "" {
			t.Fatalf("PreserveOrClearPlanThen(readonly) = (%q, %v)", got, changed)
		}
		if got := ResolvedPlanAfterMode("", "unknown_mode", "also_invalid", false); got != proto.ModeDefault {
			t.Fatalf("ResolvedPlanAfterMode(invalid) = %q, want %q", got, proto.ModeDefault)
		}
		if got := ResolvedPlanAfterMode("", proto.ModePlan, proto.ModeBypass, false); got != proto.ModeBypass {
			t.Fatalf("ResolvedPlanAfterMode(res=plan) = %q, want %q", got, proto.ModeBypass)
		}
		if got := ResolvedPlanAfterMode(proto.ModeBypass, proto.ModeBypass, proto.ModeBypass, true); got != proto.ModeDefault {
			t.Fatalf("ResolvedPlanAfterMode(readonly) = %q, want %q", got, proto.ModeDefault)
		}
	})
}
