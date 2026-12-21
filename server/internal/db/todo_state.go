package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db/settingmap"
)

// ErrTodoStateConflict means the to-do, its supervision round, or its repository associations changed after the
// caller read them. The caller must read again before attempting a new transition.
var ErrTodoStateConflict = errors.New("todo state changed")

// ErrTodoWorkspaceReclaiming is retryable once the Node accounts for its cleanup attempt.
var ErrTodoWorkspaceReclaiming = fmt.Errorf("%w: workspace cleanup is in progress", ErrTodoStateConflict)

// ErrTodoRunChanged identifies a dispatch that belongs to an obsolete execution attempt.
var ErrTodoRunChanged = fmt.Errorf("%w: execution run changed", ErrTodoStateConflict)

// TodoStateRecord holds the persisted FSM columns and the current repository association revision.
type TodoStateRecord struct {
	Lifecycle, CloseReason, ExecutionState string
	AskID, WaitActor                       string
	CanWait                                *bool
	WaitSource, WaitReference, Wake        string
	WakeAt                                 *int64
	ReopenEpoch, RunEpoch, RepoRevision    int64
}

// TodoStateLegacy is the compatibility projection written alongside the FSM columns.
type TodoStateLegacy struct {
	DoneAt, SomedayUntil, SeenAt, ReopenedAt *time.Time
	DoneBy, DoneReason, StartError           string
	AutoSeenUndone                           bool
	UpdatedAt                                time.Time
}

// TodoStateProjection contains the legacy writes of the manager operation. A supervision ledger is supplied only
// when the operation already has the corresponding review or wait evidence.
type TodoStateProjection struct {
	Todo           TodoStateLegacy
	Supervision    *TodoSupervisionRow
	resetUserCheck bool
}

// TodoStateRow is an observed state and the legacy facts from the same statement. The private guard binds a
// subsequent write to this particular to-do and its current ledger and repository association revision.
type TodoStateRow struct {
	State             TodoStateRecord
	Legacy            TodoStateLegacy
	SupervisionState  string
	SupervisionReview json.RawMessage
	SupervisionWait   json.RawMessage
	LegacyAsk         json.RawMessage

	id, rowVersion, supervisionVersion string
	revision, repoRevision             int64
	supervisionUpdatedAt               *time.Time
}

// todoStateBasis compares just the facts from which an axis derives. For example, a retitle or a read receipt
// cannot discard an execution ask. A receipt can acknowledge a delivery for an old client. Use numeric instants so
// the stored basis stays comparable across connections with different time zones.
const todoStateBasis = `jsonb_build_array(
	jsonb_build_array(extract(epoch FROM t.done_at), t.done_by, t.start_error <> '',
		extract(epoch FROM t.reopened_at), extract(epoch FROM t.someday_until),
		CASE WHEN t.done_by IN ('auto', 'review') THEN COALESCE(t.seen_at >= t.done_at, false) END,
		t.done_by = 'review' AND COALESCE(s.state, '') = 'cancelled'),
	jsonb_build_array(extract(epoch FROM t.done_at), t.start_error <> '', extract(epoch FROM t.reopened_at),
		s.state, s.round, last_review.value->'at', last_review.value->'owner_response_at',
		last_review.value->'recheck_at', last_review.value->'hold_released', last_review.value->'park_ended_at',
		last_review.value->'restate_at', s.waits->'work')
)`

const todoStateLastReview = `CROSS JOIN LATERAL (SELECT s.reviews->-1 AS value OFFSET 0) last_review`

// ReadTodoState reads the canonical axes, their optimistic guard, and the legacy facts needed to derive missing axes.
func (d *DB) ReadTodoState(ctx context.Context, id string) (TodoStateRow, error) {
	return queryTodoState(ctx, d.pool, id)
}

// ReadTodoStateTx observes the current state inside the caller's transaction.
func ReadTodoStateTx(ctx context.Context, tx pgx.Tx, id string) (TodoStateRow, error) {
	return queryTodoState(ctx, tx, id)
}

// ListTodoStates reads only the requested rows, using the same rolling-upgrade fence as the guarded writer.
func (d *DB) ListTodoStates(ctx context.Context, ids []string) (map[string]TodoStateRow, error) {
	rows, err := d.pool.Query(ctx, todoStateSelect+` WHERE t.id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	states := make(map[string]TodoStateRow, len(ids))
	for rows.Next() {
		row, err := scanTodoState(rows)
		if err != nil {
			return nil, err
		}
		states[row.id] = row
	}
	return states, rows.Err()
}

var todoStateSelect = `SELECT t.id, t.xmin::text, t.state_revision, COALESCE(s.xmin::text, ''), s.updated_at,
		COALESCE(r.revision, 0), COALESCE(t.state_legacy_basis->0 = basis.value->0, false),
		COALESCE(t.state_legacy_basis->1 = basis.value->1, false),
		COALESCE(t.lifecycle, ''), COALESCE(t.close_reason, ''), COALESCE(t.execution_state, ''),
		COALESCE(t.execution_ask_id, ''), COALESCE(t.execution_wait_actor, ''), t.execution_can_wait,
		COALESCE(t.execution_wait_source, ''), COALESCE(t.execution_wait_ref, ''),
		COALESCE(t.execution_wake, ''), t.execution_wake_at, t.reopen_epoch, t.run_epoch,
		t.done_at, t.someday_until, t.seen_at, t.reopened_at, t.done_by, t.done_reason, t.start_error,
		t.auto_seen_undone, t.updated_at, COALESCE(s.state, ''), last_review.value, s.waits,
		CASE WHEN s.state = 'needs_user' AND t.state_legacy_basis->1 IS DISTINCT FROM basis.value->1
			THEN (SELECT ` + settingmap.Entry("t.id") + ` FROM settings WHERE key = 'assistant.acceptance') END
	FROM todos t
	LEFT JOIN todo_supervision s ON s.todo_id = t.id
	LEFT JOIN todo_repository_sets r ON r.todo_id = t.id
	` + todoStateLastReview + `
	CROSS JOIN LATERAL (SELECT ` + todoStateBasis + ` AS value) basis`

func queryTodoState(ctx context.Context, q queryRower, id string) (TodoStateRow, error) {
	return scanTodoState(q.QueryRow(ctx, todoStateSelect+` WHERE t.id = $1`, id))
}

func scanTodoState(scanner interface{ Scan(...any) error }) (TodoStateRow, error) {
	var row TodoStateRow
	var currentLifecycle, currentExecution bool
	v, legacy := &row.State, &row.Legacy
	err := scanner.Scan(
		&row.id, &row.rowVersion, &row.revision, &row.supervisionVersion, &row.supervisionUpdatedAt, &row.repoRevision,
		&currentLifecycle, &currentExecution, &v.Lifecycle, &v.CloseReason, &v.ExecutionState,
		&v.AskID, &v.WaitActor, &v.CanWait, &v.WaitSource, &v.WaitReference, &v.Wake, &v.WakeAt,
		&v.ReopenEpoch, &v.RunEpoch, &legacy.DoneAt, &legacy.SomedayUntil, &legacy.SeenAt, &legacy.ReopenedAt,
		&legacy.DoneBy, &legacy.DoneReason, &legacy.StartError, &legacy.AutoSeenUndone, &legacy.UpdatedAt,
		&row.SupervisionState, &row.SupervisionReview, &row.SupervisionWait, &row.LegacyAsk)
	if errors.Is(err, pgx.ErrNoRows) {
		return TodoStateRow{}, ErrTodoNotFound
	}
	if err != nil {
		return TodoStateRow{}, err
	}
	v.RepoRevision = row.repoRevision
	if !currentLifecycle {
		v.Lifecycle, v.CloseReason = "", ""
	}
	if !currentExecution {
		v.ExecutionState, v.AskID, v.WaitActor, v.CanWait = "", "", "", nil
		v.WaitSource, v.WaitReference, v.Wake, v.WakeAt = "", "", "", nil
	}
	return row, nil
}

// WriteTodoState commits the manager's FSM decision and its legacy projection together. Prior must come from
// ReadTodoState. The repository revision is a guard from todo_repository_sets, never a second stored copy.
func (d *DB) WriteTodoState(ctx context.Context, prior TodoStateRow, next TodoStateRecord, projection TodoStateProjection) error {
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		return WriteTodoStateTx(ctx, tx, prior, next, projection)
	})
}

// WriteTodoStateTx stages the same write in the caller's transaction.
func WriteTodoStateTx(ctx context.Context, tx pgx.Tx, prior TodoStateRow, next TodoStateRecord, projection TodoStateProjection) error {
	if next.Lifecycle == "" || next.ExecutionState == "" {
		return errors.New("todo state write requires both canonical axes")
	}
	if next.RepoRevision != prior.repoRevision {
		return ErrTodoStateConflict
	}
	if err := lockTodoState(ctx, tx, prior); err != nil {
		return err
	}
	if prior.Legacy.DoneAt != nil && projection.Todo.DoneAt == nil {
		// Reclaim claims are installed under the same todo row lock. Keep a
		// task closed until the Node accounts for an in-flight removal.
		var reclaiming bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM task_workspace_operations
			WHERE todo_id=$1 AND record ? 'reclaim_claim')`, prior.id).Scan(&reclaiming); err != nil {
			return err
		}
		if reclaiming {
			return ErrTodoWorkspaceReclaiming
		}
	}
	if ledger := projection.Supervision; ledger != nil {
		if ledger.TodoID != prior.id {
			return errors.New("todo supervision belongs to a different todo")
		}
		if err := putTodoSupervision(ctx, tx, *ledger); err != nil {
			return err
		}
	}
	legacy := projection.Todo
	if projection.resetUserCheck {
		if _, err := tx.Exec(ctx, `UPDATE todo_supervision SET state = '', pending_since = NULL, updated_at = $2
			WHERE todo_id = $1 AND state = 'user_check' AND updated_at <= $2`, prior.id, legacy.UpdatedAt); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `
	WITH projection AS (
		SELECT $1::text AS id, $14::timestamptz AS done_at, $15::text AS done_by,
			$17::text AS start_error, $18::timestamptz AS someday_until,
			$19::timestamptz AS seen_at, $20::timestamptz AS reopened_at
	)
	UPDATE todos SET lifecycle = $2, close_reason = NULLIF($3, ''), execution_state = $4,
		execution_ask_id = NULLIF($5, ''), execution_wait_actor = NULLIF($6, ''), execution_can_wait = $7,
		execution_wait_source = NULLIF($8, ''), execution_wait_ref = NULLIF($9, ''), execution_wake = NULLIF($10, ''),
		execution_wake_at = $11, reopen_epoch = $12, run_epoch = $13,
		done_at = $14, done_by = $15, done_reason = $16, start_error = $17, someday_until = $18,
		seen_at = $19, reopened_at = $20, auto_seen_undone = $21, updated_at = $22,
		state_revision = state_revision + 1,
		state_legacy_basis = (SELECT `+todoStateBasis+`
			FROM projection t LEFT JOIN todo_supervision s ON s.todo_id = t.id
			`+todoStateLastReview+`)
	WHERE id = $1`, prior.id, next.Lifecycle, next.CloseReason, next.ExecutionState, next.AskID,
		next.WaitActor, next.CanWait, next.WaitSource, next.WaitReference, next.Wake, next.WakeAt,
		next.ReopenEpoch, next.RunEpoch, legacy.DoneAt, legacy.DoneBy, legacy.DoneReason, legacy.StartError,
		legacy.SomedayUntil, legacy.SeenAt, legacy.ReopenedAt, legacy.AutoSeenUndone, legacy.UpdatedAt)
	if err != nil {
		return err
	}
	if (prior.Legacy.DoneAt == nil) != (legacy.DoneAt == nil) || projection.Supervision != nil {
		if err := projectMatterReviewTx(ctx, tx, prior.id, legacy.DoneAt != nil, projection.Supervision); err != nil {
			return err
		}
	}
	if legacy.DoneBy == DoneByCancelled && prior.Legacy.DoneBy != DoneByCancelled ||
		next.Lifecycle == "cancelled" && prior.State.Lifecycle != "cancelled" ||
		next.ExecutionState == "start_failed" && prior.State.ExecutionState != "start_failed" {
		_, err = reactivateSatisfiedTodoDoneDependentsTx(ctx, tx, prior.id, nil, legacy.UpdatedAt)
	}
	return err
}

// Lock in the same order as todo edits and repository writes. A new supervision row needs the todo's foreign-key
// lock. Lock an existing ledger separately because legacy supervision writes can update it without locking the todo.
func lockTodoState(ctx context.Context, tx pgx.Tx, prior TodoStateRow) error {
	var rowVersion string
	var revision int64
	err := tx.QueryRow(ctx, `SELECT xmin::text, state_revision FROM todos WHERE id = $1 FOR UPDATE`, prior.id).
		Scan(&rowVersion, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrTodoNotFound
	}
	if err != nil {
		return err
	}
	if rowVersion != prior.rowVersion || revision != prior.revision {
		return ErrTodoStateConflict
	}

	var supervisionVersion string
	err = tx.QueryRow(ctx, `SELECT xmin::text FROM todo_supervision WHERE todo_id = $1 FOR UPDATE`, prior.id).
		Scan(&supervisionVersion)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if supervisionVersion != prior.supervisionVersion {
		return ErrTodoStateConflict
	}

	repoRevision, err := todoRepositoryRevision(ctx, tx, prior.id)
	if err != nil {
		return err
	}
	if repoRevision != prior.repoRevision {
		return ErrTodoStateConflict
	}
	return nil
}

// todoRepositoryRevision is stable for the duration of a transaction holding the todo row lock.
func todoRepositoryRevision(ctx context.Context, q queryRower, id string) (int64, error) {
	var revision int64
	err := q.QueryRow(ctx, `SELECT COALESCE((SELECT revision FROM todo_repository_sets WHERE todo_id = $1), 0)`, id).
		Scan(&revision)
	return revision, err
}

// TodoStateMachine is supplied by the manager. The shared database package owns the lock and its SQL projection.
type TodoStateMachine interface {
	Observe(id string, row TodoStateRow) (TodoStateObservation, error)
	SupervisionChange(TodoStateRow, TodoSupervisionRow) (TodoStateRecord, error)
}

// TodoStateObservation is a restored snapshot whose transition can be staged under the same writer guard.
type TodoStateObservation struct {
	Current    TodoStateRecord
	Transition func(change TodoStateRecord, answer string) (TodoStateRecord, error)
}

// UseTodoState binds the manager's transition policy before the database serves to-do writes.
func (d *DB) UseTodoState(machine TodoStateMachine) {
	d.todoStateOnce.Do(func() { d.todoState = machine })
}

// todoStateEdit restores both axes after the caller locks the todo. WriteTodoStateTx also fences legacy managers
// that can still update the supervision ledger without taking that lock.
type todoStateEdit struct {
	row      TodoStateRow
	observed TodoStateObservation
	record   TodoStateRecord
}

func lockTodoStateEdit(ctx context.Context, tx pgx.Tx, id string, machine TodoStateMachine) (*TodoRow, todoStateEdit, error) {
	cur, err := LockTodoTx(ctx, tx, id)
	if err != nil {
		return nil, todoStateEdit{}, err
	}
	edit, err := readTodoStateEdit(ctx, tx, id, machine)
	return cur, edit, err
}

func readTodoStateEdit(ctx context.Context, q queryRower, id string, machine TodoStateMachine) (todoStateEdit, error) {
	row, err := queryTodoState(ctx, q, id)
	if err != nil {
		return todoStateEdit{}, err
	}
	if machine == nil {
		return todoStateEdit{}, errors.New("todo state machine is not configured")
	}
	observed, err := machine.Observe(id, row)
	if err != nil {
		return todoStateEdit{}, err
	}
	return todoStateEdit{row: row, observed: observed, record: observed.Current}, nil
}

func (e *todoStateEdit) write(ctx context.Context, tx pgx.Tx, change TodoStateRecord, answer string, projection TodoStateProjection) error {
	next, err := e.observed.Transition(change, answer)
	if err != nil {
		return err
	}
	if err := WriteTodoStateTx(ctx, tx, e.row, next, projection); err != nil {
		return err
	}
	e.record = next
	return nil
}

func legacyTodo(r *TodoRow) TodoStateLegacy {
	return TodoStateLegacy{
		DoneAt: r.DoneAt, SomedayUntil: r.SomedayUntil, SeenAt: r.SeenAt, ReopenedAt: r.ReopenedAt,
		DoneBy: r.DoneBy, DoneReason: r.DoneReason, StartError: r.StartError,
		AutoSeenUndone: r.AutoSeenUndone, UpdatedAt: r.UpdatedAt,
	}
}

func (e todoStateEdit) completed() bool {
	switch e.record.Lifecycle {
	case "closed", "delivered", "cancelled":
		return true
	default:
		return false
	}
}

// TodoRun identifies the to-do round and execution attempt a caller observed before starting work.
type TodoRun = assistantwire.TodoRun

func (e todoStateEdit) run() TodoRun {
	return TodoRun{ReopenEpoch: e.record.ReopenEpoch, RunEpoch: e.record.RunEpoch}
}

func (e todoStateEdit) checkRun(expected *TodoRun) error {
	if expected != nil && e.run() != *expected {
		return ErrTodoRunChanged
	}
	return nil
}

// ReadTodoRun captures the guard before a caller crosses an asynchronous boundary.
func (d *DB) ReadTodoRun(ctx context.Context, id string) (TodoRun, error) {
	var run TodoRun
	err := d.QueryRow(ctx, `SELECT reopen_epoch, run_epoch FROM todos WHERE id = $1`, id).Scan(&run.ReopenEpoch, &run.RunEpoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return TodoRun{}, ErrTodoNotFound
	}
	return run, err
}

// QueueTodoRun starts an execution round or picks up the existing queue for that round.
func (d *DB) QueueTodoRun(ctx context.Context, id string, restart bool, expected *TodoRun) (run TodoRun, err error) {
	err = d.Transaction(ctx, func(tx pgx.Tx) error {
		cur, edit, err := lockTodoStateEdit(ctx, tx, id, d.todoState)
		if err != nil {
			return err
		}
		if err := edit.checkRun(expected); err != nil {
			return err
		}
		if edit.completed() || cur.StartError != "" {
			return ErrTodoCompleted
		}
		run = edit.run()
		if edit.record.ExecutionState == "queued" {
			return nil
		}
		if edit.record.ExecutionState != "idle" && !restart {
			return ErrTodoStateConflict
		}
		if err := edit.write(ctx, tx, TodoStateRecord{ExecutionState: "queued"}, edit.record.AskID,
			TodoStateProjection{Todo: edit.row.Legacy}); err != nil {
			return err
		}
		run = edit.run()
		return nil
	})
	return run, err
}

// linkTodoRunTx records dispatch in the same transaction as its Agent membership.
func (d *DB) linkTodoRunTx(ctx context.Context, tx pgx.Tx, id, startError string, linkedAt time.Time, expected *TodoRun, creation bool) error {
	edit, err := readTodoStateEdit(ctx, tx, id, d.todoState)
	if err != nil {
		return err
	}
	if err := edit.checkRun(expected); err != nil {
		return err
	}
	// Legacy creation IDs name the original direct launch and carry no epoch.
	if creation && expected == nil && (edit.row.Legacy.ReopenedAt != nil || edit.record.RunEpoch > 1) {
		return ErrTodoRunChanged
	}
	switch edit.record.ExecutionState {
	case "idle", "queued":
		if !edit.completed() && startError == "" {
			legacy := edit.row.Legacy
			legacy.UpdatedAt = linkedAt
			return edit.write(ctx, tx, TodoStateRecord{ExecutionState: "running"}, "", TodoStateProjection{Todo: legacy})
		}
	}
	_, err = tx.Exec(ctx, `UPDATE todos SET updated_at = $2 WHERE id = $1`, id, linkedAt)
	return err
}

// StartTodoWork records a linked Agent resuming an open, idle todo. A queued launch advances when its Agent links.
func (d *DB) StartTodoWork(ctx context.Context, id string) error {
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		_, edit, err := lockTodoStateEdit(ctx, tx, id, d.todoState)
		if err != nil {
			return err
		}
		if edit.completed() || edit.record.ExecutionState != "idle" {
			return nil
		}
		return edit.write(ctx, tx, TodoStateRecord{ExecutionState: "running"}, "", TodoStateProjection{Todo: edit.row.Legacy})
	})
}

// SettleTodoWork records that the observed attempt stopped while its to-do is still open.
// A pending decision, review or wait keeps its own execution state.
func (d *DB) SettleTodoWork(ctx context.Context, id string, expected *TodoRun) (changed bool, err error) {
	err = d.Transaction(ctx, func(tx pgx.Tx) error {
		_, edit, err := lockTodoStateEdit(ctx, tx, id, d.todoState)
		if err != nil {
			return err
		}
		if err := edit.checkRun(expected); err != nil {
			return err
		}
		if edit.completed() || edit.record.ExecutionState != "running" {
			return nil
		}
		if err := edit.write(ctx, tx, TodoStateRecord{ExecutionState: "idle"}, "", TodoStateProjection{Todo: edit.row.Legacy}); err != nil {
			return err
		}
		changed = true
		return nil
	})
	return changed && err == nil, err
}
