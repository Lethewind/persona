package kb

// The writes of recording_photos.go that delete, retention and recovery need: Core, with or without the recording module (docs/plans/plan-kb-recording-port.md,
// section 1; docs/architecture/core-and-modules.md "Recording").

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// Re-exported from recordingwire.
const (
	MaxPhotos       = recordingwire.MaxPhotos
	MaxPhotoText    = recordingwire.MaxPhotoText
	MaxPhotoCaption = recordingwire.MaxPhotoCaption
	MaxPhotoNote    = recordingwire.MaxPhotoNote
)

// Re-exported from recordingwire.
const (
	PhotoJPEG = recordingwire.PhotoJPEG
	PhotoPNG  = recordingwire.PhotoPNG
)

// Photo is declared in recordingwire (docs/plans/plan-kb-recording-port.md).
type Photo = recordingwire.Photo

// PhotoRef is declared in recordingwire (docs/plans/plan-kb-recording-port.md).
type PhotoRef = recordingwire.PhotoRef

// PhotoText is declared in recordingwire (docs/plans/plan-kb-recording-port.md).
type PhotoText = recordingwire.PhotoText

// photoBook is photos.json and storedPhoto a photo in it, declared in recordingwire (the photo intake, the recording
// module's, writes them through the storage port).
type (
	photoBook   = recordingwire.PhotoBook
	storedPhoto = recordingwire.StoredPhoto
)

// readPhotosLocked is recording id's photos.json, empty without one (exists false). The caller holds recFilesMu.
func (s *Store) readPhotosLocked(id string) (b photoBook, exists bool, err error) {
	exists, err = readJSON(s.path(KindRecording, id, photosFile), &b)
	if err != nil {
		return photoBook{}, true, fmt.Errorf("photos of %s: %w", id, err)
	}
	// Past every number in it: a file written by hand or cut short must not hand out one again.
	b.Next = max(b.Next, 1)
	for _, p := range b.Photos {
		b.Next = max(b.Next, p.N+1)
	}
	for _, d := range b.Deleted {
		b.Next = max(b.Next, d.N+1)
	}
	return b, exists, nil
}

// putPhotosLocked writes recording id's photos.json and photos.md from b: start and zone place the photos' clock
// times. The caller holds recFilesMu and checked photosHereLocked.
func (s *Store) putPhotosLocked(id string, b *photoBook, start time.Time, zone *time.Location) error {
	if s.readOnly {
		return ErrReadOnly
	}
	if b.Photos == nil {
		b.Photos = []storedPhoto{}
	}
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	if err := writeRecordingFile(s.path(KindRecording, id, photosFile), append(raw, '\n')); err != nil {
		return err
	}
	_, err = s.putPhotosTextLocked(id, b, start, zone)
	return err
}

// putPhotosTextLocked makes recording id's photos.md what b lists (none without a listed photo); changed when it was
// not so (photos.json is written first: a crash or a failure between leaves photos.md behind it). The caller holds
// recFilesMu.
func (s *Store) putPhotosTextLocked(id string, b *photoBook, start time.Time, zone *time.Location) (changed bool, err error) {
	md := s.path(KindRecording, id, photosText)
	if len(b.Photos) == 0 {
		if err := os.Remove(md); os.IsNotExist(err) {
			return false, nil
		} else if err != nil {
			return false, err
		}
		return true, nil
	}
	var out strings.Builder
	for _, p := range b.Photos {
		out.WriteString(photoLine(p.N, clockAt(start, p.At, zone), photoWords(p.Words(), false)))
		out.WriteByte('\n')
	}
	if raw, err := os.ReadFile(md); err == nil && string(raw) == out.String() {
		return false, nil
	}
	return true, writeRecordingFile(md, []byte(out.String()))
}

// photoLine is a photo as photos.md and the minutes' input have it: "[P3] 14:32:05 photo: caption · text · note".
func photoLine(n int, clock, words string) string { return recordingwire.PhotoLine(n, clock, words) }

// photoWords is a photo's caption, recognized text and note on one line, " · " between those it has; clipped, each
// at most what the minutes' input reads of it (the text as long as a transcript line). Other people's words: nothing
// in them can close a context block (prompts.ContextBody), in the minutes' input as in photos.md (kb_get, the searches).
func photoWords(p PhotoText, clipped bool) string {
	var parts []string
	for _, w := range []struct {
		s string
		n int
	}{{p.Caption, MaxPhotoCaption}, {p.Text, minutesLineRunes}, {p.Note, MaxPhotoNote}} {
		t := prompts.ContextBody(strings.Join(strings.Fields(w.s), " "))
		if clipped {
			t = clip(t, w.n)
		}
		if t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, " · ")
}

// minutesPhotos are the photos m cites (all four sections, and the overview's bullets and conclusions, which cite only
// photos an item cites too); empty without minutes.
func minutesPhotos(m *Minutes) map[int]bool { return recordingwire.MinutesPhotos(m) }

// citedPhotos are the photos recording id's current minutes cite.
func (s *Store) citedPhotos(id string) map[int]bool {
	m, _ := s.storedMinutes(id)
	return minutesPhotos(m)
}

// trimPhotosBookLocked trims recording r's photos.json and photos.md to those its minutes cite, returning the kept
// photo filenames in attachments/. trimAttachmentsDirLocked removes everything else from attachments/.
// The caller holds recFilesMu.
func (s *Store) trimPhotosBookLocked(r *Recording, zone *time.Location) (changed, rev bool, keep map[string]bool, err error) {
	b, exists, readErr := s.readPhotosLocked(string(r.ID))
	if readErr != nil {
		// Unreadable: no photo can be told cited, so none stays (nothing of the meeting outlives its transcript
		// unless the minutes need it).
		b, exists, rev = photoBook{Next: 1, Rev: 1}, true, true
	}
	if exists {
		cited := s.citedPhotos(string(r.ID))
		kept := []storedPhoto{}
		dirty := readErr != nil || len(b.Withdraw) > 0
		for _, p := range b.Photos {
			if !cited[p.N] {
				continue
			}
			dirty = dirty || p.Queued
			p.Queued = false
			kept = append(kept, p)
		}
		if len(kept) != len(b.Photos) {
			dirty, rev = true, true
			b.Rev++
		}
		if dirty {
			b.Photos, b.Withdraw = kept, nil
			if err := s.putPhotosLocked(string(r.ID), &b, r.StartedAt, zone); err != nil {
				return false, false, nil, err
			}
			changed = true
		}
	}
	if !changed {
		md, err := s.putPhotosTextLocked(string(r.ID), &b, r.StartedAt, zone)
		if err != nil {
			return false, rev, nil, err
		}
		changed = md
	}
	keep = map[string]bool{}
	for _, p := range b.Photos {
		keep[p.FileName()] = true
	}
	return changed, rev, keep, nil
}

// trimAttachmentsDirLocked keeps only the regular files named in keep inside recording id's attachments/ directory,
// removing everything else (ephemeral audio, uncited photos, uncited artifact images) and removing attachments/ when
// nothing stays. The caller holds recFilesMu.
func (s *Store) trimAttachmentsDirLocked(id string, keep map[string]bool) (bool, error) {
	dir := s.path(KindRecording, id, photosDir)
	info, err := os.Lstat(dir)
	switch {
	case os.IsNotExist(err):
		return false, nil
	case err != nil:
		return false, err
	case !info.IsDir() || len(keep) == 0:
		return true, os.RemoveAll(dir)
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	changed := false
	for _, f := range files {
		// Only a kept regular file stays: anything else (attachments/audio/ above all) goes with the transcript.
		if keep[f.Name()] && f.Type().IsRegular() {
			continue
		}
		if err := os.RemoveAll(s.path(KindRecording, id, photosDir, f.Name())); err != nil {
			return changed, err
		}
		changed = true
	}
	if changed {
		syncRecordingDir(dir)
	}
	return changed, nil
}

// photosHereLocked: recording id may get photo files: not deleted, its meta.json there (a write must never bring a
// deleted recording's directory back). The caller holds recFilesMu.
func (s *Store) photosHereLocked(id string) bool {
	if _, gone := s.tombstones()[id]; gone {
		return false
	}
	_, err := os.Stat(s.path(KindRecording, id, "meta.json"))
	return err == nil
}
