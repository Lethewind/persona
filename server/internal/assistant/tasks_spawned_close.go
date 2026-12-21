package assistant

import (
	"cmp"
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/proto"
)

// Retiring finished task_spawn sub-sessions while their parent to-do stays open (#13578).
// A spawned session shares the parent's to-do (task_spawn.go) and previously stayed open until
// the parent to-do closed (tasks_close.go) or hours of quiet on the whole to-do (tasks_idle.go).
// Once a spawned session has reported done (or reached WorkDone), has no pending question,
// queued input, or background work, and stays quiet for spawnedCloseIdle, the same guarded stop
// retires its TUI while keeping its transcript and to-do link intact for resume.

// spawnedCloseIdle is how long a completed task_spawn session must stay quiet before retiring.
var spawnedCloseIdle = 45 * time.Second

// spawnedDoneBook remembers when each task_spawn session reported completion (in memory).
// Any follow-up message (agent_send, user_spoke) or non-done report clears the entry.
type spawnedDoneBook = idleclose.DoneBook

func (s *Service) noteSpawnedDone(machine, session string, at time.Time) {
	s.spawnedDone.Note(s.canonical(machine), session, at)
}

func (s *Service) clearSpawnedDone(machine, session string) {
	s.spawnedDone.Clear(s.canonical(machine), session)
}

type spawnedTaskAgent struct {
	todo, machine, session string
}

// openSpawnedAgents returns active source="spawned" agents attached to currently open tasks.
func (s *Service) openSpawnedAgents() []spawnedTaskAgent {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	var out []spawnedTaskAgent
	for _, t := range s.todos.todos {
		if t.Origin == "" || t.DoneAt != nil {
			continue
		}
		for _, a := range t.Agents {
			if a.Source != "spawned" || a.ReleasedAt != nil || a.DismissedAt != nil {
				continue
			}
			out = append(out, spawnedTaskAgent{todo: t.ID, machine: a.MachineID, session: a.SessionID})
		}
	}
	return out
}

// spawnedTaskAgentStillEligible rechecks task ownership and completion state right before stopping.
func (s *Service) spawnedTaskAgentStillEligible(a spawnedTaskAgent, doneAt time.Time, byWork bool) bool {
	if !byWork {
		got, ok := s.spawnedDone.Get(a.machine, a.session)
		if !ok || !sameTaskCompletion(got, doneAt) {
			return false
		}
	}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	t := s.todos.todos[a.todo]
	if t == nil || t.Origin == "" || t.DoneAt != nil {
		return false
	}
	for _, link := range t.Agents {
		if link.MachineID == a.machine && link.SessionID == a.session &&
			link.Source == "spawned" && link.ReleasedAt == nil && link.DismissedAt == nil {
			return true
		}
	}
	return false
}

// closeDoneSpawnedAgents retires completed, idle task_spawn sessions while their shared to-do stays open.
// Transcripts, launch state, and to-do links remain intact so any retired session can be resumed later.
func (s *Service) closeDoneSpawnedAgents(ctx context.Context, refused taskCloseRefused, seen doneSeen) {
	if !s.todosLoaded() {
		return
	}
	agents := s.openSpawnedAgents()
	if len(agents) == 0 {
		clear(seen)
		s.spawnedDone.Prune(nil)
		return
	}
	now, reachable, lists, active := time.Now(), s.reachableDeviceMap(ctx), map[string]map[string]proto.Session{}, make(map[[2]string]bool, len(agents))
	type spawnedRow struct {
		a      spawnedTaskAgent
		key    [2]string
		c      proto.Session
		doneAt time.Time
		byWork bool
		w      doneSeenAgent
	}
	var ready []spawnedRow
	for _, a := range agents {
		key := [2]string{a.machine, a.session}
		active[key] = true
		if _, ok := reachable[a.machine]; !ok {
			continue
		}
		c, ok := s.doneTaskAgentRow(ctx, lists, doneTaskAgent{todo: a.todo, machine: a.machine, session: a.session})
		if !ok {
			continue
		}
		doneAt, reported := s.spawnedDone.Get(a.machine, a.session)
		byWork := false
		if !reported && c.Work != nil && c.Work.Phase == proto.WorkDone && c.Work.RetiredAt.IsZero() {
			doneAt = cmp.Or(c.Work.TurnAt, c.Work.At, c.UpdatedAt)
			byWork = !doneAt.IsZero()
		}
		if !reported && !byWork {
			delete(seen, key)
			continue
		}
		ready = append(ready, spawnedRow{a: a, key: key, c: c, doneAt: doneAt, byWork: byWork, w: seen.see(key, doneAt, c, now, false)})
	}
	for _, item := range ready {
		a, key, c, doneAt, byWork, w := item.a, item.key, item.c, item.doneAt, item.byWork, item.w
		if seen.resumedFor(a.machine, c, w) {
			continue
		}
		skipRun := a.session
		if byWork {
			skipRun = "" // persisted WorkDone retains first-running restart grace
		}
		since := seen.sinceFor(a.machine, c, doneAt, skipRun)
		startupBlocked := now.Sub(seen.sinceFor(a.machine, c, doneAt, a.session)) >= spawnedCloseIdle && idleclose.BlockedAtTaskStartup(c)
		if (!startupBlocked && !idleclose.RetirableAfter(c, since, now, spawnedCloseIdle)) ||
			s.autoRetireBlocked(ctx, refused, a.machine, c, now, a.todo) || !s.spawnedTaskAgentStillEligible(a, doneAt, byWork) {
			continue
		}
		if startupBlocked {
			cards := s.taskStartupScreenCards(a.machine, a.session)
			if len(cards) == 0 || len(cards) < c.PendingInteractions || !s.stopTaskStartup(ctx, refused, doneTaskAgent{todo: a.todo, machine: a.machine, session: a.session}, c, cards, now) {
				continue
			}
		} else if !s.retireAgent(ctx, refused, "spawned "+a.todo, a.machine, c, now) {
			continue
		}
		w.stopped, w.running, w.lastStop = true, time.Time{}, now
		seen[key] = w
		s.clearSpawnedDone(a.machine, a.session)
	}
	seen.prune(active)
	s.spawnedDone.Prune(active)
}
