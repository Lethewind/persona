package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/assistant/task/rounds"
	"github.com/nwverse/persona/server/internal/assistant/todo/timeline/history"
	"github.com/nwverse/persona/server/internal/assistant/todo/timeline/timelinewire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// A to-do's timeline (#10465, docs/assistant/todo-status-sop.md "The to-do's timeline"): its conversation grouped into
// rounds, its results and what changed since the owner looked, derived by todo/timeline/history using the rules
// of todo/timeline (spec/fixtures/todo-rounds). Once per read the manager
// reads the to-do as GET /api/v1/todos/{id} lists it, the feed's items about it, its decisions, its runs' sessions and
// the owner's zone, and hands them over as timelinewire.Input. GET /api/v1/todos/{id}/timeline pages through the rounds;
// GET /api/v1/todos/{id} carries the ones the paper shows (todo_view_routes.go). Neither has a push of its own:
// {"type":"todos"} comes on a decision, a supervision or a scope change, and assistant_feed with every feed item,
// which clients match to the to-do by its ref. The manager names CapabilityTodoTimeline in its hello.
//
// An extension's token (todos.read) reads less (docs/extensions/extensions.md "Never shown to extensions"): nothing of
// a to-do whose history may hold a private space's words, whose routes answer it 404 (todoScoped, todo_scope.go), and
// no answered cards, whose records hold what the owner typed into a card's fields and do not say whose card it was (a
// Just me card, a space run's).

const (
	// todoTimelineFeedCap is how many of a to-do's feed items a read takes, the newest: a to-do has a few hundred at
	// most, and the cap keeps a runaway one's read bounded. A to-do past it serves the rounds that began within them
	// (history.Window).
	todoTimelineFeedCap = 1000
)

// The pager and its bounds live in internal/assistant/task/rounds; these aliases keep the root route tests' names.
const todoTimelinePage, todoTimelineMaxPage = rounds.DefaultPage, rounds.MaxPage

func (s *Service) todoTimelineRoutes() {
	// GET /api/v1/todos/{id}/timeline keeps the legacy round-page registration. The canonical
	// GET /api/v1/tasks/{id}/rounds twin is registered with the other Task read routes in taskReadRoutes
	// (routes.Register); both call todoRoundsHandler, so the two prefixes share one {rounds,more} pager.
	s.handle("GET /api/v1/todos/{id}/timeline", s.todoRoundsHandler)
}

// todoRoundsHandler is the round-page read shared by GET /api/v1/todos/{id}/timeline and
// GET /api/v1/tasks/{id}/rounds?before=<round id>&limit=<n>: the to-do's conversation → assistantwire.TodoTimeline,
// its latest limit rounds (rounds.DefaultPage when not given, at most rounds.MaxPage) before the round named before
// (none: up to the latest), oldest first, with more while earlier ones are left. An unknown id 404 todo_not_found,
// and so does a to-do an extension is not shown (todoScoped); a before that names no round (one read from rows the
// stores no longer keep, or never one) 409 round_not_found, and the client reads the latest page again; the to-dos
// or their history unreadable 503.
func (s *Service) todoRoundsHandler(w http.ResponseWriter, r *http.Request) {
	ctx, id, q := r.Context(), r.PathValue("id"), r.URL.Query()
	ext := r.Header.Get(RoleHeader) == roleExtension
	// The canonical /tasks twin answers the Task family's not-found/scope code, as readTaskTimeline does; the
	// legacy /todos route keeps todo_not_found and its todo scope refusal. The URL path (not r.Pattern) decides so a
	// directly invoked handler sees the family too.
	taskFamily := strings.HasPrefix(r.URL.Path, "/api/v1/tasks/")
	if f := s.todoItemCopyHook; f != nil {
		f(id)
	}
	list, err := s.listedTodosOf(ctx, false, map[string]bool{id: true}) // loads the to-dos first
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
		return
	}
	if len(list) == 0 {
		if taskFamily {
			writeTaskNotFound(w)
		} else {
			apierr.WriteCode(w, http.StatusNotFound, "todo_not_found", i18n.Err("assistant-todos.not_found"))
		}
		return
	}
	sessions := s.todoFactsOf(ctx, list, s.location(ctx))[0].Sessions
	list[0].Todo = s.withBrief(list[0].Todo) // as the item route lists it
	raw, err := json.Marshal(list[0])
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	d, err := s.todoTimelineOf(ctx, raw, sessions, ext)
	if err != nil {
		s.logf("todo %s: timeline: %v", id, err)
		apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
		return
	}
	if ext {
		// The /tasks twin uses the Task family's task_not_found refusal (readTaskTimeline); the legacy
		// /todos route keeps its todo_not_found scope refusal.
		if taskFamily {
			if !s.extensionTaskAllowed(w, r, list[0].Todo, sessions) {
				return
			}
		} else if !s.extensionTodoAllowed(ctx, w, id, &list[0].Todo, sessionsReadMap(sessions)) {
			return
		}
	}
	page, more, ok := rounds.Page(d.Rounds, q.Get("before"), rounds.Limit(q.Get("limit")))
	if !ok {
		apierr.WriteCode(w, http.StatusConflict, "round_not_found", i18n.Err("assistant-todos.round_not_found"))
		return
	}
	// Both envelopes are the same {rounds,more} JSON; the named type matches the route family so the contract stays
	// strongly typed at each edge.
	if taskFamily {
		apierr.WriteJSON(w, assistantwire.TaskRounds{Rounds: page, More: more})
		return
	}
	apierr.WriteJSON(w, assistantwire.TodoTimeline{Rounds: page, More: more})
}

// supervisorOf is the conversation that follows to-do t up ("" none).
func supervisorOf(t Todo) string {
	if t.Supervision == nil {
		return ""
	}
	return t.Supervision.Supervisor
}

// conversationSpace is the space of the conversation a to-do names, id ("" the assistant's own, as for no
// conversation), and whether it could be told, as conversationSpaces tells it.
func (s *Service) conversationSpace(ctx context.Context, id string) (string, bool) {
	t := s.conversationSpaces(ctx, []string{id})[id]
	return t.space, t.known
}

// leaderSpaces returns every space a task leader agent machine/sid keeps a directory in (identity.SpaceAt: a subfolder
// counts, this only hides), and whether it could be told: a link outside any track is ""; with no directory link, as
// its computer lists it (runSpace). Every link counts: one hidden space hides the ref however another reads (#35958);
// the slice is always non-empty, and [0] is the deterministic representative for single-space consumers.
func (s *Service) leaderSpaces(ctx context.Context, machine, sid string) ([]string, bool) {
	s.todos.mu.RLock()
	var cwd []string
	kept := false
	for _, t := range s.todos.todos {
		for _, a := range t.Agents {
			if a.MachineID == machine && a.SessionID == sid && a.Cwd != "" {
				kept = true
				if sp := identity.SpaceAt(a.Cwd); sp != "" {
					cwd = append(cwd, sp)
				}
			}
		}
	}
	s.todos.mu.RUnlock()
	return spacework.LeaderSpaces(cwd, kept, func() (string, bool, error) {
		list, err := s.todoRunSessions(ctx, machine, map[string]bool{sid: true})
		if err != nil {
			return "", false, err
		}
		sp, found := spacework.RunSessionSpace(list, sid)
		return sp, found, nil
	})
}

// todoItemDetail is what GET /api/v1/todos/{id} answers beside to-do t's row raw, whose active runs' sessions are
// sessions (assistantwire.TodoItemDetail): the rounds the paper shows (history.Latest), how many there are in all, its
// results and what changed since the owner looked; for an extension (ext) as todoTimelineOf reads it. Nothing when its
// history cannot be read: the row still answers, and the paper draws what it has as from an older manager.
func (s *Service) todoItemDetail(ctx context.Context, t Todo, raw json.RawMessage, sessions []proto.Session, ext bool) assistantwire.TodoItemDetail {
	d, err := s.todoTimelineOf(ctx, raw, sessions, ext)
	if err != nil {
		s.logf("todo %s: timeline: %v", t.ID, err)
		return assistantwire.TodoItemDetail{}
	}
	return history.ItemDetail(d)
}

// todoTimelineOf works out the timeline of the to-do whose row is raw, as GET /api/v1/todos/{id} lists it (with its
// brief and lineage; its view, when there, is not read), with sessions its active runs' sessions as its view reads them
// (todoFactsOf). For an extension (ext) it leaves out the answered cards; a to-do it is not shown never gets here
// (todoScoped). The row is read from its JSON, as the shared cases give it, so the timeline sees exactly what the apps
// do: an open ask's id is formed from asked_at as listed, as the view forms it. An error when the feed's items about it
// or its decisions cannot be read.
func (s *Service) todoTimelineOf(ctx context.Context, raw json.RawMessage, sessions []proto.Session, ext bool) (timelinewire.Derived, error) {
	d, _, err := s.readTodoHistory(ctx, raw, sessions, ext)
	return d, err
}

func (s *Service) readTodoHistory(ctx context.Context, raw json.RawMessage, sessions []proto.Session, ext bool) (timelinewire.Derived, []db.TodoDecisionRow, error) {
	in := timelinewire.Input{Sessions: sessions, Loc: s.location(ctx)}
	if err := json.Unmarshal(raw, &in.Todo); err != nil {
		return timelinewire.Derived{}, nil, err
	}
	if in.Todo.Brief != nil && len(in.Todo.Brief.Log) > 0 {
		var meta struct {
			Brief *struct {
				Log []struct {
					TitleFrom string `json:"title_from,omitempty"`
					TitleTo   string `json:"title_to,omitempty"`
				} `json:"log"`
			} `json:"brief"`
		}
		if json.Unmarshal(raw, &meta) == nil && meta.Brief != nil {
			for i := 0; i < len(in.Todo.Brief.Log) && i < len(meta.Brief.Log); i++ {
				m := meta.Brief.Log[i]
				if m.TitleFrom != "" && m.TitleTo != "" {
					rename := m.TitleFrom + " -> " + m.TitleTo
					if in.Todo.Brief.Log[i].Change != "" {
						in.Todo.Brief.Log[i].Change += " (" + rename + ")"
					} else {
						in.Todo.Brief.Log[i].Change = rename
					}
				}
			}
		}
	}
	var err error
	if in.Feed, err = s.todoFeed(ctx, in.Todo.ID, ext); err != nil {
		return timelinewire.Derived{}, nil, err
	}
	var decisions []db.TodoDecisionRow
	if st := s.todoDB(); st != nil {
		if decisions, err = st.ListTodoDecisions(ctx, in.Todo.ID, true); err != nil {
			return timelinewire.Derived{}, nil, err
		}
	}
	in.Decisions = todoTimelineDecisions(decisions)
	in.Machines = s.todoMachineNames(ctx, in.Feed)
	if len(in.Feed) < todoTimelineFeedCap {
		return history.Derive(in), decisions, nil
	}
	return history.Window(in), decisions, nil
}

// todoFeed are the feed's items about to-do id of the kinds the timeline reads, in every conversation (the origin's,
// a supervisor's, "" for a hand-written to-do's relays), the newest todoTimelineFeedCap of them, newest first: from
// the store (FeedByRef), else from memory. For an extension (ext) without the answered cards.
func (s *Service) todoFeed(ctx context.Context, id string, ext bool) ([]timelinewire.FeedItem, error) {
	kinds := timelinewire.FeedKinds()
	if ext {
		kinds = slices.DeleteFunc(kinds, func(k string) bool { return k == feedAnswered })
	}
	var items []FeedItem
	if st := s.store(); st != nil {
		rows, err := st.FeedByRef(ctx, id, kinds, todoTimelineFeedCap)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			items = append(items, FeedItem{ID: r.ID, Conversation: r.Conversation, At: r.At, Kind: r.Kind, Ref: cmp.Or(r.Ref, id), Body: r.Body})
		}
	} else {
		s.tasks.mu.Lock()
		for _, list := range s.tasks.feed {
			for _, it := range list {
				if it.Ref == id && slices.Contains(kinds, it.Kind) {
					items = append(items, it)
				}
			}
		}
		s.tasks.mu.Unlock()
		slices.SortFunc(items, func(a, b FeedItem) int { return cmp.Or(b.At.Compare(a.At), strings.Compare(b.ID, a.ID)) })
		items = items[:min(len(items), todoTimelineFeedCap)]
	}
	out := make([]timelinewire.FeedItem, 0, len(items))
	for _, it := range items {
		if readTaskNotice(it).Kind != feedNotice {
			out = append(out, timelinewire.FeedItem{ID: it.ID, At: it.At, Kind: it.Kind, Body: it.Body})
		}
	}
	return out, nil
}

// todoTimelineDecisions adapts the stored decision history to the conversation rounds.
func todoTimelineDecisions(rows []db.TodoDecisionRow) []timelinewire.Decision {
	out := make([]timelinewire.Decision, len(rows))
	for i, d := range rows {
		out[i] = timelinewire.Decision{ID: d.ID, Question: d.Question, Choice: d.Choice, Reason: d.Reason, Source: d.Source, SourceMachine: d.SourceMachine, SourceSession: d.SourceSession, SourceMessage: d.SourceMessage, SupersededBy: d.SupersededBy, CreatedAt: d.CreatedAt}
	}
	return out
}

// todoMachineNames are the computers' names by id, which a run's receipt written before #10465 names its computer by
// (as the hub names it, finishTurn); nil when every turn's receipt in feed names its run, as the timeline reads it
// (both ids), so only an older history needs them. From the fleet this process carries, else asked of the hub.
func (s *Service) todoMachineNames(ctx context.Context, feed []timelinewire.FeedItem) map[string]string {
	older := slices.ContainsFunc(feed, func(f timelinewire.FeedItem) bool {
		var b struct {
			State     string `json:"state"`
			MachineID string `json:"machine_id"`
			SessionID string `json:"session_id"`
		}
		return f.Kind == feedReceipt && json.Unmarshal(f.Body, &b) == nil && b.State != "failed" &&
			(b.MachineID == "" || b.SessionID == "")
	})
	if !older {
		return nil
	}
	names := map[string]string{}
	if s.fleetOn() {
		for _, m := range s.strictFleetMachines() {
			names[m.ID] = m.Name
		}
		return names
	}
	for _, d := range s.devices(ctx) {
		names[d.ID] = d.Name
	}
	return names
}
