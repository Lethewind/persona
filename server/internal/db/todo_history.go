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
 FROM todos t LEFT JOIN todo_supervision s ON s.todo_id=t.id WHERE t.id=ANY($1)`, ids)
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
