package docwriter

import (
	"context"
	"errors"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// errSpeakersNoop is the internal signal that none of the requested edits
// changed the document; Speakers returns the current revision with
// Changed=false without issuing a commit.
var errSpeakersNoop = errors.New("speaker edit produced no change")

// Speakers applies owner name mappings to the meeting roster and/or
// position-based segment speaker relabels, then re-renders transcript.md and
// commits segments, transcript and the whole meeting part atomically under
// the record base CAS and the meeting scalar CAS.
//
// The writer is the document half of the legacy speakers path: it performs the
// read-modify-write and the strong typed validation. The merge/clear/owner
// state machine lives in the pure speaker domain and is composed by the future
// extension service (C3b); this method intentionally only maps names and
// relabels segment handles. Historical speaker fields and every unrelated
// meeting field are preserved.
func (s *Service) Speakers(ctx context.Context, req SpeakersRequest) (*SpeakersOutcome, error) {
	did, err := domainID(req.ID)
	if err != nil {
		return nil, err
	}
	if len(req.Names) == 0 && len(req.Segments) == 0 {
		return nil, validationError(nil, "at least one speaker name or segment edit is required")
	}

	// Validate and normalize the request once; these are deterministic and
	// independent of the current stored state.
	names := make([]SpeakerRename, 0, len(req.Names))
	nameByID := make(map[SpeakerID]string, len(req.Names))
	for _, rn := range req.Names {
		id, ok := canonicalSpeakerID(string(rn.ID))
		if !ok {
			return nil, validationError(nil, "invalid speaker id %q", rn.ID)
		}
		name, err := normalizeSpeakerName(rn.Name)
		if err != nil {
			return nil, err
		}
		names = append(names, SpeakerRename{ID: id, Name: name})
		nameByID[id] = name
	}
	for _, se := range req.Segments {
		if _, ok := canonicalSpeakerID(string(se.Speaker)); !ok {
			return nil, validationError(nil, "invalid speaker id %q for segment edit", se.Speaker)
		}
		if se.Index < 0 {
			return nil, validationError(nil, "segment index must be non-negative")
		}
	}

	out := &SpeakersOutcome{}

	build := func(attempt int) (kbdoc.Commit, error) {
		m, baseRev, exists, err := s.loadMeta(ctx, did)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		if !exists {
			return kbdoc.Commit{}, ErrNotFound
		}
		out.Revision = baseRev

		segs, err := s.loadSegments(ctx, did)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		if segs == nil {
			segs = []Segment{}
		}

		// Snapshot the original labels so Relabeled counts segments whose
		// projected speaker actually changed.
		orig := make([]Segment, len(segs))
		copy(orig, segs)

		relabeled := 0
		for _, edit := range req.Segments {
			if edit.Index >= len(segs) {
				return kbdoc.Commit{}, validationError(nil,
					"segment index %d out of range (0..%d)", edit.Index, len(segs)-1)
			}
			sg := &segs[edit.Index]
			sg.Speaker = edit.Speaker
			sg.SpeakerUnsure = edit.Unsure
		}
		for i := range segs {
			if segs[i].Speaker != orig[i].Speaker || segs[i].SpeakerUnsure != orig[i].SpeakerUnsure {
				relabeled++
			}
		}
		out.Relabeled = relabeled

		var docs []kbdoc.DocPart
		changed := relabeled > 0

		if len(names) > 0 {
			meetingPart, err := s.store.ReadPart(ctx, did, kbdoc.DocMeeting)
			if err != nil && !isNotFound(err) {
				return kbdoc.Commit{}, err
			}
			var meetingRaw []byte
			meetingTok := int64(0)
			if err == nil {
				meetingRaw = meetingPart.Content
				meetingTok = meetingPart.Revision
			}
			edited, err := renameMeetingSpeakers(meetingRaw, names)
			if err != nil {
				return kbdoc.Commit{}, err
			}
			out.RenamedNames = edited.Renamed
			changed = changed || edited.NameOps > 0
			docs = append(docs, kbdoc.DocPart{
				Kind:     kbdoc.DocMeeting,
				Content:  edited.Raw,
				Revision: meetingTok,
			})
		}

		if relabeled > 0 {
			segRaw, err := encodeSegments(segs)
			if err != nil {
				return kbdoc.Commit{}, err
			}
			docs = append(docs, kbdoc.DocPart{Kind: kbdoc.DocSegments, Content: segRaw})

			transcript := renderTranscriptAt(m, segs, s.zoneFor(m))
			docs = append(docs, kbdoc.DocPart{
				Kind:    kbdoc.DocTranscript,
				Content: []byte(transcript),
			})
		}

		if !changed {
			return kbdoc.Commit{}, errSpeakersNoop
		}

		return kbdoc.Commit{
			DomainID:     did,
			BaseRevision: baseRev,
			Docs:         docs,
		}, nil
	}

	receipt, _, err := s.commitWithRetry(ctx, req.IdempotencyKey, build)
	if err != nil {
		if errors.Is(err, errSpeakersNoop) {
			out.Changed = false
			return out, nil
		}
		return nil, err
	}
	out.Revision = receipt.Revision
	out.Changed = true
	return out, nil
}
