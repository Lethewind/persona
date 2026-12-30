package assistant

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/closeoutgate"
	"github.com/nwverse/persona/server/internal/assistant/ownerwait"
	"github.com/nwverse/persona/server/internal/assistant/parkwatch"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	taskprojection "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Supervised tasks (#3124, docs/assistant/unified-entry.md"Supervision"). A task the main conversation hands out (task_plan, or an
// agent_start that became a quiet task) has the main conversation as its supervisor: the task keeps a ledger (what
// done means, how long it should take, where its review stands) and the hub watches it without a model call. What
// needs the supervisor — the work looks finished and waits for review, an agent stopped short of it, waits for an
// answer too long, makes no progress, was cut off or did not start — becomes a signal; the signals of all tasks go to
// the main conversation as one supervision message (the quiet tasks' notices are among them), at most every few minutes, and
// the turn it starts is not pushed unless the assistant pushes (notify_user). The assistant answers with task_review:
// accepted closes the todo unless personal verification is pending (user_check); its agents close later, tasks_close.go.
// rework sends the gaps back to the agent (at
// most maxReworkRounds times), needs_user waits for the user, parked waits for something else until a time
// (parked.go), cancelled ends it.
//
// A supervised todo is never closed by the hub's judge (done.go): a finished stretch of work waits for review instead.
const (
	reviewClosing  = "timeout_closing"
	reviewTimedOut = "timed_out"
)

// Optional rework_kind values on task_review(verdict="rework").
const (
	reworkExternalInput  = "external_input"
	reworkSubstantiveNew = "substantive_new"
	reworkRepeatedError  = "repeated_error"
	reworkLowROIEdge     = "low_roi_edge"
)

func (s *Service) registerAskUserOwnerWait(ctx context.Context, id, ixID, reason string) {
	if id == "" || ixID == "" {
		return
	}
	now := time.Now().UTC()
	if _, _, err := s.updateSupervision(ctx, id, func(v *Supervision) bool {
		work, ok := ownerwait.RegisterDecision(v.Waits != nil, v.State, v.UpdatedAt, now, ixID)
		if !ok {
			return false
		}
		v.Waits = &OwnerWait{Work: work, At: now, Reason: ownerwait.ClipReason(reason), InteractionID: ixID}
		return true
	}); err != nil {
		s.logf("task %s: register ask_user owner wait %s: %v", id, ixID, err)
	}
}
func (s *Service) clearAskUserOwnerWait(ctx context.Context, ix proto.Interaction, r proto.Resolution) bool {
	id := string(ix.TodoID)
	if id == "" {
		return false
	}
	cleared := false
	if _, _, err := s.updateSupervision(ctx, id, func(v *Supervision) bool {
		bound := ""
		if v.Waits != nil {
			bound = v.Waits.InteractionID
		}
		if !ownerwait.MatchesAnswer(bound, ix, r) {
			return false
		}
		v.Waits, cleared = nil, true
		return true
	}); err != nil {
		s.logf("task %s: clear ask_user owner wait %s: %v", id, ix.ID, err)
		return false
	}
	return cleared
}
func (s *Service) bindExplicitAskTodo(ctx context.Context, machine, session, explicit string) (string, bool) {
	id := strings.TrimSpace(explicit)
	if id == "" || s.ensureTodosLoaded(ctx) != nil {
		return "", false
	}
	t, ok := s.todoNow(id)
	if !ok || t.DoneAt != nil || t.Cancelled() {
		return "", false
	}
	// A task may not yet have a supervision ledger row; canReviewLedger handles a nil ledger, and the active-agent
	// match below still binds the calling worker.
	if t.Supervision != nil && s.canReviewLedger(ctx, session, t, t.Supervision) {
		return id, true
	}
	for _, a := range t.Agents {
		if a.SessionID == session && a.MachineID == machine && a.Active() {
			return id, true
		}
	}
	return "", false
}
func parkedDueReminder(r *TaskReview, key string) (int, bool) {
	if r == nil || key == parkKey(r)+wakeRefusalSuffix {
		return 0, r != nil && r.AgentWait != nil && r.AgentWait.RefusalPending
	}
	return taskapp.ParkReminderReceipt(key, parkKey(r), !r.DueAt.IsZero(), r.DueResends)
}
func (s *Service) restoreParkAfterSideTurn(ctx context.Context, id string, work time.Time) {
	now := time.Now().UTC()
	absorb := false
	_, changed, err := s.updateSupervisionAt(ctx, id, now, func(v *Supervision) bool {
		if len(v.Reviews) == 0 {
			return false
		}
		r := &v.Reviews[len(v.Reviews)-1]
		blocked := r.Verdict != todobook.ReviewParked || r.AgentWait != nil || r.Handoff != nil || r.Decided != "" || r.Reply != nil ||
			r.ExternalPR != nil && r.ExternalPR.Wakes(r) || r.ExternalIssue != nil && r.ExternalIssue.State == "closed" ||
			r.DeployObservation.HasBuild() || r.WatchObservation != nil && r.WatchObservation.Hit ||
			r.Evidence != nil && r.Evidence.WakeOn != nil && r.Evidence.WakeOn.Woke != nil
		var restored bool
		restored, absorb = taskapp.RestoreParkAfterSideTurn(&v.State, r.Until, work, now, &r.ParkEndedAt, &r.ParkRestoredAt, blocked)
		if restored {
			v.ResumedAt = nil
		}
		return restored
	})
	if err != nil {
		s.logf("task %s: restore park after unrelated side turn: %v", id, err)
		return
	}
	if changed {
		s.logf("task %s: unrelated turn ended; restored the original park", id)
	}
	if absorb && s.storeTaskCheck(ctx, id, nil) {
		s.todosChanged(ctx)
	}
}

// supervisionDB is the ledgers' store (nil: they are kept in memory only) through the gate of task supervision's
// writes: a service stopped for good writes no ledger, whatever context its caller has (stopTasks).
func (s *Service) supervisionDB() roundbind.SupervisionStore {
	st, _ := s.store().(roundbind.SupervisionStore)
	return s.tasks.judging.GatedSupervision(st)
}

func cleanDoneWhen(list []string) []string { return taskapp.CleanDoneWhen(list) }

// superviseTodo makes todo id a supervised task of conversation supervisor. A persistence failure leaves its in-memory
// ledger untouched; callers that must not start untracked work check the returned error.
func (s *Service) superviseTodo(ctx context.Context, id, supervisor string, doneWhen []string, expect int, source ...string) error {
	_, err := s.superviseTodoGuarded(ctx, id, supervisor, doneWhen, expect, false, source...)
	return err
}
func (s *Service) superviseTodoGuarded(ctx context.Context, id, supervisor string, doneWhen []string, expect int, onlyIfNil bool, source ...string) (bool, error) {
	var guard func(Todo) bool
	if onlyIfNil {
		s.supervise.routingMu.Lock()
		defer s.supervise.routingMu.Unlock()
		guard = func(t Todo) bool { return t.Supervision == nil && t.DoneAt == nil && !t.Cancelled() }
	}
	change := func(v *Supervision) bool {
		if len(source) > 0 && !v.Assigned() {
			v.SupervisorSource = source[0]
		}
		v.Supervisor, v.DoneWhen, v.ExpectMinutes = supervisor, cleanDoneWhen(doneWhen), max(0, min(expect, 24*60))
		return true
	}
	var guards []db.TodoSupervisionGuard
	if dir := tododir.SupervisorDirection(ctx, supervisor, Todo{Supervision: &Supervision{Supervisor: supervisor}}, s.isLeader, s.directionForTodo); dir != "" {
		guards = []db.TodoSupervisionGuard{{DirectionID: &dir, DirectionIfEmpty: true}}
	}
	_, changed, err := s.updateSupervisionGuardedAt(ctx, id, time.Now().UTC(), guard, change, guards...)
	if err != nil {
		s.logf("task %s: supervision: %v", id, err)
	}
	return changed, err
}

// startSupervisionRound: a plan's task took todo id over to start a new Agent on it (task_plan continues, or its
// todo_id; takeTodoForTask), so the work from here is a new round of its supervision (#11553). A terminal review of the
// work before it (accepted or cancelled) stays in the ledger's reviews, as history, and no longer decides the to-do's
// state: the ledger goes back to going on, with no reworks and no owner wait yet. Otherwise every client (web
// acceptanceStands, Apple, Android and the hub's triage alike) went on showing the earlier round's acceptance on the
// new work, filed the to-do under Just finished or Done whenever its new Agent stopped, and superviseJudged dropped the
// new round's stops as more work sent after an acceptance. That rule stays for what it was made for (#3156, #7539):
// more work sent to an accepted task's Agent, a message on its card, a Reopen by hand. A to-do with no ledger gets
// none here, and a ledger in any other state is the current round's already.
func (s *Service) startSupervisionRound(ctx context.Context, id string) {
	t, ok := s.todoNow(id)
	if !ok || t.Supervision == nil {
		return
	}
	s.clearDriftCheck(id)
	s.tasks.turns.ClearPlaceholder(ctx, id, false)
	wasParked := t.Supervision.Parking() != nil
	if _, _, err := s.updateSupervision(ctx, id, func(v *Supervision) bool {
		changed := false
		if v.State == todobook.ReviewAccepted || v.State == todobook.ReviewCancelled {
			v.State, v.Round, v.StalledReworkRounds, v.Waits, v.ResumedAt = "", 0, 0, nil, nil
			changed = true
		}
		if p := v.Parking(); p != nil { // replacement round ends the park (incl. command-watch); hook stamps ParkEndedAt
			p.WatchStopped = true
			v.State = parkwatch.EndedParkState(v.Round)
			changed = true
		}
		// A new Agent round is distinct evidence even when a scope already cleared the terminal state; the epoch
		// still prevents a failed takeover restoring acceptance.
		if v.QuietUntil != nil || v.QuietSince != nil {
			v.QuietUntil, v.QuietSince = nil, nil
			changed = true
		}
		if s.supervise.roundEpochs == nil {
			s.supervise.roundEpochs = map[string]uint64{}
		}
		s.supervise.roundEpochs[id]++
		return changed
	}); err != nil {
		s.logf("task %s: new supervision round: %v", id, err)
		return
	}
	if wasParked {
		s.dropPendingSignals(id, sigParkedDue)
	}
}

func (s *Service) dropPendingSignals(id string, kinds ...string) { // named in-process/durable pending keys
	keys := make([]string, len(kinds))
	for i, kind := range kinds {
		keys[i] = id + "|" + kind
	}
	s.supervise.mu.Lock()
	forgetPendingLocked(s, keys...)
	s.supervise.mu.Unlock()
}
func pendingSince(before, after string, since *time.Time, now time.Time) *time.Time {
	return taskapp.PendingSince(before, after, since, now)
}
func cardlessToldSince(before, after string, told *time.Time) *time.Time {
	return taskapp.CardlessToldSince(before, after, told)
}

// updateSupervision changes todo id's ledger (a new one when it has none) with change, which says whether it changed
// anything; the ledger as it is then. Writes are one at a time.
func (s *Service) updateSupervision(ctx context.Context, id string, change func(*Supervision) bool) (Supervision, bool, error) {
	return s.updateSupervisionAt(ctx, id, time.Now().UTC(), change)
}

type taskReviewClose struct {
	reason        string
	accepted      bool
	exempt        taskCloseExempt
	ownerDelivery *ownerResultDelivery
	closed        bool
	row           *db.TodoRow
	after         func()
	expected      db.TodoReviewGuard
}

// updateSupervisionWithClose validates on a private ledger, then commits it with a terminal review's closure before
// the caller records any review effects. A late activity refusal therefore leaves no review on the open task.
func (s *Service) updateSupervisionWithClose(ctx context.Context, id string, change func(*Supervision) bool, closing *taskReviewClose) (Supervision, bool, error) {
	return s.updateSupervisionGuardedWithClose(ctx, id, nil, change, closing)
}

// updateSupervisionGuardedWithClose validates a current-todo guard and a private ledger in one write boundary,
// committing a terminal review's closure before any post-commit effects run.
func (s *Service) updateSupervisionGuardedWithClose(ctx context.Context, id string, guard func(Todo) bool, change func(*Supervision) bool, closing *taskReviewClose, guards ...db.TodoSupervisionGuard) (Supervision, bool, error) {
	if closing == nil {
		return s.updateSupervisionGuarded(ctx, id, guard, change, guards...)
	}
	if closing.accepted {
		if err := s.outboundCompletionError(ctx, id); err != nil {
			return Supervision{}, false, err
		}
	}
	return s.updateSupervisionWithCloseBody(ctx, id, guard, change, closing, guards...)
}
func (s *Service) updateSupervisionWithCloseBody(ctx context.Context, id string, guard func(Todo) bool, change func(*Supervision) bool, closing *taskReviewClose, guards ...db.TodoSupervisionGuard) (Supervision, bool, error) {
	s.fleet.list.LoadSeen(ctx, activityHost{s})
	_ = s.loadTaskActivity(ctx)
	var progressEv taskapp.TerminalEvent
	defer func() {
		if progressEv.Valid() {
			s.notifyInboxTaskProgress(progressEv)
		}
	}()
	v, changed, err := func() (Supervision, bool, error) {
		if closing.accepted {
			// Serialize accepted reviews with turn starts (completionMu -> todos.writing -> supervise.writeMu).
			s.tasks.completionMu.Lock()
			defer s.tasks.completionMu.Unlock()
		}
		// Match guarded supervision writes: the to-do writer must be acquired before the ledger writer.
		s.todos.writing.Lock()
		defer s.todos.writing.Unlock()
		s.supervise.writeMu.Lock()
		defer s.supervise.writeMu.Unlock()
		v, changed, ev, err := s.updateSupervisionGuardedLockedAtEvent(ctx, id, time.Now().UTC(), guard, change, closing, guards...)
		progressEv = ev
		return v, changed, err
	}()
	if closing.after != nil {
		closing.after()
	}
	return v, changed, err
}

// updateSupervisionAt is updateSupervision at the caller's supervision-pass time.
func (s *Service) updateSupervisionAt(ctx context.Context, id string, now time.Time, change func(*Supervision) bool) (Supervision, bool, error) {
	return s.updateSupervisionGuardedAt(ctx, id, now, nil, change)
}

// updateSupervisionGuarded is updateSupervision with a current-todo guard evaluated in the same write boundary.
func (s *Service) updateSupervisionGuarded(ctx context.Context, id string, guard func(Todo) bool, change func(*Supervision) bool, guards ...db.TodoSupervisionGuard) (Supervision, bool, error) {
	return s.updateSupervisionGuardedAt(ctx, id, time.Now().UTC(), guard, change, guards...)
}

// updateSupervisionGuardedAt preserves both the caller's supervision-pass time and the guarded write boundary.
func (s *Service) updateSupervisionGuardedAt(ctx context.Context, id string, now time.Time, guard func(Todo) bool, change func(*Supervision) bool, guards ...db.TodoSupervisionGuard) (Supervision, bool, error) {
	var progressEv taskapp.TerminalEvent
	defer func() {
		if progressEv.Valid() {
			s.notifyInboxTaskProgress(progressEv)
		}
	}()
	if guard != nil || len(guards) > 0 && (guards[0].DirectionID != nil || guards[0].ClearStartFailureAt != nil) {
		// Match editTodo's write boundary: todos.writing -> supervise.writeMu.
		s.todos.writing.Lock()
		defer s.todos.writing.Unlock()
	}
	s.supervise.writeMu.Lock()
	defer s.supervise.writeMu.Unlock()
	v, changed, ev, err := s.updateSupervisionGuardedLockedAtEvent(ctx, id, now, guard, change, nil, guards...)
	progressEv = ev
	return v, changed, err
}

// updateSupervisionLockedAt is updateSupervisionAt with supervise.writeMu already held.
func (s *Service) updateSupervisionLockedAt(ctx context.Context, id string, now time.Time, change func(*Supervision) bool) (Supervision, bool, error) {
	return s.updateSupervisionGuardedLockedAt(ctx, id, now, nil, change, nil)
}

// updateSupervisionGuardedLockedAt is the guarded form with supervise.writeMu already held.
func (s *Service) updateSupervisionGuardedLockedAt(ctx context.Context, id string, now time.Time, guard func(Todo) bool, change func(*Supervision) bool, closing *taskReviewClose, guards ...db.TodoSupervisionGuard) (Supervision, bool, error) {
	v, changed, _, err := s.updateSupervisionGuardedLockedAtEvent(ctx, id, now, guard, change, closing, guards...)
	return v, changed, err
}
func (s *Service) updateSupervisionGuardedLockedAtEvent(ctx context.Context, id string, now time.Time, guard func(Todo) bool, change func(*Supervision) bool, closing *taskReviewClose, guards ...db.TodoSupervisionGuard) (Supervision, bool, taskapp.TerminalEvent, error) {
	if err := s.todos.warm(ctx, id); err != nil {
		return Supervision{}, false, taskapp.TerminalEvent{}, err
	}
	t, ok := s.todoNow(id)
	if !ok {
		return Supervision{}, false, taskapp.TerminalEvent{}, db.ErrTodoNotFound
	}
	v := t.Supervision.Clone()
	if v == nil {
		v = (&Supervision{}).Clone()
	}
	if guard != nil && !guard(t) {
		return *v, false, taskapp.TerminalEvent{}, nil
	}
	var sg db.TodoSupervisionGuard
	if len(guards) > 0 {
		sg = guards[0]
	}
	pgLedger := s.supervisionDB() != nil && s.todoDB() != nil
	if sg.ExternalRun != nil && s.todoDB() != nil && s.supervisionDB() == nil {
		return Supervision{}, false, taskapp.TerminalEvent{}, errors.New("to-do supervision store unavailable")
	}
	var direction *string
	if !sg.DirectionIfEmpty || t.DirectionID == "" {
		direction = sg.DirectionID
	}
	priorAt := v.UpdatedAt
	before := v.State
	var parkedAt time.Time
	if p := v.Parking(); p != nil {
		parkedAt = p.At
	}
	park := v.Parking()
	if !change(v) {
		return *v, false, taskapp.TerminalEvent{}, nil
	}
	v.Criteria = db.AlignTodoCriteria(v.DoneWhen, v.Criteria)
	v.UpdatedAt = now.UTC()
	if v.State == todobook.ReviewPending && len(v.Reviews) > 0 {
		// Provider wakes are not all the requested result. An Agent-owned wait stays parked and quiet until its
		// exact condition is observed; the signal interceptor handles the matching pending review below.
		if p := &v.Reviews[len(v.Reviews)-1]; p.AgentWait != nil && p.AgentWait.Outcome == "" && !agentWaitConditionMet(t, p) {
			v.State = todobook.ReviewParked
			v.PendingSince = nil
		}
	}
	if p := v.Parking(); !parkedAt.IsZero() && (p == nil || !p.At.Equal(parkedAt)) {
		for i := len(v.Reviews) - 1; i >= 0; i-- {
			r := &v.Reviews[i]
			if r.Verdict == todobook.ReviewParked && r.At.Equal(parkedAt) {
				r.ParkEndedAt = v.UpdatedAt
				if i+1 < len(v.Reviews) {
					r.ParkEndedAt = v.Reviews[i+1].At
					if r.AgentWait != nil && taskapp.FenceSupersededAgentWait(r.AgentWait.Outcome, r.AgentWait.WakeSentAt, r.Until, r.ParkEndedAt) {
						r.WatchStopped, r.AgentWait.Outcome, r.AgentWait.WakeSentAt = true, agentWaitOutcomeCancelled, r.ParkEndedAt
					}
				}
				break
			}
		}
	}
	v.PendingSince = pendingSince(before, v.State, v.PendingSince, v.UpdatedAt)
	if park != nil && v.State == todobook.ReviewPending && !park.DeployObservation.CheckedAt.IsZero() {
		park.DeployObservation.PendingSince = v.UpdatedAt.Truncate(time.Microsecond)
	}
	v.CardlessToldAt = cardlessToldSince(before, v.State, v.CardlessToldAt)
	if park != nil && v.State == todobook.ReviewPending && park.ExternalPR != nil && park.ExternalPR.Wakes(park) {
		// Match the review period after a reload. Postgres stores PendingSince to microsecond precision.
		park.ExternalPR.PendingSince = v.UpdatedAt.Truncate(time.Microsecond)
	}
	sg.ClearStartFailureAt = taskapp.ClearStartFailureForState(sg.ClearStartFailureAt, v.State)
	if v.State == todobook.ReviewRework && (t.Supervision == nil || t.Supervision.Round != v.Round) {
		s.accept.CancelRework(id)
	}
	if closing != nil && !t.IsConcern() {
		var err error
		closing.expected.PriorSupervisionAt = &priorAt
		closing.row, closing.after, err = s.reviewDoneTodoLocked(ctx, id, closing, v, false)
		closing.closed = closing.row != nil
		if err != nil {
			if errors.Is(err, db.ErrTodoSupervisionChanged) {
				s.refreshTodoSupervision(ctx, id)
			}
			return Supervision{}, false, taskapp.TerminalEvent{}, err
		}
		if closing.closed {
			return *v, true, taskapp.TerminalEvent{}, nil // the row and ledger were published together
		}
		// ReviewTodo also commits the ledger when the task was already closed.
	} else if st := s.supervisionDB(); st != nil && s.todoDB() != nil {
		row := v.Row(id)
		row.StateGuard = sg
		row.StateGuard.PriorAt, row.StateGuard.DirectionID = &priorAt, direction
		if err := records.SaveReviews(ctx, st, row, &v.Reviews); err != nil {
			if errors.Is(err, db.ErrTodoSupervisionChanged) {
				s.refreshTodoSupervision(ctx, id)
			}
			return Supervision{}, false, taskapp.TerminalEvent{}, err
		}
	}
	var revision *int64
	if pgLedger {
		revision = records.SupervisionRevision(ctx, s.todoDB(), id)
	}
	s.todos.mu.Lock()
	clearedFailedStart := false
	if cur := s.todos.todos[id]; cur != nil {
		if sg.CoveredByTarget != "" {
			if !pgLedger {
				target := s.todos.todos[sg.CoveredByTarget] // validate under the same write lock as the edge commit
				if target == nil || target.DoneAt != nil || target.Cancelled() || target.StartError != "" || (sg.CoveredByScope != nil && sg.CoveredByScope.Fingerprint != "" && sg.CoveredByScope.Fingerprint != coveredByScopeFingerprint(*target)) || (sg.CoveredByScope != nil && sg.CoveredByScope.RequireActiveAgent && !todobook.TodoHasActiveAgent(*target)) {
					s.todos.unlockMutated()
					return Supervision{}, false, taskapp.TerminalEvent{}, db.ErrTodoCoveredByChanged
				}
			}
			cur.CoveredBy = sg.CoveredByTarget
		}
		if sg.ClearStartFailureAt != nil && cur.FailedStart() {
			if clearedFailedStart = taskapp.SameFailureMoment(cur.DoneAt, sg.ClearStartFailureAt); clearedFailedStart {
				s.todos.applyStartFailureLocked(cur, nil, "", now.UTC(), 0)
			} else if !pgLedger {
				s.todos.unlockMutated()
				return Supervision{}, false, taskapp.TerminalEvent{}, db.ErrTodoStateConflict
			}
		}
		cur.PublishSupervision(v, sg, direction, revision, now.UTC())
	}
	s.todos.unlockMutated(id)
	s.todosChanged(ctx)
	if clearedFailedStart {
		s.resolveCard(taskFailedCardID(id))
		s.republishTodoPlan(ctx, t)
	}
	after := t // a review or an owner wait opened a round (a judgment closes its own)
	if after.Supervision = v; roundbind.RoundOpened(todobook.RoundOpens(after)).After(roundbind.RoundOpened(todobook.RoundOpens(t))) {
		s.tasks.judging.Go(s.runCtx(), "", func(ctx context.Context) { s.markRound(ctx, id, time.Time{}) })
	}
	return *v, true, supervisionProgressEvent(t, before, *v), nil
}
func supervisionProgressEvent(t Todo, beforeState string, v Supervision) taskapp.TerminalEvent {
	if t.DoneAt != nil || t.Cancelled() || t.ItemType == db.ItemTypePersonal || t.IsConcern() || isAskTodo(t.ID) {
		return taskapp.TerminalEvent{}
	}
	var parkedReason, headline, reason, note, link string
	if p := v.ParkedOf(); p != nil {
		parkedReason = p.Reason
	}
	if n := len(v.Reviews); n > 0 {
		r := v.Reviews[n-1]
		headline, reason, note, link = r.Headline, r.Reason, r.Note, r.Link
	}
	summary := taskapp.SupervisionProgressSummary(v.State, parkedReason, headline, reason, note, link)
	return taskapp.SupervisionProgressEvent(t.ID, t.Title, t.InboxItem, beforeState, v.State, summary, v.UpdatedAt)
}

// refreshTodoSupervision lets a retry use the ledger a concurrent manager committed. The ledger writer is held.
func (s *Service) refreshTodoSupervision(ctx context.Context, id string) {
	rows, err := s.supervisionDB().ListTodoSupervision(ctx)
	if err != nil {
		s.logf("task %s: reload supervision: %v", id, err)
		return
	}
	for _, row := range rows {
		if row.TodoID != id {
			continue
		}
		next := todobook.SupervisionFromRow(row)
		s.todos.mu.Lock()
		if cur := s.todos.todos[id]; cur != nil {
			if cur.Supervision != nil {
				next.Progress = todobook.OwnCopy(cur.Supervision.Progress)
			}
			cur.Supervision = next
			cur.ResetReopenedUserCheck(time.Time{})
		}
		s.todos.unlockMutated(id)
		s.todosChanged(ctx)
		return
	}
}

// noteProgress keeps p as supervised task id's progress (in memory, no ledger write: see Supervision.Progress) and
// tells the apps; false when id is no supervised task or p is a legacy startup notice.
func (s *Service) noteProgress(ctx context.Context, id string, p TaskProgress) bool {
	if todobook.IsCodexRouteProgress(&p) {
		return false
	}
	s.todos.mu.Lock()
	cur := s.todos.todos[id]
	ok := cur != nil && cur.Supervision != nil
	if ok {
		v := cur.Supervision.Clone()
		v.Progress = &p
		cur.Supervision = v
	}
	s.todos.mu.Unlock()
	if ok {
		s.todosChanged(ctx)
	}
	return ok
}

// clearDoneProgress drops a prior turn's in-memory done report when a new turn begins on supervised task id, so an
// earlier done report cannot settle shells left behind by a later turn (#16418).
func (s *Service) clearDoneProgress(ctx context.Context, id string) {
	s.todos.mu.Lock()
	cur := s.todos.todos[id]
	cleared := false
	if cur != nil && cur.Supervision != nil && cur.Supervision.Progress != nil && cur.Supervision.Progress.Kind == upReportDone {
		v := cur.Supervision.Clone()
		v.Progress = nil
		cur.Supervision = v
		cleared = true
	}
	s.todos.mu.Unlock()
	if cleared {
		s.todosChanged(ctx)
	}
}

// ---- the snapshot ----
// taskHealth is how supervised task t stands, for the snapshot: a label and a rank (lower: the more it needs the
// assistant). "" for a task that is not supervised.
func taskHealth(t Todo, agents []proto.Session, now time.Time) (string, int) {
	v := t.Supervision
	if v == nil {
		return "", 5
	}
	if label, rank, ok := taskapp.TaskHealthByState(v.StateOf(t), triageReviewState(t) == todobook.ReviewNeedsUser, func() string { return parkedHealth(v.ParkedOf(), now.Location()) }); ok {
		return label, rank
	}
	if t.FailedStart() {
		// Its agent never started: stored done (#1077) but nothing was done. Only the supervisor can retry it, so it
		// heads the list rather than sitting among the finished ones.
		return "启动失败，待你处理（重试只有你能做）", 0 // i18n-ignore: the snapshot is the assistant's prompt
	}
	if v.Investigation != nil && v.Investigation.Rejections.AwaitingAction() {
		return closeoutgate.HealthLabel(v.Investigation.Rejections.Count()), 0
	}
	if t.DoneAt != nil {
		return "", 8
	}
	if v.Waits != nil { // the judge found it stopped on what its agent says is the owner's decision (#1277)
		return "Agent 停下说要用户拍板：先判断是不是用户的事，别直接验收", 0 // i18n-ignore: the snapshot is the assistant's prompt
	}
	if snapshotDoneRule(t, agents, nil, nil, now, now.Location()) == ruleAccepted {
		// v.state masks an accepted review after reopening; acceptanceStands inside the shared triage rule still holds
		// until a newer review. Reopened accepted work is normal, not a second delivery awaiting review (#5732).
		return "正常", 5 // i18n-ignore: the snapshot is the assistant's prompt
	}
	if deliveryAwaitsReview(t, agents) {
		return "已交付·待看", 1 // i18n-ignore: the snapshot is the assistant's prompt
	}
	if b := t.StoppedRuntimeBlock(agents); b != nil {
		return blockHealth(*b, now), 2
	}
	if label, rank, ok := taskapp.TaskHealthByAgents(agents, now, stallAfter(v.ExpectMinutes), taskprojection.AliveBackgroundWork, taskprojection.LastSessionProgress, v.ActiveTimeSince, schedule.HumanDuration); ok {
		return label, rank
	}
	if v.StateOf(t) == todobook.ReviewRework {
		return fmt.Sprintf("返工第 %d 轮", v.Round), 3
	}
	return "正常", 5
}
