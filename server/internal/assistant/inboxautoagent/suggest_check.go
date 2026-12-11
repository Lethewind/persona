package inboxautoagent

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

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

// CollectMapDeadlines extracts active deadlines from a map of items.
func CollectMapDeadlines[K comparable, V any](items map[K]V, extract func(V) (time.Time, bool)) []time.Time {
	var out []time.Time
	for _, it := range items {
		if ts, ok := extract(it); ok && !ts.IsZero() {
			out = append(out, ts)
		}
	}
	return out
}

// SyncOpenItemWake locks, collects future deadlines from items, and aligns alarm (stopping it when inactive).
func SyncOpenItemWake[K comparable, V any](
	loaded, enabled bool,
	alarm *WakeAlarm,
	items map[K]V,
	lock, unlock func(),
	extract func(V) (time.Time, bool),
	now time.Time,
	wakeNow func(),
) {
	if !loaded || !enabled {
		alarm.Stop()
		return
	}
	lock()
	deadlines := CollectMapDeadlines(items, extract)
	unlock()
	SyncFutureDebounceWake(alarm, deadlines, now, wakeNow)
}

// ScanAutoAgentSweep scans open items for running auto-agents, auto-start candidates, and debounce deadlines.
func ScanAutoAgentSweep[K comparable, V any, C any](
	items map[K]V,
	isOpen func(V) bool,
	isRunning func(V) bool,
	candidate func(V) (C, bool),
	debounce func(V) time.Time,
) (cands []C, debounceDeadlines []time.Time, running int) {
	for _, it := range items {
		if !isOpen(it) {
			continue
		}
		if isRunning(it) {
			running++
		}
		if c, ok := candidate(it); ok {
			cands = append(cands, c)
		}
		if d := debounce(it); !d.IsZero() {
			debounceDeadlines = append(debounceDeadlines, d)
		}
	}
	return cands, debounceDeadlines, running
}

// EvaluateAutoStartBlocked reports whether a due auto-start suggestion must be cleared rather than launched,
// and what pause reason (if any) should be persisted on the suggestion card.
func EvaluateAutoStartBlocked(allowed, twinNever, visExcluded, legacyBlocked, policyBlocked bool, pauseReason, itemLast, lastAutoStartOf string) (blocked bool, persistedPause string) {
	blocked = !allowed || twinNever || visExcluded || legacyBlocked || policyBlocked || (itemLast != "" && itemLast == lastAutoStartOf)
	if blocked && !allowed && !twinNever {
		persistedPause = pauseReason
	}
	return blocked, persistedPause
}

// MapWrites collects non-zero write objects across a map while the caller holds its lock.
func MapWrites[K comparable, V any, W any](items map[K]V, build func(V) (W, bool)) []W {
	var writes []W
	for _, it := range items {
		if w, ok := build(it); ok {
			writes = append(writes, w)
		}
	}
	return writes
}

// RunReadyNotification orchestrates the lock -> send -> lock-and-clear -> save lifecycle for auto-agent ready pushes.
func RunReadyNotification[V any](
	lock, unlock func(),
	prepare func() (V, assistantwire.Notification, bool),
	send func(assistantwire.Notification),
	clear func(V) bool,
	save func(V),
) {
	lock()
	it, n, ok := prepare()
	unlock()
	if !ok {
		return
	}
	send(n)
	lock()
	cleared := clear(it)
	unlock()
	if cleared {
		save(it)
	}
}

// CheckAutoConfirmGuard validates whether an in-flight auto-started Agent launch must abort because
// the item closed, the AI twin was disabled, or auto-start policy paused it.
func CheckAutoConfirmGuard(
	liveMatch, itemOpen, enabled, allowed bool,
	pauseReason string,
	clearNotify func(),
	restorePaused func(pauseReason string),
	releaseDisabled func(),
) (aborted, saveItem bool) {
	if !liveMatch || !itemOpen {
		clearNotify()
		return true, false
	}
	if !enabled || !allowed {
		clearNotify()
		if enabled {
			restorePaused(pauseReason)
		} else {
			releaseDisabled()
		}
		return true, true
	}
	return false, false
}

// RunAutoStartCandidate executes the locked-evaluate -> save -> start -> release-in-flight lifecycle
// for one due auto-start candidate.
func RunAutoStartCandidate[W any](
	candID string,
	lock, unlock func(),
	prepare func() (clearW, startW W, hasClear, hasStart bool),
	saveClear func(W),
	saveStart func(W) bool,
	launch func(),
	releaseInFlight func(),
) {
	lock()
	clearW, startW, hasClear, hasStart := prepare()
	unlock()
	if hasClear {
		saveClear(clearW)
		return
	}
	if !hasStart {
		return
	}
	if !saveStart(startW) {
		lock()
		releaseInFlight()
		unlock()
		return
	}
	launch()
	lock()
	releaseInFlight()
	unlock()
}

// RunDueAutoStartSweep filters due auto-start candidates, refreshes config per step, and dispatches
// eligible items while keeping the auto-start wake alarm aligned with remaining future deadlines.
func RunDueAutoStartSweep[C any, Cfg any](
	cands []C,
	atOf func(C) time.Time,
	idOf func(C) string,
	now time.Time,
	running int,
	fetchCfg func() (Cfg, bool),
	enabledOf func(Cfg) bool,
	concurrencyOf func(Cfg) int,
	onDisabled func(),
	syncWake func(Cfg),
	runOne func(C, Cfg),
) {
	if len(cands) == 0 {
		return
	}
	freshCfg, ok := fetchCfg()
	if !ok {
		return
	}
	if !enabledOf(freshCfg) {
		onDisabled()
		return
	}
	defer syncWake(freshCfg)
	due := DueCandidates(cands, atOf, idOf, now, running, concurrencyOf(freshCfg), MaxPerSweep)
	for i, cand := range due {
		stepCfg := freshCfg
		if i > 0 {
			if stepCfg, ok = fetchCfg(); !ok {
				return
			}
			if !enabledOf(stepCfg) {
				onDisabled()
				return
			}
		}
		runOne(cand, stepCfg)
	}
}
