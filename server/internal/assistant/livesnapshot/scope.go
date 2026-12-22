package livesnapshot

import (
	"slices"

	"github.com/nwverse/persona/server/internal/prompts"
)

// Scope selects rows from the cached snapshot. A named conversation sees tasks it assigned or supervises.
// An empty scope sees every conversation and personal to-dos. The selected lists do not share the cached slices.
func Scope(snap prompts.Snapshot, scope string) prompts.Snapshot {
	mine := func(o prompts.SnapshotOwner) bool { return owns(scope, o) }
	snap.Scoped = scope != ""
	if snap.Scoped || snap.NoOverview {
		snap.NoOverview, snap.OpenTodosTotal = true, 0
		snap.NoPhone, snap.Apps = true, nil
		snap.KB, snap.Routines, snap.RoutinesTotal = "", nil, 0
		snap.Needs, snap.Unread, snap.Awaiting, snap.Waiting = nil, nil, nil, nil
		snap.Done, snap.Muted, snap.Working = nil, nil, nil
	}
	// Count unstarted tasks even when active work fills all the detail slots. The same
	// IDs must stay out of the index or their titles and links would still use the budget.
	skipIndex := map[string]bool{}
	var unstarted int
	// A long-running task can close today. Rank history by close time, after ownership and before the detail cap.
	var closed []prompts.SnapshotTask
	snap.Tasks, _ = firstOf(snap.Tasks, TaskLimit, func(t prompts.SnapshotTask) bool {
		if !mine(t.Owner) {
			return false
		}
		if t.ClosedAt != nil {
			closed = append(closed, t)
			return false
		}
		if !t.Unstarted {
			return true
		}
		skipIndex[t.ID] = true
		unstarted++
		return unstarted <= unstartedLimit
	})
	slices.SortStableFunc(closed, func(a, b prompts.SnapshotTask) int { return b.ClosedAt.Compare(*a.ClosedAt) })
	snap.Tasks = append(snap.Tasks, closed[:min(len(closed), closedLimit, TaskLimit-len(snap.Tasks))]...)
	for _, t := range snap.Tasks {
		delete(skipIndex, t.ID)
	}
	snap.UnstartedHidden = len(skipIndex)
	for i := range snap.Tasks {
		t := &snap.Tasks[i]
		if snap.Scoped || (t.Unstarted && snap.UnstartedHidden > 0) {
			skipIndex[t.ID] = true // the selected preview already has a detail row
		}
		if snap.Scoped {
			t.OriginID, t.OriginTitle, t.OriginLink = "", "", ""
			t.SupervisedElsewhere = false
		}
	}
	snap.Approvals, _ = firstOf(snap.Approvals, approvalLimit, func(a prompts.SnapshotApproval) bool { return mine(a.Owner) })
	var accepts int
	snap.Unaccepted, accepts = firstOf(snap.Unaccepted, acceptLimit, func(a prompts.SnapshotAccept) bool { return mine(a.Owner) })
	if snap.Scoped {
		snap.UnacceptedTotal = accepts
	}
	snap.OpenTodos, _ = firstOf(snap.OpenTodos, OpenTodoLimit, func(t prompts.SnapshotOpenTodo) bool {
		return mine(t.Owner) && !skipIndex[t.ID]
	})
	return snap
}

// Background keeps the task roster for supervision but leaves the owner's unread chats and Start cards to main.
func Background(snap prompts.Snapshot) prompts.Snapshot {
	snap.Plans, snap.PlansTotal, snap.Chats, snap.NoOverview = nil, 0, nil, true
	return snap
}

// owns reports whether a conversation scoped to scope lists what o owns. A personal to-do has neither an origin nor a
// supervisor, so only an unscoped snapshot ("") lists it.
func owns(scope string, o prompts.SnapshotOwner) bool {
	return scope == "" || o.Origin == scope || o.Supervisor == scope
}

// Direct is snap for the direct prompt profile's snapshot: Scope applied when scoped, and the to-do index cut to the
// failed starts scope owns (the only rows the direct snapshot reads from it), taken before Scope, which drops a to-do
// from the index when its task has a detail row the direct snapshot never shows.
func Direct(snap prompts.Snapshot, scope string, scoped bool) prompts.Snapshot {
	if !scoped {
		return snap
	}
	failed, _ := firstOf(snap.OpenTodos, OpenTodoLimit, func(t prompts.SnapshotOpenTodo) bool { return t.Failed && owns(scope, t.Owner) })
	snap = Scope(snap, scope)
	snap.OpenTodos = failed
	return snap
}

const (
	TaskLimit      = 12  // detailed task rows
	OpenTodoLimit  = 100 // compact index rows
	closedLimit    = 2   // most recent completions and cancellations combined
	unstartedLimit = 3   // unstarted tasks within the detail limit
	approvalLimit  = 10  // oldest tasks waiting for approval
	acceptLimit    = 8   // oldest tasks waiting to be verified
)

// firstOf is a new list of the first limit items of list that keep takes, and how many it takes in all.
func firstOf[T any](list []T, limit int, keep func(T) bool) ([]T, int) {
	var out []T
	n := 0
	for _, x := range list {
		if keep(x) {
			if n++; len(out) < limit {
				out = append(out, x)
			}
		}
	}
	return out, n
}

// MarkAskedBy is snap.Asked with the questions conversation machine/self asked marked Mine: only those are its to
// judge and close (#18759). A new list: asked is the cached snapshot's.
func MarkAskedBy(asked []prompts.SnapshotAsked, machine, self string) []prompts.SnapshotAsked {
	out := slices.Clone(asked)
	for i := range out {
		out[i].Mine = self != "" && out[i].Asker == self && out[i].AskerMachine == machine
	}
	return out
}

// Visible applies the current privacy policy to a shared snapshot before either
// prompt profile selects rows. A policy change can outlive the source read.
func Visible(s prompts.Snapshot, hidden map[string]bool, privateSpace func(string) bool) prompts.Snapshot {
	s.MatterHealth = nil // only AddRadar can project this inventory
	if len(hidden) == 0 && privateSpace == nil {
		return s
	}
	visible := func(o prompts.SnapshotOwner) bool { return visibleOwner(hidden, o) }
	s.Tasks, _ = firstOf(s.Tasks, len(s.Tasks), func(t prompts.SnapshotTask) bool { return visible(t.Owner) })
	s.OpenTodos, _ = firstOf(s.OpenTodos, len(s.OpenTodos), func(t prompts.SnapshotOpenTodo) bool { return visible(t.Owner) })
	s.Approvals, _ = firstOf(s.Approvals, len(s.Approvals), func(a prompts.SnapshotApproval) bool { return visible(a.Owner) })
	s.Unaccepted, _ = firstOf(s.Unaccepted, len(s.Unaccepted), func(a prompts.SnapshotAccept) bool { return visible(a.Owner) })
	s.Asked, _ = firstOf(s.Asked, len(s.Asked), func(a prompts.SnapshotAsked) bool { return !hidden[a.Asker] })
	s.Plans, _ = firstOf(s.Plans, len(s.Plans), func(p prompts.SnapshotPlan) bool {
		return !slices.ContainsFunc(p.Supervisors, func(id string) bool { return hidden[id] })
	})
	if privateSpace != nil {
		for _, rows := range []*[]prompts.SnapshotAgent{&s.Needs, &s.Unread, &s.Awaiting, &s.Waiting, &s.Done, &s.Muted, &s.Working} {
			*rows, _ = firstOf(*rows, len(*rows), func(a prompts.SnapshotAgent) bool { return a.Space == "" || !privateSpace(a.Space) })
		}
	}
	return s
}

// Visitor is snap as a conversation has it: for a private-DM visitor's (larkxdm/visitor.go), the work it shares stays, the owner's
// own life does not (their chats and calendar, phone and apps, follow-ups, routines and missed runs, plan cards, what
// the Inbox follows, notifications, questions, source syncs and the knowledge base's digest).
func Visitor(snap prompts.Snapshot, visitor bool) prompts.Snapshot {
	if !visitor {
		return snap
	}
	snap.Chats, snap.Calendar, snap.NoPhone, snap.Apps, snap.PhoneOnline, snap.KB, snap.SourceSync = nil, nil, true, nil, false, "", nil
	snap.Followups, snap.FollowupsTotal, snap.Routines, snap.RoutinesTotal, snap.Missed, snap.MissedTotal = nil, 0, nil, 0, nil, 0
	snap.Plans, snap.PlansTotal, snap.FollowingEnabled, snap.Following, snap.FollowingTotal = nil, 0, false, nil, 0
	snap.Notified, snap.NotifiedTotal, snap.NotifiedUnavailable, snap.Asked, snap.MatterHealth = nil, 0, false, nil, nil
	return snap
}
