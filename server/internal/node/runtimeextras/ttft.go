package runtimeextras

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	ttftMaxSessions        = 256
	ttftMaxItemsPerSession = 64
	// ttftTimestampSlack tolerates small clock/write ordering jitter between in-memory send time
	// and a transcript line's recorded timestamp while rejecting historical items from prior turns.
	ttftTimestampSlack = 5 * time.Second
)

// TurnTTFTTracker measures and caches per-turn Time-To-First-Token (ttft_ms) for live streaming
// turns on the node without any background polling or timers.
type TurnTTFTTracker struct {
	mu       sync.Mutex
	sessions map[string]*ttftSessionState
	minGen   map[int]uint64
}

type ttftSessionState struct {
	ownerSerial  int
	ownerGen     uint64
	armed        bool
	startedAt    time.Time
	promptID     string
	pendingReady bool
	pendingStart time.Time
	pendingTTFT  int64
	touchedAt    time.Time
	bound        map[string]int64
	boundOrder   []string
}

func (t *TurnTTFTTracker) PurgeConn(serial int, minGen uint64) {
	if t == nil || serial <= 0 {
		return
	}
	t.mu.Lock()
	PurgeScopedKeys(t.sessions, &t.minGen, serial, minGen)
	cut := t.minGen[serial]
	for k, st := range t.sessions {
		if st != nil && st.ownerSerial == serial && st.ownerGen < cut {
			delete(t.sessions, k)
		}
	}
	t.mu.Unlock()
}

func (t *TurnTTFTTracker) entryLocked(id string, now time.Time) *ttftSessionState {
	if t.sessions == nil {
		t.sessions = map[string]*ttftSessionState{}
	}
	st := t.sessions[id]
	if st == nil {
		if len(t.sessions) >= ttftMaxSessions {
			var oldestKey string
			var oldestTime time.Time
			for k, v := range t.sessions {
				if oldestKey == "" || v.touchedAt.Before(oldestTime) {
					oldestKey, oldestTime = k, v.touchedAt
				}
			}
			if oldestKey != "" {
				delete(t.sessions, oldestKey)
			}
		}
		st = &ttftSessionState{}
		t.sessions[id] = st
	}
	st.touchedAt = now
	return st
}

// Arm records the start of a new live turn for session id.
func (t *TurnTTFTTracker) Arm(id string, startedAt time.Time, promptID string) {
	t.ArmOwned(id, 0, 0, startedAt, promptID)
}

// ArmOwned records the start of a new live turn for session id bound to (serial, gen).
func (t *TurnTTFTTracker) ArmOwned(id string, serial int, gen uint64, startedAt time.Time, promptID string) {
	if t == nil || id == "" || startedAt.IsZero() {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if ScopeStale(id, t.minGen) || (serial > 0 && gen < t.minGen[serial]) {
		return
	}
	st := t.entryLocked(id, startedAt)
	if serial > 0 && st.ownerSerial > 0 && (st.ownerSerial != serial || st.ownerGen != gen) {
		*st = ttftSessionState{touchedAt: startedAt}
	}
	if serial > 0 {
		st.ownerSerial, st.ownerGen = serial, gen
	}
	if st.armed && promptID != "" && st.promptID == promptID {
		return
	}
	st.armed = true
	st.startedAt = startedAt
	st.promptID = promptID
	st.pendingReady = false
}

// ArmIfUnarmed arms the turn only when no send-time start is already armed.
func (t *TurnTTFTTracker) ArmIfUnarmed(id string, startedAt time.Time, promptID string) {
	t.ArmIfUnarmedOwned(id, 0, 0, startedAt, promptID)
}

// ArmIfUnarmedOwned arms the turn bound to (serial, gen) only when no send-time start is already armed.
func (t *TurnTTFTTracker) ArmIfUnarmedOwned(id string, serial int, gen uint64, startedAt time.Time, promptID string) {
	if t == nil || id == "" || startedAt.IsZero() {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if ScopeStale(id, t.minGen) || (serial > 0 && gen < t.minGen[serial]) {
		return
	}
	if st := t.sessions[id]; st != nil && st.armed && (serial == 0 || st.ownerSerial == 0 || (st.ownerSerial == serial && st.ownerGen == gen)) {
		if st.promptID == "" && promptID != "" {
			st.promptID = promptID
		}
		return
	}
	st := t.entryLocked(id, startedAt)
	if serial > 0 && st.ownerSerial > 0 && (st.ownerSerial != serial || st.ownerGen != gen) {
		*st = ttftSessionState{touchedAt: startedAt}
	}
	if serial > 0 {
		st.ownerSerial, st.ownerGen = serial, gen
	}
	st.armed = true
	st.startedAt = startedAt
	st.promptID = promptID
	st.pendingReady = false
}

// FirstToken records the first streaming assistant token/chunk for an armed turn.
func (t *TurnTTFTTracker) FirstToken(id string, now time.Time, promptID string) (int64, bool) {
	return t.FirstTokenOwned(id, 0, 0, now, promptID)
}

// FirstTokenOwned records the first streaming assistant token/chunk when (serial, gen) matches stored ownership.
func (t *TurnTTFTTracker) FirstTokenOwned(id string, serial int, gen uint64, now time.Time, promptID string) (int64, bool) {
	if t == nil || id == "" || now.IsZero() {
		return 0, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if ScopeStale(id, t.minGen) || (serial > 0 && gen < t.minGen[serial]) {
		return 0, false
	}
	st := t.sessions[id]
	if st == nil || !st.armed || (serial > 0 && st.ownerSerial > 0 && (st.ownerSerial != serial || st.ownerGen != gen)) {
		return 0, false
	}
	if promptID != "" && st.promptID != "" && promptID != st.promptID {
		return 0, false
	}
	st.armed = false
	ms := now.Sub(st.startedAt).Milliseconds()
	if ms < 0 {
		return 0, false
	}
	st.pendingReady = true
	st.pendingStart = st.startedAt
	st.pendingTTFT = ms
	st.touchedAt = now
	return ms, true
}

// ClearPending disarms an unfinished turn that ended without producing any assistant token.
func (t *TurnTTFTTracker) ClearPending(id string) {
	if t == nil || id == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if st := t.sessions[id]; st != nil {
		st.armed = false
		st.startedAt = time.Time{}
		st.promptID = ""
	}
}

// Disarm cancels an armed turn and any pending measurement captured for that exact send timestamp.
func (t *TurnTTFTTracker) Disarm(id string, startedAt time.Time) {
	t.DisarmOwned(id, 0, 0, startedAt)
}

func (t *TurnTTFTTracker) DisarmOwned(id string, serial int, gen uint64, startedAt time.Time) {
	if t == nil || id == "" || startedAt.IsZero() {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.sessions[id]
	if st == nil || (serial > 0 && st.ownerSerial > 0 && (st.ownerSerial != serial || st.ownerGen != gen)) {
		return
	}
	if st.armed && st.startedAt.Equal(startedAt) {
		st.armed = false
		st.startedAt = time.Time{}
		st.promptID = ""
	}
	if st.pendingReady && st.pendingStart.Equal(startedAt) {
		st.pendingReady = false
		st.pendingStart = time.Time{}
		st.pendingTTFT = 0
	}
}

func (t *TurnTTFTTracker) Has(id string) bool {
	if t == nil || id == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return HasScopedSession(t.sessions, id, func(st *ttftSessionState) bool { return st != nil && (st.pendingReady || len(st.bound) > 0) })
}

func (t *TurnTTFTTracker) HasExact(id string) bool {
	return t.HasExactOwned(id, 0, 0)
}

func (t *TurnTTFTTracker) HasExactOwned(id string, serial int, gen uint64) bool {
	if t == nil || id == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if ScopeStale(id, t.minGen) || (serial > 0 && gen < t.minGen[serial]) {
		return false
	}
	st := t.sessions[id]
	if st == nil || (serial > 0 && st.ownerSerial > 0 && (st.ownerSerial != serial || st.ownerGen != gen)) {
		return false
	}
	return st.pendingReady || len(st.bound) > 0
}

func (st *ttftSessionState) bindLocked(itemID string, ms int64) {
	if itemID == "" || ms < 0 {
		return
	}
	if st.bound == nil {
		st.bound = map[string]int64{}
	}
	if _, exists := st.bound[itemID]; exists {
		return
	}
	if len(st.boundOrder) >= ttftMaxItemsPerSession {
		evict := st.boundOrder[0]
		st.boundOrder = st.boundOrder[1:]
		delete(st.bound, evict)
	}
	st.bound[itemID] = ms
	st.boundOrder = append(st.boundOrder, itemID)
}

func isTTFTAssistantItem(it proto.Item) bool {
	if it.Role != "assistant" {
		return false
	}
	switch it.Kind {
	case proto.KindText, proto.KindThinking, proto.KindToolUse, proto.KindFold:
		return true
	}
	return false
}

// AnnotateIf attaches observed TTFTMS onto items in place when allow permits.
func (t *TurnTTFTTracker) AnnotateIf(id string, items []proto.Item, allowBind bool, allow func() bool) bool {
	return t.AnnotateOwnedIf(id, 0, 0, items, allowBind, allow)
}

// AnnotateOwnedIf attaches observed TTFTMS when (serial, gen) matches stored ownership and allow permits.
func (t *TurnTTFTTracker) AnnotateOwnedIf(id string, serial int, gen uint64, items []proto.Item, allowBind bool, allow func() bool) bool {
	if t == nil || id == "" || len(items) == 0 {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if ScopeStale(id, t.minGen) || (serial > 0 && gen < t.minGen[serial]) || (allow != nil && !allow()) {
		return false
	}
	st := t.sessions[id]
	if st == nil || (serial > 0 && st.ownerSerial > 0 && (st.ownerSerial != serial || st.ownerGen != gen)) || (!st.pendingReady && len(st.bound) == 0) {
		return false
	}
	changed := false
	for i := range items {
		it := &items[i]
		if it.TTFTMS != nil {
			if *it.TTFTMS >= 0 {
				st.bindLocked(it.ID, *it.TTFTMS)
				if allowBind && st.pendingReady && isTTFTAssistantItem(*it) &&
					(it.TS.IsZero() || st.pendingStart.IsZero() || !it.TS.Before(st.pendingStart.Add(-ttftTimestampSlack))) {
					st.pendingReady = false
				}
			}
			continue
		}
		if ms, ok := st.bound[it.ID]; ok {
			it.TTFTMS = proto.Int64(ms)
			changed = true
			continue
		}
		if allowBind && st.pendingReady && isTTFTAssistantItem(*it) {
			if !it.TS.IsZero() && !st.pendingStart.IsZero() && it.TS.Before(st.pendingStart.Add(-ttftTimestampSlack)) {
				continue
			}
			it.TTFTMS = proto.Int64(st.pendingTTFT)
			st.bindLocked(it.ID, st.pendingTTFT)
			st.pendingReady = false
			changed = true
		}
	}
	return changed
}

func (t *TurnTTFTTracker) MayAnnotateRaw(id string, raw json.RawMessage) bool {
	return t.MayAnnotateRawOwned(id, 0, 0, raw)
}

func (t *TurnTTFTTracker) MayAnnotateRawOwned(id string, serial int, gen uint64, raw json.RawMessage) bool {
	return t != nil && len(raw) > 0 && t.HasExactOwned(id, serial, gen)
}

func (t *TurnTTFTTracker) AnnotateRawChecked(id string, raw json.RawMessage, field string, allowBind bool, allow func() bool) json.RawMessage {
	return t.AnnotateRawOwnedChecked(id, 0, 0, raw, field, allowBind, allow)
}

func (t *TurnTTFTTracker) AnnotateRawOwnedChecked(id string, serial int, gen uint64, raw json.RawMessage, field string, allowBind bool, allow func() bool) json.RawMessage {
	if !t.MayAnnotateRawOwned(id, serial, gen, raw) {
		return raw
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return raw
	}
	var items []proto.Item
	if json.Unmarshal(obj[field], &items) != nil || len(items) == 0 {
		return raw
	}
	if !t.AnnotateOwnedIf(id, serial, gen, items, allowBind, allow) {
		return raw
	}
	encoded, err := json.Marshal(items)
	if err != nil {
		return raw
	}
	obj[field] = encoded
	out, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return out
}
