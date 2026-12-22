package docwriter

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
)

// ErrPhotoNotFound aliases the shared algorithm sentinel so errors.Is reaches
// the same identity as the legacy writer.
var ErrPhotoNotFound = materialalgo.ErrPhotoNotFound

// photoAssetID returns the docwriter-owned logical asset id for a photo. It is
// deliberately outside the Core-reserved legacy namespace ("photo-<digits>"):
// the phone UUID is non-numeric, and the "dw-" prefix keeps the writer's assets
// distinct from any historical media binding. The id is stable across retries.
func photoAssetID(id materialalgo.PhotoID) kbdoc.AssetID {
	return kbdoc.AssetID("dw-photo-" + string(id))
}

// AddPhoto stores the bounded image asset and appends the photo to photos.json
// under the Next high-water number. It mirrors photoAdd: same-id retries with
// the same digest return the existing photo unchanged; a reused id with a
// different digest is ErrOpIDReused; an id previously deleted is refused.
func (s *Service) AddPhoto(ctx context.Context, id string, in PhotoInput, queue bool) (*PhotoOutcome, error) {
	did, err := domainID(id)
	if err != nil {
		return nil, err
	}
	if err := materialalgo.CheckPhoto(in); err != nil {
		return nil, validationError(materialalgo.ErrBadPhoto, "%s", err.Error())
	}
	m, _, exists, err := s.loadMeta(ctx, did)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrNotFound
	}
	if m.Kind != KindMeeting {
		return nil, ErrNotMeeting
	}
	if m.Trimmed() {
		return nil, ErrTranscriptExpired
	}

	// Resolve the book decision before touching the asset store: a reused id
	// with a different digest, a deleted id or a full book must reject without
	// ever writing the deterministic asset id (which would overwrite the
	// existing bytes and desynchronize the book's Digest). The CAS mutate below
	// re-validates under the book revision for concurrent writers.
	pre, err := s.store.ReadBook(ctx, did, kbdoc.BookPhotos)
	if err != nil && !isNotFound(err) {
		return nil, err
	}
	preBook := materialalgo.PhotoBook{Photos: []materialalgo.StoredPhoto{}}
	if err := decodeBook(pre.Data, &preBook); err != nil {
		return nil, err
	}
	if preBook.Photos == nil {
		preBook.Photos = []materialalgo.StoredPhoto{}
	}
	normalizePhotoNext(&preBook)
	if i := photoIndexByID(preBook.Photos, in.ID); i >= 0 {
		if preBook.Photos[i].Digest != in.Digest {
			return nil, ErrOpIDReused
		}
		// Same id and digest: fall through to the idempotent PutAsset (a
		// no-op for identical bytes on the Core store) and the CAS skip.
	} else {
		if deletedContainsID(preBook.Deleted, in.ID) {
			return nil, ErrPhotoDeleted
		}
		if len(preBook.Photos) >= materialalgo.MaxPhotos {
			return nil, ErrPhotosFull
		}
	}

	sum := sha256.Sum256(in.Data)
	if _, err := s.store.PutAsset(ctx, did, kbdoc.AssetPut{
		ID:     photoAssetID(in.ID),
		Kind:   kbdoc.AssetImage,
		MIME:   string(in.Mime),
		Data:   in.Data,
		SHA256: hex.EncodeToString(sum[:]),
	}); err != nil {
		return nil, err
	}

	now := s.clock().UTC().Truncate(time.Second)
	out := &PhotoOutcome{ID: in.ID}
	var stored materialalgo.StoredPhoto

	_, rev, err := s.updateBookWithRetry(ctx, did, kbdoc.BookPhotos, func(cur kbdoc.BookPatch) ([]byte, bool, error) {
		b := materialalgo.PhotoBook{Photos: []materialalgo.StoredPhoto{}}
		if err := decodeBook(cur.Data, &b); err != nil {
			return nil, false, err
		}
		if b.Photos == nil {
			b.Photos = []materialalgo.StoredPhoto{}
		}
		normalizePhotoNext(&b)
		if i := photoIndexByID(b.Photos, in.ID); i >= 0 {
			if b.Photos[i].Digest != in.Digest {
				return nil, false, ErrOpIDReused
			}
			stored = b.Photos[i]
			out.Created = false
			out.Changed = false
			return nil, true, nil
		}
		if deletedContainsID(b.Deleted, in.ID) {
			return nil, false, ErrPhotoDeleted
		}
		if len(b.Photos) >= materialalgo.MaxPhotos {
			return nil, false, ErrPhotosFull
		}
		at := materialalgo.PhotoAt(m.StartedAt, endedAtPtr(m.EndedAt), in.At, s.clock())
		p := materialalgo.StoredPhoto{
			N:       b.Next,
			ID:      in.ID,
			At:      at,
			Mime:    in.Mime,
			Width:   in.Width,
			Height:  in.Height,
			Text:    strings.TrimSpace(in.Text),
			Caption: strings.TrimSpace(in.Caption),
			Queued:  queue,
			AddedAt: now,
			Digest:  in.Digest,
		}
		b.Photos = append(b.Photos, p)
		b.Next++
		b.Rev = cur.Revision + 1
		stored = p
		out.Created = true
		out.Changed = true
		raw, err := encodeBook(&b)
		if err != nil {
			return nil, false, err
		}
		return raw, false, nil
	})
	if err != nil {
		return nil, err
	}
	out.N = stored.N
	out.Revision = rev
	out.Photo = materialalgo.PhotoOf(stored, nil)
	return out, nil
}

// UpdatePhoto edits the owner-facing caption, recognized text and room note of
// one listed photo. Empty strings clear the corresponding field; the same
// rune caps as upload/note validation apply.
func (s *Service) UpdatePhoto(ctx context.Context, id string, n int, upd PhotoUpdate) (*PhotoOutcome, error) {
	did, err := domainID(id)
	if err != nil {
		return nil, err
	}
	caption := strings.TrimSpace(upd.Caption)
	text := strings.TrimSpace(upd.Text)
	note := strings.TrimSpace(upd.Note)
	if utf8.RuneCountInString(caption) > materialalgo.MaxPhotoCaption {
		return nil, validationError(materialalgo.ErrBadPhoto, "caption is at most %d characters", materialalgo.MaxPhotoCaption)
	}
	if utf8.RuneCountInString(text) > materialalgo.MaxPhotoText {
		return nil, validationError(materialalgo.ErrBadPhoto, "text is at most %d characters", materialalgo.MaxPhotoText)
	}
	if note != "" {
		clean, err := materialalgo.CleanNote(note)
		if err != nil {
			return nil, validationError(materialalgo.ErrBadPhoto, "%s", err.Error())
		}
		note = clean
	}
	if _, _, exists, err := s.loadMeta(ctx, did); err != nil {
		return nil, err
	} else if !exists {
		return nil, ErrNotFound
	}

	out := &PhotoOutcome{N: n}
	var stored materialalgo.StoredPhoto
	_, rev, err := s.updateBookWithRetry(ctx, did, kbdoc.BookPhotos, func(cur kbdoc.BookPatch) ([]byte, bool, error) {
		b := materialalgo.PhotoBook{}
		if err := decodeBook(cur.Data, &b); err != nil {
			return nil, false, err
		}
		i := photoIndex(b.Photos, n)
		if i < 0 {
			if materialalgo.RefIndex(b.Deleted, n) >= 0 {
				return nil, false, ErrPhotoNotFound
			}
			return nil, false, ErrPhotoNotFound
		}
		p := b.Photos[i]
		changed := p.Caption != caption || p.Text != text || p.Note != note
		if !changed {
			stored = p
			out.Changed = false
			return nil, true, nil
		}
		p.Caption, p.Text, p.Note = caption, text, note
		b.Photos[i] = p
		b.Rev = cur.Revision + 1
		stored = p
		out.Changed = true
		raw, err := encodeBook(&b)
		if err != nil {
			return nil, false, err
		}
		return raw, false, nil
	})
	if err != nil {
		return nil, err
	}
	out.ID = stored.ID
	out.Revision = rev
	out.Photo = materialalgo.PhotoOf(stored, nil)
	return out, nil
}

// DeletePhoto removes photo n from the book and records it in Deleted (and
// Withdraw when it had been forwarded and the recording is not trimmed). A
// repeat delete returns Deleted=false without moving the revision. The logical
// asset is retained by the Store's bounded media lifecycle; the port exposes no
// delete-asset call.
func (s *Service) DeletePhoto(ctx context.Context, id string, n int) (*DeleteOutcome, error) {
	did, err := domainID(id)
	if err != nil {
		return nil, err
	}
	m, _, exists, err := s.loadMeta(ctx, did)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrNotFound
	}
	out := &DeleteOutcome{N: n}
	_, rev, err := s.updateBookWithRetry(ctx, did, kbdoc.BookPhotos, func(cur kbdoc.BookPatch) ([]byte, bool, error) {
		b := materialalgo.PhotoBook{}
		if err := decodeBook(cur.Data, &b); err != nil {
			return nil, false, err
		}
		i := photoIndex(b.Photos, n)
		again := materialalgo.RefIndex(b.Deleted, n) >= 0
		if i < 0 && !again {
			return nil, false, ErrPhotoNotFound
		}
		if i < 0 {
			out.Deleted = false
			out.Changed = false
			return nil, true, nil
		}
		p := b.Photos[i]
		b.Photos = append(b.Photos[:i], b.Photos[i+1:]...)
		b.Deleted = append(b.Deleted, materialalgo.PhotoRef{N: p.N, ID: p.ID})
		if p.Forwarded && !m.Trimmed() {
			b.Withdraw = append(b.Withdraw, materialalgo.PhotoRef{N: p.N, ID: p.ID})
		}
		b.Rev = cur.Revision + 1
		out.Deleted = true
		out.Changed = true
		raw, err := encodeBook(&b)
		if err != nil {
			return nil, false, err
		}
		return raw, false, nil
	})
	if err != nil {
		return nil, err
	}
	out.Revision = rev
	return out, nil
}

func photoIndex(photos []materialalgo.StoredPhoto, n int) int {
	for i := range photos {
		if photos[i].N == n {
			return i
		}
	}
	return -1
}

func photoIndexByID(photos []materialalgo.StoredPhoto, id materialalgo.PhotoID) int {
	for i := range photos {
		if photos[i].ID == id {
			return i
		}
	}
	return -1
}

func deletedContainsID(refs []materialalgo.PhotoRef, id materialalgo.PhotoID) bool {
	for _, r := range refs {
		if r.ID == id {
			return true
		}
	}
	return false
}
