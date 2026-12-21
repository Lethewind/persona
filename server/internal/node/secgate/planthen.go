package secgate

import (
	"cmp"

	"github.com/nwverse/persona/server/internal/proto"
)

// ExitPlanThen picks the post-approval permission mode recorded on an ExitPlanMode card.
// Read-only dispatches never inherit a writable/bypass mode.
func ExitPlanThen(readonly bool, planThen, appMode string) string {
	if readonly {
		return ""
	}
	if planThen != "" {
		return planThen
	}
	return proto.PlanAfterMode(appMode)
}

// PreserveOrClearPlanThen captures the session's pre-plan non-plan permission mode when entering
// plan mode, and clears stale PlanThen when an explicit non-plan mode takes over.
func PreserveOrClearPlanThen(appMode, planThen, fallbackPrev, newMode string, readonly bool) (string, bool) {
	if readonly || newMode == "" {
		return planThen, false
	}
	if newMode == proto.ModePlan {
		if after := proto.PlanAfterMode(cmp.Or(appMode, fallbackPrev)); after != "" && planThen == "" {
			return after, true
		}
		return planThen, false
	}
	if (appMode != "" || fallbackPrev != "") && proto.PlanAfterMode(newMode) != "" && planThen != "" {
		return "", true
	}
	return planThen, false
}

// ResolvedPlanAfterMode picks the post-plan mode after approval, validating every source through
// proto.PlanAfterMode and forcing default for read-only dispatches.
func ResolvedPlanAfterMode(ixPlanThen, resMode, fallback string, readonly bool) string {
	if readonly {
		return proto.ModeDefault
	}
	return cmp.Or(proto.PlanAfterMode(ixPlanThen), proto.PlanAfterMode(resMode), proto.PlanAfterMode(fallback), proto.ModeDefault)
}
