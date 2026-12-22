package roundbind

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// SupervisionStore is what the supervision ledgers keep in the database; a store without it keeps them in memory only.
type SupervisionStore interface {
	ListTodoSupervision(ctx context.Context) ([]db.TodoSupervisionRow, error)
	PutTodoSupervision(ctx context.Context, r db.TodoSupervisionRow) error
	ReviewTodo(ctx context.Context, id, reason string, accepted bool, at time.Time, ledger *db.TodoSupervisionRow, notice *db.FeedRow, expected db.TodoReviewGuard, guard func() error) (*db.TodoRow, bool, error)
	LinkTodoReviewer(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, via string, at time.Time) error
}

var _ SupervisionStore = (*db.DB)(nil)

// GatedSupervision is st with its writes (PutTodoSupervision, ReviewTodo, LinkTodoReviewer) through Write (nil: nil).
func (j *Judging) GatedSupervision(st SupervisionStore) SupervisionStore {
	if st == nil {
		return nil
	}
	return gatedSupervision{st, j}
}

type gatedSupervision struct {
	SupervisionStore
	j *Judging
}

func (g gatedSupervision) PutTodoSupervision(ctx context.Context, r db.TodoSupervisionRow) error {
	return g.j.Write(ctx, func(ctx context.Context) error { return g.SupervisionStore.PutTodoSupervision(ctx, r) })
}

func (g gatedSupervision) ReviewTodo(ctx context.Context, id, reason string, accepted bool, at time.Time, ledger *db.TodoSupervisionRow, notice *db.FeedRow, expected db.TodoReviewGuard, guard func() error) (row *db.TodoRow, ok bool, err error) {
	err = g.j.Write(ctx, func(ctx context.Context) (err error) {
		row, ok, err = g.SupervisionStore.ReviewTodo(ctx, id, reason, accepted, at, ledger, notice, expected, guard)
		return err
	})
	return row, ok, err
}

func (g gatedSupervision) LinkTodoReviewer(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, via string, at time.Time) error {
	return g.j.Write(ctx, func(ctx context.Context) error {
		return g.SupervisionStore.LinkTodoReviewer(ctx, todoID, machineID, sessionID, title, cwd, agent, via, at)
	})
}
