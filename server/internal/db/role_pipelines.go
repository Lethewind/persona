package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// TodoRolePipelineRow is a to-do's saved multi-role stage pipeline (docs/assistant/collaboration-roles.md "Collaboration roles").
// Pipeline is the manager's own JSON document; Revision is the compare-and-set counter every write advances.
type TodoRolePipelineRow struct {
	TodoID    string          `json:"todo_id"`
	Pipeline  json.RawMessage `json:"pipeline"`
	Revision  int64           `json:"revision"`
	UpdatedAt time.Time       `json:"updated_at"`
}

var ErrTodoRolePipelineNotFound = errors.New("to-do role pipeline not found")
var ErrTodoRolePipelineConflict = errors.New("to-do role pipeline changed")

// TodoRolePipeline reads one to-do's pipeline; ErrTodoRolePipelineNotFound when it has none.
func (d *DB) TodoRolePipeline(ctx context.Context, todoID string) (*TodoRolePipelineRow, error) {
	var row TodoRolePipelineRow
	var raw []byte
	err := d.pool.QueryRow(ctx,
		`SELECT todo_id, pipeline, revision, updated_at FROM todo_role_pipelines WHERE todo_id = $1`, todoID).
		Scan(&row.TodoID, &raw, &row.Revision, &row.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrTodoRolePipelineNotFound
	}
	if err != nil {
		return nil, err
	}
	row.Pipeline = raw
	return &row, nil
}

// TodoRolePipelines reads several to-dos' pipelines in one query. Missing ids are left out; the caller keys the
// result by TodoID. It is the list projection's batch read (never one query per row).
func (d *DB) TodoRolePipelines(ctx context.Context, todoIDs []string) ([]*TodoRolePipelineRow, error) {
	if len(todoIDs) == 0 {
		return nil, nil
	}
	rows, err := d.pool.Query(ctx,
		`SELECT todo_id, pipeline, revision, updated_at FROM todo_role_pipelines WHERE todo_id = ANY($1::text[])`, todoIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*TodoRolePipelineRow, 0, len(todoIDs))
	for rows.Next() {
		var row TodoRolePipelineRow
		var raw []byte
		if err := rows.Scan(&row.TodoID, &raw, &row.Revision, &row.UpdatedAt); err != nil {
			return nil, err
		}
		row.Pipeline = raw
		out = append(out, &row)
	}
	return out, rows.Err()
}

// PutTodoRolePipeline writes the pipeline when it is still at expectedRevision (0: no row yet). It returns the stored
// row; ErrTodoRolePipelineConflict when another writer got there first, so a caller can read and decide again.
func (d *DB) PutTodoRolePipeline(ctx context.Context, todoID string, pipeline json.RawMessage, expectedRevision int64, at time.Time) (*TodoRolePipelineRow, error) {
	if expectedRevision == 0 {
		var revision int64
		var storedAt time.Time
		err := d.pool.QueryRow(ctx,
			`INSERT INTO todo_role_pipelines (todo_id, pipeline, revision, updated_at) VALUES ($1, $2, 1, $3)
			 ON CONFLICT (todo_id) DO NOTHING
			 RETURNING revision, updated_at`, todoID, []byte(pipeline), at).Scan(&revision, &storedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrTodoRolePipelineConflict
		}
		if err != nil {
			return nil, err
		}
		return &TodoRolePipelineRow{TodoID: todoID, Pipeline: pipeline, Revision: revision, UpdatedAt: storedAt}, nil
	}
	var revision int64
	var storedAt time.Time
	err := d.pool.QueryRow(ctx,
		`UPDATE todo_role_pipelines SET pipeline = $2, revision = revision + 1, updated_at = $3
		 WHERE todo_id = $1 AND revision = $4
		 RETURNING revision, updated_at`, todoID, []byte(pipeline), at, expectedRevision).Scan(&revision, &storedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrTodoRolePipelineConflict
	}
	if err != nil {
		return nil, err
	}
	return &TodoRolePipelineRow{TodoID: todoID, Pipeline: pipeline, Revision: revision, UpdatedAt: storedAt}, nil
}

// TodoRolePipelineWrite is a pipeline compare-and-set carried by a supervision or review transaction guard, so the
// task ledger and collaboration pipeline commit together. A revision alone guards a ledger write without
// rewriting an already accepted receipt.
type TodoRolePipelineWrite struct {
	Pipeline         json.RawMessage
	ExpectedRevision int64
	At               time.Time
}

func putTodoRolePipelineTx(ctx context.Context, tx pgx.Tx, todoID string, w *TodoRolePipelineWrite) error {
	if w == nil || len(w.Pipeline) == 0 && w.ExpectedRevision == 0 {
		return nil
	}
	if len(w.Pipeline) == 0 {
		var revision int64
		err := tx.QueryRow(ctx, `SELECT revision FROM todo_role_pipelines WHERE todo_id = $1 FOR SHARE`, todoID).Scan(&revision)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && revision != w.ExpectedRevision {
			return ErrTodoRolePipelineConflict
		}
		return err
	}
	if w.ExpectedRevision == 0 {
		tag, err := tx.Exec(ctx,
			`INSERT INTO todo_role_pipelines (todo_id, pipeline, revision, updated_at) VALUES ($1, $2, 1, $3)
			 ON CONFLICT (todo_id) DO NOTHING`, todoID, []byte(w.Pipeline), w.At)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrTodoRolePipelineConflict
		}
		return nil
	}
	tag, err := tx.Exec(ctx,
		`UPDATE todo_role_pipelines SET pipeline = $2, revision = revision + 1, updated_at = $3
		 WHERE todo_id = $1 AND revision = $4`, todoID, []byte(w.Pipeline), w.At, w.ExpectedRevision)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrTodoRolePipelineConflict
	}
	return nil
}

// DeleteTodoRolePipeline removes a to-do's pipeline with the to-do; a missing row is not an error.
func (d *DB) DeleteTodoRolePipeline(ctx context.Context, todoID string) error {
	_, err := d.pool.Exec(ctx, `DELETE FROM todo_role_pipelines WHERE todo_id = $1`, todoID)
	return err
}

// PersonalRolePipelineIDs restores only the connector turns that still need
// polling. A manager never replays a send after losing its result.
func (d *DB) PersonalRolePipelineIDs(ctx context.Context) ([]string, error) {
	rows, err := d.pool.Query(ctx, `SELECT todo_id FROM todo_role_pipelines
  WHERE pipeline->'personal_turn'->>'id' <> '' AND pipeline->>'state' IN ('running','rework')`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
