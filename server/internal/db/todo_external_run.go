package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const todoExternalRunIdentity = "todos_external_run_identity"

// ErrTodoExternalRunChanged means the stored binding no longer matches the expected run.
var (
	ErrTodoExternalRunChanged  = errors.New("the external-run binding changed before the update was recorded")
	ErrTodoExternalRunStale    = errors.New("a newer external-run update is already stored")
	ErrTodoExternalRunConflict = errors.New("the same external-run timestamp carries different fields")
	ErrTodoExternalRunTerminal = errors.New("the external run is terminal; use a new run_id for a later attempt")
)

// TodoExternalRunReview binds a review transition to its expected stored run.
type TodoExternalRunReview struct {
	Prior *assistantwire.TodoExternalRun
	Next  assistantwire.TodoExternalRun
}

// TodoExternalRunFollowUp inserts a durable delivery in the same transaction as the run update.
type TodoExternalRunFollowUp struct {
	SettingKey string
	Edit       func(json.RawMessage) (json.RawMessage, error)
}

func externalRunParam(run *assistantwire.TodoExternalRun) (any, error) {
	if run == nil {
		return nil, nil
	}
	return json.Marshal(run)
}

// SetTodoExternalRun replaces the to-do's generic run binding and moves updated_at to at.
func (d *DB) SetTodoExternalRun(ctx context.Context, id string, run assistantwire.TodoExternalRun, at time.Time) (*TodoRow, error) {
	raw, err := externalRunParam(&run)
	if err != nil {
		return nil, err
	}
	var out TodoRow
	err = d.pool.QueryRow(ctx, `UPDATE `+todosTable+` SET external_run = $2, updated_at = $3, state_revision = state_revision + 1 WHERE id = $1 RETURNING `+todoColumns,
		id, raw, at).Scan(todoDest(&out)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrTodoNotFound
	}
	if err != nil {
		return nil, todoExternalRunWriteError(err)
	}
	return &out, nil
}

// CompareAndSetTodoExternalRun records a terminal run and its optional follow-up.
func (d *DB) CompareAndSetTodoExternalRun(ctx context.Context, id string, run TodoExternalRunReview, at time.Time, wake *TodoExternalRunFollowUp) (row *TodoRow, err error) {
	err = d.Transaction(ctx, func(tx pgx.Tx) error {
		current, err := LockTodoTx(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := putTodoExternalRunReviewWithRevisionTx(ctx, tx, current, run, at, true); err != nil {
			return err
		}
		if wake != nil {
			if _, err := d.updateSettingTx(ctx, tx, wake.SettingKey, wake.Edit); err != nil {
				return err
			}
		}
		row, err = getTodo(ctx, tx, id, false)
		return err
	})
	if err != nil {
		return nil, err
	}
	return row, nil
}

// putTodoExternalRunReviewTx writes the run while PutTodoSupervision holds the to-do row lock.
func putTodoExternalRunReviewTx(ctx context.Context, tx pgx.Tx, current *TodoRow, run TodoExternalRunReview, at time.Time) error {
	return putTodoExternalRunReviewWithRevisionTx(ctx, tx, current, run, at, false)
}

func putTodoExternalRunReviewWithRevisionTx(ctx context.Context, tx pgx.Tx, current *TodoRow, run TodoExternalRunReview, at time.Time, bumpRevision bool) error {
	if current.DoneAt != nil {
		return ErrTodoCompleted
	}
	match := current.ExternalRun == nil && run.Prior == nil
	if current.ExternalRun != nil && run.Prior != nil {
		match = *current.ExternalRun == *run.Prior
	}
	if !match {
		return ErrTodoExternalRunChanged
	}
	raw, err := externalRunParam(&run.Next)
	if err != nil {
		return err
	}
	query := `UPDATE ` + todosTable + ` SET external_run = $2, updated_at = $3 WHERE id = $1`
	if bumpRevision {
		query = `UPDATE ` + todosTable + ` SET external_run = $2, updated_at = $3, state_revision = state_revision + 1 WHERE id = $1`
	}
	_, err = tx.Exec(ctx, query, current.ID, raw, at)
	return todoExternalRunWriteError(err)
}

func todoExternalRunWriteError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == todoExternalRunIdentity {
		return ErrTodoExternalRunLinked
	}
	return err
}

// ClearTodoExternalRun removes the binding. An open to-do moves updated_at to at; a closed one keeps its time.
func (d *DB) ClearTodoExternalRun(ctx context.Context, id string, at time.Time) (*TodoRow, error) {
	var out TodoRow
	err := d.pool.QueryRow(ctx, `UPDATE `+todosTable+`
		SET external_run = NULL,
		    updated_at = CASE WHEN done_at IS NULL THEN $2 ELSE updated_at END,
		    state_revision = state_revision + 1
		WHERE id = $1 RETURNING `+todoColumns, id, at).Scan(todoDest(&out)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrTodoNotFound
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}
