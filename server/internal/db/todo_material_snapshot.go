package db

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db/settingmap"
)

// TodoMaterialSnapshot is one coherent repeatable-read view of the todo, complete decision
// ledger, blocker graph, external freshness signals and persisted PR-stage observations.
// It is read-only; callers must not use it for a subsequent write guard.
type TodoMaterialSnapshot struct {
	Todo             *TodoRow
	Decisions        []TodoDecisionRow
	Blockers         []TodoBlockerRow
	FreshnessSignals []TodoFreshnessSignal
	Stage            json.RawMessage
}

// MaterialHash hashes the todo, decision and blocker material in this snapshot.
func (s *TodoMaterialSnapshot) MaterialHash() string {
	if s == nil || s.Todo == nil {
		return ""
	}
	return TodoVisualMaterialHashWithBlockers(TodoMaterialHash(s.Todo), s.Decisions, s.Blockers)
}

// TodoMaterialSnapshot reads all visual material and external observations from one
// repeatable-read transaction so an Agent's token and the facts shown with it cannot
// straddle a concurrent edit.
func (d *DB) TodoMaterialSnapshot(ctx context.Context, todoID string) (*TodoMaterialSnapshot, error) {
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	row, err := getTodo(ctx, tx, todoID, false)
	if err != nil {
		return nil, err
	}
	decisions, err := listTodoDecisions(ctx, tx, todoID, true)
	if err != nil {
		return nil, err
	}
	blockers, err := listTodoBlockersByTodo(ctx, tx, todoID, false)
	if err != nil {
		return nil, err
	}
	signals, err := listTodoFreshnessSignals(ctx, tx, todoID, 20)
	if err != nil {
		return nil, err
	}
	var stage json.RawMessage
	err = tx.QueryRow(ctx, `SELECT COALESCE(`+settingmap.Entry("$2::text")+`, '{}'::jsonb) FROM `+d.settingsTable()+` WHERE key=$1`,
		TodoStagesKey, todoID).Scan(&stage)
	if errors.Is(err, pgx.ErrNoRows) {
		stage = json.RawMessage(`{}`)
	} else if err != nil {
		return nil, err
	}
	return &TodoMaterialSnapshot{Todo: row, Decisions: decisions, Blockers: blockers,
		FreshnessSignals: signals, Stage: stage}, nil
}
