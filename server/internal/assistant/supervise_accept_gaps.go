package assistant

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/acceptgap"
	"github.com/nwverse/persona/server/internal/assistant/acceptlanding"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

var acceptanceEvidenceHasGap = acceptlanding.EvidenceHasGap

const acceptanceGapCriterionSource = "unmet criterion"

// acceptanceGap keeps the unstable report text together with the check and, when
// available, the current done_when criterion that gives it a stable identity.
type acceptanceGap struct {
	Text       string
	Criterion  string
	Evidence   string
	CheckIndex int
	Source     string
}

// acceptanceGapDisposition is the supervisor's deferred-scope hand-off. Follow-up
// existence and linkage are enforced again by the review write boundary.
type acceptanceGapDisposition struct {
	scope         string
	followUpID    string
	followUp      Todo
	followUpKnown bool
	// coveredBy is the open task the supervisor registered as carrying the remaining work (#31238). It is an
	// explicit disposition at the same trust level as a bound follow-up, but does not require a deferred_scope line.
	coveredBy      Todo
	coveredByKnown bool
	doneWhen       []string
}

func (s *Service) acceptanceGapDisposition(doneWhen []string, scope, followUpID string) acceptanceGapDisposition {
	d := acceptanceGapDisposition{scope: scope, followUpID: followUpID, doneWhen: doneWhen}
	if followUpID != "" {
		d.followUp, d.followUpKnown = s.todoNow(followUpID)
	}
	return d
}

// withCoveredBy attaches the validated covered-by target to the gap disposition.
func (d acceptanceGapDisposition) withCoveredBy(t Todo) acceptanceGapDisposition {
	d.coveredBy, d.coveredByKnown = t, true
	return d
}

func checkAcceptanceGap(check assistantwire.ReviewCheck, index int, doneWhen []string) (acceptanceGap, bool) {
	criterion := acceptgap.StableCriterion(check.Criterion, doneWhen)
	if !check.Met {
		return acceptanceGap{Text: check.Criterion, Criterion: criterion, Evidence: check.Evidence, CheckIndex: index + 1, Source: acceptanceGapCriterionSource}, true
	}
	return acceptanceGap{}, false
}

// acceptedGapError guards explicit unmet criteria (!check.Met) so they carry a recorded
// disposition; Met: true evidence wording and raw agent closeout text are advisory only.
func (s *Service) acceptedGapError(_ context.Context, t Todo, checks []assistantwire.ReviewCheck, note, reason string, disposition acceptanceGapDisposition) error {
	declineText := note + "\n" + reason
	for i, check := range checks {
		gap, ok := checkAcceptanceGap(check, i, disposition.doneWhen)
		if !ok {
			if acceptanceEvidenceHasGap(check.Evidence) {
				s.logf("task %s: advisory acceptance evidence wording on met check %d: %s", t.ID, i+1, clip(oneLine(check.Evidence), 120))
			}
			continue
		}
		if !disposition.covers(gap) && !acceptgap.Declines(declineText, gap.Text, gap.Criterion, acceptlanding.DeclinesGap) {
			return acceptgap.RefusalError(gap.Source, gap.CheckIndex, gap.Text, gap.Criterion)
		}
	}
	return nil
}

// covers reports whether the supervisor named this gap through the deferred scope (acceptgap.CoversWithTitle), or explicitly
// registered an open task that carries the remaining work (#31238). A valid covered-by target is itself the disposition:
// the relation is audited on the task and the target's terminal state wakes the supervisor for a look-back, so the gap
// is not silently dropped.
func (d acceptanceGapDisposition) covers(gap acceptanceGap) bool {
	if d.coveredByKnown && d.coveredBy.ID != "" {
		return true
	}
	var title string
	var parts []string
	if d.followUpKnown {
		title = d.followUp.Title
		if d.followUp.Supervision != nil {
			parts = d.followUp.Supervision.DoneWhen
		}
		parts = acceptgap.FollowUpParts(title, d.followUp.Notes, parts...)
	}
	return acceptgap.CoversWithTitle(d.scope, d.followUpID, title, parts, gap.Text, gap.Criterion)
}

// Deferred or explicitly declined checks remain unmet in the persisted review. Only
// their acceptance-proof requirement is settled; unrelated criteria still need proof.
func completeGapReviewCriteriaError(doneWhen []string, checks []assistantwire.ReviewCheck, note, reason string, disposition acceptanceGapDisposition) error {
	proof := slices.Clone(checks)
	declineText := note + "\n" + reason
	for i, check := range proof {
		gap, unfinished := checkAcceptanceGap(check, i, doneWhen)
		if unfinished && (disposition.covers(gap) || acceptgap.Declines(declineText, gap.Text, gap.Criterion, acceptlanding.DeclinesGap)) {
			// Validate shape/coverage with the disposition as proof. Never persist this copy:
			// the original unmet check and its evidence remain in the review audit.
			proof[i].Met = true
			proof[i].Evidence = "Explicit gap disposition recorded in the review"
		}
	}
	return taskapp.CompleteReviewCriteriaError(doneWhen, proof)
}
