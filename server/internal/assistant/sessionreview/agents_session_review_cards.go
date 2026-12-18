package sessionreview

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ---- result cards and recovery ----

func sessionReviewInteraction(e Review) proto.Interaction {
	created := e.StartedAt
	if e.EndedAt != nil {
		created = *e.EndedAt
	}
	return codereview.BuildInteraction(assistantwire.SessionReviewCardInput{
		ID:                wireids.InteractionID(e.ID),
		MachineID:         wireids.MachineID(e.MachineID),
		SessionID:         wireids.SessionID(e.SessionID),
		ReviewerSessionID: wireids.SessionID(e.ReviewerID),
		SessionTitle:      e.SessionTitle,
		Cwd:               e.Cwd,
		Launcher:          e.Launcher,
		Model:             e.Model,
		Language:          e.Language,
		Findings:          e.Findings,
		FindingsCount:     e.FindingsCount,
		BlockingCount:     e.BlockingCount,
		CreatedAt:         created,
	})
}

// PendingCards adds to kept the cards of the reviews whose findings wait for the owner and have not expired, except
// those seen, in the order they were made.
func PendingCards(reviews []Review, kept []proto.Interaction, seen map[string]bool) []proto.Interaction {
	now := time.Now()
	for _, e := range reviews {
		if seen[e.ID] || e.State != Pending || e.Findings == "" {
			continue
		}
		if ix := sessionReviewInteraction(e); now.Before(ix.ExpiresAt) {
			kept = append(kept, ix)
		}
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].CreatedAt.Before(kept[j].CreatedAt) })
	return kept
}

func (s *Component) applySessionReviewResult(ctx context.Context, e Review, res assistantwire.CodeReviewResult) {
	if strings.TrimSpace(res.Reply) != "" && res.FailureText == "" && res.Cancelled == "" {
		s.finishSessionReview(ctx, e, res.Reply)
		return
	}
	why := cmp.Or(res.FailureText, res.Cancelled, "failed")
	s.failSessionReview(ctx, e, why)
}

func (s *Component) followSessionReviewFlight(e Review, fl *codereview.Flight) {
	<-fl.Done()
	s.applySessionReviewResult(context.Background(), e, fl.Result())
}

// TurnEnded finishes the review whose reviewer sid on machine ended its turn with the reviewer's reply, or fails it
// when the reply is empty or broke its budget; a reviewer that waits on a card keeps running.
func (s *Component) TurnEnded(ctx context.Context, machine, sid string) {
	reviews, err := s.Records(ctx)
	if err != nil {
		return
	}
	var run Review
	for _, e := range reviews {
		if e.State == Running && e.MachineID == machine && e.ReviewerID == sid {
			run = e
			break
		}
	}
	if run.ID == "" {
		return
	}
	if !s.sessionReviews.take(run.ID) {
		return
	}
	defer s.sessionReviews.release(run.ID)
	coord := s.host.CodeReviewCoord()
	if res, done := coord.FlightResult(run.ID); done {
		s.applySessionReviewResult(ctx, run, res)
		return
	}
	if s.host.HasPendingSessionInteraction(machine, sid) {
		return
	}
	if c, ok := s.host.Session(ctx, machine, sid); ok && s.host.IsHiddenReviewerBlocked(machine, sid, c) {
		return
	}
	reply, usage, readOK := coord.ReadReplyAndBudget(ctx, s.host.CodeReviewHost(), machine, sid)
	if !readOK || strings.TrimSpace(reply) == "" {
		if res, done := coord.FlightResult(run.ID); done {
			s.applySessionReviewResult(ctx, run, res)
			return
		}
	}
	if readOK {
		if breached, _, _, code := codereview.EvalBudgetBreach(run.StartedAt, time.Now().UTC(), usage, codereview.BudgetLimits(s.host.ReviewConfig(ctx))); breached {
			s.failSessionReview(ctx, run, code)
			return
		}
	}
	if strings.TrimSpace(reply) == "" {
		s.failSessionReview(ctx, run, "empty_answer")
		return
	}
	s.finishSessionReview(ctx, run, reply)
}

func (s *Component) completeSessionReviewFlight(ctx context.Context, run Review, res assistantwire.CodeReviewResult) {
	if codereview.CleanModelID(res.Model) == "" && run.ReviewerID != "" {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		if c, ok := s.host.Session(sctx, run.MachineID, run.ReviewerID); ok {
			res.Model = codereview.CleanModelID(c.Model)
		}
		cancel()
	}
	res.Model = cmp.Or(codereview.CleanModelID(res.Model), codereview.CleanModelID(run.Model))
	attempted, cleaned := s.host.CodeReviewCoord().CompleteAndClean(ctx, s.host.CodeReviewHost(), run.ID, run.MachineID, run.ReviewerID, run.Worktree, res)
	if cleaned {
		now := time.Now().UTC()
		_ = s.mutateSessionReview(context.Background(), run.ID, func(v *Review) error {
			v.CleanedAt = &now
			return nil
		})
		return
	}
	if !attempted {
		s.cleanSessionReview(ctx, run)
	}
}

func (s *Component) failSessionReview(ctx context.Context, run Review, why string) {
	now := time.Now().UTC()
	changed := false
	_ = s.mutateSessionReview(ctx, run.ID, func(e *Review) error {
		if e.State != Running {
			return nil
		}
		e.State, e.Error, e.EndedAt, changed = sessionReviewFailed, why, &now, true
		run = *e
		return nil
	})
	if changed {
		s.host.PublishSoon()
		out := assistantwire.AutoReviewOutcomeFailed
		if why == "timeout" {
			out = assistantwire.AutoReviewOutcomeTimedOut
		} else if why == "budget_exceeded" {
			out = assistantwire.AutoReviewOutcomeBudgetExceeded
		}
		usage := s.host.CodeReviewCoord().Budgets().Usage(run.MachineID, run.ReviewerID)
		s.completeSessionReviewFlight(ctx, run, assistantwire.CodeReviewResult{
			FailureText: why, Outcome: out, Turns: usage.Turns, ToolCalls: usage.ToolCalls,
		})
	}
}

func (s *Component) finishSessionReview(ctx context.Context, run Review, reply string) {
	findings, count, blocking, marked := codereview.ParseFindings(reply)
	if !marked || strings.TrimSpace(findings) == "" {
		s.failSessionReview(ctx, run, "missing_findings_marker")
		return
	}
	findings = textfmt.ClipMiddle(strings.TrimSpace(findings), codereview.FindingMaxRunes)
	now := time.Now().UTC()
	changed := false
	err := s.changeSessionReviews(ctx, func(doc *sessionReviewDocument) error {
		for i := range doc.Reviews {
			e := &doc.Reviews[i]
			if e.ID != run.ID {
				continue
			}
			if e.State != Running {
				return nil
			}
			e.State, e.Findings, e.FindingsCount, e.BlockingCount, e.EndedAt, e.Error = Pending, findings, &count, &blocking, &now, ""
			run, changed = *e, true
		}
		if changed {
			for i := range doc.Reviews {
				e := &doc.Reviews[i]
				if e.ID != run.ID && e.MachineID == run.MachineID && e.SessionID == run.SessionID && e.State == Pending {
					e.State, e.ResolvedAt = sessionReviewReplaced, &now
				}
			}
		}
		return nil
	})
	if err != nil {
		s.host.Logf("session review %s: finish: %v", run.ID, err)
		return
	}
	if changed {
		s.host.PublishSoon()
		usage := s.host.CodeReviewCoord().Budgets().Usage(run.MachineID, run.ReviewerID)
		s.completeSessionReviewFlight(ctx, run, assistantwire.CodeReviewResult{
			Reply: reply, Turns: usage.Turns, ToolCalls: usage.ToolCalls,
		})
	}
}

// Tick finishes, times out and samples the running reviews, expires the cards nobody answered, and cleans up what an
// ended review left.
func (s *Component) Tick(ctx context.Context, now time.Time) {
	reviews, err := s.Records(ctx)
	if err != nil {
		return
	}
	coord, host := s.host.CodeReviewCoord(), s.host.CodeReviewHost()
	limits := codereview.BudgetLimits(s.host.ReviewConfig(ctx))
	for _, e := range reviews {
		switch e.State {
		case Running:
			if res, done := coord.FlightResult(e.ID); done {
				s.applySessionReviewResult(ctx, e, res)
				continue
			}
			switch {
			case now.Sub(e.StartedAt) > limits.MaxDuration:
				s.failSessionReview(ctx, e, "timeout")
			case e.ReviewerID != "":
				c, ok := s.host.Session(ctx, e.MachineID, e.ReviewerID)
				if !ok || c.Starting {
					continue
				}
				if c.Status == proto.StatusWorking {
					if usage, readOK := coord.SampleBudget(ctx, host, e.MachineID, e.ReviewerID); readOK {
						if breached, _, _, code := codereview.EvalBudgetBreach(e.StartedAt, now, usage, limits); breached {
							s.failSessionReview(ctx, e, code)
						}
					}
					continue
				}
				reply, usage, readOK := coord.ReadReplyAndBudget(ctx, host, e.MachineID, e.ReviewerID)
				if !readOK {
					continue
				}
				if breached, _, _, code := codereview.EvalBudgetBreach(e.StartedAt, now, usage, limits); breached {
					s.failSessionReview(ctx, e, code)
					continue
				}
				if reply != "" {
					s.finishSessionReview(ctx, e, reply)
				}
			}
		case Pending:
			if !now.Before(sessionReviewInteraction(e).ExpiresAt) {
				_ = s.mutateSessionReview(ctx, e.ID, func(v *Review) error {
					if v.State == Pending {
						v.State, v.ResolvedAt = sessionReviewExpired, &now
					}
					return nil
				})
				s.host.PublishSoon()
			}
		}
		if e.State != Running && e.CleanedAt == nil {
			s.cleanSessionReview(ctx, e)
		}
	}
}

// ---- Send / Dismiss ----

// Possible says whether card id may be a review's: the card queue lists it as one, or its id has the reviews' prefix.
func (s *Component) Possible(id string) bool {
	if ix, ok := s.host.PendingIx(id); ok {
		return ix.ToolName == Tool
	}
	return strings.HasPrefix(id, sessionReviewIDPrefix)
}

// ForAnswer is review id and its card; a gone error when the book has no such review.
func (s *Component) ForAnswer(ctx context.Context, id string) (Review, proto.Interaction, error) {
	reviews, err := s.Records(ctx)
	if err != nil {
		return Review{}, proto.Interaction{}, err
	}
	e, ok := sessionReviewByID(reviews, id)
	if !ok {
		return Review{}, proto.Interaction{}, errGone(id)
	}
	return e, sessionReviewInteraction(e), nil
}

func (s *Component) readySessionReview(ctx context.Context, id string) (Review, error) {
	if err := s.host.AwaitListed(ctx, id); err != nil {
		return Review{}, err
	}
	e, ix, err := s.ForAnswer(ctx, id)
	if err != nil {
		return Review{}, err
	}
	if _, ok := s.host.PendingIx(id); !ok || e.State != Pending || !time.Now().Before(ix.ExpiresAt) {
		return Review{}, errGone(id)
	}
	return e, nil
}

// prepareSessionReviewAnswer validates r against pending review id, ensures registration when requested, and delivers
// findings once before resolution. Returns (mine, pending, review, action, err).
func (s *Component) prepareSessionReviewAnswer(ctx context.Context, id string, r proto.Resolution, ensureReady bool) (bool, bool, Review, string, error) {
	if !s.Possible(id) {
		return false, false, Review{}, "", nil
	}
	e, ix, err := s.ForAnswer(ctx, id)
	if err != nil {
		var re *rpc.Error
		if errors.As(err, &re) && re.Code == assistantwire.CodeGone {
			return false, false, Review{}, "", nil
		}
		return true, false, Review{}, "", err
	}
	if e.State != Pending {
		return true, false, e, "", nil
	}
	if err := s.host.AnswerRefusal(r); err != nil {
		return true, true, e, "", err
	}
	action := codereview.ClassifyAnswer(ix, r)
	if action == "" {
		return true, true, e, "", &rpc.Error{Code: "bad_request", Message: "a review card takes Send to agent or Dismiss"}
	}
	if ensureReady {
		if _, registered := s.host.PendingIx(id); !registered {
			if e, err = s.readySessionReview(ctx, id); err != nil {
				return true, true, e, "", err
			}
		}
	}
	if action == sessionReviewAnswerSend && e.Delivery != sessionReviewDeliverySent {
		if err := s.deliverSessionReview(ctx, &e); err != nil {
			return true, true, e, "", &rpc.Error{Code: "session_review_send_failed", Message: codereview.T(s.host.Lang(ctx), "send_failed", i18n.Args{"error": err.Error()})}
		}
	}
	return true, true, e, action, nil
}

// Resolve makes an app's answer synchronous. Send happens before the card is claimed: a failure keeps the
// same card and no outcome. A durable delivery marker and client_msg_id make a later retry safe after any uncertain step.
func (s *Component) Resolve(ctx context.Context, id string, r proto.Resolution, approver *assistantwire.HandoffApprover) (bool, error) {
	mine, pending, e, action, err := s.prepareSessionReviewAnswer(ctx, id, r, true)
	if !mine || err != nil {
		return mine, err
	}
	if !pending {
		return true, s.host.ResolveAnswer(ctx, id, r, approver)
	}
	if err := s.host.ResolveAnswer(ctx, id, r, approver); err != nil {
		return true, err
	}
	return true, s.finishSessionReviewAnswer(ctx, e, action)
}

// Action handles the manager.action replay after the ordinary card queue resolves. Delivery is idempotent.
func (s *Component) Action(ctx context.Context, id string, r proto.Resolution) (bool, error) {
	mine, pending, e, action, err := s.prepareSessionReviewAnswer(ctx, id, r, false)
	if !mine || err != nil || !pending {
		return mine, err
	}
	return true, s.finishSessionReviewAnswer(ctx, e, action)
}

func (s *Component) deliverSessionReview(ctx context.Context, e *Review) error {
	mode := e.AnswerMode
	if mode == "" {
		c, ok := s.host.Session(ctx, e.MachineID, e.SessionID)
		if !ok {
			return errors.New("the source Agent session is unavailable")
		}
		mode = sessionReviewAnswerSend
		if s.host.StoppedAgent(c) {
			mode = sessionReviewAnswerResume
		}
		if err := s.mutateSessionReview(ctx, e.ID, func(v *Review) error {
			if v.State != Pending {
				return errGone(v.ID)
			}
			v.AnswerMode, e.AnswerMode = mode, mode
			return nil
		}); err != nil {
			return err
		}
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sessionReviewSendWait)
	defer cancel()
	var err error
	sendParams := map[string]any{"session_id": e.SessionID, "text": e.Findings, "client_msg_id": e.ID}
	switch mode {
	case sessionReviewAnswerResume:
		if err = s.host.Call(sctx, e.MachineID, assistantwire.DeviceSessionStart, map[string]any{"resume_session_id": e.SessionID}, nil); err == nil {
			err = s.host.Call(sctx, e.MachineID, assistantwire.DeviceSessionSendOnce, sendParams, nil)
		}
	case sessionReviewAnswerSend:
		err = s.host.Call(sctx, e.MachineID, assistantwire.DeviceSessionSendOnce, sendParams, nil)
	default:
		err = fmt.Errorf("unknown review answer mode %q", mode)
	}
	if err != nil {
		return err
	}
	return s.mutateSessionReview(context.Background(), e.ID, func(v *Review) error {
		if v.State != Pending {
			return errGone(v.ID)
		}
		v.Delivery, e.Delivery = sessionReviewDeliverySent, sessionReviewDeliverySent
		return nil
	})
}

func (s *Component) finishSessionReviewAnswer(ctx context.Context, e Review, action string) error {
	now := time.Now().UTC()
	state := sessionReviewDismissed
	if action == sessionReviewAnswerSend {
		state = sessionReviewSent
	}
	if err := s.mutateSessionReview(ctx, e.ID, func(v *Review) error {
		if v.State != Pending {
			return nil
		}
		v.State, v.ResolvedAt = state, &now
		return nil
	}); err != nil {
		if !errors.Is(err, errSessionReviewConflict) {
			return err
		}
		winner, _, readErr := s.ForAnswer(ctx, e.ID)
		if readErr != nil {
			return readErr
		}
		if winner.MachineID != e.MachineID || winner.SessionID != e.SessionID || winner.State != state ||
			(state == sessionReviewSent && winner.Delivery != sessionReviewDeliverySent) {
			return err
		}
	}
	s.host.PublishSoon()
	return nil
}
