package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db/settingmap"
)

var (
	ErrTodoReconcileProposalNotFound = errors.New("todo reconcile proposal not found")
	ErrTodoReconcileDecisionBusy     = errors.New("todo reconcile decision is busy")
)

const (
	todoReconcileDecisionLockWait    = 2 * time.Second
	todoReconcileDecisionCloseWait   = 2 * time.Second
	todoReconcileDecisionLockPoll    = 25 * time.Millisecond
	todoReconcileDecisionMaxBackends = 4
)

// The cap is process-wide and is acquired before dialing. Waiting callers consume no PostgreSQL backend.
var todoReconcileDecisionBackends = make(chan struct{}, todoReconcileDecisionMaxBackends)

const (
	TodoReconcileProposalProposed  = "proposed"
	TodoReconcileProposalDismissed = "dismissed"
	TodoReconcileProposalConfirmed = "confirmed"
)

// TodoReconcileProposal is the persistence envelope. Payload belongs to assistant/reconcile; the database treats it as
// an opaque JSON object while using the separate fingerprint and state columns to enforce one decision per evidence.
type TodoReconcileProposal struct {
	ID                  string
	TodoID              string
	EvidenceFingerprint string
	Payload             json.RawMessage
	State               string
	CreatedAt           time.Time
	DecidedAt           *time.Time
}

const todoReconcileProposalColumns = `id, todo_id, evidence_fingerprint, payload, state, created_at, decided_at`

func scanTodoReconcileProposal(row pgx.Row) (*TodoReconcileProposal, error) {
	var p TodoReconcileProposal
	if err := row.Scan(&p.ID, &p.TodoID, &p.EvidenceFingerprint, &p.Payload, &p.State, &p.CreatedAt, &p.DecidedAt); err != nil {
		return nil, err
	}
	return &p, nil
}

// CreateTodoReconcileProposal inserts exactly one proposed row per todo and evidence fingerprint. False is a replay or
// a concurrent decision; callers must read the existing row and must not overwrite a dismissed or confirmed decision.
func (d *DB) CreateTodoReconcileProposal(ctx context.Context, p TodoReconcileProposal) (bool, error) {
	tag, err := d.pool.Exec(ctx, `INSERT INTO todo_reconcile_proposals
		(id, todo_id, evidence_fingerprint, payload, state, created_at, decided_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT DO NOTHING`,
		p.ID, p.TodoID, p.EvidenceFingerprint, p.Payload, p.State, p.CreatedAt.UTC(), p.DecidedAt)
	return tag.RowsAffected() == 1, err
}

func (d *DB) TodoReconcileProposalByFingerprint(ctx context.Context, todoID, fingerprint string) (*TodoReconcileProposal, error) {
	p, err := scanTodoReconcileProposal(d.pool.QueryRow(ctx, `SELECT `+todoReconcileProposalColumns+
		` FROM todo_reconcile_proposals WHERE todo_id = $1 AND evidence_fingerprint = $2`, todoID, fingerprint))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return p, err
}

func (d *DB) TodoReconcileProposalByID(ctx context.Context, todoID, id string) (*TodoReconcileProposal, error) {
	p, err := scanTodoReconcileProposal(d.pool.QueryRow(ctx, `SELECT `+todoReconcileProposalColumns+
		` FROM todo_reconcile_proposals WHERE todo_id = $1 AND id = $2`, todoID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrTodoReconcileProposalNotFound
	}
	return p, err
}

// ListTodoReconcileProposals returns one todo's rows in a state, oldest first. The read surface uses "proposed" only.
func (d *DB) ListTodoReconcileProposals(ctx context.Context, todoID, state string) ([]TodoReconcileProposal, error) {
	rows, err := d.pool.Query(ctx, `SELECT `+todoReconcileProposalColumns+` FROM todo_reconcile_proposals
		WHERE todo_id = $1 AND state = $2 ORDER BY created_at, id`, todoID, state)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TodoReconcileProposal{}
	for rows.Next() {
		p, err := scanTodoReconcileProposal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

// ReadTodoReconcileProtectionTx reads every durable dynamic protection after the caller locks the parent todo.
// Supervision and acceptance rows are locked too; topology writers already take the parent before child/blocker rows.
func (d *DB) ReadTodoReconcileProtectionTx(ctx context.Context, tx pgx.Tx, todoID string) (
	snapshot assistantwire.ReconcileTodoSnapshot, blockers []TodoBlockerRow, err error) {
	if err = checkProjectionWriter(ctx, tx); err != nil {
		return snapshot, nil, err
	}
	if err = lockAcceptanceTx(ctx, tx); err != nil {
		return snapshot, nil, err
	}
	if err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM todos WHERE part_of = $1 AND done_at IS NULL)`, todoID).
		Scan(&snapshot.OpenChildren); err != nil {
		return snapshot, nil, err
	}
	var state string
	var rawWhen, rawCriteria []byte
	err = tx.QueryRow(ctx, `SELECT state, done_when, criteria FROM todo_supervision WHERE todo_id = $1 FOR UPDATE`, todoID).
		Scan(&state, &rawWhen, &rawCriteria)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return snapshot, nil, err
	}
	if err == nil {
		var row TodoSupervisionRow
		if err = json.Unmarshal([]byte(rawWhen), &row.DoneWhen); err != nil {
			return snapshot, nil, err
		}
		if err = json.Unmarshal([]byte(rawCriteria), &row.Criteria); err != nil {
			return snapshot, nil, err
		}
		row.Criteria = AlignTodoCriteria(row.DoneWhen, row.Criteria)
		snapshot.ReviewState = assistantwire.ReconcileReviewState(state)
		snapshot.UnverifiedCriteria = len(row.Criteria) != len(row.DoneWhen) || slices.ContainsFunc(row.Criteria, func(c TodoCriterion) bool {
			return c.State != "met" || slices.ContainsFunc(c.Artifacts, func(a assistantwire.CriterionArtifact) bool { return a.Stale })
		})
	}
	var rawAsk json.RawMessage
	err = settingmap.LockedEntry(ctx, tx, "assistant.acceptance", todoID, false, &rawAsk)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return snapshot, nil, err
	}
	if err == nil && len(rawAsk) > 0 && string(rawAsk) != "null" {
		var ask struct {
			AcceptedAt  time.Time `json:"accepted_at"`
			WithdrawnAt time.Time `json:"withdrawn_at"`
			OutsideID   string    `json:"outside_id"`
			WhyOwner    string    `json:"why_owner"`
		}
		if err = json.Unmarshal(rawAsk, &ask); err != nil {
			return snapshot, nil, err
		}
		snapshot.WhyOwner = ask.WhyOwner
		snapshot.PendingAccept = ask.AcceptedAt.IsZero()
		snapshot.OutsidePending = ask.OutsideID != "" && ask.AcceptedAt.IsZero() && ask.WithdrawnAt.IsZero()
	}
	blockers, err = ListTodoBlockersTx(ctx, tx, todoID)
	return snapshot, blockers, err
}

func lockAcceptanceTx(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('assistant.acceptance', 0))`)
	return err
}

// PutAcceptanceSettingsTx shares the close guard's logical acceptance fence, including when no settings row exists.
// It never filters pending work: a verify card written after an automatic close is valid and remains readable.
func (d *DB) PutAcceptanceSettingsTx(ctx context.Context, tx pgx.Tx, asks, outside any) error {
	if err := lockAcceptanceTx(ctx, tx); err != nil {
		return err
	}
	values := map[string]any{"assistant.acceptance": asks}
	if outside != nil {
		values["assistant.outside_decisions"] = outside
	}
	return d.PutSettingsTx(ctx, tx, values)
}

// PutAcceptanceSettings runs every production acceptance write under the shared transaction-scoped fence.
func (d *DB) PutAcceptanceSettings(ctx context.Context, asks, outside any) error {
	return d.TransactionContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return d.PutAcceptanceSettingsTx(ctx, tx, asks, outside)
	})
}

type reconcileDecisionSession interface {
	QueryRow(context.Context, string, ...any) pgx.Row
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

type reconcileDecisionDialFunc func(context.Context) (reconcileDecisionSession, func(context.Context), error)

func (d *DB) dialReconcileDecisionSession(ctx context.Context) (reconcileDecisionSession, func(context.Context), error) {
	if d.reconcileDecisionDial != nil {
		return d.reconcileDecisionDial(ctx)
	}
	return d.dialDedicatedConnContext(ctx, "reconcile-decision")
}

// LockTodoReconcileDecision serializes the legacy decision order for one proposal. The two-second bound covers backend
// queueing, dialing and lock acquisition. A process-wide four-backend cap is acquired before opening a dedicated session.
func (d *DB) LockTodoReconcileDecision(ctx context.Context, todoID, id string) (func(), error) {
	lockCtx, cancel := context.WithTimeout(ctx, todoReconcileDecisionLockWait)
	select {
	case todoReconcileDecisionBackends <- struct{}{}:
	case <-lockCtx.Done():
		cancel()
		return nil, reconcileDecisionLockError(lockCtx.Err())
	}
	c, closeConn, err := d.dialReconcileDecisionSession(lockCtx)
	closeSession := func() {
		closeCtx, cancelClose := context.WithTimeout(context.Background(), todoReconcileDecisionCloseWait)
		defer cancelClose()
		closeConn(closeCtx)
	}
	if err != nil {
		if closeConn != nil {
			closeSession()
		}
		<-todoReconcileDecisionBackends
		cancel()
		return nil, reconcileDecisionLockError(err)
	}
	key := "todo_reconcile_decision:" + strconv.Itoa(len(todoID)) + ":" + todoID + id
	fail := func(err error) (func(), error) {
		closeSession()
		<-todoReconcileDecisionBackends
		cancel()
		return nil, reconcileDecisionLockError(err)
	}
	for {
		var acquired bool
		if err := c.QueryRow(lockCtx, `SELECT pg_try_advisory_lock(hashtextextended($1, 0))`, key).Scan(&acquired); err != nil {
			return fail(err)
		}
		if acquired {
			var once sync.Once
			return func() {
				once.Do(func() {
					// Closing the session releases its advisory lock without waiting for an unlock query.
					closeSession()
					<-todoReconcileDecisionBackends
					cancel()
				})
			}, nil
		}
		select {
		case <-lockCtx.Done():
			return fail(lockCtx.Err())
		case <-time.After(todoReconcileDecisionLockPoll):
		}
	}
}

func reconcileDecisionLockError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", ErrTodoReconcileDecisionBusy, err)
	}
	return err
}

// DecideTodoReconcileProposal performs the single proposed -> dismissed/confirmed transition. A repeated request for
// the same terminal state returns changed=false and the stored row; no path resurrects a dismissed proposal.
func (d *DB) DecideTodoReconcileProposal(ctx context.Context, todoID, id, from, to string, at time.Time) (*TodoReconcileProposal, bool, error) {
	p, err := scanTodoReconcileProposal(d.pool.QueryRow(ctx, `UPDATE todo_reconcile_proposals
		SET state = $4, decided_at = $5 WHERE todo_id = $1 AND id = $2 AND state = $3
		RETURNING `+todoReconcileProposalColumns, todoID, id, from, to, at.UTC()))
	if err == nil {
		return p, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, false, err
	}
	p, err = d.TodoReconcileProposalByID(ctx, todoID, id)
	return p, false, err
}

// MarkTodoRecipientInvalid records a permanent recipient failure without closing or touching the business update
// clock. Repeated events are no-ops. The lifecycle sweep's sticky-state rule preserves this observation on renewal.
func (d *DB) MarkTodoRecipientInvalid(ctx context.Context, id string, at time.Time) (bool, error) {
	tag, err := d.pool.Exec(ctx, `UPDATE todos SET lifecycle_state = $2, last_reviewed_at = $3
		WHERE id = $1 AND done_at IS NULL AND lifecycle_state <> $2`, id, ItemLifecycleRecipientInvalid, at.UTC())
	return tag.RowsAffected() == 1, err
}

// TodoPRMergeObservation is the cached forge state already persisted in todo_pr_followups. No forge call is implied.
type TodoPRMergeObservation struct {
	TodoID     string
	URL        string
	State      string
	ObservedAt *time.Time
}

func (d *DB) ListTodoPRMergeObservations(ctx context.Context, todoID string) ([]TodoPRMergeObservation, error) {
	rows, err := d.pool.Query(ctx, `SELECT todo_id, pr_url, state, last_observed_at
		FROM todo_pr_followups WHERE todo_id = $1 ORDER BY pr_url`, todoID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TodoPRMergeObservation{}
	for rows.Next() {
		var observation TodoPRMergeObservation
		if err := rows.Scan(&observation.TodoID, &observation.URL, &observation.State, &observation.ObservedAt); err != nil {
			return nil, err
		}
		out = append(out, observation)
	}
	return out, rows.Err()
}
