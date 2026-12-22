package assistant

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type deferredTaskAction = assistantwire.DeferredTaskAction
type taskResultReport = assistantwire.TaskResultReport

func (e taskTurn) deferredAction() *deferredTaskAction {
	if e.State != turnDone || e.Judged == nil {
		return nil
	}
	return e.Judged.Deferred
}

// The deadline follows the most recent input on a current Agent. Read receipts
// and live views belong to the unread and retirement paths.
func (s *Service) taskInputDeadline(ctx context.Context, t Todo) time.Time {
	_ = s.loadTaskActivity(ctx)
	return taskapp.ResultDeadline(t.Agents, taskUserIdle, func(a TodoAgent) (string, string, bool) {
		return a.MachineID, a.SessionID, a.ReleasedAt == nil && a.DismissedAt == nil
	}, s.taskUserActivityAt)
}

func (s *Service) saveDeferredTaskAction(ctx context.Context, todo string, work time.Time, c taskDoneCheck, action deferredTaskAction) bool {
	b := &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.turnsLocked(ctx) {
		return false
	}
	e, ok := b.doc.Turns[todo]
	if !ok || e.State != turnDone || !e.Work.Equal(work) {
		return false
	}
	if e.deferredAction() != nil {
		return true // re-entry for the same work preserves its original receipt
	}
	if e.Signal != nil && e.Signal.Kind == sigReview {
		return false // the review for this work is already in the delivery path
	}
	e.Signal = nil
	e.Judged = &turnJudged{Check: c, Run: c.run, ReasonKey: c.reasonKey, Unlinked: c.unlinked, At: time.Now().UTC(), Deferred: &action}
	e.JudgeFailures, e.JudgeError, e.restoreUnlinked = 0, "", false
	b.doc.Turns[todo] = e
	key := turnRecoveryKey{Todo: todo, Machine: e.Machine, Session: e.Session}
	delete(b.looked, key)
	delete(b.retry, key)
	s.saveTurnsLocked(ctx)
	return true
}

func (s *Service) taskResultStillCurrent(t Todo, e taskTurn) bool {
	d := e.deferredAction()
	if d == nil || autoDoneSkip(t, e.Work, true) != "" || !s.taskWorkCurrent(t.ID, e.Work) {
		return false
	}
	if d.Close {
		return t.Supervision == nil
	}
	v := t.Supervision
	if !e.resultReviewCurrent(v) || v.state(t) == reviewUserCheck || v.state(t) == reviewClosing {
		return false
	}
	for _, agent := range t.Agents {
		if agent.MachineID == e.Machine && agent.SessionID == e.Session && agent.ReleasedAt == nil && agent.DismissedAt == nil {
			return true
		}
	}
	return false
}

func (e taskTurn) resultReviewCurrent(v *Supervision) bool {
	if v == nil || !taskapp.ResultReviewMatches(e.deferredAction(), v.Supervisor, v.Round, v.State == reviewPending, v.PendingSince) {
		return false
	}
	review := triageLatestReview(v)
	return review == nil || !review.At.After(e.Judged.At)
}

func (s *Service) taskResultRunCurrent(ctx context.Context, id string, e taskTurn) (bool, error) {
	if e.Judged.Run == nil {
		return true, nil
	}
	run, err := s.readTodoRun(ctx, id)
	return err == nil && run != nil && *run == *e.Judged.Run, err
}

// The bool distinguishes an unavailable ledger from a loaded ledger with no turn.
func (s *Service) readResultTurn(ctx context.Context, id string) (taskTurn, bool) {
	b := &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	loaded := s.turnsReadLocked(ctx)
	return b.doc.Turns[id], loaded
}

func (s *Service) taskResultReport(ctx context.Context, t Todo) *taskResultReport {
	if t.DoneAt != nil || t.Supervision == nil || t.Origin == "" {
		return nil
	}
	e, loaded := s.readResultTurn(ctx, t.ID)
	if !loaded {
		rejectTodoListCache(ctx)
	}
	if !loaded || !s.taskResultStillCurrent(t, e) || !s.supervisionAllowed(ctx, superviseSignal{Kind: sigReview}) ||
		s.reporterStopped(ctx, t.Origin) {
		return nil
	}
	if current, err := s.taskResultRunCurrent(ctx, t.ID, e); !current {
		if err != nil {
			rejectTodoListCache(ctx)
		}
		return nil
	}
	return taskapp.DescribeResult(s.lang(ctx), e.deferredAction())
}

// replaceDeferredTaskAction compares the judgment receipt under the ledger lock.
// A release must be durable before it can enter the supervision outbox.
func (s *Service) replaceDeferredTaskAction(ctx context.Context, id string, expected taskTurn, d deferredTaskAction, retry bool) (taskTurn, error) {
	b := &s.tasks.turns
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.doc.Turns[id]
	if !ok || e.Judged != expected.Judged || !e.Work.Equal(expected.Work) ||
		(e.deferredAction() == nil && e.Signal != expected.Signal) {
		return taskTurn{}, taskapp.ErrTaskResultChanged
	}
	next := e
	j := *e.Judged
	j.Deferred = &d
	next.Judged = &j
	if retry {
		next.Signal = nil
	}
	b.doc.Turns[id] = next
	if err := s.saveTurnsLocked(ctx); err != nil {
		b.doc.Turns[id] = e
		return taskTurn{}, err
	}
	if retry {
		key := turnRecoveryKey{Todo: id, Machine: e.Machine, Session: e.Session}
		delete(b.looked, key)
		delete(b.retry, key)
	}
	return next, nil
}

// Recovery has already matched the current end of the turn. Manual releases also
// come here, after checking that the Agent is stopped. Both use the same ledger
// receipt and normal supervisor routing, under the lock used for new work.
func (s *Service) resumeDeferredTaskAction(ctx context.Context, t Todo, expected taskTurn) bool {
	var closed time.Time // the close stored as the review is released (roundClosed): its round is marked past the lock
	defer markClosed(ctx, s, t.ID, &closed)
	s.tasks.completionMu.Lock()
	defer s.tasks.completionMu.Unlock()
	e, ok := s.turnOf(ctx, t.ID)
	if !ok || e.deferredAction() == nil || !e.Work.Equal(expected.Work) || e.deferredAction().ResultID != expected.deferredAction().ResultID ||
		e.deferredAction().Attempt != expected.deferredAction().Attempt {
		return true
	}
	t, ok = s.todoNow(t.ID)
	if !ok || !s.taskResultStillCurrent(t, e) {
		return true
	}
	if current, err := s.taskResultRunCurrent(ctx, t.ID, e); err != nil || !current {
		return err == nil
	} else if s.tasks.turns.judging.Stopped() {
		return false // stopped for good while the run was read: the next service releases it (stopTasks)
	}
	d := *e.deferredAction()
	if e.Signal != nil || d.Outcome != assistantwire.TaskResultPending {
		return true // the durable review signal or its final outcome owns delivery
	}
	if !d.Released {
		if until := s.taskInputDeadline(ctx, t); until.After(d.DeferUntil) {
			d.DeferUntil = until
		}
		d.Released = !s.taskActivityNow().Before(d.DeferUntil)
		if d != *e.deferredAction() {
			var err error
			e, err = s.replaceDeferredTaskAction(ctx, t.ID, e, d, false)
			if err != nil {
				return false
			}
		}
		if !d.Released {
			return false
		}
	}
	j := e.Judged
	c := j.Check
	c.run, c.reasonKey, c.unlinked = j.Run, j.ReasonKey, j.Unlinked
	if !d.ReviewSince.IsZero() {
		// This round was already closed and judged. Retry only the review
		// handback, never the work, automatic review or acceptance.
		s.signal(superviseSignal{Todo: t.ID, Kind: sigReview, Key: reviewKey(t.Supervision), Detail: c.Reason})
		now, _ := s.turnOf(ctx, t.ID)
		return now.Work.Equal(e.Work) && now.Signal.matches(superviseSignal{Kind: sigReview, Key: taskapp.ResultSignalKey(&d), To: d.Parent})
	}
	if d.Close {
		reason := c.Reason
		if reason == "" {
			reason = models.Mc(s.lang(ctx), doneReasonFallback)
		}
		closed, err := s.autoDoneTodo(ctx, t.ID, reason, e.Work, c.run)
		if closed {
			s.taskClosedReport(t, reason)
		}
		return err == nil
	}
	// The round closes now, stored before the review is asked for: after a link written again while the review waited
	// (it carried a start read before), before a rework of the review (it opens the next round). Not stored: not asked.
	if closed, ok = roundClosed(ctx, s, t.ID, time.Now().UTC()); !ok {
		closed = time.Time{}
		return false
	}
	s.superviseJudged(ctx, t, e.Work, c, nil)
	s.todosChanged(ctx)
	now, _ := s.turnOf(ctx, t.ID)
	// An independent review can take ownership before the parent is woken.
	latest, _ := s.todoNow(t.ID)
	a := latest.Supervision
	return now.Signal != nil || a != nil && a.AutoReview != nil && a.AutoReview.Work == e.Work.UTC().Format(time.RFC3339Nano)
}

func (s *Service) requestTaskResult(ctx context.Context, id string, resultID assistantwire.TaskResultID) (*taskResultReport, error) {
	s.tasks.completionMu.Lock()
	defer s.tasks.completionMu.Unlock()
	t, ok := s.todoNow(id)
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	e, ok := s.turnOf(ctx, id)
	d := e.deferredAction()
	if !ok || d == nil || d.ResultID == "" || d.ResultID != resultID || !s.taskResultStillCurrent(t, e) ||
		!s.supervisionAllowed(ctx, superviseSignal{Kind: sigReview}) || s.reporterStopped(ctx, t.Origin) {
		return nil, taskapp.ErrTaskResultChanged
	}
	if current, err := s.taskResultRunCurrent(ctx, id, e); err != nil {
		return nil, err
	} else if !current {
		return nil, taskapp.ErrTaskResultChanged
	}
	report := taskapp.DescribeResult(s.lang(ctx), e.deferredAction())
	if !report.CanSend {
		return report, nil // repeated clicks and the automatic expiry share this delivery
	}
	next, retry := taskapp.ReleaseResult(d)
	e, err := s.replaceDeferredTaskAction(ctx, id, e, next, retry)
	if err != nil {
		return nil, err
	}
	s.todosChanged(ctx)
	// The drain waits for the release; a service stopped for good leaves it to the next one (resumeTurn), and its
	// context ends with the stop (stopTasks): the owner's choice above is written, nothing is released after it.
	s.tasks.turns.judging.Go(context.WithoutCancel(ctx), id, func(ctx context.Context) {
		send, cancel := context.WithTimeout(ctx, taskDoneTimeout)
		defer cancel()
		if s.taskCompletionCurrent(send, t, e.Work) && !s.tasks.turns.judging.Stopped() {
			s.resumeDeferredTaskAction(send, t, e)
		}
	})
	return taskapp.DescribeResult(s.lang(ctx), e.deferredAction()), nil
}

func (s *Service) taskResultRoutes() {
	c := taskRoutesOf(s)
	c.HandleWave0S1("POST /api/v1/todos/{id}/send-result", c.ResultHandler(s.tasks.turns.judging.Track, s.requestTaskResult))
}

func (s *Service) taskResultReviewSignal(ctx context.Context, g superviseSignal) (superviseSignal, bool) {
	if g.Kind != sigReview || g.Recipient != "" || g.externalPRReview() {
		return g, true
	}
	t, ok := s.todoNow(g.Todo)
	if !ok || t.Supervision == nil {
		return g, true
	}
	e, loaded := s.readResultTurn(ctx, g.Todo)
	if !loaded {
		return g, false // a retry can read the durable result and preserve its identity
	}
	d := e.deferredAction()
	if d == nil || d.ResultID == "" || !e.resultReviewCurrent(t.Supervision) {
		return g, true
	}
	if !d.Released || d.Outcome != assistantwire.TaskResultPending {
		return g, false
	}
	g.Key, g.TaskResultID, g.To = taskapp.ResultSignalKey(d), string(d.ResultID), d.Parent
	return g, true
}

func (g superviseSignal) ordinaryTaskReview() bool {
	return g.Kind == sigReview && g.Recipient == "" && !g.ParkWake && !g.Handoff && !g.externalPRReview()
}

func (s *Service) taskResultSignalCurrent(ctx context.Context, g superviseSignal) (bool, error) {
	t, ok := s.todoNow(g.Todo)
	if !ok {
		return false, nil
	}
	e, loaded := s.readResultTurn(ctx, t.ID)
	if !loaded {
		return false, errors.New("the task turn ledger is unavailable")
	}
	d := e.deferredAction()
	if g.TaskResultID == "" {
		// A crash after recording a refusal can leave the original digest
		// in the outbox. Only the explicit retry can now send this review.
		return d == nil || d.ReviewSince.IsZero() || !e.resultReviewCurrent(t.Supervision), nil
	}
	if d == nil || string(d.ResultID) != g.TaskResultID || taskapp.ResultSignalKey(d) != g.Key ||
		d.Outcome != assistantwire.TaskResultPending || !s.taskResultStillCurrent(t, e) {
		return false, nil
	}
	return s.taskResultRunCurrent(ctx, t.ID, e)
}

func (s *Service) markTaskResultOutcome(ctx context.Context, signals []superviseSignal, outcome assistantwire.TaskResultState) {
	s.recordTaskResultOutcome(ctx, signals, outcome, "")
}

func (s *Service) saveReviewRefusal(ctx context.Context, to string, msg relayMsg, outcome assistantwire.TaskResultState) bool {
	signals, ok := decodeDigestSignals(msg.Signals)
	if !ok {
		return true // legacy unstructured supervision has no result identity
	}
	ctx, cancel := context.WithTimeout(ctx, relayWriteTimeout)
	defer cancel()
	return s.ensureTodosLoaded(ctx) == nil && s.recordTaskResultOutcome(ctx, signals, outcome, to)
}

// A normal review has no deferred result. Only promote its exact, still-current
// turn on a model refusal. Other signals in the digest have their own owners.
func (s *Service) refusedReviewResult(g superviseSignal, e taskTurn, to string) (deferredTaskAction, bool) {
	if to == "" || !g.ordinaryTaskReview() ||
		e.State != turnDone || e.Judged == nil || e.Judged.Check.Verdict != verdictDone ||
		e.Signal == nil || !e.Signal.matches(g) || e.deferredAction() != nil {
		return deferredTaskAction{}, false
	}
	t, ok := s.todoNow(g.Todo)
	v := t.Supervision
	if !ok || v == nil || v.Supervisor != to || v.PendingSince == nil || v.state(t) != reviewPending ||
		(g.Key != reviewKey(v) && g.Key != ordinaryReviewKey(*v.PendingSince)) || v.handoffResult() != nil {
		return deferredTaskAction{}, false
	}
	d := deferredTaskAction{Parent: to, Round: v.Round, ResultID: assistantwire.TaskResultID(randomHex(12)), Released: true,
		ReviewSince: v.PendingSince.UTC().Truncate(time.Microsecond)}
	j := *e.Judged
	j.Deferred, e.Judged = &d, &j
	return d, s.taskResultStillCurrent(t, e)
}

func (s *Service) recordTaskResultOutcome(ctx context.Context, signals []superviseSignal, outcome assistantwire.TaskResultState, refusedTo string) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), relayWriteTimeout)
	defer cancel()
	for _, g := range signals {
		if g.TaskResultID == "" && (refusedTo == "" || !g.ordinaryTaskReview()) {
			continue
		}
		changed, err := taskapp.RecordResultOutcome(ctx, g.Todo, assistantwire.TaskResultID(g.TaskResultID), g.Key, outcome, refusedTo != "", s.readResultTurn,
			func(e taskTurn) *deferredTaskAction {
				if g.TaskResultID != "" {
					return e.deferredAction()
				}
				d, ok := s.refusedReviewResult(g, e, refusedTo)
				if !ok {
					return nil
				}
				return &d
			}, s.replaceDeferredTaskAction)
		if err != nil {
			s.logf("task %s: save result outcome: %v", g.Todo, err)
			return false
		}
		if changed {
			s.todosChanged(ctx)
		}
	}
	return true
}

func (s *Service) markRelayTaskResultOutcome(ctx context.Context, msg relayMsg, outcome assistantwire.TaskResultState) {
	if signals, ok := decodeDigestSignals(msg.Signals); ok {
		s.markTaskResultOutcome(ctx, signals, outcome)
	}
}
