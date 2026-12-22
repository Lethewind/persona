package docwriter

import (
	"context"
	"errors"
	"sort"
	"strings"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	sdktextfmt "github.com/nwverse/persona/sdk/go/textfmt"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
)

// maxDayPositions / maxDayText mirror recordingwire.MaxRecordingSegments /
// MaxRecordingText (identical to the upload algorithm caps).
const (
	maxDayPositions = materialalgo.MaxUploadSegments
	maxDayText      = materialalgo.MaxUploadTextBytes
)

// AppendDay merges one all-day chunk into the day recording using positional
// deduplication. It mirrors AppendRecording: positions already held (the
// request prefix before From) are skipped, empty text consumes its position,
// new lines get their all-day N and the merged segments stay ordered by start
// then position. The commit is a single atomic meta/segments/transcript write
// under the record CAS.
func (s *Service) AppendDay(ctx context.Context, req AppendDayRequest) (*WriteOutcome, error) {
	did, err := domainID(req.ID)
	if err != nil {
		return nil, err
	}
	a := req.Append
	if err := materialalgo.CheckAppend(&a); err != nil {
		return nil, validationError(materialalgo.ErrBadUpload, "%s", err.Error())
	}

	out := &WriteOutcome{DomainID: did, Status: StatusStored}
	now := s.clock().UTC()

	build := func(attempt int) (kbdoc.Commit, error) {
		cur, baseRev, exists, err := s.loadMeta(ctx, did)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		if !exists {
			return kbdoc.Commit{}, ErrNotFound
		}
		if cur.Trimmed() {
			out.Status = StatusExpired
			out.Revision = baseRev
			out.Base = cur.Base
			out.Next = cur.Next
			out.Complete = cur.Complete
			out.Stopped = cur.Stopped()
			out.DayRecapDue = false
			out.Changed = false
			return kbdoc.Commit{}, errAppendExpired
		}
		if cur.Kind != KindDay {
			return kbdoc.Commit{}, ErrNotDay
		}
		if cur.Base != a.Base {
			return kbdoc.Commit{}, BaseChangedError{Base: cur.Base, Next: cur.Next}
		}
		if a.From == nil || *a.From > cur.Next {
			return kbdoc.Commit{}, SegmentsGapError{Next: cur.Next}
		}

		existing, err := s.loadSegments(ctx, did)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		// The append must never commit its own batch as the whole day: the
		// stored segment count must agree with meta.
		if len(existing) != cur.Segments {
			return kbdoc.Commit{}, errors.New("recording segments do not match meta count")
		}

		storedBytes := 0
		for _, sg := range existing {
			storedBytes += len(sg.Text)
		}

		dup := min(cur.Next-*a.From, len(a.Segments))
		fresh := a.Segments[dup:]
		add := make([]Segment, 0, len(fresh))
		size := 0
		for i, sg := range fresh {
			text := strings.TrimSpace(sg.Text)
			line := Segment{
				Start: sg.Start,
				End:   sg.End,
				Text:  text,
				N:     cur.Next + i + 1,
			}
			// The hub owns source and echo in an all-day recording.
			line.Source, line.Echo = "", false
			if text == "" {
				continue // its position is taken; it is left out of segments
			}
			size += len(text)
			add = append(add, line)
		}

		if cur.Next+len(fresh) > maxDayPositions || storedBytes+size > maxDayText {
			return kbdoc.Commit{}, DayFullError{Next: cur.Next}
		}

		m := *cur // carry every field forward
		// Optional scalar fields apply only to a request at or above the stored
		// business revision (the legacy `a.Revision >= r.Revision` gate).
		if a.Revision >= cur.Revision {
			if a.Duration != nil {
				m.Duration = *a.Duration
			}
			if !req.EndedAt.IsZero() {
				m.EndedAt = normalizeEnded(req.EndedAt)
			}
			if req.Title != nil {
				// Legacy oneLine: fold whitespace and clip to 200 runes with
				// the same ellipsis helper the upload title uses.
				m.Title = sdktextfmt.Clip(strings.Join(strings.Fields(*req.Title), " "), materialalgo.MaxOneLineRunes)
			}
			if a.Bookmarks != nil {
				bms := make([]Bookmark, len(*a.Bookmarks))
				for i, b := range *a.Bookmarks {
					bms[i] = Bookmark{At: b.At, Label: b.Label}
				}
				sort.SliceStable(bms, func(i, j int) bool { return bms[i].At < bms[j].At })
				m.Bookmarks = bms
			}
			if a.Coverage != nil {
				m.Coverage = mapCoverage(a.Coverage)
			}
			if req.Complete {
				m.Complete = true
			}
		}
		m.Revision = max(cur.Revision, a.Revision)
		m.Next = cur.Next + len(fresh)

		// Positional retry that changed nothing. The legacy path marshals the
		// meta before the scalar/revision/next apply and compares again right
		// after it, before any derived TextRev/Chars/Name/Updated bump; an
		// identical retry therefore writes nothing.
		if len(fresh) == 0 && metaEqual(cur, &m) {
			out.Revision = baseRev
			out.Base = m.Base
			out.Next = m.Next
			out.Complete = m.Complete
			out.Stopped = m.Stopped()
			out.DayRecapDue = false
			out.Changed = false
			return kbdoc.Commit{}, errAppendNoop
		}

		all := append(append([]Segment{}, existing...), add...)
		sortDaySegments(all)
		m.Segments = len(all)
		m.TextRev++
		for _, sg := range add {
			m.Chars += len([]rune(sg.Text))
		}
		// dayGuard keeps matching/summarization pinned to the latest revision.
		m.MatchedRev = m.Revision
		m.SummarizedRev = m.Revision
		if !m.Complete {
			m.RecapComplete = false
		}
		m.Name = recordingName(&m, s.zoneFor(&m))
		m.Updated = now

		metaRaw, err := encodeMeta(&m)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		segRaw, err := encodeSegments(all)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		transcript := renderTranscriptAt(&m, all, s.zoneFor(&m))

		out.Base = m.Base
		out.Next = m.Next
		out.Complete = m.Complete
		out.Stopped = m.Stopped()
		out.DayRecapDue = m.Complete

		return kbdoc.Commit{
			DomainID:     did,
			BaseRevision: baseRev,
			Docs: []kbdoc.DocPart{
				{Kind: kbdoc.DocMeta, Content: metaRaw},
				{Kind: kbdoc.DocSegments, Content: segRaw},
				{Kind: kbdoc.DocTranscript, Content: []byte(transcript)},
			},
		}, nil
	}

	receipt, replayed, err := s.commitWithRetry(ctx, req.IdempotencyKey, build)
	if err != nil {
		if errors.Is(err, errAppendNoop) || errors.Is(err, errAppendExpired) {
			return out, nil
		}
		return nil, err
	}
	out.Revision = receipt.Revision
	out.Created = false
	out.Changed = true
	out.Replayed = replayed || receipt.Unchanged
	return out, nil
}

// errAppendNoop is an internal signal that the positional append changed
// nothing and no commit is needed.
var errAppendNoop = errors.New("append stored nothing")

// errAppendExpired is an internal signal that the recording's transcript was
// trimmed by retention; AppendDay maps it to StatusExpired with nil error.
var errAppendExpired = errors.New("append recording transcript expired")

// sortDaySegments orders by start then position, matching SortDaySegments.
func sortDaySegments(segs []Segment) {
	sort.SliceStable(segs, func(i, j int) bool {
		if segs[i].Start != segs[j].Start {
			return segs[i].Start < segs[j].Start
		}
		return segs[i].N < segs[j].N
	})
}

// metaEqual reports whether two metas serialize identically through the
// writer's canonical encoding.
func metaEqual(a, b *Meta) bool {
	ra, err := encodeMeta(a)
	if err != nil {
		return false
	}
	rb, err := encodeMeta(b)
	if err != nil {
		return false
	}
	return string(ra) == string(rb)
}
