package assistant

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dispatchmatch"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// dispatchOverlap keeps the full tool guidance while allowing a task card or HTTP start response to name the
// existing task in plain language.
type dispatchOverlap struct {
	error
	todoID       string
	todoTitle    string
	taskIndex    int
	certainty    assistantwire.PlanOverlapCertainty
	todoState    assistantwire.PlanOverlapTodoState
	hardIdentity bool
}

func (e dispatchOverlap) Unwrap() error { return e.error }

func (e dispatchOverlap) certaintyOrDefault() assistantwire.PlanOverlapCertainty {
	if e.certainty == assistantwire.PlanOverlapCertaintyConfirmed || e.certainty == assistantwire.PlanOverlapCertaintySuspected {
		return e.certainty
	}
	return assistantwire.PlanOverlapCertaintySuspected
}

// checkDispatchReuse requires a choice for an exact match or a high-confidence overlap before planning. Planning
// keeps the #18725 contract: a distinct_from declaration can separate a writable follow-up from a read-only look
// while the plan is drawn; the read-only scope gate is enforced again at start/dispatch.
func (s *Service) checkDispatchReuse(ctx context.Context, self string, task PlanTask, request *BriefRequest) error {
	return s.checkDispatchReuseAt(ctx, self, "", 0, task, request, false, false)
}

// checkDispatchReuseForStart is the execution-time gate: a bare distinct_from reason cannot waive the read-only
// scope gate once an Agent is actually started or a plan Start is resolved (#29999).
func (s *Service) checkDispatchReuseForStart(ctx context.Context, self string, task PlanTask, request *BriefRequest) error {
	return s.checkDispatchReuseAt(ctx, self, "", 0, task, request, true, false)
}

func (s *Service) checkDispatchReuseAt(ctx context.Context, self, excludePlanID string, taskIndex int, task PlanTask, request *BriefRequest, strictReadonly, background bool) error {
	if task.Skipped || task.ReuseTodo != "" || strings.TrimSpace(task.Continues) != "" || self == "" {
		return nil
	}
	if request == nil && task.InboxItem == "" && task.Title == "" && task.Goal == "" && task.Prompt == "" {
		return nil
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return fmt.Errorf("cannot check the existing task: %w; nothing was dispatched", err)
	}

	if err := taskapp.ReadonlyClosedFrom(ctx).Recheck(taskIndex, excludePlanID,
		func(machine string) bool { return s.autonomousCaller(ctx, machine, self).Allowed() },
		func(id string) bool {
			todo, ok := s.todoNow(id)
			readonly, err := s.readonlyStage(ctx, id)
			return ok && err == nil && readonly && s.isInternalClosedReadonlyTodo(ctx, todo)
		}); err != nil {
		return err
	}
	var tokens []string
	if request != nil {
		tokens = dispatchmatch.RequestTokens(request.Text)
	}
	s.todos.mu.RLock()
	var eligible []Todo
	for _, todo := range s.todos.todos {
		if todo.Cancelled() || todo.failedStart() || (excludePlanID != "" && todo.PlanID == excludePlanID) {
			continue
		}
		if todo.Origin == self || todo.Supervision != nil && todo.Supervision.Supervisor == self {
			eligible = append(eligible, copyTodoLocked(todo))
		}
	}
	s.todos.mu.RUnlock()

	// Exact active/reusable title matches are deterministic evidence; a declaration alone creates no match.
	remaining := eligible[:0]
	distinct := distinctReasonMap(task)
	var firstOverlap error
	var missing []string
	for _, todo := range eligible {
		titleMatch := strings.TrimSpace(task.Title) != "" && dispatchmatch.SameTitle(task.Title, todo.Title)
		activeSameTitle := titleMatch && todo.DoneAt == nil && s.todoHasActiveAgent(ctx, todo)
		reusableSameTitle := titleMatch && (todo.DoneAt == nil || time.Since(*todo.DoneAt) <= dispatchRecentClose) && s.reusableDispatchAgent(ctx, todo)
		sameTitle := activeSameTitle || reusableSameTitle
		if !sameTitle {
			remaining = append(remaining, todo)
			continue
		}
		certainty := assistantwire.PlanOverlapCertaintySuspected
		if sameTitle && todo.DoneAt == nil && dispatchmatch.SameOriginOrDirection(self, task.DirectionID, todo.Origin, todo.DirectionID) && s.effectiveScopeMatches(ctx, self, task, todo) {
			certainty = assistantwire.PlanOverlapCertaintyConfirmed
		}
		if err := s.checkMatchedDispatchReuseAt(ctx, self, taskIndex, task, todo, false, certainty, false, strictReadonly, excludePlanID != ""); err != nil {
			if firstOverlap == nil {
				firstOverlap = err
			}
			if !dispatchmatch.Covered(todo.ID, distinct) {
				missing = append(missing, todo.ID)
			}
		}
	}
	if firstOverlap != nil {
		if len(missing) > 1 {
			return fmt.Errorf("%w %s", firstOverlap, dispatchmatch.NeedsReason(missing))
		}
		return firstOverlap
	}
	// A declaration clears only its own candidate, never request, Inbox or semantic matches.
	eligible = remaining

	index, certainty, hardIdentity := dispatchmatch.RequestMatch(len(eligible), func(i int) (bool, bool, bool, bool) {
		todo := eligible[i]
		explicit := dispatchmatch.ExplicitToken(tokens, todo.ID, len(todo.Agents), func(j int) (string, bool) {
			return todo.Agents[j].SessionID, todo.Agents[j].DismissedAt != nil
		})
		sameRequest := false
		if todo.DoneAt == nil && request != nil && request.MessageID != "" && request.Conversation != "" {
			if brief, ok := s.briefOfTodo(todo.ID); ok && brief.Request != nil {
				sameRequest = brief.Request.Conversation == request.Conversation && brief.Request.MessageID == request.MessageID
			}
		}
		sameInbox := todo.DoneAt == nil && task.InboxItem != "" && todo.InboxItem == task.InboxItem
		return explicit, sameRequest, sameInbox, sameRequest && dispatchmatch.SameTitle(task.Title, todo.Title)
	})
	if index >= 0 {
		return s.checkMatchedDispatchReuseAt(ctx, self, taskIndex, task, eligible[index], false, certainty, hardIdentity, strictReadonly, excludePlanID != "")
	}
	todo, found := s.similarDispatch(ctx, task, request, eligible, background)
	if !found {
		return nil
	}
	return s.checkMatchedDispatchReuseAt(ctx, self, taskIndex, task, todo, true, certainty, false, strictReadonly, excludePlanID != "")
}

func distinctReasonMap(task PlanTask) map[string]string {
	return dispatchmatch.ReasonMap(len(task.DistinctFrom), func(i int) (string, string) {
		return task.DistinctFrom[i].TodoID, task.DistinctFrom[i].Reason
	})
}

func (s *Service) isInternalClosedReadonlyTodo(ctx context.Context, todo Todo) bool {
	brief, ok := s.briefOfTodo(todo.ID)
	st, canRead := s.store().(taskapp.DeliveryDecisionLister)
	if !ok || !canRead || todo.Origin == "" || !todo.closedForGood() || todo.Cancelled() || s.todoHasActiveAgent(ctx, todo) {
		return false
	}
	rows, err := st.ListTodoDecisions(ctx, todo.ID, false)
	return err == nil && taskapp.InternalClosedReadonlyEligible(brief.StartedBy, brief.Trigger, brief.Reconstructed, todo.OwnerRequested || brief.Request != nil,
		slices.ContainsFunc(brief.Log, func(e BriefEvent) bool { return e.Approval != nil || e.DecisionID != "" }), rows)
}

func (s *Service) checkMatchedDispatchReuseAt(ctx context.Context, caller string, taskIndex int, task PlanTask, todo Todo, similar bool, certainty assistantwire.PlanOverlapCertainty, hardIdentity, strictReadonly, fromPlan bool) error {
	reasons := distinctReasonMap(task)
	readonlyMismatch := s.todoStages(ctx)[todo.ID].Readonly && !task.Readonly
	parked := todo.Supervision != nil && todo.Supervision.state(todo) == reviewParked
	// At execution/Start time the read-only scope gate is stronger than a bare distinct_from declaration (#29999).
	// A parked historical investigation is the narrow exception: an explicit, non-internal distinct_from reason
	// separates the new work without widening the parked task. Owner Start passes via override or closed distinct_from
	// (#32128); a closed task_plan also passes with owner decision.
	if strictReadonly && readonlyMismatch {
		_, approved := s.readonlyWriteApproval(ctx, todo.ID)
		if dispatchmatch.ReadonlyParkedDistinctSatisfied(todo.ID, todo.DoneAt != nil, parked, reasons, ownerOverlapOverrideReason) ||
			dispatchmatch.ReadonlyGateSatisfied(todo.ID, todo.DoneAt != nil, reasons, ownerStarts(ctx), ownerOverlapOverrideReason) || dispatchmatch.ReadonlyClosedApproved(todo.ID, todo.closedForGood(), fromPlan, approved, reasons) {
			return nil
		}
		admit := taskapp.ReadonlyClosedFrom(ctx)
		if dispatchmatch.ReadonlyClosedAutonomousAllowed(todo.ID, todo.closedForGood(), fromPlan, admit != nil, reasons, ownerOverlapOverrideReason) &&
			(admit.WasApproved(taskIndex, todo.ID) || s.admitReadonlyReviews(ctx, admit, taskIndex, todo, reasons)) {
			return nil
		}
		if hardIdentity {
			s.observeReadonlyGuard(todo, caller)
		}
		return dispatchOverlap{error: i18n.Err(dispatchmatch.ReadonlyOverlapErrorKey(todo.DoneAt != nil), i18n.Args{"todo": todo.ID}),
			todoID: todo.ID, todoTitle: todo.Title, taskIndex: taskIndex, certainty: assistantwire.PlanOverlapCertaintySuspected,
			todoState: s.todoOverlapState(ctx, todo), hardIdentity: hardIdentity}
	}
	if dispatchmatch.Covered(todo.ID, reasons) {
		// Only an owner Start may use the internal override wording. Another caller cannot mint it by quoting it.
		if reasons[todo.ID] != ownerOverlapOverrideReason || ownerStarts(ctx) ||
			!s.todoHasActiveAgent(ctx, todo) && !s.reusableDispatchAgent(ctx, todo) {
			return nil
		}
	}
	target, canSend := s.overlapAuthorizedAgentSendTarget(ctx, caller, todo)
	match := "matches this request"
	if similar {
		match = "has high overlap with this dispatch"
	}
	err := dispatchmatch.ExistingTodoErrorForState(todo.ID, todo.Title, match, target, canSend, todo.DoneAt != nil, dispatchmatch.Missing([]string{todo.ID}, reasons))
	return dispatchOverlap{
		error:        err,
		todoID:       todo.ID,
		todoTitle:    todo.Title,
		taskIndex:    taskIndex,
		certainty:    certainty,
		todoState:    s.todoOverlapState(ctx, todo),
		hardIdentity: hardIdentity,
	}
}

// A single winning match must not hide another closed read-only review named by this task.
func (s *Service) admitReadonlyReviews(ctx context.Context, admit *taskapp.ReadonlyClosedAdmit, index int, matched Todo, reasons map[string]string) bool {
	for id := range reasons {
		todo, ok := s.todoNow(id)
		readonly, err := s.readonlyStage(ctx, id)
		if !ok || err != nil {
			return false
		}
		if id != matched.ID {
			if !todo.closedForGood() || !readonly {
				continue
			}
			if _, approved := s.readonlyWriteApproval(ctx, id); approved {
				continue
			}
		}
		if !dispatchmatch.ReadonlyClosedAutonomousAllowed(id, todo.closedForGood(), true, s.isInternalClosedReadonlyTodo(ctx, todo), reasons, ownerOverlapOverrideReason) ||
			!admit.Match(index, id) {
			return false
		}
	}
	return true
}

// A reusable original conversation keeps the agent's context; a full compactable context remains reusable.
func (s *Service) reusableDispatchAgent(ctx context.Context, t Todo) bool {
	for _, a := range t.Agents {
		if a.DismissedAt != nil || a.SessionID == "" || !a.active() && (t.DoneAt == nil || time.Since(*t.DoneAt) > dispatchRecentClose) {
			continue
		}
		m, c, err := s.findAgent(ctx, a.MachineID, a.SessionID)
		if err != nil || !m.Reachable || c.Archived || c.IsDeleted() || contextFull(c) && !compactable(c) {
			continue
		}
		if c.Capabilities != nil && !c.Capabilities.StopCause.SupervisorMayResume() {
			continue
		}
		if (c.Status == proto.StatusIdle || c.Status == proto.StatusDone) && c.State != proto.StateWorking && c.State != proto.StateNeedsYou || stoppedAgent(c) && c.Capabilities != nil {
			return true
		}
	}
	return false
}
