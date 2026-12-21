package autopull

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// SettingStore is the minimal durable setting surface Book needs to persist
// replenish cooldowns and deletion events across manager restarts.
type SettingStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
}

// dirSweep records the latest autopull decision observed for a direction.
type dirSweep struct {
	outcome assistantwire.SelfCheckAutopullOutcome
	at      time.Time
}

// replenishDirState is persisted per direction under ReplenishStateKey.
type replenishDirState struct {
	LastWakeAt    time.Time   `json:"last_wake_at,omitzero"`
	TodoIDs       []string    `json:"todo_ids,omitempty"`
	DeletedEvents []time.Time `json:"deleted_events,omitempty"`
}

// replenishPersisted is the JSON envelope persisted under ReplenishStateKey.
type replenishPersisted struct {
	Directions map[string]replenishDirState `json:"directions,omitempty"`
}

// turnMark tracks an active autopull quiet-hours or replenishment turn across
// Working / Blocked / Done(doneDelay) / Background-held transitions.
type turnMark struct {
	at             time.Time
	seenWorking    bool
	ended          bool
	backgroundHeld bool
}

// StatusSnapshot is a point-in-time read-only copy of Book fields for self-check.
type StatusSnapshot struct {
	recovery             assistantwire.SelfCheckStallRecovery
	idle                 assistantwire.SelfCheckIdleCapacity
	firstSweepAt         time.Time
	lastSweepAt          time.Time
	lastSweepOutcome     assistantwire.SelfCheckAutopullOutcome
	lastQuotaLimitDetail *assistantwire.SelfCheckAutopullQuotaLimitDetail
	lastWake             map[string]time.Time
	lastDirOutcome       map[string]dirSweep
	cooldown             time.Duration
}

// FirstSweepAt returns the timestamp of the first sweep this process recorded; zero before any sweep.
func (s StatusSnapshot) FirstSweepAt() time.Time { return s.firstSweepAt }

// LastSweepAt returns the timestamp of the most recent sweep.
func (s StatusSnapshot) LastSweepAt() time.Time { return s.lastSweepAt }

// LastSweepOutcome returns the global outcome of the most recent sweep.
func (s StatusSnapshot) LastSweepOutcome() assistantwire.SelfCheckAutopullOutcome {
	return s.lastSweepOutcome
}

// LastQuotaLimitDetail returns a defensive copy of the latest recorded quota-limit detail, if any.
func (s StatusSnapshot) LastQuotaLimitDetail() *assistantwire.SelfCheckAutopullQuotaLimitDetail {
	return CloneQuotaDetail(s.lastQuotaLimitDetail)
}

// LastWake returns the last wake timestamp recorded for dirID.
func (s StatusSnapshot) LastWake(dirID string) time.Time { return s.lastWake[dirID] }

// LastDirOutcome returns the recorded sweep outcome and timestamp for dirID.
func (s StatusSnapshot) LastDirOutcome(dirID string) (assistantwire.SelfCheckAutopullOutcome, time.Time, bool) {
	sw, ok := s.lastDirOutcome[dirID]
	return sw.outcome, sw.at, ok
}

// Cooldown returns the effective regular autopull cooldown duration.
func (s StatusSnapshot) Cooldown() time.Duration { return s.cooldown }

// DeletedTodoEvent carries the minimal todo fields needed to attribute a
// deleted auto-replenished to-do without importing root Todo types.
type DeletedTodoEvent struct {
	id                   string
	notes                string
	directionID          string
	supervisor           string
	origin               string
	landed               bool
	alreadyCancelled     bool
	cancelledAt          *time.Time
	doneAt               *time.Time
	supervisionUpdatedAt time.Time
	updatedAt            time.Time
	createdAt            time.Time
}

// NewDeletedTodoEvent constructs an encapsulated DeletedTodoEvent for replenishment quality tracking.
func NewDeletedTodoEvent(id, notes, directionID, supervisor, origin string, landed, alreadyCancelled bool, cancelledAt, doneAt *time.Time, supervisionUpdatedAt, updatedAt, createdAt time.Time) DeletedTodoEvent {
	return DeletedTodoEvent{
		id:                   id,
		notes:                notes,
		directionID:          directionID,
		supervisor:           supervisor,
		origin:               origin,
		landed:               landed,
		alreadyCancelled:     alreadyCancelled,
		cancelledAt:          cancelledAt,
		doneAt:               doneAt,
		supervisionUpdatedAt: supervisionUpdatedAt,
		updatedAt:            updatedAt,
		createdAt:            createdAt,
	}
}

// Book owns in-memory autopull cooldowns, quiet/replenish turn marks, durable
// replenish state cache, sweep outcomes, and fair round-robin cursor.
// Book.mu is a strict leaf lock: never held across store, RPC, or logging I/O.
type Book struct {
	recovery             assistantwire.SelfCheckStallRecovery
	incidents            map[string]incident
	recoveryDirty        bool
	mu                   sync.Mutex
	persistMu            sync.Mutex
	lastWake             map[string]time.Time
	quietTurns           map[string]turnMark
	replenishTurns       map[string]turnMark
	replenishState       map[string]replenishDirState
	replenishLoaded      bool
	firstSweepAt         time.Time
	lastSweepAt          time.Time
	lastSweepOutcome     assistantwire.SelfCheckAutopullOutcome
	lastQuotaLimitDetail *assistantwire.SelfCheckAutopullQuotaLimitDetail
	lastDirOutcome       map[string]dirSweep
	cursor               int
	running              bool
	now                  func() time.Time
	interval             time.Duration
	cooldown             time.Duration
	maxPerTick           int
	replenishCooldown    time.Duration
	replenishMaxPerTick  int

	// Platform-idle consumption history and debounce state. Guarded by mu.
	idleLastCheck     time.Time
	idleQuota         []idleQuotaSample
	idleFirstEligible time.Time
	idle              assistantwire.SelfCheckIdleCapacity
}

// Now returns the current time using any injected clock or time.Now.
func (b *Book) Now() time.Time {
	b.mu.Lock()
	fn := b.now
	b.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

// Interval returns the configured periodic sweep interval.
func (b *Book) Interval() time.Duration {
	b.mu.Lock()
	d := b.interval
	b.mu.Unlock()
	if d > 0 {
		return d
	}
	return DefaultInterval
}

// ReplenishCooldown returns the configured base cooldown for replenishment wakes.
func (b *Book) ReplenishCooldown() time.Duration {
	b.mu.Lock()
	d := b.replenishCooldown
	b.mu.Unlock()
	if d > 0 {
		return d
	}
	return ReplenishBaseCooldown
}

// ReplenishMaxPerTickLimit returns the per-tick cap on replenishment wakes.
func (b *Book) ReplenishMaxPerTickLimit() int {
	b.mu.Lock()
	n := b.replenishMaxPerTick
	b.mu.Unlock()
	if n > 0 {
		return n
	}
	return ReplenishMaxPerTick
}

// SetNow injects a deterministic clock (tests).
func (b *Book) SetNow(fn func() time.Time) {
	b.mu.Lock()
	b.now = fn
	b.mu.Unlock()
}

// SetInterval overrides the periodic sweep interval (tests).
func (b *Book) SetInterval(d time.Duration) {
	b.mu.Lock()
	b.interval = d
	b.mu.Unlock()
}

// SetCooldown overrides the regular direction cooldown (tests).
func (b *Book) SetCooldown(d time.Duration) {
	b.mu.Lock()
	b.cooldown = d
	b.mu.Unlock()
}

// SetMaxPerTick overrides the per-tick wake cap (tests).
func (b *Book) SetMaxPerTick(n int) {
	b.mu.Lock()
	b.maxPerTick = n
	b.mu.Unlock()
}

// SetReplenishCooldown overrides the base replenishment cooldown (tests).
func (b *Book) SetReplenishCooldown(d time.Duration) {
	b.mu.Lock()
	b.replenishCooldown = d
	b.mu.Unlock()
}

// SetReplenishMaxPerTick overrides the per-tick replenishment wake cap (tests).
func (b *Book) SetReplenishMaxPerTick(n int) {
	b.mu.Lock()
	b.replenishMaxPerTick = n
	b.mu.Unlock()
}

// ResetReplenishCache clears in-memory replenish cache so the next call reloads from store (tests).
func (b *Book) ResetReplenishCache() {
	b.mu.Lock()
	b.replenishLoaded = false
	b.replenishState = nil
	b.mu.Unlock()
}

// LastWakeCopy returns a snapshot of the regular last-wake map (tests/diagnostics).
func (b *Book) LastWakeCopy() map[string]time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make(map[string]time.Time, len(b.lastWake))
	for k, v := range b.lastWake {
		out[k] = v
	}
	return out
}

// SetLastWake sets a regular wake timestamp for dirID (tests).
func (b *Book) SetLastWake(dirID string, at time.Time) {
	b.mu.Lock()
	if b.lastWake == nil {
		b.lastWake = map[string]time.Time{}
	}
	b.lastWake[dirID] = at
	b.mu.Unlock()
}

// BeginTick acquires the single-flight guard and snapshots tick parameters.
func (b *Book) BeginTick() (now time.Time, cooldown time.Duration, maxPerTick, startCursor int, ok bool) {
	b.mu.Lock()
	if b.running {
		b.mu.Unlock()
		return time.Time{}, 0, 0, 0, false
	}
	fn := b.now
	cooldown = b.cooldown
	maxPerTick = b.maxPerTick
	startCursor = b.cursor
	b.running = true
	b.mu.Unlock()

	if fn != nil {
		// Release running if a custom clock panics before the caller installs its defer.
		panicking := true
		defer func() {
			if panicking {
				b.mu.Lock()
				b.running = false
				b.mu.Unlock()
			}
		}()
		now = fn()
		panicking = false
	} else {
		now = time.Now()
	}
	if cooldown <= 0 {
		cooldown = DirectionCooldown
	}
	if maxPerTick <= 0 {
		maxPerTick = MaxWakesPerTick
	}
	return now, cooldown, maxPerTick, startCursor, true
}

// EndTick updates the round-robin cursor and releases the single-flight guard.
func (b *Book) EndTick(nextCursor int) {
	b.mu.Lock()
	b.cursor = nextCursor
	b.running = false
	b.mu.Unlock()
}

// Running reports whether a tick currently holds the single-flight guard.
func (b *Book) Running() bool {
	b.mu.Lock()
	r := b.running
	b.mu.Unlock()
	return r
}

func evictOldestTime(m map[string]time.Time, limit int) {
	for len(m) > limit {
		oldestKey := ""
		var oldestAt time.Time
		for k, at := range m {
			if oldestKey == "" || at.Before(oldestAt) || (at.Equal(oldestAt) && k < oldestKey) {
				oldestKey, oldestAt = k, at
			}
		}
		if oldestKey == "" {
			break
		}
		delete(m, oldestKey)
	}
}

func evictOldestTurnMarks(m map[string]turnMark, limit int) {
	for len(m) > limit {
		oldestKey := ""
		var oldestAt time.Time
		for k, mark := range m {
			if oldestKey == "" || mark.at.Before(oldestAt) || (mark.at.Equal(oldestAt) && k < oldestKey) {
				oldestKey, oldestAt = k, mark.at
			}
		}
		if oldestKey == "" {
			break
		}
		delete(m, oldestKey)
	}
}

func evictOldestSweeps(m map[string]dirSweep, limit int) {
	for len(m) > limit {
		oldestKey := ""
		var oldestAt time.Time
		for k, sw := range m {
			if oldestKey == "" || sw.at.Before(oldestAt) || (sw.at.Equal(oldestAt) && k < oldestKey) {
				oldestKey, oldestAt = k, sw.at
			}
		}
		if oldestKey == "" {
			break
		}
		delete(m, oldestKey)
	}
}

func evictOldestReplenish(m map[string]replenishDirState, limit int) {
	for len(m) > limit {
		oldestKey := ""
		var oldestAt time.Time
		for k, st := range m {
			at := st.LastWakeAt
			if len(st.DeletedEvents) > 0 && st.DeletedEvents[len(st.DeletedEvents)-1].After(at) {
				at = st.DeletedEvents[len(st.DeletedEvents)-1]
			}
			if oldestKey == "" || at.Before(oldestAt) || (at.Equal(oldestAt) && k < oldestKey) {
				oldestKey, oldestAt = k, at
			}
		}
		if oldestKey == "" {
			break
		}
		delete(m, oldestKey)
	}
}

// PruneCooldowns removes inactive directions and expired turn marks and enforces bounded map caps.
func (b *Book) PruneCooldowns(ctx context.Context, st SettingStore, logf func(string, ...any), active map[string]bool, now time.Time) {
	b.mu.Lock()
	for id := range b.lastWake {
		if !active[id] {
			delete(b.lastWake, id)
		}
	}
	evictOldestTime(b.lastWake, MaxBookEntries)
	for id := range b.lastDirOutcome {
		if !active[id] {
			delete(b.lastDirOutcome, id)
		}
	}
	evictOldestSweeps(b.lastDirOutcome, MaxBookEntries)
	statePruned := false
	loaded := b.replenishLoaded
	if loaded {
		for id := range b.replenishState {
			if !active[id] {
				delete(b.replenishState, id)
				statePruned = true
			}
		}
		if len(b.replenishState) > MaxBookEntries {
			evictOldestReplenish(b.replenishState, MaxBookEntries)
			statePruned = true
		}
	}
	for k, mark := range b.quietTurns {
		if !WithinRecentWindow(mark.at, now, TurnHoldMax) {
			delete(b.quietTurns, k)
		}
	}
	evictOldestTurnMarks(b.quietTurns, MaxBookEntries)
	for k, mark := range b.replenishTurns {
		if !WithinRecentWindow(mark.at, now, TurnHoldMax) {
			delete(b.replenishTurns, k)
		}
	}
	evictOldestTurnMarks(b.replenishTurns, MaxBookEntries)
	b.mu.Unlock()
	if statePruned && loaded {
		b.SaveReplenishState(ctx, st, logf)
	}
}

// mergeReplenishDirState merges persisted state with any in-memory events recorded prior to load.
func mergeReplenishDirState(mem, stored replenishDirState) replenishDirState {
	out := mem
	if stored.LastWakeAt.After(out.LastWakeAt) {
		out.LastWakeAt = stored.LastWakeAt
	}
	seenID := make(map[string]bool, len(out.TodoIDs)+len(stored.TodoIDs))
	mergedIDs := make([]string, 0, len(stored.TodoIDs)+len(out.TodoIDs))
	for _, id := range stored.TodoIDs {
		if id != "" && !seenID[id] {
			seenID[id] = true
			mergedIDs = append(mergedIDs, id)
		}
	}
	for _, id := range out.TodoIDs {
		if id != "" && !seenID[id] {
			seenID[id] = true
			mergedIDs = append(mergedIDs, id)
		}
	}
	if len(mergedIDs) > ReplenishMaxTrackedIDs {
		mergedIDs = mergedIDs[len(mergedIDs)-ReplenishMaxTrackedIDs:]
	}
	out.TodoIDs = mergedIDs

	mergedDel := make([]time.Time, 0, len(stored.DeletedEvents)+len(out.DeletedEvents))
	for _, ts := range stored.DeletedEvents {
		if !ts.IsZero() {
			mergedDel = append(mergedDel, ts.UTC())
		}
	}
	for _, ts := range out.DeletedEvents {
		if !ts.IsZero() && !slices.ContainsFunc(mergedDel, func(prev time.Time) bool { return prev.Equal(ts) }) {
			mergedDel = append(mergedDel, ts.UTC())
		}
	}
	slices.SortFunc(mergedDel, func(a, b time.Time) int { return a.Compare(b) })
	if len(mergedDel) > ReplenishMaxDeletions {
		mergedDel = mergedDel[len(mergedDel)-ReplenishMaxDeletions:]
	}
	out.DeletedEvents = mergedDel
	return out
}

// EnsureReplenishLoaded loads durable replenishment state from st once. Returns false
// when reading st fails so callers fail closed instead of bypassing cooldowns or wiping store state.
func (b *Book) EnsureReplenishLoaded(ctx context.Context, st SettingStore, logf func(string, ...any)) bool {
	b.mu.Lock()
	loaded := b.replenishLoaded
	b.mu.Unlock()
	if loaded {
		return true
	}
	if st == nil {
		b.mu.Lock()
		b.replenishLoaded = true
		b.mu.Unlock()
		return true
	}
	var doc replenishPersisted
	_, err := st.Setting(ctx, ReplenishStateKey, &doc)
	if err != nil {
		if logf != nil {
			logf("autopull: load replenish state: %v", err)
		}
		return false
	}
	b.mu.Lock()
	if !b.replenishLoaded {
		if b.replenishState == nil {
			b.replenishState = map[string]replenishDirState{}
		}
		for dirID, entry := range doc.Directions {
			if dirID == "" {
				continue
			}
			b.replenishState[dirID] = mergeReplenishDirState(b.replenishState[dirID], entry)
		}
		evictOldestReplenish(b.replenishState, MaxBookEntries)
		b.replenishLoaded = true
	}
	b.mu.Unlock()
	return true
}

// SaveReplenishState persists the in-memory replenishment state to st only after initial load succeeded.
func (b *Book) SaveReplenishState(ctx context.Context, st SettingStore, logf func(string, ...any)) {
	if st == nil {
		return
	}
	b.persistMu.Lock()
	defer b.persistMu.Unlock()

	b.mu.Lock()
	if !b.replenishLoaded {
		// Fail closed: never overwrite durable state in Postgres with an incomplete
		// in-memory snapshot when initial load did not succeed.
		b.mu.Unlock()
		return
	}
	doc := replenishPersisted{
		Directions: make(map[string]replenishDirState, len(b.replenishState)),
	}
	for id, entry := range b.replenishState {
		doc.Directions[id] = replenishDirState{
			LastWakeAt:    entry.LastWakeAt,
			TodoIDs:       slices.Clone(entry.TodoIDs),
			DeletedEvents: slices.Clone(entry.DeletedEvents),
		}
	}
	b.mu.Unlock()

	if err := st.PutSetting(ctx, ReplenishStateKey, doc); err != nil && logf != nil {
		logf("autopull: persist replenish state: %v", err)
	}
}

// RecordReplenishWake records a replenishment wake timestamp for dirID and persists it.
func (b *Book) RecordReplenishWake(ctx context.Context, st SettingStore, logf func(string, ...any), dirID string, now time.Time) {
	if dirID == "" {
		return
	}
	b.EnsureReplenishLoaded(ctx, st, logf)
	b.mu.Lock()
	if b.replenishState == nil {
		b.replenishState = map[string]replenishDirState{}
	}
	entry := b.replenishState[dirID]
	entry.LastWakeAt = now.UTC()
	b.replenishState[dirID] = entry
	evictOldestReplenish(b.replenishState, MaxBookEntries)
	b.mu.Unlock()
	b.SaveReplenishState(ctx, st, logf)
}

// RecordReplenishTodoCreated tracks a todo created during an active replenishment turn.
func (b *Book) RecordReplenishTodoCreated(ctx context.Context, st SettingStore, logf func(string, ...any), dirID, todoID string) {
	dirID = strings.TrimSpace(dirID)
	todoID = strings.TrimSpace(todoID)
	if dirID == "" || todoID == "" {
		return
	}
	b.EnsureReplenishLoaded(ctx, st, logf)
	b.mu.Lock()
	if b.replenishState == nil {
		b.replenishState = map[string]replenishDirState{}
	}
	entry := b.replenishState[dirID]
	if !slices.Contains(entry.TodoIDs, todoID) {
		entry.TodoIDs = append(entry.TodoIDs, todoID)
		if len(entry.TodoIDs) > ReplenishMaxTrackedIDs {
			entry.TodoIDs = entry.TodoIDs[len(entry.TodoIDs)-ReplenishMaxTrackedIDs:]
		}
	}
	b.replenishState[dirID] = entry
	evictOldestReplenish(b.replenishState, MaxBookEntries)
	b.mu.Unlock()
	b.SaveReplenishState(ctx, st, logf)
}

// RecordReplenishTodoDeleted records a rejection timestamp when an auto-replenished to-do is deleted.
func (b *Book) RecordReplenishTodoDeleted(ctx context.Context, st SettingStore, logf func(string, ...any), ev DeletedTodoEvent, now time.Time) {
	if ev.id == "" || ev.landed {
		return
	}
	b.EnsureReplenishLoaded(ctx, st, logf)
	marked := HasReplenishMarker(ev.notes)
	// Deleting a historically cancelled to-do preserves its original cancellation timestamp
	// instead of stamping now, so housekeeping after a newer landed task cannot re-trigger backoff.
	eventAt := now.UTC()
	if ev.alreadyCancelled {
		eventAt = RejectTime(QualityRecord{
			cancelledAt:          ev.cancelledAt,
			doneAt:               ev.doneAt,
			supervisionUpdatedAt: ev.supervisionUpdatedAt,
			updatedAt:            ev.updatedAt,
			createdAt:            ev.createdAt,
		}, now)
	}
	b.mu.Lock()
	dirID := ""
	tracked := false
	for id, ds := range b.replenishState {
		if slices.Contains(ds.TodoIDs, ev.id) {
			dirID = id
			tracked = true
			break
		}
	}
	if !tracked && !marked {
		b.mu.Unlock()
		return
	}
	if dirID == "" {
		dirID = strings.TrimSpace(ev.directionID)
	}
	if dirID == "" {
		dirID = strings.TrimSpace(ev.supervisor)
	}
	if dirID == "" {
		dirID = strings.TrimSpace(ev.origin)
	}
	if dirID == "" {
		b.mu.Unlock()
		return
	}
	if b.replenishState == nil {
		b.replenishState = map[string]replenishDirState{}
	}
	entry := b.replenishState[dirID]
	entry.DeletedEvents = append(entry.DeletedEvents, eventAt)
	slices.SortFunc(entry.DeletedEvents, func(a, b time.Time) int { return a.Compare(b) })
	if len(entry.DeletedEvents) > ReplenishMaxDeletions {
		entry.DeletedEvents = entry.DeletedEvents[len(entry.DeletedEvents)-ReplenishMaxDeletions:]
	}
	b.replenishState[dirID] = entry
	evictOldestReplenish(b.replenishState, MaxBookEntries)
	b.mu.Unlock()
	b.SaveReplenishState(ctx, st, logf)
}

// replenishDirSnapshot returns a cloned snapshot of dirID's replenish state.
func (b *Book) replenishDirSnapshot(dirID string) replenishDirState {
	b.mu.Lock()
	defer b.mu.Unlock()
	entry := b.replenishState[dirID]
	return replenishDirState{
		LastWakeAt:    entry.LastWakeAt,
		TodoIDs:       slices.Clone(entry.TodoIDs),
		DeletedEvents: slices.Clone(entry.DeletedEvents),
	}
}

// ReplenishLastWake returns the recorded replenishment wake timestamp for dirID.
func (b *Book) ReplenishLastWake(dirID string) time.Time {
	return b.replenishDirSnapshot(dirID).LastWakeAt
}

// ReplenishTrackedTodoIDs returns a copy of tracked auto-replenished to-do IDs for dirID.
func (b *Book) ReplenishTrackedTodoIDs(dirID string) []string {
	return b.replenishDirSnapshot(dirID).TodoIDs
}

// ReplenishDeletedEvents returns a copy of recorded replenishment deletion timestamps for dirID.
func (b *Book) ReplenishDeletedEvents(dirID string) []time.Time {
	return b.replenishDirSnapshot(dirID).DeletedEvents
}

// ComputeQuality evaluates dirID's replenishment cooldown and quality backoff against records at now.
func (b *Book) ComputeQuality(dirID string, records []QualityRecord, now time.Time) QualityState {
	base := b.ReplenishCooldown()
	if dirID == "" {
		return QualityState{effectiveCooldown: base}
	}
	return computeQuality(b.replenishDirSnapshot(dirID), records, now, base)
}

// StatusSnapshot returns a point-in-time read-only copy of sweep/wake state for self-check.
func (b *Book) StatusSnapshot() StatusSnapshot {
	b.mu.Lock()
	defer b.mu.Unlock()
	lastWake := make(map[string]time.Time, len(b.lastWake))
	for k, v := range b.lastWake {
		lastWake[k] = v
	}
	lastDir := make(map[string]dirSweep, len(b.lastDirOutcome))
	for k, v := range b.lastDirOutcome {
		lastDir[k] = v
	}
	cd := b.cooldown
	if cd <= 0 {
		cd = DirectionCooldown
	}
	return StatusSnapshot{
		idle:                 b.idle,
		recovery:             b.recovery,
		firstSweepAt:         b.firstSweepAt,
		lastSweepAt:          b.lastSweepAt,
		lastSweepOutcome:     b.lastSweepOutcome,
		lastQuotaLimitDetail: CloneQuotaDetail(b.lastQuotaLimitDetail),
		lastWake:             lastWake,
		lastDirOutcome:       lastDir,
		cooldown:             cd,
	}
}

func turnKey(canonMachine, sessionID string) (sid, key string) {
	sid = strings.TrimSpace(sessionID)
	if sid == "" {
		return "", ""
	}
	return sid, canonMachine + "\x00" + sid
}

func deleteTurnMarks(m map[string]turnMark, canonMachine, sid, key string, onlyEnded bool) {
	if len(m) == 0 {
		return
	}
	drop := func(k string) {
		mark, ok := m[k]
		if !ok {
			return
		}
		if onlyEnded && !mark.ended {
			return
		}
		delete(m, k)
	}
	if canonMachine != "" {
		drop(key)
		drop("\x00" + sid)
		return
	}
	suffix := "\x00" + sid
	for k := range m {
		if strings.HasSuffix(k, suffix) {
			drop(k)
		}
	}
}

func updateTurnMarksFlags(m map[string]turnMark, canonMachine, sid, key string, ended, backgroundHeld bool) {
	if len(m) == 0 {
		return
	}
	update := func(k string) {
		mark, ok := m[k]
		if !ok {
			return
		}
		mark.ended = ended
		mark.backgroundHeld = backgroundHeld
		m[k] = mark
	}
	if canonMachine != "" {
		update(key)
		update("\x00" + sid)
		return
	}
	suffix := "\x00" + sid
	for k := range m {
		if strings.HasSuffix(k, suffix) {
			update(k)
		}
	}
}

func updateTurnMarksWorking(m map[string]turnMark, canonMachine, sid, key string, wokeByTask bool) {
	if len(m) == 0 {
		return
	}
	update := func(k string) {
		mark, ok := m[k]
		if !ok {
			return
		}
		if !mark.seenWorking && !mark.ended {
			mark.seenWorking = true
			mark.backgroundHeld = false
			m[k] = mark
			return
		}
		if wokeByTask && mark.backgroundHeld && !mark.ended {
			mark.seenWorking = true
			mark.backgroundHeld = false
			m[k] = mark
			return
		}
		// A brand-new non-autopull turn started; clear the stale mark immediately.
		delete(m, k)
	}
	if canonMachine != "" {
		update(key)
		update("\x00" + sid)
		return
	}
	suffix := "\x00" + sid
	for k := range m {
		if strings.HasSuffix(k, suffix) {
			update(k)
		}
	}
}

// OnTurnWorking tracks non-meeting Working transitions and clears stale marks when a new unrelated turn starts.
func (b *Book) OnTurnWorking(canonMachine, sessionID string, wokeByTask bool) {
	sid, key := turnKey(canonMachine, sessionID)
	if sid == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	updateTurnMarksWorking(b.quietTurns, canonMachine, sid, key, wokeByTask)
	updateTurnMarksWorking(b.replenishTurns, canonMachine, sid, key, wokeByTask)
}

// OnTurnEndSeen synchronously clears replenishTurns on non-background turn end and marks quietTurns ended.
func (b *Book) OnTurnEndSeen(canonMachine, sessionID string, background bool) {
	sid, key := turnKey(canonMachine, sessionID)
	if sid == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !background {
		deleteTurnMarks(b.replenishTurns, canonMachine, sid, key, false)
		updateTurnMarksFlags(b.quietTurns, canonMachine, sid, key, true, false)
		return
	}
	updateTurnMarksFlags(b.quietTurns, canonMachine, sid, key, false, true)
	updateTurnMarksFlags(b.replenishTurns, canonMachine, sid, key, false, true)
}

// HoldQuietTurn keeps a quiet-hours turn mark active when delayed settlement defers on background work.
func (b *Book) HoldQuietTurn(canonMachine, sessionID string) {
	sid, key := turnKey(canonMachine, sessionID)
	if sid == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	updateTurnMarksFlags(b.quietTurns, canonMachine, sid, key, false, true)
}

// ClearStaleTurns removes ended marks on finishStale without clobbering a freshly started autopull turn.
func (b *Book) ClearStaleTurns(canonMachine, sessionID string) {
	sid, key := turnKey(canonMachine, sessionID)
	if sid == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	deleteTurnMarks(b.quietTurns, canonMachine, sid, key, true)
	deleteTurnMarks(b.replenishTurns, canonMachine, sid, key, true)
}

// PruneGoneTurns deletes quiet and replenish marks for sessions that disappeared from a machine's list.
func (b *Book) PruneGoneTurns(canonMachine string, list []proto.Session) {
	if canonMachine == "" {
		return
	}
	prefix := canonMachine + "\x00"
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.quietTurns) == 0 && len(b.replenishTurns) == 0 {
		return
	}
	hasForMachine := false
	for k := range b.quietTurns {
		if strings.HasPrefix(k, prefix) {
			hasForMachine = true
			break
		}
	}
	if !hasForMachine {
		for k := range b.replenishTurns {
			if strings.HasPrefix(k, prefix) {
				hasForMachine = true
				break
			}
		}
	}
	if !hasForMachine {
		return
	}
	listed := make(map[string]bool, len(list))
	for _, c := range list {
		if sid := strings.TrimSpace(c.SessionID); sid != "" {
			listed[sid] = true
		}
	}
	for k := range b.quietTurns {
		if strings.HasPrefix(k, prefix) && !listed[k[len(prefix):]] {
			delete(b.quietTurns, k)
		}
	}
	for k := range b.replenishTurns {
		if strings.HasPrefix(k, prefix) && !listed[k[len(prefix):]] {
			delete(b.replenishTurns, k)
		}
	}
}

// MarkReplenishTurn marks (canonMachine, sessionID) as running a replenishment wake turn.
func (b *Book) MarkReplenishTurn(canonMachine, sessionID string, now time.Time) {
	sid, key := turnKey(canonMachine, sessionID)
	if sid == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.replenishTurns == nil {
		b.replenishTurns = map[string]turnMark{}
	}
	for k, mark := range b.replenishTurns {
		if !WithinRecentWindow(mark.at, now, TurnHoldMax) {
			delete(b.replenishTurns, k)
		}
	}
	b.replenishTurns[key] = turnMark{at: now}
	evictOldestTurnMarks(b.replenishTurns, MaxBookEntries)
}

// ClearReplenishTurn removes any replenishment turn mark for (canonMachine, sessionID).
func (b *Book) ClearReplenishTurn(canonMachine, sessionID string) {
	sid, key := turnKey(canonMachine, sessionID)
	if sid == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	deleteTurnMarks(b.replenishTurns, canonMachine, sid, key, false)
}

// ReplenishTurnActive reports whether (canonMachine, sessionID) has a fresh replenishment turn mark.
func (b *Book) ReplenishTurnActive(canonMachine, sessionID string) bool {
	sid, key := turnKey(canonMachine, sessionID)
	if sid == "" {
		return false
	}
	now := b.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.replenishTurns) == 0 {
		return false
	}
	if canonMachine != "" {
		if mark, ok := b.replenishTurns[key]; ok {
			if WithinRecentWindow(mark.at, now, TurnHoldMax) {
				return true
			}
			delete(b.replenishTurns, key)
		}
		return false
	}
	suffix := "\x00" + sid
	for k, mark := range b.replenishTurns {
		if !strings.HasSuffix(k, suffix) {
			continue
		}
		if WithinRecentWindow(mark.at, now, TurnHoldMax) {
			return true
		}
		delete(b.replenishTurns, k)
	}
	return false
}

// MarkQuietTurn marks (canonMachine, sessionID) as woken during quiet hours so non-P0 notifications are suppressed.
func (b *Book) MarkQuietTurn(canonMachine, sessionID string, now time.Time) {
	sid, key := turnKey(canonMachine, sessionID)
	if sid == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.quietTurns == nil {
		b.quietTurns = map[string]turnMark{}
	}
	for k, mark := range b.quietTurns {
		if !WithinRecentWindow(mark.at, now, TurnHoldMax) {
			delete(b.quietTurns, k)
		}
	}
	b.quietTurns[key] = turnMark{at: now}
	evictOldestTurnMarks(b.quietTurns, MaxBookEntries)
}

// ClearQuietTurn removes any quiet-hours turn mark for (canonMachine, sessionID).
func (b *Book) ClearQuietTurn(canonMachine, sessionID string) {
	sid, key := turnKey(canonMachine, sessionID)
	if sid == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	deleteTurnMarks(b.quietTurns, canonMachine, sid, key, false)
}

// QuietTurnActive reports whether (canonMachine, sessionID) has a fresh quiet-hours autopull turn mark.
func (b *Book) QuietTurnActive(canonMachine, sessionID string) bool {
	sid, key := turnKey(canonMachine, sessionID)
	if sid == "" {
		return false
	}
	now := b.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.quietTurns) == 0 {
		return false
	}
	if canonMachine != "" {
		if mark, ok := b.quietTurns[key]; ok {
			if WithinRecentWindow(mark.at, now, TurnHoldMax) {
				return true
			}
			delete(b.quietTurns, key)
		}
		return false
	}
	suffix := "\x00" + sid
	for k, mark := range b.quietTurns {
		if !strings.HasSuffix(k, suffix) {
			continue
		}
		if WithinRecentWindow(mark.at, now, TurnHoldMax) {
			return true
		}
		delete(b.quietTurns, k)
	}
	return false
}

// ConsumeQuietTurn clears and reports whether (canonMachine, sessionID) had an active quiet-hours mark.
func (b *Book) ConsumeQuietTurn(canonMachine, sessionID string) bool {
	sid, key := turnKey(canonMachine, sessionID)
	if sid == "" {
		return false
	}
	now := b.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.quietTurns) == 0 {
		return false
	}
	if canonMachine != "" {
		mark, ok := b.quietTurns[key]
		delete(b.quietTurns, key)
		delete(b.quietTurns, "\x00"+sid)
		return ok && WithinRecentWindow(mark.at, now, TurnHoldMax)
	}
	suffix := "\x00" + sid
	active := false
	for k, mark := range b.quietTurns {
		if !strings.HasSuffix(k, suffix) {
			continue
		}
		if WithinRecentWindow(mark.at, now, TurnHoldMax) {
			active = true
		}
		delete(b.quietTurns, k)
	}
	return active
}

// RecordSweep stores the latest overall and per-direction sweep outcomes.
func (b *Book) RecordSweep(now time.Time, globalOutcome assistantwire.SelfCheckAutopullOutcome, dirOutcomes map[string]assistantwire.SelfCheckAutopullOutcome) {
	b.RecordSweepWithQuota(now, globalOutcome, dirOutcomes, nil)
}

// RecordSweepWithQuota stores the latest overall and per-direction sweep outcomes along with
// a defensive copy of detail when globalOutcome is SelfCheckAutopullQuotaLimit (clearing it otherwise).
func (b *Book) RecordSweepWithQuota(now time.Time, globalOutcome assistantwire.SelfCheckAutopullOutcome, dirOutcomes map[string]assistantwire.SelfCheckAutopullOutcome, detail *assistantwire.SelfCheckAutopullQuotaLimitDetail) {
	b.mu.Lock()
	defer b.mu.Unlock()
	at := now.UTC()
	if b.firstSweepAt.IsZero() {
		b.firstSweepAt = at
	}
	b.lastSweepAt = at
	b.lastSweepOutcome = globalOutcome
	if globalOutcome == assistantwire.SelfCheckAutopullQuotaLimit {
		b.lastQuotaLimitDetail = CloneQuotaDetail(detail)
	} else {
		b.lastQuotaLimitDetail = nil
	}
	if len(dirOutcomes) > 0 {
		if b.lastDirOutcome == nil {
			b.lastDirOutcome = make(map[string]dirSweep, len(dirOutcomes))
		}
		for id, outcome := range dirOutcomes {
			if id != "" && outcome != "" {
				b.lastDirOutcome[id] = dirSweep{outcome: outcome, at: at}
			}
		}
		evictOldestSweeps(b.lastDirOutcome, MaxBookEntries)
	}
}

// RecordGlobalSweep assigns one global outcome across dirIDs.
func (b *Book) RecordGlobalSweep(now time.Time, dirIDs []string, outcome assistantwire.SelfCheckAutopullOutcome) {
	dirOutcomes := make(map[string]assistantwire.SelfCheckAutopullOutcome, len(dirIDs))
	for _, id := range dirIDs {
		if id != "" {
			dirOutcomes[id] = outcome
		}
	}
	b.RecordSweep(now, outcome, dirOutcomes)
}

// InCooldown reports whether dirID was woken within cooldown before now.
func (b *Book) InCooldown(dirID string, now time.Time, cooldown time.Duration) bool {
	b.mu.Lock()
	last, ok := b.lastWake[dirID]
	b.mu.Unlock()
	return ok && WithinRecentWindow(last, now, cooldown)
}

// RecordWake records a regular autopull wake timestamp for dirID.
func (b *Book) RecordWake(dirID string, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.lastWake == nil {
		b.lastWake = map[string]time.Time{}
	}
	b.lastWake[dirID] = now
	evictOldestTime(b.lastWake, MaxBookEntries)
}
