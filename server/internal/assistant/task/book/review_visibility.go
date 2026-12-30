package book

import (
	"context"
)

// ReviewOutcome captures the final verdict after escalation and owner policy have run.
type ReviewOutcome struct {
	id, verdict string
	userCheck   bool
}

func (o *ReviewOutcome) Record(id, verdict string, userCheck bool) {
	o.id, o.verdict, o.userCheck = id, verdict, userCheck
}

func (o ReviewOutcome) Visibility(ctx context.Context, quietInternal func(context.Context, string, bool) bool) (quiet, promote bool) {
	switch o.verdict {
	case ReviewAccepted:
		quiet = quietInternal(ctx, o.id, o.userCheck)
		return quiet, !quiet
	case ReviewNeedsUser:
		return false, true
	default:
		return false, false
	}
}
