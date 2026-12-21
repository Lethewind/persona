package codexgoal

import (
	"errors"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/codexwake"
)

// waitSeparator joins the wait generations of the tasks that share one session. No generation contains it: a park
// is "park:" and a UTC timestamp, a structured wait "wait:" and a hex digest (WaitGeneration).
const waitSeparator = "+"

// SessionWaits collects the goal-parking view of every open, non-released task linked to one Codex session. A
// long-lived session can carry several such tasks, and `/goal` belongs to the session, not to one of them: pausing it
// for the task that entered a wait stalls the others, which then read "goal paused" and stop (#33849). The zero value
// is a session with no open task.
type SessionWaits struct {
	tasks       int
	working     bool
	generations []string
}

// Add records one linked task: whether it waits, and the generation of that wait (WaitGeneration).
func (w *SessionWaits) Add(waiting bool, generation string) {
	w.tasks++
	if !waiting || generation == "" {
		w.working = true
		return
	}
	w.generations = append(w.generations, generation)
}

// Wait is the session's one pause decision: it waits only when it has an open task and every one of them waits. The
// generation is the single task's own, or the sorted waits joined, so it changes exactly when one of the waits does
// and every linked task computes the same answer whichever of them triggered the sync.
func (w SessionWaits) Wait() (waiting bool, generation string) {
	if w.tasks == 0 || w.working {
		return false, ""
	}
	generations := slices.Clone(w.generations)
	slices.Sort(generations)
	return true, strings.Join(slices.Compact(generations), waitSeparator)
}

// GoalAfterWake is what a wake barrier knows of the goal once the node answered: the live status the node read
// (action resumed is a confirmed active goal), or "" when an older node or an unanswered call reported none.
func GoalAfterWake(resumed bool, live assistantwire.GoalSyncStatus) assistantwire.GoalSyncStatus {
	if resumed {
		return assistantwire.GoalSyncStatusActive
	}
	return live
}

// PausedAfterWake reports whether a wake is delivered into a goal that is still paused, which after the barrier is
// the owner's own pause: the live status decides, and the cached row only stands in when the node reported none.
func PausedAfterWake(live assistantwire.GoalSyncStatus, cachedPaused bool) bool {
	return live == assistantwire.GoalSyncStatusPaused || live == "" && cachedPaused
}

// ErrResumeFailed is a failed resume whose node gave no reason.
var ErrResumeFailed = errors.New("the paused Codex goal could not be resumed")

// WakeAttemptError is why one answer to the wake barrier does not let the wake through, nil when it does. A wake
// that the task's wait requires (wakeCheck) is held back by every failure. A wake that only reads the live goal
// before delivery is held back when that read found the goal paused and it could not be resumed; a read that
// itself failed leaves the send as it was before the barrier read anything, and held reports that. A failure of a
// terminal class (FailureCode, assistantwire.TerminalGoalSyncCode: the terminal ended, the thread or its goal is gone)
// is codexwake.Final, since no later attempt can change it: the recovery ends and alerts at once (#35534).
func WakeAttemptError(reply assistantwire.GoalSyncReply, callErr error, wakeCheck bool) (held bool, err error) {
	if callErr == nil && reply.Action != assistantwire.GoalSyncFailed {
		return false, nil
	}
	if callErr == nil {
		callErr = ErrResumeFailed
		if reason := strings.TrimSpace(string(reply.Error)); reason != "" {
			callErr = errors.New(reason)
		}
	}
	if assistantwire.TerminalGoalSyncCode(FailureCode(reply, callErr)) {
		callErr = codexwake.Final(callErr)
	}
	return wakeCheck || reply.Goal == assistantwire.GoalSyncStatusPaused, callErr
}
