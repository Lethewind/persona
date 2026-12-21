package repositorystore

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// ReclaimCandidates includes old cross-machine operations. Aliases of the
// same physical receipt never authorize a second cleanup.
func (d *Store) ReclaimCandidates(ctx context.Context, manager string, window taskworkspace.ReclaimWindow) ([]taskworkspace.ReclaimCandidate, error) {
	var candidates []taskworkspace.ReclaimCandidate
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT o.revision, o.record, t.done_at
			FROM task_workspace_operations o JOIN todos t ON t.id=o.todo_id
			WHERE o.record->'plan'->'source'->>'manager'=$1 AND t.done_at IS NOT NULL
			  AND (o.record ? 'reclaim_claim' OR (t.done_at BETWEEN $2 AND $3
			    AND COALESCE(NULLIF(o.record->>'node_operation_id',''), o.operation_id)=o.operation_id
			    AND NOT EXISTS (SELECT 1 FROM task_workspace_operations successor
			      WHERE successor.todo_id=o.todo_id AND successor.workspace_id=o.workspace_id
			        AND successor.record->>'previous_operation_id'=o.operation_id
			        AND successor.record->>'node_operation_id'=successor.operation_id)
			    AND o.record->>'state' IN ('ready','cancelled','failed','cleaning')))
			ORDER BY t.done_at, o.operation_id`, manager, window.Setting.Since, window.Cutoff)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r taskworkspace.Record
			var raw []byte
			var revision int64
			var closed time.Time
			if err := rows.Scan(&revision, &raw, &closed); err != nil {
				return err
			}
			if err := json.Unmarshal(raw, &r); err != nil {
				return err
			}
			if r.ReclaimPaused(closed) {
				continue
			}
			r.InferLegacyOrigins()
			r.Revision = revision
			candidates = append(candidates, taskworkspace.NewReclaimCandidate(r, closed))
		}
		return rows.Err()
	})
	return candidates, err
}

func lockReclaimCandidate(ctx context.Context, tx pgx.Tx, candidate taskworkspace.ReclaimCandidate) (*taskworkspace.Record, error) {
	old, closedAt := candidate.Snapshot()
	todo, op := old.Plan.Source.TodoID, old.OperationID
	var closed *time.Time
	err := tx.QueryRow(ctx, `SELECT done_at FROM todos WHERE id=$1 FOR UPDATE`, todo).Scan(&closed)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (closed == nil || !closed.Equal(closedAt)) {
		return nil, workspaceProblem("not_ready", op)
	}
	if err != nil {
		return nil, err
	}
	r, err := readTaskWorkspace(ctx, tx, todo, op)
	if err == nil && (r == nil || r.Revision != old.Revision || r.Plan.Source.Manager != old.Plan.Source.Manager) {
		return nil, workspaceProblem("revision_conflict", op)
	}
	return r, err
}

// ClaimWorkspaceReclaim serializes with reopening and use admission on the
// todo row. The transaction ends before the Manager calls the Node.
func (d *Store) ClaimWorkspaceReclaim(ctx context.Context, candidate taskworkspace.ReclaimCandidate, window taskworkspace.ReclaimWindow) (*taskworkspace.Record, []taskworkspace.MergeProof, error) {
	return d.claimWorkspaceReclaim(ctx, candidate, window, nil, 0, time.Time{})
}

func (d *Store) ClaimSelectedWorkspaceReclaim(ctx context.Context, candidate taskworkspace.ReclaimCandidate, window taskworkspace.ReclaimWindow, selected []repositorywire.StorageTarget, reopenEpoch int64, now time.Time) (*taskworkspace.Record, []taskworkspace.MergeProof, error) {
	if len(selected) == 0 {
		return nil, nil, workspaceProblem("invalid_input", "")
	}
	return d.claimWorkspaceReclaim(ctx, candidate, window, selected, reopenEpoch, now)
}

func (d *Store) claimWorkspaceReclaim(ctx context.Context, candidate taskworkspace.ReclaimCandidate, window taskworkspace.ReclaimWindow, selected []repositorywire.StorageTarget, reopenEpoch int64, now time.Time) (*taskworkspace.Record, []taskworkspace.MergeProof, error) {
	var claimed *taskworkspace.Record
	var merges []taskworkspace.MergeProof
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		r, err := lockReclaimCandidate(ctx, tx, candidate)
		if err != nil {
			return err
		}
		_, closedAt := candidate.Snapshot()
		eligible := window.Includes(closedAt) && !r.ReclaimPaused(closedAt)
		if selected != nil {
			var currentEpoch int64
			if err := tx.QueryRow(ctx, `SELECT reopen_epoch FROM todos WHERE id=$1`, r.Plan.Source.TodoID).Scan(&currentEpoch); err != nil {
				return err
			}
			eligible = currentEpoch == reopenEpoch && !closedAt.After(window.Cutoff) && r.ReclaimClaim == nil
		}
		if !eligible || !r.OnlyLaunchUses() || r.NodeOperationID != "" && r.NodeOperationID != r.OperationID {
			return workspaceProblem("not_ready", r.OperationID)
		}
		if r.ReclaimClaim != nil && r.ReclaimClaim.Attempt < 0 {
			return workspaceProblem("operation_busy", r.OperationID)
		}
		var setting taskworkspace.RetentionSetting
		if err := tx.QueryRow(ctx, `SELECT value FROM settings WHERE key=$1 FOR SHARE`, taskworkspace.RetentionSettingKey).Scan(&setting); err != nil &&
			!(selected != nil && errors.Is(err, pgx.ErrNoRows)) {
			return err
		}
		if setting.Override != window.Setting.Override || !setting.Since.Equal(window.Setting.Since) {
			return workspaceProblem("retention_changed", r.OperationID)
		}
		switch r.State {
		case "ready", "cancelled", "failed", "cleaning":
		case "removed":
			if selected == nil {
				return workspaceProblem("not_ready", r.OperationID)
			}
		default:
			return workspaceProblem("not_ready", r.OperationID)
		}
		if r.ReclaimClaim == nil {
			r.Revision++
			r.ReclaimClaim = &taskworkspace.ReclaimClaim{Attempt: r.Revision, PriorState: repositorywire.WorkspaceReclaimPriorState(r.State)}
			if selected != nil {
				r.ReclaimClaim.Attempt = -r.Revision
				r.ReclaimClaim.Selected = selected
				r.ReclaimClaim.StartedAt = now
			}
			r.State = "cleaning"
			if err := writeTaskWorkspace(ctx, tx, r); err != nil {
				return err
			}
		}
		merges, err = workspaceDeliveryProofs(ctx, tx, r)
		claimed = r
		return err
	})
	return claimed, merges, err
}

// SaveWorkspaceReclaim records the Node's refusal or progress without making
// the worktree unlaunchable after a skip. An uncertain reply keeps the fence.
func (d *Store) SaveWorkspaceReclaim(ctx context.Context, candidate taskworkspace.ReclaimCandidate, reply taskworkspace.Record) error {
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		r, err := lockReclaimCandidate(ctx, tx, candidate)
		if err != nil {
			return err
		}
		_, closed := candidate.Snapshot()
		r.ApplyReclaimReply(closed, reply)
		return writeTaskWorkspace(ctx, tx, r)
	})
}
