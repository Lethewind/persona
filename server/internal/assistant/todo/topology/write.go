package topology

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Store exposes the manager's transaction boundary.
type Store interface {
	Transaction(context.Context, func(pgx.Tx) error) error
}

// Write keeps all mutations of one topology command in the same transaction.
type Write struct {
	tx       pgx.Tx
	at       time.Time
	personal db.PersonalTodoStore
}

// Personal makes Edit write through store, for a caller that knows the to-do it edits is personal. Nil changes nothing.
func (w Write) Personal(store db.PersonalTodoStore) Write {
	w.personal = store
	return w
}

func Transact(ctx context.Context, store Store, at time.Time, apply func(Write) error) error {
	return store.Transaction(ctx, func(tx pgx.Tx) error {
		return apply(Write{tx: tx, at: at.UTC().Truncate(time.Microsecond)})
	})
}

// TransactGraph serializes graph checks that can depend on disjoint pairs of rows.
func TransactGraph(ctx context.Context, store Store, at time.Time, apply func(Write) error) error {
	return Transact(ctx, store, at, func(w Write) error {
		if _, err := w.tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('assistant.todo_topology'))`); err != nil {
			return err
		}
		return apply(w)
	})
}

// Lock acquires todo rows before any dependent repository, blocker or supervision rows.
func (w Write) Lock(ctx context.Context, ids []string) (map[string]*db.TodoRow, error) {
	ids = slices.Clone(ids)
	slices.Sort(ids)
	rows := make(map[string]*db.TodoRow, len(ids))
	for _, id := range slices.Compact(ids) {
		if id == "" {
			continue
		}
		row, err := db.LockTodoTx(ctx, w.tx, id)
		if err != nil {
			return nil, err
		}
		rows[id] = row
	}
	return rows, nil
}

type Conflict struct{ cause error }

func NewConflict(err error) Conflict { return Conflict{cause: err} }
func (e Conflict) Error() string     { return e.cause.Error() }
func (e Conflict) Unwrap() error     { return e.cause }

var ErrChanged = NewConflict(i18n.Err("assistant-todos.topology_changed"))

// LockExpected verifies the fields read by a topology plan after acquiring the row locks.
func (w Write) LockExpected(ctx context.Context, expected []db.TodoRow) error {
	ids := make([]string, 0, len(expected))
	for _, row := range expected {
		ids = append(ids, row.ID)
	}
	rows, err := w.Lock(ctx, ids)
	if err != nil {
		return err
	}
	for _, cur := range expected {
		row := rows[cur.ID]
		if row.PartOf != cur.PartOf || !slices.Equal(row.After, cur.After) || !SameCompletion(*row, cur) ||
			row.Title != cur.Title || row.Notes != cur.Notes || row.DirectionID != cur.DirectionID ||
			row.Project != cur.Project || row.ItemType != cur.ItemType || row.Kind != cur.Kind ||
			row.Origin != cur.Origin || row.RequireAcceptedAfter != cur.RequireAcceptedAfter ||
			row.MergedInto != cur.MergedInto {
			return ErrChanged
		}
	}
	return nil
}

// SameCompletion compares the persisted completion and reopen facts used by an observation.
func SameCompletion(a, b db.TodoRow) bool {
	return a.DoneBy == b.DoneBy && a.StartError == b.StartError &&
		sameTime(a.DoneAt, b.DoneAt) && sameTime(a.ReopenedAt, b.ReopenedAt)
}

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Truncate(time.Microsecond).Equal(b.Truncate(time.Microsecond))
}

func (w Write) Create(ctx context.Context, row db.TodoRow, repositories *repository.CreateBindings) error {
	if repositories != nil {
		return repositorystore.CreateTodoWithRepositoriesTx(ctx, w.tx, row, *repositories)
	}
	return db.CreateTodoTx(ctx, w.tx, row)
}

func (w Write) Edit(ctx context.Context, id string, edit db.TodoEdit) (*db.TodoRow, error) {
	if w.personal != nil {
		return w.personal.EditPersonalTodoTx(ctx, w.tx, id, edit, w.at)
	}
	return db.EditTodoTx(ctx, w.tx, id, edit, w.at, statestore.Machine{})
}

func (w Write) Blockers(ctx context.Context, id string) ([]db.TodoBlockerRow, error) {
	return db.ListTodoBlockersTx(ctx, w.tx, id)
}

func (w Write) CloseMerged(ctx context.Context, source, target string) (*db.TodoRow, error) {
	return db.CloseMergedTodoTx(ctx, w.tx, source, target, w.at, statestore.Machine{})
}

func (w Write) Transfer(ctx context.Context, prior db.TodoSupervisionRow, lead, intent string) error {
	changed, err := db.TransferTodoSupervisionTx(ctx, w.tx, prior, lead, w.at, intent)
	if err == nil && !changed {
		err = ErrChanged
	}
	return err
}

func (w Write) RepoLinks(ctx context.Context, id string) (repository.TaskSet, error) {
	return repositorystore.ReadTodoRepositoriesTx(ctx, w.tx, id, nil)
}

func (w Write) ImportLinks(ctx context.Context, id string, links []repository.LinkInput) error {
	_, _, err := repositorystore.ImportTodoRepositoryLinkDetailsTx(ctx, w.tx, id, links, "explicit")
	return err
}

func (w Write) CopyDecisions(ctx context.Context, source, target string, newID func() string) error {
	rows, err := db.ListTodoDecisionsTx(ctx, w.tx, source)
	if err != nil {
		return err
	}
	for _, row := range rows {
		row.ID, row.TodoID = newID(), target
		row.SupersedesID, row.SupersededBy = "", ""
		if _, err := db.InsertTodoDecisionTx(ctx, w.tx, row); err != nil {
			return err
		}
	}
	return nil
}

func optional(row *db.TodoBlockerRow, err error) (*db.TodoBlockerRow, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return row, err
}

func (w Write) TodoDetailsByID(ctx context.Context, ids []string) ([]db.TodoDetail, error) {
	return db.ReadTodoDetails(ctx, w.tx, ids)
}

// Require matching bindings before treating a title match as a retry.
func CheckCreateRetry(ctx context.Context, list func(context.Context, string) ([]db.TodoBlockerRow, error), t, requested db.TodoRow, bindings *repository.CreateBindings, blockers []string) error {
	if requested.PartOf != "" && requested.PartOf != t.PartOf {
		return fmt.Errorf("to-do %s already exists with a different part_of", t.ID)
	}
	if bindings != nil {
		return fmt.Errorf("to-do %s already exists; associations were not changed: read todo_repositories_get and edit with todo_repositories_set", t.ID)
	}
	conflict := fmt.Errorf("to-do %s already exists with different prerequisites or PR blockers", t.ID)
	for _, dep := range requested.After {
		if !slices.Contains(t.After, dep) {
			return conflict
		}
	}
	if len(blockers) == 0 {
		return nil
	}
	rows, err := list(ctx, t.ID)
	if err != nil {
		return err
	}
	for _, ref := range blockers {
		if !slices.ContainsFunc(rows, func(row db.TodoBlockerRow) bool {
			return row.Kind == PRMerged && SameTarget(row.Kind, row.TargetRef, ref) &&
				row.State != db.TodoBlockerStateCancelled
		}) {
			return conflict
		}
	}
	return nil
}
