package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwait"
)

// Use the same two-minute window as the conversation relay. OwnerWork only records
// verified direct input and names the node as well as the session.
func (limits relayTimings) recentOwnerInput(t Todo, now time.Time) bool {
	if t.Supervision == nil {
		return false
	}
	for _, a := range t.Agents {
		if a.ReleasedAt != nil || a.DismissedAt != nil {
			continue
		}
		if w := t.Supervision.ownerSessionWork(a.MachineID, a.SessionID); w != nil && w.Instruction != nil {
			if age := now.Sub(w.Instruction.At); age >= 0 && age < limits.present {
				return true
			}
		}
	}
	return false
}

// An owner wait is delivered as an idle-shaped stop. Its work identity is stored
// with the wait, including for outbox entries written by earlier managers.
func ownerWaitSignal(t Todo, g superviseSignal) bool {
	return g.Kind == sigIdle && t.Supervision != nil && t.Supervision.Waits != nil &&
		g.Key == t.Supervision.Waits.Work.UTC().Format(time.RFC3339Nano)
}

func (limits relayTimings) routineSupervisionSuppressed(t Todo, g superviseSignal, now time.Time) bool {
	switch g.Kind {
	case sigOwnerPresent:
		// Only the generic reminder is redundant. Reissuing an expired question
		// or permission card still needs the supervisor's direct path.
		key, _, waiting := ownerPresentTodoWait(t)
		return waiting && g.Key == key && limits.recentOwnerInput(t, now)
	case sigIdle:
		if g.Handoff || ownerWaitSignal(t, g) || t.DoneAt == nil && g.supervisorFollowUp() {
			return false // deliver the decision or handoff itself
		}
	case sigOrphaned, sigEstimateDue, sigOverdue, sigStalled, sigForegroundStalled, sigNoProgress, sigUnjudged, sigInterrupted, sigOutageRecovery:
	default:
		return false
	}
	if t.DoneAt != nil {
		return true
	}
	if ownerwait.SuppressesRoutineSignal(triageReviewState(t), g.Kind == sigStalled) {
		return true
	}
	return t.Supervision != nil && t.Supervision.Waits != nil || limits.recentOwnerInput(t, now)
}

func (s *Service) routineSignalSuppressed(g superviseSignal, now time.Time) bool {
	t, ok := s.todoNow(g.Todo)
	return ok && (s.relays.timings().routineSupervisionSuppressed(t, g, now) || s.ownerCardSuppressesIdle(t, g))
}

func (s *Service) ownerCardSuppressesIdle(t Todo, g superviseSignal) bool {
	return g.Kind == sigIdle && !g.Handoff && !g.supervisorFollowUp() &&
		t.Supervision != nil && (ownerWaitSignal(t, g) || t.Supervision.state(t) == reviewNeedsUser) &&
		s.ownerCardAlreadyPending(t)
}
