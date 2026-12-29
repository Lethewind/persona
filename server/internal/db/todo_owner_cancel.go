package db

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db/settingmap"
)

func checkOwnerCancelTargetState(cur *TodoRow, edit todoStateEdit) error {
	if cur.Kind == KindConcern {
		if cur.DoneAt == nil {
			return ErrConcernUnreported
		}
		return ErrTodoStateConflict
	}
	if edit.completed() && cur.DoneBy != DoneByCancelled {
		return ErrTodoStateConflict
	}
	return nil
}

// MonotonicTodoRecoveryTimestamp returns a UTC microsecond-precision write timestamp computed
// inside the lock after verification. When candidate is zero, time.Now().UTC() is sampled in
// place. The result is strictly later than cur.CreatedAt, cur.UpdatedAt, cur.ReopenedAt, every
// locked decision's CreatedAt, and verified.CreatedAt so wall-clock rollbacks never move
// UpdatedAt backward or record DoneAt earlier than the authorizing decision.
func MonotonicTodoRecoveryTimestamp(candidate time.Time, cur TodoRow, decisions []TodoDecisionRow, verified TodoDecisionRow) time.Time {
	if candidate.IsZero() {
		candidate = time.Now().UTC()
	}
	stamp := candidate.UTC().Truncate(time.Microsecond)
	bump := func(floor time.Time) {
		if floor.IsZero() {
			return
		}
		f := floor.UTC().Truncate(time.Microsecond)
		if !stamp.After(f) {
			stamp = f.Add(time.Microsecond)
		}
	}
	bump(cur.CreatedAt)
	bump(cur.UpdatedAt)
	if cur.ReopenedAt != nil {
		bump(*cur.ReopenedAt)
	}
	bump(verified.CreatedAt)
	for _, d := range decisions {
		bump(d.CreatedAt)
	}
	return stamp
}

// RecoverTodoCancellation locks the follow-up, its supervision ledger, active decisions,
// acceptance ask, and all source supervision ledgers referencing it in one transaction.
// The pure verify callback validates the explicit owner cancellation decision and returns
// the verified decision plus the finding item indexes to audit on every source parent.
// Every source audit and the terminal cancel or delete execute atomically together.
func (d *DB) RecoverTodoCancellation(
	ctx context.Context,
	id, reason string,
	version *int64,
	at time.Time,
	remove bool,
	verify func(TodoRow, *TodoSupervisionRow, []TodoDecisionRow, json.RawMessage, []TodoSupervisionRow) (TodoDecisionRow, map[string][]int, error),
) (*TodoRow, []TodoSupervisionRow, error) {
	reason = strings.TrimSpace(reason)
	if utf8.RuneCountInString(reason) > MaxTodoWaitingOnLen {
		return nil, nil, assistantwire.ErrTodoCancelReasonTooLong
	}
	var row *TodoRow
	var updated []TodoSupervisionRow
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		if _, err := lockTodoAppointmentTx(ctx, tx, id); err != nil {
			return err
		}
		cur, edit, err := lockTodoStateEdit(ctx, tx, id, d.todoState)
		if err != nil {
			return err
		}
		if err := checkAppointment(ctx, cur); err != nil {
			return err
		}
		if err := CheckExpectedVersion(version, cur.StateRevision); err != nil {
			return err
		}
		if err := checkOwnerCancelTargetState(cur, edit); err != nil {
			return err
		}
		child, ok, xmin, err := getTodoSupervisionLockedTx(ctx, tx, id)
		if err != nil {
			return err
		}
		if xmin != edit.row.supervisionVersion {
			return ErrTodoSupervisionChanged
		}
		var childSup *TodoSupervisionRow
		if ok {
			childSup = &child
		}
		// Inserts take the todo lock. Fence supersedes_id edits before reading active
		// decisions, including edits against initially hidden rows.
		if _, err := tx.Exec(ctx, "SELECT id FROM todo_decisions WHERE todo_id=$1 ORDER BY id FOR SHARE", id); err != nil {
			return err
		}
		allDecisions, err := listTodoDecisions(ctx, tx, id, true)
		if err != nil {
			return err
		}
		decisions := make([]TodoDecisionRow, 0, len(allDecisions))
		for _, dec := range allDecisions {
			if dec.SupersededBy == "" {
				decisions = append(decisions, dec)
			}
		}
		if err := lockAcceptanceTx(ctx, tx); err != nil {
			return err
		}
		var ask json.RawMessage
		if err := settingmap.LockedEntry(ctx, tx, "assistant.acceptance", id, true, &ask); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		sources, err := lockFollowUpSources(ctx, tx, id, true)
		if err != nil {
			return err
		}
		decision, items, err := verify(*cur, childSup, decisions, ask, sources)
		if err != nil {
			return err
		}
		if len(sources) == 0 || len(items) != len(sources) || decision.TodoID != id || decision.ID == "" {
			return ErrTodoStateConflict
		}
		decision.CreatedAt = decision.CreatedAt.UTC()
		rawDecision, err := json.Marshal(decision)
		if err != nil {
			return err
		}
		stamp := MonotonicTodoRecoveryTimestamp(at, *cur, allDecisions, decision)
		updated = make([]TodoSupervisionRow, 0, len(sources))
		for _, src := range sources {
			indexes := items[src.TodoID]
			if src.TodoID == id || len(indexes) == 0 {
				return ErrTodoSupervisionChanged
			}
			var latest TodoSupervisionRow
			for _, index := range indexes {
				if index < 0 {
					return ErrTodoStateConflict
				}
				latest, err = auditFollowUpTx(ctx, tx, src.TodoID, index, id, rawDecision, decision.ID, stamp, remove)
				if err != nil {
					return err
				}
			}
			updated = append(updated, latest)
		}
		row = cur
		if remove {
			return d.deleteTodoTx(ctx, tx, id)
		}
		if cur.DoneBy == DoneByCancelled {
			return nil // idempotent replay or missing audit backfill after a prior cancellation
		}
		row, err = CancelTodoTx(ctx, tx, id, reason, version, stamp, d.todoState)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	return row, updated, nil
}

// IssueOwnerCancelIntent locks the follow-up and its canonical state edit, fences decisions,
// locks source supervision ledgers in sorted order, and executes plan inside one transaction.
// It passes all decisions (active and superseded) to plan so stale idempotency keys are
// rejected fail-closed. When plan returns insert=true, the server-minted manual cancel-intent
// row is written atomically with updated_at strictly after cur.UpdatedAt and without advancing
// state_revision; when insert=false, the existing active matching row is returned idempotently.
func (d *DB) IssueOwnerCancelIntent(
	ctx context.Context,
	id string,
	version *int64,
	plan func(TodoRow, []TodoDecisionRow, []TodoSupervisionRow) (TodoDecisionRow, bool, error),
) (TodoDecisionRow, bool, error) {
	var saved TodoDecisionRow
	var inserted bool
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		cur, edit, err := lockTodoStateEdit(ctx, tx, id, d.todoState)
		if err != nil {
			return err
		}
		if err := checkAppointment(ctx, cur); err != nil {
			return err
		}
		if err := CheckExpectedVersion(version, cur.StateRevision); err != nil {
			return err
		}
		if err := checkOwnerCancelTargetState(cur, edit); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "SELECT id FROM todo_decisions WHERE todo_id=$1 ORDER BY id FOR SHARE", id); err != nil {
			return err
		}
		decisions, err := listTodoDecisions(ctx, tx, id, true)
		if err != nil {
			return err
		}
		sources, err := lockFollowUpSources(ctx, tx, id, false)
		if err != nil {
			return err
		}
		decision, shouldInsert, err := plan(*cur, decisions, sources)
		if err != nil {
			return err
		}
		if !shouldInsert {
			saved = decision
			return nil
		}
		if decision.TodoID != id || decision.ID == "" || decision.Source != DecisionManual {
			return ErrTodoStateConflict
		}
		decision.CreatedAt = MonotonicTodoRecoveryTimestamp(decision.CreatedAt, *cur, decisions, TodoDecisionRow{})
		written, err := InsertTodoDecisionTx(ctx, tx, decision)
		if err != nil {
			return err
		}
		if !written {
			return ErrTodoStateConflict
		}
		saved = decision
		inserted = true
		return nil
	})
	if err != nil {
		return TodoDecisionRow{}, false, err
	}
	return saved, inserted, nil
}

func lockFollowUpSources(ctx context.Context, tx pgx.Tx, id string, forUpdate bool) ([]TodoSupervisionRow, error) {
	lockClause := "FOR SHARE"
	if forUpdate {
		lockClause = "FOR UPDATE"
	}
	rows, err := tx.Query(ctx, `SELECT todo_id, supervisor, round, updated_at, investigation_findings
		FROM todo_supervision WHERE investigation_findings IS NOT NULL AND (
			investigation_findings->'items' @> jsonb_build_array(jsonb_build_object('disposition',jsonb_build_object('follow_up_todo_id',$1::text)))
			OR investigation_findings->'items' @> jsonb_build_array(jsonb_build_object('disposition',jsonb_build_object('follow_up_todo_ids',jsonb_build_array($1::text)))))
		ORDER BY todo_id `+lockClause, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sources []TodoSupervisionRow
	for rows.Next() {
		var r TodoSupervisionRow
		if err := rows.Scan(&r.TodoID, &r.Supervisor, &r.Round, &r.UpdatedAt, &r.InvestigationFindings); err != nil {
			return nil, err
		}
		sources = append(sources, r)
	}
	return sources, rows.Err()
}

// auditFollowUpTx patches only the owner-abandonment audit maps on item index of parent's
// investigation_findings, preserving disposition, sibling receivers, and unknown fields while
// strictly advancing updated_at for ordinary supervision CAS readers.
func auditFollowUpTx(ctx context.Context, tx pgx.Tx, parent string, index int, childID string, rawDecision []byte, decisionID string, at time.Time, remove bool) (TodoSupervisionRow, error) {
	var r TodoSupervisionRow
	var when, auto, waits, ownerWork, criteria []byte
	err := tx.QueryRow(ctx, `UPDATE todo_supervision
		SET updated_at = GREATEST(updated_at + interval '1 microsecond', $6::timestamptz),
			transfer_intent = transfer_id, transfer_supervisor = supervisor, transfer_source = supervisor_source,
			transfer_updated_at = GREATEST(updated_at + interval '1 microsecond', $6::timestamptz),
			investigation_findings = jsonb_set(
				investigation_findings,
				ARRAY['items', $2::text],
				(
					(investigation_findings->'items'->$2::int)
					|| jsonb_build_object(
						'owner_abandoned_follow_ups',
						COALESCE(investigation_findings->'items'->$2::int->'owner_abandoned_follow_ups', '{}'::jsonb)
							|| jsonb_build_object($3::text, $4::jsonb)
					)
					|| CASE
						WHEN $7 THEN jsonb_build_object(
							'deleted_abandoned_follow_ups',
							COALESCE(investigation_findings->'items'->$2::int->'deleted_abandoned_follow_ups', '{}'::jsonb)
								|| jsonb_build_object($3::text, $5::text)
						)
						WHEN (investigation_findings->'items'->$2::int ? 'deleted_abandoned_follow_ups')
							AND ((investigation_findings->'items'->$2::int->'deleted_abandoned_follow_ups') - $3::text) <> '{}'::jsonb
						THEN jsonb_build_object(
							'deleted_abandoned_follow_ups',
							(investigation_findings->'items'->$2::int->'deleted_abandoned_follow_ups') - $3::text
						)
						ELSE '{}'::jsonb
					END
				)
				- CASE
					WHEN NOT $7
						AND (investigation_findings->'items'->$2::int ? 'deleted_abandoned_follow_ups')
						AND ((investigation_findings->'items'->$2::int->'deleted_abandoned_follow_ups') - $3::text) = '{}'::jsonb
					THEN 'deleted_abandoned_follow_ups'
					ELSE ''
				END
			)
		WHERE todo_id = $1
			AND jsonb_typeof(investigation_findings->'items') = 'array'
			AND $2::int >= 0
			AND $2::int < jsonb_array_length(investigation_findings->'items')
		RETURNING todo_id, supervisor, done_when, expect_minutes, state, round, reviews, auto_review, waits, owner_work, updated_at, criteria, pending_since, supervisor_source, cardless_told_at, investigation_findings, followed_up_at, resumed_at, quiet_until, quiet_since, transfer_id`,
		parent, index, childID, rawDecision, decisionID, at, remove,
	).Scan(&r.TodoID, &r.Supervisor, &when, &r.ExpectMinutes, &r.State, &r.Round, &r.Reviews, &auto, &waits, &ownerWork, &r.UpdatedAt, &criteria, &r.PendingSince, &r.SupervisorSource, &r.CardlessToldAt, &r.InvestigationFindings, &r.FollowedUpAt, &r.ResumedAt, &r.QuietUntil, &r.QuietSince, &r.transferID)
	if errors.Is(err, pgx.ErrNoRows) {
		return TodoSupervisionRow{}, ErrTodoSupervisionChanged
	}
	if err != nil {
		return TodoSupervisionRow{}, err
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
	return r, nil
}
