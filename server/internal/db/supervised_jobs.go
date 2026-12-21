package db

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/bgjobwire"
)

var ErrJobChanged = errors.New("background job changed, read current status and retry")

const jobColumns = `id, supervisor_id, todo_id, title, probe_kind,
    probe_target, probe_spec, poll_interval_sec, step_timeout_sec, max_rest_sec,
    escalate_after_sec, require_cursor_move, enabled, dedup_key, shadow,
    incident_seq, revision, idle_ticks, approved_at, action_hint,
    observed_state, alert_state, reason_code, summary, last_progress_at,
    last_cursor, cursor_changed_at, resume_at, last_polled_at, next_poll_at,
    consecutive_probe_err, incident_key, incident_opened_at, last_notified_at, notify_count,
    acked_at, ack_until, ack_note, escalated_at, completed_notified_at,
    created_at, updated_at, stopped_at, management_mode, config_revision,
    reconcile_suspended, owner_binding, latest_reason_code`

// HistorySupervisedJobs returns every built-in history registration, including
// disabled and completed rows, so reconciliation can adopt the exact identity
// instead of relying on the partial unique index to hide older candidates.
func (d *DB) HistorySupervisedJobs(ctx context.Context) ([]bgjobwire.Job, error) {
	rows, err := d.pool.Query(ctx, `SELECT `+jobColumns+` FROM supervised_jobs
 WHERE probe_kind='builtin' AND probe_target='kb_history'
 ORDER BY created_at,id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[bgjobwire.Job])
}

// SupervisorJobs scopes the inventory at the query, including closed jobs
// so a supervisor can recover an ID after a restart.
func (d *DB) SupervisorJobs(ctx context.Context, owner bgjobwire.SupervisorID) ([]bgjobwire.Job, error) {
	rows, err := d.pool.Query(ctx, `SELECT `+jobColumns+` FROM supervised_jobs WHERE supervisor_id=$1 ORDER BY created_at DESC,id`, owner)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[bgjobwire.Job])
}

func (d *DB) SupervisedJob(ctx context.Context, id bgjobwire.JobID) (bgjobwire.Job, error) {
	rows, err := d.pool.Query(ctx, `SELECT `+jobColumns+` FROM supervised_jobs WHERE id=$1`, id)
	if err != nil {
		return bgjobwire.Job{}, err
	}
	return pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[bgjobwire.Job])
}

// SupervisedJobByDedupKey finds the newest registration for a probe identity.
// Discovery treats any historical row as evidence that the operator already
// owns or removed that line; it never recreates a disabled or completed row.
func (d *DB) SupervisedJobByDedupKey(ctx context.Context, key string) (bgjobwire.Job, error) {
	rows, err := d.pool.Query(ctx, `SELECT `+jobColumns+` FROM supervised_jobs
 WHERE dedup_key=$1 ORDER BY created_at DESC, id DESC LIMIT 1`, key)
	if err != nil {
		return bgjobwire.Job{}, err
	}
	defer rows.Close()
	return pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[bgjobwire.Job])
}

// DueSupervisedJobs also picks up a terminal observation whose outbox write
// did not finish before a handover. It never reopens a completed job.
func (d *DB) DueSupervisedJobs(ctx context.Context, now time.Time, source string) ([]bgjobwire.Job, error) {
	query := `SELECT ` + jobColumns + ` FROM supervised_jobs WHERE enabled AND
 (observed_state <> 'completed' OR (NOT shadow AND completed_notified_at IS NULL)) AND `
	var arg any = now
	if source != "" {
		query += `probe_kind='builtin' AND probe_target='kb_history' AND probe_spec->>'source'=$1`
		arg = source
	} else {
		query += `next_poll_at <= $1`
	}
	rows, err := d.pool.Query(ctx, query+` ORDER BY next_poll_at,id LIMIT 64`, arg)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[bgjobwire.Job])
}

// SupervisedJobsWritable checks the live epoch before doing any probe work.
func (d *DB) SupervisedJobsWritable(ctx context.Context) error {
	lease := d.WriterLease()
	if lease == nil {
		return ErrWriterLeaseLost
	}
	return d.Transaction(ctx, func(tx pgx.Tx) error { return d.checkWriterLeaseTx(ctx, tx, lease) })
}

// SaveSupervisedJob inserts at revision zero and otherwise compares and
// advances the exact version read before the probe. Never resurrect a stale row.
func (d *DB) SaveSupervisedJob(ctx context.Context, j bgjobwire.Job) error {
	lease := d.WriterLease()
	if lease == nil {
		return ErrWriterLeaseLost
	}
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := d.checkWriterLeaseTx(ctx, tx, lease); err != nil {
			return err
		}
		args := []any{j.ID, j.SupervisorID, j.TodoID, j.Title, j.ProbeKind,
			j.ProbeTarget, j.ProbeSpec, j.PollIntervalSec, j.StepTimeoutSec, j.MaxRestSec,
			j.EscalateAfterSec, j.RequireCursorMove, j.Enabled, j.DedupKey, j.Shadow,
			j.IncidentSeq, j.Revision, j.IdleTicks, j.ApprovedAt, j.ActionHint,
			j.ObservedState, j.AlertState, j.ReasonCode, j.Summary, j.LastProgressAt,
			j.LastCursor, j.CursorChangedAt, j.ResumeAt, j.LastPolledAt, j.NextPollAt,
			j.ConsecutiveProbeErr, j.IncidentKey, j.IncidentOpenedAt, j.LastNotifiedAt, j.NotifyCount,
			j.AckedAt, j.AckUntil, j.AckNote, j.EscalatedAt, j.CompletedNotifiedAt,
			j.CreatedAt, j.UpdatedAt, j.StoppedAt, managementMode(j.ManagementMode), j.ConfigRevision,
			j.ReconcileSuspended, j.OwnerBinding, j.LatestReasonCode}
		if j.Revision == 0 {
			_, err := tx.Exec(ctx, `INSERT INTO supervised_jobs (`+jobColumns+`) VALUES (
 $1, $2, $3, $4, $5, $6, $7, $8, $9, $10,
    $11, $12, $13, $14, $15, $16, $17::bigint+1, $18, $19, $20,
    $21, $22, $23, $24, $25, $26, $27, $28, $29, $30,
    $31, $32, $33, $34, $35, $36, $37, $38, $39, $40,
    $41, $42, $43, $44, $45, $46, $47, $48)`, args...)
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE supervised_jobs SET
 supervisor_id=$2, todo_id=$3, title=$4,
    probe_kind=$5, probe_target=$6, probe_spec=$7,
    poll_interval_sec=$8, step_timeout_sec=$9, max_rest_sec=$10,
    escalate_after_sec=$11, require_cursor_move=$12, enabled=$13,
    dedup_key=$14, shadow=$15, incident_seq=$16,
    revision=revision+1, idle_ticks=$18, approved_at=$19,
    action_hint=$20, observed_state=$21, alert_state=$22,
    reason_code=$23, summary=$24, last_progress_at=$25,
    last_cursor=$26, cursor_changed_at=$27, resume_at=$28,
    last_polled_at=$29, next_poll_at=$30, consecutive_probe_err=$31,
    incident_key=$32, incident_opened_at=$33, last_notified_at=$34,
    notify_count=$35, acked_at=$36, ack_until=$37,
    ack_note=$38, escalated_at=$39, completed_notified_at=$40,
    created_at=$41, updated_at=$42, stopped_at=$43, management_mode=$44,
    config_revision=$45, reconcile_suspended=$46, owner_binding=$47,
    latest_reason_code=$48
 WHERE id=$1 AND revision=$17`, args...)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrJobChanged
		}
		return err
	})
}

// managementMode keeps zero-value writes from older callers consistent with
// the column's expansion default.
func managementMode(mode string) string {
	if mode == "" {
		return "manual"
	}
	return mode
}

// WakeSupervisedJobs changes scheduling only. Fence stale observations with
// the same revision and writer lease used by normal job edits.
func (d *DB) WakeSupervisedJobs(ctx context.Context, h bgjobwire.JobHint) error {
	lease := d.WriterLease()
	if lease == nil {
		return ErrWriterLeaseLost
	}
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := d.checkWriterLeaseTx(ctx, tx, lease); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE supervised_jobs SET next_poll_at=now(),revision=revision+1
 WHERE enabled AND observed_state <> 'completed' AND probe_kind='extension_rpc'
 AND probe_target=$1 AND probe_spec->>'job_key'=$2 AND next_poll_at>now()`, h.ExtensionID, h.JobKey)
		return err
	})
}
