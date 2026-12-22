package db

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// A dispatch transfer uses the existing handoff as its durable fence. The
// context carries the operation through launch and link, never over the wire.
type dispatchTransfer struct{ todo, id string }
type dispatchTransferKey struct{}
type dispatchWriter struct{ todo, machine, session string }

func WithDispatchWriter(ctx context.Context, todo, machine, session string) context.Context {
	return context.WithValue(ctx, dispatchWriter{}, dispatchWriter{todo, machine, session})
}

func lockDispatchRun(ctx context.Context, tx pgx.Tx, todo string) (TodoRun, error) {
	var run TodoRun
	err := tx.QueryRow(ctx, `SELECT reopen_epoch,run_epoch FROM todos WHERE id=$1 AND done_at IS NULL FOR UPDATE`, todo).Scan(&run.ReopenEpoch, &run.RunEpoch)
	return run, err
}

// DispatchRequirements reads the inputs before the host's final policy check.
// Reservation compares this digest again under the membership lock.
func (d *DB) DispatchRequirements(ctx context.Context, todo string) (string, error) {
	var digest string
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		if _, err := lockDispatchRun(ctx, tx, todo); err != nil {
			return err
		}
		var err error
		digest, err = dispatchRequirements(ctx, tx, todo)
		return err
	})
	return digest, err
}

func dispatchRequirements(ctx context.Context, tx pgx.Tx, todo string) (string, error) {
	var row TodoRow
	if err := tx.QueryRow(ctx, `SELECT title,notes,project FROM todos WHERE id=$1`, todo).Scan(&row.Title, &row.Notes, &row.Project); err != nil {
		return "", err
	}
	decisions, err := ListTodoDecisionsTx(ctx, tx, todo)
	if err != nil {
		return "", err
	}
	return TodoVisualMaterialHash(TodoMaterialHash(&row), decisions), nil
}

// Match the immutable brief or the last scope event, not unrelated changes to
// estimates or progress. Lock both rows through the membership/write commit.
func checkDispatchScope(ctx context.Context, tx pgx.Tx, todo, revision, expected string) error {
	digest, err := dispatchRequirements(ctx, tx, todo)
	if err != nil {
		return err
	}
	if expected == "" || digest != expected {
		return ErrTodoRunChanged
	}
	var id, stamp string
	err = tx.QueryRow(ctx, `SELECT b.id, COALESCE((SELECT e->>'at'
 FROM jsonb_array_elements(b.state->'log') WITH ORDINALITY AS events(e,n)
 WHERE e->>'kind'='scope' ORDER BY n DESC LIMIT 1),b.brief->>'created_at')
 FROM task_brief_todos l JOIN task_briefs b ON b.id=l.brief_id
 WHERE l.todo_id=$1 FOR SHARE OF l,b`, todo).Scan(&id, &stamp)
	if err != nil {
		return err
	}
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil || revision != id+"@"+at.UTC().Format(time.RFC3339Nano) {
		return ErrTodoRunChanged
	}
	return nil
}

func soleDispatchAgent(ctx context.Context, tx pgx.Tx, todo, machine, session string) error {
	var n int
	var matches bool
	err := tx.QueryRow(ctx, `SELECT count(*),COALESCE(bool_and(machine_id=$2 AND session_id=$3),false)
 FROM todo_agents WHERE todo_id=$1 AND released_at IS NULL AND dismissed_at IS NULL AND start_error=''`, todo, machine, session).Scan(&n, &matches)
	if err != nil {
		return err
	}
	if n != 1 || !matches || machine == "" || session == "" {
		return ErrTodoRunChanged
	}
	return nil
}

// ReserveDispatch revokes the predecessor before stop/start I/O. A lost
// acknowledgement leaves the fence closed, including across manager restart.
func (d *DB) ReserveDispatch(ctx context.Context, todo, id, machine, session, revision, requirements string, expected TodoRun) (context.Context, error) {
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		run, err := lockDispatchRun(ctx, tx, todo)
		if err != nil {
			return err
		}
		if run != expected {
			return ErrTodoRunChanged
		}
		if err := soleDispatchAgent(ctx, tx, todo, machine, session); err != nil {
			return err
		}
		if err := checkDispatchScope(ctx, tx, todo, revision, requirements); err != nil {
			return err
		}
		old, err := dispatchFence(ctx, tx, todo, run)
		if err != nil {
			return err
		}
		if old != nil {
			if old.DeliveryStatus != "accepted" || old.TargetMachine != machine || old.TargetSession != session {
				return ErrTodoRunChanged
			}
			if _, err := tx.Exec(ctx, `UPDATE todo_context_handoffs SET metadata=metadata-'dispatch_current' WHERE id=$1`, old.ID); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE todo_context_handoffs SET metadata=metadata || jsonb_build_object(
 'dispatch_epoch',jsonb_build_array($6::bigint,$7::bigint),'dispatch_current',true,'dispatch_requirements',$8::text)
 WHERE id=$1 AND todo_id=$2 AND source_machine=$3 AND source_session=$4 AND brief_revision=$5
 AND delivery_status='pending' AND NOT metadata ? 'dispatch_epoch'`, id, todo, machine, session, revision, run.ReopenEpoch, run.RunEpoch, requirements)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrTodoRunChanged
		}
		return nil
	})
	if err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, dispatchTransferKey{}, dispatchTransfer{todo, id}), nil
}

type dispatchOwner struct {
	TodoContextHandoffRow
	requirements string
}

func dispatchFence(ctx context.Context, tx pgx.Tx, todo string, run TodoRun) (*dispatchOwner, error) {
	row := new(dispatchOwner)
	err := tx.QueryRow(ctx, `SELECT id,brief_revision,source_machine,source_session,target_machine,target_session,delivery_status,metadata->>'dispatch_requirements'
 FROM todo_context_handoffs
 WHERE todo_id=$1 AND metadata ? 'dispatch_current'
 AND metadata->'dispatch_epoch'=jsonb_build_array($2::bigint,$3::bigint) FOR UPDATE`, todo, run.ReopenEpoch, run.RunEpoch).Scan(&row.ID, &row.BriefRevision, &row.SourceMachine, &row.SourceSession, &row.TargetMachine, &row.TargetSession, &row.DeliveryStatus, &row.requirements)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return row, err
}

// Called after the membership upsert, in its transaction. A competing link
// rolls back unless the exact pending transfer owns this write.
func checkDispatchLink(ctx context.Context, tx pgx.Tx, todo, machine, session string) error {
	token, _ := ctx.Value(dispatchTransferKey{}).(dispatchTransfer)
	var run TodoRun
	if err := tx.QueryRow(ctx, `SELECT reopen_epoch,run_epoch FROM todos WHERE id=$1 FOR UPDATE`, todo).Scan(&run.ReopenEpoch, &run.RunEpoch); err != nil {
		return err
	}
	h, err := dispatchFence(ctx, tx, todo, run)
	if err != nil {
		return err
	}
	if h == nil && token.id == "" {
		return rejectRetiredSession(ctx, tx, todo, machine, session, "")
	}
	if h == nil || token.todo != todo || token.id != h.ID || h.DeliveryStatus != "pending" || (machine == h.SourceMachine && session == h.SourceSession) || h.TargetSession != "" && (h.TargetMachine != machine || h.TargetSession != session) {
		return ErrTodoRunChanged
	}
	if err := rejectRetiredSession(ctx, tx, todo, machine, session, h.ID); err != nil {
		return err
	}
	if err := soleDispatchAgent(ctx, tx, todo, machine, session); err != nil {
		return err
	}
	if err := checkDispatchScope(ctx, tx, todo, h.BriefRevision, h.requirements); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE todo_context_handoffs SET target_machine=$2,target_session=$3,
 metadata=metadata || '{"dispatch_linked":true}'::jsonb WHERE id=$1`, h.ID, machine, session)
	return err
}

// A recycled session has no independent writer generation on the wire.
// Do not let its old replies impersonate a later successor.
func rejectRetiredSession(ctx context.Context, tx pgx.Tx, todo, machine, session, current string) error {
	var stale bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM todo_context_handoffs
 WHERE todo_id=$1 AND id<>$4 AND metadata ? 'dispatch_epoch' AND
 ((source_machine=$2 AND source_session=$3) OR (target_machine=$2 AND target_session=$3)))`, todo, machine, session, current).Scan(&stale)
	if stale {
		return ErrTodoRunChanged
	}
	return err
}

func checkDispatchWriter(ctx context.Context, tx pgx.Tx, todo, machine, session string) error {
	var run TodoRun
	var done bool
	err := tx.QueryRow(ctx, `SELECT reopen_epoch,run_epoch,done_at IS NOT NULL FROM todos WHERE id=$1 FOR UPDATE`, todo).Scan(&run.ReopenEpoch, &run.RunEpoch, &done)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	h, err := dispatchFence(ctx, tx, todo, run)
	if err != nil {
		return err
	}
	if h == nil {
		return rejectRetiredSession(ctx, tx, todo, machine, session, "")
	}
	if done || h.DeliveryStatus != "accepted" || machine != h.TargetMachine || session != h.TargetSession {
		return ErrTodoRunChanged
	}
	if err := soleDispatchAgent(ctx, tx, todo, machine, session); err != nil {
		return err
	}
	return checkDispatchScope(ctx, tx, todo, h.BriefRevision, h.requirements)
}

// settleDispatch runs with the todo locked. Only the linked successor may
// confirm a transfer. An ambiguous result never grants either party a write.
func (d *DB) settleDispatch(ctx context.Context, token dispatchTransfer, machine, session, agent, status, detail string, at time.Time) (*TodoContextHandoffRow, error) {
	var result *TodoContextHandoffRow
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		run, err := lockDispatchRun(ctx, tx, token.todo)
		if err != nil {
			return err
		}
		h, err := dispatchFence(ctx, tx, token.todo, run)
		if err != nil {
			return err
		}
		if h == nil || h.ID != token.id {
			return ErrTodoRunChanged
		}
		if h.DeliveryStatus == "accepted" {
			if status != "accepted" || h.TargetMachine != machine || h.TargetSession != session {
				return ErrTodoRunChanged
			}
			result, err = scanTodoContextHandoff(tx.QueryRow(ctx, `SELECT `+todoContextHandoffCols+` FROM todo_context_handoffs WHERE id=$1`, token.id))
			return err
		}
		if h.DeliveryStatus != "pending" && !(h.DeliveryStatus == "unknown" && status == "accepted") {
			return ErrTodoRunChanged
		}
		if status == "accepted" {
			if h.TargetMachine != machine || h.TargetSession != session {
				return ErrTodoRunChanged
			}
			if err := soleDispatchAgent(ctx, tx, token.todo, machine, session); err != nil {
				return err
			}
			if err := checkDispatchScope(ctx, tx, token.todo, h.BriefRevision, h.requirements); err != nil {
				return err
			}
		}
		result, err = scanTodoContextHandoff(tx.QueryRow(ctx, `UPDATE todo_context_handoffs SET
 delivery_status=$2,delivery_error=$3,updated_at=$4,
 delivered_at=CASE WHEN $2='accepted' THEN $4::timestamptz ELSE NULL END,
 target_agent=CASE WHEN $5<>'' THEN $5 ELSE target_agent END
 WHERE id=$1 AND ($2 <> 'accepted' OR metadata ? 'dispatch_linked') RETURNING `+todoContextHandoffCols, token.id, status, detail, at, agent))
		return err
	})
	return result, err
}

// RecoverDispatch never retries a launch. The linked marker is committed by
// the same transaction as the successor membership, not the launch reply.
func (d *DB) RecoverDispatch(ctx context.Context, todo, id, machine, session string) error {
	_, err := d.settleDispatch(ctx, dispatchTransfer{todo, id}, machine, session, "", "accepted", "", time.Now())
	return err
}

// AuthorizeDispatchReport rejects stale senders before non-transactional
// notifications. Each durable write repeats the check under the same row lock.
func AuthorizeDispatchReport(ctx context.Context, store any, todo, machine, session string) (context.Context, error) {
	ctx = WithDispatchWriter(ctx, todo, machine, session)
	if d, ok := store.(interface {
		CheckDispatchWriter(context.Context, string, string, string) error
	}); ok {
		return ctx, d.CheckDispatchWriter(ctx, todo, machine, session)
	}
	return ctx, nil
}

func (d *DB) CheckDispatchWriter(ctx context.Context, todo, machine, session string) error {
	return d.Transaction(ctx, func(tx pgx.Tx) error { return checkDispatchWriter(ctx, tx, todo, machine, session) })
}
