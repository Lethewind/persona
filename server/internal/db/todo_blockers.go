package db

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// TodoBlockerStateActive indicates a blocker edge is currently blocking its to-do.
	TodoBlockerStateActive = "active"
	// TodoBlockerStateSatisfied indicates the blocker condition was satisfied by ground-truth state.
	TodoBlockerStateSatisfied = "satisfied"
	// TodoBlockerStateCancelled indicates the blocker edge was explicitly cancelled.
	TodoBlockerStateCancelled = "cancelled"

	// N-1 writers use these values during a rollback. They remain canonical in
	// storage for the old readers and become satisfied/pr_merged after scanning.
	todoBlockerStateResolvedLegacy  = "resolved"
	todoBlockerKindExternalPRLegacy = "external_pr"
)

// TodoBlockerRow persists one pull-based blocker edge for a to-do under todos_v2 (#15731).
type TodoBlockerRow struct {
	EdgeEpoch     int64
	ObservedAt    *time.Time
	LegacyAfter   bool
	WakePending   bool
	ID            string
	TodoID        string
	Kind          string
	TargetRef     string
	ConditionJSON string
	State         string
	Attempts      int
	CreatedAt     time.Time
	UpdatedAt     time.Time
	ResolvedAt    *time.Time
}

const TodoBlockerColumns = `id, todo_id, kind, target_ref, condition_json, state, attempts, created_at, updated_at, resolved_at, edge_epoch, observed_at, legacy_after, wake_pending`

// TodoPutOff reports whether the Someday mark defers the to-do at this moment: a queued start of a put-off
// to-do is cancelled and never claimed (#39660).
func TodoPutOff(somedayUntil *time.Time) bool {
	return somedayUntil != nil && somedayUntil.After(time.Now())
}

// TodoDispatchGate carries the existing launch policy for legacy After bindings.
type TodoDispatchGate struct {
	EnforceAfter bool
	RequestRoot  string
}

// A review cancellation can also appear as an older row with done_by = 'review'.
const availableTodoPrerequisite = `t.start_error = '' AND t.execution_state IS DISTINCT FROM 'start_failed'
	AND t.done_by <> 'cancelled' AND t.lifecycle IS DISTINCT FROM 'cancelled' AND NOT (
	t.done_at IS NOT NULL AND t.done_by = 'review' AND EXISTS (
		SELECT 1 FROM todo_supervision s WHERE s.todo_id = t.id AND s.state = 'cancelled'
	))`

// TodoPrerequisiteAvailableTx checks the outcome of an upstream row the caller locked.
func TodoPrerequisiteAvailableTx(ctx context.Context, tx pgx.Tx, id string) (bool, error) {
	var available bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+todosTable+` t WHERE t.id = $1 AND `+
		availableTodoPrerequisite+`)`, id).Scan(&available)
	return available, err
}

// TodoDispatchBlockers rechecks the graph before the caller sends a launch to a node.
// The PostgreSQL locks are released before the caller does any remote work.
func (d *DB) TodoDispatchBlockers(ctx context.Context, todoID string, gate TodoDispatchGate) ([]TodoBlockerRow, error) {
	var blockers []TodoBlockerRow
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		var err error
		blockers, err = lockTodoDispatch(ctx, tx, todoID, gate)
		return err
	})
	return blockers, err
}

func lockTodoDispatch(ctx context.Context, tx pgx.Tx, todoID string, gate TodoDispatchGate) ([]TodoBlockerRow, error) {
	// Use the same ID order as topology writes. Check the graph in a fresh statement
	// after locking so a reopen that committed while waiting is visible.
	// A single array lets PostgreSQL probe the primary key. With OR and an IN
	// subquery it scanned every to-do to filter for just these rows.
	rows, err := tx.Query(ctx, `SELECT id FROM `+todosTable+`
		WHERE id = ANY(ARRAY[$1::text, NULLIF($3::text, '')] || ARRAY(
			SELECT target_ref FROM todo_blockers WHERE todo_id = $1 AND kind = 'todo_done'
			  AND state <> 'cancelled' AND (NOT legacy_after OR $2)
		)) ORDER BY id COLLATE "C" FOR UPDATE`, todoID, gate.EnforceAfter, gate.RequestRoot)
	if err != nil {
		return nil, err
	}
	locked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	if !slices.Contains(locked, todoID) {
		return nil, ErrTodoNotFound
	}
	if gate.RequestRoot != "" {
		ok, err := TodoPrerequisiteAvailableTx(ctx, tx, gate.RequestRoot)
		if err != nil {
			return nil, err
		}
		if !ok || !slices.Contains(locked, gate.RequestRoot) {
			return []TodoBlockerRow{{Kind: "todo_done", TargetRef: gate.RequestRoot}}, nil
		}
	}

	// A missing target or a target added before we acquired the owner lock cannot
	// be used as evidence. A legacy After can also settle on a merged delivery PR.
	rows, err = tx.Query(ctx, `SELECT `+TodoBlockerColumns+` FROM todo_blockers b
		WHERE b.todo_id = $1 AND b.state <> 'cancelled' AND (NOT b.legacy_after OR $2)
		  AND (b.state = 'active' OR (b.kind = 'todo_done' AND NOT EXISTS (
			SELECT 1 FROM `+todosTable+` t WHERE t.id = b.target_ref AND t.id = ANY($3)
			  AND ($4 = '' OR NOT b.legacy_after OR (t.part_of = $4 AND t.done_at IS NOT NULL AND t.done_by = 'review'))
			  AND `+
		availableTodoPrerequisite+`
		  ))) ORDER BY b.id`, todoID, gate.EnforceAfter, locked, gate.RequestRoot)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTodoBlockerRows(rows)
}

func canClaimTodoDispatch(ctx context.Context, tx pgx.Tx, todoID string, gate TodoDispatchGate) (bool, error) {
	blockers, err := lockTodoDispatch(ctx, tx, todoID, gate)
	if errors.Is(err, ErrTodoNotFound) {
		return false, nil
	}
	if err != nil || len(blockers) > 0 {
		return false, err
	}
	var putOff bool
	err = tx.QueryRow(ctx, `SELECT COALESCE(someday_until > now(), false) FROM `+todosTable+` WHERE id = $1`, todoID).Scan(&putOff)
	return err == nil && !putOff, err
}

func ScanTodoBlocker(row pgx.Row) (*TodoBlockerRow, error) {
	var r TodoBlockerRow
	err := row.Scan(
		&r.ID,
		&r.TodoID,
		&r.Kind,
		&r.TargetRef,
		&r.ConditionJSON,
		&r.State,
		&r.Attempts,
		&r.CreatedAt,
		&r.UpdatedAt,
		&r.ResolvedAt, &r.EdgeEpoch, &r.ObservedAt, &r.LegacyAfter, &r.WakePending,
	)
	if err != nil {
		return nil, err
	}
	if r.State == todoBlockerStateResolvedLegacy {
		r.State = TodoBlockerStateSatisfied
		if r.ObservedAt == nil {
			r.ObservedAt = r.ResolvedAt
			if r.ObservedAt == nil {
				r.ObservedAt = &r.UpdatedAt
			}
		}
	}
	if r.Kind == todoBlockerKindExternalPRLegacy {
		r.Kind = "pr_merged"
	}
	return &r, nil
}

func scanTodoBlockerRows(rows pgx.Rows) ([]TodoBlockerRow, error) {
	var out []TodoBlockerRow
	for rows.Next() {
		r, err := ScanTodoBlocker(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// ListActiveTodoBlockers returns all active blocker edges ordered deterministically by creation time and id.
func (d *DB) ListActiveTodoBlockers(ctx context.Context) ([]TodoBlockerRow, error) {
	rows, err := d.pool.Query(ctx,
		`SELECT `+TodoBlockerColumns+` FROM todo_blockers WHERE state = $1 ORDER BY created_at ASC, id ASC`,
		TodoBlockerStateActive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTodoBlockerRows(rows)
}

// ListTodoReadinessBlockers reads the saved dependency graph for one list window.
func (d *DB) ListTodoReadinessBlockers(ctx context.Context, todoIDs []string) ([]TodoBlockerRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT `+TodoBlockerColumns+` FROM todo_blockers
		WHERE todo_id = ANY($1)
		ORDER BY created_at ASC, id ASC`, todoIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTodoBlockerRows(rows)
}

// TodoBlockerDependents reads the direct dependents whose stored edges can change when a to-do closes or reopens.
func (d *DB) TodoBlockerDependents(ctx context.Context, todoID string) ([]string, error) {
	rows, err := d.pool.Query(ctx, `SELECT DISTINCT todo_id FROM todo_blockers
		WHERE target_ref = $1 AND kind IN ('todo_done', 'todo_stage') AND state <> $2`, todoID, TodoBlockerStateCancelled)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ListTodoBlockersByTodo returns all blocker edges (any state) attached to todoID.
func (d *DB) ListTodoBlockersByTodo(ctx context.Context, todoID string) ([]TodoBlockerRow, error) {
	return listTodoBlockersByTodo(ctx, d.pool, todoID, false)
}

// ListTodoBlockersTx reads and locks the current bindings after their owning todo is locked.
func ListTodoBlockersTx(ctx context.Context, tx pgx.Tx, todoID string) ([]TodoBlockerRow, error) {
	return listTodoBlockersByTodo(ctx, tx, todoID, true)
}

func listTodoBlockersByTodo(ctx context.Context, q rowQuerier, todoID string, lock bool) ([]TodoBlockerRow, error) {
	query := `SELECT ` + TodoBlockerColumns + ` FROM todo_blockers WHERE todo_id = $1 ORDER BY created_at ASC, id ASC`
	if lock {
		query += ` FOR UPDATE`
	}
	rows, err := q.Query(ctx, query, strings.TrimSpace(todoID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTodoBlockerRows(rows)
}

// ListActiveTodoBlockersByTarget returns all active blocker edges waiting on targetRef
// using case-insensitive matching so mixed-case PR URLs hit the event-driven fast path.
func (d *DB) ListActiveTodoBlockersByTarget(ctx context.Context, targetRef string) ([]TodoBlockerRow, error) {
	rows, err := d.pool.Query(ctx,
		`SELECT `+TodoBlockerColumns+` FROM todo_blockers WHERE LOWER(target_ref) = LOWER($1) AND state = $2 ORDER BY created_at ASC, id ASC`,
		strings.TrimSpace(targetRef), TodoBlockerStateActive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTodoBlockerRows(rows)
}

// ListTodoIncomingBlockersTx reads active to-do edges pointing to a merge source.
func ListTodoIncomingBlockersTx(ctx context.Context, tx pgx.Tx, target string) ([]TodoBlockerRow, error) {
	rows, err := tx.Query(ctx, `SELECT `+TodoBlockerColumns+` FROM todo_blockers
		WHERE kind = 'todo_done' AND state = 'active' AND target_ref = $1 ORDER BY id`, target)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTodoBlockerRows(rows)
}

const pendingWakeSQL = `SELECT DISTINCT ON (todo_id) ` + TodoBlockerColumns + `
		FROM todo_blockers WHERE wake_pending AND state <> 'active'
		ORDER BY todo_id, resolved_at DESC, id DESC`

// PendingTodoBlockerWakes returns the newest live receipt per to-do.
func (d *DB) PendingTodoBlockerWakes(ctx context.Context) ([]TodoBlockerRow, error) {
	rows, err := d.pool.Query(ctx, pendingWakeSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTodoBlockerRows(rows)
}

// AckTodoBlockerWake retires this receipt and any earlier receipts for the same to-do.
func (d *DB) AckTodoBlockerWake(ctx context.Context, row TodoBlockerRow) error {
	_, err := d.pool.Exec(ctx, `UPDATE todo_blockers SET wake_pending = false
		WHERE todo_id = $1 AND wake_pending AND (resolved_at, id) <= ($2, $3) AND (id <> $3 OR edge_epoch = $4)`,
		row.TodoID, row.ResolvedAt, row.ID, row.EdgeEpoch)
	return err
}

// ReopenSatisfiedTodoDoneDependentsTx starts a new epoch for the selected dependents of a reopened prerequisite.
// The caller holds the prerequisite and dependent row locks.
func ReopenSatisfiedTodoDoneDependentsTx(ctx context.Context, tx pgx.Tx, prerequisiteID string, dependents []string, at time.Time) ([]string, error) {
	if len(dependents) == 0 {
		return nil, nil
	}
	return reactivateSatisfiedTodoDoneDependentsTx(ctx, tx, prerequisiteID, dependents, at)
}

// A nil selection covers every dependent of a now-unavailable prerequisite. The caller holds
// the prerequisite row lock, which dispatch and observations take before reading the edge state.
func reactivateSatisfiedTodoDoneDependentsTx(ctx context.Context, tx pgx.Tx, prerequisiteID string, dependents []string, at time.Time) ([]string, error) {
	rows, err := tx.Query(ctx, `UPDATE todo_blockers AS b
		SET state = $4, edge_epoch = b.edge_epoch + 1, updated_at = $2,
		    observed_at = NULL, resolved_at = NULL, wake_pending = false
		FROM `+todosTable+` AS t
		WHERE b.todo_id = t.id AND b.target_ref = $1 AND b.kind = 'todo_done' AND b.state IN ($3, 'resolved')
		  AND ($5::text[] IS NULL OR b.todo_id = ANY($5))
		  AND (t.done_at IS NULL OR t.start_error <> '') AND t.done_by <> 'cancelled'
		  AND COALESCE(t.execution_state, 'idle') IN ('idle', 'queued', 'start_failed')
		  AND NOT EXISTS (SELECT 1 FROM todo_agents a WHERE a.todo_id = t.id AND a.start_error = '')
		RETURNING b.todo_id`, prerequisiteID, at, TodoBlockerStateSatisfied, TodoBlockerStateActive, dependents)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ReopenSatisfiedTodoDoneDependents locks the affected to-dos in order, refuses a completed prerequisite, and reopens
// only eligible satisfied dependents. Callers reset readiness markers only for the IDs returned by this transaction.
func (d *DB) ReopenSatisfiedTodoDoneDependents(ctx context.Context, prerequisiteID string, dependents []string, at time.Time) ([]string, error) {
	if len(dependents) == 0 {
		return nil, nil
	}
	var reopened []string
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		ids := append(slices.Clone(dependents), prerequisiteID)
		slices.Sort(ids)
		ids = slices.Compact(ids)
		for _, id := range ids {
			row, err := LockTodoTx(ctx, tx, id)
			if err != nil {
				return err
			}
			if id == prerequisiteID && row.DoneAt != nil {
				return nil
			}
		}
		var err error
		reopened, err = ReopenSatisfiedTodoDoneDependentsTx(ctx, tx, prerequisiteID, dependents, at.UTC().Truncate(time.Microsecond))
		return err
	})
	return reopened, err
}
