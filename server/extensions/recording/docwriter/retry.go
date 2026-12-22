package docwriter

import (
	"context"
	"errors"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// DefaultCASAttempts is the bounded number of read-modify-write attempts a
// document or book operation makes before surfacing ErrConflictExhausted. The
// first attempt plus two re-read/recompute retries (the brief's "at most 3").
const DefaultCASAttempts = 3

// commitPlan builds the commit for one attempt. It re-reads current state when
// the previous attempt lost a base CAS race.
type commitPlan func(attempt int) (kbdoc.Commit, error)

// commitWithRetry runs one commit plan through the Store.
//
// Recovery has two distinct cases:
//
//   - A base CAS conflict means a newer revision is durable: the plan is run
//     again (it re-reads and recomputes) and a fresh commit is sent.
//   - An unavailable/transient failure (including a response lost after the
//     commit became durable) resends the exact same commit. Its
//     IdempotencyKey makes the Store replay the original receipt, so the write
//     never lands twice.
//
// There is no sleep and no backoff. retried reports that a resend happened
// after a transient failure (the outcome is an idempotent replay).
func (s *Service) commitWithRetry(ctx context.Context, key string, plan commitPlan) (receipt kbdoc.CommitReceipt, retried bool, err error) {
	var (
		commit   kbdoc.Commit
		lastErr  error
		replayed bool
	)
	for attempt := 1; attempt <= s.casAttempts; attempt++ {
		if attempt == 1 || isCASConflict(lastErr) {
			commit, err = plan(attempt)
			if err != nil {
				return kbdoc.CommitReceipt{}, false, err
			}
			if key != "" && commit.IdempotencyKey == "" {
				commit.IdempotencyKey = key
			}
		}
		receipt, err = s.store.Commit(ctx, commit)
		if err == nil {
			return receipt, replayed, nil
		}
		lastErr = err
		if conflictField(err) == "idempotency_key" {
			return kbdoc.CommitReceipt{}, false, fmtIdempotencyConflict(err)
		}
		if ctx.Err() != nil {
			return kbdoc.CommitReceipt{}, false, ctx.Err()
		}
		switch {
		case isCASConflict(err):
			// Re-plan on the next iteration against the newest revision.
			replayed = false
		case kbdoc.ErrorCodeOf(err) == kbdoc.CodeUnavailable:
			// Resend the identical commit; the key replays it if it landed.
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

// updateBookWithRetry reads the current book, applies mutate to its decoded
// state and CAS-replaces it. mutate returns the canonical book JSON to write
// (or skip=true to leave the book untouched). On a book revision conflict it
// re-reads and re-applies. The loop is bounded exactly like commitWithRetry.
func (s *Service) updateBookWithRetry(
	ctx context.Context,
	id kbdoc.DomainID,
	book kbdoc.BookName,
	mutate func(current kbdoc.BookPatch) (data []byte, skip bool, err error),
) (kbdoc.BookPatch, int64, error) {
	var lastErr error
	for attempt := 1; attempt <= s.casAttempts; attempt++ {
		current, err := s.store.ReadBook(ctx, id, book)
		if err != nil {
			// A missing book is the empty-book starting state (CAS revision 0);
			// a missing domain still fails at UpdateBook/PutAsset.
			if isNotFound(err) && attempt == 1 {
				current = kbdoc.BookPatch{Book: book, Revision: 0}
			} else {
				return kbdoc.BookPatch{}, 0, err
			}
		}
		data, skip, err := mutate(current)
		if err != nil {
			return kbdoc.BookPatch{}, 0, err
		}
		if skip {
			return current, current.Revision, nil
		}
		rev, err := s.store.UpdateBook(ctx, id, kbdoc.BookPatch{Book: book, Revision: current.Revision, Data: data})
		if err == nil {
			return kbdoc.BookPatch{Book: book, Revision: rev, Data: data}, rev, nil
		}
		lastErr = err
		if kbdoc.ErrorCodeOf(err) != kbdoc.CodeConflict || conflictField(err) == "idempotency_key" {
			return kbdoc.BookPatch{}, 0, err
		}
		if ctx.Err() != nil {
			return kbdoc.BookPatch{}, 0, ctx.Err()
		}
	}
	return kbdoc.BookPatch{}, 0, errors.Join(ErrConflictExhausted, lastErr)
}

func fmtIdempotencyConflict(err error) error {
	return errors.Join(ErrIdempotencyConflict, err)
}
