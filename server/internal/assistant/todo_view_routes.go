package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/overviewdigest"
	"github.com/nwverse/persona/server/internal/assistant/overviewoutline"
	"github.com/nwverse/persona/server/internal/assistant/reconcile"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/telemetry"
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
	rows, err := s.listedTodosOf(ctx, briefs, nil)
	if err == nil {
		err = s.hydrateTodoRolePipelines(ctx, rows)
	}
	return rows, err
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
	records.ExtraSteps(list, func(t listedTodo) string { return t.PartOf }, func(t listedTodo) string { return t.ID }, func(t *listedTodo) { t.hasChildren = true })
	return s.hydrateTodoReadRows(ctx, list, briefs, resultReports, true, ids, loc)
}

func fillHistoricalTodo(r *listedTodo, t *Todo) bool {
	if t.StateRevision != r.StateRevision || !records.SameStoredTime(t.UpdatedAt, r.UpdatedAt) || r.Historical != nil && t.Historical.Link.BriefID != r.Historical.Link.BriefID {
		return false
	}
	full := formatOwnedTodo(copyTodoLocked(t))
	r.Notes, r.Supervision, r.CancelledReason = full.Notes, full.Supervision, full.CancelledReason
	if b := t.Historical.Brief; b != nil {
		v := b.View()
		r.Brief = &v
		r.Todo = withoutRequestEcho(r.Todo, v)
	}
	return true
}

func historicalRows(rows []listedTodo) map[string]Todo {
	out := map[string]Todo{}
	for _, r := range rows {
		if r.Historical != nil {
			r.Agents = r.Historical.Agents
			out[r.ID] = r.Todo
		}
	}
	return out
}

func (piece *listedTodo) needsPiecePrerequisites() bool {
	return piece.PartOf != "" && !(piece.Historical != nil && piece.ClosedForGood())
}

func (s *Service) hydrateTodoReadRows(ctx context.Context, list []listedTodo, briefs, resultReports, lifecycle bool, ids map[string]bool, loc *time.Location) ([]listedTodo, error) {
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
	hydrateTodoFreshness(ctx, cond(lifecycle, s.store(), nil), list, ids, s.viewBook.Now())
	var links briefLinks
	var history map[string]Todo
	if briefs {
		history = historicalRows(list)
		links = s.briefLinksWith(history) // every lineage below is read from these, not from all the links each time
		var err error
		links.batch, err = s.tbriefs.Batch(ctx, s, links.Of(), ids)
		if err != nil {
			return nil, err
		}
	}
	// The request-gated pieces' plans are read in one batch before the row pass, so a list never makes one plan query
	// per piece. Storeless, each id still reads the in-memory plan; a missing plan maps to nil, as loadPlan's
	// errPlanNotFound did, and another read error keeps failing the whole list.
	var plans map[string]*TaskPlan
	var saved taskapp.SavedPrerequisites
	if slices.ContainsFunc(list, func(r listedTodo) bool { return r.needsPiecePrerequisites() }) {
		if history == nil {
			history = historicalRows(list)
		}
		var err error
		if plans, err = s.planMapForPieces(ctx, list, history); err != nil {
			return nil, err
		}
		saved = taskapp.ReadPrerequisites(ctx, s.todoBlockerDB(), len(list), func(i int) (string, bool) {
			return list[i].ID, list[i].needsPiecePrerequisites() && (history[list[i].PartOf].RequireAcceptedAfter || s.hasRequestGate(list[i].PartOf))
		})
	}
	_, cacheBuild := todolist.InputsFromContext(ctx)
	var reportIDs []string
	var reports []*assistantwire.TaskResultReport
	for i := range list {
		piece := &list[i]
		if resultReports {
			piece.ResultReport = s.taskResultReport(ctx, piece.Todo)
			if cacheBuild && piece.DoneAt == nil && piece.Supervision != nil && piece.Origin != "" {
				reportIDs = append(reportIDs, piece.ID)
				reports = append(reports, piece.ResultReport)
			}
		}
		if piece.needsPiecePrerequisites() {
			if root, ok := s.listParent(piece.PartOf, history); ok && root.RequireAcceptedAfter {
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
				// An empty array tells clients this piece passed the manager's gate.
				piece.PrerequisiteBlockers = append([]string{}, s.requestBlockersOf(ctx, task, saved)...)
			}
		}
		if briefs {
			list[i].Todo = s.withBriefFrom(list[i].Todo, links)
		}
		if a := piece.Ask; a != nil {
			a.Card = projection.DecisionCardWithDirection(projectionFacts(*piece, nil, loc), len(a.Questions) > 0, func(id string) bool { return s.supervisionRoleOf(ctx, id).IsLeader() })
		}
		if o, ok := s.orphans.Snapshot(list[i].ID); ok && list[i].DoneAt == nil {
			list[i].Orphaned = &o
		}
	}
	if len(reportIDs) != 0 {
		observeTodoListInput(ctx, reports, func(ctx context.Context) []*assistantwire.TaskResultReport {
			current := make([]*assistantwire.TaskResultReport, 0, len(reportIDs))
			for _, id := range reportIDs {
				row, _ := s.todoNow(id)
				current = append(current, s.taskResultReport(ctx, row))
			}
			return current
		})
	}
	// Newest first; equal times by id, so unchanged state is the same bytes whatever order the map gave (the ETag).
	todolist.SortByCreatedDesc(list, func(t *listedTodo) (time.Time, string) { return t.CreatedAt, t.ID })
	return list, nil
}

func (s *Service) listParent(id string, history map[string]Todo) (Todo, bool) {
	if t, ok := history[id]; ok {
		return t, true
	}
	return s.todoNow(id)
}

// planMapForPieces reads in one batch the plans the request-gated pieces of list name (a piece whose root carries
// RequireAcceptedAfter). It answers every named id, with nil for a plan that does not exist: the same distinction the
// row pass used to get per id from loadPlan, whose errPlanNotFound read as nil and any other error failed the list.
// Storeless, the plans still live in memory and each id is read there.
func (s *Service) planMapForPieces(ctx context.Context, list []listedTodo, history map[string]Todo) (map[string]*TaskPlan, error) {
	ids := make([]string, 0)
	known := make(map[string]bool)
	for i := range list {
		piece := &list[i]
		if piece.PlanID == "" || !piece.needsPiecePrerequisites() || known[piece.PlanID] {
			continue
		}
		root, ok := s.listParent(piece.PartOf, history)
		if !ok || !root.RequireAcceptedAfter {
			continue
		}
		known[piece.PlanID] = true
		ids = append(ids, piece.PlanID)
	}
	return s.planReads().byID(ctx, ids)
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
		list[i].StateRevision = max(list[i].StateRevision, p.facts[i].StateRevision)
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
	directions map[string]string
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
	gen, writes, moves := s.viewBook.Gen(), s.revision.Writes(), s.viewBook.Moves()
	cfg := todolist.RunPhase(ctx, telemetry.ListTodos, telemetry.PhaseSettings, s.todoListSettings)
	list, err := todolist.RunPhaseRows(ctx, telemetry.ListTodos, telemetry.PhaseCollect, func(ctx context.Context) ([]listedTodo, error) {
		return s.collectTodoRows(ctx, briefs, nil, cfg.Zone.Location())
	})
	if err != nil {
		return todoListSnapshot{}, err
	}
	pctx, projected := telemetry.ListPhase(ctx, telemetry.ListTodos, telemetry.PhaseProject)
	directions := s.todoDirectionLabels(pctx, cfg)
	observeTodoListInput(ctx, directions, func(ctx context.Context) map[string]string { return s.todoDirectionLabels(ctx, cfg) })
	s.populateTodoEffectiveDirections(list, directions) // keep todoViewsSeen fingerprints equal to the Core list
	p := s.viewedWithSettings(pctx, list, s.viewBook.Now(), cfg)
	projected(len(list))
	if p.err != nil {
		return todoListSnapshot{}, p.err
	}
	if s.todoViewsSeen(gen, writes, p, nil, moves) {
		s.viewBook.Differ(s)
	}
	if p.taskListErr == nil && writes == s.revision.Writes() && gen == s.viewBook.Gen() {
		s.todosCountedWith(gen, writes, p.counts(), p, list, s.viewBook.Now())
	}
	return todoListSnapshot{rows: list, projection: p, settings: cfg, directions: directions}, nil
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
	if err := s.todos.window.Ensure(ctx, id); err != nil {
		return listedTodo{}, nil, false, err
	}
	// Always build the direction neighborhood: the Core task detail projects effective_direction_* too.
	ids, hierarchy := s.todoDetailNeighborhood(id, true)
	if ids == nil {
		return listedTodo{}, nil, false, nil
	}
	list, err := s.collectTodoRows(ctx, false, ids, cfg.Zone.Location())
	if err != nil {
		return listedTodo{}, nil, false, err
	}
	i := slices.IndexFunc(list, func(t listedTodo) bool { return t.ID == id })
	if i == -1 {
		return listedTodo{}, nil, false, nil
	}
	now := s.viewBook.Now()
	p := s.projectTodoReads(ctx, list, now, s.todoSupersededFor(list, now), cfg, true, legacy)
	if p.err != nil {
		return listedTodo{}, nil, false, p.err
	}
	applyTodoProjection(list, p)
	t := list[i]
	t.Todo = s.withBrief(t.Todo)
	t.View.Rank = 0 // A detail response is a one-item list for ordering purposes.
	if hierarchy != nil {
		if extension {
			// Direction and parent labels use only visible hierarchy rows.
			visible, _, err := s.extensionRows(ctx, hierarchy, p)
			if err != nil {
				return listedTodo{}, nil, false, err
			}
			hierarchy = visible
			*t.taskSummary = taskview.ShownTo(true, visible, func(row listedTodo) string { return row.ID })(*t.taskSummary)
			t = t.forExtension()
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
	return t, p.facts[i].Sessions, true, nil
}

// todoDetailNeighborhood looks up the target's subtree and parent. Sibling metadata participates only in
// legacy umbrella direction inheritance. The siblings' execution facts and sessions are never projected.
func (s *Service) todoDetailNeighborhood(id string, directions bool) (map[string]bool, []listedTodo) {
	ids, rows := s.todos.detailNeighborhood(id, directions)
	if ids == nil {
		return nil, nil
	}
	hierarchy := make([]listedTodo, 0, len(rows))
	for _, row := range rows {
		hierarchy = append(hierarchy, listedTodo{Todo: row})
	}
	return ids, hierarchy
}

func (b *todoBook) detailNeighborhood(id string, directions bool) (map[string]bool, []Todo) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.DetailNeighborhood(b.todos, b.childrenByTodo, id, directions)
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
		known := s.todos.knownRow(id)
		if !known {
			apierr.WriteCode(w, http.StatusNotFound, "todo_not_found", i18n.Err("assistant-todos.not_found"))
			return
		}
		if f := s.todoItemCopyHook; f != nil {
			f(id)
		}
		ext := r.Header.Get(RoleHeader) == roleExtension
		t, sessions, found, err := s.viewedTodoRuns(ownerReadCloseCtx(r.Context(), r), id, ext, true)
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
			if ext && !s.extensionTodoAllowed(r.Context(), w, id, &t.Todo, fleetinventory.BySession(sessions)) {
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
	reconcile.RegisterRoutes(taskRoutesOf(s).HandleTask, s.reconciler(), fullRole, record, s.ownerDoneTodo)
}

// overviewDigestRoutes registers the Overview's manager-owned read pair and the outline's routes, and returns the
// outline's automatic extraction (#38708), a kernel module New registers. Scoring, clustering, attention and the
// extraction's state stay in their application packages; this root seam supplies the digest's hydrated input and the
// shared accessors. The packages own their wire-route registrations, so the hub standard-relays them.
func (s *Service) overviewDigestRoutes() *overviewoutline.Trigger {
	overviewdigest.Register(s, s.handle, func() any { return s.store() }, s.viewBook.Now)
	return overviewoutline.Register(s.handle, s, s.viewBook.Now, func(ctx context.Context) string { return answerLanguage(string(s.botLang(ctx))) },
		func(ctx context.Context) map[string]string { return s.todoDirectionLabels(ctx, s.settings(ctx)) }, s.isMain, s.isLeader, s.models().PurposeModel)
}

// OverviewDigestInput implements overviewdigest.Source over the same hydrated read as GET /api/v1/todos.
func (s *Service) OverviewDigestInput(ctx context.Context) (assistantwire.OverviewDigestInput, error) {
	snap, err := s.readTodoList(ctx, false)
	if err != nil {
		return assistantwire.OverviewDigestInput{}, err
	}
	s.decorateTodoCategories(ctx, snap.rows)
	var categoryNames map[string]string
	if cats, err := s.readTodoCategorySettings(ctx); err == nil {
		categoryNames = overviewdigest.DigestCategoryNames(cats.Categories)
	}
	in := assistantwire.OverviewDigestInput{
		Now: s.viewBook.Now().UTC(), CategoryNames: categoryNames,
		DirectionNames: s.todoDirectionLabels(ctx, snap.settings), Items: make([]assistantwire.OverviewDigestItem, 0, len(snap.rows)),
	}
	for i := range snap.rows {
		t := &snap.rows[i]
		section, _ := classifyBoardSection(*t)
		item := assistantwire.OverviewDigestItem{
			ID: assistantwire.OverviewDigestID(t.ID), Kind: overviewdigest.KindForID(t.ID, t.Ask != nil), Title: t.Title, Open: t.DoneAt == nil, Quiet: t.Quiet,
			BoardBucket: string(section), CategoryID: t.TodoCategoryAssignment.CategoryID, DirectionID: wireids.ConversationID(t.EffectiveDirectionID), Project: strings.TrimSpace(t.Project),
			CreatedAt: t.CreatedAt, Priority: t.Priority, DueAt: overviewdigest.TimeValue(t.DueAt), RemindAt: overviewdigest.TimeValue(t.RemindAt),
			PartOf: strings.TrimSpace(t.PartOf), After: slices.Clone(t.After), ConversationID: wireids.ConversationID(t.ConversationID), Origin: t.Origin,
			MergedInto: assistantwire.OverviewDigestID(t.MergedInto), ReopenedAt: overviewdigest.TimeValue(t.ReopenedAt), LifecycleState: assistantwire.OverviewLifecycleState(t.LifecycleState), ExpiresAt: t.ExpiresAt, ReviewAt: t.ReviewAt,
		}
		if t.Ask != nil {
			overviewdigest.ApplyAskHydration(&item, t.ID, t.Ask.TodoDecisionAsk)
			item.SourceCheck = t.Ask.SourceCheck
		}
		var supState, criteria, progressAt = "", []db.TodoCriterion(nil), time.Time{}
		if v := t.Supervision; v != nil {
			supState, criteria = v.State, v.Criteria
			if v.Progress != nil {
				progressAt = v.Progress.At
			}
		}
		dueAutoOnly := t.cachedPlan != nil && slices.ContainsFunc(t.cachedPlan.Tasks, func(pt PlanTask) bool { return pt.TodoID == t.ID && pt.DueSource == dueAuto })
		overviewdigest.ApplyDigestItemHydration(&item, section, t.StartWaiting, t.WaitingKind, supState, t.hasChildren, dueAutoOnly,
			t.Ask != nil, strings.HasPrefix(t.ID, "todo_od_") && s.accept.OutsideWaits(t.ID),
			t.Supervision != nil && t.Supervision.State == todobook.ReviewPending && t.Supervision.Progress != nil && t.Supervision.Progress.Kind == "done", progressAt, criteria, in.Now)
		in.Items = append(in.Items, item)
	}
	in.Tasks = overviewdigest.TasksFrom(s.schedule().TasksView(ctx, nil))
	return in, nil
}
