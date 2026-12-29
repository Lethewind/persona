package db

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ChannelSend is the exclusive right to settle one hub-to-node attempt. The
// message ID stays fixed on retry, but each successful claim has a fresh token.
type ChannelSend struct {
	db                          *DB
	id, machine, session, token string
}

// ClaimChannelSend returns nil when the ID is already owned. Only a refusal
// persisted by the owner of this exact sending row allows a replacement.
// Rotating the token and consuming the release in one statement also fences
// late cleanup from the previous process, even while its DELETE is failing.
func (d *DB) ClaimChannelSend(ctx context.Context, id, machine, session string) (*ChannelSend, error) {
	c := &ChannelSend{db: d, id: id, machine: machine, session: session}
	err := d.fencedWrite(ctx, "sent_messages", func(ctx context.Context, q writerFenceQuerier) error {
		return q.QueryRow(ctx, `INSERT INTO sent_messages (client_msg_id, machine_id, session_id, state, once_claim)
			VALUES ($1, $2, $3, $4, gen_random_uuid())
			ON CONFLICT (client_msg_id) DO UPDATE
			    SET once_claim = EXCLUDED.once_claim, once_release = NULL, created_at = EXCLUDED.created_at
			  WHERE sent_messages.machine_id = EXCLUDED.machine_id AND sent_messages.session_id = EXCLUDED.session_id
			    AND sent_messages.state = EXCLUDED.state AND sent_messages.echo IS NULL
			    AND sent_messages.once_claim = sent_messages.once_release
			RETURNING once_claim::text`, id, machine, session, SendStateSending).Scan(&c.token)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return c, nil
}

// FenceChannelSend competes with ClaimChannelSend for a missing send or
// the same durable release. Clear both tokens and change the address so
// neither an old settlement nor a delayed DELETE can touch the tombstone.
func (d *DB) FenceChannelSend(ctx context.Context, id, machine, session, address string) error {
	return d.fencedWrite(ctx, "sent_messages", func(ctx context.Context, q writerFenceQuerier) error {
		_, err := q.Exec(ctx, `INSERT INTO sent_messages (client_msg_id, machine_id, session_id, state)
			VALUES ($1, '', $4, $5)
			ON CONFLICT (client_msg_id) DO UPDATE
			    SET machine_id = '', session_id = EXCLUDED.session_id, once_claim = NULL, once_release = NULL
			  WHERE sent_messages.machine_id = $2 AND sent_messages.session_id = $3
			    AND sent_messages.state = $5 AND sent_messages.echo IS NULL
			    AND sent_messages.once_claim IS NOT NULL AND sent_messages.once_release = sent_messages.once_claim`,
			id, machine, session, address, SendStateSending)
		return err
	})
}

// Settle commits negative evidence before trying to forget a refused send.
// A failed DELETE leaves a recoverable receipt. An interrupted submission,
// an unknown outcome or a failed positive settlement never grants release.
func (c *ChannelSend) Settle(ctx context.Context, state string) error {
	const owned = ` WHERE client_msg_id = $1 AND machine_id = $2 AND session_id = $3 AND once_claim = $4 AND state = $5`
	exec := func(sql string, args ...any) error {
		return c.db.fencedWrite(ctx, "sent_messages", func(ctx context.Context, q writerFenceQuerier) error {
			_, err := q.Exec(ctx, sql, args...)
			return err
		})
	}
	// A failed write may have committed. Every retried update still names
	// the original token and requires a sending row.
	commit := func(sql string, args ...any) error {
		if err := exec(sql, args...); err != nil {
			if retry := exec(sql, args...); retry != nil {
				return errors.Join(err, retry)
			}
		}
		return nil
	}
	args := []any{c.id, c.machine, c.session, c.token, SendStateSending}
	if state != "" {
		return commit(`UPDATE sent_messages SET state = $6`+owned+` AND once_release IS NULL`, append(args, state)...)
	}
	if err := commit(`UPDATE sent_messages SET once_release = once_claim`+owned+` AND echo IS NULL`, args...); err != nil {
		return err
	}
	return exec(`DELETE FROM sent_messages`+owned+` AND once_release = once_claim AND echo IS NULL`, args...)
}
