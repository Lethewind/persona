package roundbind

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// CurrentAcceptedReviewChecks reuses the latest supervisor acceptance only while its
// proof still covers the current task cycle and criteria. A bare completion gains no proof.
// supervisorAccepted excludes judge/reviewer verdicts and accepted/cannot outcomes.
func CurrentAcceptedReviewChecks(state string, reopenedAt, resumedAt *time.Time, doneWhen []string, criteria []db.TodoCriterion, reviewedAt time.Time, supervisorAccepted bool, checks []assistantwire.ReviewCheck) []assistantwire.ReviewCheck {
	if !supervisorAccepted || state != "user_check" && state != "accepted" || reviewedAt.IsZero() ||
		reopenedAt != nil && reviewedAt.Before(*reopenedAt) || resumedAt != nil && reviewedAt.Before(*resumedAt) ||
		!taskapp.ReviewChecksHaveEvidence(checks) || taskapp.CompleteReviewCriteriaError(doneWhen, checks) != nil {
		return nil
	}
	for _, c := range criteria {
		if slices.ContainsFunc(doneWhen, func(text string) bool { return taskapp.SameCriterion(c.Criterion, text) }) &&
			(c.ReturnPending || c.State != "met" || !strings.HasPrefix(c.By, "supervisor:") || c.At == nil || c.At.After(reviewedAt) ||
				strings.TrimSpace(c.Evidence) == "" && len(c.Artifacts) == 0 ||
				reopenedAt != nil && c.At.Before(*reopenedAt) || resumedAt != nil && c.At.Before(*resumedAt)) {
			return nil
		}
	}
	return checks
}
