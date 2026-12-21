package cardanswer

import (
	"cmp"

	"github.com/nwverse/persona/server/internal/proto"
)

// ResolvePlanMode chooses the post-plan mode when approving an IxPlan card.
// Read-only sessions never inherit a writable or bypass mode.
func ResolvePlanMode(ixPlanThen, lastNonPlan, livePerm string, readOnly bool) string {
	if readOnly {
		return proto.ModeDefault
	}
	return cmp.Or(proto.PlanAfterMode(ixPlanThen), proto.PlanAfterMode(lastNonPlan), proto.PlanAfterMode(livePerm), proto.ModeDefault)
}

// ResolveActiveAnswerPlanMode normalizes or restores the post-plan mode inside resolveActiveAnswer.
func ResolveActiveAnswerPlanMode(ixPlanThen, recordedNonPlan, answeredBy string, approved, readOnly bool, curMode string) string {
	if !approved {
		return curMode
	}
	if readOnly {
		return proto.ModeDefault
	}
	if answeredBy == proto.AnsweredByAssistant && proto.PlanAfterMode(ixPlanThen) == "" && curMode == proto.ModeDefault {
		if pre := proto.PlanAfterMode(recordedNonPlan); pre != "" {
			return pre
		}
	}
	if valid := proto.PlanAfterMode(curMode); valid != "" {
		return valid
	}
	if curMode != "" {
		return proto.ModeDefault
	}
	return curMode
}

// TrackSessionPlanMode updates a session's tracked non-plan mode and read-only status across session polls.
func TrackSessionPlanMode(prevMode, curPerm, roReason string) (lastNonPlan string, readOnly bool) {
	if roReason != "" {
		return "", true
	}
	if nonPlan := proto.PlanAfterMode(curPerm); nonPlan != "" {
		return nonPlan, false
	}
	return prevMode, false
}
