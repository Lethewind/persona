package modelswitch

import (
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// CountLiveBackground counts the live background tasks in an incremental scan
// snapshot. It is the pure core of Node.liveBackground: agent/workflow kinds
// always count, expired tasks do not, and tasks older than the session activity
// boundary (or 24h when no boundary is known) do not.
func CountLiveBackground(tasks []proto.BackgroundTask, pending bool, since time.Time, now time.Time) int {
	if pending {
		return 1
	}
	count := 0
	for _, t := range tasks {
		switch {
		case t.Kind == "agent" || t.Kind == "workflow":
		case t.ExpiresAt != nil && !now.Before(*t.ExpiresAt):
		case since.IsZero() && now.Sub(t.StartedAt) >= 24*time.Hour:
		case !since.IsZero() && t.StartedAt.Before(since):
		default:
			count++
		}
	}
	return count
}

// BackgroundWorkDecision classifies the one-line "what is background work"
// summary from already-projected facts. Caller supplies the quick-meta wait
// flag, the live count, and whether a running workflow/subagent/loop exists.
func BackgroundWorkDecision(bgWait bool, liveCount int, runningWorkflow, runningSubagent, hasLoop bool) string {
	if bgWait {
		return "its background work is still being read"
	}
	if liveCount > 0 {
		return pluralTasks(liveCount)
	}
	if runningWorkflow {
		return "a workflow"
	}
	if runningSubagent {
		return "a subagent"
	}
	if hasLoop {
		return "a /loop"
	}
	return ""
}

// BackgroundRunsDecision reports whether background work is active from the
// same projected facts.
func BackgroundRunsDecision(bgWait, scanPending bool, liveCount int, runningWorkflow, runningBackgroundSubagent bool) bool {
	if bgWait || scanPending {
		return false
	}
	if liveCount > 0 {
		return true
	}
	return runningWorkflow || runningBackgroundSubagent
}

func pluralTasks(n int) string {
	return strconv.Itoa(n) + " background task(s)"
}
