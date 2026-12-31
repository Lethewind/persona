package assistant

import (
	"cmp"
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/routes"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/telemetry"
)

type taskReadProjection struct {
	historical   bool
	summary      assistantwire.TaskSummary
	view         assistantwire.TodoSummary
	wait         *assistantwire.TodoWait
	nextChangeAt time.Time
	fingerprint  [32]byte
	listed, own  bool // in this list; a concern or a question of the owner's, which a list without owner rows may leave out
}

func (s *Service) taskReadRoutes() {
	routes.Register(s.handle, s.tasksKernelEnabled, s.readTaskList, s.readTaskRevision, s.readTaskDetail, s.readTaskTimeline, s.todoRoundsHandler, s.todoImageHandler(writeTaskNotFound), s.taskItemWindow)
}

func (s *Service) taskItemWindow(next http.HandlerFunc) http.HandlerFunc {
	return routes.ItemWindow(s.todos.window.Pin, s.ensureTodosLoaded, s.todos.window.Ensure, errTodosUnavailable)(next)
}

func (s *Service) tasksKernelEnabled(context.Context) bool { return true }

func (s *Service) taskManagerID() assistantwire.TaskManagerID {
	return assistantwire.TaskManagerID(cmp.Or(s.id, assistantwire.AssistantID))
}

func (s *Service) readTaskListProjection(ctx context.Context, cfg Settings, needHistorical bool) ([]listedTodo, todoProjection, error) {
	rows, err := todolist.RunPhaseRows(ctx, telemetry.ListTasks, telemetry.PhaseCollect, func(ctx context.Context) ([]listedTodo, error) {
		return s.collectTodoReadRows(ctx, false, false, nil, cfg.Zone.Location())
	})
	if err != nil {
		return nil, todoProjection{}, err
	}
	pctx, endProject := telemetry.ListPhase(ctx, telemetry.ListTasks, telemetry.PhaseProject)
	directions := s.todoDirectionLabels(pctx, cfg)
	observeTodoListInput(ctx, directions, func(ctx context.Context) map[string]string { return s.todoDirectionLabels(ctx, cfg) })
	s.observeTodoDirectionAliases(ctx, rows)
	s.populateTodoEffectiveDirections(rows, directions)
	now := s.viewBook.Now()
	p := s.projectTodoReads(pctx, rows, now, s.todoSupersededFor(rows, now), cfg, false, false)
	endProject(len(rows))
	if p.err != nil {
		return nil, todoProjection{}, p.err
	}
	applyTodoProjection(rows, p)
	if needHistorical {
		p.historicalEvidence = historicalRows(rows)
	}
	tasks := rows[:0]
	for i, row := range rows {
		if p.tasks[i].listed {
			tasks = append(tasks, row)
		}
	}
	return tasks, p, nil
}

func taskConversationFields(row listedTodo) (string, string, string, string, string, string, string) {
	return row.ID, row.Origin, row.ConversationID, supervisorOf(row.Todo), row.DirectionID, row.EffectiveDirectionID, row.PartOf
}

func (s *Service) readTaskList(w http.ResponseWriter, r *http.Request) {
	page, ok := routes.ReadListPage(w, r)
	if !ok {
		return
	}
	ctx := routes.ListContext(ownerReadCloseCtx(r.Context(), r), page)
	if !page.NeedsColdDetails() {
		ctx = db.WithTerminalHeaders(ctx)
	}
	ext, full := r.Header.Get(RoleHeader) == roleExtension, fullRole(r)
	var partial bool
	moves := s.viewBook.Moves() // before the kept list is checked: a build is given the runs that the check has read
	source := s.todoListSource(ctx).WithList(telemetry.ListTasks).WithTaskChanges(s.revision.Writes(), moves)
	build := func(ctx context.Context) (routes.ListSnapshot, error) {
		cfg := todolist.RunPhase(ctx, telemetry.ListTasks, telemetry.PhaseSettings, s.todoListSettings)
		gen, writes := s.viewBook.Gen(), s.revision.Writes()
		rows, p, err := s.readTaskListProjection(ctx, cfg, page.Planning())
		if err != nil {
			return routes.ListSnapshot{}, err
		}
		var revision string
		if ext {
			if rows, partial, err = s.extensionRows(ctx, rows, p); err != nil || partial {
				return routes.ListSnapshot{}, err
			}
		} else {
			if s.todoViewsSeen(gen, writes, p, nil, moves) {
				s.viewBook.Differ(s)
			}
			var cacheable bool
			if revision, cacheable = s.taskListRevision(ctx, cfg, p, writes, moves); !cacheable {
				rejectTodoListCache(ctx)
			} else {
				observeTodoListInput(ctx, revision, func(ctx context.Context) string { return s.currentTaskRevision(ctx, cfg, moves) })
			}
		}
		hasCold := s.todos.coldInventory()
		shown, cardCtx := taskview.ShownTo(ext, rows, func(row listedTodo) string { return row.ID }), context.WithoutCancel(ctx)
		var links briefLinks
		if page.Planning() {
			links = s.briefLinksWith(p.historicalEvidence) // Only lineage needs the links. Brief criteria must not change summary progress.
		}
		var related map[string]bool
		if conversation := page.RelatedConversationID(); conversation != "" {
			related = todolist.RelatedConversationIDs(rows, conversation, taskConversationFields)
		}
		return routes.BuildSnapshot(rows, revision, page.NeedsColdDetails() || !hasCold, full, full && page.Cards(),
			func(row listedTodo) bool { return related == nil || related[row.ID] },
			func(row listedTodo) (assistantwire.TaskSummary, string, string) {
				task := *row.taskSummary
				if page.Planning() {
					p := taskview.Planning(row.Notes, row.planningAfter, row.PrerequisiteBlockers, row.RequireAcceptedAfter)
					var ch, cid string
					if row.Thread != nil {
						ch, cid = row.Thread.Channel, row.Thread.ChatID
					}
					taskview.SetPlanningMetadata(p, !row.blockerReadFailed, row.StartError, row.Stage, row.StageKind, row.PRURL, row.DueDate, ch, cid)
					for _, a := range row.Agents {
						p.Agents = append(p.Agents, taskview.PlanningAgent(a.MachineID, a.SessionID, a.Title, a.Cwd, a.LinkedAt, a.ReleasedAt, a.DismissedAt, a.StartError))
					}
					for _, l := range s.lineageOf(row.ID, links.On()[links.Of()[row.ID]], links.cold) {
						p.Lineage = append(p.Lineage, taskview.PlanningLink(l.TodoID, l.Continues, l.SupersededBy))
					}
					task.Planning = p
				}
				return shown(task), row.Title, row.Notes
			}, taskview.Count,
			func(row listedTodo) (any, any) { return s.waitingCard(cardCtx, row) },
		), nil
	}
	s.todoListResponses.taskValidators.ServeTaskList(ctx, w, r, page, full, i18n.From(ctx), &s.todoListResponses.tasks, source,
		func(rctx context.Context) string {
			return s.currentTaskRevision(rctx, todolist.RunPhase(rctx, telemetry.ListTasks, telemetry.PhaseSettings, s.todoListSettings), 0)
		}, build, func(err error) bool { return taskRefusal().Refuse(w, false, partial || err != nil, err) })
}

func (b *todoBook) coldInventory() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.ColdInventory(b.window.Enabled(), b.history.HasCold())
}

// currentTaskRevision is the revision of the task list as last worked out. A change of the runs that waits to be looked at
// (revision.Settle) leaves it unknown, but not for a list built after that change: moves is the view book's count of them before
// anything was read for that list.
func (s *Service) currentTaskRevision(ctx context.Context, cfg Settings, moves uint64) string {
	views, writes, stale := s.viewBook.TaskFingerprintsCtx(ctx, &s.revision, moves)
	return taskview.RevisionSorted(s.revision.Instance(), writes, todoRevisionPrefsOf(cfg), stale, s.todoDirectionLabels(ctx, cfg), views)
}

func (s *Service) taskListRevision(ctx context.Context, cfg Settings, p todoProjection, writes, moves uint64) (string, bool) {
	if p.taskListErr != nil {
		return "", false
	}
	views := taskview.CollectFingerprints(len(p.tasks), func(i int) (bool, [32]byte, assistantwire.TaskSummary) {
		return p.tasks[i].listed || p.tasks[i].own, p.tasks[i].fingerprint, p.tasks[i].summary // as todoViewsSeen: the lists with and without owner rows have one revision
	}, p.historical)
	tag := taskview.Revision(s.revision.Instance(), writes, todoRevisionPrefsOf(cfg), false, s.todoDirectionLabels(ctx, cfg), views)
	return tag, writes == s.revision.Writes() && tag == s.currentTaskRevision(ctx, cfg, moves) && writes == s.revision.Writes()
}

func (s *Service) readTaskRevision(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(RoleHeader) == roleExtension {
		apierr.WriteCode(w, http.StatusConflict, assistantwire.CodeTaskRevisionUnavailable, i18n.Err("assistant-task_reads.revision_unavailable"))
		return
	}
	cfg, _ := s.settingsLastGood(r.Context())
	routes.Revision(w, r, s.currentTaskRevision(r.Context(), cfg, 0)) // 0: the caller's list may be from before any change
}
