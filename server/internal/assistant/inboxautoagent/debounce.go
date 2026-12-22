package inboxautoagent

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	// ActiveChatMinDebounceSeconds is the minimum start buffer applied while a chat is within the owner's
	// active-chat cooldown window (capped by the remaining cooldown duration and max chat debounce).
	ActiveChatMinDebounceSeconds = 60
)

// IsGroupChatItem reports whether an Inbox item represents a group chat eligible for group inbound debouncing.
// Direct chats (1:1 DMs), bot chats, mail, docs, and moments return false.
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

// IsDirectChatItem reports whether an Inbox item represents a 1:1 direct chat eligible for DM inbound debouncing
// and active-chat cooldown. Group chats, bot chats, mail, docs, and moments return false.
func IsDirectChatItem(kind string, hasLark, larkIsGroup, hasGroup, hasMail, hasDoc, hasMoment bool) bool {
	if hasMail || hasDoc || hasMoment {
		return false
	}
	if kind == "bot" || kind == "group" || kind == "mention" {
		return false
	}
	if kind == "dm" {
		return true
	}
	return hasLark && !larkIsGroup && !hasGroup
}

// EffectiveGroupDebounce returns the configured group chat inbound debounce window as a Duration.
func EffectiveGroupDebounce(cfg assistantwire.InboxAgentConfig) time.Duration {
	return time.Duration(cfg.EffectiveGroupDebounceSeconds()) * time.Second
}

// EffectiveDMDebounce returns the configured direct chat inbound debounce window as a Duration.
func EffectiveDMDebounce(cfg assistantwire.InboxAgentConfig) time.Duration {
	return time.Duration(cfg.EffectiveDMDebounceSeconds()) * time.Second
}

// EffectiveActiveChatCooldown returns the configured active-chat cooldown window as a Duration.
func EffectiveActiveChatCooldown(cfg assistantwire.InboxAgentConfig) time.Duration {
	return time.Duration(cfg.EffectiveActiveChatCooldownSeconds()) * time.Second
}

// HasAnyChatDebounce reports whether group debounce, DM debounce, or active-chat cooldown is enabled.
func HasAnyChatDebounce(cfg assistantwire.InboxAgentConfig) bool {
	return EffectiveGroupDebounce(cfg) > 0 || EffectiveDMDebounce(cfg) > 0 || EffectiveActiveChatCooldown(cfg) > 0
}

// ChatCooldownKey derives a canonical per-chat key for active-chat cooldown tracking, or "" when the item
// is not a chat or lacks a stable chat/thread identifier.
func ChatCooldownKey(source, kind string, larkAccount int, larkFeedID, groupThread, connectorThread string, hasLark, larkIsGroup, hasGroup, hasMail, hasDoc, hasMoment bool) string {
	if !IsGroupChatItem(kind, hasLark, larkIsGroup, hasGroup, hasMail, hasDoc, hasMoment) &&
		!IsDirectChatItem(kind, hasLark, larkIsGroup, hasGroup, hasMail, hasDoc, hasMoment) {
		return ""
	}
	source = strings.TrimSpace(source)
	if source == "" {
		return ""
	}
	if feed := strings.TrimSpace(larkFeedID); feed != "" {
		if larkAccount > 0 {
			return fmt.Sprintf("%s\x00lark:%d:%s", source, larkAccount, feed)
		}
		return source + "\x00lark:" + feed
	}
	if thread := strings.TrimSpace(groupThread); thread != "" {
		return source + "\x00thread:" + thread
	}
	if thread := strings.TrimSpace(connectorThread); thread != "" {
		return source + "\x00thread:" + thread
	}
	return ""
}

// ChatDebounceDuration returns the effective start buffer for an inbound chat item, incorporating
// DM/group debounce and active-chat cooldown extension when cooldownRemaining > 0.
func ChatDebounceDuration(kind string, hasLark, larkIsGroup, hasGroup, hasMail, hasDoc, hasMoment bool, cooldownRemaining time.Duration, cfg assistantwire.InboxAgentConfig) time.Duration {
	var base time.Duration
	switch {
	case IsGroupChatItem(kind, hasLark, larkIsGroup, hasGroup, hasMail, hasDoc, hasMoment):
		base = EffectiveGroupDebounce(cfg)
	case IsDirectChatItem(kind, hasLark, larkIsGroup, hasGroup, hasMail, hasDoc, hasMoment):
		base = EffectiveDMDebounce(cfg)
	default:
		return 0
	}
	if cooldownRemaining > 0 {
		boost := max(base*2, time.Duration(ActiveChatMinDebounceSeconds)*time.Second)
		maxBoost := time.Duration(max(assistantwire.MaxInboxGroupDebounceSeconds, assistantwire.MaxInboxDMDebounceSeconds)) * time.Second
		if boost > maxBoost {
			boost = maxBoost
		}
		if cooldownRemaining < boost {
			boost = cooldownRemaining
		}
		if boost > base {
			return boost
		}
	}
	return base
}

// ChatDebounceDeadline computes the UTC deadline for an inbound chat message given a debounce duration.
// Returns zero time when duration <= 0 or the window already elapsed.
func ChatDebounceDeadline(itemUpdatedAt, itemArrivedAt, now time.Time, d time.Duration) time.Time {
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

// GroupDebounceDeadline computes the UTC deadline until which an inbound group chat message should wait for
// rapid follow-up messages to settle. Returns zero time when debounce is disabled or the window already elapsed.
func GroupDebounceDeadline(itemUpdatedAt, itemArrivedAt, now time.Time, cfg assistantwire.InboxAgentConfig) time.Time {
	return ChatDebounceDeadline(itemUpdatedAt, itemArrivedAt, now, EffectiveGroupDebounce(cfg))
}

// ChatDebounceReady reports whether an item's debounce deadline has elapsed or debounce is disabled for this item.
func ChatDebounceReady(debounceUntil, now time.Time, enabled bool) bool {
	if !enabled || debounceUntil.IsZero() {
		return true
	}
	return !debounceUntil.After(now)
}

// ChatDebounceExpired reports whether a non-zero debounce deadline has elapsed (or debounce is disabled for this item)
// and should be cleared once observed by a handling, start, or delivery pass.
func ChatDebounceExpired(debounceUntil, now time.Time, enabled bool) bool {
	if debounceUntil.IsZero() {
		return false
	}
	return !enabled || !debounceUntil.After(now)
}

// DebounceReady reports whether an item's debounce deadline has elapsed or group debounce is disabled.
func DebounceReady(debounceUntil, now time.Time, cfg assistantwire.InboxAgentConfig) bool {
	return ChatDebounceReady(debounceUntil, now, EffectiveGroupDebounce(cfg) > 0)
}

// DebounceExpired reports whether a non-zero debounce deadline has elapsed (or group debounce is disabled)
// and should be cleared once observed by a handling, start, or delivery pass.
func DebounceExpired(debounceUntil, now time.Time, cfg assistantwire.InboxAgentConfig) bool {
	return ChatDebounceExpired(debounceUntil, now, EffectiveGroupDebounce(cfg) > 0)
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

// PlanChatMessageNote computes a DM or group chat debounce deadline (including active-chat cooldown extension)
// when eligible and, if debouncing, coalesces a trailing ready new-messages note into incoming.
func PlanChatMessageNote[T any](
	pending []T, incoming T, isReadyNewMsg func(T) bool,
	hasUserPending, scopedOnly bool,
	kind string, hasLark, larkIsGroup, hasGroup, hasMail, hasDoc, hasMoment bool,
	cooldownRemaining time.Duration,
	itemUpdatedAt, itemArrivedAt, now time.Time, cfg assistantwire.InboxAgentConfig,
) (out []T, deadline time.Time, coalesced bool) {
	if scopedOnly || hasUserPending {
		return pending, time.Time{}, false
	}
	d := ChatDebounceDuration(kind, hasLark, larkIsGroup, hasGroup, hasMail, hasDoc, hasMoment, cooldownRemaining, cfg)
	if d <= 0 {
		return pending, time.Time{}, false
	}
	deadline = ChatDebounceDeadline(itemUpdatedAt, itemArrivedAt, now, d)
	if deadline.IsZero() {
		return pending, time.Time{}, false
	}
	out, coalesced = CoalesceTrailingNewMessage(pending, incoming, isReadyNewMsg)
	return out, deadline, coalesced
}

// PlanGroupMessageNote computes a group-chat debounce deadline when eligible and, if debouncing,
// coalesces a trailing ready new-messages note into incoming.
func PlanGroupMessageNote[T any](
	pending []T, incoming T, isReadyNewMsg func(T) bool,
	hasUserPending, scopedOnly bool,
	kind string, hasLark, larkIsGroup, hasGroup, hasMail, hasDoc, hasMoment bool,
	itemUpdatedAt, itemArrivedAt, now time.Time, cfg assistantwire.InboxAgentConfig,
) (out []T, deadline time.Time, coalesced bool) {
	if !IsGroupChatItem(kind, hasLark, larkIsGroup, hasGroup, hasMail, hasDoc, hasMoment) {
		return pending, time.Time{}, false
	}
	return PlanChatMessageNote(pending, incoming, isReadyNewMsg, hasUserPending, scopedOnly,
		kind, hasLark, larkIsGroup, hasGroup, hasMail, hasDoc, hasMoment, 0, itemUpdatedAt, itemArrivedAt, now, cfg)
}

// WakeAlarm maintains a single coalesced timer that fires onFire at the earliest scheduled deadline.
// All fields are unexported to satisfy library domain rules.
type WakeAlarm struct {
	mu     sync.Mutex
	timer  *time.Timer
	wakeAt time.Time
	gen    uint64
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
	a.gen++
	gen := a.gen
	a.wakeAt = earliest
	a.timer = time.AfterFunc(wait, func() {
		a.mu.Lock()
		if a.gen != gen {
			a.mu.Unlock()
			return
		}
		a.wakeAt = time.Time{}
		a.timer = nil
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
	a.gen++
	if a.timer != nil {
		a.timer.Stop()
		a.timer = nil
	}
	a.wakeAt = time.Time{}
	a.mu.Unlock()
}
