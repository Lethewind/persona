package traytell

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// ErrHistory mirrors the manager's plan-history unavailable error.
var ErrHistory = errors.New("task plan execution history is unavailable")

// HistoryStore is the legacy full-history read contract retained by test and alternate stores.
type HistoryStore interface {
	TaskPlansMadeSince(context.Context, time.Time) ([]db.TaskPlanRow, error)
}

// Rows reads bounded history from a capable store and falls back to the legacy interface otherwise.
// A legacy window read must not prefilter by creation time: the caller's activity window can retain recently updated old plans.
func Rows(ctx context.Context, store any, since time.Time, limit int) ([]db.TaskPlanRow, error) {
	history, ok := store.(HistoryStore)
	if !ok {
		return nil, ErrHistory
	}
	if limit > 0 {
		if windowed, ok := store.(interface {
			TaskPlansMadeSinceWindow(context.Context, time.Time, int) ([]db.TaskPlanRow, error)
		}); ok {
			return windowed.TaskPlansMadeSinceWindow(ctx, since, limit)
		}
		return history.TaskPlansMadeSince(ctx, time.Time{})
	}
	return history.TaskPlansMadeSince(ctx, since)
}
