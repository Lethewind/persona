package fleetstate

import (
	"time"

	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/proto"
)

// AgentState maps a host status plus Persona's own knowledge onto the unified states:
//
//	herdr blocked, or a pending question / plan / permission  → needs_you (red)
//	herdr working                                              → working
//	herdr done (finished, unseen in herdr) and not seen in the app since it finished → unread (green)
//	herdr idle (seen in herdr), or done but seen in the app    → idle (gray)
func AgentState(sess proto.Session, seenAt time.Time) string {
	if sess.PendingInteractions > 0 || sess.Status == proto.StatusBlocked {
		return proto.StateNeedsYou
	}
	switch sess.Status {
	case proto.StatusWorking:
		return proto.StateWorking
	case proto.StatusDone:
		// Archived sessions are at least read: never surface an archived turn as unread.
		// The transcript stops changing when the turn ends, so updated_at is when it finished.
		if sess.Archived || SeenFinishedTurn(sess.UpdatedAt, seenAt) {
			return proto.StateIdle
		}
		return proto.StateUnread
	case proto.StatusIdle:
		return proto.StateIdle
	case proto.StatusInterrupted:
		// Older clients infer the restart remedy from interrupted/unknown
		// when the node supplies no state. Keep that wire pair alongside
		// the computed restart view. Unknown still blocks maintenance.
		if sess.State == proto.StateNeedsYou {
			return proto.StateNeedsYou
		}
		if sess.Starting || sess.State == proto.StateWorking || todoruntime.BackgroundRunning(sess) {
			return proto.StateWorking
		}
		if sess.State == proto.StateOffline {
			return proto.StateOffline
		}
		return proto.StateUnknown
	case proto.StatusOffline:
		return proto.StateOffline
	}
	return proto.StateUnknown
}

// SeenFinishedTurn reports whether the app has seen the turn, allowing for timestamp skew.
func SeenFinishedTurn(updated, seen time.Time) bool {
	return !seen.IsZero() && !seen.Before(updated.Add(-2*time.Second))
}

// BackgroundState is a session's state once its background work counts (#2228): a Claude whose turn ended while its
// non-daemon commands, subagents, Monitors or workflows still run is working (with BackgroundWorking set), not plainly
// "Unread" or "Idle" — they wake it with their results and can block process recycling until they end. Needs-you stays
// first; a stopped one (offline) has nothing running. Callers that gate on foreground turns (scheduled runs, turn
// watchers, finished pushes) check Status or !BackgroundWorking so background tasks do not suppress them.
// Background commands the node found stalled, with nothing else running, do not make it working (#16418): they keep
// their rows and background_stalled_since for a look, and the finished turn settles.
func BackgroundState(state string, sess proto.Session) string {
	if !todoruntime.BackgroundRunning(sess) {
		return state
	}
	switch state {
	case proto.StateUnread, proto.StateIdle, proto.StateUnknown:
		if BackgroundStalledShellOnly(sess) {
			return state
		}
		return proto.StateWorking
	}
	return state
}

// StalledAfterTurn: an agent's finished turn that BackgroundState left as it was for its stalled background commands
// alone (BackgroundStalledShellOnly): its row keeps background_stalled_since though it is not background_working.
func StalledAfterTurn(sess proto.Session) bool {
	switch sess.State {
	case proto.StateUnread, proto.StateIdle, proto.StateUnknown:
		return sess.Status != proto.StatusWorking && BackgroundStalledShellOnly(sess)
	}
	return false
}

// BackgroundStalledShellOnly (#16418): all the background work left is background commands, and the node found them
// stalled (Session.BackgroundStalledSince: no CPU and no output past its grace, or their shells gone). No subagent,
// workflow or non-daemon Monitor runs: a Monitor wakes the agent by itself, and those are work whatever its shells do.
func BackgroundStalledShellOnly(sess proto.Session) bool {
	if sess.BackgroundStalledSince == 0 || BackgroundIsWork(sess) {
		return false
	}
	stalled := false
	for t := range sess.BlockingBackground() {
		if t.Kind != proto.BackgroundTaskKindShell {
			return false
		}
		stalled = true
	}
	return stalled
}

// StateWithBackground is BackgroundState, and whether the background work is all that makes it working
// (Session.BackgroundWorking: "Working (background)").
func StateWithBackground(host string, sess proto.Session) (string, bool) {
	state := BackgroundState(host, sess)
	return state, state == proto.StateWorking && host != proto.StateWorking
}

// BackgroundWaiting (Session.BackgroundWaiting, #6045): working only because of background work, and that work only
// waits: the node found its background commands waiting, and no subagent or workflow runs (those are work).
func BackgroundWaiting(sess proto.Session) bool {
	return sess.BackgroundWorking && sess.BackgroundWaiting && !BackgroundIsWork(sess)
}

// BackgroundIsWork: a subagent or workflow runs, which is work whatever its background commands do.
func BackgroundIsWork(sess proto.Session) bool {
	for _, a := range sess.Subagents {
		if a.Running {
			return true
		}
	}
	for _, w := range sess.Workflows {
		if w.Running {
			return true
		}
	}
	for t := range sess.BlockingBackground() {
		if t.Kind == proto.BackgroundTaskKindAgent || t.Kind == proto.BackgroundTaskKindWorkflow {
			return true
		}
	}
	return false
}
