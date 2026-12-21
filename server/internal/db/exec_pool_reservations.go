package db

import (
	"context"
	"errors"
	"strings"
	"time"
)

const (
	DefaultExecutionPoolReservationTTL = 4 * time.Minute
	poolReservationPruneBatchSize      = 256
	poolReservationPruneEvery          = time.Minute
)

// ExecutionPoolReservation is an active concurrency reservation loaded from execution_pool_reservations.
type ExecutionPoolReservation struct {
	ReservationKey, PoolKey, GroupName, Holder string
	WriterEpoch                                int64
	Remaining                                  time.Duration
	ExpiresAt                                  time.Time
}

// ListActiveExecutionPoolReservations returns unexpired reservations with PG-computed remaining TTL (read-only; W5-1 Hook #9).
func (d *DB) ListActiveExecutionPoolReservations(ctx context.Context) ([]ExecutionPoolReservation, error) {
	if !d.managerOnly() {
		return nil, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT reservation_id, pool_id, group_name, holder, writer_epoch, GREATEST(0::double precision, EXTRACT(EPOCH FROM (expires_at - (SELECT clock_timestamp())))), expires_at FROM execution_pool_reservations WHERE expires_at > (SELECT clock_timestamp()) ORDER BY created_at ASC, reservation_id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ExecutionPoolReservation
	for rows.Next() {
		var r ExecutionPoolReservation
		var secs float64
		if err := rows.Scan(&r.ReservationKey, &r.PoolKey, &r.GroupName, &r.Holder, &r.WriterEpoch, &secs, &r.ExpiresAt); err != nil {
			return nil, err
		}
		if rem := time.Duration(secs * float64(time.Second)); rem > 0 {
			r.Remaining = rem
			out = append(out, r)
		}
	}
	return out, rows.Err()
}

// ListExecutionPoolReservations closes pgx.Rows before invoking each (no context.Context) so modules avoid importing db.
func (d *DB) ListExecutionPoolReservations(ctx context.Context, each func(reservationKey, poolKey, groupName, holder string, writerEpoch int64, remaining time.Duration)) error {
	items, err := d.ListActiveExecutionPoolReservations(ctx)
	if err != nil || each == nil {
		return err
	}
	for _, r := range items {
		each(r.ReservationKey, r.PoolKey, r.GroupName, r.Holder, r.WriterEpoch, r.Remaining)
	}
	return nil
}

// PutExecutionPoolReservation persists a TTL-bounded reservation via PG clock_timestamp(), fenced by the writer lease.
func (d *DB) PutExecutionPoolReservation(ctx context.Context, reservationKey, poolKey, groupName string, ttl time.Duration) error {
	if !d.managerOnly() {
		return nil
	}
	reservationKey, poolKey, groupName = strings.TrimSpace(reservationKey), strings.TrimSpace(poolKey), strings.TrimSpace(groupName)
	if reservationKey == "" || poolKey == "" || groupName == "" {
		return errors.New("execution pool reservation requires reservation_id, pool_id, and group_name")
	}
	if ttl <= 0 {
		ttl = DefaultExecutionPoolReservationTTL
	}
	err := d.fencedWrite(ctx, "execution_pool_reservations", func(ctx context.Context, q writerFenceQuerier) error {
		l, holder, epoch := d.WriterLease(), "", int64(0)
		if w, ok := q.(*writerTx); ok && w.lease != nil {
			l = w.lease
		}
		if l != nil {
			holder, epoch = l.Holder, max(l.Epoch, 0)
		}
		_, qerr := q.Exec(ctx, `INSERT INTO execution_pool_reservations (reservation_id, pool_id, group_name, holder, writer_epoch, created_at, expires_at) VALUES ($1, $2, $3, $4, $5, clock_timestamp(), clock_timestamp() + make_interval(secs => $6)) ON CONFLICT (reservation_id) DO UPDATE SET pool_id = EXCLUDED.pool_id, group_name = EXCLUDED.group_name, holder = EXCLUDED.holder, writer_epoch = EXCLUDED.writer_epoch, created_at = clock_timestamp(), expires_at = clock_timestamp() + make_interval(secs => $6)`,
			reservationKey, poolKey, groupName, holder, epoch, ttl.Seconds())
		return qerr
	})
	if err == nil && ctx.Err() == nil && d.shouldPrune(&d.poolResPruneAt, poolReservationPruneEvery) {
		_, _ = d.PruneExpiredExecutionPoolReservations(ctx, poolReservationPruneBatchSize)
	}
	return err
}

// DeleteExecutionPoolReservation removes one reservation row by reservationKey (idempotent).
func (d *DB) DeleteExecutionPoolReservation(ctx context.Context, reservationKey string) error {
	return d.deleteExecutionPoolReservation(ctx, reservationKey, false)
}

// DeleteExpiredExecutionPoolReservation removes reservationKey only if already expired by PG clock_timestamp().
func (d *DB) DeleteExpiredExecutionPoolReservation(ctx context.Context, reservationKey string) error {
	return d.deleteExecutionPoolReservation(ctx, reservationKey, true)
}

func (d *DB) deleteExecutionPoolReservation(ctx context.Context, reservationKey string, onlyExpired bool) error {
	key := strings.TrimSpace(reservationKey)
	if !d.managerOnly() || key == "" {
		return nil
	}
	query := `DELETE FROM execution_pool_reservations WHERE reservation_id = $1`
	if onlyExpired {
		query += ` AND expires_at <= (SELECT clock_timestamp())`
	}
	err := d.fencedWrite(ctx, "execution_pool_reservations", func(ctx context.Context, q writerFenceQuerier) error {
		_, qerr := q.Exec(ctx, query, key)
		return qerr
	})
	if err == nil && !onlyExpired && ctx.Err() == nil && d.shouldPrune(&d.poolResPruneAt, poolReservationPruneEvery) {
		_, _ = d.PruneExpiredExecutionPoolReservations(ctx, poolReservationPruneBatchSize)
	}
	return err
}

// PruneExpiredExecutionPoolReservations deletes up to limit expired rows (default 256) using PG clock_timestamp().
func (d *DB) PruneExpiredExecutionPoolReservations(ctx context.Context, limit int) (deleted int64, err error) {
	if !d.managerOnly() {
		return 0, nil
	}
	if limit <= 0 {
		limit = poolReservationPruneBatchSize
	}
	err = d.fencedWrite(ctx, "execution_pool_reservations", func(ctx context.Context, q writerFenceQuerier) error {
		tag, qerr := q.Exec(ctx, `DELETE FROM execution_pool_reservations WHERE ctid IN (SELECT ctid FROM execution_pool_reservations WHERE expires_at <= (SELECT clock_timestamp()) LIMIT $1 FOR UPDATE SKIP LOCKED)`, limit)
		deleted = tag.RowsAffected()
		return qerr
	})
	return deleted, err
}
