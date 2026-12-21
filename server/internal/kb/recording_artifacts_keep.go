package kb

// Shared online-meeting artifacts (magic-share documents and in-meeting chat images, files, and links):
// stored beside meta.json using the same model as meeting photos (artifacts.json bookkeeping, searchable
// artifacts.md, and attachments/a<n>.jpg|.png for downloaded chat images).

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

const (
	artifactsFile = "artifacts.json"
	artifactsText = "artifacts.md"
)

// Re-exported from recordingwire.
const (
	MaxArtifacts          = recordingwire.MaxArtifacts
	MaxArtifactTitle      = recordingwire.MaxArtifactTitle
	MaxArtifactContent    = recordingwire.MaxArtifactContent
	MinutesArtifactRunes  = recordingwire.MinutesArtifactRunes
	MaxArtifactCaption    = recordingwire.MaxArtifactCaption
	MaxArtifactNote       = recordingwire.MaxArtifactNote
	MaxArtifactReason     = recordingwire.MaxArtifactReason
	MaxArtifactImageBytes = recordingwire.MaxArtifactImageBytes
	MaxArtifactImageSide  = recordingwire.MaxArtifactImageSide
)

// Re-exported from recordingwire.
var (
	ErrArtifactNotFound = recordingwire.ErrArtifactNotFound
	ErrArtifactsFull    = recordingwire.ErrArtifactsFull
	ErrBadArtifact      = recordingwire.ErrBadArtifact
)

// Artifact types declared in recordingwire.
type (
	Artifact       = recordingwire.Artifact
	ArtifactText   = recordingwire.ArtifactText
	ArtifactUpsert = recordingwire.ArtifactUpsert
	artifactBook   = recordingwire.ArtifactBook
	storedArtifact = recordingwire.StoredArtifact
)

// readArtifactsLocked reads recording id's artifacts.json (empty without one; exists is false).
// The caller holds recFilesMu.
func (s *Store) readArtifactsLocked(id string) (b artifactBook, exists bool, err error) {
	exists, err = readJSON(s.path(KindRecording, id, artifactsFile), &b)
	if err != nil {
		return artifactBook{}, true, fmt.Errorf("artifacts of %s: %w", id, err)
	}
	b.Next = max(b.Next, 1)
	for _, a := range b.Artifacts {
		b.Next = max(b.Next, a.N+1)
	}
	return b, exists, nil
}

// putArtifactsLocked writes recording id's artifacts.json and artifacts.md from b.
// The caller holds recFilesMu and checked photosHereLocked.
func (s *Store) putArtifactsLocked(id string, b *artifactBook, start time.Time, zone *time.Location) error {
	if s.readOnly {
		return ErrReadOnly
	}
	if b.Artifacts == nil {
		b.Artifacts = []storedArtifact{}
	}
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	if err := writeRecordingFile(s.path(KindRecording, id, artifactsFile), append(raw, '\n')); err != nil {
		return err
	}
	_, err = s.putArtifactsTextLocked(id, b, start, zone)
	return err
}

// putArtifactsTextLocked writes recording id's artifacts.md from b (removing it when empty).
// The caller holds recFilesMu.
func (s *Store) putArtifactsTextLocked(id string, b *artifactBook, start time.Time, zone *time.Location) (changed bool, err error) {
	md := s.path(KindRecording, id, artifactsText)
	if len(b.Artifacts) == 0 {
		if err := os.Remove(md); os.IsNotExist(err) {
			return false, nil
		} else if err != nil {
			return false, err
		}
		return true, nil
	}
	var out strings.Builder
	for _, a := range b.Artifacts {
		out.WriteString(artifactLine(a.N, clockAt(start, a.At, zone), artifactWords(a.Words(), false)))
		out.WriteByte('\n')
	}
	if raw, err := os.ReadFile(md); err == nil && string(raw) == out.String() {
		return false, nil
	}
	return true, writeRecordingFile(md, []byte(out.String()))
}

func artifactLine(n int, clock, words string) string {
	return recordingwire.ArtifactLine(n, clock, words)
}

// artifactLabel names an artifact's kind and source for artifacts.md and the minutes input.
func artifactLabel(a ArtifactText) string {
	switch a.Kind {
	case recordingwire.ArtifactDoc:
		if a.Source == recordingwire.ArtifactSourceChat {
			return "chat_doc:"
		}
		return "shared_doc:"
	case recordingwire.ArtifactImage:
		return "chat_image:"
	case recordingwire.ArtifactFile:
		return "chat_file:"
	case recordingwire.ArtifactLink:
		return "chat_link:"
	default:
		return "material:"
	}
}

// artifactWords renders an artifact's metadata and words on one line for artifacts.md and the minutes input.
// All untrusted text passes through prompts.ContextBody so nothing can close a context block.
func artifactWords(a ArtifactText, clipped bool) string {
	clean := func(s string, maxRunes int) string {
		t := prompts.ContextBody(strings.Join(strings.Fields(s), " "))
		if clipped && maxRunes > 0 {
			t = clip(t, maxRunes)
		}
		return t
	}
	var head strings.Builder
	head.WriteString(artifactLabel(a))
	if title := clean(a.Title, MaxArtifactTitle); title != "" {
		head.WriteByte(' ')
		head.WriteString(title)
	}
	var meta []string
	if sharer := clean(a.Sharer, recordingwire.MaxArtifactSharer); sharer != "" {
		meta = append(meta, "by "+sharer)
	}
	if u := clean(a.URL, recordingwire.MaxArtifactURL); u != "" {
		meta = append(meta, u)
	}
	if len(meta) > 0 {
		head.WriteString(" (")
		head.WriteString(strings.Join(meta, ", "))
		head.WriteByte(')')
	}

	parts := []string{head.String()}
	if caption := clean(a.Caption, MaxArtifactCaption); caption != "" {
		parts = append(parts, caption)
	}
	if note := clean(a.Note, MaxArtifactNote); note != "" {
		parts = append(parts, note)
	}
	if content := clean(a.Content, MinutesArtifactRunes); content != "" {
		parts = append(parts, content)
	} else if reason := clean(a.UnreadableReason, MaxArtifactReason); reason != "" {
		parts = append(parts, "unreadable: "+reason)
	} else if a.Kind == recordingwire.ArtifactImage && a.HasImage && a.Caption == "" && a.Note == "" {
		parts = append(parts, "image attached")
	}
	return strings.Join(parts, " · ")
}

// citedArtifacts returns the artifact numbers recording id's current minutes cite.
func (s *Store) citedArtifacts(id string) map[int]bool {
	m, _ := s.storedMinutes(id)
	return recordingwire.MinutesArtifacts(m)
}

// keptArtifactsForTrim returns the artifact numbers kept when trimming recording id:
// every artifact cited in its minutes or listed in its References section.
func (s *Store) keptArtifactsForTrim(id string) map[int]bool {
	m, _ := s.storedMinutes(id)
	out := recordingwire.MinutesArtifacts(m)
	if m != nil {
		for _, ref := range m.References {
			if ref.N > 0 {
				out[ref.N] = true
			}
		}
	}
	return out
}

// trimArtifactsBookLocked trims recording r's artifacts.json and artifacts.md to those kept by its minutes,
// returning the attachment filenames (a<n>.jpg|.png) that must remain in attachments/. The caller holds recFilesMu.
func (s *Store) trimArtifactsBookLocked(r *Recording, zone *time.Location) (changed, rev bool, keep map[string]bool, err error) {
	b, exists, readErr := s.readArtifactsLocked(string(r.ID))
	if readErr != nil {
		b, exists, rev = artifactBook{Next: 1, Rev: 1}, true, true
	}
	if exists {
		keepSet := s.keptArtifactsForTrim(string(r.ID))
		kept := []storedArtifact{}
		dirty := readErr != nil
		for _, a := range b.Artifacts {
			if !keepSet[a.N] {
				continue
			}
			kept = append(kept, a)
		}
		if len(kept) != len(b.Artifacts) {
			dirty, rev = true, true
			b.Rev++
		}
		if dirty {
			b.Artifacts = kept
			if err := s.putArtifactsLocked(string(r.ID), &b, r.StartedAt, zone); err != nil {
				return false, false, nil, err
			}
			changed = true
		}
	}
	if !changed {
		md, err := s.putArtifactsTextLocked(string(r.ID), &b, r.StartedAt, zone)
		if err != nil {
			return false, rev, nil, err
		}
		changed = md
	}
	keep = map[string]bool{}
	for _, a := range b.Artifacts {
		if name := a.FileName(); name != "" {
			keep[name] = true
		}
	}
	return changed, rev, keep, nil
}
