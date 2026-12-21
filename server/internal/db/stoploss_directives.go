package db

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/proto"
)

const stopLossCols = `id,scope_kind,scope_target,action_kind,state,reason,created_by,cleared_by,revision,created_at,updated_at,expires_at,cleared_at`

const stopLossAdvisoryLockSQL = `SELECT pg_advisory_xact_lock(hashtextextended('stoploss_directives', 0))`

// stopLossTx wraps every stop-loss mutation in a writer-lease fenced transaction serialized on a
// table-scoped advisory transaction lock so stoploss_revision_seq values strictly match commit order.
func (d *DB) stopLossTx(ctx context.Context, fn func(pgx.Tx) error) error {
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := checkProjectionWriter(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, stopLossAdvisoryLockSQL); err != nil {
			return err
		}
		return fn(tx)
	})
}

func scanStopLossDirective(row pgx.Row) (proto.StopLossDirective, error) {
	var out proto.StopLossDirective
	var expiresAt, clearedAt sql.NullTime
	if err := row.Scan(
		&out.ID,
		&out.Scope,
		&out.Target,
		&out.Action,
		&out.State,
		&out.Reason,
		&out.CreatedBy,
		&out.ClearedBy,
		&out.Revision,
		&out.CreatedAt,
		&out.UpdatedAt,
		&expiresAt,
		&clearedAt,
	); err != nil {
		return proto.StopLossDirective{}, err
	}
	out.CreatedAt = out.CreatedAt.UTC()
	out.UpdatedAt = out.UpdatedAt.UTC()
	if expiresAt.Valid {
		out.ExpiresAt = expiresAt.Time.UTC()
	}
	if clearedAt.Valid {
		out.ClearedAt = clearedAt.Time.UTC()
	}
	return out, nil
}

// ActivateStopLossDirective inserts or reactivates a stop-loss directive, advancing stoploss_revision_seq
// once under advisory serialization and computing any relative expiry strictly against PostgreSQL clock_timestamp().
func (d *DB) ActivateStopLossDirective(ctx context.Context, req proto.StopLossDirective, ttlMillis int64) (proto.StopLossDirective, error) {
	var out proto.StopLossDirective
	err := d.stopLossTx(ctx, func(tx pgx.Tx) error {
		var err error
		out, err = scanStopLossDirective(tx.QueryRow(ctx, `
INSERT INTO stoploss_directives (
	id, scope_kind, scope_target, action_kind, state, reason, created_by, cleared_by,
	revision, created_at, updated_at, expires_at, cleared_at
) VALUES (
	$1, $2, $3, $4, 'active', $5, $6, '',
	nextval('stoploss_revision_seq'), clock_timestamp(), clock_timestamp(),
	CASE
		WHEN $7::timestamptz IS NOT NULL THEN $7::timestamptz
		WHEN $8::bigint > 0 THEN clock_timestamp() + ($8::bigint * interval '1 millisecond')
		ELSE NULL
	END,
	NULL
)
ON CONFLICT (id) DO UPDATE SET
	scope_kind   = EXCLUDED.scope_kind,
	scope_target = EXCLUDED.scope_target,
	action_kind  = EXCLUDED.action_kind,
	state        = 'active',
	reason       = EXCLUDED.reason,
	created_by   = EXCLUDED.created_by,
	cleared_by   = '',
	revision     = EXCLUDED.revision,
	updated_at   = clock_timestamp(),
	expires_at   = EXCLUDED.expires_at,
	cleared_at   = NULL
RETURNING `+stopLossCols,
			clampLen(strings.TrimSpace(string(req.ID)), 128),
			string(req.Scope),
			clampLen(strings.TrimSpace(req.Target), 256),
			string(req.Action),
			clampLen(strings.TrimSpace(req.Reason), 512),
			clampLen(strings.TrimSpace(req.CreatedBy), 128),
			nullUTC(req.ExpiresAt),
			max(ttlMillis, 0),
		))
		return err
	})
	return out, err
}

// ClearStopLossDirective transitions an active, non-expired directive to cleared and advances
// stoploss_revision_seq. Already-cleared or already-expired directives are returned unmodified
// without mutating audit history or advancing revision.
func (d *DB) ClearStopLossDirective(ctx context.Context, id proto.StopLossDirectiveID, clearedBy string) (proto.StopLossDirective, bool, error) {
	cleanID := strings.TrimSpace(string(id))
	if cleanID == "" || len([]rune(cleanID)) > 128 {
		return proto.StopLossDirective{}, false, nil
	}
	var out proto.StopLossDirective
	found := false
	err := d.stopLossTx(ctx, func(tx pgx.Tx) error {
		row, err := scanStopLossDirective(tx.QueryRow(ctx, `
UPDATE stoploss_directives
SET state      = 'cleared',
    cleared_by = $2,
    cleared_at = clock_timestamp(),
    revision   = nextval('stoploss_revision_seq'),
    updated_at = clock_timestamp()
WHERE id = $1
  AND state = 'active'
  AND (expires_at IS NULL OR expires_at > clock_timestamp())
RETURNING `+stopLossCols,
			cleanID,
			clampLen(strings.TrimSpace(clearedBy), 128),
		))
		if err == nil {
			out, found = row, true
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		// Check whether the row exists in an already-cleared or expired state without mutating it.
		existing, serr := scanStopLossDirective(tx.QueryRow(ctx, `
SELECT id, scope_kind, scope_target, action_kind,
       CASE WHEN state = 'active' AND expires_at IS NOT NULL AND expires_at <= clock_timestamp() THEN 'expired' ELSE state END,
       reason, created_by, cleared_by, revision, created_at, updated_at, expires_at, cleared_at
FROM stoploss_directives
WHERE id = $1`, cleanID))
		if errors.Is(serr, pgx.ErrNoRows) {
			return nil
		}
		if serr != nil {
			return serr
		}
		out, found = existing, true
		return nil
	})
	return out, found, err
}

// ExpireStopLossDirectives transitions active directives whose expires_at <= clock_timestamp() to expired
// and advances stoploss_revision_seq on each transitioned row.
func (d *DB) ExpireStopLossDirectives(ctx context.Context) (int64, error) {
	var affected int64
	err := d.stopLossTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE stoploss_directives
SET state      = 'expired',
    revision   = nextval('stoploss_revision_seq'),
    updated_at = clock_timestamp()
WHERE state = 'active'
  AND expires_at IS NOT NULL
  AND expires_at <= clock_timestamp()`)
		if err != nil {
			return err
		}
		affected = tag.RowsAffected()
		return nil
	})
	return affected, err
}

// ActiveStopLossSnapshot returns the authoritative monotonic revision and all currently active,
// non-expired stop-loss directives evaluated atomically inside a single REPEATABLE READ snapshot
// with a single clock_timestamp() instant.
func (d *DB) ActiveStopLossSnapshot(ctx context.Context) (proto.StopLossSnapshot, error) {
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return proto.StopLossSnapshot{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var rev int64
	var syncedAt time.Time
	if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(revision), 0), clock_timestamp() FROM stoploss_directives`).Scan(&rev, &syncedAt); err != nil {
		return proto.StopLossSnapshot{}, err
	}
	rows, err := tx.Query(ctx, `
SELECT `+stopLossCols+`
FROM stoploss_directives
WHERE state = 'active'
  AND (expires_at IS NULL OR expires_at > $1)
ORDER BY revision ASC, id ASC`, syncedAt)
	if err != nil {
		return proto.StopLossSnapshot{}, err
	}
	defer rows.Close()
	var directives []proto.StopLossDirective
	for rows.Next() {
		item, err := scanStopLossDirective(rows)
		if err != nil {
			return proto.StopLossSnapshot{}, err
		}
		rev = max(rev, item.Revision)
		directives = append(directives, item)
	}
	if err := rows.Err(); err != nil {
		return proto.StopLossSnapshot{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return proto.StopLossSnapshot{}, err
	}
	return proto.StopLossSnapshot{
		Revision:   rev,
		Directives: directives,
		SyncedAt:   syncedAt.UTC(),
	}, nil
}

// ListStopLossDirectives returns active directives (or all historical rows when includeAll is true)
// together with the current monotonic revision inside one atomic REPEATABLE READ snapshot.
func (d *DB) ListStopLossDirectives(ctx context.Context, includeAll bool, limit int) ([]proto.StopLossDirective, int64, error) {
	lim := min(cmp.Or(max(limit, 0), 100), 500)
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var rev int64
	var snapAt time.Time
	if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(revision), 0), clock_timestamp() FROM stoploss_directives`).Scan(&rev, &snapAt); err != nil {
		return nil, 0, err
	}
	var q string
	if includeAll {
		q = `
SELECT id, scope_kind, scope_target, action_kind,
       CASE WHEN state = 'active' AND expires_at IS NOT NULL AND expires_at <= $1 THEN 'expired' ELSE state END,
       reason, created_by, cleared_by, revision, created_at, updated_at, expires_at, cleared_at
FROM stoploss_directives
ORDER BY revision DESC, id ASC
LIMIT $2`
	} else {
		q = `
SELECT ` + stopLossCols + `
FROM stoploss_directives
WHERE state = 'active'
  AND (expires_at IS NULL OR expires_at > $1)
ORDER BY revision DESC, id ASC
LIMIT $2`
	}
	rows, err := tx.Query(ctx, q, snapAt, lim)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var items []proto.StopLossDirective
	for rows.Next() {
		item, err := scanStopLossDirective(rows)
		if err != nil {
			return nil, 0, err
		}
		rev = max(rev, item.Revision)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	return items, rev, nil
}
