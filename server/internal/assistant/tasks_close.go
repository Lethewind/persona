package assistant

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/assistant/screencard"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// Stopping the agents of finished tasks (docs/assistant/todos.md "Stop Agents of completed tasks"). Once a task opened from an
// assistant conversation is done — by the user or by the assistant's judge (done.go) — its agents that have stayed
// still for a while are stopped: the node quits the agent process and keeps its terminal, the shell it ran in (node
// retire.go, session.stop; #4754; the node closes that terminal itself only after its grace period, #10111). The todo keeps the agents
// (machine, session id, directory) and the node keeps how each was started (launcher, model, modes), so reading one
// goes on from its transcript and its terminal stays open on its computer.
//
// A done task's never-started agent can also be stopped at a startup screen. Agents that have run and wait for the
// user, those with background work, and those still linked to an open task are kept.

var (
	// taskCloseIdle is how long a done task's agent must have been still (and the task done) before it is closed.
	taskCloseIdle = taskUserIdle
	// taskCloseEvery is how often the assistant looks for agents to close (tests shorten them).
	taskCloseEvery = time.Minute
	// taskCloseRetry is how long a node's refusal stands for an agent that did not change: a node updated meanwhile
	// may close it now (a deploy restarts the hub first and the resident node once it is idle: the old one is asked,
	// which does not know session.retire).
	taskCloseRetry = 10 * time.Minute
)

// taskCloseRefusal is a node's refusal to close an agent: the session's updated_at then, when, and why.
type taskCloseRefusal struct {
	updated, at time.Time
	why         string
}

// taskCloseRefused: (machine, session) → its node's last refusal, so it is not asked every minute while nothing
// changed.
type taskCloseRefused map[[2]string]taskCloseRefusal

// doneSeen: (machine, session) → what the pass saw of a done task's agent since the task was done (#10311).
// Observation clocks start over at a manager restart. The stop evidence is loaded separately.
type doneSeen map[[2]string]doneSeenAgent

// doneSeenAgent is what the pass saw of one agent of a task done at done.
type doneSeenAgent struct {
	done time.Time // the task's done time it is about: a task done again later starts over
	// running is when the pass first saw it running in a pane, zero while it is stopped: its stillness counts from
	// no earlier, so an agent resumed with no message (its last step is old) is not stopped on the next pass.
	running time.Time
	stopped bool // seen stopped since the task was done, or stopped by this pass
	// lastStop is when this pass last confirmed a stop. A stale row older than it is retired for workspace cleanup;
	// newer activity is a resume and keeps the workspace open.
	lastStop time.Time
	// archivePending tracks an already-stopped A2A subagent whose archive write failed so later sweeps retry only
	// persistence at its original archive generation without re-retiring.
	archivePending                     bool
	archiveChangedAt, archiveExpectGen time.Time
	archiveRetireToken                 string
	archiveRow                         proto.Session
	// resumed: running again after that. Someone brought it back on purpose (the owner's Resume, a message that
	// resumed it): this pass leaves it to the idle rule (tasks_idle.go), which covers resumed agents.
	resumed bool
}

func (s *Service) taskCloseLoop(ctx context.Context) {
	// A slow or disconnected node must not delay agent retirement.
	every := cmp.Or(s.tasks.timings.CloseEvery, taskCloseEvery)
	cleanupDone := make(chan struct{})
	go func() {
		defer close(cleanupDone)
		s.managedWorkspace().RunReclaim(ctx, &s.todos.reclaimWake, every)
	}()
	defer func() { <-cleanupDone }()
	t := time.NewTicker(every)
	defer t.Stop()
	refused := taskCloseRefused{}
	doneAgents := doneSeen{}
	spawnedAgents := doneSeen{}
	a2aDoneAgents := doneSeen{}
	idleSeen := idleSeen{}
	endedSeen := endedSeen{}
	var archived time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s.closeDoneTaskAgents(ctx, refused, doneAgents)
		s.closeDoneSpawnedAgents(ctx, refused, spawnedAgents)
		s.closeDoneA2ASubagents(ctx, refused, a2aDoneAgents)
		s.closeIdleAgents(ctx, refused, doneAgents, idleSeen)
		s.closeEndedAgentTerminals(ctx, endedSeen) // Agents that quit, with close_ended_terminals on (agent_terminal_close.go)
		s.orphanWatch(ctx, time.Now())             // open to-dos whose agents are all gone (tasks_orphan.go)
		if now := time.Now(); now.Sub(archived) >= autoArchiveEvery {
			archived = now
			s.archiveClosedSessions(ctx, now) // closed sessions idle for days (agent_archive_auto.go)
		}
	}
}

// doneTaskAgent is an agent of a done task, with when the task was done.
type doneTaskAgent struct {
	todo, machine, session string
	doneAt                 time.Time
	// superseded: a later agent of the task took it over before the task was done (tasks_close_superseded.go).
	superseded bool
}

// doneTaskAgents are the agents still linked to tasks that are done, except those that count for an open todo now.
func (s *Service) doneTaskAgents() []doneTaskAgent {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	var out []doneTaskAgent
	for _, t := range s.todos.todos {
		if t.Origin == "" || t.DoneAt == nil {
			continue
		}
		for _, a := range t.Agents {
			if a.ReleasedAt != nil || a.DismissedAt != nil {
				continue
			}
			if _, open := s.todos.activeBySession[[2]string{a.MachineID, a.SessionID}]; open {
				continue
			}
			out = append(out, doneTaskAgent{todo: t.ID, machine: a.MachineID, session: a.SessionID, doneAt: *t.DoneAt})
		}
	}
	return out
}

// closeDoneTaskAgents stops eligible agents of done tasks; refused remembers the sessions a node would not close,
// seen what each agent did since its task was done.
func (s *Service) closeDoneTaskAgents(ctx context.Context, refused taskCloseRefused, seen doneSeen) {
	if !s.todosLoaded() {
		return
	}
	defer s.archiveSupersededTaskAgents(ctx, time.Now()) // the agents a later agent took a task over from (tasks_close_superseded.go)
	if err := s.loadTaskCloseStops(ctx); err != nil {
		s.logf("completed task agents: load stop evidence: %v", err)
		return
	}
	defer s.closeDoneTaskSpaces(ctx, time.Now(), seen)
	defer s.saveTaskCloseStops(ctx)
	stops := &s.taskCloseStops
	agents := s.doneTaskAgents()
	if len(agents) == 0 {
		clear(seen)
		stops.Prune(nil)
		return
	}
	now, reachable, lists := time.Now(), s.reachableDeviceMap(ctx), map[string]map[string]proto.Session{}
	done, completions := make(map[[2]string]bool, len(agents)), make(map[string]time.Time, len(agents))
	type seenRow struct {
		a   doneTaskAgent
		key [2]string
		id  string
		c   proto.Session
		w   doneSeenAgent
	}
	var ready []seenRow
	for _, a := range agents {
		key, id := [2]string{a.machine, a.session}, a.stopKey()
		done[key], completions[id] = true, a.doneAt
		if _, ok := reachable[a.machine]; !ok {
			continue
		}
		c, ok := s.doneTaskAgentRow(ctx, lists, a)
		if !ok {
			continue
		}
		stopped := sameTaskCompletion(stops.Recorded(id), a.doneAt) || s.archivedStopAfterTaskDone(a)
		w := seen.see(key, a.doneAt, c, now, stopped)
		if w.stopped {
			stops.Note(id, a.doneAt)
		}
		ready = append(ready, seenRow{a: a, key: key, id: id, c: c, w: w})
	}
	for _, item := range ready {
		a, key, id, c, w := item.a, item.key, item.id, item.c, item.w
		if !w.resumed && screencard.Ended(c) {
			s.withdrawScreenCards(c, nil)
		} else if !w.resumed && s.taskScreenStale(ctx, a.machine, c, now) && s.doneTaskAgentStillLinked(a) {
			if ids := s.taskStartupScreenCards(a.machine, a.session); len(ids) > 0 && len(ids) >= c.PendingInteractions {
				s.withdrawScreenCards(c, screencard.TaskScreenOccurrence(ids, now))
			}
		}
		if seen.resumedFor(a.machine, c, w) {
			continue
		}
		since := seen.sinceFor(a.machine, c, a.doneAt, "")
		idle := cmp.Or(s.tasks.timings.CloseIdle, taskCloseIdle)
		startupBlocked := now.Sub(seen.sinceFor(a.machine, c, a.doneAt, a.session)) >= idle && idleclose.BlockedAtTaskStartup(c)
		if (!startupBlocked && !idleclose.RetirableAfter(c, since, now, idle)) ||
			s.autoRetireBlocked(ctx, refused, a.machine, c, now, "") || !s.doneTaskAgentStillLinked(a) {
			continue
		}
		var expectArchiveGen time.Time
		if !startupBlocked {
			var gerr error
			expectArchiveGen, gerr = s.agentArchiveChangedAt(ctx, a.machine, archiveread.SessionIDOf(c))
			if gerr != nil {
				continue
			}
		}
		var retireToken string
		if startupBlocked {
			cards := s.taskStartupScreenCards(a.machine, a.session)
			if len(cards) == 0 || len(cards) < c.PendingInteractions || !s.stopTaskStartup(ctx, refused, a, c, cards, now) {
				continue
			}
		} else if !s.retireAgent(ctx, refused, "task "+a.todo, a.machine, c, now, &retireToken) {
			continue
		}
		// Stopped by this pass: running again before a pass sees it stopped is a resume too.
		w.stopped, w.running, w.lastStop = true, time.Time{}, now
		seen[key] = w
		stops.Note(id, a.doneAt)
		s.saveTaskCloseStops(ctx)
		if !startupBlocked && !s.sessionTodoProtection(a.machine, c).HasActiveOrUnknownTask() {
			s.archiveRetiredTaskAgent(idleclose.WithAutoArchiveGuard(ctx, expectArchiveGen, retireToken), a, c)
		}
	}
	seen.prune(done)
	stops.Prune(completions)
}

func (s *Service) reachableDeviceMap(ctx context.Context) map[string]Device {
	out := map[string]Device{}
	for _, d := range s.devices(ctx) {
		if d.Reachable {
			out[d.ID] = d
		}
	}
	return out
}

func (seen doneSeen) resumedFor(machine string, c proto.Session, w doneSeenAgent) bool {
	return w.resumed || w.running.IsZero() || idleclose.AnySessionID(c, func(sid string) bool { return seen[[2]string{machine, sid}].resumed })
}

func (seen doneSeen) sinceFor(machine string, c proto.Session, doneAt time.Time, skipRunSID string) time.Time {
	return idleclose.LatestSeenRunning(doneAt, c, func(sid string) time.Time {
		sw := seen[[2]string{machine, sid}]
		if skipRunSID != "" && sid == skipRunSID {
			return sw.done
		}
		return idleclose.MaxTime(sw.done, sw.running)
	})
}

func (seen doneSeen) clearPending(key [2]string) {
	if prev := seen[key]; prev.archivePending {
		prev.archivePending, prev.archiveChangedAt, prev.archiveExpectGen, prev.archiveRetireToken, prev.archiveRow = false, time.Time{}, time.Time{}, "", proto.Session{}
		seen[key] = prev
	}
}

func (seen doneSeen) prune(keep map[[2]string]bool) {
	maps.DeleteFunc(seen, func(k [2]string, _ doneSeenAgent) bool { return !keep[k] })
}

func (s *Service) autoRetireBlocked(ctx context.Context, refused taskCloseRefused, machine string, c proto.Session, now time.Time, excludeTodo string) bool {
	if (runtimeCanClose(c) && !idleclose.RuntimeCanAutoRetire(c)) ||
		s.assistantsConversation(ctx, machine, c) || s.sessionTodoProtection(machine, c, excludeTodo).HasActiveOrUnknownTask() ||
		idleclose.SessionOrAliasPinned(machine, c, s.pinsNow().Sessions, s.settings(ctx).PinnedConversations, s.sameMachine) ||
		idleclose.AnySessionID(c, func(sid string) bool { return s.sessionActivityReason(ctx, machine, sid, now) != "" }) {
		return true
	}
	r, ok := refused[[2]string{machine, c.SessionID}]
	return ok && idleclose.RefusalActive(r.updated, c.UpdatedAt, r.at, now, taskCloseRetry)
}

// doneTaskAgentStillLinked rechecks ownership after fetching the agent's row.
func (s *Service) doneTaskAgentStillLinked(a doneTaskAgent) bool {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	t := s.todos.todos[a.todo]
	_, open := s.todos.activeBySession[[2]string{a.machine, a.session}]
	if open || t == nil || t.Origin == "" || t.DoneAt == nil || !sameTaskCompletion(*t.DoneAt, a.doneAt) {
		return false
	}
	return slices.ContainsFunc(t.Agents, func(link TodoAgent) bool {
		return link.MachineID == a.machine && link.SessionID == a.session && link.ReleasedAt == nil && link.DismissedAt == nil
	})
}

// taskStartupScreenCards requires positive evidence of a startup screen and preserves work or sensitive cards.
func (s *Service) taskStartupScreenCards(machine, session string) []string {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	var ids []string
	for id, p := range s.fleet.interactions {
		ix := p.ix
		if ix.SessionID != session || !s.sameMachine(ix.MachineID, machine) {
			continue
		}
		if !idleclose.StartupScreenCard(ix, p.claimed, p.prepared != nil) {
			return nil
		}
		ids = append(ids, id)
	}
	return ids
}

func (s *Service) stopTaskStartup(ctx context.Context, refused taskCloseRefused, a doneTaskAgent, c proto.Session, cards []string, now time.Time) bool {
	cctx, cancel := s.retirementContext(ctx, a.machine, idleclose.SessionIDs(c)...)
	defer cancel()
	if cctx.Err() != nil {
		return false
	}
	params := map[string]any{"session_id": a.session}
	if err := s.call(cctx, a.machine, deviceSessionStop, params, nil); err != nil && !retirementPaneMissing(err) {
		s.noteTaskCloseError(refused, "task "+a.todo, a.machine, c, now, err)
		return false
	}
	delete(refused, [2]string{a.machine, a.session})
	s.tasks.softFail.Load().Reset(s.canonical(a.machine), a.session)
	s.autonomyEngine().ClearSessionPivotBreaker(s.canonical(a.machine), a.session)
	s.endSessionCards(a.machine, a.session, cards...)
	s.logf("task %s: stopped agent %s/%s at its startup screen", a.todo, a.machine, a.session)
	return true
}

// see notes c, the row of an agent of a task done at done, and returns what has been seen of it by now.
func (seen doneSeen) see(key [2]string, done time.Time, c proto.Session, now time.Time, stopped bool) doneSeenAgent {
	w := seen[key]
	if !sameTaskCompletion(w.done, done) {
		w = doneSeenAgent{done: done}
	}
	w.done, w.running, w.stopped, w.resumed = idleclose.StepDoneSeen(w.done, w.running, w.stopped, w.resumed, done, c, now, stopped)
	seen[key] = w
	return w
}

// doneTaskAgentRow is a's session as the apps get it (the state and the cards waiting count). With the fleet in this
// process it is the row a's node lists, decorated alone (listedSession): one only the archive keeps is offline, never
// retirable, so a task done long ago whose agent's session is gone costs a lookup each pass, not its machine's whole
// list (#3197). Otherwise each machine is listed once a pass, into lists.
func (s *Service) doneTaskAgentRow(ctx context.Context, lists map[string]map[string]proto.Session, a doneTaskAgent) (proto.Session, bool) {
	if s.fleetOn() && a.machine != DeviceAll {
		if m, ok := s.fleetMachine(a.machine); ok {
			return s.listedSession(m.ID, a.session)
		}
		return proto.Session{}, false // sessions.list: no such machine, no sessions
	}
	list, ok := lists[a.machine]
	if !ok {
		got, err := s.sessions(ctx, a.machine)
		if err != nil {
			return proto.Session{}, false
		}
		list = taskapp.IndexSessionsByID(got)
		lists[a.machine] = list
	}
	c, ok := list[a.session]
	return c, ok
}

// retireAgent asks c's node for a guarded automatic stop and remembers a
// refusal; who names the reason in the log. True when the node confirmed the agent is no longer running.
func (s *Service) retireAgent(ctx context.Context, refused taskCloseRefused, who, machine string, c proto.Session, now time.Time, outToken ...*string) bool {
	key := [2]string{machine, c.SessionID}
	var res struct {
		Stopped, Closed bool
	}
	cctx, cancel := s.retirementContext(ctx, machine, idleclose.SessionIDs(c)...)
	defer cancel()
	cause, excludeTodo := idleclose.RetireCauseAndExclude(who)
	tp := s.sessionTodoProtection(machine, c, excludeTodo)
	if cctx.Err() != nil || s.assistantsConversation(ctx, machine, c) || tp.BlocksIdle() || (who != "idle" && tp.HasActiveOrUnknownTask()) ||
		idleclose.SessionOrAliasPinned(machine, c, s.pinsNow().Sessions, s.settings(ctx).PinnedConversations, s.sameMachine) || idleclose.Busy(c) {
		return false
	}
	if idleclose.RuntimeCanAutoRetire(c) {
		if archiveread.CloseBusy(c) || (c.Status != proto.StatusIdle && c.Status != proto.StatusDone) {
			return false
		}
		gctx, gcancel := context.WithTimeout(cctx, agentArchiveCloseTimeout)
		defer gcancel()
		var out struct {
			Closed          bool   `json:"closed"`
			GuardVerified   bool   `json:"guard_verified"`
			RetirementToken string `json:"retirement_token"`
		}
		if err := s.call(gctx, machine, deviceSessionRetireGuarded, idleclose.RetireGuardedParams(c, cause), &out); err != nil {
			s.noteTaskCloseError(refused, who, machine, c, now, err)
			return false
		} else if !out.Closed || !out.GuardVerified {
			return false
		}
		if len(outToken) > 0 && outToken[0] != nil {
			*outToken[0] = out.RetirementToken
		}
		delete(refused, key)
		s.tasks.softFail.Load().Reset(s.canonical(machine), c.SessionID)
		s.autonomyEngine().ClearSessionPivotBreaker(s.canonical(machine), c.SessionID)
		s.logf("%s: closed reversible runtime agent %s/%s via session.retire_guarded", who, machine, c.SessionID)
		return true
	}
	if runtimeCanClose(c) {
		return false
	}
	params := idleclose.StopIfIdleParams(c.SessionID, cause, !archiveread.CloseBusy(c) && s.closeEndedTerminals(ctx))
	if err := s.call(cctx, machine, nodeproto.StopIfIdle, params, &res); err != nil && !retirementPaneMissing(err) {
		s.noteTaskCloseError(refused, who, machine, c, now, err)
		return false
	}
	delete(refused, key)
	s.tasks.softFail.Load().Reset(s.canonical(machine), c.SessionID)
	s.autonomyEngine().ClearSessionPivotBreaker(s.canonical(machine), c.SessionID)
	if msg := taskapp.RetireOutcomeLog(who, machine, c.SessionID, res.Stopped, res.Closed); msg != "" {
		s.logf("%s", msg)
	}
	return true
}

var retirementPaneMissing = taskapp.RetirementPaneMissing

func (s *Service) noteTaskCloseError(refused taskCloseRefused, who, machine string, c proto.Session, now time.Time, err error) {
	key := [2]string{machine, c.SessionID}
	prev, had := refused[key]
	msg, isRefusal := taskapp.TaskCloseErrorLog(who, machine, c.SessionID, err, prev.why, had)
	if msg != "" {
		s.logf("%s", msg)
	}
	if isRefusal {
		refused[key] = taskCloseRefusal{updated: c.UpdatedAt, at: now, why: err.Error()}
	}
}

func (s *Service) archiveRetiredTaskAgent(ctx context.Context, a doneTaskAgent, c proto.Session) {
	mid := firstNonEmpty(c.MachineID, a.machine)
	expectGen, hasExpect := idleclose.ExpectedArchiveGen(ctx)
	if !hasExpect {
		var gerr error
		if expectGen, gerr = s.agentArchiveChangedAt(ctx, mid, archiveread.SessionIDOf(c)); gerr != nil {
			return
		}
	}
	var info struct {
		StopCause proto.StopCause `json:"stop_cause"`
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err := s.call(cctx, mid, "session.info", map[string]any{"session_id": a.session}, &info)
	cancel()
	if err != nil {
		s.logf("closed task agent %s/%s: stop provenance unavailable: %v", mid, short(a.session), err)
	}
	c.Capabilities = idleclose.RetiredCapabilities(c.Capabilities, info.StopCause, err == nil)
	rctx, rcancel := s.retirementContext(ctx, mid, idleclose.SessionIDs(c)...)
	defer rcancel()
	linked := s.doneTaskAgentStillLinked(a)
	if a.superseded {
		linked = s.supersededStillLinked(a)
	}
	if rctx.Err() != nil || !linked || s.sessionTodoProtection(mid, c).HasActiveOrUnknownTask() ||
		idleclose.AnySessionID(c, func(sid string) bool { return s.sessionActivityReason(rctx, mid, sid, time.Now()) != "" }) {
		return
	}
	if !a.superseded {
		c.ReadOnlyReason = i18n.T(s.lang(rctx), "hub-agent_archives.task_closed")
	}
	rctx = idleclose.WithAutoArchiveGuard(withArchiveSource(rctx, taskapp.TaskRetiredArchiveSource(a.todo)), expectGen, idleclose.RetirementToken(ctx))
	_, _ = s.persistRetiredArchive(rctx, mid, c, "closed task agent", time.Time{})
}
