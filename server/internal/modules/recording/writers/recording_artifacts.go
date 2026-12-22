package writers

import (
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// ArtifactUpsert stores or merges a shared online-meeting artifact (magic-share document or in-meeting chat
// image, file, or link) on recording rawID. It deduplicates by ID, ShareID, or canonical URL so repeated
// event polls and restart recovery never create duplicate entries.
// material is true when a new artifact was created or a minutes-relevant field (title, URL, content,
// caption, note, image, or unreadable reason) changed.
func (e *engine) ArtifactUpsert(rawID string, in ArtifactUpsert) (Artifact, bool, error) {
	r, err := e.Store.photosRecording(rawID)
	if err != nil {
		return Artifact{}, false, err
	}
	cleaned, err := checkArtifact(in)
	if err != nil {
		return Artifact{}, false, err
	}
	art, revMoved, material, err := e.artifactUpsert(string(r.ID), cleaned, time.Now())
	if err != nil {
		return Artifact{}, false, err
	}
	if revMoved {
		e.meetingChanged(string(r.ID), []string{PartArtifacts})
	}
	return art, material, nil
}

// Artifacts returns recording rawID's listed shared artifacts, oldest first, with Cited set from its current
// minutes, and PartArtifacts' revision.
func (e *engine) Artifacts(rawID string) ([]Artifact, int64, error) {
	e.Store.recMu.Lock()
	defer e.Store.recMu.Unlock()
	r, err := e.Store.photosRecording(rawID)
	if err != nil {
		return nil, 0, err
	}
	b, err := e.Store.readArtifacts(string(r.ID))
	if err != nil {
		return nil, 0, err
	}
	cited := e.Store.citedArtifacts(string(r.ID))
	out := make([]Artifact, 0, len(b.Artifacts))
	for _, a := range b.Artifacts {
		out = append(out, a.Artifact(cited))
	}
	return out, b.Rev, nil
}

// ArtifactsRev returns PartArtifacts' revision for recording rawID (0 when none or unreadable).
func (e *engine) ArtifactsRev(rawID string) int64 {
	id, ok := RecordingID(rawID)
	if !ok {
		return 0
	}
	e.Store.recMu.Lock()
	defer e.Store.recMu.Unlock()
	b, err := e.Store.readArtifacts(id)
	if err != nil {
		return 0
	}
	return b.Rev
}

// ArtifactTexts returns the words and metadata of recording rawID's shared artifacts, oldest first.
func (e *engine) ArtifactTexts(rawID string) []ArtifactText {
	id, ok := RecordingID(rawID)
	if !ok {
		return nil
	}
	b, err := e.Store.readArtifacts(id)
	if err != nil {
		return nil
	}
	out := make([]ArtifactText, 0, len(b.Artifacts))
	for _, a := range b.Artifacts {
		out = append(out, a.Words())
	}
	return out
}

// checkArtifact validates and normalizes one artifact upsert. The rule is
// materialalgo.CheckArtifact; the sentinel is bridged onto ErrBadArtifact so
// errors.Is keeps matching the writers' value while the message is unchanged.
// The normalized value (and the partial one returned with an error) maps back.
func checkArtifact(in ArtifactUpsert) (ArtifactUpsert, error) {
	out, err := materialalgo.CheckArtifact(toAlgoArtifactUpsert(in))
	if err != nil {
		return fromAlgoArtifactUpsert(out), bridgeAlgoError(err, ErrBadArtifact, materialalgo.ErrBadArtifact)
	}
	return fromAlgoArtifactUpsert(out), nil
}

// cleanArtifactURL is the materialalgo.CleanArtifactURL rule.
func cleanArtifactURL(raw string) string {
	return materialalgo.CleanArtifactURL(raw)
}

// ArtifactRoomCoalesceWindow bounds how frequently repeated content updates to an already-delivered
// shared artifact start a new live meeting room turn (stored content and Version still update at once).
var ArtifactRoomCoalesceWindow = 2 * time.Minute

// sameArtifactURL is the materialalgo.SameArtifactURL rule.
func sameArtifactURL(a, b string) bool {
	return materialalgo.SameArtifactURL(a, b)
}

// findExistingArtifact is the materialalgo.FindExistingArtifact deduplication rule.
func findExistingArtifact(list []storedArtifact, in ArtifactUpsert) int {
	return materialalgo.FindExistingArtifact(toAlgoStoredArtifacts(list), toAlgoArtifactUpsert(in))
}

func (e *engine) artifactUpsert(id string, in ArtifactUpsert, now time.Time) (art Artifact, revMoved, material bool, err error) {
	st := e.Store
	st.recMu.Lock()
	defer st.recMu.Unlock()
	if gone := st.tombstoned(id); gone {
		return Artifact{}, false, false, ErrRecordingDeleted
	}
	r, ok := st.Recording(id)
	if !ok {
		return Artifact{}, false, false, ErrNotFound
	}
	if st.ReadOnly() {
		return Artifact{}, false, false, ErrReadOnly
	}
	if r.Kind != RecordingMeeting {
		return Artifact{}, false, false, ErrNotMeeting
	}
	if r.Trimmed() {
		return Artifact{}, false, false, ErrTranscriptExpired
	}
	if _, err := st.readArtifacts(id); err != nil {
		return Artifact{}, false, false, err
	}

	zone := st.Zone()
	var target storedArtifact
	st.recFilesMu.Lock()
	err = func() error {
		if !st.photosHereLocked(id) {
			return ErrNotFound
		}
		// Apply the upsert to a book read under the write lock, not a pre-lock
		// snapshot: a concurrent KBDoc.UpdateBook commit must not be overwritten
		// or collide on artifact number N.
		b, err := st.readArtifactsBookLocked(id)
		if err != nil {
			return err
		}

		idx := findExistingArtifact(b.Artifacts, in)
		var writeImage []byte

		if idx >= 0 {
			cur := b.Artifacts[idx]
			prevHadContent := strings.TrimSpace(cur.Content) != "" || cur.HasImage
			changed := false
			// Upgrade link -> doc when magic-share or doc reading identifies the same URL as a document.
			if cur.Kind == recordingwire.ArtifactLink && in.Kind == recordingwire.ArtifactDoc {
				cur.Kind = recordingwire.ArtifactDoc
				changed, material = true, true
			}
			if cur.Source == recordingwire.ArtifactSourceChat && in.Source == recordingwire.ArtifactSourceMagicShare {
				cur.Source = recordingwire.ArtifactSourceMagicShare
				changed = true
			}
			if in.OwnerShared && !cur.OwnerShared {
				cur.OwnerShared = true
				changed = true
			}
			if cur.ShareID == "" && in.ShareID != "" {
				cur.ShareID = in.ShareID
				changed = true
			}
			if cur.MessageID == "" && in.MessageID != "" {
				cur.MessageID = in.MessageID
				changed = true
			}
			if cur.ResourceKey == "" && in.ResourceKey != "" {
				cur.ResourceKey = in.ResourceKey
				changed = true
			}
			if cur.Sharer == "" && in.Sharer != "" {
				cur.Sharer = in.Sharer
				changed, material = true, true
			}
			if cur.Title == "" && in.Title != "" {
				cur.Title = in.Title
				changed, material = true, true
			}
			if cur.URL == "" && in.URL != "" {
				cur.URL = in.URL
				changed, material = true, true
			}
			if cur.Caption == "" && in.Caption != "" {
				cur.Caption = in.Caption
				changed, material = true, true
			}
			if cur.Note == "" && in.Note != "" {
				cur.Note = in.Note
				changed, material = true, true
			}
			if !in.SharedAt.IsZero() {
				sharedAt := in.SharedAt.UTC().Truncate(time.Second)
				if cur.SharedAt.IsZero() || sharedAt.Before(cur.SharedAt.UTC().Truncate(time.Second)) {
					cur.SharedAt = sharedAt
					changed = true
				}
			}
			if !in.EndedAt.IsZero() {
				endedAt := in.EndedAt.UTC().Truncate(time.Second)
				if cur.EndedAt.IsZero() || endedAt.After(cur.EndedAt.UTC().Truncate(time.Second)) {
					cur.EndedAt = endedAt
					changed = true
				}
			}
			if in.Content != "" && in.Content != cur.Content {
				cur.Content = in.Content
				cur.UnreadableReason = ""
				changed, material = true, true
			} else if cur.Content == "" && !cur.HasImage && in.UnreadableReason != "" && cur.UnreadableReason == "" {
				cur.UnreadableReason = in.UnreadableReason
				changed, material = true, true
			}
			if len(in.ImageData) > 0 && !cur.HasImage {
				cur.HasImage = true
				cur.Mime = in.Mime
				cur.Width = in.Width
				cur.Height = in.Height
				if cur.Kind == recordingwire.ArtifactImage {
					cur.UnreadableReason = ""
				}
				writeImage = in.ImageData
				changed, material = true, true
			}
			if !changed {
				target = cur
				return nil
			}
			if material {
				if cur.Version < 1 {
					cur.Version = 1
				}
				cur.Version++
				cur.RoomQueued = true
				coalesced := cur.RoomSentVersion > 0 && prevHadContent && !cur.LastRoomQueuedAt.IsZero() &&
					ArtifactRoomCoalesceWindow > 0 && now.Sub(cur.LastRoomQueuedAt) < ArtifactRoomCoalesceWindow
				if coalesced {
					cur.RoomNotBefore = cur.LastRoomQueuedAt.Add(ArtifactRoomCoalesceWindow).UTC()
				} else {
					cur.RoomNotBefore = time.Time{}
					cur.LastRoomQueuedAt = now.UTC()
				}
			}
			b.Artifacts[idx] = cur
			b.Rev++
			target = cur
		} else {
			if len(b.Artifacts) >= MaxArtifacts {
				return ErrArtifactsFull
			}
			a := storedArtifact{
				N:                b.Next,
				ID:               in.ID,
				Kind:             in.Kind,
				Source:           in.Source,
				At:               photoAt(r, in.At, now),
				Sharer:           in.Sharer,
				ShareID:          in.ShareID,
				MessageID:        in.MessageID,
				ResourceKey:      in.ResourceKey,
				Title:            in.Title,
				URL:              in.URL,
				Content:          in.Content,
				Caption:          in.Caption,
				Note:             in.Note,
				UnreadableReason: in.UnreadableReason,
				AddedAt:          now.UTC().Truncate(time.Second),
				Version:          1,
				RoomQueued:       true,
				LastRoomQueuedAt: now.UTC(),
				OwnerShared:      in.OwnerShared,
			}
			if !in.SharedAt.IsZero() {
				a.SharedAt = in.SharedAt.UTC().Truncate(time.Second)
			}
			if !in.EndedAt.IsZero() {
				a.EndedAt = in.EndedAt.UTC().Truncate(time.Second)
			}
			if len(in.ImageData) > 0 {
				a.HasImage = true
				a.Mime = in.Mime
				a.Width = in.Width
				a.Height = in.Height
				if a.Kind == recordingwire.ArtifactImage {
					a.UnreadableReason = ""
				}
				writeImage = in.ImageData
			}
			if a.Content != "" {
				a.UnreadableReason = ""
			}
			b.Artifacts = append(b.Artifacts, a)
			b.Next++
			b.Rev++
			material = true
			target = a
		}

		if err := st.putArtifactWithImageLocked(id, target, writeImage, &b, r.StartedAt, zone); err != nil {
			return err
		}
		revMoved = true
		return nil
	}()
	st.recFilesMu.Unlock()
	if err != nil {
		return Artifact{}, false, false, err
	}
	if !revMoved {
		return target.Artifact(st.citedArtifacts(id)), false, false, nil
	}
	if material {
		if err := e.photosRemakeMinutes(r); err != nil {
			e.logf("recording %s: minutes after an artifact: %v", id, err)
		}
	}
	return target.Artifact(st.citedArtifacts(id)), true, material, nil
}

func (s *store) putArtifactWithImageLocked(id string, a storedArtifact, imageData []byte, b *artifactBook, start time.Time, zone *time.Location) error {
	if !s.photosHereLocked(id) {
		return ErrNotFound
	}
	if len(imageData) > 0 {
		dir := s.path(KindRecording, id, photosDir)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		if err := s.writeRecordingFile(s.path(KindRecording, id, photosDir, a.FileName()), imageData); err != nil {
			return err
		}
	}
	return s.putArtifactsLocked(id, b, start, zone)
}

// bumpArtifactsRev moves recording id's PartArtifacts revision (its minutes changed which artifacts they cite). The
// caller holds recMu; the files write lock is held across the read-modify-write with the same gone-recording and
// fail-closed rules as bumpPhotosRev, so a concurrent CAS book commit cannot be overwritten.
func (s *store) bumpArtifactsRev(id string, start time.Time) error {
	zone := s.Zone()
	s.recFilesMu.Lock()
	defer s.recFilesMu.Unlock()
	if !s.photosHereLocked(id) {
		return nil
	}
	b, err := s.readArtifactsBookLocked(id)
	if err != nil {
		return err
	}
	b.Rev++
	return s.putArtifactsLocked(id, &b, start, zone)
}

// artifactCitedChanged is the materialalgo.ArtifactCitedChanged rule.
func artifactCitedChanged(b artifactBook, before, after map[int]bool) bool {
	return materialalgo.ArtifactCitedChanged(toAlgoArtifactBook(b), before, after)
}

// ArtifactsForRoom returns recording rawID's shared artifacts queued for delivery to its live meeting room,
// oldest first, whose latest Version has not yet been delivered. The pure eligibility/coalesce mapping is
// materialalgo.RoomArtifacts with the host's mutable ArtifactRoomCoalesceWindow.
func (e *engine) ArtifactsForRoom(rawID string) []recordingwire.RoomArtifact {
	id, ok := RecordingID(rawID)
	if !ok {
		return nil
	}
	st := e.Store
	st.recMu.Lock()
	defer st.recMu.Unlock()
	b, err := st.readArtifacts(id)
	if err != nil {
		return nil
	}
	cited := st.citedArtifacts(id)
	return fromAlgoRoomArtifacts(materialalgo.RoomArtifacts(toAlgoArtifactBook(b), cited, ArtifactRoomCoalesceWindow))
}

// ArtifactForwarded records that version of artifact n was delivered to recording rawID's meeting room.
// The files write lock is held across the read-modify-write so a concurrent KBDoc.UpdateBook commit cannot
// be overwritten, and the gone-recording check runs under it before writing the book.
func (e *engine) ArtifactForwarded(rawID string, n, version int) error {
	id, ok := RecordingID(rawID)
	if !ok {
		return ErrNotFound
	}
	st := e.Store
	st.recMu.Lock()
	defer st.recMu.Unlock()
	if gone := st.tombstoned(id); gone {
		return ErrRecordingDeleted
	}
	r, ok := st.Recording(id)
	if !ok {
		return ErrNotFound
	}
	if st.ReadOnly() {
		return ErrReadOnly
	}
	zone := st.Zone()
	st.recFilesMu.Lock()
	defer st.recFilesMu.Unlock()
	if !st.photosHereLocked(id) {
		return ErrNotFound
	}
	b, err := st.readArtifactsBookLocked(id)
	if err != nil {
		return err
	}
	idx := b.Index(n)
	if idx < 0 {
		return ErrArtifactNotFound
	}
	a := &b.Artifacts[idx]
	ver := max(a.Version, 1)
	if version < 1 {
		version = ver
	}
	if version > a.RoomSentVersion {
		a.RoomSentVersion = version
	}
	if a.RoomSentVersion >= ver {
		a.RoomQueued = false
		a.RoomNotBefore = time.Time{}
		a.LastRoomQueuedAt = time.Now().UTC()
	}
	return st.putArtifactsLocked(id, &b, r.StartedAt, zone)
}

// ---- materialalgo bridge: recordingwire artifact shapes <-> strong wire ----

func toAlgoArtifactUpsert(in ArtifactUpsert) materialalgo.ArtifactUpsert {
	return materialalgo.ArtifactUpsert{
		ID: materialalgo.ArtifactID(in.ID), Kind: materialalgo.ArtifactKind(in.Kind), Source: materialalgo.ArtifactSource(in.Source),
		At: in.At, SharedAt: in.SharedAt, EndedAt: in.EndedAt, Sharer: in.Sharer,
		ShareID: materialalgo.ArtifactShareID(in.ShareID), MessageID: materialalgo.ArtifactMessageID(in.MessageID),
		ResourceKey: materialalgo.ArtifactResourceKey(in.ResourceKey), Title: in.Title, URL: in.URL, Content: in.Content,
		Caption: in.Caption, Note: in.Note, UnreadableReason: in.UnreadableReason, ImageData: in.ImageData,
		Mime: materialalgo.MIME(in.Mime), Width: in.Width, Height: in.Height, UsedOwnerToken: in.UsedOwnerToken, OwnerShared: in.OwnerShared}
}

func fromAlgoArtifactUpsert(in materialalgo.ArtifactUpsert) ArtifactUpsert {
	return ArtifactUpsert{
		ID: recordingwire.ArtifactID(in.ID), Kind: recordingwire.ArtifactKind(in.Kind), Source: recordingwire.ArtifactSource(in.Source),
		At: in.At, SharedAt: in.SharedAt, EndedAt: in.EndedAt, Sharer: in.Sharer,
		ShareID: recordingwire.ArtifactShareID(in.ShareID), MessageID: recordingwire.ArtifactMessageID(in.MessageID),
		ResourceKey: recordingwire.ArtifactResourceKey(in.ResourceKey), Title: in.Title, URL: in.URL, Content: in.Content,
		Caption: in.Caption, Note: in.Note, UnreadableReason: in.UnreadableReason, ImageData: in.ImageData,
		Mime: string(in.Mime), Width: in.Width, Height: in.Height, UsedOwnerToken: in.UsedOwnerToken, OwnerShared: in.OwnerShared}
}

func toAlgoStoredArtifact(a storedArtifact) materialalgo.StoredArtifact {
	return materialalgo.StoredArtifact{
		N: a.N, ID: materialalgo.ArtifactID(a.ID), Kind: materialalgo.ArtifactKind(a.Kind), Source: materialalgo.ArtifactSource(a.Source),
		At: a.At, SharedAt: a.SharedAt, EndedAt: a.EndedAt, Sharer: a.Sharer,
		ShareID: materialalgo.ArtifactShareID(a.ShareID), MessageID: materialalgo.ArtifactMessageID(a.MessageID),
		ResourceKey: materialalgo.ArtifactResourceKey(a.ResourceKey), Title: a.Title, URL: a.URL, Content: a.Content,
		Caption: a.Caption, Note: a.Note, UnreadableReason: a.UnreadableReason, HasImage: a.HasImage,
		Mime: materialalgo.MIME(a.Mime), Width: a.Width, Height: a.Height, AddedAt: a.AddedAt, Version: a.Version,
		RoomQueued: a.RoomQueued, RoomSentVersion: a.RoomSentVersion, LastRoomQueuedAt: a.LastRoomQueuedAt,
		RoomNotBefore: a.RoomNotBefore, OwnerShared: a.OwnerShared}
}

func toAlgoStoredArtifacts(in []storedArtifact) []materialalgo.StoredArtifact {
	if in == nil {
		return nil
	}
	out := make([]materialalgo.StoredArtifact, len(in))
	for i, a := range in {
		out[i] = toAlgoStoredArtifact(a)
	}
	return out
}

func toAlgoArtifactBook(b artifactBook) materialalgo.ArtifactBook {
	return materialalgo.ArtifactBook{Next: b.Next, Rev: b.Rev, Artifacts: toAlgoStoredArtifacts(b.Artifacts)}
}

func fromAlgoArtifact(a materialalgo.Artifact) recordingwire.Artifact {
	return recordingwire.Artifact{
		N: a.N, ID: recordingwire.ArtifactID(a.ID), Kind: recordingwire.ArtifactKind(a.Kind), Source: recordingwire.ArtifactSource(a.Source),
		At: a.At, SharedAt: a.SharedAt, EndedAt: a.EndedAt, Sharer: a.Sharer, ShareID: recordingwire.ArtifactShareID(a.ShareID),
		Title: a.Title, URL: a.URL, Content: a.Content, Caption: a.Caption, Note: a.Note, UnreadableReason: a.UnreadableReason,
		HasImage: a.HasImage, Mime: string(a.Mime), Width: a.Width, Height: a.Height, Cited: a.Cited, AddedAt: a.AddedAt, OwnerShared: a.OwnerShared}
}

func fromAlgoRoomArtifacts(in []materialalgo.RoomArtifact) []recordingwire.RoomArtifact {
	if in == nil {
		return nil
	}
	out := make([]recordingwire.RoomArtifact, len(in))
	for i, r := range in {
		out[i] = recordingwire.RoomArtifact{Artifact: fromAlgoArtifact(r.Artifact),
			Version: r.Version, Updated: r.Updated, NotBefore: r.NotBefore}
	}
	return out
}
