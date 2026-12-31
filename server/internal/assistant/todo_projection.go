package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/boardview"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todo/queuedplans"
	"github.com/nwverse/persona/server/internal/assistant/todo/roundread"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The To-dos view (#10226): what the manager works out for each to-do and for the list, by the pure projection in
// todo/projection (its rules: spec/fixtures/todo-view and spec/fixtures/todo-counts). This file is the adapter: it reads
// the to-dos as GET /api/v1/todos lists them, their runs' sessions and the owner's zone once per read, and hands them
// over as projection.Facts; the places also read the knowledge base's project titles. The routes call it once per read
// (todo_view_routes.go).

// todoProjection is a list's facts and their views, each ranked within its section; facts[i] and views[i] are the
// list's i-th row.
type todoProjection struct {
	historicalEvidence map[string]Todo
	facts              []projection.Facts
	views              []assistantwire.TodoSummary
	waits              []*assistantwire.TodoWait
	sections           []string
	primaryWaits       []*assistantwire.TodoPrimaryWait
	tasks              []taskReadProjection
	repos              map[string][]repository.TaskRepository
	err                error
	taskListErr        error // degraded rows can be displayed but cannot replace a complete snapshot
}

func (p todoProjection) historical(i int) bool {
	return i < len(p.tasks) && p.tasks[i].historical && p.tasks[i].nextChangeAt.IsZero() && p.views[i].NextChangeAt.IsZero()
}

// todoProjectionOf works out the view of every to-do of list at now. list holds the rows as GET /api/v1/todos lists
// them (formatTodo, with ask, decision_review and orphaned). The sessions read are those of the active runs of the
// to-dos the projection reads as open (a failed start included, whose runs still date its last activity), each
// computer asked once (todoRunSessions), and with them the pending cards of those runs (todoFactsOf).
func (s *Service) todoProjectionOf(ctx context.Context, list []listedTodo, now time.Time) todoProjection {
	cfg, _ := s.settingsLastGood(ctx)
	return s.projectTodoRows(ctx, list, now, nil, cfg, false)
}

// projectTodoRows is shared by list reads and view rechecks. For a subset, superseded supplies failed-start
// relationships from the whole list that the subset might not contain.
func (s *Service) projectTodoRows(ctx context.Context, list []listedTodo, now time.Time, superseded map[string][2]string, cfg Settings, bounded bool) todoProjection {
	return s.projectTodoReads(ctx, list, now, superseded, cfg, bounded, true)
}

// projectTodoReads uses the legacy placements for shared view tracking and builds
// the flat summaries for Core reads and their revision.
func (s *Service) projectTodoReads(ctx context.Context, list []listedTodo, now time.Time, superseded map[string][2]string, cfg Settings, bounded, legacy bool) todoProjection {
	ctx = roundread.With(ctx)
	inputs, _ := todolist.InputsFromContext(ctx)
	if inputs != nil {
		inputs.MarkRead(now)
	}
	states, err := s.readTodoDisplays(ctx, list, now)
	if err != nil {
		rejectTodoListCache(ctx)
		return todoProjection{err: err}
	}
	queueIDs := todoQueuedPlanIDs(list)
	reposByTodo, err := s.openTodoRepositories(ctx, queueIDs)
	if err != nil {
		return todoProjection{err: err}
	}
	populateTodoRepoGates(list, reposByTodo)
	targets := s.populateTodoReadiness(ctx, list, states, bounded, queueIDs)
	if err := s.populateTodoStartWaits(ctx, list, states, now, bounded, queueIDs); err != nil {
		return todoProjection{err: err}
	}
	facts, err := s.todoFactsOf(ctx, list, cfg.Zone.Location(), now, superseded)
	if err != nil {
		return todoProjection{err: err}
	}
	p := todoProjection{facts: facts, repos: reposByTodo,
		views: make([]assistantwire.TodoSummary, len(list)), waits: make([]*assistantwire.TodoWait, len(list)),
		sections: make([]string, len(list)), primaryWaits: make([]*assistantwire.TodoPrimaryWait, len(list)),
		tasks: make([]taskReadProjection, len(list))}
	checklist := s.moduleKernel(ctx).Loaded(modapi.PersonalTodosModule) // without a checklist Tasks also lists personal items
	observeTodoListInput(ctx, checklist, func(ctx context.Context) bool { return s.moduleKernel(ctx).Loaded(modapi.PersonalTodosModule) })
	briefIDs := make([]string, len(facts))
	coldBriefs := map[string]briefs.ColdLink{}
	for i := range facts {
		briefIDs[i] = facts[i].ID
		if h := list[i].Historical; h != nil {
			coldBriefs[facts[i].ID] = briefs.NewColdLink(facts[i].ID, h.Brief, briefs.LinkFromRow(h.Link), h.Head)
		}
	}
	briefFacts := s.tbriefs.ProjectionFacts(briefIDs, coldBriefs)
	for i := range facts {
		f := &facts[i]
		if p.taskListErr == nil && f.BlockerReadFailed {
			p.taskListErr = fmt.Errorf("incomplete projection for todo %s", f.ID)
		}
		applyTodoProjectionSettings(f, cfg)
		if canonical, ok := states[f.ID]; ok {
			f.Canonical = &canonical
			f.StateRevision = max(f.StateRevision, canonical.StateRevision)
			if target, ok := targets[projection.WaitTodoTarget(canonical)]; ok {
				f.CanonicalWaitTodo = &target
			}
		}
		if len(targets) > 0 {
			if target, ok := targets[parkedBlockerTodoID(list[i].Todo)]; ok {
				f.Supervision.Parked.TargetTodo = &target
			}
		}
		if target, ok := superseded[f.ID]; ok && !f.HasPriorAgentRound() {
			f.Superseded = true
			f.SupersededBy, f.SupersededByTitle = target[0], target[1]
		}
		row := &list[i]
		p.tasks[i].summary.RolePipeline = row.RolePipeline
		bf := briefFacts[f.ID]
		p.tasks[i].historical = bf.Historical()
		var mode assistantwire.CompletionMode
		if bf.HasEntry() || bf.Known() {
			f.WorkModeNow, mode = bf.WorkMode(), bf.CompletionMode()
		}
		work := row.classifyTask(bf.HasCriteria() || len(reposByTodo[row.ID]) > 0)
		p.tasks[i].listed = assistantwire.ListedTaskRow(row.hasChildren, work, checklist, row.IsConcern(), isAskTodo(row.ID), assistantwire.OwnerRowsEnabled(ctx))
		p.tasks[i].own = row.IsConcern() || isAskTodo(row.ID)
		f.RequiresDeployment = taskapp.EffectiveDeliveryGate(cfg.Delivery.Gate(), mode) == deliveryGateLive
	}
	manager, lang := s.taskManagerID(), string(i18n.From(ctx).Or(s.lang(ctx)))
	visitTask := func(i int, view assistantwire.TodoSummary, wait *assistantwire.TodoWait, _ string, blocker assistantwire.TodoBlockerID) {
		task := taskview.SummaryAt(manager, &facts[i], view, wait, blocker != "", now)
		task.DoneReason = list[i].DoneReason
		if row := &list[i]; row.Supervision != nil && !assistantwire.TaskListFilterClosed.Matches(task.Phase) {
			scope := row.Supervision.DoneWhen
			if row.Brief != nil && row.Brief.Criteria != nil {
				scope = row.Brief.Criteria
			}
			progress := records.StoryProgress(row.Supervision.Criteria, scope, row.ReopenedAt)
			task.StoryProgress, row.StoryProgress = progress, progress
		}
		task.RolePipeline = rolepipeline.ReconciledSummaryIn(p.tasks[i].summary.RolePipeline, view, wait, lang)
		taskview.ApplyPipelineAttention(&task, task.RolePipeline)
		task.Wait = taskview.NameBlockedBy(task.Wait, list[i].ActiveBlockers, nil)
		p.tasks[i].summary, p.tasks[i].view, p.tasks[i].wait, p.tasks[i].nextChangeAt = task, view, wait, projection.NextChangeBoundary(view.NextChangeAt, &facts[i], now)
	}
	projection.VisitReadRows(facts, now, legacy, func(i int, view assistantwire.TodoSummary, wait *assistantwire.TodoWait, section string, blocker assistantwire.TodoBlockerID) {
		list[i].RolePipeline = rolepipeline.ReconciledSummaryIn(list[i].RolePipeline, view, wait, lang)
		p.views[i], p.waits[i], p.sections[i] = view, wait, section
		if inputs != nil {
			inputs.Deadline(view.NextChangeAt)
			inputs.Deadline(projection.NextReadBoundary(&facts[i], now))
		}
		p.primaryWaits[i] = boardview.PrimaryWait(wait, blocker, reposByTodo[list[i].ID])
	}, visitTask)
	if legacy {
		for i := range p.views {
			if p.views[i].Phase == assistantwire.TodoPhaseDone {
				list[i].ActiveBlockers, list[i].Prerequisites = nil, nil
			}
		}
		populateTodoChildSummaries(list, p.views)
	}
	return p
}

func todoQueuedPlanIDs(list []listedTodo) []string {
	return projection.MapIDs(list, func(row listedTodo) string { return row.ID })
}

// projectionQueuedTask shares display-only queued-plan reads within one round; dispatch and CAS keep fresh reads.
func (s *Service) projectionQueuedTask(ctx context.Context, todo Todo, bounded bool, ids []string, queueKey string) (*PlanTask, error) {
	if bounded {
		_, batch := s.store().(interface {
			TaskPlansQueuedForTodos(context.Context, []string) ([]db.TaskPlanRow, error)
		})
		if todo.PlanID != "" || !batch {
			task, err := roundread.Do(ctx, "todo-plan:"+todo.ID, func() (PlanTask, error) {
				return s.readinessPlan(ctx, todo)
			})
			return &task, err
		}
	}
	if queueKey == "" {
		queueKey = queuedplans.ReadKey(bounded, ids)
	}
	tasks, err := roundread.Do(ctx, queueKey, func() (map[string]*PlanTask, error) {
		if bounded {
			return s.queuedTodoTasksForIDs(ctx, ids)
		}
		return s.queuedTodoTasks(ctx)
	})
	return tasks[todo.ID], err
}

func (s *Service) populateTodoStartWaits(ctx context.Context, rows []listedTodo, states map[string]assistantwire.TodoDisplayState, now time.Time, bounded bool, queueIDs []string) error {
	queueKey := queuedplans.ReadKey(bounded, queueIDs)
	for i := range rows {
		row := &rows[i]
		state := states[row.ID].ExecutionState
		if !todoWaitsForStart(row.Todo, now) || state != "" && state != "queued" && state != "idle" {
			continue
		}
		task, err := s.projectionQueuedTask(ctx, row.Todo, bounded, queueIDs, queueKey)
		if err != nil {
			rejectTodoListCache(ctx)
			return fmt.Errorf("read start wait for todo %s: %w", row.ID, err)
		}
		if task == nil || task.Queue == nil || task.Queue.Claimed || !todoWaitsForStart(row.Todo, task.Queue.QueuedAt) {
			continue
		}
		row.StartWaiting = task.reconnectQueued()
		row.startWait = &assistantwire.TodoWait{Kind: assistantwire.TodoWaitKindExternalEvent,
			Reason: task.Queue.Reason, Since: task.Queue.QueuedAt}
	}
	return nil
}

func (s *Service) readTodoDisplays(ctx context.Context, list []listedTodo, now time.Time) (map[string]assistantwire.TodoDisplayState, error) {
	st, ok := s.store().(records.TodoStateReader)
	if !ok || len(list) == 0 {
		return nil, nil
	}
	inputs, _ := todolist.InputsFromContext(ctx)
	cutoff := now.Add(-records.ResidentAge)
	return statestore.ListDisplays(len(list), now, func(i int) (string, *db.TodoTerminalHeader, bool) {
		row := &list[i]
		return row.ID, row.Terminal, row.Historical != nil && row.ClosedForGood() && row.DoneAt.Before(cutoff)
	}, func(ids []string) (map[string]db.TodoStateRow, error) {
		return records.States(ctx, &s.todos.mu, &s.todos.history, st, ids)
	}, func(row db.TodoStateRow) {
		if inputs != nil && row.Legacy.SomedayUntil != nil {
			inputs.Deadline(*row.Legacy.SomedayUntil)
		}
	})
}

// populateTodoActiveBlockers reads the persisted blocker edges of the projected rows.
func (s *Service) populateTodoActiveBlockers(ctx context.Context, list []listedTodo) {
	s.populateTodoReadiness(ctx, list, nil, false, todoQueuedPlanIDs(list))
}

func (s *Service) populateTodoReadiness(ctx context.Context, list []listedTodo, states map[string]assistantwire.TodoDisplayState, bounded bool, queueIDs []string) map[wireids.TodoID]projection.BlockerTodo {
	if st := s.todoBlockerDB(); st != nil {
		ids := make([]string, 0, len(list))
		targets := make(map[wireids.TodoID]projection.BlockerTodo)
		for i := range list {
			row := &list[i]
			row.ActiveBlockers, row.readinessWaits, row.Prerequisites = []assistantwire.TodoActiveBlocker{}, nil, nil
			row.planningAfter, row.blockerReadFailed = row.After, false
			if row.DoneAt != nil && row.StartError == "" {
				continue
			}
			ids = append(ids, row.ID)
			if id := parkedBlockerTodoID(row.Todo); id != "" {
				targets[id] = projection.BlockerTodo{}
			}
			if id := projection.WaitTodoTarget(states[row.ID]); id != "" {
				targets[id] = projection.BlockerTodo{}
			}
		}
		if len(ids) == 0 {
			return targets
		}
		edges, err := st.ListTodoReadinessBlockers(ctx, ids)
		if err != nil {
			rejectTodoListCache(ctx)
			s.logf("todo projection: read prerequisites: %v", err)
			wait := s.checkingTodoPrerequisites(ctx)
			for i := range list {
				row := &list[i]
				if row.DoneAt == nil || row.StartError != "" {
					row.blockerReadFailed = true
					row.readinessWaits = []assistantwire.TodoWait{wait}
				}
			}
			s.resolveBlockerTodos(ctx, targets)
			return targets
		}
		active, after := taskapp.IndexPrerequisites(edges)
		for _, blockers := range active {
			for _, edge := range blockers {
				if id := taskview.BlockerTodoID(edge.Kind, edge.TargetRef); id != "" {
					targets[id] = projection.BlockerTodo{}
				}
			}
		}
		edgeStates, edgeRefs, cancelled := taskview.CollectTodoDoneEdgeStates(len(edges), func(i int) (string, string, string, string) {
			return edges[i].TodoID, edges[i].Kind, edges[i].TargetRef, edges[i].State
		})
		prereqIDs, missing := taskview.CollectRowPrerequisiteIDs(len(list), func(i int) (string, bool, []string, []string) {
			return list[i].ID, list[i].DoneAt == nil || list[i].StartError != "", list[i].Todo.After, list[i].PrerequisiteBlockers
		}, edgeRefs, cancelled, targets)
		for id := range missing {
			targets[id] = projection.BlockerTodo{}
		}
		s.resolveBlockerTodos(ctx, targets)
		for i := range list {
			row := &list[i]
			if row.DoneAt == nil || row.StartError != "" {
				row.planningAfter = after[row.ID]
				applyTodoReadiness(row, todoReadiness{active: active[row.ID]}, targets, true)
				if len(prereqIDs) > i {
					row.Prerequisites = s.projectTodoPrerequisites(ctx, row.Todo, prereqIDs[i], targets, edgeStates[row.ID], row.PrerequisiteBlockers, nil, "")
				}
			}
		}
		return targets
	}
	type planRead struct {
		plan *TaskPlan
		err  error
	}
	type candidateRead struct {
		index     int
		task      *PlanTask
		planID    string
		needsPlan bool
		readiness todoReadiness
		err       error
	}
	cachedPlans := make(map[string]planRead)
	for i := range list {
		if list[i].cachedPlanKnown {
			cachedPlans[list[i].PlanID] = planRead{plan: list[i].cachedPlan}
		}
	}
	var candidates []candidateRead
	queueKey := queuedplans.ReadKey(bounded, queueIDs)
	for i := range list {
		row := &list[i]
		row.ActiveBlockers, row.readinessWaits, row.Prerequisites = nil, nil, nil
		row.planningAfter, row.blockerReadFailed = row.After, false
		if row.DoneAt != nil && row.StartError == "" {
			continue
		}
		candidate := candidateRead{index: i}
		if !todobook.TodoHasActiveAgent(row.Todo) {
			task, err := s.projectionQueuedTask(ctx, row.Todo, bounded, queueIDs, queueKey)
			candidate.err = err
			if task != nil {
				candidate.task = task
			} else if bounded {
				candidate.task = &PlanTask{}
			}
			if candidate.task == nil && candidate.err == nil && row.PlanID != "" {
				candidate.needsPlan, candidate.planID = true, row.PlanID
			}
		}
		candidates = append(candidates, candidate)
	}
	if len(candidates) == 0 {
		s.populateFallbackTodoPrerequisites(ctx, list, nil)
		return nil
	}
	knownPlans := make(map[string]bool, len(cachedPlans))
	for id := range cachedPlans {
		knownPlans[id] = true
	}
	var missingPlanIDs []string
	for _, candidate := range candidates {
		if candidate.needsPlan && !knownPlans[candidate.planID] {
			knownPlans[candidate.planID] = true
			missingPlanIDs = append(missingPlanIDs, candidate.planID)
		}
	}
	batchPlans, planErr := s.planReads().byID(ctx, missingPlanIDs)
	if planErr != nil {
		for i := range candidates {
			if candidates[i].needsPlan {
				candidates[i].err = errors.Join(candidates[i].err, planErr)
			}
		}
	} else {
		for id, plan := range batchPlans {
			cachedPlans[id] = planRead{plan: plan}
		}
	}
	for i := range candidates {
		candidate := &candidates[i]
		if !candidate.needsPlan || candidate.err != nil {
			continue
		}
		r := cachedPlans[candidate.planID]
		switch {
		case r.err != nil && !errors.Is(r.err, errPlanNotFound):
			candidate.err = r.err
		case r.plan != nil && r.plan.State == planStarted:
			row := &list[candidate.index]
			for index := range r.plan.Tasks {
				task := &r.plan.Tasks[index]
				if task.TodoID == row.ID {
					candidate.task = task
					break
				}
			}
		}
	}
	targets := make(map[wireids.TodoID]projection.BlockerTodo)
	for i := range candidates {
		candidate := &candidates[i]
		row := &list[candidate.index]
		if candidate.err == nil {
			var task PlanTask
			if candidate.task != nil {
				task = *candidate.task
			}
			candidate.readiness, candidate.err = s.evaluateTodoAfter(ctx, row.Todo, task)
		}
		if id := parkedBlockerTodoID(row.Todo); id != "" {
			targets[id] = projection.BlockerTodo{}
		}
		for _, id := range candidate.readiness.after {
			targets[wireids.TodoID(id)] = projection.BlockerTodo{}
		}
	}
	s.resolveBlockerTodos(ctx, targets)

	for _, candidate := range candidates {
		row := &list[candidate.index]
		if candidate.err != nil {
			rejectTodoListCache(ctx)
			row.blockerReadFailed = true
			row.readinessWaits = []assistantwire.TodoWait{s.checkingTodoPrerequisites(ctx)}
			continue
		}
		applyTodoReadiness(row, candidate.readiness, targets, false)
	}
	s.populateFallbackTodoPrerequisites(ctx, list, targets)
	return targets
}

func (s *Service) checkingTodoPrerequisites(ctx context.Context) assistantwire.TodoWait {
	return assistantwire.TodoWait{
		Kind: assistantwire.TodoWaitKindExternalEvent, WaitingOn: i18n.T(s.lang(ctx), "assistant-tasks.checking_prerequisites"),
	}
}

func applyTodoReadiness(row *listedTodo, readiness todoReadiness, targets map[wireids.TodoID]projection.BlockerTodo, replaceAfter bool) {
	active, waits, after := taskview.ProjectReadiness(len(readiness.active), func(i int) (string, string, string, string, int) {
		b := readiness.active[i]
		return b.ID, b.Kind, b.TargetRef, b.State, b.Attempts
	}, readiness.after, targets, true, replaceAfter, nil)
	if replaceAfter {
		row.After = after
	}
	row.ActiveBlockers = append(row.ActiveBlockers, active...)
	row.readinessWaits = append(row.readinessWaits, waits...)
}

func (s *Service) populateFallbackTodoPrerequisites(ctx context.Context, list []listedTodo, resolved map[wireids.TodoID]projection.BlockerTodo) {
	prereqIDs, missing := taskview.CollectRowPrerequisiteIDs(len(list), func(i int) (string, bool, []string, []string) {
		return list[i].ID, list[i].DoneAt == nil || list[i].StartError != "", list[i].Todo.After, list[i].PrerequisiteBlockers
	}, nil, nil, resolved)
	if len(prereqIDs) == 0 {
		return
	}
	s.resolveBlockerTodos(ctx, missing)
	targets := taskview.MergeBlockerTargets(resolved, missing)
	for i := range list {
		if len(prereqIDs[i]) > 0 {
			list[i].Prerequisites = s.projectTodoPrerequisites(ctx, list[i].Todo, prereqIDs[i], targets, nil, list[i].PrerequisiteBlockers, nil, "")
		}
	}
}

func (s *Service) projectTodoPrerequisites(ctx context.Context, todo Todo, ids []wireids.TodoID, targets map[wireids.TodoID]projection.BlockerTodo, edgeStates map[wireids.TodoID]string, blockedIDs []string, siblingTitles map[wireids.TodoID]string, requestGate string) []assistantwire.PlanTaskPrerequisite {
	if len(ids) == 0 {
		return nil
	}
	gateParent := requestGate
	if gateParent == "" && todo.PartOf != "" && s.hasRequestGate(todo.PartOf) {
		gateParent = todo.PartOf
	}
	_, extension := ctx.Value(extensionReaderKey{}).(extensionGrant)
	return taskview.ResolvePrerequisites(ids, targets, edgeStates, blockedIDs, siblingTitles, extension, func(id wireids.TodoID) (bool, bool) {
		if gateParent != "" {
			dep, ok := s.todoNow(id.String())
			return true, ok && s.requestPrerequisiteAccepted(ctx, dep, gateParent)
		}
		if todo.RequireAcceptedAfter {
			dep, ok := s.todoNow(id.String())
			return true, ok && todoPrerequisiteAccepted(dep)
		}
		return false, false
	})
}

func (s *Service) populatePlanPrerequisites(ctx context.Context, cp *TaskPlan, copied *bool) {
	if cp == nil || len(cp.Tasks) == 0 {
		return
	}
	tasks := make([]todobook.PrerequisiteTask, len(cp.Tasks))
	for i := range cp.Tasks {
		task := &cp.Tasks[i]
		tasks[i] = todobook.NewPrerequisiteTask(task.TodoID, task.ReuseTodo, task.Title, task.ReservedTodoID).WithAfter(task.After)
		if q := task.Queue; q != nil && (q.Key == blockerWaitQueueKey || q.Key == requestGateKey) {
			tasks[i] = tasks[i].WithQueue(q.Blockers, q.Key == requestGateKey)
		}
	}
	todosByIndex, idsByTask, todoIDs, targets, siblings := s.todos.planPrerequisites(tasks)
	if len(targets) == 0 {
		return
	}
	var edgeStates map[string]map[wireids.TodoID]string
	var edgeRefs map[string][]string
	var cancelled map[string]map[wireids.TodoID]bool
	if st := s.todoBlockerDB(); st != nil && len(todoIDs) > 0 {
		edges, err := st.ListTodoReadinessBlockers(ctx, todoIDs)
		if err != nil {
			rejectTodoListCache(ctx)
			s.logf("todo projection: read plan prerequisites: %v", err)
			return
		}
		edgeStates, edgeRefs, cancelled = taskview.CollectTodoDoneEdgeStates(len(edges), func(i int) (string, string, string, string) {
			return edges[i].TodoID, edges[i].Kind, edges[i].TargetRef, edges[i].State
		})
		taskview.AddEdgeRefTargets(targets, edgeRefs)
	}
	s.resolveBlockerTodos(ctx, targets)
	for i, ids := range idsByTask {
		if len(ids) == 0 {
			continue
		}
		ids = taskview.ReconcilePlanTaskPrerequisiteIDs(cp.Tasks[i].TodoID, ids, edgeRefs[cp.Tasks[i].TodoID], cancelled[cp.Tasks[i].TodoID])
		if prereqs := s.projectTodoPrerequisites(ctx, todosByIndex[i], ids, targets, edgeStates[cp.Tasks[i].TodoID], nil, siblings, cp.Tasks[i].RequestGate); len(prereqs) > 0 {
			if !*copied {
				cp.Tasks, *copied = slices.Clone(cp.Tasks), true
			}
			cp.Tasks[i].Prerequisites = prereqs
		}
	}
}

func (b *todoBook) planPrerequisites(tasks []todobook.PrerequisiteTask) (todos []Todo, idsByTask [][]wireids.TodoID, todoIDs []string, targets map[wireids.TodoID]projection.BlockerTodo, siblings map[wireids.TodoID]string) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.PlanPrerequisites(b.todos, tasks)
}

func (b *todoBook) resolveBlockerTargets(targets map[wireids.TodoID]projection.BlockerTodo, fallback string) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	todobook.ResolveBlockerTargets(b.todos, targets, fallback)
}

func parkedBlockerTodoID(t Todo) wireids.TodoID {
	if sv := t.Supervision; sv != nil && sv.State == todobook.ReviewParked && sv.Parked != nil && sv.Parked.Handoff == nil && sv.Parked.Evidence != nil {
		return taskview.BlockerTodoID("", sv.Parked.Evidence.Target)
	}
	return ""
}

// Resolve the labels once per read, including targets outside the current page or view recheck.
// resolveBlockerTodos fills in targets' titles and statuses, and returns targets.
func (s *Service) resolveBlockerTodos(ctx context.Context, targets map[wireids.TodoID]projection.BlockerTodo) map[wireids.TodoID]projection.BlockerTodo {
	if len(targets) == 0 {
		return targets
	}
	fallback := i18n.T(s.lang(ctx), "assistant-tasks.linked_task")
	s.todos.resolveBlockerTargets(targets, fallback)
	if _, extension := ctx.Value(extensionReaderKey{}).(extensionGrant); extension {
		taskview.RedactBlockerTargets(targets, fallback, func(ids []string) map[string]bool {
			verdicts := s.todoVerdicts(ctx, ids, nil, nil)
			shown := make(map[string]bool, len(verdicts))
			for id, verdict := range verdicts {
				shown[id] = verdict == todoShown
			}
			return shown
		})
	}
	return targets
}

// populateTodoRepoGates attaches the delivery gate from the same bindings used by the task list.
func populateTodoRepoGates(list []listedTodo, reposByTodo map[string][]repository.TaskRepository) {
	for i := range list {
		if bound := reposByTodo[list[i].ID]; len(bound) > 0 {
			list[i].RepoGate = projectRepoGate(list[i].Todo, bound)
		}
	}
}

func buildRepoGateInputs(t Todo, bound []repository.TaskRepository) []repoGateRepo {
	// Closeout settles the live gate. Cached PR observations remain available as history.
	if t.DoneAt != nil {
		return nil
	}
	return linkedRepoGateInputs(bound, repoGatePRObservations(t))
}

func repoGatePRObservations(t Todo) map[string]stages.TodoPRStatus {
	prByURL := make(map[string]stages.TodoPRStatus, len(t.OtherPRs)+1)
	for _, pr := range t.OtherPRs {
		if key := normalizeRepoGateURL(pr.URL); key != "" {
			prByURL[key] = pr
		}
	}
	if t.PRStatus != nil {
		if key := normalizeRepoGateURL(t.PRStatus.URL); key != "" {
			prByURL[key] = *t.PRStatus
		}
	} else if key := normalizeRepoGateURL(t.PRURL); key != "" {
		if _, exists := prByURL[key]; !exists {
			prByURL[key] = stages.TodoPRStatus{URL: strings.TrimSpace(t.PRURL), State: "open"}
		}
	}
	return prByURL
}

// linkedRepoGateInputs takes membership from repository links and status from matching observations.
func linkedRepoGateInputs(bound []repository.TaskRepository, prByURL map[string]stages.TodoPRStatus) []repoGateRepo {
	out := make([]repoGateRepo, 0, len(bound))
	for _, repo := range bound {
		repoKey := cmp.Or(strings.TrimSpace(repo.SourceSnapshot.Identity.CanonicalURL), strings.TrimSpace(repo.RepoID))
		repoLabel := cmp.Or(strings.TrimSpace(repo.SourceSnapshot.Identity.Path), strings.TrimSpace(repo.DirectoryAlias), repoKey)
		isTarget := len(repo.Links) == 0
		for _, l := range repo.Links {
			if role := strings.TrimSpace(l.Role); role == "" || role == repository.LinkRoleDelivery {
				isTarget = true
				break
			}
		}
		var prs []repoGatePR
		if isTarget {
			seenPRs := map[string]bool{}
			for _, l := range repo.Links {
				if strings.TrimSpace(l.Role) == repository.LinkRoleReference || l.Kind != "pull_request" {
					continue
				}
				key := normalizeRepoGateURL(l.CanonicalURL)
				if key == "" || seenPRs[key] {
					continue
				}
				seenPRs[key] = true
				if obs, ok := prByURL[key]; ok {
					prs = append(prs, toRepoGatePR(l.CanonicalURL, obs))
				} else {
					prs = append(prs, repoGatePR{URL: l.CanonicalURL, State: "open"})
				}
			}
		}
		out = append(out, repoGateRepo{RepoKey: repoKey, RepoLabel: repoLabel, IsTarget: isTarget, PRs: prs})
	}
	return out
}

func toRepoGatePR(fallbackURL string, obs stages.TodoPRStatus) repoGatePR {
	return repoGatePR{URL: cmp.Or(strings.TrimSpace(obs.URL), strings.TrimSpace(fallbackURL)), State: obs.State, Draft: obs.Draft, Review: obs.Review, Checks: obs.Checks, Conflicts: obs.Conflicts}
}

func normalizeRepoGateURL(raw string) string {
	return projection.NormalizeRepoGateURL(raw)
}

func applyTodoProjectionSettings(f *projection.Facts, cfg Settings) {
	f.ApplySLA(prioritizeOwnerRequestsOf(cfg), cfg.todosV2PendingReviewSLAHours(), cfg.todosV2CanWaitSLAHours())
}

// hasParkInteractionLink says whether this park's projection must retain its workers' pending cards, even after release.
func hasParkInteractionLink(v *Supervision) bool {
	return v != nil && v.State == todobook.ReviewParked && v.Parked != nil && v.Parked.Evidence != nil && v.Parked.Evidence.Kind == todobook.ParkExternalEvent && v.Parked.Evidence.InteractionID != ""
}

// todoFactsOf are the rows of list as the projection reads them, with their active runs' sessions and those runs'
// pending cards (todoRunCards), which say what a run that asks is asking.
func (s *Service) todoFactsOf(ctx context.Context, list []listedTodo, loc *time.Location, now time.Time, superseded ...map[string][2]string) ([]projection.Facts, error) {
	runs := s.todoRunsForRows(ctx, list)
	if err := ctx.Err(); err != nil {
		rejectTodoListCache(ctx)
		return nil, err
	}
	facts := s.todoFactsWithRuns(ctx, list, loc, runs)
	var sup map[string][2]string
	if len(superseded) > 0 {
		sup = superseded[0]
	}
	if err := s.projectRolePipelines(ctx, list, facts, runs, sup, now); err != nil {
		rejectTodoListCache(ctx)
		return nil, err
	}
	return facts, nil
}

func (s *Service) todoRunsForRows(ctx context.Context, list []listedTodo) todoRunInputs {
	if ctx.Value(workspaceHistoryKey{}) == true {
		return todoRunInputs{}
	}
	want := map[string]map[string]bool{}
	for i := range list {
		t := &list[i]
		linked := hasParkInteractionLink(t.Supervision)
		if t.DoneAt != nil && t.StartError == "" {
			continue
		}
		for _, a := range t.Agents {
			if a.ReleasedAt != nil && !linked || a.DismissedAt != nil {
				continue
			}
			if want[a.MachineID] == nil {
				want[a.MachineID] = map[string]bool{}
			}
			want[a.MachineID][a.SessionID] = true
		}
	}
	runs := s.readTodoRunInputs(ctx, want)
	if len(want) != 0 {
		todolist.ObserveRunInputs(ctx, runs.sessions, runs.failed, runs.cards, func(ctx context.Context) todoRunInputs { return s.readTodoRunInputs(ctx, want) }, func(r todoRunInputs) (map[[2]string]proto.Session, map[string]bool, map[[2]string][]proto.Interaction) {
			return r.sessions, r.failed, r.cards
		})
	}
	return runs
}

func (s *Service) todoFactsWithRuns(ctx context.Context, list []listedTodo, loc *time.Location, runs todoRunInputs) []projection.Facts {
	facts := make([]projection.Facts, len(list))
	guardCtx, received := s.closeGuardInputs(ctx, list)
	inFlight := todolist.ObserveInFlight(ctx, list, func(r listedTodo) (string, bool) { return r.ID, r.DoneAt == nil && !r.Cancelled() }, s.taskStartInFlight)
	dismissed := todolist.LookupDismissedAgents(list, func(r listedTodo) string { return r.ID }, func(r listedTodo) bool { return r.HasDismissedAgents }, func(r listedTodo) bool { return r.DoneAt == nil && len(r.Agents) == 0 }, func(id string) bool {
		t, ok := s.todos.resident(id)
		return ok && slices.ContainsFunc(t.Agents, func(a TodoAgent) bool { return a.DismissedAt != nil })
	})
	for i := range list {
		t := &list[i]
		linked := hasParkInteractionLink(t.Supervision)
		t.Agents = s.taskRunLinks(ctx, t.Agents)
		facts[i] = projectionFacts(*t, runs.sessions, loc)
		facts[i].StartInFlight, facts[i].HasDismissedAgents = inFlight[t.ID], dismissed[i]
		s.markCloseBlockers(guardCtx, &facts[i], t.Todo, received)
		if t.DoneAt != nil && t.StartError == "" {
			continue
		}
		for _, a := range t.Agents {
			if a.ReleasedAt != nil && !linked || a.DismissedAt != nil {
				continue
			}
			// A computer that did not answer lists nothing: its runs read as offline, and the to-do gets no Inactive
			// mark.
			facts[i].Unreached = facts[i].Unreached || runs.failed[a.MachineID]
			facts[i].Interactions = append(facts[i].Interactions, runs.cards[[2]string{a.MachineID, a.SessionID}]...)
		}
		if linked {
			e := t.Supervision.Parked.Evidence
			if e.NextActor == "owner" && !slices.ContainsFunc(facts[i].Interactions, func(ix proto.Interaction) bool { return ix.ID == e.InteractionID }) {
				if ix, ok := s.pendingIx(e.InteractionID); ok && !ix.Delegating && !s.directoryHiddenSession(ix.MachineID, ix.SessionID) {
					ix.Private = ix.Private || identity.InSpace(ix.Cwd)
					facts[i].Interactions = append(facts[i].Interactions, ix)
				}
			}
		}
	}
	return facts
}

type todoRunInputs struct {
	sessions map[[2]string]proto.Session
	failed   map[string]bool
	cards    map[[2]string][]proto.Interaction
}

func (s *Service) readTodoRunInputs(ctx context.Context, want map[string]map[string]bool) todoRunInputs {
	inputs := todoRunInputs{sessions: map[[2]string]proto.Session{}, failed: map[string]bool{}}
	var remote map[string][]proto.Session
	if !s.fleetOn() {
		remote = s.todoListResponses.sessions.Lists(ctx, want, s.sessionsMuted)
	}
	for machine, ids := range want {
		if ctx.Err() != nil {
			rejectTodoListCache(ctx)
			return todoRunInputs{}
		}
		list, ok := remote[machine]
		if remote == nil {
			var err error
			list, err = s.todoRunSessions(ctx, machine, ids)
			ok = err == nil
		} else if ok {
			list = s.deletionRows(ctx, machine, list, false)
		}
		if !ok {
			rejectTodoListCache(ctx)
			inputs.failed[machine] = true
			continue
		}
		for _, session := range list {
			session.MachineID = machine
			inputs.sessions[[2]string{machine, session.SessionID}] = session
		}
	}
	inputs.cards = s.todoRunCards(want)
	if ctx.Err() != nil {
		rejectTodoListCache(ctx)
		return todoRunInputs{}
	}
	return inputs
}

// todoRunCards are the pending cards of the sessions in want (by computer, the session ids), by computer and
// session, oldest first. A card of a space's conversation is marked Private on this copy, as the hub's push treats it
// (hub/push_payload.go askQuestion), so the view lets neither be answered from a row or a lock screen.
func (s *Service) todoRunCards(want map[string]map[string]bool) map[[2]string][]proto.Interaction {
	if len(want) == 0 {
		return nil
	}
	cards := s.pendingOf(want)
	for _, l := range cards {
		for i := range l {
			l[i].Private = l[i].Private || identity.InSpace(l[i].Cwd)
			l[i] = s.outgoing(l[i])
		}
		slices.SortFunc(l, func(a, b proto.Interaction) int {
			if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
				return c
			}
			return cmp.Compare(a.ID, b.ID)
		})
	}
	return cards
}

func (s *Service) taskVisibility() fleetinventory.TaskVisibility {
	return fleetinventory.NewTaskVisibility(s.agentDirs, &s.agentArchives.snapshot, s.archivedRow)
}

func (s *Service) taskRunLinks(ctx context.Context, links []TodoAgent) []TodoAgent {
	return fleetinventory.VisibleTitles(ctx, s.taskVisibility(), links, func(a *TodoAgent) (string, string, *string) {
		return a.MachineID, a.SessionID, &a.Title
	})
}

// todoRunSessions reads only the requested runs, including archive-only ones.
func (s *Service) todoRunSessions(ctx context.Context, machine string, want map[string]bool) ([]proto.Session, error) {
	if err := ctx.Err(); err != nil {
		rejectTodoListCache(ctx)
		return nil, err
	}
	if !s.fleetOn() || machine == DeviceAll {
		list, err := s.sessions(ctx, machine)
		return s.taskVisibility().Select(machine, want, list, err)
	}
	m, ok := s.fleetMachineByID(machine, false)
	if !ok {
		return nil, ErrNoDevice
	}
	mark := s.archiveMark()
	rows, _ := s.nodeSessionsWhere(m.ID, func(c *proto.Session) bool { return want[c.SessionID] })
	list, err := s.archivedListed(ctx, m.ID, s.decorateInventory(m.ID, rows, false), mark)
	list, err = s.taskVisibility().Complete(ctx, m.ID, want, list, err, s.logf)
	if err != nil {
		return nil, err
	}
	return s.deletionRows(ctx, machine, list, false), nil
}

// byID is the view of each to-do, by id.
func (p todoProjection) byID() map[string]assistantwire.TodoSummary {
	out := make(map[string]assistantwire.TodoSummary, len(p.views))
	for i, f := range p.facts {
		out[f.ID] = p.views[i]
	}
	return out
}

// counts are the list's numbers.
func (p todoProjection) counts() assistantwire.TodoCounts { return projection.Counts(p.facts, p.views) }

// sharedBlockers are prerequisites or external blockers shared by open to-dos.
func (p todoProjection) sharedBlockers() []assistantwire.TodoSharedBlocker {
	return projection.SharedBlockers(p.facts, p.views)
}

// todoPlaces are the list's places, each project's titled by the knowledge base (todoProjectTitles).
func (s *Service) todoPlaces(ctx context.Context, p todoProjection) assistantwire.TodoPlaces {
	return projection.Places(p.facts, p.views, s.todoProjectTitles(ctx, p.facts))
}

// todoProjectTitles are the titles of the live projects the to-dos are in, by slug, as ownProject finds them; a
// project it does not find, or a knowledge base that cannot be read, leaves the place titled by its slug.
func (s *Service) todoProjectTitles(ctx context.Context, facts []projection.Facts) map[string]string {
	projects := projection.ProjectSlugs(facts)
	titles := s.todoProjectTitleMap(ctx, projects)
	if len(projects) != 0 {
		observeTodoListInput(ctx, titles, func(ctx context.Context) map[string]string { return s.todoProjectTitleMap(ctx, projects) })
	}
	return titles
}

func (s *Service) todoProjectTitleMap(ctx context.Context, projects map[string]bool) map[string]string {
	if len(projects) == 0 {
		return nil
	}
	e, err := s.knowledge.Get(ctx)
	if err != nil {
		return nil
	}
	out := map[string]string{}
	lookup := e.ProjectLookup()
	for project := range projects {
		if p := lookup.Find(project); p != nil && p.Live() && p.Status != "ignored" && p.Name != "" {
			out[project] = p.Name
		}
	}
	return out
}

// projectionFacts is listed row t as the projection reads it: the fields a decoder of the row's JSON would fill (the
// test TestProjectionFactsMatchTheList holds the two together), the sessions of its active runs, and the owner's zone.
func projectionFacts(t listedTodo, sessions map[[2]string]proto.Session, loc *time.Location) projection.Facts {
	linked := hasParkInteractionLink(t.Supervision)
	f := projection.Facts{ID: t.ID, Title: t.Title, DoneAt: t.DoneAt, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
		Origin: t.Origin, DirectionID: t.DirectionID, EffectiveDirectionID: t.EffectiveDirectionID, EffectiveDirectionName: t.EffectiveDirectionName, PlanID: t.PlanID, StartError: t.StartError, DoneBy: t.DoneBy, ReopenedAt: t.ReopenedAt,
		CancelledAt: t.CancelledAt, CancelledReason: t.CancelledReason, DirectCancel: t.DirectCancel, HasDismissedAgents: t.HasDismissedAgents, Quiet: t.Quiet, PRURL: t.PRURL, WaitingKind: t.WaitingKind,
		Phase: t.Phase, WaitState: t.WaitState, RuntimeAt: t.RuntimeAt, ObservedDeploymentWait: t.ObservedDeploymentWait(),
		DueAt: t.DueAt, DueDate: t.DueDate, Priority: t.Priority, OwnerRequested: t.OwnerRequested, OwnerPriorityOverride: t.OwnerPriorityOverride, Project: t.Project, Kind: t.Kind, SeenAt: t.SeenAt,
		PartOf: t.PartOf, After: slices.Clone(t.After), InboxItem: t.InboxItem, SplitFrom: t.SplitFrom, MergedInto: t.MergedInto, ExternalRun: cloneExternalRun(t.ExternalRun), StateRevision: t.StateRevision, Loc: loc, WaitingOn: t.WaitingOn, LifecycleState: t.LifecycleState, Freshness: t.Freshness, ExpiresAt: t.ExpiresAt, AskTodo: isAskTodo(t.ID)}
	f.RepoGate = repoGateProjection(t.RepoGate)
	if o := t.Orphaned; o != nil {
		f.OrphanReason, f.OrphanSince = o.Reason(), o.Since()
	}
	if t.StartWaiting {
		f.StartWait = t.startWait
	} else if t.startWait != nil {
		f.StartQueuedAt = t.startWait.Since
	}
	f.ActiveBlockers = t.ActiveBlockers
	f.BlockerWaits = t.readinessWaits
	f.BlockerReadFailed = t.blockerReadFailed
	if f.BlockerWaits == nil {
		for _, b := range t.ActiveBlockers {
			f.BlockerWaits = append(f.BlockerWaits, projection.BlockerWait(b))
		}
	}
	f.RestoredAt, f.SomedayUntil = t.RestoredAt, t.SomedayUntil // the owner's marks on the hub (todo_marks.go)
	f.Agents = projectionAgents(t.Agents)
	f.WithSessions(linked, func(m, id string) (proto.Session, bool) { c, ok := sessions[[2]string{m, id}]; return c, ok })
	if v := t.Supervision; v != nil {
		f.Supervision = &projection.Supervision{State: v.State, Supervisor: v.Supervisor, PendingSince: v.PendingSince,
			FollowedUpAt: v.FollowedUpAt, UpdatedAt: v.UpdatedAt}
		if p := v.Parked; p != nil {
			parked := &projection.Parked{WatchStopped: p.WatchStopped, Reason: p.Reason, Until: p.Until, WaitingOn: p.WaitingOn}
			if receipt := v.Parking(); receipt != nil && receipt.Handoff == nil && !receipt.DueAt.IsZero() && receipt.DueResends >= maxParkedDueResends {
				parked.FollowUpAt = laterTime(receipt.DueAt, receipt.Until).Add(parkedDueResendAfter)
			}

			if p.Evidence != nil {
				ev := &projection.ParkEvidence{Kind: p.Evidence.Kind, Target: p.Evidence.Target, URL: p.Evidence.URL, Wake: p.Evidence.Wake, InteractionID: p.Evidence.InteractionID}
				if watch := p.Evidence.Watch; watch != nil {
					projected := &assistantwire.TodoWaitWatch{Machine: watch.Machine, Command: watch.Command, IntervalS: watch.Interval, TimeoutS: watch.Timeout, Trigger: assistantwire.TodoWaitWatchTrigger(watch.Trigger), ExitCode: watch.ExitCode, Match: watch.Match, Risk: assistantwire.TodoWaitWatchRisk(watch.Risk), MaxWaitS: watch.MaxWaitS, StallAfterS: watch.StallAfterS}
					if o := p.WatchObservation; o != nil {
						parked.WatchObservation = &assistantwire.TodoWaitWatchObservation{CheckedAt: o.CheckedAt.UTC(),
							Failure: o.Failure, Failures: o.Failures, Hit: o.Hit,
							Result: &assistantwire.TodoWaitWatchResult{ExitCode: o.Result.ExitCode,
								OutputHash: o.Result.OutputHash, Summary: o.Result.Summary, Matched: o.Result.Matched}}
					}
					ev.Watch = projected
				}
				if c := p.Evidence.Contact; c != nil {
					ev.Contact = &assistantwire.TodoWaitContact{Channel: c.Channel, URL: c.URL, Sender: c.Sender, SentAt: c.SentAt, Request: c.Request}
				}
				parked.Evidence = ev
			}
			if h := p.Handoff; h != nil {
				parked.Handoff = &assistantwire.TodoHandoffRef{TodoID: wireids.TodoID(h.TodoID), Title: h.Title, Check: h.Check}
			}
			f.Supervision.Parked = parked
		}
		if v.Reviews != nil {
			f.Supervision.Reviews = make([]projection.Review, len(v.Reviews))
		}
		for i, r := range v.Reviews {
			f.Supervision.Reviews[i] = projection.Review{At: r.At, Verdict: r.Verdict, By: r.By, Note: r.Note, Reason: r.Reason,
				Recommend: r.Recommend}
		}
		if v.Progress != nil {
			f.Supervision.Progress = &projection.Progress{Kind: v.Progress.Kind, At: v.Progress.At}
		}
	}
	f.Check = t.Check
	if p := t.PRStatus; p != nil {
		f.PRStatus = &projection.PRStatus{URL: p.URL, Title: p.Title, State: p.State, Draft: p.Draft,
			Review: p.Review, Checks: p.Checks, Conflicts: p.Conflicts, CheckedAt: p.CheckedAt}
	}
	for _, p := range t.OtherPRs {
		f.OtherPRs = append(f.OtherPRs, projection.PRStatus{URL: p.URL, Title: p.Title, State: p.State, Draft: p.Draft,
			Review: p.Review, Checks: p.Checks, Conflicts: p.Conflicts, CheckedAt: p.CheckedAt})
	}
	if d := t.Delivery; d != nil {
		f.Delivery = &projection.Delivery{State: d.State, At: d.At, Owner: d.WaitsForOwner(), Gate: d.Gate}
	}
	if a := t.Ask; a != nil {
		f.Ask = &projection.Ask{SourceCheck: a.SourceCheck, Outcome: a.Outcome, Verdict: a.Verdict, Recommend: a.Recommend, AskedAt: a.AskedAt,
			Risk: a.Risk, Question: a.Question, Link: a.Link, Links: slices.Clone(a.Links), Default: a.Default, ForBriefing: a.ForBriefing, Delivery: a.Delivery, Chosen: a.Chosen}
		if !a.Deadline.IsZero() {
			d := a.Deadline
			f.Ask.Deadline = &d
		}
		for _, o := range a.Options {
			f.Ask.Options = append(f.Ask.Options, assistantwire.OwnerAskOption{Label: o.Label, LeadsTo: o.LeadsTo, ExecutionPermission: o.ExecutionPermission})
		}
	}
	f.DecisionReview = t.DecisionReview
	if later := t.DecisionLater; later != nil {
		f.DecisionLaterUntil = later.LaterUntil
	}
	return f
}
