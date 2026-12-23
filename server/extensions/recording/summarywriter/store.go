package summarywriter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/kbport"
)

// isRecordingDeleted recognizes the host's explicit tombstone classification.
// Summary reads must not fold it into exists=false and plan a create.
func isRecordingDeleted(err error) bool {
	ae := kbport.AsError(err)
	return ae != nil && ae.Deleted()
}

// loadMeta reads meta.json and its record revision. A missing domain is
// exists=false with a zero meta; a domain without a meta part is exists=true.
func (s *Service) loadMeta(ctx context.Context, id kbdoc.DomainID) (*Meta, int64, bool, error) {
	snap, err := s.store.ReadSnapshot(ctx, id, kbdoc.DocMeta)
	if err != nil {
		if isRecordingDeleted(err) {
			return nil, 0, false, err
		}
		if isNotFound(err) {
			return &Meta{}, 0, false, nil
		}
		return nil, 0, false, err
	}
	m := &Meta{}
	for _, p := range snap.Parts {
		if p.Kind == kbdoc.DocMeta && len(p.Content) > 0 {
			if err := json.Unmarshal(p.Content, m); err != nil {
				return nil, 0, true, err
			}
		}
	}
	return m, snap.Revision, true, nil
}

// loadPart reads one whole part; a missing part returns nil, nil.
func (s *Service) loadPart(ctx context.Context, id kbdoc.DomainID, kind kbdoc.DocKind) ([]byte, error) {
	part, err := s.store.ReadPart(ctx, id, kind)
	if err != nil {
		if isRecordingDeleted(err) {
			return nil, err
		}
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return part.Content, nil
}

func encodeMeta(m *Meta) ([]byte, error) {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

func encodeDoc(v any) ([]byte, error) {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

// commitPlan builds one commit attempt.
type commitPlan func(attempt int) (kbdoc.Commit, error)

// commitWithRetry runs a plan with bounded CAS retries. A non-empty idempotency
// key is attached to every attempt; unavailable failures resend the identical
// commit and CAS conflicts re-plan against the newest revision. No sleep.
func (s *Service) commitWithRetry(ctx context.Context, key string, plan commitPlan) (kbdoc.CommitReceipt, bool, error) {
	var (
		commit   kbdoc.Commit
		lastErr  error
		replayed bool
	)
	for attempt := 1; attempt <= s.casAttempts; attempt++ {
		if attempt == 1 || isCASConflict(lastErr) {
			c, err := plan(attempt)
			if err != nil {
				return kbdoc.CommitReceipt{}, false, err
			}
			commit = c
			if key != "" && commit.IdempotencyKey == "" {
				commit.IdempotencyKey = key
			}
		}
		receipt, err := s.store.Commit(ctx, commit)
		if err == nil {
			return receipt, replayed, nil
		}
		lastErr = err
		if conflictField(err) == "idempotency_key" {
			return kbdoc.CommitReceipt{}, false, fmt.Errorf("%w: %v", ErrIdempotencyConflict, err)
		}
		if ctx.Err() != nil {
			return kbdoc.CommitReceipt{}, false, ctx.Err()
		}
		switch {
		case isCASConflict(err):
		case kbdoc.ErrorCodeOf(err) == kbdoc.CodeUnavailable:
			replayed = true
		default:
			return kbdoc.CommitReceipt{}, replayed, err
		}
	}
	if isCASConflict(lastErr) {
		return kbdoc.CommitReceipt{}, replayed, errors.Join(ErrConflictExhausted, lastErr)
	}
	return kbdoc.CommitReceipt{}, replayed, lastErr
}

// commit runs a plan with CAS retries and returns only the receipt/error. An
// empty key gets a process-local unique idempotency key so a lost-response
// resend replays the original receipt instead of writing twice.
func (s *Service) commit(ctx context.Context, key string, plan commitPlan) (kbdoc.CommitReceipt, error) {
	if key == "" {
		key = fmt.Sprintf("sw-%d", s.keySeq.Add(1))
	}
	r, _, err := s.commitWithRetry(ctx, key, plan)
	return r, err
}

// ErrIdempotencyConflict reports a key reused with a different request.
var ErrIdempotencyConflict = errors.New("idempotency key reused with a different request")

func conflictField(err error) string {
	var ke *kbdoc.Error
	if errors.As(err, &ke) && ke.Code == kbdoc.CodeConflict {
		return ke.Field
	}
	return ""
}

func isCASConflict(err error) bool {
	return kbdoc.ErrorCodeOf(err) == kbdoc.CodeConflict && conflictField(err) != "idempotency_key"
}

func isNotFound(err error) bool {
	return !isRecordingDeleted(err) && kbdoc.ErrorCodeOf(err) == kbdoc.CodeNotFound
}

// domainID validates a logical id.
func domainID[T ~string](id T) (kbdoc.DomainID, error) {
	did := kbdoc.DomainID(id)
	if err := kbdoc.ValidateDomainID(did); err != nil {
		return "", fmt.Errorf("%w: invalid recording id: %s", ErrInvalidRequest, err.Error())
	}
	return did, nil
}

// weekdayZH maps a Go weekday to the Chinese label the prompts use.
var weekdayZH = [...]string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}

// languagePromptName maps a stored language code to the prompt's language name.
func languagePromptName(code string) string {
	switch {
	case strings.HasPrefix(strings.ToLower(code), "en"):
		return "English"
	case strings.HasPrefix(strings.ToLower(code), "ja"):
		return "日本語"
	default:
		return "" // Chinese by default
	}
}
