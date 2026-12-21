package assistant

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/feed"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The feed's side of the root package (internal/assistant/feed): the component and its Host; what tasks.go's feed
// route reads besides it (the 404 an extension's token gets, the clear window, the feed as the apps read it); and the
// root's names for what tasks.go, profile.go, fleet_routes.go and the root's tests call.

// feedOf is the Service's feed: a conversation feed's pages and its scope for an extension's token
// (internal/assistant/feed). It holds no state, so each use makes it on the Service, a Service a test builds as a
// literal too; and it is no Service method, so the move adds none (the root's feed method is the feed's items and
// their plans, tasks.go).
func feedOf(s *Service) *feed.Component { return feed.New(feedHost{s, s}) }

// serveInteractionHistory is GET /api/v1/interactions/history (feed.Component.ServeInteractionHistory), under the
// name fleet_routes.go registers.
func (s *Service) serveInteractionHistory(w http.ResponseWriter, r *http.Request) {
	feedOf(s).ServeInteractionHistory(w, r)
}

// errNoSuchConversation is the feed's 404 to an extension's token, as /sessions answers it for a chat it is not shown.
var errNoSuchConversation = i18n.Err("hub-deleted_sessions.unknown")

type feedClearWindow struct {
	at     *time.Time
	now    time.Time
	before bool
}

type feedClearWindowKey struct{}

func (s *Service) feedClearWindow(ctx context.Context, conversation string, before bool, now time.Time) (feedClearWindow, error) {
	window := feedClearWindow{now: now}
	st, ok := s.store().(logicalhistory.LogicalConversationStore)
	if !ok {
		return window, nil
	}
	c, err := st.LogicalConversation(ctx, s.settings(ctx).MachineID, conversation)
	if err == nil && c != nil && c.ClearFloorAt != nil {
		window.at, window.before = c.ClearFloorAt, before
	}
	return window, err
}

// pagedFeed is a page of the conversation's feed (feed.Component.Page) in the clear window tasks.go's route puts in
// ctx (feedClearWindowKey), else up to now.
func (s *Service) pagedFeed(ctx context.Context, conversation string, since time.Time, cursor string) ([]FeedItem, string, error) {
	window, ok := ctx.Value(feedClearWindowKey{}).(feedClearWindow)
	if !ok {
		window.now = decisionNow()
	}
	return feedOf(s).Page(ctx, conversation, since, cursor, window.now, window.at, window.before)
}

// openFeed is page with the cards from before its window that still ask something of the owner
// (feed.Component.OpenFeed; tasks.go).
func (s *Service) openFeed(ctx context.Context, conversation string, before time.Time, floor *time.Time, page []FeedItem) ([]FeedItem, error) {
	return feedOf(s).OpenFeed(ctx, conversation, before, floor, page)
}

// shownFeed is items as the apps read them: task notices and plan snapshots worked out, message cards settled and
// filed, archived cards left out.
func (s *Service) shownFeed(ctx context.Context, conversation string, items []FeedItem) []FeedItem {
	for i, item := range items {
		items[i] = s.presentFeedItem(ctx, readTaskNotice(item), nil)
	}
	s.settleCards(ctx, items)
	s.fileCards(ctx, items)
	return s.logicalHistory().FilterArchivedFeed(ctx, conversation, items)
}

// extensionFeed is what of a feed's items and of the plans they name an extension's token is shown
// (feed.ExtensionFeed), the plans as tasks.go keeps them.
func (s *Service) extensionFeed(ctx context.Context, items []FeedItem, plans map[string]*TaskPlan) ([]FeedItem, map[string]*TaskPlan, func(TaskCard) bool) {
	return feed.ExtensionFeed(feedOf(s), ctx, items, plans, planScope)
}

// planScope is what an extension's scope reads of a plan (feed.ExtensionFeed): its tasks' to-dos and directories, in
// its order; false for no plan.
func planScope(p *TaskPlan) (todos, dirs []string, ok bool) {
	if p == nil {
		return nil, nil, false
	}
	for _, t := range p.Tasks {
		todos, dirs = append(todos, t.TodoID), append(dirs, t.Cwd)
	}
	return todos, dirs, true
}

// feedHiddenFromExtension says whether an extension's token is not shown conversation id's feed
// (feed.Component.HiddenFromExtension; tasks.go).
func (s *Service) feedHiddenFromExtension(ctx context.Context, id string) bool {
	return feedOf(s).HiddenFromExtension(ctx, id)
}

// extensionViewConversations is list as an extension's token is shown it (feed.Component.ExtensionViewConversations;
// profile.go).
func (s *Service) extensionViewConversations(ctx context.Context, list []proto.Session) []proto.Session {
	return feedOf(s).ExtensionViewConversations(ctx, list)
}

// extensionViewHidden says whether live card id is one an extension's token is never shown (feed.ExtensionViewHidden;
// tasks.go).
func extensionViewHidden(id string) bool { return feed.ExtensionViewHidden(id) }

// A brief's body as the scope filters it, which feed_scope_test.go builds and reads.
type (
	extBriefBody      = feed.ExtBriefBody
	extBriefAcceptRow = feed.ExtBriefAcceptRow
)

// feedHost is the feed's Host: the Service it forwards to, held in a field (platform_host.go says why).
type feedHost struct {
	platform.Base
	s *Service
}

var _ feed.Host = feedHost{}

func (h feedHost) ConversationMachine(ctx context.Context, sid string, machine string) string {
	return h.s.conversationMachine(ctx, sid, machine)
}

func (h feedHost) ConversationSpace(ctx context.Context, id string) (string, bool) {
	return h.s.conversationSpace(ctx, id)
}

func (h feedHost) EnsureTodosLoaded(ctx context.Context) error { return h.s.ensureTodosLoaded(ctx) }

func (h feedHost) ExtensionHides(ctx context.Context, space string) bool {
	return h.s.extensionHides(ctx, space)
}

func (h feedHost) ExtensionHidesConversation(ctx context.Context, c proto.Session) bool {
	return h.s.extensionHidesConversation(ctx, c)
}

// InteractionStore is the fleet's store, guarded (fleetStore), and machine as the fleet names it (fleetMachine).
func (h feedHost) InteractionStore(machine string) (feed.InteractionStore, string) {
	st := h.s.fleetStore()
	if st == nil {
		return nil, machine
	}
	if m, ok := h.s.fleetMachine(machine); ok {
		machine = m.ID
	}
	return st, machine
}

func (h feedHost) IsAssistantRow(c proto.Session) bool { return h.s.isAssistantRow(c) }

func (h feedHost) IsLogicalOfflineRow(row proto.Session) bool {
	return h.s.logicalHistory().IsLogicalOfflineRow(row)
}

func (h feedHost) KeptFeed(conversation string, keep func(it FeedItem, planAt *time.Time, planOpen bool) bool) []FeedItem {
	var items []FeedItem
	h.s.tasks.mu.Lock()
	for _, it := range h.s.tasks.feed[conversation] {
		var at *time.Time
		open := false
		if p := h.s.tasks.plans[it.Ref]; p != nil {
			updated := p.UpdatedAt
			at, open = &updated, p.State == planOpen
		}
		if keep(it, at, open) {
			items = append(items, it)
		}
	}
	h.s.tasks.mu.Unlock()
	return items
}

func (h feedHost) LaterTodos(ctx context.Context) (map[string]string, bool) {
	todos := map[string]string{}
	b := &h.s.later
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := h.s.loadLaterLocked(ctx); err != nil {
		return todos, false
	}
	for _, a := range b.asks {
		if a.ID != "" && a.TodoID != "" {
			todos[a.ID] = a.TodoID
		}
	}
	return todos, true
}

func (h feedHost) LogicalRowSpace(ctx context.Context, row proto.Session) (string, bool) {
	return h.s.logicalHistory().LogicalRowSpace(ctx, row)
}

func (h feedHost) MachineAllowed(ctx context.Context, machine string, id string) bool {
	return h.s.spaceMachineAllowed(ctx, h.s.settings(ctx), machine, id)
}

func (h feedHost) NotedSpaces(ctx context.Context, ids []string) map[string]string {
	return h.s.notedSpaces(ctx, ids)
}

func (h feedHost) PendingInteractions() []proto.Interaction { return h.s.pendingInteractions() }

func (h feedHost) RoutineSessions(ctx context.Context) (map[string]string, bool) {
	sessions := map[string]string{}
	sc, err := h.s.schedule().LockedSchedule(ctx)
	if err != nil {
		return sessions, false
	}
	for _, t := range sc.Tasks {
		sessions[t.ID] = t.SessionID
	}
	sc.Mu.Unlock()
	return sessions, true
}

func (h feedHost) SessionTodos(want map[[2]string]bool) map[[2]string][]string {
	held := map[[2]string][]string{}
	h.s.todos.mu.RLock()
	for id, t := range h.s.todos.todos {
		for _, a := range t.Agents {
			ref := [2]string{a.MachineID, a.SessionID}
			if want[ref] {
				held[ref] = append(held[ref], id)
			}
		}
	}
	h.s.todos.mu.RUnlock()
	return held
}

func (h feedHost) Shown(ctx context.Context, conversation string, items []FeedItem) []FeedItem {
	return h.s.shownFeed(ctx, conversation, items)
}

func (h feedHost) TodoOpen(id string) bool {
	todo, ok := h.s.todoNow(id)
	return ok && todo.DoneAt == nil
}

func (h feedHost) TodosHidden(ctx context.Context, ids []string) map[string]bool {
	return h.s.todosHidden(ctx, ids, nil)
}
