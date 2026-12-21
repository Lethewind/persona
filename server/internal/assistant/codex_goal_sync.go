package assistant

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/codexgoal"
	"github.com/nwverse/persona/server/internal/assistant/dispatchguard"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/codexwake"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Codex goal parking follows the wait state of the session's tasks, not the wording of their reports. This book
// keeps the last generation sent to each Agent in memory: a manager restart does one reconciliation for connected
// machines, and the node's durable pause ledger prevents a resume of the owner's own pause.
type goalSyncBook struct {
	mu       sync.Mutex
	sessions codexgoal.DedupeBook
	armed    map[string]bool
	wake     dispatchguard.WakeBook
	terminal codexgoal.Book // the durable suppression of terminal failures
	// wakeFences holds wait episodes whose goal was just resumed for a hub wake, stored with wakeStore (#30468, #33849).
	wakeFences codexgoal.WakeFenceBook
}

func wakeKey(ref SessionRef) codexwake.Key {
	return codexwake.Key{Machine: wireids.MachineID(ref.MachineID), Session: wireids.SessionID(ref.SessionID)}
}

func (s *Service) wakeStore() codexwake.Store {
	store, _ := s.store().(codexwake.Store)
	return store
}

var _ codexwake.Store = (*db.DB)(nil)

// syncCodexGoalsSoon coalesces the several task writes of one review/report. It is not a retry
// timer: it only schedules one comparison after a task change.
func (s *Service) syncCodexGoalsSoon(ctx context.Context) {
	if s.devs == nil {
		return
	}
	s.goalSync.mu.Lock()
	if s.goalSync.armed == nil {
		s.goalSync.armed = map[string]bool{}
	}
	if s.goalSync.armed["all"] {
		s.goalSync.mu.Unlock()
		return
	}
	s.goalSync.armed["all"] = true
	s.goalSync.mu.Unlock()
	runCtx := context.WithoutCancel(ctx)
	time.AfterFunc(todosSettle, func() {
		s.goalSync.mu.Lock()
		delete(s.goalSync.armed, "all")
		s.goalSync.mu.Unlock()
		if err := s.ensureTodosLoaded(runCtx); err != nil {
			return
		}
		s.todos.mu.RLock()
		tasks := make([]Todo, 0, len(s.todos.todos))
		for _, t := range s.todos.todos {
			if t.DoneAt == nil || slices.ContainsFunc(t.Agents, func(a TodoAgent) bool {
				return a.ReleasedAt == nil && a.DismissedAt == nil
			}) {
				tasks = append(tasks, copyTodoLocked(t))
			}
		}
		s.todos.mu.RUnlock()
		for _, t := range tasks {
			s.syncCodexGoalsForTask(runCtx, t)
		}
	})
}

var goalResumeRetryDelay = time.Minute

// taskGoalWait adapts the root Todo to codexgoal's wait-generation identity (legacy query and push sync).
func taskGoalWait(t Todo) (bool, string) {
	var parkAt time.Time
	parked := false
	if p := t.Supervision.parking(); p != nil {
		parked, parkAt = true, p.At
	}
	return codexgoal.WaitGeneration(t.DoneAt != nil, parked, parkAt,
		t.Phase == assistantwire.TaskPhaseWaiting, t.WaitState)
}

// sessionGoalWait is the one pause decision of a session: t as given and every other open task with a live link to
// it, as stored (codexgoal.SessionWaits, #33849). A done task has no say.
func (s *Service) sessionGoalWait(t Todo, machine, session string) (bool, string) {
	var waits codexgoal.SessionWaits
	if t.DoneAt == nil {
		waits.Add(taskGoalWait(t))
	}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	for _, o := range s.todos.todos {
		if o.ID != t.ID && o.DoneAt == nil && slices.ContainsFunc(o.Agents, func(a TodoAgent) bool {
			return a.SessionID == session && a.ReleasedAt == nil && a.DismissedAt == nil && s.canonical(a.MachineID) == machine
		}) {
			waits.Add(taskGoalWait(*o))
		}
	}
	return waits.Wait()
}

// syncCodexGoalsForTask is called after task and supervision writes. It sends only changed generations;
// a failed generation is marked and is not retried by subsequent unrelated task updates.
func (s *Service) syncCodexGoalsForTask(ctx context.Context, t Todo, reconnect ...bool) {
	reconcile := len(reconnect) > 0 && reconnect[0]
	if s.devs == nil {
		return
	}
	for _, a := range t.Agents {
		if a.SessionID == "" || a.ReleasedAt != nil || a.DismissedAt != nil {
			continue
		}
		machine := s.canonical(a.MachineID)
		summary, ok := s.devs.Summary(machine)
		if machine == "" || !ok || !summary.GoalSync {
			continue
		}
		row, listed := s.devs.Session(machine, a.SessionID)
		if !listed || row.Agent != "codex" {
			continue
		}
		ref := SessionRef{MachineID: machine, SessionID: a.SessionID}
		waiting, generation := s.sessionGoalWait(t, machine, a.SessionID)
		s.goalSync.wake.ObserveWait(wakeKey(ref), generation)
		if waiting && row.Goal == nil {
			continue
		}
		generation = cmp.Or(generation, "clear")
		// A terminal failure (dead terminal/thread/goal) is suppressed durably until the session
		// incarnation changes or a sync succeeds; this beats the restart reconciliation retry.
		if s.goalSync.terminal.Suppressed(ctx, s.store(), s.logf, codexgoal.Key(machine, a.SessionID), codexgoal.Incarnation(row)) {
			continue
		}
		if !waiting {
			// The session has left the wait: the wake episode is over, so release its fence promptly. A late
			// snapshot that still waits keeps the fence and is matched by generation below.
			s.goalSync.wakeFences.Clear(ctx, s.wakeStore(), s.logf, ref)
		}
		if waiting && s.goalSync.wakeFences.Fenced(ctx, s.wakeStore(), s.logf, ref, generation, time.Now()) {
			// The goal was just confirmed resumed for the wake this same wait episode started. A pause computed
			// from a pre-clear task snapshot must not land inside the wake work, nor may a reconnect
			// reconciliation re-apply it, in this process or after a manager restart: the fence is stored
			// (#30468, #33849). A genuinely new wait has a new generation; the TTL bounds a lost clear.
			s.logf("task %s: Codex goal pause for %s suppressed by active wake fence generation %s (reconcile=%v)", t.ID, ref.SessionID, generation, reconcile)
			continue
		}
		if !s.goalSync.sessions.ShouldSend(ref, waiting, generation, reconcile) {
			continue
		}
		params := assistantwire.GoalSyncParams{SessionID: wireids.SessionID(a.SessionID), Waiting: waiting, Generation: generation, Reconcile: reconcile}
		if waiting {
			s.goalSync.wake.RememberPark(wakeKey(ref), generation)
		}
		if !waiting && !reconcile {
			generation, err := s.goalSync.wake.Generation(ctx, s.wakeStore(), wakeKey(ref), "")
			if err != nil {
				s.logf("task %s: wake state unavailable: %v", t.ID, err)
				continue
			}
			params.Generation, params.WakeCheck = generation, true
			if _, err := s.resumeCodexGoalForWake(ctx, t, ref, params); err != nil {
				s.logf("task %s: wake goal resume blocked: %v", t.ID, err)
			}
			continue
		}
		callCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
		var reply assistantwire.GoalSyncReply
		err := s.nodeCall(callCtx, machine, assistantwire.NodeGoalSync, params, &reply)
		cancel()
		if err != nil {
			reply = assistantwire.GoalSyncReply{Action: assistantwire.GoalSyncFailed, Error: assistantwire.GoalSyncError(err.Error())}
		}
		if err == nil && reply.Action != assistantwire.GoalSyncFailed {
			// A confirmed transition proves the session is usable again: lift terminal suppression.
			s.goalSync.terminal.Clear(ctx, s.store(), s.logf, codexgoal.Key(machine, a.SessionID))
		}
		s.goalSyncResult(ctx, t, ref, params.Generation, waiting, reply, err, row)
	}
}

func (s *Service) goalSyncResult(ctx context.Context, t Todo, ref SessionRef, generation string, waiting bool, reply assistantwire.GoalSyncReply, callErr error, row proto.Session) {
	failed := callErr != nil || reply.Action == assistantwire.GoalSyncFailed
	s.goalSync.sessions.Record(ref, generation, waiting, failed)
	if !failed {
		return
	}
	detail := strings.TrimSpace(string(reply.Error))
	if callErr != nil {
		detail = callErr.Error()
	}
	if detail == "" {
		detail = "the node did not apply the goal transition"
	}
	s.logf("task %s: Codex goal sync for %s failed once: %s", t.ID, ref.SessionID, detail)
	code, terminal, alert := s.goalSync.terminal.Failed(ctx, s.store(), s.logf, codexgoal.Key(ref.MachineID, ref.SessionID), reply, callErr, clip(detail, 500), generation, codexgoal.Incarnation(row))
	if s.goalSyncReportFailure != nil {
		// Tests observe failures through this hook. The durable pre-send suppression is what keeps
		// restart/reconcile re-entry from reaching here; alert marks a new terminal episode.
		s.goalSyncReportFailure(t, ref, detail)
		return
	}
	if terminal && !alert {
		// This dead session was already reported for the same terminal episode; the durable record
		// survives restarts, so do not wake the supervisor again.
		return
	}
	// The existing check-error channel reaches the task's supervisor without inventing an Agent
	// report or changing its phase. For terminal failures the key is session-stable so the digest
	// dedupes across wait generations; transient failures keep the generation-scoped key.
	key := "codex_goal_sync:" + generation
	if terminal {
		key = "codex_goal_sync:terminal:" + ref.MachineID + ":" + ref.SessionID + ":" + string(code)
	}
	s.signal(superviseSignal{
		Todo: t.ID, Kind: sigCheck, Report: checkErrorReport,
		Key:     key,
		Machine: ref.MachineID, Session: ref.SessionID,
		Detail: i18n.T(s.lang(ctx), "assistant-tasks.codex_goal_sync_failed", i18n.Args{"reason": clip(detail, 500)}),
	})
}

// resumeCodexGoalForWake is the synchronous barrier before an Agent receives a wake. The durable episode survives a
// manager restart; unsupported old nodes retain their previous send behavior. It returns the goal's live status after
// the barrier (codexgoal.GoalAfterWake). A status still paused is the owner's own pause, which no wake resumes.
func (s *Service) resumeCodexGoalForWake(ctx context.Context, t Todo, ref SessionRef, params assistantwire.GoalSyncParams) (goal assistantwire.GoalSyncStatus, err error) {
	var failureCode assistantwire.GoalSyncErrorCode
	fresh := params.Live || !s.goalSync.wake.Resumed(wakeKey(ref), params.Generation) // else the record may answer
	result, err := s.goalSync.wake.RecoverLive(ctx, s.wakeStore(), wakeKey(ref), params.Generation, goalResumeRetryDelay, fresh,
		func(callCtx context.Context, attempt int) error {
			if cur, ok := s.todoNow(t.ID); attempt > 1 && ok && !slices.ContainsFunc(cur.Agents, func(a TodoAgent) bool {
				return a.active() && a.SessionID == ref.SessionID && s.canonical(a.MachineID) == ref.MachineID
			}) {
				return codexwake.ErrUnsupported // the to-do let go of this session since the first attempt (its conversation moved to another engine, #34362)
			}
			params.Retry = attempt > 1
			rpcCtx, cancel := context.WithTimeout(context.WithoutCancel(callCtx), 35*time.Second)
			defer cancel()
			rpcCtx = dispatchguard.WithWakeBypass(rpcCtx)
			var reply assistantwire.GoalSyncReply
			var callErr error
			if s.devs != nil {
				callErr = s.nodeCall(rpcCtx, ref.MachineID, assistantwire.NodeGoalSync, params, &reply)
			} else {
				callErr = s.call(rpcCtx, ref.MachineID, assistantwire.NodeGoalSync, params, &reply)
			}
			if callErr != nil && callerror.GoalSyncUnsupported(callErr) {
				return codexwake.ErrUnsupported
			}
			held, callErr := codexgoal.WakeAttemptError(reply, callErr, params.WakeCheck)
			if callErr == nil {
				s.goalSync.terminal.Clear(callCtx, s.store(), s.logf, codexgoal.Key(ref.MachineID, ref.SessionID))
				s.goalSync.sessions.MarkSucceeded(ref, params.Generation)
				goal = codexgoal.GoalAfterWake(reply.Action == assistantwire.GoalSyncResumed, reply.Goal)
				// Only a confirmed resume needs the same-episode pause fence. An unchanged reply means the goal was
				// already active or is the owner's own pause; there is no restored-active race to fence.
				if reply.Action == assistantwire.GoalSyncResumed {
					s.goalSync.wakeFences.Arm(callCtx, s.wakeStore(), s.logf, ref, params.Generation, time.Now())
				}
				return nil
			}
			failureCode = codexgoal.FailureCode(reply, callErr)
			s.logf("task %s: Codex goal/wake recovery attempt %d/3 of %s failed for %s (wake held=%v): %v", t.ID, attempt, params.Generation, ref.SessionID, held, callErr)
			if !held {
				return nil // the live read itself failed: the send goes as it did before the barrier read anything
			}
			return callErr
		})
	if result.Alert {
		detail := codexwake.TerminalError(result.State)
		var row proto.Session
		if s.devs != nil {
			row, _ = s.devs.Session(ref.MachineID, ref.SessionID)
		}
		s.goalSyncResult(ctx, t, ref, params.Generation, false,
			assistantwire.GoalSyncReply{Action: assistantwire.GoalSyncFailed, Code: failureCode, Error: result.State.LastError}, detail, row)
		if markErr := s.goalSync.wake.MarkAlerted(ctx, s.wakeStore(), result.State); markErr != nil {
			s.logf("task %s: persist wake alert marker: %v", t.ID, markErr)
		}
	}
	return goal, err
}

// goalWakeBeforeSend applies the recovery barrier to ordinary live sends.
func (s *Service) goalWakeBeforeSend(ctx context.Context, device, method string, params any) error {
	if method != DeviceSessionSend && method != DeviceSessionSendOnce {
		return nil
	}
	p, ok := params.(map[string]any)
	if !ok {
		return nil
	}
	sid, _ := p["session_id"].(string)
	if sid == "" {
		return nil
	}
	machine := s.canonical(device)
	var row proto.Session
	var listed bool
	if s.devs != nil {
		row, listed = s.devs.Session(machine, sid)
	} else {
		row, listed = s.session(ctx, machine, sid)
	}
	if !listed || row.Agent != "codex" {
		return nil
	}
	if s.devs != nil {
		if summary, ok := s.devs.Summary(machine); !ok || !summary.GoalSync {
			return nil
		}
	}
	t, ok := s.openTodoOfAgent(machine, sid)
	if !ok {
		return nil
	}
	waiting, _ := taskGoalWait(t)
	goalPaused := row.Goal != nil && row.Goal.Status == proto.GoalPaused
	ref := SessionRef{MachineID: machine, SessionID: sid}
	knownPark, knownErr := s.goalSync.wake.Known(ctx, s.wakeStore(), wakeKey(ref))
	if knownErr != nil {
		return knownErr
	}
	// The cached row and the remembered park decide only whether the terminal check is owed: a hub wake always has the
	// node read the live goal first (#33849). The owner's own card answer keeps the cached decision.
	required, live := dispatchguard.WakeRequired(waiting, knownPark, goalPaused), !devicewire.IsOwnerAnswer(ctx)
	if !required && !live {
		return nil
	}
	_, wait := s.sessionGoalWait(t, machine, sid) // what a pause would carry; "" while another linked task works
	generation, err := s.goalSync.wake.RetryGeneration(ctx, s.wakeStore(), wakeKey(ref), wait)
	if err != nil {
		return err
	}
	paramsSync := assistantwire.GoalSyncParams{SessionID: wireids.SessionID(sid), Waiting: false,
		Generation: generation, WakeCheck: required, Live: live}
	goal, err := s.resumeCodexGoalForWake(ctx, t, ref, paramsSync)
	if err != nil {
		return err
	}
	// A hub wake resumes every pause but the owner's own, so a goal still paused after the barrier is an owner
	// manual pause (or an old node that reports no status, where the entry snapshot stands in): append the guard
	// line so the woken Agent does not read "goal paused" as a stop order (#30468). Owner card answers are the
	// owner's own words and must never be annotated.
	if codexgoal.PausedAfterWake(goal, goalPaused) && live {
		if text, _ := p["text"].(string); text != "" {
			p["text"] = codexgoal.AppendPausedGoalWakeGuidance(text)
		}
	}
	return nil
}

// reconcileCodexGoalsForMachine runs after a node connects. Unlike ordinary updates it may ask once
// more for a failed generation, because the node may have restarted and its app-server route changed.
func (s *Service) reconcileCodexGoalsForMachine(ctx context.Context, machine string) {
	if s.devs == nil || !s.todosLoaded() {
		return
	}
	machine = s.canonical(machine)
	s.todos.mu.RLock()
	var tasks []Todo
	for _, t := range s.todos.todos {
		for _, a := range t.Agents {
			if s.canonical(a.MachineID) == machine && a.ReleasedAt == nil && a.DismissedAt == nil {
				tasks = append(tasks, copyTodoLocked(t))
				break
			}
		}
	}
	s.todos.mu.RUnlock()
	for _, t := range tasks {
		s.syncCodexGoalsForTask(ctx, t, true)
	}
}
