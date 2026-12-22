package store

import (
	"bufio"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// FastSeenFile is the lightweight atomic cursor & cue-stat sidecar beside state.json.
// Pure cursor updates from RunFast (0 LiveDeltaFastObserve entries) persist here (~a few KB) instead of
// rewriting the full 70+ MB state.json, invalidating memory caches, or triggering Publish/Reclaim.
// On restart Store.Open takes the union (max) of fast-seen.json and state.json cursors so no cursor is lost;
// the next substantive Store.Save() syncs everything cleanly back into state.json.
const FastSeenFile = "fast-seen.json"

// FastCueDelta is one RunFast increment of daily cue telemetry for lightweight sidecar persistence
// when a cue matched without producing any substantive LiveDeltaFastObserve entry.
type FastCueDelta struct {
	Day             string
	CueHits         int
	ObsKept         int
	ExpandedCueHits int
	ExpandedObsKept int
}

type fastSeenDisk struct {
	Day        string                      `json:"day,omitempty"`
	Seen       map[string]int              `json:"seen,omitempty"`
	PendingCue map[string]*FastCueDayStats `json:"pending_cue,omitempty"`
}

// fastSeenStore maintains RunFast cursor progress independently of Store.mu.
// Lock order invariant: fastSeenStore.mu is strictly a leaf lock (never acquires Store.mu).
type fastSeenStore struct {
	mu           sync.Mutex
	path         string
	day          string
	seen         map[string]int
	unflushedCue map[string]*FastCueDayStats // persisted in fast-seen.json until next state.json Save
	unappliedCue map[string]*FastCueDayStats // not yet merged into Store.S.FastCueTelemetry
	dirtyPrimary bool                        // true when updates exist that are not yet synced into Store.S
}

func (s *Store) ensureFastSeenStore() *fastSeenStore {
	if s == nil {
		return nil
	}
	s.fastSeenInitMu.Lock()
	defer s.fastSeenInitMu.Unlock()
	if s.fastSeen == nil {
		p := ""
		if s.Dir != "" {
			p = filepath.Join(s.Dir, FastSeenFile)
		}
		s.fastSeen = &fastSeenStore{path: p}
	}
	return s.fastSeen
}

// loadFastSeenOnOpen loads fast-seen.json (if present) and unions its cursors into s.S.FastSeen
// (and any pending cue deltas into s.S.FastCueTelemetry) during Store.Open.
func (s *Store) loadFastSeenOnOpen() {
	if s == nil || s.S == nil {
		return
	}
	fs := s.ensureFastSeenStore()
	fs.mu.Lock()
	defer fs.mu.Unlock()

	if len(s.S.FastSeen) > 0 {
		fs.seen = maps.Clone(s.S.FastSeen)
	}
	if fs.path == "" {
		return
	}
	raw, err := os.ReadFile(fs.path)
	if err != nil || len(raw) == 0 {
		return
	}
	var disk fastSeenDisk
	if err := json.Unmarshal(raw, &disk); err != nil {
		return
	}
	if disk.Day != "" {
		fs.day = disk.Day
	}
	if len(disk.Seen) > 0 {
		if s.S.FastSeen == nil {
			s.S.FastSeen = map[string]int{}
		}
		if fs.seen == nil {
			fs.seen = map[string]int{}
		}
		for k, v := range disk.Seen {
			if v > s.S.FastSeen[k] {
				s.S.FastSeen[k] = v
			}
			if v > fs.seen[k] {
				fs.seen[k] = v
			}
		}
	}
	if len(disk.PendingCue) > 0 {
		for day, st := range disk.PendingCue {
			if st == nil {
				continue
			}
			s.S.FastCueTelemetry = RecordFastCueDayStats(
				s.S.FastCueTelemetry, day,
				st.CueHits, st.ObsKept, st.ExpandedCueHits, st.ExpandedObsKept,
			)
		}
		// Keep unflushedCue so subsequent RecordFastSeen writes preserve pending cue stats until
		// the next state.json Save, while leaving unappliedCue nil because s.S already includes them.
		fs.unflushedCue = cloneFastCueTelemetry(disk.PendingCue)
		fs.unappliedCue = nil
	}
}

// RecordFastSeen atomically persists RunFast cursor updates (and optional non-observe cue telemetry)
// to fast-seen.json without acquiring Store.mu, rewriting state.json, or invalidating memory caches.
func (s *Store) RecordFastSeen(day string, updates map[string]int, cue *FastCueDelta) error {
	if s == nil {
		return nil
	}
	fs := s.ensureFastSeenStore()
	fs.mu.Lock()
	defer fs.mu.Unlock()

	changed := false
	if day != "" && len(fs.seen) > 0 {
		for k := range fs.seen {
			if !strings.HasSuffix(k, "@"+day) && strings.Contains(k, "@") {
				delete(fs.seen, k)
				changed = true
			}
		}
	}
	if len(updates) > 0 {
		if fs.seen == nil {
			fs.seen = make(map[string]int, len(updates))
		}
		for k, v := range updates {
			if v > fs.seen[k] {
				fs.seen[k] = v
				changed = true
			}
		}
	}
	if cue != nil && cue.Day != "" && (cue.CueHits != 0 || cue.ObsKept != 0 || cue.ExpandedCueHits != 0 || cue.ExpandedObsKept != 0) {
		fs.unflushedCue = RecordFastCueDayStats(fs.unflushedCue, cue.Day, cue.CueHits, cue.ObsKept, cue.ExpandedCueHits, cue.ExpandedObsKept)
		PruneFastCueTelemetry(fs.unflushedCue, cue.Day)
		fs.unappliedCue = RecordFastCueDayStats(fs.unappliedCue, cue.Day, cue.CueHits, cue.ObsKept, cue.ExpandedCueHits, cue.ExpandedObsKept)
		PruneFastCueTelemetry(fs.unappliedCue, cue.Day)
		changed = true
	}
	if !changed {
		return nil
	}
	if day != "" {
		fs.day = day
	}
	fs.dirtyPrimary = true
	if fs.path == "" {
		return nil
	}
	return writeFastSeenAtomic(fs.path, fastSeenDisk{
		Day:        fs.day,
		Seen:       fs.seen,
		PendingCue: fs.unflushedCue,
	})
}

// FastSeenOverlay returns a snapshot copy of the latest fast-seen cursors and unapplied cue telemetry
// without acquiring Store.mu.
func (s *Store) FastSeenOverlay() (seen map[string]int, unappliedCue map[string]*FastCueDayStats) {
	if s == nil {
		return nil, nil
	}
	fs := s.ensureFastSeenStore()
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.seen) > 0 {
		seen = maps.Clone(fs.seen)
	}
	if len(fs.unappliedCue) > 0 {
		unappliedCue = cloneFastCueTelemetry(fs.unappliedCue)
	}
	return seen, unappliedCue
}

// syncFastSeenBeforeSaveLocked merges any pending fast-seen.json cursors and cue telemetry into s.S
// right before state.json is written. Caller MUST hold s.mu. Zero-op when no sidecar updates occurred.
func (s *Store) syncFastSeenBeforeSaveLocked() {
	if s == nil || s.S == nil || s.fastSeen == nil {
		return
	}
	fs := s.fastSeen
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if !fs.dirtyPrimary && len(fs.unappliedCue) == 0 {
		return
	}
	if fs.day != "" && len(s.S.FastSeen) > 0 {
		for k := range s.S.FastSeen {
			if !strings.HasSuffix(k, "@"+fs.day) && strings.Contains(k, "@") {
				delete(s.S.FastSeen, k)
			}
		}
	}
	if len(fs.seen) > 0 {
		if s.S.FastSeen == nil {
			s.S.FastSeen = make(map[string]int, len(fs.seen))
		}
		for k, v := range fs.seen {
			if v > s.S.FastSeen[k] {
				s.S.FastSeen[k] = v
			}
		}
	}
	if len(fs.unappliedCue) > 0 {
		latestDay := fs.day
		for day, st := range fs.unappliedCue {
			if st == nil {
				continue
			}
			s.S.FastCueTelemetry = RecordFastCueDayStats(
				s.S.FastCueTelemetry, day,
				st.CueHits, st.ObsKept, st.ExpandedCueHits, st.ExpandedObsKept,
			)
			if day > latestDay {
				latestDay = day
			}
		}
		if latestDay != "" {
			PruneFastCueTelemetry(s.S.FastCueTelemetry, latestDay)
		}
		fs.unappliedCue = nil
	}
}

// markFastSeenSyncedAfterSaveLocked clears pending cue deltas on disk strictly after state.json
// has been durably renamed, and keeps in-memory seen synced with s.S.FastSeen. Caller MUST hold s.mu.
func (s *Store) markFastSeenSyncedAfterSaveLocked() {
	if s == nil || s.S == nil || s.fastSeen == nil {
		return
	}
	fs := s.fastSeen
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(s.S.FastSeen) > 0 {
		if fs.seen == nil {
			fs.seen = make(map[string]int, len(s.S.FastSeen))
		}
		for k, v := range s.S.FastSeen {
			if v > fs.seen[k] {
				fs.seen[k] = v
			}
		}
	}
	hadUnflushedCue := len(fs.unflushedCue) > 0
	fs.unflushedCue = nil
	fs.dirtyPrimary = false
	if hadUnflushedCue && fs.path != "" {
		if len(fs.seen) == 0 {
			if err := os.Remove(fs.path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return
			}
		} else {
			_ = writeFastSeenAtomic(fs.path, fastSeenDisk{
				Day:  fs.day,
				Seen: fs.seen,
			})
		}
	}
}

func writeFastSeenAtomic(path string, v fastSeenDisk) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp, err := os.CreateTemp(dir, ".fast-seen-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	bw := bufio.NewWriterSize(tmp, 16*1024)
	if _, err := bw.Write(b); err != nil {
		_ = tmp.Close()
		return err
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
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	_ = SyncDir(dir)
	return nil
}
