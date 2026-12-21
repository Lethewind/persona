package assistant

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/i18n"
)

// unstartedTodo uses durable state, not the old process's retrying, reusing or receipt maps. Even a released
// agent means this task has run before; a user-completed or cancelled task must stay closed.
func unstartedTodo(t Todo) bool {
	return t.Origin != "" && t.DoneAt == nil && !t.Cancelled() && t.StartError == "" && len(t.Agents) == 0
}

// recoverTaskStarts resolves starts left without a result by the previous process.
// A keyed start can use the same node receipt after reconnect. Legacy starts
// still need a person to check the computer before starting again.
func (s *Service) recoverTaskStarts(ctx context.Context, before time.Time) error {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return err
	}
	// Read plans before changing any: writing one task's error updates the whole plan's UpdatedAt, including
	// its other interrupted starts. Old plans are left alone rather than reviving historical work on deployment.
	plans := map[string]*TaskPlan{}
	conversations := map[string]bool{}
	for _, t := range s.todosWhere(ctx, "*", func(t *Todo) bool { return todoWaitsForStart(*t, before) }) {
		if t.PlanID == "" {
			// A reused topic to-do intentionally has no PlanID; its plan holds ReuseTodo instead.
			conversations[t.Origin] = true
			continue
		}
		if _, ok := plans[t.PlanID]; ok {
			continue
		}
		p, err := s.loadPlan(ctx, t.PlanID)
		if errors.Is(err, errPlanNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		plans[t.PlanID] = p
	}
	for conversation := range conversations {
		group, err := s.conversationPlans(ctx, conversation)
		if err != nil {
			return err
		}
		for _, p := range group {
			plans[p.ID] = p
		}
	}
	queuePlans, queueErr := s.readQueueCandidatePlans(ctx)
	reason := i18n.T(s.lang(ctx), "assistant-tasks.start_interrupted")
	var failures []error
	for _, p := range plans {
		if p.State != planStarted || p.UpdatedAt.After(before) {
			continue
		}
		for i, pt := range p.Tasks {
			if pt.StandingHoldPlanID != "" {
				s.ensureStandingHoldPlan(ctx, p, i, pt)
				continue
			}
			// A queued task is deliberately waiting for the admission queue loop: leave it for that loop, do not fail
			// it as an interrupted start (#6909).
			if pt.TodoID == "" || pt.Error != "" || pt.Start != nil && pt.startAttempt == nil || pt.Queue != nil {
				continue
			}
			if (pt.startAttempt == nil && p.UpdatedAt.Before(before.Add(-pt.planStartTimeout()))) || s.taskStartOnWay(pt.TodoID) {
				continue
			}
			if pt.startAttempt != nil {
				if todo, ok := s.todoNow(pt.TodoID); !ok || !todoWaitsForStart(todo, pt.startAttempt.Since) {
					continue
				}
				pt.planID, pt.planIndex = p.ID, i
				if pt.canWaitForReconnect() && s.parkReconnectStart(ctx, pt, false) {
					continue
				}
			} else if startsWithPersonalAgent(pt) {
				keep, err := rolepipeline.PreservePersonalStart(ctx, personalHost{s, Todo{ID: pt.TodoID}})
				if err != nil {
					failures = append(failures, err)
					continue
				}
				if keep {
					continue
				}
			}
			failed, err := s.failTodoIf(ctx, pt.TodoID, reason, func(t Todo) bool {
				return unstartedTodo(t) && (t.PlanID == p.ID || pt.ReuseTodo == t.ID) && t.Origin == p.Conversation
			}, pt.run)
			if err != nil {
				failures = append(failures, err)
			}
			if !failed {
				continue
			}
			if err := s.patchPlanTask(ctx, p.ID, i, func(t *PlanTask) { t.Error = reason }); err != nil {
				failures = append(failures, err)
			}
			s.tasks.mu.Lock()
			s.tasks.receipted[pt.TodoID] = time.Now()
			s.tasks.mu.Unlock()
			if _, err := s.appendFeed(ctx, p.Conversation, feedReceipt, pt.TodoID, receiptBody{Title: pt.Title, State: "failed",
				Summary: i18n.T(s.lang(ctx), "assistant-tasks.failed_start", i18n.Args{"reason": reason})}); err != nil {
				failures = append(failures, err)
			}
			if todo, ok := s.todoNow(pt.TodoID); ok {
				s.taskStartFailed(ctx, todo, pt.Machine, pt.Start, reason)
				s.taskReport(todo, reportFailed, pt.Machine, [2]string{}, reason, nil)
			}
		}
	}
	if queueErr != nil {
		failures = append(failures, queueErr)
	} else {
		s.recoverAdmissionQueueClaimsIn(ctx, queuePlans, before)
	}
	return errors.Join(failures...)
}
