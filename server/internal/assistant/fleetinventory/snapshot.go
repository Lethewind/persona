package fleetinventory

import (
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ChangedMachines returns machines whose session list needs to be refreshed.
func ChangedMachines(old, now map[string]assistantwire.SessionView) []string {
	var out []string
	add := func(mid string) {
		if !slices.Contains(out, mid) {
			out = append(out, mid)
		}
	}
	for id, v := range now {
		o, ok := old[id]
		if !ok || !SameListView(o, v) {
			add(v.MachineID)
			if ok {
				add(o.MachineID)
			}
		}
	}
	for id, o := range old {
		if _, ok := now[id]; !ok {
			add(o.MachineID)
		}
	}
	return out
}

// SameListView compares the fields that drive session list refreshes for a matched session ID.
// Direction changes are published by the direction tree.
func SameListView(a, b assistantwire.SessionView) bool {
	return a.MachineID == b.MachineID && a.Title == b.Title && a.Archived == b.Archived && a.ListedInAgents == b.ListedInAgents &&
		a.Origin == b.Origin && a.OriginRef == b.OriginRef && a.OpenedBy == b.OpenedBy && a.Supervising == b.Supervising &&
		(a.Direction != nil) == (b.Direction != nil) &&
		slices.Equal(a.Tags, b.Tags) && slices.Equal(a.Queued, b.Queued) &&
		slices.EqualFunc(a.Undelivered, b.Undelivered, sameUndelivered) && sameModelPick(a.ModelPick, b.ModelPick)
}

// UnreadInputsChanged reports whether a snapshot changed what the lists' Unread projection reads of it, so every list
// is told again: the supervised tasks' quiet Unread, read with no rule on, and, only while an opt-in quiet rule is on
// (rulesOn), the readiness, profile protection and inbox ownership AssistantProtected reads. With every rule off no
// row reads them, and a list told again unchanged is a whole list copied for nothing.
func UnreadInputsChanged(rulesOn, oldReady, ready bool, old, cur *assistantwire.Profile, oldInbox, inbox map[string]bool) bool {
	if (old != nil && old.SupervisedTasksQuietUnread) != (cur != nil && cur.SupervisedTasksQuietUnread) {
		return true
	}
	return rulesOn && (oldReady != ready || ProfileProtectionChanged(old, cur) || InboxChanged(oldInbox, inbox))
}

// ProfileProtectionChanged reports whether profile fields governing Unread quiet/protection rules changed.
func ProfileProtectionChanged(old, cur *assistantwire.Profile) bool {
	if old == cur {
		return false
	}
	if old == nil || cur == nil {
		return true
	}
	samePtr := func(a, b *string) bool {
		return a == b || (a != nil && b != nil && *a == *b)
	}
	return old.Main != cur.Main ||
		old.SupervisedTasksQuietUnread != cur.SupervisedTasksQuietUnread ||
		!samePtr(old.BackgroundSupervisor, cur.BackgroundSupervisor) ||
		!slices.Equal(old.PinnedConversations, cur.PinnedConversations)
}

// InboxChanged reports whether the set of inbox-owned agent session IDs changed.
func InboxChanged(old, cur map[string]bool) bool {
	if len(old) != len(cur) {
		return true
	}
	for k, v := range cur {
		if old[k] != v {
			return true
		}
	}
	return false
}

func sameModelPick(a, b *proto.ModelPick) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func sameUndelivered(a, b proto.UndeliveredMessage) bool {
	sameNext := a.NextAt == b.NextAt || a.NextAt != nil && b.NextAt != nil && a.NextAt.Equal(*b.NextAt)
	return a.ID == b.ID && a.Text == b.Text && a.Images == b.Images && a.State == b.State &&
		a.Attempts == b.Attempts && a.Error == b.Error && a.DeleteOnly == b.DeleteOnly && a.Queued == b.Queued &&
		a.Computer == b.Computer && a.Reason == b.Reason && a.Ahead == b.Ahead && a.Behind == b.Behind &&
		a.BlockedBy == b.BlockedBy && a.Blocker == b.Blocker && a.BackgroundTasksCount == b.BackgroundTasksCount &&
		a.At.Equal(b.At) && a.Since.Equal(b.Since) && a.Deadline.Equal(b.Deadline) && sameNext &&
		slices.EqualFunc(a.BackgroundTasks, b.BackgroundTasks, func(a, b proto.BlockingBackgroundTask) bool {
			return a.Description == b.Description && a.StartedAt.Equal(b.StartedAt)
		})
}

// WithProvisional is seeded, the session views read from durable metadata before the first complete snapshot, with
// the cached views of the sessions it does not know kept: a partial snapshot's provisional views stay until a complete
// report replaces them, and a later seed still improves the views an earlier one made (#29441).
func WithProvisional(seeded, cached map[string]assistantwire.SessionView) map[string]assistantwire.SessionView {
	for id, v := range cached {
		if _, ok := seeded[id]; !ok {
			seeded[id] = v
		}
	}
	return seeded
}
