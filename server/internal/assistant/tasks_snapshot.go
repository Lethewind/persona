package assistant

import (
	"cmp"
	"context"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/livesnapshot"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// ---- what the assistant sees ----

// snapshotOpenTodos reads the index and its full count. The cached snapshot keeps every candidate for
// livesnapshot.Scope to select afterward. A failed start is open as long as the app counts it open.
func (s *Service) snapshotOpenTodos(ctx context.Context, web string) ([]prompts.SnapshotOpenTodo, int) {
	if s.ensureTodosLoaded(ctx) != nil {
		return nil, 0
	}
	asked := s.askedInSnapshot(ctx)
	s.todos.mu.RLock()
	list := make([]Todo, 0, len(s.todos.todos))
	var failed []Todo
	for _, t := range s.todos.todos {
		switch {
		case asked[t.ID]:
		case t.DoneAt == nil:
			list = append(list, copyTodoLocked(t))
		case t.failedStart():
			failed = append(failed, copyTodoLocked(t))
		}
	}
	var all []listedTodo
	if len(failed) > 0 { // what a failed start is superseded by is read across every to-do, as the app's triage reads it
		all = make([]listedTodo, 0, len(s.todos.todos))
		for _, t := range s.todos.todos {
			all = append(all, listedTodo{Todo: copyTodoLocked(t)})
		}
	}
	s.todos.mu.RUnlock()
	cfg := s.settings(ctx)
	if len(failed) > 0 {
		s.populateTodoActiveBlockers(ctx, all)
	}
	open := snapshotFailedStartsWithConfig(failed, all, time.Now(), s.location(ctx), cfg)
	for _, t := range failed {
		if open[t.ID] {
			list = append(list, t)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].CreatedAt.Equal(list[j].CreatedAt) {
			return list[i].ID < list[j].ID
		}
		return list[i].CreatedAt.After(list[j].CreatedAt)
	})
	out := make([]prompts.SnapshotOpenTodo, 0, len(list))
	for _, t := range list {
		out = append(out, livesnapshot.SnapshotOpenTodoRow(t.ID, t.Title, todoLink(web, t.ID), todoOwner(t), t.DoneAt != nil))
	}
	return out, len(out)
}

// snapshotFailedStartsWithConfig uses the same projection as the app to count failed starts that still need attention.
func snapshotFailedStartsWithConfig(failed []Todo, all []listedTodo, now time.Time, loc *time.Location, cfg Settings) map[string]bool {
	if len(failed) == 0 {
		return nil
	}
	facts := make([]projection.Facts, len(all))
	for i := range all {
		facts[i] = projectionFacts(all[i], nil, loc)
		applyTodoProjectionSettings(&facts[i], cfg)
	}
	views := projection.Views(facts, now)
	viewByID := make(map[string]assistantwire.TodoSummary, len(all))
	for i := range all {
		viewByID[all[i].ID] = views[i]
	}
	open := make(map[string]bool, len(failed))
	for _, t := range failed {
		v, ok := viewByID[t.ID]
		if !ok {
			f := projectionFacts(listedTodo{Todo: t}, nil, loc)
			applyTodoProjectionSettings(&f, cfg)
			v = projection.View(f, now)
		}
		if projectionViewCountsAsOpen(v) {
			open[t.ID] = true
		}
	}
	return open
}

// askedInSnapshot are the question to-dos the snapshot's own line (snapshotAsked) shows. Only those stay out of the
// roster and the task list: one whose ask record was pruned (askround.Keep, askround.Max), or that line no longer shows, is
// an ordinary to-do and is listed like any other, so no open to-do drops out of both.
func (s *Service) askedInSnapshot(ctx context.Context) map[string]bool {
	out := map[string]bool{}
	for _, a := range s.snapshotAsked(ctx) {
		out[a.TodoID] = true
	}
	return out
}

// snapshotTasks are the open todos plus recent conversation tasks that have ended, the highest-priority first: all of
// them (livesnapshot.Scope selects the rows for each conversation).
func (s *Service) snapshotTasks(ctx context.Context, web string) []prompts.SnapshotTask {
	return s.snapshotTasksIncludingRecent(ctx, web, true)
}

func (s *Service) snapshotTasksIncludingRecent(ctx context.Context, web string, includeRecent bool) []prompts.SnapshotTask {
	var list []Todo
	if s.ensureTodosLoaded(ctx) != nil {
		return nil
	}
	asked := s.askedInSnapshot(ctx)
	s.todos.mu.RLock()
	children := map[string]taskapp.SnapshotChildren{}
	for _, row := range s.todos.todos {
		if parentID := snapshotPartOf(*row); parentID != "" {
			var outcome string
			if row.DoneAt != nil || row.Cancelled() || row.StartError != "" {
				outcome, _ = parentCloseoutChildOutcome(*row)
			}
			children[parentID] = children[parentID].Count(outcome)
		}
		if asked[row.ID] {
			continue // questions have their own line in the snapshot
		}
		if row.DoneAt == nil || (includeRecent && row.Origin != "" && time.Since(*row.DoneAt) < 24*time.Hour && time.Since(row.UpdatedAt) < 7*24*time.Hour) {
			list = append(list, copyTodoLocked(row))
		}
	}
	s.todos.mu.RUnlock()
	sort.Slice(list, func(i, j int) bool {
		if list[i].CreatedAt.Equal(list[j].CreatedAt) {
			return list[i].ID < list[j].ID
		}
		return list[i].CreatedAt.After(list[j].CreatedAt)
	})
	var all []livesnapshot.RankedTask
	now := time.Now()
	cfg := s.settings(ctx)
	loc := zoneOf(cfg.Timezone)
	asks := s.todoAsksInZone(ctx, loc, nil)
	var blockersByTodo map[string][]assistantwire.TodoActiveBlocker
	hasPrerequisites := make(map[string]bool)
	if len(list) > 0 {
		tmp := make([]listedTodo, len(list))
		for i := range list {
			tmp[i] = listedTodo{Todo: list[i]}
		}
		s.populateTodoActiveBlockers(ctx, tmp)
		blockersByTodo = make(map[string][]assistantwire.TodoActiveBlocker)
		for i := range tmp {
			if len(tmp[i].Prerequisites) > 0 {
				hasPrerequisites[tmp[i].ID] = true
			}
			if len(tmp[i].ActiveBlockers) > 0 {
				blockersByTodo[tmp[i].ID] = tmp[i].ActiveBlockers
			}
		}
	}
	var openIDs []string
	for _, t := range list {
		if t.DoneAt == nil {
			openIDs = append(openIDs, t.ID)
		}
	}
	reposByTodo := s.loadOpenTodoRepositories(ctx, openIDs)
	queued, err := s.queuedTodoTasks(ctx)
	if err != nil {
		s.logf("snapshot: read placement waits: %v", err)
	}
	type snapshotRow struct {
		todo   Todo
		agents []proto.Session
		st     string
	}
	rows := make([]snapshotRow, 0, len(list))
	lists := machineSessions{} // each machine listed once for all the tasks
	for _, t := range list {
		// The hold as the apps read it (currentDelivery): a parked wait or a supervisor's unreviewed hold is not the owner's.
		t.Delivery = currentDelivery(t)
		agents := s.taskAgentsIn(ctx, t, lists)
		st := taskState(t, agents)
		if t.DoneAt == nil {
			if st == "not_started" && len(agents) == 0 && s.taskStartInFlight(t.ID) {
				st = "starting"
			}
			review := ""
			if t.Supervision != nil {
				review = t.Supervision.state(t)
			}
			var ask *todoAsk
			if a, ok := asks[t.ID]; ok {
				ask = triageOpenAsk(&a)
			}
			decisionRow := []listedTodo{{Todo: t}}
			if err := s.listDecisionReviews(ctx, decisionRow); err != nil {
				decisionRow[0].DecisionReview = nil // a missing dismissal record fails closed: the owner wait stays
			}
			decision := decisionRow[0].DecisionReview
			dismissed := decision != nil && decision.DismissalID != ""
			atRest := st == "followup" || st == "unread" || st == "not_started"
			switch {
			case t.Delivery.waitsForOwner() || !dismissed && (review == reviewNeedsUser || ask != nil && (ask.Outcome == outcomeDecide || ask.Outcome == outcomeCannot)):
				st = "owner_wait"
			case atRest && (st == "unread" || review == reviewPending || deliveryAwaitsReview(t, agents) ||
				ask != nil && (ask.Outcome == "" || ask.Outcome == outcomeDone)):
				st = "awaiting_review"
			}
			// The hub snapshot follows the same owner / Accepted / Seen decision table as every client. In particular,
			// dismissing a review keeps an independent delivery approval, reopening accepted work does not erase acceptance,
			// and Seen files only an ordinary finished turn (#5707, #5732).
			rule, canWait := snapshotDoneRuleWithConfig(t, agents, ask, decision, blockersByTodo[t.ID], now, loc, cfg)
			switch {
			case canWait:
				st = taskStateCanWait
			case rule == ruleOwnerDecides:
				st = "owner_wait"
			case rule == ruleAccepted:
				st = "done"
			case rule == ruleSeen:
				st = taskStateSeenOpen // the owner has seen it, nobody closed it: open, theirs to tick (#19378)
			}
			if st == "not_started" || st == "followup" {
				var gate *assistantwire.RepoGate
				if bound := reposByTodo[t.ID]; len(bound) > 0 {
					gate = projectRepoGate(t, bound)
				}
				if prState := openPRSnapshotState(triageOpenPRs(t, now), gate); prState != "" {
					st = prState
				}
			}
			if st == "not_started" {
				switch {
				case review == reviewParked:
					st = "parked"
				case undispatchedExternalWait(t):
					st = "waiting"
				case reconnectStartPending(t, queued[t.ID]):
					st = "waiting"
				case t.Kind == db.KindConcern:
					st = "tracking"
				}
			}
		}
		rows = append(rows, snapshotRow{todo: t, agents: agents, st: st})
	}
	// Keep the running/waiting rollup alongside the completion count.
	for _, row := range rows {
		if parentID := snapshotPartOf(row.todo); row.todo.DoneAt == nil && parentID != "" {
			children[parentID] = children[parentID].RollState(row.st)
		}
	}
	type origin struct{ id, title, link string }
	origins := map[string]origin{} // each conversation looked up once for all the tasks it handed out
	for _, row := range rows {
		t, agents, st := row.todo, row.agents, row.st
		if t.DoneAt == nil {
			st = children[t.ID].ParentState(st)
		}
		if t.DoneAt != nil && st == "followup" && time.Since(t.UpdatedAt) > 24*time.Hour {
			continue
		}
		if st == "done" && t.DoneBy == db.DoneByAuto {
			st = "auto_done"
		}
		task := snapshotTask(t, st, agents, now)
		if t.DoneAt == nil {
			if task.Session == "" && !todoHasActiveAgent(t) {
				children[t.ID].SetSnapshotProgress(&task)
				if hasPrerequisites[t.ID] {
					plan, err := s.readinessPlan(ctx, t)
					if err == nil {
						readiness, err := s.readTodoReadiness(ctx, t, plan, false)
						if err == nil && len(readiness.prerequisiteIDs) > 0 {
							task.After = taskapp.SnapshotAfter(s.todoAfterOutcomes(readiness), readiness.ready())
						}
					}
				}
			}
			if pending := queued[t.ID]; reconnectStartPending(t, pending) {
				task.PlacementWait = pending.Queue.Reason
			} else {
				task.PlacementWait = s.placementWaitReason(ctx, pending)
			}
			if task.PlacementWait != "" && (st == "not_started" || st == "followup") {
				task.State = task.PlacementWait
				task.Unstarted = false
				task.PlacementWait = "" // the wait is already the task's status line
			}
		}
		if st == "failed" && task.Last == "" {
			task.Last = clip(oneLine(t.StartError), 80) // why it did not start, for the morning brief (#4124)
		}
		task.Link = todoLink(web, t.ID)
		from, known := origins[t.Origin]
		if !known {
			from.id, from.title, from.link = s.originAttribution(ctx, t, web)
			origins[t.Origin] = from
		}
		task.OriginID, task.OriginTitle, task.OriginLink = from.id, from.title, from.link
		if t.Supervision != nil && t.Supervision.Supervisor != "" && t.Supervision.Supervisor != cfg.Main {
			task.SupervisedElsewhere = true
		}
		if t.Cancelled() {
			task.CancelledReason = clip(oneLine(cmp.Or(t.CancelledReason, t.DoneReason)), 80)
			if !projection.DirectCancelOverride(t.DoneBy, t.DoneReason) && t.Supervision != nil {
				for i := len(t.Supervision.Reviews) - 1; i >= 0; i-- {
					if r := t.Supervision.Reviews[i]; r.Verdict == reviewCancelled && r.Note != "" && projection.ReviewCancelApplies(r.At, t.ReopenedAt) {
						task.CancelledReason = clip(oneLine(r.Note), 80)
						break
					}
				}
			}
		}
		for _, step := range s.taskLineage(t.ID) {
			if !step.Current {
				continue
			}
			task.Continues, task.ContinuesLink = step.Continues, todoLink(web, step.Continues)
			task.SupersededBy, task.SupersededByLink = step.SupersededBy, todoLink(web, step.SupersededBy)
		}
		task.Delivery = clip(oneLine(deliverySummary(t)), 80)
		var rank int
		task.Health, rank = taskHealth(t, agents, now) // supervised tasks: what needs the assistant first (supervise.go)
		if dismissed, err := s.decisionDismissed(ctx, t); err == nil && dismissed && !t.Delivery.waitsForOwner() {
			// The owner chose Don't handle on this decision: not theirs to answer now, so it is not raised again. An
			// independent delivery approval is a different owner wait and keeps both its state and its priority (#5732).
			task.Health, rank = "你选了不处理这个决定", 6 // i18n-ignore: the snapshot's words, as taskHealth has them
		}
		if v := t.Supervision; v.state(t) == reviewParked {
			task.Health = parkedHealth(v.parked(), loc) // until when, in the owner's zone (parked.go)
		}
		if st == taskStateCanWait {
			task.Health, rank = "", 6 // the state already describes the deferred wait
		}
		if undispatchedExternalWait(t) {
			task.Unstarted = false
			if p := t.Supervision.parking(); p != nil {
				task.Health = clip(task.Health, 160)
				if !now.Before(p.Until) {
					rank = 0
				}
			} else {
				task.Last = clip(oneLine(t.WaitingOn), 80)
				if _, ready := s.todoAfterReadyState(ctx, t); ready {
					rank = 0
				}
			}
		}
		if o, ok := s.orphanOf(t.ID); ok && t.DoneAt == nil {
			task.Orphan = o.Reason   // nobody works on it any more (tasks_orphan.go)
			if task.Health == "正常" { // i18n-ignore: the snapshot's words, as taskHealth has them
				task.Health, rank = "没人在做", 2 // i18n-ignore: the snapshot's words
			}
		}
		if t.Supervision != nil {
			task.DoneWhen = len(t.Supervision.DoneWhen)
			if p := t.Supervision.Progress; p != nil && !isCodexRouteProgress(p) {
				lead := taskLead(st, agents)
				if livesnapshot.ShowProgressReport(st, t.Supervision.state(t), reviewUserCheck, taskStateSeenOpen, p.Kind, upReportProgress, task.Last, p.At, lead.UpdatedAt, t.DoneAt) {
					reported(&task, p, lead, loc)
				}
			}
		}
		var due time.Time
		var highPriority bool
		if task.Unstarted {
			if d, ok := t.dueBy(loc); ok && !d.After(now.Add(24*time.Hour)) {
				due = d
			}
			highPriority = t.Priority == db.PriorityHigh
		}
		all = append(all, livesnapshot.NewRankedTask(task, rank, t.DoneAt == nil, due, highPriority))
	}
	return livesnapshot.SortTasks(all)
}

func snapshotPartOf(t Todo) string {
	return livesnapshot.PartOfParent(t.ID, t.PartOf, isAskTodo(t.ID), isOutsideDecisionTodo(t.ID))
}

func todoOwner(t Todo) prompts.SnapshotOwner {
	sup := ""
	if t.Supervision != nil {
		sup = t.Supervision.Supervisor
	}
	return livesnapshot.TodoOwner(t.Origin, t.ConversationID, sup, undispatchedExternalWait(t))
}

func (s *Service) taskStartInFlight(id string) bool {
	if id == "" {
		return false
	}
	s.tasks.mu.Lock()
	busy := s.tasks.retrying[id] != nil || s.tasks.planTaskStarting[id] > 0 || s.tasks.admissionDispatching[id] > 0
	s.tasks.mu.Unlock()
	if busy {
		return true
	}
	s.rolePipelines.mu.Lock()
	defer s.rolePipelines.mu.Unlock()
	for k, on := range s.rolePipelines.starting {
		if on && k.todoID == id {
			return true
		}
	}
	return false
}

func snapshotTask(t Todo, st string, agents []proto.Session, now time.Time) prompts.SnapshotTask {
	task := prompts.SnapshotTask{ID: t.ID, Title: clip(oneLine(t.Title), 60), State: taskStateLabel(st), Owner: todoOwner(t), Unstarted: st == "not_started"}
	if st == "done" || st == "auto_done" || st == "cancelled" {
		task.ClosedAt = t.DoneAt
	}
	last := taskLead(st, agents)
	if st == "interrupted" && last.TurnErrorKind == proto.TurnErrorStopped {
		task.State = taskStateLabel("stopped")
	}
	taskapp.SetSnapshotAgent(&task, last, now)
	return task
}

func reported(task *prompts.SnapshotTask, p *TaskProgress, lead proto.Session, loc *time.Location) {
	livesnapshot.ApplyReported(task, p.Kind, p.Step, p.Steps, p.Text, p.At, lead, loc)
}

func taskState(t Todo, agents []proto.Session) string {
	return livesnapshot.TaskStatus(t.failedStart(), t.DoneAt != nil, t.Cancelled(), t.Supervision.state(t), reviewTimedOut, agents, time.Now())
}

// snapshotDoneRule reuses the clients' triage decision table for owner decisions and the two open-at-rest Done
// transitions the snapshot needs: accepted and ordinarily Seen. Working, concern, open-PR and acceptance-required rows
// keep their existing snapshot projection instead of getting a second, divergent copy of those rules here.
func snapshotDoneRule(t Todo, agents []proto.Session, ask *todoAsk, decision *decisionReview, now time.Time, loc *time.Location) string {
	rule, _ := snapshotDoneRuleWithConfig(t, agents, ask, decision, nil, now, loc, Settings{})
	return rule
}

func snapshotDoneRuleWithConfig(t Todo, agents []proto.Session, ask *todoAsk, decision *decisionReview, activeBlockers []assistantwire.TodoActiveBlocker, now time.Time, loc *time.Location, cfg Settings) (rule string, canWait bool) {
	lookup := func(machine, session string) (proto.Session, bool) {
		for _, c := range agents {
			if c.MachineID == machine && c.SessionID == session {
				return c, true
			}
		}
		return proto.Session{}, false
	}
	lt := listedTodo{Todo: t, Ask: ask, DecisionReview: decision, ActiveBlockers: activeBlockers}
	sessions := make(map[[2]string]proto.Session, len(agents))
	for _, c := range agents {
		sessions[[2]string{c.MachineID, c.SessionID}] = c
	}
	f := projectionFacts(lt, sessions, loc)
	applyTodoProjectionSettings(&f, cfg)
	view := projection.View(f, now)
	return todoTriageFromProjectionView(lt, view, lookup).Rule, view.CanWait
}

func deliveryAwaitsReview(t Todo, agents []proto.Session) bool {
	return livesnapshot.DeliveryAwaitsReview(t.DoneAt != nil, t.Kind == db.KindConcern, t.Delivery != nil && t.Delivery.State == deliveryLive, taskState(t, agents))
}

// taskStateCanWait is the snapshot state of a deferred owner wait: the list section's own name.
const taskStateCanWait = string(assistantwire.TodoListSectionCanWait)

// taskStateSeenOpen is an ordinary finished turn the owner has seen on a task nobody closed (rule 9a, the To-dos page's
// Check and close, #19378): open work, not done.
const taskStateSeenOpen = "seen_open"

var (
	snapshotPlan   = livesnapshot.Plan
	taskLead       = livesnapshot.Lead
	agentWaits     = livesnapshot.AgentWaits
	taskStateLabel = livesnapshot.TaskStateLabel
)
