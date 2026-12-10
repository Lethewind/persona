package inboxautoagent

import "time"

// ReconcileSuggestionAutoStart computes whether an existing kind="agent" suggestion's auto_start_at / auto_start_paused
// fields need an update after a config or policy change.
func ReconcileSuggestionAutoStart(allowed, twinNever bool, pauseReason string, hasDeadline bool, currentPaused string) (clearDeadline bool, nextPaused string, changed bool) {
	if twinNever {
		allowed, pauseReason = false, ""
	}
	if !allowed {
		if hasDeadline || currentPaused != pauseReason {
			return true, pauseReason, true
		}
		return false, currentPaused, false
	}
	if currentPaused != "" {
		return false, "", true
	}
	return false, "", false
}

// CollectDebounceWake scans deadlines for an independent periodic sweep: it keeps any strictly future
// deadline armed on alarm and wakes wakeNow once when at least one deadline is already due.
func CollectDebounceWake(alarm *WakeAlarm, deadlines []time.Time, now time.Time, wakeNow func()) {
	dueNow, earliest := NextDebounceWake(deadlines, now)
	alarm.Sync(earliest, now, wakeNow)
	if dueNow && wakeNow != nil {
		wakeNow()
	}
}

// SyncFutureDebounceWake arms alarm only for the earliest deadline strictly after now (or stops alarm
// when none remain). It never invokes wakeNow synchronously for already-expired deadlines, preventing
// tight re-entry loops when a debounced item is held by concurrency, delivery backoff, or reply_policy.
func SyncFutureDebounceWake(alarm *WakeAlarm, deadlines []time.Time, now time.Time, wakeNow func()) {
	_, earliest := NextDebounceWake(deadlines, now)
	alarm.Sync(earliest, now, wakeNow)
}
