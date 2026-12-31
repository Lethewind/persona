package assistant

import (
	"cmp"
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/acceptgap"
	"github.com/nwverse/persona/server/internal/assistant/acceptlanding"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/closeout"
)

var acceptanceEvidenceHasGap = acceptlanding.EvidenceHasGap

type acceptanceGapDisposition = acceptgap.Disposition

// doneWhenOf is t's acceptance criteria (none without supervision).
func doneWhenOf(t Todo) []string {
	if t.Supervision == nil {
		return nil
	}
	return t.Supervision.DoneWhen
}

func coveredByGapDisposition(d acceptanceGapDisposition, t Todo) acceptanceGapDisposition {
	return d.WithCoveredBy(t.ID, t.Title, t.Notes, doneWhenOf(t)...)
}

func (s *Service) acceptanceGapDisposition(doneWhen []string, scope, followUpID string) acceptanceGapDisposition {
	d := acceptgap.NewDisposition(doneWhen, scope, followUpID)
	if followUpID != "" {
		followUp, _ := s.todoNow(followUpID)
		d = d.WithFollowUp(followUp.Title, followUp.Notes, doneWhenOf(followUp)...)
	}
	return d
}

type acceptedGapCheck = acceptgap.AcceptedGapCheck

// acceptedGapError guards explicit unmet criteria (!check.Met) and structured Closeout
// Missing/Waiting lines so they carry a recorded disposition; Met: true evidence wording is
// advisory only.
func (s *Service) acceptedGapError(ctx context.Context, t Todo, checks []assistantwire.ReviewCheck, note, reason string, disposition acceptanceGapDisposition) (acceptedGapCheck, error) {
	for i, check := range checks {
		if check.Met && acceptanceEvidenceHasGap(check.Evidence) {
			s.logf("task %s: advisory acceptance evidence wording on met check %d: %s", t.ID, i+1, clip(oneLine(check.Evidence), 120))
		}
	}
	gaps, unread, err := s.acceptanceCloseoutGaps(ctx, t)
	if err != nil {
		return acceptedGapCheck{}, err
	}
	return acceptgap.NewAcceptedGapCheck(gaps, unread...), acceptgap.AcceptedGapError(checks, gaps, note, reason, disposition, acceptlanding.DeclinesGap)
}

// acceptanceCloseoutGaps reads active worker agents' attributed latest-turn Closeout Missing and Waiting lines. A clipped
// final report is re-fetched in full; when that fails the acceptance is refused retryably. A worker whose latest turn
// cannot be read is returned in unread (AcceptedGapCheck.UnreadError refuses for it unless its session is gone or keeps no transcript).
func (s *Service) acceptanceCloseoutGaps(ctx context.Context, t Todo) ([]acceptgap.Gap, []acceptgap.UnreadReport, error) {
	gaps, unread := []acceptgap.Gap(nil), []acceptgap.UnreadReport(nil)
	for _, agent := range s.taskRunLinks(ctx, t.Agents) {
		if agent.ReleasedAt != nil || agent.DismissedAt != nil || agent.Source == todobook.SourceReview || agent.SessionID == "" {
			continue
		}
		readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		items, _, clipped, attributed, readErr := s.attributedTaskTurn(readCtx, t, agent)
		cancel()
		if readErr != nil { // what the read, the computer and its session list say (acceptgap.ClassifyUnread)
			row, listed := s.session(ctx, agent.MachineID, agent.SessionID)
			missing := func() bool { return s.probeUnlistedSession(ctx, agent.MachineID, agent.SessionID, false).absent }
			kind := acceptgap.ClassifyUnread(s.machineFresh(agent.MachineID), listed, errCode(readErr), row.Capabilities != nil && !row.Capabilities.Read, missing)
			unread = append(unread, acceptgap.NewUnreadReport(cmp.Or(agent.Title, cond(row.HiddenByDirectory(), "", row.Title), agent.Agent), s.machineName(agent.MachineID), kind))
			continue
		}
		if !attributed {
			continue
		}
		_, answer := turnread.Exchange(items)
		if clipped {
			whole, ok := s.taskFiles().AnswerWhole(ctx, agent.MachineID, agent.SessionID, items, answer)
			if !ok {
				return nil, nil, acceptgap.UnverifiableCloseoutError(t.ID)
			}
			answer = whole
		}
		if missing, waiting, ok := closeout.Gaps(closeout.DeliveryBlock(acceptlanding.ReportLabels.Replace(answer))); ok {
			gaps = append(gaps, acceptgap.CloseoutGapLines(missing, waiting)...)
		}
	}
	return gaps, unread, nil
}

// Deferred or explicitly declined checks remain unmet in the persisted review. Only
// their acceptance-proof requirement is settled; unrelated criteria still need proof.
func completeGapReviewCriteriaError(doneWhen []string, checks []assistantwire.ReviewCheck, note, reason string, disposition acceptanceGapDisposition) error {
	return taskapp.CompleteReviewCriteriaError(doneWhen, acceptgap.CompleteCriteria(doneWhen, checks, note, reason, disposition, acceptlanding.DeclinesGap))
}
