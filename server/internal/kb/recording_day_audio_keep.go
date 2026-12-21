package kb

import (
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

// A day recording has one staging window. Keep its terminal marker in the
// backup-excluded directory until the recording itself is trimmed or deleted.
// A crash after closing but before unlinking leaves inaccessible files for the next prune.
func (s *Store) dayAudioDir(id recordingwire.ID) string {
	return s.path(KindRecording, string(id), photosDir, recordingwire.DirAudio)
}

func (s *Store) dayAudioDeadlineLocked(id recordingwire.ID) (time.Time, error) {
	dir := s.dayAudioDir(id)
	// Never follow a linked attachment tree when staging or expiring audio.
	for _, path := range []string{filepath.Dir(dir), dir} {
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			return time.Time{}, nil
		}
		if err != nil {
			return time.Time{}, err
		}
		if !info.IsDir() {
			return time.Time{}, errors.New("invalid audio directory")
		}
	}
	marker := filepath.Join(dir, recordingwire.DayAudioDeadlineFile)
	info, err := os.Lstat(marker)
	if os.IsNotExist(err) {
		// A crash before the first durable marker cannot have committed PCM.
		// Never extend the lifetime of orphaned chunks by starting a fresh window.
		files, err := os.ReadDir(dir)
		if err != nil || len(files) == 0 {
			return time.Time{}, err
		}
		return time.Unix(0, 0), nil
	}
	if err != nil {
		return time.Time{}, err
	}
	if !info.Mode().IsRegular() {
		return time.Time{}, errors.New("invalid audio deadline file")
	}
	raw, err := os.ReadFile(marker)
	if err != nil {
		return time.Time{}, err
	}
	due, err := time.Parse(time.RFC3339Nano, string(raw))
	if err != nil || due.IsZero() {
		// A closed or damaged marker is already expired.
		return time.Unix(0, 0), nil
	}
	return due, nil
}

func (s *Store) closeDayAudioLocked(id recordingwire.ID) error {
	dir := s.dayAudioDir(id)
	files, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	marker := filepath.Join(dir, recordingwire.DayAudioDeadlineFile)
	if raw, err := os.ReadFile(marker); err != nil || string(raw) != "closed" {
		if err := writeRecordingFile(marker, []byte("closed")); err != nil {
			return err
		}
	}
	s.recordingAudio().AudioDropped(id, recordingwire.ErrTranscriptionFinal)
	s.audioRangeDropped(string(id), recordingwire.ErrTranscriptionFinal)
	var result error
	for _, file := range files {
		if file.Name() != recordingwire.DayAudioDeadlineFile {
			result = errors.Join(result, os.Remove(filepath.Join(dir, file.Name())))
		}
	}
	if len(files) > 1 {
		syncRecordingDir(dir)
	}
	return result
}

// Retention runs even when the recording module or new uploads are disabled.
// The exclusive files lock excludes readers and uploads, which close PCM before releasing it.
func (s *Store) expireDayAudio(id recordingwire.ID, now time.Time) error {
	s.recFilesMu.Lock()
	due, err := s.dayAudioDeadlineLocked(id)
	if err != nil || due.IsZero() || now.Before(due) {
		s.recFilesMu.Unlock()
		return err
	}
	err = s.closeDayAudioLocked(id)
	s.recFilesMu.Unlock()
	// The directory is gone: close the Core range store's open chunk handle
	// after releasing recFilesMu (the range mutex comes before it in lock order).
	s.audioRangeClosed(string(id))
	return err
}

func (c recordingCore) DayAudioDeadlineLocked(id recordingwire.ID) (time.Time, error) {
	return c.e.Store.dayAudioDeadlineLocked(id)
}
