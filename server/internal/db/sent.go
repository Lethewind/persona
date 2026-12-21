package db

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/proto"
)

// The persisted states of a send receipt, shared by the hub and manager.
const (
	SendStateSending   = "sending"
	SendStateDelivered = "delivered"
	SendStateUnknown   = "unknown"
	SendStateLater     = "later"
)

// ClaimSend records a message about to be sent. A client_msg_id seen before returns that send's state instead
// (sending, delivered, unknown, or later). The empty string means this one is new and now recorded as sending.
func (d *DB) ClaimSend(ctx context.Context, id, machine, session string) (string, error) {
	// A restored outbox can retry much later. Expiring an unacknowledged operation makes an old retry execute again.
	var inserted bool
	err := d.fencedWrite(ctx, "sent_messages", func(ctx context.Context, q writerFenceQuerier) error {
		tag, err := q.Exec(ctx, `INSERT INTO sent_messages (client_msg_id, machine_id, session_id, state)
			VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`, id, machine, session, SendStateSending)
		if err != nil {
			return err
		}
		inserted = tag.RowsAffected() == 1
		return nil
	})
	if err != nil || inserted {
		return "", err
	}
	var state string
	err = d.pool.QueryRow(ctx, `SELECT state FROM sent_messages WHERE client_msg_id = $1`, id).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) { // forgotten in between (SettleSend "": nothing was sent)
		return d.ClaimSend(ctx, id, machine, session)
	}
	return state, err
}

// SendState returns the persisted state of a send receipt without creating one,
// or "" when no receipt exists for id.
func (d *DB) SendState(ctx context.Context, id string) (string, error) {
	var state string
	err := d.pool.QueryRow(ctx, `SELECT state FROM sent_messages WHERE client_msg_id = $1`, id).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return state, err
}

// SettleSend records how a send ended; "" forgets it (nothing was typed: a retry may send it).
func (d *DB) SettleSend(ctx context.Context, id, state string) error {
	return d.fencedWrite(ctx, "sent_messages", func(ctx context.Context, q writerFenceQuerier) error {
		if state == "" {
			_, err := q.Exec(ctx, `DELETE FROM sent_messages WHERE client_msg_id = $1`, id)
			return err
		}
		_, err := q.Exec(ctx, `UPDATE sent_messages SET state = $2 WHERE client_msg_id = $1`, id, state)
		return err
	})
}

// SettleSendingToUnknown transitions a dangling 'sending' claim left behind by
// an interrupted process to 'unknown' without touching already-delivered claims.
func (d *DB) SettleSendingToUnknown(ctx context.Context, id string) (bool, error) {
	if id == "" {
		return false, nil
	}
	var settled bool
	err := d.fencedWrite(ctx, "sent_messages", func(ctx context.Context, q writerFenceQuerier) error {
		tag, err := q.Exec(ctx, `UPDATE sent_messages SET state = $2 WHERE client_msg_id = $1 AND state = $3`,
			id, SendStateUnknown, SendStateSending)
		if err != nil {
			return err
		}
		settled = tag.RowsAffected() == 1
		return nil
	})
	if err != nil {
		return false, err
	}
	return settled, nil
}

// RecordEcho keeps the node's record of where a sent message landed (node/echo.go). A record of a found line is not
// replaced by one that still expects it (two notices can arrive out of order). A2A receipts can create their own
// records because the Manager sends them outside the app ledger.
func (d *DB) RecordEcho(ctx context.Context, id, machine string, echo json.RawMessage) error {
	if strings.HasPrefix(id, proto.A2ADeliveryPrefix) {
		var receipt struct {
			Session string               `json:"session_id"`
			Source  *proto.MessageSource `json:"source"`
		}
		if json.Unmarshal(echo, &receipt) == nil && receipt.Session != "" && receipt.Source != nil && receipt.Source.Kind == proto.SourceConversation {
			// Manager A2A deliveries skip the app send ledger. A trusted node's
			// receipt still has to be available when that node reconnects.
			return d.fencedWrite(ctx, "sent_messages", func(ctx context.Context, q writerFenceQuerier) error {
				_, err := q.Exec(ctx, `INSERT INTO sent_messages (client_msg_id, machine_id, session_id, state, echo)
					VALUES ($1, $2, $3, $4, $5) ON CONFLICT (client_msg_id) DO UPDATE SET echo = EXCLUDED.echo
					WHERE sent_messages.machine_id = EXCLUDED.machine_id AND sent_messages.session_id = EXCLUDED.session_id
					AND (coalesce(sent_messages.echo->>'line', '') = '' OR coalesce(EXCLUDED.echo->>'line', '') <> '')`,
					id, machine, receipt.Session, SendStateUnknown, echo)
				return err
			})
		}
	}
	// An initial prompt never passed through ClaimSend. Its correlation
	// must neither claim an ID nor modify another send bearing the same ID.
	var input struct {
		Start   bool      `json:"session_start"`
		Session string    `json:"session_id"`
		Client  string    `json:"client_msg_id"`
		At      time.Time `json:"sent_at"`
	}
	parseErr := json.Unmarshal(echo, &input)
	if input.Start {
		if parseErr != nil || d.sets&HubSet == 0 || machine == "" || input.Session == "" || id == "" || input.Client != id || input.At.IsZero() ||
			strings.HasPrefix(id, proto.A2ADeliveryPrefix) || strings.HasPrefix(id, proto.SegmentOnceIDPrefix) {
			return nil
		}
		// Old notices may arrive after a found line or another start. Rebinding a
		// live line to a native line is allowed only for the same start. A late
		// expectation cannot erase a withdrawal. Only a real line can supersede
		// a withdrawal recorded before the runtime flushed its queue.
		_, err := d.pool.Exec(ctx, `INSERT INTO session_start_echoes (machine_id, session_id, client_msg_id, echo, created_at)
			SELECT $1, $2, $3, $4, least($5::timestamptz, now())
			WHERE $5 > now() - interval '1 day'
			ON CONFLICT (machine_id, session_id, client_msg_id) DO UPDATE SET echo = EXCLUDED.echo, created_at = EXCLUDED.created_at
			WHERE session_start_echoes.created_at <= now() - interval '1 day'
			   OR (session_start_echoes.echo->>'sent_at' = EXCLUDED.echo->>'sent_at'
			       AND (coalesce(session_start_echoes.echo->>'line', '') = '' OR coalesce(EXCLUDED.echo->>'line', '') <> '')
			       AND (session_start_echoes.echo->>'withdrawn' IS NULL OR EXCLUDED.echo->>'withdrawn' IS NOT NULL
			            OR (coalesce(session_start_echoes.echo->>'line', '') = '' AND coalesce(EXCLUDED.echo->>'line', '') <> '')))`,
			machine, input.Session, id, echo, input.At)
		return err
	}
	// Async notices can finish in a different order (#34483). For the same
	// attempt a withdrawal wins over an earlier notice, unless a queued input
	// has since landed on a real line. An older notice cannot replace a
	// newer retry. Legacy notices without timestamps use the same-line rule.
	return d.fencedWrite(ctx, "sent_messages", func(ctx context.Context, q writerFenceQuerier) error {
		_, err := q.Exec(ctx, `UPDATE sent_messages SET echo = $3
		WHERE client_msg_id = $1 AND machine_id = $2
		AND (coalesce(echo->>'line', '') = '' OR coalesce($3::jsonb->>'line', '') <> '')
		AND (
			SELECT CASE
				WHEN stored_at > incoming_at THEN false
				WHEN stored_at < incoming_at THEN true
				ELSE echo->>'withdrawn' IS NULL OR $3::jsonb->>'withdrawn' IS NOT NULL
					OR (coalesce(echo->>'line', '') = '' AND coalesce($3::jsonb->>'line', '') <> '')
			END
			FROM (SELECT
				CASE WHEN pg_input_is_valid(echo->>'sent_at','timestamptz') THEN (echo->>'sent_at')::timestamptz END AS stored_at,
				CASE WHEN pg_input_is_valid($3::jsonb->>'sent_at','timestamptz') THEN ($3::jsonb->>'sent_at')::timestamptz END AS incoming_at
			) attempts)`, id, machine, echo)
		return err
	})
}

// Echoes are the machine's records from the last day, oldest first: what a node that started again is handed back.
func (d *DB) Echoes(ctx context.Context, machine string) ([]json.RawMessage, error) {
	q := `SELECT echo, created_at FROM sent_messages
		WHERE machine_id = $1 AND echo IS NOT NULL AND created_at > now() - interval '1 day'`
	if d.sets&HubSet != 0 {
		// The ordinary claim wins a collision in the same session. Manager-only
		// databases do not own session starts.
		q += ` UNION ALL SELECT e.echo, e.created_at FROM session_start_echoes e
			WHERE e.machine_id = $1 AND e.created_at > now() - interval '1 day'
			AND NOT EXISTS (SELECT 1 FROM sent_messages s WHERE s.client_msg_id = e.client_msg_id
				AND s.machine_id = e.machine_id AND s.session_id = e.session_id)`
	}
	rows, err := d.pool.Query(ctx, `SELECT echo FROM (`+q+`) AS recent ORDER BY created_at`, machine)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []json.RawMessage
	for rows.Next() {
		var e json.RawMessage
		if err := rows.Scan(&e); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
