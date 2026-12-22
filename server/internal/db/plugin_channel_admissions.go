package db

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ChannelAdmissionRef is the part of a pending receipt needed to rebuild its topic queue.
type ChannelAdmissionRef struct {
	Seq            int64
	Channel, Topic string
}

// ChannelAdmission is the persisted receipt. The assistant owns the format of the payload and checkpoint.
type ChannelAdmission struct {
	ChannelAdmissionRef
	MessageID           string
	Generation          uint64
	IdleTTL             time.Duration
	Payload, Checkpoint []byte
	Revision            int64
	State               assistantwire.ChannelAdmissionState
	Notice              string
}

type ChannelAdmissionNotice struct {
	Seq              int64
	Channel, ReplyTo string
	Text             string
}

func (d *DB) HasChannelAdmission(ctx context.Context, channel, messageID string) (bool, error) {
	var exists bool
	err := d.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM plugin_channel_admissions
		WHERE channel_id = $1 AND message_id = $2)`, channel, messageID).Scan(&exists)
	return exists, err
}

// InsertChannelAdmission accepts an input once. Its route and the legacy seen-ID
// projection commit with it. A duplicate cannot replace an earlier payload.
func (d *DB) InsertChannelAdmission(ctx context.Context, r ChannelAdmission, settings map[string]any) (int64, error) {
	if _, blocked := settings[ManagerWriterLeaseKey]; blocked {
		return 0, ErrWriterLeaseLost
	}
	keys, raws, err := encodeSettings(settings)
	if err != nil {
		return 0, err
	}
	lease := d.writerLease.Load()
	var seq int64
	err = pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		insertErr := tx.QueryRow(ctx, `INSERT INTO plugin_channel_admissions
			(channel_id, message_id, topic_id, generation, idle_ttl, payload)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (channel_id, message_id) DO NOTHING RETURNING seq`,
			r.Channel, r.MessageID, r.Topic, r.Generation, int64(r.IdleTTL), r.Payload).Scan(&seq)
		duplicate := errors.Is(insertErr, pgx.ErrNoRows)
		if insertErr != nil && !duplicate {
			return insertErr
		}
		// Receipt locks precede the lease row and settings, as in the other channel writers.
		if err := d.checkWriterLeaseTx(ctx, tx, lease); err != nil {
			return err
		}
		if duplicate {
			return nil
		}
		return putSettings(ctx, tx, d.settingsTable(), keys, raws)
	})
	return seq, err
}

func (d *DB) PendingChannelAdmissions(ctx context.Context) ([]ChannelAdmissionRef, error) {
	rows, err := d.pool.Query(ctx, `SELECT seq, channel_id, topic_id FROM plugin_channel_admissions
		WHERE state = 'accepted' ORDER BY seq`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[ChannelAdmissionRef])
}

func (d *DB) ChannelAdmission(ctx context.Context, seq int64) (ChannelAdmission, error) {
	var r ChannelAdmission
	var ttl int64
	r.Seq = seq
	err := d.pool.QueryRow(ctx, `SELECT channel_id, topic_id, message_id, generation, idle_ttl, payload,
		checkpoint, revision, state, notice FROM plugin_channel_admissions WHERE seq = $1`, seq).
		Scan(&r.Channel, &r.Topic, &r.MessageID, &r.Generation, &ttl, &r.Payload, &r.Checkpoint, &r.Revision, &r.State, &r.Notice)
	r.IdleTTL = time.Duration(ttl)
	return r, err
}

// UpdateChannelAdmission advances an accepted receipt and any resulting channel
// state together. A stale worker cannot replace a result or a newer checkpoint.
func (d *DB) UpdateChannelAdmission(ctx context.Context, r ChannelAdmission, values map[string]any, expected map[string]int64) (bool, error) {
	_, saved, err := d.settingsRevisionTransaction(ctx, expected, values, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE plugin_channel_admissions
			SET generation = $3, checkpoint = $4, state = $5, notice = $6, revision = revision + 1,
			    payload = CASE WHEN $5 = 'accepted' THEN payload END
			WHERE seq = $1 AND revision = $2 AND state = 'accepted'`,
			r.Seq, r.Revision, r.Generation, r.Checkpoint, r.State, r.Notice)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrSettingRevisionConflict
		}
		return err
	}, nil)
	return saved, err
}

// CompareSettingsWithPendingAdmissions edits accepted receipts and settings in one CAS. The assistant owns
// both opaque byte formats; nil output leaves that part byte-for-byte unchanged. Reads never load more than
// one message at a time. The rare group rename fences concurrent inserts too: an admission cannot become
// visible between the pending scan and the rename commit. Every channel writer takes receipts before settings.
func (d *DB) CompareSettingsWithPendingAdmissions(ctx context.Context, expected map[string]int64, values map[string]any, edit func([]byte, []byte) ([]byte, []byte, error)) (map[string]int64, bool, error) {
	return d.settingsRevisionTransaction(ctx, expected, values, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `LOCK TABLE plugin_channel_admissions IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return err
		}
		var seq int64
		for {
			var payload, checkpoint []byte
			err := tx.QueryRow(ctx, `SELECT seq, payload, checkpoint FROM plugin_channel_admissions
				WHERE state = 'accepted' AND seq > $1 ORDER BY seq LIMIT 1`, seq).Scan(&seq, &payload, &checkpoint)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			payload, checkpoint, err = edit(payload, checkpoint)
			if err != nil {
				return err
			}
			if payload != nil || checkpoint != nil {
				if _, err := tx.Exec(ctx, `UPDATE plugin_channel_admissions SET payload = COALESCE($2, payload),
					checkpoint = COALESCE($3, checkpoint), revision = revision + 1 WHERE seq = $1`, seq, payload, checkpoint); err != nil {
					return err
				}
			}
		}
	}, nil)
}

// CancelChannelAdmissions fences inputs and notices for the old account before
// the channel's unbind reports success.
func (d *DB) CancelChannelAdmissions(ctx context.Context, channel string, settings map[string]any) error {
	if _, blocked := settings[ManagerWriterLeaseKey]; blocked {
		return ErrWriterLeaseLost
	}
	keys, raws, err := encodeSettings(settings)
	if err != nil {
		return err
	}
	lease := d.writerLease.Load()
	return pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE plugin_channel_admissions
			SET state = CASE WHEN state = 'accepted' THEN 'failed' ELSE state END, payload = NULL,
			    checkpoint = NULL, notice = '', revision = revision + 1
			WHERE channel_id = $1 AND (state = 'accepted' OR notice <> '')`, channel); err != nil {
			return err
		}
		// Receipt locks precede the lease row and settings, as in the other channel writers.
		if err := d.checkWriterLeaseTx(ctx, tx, lease); err != nil {
			return err
		}
		return putSettings(ctx, tx, d.settingsTable(), keys, raws)
	})
}

func (d *DB) ChannelAdmissionNotices(ctx context.Context) ([]ChannelAdmissionNotice, error) {
	rows, err := d.pool.Query(ctx, `SELECT seq, channel_id, message_id, notice FROM plugin_channel_admissions
		WHERE notice <> '' ORDER BY seq LIMIT 100`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[ChannelAdmissionNotice])
}

func (d *DB) ClearChannelAdmissionNotice(ctx context.Context, seq int64) error {
	lease := d.writerLease.Load()
	return pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE plugin_channel_admissions SET notice = ''
			WHERE seq = $1 AND notice <> ''`, seq); err != nil {
			return err
		}
		return d.checkWriterLeaseTx(ctx, tx, lease)
	})
}
