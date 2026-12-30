package records

import (
	"context"

	"github.com/nwverse/persona/server/internal/db"
)

type supervisionTodos interface {
	ListTodos(context.Context) ([]db.TodoRow, error)
}

// SupervisionRevision reads after the ledger transaction and before the book lock.
// Zero keeps the current revision if the committed row cannot be read.
func SupervisionRevision(ctx context.Context, store supervisionTodos, id string) *int64 {
	var revision int64
	if reader, ok := store.(TodoStateReader); ok {
		if states, err := reader.ListTodoStates(ctx, []string{id}); err == nil {
			revision = states[id].StateRevision()
		}
		return &revision
	}
	// Older stores supply the inventory used when loading the book.
	if rows, err := store.ListTodos(ctx); err == nil {
		for _, row := range rows {
			if row.ID == id {
				revision = row.StateRevision
				break
			}
		}
	}
	return &revision
}
