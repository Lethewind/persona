package db

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db/settingmap"
	"github.com/nwverse/persona/server/internal/db/todohistory"
)

// ErrTodoRepositoryRevision means delivery must be checked against the current repository links.
var ErrTodoRepositoryRevision = errors.New("todo repository links changed during delivery verification; retry the review")

// ErrTodoDeliveryChanged means the stage or completion contract changed after verification.
var ErrTodoDeliveryChanged = errors.New("todo delivery changed during verification; retry the review")

// ErrTodoCoveredByInvalid means a review's covered_by target is missing, closed, cancelled or failed.
var ErrTodoCoveredByInvalid = errors.New("covered_by target is not an open task")

// ErrTodoCoveredByChanged means the covered_by target's scope snapshot or active-agent binding drifted after the
// review precheck. It wraps ErrTodoStateConflict so callers classify it as a retryable conflict.
var ErrTodoCoveredByChanged = fmt.Errorf("%w: covered_by target scope or active agent changed after precheck", ErrTodoStateConflict)

// CoveredByScopeFingerprint is the deterministic snapshot of a covered_by target's carrying scope: title, notes and
// current done_when criteria. The assistant precheck and the transaction recheck hash the same canonical parts so a
// post-precheck scope rewrite (or active-agent release) rolls the whole review back.
func CoveredByScopeFingerprint(title, notes string, doneWhen []string) string {
	h := sha256.New()
	writePart := func(part string) {
		_, _ = h.Write([]byte(strings.TrimSpace(part)))
		_, _ = h.Write([]byte{0})
	}
	writePart(title)
	writePart(notes)
	for _, criterion := range doneWhen {
		writePart(criterion)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// CoveredByScopeGuard binds the covered_by target to its precheck fingerprint and active-agent requirement.
type CoveredByScopeGuard struct {
	Fingerprint        string
	RequireActiveAgent bool
}

const TodoStagesKey = "assistant.todo_stages"

type TodoReviewStage struct {
	PR  string   `json:"pr,omitempty"`
	PRs []string `json:"prs,omitempty"`
}

// ErrTodoSupervisionChanged means the caller's copy of the supervision round has been superseded.
var ErrTodoSupervisionChanged = fmt.Errorf("%w: supervision ledger changed", ErrTodoStateConflict)

// TodoSupervisionRow is a supervised task's ledger (#3124): its supervisor (the conversation that handed it out),
// what done means, how long it should take, and its review: State "" while it goes on, then pending_review, accepted,
// rework (Round counts them), needs_user or cancelled. Reviews is the assistant's reviews, oldest first, as it wrote
// them (JSON the assistant owns).
type TodoSupervisionRow struct {
	transferID       string          // private handoff identity, committed with the supervisor
	TodoID           string          `json:"todo_id"`
	Supervisor       string          `json:"supervisor"`
	SupervisorSource string          `json:"supervisor_source,omitempty"`
	DoneWhen         []string        `json:"done_when"`
	Criteria         []TodoCriterion `json:"criteria"`
	ExpectMinutes    int             `json:"expect_minutes"`
	State            string          `json:"state"`
	Round            int             `json:"round"`
	Reviews          json.RawMessage `json:"reviews"`
	// AutoReview is the latest independent review run (#2173), JSON the assistant owns; nil when none ran.
	AutoReview json.RawMessage `json:"auto_review,omitempty"`
	// InvestigationFindings is the assistant’s durable report and finding dispositions.
	InvestigationFindings json.RawMessage `json:"investigation_findings,omitempty"`
	// Waits is the done judge's finding that the latest stretch of work stopped on the owner's decision (#1277), JSON the
	// assistant owns; nil when it does not hold.
	Waits json.RawMessage `json:"waits,omitempty"`
	// OwnerWork is the latest owner instruction and Persona assignment per linked Agent session (#15406), JSON the
	// assistant owns. It is kept apart from the review state and is never exposed with the to-do.
	OwnerWork json.RawMessage `json:"owner_work,omitempty"`
	// PendingSince is when the task entered pending_review; nil in every other state, and for a task that was already
	// waiting for review with no time recorded.
	PendingSince *time.Time `json:"pending_since,omitempty"`
	FollowedUpAt *time.Time `json:"followed_up_at,omitempty"`
	// CardlessToldAt is when the watch handed the current pending_review round back to its supervisor because it waits
	// on the owner with no card (supervise_cardless.go); nil when this review round was never handed back that way.
	CardlessToldAt *time.Time `json:"cardless_told_at,omitempty"`
	// ResumedAt is when a linked agent started a turn after prior judged or reviewed work (#10839); nil once that
	// resumed work is judged or the task closes. While set, task_review accepted on the open task is refused.
	ResumedAt *time.Time `json:"resumed_at,omitempty"`
	// QuietUntil is the end of a bounded quiet window the working agent declared in
	// report_to_supervisor: the stalled/stuck watch stays quiet until it. The server caps
	// the horizon, and a new work round clears it. Nil when no declaration stands.
	QuietUntil *time.Time `json:"quiet_until,omitempty"`
	// QuietSince anchors the cumulative per-round quiet cap (first declaration).
	QuietSince *time.Time           `json:"quiet_since,omitempty"`
	UpdatedAt  time.Time            `json:"updated_at"`
	StateGuard TodoSupervisionGuard `json:"-"`
	// DecisionAskKey/DecisionImages carry validated bytes only through this process's write
	// boundary. They are never part of the ledger JSON; putTodoSupervision commits them in the
	// same transaction, keyed by the review's exact ask time and screenshot position.
	DecisionAskKey string               `json:"-"`
	DecisionImages []DecisionImageInput `json:"-"`
}

// WithTransferIntent binds an outbox checkpoint to this explicit assignment.
func (r TodoSupervisionRow) WithTransferIntent(id string) TodoSupervisionRow {
	if r.SupervisorSource == "explicit" && r.Supervisor != "" {
		r.transferID = id
	}
	return r
}

// TransferIntentFor refuses to carry a previous owner's intent into another route.
func (r TodoSupervisionRow) TransferIntentFor(owner string) string {
	if r.SupervisorSource != "explicit" || owner == "" || owner != r.Supervisor {
		return ""
	}
	return r.transferID
}

// TodoCriterion is the latest report or check of one done_when entry. At and By
// are absent for an entry nobody has checked; a report never accepts the task.
type TodoCriterion struct {
	EvidenceAt    *time.Time                        `json:"evidence_at,omitempty"`
	ReturnReason  string                            `json:"return_reason,omitempty"`
	ReturnPending bool                              `json:"return_pending,omitempty"`
	Artifacts     []assistantwire.CriterionArtifact `json:"artifacts,omitempty"`
	Criterion     string                            `json:"criterion"`
	State         string                            `json:"state"` // pending, met, not_met
	Evidence      string                            `json:"evidence,omitempty"`
	At            *time.Time                        `json:"at,omitempty"`
	By            string                            `json:"by,omitempty"` // agent:<machine>/<session>, supervisor:<conversation>, judge
}

// AlignTodoCriteria keeps the text and order of done_when authoritative. Reordered
// entries keep their evidence; new or edited entries start pending. The result
// owns its slice and timestamps, as callers use it for snapshots too.
func AlignTodoCriteria(doneWhen []string, criteria []TodoCriterion) []TodoCriterion {
	byText := make(map[string]TodoCriterion, len(criteria))
	for _, c := range criteria {
		byText[c.Criterion] = c
	}
	out := make([]TodoCriterion, 0, len(doneWhen))
	for _, text := range doneWhen {
		c, ok := byText[text]
		if !ok || c.State != "pending" && c.State != "met" && c.State != "not_met" {
			c = TodoCriterion{Criterion: text, State: "pending"}
		}
		if c.EvidenceAt != nil {
			at := *c.EvidenceAt
			c.EvidenceAt = &at
		}
		c.Artifacts = slices.Clone(c.Artifacts)
		if c.At != nil {
			at := *c.At
			c.At = &at
		}
		out = append(out, c)
	}
	return out
}

// ListTodoSupervision returns every supervised task's ledger.
func (d *DB) ListTodoSupervision(ctx context.Context) ([]TodoSupervisionRow, error) {
	sel := selectedTodos(ctx)
	columns := `todo_id, supervisor, done_when, expect_minutes, state, round, reviews, auto_review, waits, owner_work, updated_at, criteria, pending_since, supervisor_source, cardless_told_at, investigation_findings, followed_up_at, resumed_at, quiet_until, quiet_since, transfer_id`
	if sel.headers {
		columns = `todo_id, supervisor, CASE WHEN done_when->0 IS NOT NULL THEN '[""]'::jsonb ELSE '[]'::jsonb END, expect_minutes, state, round,
 CASE WHEN reviews->0 IS NOT NULL THEN jsonb_build_array(reviews->-1) ELSE '[]'::jsonb END,
 NULL::jsonb,NULL::jsonb,NULL::jsonb,updated_at,NULL::jsonb,NULL::timestamptz,supervisor_source,NULL::timestamptz,NULL::jsonb,NULL::timestamptz,NULL::timestamptz,NULL::timestamptz,NULL::timestamptz,transfer_id`
	}
	rows, err := d.pool.Query(ctx, `SELECT `+columns+` FROM todo_supervision WHERE `+selectedTodoLinkFilter, sel.ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TodoSupervisionRow
	for rows.Next() {
		var r TodoSupervisionRow
		var when, auto, waits, ownerWork, criteria []byte
		if err := rows.Scan(&r.TodoID, &r.Supervisor, &when, &r.ExpectMinutes, &r.State, &r.Round, &r.Reviews, &auto, &waits, &ownerWork, &r.UpdatedAt, &criteria, &r.PendingSince, &r.SupervisorSource, &r.CardlessToldAt, &r.InvestigationFindings, &r.FollowedUpAt, &r.ResumedAt, &r.QuietUntil, &r.QuietSince, &r.transferID); err != nil {
			return nil, err
		}
		if len(auto) > 0 {
			r.AutoReview = auto
		}
		if len(waits) > 0 {
			r.Waits = waits
		}
		if len(ownerWork) > 0 && string(ownerWork) != "[]" {
			r.OwnerWork = ownerWork
		}
		_ = json.Unmarshal(when, &r.DoneWhen)
		_ = json.Unmarshal(criteria, &r.Criteria)
		r.Criteria = AlignTodoCriteria(r.DoneWhen, r.Criteria)
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetTodoSupervisionTx reads one todo's supervision ledger inside the caller's transaction.
func GetTodoSupervisionTx(ctx context.Context, tx pgx.Tx, todoID string) (TodoSupervisionRow, bool, error) {
	r, ok, _, err := getTodoSupervisionTx(ctx, tx, todoID, false)
	return r, ok, err
}

// getTodoSupervisionLockedTx locks and reads one todo's supervision ledger (in todos -> todo_supervision order),
// returning its Postgres xmin so callers can verify it matches the snapshot captured by readTodoStateEdit.
func getTodoSupervisionLockedTx(ctx context.Context, tx pgx.Tx, todoID string) (TodoSupervisionRow, bool, string, error) {
	return getTodoSupervisionTx(ctx, tx, todoID, true)
}

func getTodoSupervisionTx(ctx context.Context, tx pgx.Tx, todoID string, forUpdate bool) (TodoSupervisionRow, bool, string, error) {
	var r TodoSupervisionRow
	var when, auto, waits, ownerWork, criteria []byte
	var xmin string
	q := `SELECT todo_id, supervisor, done_when, expect_minutes, state, round, reviews, auto_review, waits, owner_work, updated_at, criteria, pending_since, supervisor_source, cardless_told_at, investigation_findings, followed_up_at, resumed_at, quiet_until, quiet_since, transfer_id, xmin::text
		FROM todo_supervision WHERE todo_id = $1`
	if forUpdate {
		q += ` FOR UPDATE`
	}
	err := tx.QueryRow(ctx, q, todoID).Scan(&r.TodoID, &r.Supervisor, &when, &r.ExpectMinutes, &r.State, &r.Round, &r.Reviews, &auto, &waits, &ownerWork, &r.UpdatedAt, &criteria, &r.PendingSince, &r.SupervisorSource, &r.CardlessToldAt, &r.InvestigationFindings, &r.FollowedUpAt, &r.ResumedAt, &r.QuietUntil, &r.QuietSince, &r.transferID, &xmin)
	if errors.Is(err, pgx.ErrNoRows) {
		return TodoSupervisionRow{}, false, "", nil
	}
	if err != nil {
		return TodoSupervisionRow{}, false, "", err
	}
	if len(auto) > 0 {
		r.AutoReview = auto
	}
	if len(waits) > 0 {
		r.Waits = waits
	}
	if len(ownerWork) > 0 && string(ownerWork) != "[]" {
		r.OwnerWork = ownerWork
	}
	_ = json.Unmarshal(when, &r.DoneWhen)
	_ = json.Unmarshal(criteria, &r.Criteria)
	r.Criteria = AlignTodoCriteria(r.DoneWhen, r.Criteria)
	return r, true, xmin, nil
}

// TodoSupervisionGuard binds an asynchronous update or answer to its observed execution.
type TodoSupervisionGuard struct {
	Delivery         *TodoReviewGuard
	Run              *TodoRun
	AnswerAskID      string
	PriorAt          *time.Time
	DirectionID      *string
	DirectionIfEmpty bool
	ExternalRun      *TodoExternalRunReview
	// Pipeline writes the collaboration pipeline row in the same transaction as the ledger change. A conflict rolls
	// back the whole commit, so the caller can retry from a fresh document without a half-recorded review.
	Pipeline *TodoRolePipelineWrite
	// CoveredByTarget writes the covered_by edge in the SAME transaction as the ledger change and re-checks the
	// target's open state, scope fingerprint and active-agent binding under ordered row locks. A drift rolls the
	// ledger and edge back together so a parked review can never survive without its carrier edge.
	CoveredByTarget string
	CoveredByScope  *CoveredByScopeGuard
	// ClearStartFailureAt, when non-nil, binds an explicit task_review(parked / needs_user)
	// transition out of start_failed to the observed failed attempt's done_at timestamp (matching
	// RetryTodo's failureAt check) so a stale review cannot clear a newer concurrent start failure.
	ClearStartFailureAt *time.Time
}

func (e todoStateEdit) checkSupervision(prior *time.Time) error {
	if prior != nil && !cmp.Or(e.row.supervisionUpdatedAt, &time.Time{}).Equal(prior.Truncate(time.Microsecond)) {
		return ErrTodoSupervisionChanged
	}
	return nil
}

// PutTodoSupervision commits a ledger change and any execution transition it describes together.
func (d *DB) PutTodoSupervision(ctx context.Context, r TodoSupervisionRow) error {
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		if r.StateGuard.CoveredByTarget != "" {
			// Ordered locks (source,target) before the source state edit, matching ReviewTodo's lock order.
			target, err := lockReviewTodos(ctx, tx, r.TodoID, r.StateGuard.CoveredByTarget)
			if err != nil {
				return err
			}
			if err := reviewCoveredByTargetError(target, r.StateGuard.CoveredByTarget); err != nil {
				return err
			}
			if r.StateGuard.CoveredByScope != nil {
				if err := checkCoveredByScopeTx(ctx, tx, target, r.StateGuard.CoveredByScope); err != nil {
					return err
				}
			}
		}
		current, edit, err := lockTodoStateEdit(ctx, tx, r.TodoID, d.todoState)
		if err != nil {
			return err
		}
		if w, ok := ctx.Value(dispatchWriter{}).(dispatchWriter); ok && w.todo == r.TodoID {
			if err := checkDispatchWriter(ctx, tx, w.todo, w.machine, w.session); err != nil {
				return err
			}
		}
		if err := edit.checkRun(r.StateGuard.Run); err != nil {
			return err
		}
		if err := edit.checkSupervision(r.StateGuard.PriorAt); err != nil {
			return err
		}
		if delivery := r.StateGuard.Delivery; delivery != nil {
			if err := checkProjectionWriter(ctx, tx); err != nil {
				return err
			}
			if delivery.RepoRevision != nil && edit.record.RepoRevision != *delivery.RepoRevision {
				return ErrTodoRepositoryRevision
			}
			if err := delivery.checkDelivery(ctx, tx, r.TodoID); err != nil {
				return err
			}
		}
		var change TodoStateRecord
		answer := r.StateGuard.AnswerAskID
		clearingStartFailure := false
		if r.StateGuard.ClearStartFailureAt != nil && (r.State == "parked" || r.State == "needs_user") &&
			!edit.completed() && (edit.record.ExecutionState == "start_failed" || edit.row.Legacy.StartError != "") {
			if !sameMoment(current.DoneAt, r.StateGuard.ClearStartFailureAt) {
				return ErrTodoStateConflict
			}
			clearingStartFailure = true
		}
		if !edit.completed() && (edit.record.ExecutionState != "start_failed" || clearingStartFailure) {
			change, err = d.todoState.SupervisionChange(edit.row, r)
			if err != nil {
				return err
			}
			if answer == "" && change.ExecutionState != "" {
				answer = edit.record.AskID // the supervisor's ledger can explicitly supersede the observed wait
			}
		}
		if answer != "" && edit.record.AskID == "" {
			live, checkErr := liveDecisionAsk(ctx, tx, d.settingsTable(), edit.row, edit.record.Lifecycle, answer, true)
			if checkErr != nil {
				return checkErr
			}
			if live {
				// Execution moved on with a handoff while this owner decision stayed open. The ledger change below
				// answers that exact decision; don't require the transient execution axis still to carry its ask.
				answer = ""
			}
		}
		legacy := edit.row.Legacy
		if clearingStartFailure {
			current.ClearStartFailure(r.UpdatedAt)
			legacy = legacyTodo(current)
		}
		if err := edit.write(ctx, tx, change, answer, TodoStateProjection{Todo: legacy, Supervision: &r}); err != nil {
			return err
		}
		if err := putTodoRolePipelineTx(ctx, tx, r.TodoID, r.StateGuard.Pipeline); err != nil {
			return err
		}
		if run := r.StateGuard.ExternalRun; run != nil {
			if err := putTodoExternalRunReviewTx(ctx, tx, current, *run, r.UpdatedAt); err != nil {
				return err
			}
		}
		if r.StateGuard.DirectionID != nil {
			_, err = tx.Exec(ctx, `UPDATE `+todosTable+` SET direction_id = $2, direction_stored = true WHERE id = $1 AND (NOT $3 OR direction_id = '')`, r.TodoID, *r.StateGuard.DirectionID, r.StateGuard.DirectionIfEmpty)
			if err != nil {
				return err
			}
		}
		if r.StateGuard.CoveredByTarget != "" {
			if _, err = tx.Exec(ctx, `UPDATE `+todosTable+` SET covered_by = $2, updated_at = $3 WHERE id = $1`, r.TodoID, r.StateGuard.CoveredByTarget, r.UpdatedAt); err != nil {
				return err
			}
		}
		return nil
	})
}

// CheckTodoAsk verifies an exact outstanding ask before sending an answer to an Agent.
func (d *DB) CheckTodoAsk(ctx context.Context, id, ask string) error {
	edit, err := readTodoStateEdit(ctx, d.pool, id, d.todoState)
	if err != nil {
		return err
	}
	_, err = edit.observed.Transition(TodoStateRecord{}, ask)
	if errors.Is(err, ErrTodoStateConflict) && edit.record.AskID == "" {
		live, checkErr := liveDecisionAsk(ctx, d.pool, d.settingsTable(), edit.row, edit.record.Lifecycle, ask, false)
		if checkErr != nil {
			return checkErr
		}
		if live {
			return nil
		}
	}
	return err
}

// TransferTodoSupervisionTx changes only assignment columns. A projected
// plan carries no explicit intent. Always fence by source, owner and revision,
// plus the effective identity of an explicit assignment.
func TransferTodoSupervisionTx(ctx context.Context, tx pgx.Tx, prior TodoSupervisionRow, to string, at time.Time, intent string) (bool, error) {
	tag, err := tx.Exec(ctx, `UPDATE todo_supervision SET supervisor = $2, supervisor_source = 'explicit', updated_at = $3,
		transfer_supervisor = $2, transfer_source = 'explicit', transfer_updated_at = $3,
		transfer_intent = CASE WHEN supervisor = $2 AND supervisor_source = 'explicit' THEN transfer_id ELSE $6 END
		WHERE todo_id = $1 AND supervisor = $4 AND updated_at = $5 AND supervisor_source = $8
		  AND (transfer_id = $7 OR ($7 = '' AND supervisor_source <> 'explicit'))`,
		prior.TodoID, to, at, prior.Supervisor, prior.UpdatedAt, intent, prior.transferID, prior.SupervisorSource)
	return tag.RowsAffected() != 0, err
}

func putTodoSupervision(ctx context.Context, q pgx.Tx, r TodoSupervisionRow) error {
	when, _ := json.Marshal(r.DoneWhen)
	if r.DoneWhen == nil {
		when = []byte("[]")
	}
	criteria, err := json.Marshal(AlignTodoCriteria(r.DoneWhen, r.Criteria))
	if err != nil {
		return err
	}
	reviews, cursor, err := todohistory.ReviewsForWrite(ctx, q, r.TodoID, r.Reviews, r.State, r.Round, r.AutoReview)
	if err != nil {
		return err
	}
	var auto, waits []byte // NULL when no review ran / when no wait holds
	ownerWork := r.OwnerWork
	if len(ownerWork) == 0 {
		ownerWork = json.RawMessage("[]")
	}
	if len(r.AutoReview) > 0 {
		auto = r.AutoReview
	}
	if len(r.Waits) > 0 {
		waits = r.Waits
	}
	tag, err := q.Exec(ctx, `INSERT INTO todo_supervision (todo_id, supervisor, done_when, expect_minutes, state, round, reviews, auto_review, waits, owner_work, updated_at, criteria, pending_since, supervisor_source, cardless_told_at, investigation_findings, followed_up_at, resumed_at, quiet_until, quiet_since, history_cursor, transfer_intent, transfer_supervisor, transfer_source, transfer_updated_at)
		SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $2, $14, $11 WHERE EXISTS (SELECT 1 FROM `+todosTable+` WHERE id = $1)
		ON CONFLICT (todo_id) DO UPDATE SET supervisor = EXCLUDED.supervisor, done_when = EXCLUDED.done_when,
			expect_minutes = EXCLUDED.expect_minutes, state = EXCLUDED.state, round = EXCLUDED.round,
			reviews = EXCLUDED.reviews, history_cursor = EXCLUDED.history_cursor, auto_review = EXCLUDED.auto_review, waits = EXCLUDED.waits, owner_work = EXCLUDED.owner_work,
			updated_at = EXCLUDED.updated_at, criteria = EXCLUDED.criteria,
			pending_since = EXCLUDED.pending_since, supervisor_source = EXCLUDED.supervisor_source,
			transfer_supervisor = EXCLUDED.supervisor, transfer_source = EXCLUDED.supervisor_source, transfer_updated_at = EXCLUDED.updated_at,
			transfer_intent = CASE
				WHEN todo_supervision.supervisor = EXCLUDED.supervisor AND todo_supervision.supervisor_source = EXCLUDED.supervisor_source
					THEN todo_supervision.transfer_id
				WHEN EXCLUDED.transfer_intent = '' OR EXCLUDED.transfer_intent = todo_supervision.transfer_id THEN gen_random_uuid()::text
				ELSE EXCLUDED.transfer_intent END,
			cardless_told_at = EXCLUDED.cardless_told_at, investigation_findings = EXCLUDED.investigation_findings, followed_up_at = EXCLUDED.followed_up_at, resumed_at = EXCLUDED.resumed_at, quiet_until = EXCLUDED.quiet_until, quiet_since = EXCLUDED.quiet_since`,
		r.TodoID, r.Supervisor, when, r.ExpectMinutes, r.State, r.Round, reviews, auto, waits, ownerWork, r.UpdatedAt, criteria, r.PendingSince, r.SupervisorSource, r.CardlessToldAt, r.InvestigationFindings, r.FollowedUpAt, r.ResumedAt, r.QuietUntil, r.QuietSince, cursor, r.TransferIntentFor(r.Supervisor))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrTodoNotFound
	}
	if len(r.DecisionImages) > 0 {
		if err := putDecisionImagesTx(ctx, q, r.TodoID, r.DecisionAskKey, r.DecisionImages); err != nil {
			return err
		}
	}
	return nil
}

// TodoReviewReads is the narrow transaction-scoped read surface a TodoReviewGuard.CheckTx may use.
type TodoReviewReads interface {
	TodoRowForReview(ctx context.Context, todoID string) (TodoRow, bool, error)
	TodoSupervisionForReview(ctx context.Context, todoID string) (TodoSupervisionRow, bool, error)
	TodoDecisionsForReview(ctx context.Context, todoID string) ([]TodoDecisionRow, error)
}

type reviewTxReads struct {
	tx  pgx.Tx
	cur TodoRow
}

func (r reviewTxReads) TodoRowForReview(_ context.Context, _ string) (TodoRow, bool, error) {
	return r.cur, true, nil
}

func (r reviewTxReads) TodoSupervisionForReview(ctx context.Context, todoID string) (TodoSupervisionRow, bool, error) {
	return GetTodoSupervisionTx(ctx, r.tx, todoID)
}

func (r reviewTxReads) TodoDecisionsForReview(ctx context.Context, todoID string) ([]TodoDecisionRow, error) {
	return ListTodoDecisionsTx(ctx, r.tx, todoID)
}

// TodoReviewGuard binds acceptance to the execution and delivery evidence the reviewer checked.
type TodoReviewGuard struct {
	Run                *TodoRun
	RepoRevision       *int64
	OwnerPassAt        *time.Time
	PriorSupervisionAt *time.Time
	Stage              *TodoReviewStage
	CheckCompletion    func(TaskBriefRow, json.RawMessage) error
	// CheckTx re-validates persisted facts (for example an owner decision) inside the close
	// transaction before any write; a non-nil error rolls the whole close back.
	CheckTx func(context.Context, TodoReviewReads) error
	// CoveredBy records the open task carrying the remaining work, written in the same transaction
	// as the closure and ledger so a failure cannot leave a closed task without its carrier edge.
	CoveredBy string
	// CoveredByScope re-validates the CoveredBy target's precheck scope fingerprint and active-agent binding
	// inside the close transaction after both rows are locked; a drift rolls the entire review back.
	CoveredByScope *CoveredByScopeGuard
	// Pipeline writes the collaboration pipeline row in the same transaction as the task closure and ledger, so a
	// conflict rolls the whole review back for a retryable result.
	Pipeline *TodoRolePipelineWrite
}

func (g TodoReviewGuard) checkDelivery(ctx context.Context, tx pgx.Tx, id string) error {
	if g.Stage != nil {
		// Lock the legacy book even when no stage has been written yet.
		if _, err := tx.Exec(ctx, `INSERT INTO settings (key, value) VALUES ($1, '{}'::jsonb) ON CONFLICT (key) DO NOTHING`, TodoStagesKey); err != nil {
			return err
		}
		var stage TodoReviewStage
		if err := settingmap.LockedEntry(ctx, tx, TodoStagesKey, id, true, &stage); err != nil {
			return err
		}
		if stage.PR != g.Stage.PR || !slices.Equal(stage.PRs, g.Stage.PRs) {
			return ErrTodoDeliveryChanged
		}
	}
	if g.CheckCompletion != nil {
		// A new brief link takes a foreign-key lock on the already locked todo.
		// Lock existing links and their brief state through the final closure.
		var brief TaskBriefRow
		err := tx.QueryRow(ctx, `SELECT b.brief, b.state FROM task_brief_todos l JOIN task_briefs b ON b.id = l.brief_id
			WHERE l.todo_id = $1 FOR SHARE OF l, b`, id).Scan(&brief.Brief, &brief.State)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO settings (key, value) VALUES ('assistant', '{}'::jsonb) ON CONFLICT (key) DO NOTHING`); err != nil {
			return err
		}
		var profile json.RawMessage
		if err := tx.QueryRow(ctx, `SELECT value FROM settings WHERE key = 'assistant' FOR SHARE`).Scan(&profile); err != nil {
			return err
		}
		return g.CheckCompletion(brief, profile)
	}
	return nil
}

// ReviewDoneTodo delivers an accepted task or cancels it. An ordinary close or a concern is left alone.
func (d *DB) ReviewDoneTodo(ctx context.Context, id, reason string, accepted bool, at time.Time) (*TodoRow, bool, error) {
	return d.ReviewTodo(ctx, id, reason, accepted, at, nil, nil, TodoReviewGuard{}, nil)
}

// ReviewDoneTodoTx stages the same closure in a caller's transaction.
func ReviewDoneTodoTx(ctx context.Context, tx pgx.Tx, id, reason string, accepted bool, at time.Time, machine TodoStateMachine) (*TodoRow, bool, error) {
	return reviewDoneTodo(ctx, tx, id, reason, accepted, at, nil, TodoReviewGuard{}, machine)
}

// ReviewTodo checks the repository revision used to verify delivery, then commits the ledger, closure and result
// notice together. The final guard runs after the tentative writes, so a refusal also rolls back the notice.
func (d *DB) ReviewTodo(ctx context.Context, id, reason string, accepted bool, at time.Time, ledger *TodoSupervisionRow, notice *FeedRow, expected TodoReviewGuard, guard func() error) (row *TodoRow, closed bool, err error) {
	err = d.TransactionContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		row, closed, err = reviewDoneTodo(ctx, tx, id, reason, accepted, at, ledger, expected, d.todoState)
		if err != nil {
			return err
		}
		if closed && notice != nil {
			if err := insertFeedCausal(ctx, tx, notice); err != nil {
				return err
			}
		}
		if guard != nil {
			return guard()
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return row, closed, nil
}

func reviewDoneTodo(ctx context.Context, tx pgx.Tx, id, reason string, accepted bool, at time.Time, ledger *TodoSupervisionRow, expected TodoReviewGuard, machine TodoStateMachine) (*TodoRow, bool, error) {
	if err := checkProjectionWriter(ctx, tx); err != nil {
		return nil, false, err
	}
	coveredBy := strings.TrimSpace(expected.CoveredBy)
	var coveredTarget *TodoRow
	if coveredBy != "" {
		if coveredBy == id {
			return nil, false, fmt.Errorf("%w: task %q cannot cover itself", ErrTodoCoveredByInvalid, coveredBy)
		}
		var err error
		if coveredTarget, err = lockReviewTodos(ctx, tx, id, coveredBy); err != nil {
			return nil, false, err
		}
	}
	cur, edit, err := lockTodoStateEdit(ctx, tx, id, machine)
	if err != nil {
		return nil, false, err
	}
	if err := edit.checkRun(expected.Run); err != nil {
		return nil, false, err
	}
	if err := edit.checkSupervision(expected.PriorSupervisionAt); err != nil {
		return nil, false, err
	}
	if expected.RepoRevision != nil && edit.record.RepoRevision != *expected.RepoRevision {
		return nil, false, ErrTodoRepositoryRevision
	}
	if expected.CheckTx != nil {
		if err := expected.CheckTx(ctx, reviewTxReads{tx: tx, cur: *cur}); err != nil {
			return nil, false, err
		}
	}
	if err := expected.checkDelivery(ctx, tx, id); err != nil {
		return nil, false, err
	}
	if edit.completed() || cur.Kind == KindConcern {
		if ledger != nil {
			err = edit.write(ctx, tx, TodoStateRecord{}, "", TodoStateProjection{Todo: legacyTodo(cur), Supervision: ledger})
		}
		if err == nil {
			err = putTodoRolePipelineTx(ctx, tx, id, expected.Pipeline)
		}
		return nil, false, err
	}
	if coveredBy != "" {
		if err := reviewCoveredByTargetError(coveredTarget, coveredBy); err != nil {
			return nil, false, err
		}
		if expected.CoveredByScope != nil {
			if err := checkCoveredByScopeTx(ctx, tx, coveredTarget, expected.CoveredByScope); err != nil {
				return nil, false, err
			}
		}
	}
	if expected.OwnerPassAt != nil {
		// Acceptance belongs to the round that asked for it. Closing and reopening
		// starts another round even when the old ask remains in settings.
		if cur.ReopenedAt != nil && cur.ReopenedAt.After(*expected.OwnerPassAt) {
			return nil, false, ErrTodoStateConflict
		}
		var raw json.RawMessage
		if err := settingmap.LockedEntry(ctx, tx, "assistant.acceptance", id, false, &raw); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, false, ErrTodoStateConflict
			}
			return nil, false, err
		}
		if len(raw) == 0 || string(raw) == "null" {
			return nil, false, ErrTodoStateConflict
		}
		var ask struct {
			AskedAt    time.Time `json:"asked_at"`
			AcceptedAt time.Time `json:"accepted_at"`
		}
		if err := json.Unmarshal(raw, &ask); err != nil {
			return nil, false, fmt.Errorf("read owner Pass round: %w", err)
		}
		// A round is an instant, independent of its saved offset or fractional formatting.
		if !ask.AskedAt.Equal(*expected.OwnerPassAt) || ask.AcceptedAt.IsZero() {
			return nil, false, ErrTodoStateConflict
		}
		seen := at.Truncate(time.Microsecond)
		cur.SeenAt = &seen
	}
	by := DoneByCancelled
	if accepted {
		by = DoneByReview
	}
	if err := writeTodoCompletion(ctx, tx, cur, edit, by, reason, at, ledger); err != nil {
		return nil, false, err
	}
	if coveredBy != "" {
		if _, err := tx.Exec(ctx, `UPDATE `+todosTable+` SET covered_by = $2 WHERE id = $1`, id, coveredBy); err != nil {
			return nil, false, err
		}
		cur.CoveredBy = coveredBy
	}
	if err := putTodoRolePipelineTx(ctx, tx, id, expected.Pipeline); err != nil {
		return nil, false, err
	}
	return cur, true, nil
}

// lockReviewTodos locks the reviewed source and its covered_by target in ID order, so two
// concurrent reviews cannot deadlock on each other's rows. The target is locked before any
// closure or edge write, so a target closed by another transaction rolls the whole commit back.
func lockReviewTodos(ctx context.Context, tx pgx.Tx, sourceID, targetID string) (*TodoRow, error) {
	ids := []string{sourceID, targetID}
	slices.Sort(ids)
	var target *TodoRow
	for _, id := range ids {
		if _, err := lockTodoAppointmentTx(ctx, tx, id); err != nil {
			return nil, err
		}
		row, err := getTodo(ctx, tx, id, true)
		if err != nil {
			if id == targetID && errors.Is(err, ErrTodoNotFound) {
				return nil, fmt.Errorf("%w: task %q does not exist", ErrTodoCoveredByInvalid, targetID)
			}
			return nil, err
		}
		if id == targetID {
			target = row
		}
	}
	return target, nil
}

func reviewCoveredByTargetError(target *TodoRow, targetID string) error {
	if target == nil {
		return fmt.Errorf("%w: task %q does not exist", ErrTodoCoveredByInvalid, targetID)
	}
	if target.DoneAt != nil || target.DoneBy == DoneByCancelled || target.StartError != "" {
		return fmt.Errorf("%w: task %q is already closed", ErrTodoCoveredByInvalid, targetID)
	}
	return nil
}

// checkCoveredByScopeTx re-validates a covered_by target inside the review transaction after the source and target
// rows are locked in ID order. It fails closed (rolling the review back) when the target's scope fingerprint
// drifted from the precheck snapshot or its last active agent was released/dismissed.
func checkCoveredByScopeTx(ctx context.Context, tx pgx.Tx, target *TodoRow, guard *CoveredByScopeGuard) error {
	if target == nil || guard == nil {
		return nil
	}
	if guard.Fingerprint != "" {
		// Read done_when only when a fingerprint is actually bound: older partial-migration fixtures may lack
		// later supervision columns, and an unbound edge must keep working exactly as before.
		var doneWhen []string
		if sup, ok, err := GetTodoSupervisionTx(ctx, tx, target.ID); err != nil {
			return err
		} else if ok {
			doneWhen = sup.DoneWhen
		}
		if current := CoveredByScopeFingerprint(target.Title, target.Notes, doneWhen); current != guard.Fingerprint {
			return fmt.Errorf("%w: task %q scope changed after precheck", ErrTodoCoveredByChanged, target.ID)
		}
	}
	if guard.RequireActiveAgent {
		var active int
		if err := tx.QueryRow(ctx,
			`SELECT count(*) FROM todo_agents WHERE todo_id = $1 AND released_at IS NULL AND dismissed_at IS NULL`,
			target.ID).Scan(&active); err != nil {
			return err
		}
		if active == 0 {
			return fmt.Errorf("%w: task %q has no active agent after precheck", ErrTodoCoveredByChanged, target.ID)
		}
	}
	return nil
}

// LinkTodoReviewer records the independent reviewer of a supervised task's change (#2173) on its todo: source
// "review", via the review run's id, released from the start, so it never counts as one of the task's working agents
// (the judge, rework, closing). Written once; a link already there stays as it is.
func (d *DB) LinkTodoReviewer(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, via string, at time.Time) error {
	tag, err := d.pool.Exec(ctx, `INSERT INTO todo_agents (todo_id, machine_id, session_id, linked_at, released_at, title, cwd, agent, start_error, source, via)
		SELECT $1, $2, $3, $4, $4, $5, $6, $7, '', 'review', $8 WHERE EXISTS (SELECT 1 FROM `+todosTable+` WHERE id = $1)
		ON CONFLICT (todo_id, machine_id, session_id) DO NOTHING`,
		todoID, machineID, sessionID, at, title, cwd, agent, via)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		if _, gerr := d.GetTodo(ctx, todoID); gerr != nil {
			return gerr
		}
	}
	return nil
}
