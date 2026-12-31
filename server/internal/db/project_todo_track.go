package db

// Version tracking of integration to-dos. An instance row keeps a digest of its to-do's tracked fields (title, notes,
// done_at, start_error, project, part_of, after_ids). Every integration transaction that reads a version or content
// first locks the to-do row, then calls syncTrackedTx, which compares and, in the same transaction, moves the revision
// and appends the event for whatever changed since: no writer of todos has to cooperate, so a direct SQL write or one by
// an older program is found too. This program's own writers in this package (an edit, a state write, an automatic title)
// call trackTodoWriteTx, and deletes closeTrackedTodoTx, in their transaction, which only makes the record timely and a
// held catch-up claim binding on them. One does not: topology.Write.ProjectAfter, which rewrites after_ids for a relation
// command. Under a held claim it is not refused on the spot; like a direct write it is found by the next open, approval
// or release. What is lost for a writer that does not: several changes count as one, a change undone before the next look is
// not seen, and a delete leaves no evidence of what was deleted.
//
// Lock order: to-do rows (id order) -> their instance rows (id order) -> mappings -> scope -> the rest.

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// trackedDigest is the digest of row t of todos, computed by Postgres from the stored row (a timestamp without zone
// prints the same in every session). It covers the notes, so it stays in project_todo_instances: no export, event,
// audit row or log carries it, and closing an instance clears it.
const trackedDigest = `encode(sha256(convert_to(jsonb_build_array(t.title, t.notes, t.done_at AT TIME ZONE 'UTC', t.start_error,
	t.project, t.part_of, t.after_ids)::text, 'UTF8')), 'hex')`

// What a closed event's deleted_via says. Only deletedHere comes with evidence (title_snapshot and the rest).
const (
	deletedHere     = "todos_delete"   // DeleteTodo
	deletedUnseen   = "found_missing"  // the to-do row was gone
	deletedReplaced = "found_replaced" // another row was made with the id
)

// syncTrackedTx brings the live instances of the to-dos ids up to their rows as they are now and returns the scopes of
// those that moved (none is the usual answer, and then nothing is written). A row that is gone, or was made again with
// the same id, closes its instance for good, without evidence. The caller holds the to-do rows (FOR SHARE at least).
func syncTrackedTx(ctx context.Context, tx pgx.Tx, ids []string) ([]string, error) {
	rows, err := tx.Query(ctx, `WITH drift AS (
			SELECT i.todo_id, i.tracked_project AS was, t.created_at IS DISTINCT FROM i.todo_created_at AS gone,
				t.id IS NOT NULL AS present, t.project, `+trackedDigest+` AS digest
			FROM project_todo_instances i LEFT JOIN `+todosTable+` t ON t.id = i.todo_id
			WHERE i.todo_id = ANY($1) AND NOT i.closed AND (t.created_at IS DISTINCT FROM i.todo_created_at
				OR `+trackedDigest+` IS DISTINCT FROM i.tracked_digest)
			ORDER BY i.todo_id FOR UPDATE OF i
		), moved AS (
			UPDATE project_todo_instances i SET closed = d.gone, revision = i.revision + CASE WHEN d.gone THEN 0 ELSE 1 END,
				tracked_digest = CASE WHEN d.gone THEN NULL ELSE d.digest END,
				tracked_project = CASE WHEN d.gone THEN i.tracked_project ELSE d.project END
			FROM drift d WHERE i.todo_id = d.todo_id
			RETURNING i.instance_id, i.todo_id, i.scope_id, i.revision, i.tracked_project, d.was, d.gone, d.present
		)
		INSERT INTO todo_instance_events (instance_id, todo_id, scope_id, kind, revision, project, last_revision, deleted_via)
		SELECT instance_id, todo_id, scope_id, CASE WHEN gone THEN 'closed' WHEN tracked_project <> was THEN 'moved' ELSE 'revised' END,
			revision, tracked_project, CASE WHEN gone THEN revision END, CASE WHEN gone AND present THEN $3 WHEN gone THEN $2 END
		FROM moved ORDER BY todo_id RETURNING scope_id`, ids, deletedUnseen, deletedReplaced)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// lockTodosTx locks the to-do rows ids FOR SHARE in the given (id) order and syncs their instances.
// The locks go out in one batch, a statement a row: that keeps their order.
func lockTodosTx(ctx context.Context, tx pgx.Tx, ids []string) error {
	b := &pgx.Batch{}
	for _, id := range ids {
		b.Queue(`SELECT 1 FROM `+todosTable+` WHERE id = $1 FOR SHARE`, id)
	}
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return err
	}
	_, err := syncTrackedTx(ctx, tx, ids)
	return err
}

// lockSyncedTodo is lockTodoShare with the instance synced: what is read after it is current until the commit.
func lockSyncedTodo(ctx context.Context, tx pgx.Tx, id string) (*TodoRow, error) {
	row, err := lockTodoShare(ctx, tx, id)
	if err != nil || id == "" {
		return row, err
	}
	_, err = syncTrackedTx(ctx, tx, []string{id})
	return row, err
}

// syncProjectTodos records in a transaction of its own what changed in the to-dos ids (before a read-only snapshot, or
// after a business transaction that found a row gone rolled back).
func (d *DB) syncProjectTodos(ctx context.Context, ids []string) error {
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		return lockTodosTx(ctx, tx, ids)
	})
}

// syncProjectTodoScope is syncProjectTodos over a scope's to-dos.
func (d *DB) syncProjectTodoScope(ctx context.Context, scopeID string) error {
	ids, err := d.ProjectTodoIDsOfScope(ctx, scopeID)
	if err != nil {
		return err
	}
	return d.syncProjectTodos(ctx, ids)
}

// trackTodoWriteTx follows this program's own write of tracked fields of to-do id, whose row the transaction holds. It
// refuses the write (ErrCatchupInProgress, the transaction rolls back) while the scope holds a catch-up claim: a claim
// is opened holding the scope's to-do rows, so a writer that waited for the row sees it here.
func trackTodoWriteTx(ctx context.Context, tx pgx.Tx, id string) error {
	moved, err := syncTrackedTx(ctx, tx, []string{id})
	if err != nil || len(moved) == 0 {
		return err
	}
	return refuseClaimedTx(ctx, tx, moved[0])
}

func refuseClaimedTx(ctx context.Context, tx pgx.Tx, scope string) error {
	c, err := heldClaimTx(ctx, tx, scope)
	if err == nil && c != nil {
		err = ErrCatchupInProgress
	}
	return err
}

// closeTrackedTodoTx runs before this program deletes to-do id: it closes the live instance with the evidence of what
// is deleted. The notes leave only their HMAC, or nothing without the key.
func (d *DB) closeTrackedTodoTx(ctx context.Context, tx pgx.Tx, id string) error {
	var live bool // an instance is made with its to-do and only ever closes: without a live one there is nothing to lock
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM project_todo_instances WHERE todo_id = $1 AND NOT closed)`, id).Scan(&live); err != nil || !live {
		return err
	}
	row, err := getTodo(ctx, tx, id, true)
	if errors.Is(err, ErrTodoNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := syncTrackedTx(ctx, tx, []string{id}); err != nil {
		return err
	}
	var instance, scope, scopeDigest string
	var revision int64
	err = tx.QueryRow(ctx, `UPDATE project_todo_instances i SET closed = true, tracked_digest = NULL FROM project_todo_scopes s
		WHERE i.todo_id = $1 AND NOT i.closed AND s.scope_id = i.scope_id RETURNING i.instance_id, i.scope_id, i.revision, s.scope_digest`, id).
		Scan(&instance, &scope, &revision, &scopeDigest)
	if errors.Is(err, pgx.ErrNoRows) { // the sync closed it: this row is another to-do with the id
		return nil
	}
	if err != nil {
		return err
	}
	if err := refuseClaimedTx(ctx, tx, scope); err != nil {
		return err
	}
	var notes *string
	if key := d.projectTodoNotesKey.Load(); key != nil {
		mac := NotesHMAC(*key, scopeDigest, row.Notes)
		notes = &mac
	}
	_, err = tx.Exec(ctx, `INSERT INTO todo_instance_events (instance_id, todo_id, scope_id, kind, revision, project, last_revision,
			title_snapshot, status_at_close, start_error_present, done_at, deleted_at, deleted_via, notes_hmac)
		VALUES ($1, $2, $3, 'closed', $4, $5, $4, $6, $7, $8, $9, clock_timestamp(), $10, $11)`, instance, id, scope, revision, row.Project,
		row.Title, ProjectTodoStatus(row), row.StartError != "", row.DoneAt, deletedHere, notes)
	return err
}

// snapshotRaced says a repeatable-read transaction met a row changed after its snapshot.
func snapshotRaced(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "40001"
}
