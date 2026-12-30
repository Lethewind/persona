package book

import (
	"cmp"
	"slices"
	"time"
)

// RecordAgentLink preserves the start of a continuing round and any older snapshot
// fields omitted by a relink. The caller holds the book lock.
func (t *Todo) RecordAgentLink(link TodoAgent) time.Time {
	for i := range t.Agents {
		current := &t.Agents[i]
		if current.MachineID != link.MachineID || current.SessionID != link.SessionID {
			continue
		}
		var prior time.Time
		if current.Active() && t.DoneAt == nil {
			prior = current.LinkedAt
		}
		current.ReleasedAt, current.DismissedAt = nil, nil
		current.Source, current.Via, current.LinkedAt = link.Source, link.Via, link.LinkedAt
		current.Title = cmp.Or(link.Title, current.Title)
		current.Cwd = cmp.Or(link.Cwd, current.Cwd)
		current.Agent = cmp.Or(link.Agent, current.Agent)
		current.StartError = link.StartError
		return prior
	}
	t.Agents = append(t.Agents, link)
	return time.Time{}
}

func (t *Todo) HasRunningAgent() bool {
	return slices.ContainsFunc(t.Agents, func(a TodoAgent) bool { return a.Active() && a.StartError == "" })
}

func (t *Todo) runningBeforeRelease() bool {
	if t.DoneAt != nil || t.StartError != "" {
		return false
	}
	if t.Supervision != nil {
		switch t.Supervision.State {
		case ReviewParked, ReviewNeedsUser, ReviewUserCheck, ReviewPending, "timed_out", "timeout_closing", ReviewCancelled:
			return false
		}
	}
	return t.HasRunningAgent()
}

// ReleaseSession advances local state only when the final running agent leaves.
// For a durable link the writer publishes the store's revision separately.
func (t *Todo) ReleaseSession(machine, session string, at, updated time.Time, local bool) bool {
	released, running := false, false
	for i := range t.Agents {
		a := &t.Agents[i]
		if a.MachineID != machine || a.SessionID != session || a.ReleasedAt != nil {
			continue
		}
		if !released && local {
			running = t.runningBeforeRelease()
		}
		a.ReleasedAt = &at
		t.UpdatedAt = updated
		released = true
	}
	if running && !t.HasRunningAgent() {
		t.StateRevision++
	}
	return released
}

func ApplyLinkRevisions(rows map[string]*Todo, revisions map[string]int64) {
	for id, revision := range revisions {
		if row := rows[id]; row != nil {
			row.StateRevision = max(row.StateRevision, revision)
		}
	}
}
