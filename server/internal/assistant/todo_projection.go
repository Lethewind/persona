package assistant

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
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
	facts        []projection.Facts
	views        []assistantwire.TodoSummary
	waits        []*assistantwire.TodoWait
	sections     []string
	primaryWaits []*assistantwire.TodoPrimaryWait
	tasks        []taskReadProjection
	repos        map[string][]repository.TaskRepository
	err          error
	taskListErr  error // retained for the inbox and view notification readers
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
		return todoProjection{err: err}
	}
	reposByTodo := s.populateTodoRepoGates(ctx, list)
	populateTodoItemTypes(list, reposByTodo)
	queueIDs := todoQueuedPlanIDs(list)
	targets := s.populateTodoReadiness(ctx, list, states, bounded, queueIDs)
	s.populateTodoStartWaits(ctx, list, states, now, bounded, queueIDs)
	facts := s.todoFactsOf(ctx, list, zoneOf(cfg.Timezone))
	p := todoProjection{facts: facts, repos: reposByTodo,
		views: make([]assistantwire.TodoSummary, len(list)), waits: make([]*assistantwire.TodoWait, len(list)),
		sections: make([]string, len(list)), primaryWaits: make([]*assistantwire.TodoPrimaryWait, len(list)),
		tasks: make([]taskReadProjection, len(list))}
	checklist := s.moduleKernel(ctx).Loaded(modapi.PersonalTodosModule) // without a checklist Tasks also lists personal items
	observeTodoListInput(ctx, checklist, func(ctx context.Context) bool { return s.moduleKernel(ctx).Loaded(modapi.PersonalTodosModule) })
	b := &s.tbriefs
	b.mu.Lock()
	for i := range facts {
		f := &facts[i]
		applyTodoProjectionSettings(f, cfg)
		if canonical, ok := states[f.ID]; ok {
			f.Canonical = &canonical
			if target, ok := targets[projection.WaitTodoTarget(canonical)]; ok {
				f.CanonicalWaitTodo = &target
			}
		}
		if len(targets) > 0 {
			if target, ok := targets[parkedBlockerTodoID(list[i].Todo)]; ok {
				f.Supervision.Parked.TargetTodo = &target
			}
		}
		if target, ok := superseded[f.ID]; ok {
			f.Superseded = true
			f.SupersededBy, f.SupersededByTitle = target[0], target[1]
		}
		row := &list[i]
		p.tasks[i].listed = assistantwire.ListedTaskRow(row.hasChildren,
			workspaceHasTaskWork(row.Todo, len(reposByTodo[row.ID]) > 0), checklist, row.isConcern(), isAskTodo(row.ID), assistantwire.OwnerRowsEnabled(ctx))
		var mode assistantwire.CompletionMode
		id := b.links[f.ID].Brief
		if brief := b.briefs[id]; brief != nil {
			contract := brief.contract()
			f.WorkModeNow, mode = contract.WorkMode, contract.CompletionMode
			if len(brief.rec.DoneWhen) > 0 {
				p.tasks[i].listed = true
			}
		} else if head, ok := b.history.Header(id); ok {
			f.WorkModeNow, mode = assistantwire.WorkMode(head.WorkMode), assistantwire.CompletionMode(head.CompletionMode)
			p.tasks[i].listed = p.tasks[i].listed || head.HasCriteria
		}
		f.RequiresDeployment = taskapp.EffectiveDeliveryGate(deliveryGateOf(cfg), mode) == deliveryGateLive
	}
	b.mu.Unlock()
	manager := s.taskManagerID()
	visitTask := func(i int, view assistantwire.TodoSummary, wait *assistantwire.TodoWait, _ string, blocker assistantwire.TodoBlockerID) {
		task := taskview.Summary(manager, &facts[i], view, wait, blocker != "")
		task.RolePipeline = list[i].RolePipeline
		task.Wait = taskview.NameBlockedBy(task.Wait, list[i].ActiveBlockers, nil)
		p.tasks[i].summary, p.tasks[i].view, p.tasks[i].wait, p.tasks[i].nextChangeAt = task, view, wait, view.NextChangeAt
	}
	projection.VisitReadRows(facts, now, legacy, func(i int, view assistantwire.TodoSummary, wait *assistantwire.TodoWait, section string, blocker assistantwire.TodoBlockerID) {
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
	ids := make([]string, len(list))
	for i := range list {
		ids[i] = list[i].ID
	}
	return ids
}

// projectionQueuedTask shares display-only queued-plan reads within one round; dispatch and CAS keep fresh reads.
func (s *Service) projectionQueuedTask(ctx context.Context, todo Todo, bounded bool, ids []string) (*PlanTask, error) {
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
	tasks, err := roundread.Do(ctx, queuedplans.ReadKey(bounded, ids), func() (map[string]*PlanTask, error) {
		if bounded {
			return s.queuedTodoTasksForIDs(ctx, ids)
		}
		return s.queuedTodoTasks(ctx)
	})
	return tasks[todo.ID], err
}

func (s *Service) populateTodoStartWaits(ctx context.Context, rows []listedTodo, states map[string]assistantwire.TodoDisplayState, now time.Time, bounded bool, queueIDs []string) {
	for i := range rows {
		row := &rows[i]
		state := states[row.ID].ExecutionState
		if !todoWaitsForStart(row.Todo, now) || state != "" && state != "queued" && state != "idle" {
			continue
		}
		task, err := s.projectionQueuedTask(ctx, row.Todo, bounded, queueIDs)
		if err != nil {
			if bounded {
				continue
			}
			s.logf("todo projection: read reconnect waits: %v", err)
			return
		}
		if task == nil || task.Queue == nil || task.Queue.Claimed || !todoWaitsForStart(row.Todo, task.Queue.QueuedAt) {
			continue
		}
		row.StartWaiting = task.reconnectQueued()
		row.startWait = &assistantwire.TodoWait{Kind: assistantwire.TodoWaitKindExternalEvent,
			Reason: task.Queue.Reason, Since: task.Queue.QueuedAt}
	}
}

func (s *Service) readTodoDisplays(ctx context.Context, list []listedTodo, now time.Time) (map[string]assistantwire.TodoDisplayState, error) {
	st, ok := s.store().(interface {
		ListTodoStates(context.Context, []string) (map[string]db.TodoStateRow, error)
	})
	if !ok || len(list) == 0 {
		return nil, nil
	}
	ids := make([]string, len(list))
	for i := range list {
		ids[i] = list[i].ID
	}
	states, err := st.ListTodoStates(ctx, ids)
	if err != nil {
		return nil, err
	}
	inputs, _ := todolist.InputsFromContext(ctx)
	return statestore.DisplayStates(states, now, func(row db.TodoStateRow) {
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
			row.blockerReadFailed = false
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
		active := make(map[string][]db.TodoBlockerRow)
		for _, edge := range edges {
			if edge.State == db.TodoBlockerStateActive {
				active[edge.TodoID] = append(active[edge.TodoID], edge)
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
	for i := range list {
		row := &list[i]
		row.ActiveBlockers, row.readinessWaits, row.Prerequisites = nil, nil, nil
		row.blockerReadFailed = false
		if row.DoneAt != nil && row.StartError == "" {
			continue
		}
		candidate := candidateRead{index: i}
		if !todoHasActiveAgent(row.Todo) {
			task, err := s.projectionQueuedTask(ctx, row.Todo, bounded, queueIDs)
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
	batchPlans, planErr := s.taskPlanMap(ctx, missingPlanIDs)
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
	s.todos.mu.RLock()
	todosByIndex := make([]Todo, len(cp.Tasks))
	idsByTask, todoIDs, targets, siblings := taskview.CollectPlanPrerequisiteIDs(len(cp.Tasks), func(i int) (string, string, string, string, []string, []string, bool, []string) {
		task := &cp.Tasks[i]
		selfID := firstNonEmpty(task.TodoID, task.ReuseTodo)
		if selfID != "" {
			if cur := s.todos.todos[selfID]; cur != nil {
				todosByIndex[i] = *cur
			}
		}
		var qBlockers []string
		if task.Queue != nil && (task.Queue.Key == blockerWaitQueueKey || task.Queue.Key == requestGateKey) {
			qBlockers = task.Queue.Blockers
		}
		return selfID, task.TodoID, task.Title, task.ReservedTodoID, task.After, todosByIndex[i].After, task.Queue != nil && task.Queue.Key == requestGateKey, qBlockers
	}, func(id string) bool { return s.todos.todos[id] != nil })
	s.todos.mu.RUnlock()
	if len(targets) == 0 {
		return
	}
	var edgeStates map[string]map[wireids.TodoID]string
	var edgeRefs map[string][]string
	var cancelled map[string]map[wireids.TodoID]bool
	if st := s.todoBlockerDB(); st != nil && len(todoIDs) > 0 {
		if edges, err := st.ListTodoReadinessBlockers(ctx, todoIDs); err == nil {
			edgeStates, edgeRefs, cancelled = taskview.CollectTodoDoneEdgeStates(len(edges), func(i int) (string, string, string, string) {
				return edges[i].TodoID, edges[i].Kind, edges[i].TargetRef, edges[i].State
			})
			taskview.AddEdgeRefTargets(targets, edgeRefs)
		}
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

func parkedBlockerTodoID(t Todo) wireids.TodoID {
	if sv := t.Supervision; sv != nil && sv.State == reviewParked && sv.Parked != nil && sv.Parked.Handoff == nil && sv.Parked.Evidence != nil {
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
	s.todos.mu.RLock()
	taskview.ResolveBlockerTargets(targets, fallback, func(id string) (bool, string, bool, bool) {
		if todo := s.todos.todos[id]; todo != nil {
			return true, todo.Title, todo.Cancelled(), todo.closedForGood()
		}
		return false, "", false, false
	})
	s.todos.mu.RUnlock()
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

// populateTodoRepoGates computes and attaches the weakest-link Target Repo delivery gate summary
// to each listed to-do that has bound repositories, and returns the loaded repository bindings by to-do ID.
func (s *Service) populateTodoRepoGates(ctx context.Context, list []listedTodo) map[string][]repository.TaskRepository {
	ids := make([]string, len(list))
	for i := range list {
		ids[i] = list[i].ID
	}
	reposByTodo := s.loadOpenTodoRepositories(ctx, ids)
	if len(reposByTodo) == 0 {
		return reposByTodo
	}
	for i := range list {
		bound := reposByTodo[list[i].ID]
		if len(bound) == 0 {
			continue
		}
		list[i].RepoGate = projectRepoGate(list[i].Todo, bound)
	}
	return reposByTodo
}

func buildRepoGateInputs(t Todo, bound []repository.TaskRepository) []repoGateRepo {
	// Closeout settles the live gate. Cached PR observations remain available as history.
	if t.DoneAt != nil {
		return nil
	}
	return linkedRepoGateInputs(bound, repoGatePRObservations(t))
}

func repoGatePRObservations(t Todo) map[string]TodoPRStatus {
	prByURL := make(map[string]TodoPRStatus, len(t.OtherPRs)+1)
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
			prByURL[key] = TodoPRStatus{URL: strings.TrimSpace(t.PRURL), State: "open"}
		}
	}
	return prByURL
}

// linkedRepoGateInputs takes membership from repository links and status from matching observations.
func linkedRepoGateInputs(bound []repository.TaskRepository, prByURL map[string]TodoPRStatus) []repoGateRepo {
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

func toRepoGatePR(fallbackURL string, obs TodoPRStatus) repoGatePR {
	return repoGatePR{URL: cmp.Or(strings.TrimSpace(obs.URL), strings.TrimSpace(fallbackURL)), State: obs.State, Draft: obs.Draft, Review: obs.Review, Checks: obs.Checks, Conflicts: obs.Conflicts}
}

func normalizeRepoGateURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if idx := strings.IndexAny(raw, "#?"); idx >= 0 {
		raw = raw[:idx]
	}
	return strings.ToLower(strings.TrimRight(raw, "/"))
}

func applyTodoProjectionSettings(f *projection.Facts, cfg Settings) {
	f.PrioritizeOwnerRequests = prioritizeOwnerRequestsOf(cfg)
	if h := cfg.todosV2PendingReviewSLAHours(); h == 0 {
		f.PendingReviewSLADisabled = true
	} else {
		f.PendingReviewSLAHours = h
	}
	if h := cfg.todosV2CanWaitSLAHours(); h == 0 {
		f.CanWaitSLADisabled = true
	} else {
		f.CanWaitSLAHours = h
	}
}

// hasParkInteractionLink says whether this park's projection must retain its workers' pending cards, even after release.
func hasParkInteractionLink(v *Supervision) bool {
	return v != nil && v.State == reviewParked && v.Parked != nil && v.Parked.Evidence != nil && v.Parked.Evidence.Kind == parkExternalEvent && v.Parked.Evidence.InteractionID != ""
}

// todoFactsOf are the rows of list as the projection reads them, with their active runs' sessions and those runs'
// pending cards (todoRunCards), which say what a run that asks is asking.
func (s *Service) todoFactsOf(ctx context.Context, list []listedTodo, loc *time.Location) []projection.Facts {
	if ctx.Value(workspaceHistoryKey{}) == true {
		return s.todoFactsWithRuns(list, loc, todoRunInputs{})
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
		observeTodoListInput(ctx, runs, func(ctx context.Context) todoRunInputs { return s.readTodoRunInputs(ctx, want) })
	}
	return s.todoFactsWithRuns(list, loc, runs)
}

func (s *Service) todoFactsWithRuns(list []listedTodo, loc *time.Location, runs todoRunInputs) []projection.Facts {
	facts := make([]projection.Facts, len(list))
	for i := range list {
		t := &list[i]
		linked := hasParkInteractionLink(t.Supervision)
		facts[i] = projectionFacts(*t, runs.sessions, loc)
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

// todoRunSessions are those of machine's sessions whose id is in want, each as the apps get it: the node's rows read
// as listedSession reads one, and for one the node no longer lists, the archive's row (archivedRow), which reads as
// offline as in the machine's whole list. Neither the computer's other sessions nor its archive's months of records
// are copied: a list read is on every GET /api/v1/todos. Without the fleet in this process, from the node's whole list
// (sessions). An error when the computer is not there or does not answer.
func (s *Service) todoRunSessions(ctx context.Context, machine string, want map[string]bool) ([]proto.Session, error) {
	if !s.fleetOn() || machine == DeviceAll {
		list, err := s.sessions(ctx, machine)
		if err != nil {
			return nil, err
		}
		kept := make([]proto.Session, 0, len(want))
		for i := range list {
			if want[list[i].SessionID] {
				kept = append(kept, list[i])
			}
		}
		return kept, nil
	}
	m, ok := s.fleetMachine(machine)
	if !ok {
		return nil, ErrNoDevice // as sessions.list says
	}
	mark := s.archiveMark()
	rows, _ := s.nodeSessionsWhere(m.ID, func(c *proto.Session) bool { return want[c.SessionID] })
	list, err := s.archivedListed(ctx, m.ID, s.decorateInventory(m.ID, rows, false), mark)
	if err != nil {
		rejectTodoListCache(ctx)
		s.logf("load agent archives: %v", err)
	}
	if len(list) < len(want) {
		listed := make(map[string]bool, len(list))
		for i := range list {
			listed[list[i].SessionID] = true
		}
		for sid := range want {
			if listed[sid] {
				continue
			}
			row, found, err := s.archivedRow(ctx, m.ID, sid)
			if err != nil {
				rejectTodoListCache(ctx)
				s.logf("load agent archives: %v", err)
			}
			if found {
				list = append(list, row)
			}
		}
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
	projects := map[string]bool{}
	for _, fact := range facts {
		if fact.Project != "" {
			projects[fact.Project] = true
		}
	}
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
		CancelledAt: t.CancelledAt, CancelledReason: t.CancelledReason, Quiet: t.Quiet, PRURL: t.PRURL, WaitingKind: t.WaitingKind,
		Phase: t.Phase, WaitState: t.WaitState, RuntimeAt: t.runtimeAt, ObservedDeploymentWait: t.observedDeploymentWait(),
		DueAt: t.DueAt, DueDate: t.DueDate, Priority: t.Priority, OwnerRequested: t.OwnerRequested, OwnerPriorityOverride: t.OwnerPriorityOverride, Project: t.Project, Kind: t.Kind, SeenAt: t.SeenAt,
		PartOf: t.PartOf, After: slices.Clone(t.After), ExternalRun: cloneExternalRun(t.ExternalRun), Loc: loc, WaitingOn: t.WaitingOn}
	f.RepoGate = repoGateProjection(t.RepoGate)
	if o := t.Orphaned; o != nil {
		f.OrphanReason, f.OrphanSince = o.Reason, o.Since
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
	if t.Agents != nil {
		f.Agents = make([]projection.Agent, len(t.Agents))
	}
	for i, a := range t.Agents {
		f.Agents[i] = projection.Agent{MachineID: a.MachineID, SessionID: a.SessionID, LinkedAt: &a.LinkedAt, ReleasedAt: a.ReleasedAt,
			Title: a.Title, StartError: a.StartError, DismissedAt: a.DismissedAt}
		if c, ok := sessions[[2]string{a.MachineID, a.SessionID}]; ok && (a.ReleasedAt == nil || linked) && a.DismissedAt == nil {
			f.Sessions = append(f.Sessions, c)
		}
	}
	if v := t.Supervision; v != nil {
		f.Supervision = &projection.Supervision{State: v.State, Supervisor: v.Supervisor, PendingSince: v.PendingSince,
			FollowedUpAt: v.FollowedUpAt, UpdatedAt: v.UpdatedAt}
		if p := v.Parked; p != nil {
			parked := &projection.Parked{WatchStopped: p.WatchStopped, Reason: p.Reason, Until: p.Until, WaitingOn: p.WaitingOn}
			if receipt := v.parking(); receipt != nil && receipt.Handoff == nil && !receipt.DueAt.IsZero() && receipt.DueResends >= maxParkedDueResends {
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
			f.Supervision.Progress = &projection.Progress{At: v.Progress.At}
		}
	}
	if p := t.PRStatus; p != nil {
		f.PRStatus = &projection.PRStatus{URL: p.URL, Title: p.Title, State: p.State, Draft: p.Draft,
			Review: p.Review, Checks: p.Checks, Conflicts: p.Conflicts, CheckedAt: p.CheckedAt}
	}
	for _, p := range t.OtherPRs {
		f.OtherPRs = append(f.OtherPRs, projection.PRStatus{URL: p.URL, Title: p.Title, State: p.State, Draft: p.Draft,
			Review: p.Review, Checks: p.Checks, Conflicts: p.Conflicts, CheckedAt: p.CheckedAt})
	}
	if d := t.Delivery; d != nil {
		f.Delivery = &projection.Delivery{State: d.State, At: d.At, Owner: d.waitsForOwner(), Gate: d.Gate}
	}
	if a := t.Ask; a != nil {
		f.Ask = &projection.Ask{Outcome: a.Outcome, Verdict: a.Verdict, Recommend: a.Recommend, AskedAt: a.AskedAt,
			Risk: a.Risk, Question: a.Question, Default: a.Default, ForBriefing: a.ForBriefing, Delivery: a.Delivery, Chosen: a.Chosen}
		if !a.Deadline.IsZero() {
			d := a.Deadline
			f.Ask.Deadline = &d
		}
		for _, o := range a.Options {
			f.Ask.Options = append(f.Ask.Options, assistantwire.OwnerAskOption{Label: o.Label, LeadsTo: o.LeadsTo, ExecutionPermission: o.ExecutionPermission})
		}
	}
	if r := t.DecisionReview; r != nil {
		f.DecisionReview = &projection.DecisionReview{ReviewAt: r.ReviewAt, DismissalID: r.DismissalID}
	}
	if later := t.DecisionLater; later != nil {
		f.DecisionLaterUntil = later.LaterUntil
	}
	return f
}
