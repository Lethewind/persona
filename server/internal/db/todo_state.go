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

// ErrTodoPutOff means the to-do is put off to Someday and its queued start was cancelled: it does not start automatically.
var ErrTodoPutOff = errors.New("todo put off to Someday")

// ErrInvalidExpectedVersion reports a negative expected_version guard supplied by a caller.
var ErrInvalidExpectedVersion = errors.New("expected_version must be non-negative")

// ErrTodoVersionConflict reports an expected_version mismatch on a guarded to-do write.
var ErrTodoVersionConflict = fmt.Errorf("%w: version mismatch", ErrTodoStateConflict)

// TodoVersionConflictError carries the expected and current state_revision for 409 responses.
type TodoVersionConflictError struct {
	expected int64
	current  int64
}

// NewTodoVersionConflict constructs a TodoVersionConflictError for store-less and adapter callers.
func NewTodoVersionConflict(expected, current int64) error {
	return &TodoVersionConflictError{expected: expected, current: current}
}

func (e *TodoVersionConflictError) Error() string {
	return fmt.Sprintf("todo version conflict: expected %d, current %d", e.expected, e.current)
}

func (e *TodoVersionConflictError) Unwrap() error { return ErrTodoVersionConflict }

// ExpectedVersion returns the caller's expected_version.
func (e *TodoVersionConflictError) ExpectedVersion() int64 { return e.expected }

// CurrentVersion returns the persisted state_revision at conflict time.
func (e *TodoVersionConflictError) CurrentVersion() int64 { return e.current }

// CheckExpectedVersion enforces an optional expected_version CAS guard against current.
func CheckExpectedVersion(expected *int64, current int64) error {
	if expected == nil {
		return nil
	}
	if *expected < 0 {
		return ErrInvalidExpectedVersion
	}
	if current != *expected {
		return NewTodoVersionConflict(*expected, current)
	}
	return nil
}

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

// StateRevision returns the persisted todos.state_revision observed in this state row.
func (r TodoStateRow) StateRevision() int64 { return r.revision }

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

// The legacy checks use the same JSON value up to three times per row.
// Keep it behind a projection boundary so PostgreSQL computes it once.
const todoStateBasisJoin = `CROSS JOIN LATERAL (SELECT ` + todoStateBasis + ` AS value OFFSET 0) basis`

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

// todoStateColumns are a TodoStateRow's columns as scanTodoState takes them, over todoStateTables, last_review and basis.
var todoStateColumns = `t.id, t.xmin::text, t.state_revision, COALESCE(s.xmin::text, ''), s.updated_at,
		COALESCE(r.revision, 0), COALESCE(t.state_legacy_basis->0 = basis.value->0, false),
		COALESCE(t.state_legacy_basis->1 = basis.value->1, false),
		COALESCE(t.lifecycle, ''), COALESCE(t.close_reason, ''), COALESCE(t.execution_state, ''),
		COALESCE(t.execution_ask_id, ''), COALESCE(t.execution_wait_actor, ''), t.execution_can_wait,
		COALESCE(t.execution_wait_source, ''), COALESCE(t.execution_wait_ref, ''),
		COALESCE(t.execution_wake, ''), t.execution_wake_at, t.reopen_epoch, t.run_epoch,
		t.done_at, t.someday_until, t.seen_at, t.reopened_at, t.done_by, t.done_reason, t.start_error,
		t.auto_seen_undone, t.updated_at, COALESCE(s.state, ''), last_review.value, s.waits,
		CASE WHEN s.state = 'needs_user' AND t.state_legacy_basis->1 IS DISTINCT FROM basis.value->1
			THEN (SELECT ` + settingmap.Entry("t.id") + ` FROM settings WHERE key = 'assistant.acceptance') END`

const todoStateTables = todosTable + ` t
	LEFT JOIN todo_supervision s ON s.todo_id = t.id
	LEFT JOIN todo_repository_sets r ON r.todo_id = t.id`

var todoStateSelect = `SELECT ` + todoStateColumns + `
	FROM ` + todoStateTables + `
	` + todoStateLastReview + `
	` + todoStateBasisJoin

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
		if _, err := tx.Exec(ctx, `UPDATE todo_supervision SET state = '', pending_since = NULL, updated_at = $2,
			transfer_intent = transfer_id, transfer_supervisor = supervisor, transfer_source = supervisor_source, transfer_updated_at = $2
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
	UPDATE `+todosTable+` SET lifecycle = $2, close_reason = NULLIF($3, ''), execution_state = $4,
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
	if err == nil {
		err = trackTodoWriteTx(ctx, tx, prior.id)
	}
	if err != nil {
		return err
	}
	if legacy.DoneAt != nil && legacy.StartError == "" &&
		(prior.Legacy.DoneAt == nil || prior.Legacy.StartError != "") {
		if err := clearTodoQueuedPlansTx(ctx, tx, prior.id); err != nil {
			return err
		}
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
	err := tx.QueryRow(ctx, `SELECT xmin::text, state_revision FROM `+todosTable+` WHERE id = $1 FOR UPDATE`, prior.id).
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
	e.row.revision++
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

// cancelledFailedStart reports whether a legacy failed-start row was cancelled by its supervision review ledger
// (done_at and start_error set, done_by empty, supervision state "cancelled", and the latest review verdict
// "cancelled" at or after done_at; docs/assistant/todo-status-sop.md #24264).
func (r TodoStateRow) cancelledFailedStart() (bool, error) {
	if r.Legacy.DoneAt == nil || r.Legacy.StartError == "" || r.Legacy.DoneBy != "" || r.SupervisionState != "cancelled" {
		return false, nil
	}
	if len(r.SupervisionReview) == 0 || string(r.SupervisionReview) == "null" {
		return false, nil
	}
	var review struct {
		Verdict string    `json:"verdict"`
		At      time.Time `json:"at"`
	}
	if err := json.Unmarshal(r.SupervisionReview, &review); err != nil {
		return false, err
	}
	return review.Verdict == "cancelled" && !review.At.IsZero() && !review.At.Before(*r.Legacy.DoneAt), nil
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
	err := d.QueryRow(ctx, `SELECT reopen_epoch, run_epoch FROM `+todosTable+` WHERE id = $1`, id).Scan(&run.ReopenEpoch, &run.RunEpoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return TodoRun{}, ErrTodoNotFound
	}
	return run, err
}

// QueueTodoRun starts an execution round or picks up the existing queue for that round.
func (d *DB) QueueTodoRun(ctx context.Context, id string, restart bool, expected *TodoRun) (TodoRun, error) {
	_, run, err := d.queueTodoRun(ctx, id, restart, expected, false)
	return run, err
}

// TakeTodoRun is QueueTodoRun for a to-do that a started plan has just taken over. The same write takes it out of
// Someday, as a Retry does (RetryTodo): starting the plan is being on it again, whether its Agent starts at once or has
// to wait (#39648). It also ends an external wait recorded before. A later start of the same task goes through
// QueueTodoRun, so a to-do put off, or a wait recorded, after that stays so.
func (d *DB) TakeTodoRun(ctx context.Context, id string, restart bool, expected *TodoRun) (*TodoRow, TodoRun, error) {
	return d.queueTodoRun(ctx, id, restart, expected, true)
}

func (d *DB) queueTodoRun(ctx context.Context, id string, restart bool, expected *TodoRun, take bool) (row *TodoRow, run TodoRun, err error) {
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
		if !take && cur.SomedayUntil != nil && cur.SomedayUntil.After(time.Now()) {
			return ErrTodoPutOff
		}
		row, run = cur, edit.run()
		var change TodoStateRecord
		if edit.record.ExecutionState != "queued" {
			if edit.record.ExecutionState != "idle" && !restart {
				return ErrTodoStateConflict
			}
			change.ExecutionState = "queued"
		}
		legacy, putOff := edit.row.Legacy, take && cur.SomedayUntil != nil
		if putOff {
			cur.SomedayUntil, legacy.SomedayUntil = nil, nil
			if edit.record.Lifecycle == "someday" {
				change.Lifecycle = "open"
			}
		}
		written := change.ExecutionState != "" || putOff
		if written {
			if err := edit.write(ctx, tx, change, edit.record.AskID, TodoStateProjection{Todo: legacy}); err != nil {
				return err
			}
			cur.StateRevision = edit.row.revision
			run = edit.run()
		}
		if !take {
			return nil
		}
		return endExternalWaitTx(ctx, tx, cur, written)
	})
	return row, run, err
}

// linkTodoRunTx records dispatch in the same transaction as its Agent membership. handedOver takes the to-do out of
// Someday with that write, whichever state it is in: its computer's list may have linked the Agent, and so set it to
// running, before the hand-over did (#39661). When recoverStartFailed advances start_failed -> running, it returns the
// exact committed TodoRun so callers can bind follow-up evidence to that run epoch.
func (d *DB) linkTodoRunTx(ctx context.Context, tx pgx.Tx, id, startError string, linkedAt time.Time, expected *TodoRun, creation, handedOver, recoverStartFailed bool) (*TodoRun, error) {
	edit, err := readTodoStateEdit(ctx, tx, id, d.todoState)
	if err != nil {
		return nil, err
	}
	if err := edit.checkRun(expected); err != nil {
		return nil, err
	}
	// Legacy creation IDs name the original direct launch and carry no epoch.
	if creation && expected == nil && (edit.row.Legacy.ReopenedAt != nil || edit.record.RunEpoch > 1) {
		return nil, ErrTodoRunChanged
	}
	if !edit.completed() && startError == "" {
		var change TodoStateRecord
		var recovered bool
		legacy := edit.row.Legacy
		legacy.UpdatedAt = linkedAt
		switch edit.record.ExecutionState {
		case "idle", "queued":
			change.ExecutionState = "running"
		case "start_failed":
			if recoverStartFailed {
				cancelled, err := edit.row.cancelledFailedStart()
				if err != nil {
					return nil, err
				}
				if !cancelled {
					recovered = true
					change.ExecutionState = "running"
					cleared := TodoRow{SomedayUntil: legacy.SomedayUntil, SeenAt: legacy.SeenAt, ReopenedAt: legacy.ReopenedAt, AutoSeenUndone: legacy.AutoSeenUndone}
					cleared.ClearStartFailure(linkedAt)
					legacy = legacyTodo(&cleared)
				}
			}
		}
		putOff := handedOver && legacy.SomedayUntil != nil
		if putOff {
			legacy.SomedayUntil = nil
			if edit.record.Lifecycle == "someday" {
				change.Lifecycle = "open"
			}
		}
		if change.ExecutionState != "" || putOff {
			if err := edit.write(ctx, tx, change, edit.record.AskID, TodoStateProjection{Todo: legacy}); err != nil {
				return nil, err
			}
			if recovered {
				return &TodoRun{ReopenEpoch: edit.record.ReopenEpoch, RunEpoch: edit.record.RunEpoch}, nil
			}
			return nil, nil
		}
	}
	if startError != "" && !edit.completed() && edit.record.ExecutionState == "running" {
		return nil, d.settleTodoWorkIfNoActiveAgentsTx(ctx, tx, id, linkedAt)
	}
	_, err = tx.Exec(ctx, `UPDATE `+todosTable+` SET updated_at = $2 WHERE id = $1`, id, linkedAt)
	return nil, err
}

// StartTodoWork records a linked Agent resuming an open, idle todo. A queued launch advances when its Agent links.
func (d *DB) StartTodoWork(ctx context.Context, id string) error {
	return d.startTodoWork(ctx, id, "", "")
}

// StartTodoWorkForAgent records an active linked Agent (machineID/sessionID) resuming an open, idle todo.
// Checking active membership under the todo row lock prevents a delayed turn-start event from re-entering
// running after that Agent has already been unlinked, released, or removed.
func (d *DB) StartTodoWorkForAgent(ctx context.Context, id, machineID, sessionID string) error {
	return d.startTodoWork(ctx, id, machineID, sessionID)
}

func (d *DB) startTodoWork(ctx context.Context, id, machineID, sessionID string) error {
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		_, edit, err := lockTodoStateEdit(ctx, tx, id, d.todoState)
		if err != nil {
			return err
		}
		if edit.completed() || edit.record.ExecutionState != "idle" {
			return nil
		}
		if machineID != "" && sessionID != "" {
			var linked bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM todo_agents
				WHERE todo_id = $1 AND machine_id = $2 AND session_id = $3
				AND released_at IS NULL AND dismissed_at IS NULL AND start_error = '')`,
				id, machineID, sessionID).Scan(&linked); err != nil {
				return err
			}
			if !linked {
				return nil
			}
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

// settleTodoWorkIfNoActiveAgentsTx settles an open running todo back to idle inside the caller's transaction
// once its last active agent link has been released, dismissed, or removed. The caller must already hold the
// todo's row lock (FOR UPDATE). Non-running states (queued, waiting_*, needs_review, start_failed), completed
// rows, and rows that still have another active agent link keep their execution state and only advance updated_at.
func (d *DB) settleTodoWorkIfNoActiveAgentsTx(ctx context.Context, tx pgx.Tx, id string, at time.Time) error {
	if d.todoState != nil {
		var hasActive bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM todo_agents
			WHERE todo_id = $1 AND released_at IS NULL AND dismissed_at IS NULL AND start_error = '')`, id).Scan(&hasActive); err != nil {
			return err
		}
		if !hasActive {
			edit, err := readTodoStateEdit(ctx, tx, id, d.todoState)
			if err != nil {
				return err
			}
			if !edit.completed() && edit.record.ExecutionState == "running" {
				legacy := edit.row.Legacy
				legacy.UpdatedAt = at
				return edit.write(ctx, tx, TodoStateRecord{ExecutionState: "idle"}, "", TodoStateProjection{Todo: legacy})
			}
		}
	}
	_, err := tx.Exec(ctx, `UPDATE `+todosTable+` SET updated_at = $2 WHERE id = $1`, id, at)
	return err
}

// ProjectTodoAfterTx rewrites after_ids from the live legacy prerequisites in todo_blockers, keeping their order.
func ProjectTodoAfterTx(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `UPDATE `+todosTable+` AS t SET after_ids = ARRAY(
		SELECT b.target_ref FROM todo_blockers b WHERE b.todo_id = t.id AND b.legacy_after AND b.state <> 'cancelled'
		ORDER BY array_position(t.after_ids, b.target_ref) NULLS LAST, b.created_at, b.id
	) WHERE t.id = $1`, id)
	return err
}
