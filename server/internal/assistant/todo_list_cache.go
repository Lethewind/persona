package assistant

import (
	"context"
	"net/http"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/task/routes"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

const (
	todoListCacheEntries = 8
	todoListCacheBytes   = todolist.MaxResponseBytes // full notes/review lists can exceed 16 MiB; the byte budget still bounds memory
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
	if _, ok := todolist.InputsFromContext(ctx); !ok {
		return
	}
	aliases := make(map[string]string)
	for _, row := range rows {
		if row.directionStored || row.DirectionID != "" || row.Supervision == nil {
			continue
		}
		if machine, _, ok := parseLeaderRef(row.Supervision.Supervisor); ok {
			aliases[machine] = s.canonical(machine)
		}
	}
	if len(aliases) != 0 {
		observeTodoListInput(ctx, aliases, func(context.Context) map[string]string {
			current := make(map[string]string, len(aliases))
			for machine := range aliases {
				current[machine] = s.canonical(machine)
			}
			return current
		})
	}
}

type todoListResponseCache struct {
	mu       sync.Mutex
	entries  map[todoListQuery]*todolist.Reply
	order    []todoListQuery
	size     int
	active   map[todoListQuery]chan struct{}
	stats    todolist.CacheStats
	sessions *todolist.SessionSnapshots
	board    todolist.Projection[*modapi.WorkspaceBoard]
	history  todolist.Projection[[]workspaceHistoryRow]
	tasks    todolist.Projection[routes.ListSnapshot]
}

func (cache *todoListResponseCache) begin(ctx context.Context, key todoListQuery) (*todolist.Reply, func(*todolist.Reply)) {
	for ctx.Err() == nil {
		cache.mu.Lock()
		if ready := cache.active[key]; ready != nil {
			cache.mu.Unlock()
			select {
			case <-ready:
			case <-ctx.Done():
			}
			continue
		}
		if cache.active == nil {
			cache.active = make(map[todoListQuery]chan struct{})
		}
		ready := make(chan struct{})
		cache.active[key] = ready
		entry := cache.entries[key]
		cache.mu.Unlock()
		return entry, func(reply *todolist.Reply) {
			cache.mu.Lock()
			defer cache.mu.Unlock()
			if reply != entry {
				cache.replace(key, reply)
			}
			delete(cache.active, key)
			close(ready)
		}
	}
	return nil, nil
}

func (cache *todoListResponseCache) replace(key todoListQuery, reply *todolist.Reply) {
	if previous := cache.entries[key]; previous != nil {
		for index, item := range cache.order {
			if item == key {
				copy(cache.order[index:], cache.order[index+1:])
				cache.order = cache.order[:len(cache.order)-1]
				break
			}
		}
		cache.size -= previous.Size()
		delete(cache.entries, key)
	}
	if reply == nil {
		return
	}
	for len(cache.order) >= todoListCacheEntries || cache.size+reply.Size() > todoListCacheBytes {
		oldest := cache.order[0]
		cache.order = cache.order[1:]
		cache.size -= cache.entries[oldest].Size()
		delete(cache.entries, oldest)
		cache.stats.Evict()
	}
	if cache.entries == nil {
		cache.entries = make(map[todoListQuery]*todolist.Reply)
	}
	cache.entries[key] = reply
	cache.order = append(cache.order, key)
	cache.size += reply.Size()
}

func (s *Service) todoListSource(ctx context.Context) todolist.Source {
	store, _ := s.store().(todolist.SourceStore)
	_, scoped := ctx.Value(extensionReaderKey{}).(extensionGrant)
	return todolist.NewSource(store, scoped, s.todoViewNow, func() todolist.Version {
		revision := s.trevision.listRevision()
		return todolist.NewVersion(revision.rows, revision.categories, s.todoViewGen(), "")
	})
}

func (s *Service) serveCachedTodoList(w http.ResponseWriter, r *http.Request, key todoListQuery, build func(http.ResponseWriter, context.Context)) {
	key.language = i18n.From(r.Context())
	cache := &s.todoListResponses
	source := s.todoListSource(r.Context())
	source.Serve(w, r, r.Header.Get(RoleHeader), !key.paged, &cache.stats, s.logf,
		func(ctx context.Context) (*todolist.Reply, func(*todolist.Reply)) { return cache.begin(ctx, key) }, build)
}
