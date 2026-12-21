package assistant

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Independent of the task's estimate: no observed activity or scheduled resumption.
const superviseAllStoppedAfter = 30 * time.Minute

type superviseGroup struct {
	tasks    []Todo
	sessions []proto.Session
	proven   map[[2]string]bool
	unknown  bool // a failed read, not evidence that the signal no longer holds
}

// allStoppedTasks follows persisted worker links in both directions, including
// siblings. A supervisor reference also covers assistant conversations linked to
// a task. Plans only supply source/via when linking; no plan-history read is needed.
func allStoppedTasks(t Todo, tasks []Todo) []Todo {
	if !slices.ContainsFunc(tasks, func(task Todo) bool { return task.ID == t.ID }) {
		tasks = append(slices.Clone(tasks), t)
	}
	return allStoppedTaskGroups(tasks)[t.ID]
}

// Build the topology once per watch, not once per To-do. No machine calls here.
func allStoppedTaskGroups(tasks []Todo) map[string][]Todo {
	byID := make(map[string]Todo, len(tasks))
	for _, task := range tasks {
		if task.DoneAt == nil {
			byID[task.ID] = task
		}
	}
	comps := taskapp.ConnectedTaskComponents(len(tasks), func(i int) (string, bool, string, int, func(int) (string, string, string, string, bool)) {
		task, sup := tasks[i], ""
		if task.Supervision != nil {
			sup = task.Supervision.Supervisor
		}
		return task.ID, task.DoneAt == nil, sup, len(task.Agents), func(j int) (string, string, string, string, bool) {
			a := task.Agents[j]
			return a.MachineID, a.SessionID, a.Source, a.Via, a.active()
		}
	})
	return taskapp.GroupValuesByComponents(comps, byID)
}

// allStoppedSignal is pure so historical snapshots exercise the production rule.
// Missing/offline current members are not evidence of a stop (orphanSignal owns
// those). A completed or intentionally parked task never raises this signal.
func allStoppedSignal(t Todo, tasks []Todo, sessions []proto.Session, now time.Time, proven ...map[[2]string]bool) (superviseSignal, bool) {
	if t.Supervision == nil || t.DoneAt != nil {
		return superviseSignal{}, false
	}
	group := allStoppedTasks(t, tasks)
	members, ok := taskapp.CollectAllStoppedMembers(sessions, len(group), func(i int) (bool, string, map[[2]string]bool, int, func(int) (string, string, bool)) {
		task := group[i]
		return task.DoneAt != nil || task.Cancelled(), task.Supervision.state(task), supersededAgents(task, sessions), len(task.Agents), func(j int) (string, string, bool) {
			a := task.Agents[j]
			return a.MachineID, a.SessionID, a.active()
		}
	})
	if !ok {
		return superviseSignal{}, false
	}
	var closedProven map[[2]string]bool
	if len(proven) > 0 {
		closedProven = proven[0]
	}
	extra := ""
	if holders := taskSettleHolders(t, sessions, closedProven, nil); holders != "" {
		extra = "settle held by: " + holders
	} else if t.Supervision != nil && t.Supervision.ResumedAt != nil {
		extra = "awaiting completion judgment for latest round"
	}
	key, detail, minutes, ok := taskapp.AllStoppedSummary(members, sessions, now, superviseAllStoppedAfter, extra, closedProven)
	if !ok {
		return superviseSignal{}, false
	}
	return superviseSignal{Todo: t.ID, Kind: sigAllStopped, Key: key, Detail: detail, Minutes: minutes}, true
}

type allStoppedBatchKey struct{}
type allStoppedChecks map[string]superviseSignal

// Validate a digest batch before its first delivery. Waking the leader with one
// copy must not invalidate the copy its own supervisor is about to receive.
// The context lasts only for this dispatch; retries and queue drains check again.
func (s *Service) allStoppedBatch(ctx context.Context, signals []superviseSignal) (context.Context, []superviseSignal, []superviseSignal) {
	checks := allStoppedChecks{}
	if !slices.ContainsFunc(signals, func(g superviseSignal) bool { return g.Kind == sigAllStopped }) {
		return ctx, signals, nil
	}
	known := s.ensureTodosLoaded(ctx) == nil
	var ready, retry []superviseSignal
	tasks := s.todosWhere(ctx, "*", func(t *Todo) bool { return t.DoneAt == nil })
	groups := allStoppedTaskGroups(tasks)
	lists := machineSessions{}
	now := time.Now()
	for _, g := range signals {
		if g.Kind != sigAllStopped {
			ready = append(ready, g)
			continue
		}
		if !known {
			retry = append(retry, g)
			continue
		}
		checks[g.id()] = superviseSignal{}
		if t, ok := s.todoNow(g.Todo); ok {
			group := s.allStoppedGroup(ctx, t, groups[t.ID], lists)
			if group.unknown {
				retry = append(retry, g)
				continue
			}
			if fresh, holds := allStoppedSignal(t, group.tasks, group.sessions, now, group.proven); holds && fresh.Key == g.Key {
				checks[g.id()] = fresh
			}
		}
		ready = append(ready, g)
	}
	return context.WithValue(ctx, allStoppedBatchKey{}, checks), ready, retry
}

func (s *Service) checkedAllStopped(ctx context.Context, t Todo, g superviseSignal) (superviseSignal, bool) {
	if checks, ok := ctx.Value(allStoppedBatchKey{}).(allStoppedChecks); ok {
		if fresh, found := checks[g.id()]; found {
			return fresh, fresh.Kind == sigAllStopped && fresh.Key == g.Key
		}
	}
	tasks := s.todosWhere(ctx, "*", func(t *Todo) bool { return t.DoneAt == nil })
	group := s.allStoppedGroup(ctx, t, tasks, machineSessions{})
	fresh, holds := allStoppedSignal(t, group.tasks, group.sessions, time.Now(), group.proven)
	return fresh, !group.unknown && holds && fresh.Key == g.Key
}

// allStoppedGroup shares the watch's machine-list cache. Overlay the manager's
// ledger: a node list can predate a newly scheduled wake or a decision card.
func (s *Service) allStoppedGroup(ctx context.Context, t Todo, tasks []Todo, lists machineSessions) superviseGroup {
	group := superviseGroup{tasks: allStoppedTasks(t, tasks)}
	for _, task := range group.tasks {
		if task.Supervision != nil && (task.Supervision.state(task) == reviewParked || task.Supervision.state(task) == reviewPending) {
			return group // already known to be ineligible; no read is needed
		}
	}
	if !s.loadWork(ctx) {
		group.unknown = true
		return group // no evidence, not "no wakes"
	}
	s.accept.mu.Lock()
	cardsKnown := s.loadAcceptLocked(ctx)
	s.accept.mu.Unlock()
	if !cardsKnown {
		group.unknown = true
		return group // a failed card-ledger read is not "no pending answers"
	}
	machines, links := map[string]bool{}, make([]map[[2]string]bool, len(group.tasks)) // each task's linked sessions
	for i, task := range group.tasks {
		links[i] = map[[2]string]bool{}
		if a, ok := s.askCopy(task.ID); ok && decideAsk(&a) && !acceptAskStale(&a, task) &&
			a.AcceptedAt.IsZero() && a.Recommend != "" {
			return group // a current, answerable task-decision card still waits for the owner
		}
		for _, a := range task.Agents {
			if a.active() {
				machines[a.MachineID] = true
				links[i][[2]string{a.MachineID, a.SessionID}] = true
				if _, seen := lists[a.MachineID]; !seen {
					list, err := s.sessions(ctx, a.MachineID)
					lists[a.MachineID] = machineList{list: list, err: err}
				}
			}
		}
	}
	for machine := range machines {
		if !s.machineFresh(machine) {
			group.unknown = true
			continue
		}
		list := lists[machine]
		if list.err != nil {
			group.unknown = true
			continue
		}
		for i := range list.list {
			row := &list.list[i]
			if len(roundbind.Owners(*row, list.list, links)) == 0 {
				continue // no full-machine row copies for every supervised task
			}
			c := *row
			if c.BackgroundWorking || backgroundRunning(c) {
				if at := s.lastProgressAt(c.MachineID, c.SessionID); at.After(c.UpdatedAt) {
					c.UpdatedAt = at
				}
			}
			if e, ok := s.workEntry([2]string{c.MachineID, c.SessionID}); ok {
				w := e.Work
				wake := time.Time{}
				if e.WakeAt != nil {
					wake = *e.WakeAt
				}
				w.WakeAt, w.InteractionID, w.TurnAt = wake, wireids.InteractionID(e.InteractionID), e.TurnAt
				c.Work = &w
			}
			group.sessions = append(group.sessions, c)
		}
	}
	group.proven = roundbind.ProvenByTask(group.sessions, links, func(i int, own []proto.Session) roundbind.RoundProofs {
		return s.roundProofs(ctx, group.tasks[i], own)
	})
	return group
}
