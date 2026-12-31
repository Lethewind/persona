package assistant

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/workspace"
	"github.com/nwverse/persona/server/internal/assistant/todo/journey"
	"github.com/nwverse/persona/server/internal/assistant/todo/mergetrain"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The Task Workspace host forwards to-do, plan, ask and repository reads to the root Service without adding state.

// taskWorkspaceOf makes the stateless read component for a Service, including a test's literal Service.
func taskWorkspaceOf(s *Service) *workspace.Component {
	return workspace.New(taskWorkspaceHost{s, s, s})
}
func (s *Service) todoCausalTraceRoutes() { taskWorkspaceOf(s).CausalTraceRoutes() }
func (s *Service) todoJourneyRoutes()     { taskWorkspaceOf(s).JourneyRoutes() }
func (s *Service) todoMergeTrainRoutes()  { taskWorkspaceOf(s).MergeTrainRoutes() }

// taskWorkspaceHost forwards the read Host to its root Service (platform_host.go describes the field).
type taskWorkspaceHost struct {
	platform.Base
	platform.Routes
	s *Service
}

var _ workspace.Host = taskWorkspaceHost{}

func (h taskWorkspaceHost) EnsureTodosLoaded(ctx context.Context) error {
	return h.s.ensureTodosLoaded(ctx)
}
func (h taskWorkspaceHost) LoadTodoInventory(ctx context.Context) (bool, error) {
	return h.s.loadTodoInventory(ctx)
}
func (h taskWorkspaceHost) TodosUnavailable() error { return errTodosUnavailable }
func (h taskWorkspaceHost) TodosHidden(ctx context.Context, ids []string, read map[[2]string]proto.Session) map[string]bool {
	return h.s.todosHidden(ctx, ids, read)
}
func (h taskWorkspaceHost) TodoViewNow() time.Time { return h.s.viewBook.Now() }
func (h taskWorkspaceHost) ListTodoBlockers(ctx context.Context, id string) ([]db.TodoBlockerRow, error) {
	return h.s.listTodoBlockers(ctx, id)
}
func (h taskWorkspaceHost) RunSessions(ctx context.Context, machine string, want map[string]bool) ([]proto.Session, error) {
	return h.s.todoRunSessions(ctx, machine, want)
}

// decisionStoryNoticeFor projects a's just-prepared round as the owner's list does (projectTodoAsk), so the card's story and the Web's keep one revision before and after the round's claim is saved.
func (s *Service) decisionStoryNoticeFor(ctx context.Context, t Todo, a *acceptance.Ask) *workspace.StoryNotice {
	round := awaitingAccept{todo: t.ID, title: t.Title, machine: a.MachineID, session: a.SessionID,
		since: a.AskedAt, ask: *a, delivery: currentDelivery(t)}
	if r := triageLatestReview(t.Supervision); t.Supervision.StateOf(t) == todobook.ReviewUserCheck && r != nil && r.Verdict == todobook.ReviewAccepted {
		round.review = r
	}
	return taskWorkspaceOf(s).DecisionStoryNotice(ctx, journeyTodo{t: s.withBrief(t)},
		journey.PendingDecision(s.projectTodoAsk(ctx, s.location(ctx), round)), a.AskedAt, a.CostOfWaiting)
}

// prepareAskCard persists the current story before the privacy gate can permit any visual read or upload.
func (s *Service) prepareAskCard(ctx context.Context, t Todo, a *acceptance.Ask) (bool, error) {
	s.prepareDecisionTodoImages(t, a)
	if a.IsDecision() {
		a.Story = s.decisionStoryNoticeFor(ctx, t, a)
		if err := s.accept.SaveStory(ctx, t.ID, a, taskFacts(s.withReviewsNow(t))); err != nil {
			return false, err
		}
	}
	return s.prepareVisualEvidence(ctx, t, a), nil
}

// withReviewsNow is t with its reviews as they stand. Who raises a decision read t before the review that raised it, and
// by an old park still on top there the new question would be stale (acceptance.Ask.Stale). The reviews alone: a question of a
// to-do closed or reopened meanwhile is kept, and over for whoever reads it (its Ended and Stale).
func (s *Service) withReviewsNow(t Todo) Todo {
	if cur, ok := s.todoNow(t.ID); ok {
		t.Supervision = cur.Supervision
	}
	return t
}

type mergeTrainTodo struct{ t Todo }

func (m mergeTrainTodo) ID() string { return m.t.ID }

func (m mergeTrainTodo) Entries(excluded map[string]bool) []mergetrain.Entry {
	return mergeTrainTaskEntries(m.t, excluded)
}
func (h taskWorkspaceHost) MergeTrainTasks() []workspace.MergeTrainTask {
	rows := h.s.todos.mergeTrainRows()
	todos := make([]workspace.MergeTrainTask, 0, len(rows))
	for _, row := range rows {
		todos = append(todos, mergeTrainTodo{t: row})
	}
	return todos
}

func (b *todoBook) mergeTrainRows() []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.MergeTrainRows(b.todos)
}
func (h taskWorkspaceHost) PRExclusions(ctx context.Context, ids []string) (map[string]map[string]bool, error) {
	s := h.s
	out := make(map[string]map[string]bool)
	if len(ids) == 0 {
		return out, nil
	}
	if batch, ok := s.store().(todoRepositoryBatchStore); ok {
		bindings, err := batch.ListTodoRepositories(ctx, ids)
		if err != nil {
			return nil, err
		}
		for id, rows := range bindings {
			out[id] = repository.ExcludedPRKeys(rows, nil, taskapp.NormalizePRURL)
		}
		return out, nil
	}
	if _, ok := s.store().(todoRepositoryStore); ok {
		for _, id := range ids {
			rows, err := s.todoRepositoryBindings(ctx, id)
			if err != nil {
				return nil, err
			}
			out[id] = repository.ExcludedPRKeys(rows, nil, taskapp.NormalizePRURL)
		}
	}
	return out, nil
}

func mergeTrainTaskEntries(todo Todo, excluded map[string]bool) []mergetrain.Entry {
	var entries []mergetrain.Entry
	add := func(status stages.TodoPRStatus) {
		if status.State != "open" || excluded[taskapp.NormalizePRURL(status.URL)] {
			return
		}
		repo, number, pr, ok := mergetrain.ParsePRURL(status.URL)
		if !ok {
			return
		}
		queuedAt := todo.MergeTrain[pr].QueuedAt
		if queuedAt.IsZero() {
			queuedAt = status.CheckedAt
			if queuedAt.IsZero() {
				queuedAt = todo.CreatedAt
			}
		}
		entries = append(entries, mergetrain.Entry{TodoID: todo.ID, RepoKey: repo, PRNumber: number, PRURL: pr, QueuedAt: queuedAt,
			Approved:    strings.EqualFold(status.Review, "approved") && !status.Draft,
			ChecksGreen: strings.EqualFold(status.Checks, "success") && !status.Draft && !status.Conflicts,
			Conflicts:   status.Conflicts, HeadOID: status.HeadOID, CheckedAt: status.CheckedAt})
	}
	if todo.PRStatus != nil {
		add(*todo.PRStatus)
	}
	for _, status := range todo.OtherPRs {
		add(status)
	}
	return entries
}

type journeyTodo struct {
	t             Todo
	categoryKnown bool
}

func (j journeyTodo) ID() string    { return j.t.ID }
func (j journeyTodo) Title() string { return j.t.Title }
func (j journeyTodo) DTO() any {
	j.t.Stage = j.t.DisplayStage(currentDelivery(j.t))
	return struct {
		Todo
		CategoryKnown bool `json:"category_known"`
	}{j.t, j.categoryKnown}
}

// todoJourneyInput builds a journey snapshot, with lifecycle and graph when lifecycleAndGraph and visible neighbors when extension.
func (s *Service) todoJourneyInput(ctx context.Context, todo Todo, lifecycleAndGraph, extension bool) (journey.Input, error) {
	todo.Agents = s.taskRunLinks(ctx, todo.Agents)
	return taskWorkspaceOf(s).JourneyInput(ctx, journeyTodo{t: todo}, lifecycleAndGraph, extension)
}
func (h taskWorkspaceHost) TaskNow(ctx context.Context, id string, full bool) (workspace.TraceTask, bool, error) {
	if !full {
		todo, ok := h.s.todoNow(id)
		todo.Agents = h.s.taskRunLinks(ctx, todo.Agents)
		return journeyTodo{t: todo}, ok, nil
	}
	todo, ok, err := h.s.todo(ctx, id)
	if !ok || err != nil {
		return nil, ok, err
	}
	todo.Agents = h.s.taskRunLinks(ctx, todo.Agents)
	todo.Supervision = todo.Supervision.View()
	projectCriterionReviews(&todo)
	todo.Delivery = currentDelivery(todo)
	categoryKnown := h.s.decorateTodoCategory(ctx, &todo)
	return journeyTodo{t: h.s.withBrief(todo), categoryKnown: categoryKnown}, true, nil
}
func (h taskWorkspaceHost) QueueOf(ctx context.Context, id string) []journey.QueueItem {
	var out []journey.QueueItem
	for _, plan := range h.s.queueCandidatePlans(ctx) {
		if plan == nil {
			continue
		}
		for i, task := range plan.Tasks {
			if task.TodoID != id || task.Queue == nil {
				continue
			}
			out = append(out, journey.QueueItem{PlanID: assistantwire.TodoJourneyID(plan.ID), PlanUpdatedAt: plan.UpdatedAt, TaskIndex: i, TodoID: assistantwire.TodoJourneyID(task.TodoID),
				Queue: &journey.Queue{Key: task.Queue.Key, Reason: task.Queue.Reason, QueuedAt: task.Queue.QueuedAt, Blockers: slices.Clone(task.Queue.Blockers)}})
		}
	}
	return out
}

// todoOf reads a host-provided journeyTodo directly, else the current book copy.
func (h taskWorkspaceHost) todoOf(task workspace.TraceTask) (Todo, bool) {
	if j, ok := task.(journeyTodo); ok {
		return j.t, true
	}
	return h.s.todoNow(task.ID())
}

// AskWaiting preserves the next-action wait and returns full answerable details only when asked, plus whether the waiting ask is a cannot conclusion; known covers both ask stores.
func (h taskWorkspaceHost) AskWaiting(ctx context.Context, task workspace.TraceTask, full bool) (bool, time.Time, *assistantwire.TodoStoryPendingDecision, bool, bool) {
	todo, ok := h.todoOf(task)
	if !ok {
		return false, time.Time{}, nil, full, false
	}
	s := h.s
	ask, readable, found := s.accept.Read(todo.ID)
	question, questionFound, questionErr := askround.FindAskTodoRecordChecked(ctx, s, &s.askTodos, todo.ID)
	waiting, cannotWaiting, since := false, false, time.Time{}
	if found && (ask.Open(taskFacts(todo)) || ask.Conclusion && ask.Outcome == acceptance.OutcomeCannot && ask.AcceptedAt.IsZero() && ask.Waits(taskFacts(todo), s.settings(ctx).Permissions.SavedPolicy(), false) || ask.Blocked() && todo.DoneAt == nil && !ask.Stale(taskFacts(todo)) || s.accept.OutsideWaits(todo.ID)) {
		waiting, since, cannotWaiting = true, ask.AskedAt, found && ask.Conclusion && ask.Outcome == acceptance.OutcomeCannot
	}
	if !waiting && questionErr == nil && questionFound && todo.DoneAt == nil && !question.ByDefault && question.AnsweredAt.IsZero() && question.DroppedAt.IsZero() && !question.Held(time.Now()) {
		waiting, since = true, question.AskedAt
	}
	var pending *assistantwire.TodoStoryPendingDecision
	if full && waiting {
		pending = journey.PendingDecision(s.todoAsksInZone(ctx, s.location(ctx), map[string]bool{todo.ID: true})[todo.ID])
	}
	known := full && readable && questionErr == nil && (!waiting || pending != nil || todo.DoneAt != nil)
	return waiting, since, pending, known, cannotWaiting
}

func (h taskWorkspaceHost) Neighbors(task workspace.TraceTask) []workspace.TraceTask {
	todo, ok := h.todoOf(task)
	if !ok {
		return nil
	}
	neighbors := h.todoJourneyNeighbors(todo)
	out := make([]workspace.TraceTask, len(neighbors))
	for i, neighbor := range neighbors {
		out[i] = journeyTodo{t: neighbor}
	}
	return out
}

func (h taskWorkspaceHost) todoJourneyNeighbors(todo Todo) []Todo {
	return h.s.todos.journeyNeighbors(todo)
}

func (b *todoBook) journeyNeighbors(todo Todo) []Todo {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.JourneyNeighbors(b.todos, todo)
}
