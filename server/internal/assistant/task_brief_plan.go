package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dispatchmatch"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ---- the brief of a task_plan task (#3822) ----

// briefRequired refuses a plan's task without done_when (writable) or goal (read-only); continuations keep their brief.
func briefRequired(t *PlanTask) error {
	_, err := briefRequiredForPolicy(t, false)
	return err
}

func briefRequiredForPolicy(t *PlanTask, modelLed bool) (string, error) {
	return taskapp.CheckPlanBrief(t.Title, &t.Goal, &t.ContinuesWhy, t.Continues != "", t.DoneWhen, t.Readonly, modelLed)
}

func (s *Service) readonlyWriteApproval(ctx context.Context, id string) (time.Time, bool) {
	st, ok := s.store().(interface {
		ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error)
	})
	if !ok {
		return time.Time{}, false
	}
	rows, err := st.ListTodoDecisions(ctx, id, false)
	if err != nil {
		s.logf("task %s: read-only writable-scope approval: %v", id, err)
		return time.Time{}, false
	}
	readonlyAt := s.todoStages(ctx)[id].ReadonlyAt
	if readonlyAt.IsZero() {
		if plans, err := s.planAssignmentCandidates(ctx, id); err == nil {
			for _, plan := range plans {
				for _, task := range plan.Tasks {
					if task.TodoID == id && task.Readonly && plan.UpdatedAt.After(readonlyAt) {
						readonlyAt = plan.UpdatedAt
					}
				}
			}
		}
	}
	if readonlyAt.IsZero() {
		if todo, ok := s.todoNow(id); ok {
			for _, agent := range todo.Agents {
				if agent.LinkedAt.After(readonlyAt) {
					readonlyAt = agent.LinkedAt
				}
			}
		}
	}
	return taskapp.OwnerReadonlyApproval(rows, readonlyAt)
}

// openSuccessor is an open to-do that already carries on to-do id (continues, directly or down a chain of to-dos that
// did): a second continuation of id would be a second to-do for the same work (#6427). False when there is none.
func (s *Service) openSuccessor(id string) (Todo, bool) {
	seen := map[string]bool{id: true}
	next := []string{id}
	for len(next) > 0 {
		b := &s.tbriefs
		b.mu.Lock()
		b.init()
		var found []string
		for todo, l := range b.links {
			if l.Continues != "" && slices.Contains(next, l.Continues) && !seen[todo] {
				found = append(found, todo)
			}
		}
		b.mu.Unlock()
		slices.Sort(found)
		next = nil
		for _, todo := range found {
			seen[todo] = true
			if t, ok := s.todoNow(todo); ok && t.DoneAt == nil && !t.Cancelled() {
				return t, true
			}
			next = append(next, todo)
		}
	}
	return Todo{}, false
}

// errContinued refuses a task that continues prev when to-do succ already does.
func errContinued(prev string, succ Todo) error {
	return fmt.Errorf("continues: %s is already carried on by to-do %s (%q), which is still open. Do not open a second "+
		"to-do for the same work: plan the task with todo_id %s (it runs on that to-do), or send its agent what is new "+
		"(agent_send)", prev, succ.ID, succ.Title, succ.ID)
}

// takeOver binds a continuation to its original to-do, without stopping Agents or reopening it before Start.
// An unsafe or unauthorized handoff is refused, never replaced with a second to-do.
func (s *Service) takeOver(ctx context.Context, conversation string, t *PlanTask, planning bool) error {
	t.ReadonlyScopeChange, t.ReadonlyOwnerApproved = false, false
	id := cmp.Or(t.Continues, t.ReuseTodo)
	if id == "" {
		return nil
	}
	if t.Continues != "" && t.ReuseTodo != "" && t.ReuseTodo != t.Continues {
		return fmt.Errorf("continues and todo_id must name the same to-do")
	}
	if succ, ok := s.openSuccessor(t.Continues); ok {
		return errContinued(t.Continues, succ)
	}
	todo, err := s.taskTodoForConversation(ctx, conversation, id)
	if err != nil && t.Continues == "" && ownerStarts(ctx) && ctx.Value(ownerBackendTodoKey{}) == id {
		if manual, ok := s.todoNow(id); ok && manual.Origin == "" && supervisorOf(manual) == "" {
			todo, err = manual, nil
		}
	}
	if err != nil {
		return err
	}
	t.ReuseTodo = id
	if t.Readonly = taskapp.IsReadonlyTask(t.Readonly, t.Permission, t.Capability); t.Readonly {
		t.Capability = "readonly"
		return nil
	}
	stage := s.todoStages(ctx)[id]
	readonly := stage.Readonly || stage.ReadonlyOrigin
	if !readonly && (todo.PlanID != "" || todo.Origin != "") {
		if plan, at, err := s.currentPlanAssignment(ctx, todo); err == nil {
			prior := plan.Tasks[at]
			readonly = taskapp.IsReadonlyTask(prior.Readonly, cmp.Or(prior.StartPermission, prior.Permission), prior.Capability)
		} else if !errors.Is(err, errTaskNotInPlan) {
			return err
		}
		if !readonly {
			// A later plan that never started must not hide the read-only assignment that actually ran.
			if plans, histErr := s.planAssignmentCandidates(ctx, id); histErr == nil {
				for _, plan := range plans {
					for _, prior := range plan.Tasks {
						if prior.TodoID == id && taskapp.IsReadonlyTask(prior.Readonly, cmp.Or(prior.StartPermission, prior.Permission), prior.Capability) {
							readonly = true
						}
					}
				}
			}
		}
	}
	why := ""
	if t.Continues != "" {
		why = t.ContinuesWhy
		pred, _ := s.todoPredecessor(ctx, todo)
		grant, approved := s.continuationExecution(ctx, todo, pred)
		if t.ExecutionDecisionID != "" && (!approved || grant.ID != t.ExecutionDecisionID) {
			return permconfirm.ErrExecutionPermissionChanged
		}
		if approved && grant.ExecutionMode != "" {
			return s.bindExecutionGrant(t, grant)
		}
		if approved && why != "" && why != "continuation" && cmp.Or(t.Permission, "default") == "default" {
			t.ReadonlyOwnerApproved = true
			return nil
		}
	}
	if !readonly {
		return nil
	}
	if t.ReadonlyScopeChange, err = taskapp.CheckReadonlyReuse(id, why, t.CallerPermission, t.Capability); err == nil && t.ReadonlyScopeChange {
		t.ReadonlyOwnerApproved = ownerStarts(ctx)
		if !t.ReadonlyOwnerApproved {
			_, t.ReadonlyOwnerApproved = s.readonlyWriteApproval(ctx, id)
		}
		if t.ReadonlyOwnerApproved {
			t.ReadonlyScopeChange = false
		} else if !planning {
			t.ReadonlyOwnerApproved = s.freshReadonlyContinuation(ctx, taskapp.AuditedStartMachine(ctx), conversation, todo, t)
			if !t.ReadonlyOwnerApproved {
				s.observeReadonlyGuard(todo, conversation)
				return i18n.Err(dispatchmatch.ReadonlyScopeOwnerErrorKey(todo.closedForGood()), i18n.Args{"todo": id})
			}
		}
	} else if err != nil {
		s.observeReadonlyGuard(todo, conversation)
	}
	return err
}

func (s *Service) observeReadonlyGuard(todo Todo, caller string) {
	if caller == cmp.Or(supervisorOf(todo), todo.DirectionID) {
		s.autopull.ObserveGuard(todo.ID, caller, false)
	}
}

func (s *Service) freshReadonlyContinuation(ctx context.Context, machine, conversation string, todo Todo, t *PlanTask) bool {
	pred, ok := s.todoPredecessor(ctx, todo)
	if !ok || machine == "" || t.Continues != todo.ID || t.Reroute != nil || t.Readonly {
		return false
	}
	_, stopped, listed, err := s.todoAgentStopPresenceRow(ctx, pred.agent)
	return taskapp.ReadonlyContinuationMode(listed && stopped && err == nil && !todoHasActiveAgent(todo),
		pred.agent.MachineID == t.Machine, s.planSupervisorOrchestrates(ctx, machine, conversation, []PlanTask{*t}), s.trustedInternalCaller(ctx, machine, conversation))
}

// planBriefs gives each task of a plan from conversation (on machine) its brief as it will be kept, for the card to
// show before "Start": who asked is read off the conversation once (briefOrigin); a task that continues another takes
// that task's brief, with its criteria and expected time as they stand. The optional contracts from task_plan
// are in task order.
func (s *Service) planBriefs(ctx context.Context, machine, conversation string, tasks []PlanTask, contracts ...taskContract) error {
	return s.planBriefsFromOrigin(ctx, machine, conversation, tasks, nil, contracts...)
}

func (s *Service) planBriefsFromOrigin(ctx context.Context, machine, conversation string, tasks []PlanTask, origin *briefRecord, contracts ...taskContract) error {
	for i := range tasks {
		t := &tasks[i]
		var contract taskContract
		if i < len(contracts) {
			contract = contracts[i]
		}
		if t.Continues != "" {
			prev, ok, err := s.todo(ctx, t.Continues)
			if err != nil {
				return fmt.Errorf("task %d: continues: %w", i+1, err)
			}
			if !ok {
				return fmt.Errorf("task %d: continues: no task %q", i+1, t.Continues)
			}
			if prev.Origin == "" {
				return fmt.Errorf("task %d: continues: %s is the user's own to-do, not a task that was handed out", i+1, prev.ID)
			}
			brief, err := s.ensureTaskBrief(ctx, prev)
			if err != nil {
				return fmt.Errorf("task %d: continues: %v", i+1, err)
			}
			if t.ScopeRevision != "" && t.ScopeRevision != brief.scopeRevision().Format(time.RFC3339Nano) {
				return fmt.Errorf("task %d: the scope of %s changed; read its brief and plan the continuation again", i+1, prev.ID)
			}
			if contract.changesFrom(brief) != (taskContract{}) {
				return dispatchmatch.ContinuationContractError(i+1, prev.ID, true, prev.closedForGood())
			}
			// Its own prompt stays its own; what done means is the brief's, as its scope changes left it.
			// A continuation of an automatic brief keeps its current estimate. A manual or legacy brief becomes
			// automatic only now, through this task_plan dispatch, with the system default unless explicitly overridden.
			if t.EstimateSource == "" {
				if brief.EstimateSourceNow != "" {
					t.ExpectMinutes, t.EstimateSource = automaticEstimate(brief.ExpectNow, brief.EstimateSourceNow)
					t.EstimateEvidence = brief.EstimateEvidenceNow
				} else {
					t.ExpectMinutes, t.EstimateSource = automaticEstimate(0, "")
				}
			} else {
				t.ExpectMinutes, t.EstimateSource = automaticEstimate(t.ExpectMinutes, t.EstimateSource)
			}
			t.DoneWhen = brief.Criteria
			t.Brief = &brief
			continue
		}
		if origin == nil {
			o := s.briefOrigin(ctx, machine, conversation)
			origin = &o
		}
		rec := *origin
		if current, ok := s.committedBriefOfTodo(t.ReuseTodo); ok {
			if contract.changesFrom(current) != (taskContract{}) {
				reused, _ := s.todoNow(t.ReuseTodo)
				return dispatchmatch.ContinuationContractError(i+1, t.ReuseTodo, false, reused.closedForGood())
			}
			rec.taskContract = taskContract{WorkMode: current.WorkModeNow, CompletionMode: current.CompletionModeNow, WorkModeDeclared: current.workModeDeclared()}
		} else {
			if err := taskapp.ValidateDeliveryMode(s.deliveryGate(ctx), "", contract.CompletionMode); err != nil {
				return fmt.Errorf("task %d: %w", i+1, err)
			}
			rec.taskContract = contract.withDefaultWorkMode(t.Readonly)
		}
		if t.EstimateCalibration {
			s.estimateNewPlanTask(ctx, conversation, t)
		} else {
			t.ExpectMinutes, t.EstimateSource = automaticEstimate(t.ExpectMinutes, t.EstimateSource)
		}
		rec.ID, rec.CreatedAt = "brief_"+randomHex(8), time.Now().UTC()
		rec.EstimateEvidence = t.EstimateEvidence
		rec.DistinctFrom = slices.Clone(t.DistinctFrom)
		rec.RepositoryDuplicateWarnings = slices.Clone(t.RepositoryDuplicateWarnings)
		rec.Goal, rec.DoneWhen, rec.ExpectMinutes, rec.EstimateSource, rec.OutOfBounds = firstNonEmpty(t.Goal, t.Title), t.DoneWhen, t.ExpectMinutes, t.EstimateSource, t.OutOfBounds
		if rec.StartedBy != briefByOwner {
			rec.Reason = t.StartedWhy
		}
		v := (&taskBrief{rec: rec}).view()
		t.Brief = &v
	}
	return nil
}

// checkContinuationScope rejects a plan that was prepared against a different
// revision of the original brief. A later estimate updates the dispatch clock only.
func (s *Service) checkContinuationScope(t *PlanTask) error {
	if t.Continues == "" {
		return nil
	}
	current, ok := s.briefOfTodo(t.Continues)
	if !ok && t.Brief == nil {
		// A legacy direct caller with neither a saved brief nor one in the task has no scope revision to compare.
		return nil
	}
	if !ok || t.Brief == nil || current.ID != t.Brief.ID || !current.scopeRevision().Equal(t.Brief.scopeRevision()) {
		return continuationScopeChanged(t.Continues)
	}
	if !current.ClockAt.Equal(t.Brief.ClockAt) {
		t.ExpectMinutes, t.EstimateSource = automaticEstimate(current.ExpectNow, current.EstimateSourceNow)
		t.EstimateEvidence, t.Brief = current.EstimateEvidenceNow, &current
	}
	return nil
}

func continuationScopeChanged(todoID string) error {
	return fmt.Errorf("the scope of %s changed or is unavailable; read its brief and plan the continuation again", todoID)
}

// briefStarted keeps the brief of plan p's task t and appends one dispatch round: the card's brief, dated from the
// start for new work, or the brief it continues. Every task_plan dispatch, including reuse of a manual/legacy to-do,
// gets an explicit round id and estimate source. A plan saved before briefs gets a reconstructed brief.
func (s *Service) briefStarted(ctx context.Context, p *TaskPlan, t *PlanTask, todo Todo) {
	startedAt := time.Now().UTC()
	t.ExpectMinutes, t.EstimateSource = automaticEstimate(t.ExpectMinutes, t.EstimateSource)
	briefID := ""
	if current, ok := s.briefOfTodo(todo.ID); ok {
		briefID = current.ID // a reused to-do keeps its brief and gains a new dispatch round below
	} else if t.Continues != "" {
		prev, ok, err := s.todo(ctx, t.Continues)
		if err == nil && ok {
			var brief TaskBrief
			brief, err = s.ensureTaskBrief(ctx, prev)
			if err == nil {
				err = s.linkTaskBrief(ctx, brief.ID, todo.ID, prev.ID, t.ContinuesWhy)
				briefID = brief.ID
			}
		}
		if err != nil {
			s.logf("task %s: brief of %s: %v", todo.ID, t.Continues, err)
			return
		}
		if briefID == "" {
			s.logf("task %s: the task it continues (%s) is gone: it gets a brief of its own", todo.ID, t.Continues)
		}
	}
	if briefID == "" {
		rec := briefRecord{StartedBy: briefByUnknown, Conversation: p.Conversation, Goal: firstNonEmpty(t.Goal, t.Title),
			DoneWhen: t.DoneWhen, ExpectMinutes: t.ExpectMinutes, EstimateSource: t.EstimateSource,
			EstimateEvidence: t.EstimateEvidence, OutOfBounds: t.OutOfBounds, DistinctFrom: slices.Clone(t.DistinctFrom), RepositoryDuplicateWarnings: slices.Clone(t.RepositoryDuplicateWarnings)}
		if t.Brief != nil && !t.Brief.Reconstructed && t.Continues == "" {
			rec = t.Brief.briefRecord
		}
		rec.CreatedAt = startedAt // the clock starts when the work is handed out, not when it was proposed
		v, err := s.putTaskBrief(ctx, rec, todo.ID)
		if err != nil {
			s.logf("task %s: brief: %v", todo.ID, err)
			return
		}
		briefID = v.ID
	}
	roundID := p.ID + "/" + todo.ID + "@" + startedAt.Format(time.RFC3339Nano)
	_, changed, err := s.changeBrief(ctx, briefID, func(tb *taskBrief) bool {
		for _, e := range tb.st.Log {
			if e.Kind == briefEventDispatch && e.RoundID == roundID {
				return false
			}
		}
		tb.st.Log = append(tb.st.Log, BriefEvent{At: startedAt, Kind: briefEventDispatch, Todo: todo.ID,
			Source: "task_plan", PlanID: p.ID, RoundID: roundID, ExpectMinutes: t.ExpectMinutes,
			EstimateSource: t.EstimateSource, EstimateEvidence: t.EstimateEvidence})
		return true
	})
	if err != nil {
		s.logf("task %s: dispatch record: %v", todo.ID, err)
		return
	}
	if changed && t.EstimateCalibration {
		s.estimateDispatch(ctx, p, t, todo.ID, briefID, roundID, startedAt)
	}
}
