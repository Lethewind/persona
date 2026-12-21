package db

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Prepared approval lifecycle states stored in prepared_approvals.state (#21461).
const (
	PreparedApprovalComposing = "composing"
	PreparedApprovalPending   = "pending"
	PreparedApprovalExecuting = "executing"
	PreparedApprovalCompleted = "completed"
	PreparedApprovalDenied    = "denied"
	PreparedApprovalCancelled = "cancelled"
	PreparedApprovalWithdrawn = "withdrawn"
	PreparedApprovalExpired   = "expired"
	PreparedApprovalFailed    = "failed"
	PreparedApprovalUncertain = "uncertain"
)

// PreparedApprovalLifecycle holds the durable lifecycle state and same-origin
// tracking fields for one prepared_approvals row.
type PreparedApprovalLifecycle struct {
	InteractionID    string
	CreatedAt        time.Time
	ExpiresAt        time.Time
	UpdatedAt        time.Time
	Family           string
	ToolName         string
	MachineID        string
	SessionID        string
	LogicalMachine   string
	LogicalSession   string
	TargetKey        string
	DraftPayloadHash string
	OutboundEventID  string
	SendID           string
	IdempotencyToken string
	State            string
	WithdrawReason   string
	Envelope         []byte
	// DBNow is the Postgres clock_timestamp() captured when this row was read (non-persisted).
	DBNow time.Time
}

const preparedApprovalLifecycleColumns = `interaction_id, created_at, expires_at, updated_at, family, tool_name,
	machine_id, session_id, logical_machine, logical_session, target_key,
	draft_payload_hash, outbound_event_id, send_id, idempotency_token,
	state, withdraw_reason, envelope, clock_timestamp()`

func scanPreparedApprovalLifecycle(row pgx.Row) (PreparedApprovalLifecycle, error) {
	var rec PreparedApprovalLifecycle
	err := row.Scan(
		&rec.InteractionID, &rec.CreatedAt, &rec.ExpiresAt, &rec.UpdatedAt, &rec.Family, &rec.ToolName,
		&rec.MachineID, &rec.SessionID, &rec.LogicalMachine, &rec.LogicalSession, &rec.TargetKey,
		&rec.DraftPayloadHash, &rec.OutboundEventID, &rec.SendID, &rec.IdempotencyToken,
		&rec.State, &rec.WithdrawReason, &rec.Envelope, &rec.DBNow,
	)
	if err != nil {
		return PreparedApprovalLifecycle{}, err
	}
	rec.CreatedAt = rec.CreatedAt.UTC()
	rec.ExpiresAt = rec.ExpiresAt.UTC()
	rec.UpdatedAt = rec.UpdatedAt.UTC()
	rec.DBNow = rec.DBNow.UTC()
	return rec, nil
}

const preparedApprovalExpiresAtSQL = `CASE WHEN $3::bigint IS NULL THEN '0001-01-01 00:00:00+00'::timestamptz ELSE clock_timestamp() + ($3::bigint * interval '1 microsecond') END`

func (d *DB) preparedApprovalTTLMicros(expiresAt time.Time) *int64 {
	if expiresAt.IsZero() {
		return nil
	}
	now := time.Now()
	if d.nowFn != nil {
		now = d.nowFn()
	}
	us := expiresAt.Sub(now).Microseconds()
	return &us
}

// SavePreparedApproval persists a durable prepared approval descriptor in pending state.
// An existing active (composing, pending, or executing) row under the same interaction_id is never overwritten.
func (d *DB) SavePreparedApproval(
	ctx context.Context,
	interactionID string,
	createdAt, expiresAt time.Time,
	family, toolName, machineID, sessionID, idempotencyToken string,
	envelope []byte,
) error {
	return d.SavePreparedApprovalTracked(ctx, PreparedApprovalLifecycle{
		InteractionID:    interactionID,
		CreatedAt:        createdAt,
		ExpiresAt:        expiresAt,
		Family:           family,
		ToolName:         toolName,
		MachineID:        machineID,
		SessionID:        sessionID,
		IdempotencyToken: idempotencyToken,
		Envelope:         envelope,
	})
}

// SavePreparedApprovalTracked persists a durable prepared approval descriptor in pending state
// together with its logical-origin and coalescing metadata. An existing active (composing,
// pending, or executing) or permanently withdrawn row under the same interaction_id is never overwritten.
func (d *DB) SavePreparedApprovalTracked(ctx context.Context, rec PreparedApprovalLifecycle) error {
	if rec.InteractionID == "" || rec.Family == "" || rec.ToolName == "" || rec.IdempotencyToken == "" || len(rec.Envelope) == 0 {
		return errors.New("incomplete prepared approval record")
	}
	var affected int64
	err := d.fencedWrite(ctx, "prepared_approvals", func(ctx context.Context, q writerFenceQuerier) error {
		tag, err := q.Exec(ctx, `
		INSERT INTO prepared_approvals (
			interaction_id, created_at, expires_at, family, tool_name,
			machine_id, session_id, idempotency_token, state, envelope,
			logical_machine, logical_session, target_key, draft_payload_hash,
			outbound_event_id, send_id, withdraw_reason, updated_at
		) VALUES ($1, $2, `+preparedApprovalExpiresAtSQL+`, $4, $5, $6, $7, $8, 'pending', $9::jsonb, $10, $11, $12, $13, $14, $15, '', clock_timestamp())
		ON CONFLICT (interaction_id) DO UPDATE SET
			created_at = EXCLUDED.created_at,
			expires_at = EXCLUDED.expires_at,
			family = EXCLUDED.family,
			tool_name = EXCLUDED.tool_name,
			machine_id = EXCLUDED.machine_id,
			session_id = EXCLUDED.session_id,
			idempotency_token = EXCLUDED.idempotency_token,
			state = 'pending',
			envelope = EXCLUDED.envelope,
			logical_machine = EXCLUDED.logical_machine,
			logical_session = EXCLUDED.logical_session,
			target_key = EXCLUDED.target_key,
			draft_payload_hash = EXCLUDED.draft_payload_hash,
			outbound_event_id = EXCLUDED.outbound_event_id,
			send_id = EXCLUDED.send_id,
			withdraw_reason = '',
			updated_at = clock_timestamp()
		WHERE prepared_approvals.created_at < EXCLUDED.created_at
		  AND prepared_approvals.state NOT IN ('composing', 'pending', 'executing', 'withdrawn', 'uncertain')`,
			rec.InteractionID, rec.CreatedAt.UTC(), d.preparedApprovalTTLMicros(rec.ExpiresAt), rec.Family, rec.ToolName,
			rec.MachineID, rec.SessionID, rec.IdempotencyToken, rec.Envelope,
			rec.LogicalMachine, rec.LogicalSession, rec.TargetKey, rec.DraftPayloadHash,
			rec.OutboundEventID, rec.SendID,
		)
		if err != nil {
			return err
		}
		affected = tag.RowsAffected()
		return nil
	})
	if err != nil {
		return fmt.Errorf("save prepared approval %s: %w", rec.InteractionID, err)
	}
	if affected != 1 {
		return fmt.Errorf("prepared approval %s already has an active or newer occurrence", rec.InteractionID)
	}
	return nil
}

// ReservePreparedApprovalComposing reserves an async approval row in 'composing' state before
// returning its interaction_id to the caller so same-origin withdrawal and D2 coalescing can
// fence publication before the card appears.
func (d *DB) ReservePreparedApprovalComposing(ctx context.Context, rec PreparedApprovalLifecycle) error {
	if rec.InteractionID == "" || rec.Family == "" || rec.ToolName == "" || rec.IdempotencyToken == "" {
		return errors.New("incomplete composing prepared approval record")
	}
	envelope := rec.Envelope
	if len(envelope) == 0 {
		envelope = []byte(`{}`)
	}
	var affected int64
	err := d.fencedWrite(ctx, "prepared_approvals", func(ctx context.Context, q writerFenceQuerier) error {
		tag, err := q.Exec(ctx, `
		INSERT INTO prepared_approvals (
			interaction_id, created_at, expires_at, family, tool_name,
			machine_id, session_id, idempotency_token, state, envelope,
			logical_machine, logical_session, target_key, draft_payload_hash,
			outbound_event_id, send_id, withdraw_reason, updated_at
		) VALUES ($1, $2, `+preparedApprovalExpiresAtSQL+`, $4, $5, $6, $7, $8, 'composing', $9::jsonb, $10, $11, $12, $13, $14, $15, '', clock_timestamp())
		ON CONFLICT (interaction_id) DO NOTHING`,
			rec.InteractionID, rec.CreatedAt.UTC(), d.preparedApprovalTTLMicros(rec.ExpiresAt), rec.Family, rec.ToolName,
			rec.MachineID, rec.SessionID, rec.IdempotencyToken, envelope,
			rec.LogicalMachine, rec.LogicalSession, rec.TargetKey, rec.DraftPayloadHash,
			rec.OutboundEventID, rec.SendID,
		)
		if err != nil {
			return err
		}
		affected = tag.RowsAffected()
		return nil
	})
	if err != nil {
		return fmt.Errorf("reserve composing prepared approval %s: %w", rec.InteractionID, err)
	}
	if affected != 1 {
		return fmt.Errorf("prepared approval %s already exists", rec.InteractionID)
	}
	return nil
}

// CancelComposingPreparedApproval atomically transitions an orphaned or aborted 'composing'
// row to 'cancelled'. It never touches a row that has already promoted to 'pending' or ended.
func (d *DB) CancelComposingPreparedApproval(ctx context.Context, interactionID string, createdAt time.Time) (bool, error) {
	if interactionID == "" {
		return false, nil
	}
	var cancelled bool
	err := d.fencedWrite(ctx, "prepared_approvals", func(ctx context.Context, q writerFenceQuerier) error {
		var state string
		err := q.QueryRow(ctx, `
		UPDATE prepared_approvals
		SET state = 'cancelled', updated_at = clock_timestamp()
		WHERE interaction_id = $1
		  AND created_at = $2
		  AND state = 'composing'
		RETURNING state`,
			interactionID, createdAt.UTC(),
		).Scan(&state)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		cancelled = true
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("cancel composing prepared approval %s: %w", interactionID, err)
	}
	return cancelled, nil
}

// ReservePreparedApprovalComposingChecked serializes per logical-origin check-and-reserve in a
// short Postgres transaction with pg_advisory_xact_lock so concurrent identical message_send
// callers across goroutines or manager processes produce at most one active card.
// Expiry is evaluated against Postgres clock_timestamp(); now is retained for interface compatibility.
func (d *DB) ReservePreparedApprovalComposingChecked(
	ctx context.Context,
	rec PreparedApprovalLifecycle,
	logicalMachines []string,
	allowReplaceID string,
	now time.Time,
) (bySendID *PreparedApprovalLifecycle, byHash *PreparedApprovalLifecycle, reserved bool, err error) {
	if rec.InteractionID == "" || rec.Family == "" || rec.ToolName == "" || rec.IdempotencyToken == "" {
		return nil, nil, false, errors.New("incomplete composing prepared approval record")
	}
	machines := compactNonEmptyStrings(logicalMachines, rec.LogicalMachine)
	if len(machines) == 0 || rec.LogicalSession == "" {
		if err := d.ReservePreparedApprovalComposing(ctx, rec); err != nil {
			return nil, nil, false, err
		}
		return nil, nil, true, nil
	}
	envelope := rec.Envelope
	if len(envelope) == 0 {
		envelope = []byte(`{}`)
	}
	err = d.fencedWriteTx(ctx, "prepared_approvals", func(ctx context.Context, tx pgx.Tx) error {
		lockMachine := slices.Min(machines)
		var dbNow time.Time
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp() FROM pg_advisory_xact_lock(hashtextextended('persona:msg_send_origin:' || $1 || ':' || $2, 0))`, lockMachine, rec.LogicalSession).Scan(&dbNow); err != nil {
			return fmt.Errorf("lock message_send origin %s/%s: %w", lockMachine, rec.LogicalSession, err)
		}
		dbNow = dbNow.UTC()
		var findErr error
		bySendID, byHash, findErr = findActiveMessageSendByOriginQuerier(ctx, tx, machines, rec.LogicalSession, rec.TargetKey, rec.DraftPayloadHash, rec.SendID)
		if findErr != nil {
			return findErr
		}
		if bySendID != nil {
			bySendID.DBNow = dbNow
		}
		if byHash != nil {
			byHash.DBNow = dbNow
		}
		isActive := func(r *PreparedApprovalLifecycle) bool {
			return r != nil && (r.State == PreparedApprovalComposing || (r.State == PreparedApprovalPending && r.ExpiresAt.After(dbNow)))
		}
		if bySendID != nil {
			samePayload := bySendID.TargetKey != "" && bySendID.DraftPayloadHash != "" &&
				bySendID.TargetKey == rec.TargetKey && bySendID.DraftPayloadHash == rec.DraftPayloadHash
			switch {
			case isActive(bySendID):
				if samePayload || bySendID.InteractionID != allowReplaceID {
					return nil
				}
			case bySendID.State == PreparedApprovalCompleted || bySendID.State == PreparedApprovalExecuting || bySendID.State == PreparedApprovalFailed || bySendID.State == PreparedApprovalUncertain:
				return nil
			}
		}
		if isActive(byHash) &&
			byHash.Family == rec.Family &&
			byHash.TargetKey == rec.TargetKey &&
			byHash.DraftPayloadHash != "" &&
			byHash.DraftPayloadHash == rec.DraftPayloadHash {
			return nil
		}
		tag, err := tx.Exec(ctx, `
		INSERT INTO prepared_approvals (
			interaction_id, created_at, expires_at, family, tool_name,
			machine_id, session_id, idempotency_token, state, envelope,
			logical_machine, logical_session, target_key, draft_payload_hash,
			outbound_event_id, send_id, withdraw_reason, updated_at
		) VALUES ($1, $2, `+preparedApprovalExpiresAtSQL+`, $4, $5, $6, $7, $8, 'composing', $9::jsonb, $10, $11, $12, $13, $14, $15, '', clock_timestamp())
		ON CONFLICT (interaction_id) DO NOTHING`,
			rec.InteractionID, rec.CreatedAt.UTC(), d.preparedApprovalTTLMicros(rec.ExpiresAt), rec.Family, rec.ToolName,
			rec.MachineID, rec.SessionID, rec.IdempotencyToken, envelope,
			rec.LogicalMachine, rec.LogicalSession, rec.TargetKey, rec.DraftPayloadHash,
			rec.OutboundEventID, rec.SendID,
		)
		if err != nil {
			return fmt.Errorf("reserve composing prepared approval %s: %w", rec.InteractionID, err)
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("prepared approval %s already exists", rec.InteractionID)
		}
		bySendID, byHash, reserved = nil, nil, true
		return nil
	})
	if err != nil {
		return nil, nil, false, err
	}
	return bySendID, byHash, reserved, nil
}

// PromotePreparedApprovalFromComposing atomically transitions a 'composing' row to 'pending'
// with its finalized envelope and expiry while preserving its pre-compose draft_payload_hash
// so D2 retries continue matching after async composition rewrites the body.
func (d *DB) PromotePreparedApprovalFromComposing(ctx context.Context, interactionID string, createdAt, expiresAt time.Time, envelope []byte) (promoted bool, state string, err error) {
	if interactionID == "" || len(envelope) == 0 {
		return false, "", errors.New("incomplete prepared approval promotion")
	}
	err = d.fencedWrite(ctx, "prepared_approvals", func(ctx context.Context, q writerFenceQuerier) error {
		qErr := q.QueryRow(ctx, `
		UPDATE prepared_approvals
		SET state = 'pending',
		    expires_at = `+preparedApprovalExpiresAtSQL+`,
		    envelope = $4::jsonb,
		    updated_at = clock_timestamp()
		WHERE interaction_id = $1
		  AND created_at = $2
		  AND state = 'composing'
		RETURNING state`,
			interactionID, createdAt.UTC(), d.preparedApprovalTTLMicros(expiresAt), envelope,
		).Scan(&state)
		if qErr == nil {
			promoted = true
			return nil
		}
		if !errors.Is(qErr, pgx.ErrNoRows) {
			return fmt.Errorf("promote prepared approval %s: %w", interactionID, qErr)
		}
		qErr = q.QueryRow(ctx, `
		SELECT state FROM prepared_approvals
		WHERE interaction_id = $1 AND created_at = $2`,
			interactionID, createdAt.UTC(),
		).Scan(&state)
		if errors.Is(qErr, pgx.ErrNoRows) {
			return nil
		}
		if qErr != nil {
			return fmt.Errorf("read prepared approval state %s: %w", interactionID, qErr)
		}
		return nil
	})
	if err != nil {
		return false, "", err
	}
	return promoted, state, nil
}

// WithdrawPreparedApproval atomically transitions a 'composing' or unexpired 'pending' row to
// terminal 'withdrawn' state. On CAS miss it falls back to reading the current lifecycle row so
// callers can distinguish idempotent withdrawal, already_sent, execution_in_progress, and expiry.
// Expiry is evaluated against Postgres clock_timestamp(); now is retained for interface compatibility.
func (d *DB) WithdrawPreparedApproval(ctx context.Context, interactionID, reason string, now time.Time) (withdrawn bool, row PreparedApprovalLifecycle, found bool, err error) {
	err = d.fencedWrite(ctx, "prepared_approvals", func(ctx context.Context, q writerFenceQuerier) error {
		rec, qErr := scanPreparedApprovalLifecycle(q.QueryRow(ctx, `
		UPDATE prepared_approvals
		SET state = 'withdrawn',
		    withdraw_reason = $2,
		    updated_at = clock_timestamp()
		WHERE interaction_id = $1
		  AND (state = 'composing' OR (state = 'pending' AND expires_at > clock_timestamp()))
		RETURNING `+preparedApprovalLifecycleColumns,
			interactionID, reason,
		))
		if qErr == nil {
			withdrawn, row, found = true, rec, true
			return nil
		}
		if !errors.Is(qErr, pgx.ErrNoRows) {
			return fmt.Errorf("withdraw prepared approval %s: %w", interactionID, qErr)
		}
		return nil
	})
	if err != nil {
		return false, PreparedApprovalLifecycle{}, false, err
	}
	if withdrawn {
		return true, row, true, nil
	}
	row, found, err = d.GetPreparedApprovalLifecycle(ctx, interactionID)
	if err != nil {
		return false, PreparedApprovalLifecycle{}, false, err
	}
	return false, row, found, nil
}

// GetPreparedApprovalLifecycle loads the full lifecycle record for one interaction ID.
func (d *DB) GetPreparedApprovalLifecycle(ctx context.Context, interactionID string) (PreparedApprovalLifecycle, bool, error) {
	rec, err := scanPreparedApprovalLifecycle(d.pool.QueryRow(ctx, `
		SELECT `+preparedApprovalLifecycleColumns+`
		FROM prepared_approvals
		WHERE interaction_id = $1`, interactionID))
	if errors.Is(err, pgx.ErrNoRows) {
		return PreparedApprovalLifecycle{}, false, nil
	}
	if err != nil {
		return PreparedApprovalLifecycle{}, false, fmt.Errorf("get prepared approval lifecycle %s: %w", interactionID, err)
	}
	return rec, true, nil
}

type preparedApprovalQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func compactNonEmptyStrings(values []string, fallback string) []string {
	out := make([]string, 0, len(values)+1)
	seen := map[string]struct{}{}
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	if fb := strings.TrimSpace(fallback); fb != "" {
		if _, dup := seen[fb]; !dup {
			out = append(out, fb)
		}
	}
	return out
}

func findActiveMessageSendByOriginQuerier(
	ctx context.Context,
	q preparedApprovalQuerier,
	logicalMachines []string,
	logicalSession, targetKey, draftPayloadHash, sendID string,
) (bySendID *PreparedApprovalLifecycle, byHash *PreparedApprovalLifecycle, err error) {
	machines := compactNonEmptyStrings(logicalMachines, "")
	if len(machines) == 0 || logicalSession == "" {
		return nil, nil, nil
	}
	if sendID != "" {
		rec, qErr := scanPreparedApprovalLifecycle(q.QueryRow(ctx, `
			SELECT `+preparedApprovalLifecycleColumns+`
			FROM prepared_approvals
			WHERE family = 'assistant.message_send'
			  AND logical_machine = ANY($1)
			  AND logical_session = $2
			  AND send_id = $3
			ORDER BY CASE WHEN state IN ('composing', 'executing', 'completed', 'failed', 'uncertain') OR (state = 'pending' AND expires_at > clock_timestamp()) THEN 0 ELSE 1 END,
			         created_at DESC, interaction_id DESC
			LIMIT 1`,
			machines, logicalSession, sendID,
		))
		if qErr == nil {
			bySendID = &rec
		} else if !errors.Is(qErr, pgx.ErrNoRows) {
			return nil, nil, fmt.Errorf("find message_send by send_id: %w", qErr)
		}
	}
	if targetKey != "" && draftPayloadHash != "" {
		rec, qErr := scanPreparedApprovalLifecycle(q.QueryRow(ctx, `
			SELECT `+preparedApprovalLifecycleColumns+`
			FROM prepared_approvals
			WHERE family = 'assistant.message_send'
			  AND logical_machine = ANY($1)
			  AND logical_session = $2
			  AND target_key = $3
			  AND draft_payload_hash = $4
			  AND (state = 'composing' OR (state = 'pending' AND expires_at > clock_timestamp()))
			ORDER BY created_at DESC, interaction_id DESC
			LIMIT 1`,
			machines, logicalSession, targetKey, draftPayloadHash,
		))
		if qErr == nil {
			byHash = &rec
		} else if !errors.Is(qErr, pgx.ErrNoRows) {
			return nil, nil, fmt.Errorf("find active message_send by hash: %w", qErr)
		}
	}
	return bySendID, byHash, nil
}

// FindActiveMessageSendByOrigin looks up same-origin message_send rows for D2 coalescing:
// bySendID returns the most relevant row matching (logicalMachines, logicalSession, sendID),
// and byHash returns the newest active ('composing' or unexpired 'pending') row matching
// (logicalMachines, logicalSession, targetKey, draftPayloadHash).
// Expiry is evaluated against Postgres clock_timestamp(); now is retained for interface compatibility.
func (d *DB) FindActiveMessageSendByOrigin(
	ctx context.Context,
	logicalMachines []string,
	logicalSession, targetKey, draftPayloadHash, sendID string,
	now time.Time,
) (bySendID *PreparedApprovalLifecycle, byHash *PreparedApprovalLifecycle, err error) {
	return findActiveMessageSendByOriginQuerier(ctx, d.pool, logicalMachines, logicalSession, targetKey, draftPayloadHash, sendID)
}

// ListActiveMessageSendApprovalsForOrigin returns up to limit active ('composing' or unexpired
// 'pending') message_send approvals belonging strictly to (logicalMachines, logicalSession).
// Expiry is evaluated against Postgres clock_timestamp(); now is retained for interface compatibility.
func (d *DB) ListActiveMessageSendApprovalsForOrigin(
	ctx context.Context,
	logicalMachines []string,
	logicalSession string,
	now time.Time,
	limit int,
) ([]PreparedApprovalLifecycle, error) {
	machines := compactNonEmptyStrings(logicalMachines, "")
	if len(machines) == 0 || logicalSession == "" || limit <= 0 {
		return nil, nil
	}
	rows, err := d.pool.Query(ctx, `
		SELECT `+preparedApprovalLifecycleColumns+`
		FROM prepared_approvals
		WHERE family = 'assistant.message_send'
		  AND logical_machine = ANY($1)
		  AND logical_session = $2
		  AND (state = 'composing' OR (state = 'pending' AND expires_at > clock_timestamp()))
		ORDER BY created_at DESC, interaction_id DESC
		LIMIT $3`,
		machines, logicalSession, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("list active message_send approvals: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (PreparedApprovalLifecycle, error) {
		return scanPreparedApprovalLifecycle(r)
	})
}

// UpdatePreparedApprovalExpiry extends or updates a pending prepared approval's expiry
// timestamp (for example, when transitioning from the 75s initial wait into the 24h window).
func (d *DB) UpdatePreparedApprovalExpiry(ctx context.Context, interactionID string, createdAt, expiresAt time.Time, envelope []byte) error {
	var affected int64
	ttlMicros := d.preparedApprovalTTLMicros(expiresAt)
	err := d.fencedWrite(ctx, "prepared_approvals", func(ctx context.Context, q writerFenceQuerier) error {
		var (
			tag interface{ RowsAffected() int64 }
			err error
		)
		if len(envelope) > 0 {
			tag, err = q.Exec(ctx, `
			UPDATE prepared_approvals
			SET expires_at = `+preparedApprovalExpiresAtSQL+`, envelope = $4::jsonb, updated_at = clock_timestamp()
			WHERE interaction_id = $1 AND created_at = $2 AND state = 'pending'`,
				interactionID, createdAt.UTC(), ttlMicros, envelope,
			)
		} else {
			tag, err = q.Exec(ctx, `
			UPDATE prepared_approvals
			SET expires_at = `+preparedApprovalExpiresAtSQL+`, updated_at = clock_timestamp()
			WHERE interaction_id = $1 AND created_at = $2 AND state = 'pending'`,
				interactionID, createdAt.UTC(), ttlMicros,
			)
		}
		if err != nil {
			return err
		}
		affected = tag.RowsAffected()
		return nil
	})
	if err != nil {
		return fmt.Errorf("update prepared approval expiry %s: %w", interactionID, err)
	}
	if affected != 1 {
		return fmt.Errorf("prepared approval %s is no longer pending for expiry update", interactionID)
	}
	return nil
}

// GetPreparedApproval loads one prepared approval row by interaction ID.
func (d *DB) GetPreparedApproval(ctx context.Context, interactionID string) (state string, createdAt, expiresAt time.Time, envelope []byte, found bool, err error) {
	err = d.pool.QueryRow(ctx, `
		SELECT state, created_at, expires_at, envelope
		FROM prepared_approvals
		WHERE interaction_id = $1`, interactionID,
	).Scan(&state, &createdAt, &expiresAt, &envelope)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", time.Time{}, time.Time{}, nil, false, nil
	}
	if err != nil {
		return "", time.Time{}, time.Time{}, nil, false, fmt.Errorf("get prepared approval %s: %w", interactionID, err)
	}
	return state, createdAt.UTC(), expiresAt.UTC(), envelope, true, nil
}

// ClaimPreparedApprovalExecution atomically transitions a pending, unexpired prepared
// approval occurrence to executing. At most one caller ever receives claimed=true.
// Expiry is evaluated against Postgres clock_timestamp(); now is retained for interface compatibility.
func (d *DB) ClaimPreparedApprovalExecution(ctx context.Context, interactionID string, createdAt, now time.Time) (claimed bool, state string, err error) {
	err = d.fencedWrite(ctx, "prepared_approvals", func(ctx context.Context, q writerFenceQuerier) error {
		qErr := q.QueryRow(ctx, `
		UPDATE prepared_approvals
		SET state = 'executing', updated_at = clock_timestamp()
		WHERE interaction_id = $1
		  AND created_at = $2
		  AND state = 'pending'
		  AND expires_at > clock_timestamp()
		RETURNING state`,
			interactionID, createdAt.UTC(),
		).Scan(&state)
		if qErr == nil {
			claimed = true
			return nil
		}
		if !errors.Is(qErr, pgx.ErrNoRows) {
			return fmt.Errorf("claim prepared approval %s: %w", interactionID, qErr)
		}
		qErr = q.QueryRow(ctx, `
		SELECT state FROM prepared_approvals
		WHERE interaction_id = $1 AND created_at = $2`,
			interactionID, createdAt.UTC(),
		).Scan(&state)
		if errors.Is(qErr, pgx.ErrNoRows) {
			return nil
		}
		if qErr != nil {
			return fmt.Errorf("read prepared approval state %s: %w", interactionID, qErr)
		}
		return nil
	})
	if err != nil {
		return false, "", err
	}
	return claimed, state, nil
}

// FinishPreparedApproval records a terminal state for a composing, pending, or executing occurrence.
// Already-terminal rows (including 'withdrawn') are left untouched so late writes cannot overwrite an honest outcome.
func (d *DB) FinishPreparedApproval(ctx context.Context, interactionID string, createdAt time.Time, state string) error {
	switch state {
	case PreparedApprovalCompleted, PreparedApprovalDenied, PreparedApprovalCancelled, PreparedApprovalExpired, PreparedApprovalFailed, PreparedApprovalUncertain:
	default:
		return fmt.Errorf("invalid terminal prepared approval state %q", state)
	}
	err := d.fencedWrite(ctx, "prepared_approvals", func(ctx context.Context, q writerFenceQuerier) error {
		_, err := q.Exec(ctx, `
		UPDATE prepared_approvals
		SET state = $3, updated_at = clock_timestamp()
		WHERE interaction_id = $1
		  AND created_at = $2
		  AND state IN ('composing', 'pending', 'executing')`,
			interactionID, createdAt.UTC(), state,
		)
		return err
	})
	if err != nil {
		return fmt.Errorf("finish prepared approval %s (%s): %w", interactionID, state, err)
	}
	return nil
}

// ScanPreparedApprovalsByState visits every row currently in state (e.g. 'executing' on startup).
func (d *DB) ScanPreparedApprovalsByState(ctx context.Context, state string, visit func(interactionID string, createdAt, expiresAt time.Time, envelope []byte) error) error {
	rows, err := d.pool.Query(ctx, `
		SELECT interaction_id, created_at, expires_at, envelope
		FROM prepared_approvals
		WHERE state = $1
		ORDER BY created_at ASC, interaction_id ASC`, state)
	if err != nil {
		return fmt.Errorf("scan prepared approvals (%s): %w", state, err)
	}
	type preparedApprovalRow struct {
		id                   string
		createdAt, expiresAt time.Time
		envelope             []byte
	}
	// Read every row and close them before visiting: visit may write to the database, and must not run while this
	// read holds its connection (archguard db-rows-callback).
	var found []preparedApprovalRow
	for rows.Next() {
		var r preparedApprovalRow
		if err := rows.Scan(&r.id, &r.createdAt, &r.expiresAt, &r.envelope); err != nil {
			rows.Close()
			return fmt.Errorf("scan prepared approval row: %w", err)
		}
		found = append(found, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, r := range found {
		if err := visit(r.id, r.createdAt.UTC(), r.expiresAt.UTC(), r.envelope); err != nil {
			return err
		}
	}
	return nil
}
