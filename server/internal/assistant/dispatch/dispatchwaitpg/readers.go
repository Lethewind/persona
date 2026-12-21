package dispatchwaitpg

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchwait"
	"github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchwaitwire"
)

// BackgroundTaskReader is the trusted reader for kind=background_task. The condition reference is
// the supervised job / background task id. It reads the authoritative manager table
// supervised_jobs; a missing or unreadable task is an observation fault (the wait stays open),
// never a satisfied condition.
type BackgroundTaskReader struct {
	db TxRunner
}

// NewBackgroundTaskReader binds the real supervised-jobs table.
func NewBackgroundTaskReader(db TxRunner) *BackgroundTaskReader {
	return &BackgroundTaskReader{db: db}
}

// Read reads one supervised job state. Its result type is the contract shape, which is identical
// to dispatchwait.Observation via alias.
func (r *BackgroundTaskReader) Read(ctx context.Context, cond dispatchwaitwire.Condition, _ string) (dispatchwaitwire.Observation, error) {
	var (
		state       string
		cursor      string
		completedAt *time.Time
	)
	err := r.db.Transaction(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx,
			`SELECT observed_state, last_cursor, completed_notified_at
			 FROM supervised_jobs WHERE id=$1`, cond.Reference).
			Scan(&state, &cursor, &completedAt)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return dispatchwaitwire.Observation{}, dispatchwait.ErrObservationUnavailable
	}
	if err != nil {
		return dispatchwaitwire.Observation{}, err
	}
	return dispatchwaitwire.Observation{
		Condition: cond,
		Cursor:    cursor,
		Value:     state,
		ReadAt:    time.Now().UTC(),
	}, nil
}

// FuncReader adapts a trusted hub-owned source (PR/CI/deploy/batch) to the reader shape without
// forcing this adapter package to import the GitHub/deploy clients. The hub assembly supplies the
// closure bound to its authenticated, permission-checked reader.
type FuncReader func(ctx context.Context, cond dispatchwaitwire.Condition, cursor string) (dispatchwaitwire.Observation, error)

// Read invokes the closure.
func (f FuncReader) Read(ctx context.Context, cond dispatchwaitwire.Condition, cursor string) (dispatchwaitwire.Observation, error) {
	if f == nil {
		return dispatchwaitwire.Observation{}, dispatchwait.ErrObservationUnavailable
	}
	return f(ctx, cond, cursor)
}
