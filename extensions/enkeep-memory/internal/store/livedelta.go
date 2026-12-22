package store

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

// LiveDeltaFile is the append-only lock-free delta log beside state.json.
// Mode is strictly 0600; every line is one self-contained JSON LiveDeltaEvent carrying a unique
// idempotent EventID and monotonic Seq. Fast-Path ingestion and mark_wrong/restore tombstones append
// here without contending on runMu or Store.Lock(), while Daily/Weekly/Reruns drain in strict order:
// Drain LiveDelta -> Write Primary State (checking tombstones) -> Publish -> Truncate LiveDelta.
const (
	LiveDeltaFile = "live-delta.jsonl"

	maxLiveDeltaLineBytes   = 4 << 20
	maxAppliedLiveDeltaKeys = 4096

	// FastCueRollingWindowDays and FastCueMinPrecision govern the
	// 7-day rolling precision circuit breaker for expanded fastCue terms.
	FastCueRollingWindowDays = 7
	FastCueMinPrecision      = 0.30
	fastCueTelemetryKeepDays = 30
)

// LiveDeltaKind identifies the mutation carried by one LiveDeltaEvent.
type LiveDeltaKind string

const (
	LiveDeltaFastObserve LiveDeltaKind = "fast_observe"
	LiveDeltaMarkWrong   LiveDeltaKind = "mark_wrong"
	LiveDeltaRestore     LiveDeltaKind = "restore"
	LiveDeltaFastSeen    LiveDeltaKind = "fast_seen"
	LiveDeltaFastCueStat LiveDeltaKind = "fast_cue_stat"
)

// FastCueDayStats tracks per-day fastCue hits and kept observations for the 7-day rolling precision gate.
type FastCueDayStats struct {
	CueHits         int `json:"cue_hits,omitempty"`
	ObsKept         int `json:"obs_kept,omitempty"`
	ExpandedCueHits int `json:"expanded_cue_hits,omitempty"`
	ExpandedObsKept int `json:"expanded_obs_kept,omitempty"`
}

// FastCuePrecisionReport summarizes the trailing 7-day fast_cue_hits -> obs_kept rolling precision window.
type FastCuePrecisionReport struct {
	AsOfDay          string  `json:"as_of_day"`
	WindowDays       int     `json:"window_days"`
	CueHits          int     `json:"cue_hits"`
	ObsKept          int     `json:"obs_kept"`
	ExpandedCueHits  int     `json:"expanded_cue_hits"`
	ExpandedObsKept  int     `json:"expanded_obs_kept"`
	Precision        float64 `json:"precision"`
	HasSamples       bool    `json:"has_samples"`
	ExpandedDisabled bool    `json:"expanded_disabled"`
}

// EvaluateFastCuePrecision computes the trailing 7-day (inclusive [asOfDay-6d .. asOfDay]) fast_cue_hits -> obs_kept
// precision and reports ExpandedDisabled=true whenever CueHits > 0 and ObsKept/CueHits < FastCueMinPrecision (30%).
func EvaluateFastCuePrecision(telemetry map[string]*FastCueDayStats, asOfDay string) FastCuePrecisionReport {
	rep := FastCuePrecisionReport{
		AsOfDay:    dayPrefixStr(asOfDay),
		WindowDays: FastCueRollingWindowDays,
	}
	if len(telemetry) == 0 || rep.AsOfDay == "" {
		return rep
	}
	asOf, err := time.Parse("2006-01-02", rep.AsOfDay)
	if err != nil {
		return rep
	}
	minDay := asOf.AddDate(0, 0, -(FastCueRollingWindowDays - 1)).Format("2006-01-02")
	for day, st := range telemetry {
		if st == nil {
			continue
		}
		d := dayPrefixStr(day)
		if d == "" || d < minDay || d > rep.AsOfDay {
			continue
		}
		rep.CueHits += st.CueHits
		rep.ObsKept += st.ObsKept
		rep.ExpandedCueHits += st.ExpandedCueHits
		rep.ExpandedObsKept += st.ExpandedObsKept
	}
	if rep.CueHits > 0 {
		rep.HasSamples = true
		rep.Precision = float64(rep.ObsKept) / float64(rep.CueHits)
		rep.ExpandedDisabled = rep.Precision < FastCueMinPrecision
	}
	return rep
}

// RecordFastCueDayStats adds one day's fastCue telemetry counts into m (initializing m if nil).
func RecordFastCueDayStats(m map[string]*FastCueDayStats, day string, cueHits, obsKept, expHits, expKept int) map[string]*FastCueDayStats {
	d := dayPrefixStr(day)
	if d == "" || (cueHits == 0 && obsKept == 0 && expHits == 0 && expKept == 0) {
		return m
	}
	if m == nil {
		m = map[string]*FastCueDayStats{}
	}
	cur := m[d]
	if cur == nil {
		cur = &FastCueDayStats{}
		m[d] = cur
	}
	cur.CueHits += cueHits
	cur.ObsKept += obsKept
	cur.ExpandedCueHits += expHits
	cur.ExpandedObsKept += expKept
	return m
}

// PruneFastCueTelemetry removes daily telemetry entries strictly older than 30 days before asOfDay.
func PruneFastCueTelemetry(m map[string]*FastCueDayStats, asOfDay string) {
	if len(m) == 0 {
		return
	}
	asOf, err := time.Parse("2006-01-02", dayPrefixStr(asOfDay))
	if err != nil {
		return
	}
	cutoff := asOf.AddDate(0, 0, -fastCueTelemetryKeepDays).Format("2006-01-02")
	for d := range m {
		if dayPrefixStr(d) < cutoff {
			delete(m, d)
		}
	}
}

// PruneAppliedLiveDelta keeps AppliedLiveDelta bounded by dropping the oldest entries when len(m) exceeds maxAppliedLiveDeltaKeys.
func PruneAppliedLiveDelta(m map[string]string) {
	if len(m) <= maxAppliedLiveDeltaKeys {
		return
	}
	type kv struct {
		id string
		at string
	}
	all := make([]kv, 0, len(m))
	for id, at := range m {
		all = append(all, kv{id: id, at: at})
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].at != all[j].at {
			return all[i].at < all[j].at
		}
		return all[i].id < all[j].id
	})
	drop := len(all) - maxAppliedLiveDeltaKeys
	for i := 0; i < drop; i++ {
		delete(m, all[i].id)
	}
}

// LiveDeltaEvent is one atomic single-line JSON record in live-delta.jsonl.
type LiveDeltaEvent struct {
	Seq     uint64        `json:"seq"`
	EventID string        `json:"event_id"`
	Kind    LiveDeltaKind `json:"kind"`
	At      string        `json:"at"`
	Day     string        `json:"day,omitempty"`
	RunID   string        `json:"run_id,omitempty"`

	// LiveDeltaFastObserve payload.
	Entry           *entry.Entry     `json:"entry,omitempty"`
	FastHot         bool             `json:"fast_hot,omitempty"`
	BaseForgetEpoch uint64           `json:"base_forget_epoch,omitempty"`
	ClaimObs        []entry.ClaimObs `json:"claim_obs,omitempty"`

	// LiveDeltaMarkWrong / LiveDeltaRestore payload.
	TargetIDs       []string `json:"target_ids,omitempty"`
	LedgerRef       string   `json:"ledger_ref,omitempty"`
	EvidenceIDs     []string `json:"evidence_ids,omitempty"`
	TextFingerprint string   `json:"text_fingerprint,omitempty"`
	MarkedBy        string   `json:"marked_by,omitempty"`
	Reason          string   `json:"reason,omitempty"`

	// LiveDeltaFastSeen payload.
	FastSeen map[string]int `json:"fast_seen,omitempty"`

	// LiveDeltaFastCueStat payload.
	CueDay          string `json:"cue_day,omitempty"`
	CueHits         int    `json:"cue_hits,omitempty"`
	ObsKept         int    `json:"obs_kept,omitempty"`
	ExpandedCueHits int    `json:"expanded_cue_hits,omitempty"`
	ExpandedObsKept int    `json:"expanded_obs_kept,omitempty"`
}

// Clone returns a deep copy of ev so neither callers nor immutable snapshots share mutable slices/maps/entries.
func (ev LiveDeltaEvent) Clone() LiveDeltaEvent {
	cp := ev
	if ev.Entry != nil {
		cp.Entry = ev.Entry.Clone()
	}
	cp.ClaimObs = cloneClaimObsSlice(ev.ClaimObs)
	cp.TargetIDs = slices.Clone(ev.TargetIDs)
	cp.EvidenceIDs = slices.Clone(ev.EvidenceIDs)
	cp.FastSeen = maps.Clone(ev.FastSeen)
	return cp
}

// LineageTombstone converts a mark_wrong / restore LiveDeltaEvent into a canonical entry.LineageTombstone.
func (ev LiveDeltaEvent) LineageTombstone() entry.LineageTombstone {
	ids := make([]string, 0, len(ev.TargetIDs)+len(ev.EvidenceIDs))
	ids = append(ids, ev.TargetIDs...)
	ids = append(ids, ev.EvidenceIDs...)
	ts := entry.LineageTombstone{
		LedgerRef:       strings.TrimSpace(ev.LedgerRef),
		EvidenceIDs:     entry.NormalizeLineageIDs(ids),
		TextFingerprint: norm.Q(ev.TextFingerprint),
		MarkedBy:        strings.TrimSpace(ev.MarkedBy),
		MarkedAt:        strings.TrimSpace(ev.At),
		Reason:          strings.TrimSpace(ev.Reason),
	}.Canonical()
	return ts
}

// LiveDeltaEventID computes a deterministic ASCII idempotency ID ("ld-<16 hex>") for ev.
func LiveDeltaEventID(ev LiveDeltaEvent) string {
	h := sha256.New()
	writePart := func(s string) {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	writePart(string(ev.Kind))
	writePart(ev.Day)
	switch ev.Kind {
	case LiveDeltaFastObserve:
		if ev.Entry != nil {
			writePart(ev.Entry.ID)
			writePart(string(ev.Entry.Facet))
			writePart(norm.Q(ev.Entry.Text))
			for _, x := range ev.Entry.Evidence {
				writePart(fmt.Sprintf("%s@%s#%d#%d", x.Ref, x.Day, x.N, x.Seq))
			}
		}
		if ev.FastHot {
			writePart("hot=1")
		}
	case LiveDeltaMarkWrong, LiveDeltaRestore:
		writePart(ev.At)
		writePart(ev.LedgerRef)
		writePart(norm.Q(ev.TextFingerprint))
		writePart(ev.MarkedBy)
		writePart(ev.Reason)
		tids := slices.Clone(ev.TargetIDs)
		sort.Strings(tids)
		for _, id := range tids {
			writePart("t:" + id)
		}
		eids := slices.Clone(ev.EvidenceIDs)
		sort.Strings(eids)
		for _, id := range eids {
			writePart("e:" + id)
		}
	case LiveDeltaFastSeen:
		keys := make([]string, 0, len(ev.FastSeen))
		for k := range ev.FastSeen {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			writePart(fmt.Sprintf("%s=%d", k, ev.FastSeen[k]))
		}
	case LiveDeltaFastCueStat:
		writePart(ev.RunID)
		writePart(ev.CueDay)
		writePart(ev.At)
		writePart(fmt.Sprintf("%d/%d/%d/%d", ev.CueHits, ev.ObsKept, ev.ExpandedCueHits, ev.ExpandedObsKept))
	}
	return "ld-" + hex.EncodeToString(h.Sum(nil))[:16]
}

// LiveDeltaSnapshot is an immutable, lock-free view of all currently un-truncated LiveDelta events.
type LiveDeltaSnapshot struct {
	Gen              uint64
	MaxSeq           uint64
	Events           []LiveDeltaEvent
	ActiveTombstones []entry.LineageTombstone
	RestoredSpecs    []entry.LineageTombstone
}

// Empty reports whether this snapshot carries no pending events.
func (s *LiveDeltaSnapshot) Empty() bool {
	return s == nil || len(s.Events) == 0
}

type overlayCacheEntry struct {
	base     *State
	gen      uint64
	state    *State
	added    []entry.LineageTombstone
	restored []entry.LineageTombstone
}

// LiveDeltaLog manages append-only live-delta.jsonl persistence and lock-free atomic read snapshots.
// Lock order invariant: LiveDeltaLog.mu is a leaf lock and NEVER acquires Store.mu or Curator.runMu.
type LiveDeltaLog struct {
	path string

	mu      sync.Mutex
	events  []LiveDeltaEvent
	seenIDs map[string]bool
	nextSeq uint64
	gen     uint64

	snap atomic.Pointer[LiveDeltaSnapshot]

	onChangeMu sync.RWMutex
	onChange   func()

	overlayMu    sync.Mutex
	overlayCache overlayCacheEntry
}

// OpenLiveDelta opens (or initializes) live-delta.jsonl inside dir, repairing any torn trailing line
// left by a mid-write crash. When dir is empty, an in-memory-only LiveDeltaLog is returned.
// Returns (log, repairedTornTail, err).
func OpenLiveDelta(dir string) (*LiveDeltaLog, bool, error) {
	l := &LiveDeltaLog{
		seenIDs: map[string]bool{},
		nextSeq: 1,
	}
	if dir != "" {
		l.path = filepath.Join(dir, LiveDeltaFile)
	}
	repaired, err := l.loadLocked()
	if err != nil {
		return nil, repaired, err
	}
	l.publishSnapshotLocked()
	return l, repaired, nil
}

// Path returns the on-disk path of live-delta.jsonl, or "" for an in-memory log.
func (l *LiveDeltaLog) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// SetOnChange registers an optional callback fired outside l.mu after any Append or TruncateThrough mutation.
func (l *LiveDeltaLog) SetOnChange(fn func()) {
	if l == nil {
		return
	}
	l.onChangeMu.Lock()
	l.onChange = fn
	l.onChangeMu.Unlock()
}

func (l *LiveDeltaLog) fireOnChange() {
	if l == nil {
		return
	}
	l.onChangeMu.RLock()
	fn := l.onChange
	l.onChangeMu.RUnlock()
	if fn != nil {
		fn()
	}
}

// loadLocked scans live-delta.jsonl from disk, automatically truncating any torn trailing line.
func (l *LiveDeltaLog) loadLocked() (bool, error) {
	if l.path == "" {
		return false, nil
	}
	f, err := os.Open(l.path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	br := bufio.NewReaderSize(f, 64*1024)
	var (
		events     []LiveDeltaEvent
		seen       = map[string]bool{}
		maxSeq     uint64
		validEnd   int64
		offset     int64
		needsTrunc bool
		pendingErr error
	)
	for {
		line, rerr := readRawLineBounded(br, maxLiveDeltaLineBytes)
		lineLen := int64(len(line))
		hasNL := len(line) > 0 && line[len(line)-1] == '\n'
		trimmed := bytes.TrimSpace(line)

		if len(trimmed) == 0 {
			if hasNL {
				offset += lineLen
				validEnd = offset
			} else if lineLen > 0 {
				// Trailing whitespace without newline at EOF: truncate to last valid newline.
				needsTrunc = true
			}
		} else {
			if pendingErr != nil {
				_ = f.Close()
				return false, fmt.Errorf("live-delta corrupt record before EOF: %w", pendingErr)
			}
			var ev LiveDeltaEvent
			if uerr := json.Unmarshal(trimmed, &ev); uerr != nil {
				if errors.Is(rerr, io.EOF) {
					// Torn last line left by a crash mid-append: repair by truncating to validEnd.
					needsTrunc = true
					break
				}
				pendingErr = uerr
			} else if !hasNL && errors.Is(rerr, io.EOF) {
				// Line without trailing newline at EOF is treated as an incomplete append and truncated.
				needsTrunc = true
				break
			} else {
				if ev.EventID == "" {
					ev.EventID = LiveDeltaEventID(ev)
				}
				if !seen[ev.EventID] {
					seen[ev.EventID] = true
					if ev.Seq == 0 {
						ev.Seq = maxSeq + 1
					}
					if ev.Seq > maxSeq {
						maxSeq = ev.Seq
					}
					events = append(events, ev)
				}
				offset += lineLen
				validEnd = offset
			}
		}

		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			_ = f.Close()
			return false, rerr
		}
	}
	if closeErr := f.Close(); closeErr != nil {
		return false, closeErr
	}
	if pendingErr != nil {
		// Unparsed line was indeed the last non-empty line before EOF -> torn tail.
		needsTrunc = true
	}
	if needsTrunc {
		if err := os.Truncate(l.path, validEnd); err != nil {
			return false, fmt.Errorf("live-delta repair truncate: %w", err)
		}
		_ = os.Chmod(l.path, 0o600)
	}
	l.events = events
	l.seenIDs = seen
	l.nextSeq = maxSeq + 1
	return needsTrunc, nil
}

func readRawLineBounded(br *bufio.Reader, maxBytes int) ([]byte, error) {
	var out []byte
	for {
		frag, err := br.ReadSlice('\n')
		out = append(out, frag...)
		if len(out) > maxBytes && errors.Is(err, bufio.ErrBufferFull) {
			return out, fmt.Errorf("live-delta line exceeds %d bytes", maxBytes)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return out, err
	}
}

func (l *LiveDeltaLog) publishSnapshotLocked() {
	l.gen++
	evs := make([]LiveDeltaEvent, len(l.events))
	var maxSeq uint64
	for i := range l.events {
		evs[i] = l.events[i].Clone()
		if evs[i].Seq > maxSeq {
			maxSeq = evs[i].Seq
		}
	}
	activeTS, restoredTS := computeEffectiveTombstones(evs, nil)
	l.snap.Store(&LiveDeltaSnapshot{
		Gen:              l.gen,
		MaxSeq:           maxSeq,
		Events:           evs,
		ActiveTombstones: activeTS,
		RestoredSpecs:    restoredTS,
	})
}

// Snapshot returns the current immutable LiveDeltaSnapshot completely lock-free.
func (l *LiveDeltaLog) Snapshot() *LiveDeltaSnapshot {
	if l == nil {
		return nil
	}
	return l.snap.Load()
}

// Gen returns the current monotonic LiveDelta generation (0 when nil). Lock-free.
func (l *LiveDeltaLog) Gen() uint64 {
	snap := l.Snapshot()
	if snap == nil {
		return 0
	}
	return snap.Gen
}

// PendingUpTo returns an immutable copy of pending events and the highest sequence number included.
func (l *LiveDeltaLog) PendingUpTo() ([]LiveDeltaEvent, uint64) {
	snap := l.Snapshot()
	if snap == nil || len(snap.Events) == 0 {
		return nil, 0
	}
	return snap.Events, snap.MaxSeq
}

// Append durably appends one LiveDeltaEvent to live-delta.jsonl (0600, fsync) and updates the lock-free snapshot.
// If ev.EventID already exists in the log, Append is an idempotent no-op and returns (ev, false, nil).
func (l *LiveDeltaLog) Append(ev LiveDeltaEvent) (LiveDeltaEvent, bool, error) {
	added, n, err := l.AppendBatch([]LiveDeltaEvent{ev})
	if err != nil {
		return LiveDeltaEvent{}, false, err
	}
	if n == 0 || len(added) == 0 {
		return ev, false, nil
	}
	return added[0], true, nil
}

// AppendBatch durably appends one or more LiveDeltaEvents in a single atomic O_APPEND write + fsync (0600).
// Duplicate EventIDs are skipped idempotently. Returns the appended events (with assigned Seq/EventID) and count.
func (l *LiveDeltaLog) AppendBatch(evs []LiveDeltaEvent) ([]LiveDeltaEvent, int, error) {
	if l == nil || len(evs) == 0 {
		return nil, 0, nil
	}
	l.mu.Lock()
	var (
		appended []LiveDeltaEvent
		buf      bytes.Buffer
		nowStr   = time.Now().UTC().Format(time.RFC3339)
	)
	for _, raw := range evs {
		ev := raw.Clone()
		if ev.At == "" {
			ev.At = nowStr
		}
		if ev.EventID == "" {
			ev.EventID = LiveDeltaEventID(ev)
		}
		if l.seenIDs[ev.EventID] {
			continue
		}
		ev.Seq = l.nextSeq
		l.nextSeq++
		b, err := json.Marshal(ev)
		if err != nil {
			l.mu.Unlock()
			return nil, 0, err
		}
		buf.Write(b)
		buf.WriteByte('\n')
		l.seenIDs[ev.EventID] = true
		l.events = append(l.events, ev)
		appended = append(appended, ev.Clone())
	}
	if len(appended) == 0 {
		l.mu.Unlock()
		return nil, 0, nil
	}
	if l.path != "" {
		if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
			l.rollbackAppendLocked(appended)
			l.mu.Unlock()
			return nil, 0, err
		}
		f, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			l.rollbackAppendLocked(appended)
			l.mu.Unlock()
			return nil, 0, err
		}
		if _, err := f.Write(buf.Bytes()); err != nil {
			_ = f.Close()
			l.rollbackAppendLocked(appended)
			l.mu.Unlock()
			return nil, 0, err
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			l.rollbackAppendLocked(appended)
			l.mu.Unlock()
			return nil, 0, err
		}
		if err := f.Close(); err != nil {
			l.rollbackAppendLocked(appended)
			l.mu.Unlock()
			return nil, 0, err
		}
		_ = os.Chmod(l.path, 0o600)
	}
	l.publishSnapshotLocked()
	l.mu.Unlock()

	l.ClearOverlayCache()
	l.fireOnChange()
	return appended, len(appended), nil
}

func (l *LiveDeltaLog) rollbackAppendLocked(appended []LiveDeltaEvent) {
	if len(appended) == 0 {
		return
	}
	for _, ev := range appended {
		delete(l.seenIDs, ev.EventID)
	}
	if len(l.events) >= len(appended) {
		l.events = l.events[:len(l.events)-len(appended)]
	}
	if l.nextSeq > uint64(len(appended)) {
		l.nextSeq -= uint64(len(appended))
	}
}

// TruncateThrough atomically removes all events with Seq <= maxSeq from live-delta.jsonl while preserving
// any concurrently appended events with Seq > maxSeq. Must ONLY be called AFTER primary state Save() + Publish().
func (l *LiveDeltaLog) TruncateThrough(maxSeq uint64) (int, error) {
	if l == nil || maxSeq == 0 {
		return 0, nil
	}
	l.mu.Lock()
	var kept []LiveDeltaEvent
	removed := 0
	for _, ev := range l.events {
		if ev.Seq <= maxSeq {
			removed++
			continue
		}
		kept = append(kept, ev)
	}
	if removed == 0 {
		l.mu.Unlock()
		return 0, nil
	}
	if l.path != "" {
		if err := writeLiveDeltaAtomic(l.path, kept); err != nil {
			l.mu.Unlock()
			return 0, err
		}
	}
	l.events = kept
	l.seenIDs = make(map[string]bool, len(kept))
	for _, ev := range kept {
		l.seenIDs[ev.EventID] = true
	}
	l.publishSnapshotLocked()
	l.mu.Unlock()

	l.ClearOverlayCache()
	l.fireOnChange()
	return removed, nil
}

func writeLiveDeltaAtomic(path string, events []LiveDeltaEvent) error {
	if len(events) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".live-delta-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	bw := bufio.NewWriterSize(tmp, 64*1024)
	for _, ev := range events {
		b, err := json.Marshal(ev)
		if err != nil {
			_ = tmp.Close()
			return err
		}
		if _, err := bw.Write(b); err != nil {
			_ = tmp.Close()
			return err
		}
		if err := bw.WriteByte('\n'); err != nil {
			_ = tmp.Close()
			return err
		}
	}
	if err := bw.Flush(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// ClearOverlayCache releases the 1-slot cached overlay projection so old snapshots can be GC'd promptly.
func (l *LiveDeltaLog) ClearOverlayCache() {
	if l == nil {
		return
	}
	l.overlayMu.Lock()
	l.overlayCache = overlayCacheEntry{}
	l.overlayMu.Unlock()
}

// OverlayState returns a read-only State overlaying unapplied LiveDelta events onto base without mutating base,
// plus active LiveDelta tombstones and restored tombstone specs. Pointer-stable for unchanged (base, deltaGen)
// so multi-page memory.entries reads continue hitting memsrc's page pool cache.
func (l *LiveDeltaLog) OverlayState(base *State) (*State, []entry.LineageTombstone, []entry.LineageTombstone) {
	if l == nil || base == nil {
		return base, nil, nil
	}
	snap := l.Snapshot()
	if snap == nil || len(snap.Events) == 0 {
		return base, nil, nil
	}
	l.overlayMu.Lock()
	if (l.overlayCache.base == base || l.overlayCache.state == base) && l.overlayCache.gen == snap.Gen && l.overlayCache.state != nil {
		st, added, restored := l.overlayCache.state, l.overlayCache.added, l.overlayCache.restored
		l.overlayMu.Unlock()
		return st, added, restored
	}
	l.overlayMu.Unlock()

	st, added, restored := ApplyLiveDeltaOverlay(base, snap)

	l.overlayMu.Lock()
	if cur := l.Snapshot(); cur != nil && cur.Gen == snap.Gen {
		l.overlayCache = overlayCacheEntry{
			base:     base,
			gen:      snap.Gen,
			state:    st,
			added:    added,
			restored: restored,
		}
	}
	l.overlayMu.Unlock()
	return st, added, restored
}

// ApplyLiveDeltaOverlay deterministically overlays every unapplied event in snap onto an immutable base State
// (returning base unchanged with zero allocations when nothing in snap is unapplied).
func ApplyLiveDeltaOverlay(base *State, snap *LiveDeltaSnapshot) (*State, []entry.LineageTombstone, []entry.LineageTombstone) {
	if base == nil || snap == nil || len(snap.Events) == 0 {
		return base, nil, nil
	}
	var pending []LiveDeltaEvent
	for _, ev := range snap.Events {
		if base.AppliedLiveDelta != nil && base.AppliedLiveDelta[ev.EventID] != "" {
			continue
		}
		pending = append(pending, ev)
	}
	if len(pending) == 0 {
		return base, nil, nil
	}

	out := *base
	out.transient = &serveTransientCache{} // isolated per-snapshot cache; never shared with base
	out.Entries = maps.Clone(base.Entries)
	if out.Entries == nil {
		out.Entries = map[string]*entry.Entry{}
	}
	clonedEntry := map[string]bool{}
	evLazyCloned := false
	msLazyCloned := false
	coldLazyCloned := false
	clearLazy := func(id string) {
		if out.evLazy != nil {
			if _, ok := out.evLazy[id]; ok {
				if !evLazyCloned {
					out.evLazy = maps.Clone(out.evLazy)
					evLazyCloned = true
				}
				delete(out.evLazy, id)
			}
		}
		if out.msLazy != nil {
			if _, ok := out.msLazy[id]; ok {
				if !msLazyCloned {
					out.msLazy = maps.Clone(out.msLazy)
					msLazyCloned = true
				}
				delete(out.msLazy, id)
			}
		}
		if out.coldLazy != nil {
			if _, ok := out.coldLazy[id]; ok {
				if !coldLazyCloned {
					out.coldLazy = maps.Clone(out.coldLazy)
					coldLazyCloned = true
				}
				delete(out.coldLazy, id)
			}
		}
	}
	mutableEntry := func(id string) *entry.Entry {
		e := out.Entries[id]
		if e == nil {
			return nil
		}
		if clonedEntry[id] {
			return e
		}
		_, hasEvLazy := entryIsLazy(e, base.evLazy)
		_, hasMSLazy := entryIsMSLazy(e, base.msLazy)
		_, hasColdLazy := entryIsColdLazy(e, base.coldLazy)
		var cp *entry.Entry
		if hasEvLazy || hasMSLazy || hasColdLazy {
			cp = base.HydrateEntryView(e)
			if cp == e {
				cp = e.Clone()
			}
			// Always clone cp.Evidence so subsequent in-place appends in mergeOverlayEntry
			// never mutate a slice shared with base.transient.ev or base.Entries[id].
			cp.Evidence = slices.Clone(cp.Evidence)
			clearLazy(id)
		} else {
			cp = e.Clone()
		}
		out.Entries[id] = cp
		clonedEntry[id] = true
		return cp
	}

	var (
		activeTS   []entry.LineageTombstone
		restoredTS []entry.LineageTombstone
		fastSeen   map[string]int
		telemetry  map[string]*FastCueDayStats
	)

	for _, ev := range pending {
		switch ev.Kind {
		case LiveDeltaMarkWrong:
			ts := ev.LineageTombstone()
			if !ts.Empty() {
				restoredTS = removeMatchingTombstones(restoredTS, ts)
				activeTS = addUniqueTombstone(activeTS, ts)
			}
			by := strings.TrimSpace(ev.MarkedBy)
			if by == "" {
				by = "assistant"
			}
			markEntry := func(id string) {
				if e := mutableEntry(id); e != nil {
					if n := len(e.Verdicts); n == 0 || e.Verdicts[n-1].Mark != "wrong" {
						e.Verdicts = append(e.Verdicts, entry.Verdict{
							Mark: "wrong",
							At:   ev.At,
							By:   by,
							Note: ev.Reason,
						})
					}
					e.Updated = ev.At
				}
			}
			for _, rawID := range append(slices.Clone(ev.TargetIDs), ev.EvidenceIDs...) {
				if id := stripDeltaIDPrefix(rawID); id != "" {
					markEntry(id)
				}
			}
			if ref := strings.TrimSpace(ev.LedgerRef); ref != "" {
				for id, e := range out.Entries {
					if e != nil && strings.TrimSpace(e.LedgerRef) == ref {
						markEntry(id)
					}
				}
			}

		case LiveDeltaRestore:
			ts := ev.LineageTombstone()
			if !ts.Empty() {
				activeTS = removeMatchingTombstones(activeTS, ts)
				restoredTS = addUniqueTombstone(restoredTS, ts)
			}
			by := strings.TrimSpace(ev.MarkedBy)
			if by == "" {
				by = "user"
			}
			restoreEntry := func(id string) {
				if e := mutableEntry(id); e != nil {
					e.Deleted = false
					if n := len(e.Verdicts); n > 0 && e.Verdicts[n-1].Mark == "wrong" {
						e.Verdicts = append(e.Verdicts, entry.Verdict{
							Mark: "right",
							At:   ev.At,
							By:   by,
							Note: ev.Reason,
						})
					}
					e.Updated = ev.At
				}
			}
			for _, rawID := range append(slices.Clone(ev.TargetIDs), ev.EvidenceIDs...) {
				if id := stripDeltaIDPrefix(rawID); id != "" {
					restoreEntry(id)
				}
			}
			if ref := strings.TrimSpace(ev.LedgerRef); ref != "" {
				for id, e := range out.Entries {
					if e != nil && strings.TrimSpace(e.LedgerRef) == ref {
						restoreEntry(id)
					}
				}
			}

		case LiveDeltaFastObserve:
			if ev.Entry == nil || strings.TrimSpace(ev.Entry.ID) == "" {
				continue
			}
			cand := ev.Entry.Clone()
			if IsEntrySuppressedByTombstones(cand, cand.ID, activeTS) {
				continue
			}
			origEvLen := len(cand.Evidence)
			origObsLen := len(ev.ClaimObs)
			filteredObs := FilterClaimObsForForgotten(ev.ClaimObs, base.ForgottenSources, ev.BaseForgetEpoch)
			if len(base.ForgottenSources) > 0 {
				cand.Evidence = FilterEvidenceForForgotten(cand.Evidence, base.ForgottenSources, ev.BaseForgetEpoch)
				if (origObsLen > 0 && len(filteredObs) == 0) || (origEvLen > 0 && len(cand.Evidence) == 0 && len(filteredObs) == 0) {
					continue
				}
			}
			authFilteredObs := FilterClaimObsForAuthoritativeRead(filteredObs, base.AuthoritativeReadEpochs, ev.BaseForgetEpoch)
			if existing := out.Entries[cand.ID]; existing != nil {
				// Never resurrect a deleted or wrong-marked entry.
				if existing.Deleted || !existing.Live() {
					continue
				}
				old := mutableEntry(cand.ID)
				mergeOverlayEntry(old, cand, ev.Day, ev.FastHot, authFilteredObs, origObsLen > 0, base.AuthoritativeReadEpochs, ev.BaseForgetEpoch, base.QuoteHintLookup())
			} else {
				applyOverlayNewEntryClaims(cand, authFilteredObs, origObsLen > 0, base.ForgottenSources, base.AuthoritativeReadEpochs, ev.BaseForgetEpoch)
				if ev.FastHot && entry.PassesBand0SecondaryGate(cand) && ev.Day != "" {
					entry.SetFastHot(cand, ev.Day)
				}
				out.Entries[cand.ID] = cand
				clonedEntry[cand.ID] = true
			}

		case LiveDeltaFastSeen:
			if len(ev.FastSeen) == 0 {
				continue
			}
			if fastSeen == nil {
				fastSeen = maps.Clone(base.FastSeen)
				if fastSeen == nil {
					fastSeen = map[string]int{}
				}
			}
			for k, v := range ev.FastSeen {
				if v > fastSeen[k] {
					fastSeen[k] = v
				}
			}

		case LiveDeltaFastCueStat:
			if ev.CueDay == "" {
				continue
			}
			if telemetry == nil {
				telemetry = cloneFastCueTelemetry(base.FastCueTelemetry)
			}
			telemetry = RecordFastCueDayStats(telemetry, ev.CueDay, ev.CueHits, ev.ObsKept, ev.ExpandedCueHits, ev.ExpandedObsKept)
		}
	}

	if fastSeen != nil {
		out.FastSeen = fastSeen
	}
	if telemetry != nil {
		out.FastCueTelemetry = telemetry
	}
	return &out, activeTS, restoredTS
}

// RefMatchesForgottenSource reports whether unit ref matches any forgotten
// source prefix whose forget epoch is strictly greater than baseEpoch.
func RefMatchesForgottenSource(ref string, forgotten map[string]uint64, baseEpoch uint64) bool {
	if len(forgotten) == 0 || ref == "" {
		return false
	}
	_, id, _ := strings.Cut(strings.TrimSpace(ref), "/")
	if id == "" {
		return false
	}
	for src, epoch := range forgotten {
		if epoch > baseEpoch && strings.HasPrefix(id, src+"-") {
			return true
		}
	}
	return false
}

// FilterClaimObsForForgotten drops observations whose unit ref matches any
// source forgotten strictly after baseEpoch.
func FilterClaimObsForForgotten(obs []entry.ClaimObs, forgotten map[string]uint64, baseEpoch uint64) []entry.ClaimObs {
	if len(obs) == 0 {
		return nil
	}
	if len(forgotten) == 0 {
		return cloneClaimObsSlice(obs)
	}
	var out []entry.ClaimObs
	for _, o := range obs {
		if RefMatchesForgottenSource(o.R, forgotten, baseEpoch) {
			continue
		}
		out = append(out, cloneClaimObs(o))
	}
	return out
}

// FilterEvidenceForForgotten drops evidence rows whose ref matches any source
// forgotten strictly after baseEpoch.
func FilterEvidenceForForgotten(ev []entry.Evidence, forgotten map[string]uint64, baseEpoch uint64) []entry.Evidence {
	if len(ev) == 0 || len(forgotten) == 0 {
		return ev
	}
	out := make([]entry.Evidence, 0, len(ev))
	for _, row := range ev {
		if RefMatchesForgottenSource(row.Ref, forgotten, baseEpoch) {
			continue
		}
		out = append(out, row)
	}
	return out
}

// RefDayMatchesAuthoritativeRead reports whether (unit, day) was authoritatively
// read at an epoch strictly greater than baseEpoch.
func RefDayMatchesAuthoritativeRead(unit, day string, authEpochs map[string]uint64, baseEpoch uint64) bool {
	if len(authEpochs) == 0 {
		return false
	}
	unit = strings.TrimSpace(unit)
	day = dayPrefixStr(day)
	if unit == "" || day == "" {
		return false
	}
	return authEpochs[unit+"@"+day] > baseEpoch
}

// FilterClaimObsForAuthoritativeRead drops observations whose (unit, day) was
// authoritatively read at an epoch strictly greater than baseEpoch. Evidence
// rows are unaffected.
func FilterClaimObsForAuthoritativeRead(obs []entry.ClaimObs, authEpochs map[string]uint64, baseEpoch uint64) []entry.ClaimObs {
	if len(obs) == 0 {
		return nil
	}
	if len(authEpochs) == 0 {
		return cloneClaimObsSlice(obs)
	}
	var out []entry.ClaimObs
	for _, o := range obs {
		if RefDayMatchesAuthoritativeRead(o.R, o.Day, authEpochs, baseEpoch) {
			continue
		}
		out = append(out, cloneClaimObs(o))
	}
	return out
}

func cloneClaimObsSlice(obs []entry.ClaimObs) []entry.ClaimObs {
	if len(obs) == 0 {
		return nil
	}
	out := make([]entry.ClaimObs, len(obs))
	for i, o := range obs {
		out[i] = cloneClaimObs(o)
	}
	return out
}

func cloneClaimObs(o entry.ClaimObs) entry.ClaimObs {
	cp := o
	if o.K != nil {
		k := *o.K
		k.Sc = slices.Clone(o.K.Sc)
		if o.K.T != nil {
			t := *o.K.T
			k.T = &t
		}
		cp.K = &k
	}
	cp.SN = slices.Clone(o.SN)
	cp.Rows = slices.Clone(o.Rows)
	return cp
}

func applyOverlayNewEntryClaims(cand *entry.Entry, filteredObs []entry.ClaimObs, hasExplicitObs bool, forgotten, authEpochs map[string]uint64, baseEpoch uint64) {
	if cand == nil {
		return
	}
	if hasExplicitObs {
		if cand.Claims != nil && cand.Claims.Rejected() {
			cl := entry.NewClaims()
			cl.Reject()
			cand.Claims = cl
			return
		}
		cl := entry.NewClaims()
		for _, obs := range filteredObs {
			_, _ = cl.Observe(obs)
		}
		cl.SetSeen(cand.Evidence)
		cand.Claims = cl
		return
	}
	if cand.Claims != nil && cand.Claims.V >= 1 && cand.Claims.V <= entry.ClaimsVersion {
		changed := false
		if len(forgotten) > 0 {
			for _, u := range cand.Claims.Units() {
				if RefMatchesForgottenSource(u, forgotten, baseEpoch) {
					if ok, err := cand.Claims.ForgetUnit(u); err == nil && ok {
						changed = true
					}
				}
			}
		}
		if len(authEpochs) > 0 {
			for tok, ep := range authEpochs {
				if ep <= baseEpoch || len(tok) <= 11 || tok[len(tok)-11] != '@' {
					continue
				}
				u := tok[:len(tok)-11]
				d := tok[len(tok)-10:]
				if ok, err := cand.Claims.ForgetDay(u, d); err == nil && ok {
					changed = true
				}
			}
		}
		if changed {
			cand.Claims.SetSeen(cand.Evidence)
		}
	}
}

// mergeOverlayEntry merges a Fast-Path sighting onto a cloned overlay entry without double-counting sightings.
func mergeOverlayEntry(old, e *entry.Entry, day string, fastHot bool, filteredObs []entry.ClaimObs, hasExplicitObs bool, authEpochs map[string]uint64, baseEpoch uint64, hints entry.SessionHintLookup) {
	var prevClaims *entry.Claims
	if old.Claims != nil {
		prevClaims = old.Claims
	} else if len(filteredObs) > 0 || hasExplicitObs || e.Claims != nil {
		if lc, err := entry.LegacyClaims(old, entry.ClaimBirthChannel(old)); err == nil {
			prevClaims = lc
		}
	}
	seenOcc := map[string]bool{}
	seenLines := map[string]bool{}
	for _, ev := range old.Evidence {
		seenOcc[ev.Ref+"@"+ev.Day] = true
		seenLines[fmt.Sprintf("%s@%s#%d#%d", ev.Ref, ev.Day, ev.N, ev.Seq)] = true
	}
	fresh := false
	deltaUnitDays := map[string]bool{}
	for _, ev := range e.Evidence {
		if !seenOcc[ev.Ref+"@"+ev.Day] {
			fresh = true
			seenOcc[ev.Ref+"@"+ev.Day] = true
		}
		lk := fmt.Sprintf("%s@%s#%d#%d", ev.Ref, ev.Day, ev.N, ev.Seq)
		if !seenLines[lk] {
			seenLines[lk] = true
			old.Evidence = append(old.Evidence, ev)
			if ref := strings.TrimSpace(ev.Ref); ref != "" {
				if d := dayPrefixStr(ev.Day); d != "" && !RefDayMatchesAuthoritativeRead(ref, d, authEpochs, baseEpoch) {
					deltaUnitDays[ref+"\x00"+d] = true
				}
			}
		}
	}
	entry.AccumulateObservedProvenance(old, e.Evidence, hints)
	if fresh {
		old.Count++
	}
	if occ := len(seenOcc); occ > old.Count {
		old.Count = occ
	}
	if day != "" {
		if old.Last == "" || day > old.Last {
			old.Last = day
		}
		if old.First == "" || day < old.First {
			old.First = day
		}
	}
	if e.Updated != "" && e.Updated > old.Updated {
		old.Updated = e.Updated
	}
	if entry.IsDurableEntry(e) && !entry.IsDurableEntry(old) {
		old.Flags = append(old.Flags, "durable")
	}
	old.MergeCategories(e)
	old.MergeLeverage(e.Leverage)
	if fastHot && entry.PassesBand0SecondaryGate(old) && day != "" {
		entry.SetFastHot(old, day)
	}
	if e.Claims != nil && e.Claims.Rejected() {
		if prevClaims == nil {
			prevClaims = entry.NewClaims()
		}
		prevClaims.Reject()
		old.Claims = prevClaims
		return
	}
	if hasExplicitObs {
		if len(filteredObs) == 0 {
			if old.Claims != nil && old.Claims.V >= 1 && old.Claims.V <= entry.ClaimsVersion {
				old.Claims.SetSeen(old.Evidence)
			} else if prevClaims != nil && prevClaims.V >= 1 && prevClaims.V <= entry.ClaimsVersion {
				prevClaims.SetSeen(old.Evidence)
				old.Claims = prevClaims
			}
			return
		}
		if prevClaims != nil && prevClaims.V >= 1 && prevClaims.V <= entry.ClaimsVersion {
			for _, obs := range filteredObs {
				_, _ = prevClaims.Observe(obs)
			}
			prevClaims.SetSeen(old.Evidence)
			old.Claims = prevClaims
		}
		return
	}
	if prevClaims != nil && e.Claims != nil && len(deltaUnitDays) > 0 {
		if deltaClaims := entry.RestrictClaimsToUnitDays(e.Claims, deltaUnitDays); deltaClaims != nil {
			if merged, err := entry.MergeClaims(prevClaims, deltaClaims); err == nil {
				merged.SetSeen(old.Evidence)
				old.Claims = merged
				return
			}
		}
	}
	if old.Claims != nil && old.Claims.V >= 1 && old.Claims.V <= entry.ClaimsVersion {
		old.Claims.SetSeen(old.Evidence)
	}
}

// MergeLineageTombstones merges base tombstones (from ledger + portrait) with LiveDelta active/restored tombstones.
func MergeLineageTombstones(base, added, restored []entry.LineageTombstone) []entry.LineageTombstone {
	if len(added) == 0 && len(restored) == 0 {
		return base
	}
	out := make([]entry.LineageTombstone, 0, len(base)+len(added))
	for _, raw := range base {
		ts := raw.Canonical()
		if ts.TextFingerprint != "" {
			ts.TextFingerprint = norm.Q(ts.TextFingerprint)
		}
		if ts.Empty() {
			continue
		}
		if matchesAnyTombstone(ts, restored) {
			continue
		}
		out = append(out, ts)
	}
	for _, ts := range added {
		out = addUniqueTombstone(out, ts)
	}
	return out
}

// IsEntrySuppressedByTombstones reports whether entry e (or id) matches any active lineage tombstone.
func IsEntrySuppressedByTombstones(e *entry.Entry, id string, tombstones []entry.LineageTombstone) bool {
	if len(tombstones) == 0 {
		return false
	}
	ids := make([]string, 0, 4)
	if id = stripDeltaIDPrefix(id); id != "" {
		ids = append(ids, id)
	}
	var ledgerRef, textQ, shownQ string
	if e != nil {
		if eid := stripDeltaIDPrefix(e.ID); eid != "" && !slices.Contains(ids, eid) {
			ids = append(ids, eid)
		}
		for _, mid := range e.Members {
			if m := stripDeltaIDPrefix(mid); m != "" && !slices.Contains(ids, m) {
				ids = append(ids, m)
			}
		}
		ledgerRef = strings.TrimSpace(e.LedgerRef)
		textQ = norm.Q(e.Text)
		shownQ = norm.Q(e.Shown())
	}
	for _, ts := range tombstones {
		if ts.MatchesLineage(ledgerRef, ids) {
			return true
		}
		if ts.TextFingerprint != "" {
			fp := norm.Q(ts.TextFingerprint)
			if fp != "" && ((textQ != "" && textQ == fp) || (shownQ != "" && shownQ == fp)) {
				return true
			}
		}
	}
	return false
}

func computeEffectiveTombstones(events []LiveDeltaEvent, applied map[string]string) (active, restored []entry.LineageTombstone) {
	for _, ev := range events {
		if applied != nil && applied[ev.EventID] != "" {
			continue
		}
		switch ev.Kind {
		case LiveDeltaMarkWrong:
			ts := ev.LineageTombstone()
			if !ts.Empty() {
				restored = removeMatchingTombstones(restored, ts)
				active = addUniqueTombstone(active, ts)
			}
		case LiveDeltaRestore:
			ts := ev.LineageTombstone()
			if !ts.Empty() {
				active = removeMatchingTombstones(active, ts)
				restored = addUniqueTombstone(restored, ts)
			}
		}
	}
	return active, restored
}

func tombstonesOverlap(a, b entry.LineageTombstone) bool {
	if a.Empty() || b.Empty() {
		return false
	}
	if a.MatchesLineage(b.LedgerRef, b.EvidenceIDs) || b.MatchesLineage(a.LedgerRef, a.EvidenceIDs) {
		return true
	}
	fa, fb := norm.Q(a.TextFingerprint), norm.Q(b.TextFingerprint)
	return fa != "" && fb != "" && fa == fb
}

func matchesAnyTombstone(ts entry.LineageTombstone, list []entry.LineageTombstone) bool {
	for _, other := range list {
		if tombstonesOverlap(ts, other) {
			return true
		}
	}
	return false
}

func removeMatchingTombstones(list []entry.LineageTombstone, target entry.LineageTombstone) []entry.LineageTombstone {
	if len(list) == 0 || target.Empty() {
		return list
	}
	return slices.DeleteFunc(list, func(ts entry.LineageTombstone) bool {
		return tombstonesOverlap(ts, target)
	})
}

func addUniqueTombstone(list []entry.LineageTombstone, ts entry.LineageTombstone) []entry.LineageTombstone {
	ts = ts.Canonical()
	if ts.TextFingerprint != "" {
		ts.TextFingerprint = norm.Q(ts.TextFingerprint)
	}
	if ts.Empty() {
		return list
	}
	for i := range list {
		if list[i].LedgerRef == ts.LedgerRef &&
			slices.Equal(list[i].EvidenceIDs, ts.EvidenceIDs) &&
			list[i].TextFingerprint == ts.TextFingerprint {
			list[i] = ts
			return list
		}
	}
	return append(list, ts)
}

func stripDeltaIDPrefix(raw string) string {
	s := strings.TrimSpace(raw)
	for _, pre := range []string{"memory-extension:", "id:", "ledger:", "portrait:"} {
		s = strings.TrimPrefix(s, pre)
	}
	return strings.TrimSpace(s)
}

func dayPrefixStr(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 10 {
		return s[:10]
	}
	return s
}

func cloneFastCueTelemetry(in map[string]*FastCueDayStats) map[string]*FastCueDayStats {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]*FastCueDayStats, len(in))
	for k, v := range in {
		if v != nil {
			cp := *v
			out[k] = &cp
		}
	}
	return out
}
