package kb

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

// DayAudioStateCore is the core-owned half of day-audio completion: the staging deadline, the active-window read
// projection and index.json's optional upload state. PCM chunk writing stays with the recording module.
type DayAudioStateCore interface {
	SealDayAudioState(id recordingwire.ID, now time.Time) (held [][2]float64, meta recordingwire.AudioStagingMeta, changed bool, err error)
	ReadDayAudioState(id recordingwire.ID, now time.Time) (recordingwire.AudioStagingMeta, error)
	AckDayAudioState(id recordingwire.ID, held [][2]float64, now time.Time) error
}

var _ DayAudioStateCore = recordingCore{}

// SealDayAudioState marks an active day-audio window complete. The exclusive recording-files lock excludes an
// upload in flight; the PCM files remain the authority for the returned held spans. The caller emits any change
// notification after this returns and the lock is released.
func (c recordingCore) SealDayAudioState(id recordingwire.ID, now time.Time) ([][2]float64, recordingwire.AudioStagingMeta, bool, error) {
	return c.e.Store.sealDayAudioState(id, now)
}

// ReadDayAudioState returns the active window's completion state, or a zero Until for a meeting/closed/expired row.
func (c recordingCore) ReadDayAudioState(id recordingwire.ID, now time.Time) (recordingwire.AudioStagingMeta, error) {
	return c.e.Store.readDayAudioState(id, now)
}

// AckDayAudioState consumes the complete staged snapshot and closes the window, as the recording writer did before
// this core-owned state moved here. An expired or closed window is idempotent; an active one requires an exact held
// match so a concurrent upload cannot be acknowledged from an older snapshot.
func (c recordingCore) AckDayAudioState(id recordingwire.ID, held [][2]float64, now time.Time) error {
	s := c.e.Store
	s.recFilesMu.Lock()
	due, err := s.dayAudioDeadlineLocked(id)
	if err != nil {
		s.recFilesMu.Unlock()
		return err
	}
	if due.IsZero() {
		s.recFilesMu.Unlock()
		return recordingwire.ErrNoDayAudio
	}
	if now.Before(due) {
		current, err := s.dayAudioHeldSpans(id)
		if err != nil {
			s.recFilesMu.Unlock()
			return err
		}
		if len(held) == 0 || !slices.Equal(held, current) {
			s.recFilesMu.Unlock()
			return recordingwire.ErrAudioChanged
		}
	}
	err = s.closeDayAudioLocked(id)
	s.recFilesMu.Unlock()
	s.audioRangeClosed(string(id))
	return err
}

func (s *Store) readDayAudioState(id recordingwire.ID, now time.Time) (recordingwire.AudioStagingMeta, error) {
	s.recFilesMu.RLock()
	defer s.recFilesMu.RUnlock()
	due, err := s.dayAudioDeadlineLocked(id)
	if err != nil || due.IsZero() || !now.Before(due) {
		return recordingwire.AudioStagingMeta{}, err
	}
	meta := recordingwire.AudioStagingMeta{Until: due}
	if raw, err := os.ReadFile(filepath.Join(s.dayAudioDir(id), "index.json")); err == nil {
		var index struct {
			UploadComplete bool      `json:"upload_complete"`
			SealedAt       time.Time `json:"sealed_at"`
		}
		if json.Unmarshal(raw, &index) == nil {
			meta.UploadComplete, meta.SealedAt = index.UploadComplete, index.SealedAt
		}
	}
	return meta, nil
}

func (s *Store) sealDayAudioState(id recordingwire.ID, now time.Time) ([][2]float64, recordingwire.AudioStagingMeta, bool, error) {
	// Recording takes the files read lock itself, so check trim before taking the exclusive files lock below.
	if r, ok := s.Recording(string(id)); ok && r.Trimmed() {
		return nil, recordingwire.AudioStagingMeta{}, false, recordingwire.ErrTranscriptExpired
	}
	s.recFilesMu.Lock()
	defer s.recFilesMu.Unlock()
	if !s.photosHereLocked(string(id)) {
		return nil, recordingwire.AudioStagingMeta{}, false, ErrNotFound
	}
	due, err := s.dayAudioDeadlineLocked(id)
	if err != nil {
		return nil, recordingwire.AudioStagingMeta{}, false, err
	}
	if due.IsZero() {
		return nil, recordingwire.AudioStagingMeta{}, false, recordingwire.ErrNoDayAudio
	}
	if !now.Before(due) {
		return nil, recordingwire.AudioStagingMeta{}, false, recordingwire.ErrTranscriptionFinal
	}
	held, err := s.dayAudioHeldSpans(id)
	if err != nil {
		return nil, recordingwire.AudioStagingMeta{}, false, err
	}
	if len(held) == 0 {
		return nil, recordingwire.AudioStagingMeta{}, false, recordingwire.ErrNoDayAudio
	}
	indexPath := filepath.Join(s.dayAudioDir(id), "index.json")
	fields := map[string]json.RawMessage{}
	var previous struct {
		SealedAt time.Time `json:"sealed_at"`
	}
	if raw, err := os.ReadFile(indexPath); err == nil {
		_ = json.Unmarshal(raw, &fields)
		_ = json.Unmarshal(raw, &previous)
	}
	wasComplete := string(fields["upload_complete"]) == "true"
	sealedAt := now.UTC()
	if wasComplete && !previous.SealedAt.IsZero() {
		sealedAt = previous.SealedAt // an idempotent retry keeps the first seal time
	}
	complete, _ := json.Marshal(true)
	sealed, _ := json.Marshal(sealedAt)
	fields["upload_complete"] = complete
	fields["sealed_at"] = sealed
	raw, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return nil, recordingwire.AudioStagingMeta{}, false, err
	}
	if err := writeRecordingFile(indexPath, append(raw, '\n')); err != nil {
		return nil, recordingwire.AudioStagingMeta{}, false, err
	}
	meta := recordingwire.AudioStagingMeta{UploadComplete: true, SealedAt: sealedAt, Until: due}
	return held, meta, !wasComplete, nil
}

// dayAudioHeldSpans reads the PCM chunk names and sizes as the upload writer does: sorted, non-overlapping sample
// spans converted to recording seconds, with touching chunks merged into one span.
func (s *Store) dayAudioHeldSpans(id recordingwire.ID) ([][2]float64, error) {
	entries, err := os.ReadDir(s.dayAudioDir(id))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	type span struct{ from, to int64 }
	var spans []span
	for _, entry := range entries {
		name := entry.Name()
		from, ok := recordingwire.AudioChunkFrom(name)
		if !ok || !entry.Type().IsRegular() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		if n := info.Size() / 2; n > 0 {
			spans = append(spans, span{from, from + n})
		}
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].from < spans[j].from })
	var merged [][2]int64
	for _, sp := range spans {
		if len(merged) > 0 && sp.from <= merged[len(merged)-1][1] {
			merged[len(merged)-1][1] = max(merged[len(merged)-1][1], sp.to)
			continue
		}
		merged = append(merged, [2]int64{sp.from, sp.to})
	}
	out := make([][2]float64, 0, len(merged))
	for _, sp := range merged {
		out = append(out, [2]float64{float64(sp[0]) / recordingwire.AudioRate, float64(sp[1]) / recordingwire.AudioRate})
	}
	return out, nil
}
