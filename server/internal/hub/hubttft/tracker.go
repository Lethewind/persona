// Package hubttft is the hub's bounded, zero-background-polling streaming TTFT observer. It acts as a fallback
// when a node or runtime does not attach ttft_ms natively, and preserves any node-provided ttft_ms untouched.
// Historical replays without an observed live turn stay nil.
//
//persona:layer library
package hubttft

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/telemetry"
)

const (
	MaxSessions        = 256
	MaxItemsPerSession = 64
	timestampSlack     = 5 * time.Second
)

// Tracker is the bounded TTFT observer. Its zero value is ready to use.
type Tracker struct {
	mu       sync.Mutex
	sessions map[[2]string]*session
}

type session struct {
	armed          bool
	startedAt      time.Time
	awaitingItemID string
	pendingReady   bool
	pendingStart   time.Time
	pendingTTFT    int64
	lastBoundItem  string
	lastBoundStart time.Time
	touchedAt      time.Time
	bound          map[string]int64
	boundOrder     []string
}

func (t *Tracker) entryLocked(key [2]string, now time.Time) *session {
	if t.sessions == nil {
		t.sessions = map[[2]string]*session{}
	}
	st := t.sessions[key]
	if st == nil {
		if len(t.sessions) >= MaxSessions {
			var oldestKey [2]string
			var oldestTime time.Time
			hasOldest := false
			for k, v := range t.sessions {
				if !hasOldest || v.touchedAt.Before(oldestTime) {
					oldestKey, oldestTime, hasOldest = k, v.touchedAt, true
				}
			}
			if hasOldest {
				delete(t.sessions, oldestKey)
			}
		}
		st = &session{}
		t.sessions[key] = st
	}
	st.touchedAt = now
	return st
}

// Arm starts measuring a turn dispatched at startedAt.
func (t *Tracker) Arm(machineID, sessionID string, startedAt time.Time) {
	if t == nil || machineID == "" || sessionID == "" || startedAt.IsZero() {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.entryLocked([2]string{machineID, sessionID}, startedAt)
	st.armed = true
	st.startedAt = startedAt
	st.awaitingItemID = ""
	st.pendingReady = false
}

// Disarm cancels an armed turn (plus any pending or fallback-bound measurement captured for that
// exact dispatch timestamp) when session.send definitively failed before typing or was queued behind
// another turn.
func (t *Tracker) Disarm(machineID, sessionID string, startedAt time.Time) {
	if t == nil || machineID == "" || sessionID == "" || startedAt.IsZero() {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.sessions[[2]string{machineID, sessionID}]
	if st == nil {
		return
	}
	if st.armed && st.startedAt.Equal(startedAt) {
		st.armed = false
		st.startedAt = time.Time{}
		st.awaitingItemID = ""
	}
	if st.pendingReady && st.pendingStart.Equal(startedAt) {
		st.pendingReady = false
		st.pendingStart = time.Time{}
		st.pendingTTFT = 0
	}
	if st.lastBoundItem != "" && st.lastBoundStart.Equal(startedAt) {
		st.unbindLocked(st.lastBoundItem)
		st.lastBoundItem = ""
		st.lastBoundStart = time.Time{}
	}
}

// FirstToken records the first streaming token seen at now and returns the measured milliseconds.
func (t *Tracker) FirstToken(machineID, sessionID string, now time.Time) (int64, bool) {
	if t == nil || machineID == "" || sessionID == "" || now.IsZero() {
		return 0, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.sessions[[2]string{machineID, sessionID}]
	if st == nil || !st.armed {
		return 0, false
	}
	st.armed = false
	ms := now.Sub(st.startedAt).Milliseconds()
	if ms < 0 {
		st.awaitingItemID = ""
		return 0, false
	}
	telemetry.FirstToken(ms)
	st.touchedAt = now
	// If the turn's first assistant item already arrived before this delta, bind it immediately so
	// subsequent latest-page or history reads return the observed ttft_ms without re-binding later items.
	if st.awaitingItemID != "" {
		itemID := st.awaitingItemID
		if st.bindLocked(itemID, ms, false) {
			st.lastBoundItem = itemID
			st.lastBoundStart = st.startedAt
		}
		st.awaitingItemID = ""
		st.pendingReady = false
		return ms, true
	}
	st.pendingReady = true
	st.pendingStart = st.startedAt
	st.pendingTTFT = ms
	return ms, true
}

func (st *session) bindLocked(itemID string, ms int64, overwrite bool) bool {
	if itemID == "" || ms < 0 {
		return false
	}
	if st.bound == nil {
		st.bound = map[string]int64{}
	}
	if _, exists := st.bound[itemID]; exists {
		if overwrite {
			st.bound[itemID] = ms
		}
		return false
	}
	if len(st.boundOrder) >= MaxItemsPerSession {
		evict := st.boundOrder[0]
		st.boundOrder = st.boundOrder[1:]
		delete(st.bound, evict)
		if st.lastBoundItem == evict {
			st.lastBoundItem = ""
			st.lastBoundStart = time.Time{}
		}
	}
	st.bound[itemID] = ms
	st.boundOrder = append(st.boundOrder, itemID)
	return true
}

func (st *session) unbindLocked(itemID string) {
	if itemID == "" || st.bound == nil {
		return
	}
	if _, exists := st.bound[itemID]; !exists {
		return
	}
	delete(st.bound, itemID)
	for i, id := range st.boundOrder {
		if id == itemID {
			st.boundOrder = append(st.boundOrder[:i], st.boundOrder[i+1:]...)
			break
		}
	}
}

func isAssistantItem(it proto.Item) bool {
	if it.Role != "assistant" {
		return false
	}
	switch it.Kind {
	case proto.KindText, proto.KindThinking, proto.KindToolUse, proto.KindFold:
		return true
	}
	return false
}

// Annotate preserves node-provided Item.TTFTMS values and attaches Hub-observed streaming TTFT
// when absent. When allowBind is true (live pushes and latest-page reads), pending measurements bind
// to the first eligible assistant item of the active turn, and an assistant item arriving before its
// delta is recorded so a following delta still binds it. When allowBind is false (historical pages),
// only previously bound item IDs are re-annotated so historical replays never receive fabricated timings.
func (t *Tracker) Annotate(machineID, sessionID string, items []proto.Item, allowBind bool) bool {
	if t == nil || machineID == "" || sessionID == "" || len(items) == 0 {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.sessions[[2]string{machineID, sessionID}]
	if st == nil || (!st.armed && !st.pendingReady && len(st.bound) == 0) {
		return false
	}
	changed := false
	for i := range items {
		it := &items[i]
		if it.TTFTMS != nil {
			if *it.TTFTMS >= 0 {
				st.bindLocked(it.ID, *it.TTFTMS, true)
				if st.lastBoundItem == it.ID {
					st.lastBoundItem = ""
					st.lastBoundStart = time.Time{}
				}
				if allowBind && isAssistantItem(*it) {
					if st.pendingReady && (it.TS.IsZero() || st.pendingStart.IsZero() || !it.TS.Before(st.pendingStart.Add(-timestampSlack))) {
						st.pendingReady = false
					}
					if st.armed && (it.TS.IsZero() || st.startedAt.IsZero() || !it.TS.Before(st.startedAt.Add(-timestampSlack))) {
						st.armed = false
						st.awaitingItemID = ""
					}
				}
			}
			continue
		}
		if ms, ok := st.bound[it.ID]; ok {
			it.TTFTMS = proto.Int64(ms)
			changed = true
			continue
		}
		if allowBind && st.pendingReady && isAssistantItem(*it) {
			if !it.TS.IsZero() && !st.pendingStart.IsZero() && it.TS.Before(st.pendingStart.Add(-timestampSlack)) {
				continue
			}
			it.TTFTMS = proto.Int64(st.pendingTTFT)
			if st.bindLocked(it.ID, st.pendingTTFT, false) {
				st.lastBoundItem = it.ID
				st.lastBoundStart = st.pendingStart
			}
			st.pendingReady = false
			st.pendingStart = time.Time{}
			st.pendingTTFT = 0
			changed = true
			continue
		}
		if allowBind && st.armed && st.awaitingItemID == "" && it.ID != "" && isAssistantItem(*it) {
			if !it.TS.IsZero() && !st.startedAt.IsZero() && it.TS.Before(st.startedAt.Add(-timestampSlack)) {
				continue
			}
			st.awaitingItemID = it.ID
		}
	}
	return changed
}
