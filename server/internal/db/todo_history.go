package db

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"
)

// TodoDetail is the variable-sized part of a historical to-do. Keep raw
// ledgers until after Scan so a malformed document only affects its own row.
type TodoDetail struct {
	ID, Notes string
	Ledger    json.RawMessage
}

// TodoDetailsByID reads both documents from the same statement snapshot.
func (d *DB) TodoDetailsByID(ctx context.Context, ids []string) ([]TodoDetail, error) {
	return ReadTodoDetails(ctx, d.pool, ids)
}

// ReadTodoDetails lets a graph writer reuse its transaction for the batch,
// including when the transaction holds the pool's only connection.
func ReadTodoDetails(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, ids []string) ([]TodoDetail, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `SELECT t.id,t.notes,jsonb_strip_nulls(to_jsonb(s))
 FROM `+todosTable+` t LEFT JOIN todo_supervision s ON s.todo_id=t.id WHERE t.id=ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TodoDetail, 0, len(ids))
	for rows.Next() {
		var r TodoDetail
		if err := rows.Scan(&r.ID, &r.Notes, &r.Ledger); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// TodoSelection scopes the inventory reads of one manager request. An empty
// selection must stay empty, while legacy callers still see all rows.
type todoSelectionKey struct{}

type todoSelection struct {
	ids     []string
	headers bool
}

func WithTodoSelection(ctx context.Context, ids []string, headers bool) context.Context {
	if ids == nil {
		ids = []string{}
	}
	return context.WithValue(ctx, todoSelectionKey{}, todoSelection{ids, headers})
}

func selectedTodos(ctx context.Context) todoSelection {
	v, _ := ctx.Value(todoSelectionKey{}).(todoSelection)
	return v
}

func SelectedTodoIDs(ctx context.Context) []string { return selectedTodos(ctx).ids }

// Keep the optional filter hashable even when PostgreSQL switches a prepared
// inventory read to a generic plan. Scanning a page of IDs for every row adds
// up across all the tables read to assemble one task list.
const (
	selectedTodoFilter     = "$1::text[] IS NULL OR id IN (SELECT unnest($1::text[]))"
	selectedTodoLinkFilter = "$1::text[] IS NULL OR todo_id IN (SELECT unnest($1::text[]))"
)

type terminalHeadersKey struct{}

// WithTerminalHeaders opts a workspace inventory into the compact state projection.
// Other header reads still use the ordinary versioned state reader.
func WithTerminalHeaders(ctx context.Context) context.Context {
	return context.WithValue(ctx, terminalHeadersKey{}, true)
}

// TerminalHeaders reports whether ctx opted into the compact terminal state projection.
func TerminalHeaders(ctx context.Context) bool {
	v, _ := ctx.Value(terminalHeadersKey{}).(bool)
	return v
}

// TodoTerminalHeader is present only for legacy rows (both axes empty) and
// complete, idle terminal states. Partial axes need the full restore path.
type TodoTerminalHeader struct {
	Lifecycle, CloseReason, ExecutionState string
}

// Use the same per-axis legacy fence as scanTodoState. A metadata edit can
// advance state_revision without ever writing either state axis.
const terminalHeaderColumns = `,
	CASE WHEN t.state_legacy_basis->0 = basis.value->0 THEN COALESCE(t.lifecycle, '') ELSE '' END,
	COALESCE(t.close_reason, ''),
	CASE WHEN t.state_legacy_basis->1 = basis.value->1 THEN COALESCE(t.execution_state, '') ELSE '' END`

const terminalHeaderJoin = ` t LEFT JOIN (SELECT todo_id, state, round, reviews, waits FROM todo_supervision) s
	ON s.todo_id = t.id ` + todoStateLastReview + " " + todoStateBasisJoin
