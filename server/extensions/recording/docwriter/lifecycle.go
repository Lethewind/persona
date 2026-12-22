package docwriter

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// renameRunes is the owner-title length cap (recording_title.go).
const renameRunes = 200

// Rename changes the owner-facing name. It writes Renamed/RenamedAt and
// recomputes meta.name with the legacy precedence; the upload title and all
// other fields are untouched. An empty title clears the rename (the name
// falls back to the title/model/date derivation).
func (s *Service) Rename(ctx context.Context, req RenameRequest) (*WriteOutcome, error) {
	did, err := domainID(req.ID)
	if err != nil {
		return nil, err
	}
	title := strings.TrimSpace(req.Title)
	if strings.ContainsAny(title, "\r\n") || utf8.RuneCountInString(title) > renameRunes {
		return nil, fmt.Errorf("%w: title must be one line of at most %d characters", ErrBadTitle, renameRunes)
	}

	out := &WriteOutcome{DomainID: did, Status: StatusStored}
	now := s.clock().UTC()

	build := func(attempt int) (kbdoc.Commit, error) {
		m, baseRev, exists, err := s.loadMeta(ctx, did)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		if !exists {
			return kbdoc.Commit{}, ErrNotFound
		}
		m.Renamed = title
		if title != "" {
			m.RenamedAt = now
		} else {
			m.RenamedAt = time.Time{}
		}
		m.Name = recordingName(m, s.zoneFor(m))
		m.Updated = now

		raw, err := encodeMeta(m)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		out.Revision = baseRev
		out.Stopped = m.Stopped()
		return kbdoc.Commit{
			DomainID:     did,
			BaseRevision: baseRev,
			Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: raw}},
		}, nil
	}

	receipt, replayed, err := s.commitWithRetry(ctx, req.IdempotencyKey, build)
	if err != nil {
		return nil, err
	}
	out.Revision = receipt.Revision
	out.Changed = true
	out.Replayed = replayed || receipt.Unchanged
	return out, nil
}

// errStopAlreadyClosed is an internal signal that the record is already
// complete/ended/stopped; Stop returns the current state without writing.
var errStopAlreadyClosed = errors.New("recording already closed")

// Stop hub-closes a meeting: it becomes complete with its held duration, its
// end derived from start+duration and StoppedAt set to the stop instant. A
// record that is already closed is returned unchanged (Changed=false). The
// transcription/minutes orchestration that follows is C3b/C4a; this writer
// only converges the document.
func (s *Service) Stop(ctx context.Context, req StopRequest) (*WriteOutcome, error) {
	did, err := domainID(req.ID)
	if err != nil {
		return nil, err
	}
	at := req.At
	if at.IsZero() {
		at = s.clock()
	}
	at = at.UTC()

	out := &WriteOutcome{DomainID: did, Status: StatusStored}

	build := func(attempt int) (kbdoc.Commit, error) {
		m, baseRev, exists, err := s.loadMeta(ctx, did)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		if !exists {
			return kbdoc.Commit{}, ErrNotFound
		}
		if !(m.Kind == KindMeeting || m.MinutesAsked) {
			return kbdoc.Commit{}, ErrNotMeeting
		}
		if m.Trimmed() {
			return kbdoc.Commit{}, ErrTranscriptExpired
		}
		if m.Complete || !m.EndedAt.IsZero() || m.Stopped() {
			out.Revision = baseRev
			out.Changed = false
			out.Complete = m.Complete
			out.Stopped = m.Stopped()
			out.MinutesDue = false
			return kbdoc.Commit{}, errStopAlreadyClosed
		}

		dur := m.Duration
		end := m.StartedAt.Add(durationSeconds(dur)).UTC()
		m.Complete = true
		m.Duration = dur
		m.EndedAt = end
		m.StoppedAt = at
		m.Updated = at

		raw, err := encodeMeta(m)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		out.Stopped = true
		out.Complete = true
		out.MinutesDue = true
		return kbdoc.Commit{
			DomainID:     did,
			BaseRevision: baseRev,
			Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: raw}},
		}, nil
	}

	receipt, replayed, err := s.commitWithRetry(ctx, req.IdempotencyKey, build)
	if err != nil {
		if errors.Is(err, errStopAlreadyClosed) {
			return out, nil
		}
		return nil, err
	}
	out.Revision = receipt.Revision
	out.Changed = true
	out.Replayed = replayed || receipt.Unchanged
	return out, nil
}

// durationSeconds converts a float seconds duration to a time.Duration.
func durationSeconds(sec float64) time.Duration {
	return time.Duration(sec * float64(time.Second))
}
