package supervisequeue

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// FutureNativeWake returns the earliest live native wakeup when every current agent has one and a stopped-state
// conflict would otherwise hide it. Queued input, offline and read-only agents always fail open. Clean stops keep the
// ordinary Work and delivery checks. The conflict is diagnostic: it names why this idle would have needed supervision.
func FutureNativeWake(agents []proto.Session, now time.Time) (time.Time, string, bool) {
	var wake time.Time
	conflict := "none"
	suppress := false
	for _, c := range agents {
		if c.Status != proto.StatusDone || c.ReadOnlyReason != "" || len(c.Queued) > 0 ||
			c.Loop == nil || c.Loop.Kind != "wakeup" || !c.Loop.NextAt.After(now) {
			return time.Time{}, "none", false
		}
		if c.State == proto.StateNeedsYou || c.PendingInteractions > 0 || c.TurnError != "" {
			suppress = true
			if conflict == "none" {
				conflict = NativeWakeConflict(c)
			}
		}
		if wake.IsZero() || c.Loop.NextAt.Before(wake) {
			wake = c.Loop.NextAt
		}
	}
	return wake, conflict, suppress
}

// NativeWakeConflict names the stopped-state conflict of c that a native wakeup would otherwise hide.
func NativeWakeConflict(c proto.Session) string {
	switch {
	case c.State == proto.StateNeedsYou || c.PendingInteractions > 0:
		return "needs_you"
	case c.TurnError != "":
		return "turn_error"
	case len(c.Queued) > 0:
		return "queued"
	default:
		return "none"
	}
}

// RunningWakeup is the first of agents whose native wakeup turn is running: its end will judge the stop afresh.
func RunningWakeup(agents []proto.Session) (proto.Session, bool) {
	for _, c := range agents {
		if c.Loop != nil && c.Loop.Kind == "wakeup" && (c.Status == proto.StatusWorking || c.State == proto.StateWorking) {
			return c, true
		}
	}
	return proto.Session{}, false
}

// SafelyStopped reports whether every one of agents stopped cleanly: done, with nothing running, waiting on the
// owner, queued, failed or read-only.
func SafelyStopped(agents []proto.Session) bool {
	for _, c := range agents {
		if c.Status != proto.StatusDone || c.State == proto.StateWorking || c.State == proto.StateNeedsYou ||
			c.PendingInteractions > 0 || len(c.Queued) > 0 || c.TurnError != "" || c.ReadOnlyReason != "" {
			return false
		}
	}
	return true
}

// NativeIdleRetry checks both forms of native wake before the manager considers a shell wait.
func NativeIdleRetry(agents []proto.Session, now time.Time) (retry, wake time.Time, conflict string) {
	if c, ok := RunningWakeup(agents); ok {
		return now, c.Loop.NextAt, NativeWakeConflict(c)
	}
	if next, why, ok := FutureNativeWake(agents, now); ok {
		return next, next, why
	}
	return time.Time{}, time.Time{}, ""
}
