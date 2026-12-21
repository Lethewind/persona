package schedule

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Started marks a run of t starting at now. LastRun moves at once, while the outcome stays the last run's until this
// one is recorded: StatusRun keeps that run's start, so no view shows this run's time with the last run's outcome
// (#10182). A run lost to a hub restart before it was recorded leaves it so: the last outcome with its own time.
func (t *Task) Started(now time.Time) {
	if t.StatusRun.IsZero() {
		t.StatusRun = t.LastRun // stored before StatusRun was kept: the outcome is LastRun's
	}
	t.LastRun = now.UTC()
}

// ended sets the outcome of the run that started at of: a record's own start (an automatic retry's is the retry's), so
// the outcome keeps its own run's time even when LastRun has moved to a run that ended without recording one, such as
// a Run now that never started its conversation. A zero of (a record without one) falls back to LastRun.
func (t *Task) ended(status, errText string, of time.Time) {
	if of.IsZero() {
		of = t.LastRun
	}
	t.LastStatus, t.LastError, t.StatusRun = status, errText, of.UTC()
	t.LastPhase = recordedPhase(ScheduleRun{}, status)
}

// Keep the existing three-valued delivery result for old managers and retry
// decisions. Only the phase records a confirmed successful execution.
func recordedPhase(r ScheduleRun, status string) assistantwire.ScheduleRunPhase {
	switch {
	case status == RunSkipped:
		return assistantwire.ScheduleSkipped
	case r.DeliveryUnknown || r.Phase == assistantwire.ScheduleUnconfirmed:
		return assistantwire.ScheduleUnconfirmed
	case status == RunFailed:
		return assistantwire.ScheduleFailed
	default:
		return r.Phase
	}
}

// A stale CAS writer must not reopen a confirmed result or a watch that
// already expired. The same rule applies to the row and its task summary.
func phaseOvertaken(base, target, fresh assistantwire.ScheduleRunPhase) bool {
	if fresh == base || fresh == "" || target == fresh {
		return false
	}
	return !fresh.Unresolved() || fresh == assistantwire.ScheduleUnconfirmed && target == assistantwire.ScheduleRunning
}

func (current *ScheduleRun) settle(r ScheduleRun, status, errText string) bool {
	phase := recordedPhase(r, status)
	if status == RunOK && phase != assistantwire.ScheduleUnconfirmed {
		phase = assistantwire.ScheduleSucceeded
	}
	// Only an identified late end can settle an unconfirmed observation. No
	// delayed watcher can overwrite a skip or a result already confirmed.
	confirmed := current.Phase != "" && !current.Phase.Unresolved()
	if r.Phase != "" && confirmed && current.Phase != phase && !r.DeliveryUnknown ||
		current.Phase == assistantwire.ScheduleUnconfirmed && phase != assistantwire.ScheduleUnconfirmed && r.Phase != phase {
		return false
	}
	wasUnconfirmed := current.Phase == assistantwire.ScheduleUnconfirmed
	current.Phase = phase
	current.Status, current.Error = status, errText
	if r.DeliveryUnknown {
		current.DeliveryUnknown = true
	} else if current.DeliveryUnknown && wasUnconfirmed && !phase.Unresolved() && r.SessionID != "" {
		current.DeliveryUnknown = false
		current.MachineID, current.SessionID = r.MachineID, r.SessionID
	}
	if r.Ended {
		current.Ended = true
	}
	if phase == assistantwire.ScheduleSucceeded && status == RunOK {
		if r.Quiet {
			current.Quiet = true
			if strings.TrimSpace(r.Summary) != "" {
				current.Summary = r.Summary
			}
			if r.QuietRev != 0 {
				current.QuietRev = r.QuietRev
			}
			if !r.QuietAt.IsZero() {
				current.QuietAt = r.QuietAt.UTC()
			}
		} else if !current.Quiet {
			if current.CompletedAt.IsZero() && !r.CompletedAt.IsZero() {
				current.CompletedAt = r.CompletedAt.UTC()
			}
			if strings.TrimSpace(current.Summary) == "" && strings.TrimSpace(r.Summary) != "" {
				current.Summary = r.Summary
			}
		}
	}
	return true
}
