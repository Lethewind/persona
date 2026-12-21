package resident

import (
	"bytes"
	"cmp"
	"encoding/json"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxDirtyStates = 2048
	maxFoundDirs   = 512
)

// DirtyRecord is one unconfirmed session-state snapshot retained across reconnects.
type DirtyRecord struct {
	session string
	version uint64
	payload []byte
	resyncs uint8
}

func (r DirtyRecord) Session() string { return r.session }
func (r DirtyRecord) Version() uint64 { return r.version }
func (r DirtyRecord) Payload() []byte { return bytes.Clone(r.payload) }

// StateDirty tracks unconfirmed session-state writes and discovered Claude dirs across reconnects.
// It uses an independent mutex and never calls back into the node root package while holding mu.
type StateDirty struct {
	connEpoch atomic.Uint64

	mu      sync.Mutex
	nextVer uint64
	entries map[string]DirtyRecord
	dirs    []string
}

func NewStateDirty() *StateDirty { return &StateDirty{entries: map[string]DirtyRecord{}} }

func (s *StateDirty) NextConnEpoch() uint64 {
	if s == nil {
		return 0
	}
	return s.connEpoch.Add(1)
}

func (s *StateDirty) ConnEpoch() uint64 {
	if s == nil {
		return 0
	}
	if v := s.connEpoch.Load(); v > 0 {
		return v
	}
	return 1
}

// Record stores the newest state for session (evicting oldest past 2048) and returns its version.
func (s *StateDirty) Record(session string, payload []byte) uint64 {
	if s == nil || session == "" {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries == nil {
		s.entries = map[string]DirtyRecord{}
	}
	s.nextVer++
	if _, exists := s.entries[session]; !exists && len(s.entries) >= maxDirtyStates {
		var oldestKey string
		var oldestVer uint64
		for k, e := range s.entries {
			if oldestKey == "" || e.version < oldestVer {
				oldestKey, oldestVer = k, e.version
			}
		}
		delete(s.entries, oldestKey)
	}
	s.entries[session] = DirtyRecord{session: session, version: s.nextVer, payload: bytes.Clone(payload)}
	return s.nextVer
}

func (s *StateDirty) ClearClean(session string, expectedVer uint64) {
	if s == nil || session == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur, ok := s.entries[session]; ok && (expectedVer == 0 || cur.version <= expectedVer) {
		delete(s.entries, session)
	}
}

func (s *StateDirty) MatchesVersion(session string, version uint64) bool {
	if s == nil || session == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.entries[session]
	return ok && cur.version == version
}

func (s *StateDirty) SnapshotDirty() []DirtyRecord {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	out := make([]DirtyRecord, 0, len(s.entries))
	for _, rec := range s.entries {
		out = append(out, DirtyRecord{session: rec.session, version: rec.version, payload: bytes.Clone(rec.payload)})
	}
	s.mu.Unlock()
	slices.SortFunc(out, func(a, b DirtyRecord) int { return cmp.Compare(a.version, b.version) })
	return out
}

func (s *StateDirty) RecordFoundClaudeDirs(dirs []string) {
	if s == nil || len(dirs) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range dirs {
		if d == "" || slices.Contains(s.dirs, d) {
			continue
		}
		if len(s.dirs) >= maxFoundDirs {
			s.dirs = s.dirs[1:]
		}
		s.dirs = append(s.dirs, d)
	}
}

func (s *StateDirty) MissingClaudeDirs(known []string) []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var missing []string
	for _, d := range s.dirs {
		if !slices.Contains(known, d) {
			missing = append(missing, d)
		}
	}
	return missing
}

// transientNodeStateKeys are node-local sessionState fields not stored in db.NodeSession.
var transientNodeStateKeys = map[string]bool{
	"is_main": true, "is_leader": true, "main_compact_window": true,
	"style_instructions": true, "supervision_instructions": true, "supervision_role": true,
	"task_instructions": true, "task_instruction_file": true, "task_instruction_channel": true,
	"task_id": true, "workspace_id": true, "workspace_host": true, "workspace_label": true,
	"persona_tab": true, "plan_then": true, "dispatch_readonly": true, "auto_degraded": true,
	"compaction": true, "round_fork_of": true, "start_title": true,
	"pending_rewind_anchor": true, "pending_rewind_cut_uuid": true, "pending_rewind_reset": true,
	"retired_at_epoch": true, "min_segment_epoch": true,
	"model_from_recovery": true, "task_execution": true,
	"codex_start_tier": true, "desktop_import_plan": true, "guest_web_read": true,
}

const remoteSessionFilterWindow = 59 * 24 * time.Hour

// isAgedOutRemoteFilter reports whether payload matches a session intentionally omitted by
// db.NodeSessions's 60-day query filter (older than 59d, no creation_id, non-user/exit stop_cause).
func isAgedOutRemoteFilter(payload []byte, now time.Time) bool {
	var hdr struct {
		StartedAt  time.Time `json:"started_at"`
		CreationID string    `json:"creation_id"`
		StopCause  string    `json:"stop_cause"`
	}
	if json.Unmarshal(payload, &hdr) != nil || hdr.StartedAt.IsZero() || hdr.CreationID != "" {
		return false
	}
	if hdr.StopCause == "user" || hdr.StopCause == "exit" {
		return false
	}
	return now.Sub(hdr.StartedAt) > remoteSessionFilterWindow
}

// StateMatchesRemote compares local vs remote sessionState JSON, ignoring transient fields and UTC/µs timestamp formatting.
func StateMatchesRemote(localJSON, remoteJSON []byte) bool {
	if bytes.Equal(localJSON, remoteJSON) {
		return true
	}
	var loc, rem map[string]any
	if json.Unmarshal(localJSON, &loc) != nil || json.Unmarshal(remoteJSON, &rem) != nil {
		return false
	}
	norm := func(m map[string]any) (time.Time, bool) {
		var started time.Time
		var has bool
		if raw, ok := m["started_at"].(string); ok {
			if t, err := time.Parse(time.RFC3339Nano, raw); err == nil && !t.IsZero() {
				started, has = t.UTC().Truncate(time.Microsecond), true
			}
		}
		delete(m, "started_at")
		for k, v := range m {
			if transientNodeStateKeys[k] || v == nil {
				delete(m, k)
			}
		}
		return started, has
	}
	locT, locHas := norm(loc)
	remT, remHas := norm(rem)
	if locHas && (!remHas || !locT.Equal(remT)) {
		return false
	}
	return reflect.DeepEqual(loc, rem)
}

func (s *StateDirty) ReconcileRemote(remote map[string][]byte) []DirtyRecord {
	if s == nil {
		return nil
	}
	now := time.Now()
	var resend []DirtyRecord
	for _, rec := range s.SnapshotDirty() {
		if rem, ok := remote[rec.session]; ok {
			if StateMatchesRemote(rec.payload, rem) {
				s.ClearClean(rec.session, rec.version)
				continue
			}
		} else if isAgedOutRemoteFilter(rec.payload, now) {
			s.mu.Lock()
			cur, ok := s.entries[rec.session]
			skip := false
			if ok && cur.version == rec.version {
				if cur.resyncs >= 1 {
					delete(s.entries, rec.session)
					skip = true
				} else {
					cur.resyncs++
					s.entries[rec.session] = cur
				}
			}
			s.mu.Unlock()
			if skip {
				continue
			}
		}
		resend = append(resend, rec)
	}
	return resend
}

func StatesMatch[T any](a, b T) bool {
	aj, errA := json.Marshal(a)
	bj, errB := json.Marshal(b)
	return errA == nil && errB == nil && StateMatchesRemote(aj, bj)
}

// ReconcileMerged seeds unconfirmed dirty entries into local state BEFORE merging remote sessions,
// then runs merge(remote) so local dirty fields and guest-revocation latches win while hub-merged
// monotonic fields and remote guest revocations fold cleanly on top, and pushes post-merge diffs.
func ReconcileMerged[T any](
	s *StateDirty,
	remote map[string]T,
	merge func(map[string]T),
	inspect func(id string) (cur T, inMem, localRevoked bool),
	isRevoked func(T) bool,
	send func(id string, v T, ver, epoch uint64),
) {
	if s == nil {
		merge(remote)
		return
	}
	encoded := make(map[string][]byte, len(remote))
	for id, v := range remote {
		if raw, err := json.Marshal(v); err == nil {
			encoded[id] = raw
		}
	}
	type pendingItem struct {
		rec   DirtyRecord
		dirty T
	}
	// Step 1: Seed unconfirmed dirty entries before merging remote sessions (fresh L2 Node starts empty).
	var items []pendingItem
	var seed map[string]T
	for _, rec := range s.ReconcileRemote(encoded) {
		var dirty T
		if json.Unmarshal(rec.payload, &dirty) != nil {
			continue
		}
		if rem, hasRem := remote[rec.session]; hasRem && isRevoked(rem) {
			s.ClearClean(rec.session, rec.version)
			continue
		}
		items = append(items, pendingItem{rec: rec, dirty: dirty})
		if _, inMem, localRevoked := inspect(rec.session); !inMem && !localRevoked {
			if seed == nil {
				seed = map[string]T{}
			}
			seed[rec.session] = dirty
		}
	}
	if len(seed) > 0 {
		merge(seed)
	}
	// Step 2: Merge Hub's remote sessions on top of seeded local state.
	merge(remote)
	// Step 3: Inspect post-merge state and push only genuine diffs or fail-closed revocation tombstones.
	epoch := s.ConnEpoch()
	for _, it := range items {
		id := it.rec.session
		rem, hasRem := remote[id]
		if hasRem && isRevoked(rem) {
			s.ClearClean(id, it.rec.version)
			continue
		}
		cur, inMem, localRevoked := inspect(id)
		if localRevoked {
			if isRevoked(it.dirty) {
				send(id, it.dirty, it.rec.version, epoch)
			} else {
				s.ClearClean(id, it.rec.version)
			}
			continue
		}
		if !inMem || (hasRem && StatesMatch(cur, rem)) {
			s.ClearClean(id, it.rec.version)
			continue
		}
		send(id, cur, it.rec.version, epoch)
	}
}

func RecordState[T any](s *StateDirty, session string, v T) uint64 {
	if s == nil || session == "" {
		return 0
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return 0
	}
	return s.Record(session, raw)
}
