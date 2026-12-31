package assistant

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistant/task/routes"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

type todoListQuery struct {
	closedLimit, limit  int
	closedWindow        int64
	paged               bool
	fields              string
	after               todoPageCursor
	conversation        string
	relatedConversation string
	waitingKind         string
	language            i18n.Lang
}

func observeTodoListInput[Value any](ctx context.Context, observed Value, read func(context.Context) Value) {
	todolist.ObserveInput(ctx, observed, read)
}

func rejectTodoListCache(ctx context.Context) { todolist.RejectInput(ctx) }

func (s *Service) observeTodoDirectionAliases(ctx context.Context, rows []listedTodo) {
	todolist.ObserveDirectionAliases(ctx, rows, func(row listedTodo) (string, bool) {
		if row.DirectionStored || row.DirectionID != "" || row.Supervision == nil {
			return "", false
		}
		machine, _, ok := parseLeaderRef(row.Supervision.Supervisor)
		return machine, ok
	}, s.canonical)
}

// todoListResponseCache is the to-do list's kept answers (todolist.FlightCache), the builds of them under way
// (each query is built once: a request for one another request is building waits for it), and the projections read
// beside them.
type todoListResponseCache struct {
	replies        todolist.FlightCache[todoListQuery]
	sessions       *todolist.SessionSnapshots
	board          todolist.Projection[*modapi.WorkspaceBoard]
	history        todolist.Projection[[]workspaceHistoryRow]
	tasks          todolist.Projection[routes.ListSnapshot]
	taskValidators routes.PageValidatorCache
	runTracker     todolist.RunTracker
}

func (s *Service) todoListSource(ctx context.Context) todolist.Source {
	store, _ := s.store().(todolist.SourceStore)
	_, scoped := ctx.Value(extensionReaderKey{}).(extensionGrant)
	return todolist.NewSource(store, scoped, s.viewBook.Now, func() todolist.Version {
		revision := s.revision.ListRevision()
		return todolist.NewVersion(revision.Rows(), revision.Categories(), s.viewBook.Gen(), "")
	})
}

func (s *Service) serveCachedTodoList(w http.ResponseWriter, r *http.Request, key todoListQuery, build func(http.ResponseWriter, context.Context)) {
	key.language = i18n.From(r.Context())
	cache := &s.todoListResponses
	source := s.todoListSource(r.Context())
	source.ServeWithPeek(w, r, r.Header.Get(RoleHeader), !key.paged, cache.replies.Stats(), s.logf,
		func() *todolist.Reply {
			return cache.replies.Peek(key)
		},
		func(ctx context.Context) (*todolist.Reply, func(*todolist.Reply)) {
			return cache.replies.Begin(ctx, key)
		}, build)
}
