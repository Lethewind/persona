package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/overviewdigest"
	"github.com/nwverse/persona/server/internal/assistant/reconcile"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistant/traytell"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The To-dos view on the wire (#10226, docs/assistant/todo-status-sop.md "The hub's view"): every row of
// GET /api/v1/todos carries its view and the list its counts, GET /api/v1/todos/{id} answers one row the same way, and
// GET /api/v1/todos/places the sidebar's places. Each read works the view out once, over the whole list, through the
// adapter (todo_projection.go). A single item's read uses the same placement and its indexed neighborhood.
// Rank orders rows within a list. Every time in a view is absolute, so the same state gives
// the same bytes and the list's ETag (#9590) holds while nothing changes. The manager names CapabilityTodoView and
// CapabilityTodoPlaces in its hello; the hub adds the counts and places of several managers up.

// todosList is GET /api/v1/todos's answer: the rows, each with its view, the list's counts, optional todos_v2 shared
// blockers and board projection, and the cursor for closed rows beyond the bounded default window.
type todosList struct {
	assistantwire.TodoReadMetadata
	assistantwire.TodoBoardRead
	assistantwire.TodoClosedWindow
	Todos  []listedTodo             `json:"todos"`
	Counts assistantwire.TodoCounts `json:"counts"`
	// TodoWriteSeq is the write high-water mark this list was read at; clients use it before calling a missing task gone.
	TodoWriteSeq uint64 `json:"todo_write_seq,omitempty"`
	// Partial: an extension's list left out a to-do it cannot be told about yet (todoUntold), which is not one that
	// was deleted: read the list again later (#12216). Never on a device's list.
	Partial bool `json:"partial,omitempty"`
}

// listedTodos are the to-dos as GET /api/v1/todos lists them, newest created first: each formatted, with its decision
// review, its ask while one waits (todo_ask.go) and, while open and nobody works on it, why (tasks_orphan.go); with
// briefs also what was asked and who carried it (task_brief.go), which the view does not read. Without views: viewed
// adds them. An error when the to-dos or their decision reviews cannot be read.
func (s *Service) listedTodos(ctx context.Context, briefs bool) ([]listedTodo, error) {
	return s.listedTodosOf(ctx, briefs, nil)
}

// listedTodosOf is listedTodos of the to-dos whose ids are in ids alone; nil is every to-do.
func (s *Service) listedTodosOf(ctx context.Context, briefs bool, ids map[string]bool) ([]listedTodo, error) {
	return s.collectTodoRows(ctx, briefs, ids, s.location(ctx))
}

func (s *Service) collectTodoRows(ctx context.Context, briefs bool, ids map[string]bool, loc *time.Location) ([]listedTodo, error) {
	return s.collectTodoReadRows(ctx, briefs, true, ids, loc)
}

func (s *Service) collectTodoReadRows(ctx context.Context, briefs, resultReports bool, ids map[string]bool, loc *time.Location) ([]listedTodo, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return nil, err
	}
	list, err := projectBookRows(ctx, &s.todos, ids, nil, func(t Todo) listedTodo {
		return listedTodo{Todo: formatOwnedTodo(t), hasChildren: len(s.todos.childrenByTodo[t.ID]) > 0}
	})
	if err != nil {
		return nil, err
	}
	return s.hydrateTodoReadRows(ctx, list, briefs, resultReports, ids, loc)
}

func (s *Service) hydrateTodoReadRows(ctx context.Context, list []listedTodo, briefs, resultReports bool, ids map[string]bool, loc *time.Location) ([]listedTodo, error) {
	asks := s.todoAsksInZone(ctx, loc, ids) // once the todos are let go: it reads them itself
	observeTodoListInput(ctx, asks, func(ctx context.Context) map[string]todoAsk {
		return s.todoAsksInZone(ctx, loc, ids)
	})
	for i := range list {
		if a, ok := asks[list[i].ID]; ok {
			list[i].Ask = &a
		}
	}
	if err := s.listDecisionReviews(ctx, list); err != nil {
		return nil, err
	}
	if reader, ok := s.store().(overviewdigest.LifecycleReader); ok {
		sinks := make(map[string]overviewdigest.LifecycleSink, len(list))
		for i := range list {
			sinks[list[i].ID] = &list[i].TodoLifecycle
		}
		overviewdigest.ApplyLifecycleRows(ctx, reader, sinks)
	}
	var links briefLinks
	if briefs {
		links = s.briefLinksNow() // every lineage below is read from these, not from all the links each time
		var err error
		links.batch, err = links.history.Batch(ctx, &s.tbriefs.mu, links.hot, links.Of, ids)
		if err != nil {
			return nil, err
		}
	}
	// The request-gated pieces' plans are read in one batch before the row pass, so a list never makes one plan query
	// per piece. Storeless, each id still reads the in-memory plan; a missing plan maps to nil, as loadPlan's
	// errPlanNotFound did, and another read error keeps failing the whole list.
	plans, err := s.planMapForPieces(ctx, list)
	if err != nil {
		return nil, err
	}
	_, cacheBuild := todolist.InputsFromContext(ctx)
	var reportIDs []string
	var reports []*taskResultReport
	for i := range list {
		piece := &list[i]
		if resultReports {
			piece.ResultReport = s.taskResultReport(ctx, piece.Todo)
			if cacheBuild && piece.DoneAt == nil && piece.Supervision != nil && piece.Origin != "" {
				reportIDs = append(reportIDs, piece.ID)
				reports = append(reports, piece.ResultReport)
			}
		}
		if piece.PartOf != "" {
			if root, ok := s.todoNow(piece.PartOf); ok && root.RequireAcceptedAfter {
				task := PlanTask{TodoID: piece.ID, RequestGate: root.ID}
				if piece.PlanID != "" {
					plan := plans[piece.PlanID]
					piece.cachedPlan, piece.cachedPlanKnown = plan, true
					// Every plan id below was read in the batch; no entry is the not-found case the per-row load had.
					if plan != nil && plan.State == planStarted {
						for _, pt := range plan.Tasks {
							if pt.TodoID == piece.ID && pt.RequestGate == root.ID && pt.OwnerStarted {
								task.After = pt.After
								break
							}
						}
					}
				}
				blockers := s.requestBlockers(ctx, task)
				// An empty array tells clients this piece passed the manager's gate.
				piece.PrerequisiteBlockers = append([]string{}, blockers...)
			}
		}
		if briefs {
			list[i].Todo = s.withBriefFrom(list[i].Todo, links)
		}
		if a := piece.Ask; a != nil {
			a.Card = projection.DecisionCardWithDirection(projectionFacts(*piece, nil, loc), len(a.Questions) > 0, func(id string) bool { return s.supervisionRoleOf(ctx, id).IsLeader() })
		}
		if o, ok := s.orphanOf(list[i].ID); ok && list[i].DoneAt == nil {
			list[i].Orphaned = &o
		}
	}
	if len(reportIDs) != 0 {
		observeTodoListInput(ctx, reports, func(ctx context.Context) []*taskResultReport {
			current := make([]*taskResultReport, 0, len(reportIDs))
			for _, id := range reportIDs {
				row, _ := s.todoNow(id)
				current = append(current, s.taskResultReport(ctx, row))
			}
			return current
		})
	}
	// Newest first; equal times by id, so unchanged state is the same bytes whatever order the map gave (the ETag).
	slices.SortFunc(list, func(a, b listedTodo) int {
		return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), strings.Compare(a.ID, b.ID))
	})
	// The collaboration-role projection is one book read and at most one batch row read (zero while its Labs switch is
	// off) and never one request per row.
	s.hydrateTodoRolePipelines(ctx, list)
	return list, nil
}

// taskPlanMap answers every named id, nil when absent, using the process generation cache; values are read-only.
// Storeless plans come from memory. An error other than errPlanNotFound fails the read, as the per-row loadPlan did.
func (s *Service) taskPlanMap(ctx context.Context, ids []string) (map[string]*TaskPlan, error) {
	return traytell.Map(ctx, &s.tasks.mu, ids, func(ctx context.Context, missing []string) (map[string]*TaskPlan, error) {
		plans := make(map[string]*TaskPlan, len(missing))
		st := s.store()
		if st == nil {
			for _, id := range missing {
				plan, err := s.loadPlan(ctx, id)
				if err != nil && !errors.Is(err, errPlanNotFound) {
					return nil, err
				}
				plans[id] = plan
			}
			return plans, nil
		}
		rows, err := st.TaskPlansByID(ctx, missing)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			plans[row.ID] = planFromRow(row)
		}
		for _, id := range missing {
			if _, ok := plans[id]; !ok {
				plans[id] = nil
			}
		}
		return plans, nil
	})
}

// planMapForPieces reads in one batch the plans the request-gated pieces of list name (a piece whose root carries
// RequireAcceptedAfter). It answers every named id, with nil for a plan that does not exist: the same distinction the
// row pass used to get per id from loadPlan, whose errPlanNotFound read as nil and any other error failed the list.
// Storeless, the plans still live in memory and each id is read there.
func (s *Service) planMapForPieces(ctx context.Context, list []listedTodo) (map[string]*TaskPlan, error) {
	ids := make([]string, 0)
	known := make(map[string]bool)
	for i := range list {
		piece := &list[i]
		if piece.PlanID == "" || piece.PartOf == "" || known[piece.PlanID] {
			continue
		}
		root, ok := s.todoNow(piece.PartOf)
		if !ok || !root.RequireAcceptedAfter {
			continue
		}
		known[piece.PlanID] = true
		ids = append(ids, piece.PlanID)
	}
	return s.taskPlanMap(ctx, ids)
}

// viewed gives every row of list its view at now and answers the list's projection.
func (s *Service) viewed(ctx context.Context, list []listedTodo, now time.Time) todoProjection {
	cfg, _ := s.settingsLastGood(ctx)
	return s.viewedWithSettings(ctx, list, now, cfg)
}

func (s *Service) viewedWithSettings(ctx context.Context, list []listedTodo, now time.Time, cfg Settings) todoProjection {
	p := s.projectTodoRows(ctx, list, now, nil, cfg, false)
	applyTodoProjection(list, p)
	return p
}

func applyTodoProjection(list []listedTodo, p todoProjection) {
	if p.err != nil {
		return
	}
	for i := range list {
		list[i].View = &p.views[i]
		list[i].Wait = p.waits[i]
		list[i].stateSection = p.sections[i]
		list[i].PrimaryWait = p.primaryWaits[i]
		if p.tasks != nil {
			list[i].taskSummary = &p.tasks[i].summary
		}
	}
}

func (s *Service) todosViewed(ctx context.Context, briefs bool) ([]listedTodo, todoProjection, error) {
	snapshot, err := s.readTodoList(ctx, briefs)
	return snapshot.rows, snapshot.projection, err
}

type todoListSnapshot struct {
	rows       []listedTodo
	projection todoProjection
	settings   Settings
}

func (s *Service) todoListSettings(ctx context.Context) Settings {
	cfg, _ := s.settingsLastGood(ctx)
	observeTodoListInput(ctx, cfg, func(ctx context.Context) Settings {
		current, _ := s.settingsLastGood(ctx)
		return current
	})
	return cfg
}

// readTodoList collects and projects every to-do with one settings snapshot. Keep those settings with the rows for
// the board and revision. What each row is filed under is held against what the apps were told (todoViewsSeen).
func (s *Service) readTodoList(ctx context.Context, briefs bool) (todoListSnapshot, error) {
	gen := s.todoViewGen() // before the to-dos are read: a push from then on makes these views old
	cfg := s.todoListSettings(ctx)
	list, err := s.collectTodoRows(ctx, briefs, nil, zoneOf(cfg.Timezone))
	if err != nil {
		return todoListSnapshot{}, err
	}
	s.populateTodoEffectiveDirections(list, s.todoDirectionLabels(ctx, cfg)) // keep todoViewsSeen fingerprints equal to the Core list
	p := s.viewedWithSettings(ctx, list, s.todoViewNow(), cfg)
	if p.err != nil {
		return todoListSnapshot{}, p.err
	}
	if s.todoViewsSeen(gen, p, nil) {
		s.todoViewDiffers()
	}
	s.todosCounted(gen, p, list) // the counts view's to-dos and the trays' rows (counts_view.go)
	return todoListSnapshot{rows: list, projection: p, settings: cfg}, nil
}

// todoItem is GET /api/v1/todos/{id}'s answer: the to-do's row, and beside it the paper's rounds, results and recap
// (todo_timeline.go, #10465), plus the latest auditable context handoff when present (#12980).
type todoItem struct {
	Todo json.RawMessage `json:"todo"`
	assistantwire.TodoReconcileDetail
	Handoff *TodoContextHandoff `json:"handoff,omitempty"`
}

// viewedTodo is to-do id as GET /api/v1/todos/{id} answers it: its row as the list has it, with its view and its
// brief; false when there is none.
func (s *Service) viewedTodo(ctx context.Context, id string) (listedTodo, bool, error) {
	t, _, found, err := s.viewedTodoRuns(ctx, id, false, true)
	return t, found, err
}

// viewedTodoRuns is viewedTodo with the sessions of the to-do's active runs as its view read them (todoFactsOf),
// which its timeline reads rather than ask the computers again (todo_timeline.go).
func (s *Service) viewedTodoRuns(ctx context.Context, id string, extension, legacy bool) (listedTodo, []proto.Session, bool, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return listedTodo{}, nil, false, err
	}
	cfg, _ := s.settingsLastGood(ctx)
	// Always build the direction neighborhood: the Core task detail projects effective_direction_* too.
	ids, hierarchy := s.todoDetailNeighborhood(id, true)
	if ids == nil {
		return listedTodo{}, nil, false, nil
	}
	list, err := s.collectTodoRows(ctx, false, ids, zoneOf(cfg.Timezone))
	if err != nil {
		return listedTodo{}, nil, false, err
	}
	i := slices.IndexFunc(list, func(t listedTodo) bool { return t.ID == id })
	if i == -1 {
		return listedTodo{}, nil, false, nil
	}
	p := s.projectTodoReads(ctx, list, s.todoViewNow(), s.todoSupersededFor(list, s.todoViewNow()), cfg, true, legacy)
	if p.err != nil {
		return listedTodo{}, nil, false, p.err
	}
	applyTodoProjection(list, p)
	t := list[i]
	t.View.Rank = 0 // A detail response is a one-item list for ordering purposes.
	if hierarchy != nil {
		if extension {
			// Direction and parent labels use only visible hierarchy rows.
			visible, _, err := s.extensionRows(ctx, hierarchy, p)
			if err != nil {
				return listedTodo{}, nil, false, err
			}
			hierarchy = visible
		} else {
			populateTodoParentTitles(hierarchy)
		}
		s.populateTodoEffectiveDirections(hierarchy, s.todoDirectionLabels(ctx, cfg))
		if j := slices.IndexFunc(hierarchy, func(t listedTodo) bool { return t.ID == id }); j >= 0 {
			row := hierarchy[j]
			t.ParentTitle = row.ParentTitle
			t.EffectiveDirectionID, t.EffectiveDirectionName = row.EffectiveDirectionID, row.EffectiveDirectionName
		}
	}
	t.Todo = s.withBrief(t.Todo)
	if extension {
		t.DecisionLater = nil
		if t.Ask != nil { // web-only home hint: never hand the owner's session id to an extension token
			ask := *t.Ask
			ask.AskConversation = ""
			t.Ask = &ask
		}
	}
	return t, p.facts[i].Sessions, true, nil
}

// todoDetailNeighborhood looks up the target and direct hierarchy. Sibling metadata participates only in
// legacy umbrella direction inheritance. The siblings' execution facts and sessions are never projected.
func (s *Service) todoDetailNeighborhood(id string, directions bool) (map[string]bool, []listedTodo) {
	b := &s.todos
	b.mu.RLock()
	defer b.mu.RUnlock()
	t := b.todos[id]
	if t == nil {
		return nil, nil
	}
	ids := b.todoNeighborIDsLocked(t)
	if !directions {
		return ids, nil
	}
	hierarchy := make([]listedTodo, 0, len(ids))
	for member := range ids {
		hierarchy = append(hierarchy, listedTodo{Todo: copyTodoLocked(b.todos[member])})
	}
	if !t.directionStored && t.DirectionID == "" {
		for sibling := range b.childrenByTodo[t.PartOf] {
			if !ids[sibling] {
				hierarchy = append(hierarchy, listedTodo{Todo: copyTodoLocked(b.todos[sibling])})
			}
		}
	}
	return ids, hierarchy
}

func (s *Service) todoViewRoutes() {
	s.todoDeliverableRoutes()
	s.todoJourneyRoutes()
	s.todoReconcileRoutes()
	// GET /api/v1/todos/{id}: one to-do as GET /api/v1/todos lists it, its view included, and what the paper shows of
	// its history (todoItemDetail; an extension's token as todoTimelineOf reads it) → {"todo": row, "rounds",
	// "rounds_total", "recap"?, "results"?}; an unknown id 404 todo_not_found, as is one an extension is not shown
	// (todoScoped).
	s.handle("GET /api/v1/todos/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !s.todosReadable(r.Context(), w) {
			return
		}
		s.todos.mu.RLock()
		_, known := s.todos.todos[id]
		s.todos.mu.RUnlock()
		if !known {
			apierr.WriteCode(w, http.StatusNotFound, "todo_not_found", i18n.Err("assistant-todos.not_found"))
			return
		}
		if f := s.todoItemCopyHook; f != nil {
			f(id)
		}
		ext := r.Header.Get(RoleHeader) == roleExtension
		t, sessions, found, err := s.viewedTodoRuns(r.Context(), id, ext, true)
		switch {
		case err != nil:
			apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
		case !found: // deleted meanwhile
			apierr.WriteCode(w, http.StatusNotFound, "todo_not_found", i18n.Err("assistant-todos.not_found"))
		default:
			if fullRole(r) {
				s.decorateTodoCategory(r.Context(), &t.Todo)
			}
			raw, err := json.Marshal(t)
			if err != nil {
				apierr.Write(w, http.StatusInternalServerError, err)
				return
			}
			// Its runs' sessions as its view read them: the timeline asks no computer again.
			item := todoItem{Todo: raw, TodoReconcileDetail: assistantwire.TodoReconcileDetail{TodoItemDetail: s.todoItemDetail(r.Context(), t.Todo, raw, sessions, ext)}}
			if ext && !s.extensionTodoAllowed(r.Context(), w, id, &t.Todo, sessionsReadMap(sessions)) {
				return
			}
			if !ext {
				item.Handoff = s.latestTodoContextHandoff(r.Context(), t.ID)
			}
			if fullRole(r) {
				store, _ := s.store().(reconcile.Store)
				proposals, proposalErr := reconcile.ListProposals(r.Context(), store, t.ID)
				if proposalErr != nil {
					s.logf("todo %s: reconcile proposals: %v", t.ID, proposalErr)
				} else {
					item.ReconcileProposals = proposals
					web := s.webBase(r.Context())
					for i := range item.ReconcileProposals {
						item.ReconcileProposals[i].DeepLink = todoLink(web, string(proposals[i].TodoID))
					}
				}
			}
			apierr.WriteJSON(w, item)
		}
	})
	// GET /api/v1/todos/places: the To-dos sidebar's places with the list's counts (assistantwire.TodoPlaces).
	taskRoutesOf(s).HandleWorkspaceWave0("GET /api/v1/todos/places", func(w http.ResponseWriter, r *http.Request) {
		_, p, err := s.todosViewed(r.Context(), false)
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
			return
		}
		apierr.WriteJSON(w, s.todoPlaces(r.Context(), p))
	})
}

func (s *Service) todoReconcileRoutes() {
	record := func(ctx context.Context, decision db.TodoDecisionRow) error {
		todoStore, _ := s.store().(todoStore)
		if todoStore == nil {
			return errNoDecisionStore
		}
		_, err := s.saveTodoDecision(ctx, todoStore, decision)
		return err
	}
	reconcile.RegisterRoutes(taskRoutesOf(s).HandleWave0, s.reconciler(), fullRole, record, s.ownerDoneTodo)
}

// overviewDigestRoutes registers the Overview's manager-owned read pair. Scoring/clustering and
// attention aggregation stay in their application packages; this root seam supplies the digest's
// hydrated input and the shared store/clock accessors. overviewdigest.Register owns both wire-route
// registrations, so the hub standard-relays them and the assistant root does not grow.
func (s *Service) overviewDigestRoutes() {
	overviewdigest.Register(s, s.handle, func() any { return s.store() }, s.todoViewNow)
}

// OverviewDigestInput implements overviewdigest.Source over the same hydrated read as GET /api/v1/todos.
func (s *Service) OverviewDigestInput(ctx context.Context) (assistantwire.OverviewDigestInput, error) {
	snap, err := s.readTodoList(ctx, false)
	if err != nil {
		return assistantwire.OverviewDigestInput{}, err
	}
	rows := snap.rows
	s.decorateTodoCategories(ctx, rows)
	categoryNames := map[string]string{}
	if cats, err := s.readTodoCategorySettings(ctx); err == nil {
		for _, c := range cats.Categories {
			categoryNames[string(c.ID)] = c.Name
		}
	}
	in := assistantwire.OverviewDigestInput{
		Now:            s.todoViewNow().UTC(),
		CategoryNames:  categoryNames,
		DirectionNames: s.todoDirectionLabels(ctx, snap.settings),
		Items:          make([]assistantwire.OverviewDigestItem, 0, len(rows)),
	}
	for i := range rows {
		t := &rows[i]
		section, _ := classifyBoardSection(*t)
		item := assistantwire.OverviewDigestItem{
			ID:             assistantwire.OverviewDigestID(t.ID),
			Kind:           overviewdigest.KindForID(t.ID, t.Ask != nil),
			Title:          t.Title,
			Open:           t.DoneAt == nil,
			BoardBucket:    string(section),
			CategoryID:     t.TodoCategoryAssignment.CategoryID,
			DirectionID:    wireids.ConversationID(t.EffectiveDirectionID),
			Project:        strings.TrimSpace(t.Project),
			CreatedAt:      t.CreatedAt,
			Priority:       t.Priority,
			DueAt:          overviewdigest.TimeValue(t.DueAt),
			RemindAt:       overviewdigest.TimeValue(t.RemindAt),
			PartOf:         strings.TrimSpace(t.PartOf),
			After:          slices.Clone(t.After),
			ConversationID: wireids.ConversationID(t.ConversationID),
			Origin:         t.Origin, MergedInto: assistantwire.OverviewDigestID(t.MergedInto), ReopenedAt: overviewdigest.TimeValue(t.ReopenedAt),
		}
		item.LifecycleState, item.ExpiresAt, item.ReviewAt = assistantwire.OverviewLifecycleState(t.LifecycleState), t.ExpiresAt, t.ReviewAt
		if t.Ask != nil {
			overviewdigest.ApplyAskHydration(&item, t.ID, t.Ask.TodoDecisionAsk)
		} else if strings.HasPrefix(t.ID, "todo_od_") && s.outsideBackingPending(t.ID) {
			// An outside decision's backing to-do may not carry the hydrated ask in this read; the accept book
			// is the durable pending truth.
			item.AskWaiting = true
			item.WaitingKind = assistantwire.OverviewDigestWaitDecision
			item.Kind = assistantwire.OverviewDigestKindDecision
		}
		in.Items = append(in.Items, item)
	}
	for _, task := range s.schedule().TasksView(ctx, nil) {
		in.Tasks = append(in.Tasks, assistantwire.OverviewDigestTask{
			ID:                  assistantwire.OverviewDigestID(task.ID),
			Title:               task.Title,
			Enabled:             task.Enabled,
			DeterministicFails:  task.DeterministicFails,
			FailureBackoffUntil: task.FailureBackoffUntil,
			NextRun:             task.NextRun,
		})
	}
	return in, nil
}
