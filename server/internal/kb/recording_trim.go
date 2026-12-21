package kb

import (
	"encoding/json"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"os"
	"slices"
	"time"
)

// Trimming (#3780, docs/assistant/meeting-minutes.md "Privacy"): a meeting's minutes are worth keeping longer than its
// transcript. Past recording_days a recording with minutes keeps meta.json (trimmed_at set), minutes.json and minutes.md
// until minutes_days, and the photos the minutes cite (their entries in photos.json and photos.md, their files in
// attachments/; recording_photos.go); everything else in its directory goes: segments.json and transcript.md (the
// transcript), summary.md (made from it), the live log, the hub's transcript (hub_segments.json), a hub-mode meeting's
// audio (attachments/audio/, which trimPhotosLocked removes with every entry of attachments/ that is not a kept
// photo), the other photos, and a pending undo journal (restored first, so meta.json is the accepted one); meeting.json
// keeps the transcription's mode and state (trimTranscription). A trimmed recording is still listed, found by its
// minutes and read; it takes no upload (RecordingExpired), makes no minutes again (ErrTranscriptExpired), and its
// action items can still become to-dos. Attending it is over: its attendance is turned off with the live log gone, so nothing resumes feeding or
// answering for it. Past a finite minutes_days it goes like any other recording; 0 keeps minutes forever by default
// (#3862).

// trimKept are the files a trimmed recording keeps: meeting.json too (its private mark, and its room to delete), and
// its photos' files, of which trimPhotosLocked keeps the cited ones, and a day recording's recap (day_recap.go), not
// its notes: they are made of the transcript.
var trimKept = []string{"meta.json", "minutes.json", "minutes.md", meetingFile, photosFile, photosText, artifactsFile, artifactsText, photosDir, recapFile,
	recapMarkdown}

// ErrTranscriptExpired: the recording was trimmed; there is no transcript left to make minutes of.
var ErrTranscriptExpired = recordingwire.ErrTranscriptExpired

// hasMinutes: recording id has minutes that can be read.
func (s *Store) hasMinutes(id string) bool {
	_, err := s.storedMinutes(id)
	return err == nil
}

// trimRecording trims recording r (as read under recMu, which the caller holds) at now; false when there was nothing
// left to do (trimmed before). meta.json is written first and durably, so a crash before the files go leaves a
// recording already trimmed, whose files the next pass removes (PruneRecordings finishes any trimmed one, also back
// within recording_days). photos: PartPhotos' revision moved (photos went).
func (s *Store) trimRecording(r *Recording, now time.Time) (changed, photos, artifacts bool, err error) {
	if s.readOnly {
		return false, false, false, ErrReadOnly
	}
	defer s.recordingAudio().AudioClosed(recordingwire.ID(r.ID)) // once recFilesMu is let go (audioRec.mu comes before it)
	defer s.audioRangeClosed(string(r.ID))                       // the Core range store's open chunk handle, same ordering
	zone := s.Zone()
	s.recFilesMu.Lock()
	defer s.recFilesMu.Unlock()
	if err := s.recoverRecordingLocked(string(r.ID)); err != nil {
		return false, false, false, err
	}
	if !r.Trimmed() {
		if err := s.putTrimmedMeta(r, now); err != nil {
			return false, false, false, err
		}
		changed = true
	}
	// The photos and artifacts the minutes keep stay; before the sweep, which leaves attachments/ to this. The audio
	// goes with them: writes from now on are refused.
	s.recordingAudio().AudioDropped(recordingwire.ID(r.ID), ErrTranscriptExpired)
	s.audioRangeDropped(string(r.ID), ErrTranscriptExpired)
	keptPhotos, photos, keepPhotoFiles, err := s.trimPhotosBookLocked(r, zone)
	changed = changed || keptPhotos
	if err != nil {
		return changed, photos, false, err
	}
	keptArtifacts, artifacts, keepArtifactFiles, err := s.trimArtifactsBookLocked(r, zone)
	changed = changed || keptArtifacts
	if err != nil {
		return changed, photos, artifacts, err
	}
	keepFiles := map[string]bool{}
	for name := range keepPhotoFiles {
		keepFiles[name] = true
	}
	for name := range keepArtifactFiles {
		keepFiles[name] = true
	}
	attChanged, err := s.trimAttachmentsDirLocked(string(r.ID), keepFiles)
	changed = changed || attChanged
	if err != nil {
		return changed, photos, artifacts, err
	}
	dir := s.path(KindRecording, string(r.ID))
	files, err := os.ReadDir(dir)
	if err != nil {
		return changed, photos, artifacts, err
	}
	for _, f := range files {
		if slices.Contains(trimKept, f.Name()) {
			continue
		}
		if err := os.RemoveAll(s.path(KindRecording, string(r.ID), f.Name())); err != nil {
			return changed, photos, artifacts, err
		}
		changed = true
	}
	if changed {
		syncRecordingDir(dir)
	}
	return changed, photos, artifacts, nil
}

// putTrimmedMeta writes r's meta.json as trimmed at now: trimmed_at set, attending off, the minutes' state planned
// again (ready: they are all there will be). The caller holds recFilesMu.
func (s *Store) putTrimmedMeta(r *Recording, now time.Time) error {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	path := s.entityPath(KindRecording, string(r.ID))
	current := map[string]json.RawMessage{}
	if exists, err := readJSON(path, &current); err != nil {
		return err
	} else if !exists {
		return ErrNotFound
	}
	at := now.UTC().Truncate(time.Second)
	r.TrimmedAt = &at
	r.Attendance, r.AttendingSession = "", nil
	planMinutes(r)
	planRecap(r)
	raw, err := json.MarshalIndent(protectedEntity(r, &r.Tagging, current, false), "", "  ")
	if err != nil {
		return err
	}
	return archiveWrite(path, append(raw, '\n'))
}
