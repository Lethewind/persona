package availability

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// MemoizeConversationFlag caches per-conversation boolean lookups so repeated checks for the
// same conversation only invoke fn once. A nil fn returns nil.
func MemoizeConversationFlag(fn func(string) bool) func(string) bool {
	if fn == nil {
		return nil
	}
	cache := map[string]bool{}
	return func(conversation string) bool {
		if v, ok := cache[conversation]; ok {
			return v
		}
		v := fn(conversation)
		cache[conversation] = v
		return v
	}
}

// WalkConversations iterates 0..n-1 until ctx is cancelled, skipping entries where skip(i) is
// true or health(conversation(i)) is true (memoized per conversation ID). It returns false when
// ctx stopped the walk early.
func WalkConversations(
	ctx context.Context,
	n int,
	skip func(int) bool,
	conversation func(int) string,
	health func(string) bool,
	visit func(int),
) bool {
	cached := MemoizeConversationFlag(health)
	for i := range n {
		if ctx != nil && ctx.Err() != nil {
			return false
		}
		if skip != nil && skip(i) {
			continue
		}
		if cached != nil && cached(conversation(i)) {
			continue
		}
		visit(i)
	}
	return true
}

// CountSetupEvents counts resumed-by-hand and judged-done review rework events in [since, now).
// It exits early and returns false when ctx is cancelled or expires.
func CountSetupEvents(
	ctx context.Context,
	events []db.WorkEvent,
	since, now time.Time,
	add func(id string, seconds float64),
) bool {
	for _, e := range events {
		if ctx != nil && ctx.Err() != nil {
			return false
		}
		if e.At.Before(since) || !e.At.Before(now) {
			continue
		}
		switch e.Kind {
		case "resumed":
			hand, _ := e.Detail["hand"].(string)
			switch hand {
			case "auto_continue":
				add("triage_auto_continue", 0)
			case "decide":
				add("triage_decide", 0)
			case "wake":
				add("triage_wake", 0)
			}
		case "review_rework":
			if judgedDone, _ := e.Detail["judged_done"].(bool); judgedDone {
				add("independent_review", 0)
			}
		}
	}
	return true
}
