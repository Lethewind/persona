package roundbind_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestCurrentAcceptedReviewChecks(t *testing.T) {
	for _, name := range []string{"user_check", "accepted", "reopened_before_review", "no_criteria", "no_review", "judge", "cannot", "rework", "pending_review", "needs_user", "cancelled", "zero_time", "reopened", "resumed", "missing_check", "unknown_check", "unmet_check", "no_evidence", "changed_scope", "returned", "unmet_criterion", "worker_criterion", "undated_criterion", "old_criterion"} {
		t.Run(name, func(t *testing.T) {
			at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
			before, after := at.Add(-time.Second), at.Add(time.Second)
			state, accepted := "user_check", true
			var reopened, resumed *time.Time
			doneWhen := []string{"Regression passes"}
			checks := []assistantwire.ReviewCheck{{Criterion: doneWhen[0], Met: true, Evidence: "test passed"}}
			criteria := taskapp.ApplyReviewChecks(doneWhen, nil, checks, at, "supervisor:main")
			want := false
			switch name {
			case "user_check":
				want = true
			case "accepted":
				state, want = "accepted", true
			case "reopened_before_review":
				reopened, want = &before, true
			case "no_criteria":
				doneWhen, criteria, want = nil, nil, true
			case "no_review", "judge", "cannot":
				accepted = false
			case "rework", "pending_review", "needs_user", "cancelled":
				state = name
			case "zero_time":
				at = time.Time{}
			case "reopened":
				reopened = &after
			case "resumed":
				resumed = &after
			case "missing_check":
				checks = nil
			case "unknown_check":
				checks[0].Criterion = "Previous scope"
			case "unmet_check":
				checks[0].Met = false
			case "no_evidence":
				checks[0].Evidence = " "
			case "changed_scope":
				doneWhen = append(doneWhen, "Verify recovery")
			case "returned":
				criteria[0].ReturnPending = true
			case "unmet_criterion":
				criteria[0].State = "not_met"
			case "worker_criterion":
				criteria[0].By = "agent:worker"
			case "undated_criterion":
				criteria[0].At = nil
			case "old_criterion":
				reopened, criteria[0].At = &before, new(before.Add(-time.Second))
			}
			got := roundbind.CurrentAcceptedReviewChecks(state, reopened, resumed, doneWhen, criteria, at, accepted, checks)
			if (len(got) > 0) != want {
				t.Fatalf("checks = %+v, want reusable=%v", got, want)
			}
		})
	}
}
