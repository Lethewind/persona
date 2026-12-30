package records

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/db"
)

type linkInventory interface {
	ListTodos(context.Context) ([]db.TodoRow, error)
}

type planLinkReader interface {
	GetTodo(context.Context, string) (*db.TodoRow, error)
}

// LinkRevisions reads both sides of the committed move outside the book lock.
// Database stores read the affected rows together. A plan writer may only
// expose individual reads, while inventory stores can omit individual reads.
func LinkRevisions(ctx context.Context, store platform.Store, ids []string) map[string]int64 {
	revisions := make(map[string]int64, len(ids))
	switch reader := store.(type) {
	case TodoStateReader:
		states, err := reader.ListTodoStates(ctx, ids)
		if err != nil {
			return nil
		}
		for id, state := range states {
			revisions[id] = state.StateRevision()
		}
	case linkInventory:
		rows, err := reader.ListTodos(ctx)
		if err != nil {
			return nil
		}
		wanted := make(map[string]bool, len(ids))
		for _, id := range ids {
			wanted[id] = true
		}
		for _, row := range rows {
			if wanted[row.ID] {
				revisions[row.ID] = row.StateRevision
			}
		}
	case planLinkReader:
		for _, id := range ids {
			if _, done := revisions[id]; done || id == "" {
				continue
			}
			if row, err := reader.GetTodo(ctx, id); err == nil && row != nil {
				revisions[id] = row.StateRevision
			}
		}
	}
	return revisions
}
