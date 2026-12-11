package inboxautoagent

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	activeChatMaxEntries   = 512
	activeChatPruneTrigger = 256
)

// ActiveChatTracker remembers the owner's most recent direct-in-channel reply time per chat key
// so newly arriving messages in an actively ongoing chat receive an extended start buffer.
// All fields are unexported to satisfy library domain rules.
type ActiveChatTracker struct {
	mu   sync.Mutex
	last map[string]time.Time
}

// Record stores an owner-authored reply timestamp for key, advancing monotonically and pruning stale entries.
func (t *ActiveChatTracker) Record(key string, at, now time.Time) {
	if t == nil || key == "" {
		return
	}
	nowUTC := now.UTC()
	ts := at.UTC()
	if ts.IsZero() || ts.After(nowUTC) {
		ts = nowUTC
	}
	maxWindow := time.Duration(assistantwire.MaxInboxActiveChatCooldownSeconds) * time.Second
	if nowUTC.Sub(ts) >= maxWindow {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.last == nil {
		t.last = make(map[string]time.Time)
	}
	if prev, ok := t.last[key]; ok && !ts.After(prev) {
		return
	}
	t.last[key] = ts
	if len(t.last) > activeChatPruneTrigger {
		cutoff := nowUTC.Add(-maxWindow)
		for k, v := range t.last {
			if !v.After(cutoff) {
				delete(t.last, k)
			}
		}
		for len(t.last) > activeChatMaxEntries {
			var oldestKey string
			var oldestAt time.Time
			for k, v := range t.last {
				if oldestKey == "" || v.Before(oldestAt) {
					oldestKey, oldestAt = k, v
				}
			}
			if oldestKey == "" {
				break
			}
			delete(t.last, oldestKey)
		}
	}
}

// Remaining returns how much of window remains for key at now, or 0 when inactive or expired.
func (t *ActiveChatTracker) Remaining(key string, window time.Duration, now time.Time) time.Duration {
	if t == nil || key == "" || window <= 0 {
		return 0
	}
	t.mu.Lock()
	ts, ok := t.last[key]
	t.mu.Unlock()
	if !ok || ts.IsZero() {
		return 0
	}
	rem := ts.Add(window).Sub(now.UTC())
	if rem <= 0 {
		return 0
	}
	return rem
}

// Clear removes any tracked reply timestamp for key.
func (t *ActiveChatTracker) Clear(key string) {
	if t == nil || key == "" {
		return
	}
	t.mu.Lock()
	delete(t.last, key)
	t.mu.Unlock()
}
