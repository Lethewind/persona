package inboxautoagent

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// IsGroupChatItem reports whether an Inbox item represents a group chat eligible for inbound message debouncing.
// Direct chats (1:1 DMs), bot chats, mail, docs, and moments are never debounced.
func IsGroupChatItem(kind string, hasLark, larkIsGroup, hasGroup, hasMail, hasDoc, hasMoment bool) bool {
	if hasMail || hasDoc || hasMoment {
		return false
	}
	if kind == "dm" || kind == "bot" {
		return false
	}
	if kind == "group" || kind == "mention" {
		return true
	}
	if hasLark && larkIsGroup {
		return true
	}
	return hasGroup
}

// EffectiveGroupDebounce returns the configured group chat inbound debounce window as a Duration.
func EffectiveGroupDebounce(cfg assistantwire.InboxAgentConfig) time.Duration {
	return time.Duration(cfg.EffectiveGroupDebounceSeconds()) * time.Second
}

// GroupDebounceDeadline computes the UTC deadline until which an inbound group chat message should wait for
// rapid follow-up messages to settle. Returns zero time when debounce is disabled or the window already elapsed.
func GroupDebounceDeadline(itemUpdatedAt, itemArrivedAt, now time.Time, cfg assistantwire.InboxAgentConfig) time.Time {
	d := EffectiveGroupDebounce(cfg)
	if d <= 0 {
		return time.Time{}
	}
	nowUTC := now.UTC()
	ref := itemUpdatedAt.UTC()
	if arr := itemArrivedAt.UTC(); !arr.IsZero() && (ref.IsZero() || arr.After(ref)) {
		ref = arr
	}
	if ref.IsZero() || ref.After(nowUTC) {
		ref = nowUTC
	}
	deadline := ref.Add(d)
	if !deadline.After(nowUTC) {
		return time.Time{}
	}
	return deadline
}

// DebounceReady reports whether an item's debounce deadline has elapsed or debounce is disabled.
func DebounceReady(debounceUntil, now time.Time, cfg assistantwire.InboxAgentConfig) bool {
	if EffectiveGroupDebounce(cfg) <= 0 || debounceUntil.IsZero() {
		return true
	}
	return !debounceUntil.After(now)
}

// DebounceExpired reports whether a non-zero debounce deadline has elapsed (or debounce is disabled)
// and should be cleared once observed by a handling, start, or delivery pass.
func DebounceExpired(debounceUntil, now time.Time, cfg assistantwire.InboxAgentConfig) bool {
	if debounceUntil.IsZero() {
		return false
	}
	return EffectiveGroupDebounce(cfg) <= 0 || !debounceUntil.After(now)
}

// NextDebounceWake inspects active debounce deadlines and returns whether at least one is already due now,
// along with the earliest future deadline (zero if none).
func NextDebounceWake(deadlines []time.Time, now time.Time) (dueNow bool, earliest time.Time) {
	nowUTC := now.UTC()
	for _, ts := range deadlines {
		if ts.IsZero() {
			continue
		}
		if !ts.After(nowUTC) {
			dueNow = true
			continue
		}
		if earliest.IsZero() || ts.Before(earliest) {
			earliest = ts
		}
	}
	return dueNow, earliest
}

// CoalesceTrailingNewMessage replaces the trailing ready new-messages note when rapid group messages arrive
// before the previous note was delivered, preventing duplicate stacked context payloads.
func CoalesceTrailingNewMessage[T any](pending []T, incoming T, isReadyNewMsg func(T) bool) ([]T, bool) {
	if n := len(pending); n > 0 && isReadyNewMsg(pending[n-1]) {
		pending[n-1] = incoming
		return pending, true
	}
	return pending, false
}

// PlanGroupMessageNote computes a group-chat debounce deadline when eligible and, if debouncing,
// coalesces a trailing ready new-messages note into incoming.
func PlanGroupMessageNote[T any](
	pending []T, incoming T, isReadyNewMsg func(T) bool,
	hasUserPending, scopedOnly bool,
	kind string, hasLark, larkIsGroup, hasGroup, hasMail, hasDoc, hasMoment bool,
	itemUpdatedAt, itemArrivedAt, now time.Time, cfg assistantwire.InboxAgentConfig,
) (out []T, deadline time.Time, coalesced bool) {
	if scopedOnly || hasUserPending || !IsGroupChatItem(kind, hasLark, larkIsGroup, hasGroup, hasMail, hasDoc, hasMoment) {
		return pending, time.Time{}, false
	}
	deadline = GroupDebounceDeadline(itemUpdatedAt, itemArrivedAt, now, cfg)
	if deadline.IsZero() {
		return pending, time.Time{}, false
	}
	out, coalesced = CoalesceTrailingNewMessage(pending, incoming, isReadyNewMsg)
	return out, deadline, coalesced
}

// WakeAlarm maintains a single coalesced timer that fires onFire at the earliest scheduled deadline.
// All fields are unexported to satisfy library domain rules.
type WakeAlarm struct {
	mu     sync.Mutex
	timer  *time.Timer
	wakeAt time.Time
}

// Sync aligns the single timer to fire at earliest (relative to now), stopping any stale timer when earliest is zero.
func (a *WakeAlarm) Sync(earliest, now time.Time, onFire func()) {
	if a == nil || onFire == nil {
		return
	}
	if earliest.IsZero() {
		a.Stop()
		return
	}
	earliest = earliest.UTC()
	wait := earliest.Sub(now.UTC())
	if wait <= 0 {
		a.Stop()
		go onFire()
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.timer != nil && a.wakeAt.Equal(earliest) {
		return
	}
	if a.timer != nil {
		a.timer.Stop()
	}
	a.wakeAt = earliest
	target := earliest
	a.timer = time.AfterFunc(wait, func() {
		a.mu.Lock()
		if a.wakeAt.Equal(target) {
			a.wakeAt = time.Time{}
			a.timer = nil
		}
		a.mu.Unlock()
		onFire()
	})
}

// Stop cancels any armed timer.
func (a *WakeAlarm) Stop() {
	if a == nil {
		return
	}
	a.mu.Lock()
	if a.timer != nil {
		a.timer.Stop()
		a.timer = nil
	}
	a.wakeAt = time.Time{}
	a.mu.Unlock()
}
