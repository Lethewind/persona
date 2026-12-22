package docwriter

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
)

// artifactAssetID returns a stable, token-safe logical asset id for an
// artifact's image. Artifact ids are not constrained to the asset token
// alphabet, so a hash names the asset deterministically. The namespace is
// distinct from the Core-reserved "artifact-<digits>" legacy ids.
func artifactAssetID(id materialalgo.ArtifactID) kbdoc.AssetID {
	sum := sha256.Sum256([]byte("artifact:" + string(id)))
	return kbdoc.AssetID("dw-art-" + hex.EncodeToString(sum[:])[:40])
}

// AddArtifact upserts one shared material for recording id by ID, ShareID or
// canonical URL, mirroring artifactUpsert's field merge, version/coalesce
// rules and Next high-water allocation. The bounded image (when present) is
// stored through PutAsset before the book CAS.
func (s *Service) AddArtifact(ctx context.Context, id string, in ArtifactInput) (*ArtifactOutcome, error) {
	did, err := domainID(id)
	if err != nil {
		return nil, err
	}
	normalized, err := materialalgo.CheckArtifact(in)
	if err != nil {
		return nil, validationError(materialalgo.ErrBadArtifact, "%s", err.Error())
	}
	in = normalized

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

	now := s.clock().UTC()
	putImage := len(in.ImageData) > 0

	// Resolve the book decision before writing the image asset. A full book
	// must be refused before any asset bytes are written, and an upsert that
	// already carries an image does not replace it (the legacy merge only
	// attaches an image when the stored artifact has none). The CAS mutate
	// re-reads and re-validates under the book revision for concurrent writers.
	pre, err := s.store.ReadBook(ctx, did, kbdoc.BookArtifacts)
	if err != nil && !isNotFound(err) {
		return nil, err
	}
	preBook := materialalgo.ArtifactBook{Artifacts: []materialalgo.StoredArtifact{}}
	if err := decodeBook(pre.Data, &preBook); err != nil {
		return nil, err
	}
	if preBook.Artifacts == nil {
		preBook.Artifacts = []materialalgo.StoredArtifact{}
	}
	normalizeArtifactNext(&preBook)
	var putAssetOwner materialalgo.ArtifactID
	var imgSHA256 string
	putAsset := func(ownerID materialalgo.ArtifactID) error {
		if putAssetOwner == ownerID {
			return nil
		}
		if imgSHA256 == "" {
			sum := sha256.Sum256(in.ImageData)
			imgSHA256 = hex.EncodeToString(sum[:])
		}
		if _, err := s.store.PutAsset(ctx, did, kbdoc.AssetPut{
			ID:     artifactAssetID(ownerID),
			Kind:   kbdoc.AssetImage,
			MIME:   string(in.Mime),
			Data:   in.ImageData,
			SHA256: imgSHA256,
		}); err != nil {
			return err
		}
		putAssetOwner = ownerID
		return nil
	}

	preIdx := materialalgo.FindExistingArtifact(preBook.Artifacts, in)
	if preIdx < 0 && len(preBook.Artifacts) >= materialalgo.MaxArtifacts {
		return nil, ErrArtifactsFull
	}
	assetNeeded := putImage && (preIdx < 0 || !preBook.Artifacts[preIdx].HasImage)
	if assetNeeded {
		ownerID := in.ID
		if preIdx >= 0 {
			ownerID = preBook.Artifacts[preIdx].ID
		}
		if err := putAsset(ownerID); err != nil {
			return nil, err
		}
	}

	out := &ArtifactOutcome{}
	var target materialalgo.StoredArtifact

	_, rev, err := s.updateBookWithRetry(ctx, did, kbdoc.BookArtifacts, func(cur kbdoc.BookPatch) ([]byte, bool, error) {
		b := materialalgo.ArtifactBook{Artifacts: []materialalgo.StoredArtifact{}}
		if err := decodeBook(cur.Data, &b); err != nil {
			return nil, false, err
		}
		if b.Artifacts == nil {
			b.Artifacts = []materialalgo.StoredArtifact{}
		}
		normalizeArtifactNext(&b)
		idx := materialalgo.FindExistingArtifact(b.Artifacts, in)

		if idx >= 0 {
			cur2 := b.Artifacts[idx]
			prevHadContent := strings.TrimSpace(cur2.Content) != "" || cur2.HasImage
			changed, material := false, false

			if cur2.Kind == materialalgo.ArtifactLink && in.Kind == materialalgo.ArtifactDoc {
				cur2.Kind = materialalgo.ArtifactDoc
				changed, material = true, true
			}
			if cur2.Source == materialalgo.ArtifactSourceChat && in.Source == materialalgo.ArtifactSourceMagicShare {
				cur2.Source = materialalgo.ArtifactSourceMagicShare
				changed = true
			}
			if in.OwnerShared && !cur2.OwnerShared {
				cur2.OwnerShared = true
				changed = true
			}
			if cur2.ShareID == "" && in.ShareID != "" {
				cur2.ShareID = in.ShareID
				changed = true
			}
			if cur2.MessageID == "" && in.MessageID != "" {
				cur2.MessageID = in.MessageID
				changed = true
			}
			if cur2.ResourceKey == "" && in.ResourceKey != "" {
				cur2.ResourceKey = in.ResourceKey
				changed = true
			}
			if cur2.Sharer == "" && in.Sharer != "" {
				cur2.Sharer = in.Sharer
				changed, material = true, true
			}
			if cur2.Title == "" && in.Title != "" {
				cur2.Title = in.Title
				changed, material = true, true
			}
			if cur2.URL == "" && in.URL != "" {
				cur2.URL = in.URL
				changed, material = true, true
			}
			if cur2.Caption == "" && in.Caption != "" {
				cur2.Caption = in.Caption
				changed, material = true, true
			}
			if cur2.Note == "" && in.Note != "" {
				cur2.Note = in.Note
				changed, material = true, true
			}
			if !in.SharedAt.IsZero() {
				sharedAt := in.SharedAt.UTC().Truncate(time.Second)
				if cur2.SharedAt.IsZero() || sharedAt.Before(cur2.SharedAt.UTC().Truncate(time.Second)) {
					cur2.SharedAt = sharedAt
					changed = true
				}
			}
			if !in.EndedAt.IsZero() {
				endedAt := in.EndedAt.UTC().Truncate(time.Second)
				if cur2.EndedAt.IsZero() || endedAt.After(cur2.EndedAt.UTC().Truncate(time.Second)) {
					cur2.EndedAt = endedAt
					changed = true
				}
			}
			if in.Content != "" && in.Content != cur2.Content {
				cur2.Content = in.Content
				cur2.UnreadableReason = ""
				changed, material = true, true
			} else if cur2.Content == "" && !cur2.HasImage && in.UnreadableReason != "" && cur2.UnreadableReason == "" {
				cur2.UnreadableReason = in.UnreadableReason
				changed, material = true, true
			}
			if putImage && !cur2.HasImage {
				if err := putAsset(cur2.ID); err != nil {
					return nil, false, err
				}
				cur2.HasImage = true
				cur2.Mime = in.Mime
				cur2.Width = in.Width
				cur2.Height = in.Height
				if cur2.Kind == materialalgo.ArtifactImage {
					cur2.UnreadableReason = ""
				}
				changed, material = true, true
			}

			if !changed {
				target = cur2
				out.Created = false
				out.Changed = false
				out.Material = false
				return nil, true, nil
			}
			if material {
				if cur2.Version < 1 {
					cur2.Version = 1
				}
				cur2.Version++
				cur2.RoomQueued = true
				coalesced := cur2.RoomSentVersion > 0 && prevHadContent && !cur2.LastRoomQueuedAt.IsZero() &&
					materialalgo.RoomCoalesceWindow > 0 && now.Sub(cur2.LastRoomQueuedAt) < materialalgo.RoomCoalesceWindow
				if coalesced {
					cur2.RoomNotBefore = cur2.LastRoomQueuedAt.Add(materialalgo.RoomCoalesceWindow).UTC()
				} else {
					cur2.RoomNotBefore = time.Time{}
					cur2.LastRoomQueuedAt = now
				}
			}
			b.Artifacts[idx] = cur2
			b.Rev = cur.Revision + 1
			target = cur2
			out.Created = false
			out.Changed = true
			out.Material = material
			raw, err := encodeBook(&b)
			if err != nil {
				return nil, false, err
			}
			return raw, false, nil
		}

		if len(b.Artifacts) >= materialalgo.MaxArtifacts {
			return nil, false, ErrArtifactsFull
		}
		a := materialalgo.StoredArtifact{
			N:                b.Next,
			ID:               in.ID,
			Kind:             in.Kind,
			Source:           in.Source,
			At:               materialalgo.PhotoAt(m.StartedAt, endedAtPtr(m.EndedAt), in.At, s.clock()),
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
			AddedAt:          now.Truncate(time.Second),
			Version:          1,
			RoomQueued:       true,
			LastRoomQueuedAt: now,
			OwnerShared:      in.OwnerShared,
		}
		if !in.SharedAt.IsZero() {
			a.SharedAt = in.SharedAt.UTC().Truncate(time.Second)
		}
		if !in.EndedAt.IsZero() {
			a.EndedAt = in.EndedAt.UTC().Truncate(time.Second)
		}
		if putImage {
			if err := putAsset(in.ID); err != nil {
				return nil, false, err
			}
			a.HasImage = true
			a.Mime = in.Mime
			a.Width = in.Width
			a.Height = in.Height
			if a.Kind == materialalgo.ArtifactImage {
				a.UnreadableReason = ""
			}
		}
		if a.Content != "" {
			a.UnreadableReason = ""
		}
		b.Artifacts = append(b.Artifacts, a)
		b.Next++
		b.Rev = cur.Revision + 1
		target = a
		out.Created = true
		out.Changed = true
		out.Material = true
		raw, err := encodeBook(&b)
		if err != nil {
			return nil, false, err
		}
		return raw, false, nil
	})
	if err != nil {
		return nil, err
	}
	out.N = target.N
	out.Revision = rev
	out.Artifact = materialalgo.ArtifactOf(target, nil)
	return out, nil
}

// UpdateArtifact edits the owner-facing metadata of artifact n.
func (s *Service) UpdateArtifact(ctx context.Context, id string, n int, upd ArtifactUpdate) (*ArtifactOutcome, error) {
	did, err := domainID(id)
	if err != nil {
		return nil, err
	}
	title := strings.TrimSpace(upd.Title)
	caption := strings.TrimSpace(upd.Caption)
	note := strings.TrimSpace(upd.Note)
	content := strings.TrimSpace(upd.Content)
	reason := strings.TrimSpace(upd.UnreadableReason)
	if len([]rune(title)) > materialalgo.MaxArtifactTitle {
		return nil, validationError(materialalgo.ErrBadArtifact, "title is at most %d characters", materialalgo.MaxArtifactTitle)
	}
	if len([]rune(caption)) > materialalgo.MaxArtifactCaption {
		return nil, validationError(materialalgo.ErrBadArtifact, "caption is at most %d characters", materialalgo.MaxArtifactCaption)
	}
	if len([]rune(note)) > materialalgo.MaxArtifactNote {
		return nil, validationError(materialalgo.ErrBadArtifact, "note is at most %d characters", materialalgo.MaxArtifactNote)
	}
	if len([]rune(content)) > materialalgo.MaxArtifactContent {
		return nil, validationError(materialalgo.ErrBadArtifact, "content is at most %d characters", materialalgo.MaxArtifactContent)
	}
	if len([]rune(reason)) > materialalgo.MaxArtifactReason {
		return nil, validationError(materialalgo.ErrBadArtifact, "unreadable reason is at most %d characters", materialalgo.MaxArtifactReason)
	}
	if _, _, exists, err := s.loadMeta(ctx, did); err != nil {
		return nil, err
	} else if !exists {
		return nil, ErrNotFound
	}

	out := &ArtifactOutcome{N: n}
	var target materialalgo.StoredArtifact
	_, rev, err := s.updateBookWithRetry(ctx, did, kbdoc.BookArtifacts, func(cur kbdoc.BookPatch) ([]byte, bool, error) {
		b := materialalgo.ArtifactBook{}
		if err := decodeBook(cur.Data, &b); err != nil {
			return nil, false, err
		}
		i := artifactIndex(b.Artifacts, n)
		if i < 0 {
			return nil, false, ErrArtifactNotFound
		}
		a := b.Artifacts[i]
		changed := a.Title != title || a.Caption != caption || a.Note != note ||
			a.Content != content || a.UnreadableReason != reason
		if !changed {
			target = a
			out.Changed = false
			return nil, true, nil
		}
		material := a.Content != content
		a.Title, a.Caption, a.Note = title, caption, note
		a.Content, a.UnreadableReason = content, reason
		if material {
			if a.Version < 1 {
				a.Version = 1
			}
			a.Version++
		}
		b.Artifacts[i] = a
		b.Rev = cur.Revision + 1
		target = a
		out.Changed = true
		out.Material = material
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
	out.Artifact = materialalgo.ArtifactOf(target, nil)
	return out, nil
}

// DeleteArtifact removes artifact n from the book. The Next high-water mark is
// never reused; the logical image asset is retained by the Store lifecycle.
func (s *Service) DeleteArtifact(ctx context.Context, id string, n int) (*DeleteOutcome, error) {
	did, err := domainID(id)
	if err != nil {
		return nil, err
	}
	if _, _, exists, err := s.loadMeta(ctx, did); err != nil {
		return nil, err
	} else if !exists {
		return nil, ErrNotFound
	}
	out := &DeleteOutcome{N: n}
	_, rev, err := s.updateBookWithRetry(ctx, did, kbdoc.BookArtifacts, func(cur kbdoc.BookPatch) ([]byte, bool, error) {
		b := materialalgo.ArtifactBook{}
		if err := decodeBook(cur.Data, &b); err != nil {
			return nil, false, err
		}
		i := artifactIndex(b.Artifacts, n)
		if i < 0 {
			return nil, false, ErrArtifactNotFound
		}
		b.Artifacts = append(b.Artifacts[:i], b.Artifacts[i+1:]...)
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

func artifactIndex(list []materialalgo.StoredArtifact, n int) int {
	for i := range list {
		if list[i].N == n {
			return i
		}
	}
	return -1
}
