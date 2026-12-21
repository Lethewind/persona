package assistant

import (
	"context"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/routes"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	todoview "github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/stoploss"
)

// The Core Task write routes' side of the root package (internal/assistant/task/routes): the component and its Host,
// which answers from the to-do book in narrow words; the root's names for the routes that service.go, bus.go and the
// to-do and task files of #19908's lane call; and the root's own part of the Core Task's writes and links, which reads
// and writes the to-do book under its locks: the task as written, the link routes and inbox commands it installs
// through assistant/task/taskapp, and the root's side of taskapp's Host.

// taskRoutesOf is the Service's Core Task write routes (internal/assistant/task/routes). They hold no state, so each
// use makes them on the Service, a Service a test builds as a literal too, and the move adds no field; it is no
// Service method, so the move adds none either.
func taskRoutesOf(s *Service) *routes.Component { return routes.New(taskRoutesHost{s, s, s}, s.id) }

func (s *Service) handleTodoAndTask(todo, task string, fn http.HandlerFunc) {
	taskRoutesOf(s).HandleTodoAndTask(todo, task, fn)
}

func (s *Service) handleTask(pattern string, fn http.HandlerFunc) {
	taskRoutesOf(s).HandleTask(pattern, fn)
}

func (s *Service) putTaskQuiet(w http.ResponseWriter, r *http.Request) {
	taskRoutesOf(s).PutTaskQuiet(w, r)
}

func (s *Service) ownerTaskID(w http.ResponseWriter, r *http.Request) (string, bool) {
	return taskRoutesOf(s).OwnerTaskID(w, r)
}

func taskItemRequest(r *http.Request) bool { return routes.TaskItemRequest(r) }

func writeTaskItemNotFound(w http.ResponseWriter, r *http.Request) {
	routes.WriteTaskItemNotFound(w, r)
}

func taskCapabilities() []string { return routes.Capabilities() }

// taskRoutesHost is the write routes' Host: the Service it forwards to, held in a field (platform_host.go says why).
type taskRoutesHost struct {
	platform.Base
	platform.Routes
	s *Service
}

var _ routes.Host = taskRoutesHost{}

func (h taskRoutesHost) TasksKernelEnabled(ctx context.Context) bool {
	return h.s.tasksKernelEnabled(ctx)
}

func (h taskRoutesHost) ScopeTodo(fn http.HandlerFunc, allowed func(http.ResponseWriter, *http.Request, string, bool) bool) http.HandlerFunc {
	return h.s.todoScopedWith(fn, allowed)
}

func (h taskRoutesHost) ExtensionSeesTask(ctx context.Context, w http.ResponseWriter, id string) bool {
	verdict, decided, err := h.s.extensionTodoVerdict(ctx, id, nil, nil)
	return !writeTaskSubjectRefusal(w, verdict, decided, err, assistantwire.CodeTaskNotFound, i18n.Err("assistant-task_reads.not_found"))
}

func (h taskRoutesHost) EnsureTodosLoaded(ctx context.Context) error {
	return h.s.ensureTodosLoaded(ctx)
}

func (h taskRoutesHost) EditTask(ctx context.Context, id string, e db.TodoEdit) (assistantwire.TaskWritten, error) {
	t, err := h.s.editTodo(ctx, id, e)
	if err != nil {
		return assistantwire.TaskWritten{}, err
	}
	return h.s.taskWritten(t), nil
}

func (h taskRoutesHost) TaskFound(ctx context.Context, id string) (bool, error) {
	_, found, err := h.s.todo(ctx, id)
	return found, err
}

func (h taskRoutesHost) TodosUnavailable() error { return errTodosUnavailable }

func (h taskRoutesHost) WriteRepositoriesError(w http.ResponseWriter, err error) {
	taskRepositoriesError(w, err)
}

func (s *Service) taskWritten(t Todo) assistantwire.TaskWritten {
	return taskview.Written(s.taskManagerID(), &todoview.Facts{
		ID: t.ID, Title: t.Title, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
		DoneAt: t.DoneAt, ReopenedAt: t.ReopenedAt, SeenAt: t.SeenAt, CancelledAt: t.CancelledAt,
		DueAt: t.DueAt, Priority: t.Priority, Project: t.Project, Quiet: t.Quiet, ExternalRun: t.ExternalRun,
	}, t.Cancelled(), t.Notes)
}

func (s *Service) writeTaskReply(w http.ResponseWriter, t Todo) {
	apierr.WriteJSON(w, assistantwire.TaskWriteReply{Task: s.taskWritten(t)})
}

// CommitInboxTask uses the same request topology lock and book publication as other task creation.
func (s *Service) CommitInboxTask(ctx context.Context, row db.TodoRow, commit func(context.Context, db.TodoRow) error) (assistantwire.TaskWritten, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return assistantwire.TaskWritten{}, taskapp.ErrInboxUnavailable
	}
	if row.DirectionID != "" {
		exists, err := s.externalDirectionExists(ctx, assistantwire.ExternalTargetID(row.DirectionID))
		if err != nil {
			return assistantwire.TaskWritten{}, taskapp.ErrInboxUnavailable
		}
		if !exists {
			return assistantwire.TaskWritten{}, taskapp.ErrInvalidPlacement
		}
	}
	s.todos.writing.Lock()
	defer func() {
		s.todos.writing.Unlock()
		if _, ok := s.todoNow(row.ID); ok {
			s.categoryAfterTodoWrite(ctx, row.ID)
		}
	}()
	if row.PartOf != "" {
		if _, err := s.checkPieces("", pieceEdit{PartOf: &row.PartOf}); err != nil {
			return assistantwire.TaskWritten{}, errors.Join(taskapp.ErrInvalidPlacement, err)
		}
	}
	s.setCreatedDirection(ctx, &row)
	if err := commit(ctx, row); err != nil {
		return assistantwire.TaskWritten{}, err
	}
	s.todos.mu.Lock()
	out := s.addTodoRowLocked(row)
	s.todos.mu.Unlock()
	return s.taskWritten(out), nil
}

// TaskInboxChanged invalidates the Task views and gives the durable delivery worker a turn.
func (s *Service) TaskInboxChanged(ctx context.Context, forward bool) {
	s.todosChanged(ctx)
	if forward {
		s.wakeExternalInbox()
	}
}

func (s *Service) taskLinkRoutes() {
	c := taskRoutesOf(s)
	taskapp.NewLinks(s).Register(c.HandleTask, c.OwnerTaskID, c.WriteLinkError)
	taskapp.RegisterInbox(c.HandleTask, fullRole, s)
	taskapp.RegisterStopLoss(s.handle, fullRole, func() *stoploss.Controller { return stopLossCtrl(s) }, s.observeStoreWriteErr, func(ctx context.Context, d proto.StopLossDirective, snap proto.StopLossSnapshot) (int, int) {
		return applyStopLossChange(s, ctx, d, snap)
	})
}

func (s *Service) RepositoryTaskLinks(ctx context.Context, id string) ([]assistantwire.TaskLinkRecord, error) {
	st, ok := s.store().(todoRepositoryStore)
	if !ok {
		return nil, nil
	}
	set, err := st.TodoRepositories(ctx, id)
	if err != nil {
		return nil, err
	}
	todo, _ := s.todoNow(id)
	var out []assistantwire.TaskLinkRecord
	for _, row := range set.Repositories {
		for _, link := range row.Links {
			out = append(out, repositoryTaskLinkRecord(row, link, todo))
		}
	}
	return out, nil
}

func (s *Service) listTaskLinks(ctx context.Context, id string) ([]assistantwire.TaskLinkRecord, error) {
	return taskapp.NewLinks(s).List(ctx, id)
}

func (s *Service) saveTaskLink(ctx context.Context, id string, in assistantwire.TaskLinkInput, create bool) (assistantwire.TaskLinkRecord, error) {
	return taskapp.NewLinks(s).Save(ctx, id, in, create)
}

func (s *Service) deleteTaskLink(ctx context.Context, taskID, linkID string) error {
	return taskapp.NewLinks(s).Delete(ctx, taskID, linkID)
}
