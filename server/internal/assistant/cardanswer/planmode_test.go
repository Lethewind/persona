package cardanswer

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestPlanModeResolutionAndReadOnlyGuard(t *testing.T) {
	if got := ResolvePlanMode("", proto.ModeBypass, proto.ModeDefault, false); got != proto.ModeBypass {
		t.Fatalf("ResolvePlanMode(recorded bypass) = %q, want %q", got, proto.ModeBypass)
	}
	if got := ResolvePlanMode("acceptEdits", proto.ModeBypass, proto.ModeBypass, false); got != "acceptEdits" {
		t.Fatalf("ResolvePlanMode(explicit PlanThen) = %q, want acceptEdits", got)
	}
	if got := ResolvePlanMode("bogus", "plan", proto.ModeBypass, false); got != proto.ModeBypass {
		t.Fatalf("ResolvePlanMode(live fallback) = %q, want %q", got, proto.ModeBypass)
	}
	if got := ResolvePlanMode("bogus", "also_bad", "plan", false); got != proto.ModeDefault {
		t.Fatalf("ResolvePlanMode(all invalid) = %q, want %q", got, proto.ModeDefault)
	}
	if got := ResolvePlanMode(proto.ModeBypass, proto.ModeBypass, proto.ModeBypass, true); got != proto.ModeDefault {
		t.Fatalf("ResolvePlanMode(readOnly) = %q, want %q", got, proto.ModeDefault)
	}

	if got := ResolveActiveAnswerPlanMode("", proto.ModeBypass, proto.AnsweredByAssistant, true, false, proto.ModeDefault); got != proto.ModeBypass {
		t.Fatalf("ResolveActiveAnswerPlanMode(assistant default -> recorded bypass) = %q", got)
	}
	if got := ResolveActiveAnswerPlanMode(proto.ModeBypass, proto.ModeBypass, proto.AnsweredByAssistant, true, true, proto.ModeBypass); got != proto.ModeDefault {
		t.Fatalf("ResolveActiveAnswerPlanMode(readOnly) = %q, want %q", got, proto.ModeDefault)
	}
	if got := ResolveActiveAnswerPlanMode("", "", proto.AnsweredByAssistant, true, false, proto.ModePlan); got != proto.ModeDefault {
		t.Fatalf("ResolveActiveAnswerPlanMode(plan clamped) = %q, want %q", got, proto.ModeDefault)
	}
	if got := ResolveActiveAnswerPlanMode("", "", "", true, false, "unknown_future"); got != proto.ModeDefault {
		t.Fatalf("ResolveActiveAnswerPlanMode(unknown clamped) = %q, want %q", got, proto.ModeDefault)
	}

	mode, ro := TrackSessionPlanMode(proto.ModeBypass, proto.ModeBypass, "dispatch_readonly")
	if mode != "" || !ro {
		t.Fatalf("TrackSessionPlanMode(ro) = (%q, %v), want (\"\", true)", mode, ro)
	}
	mode, ro = TrackSessionPlanMode("", proto.ModeBypass, "")
	if mode != proto.ModeBypass || ro {
		t.Fatalf("TrackSessionPlanMode(bypass) = (%q, %v)", mode, ro)
	}
	mode, ro = TrackSessionPlanMode(mode, proto.ModePlan, "")
	if mode != proto.ModeBypass || ro {
		t.Fatalf("TrackSessionPlanMode(plan preserves bypass) = (%q, %v)", mode, ro)
	}
}
