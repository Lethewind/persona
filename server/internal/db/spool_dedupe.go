package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

// Valid node_spool_dedupe.kind values (enforced by migration CHECK constraint).
const (
	SpoolDedupeKindNotify       = "notify"
	SpoolDedupeKindHookEvent    = "hook_event"
	DefaultNodeSpoolDedupeTTL   = 30 * time.Minute
	defaultSpoolDedupeListLimit = 2048
	spoolDedupePruneBatchSize   = 256
	spoolDedupePruneEvery       = time.Minute
)

// NodeSpoolDedupeEntry is an active deduplication record loaded from node_spool_dedupe.
type NodeSpoolDedupeEntry struct {
	Machine, SpoolKey, Category string
	Remaining                   time.Duration
	ExpiresAt                   time.Time
}

func (d *DB) managerOnly() bool { return d != nil && d.sets != HubSet }

func (d *DB) shouldPrune(lastUnixNano *atomic.Int64, every time.Duration) bool {
	now := time.Now()
	if d != nil && d.nowFn != nil {
		now = d.nowFn()
	}
	nowNs, prev := now.UnixNano(), lastUnixNano.Load()
	return nowNs > 0 && (prev == 0 || nowNs-prev >= every.Nanoseconds()) && lastUnixNano.CompareAndSwap(prev, nowNs)
}

func (d *DB) normSpoolDedupeKey(machine, spoolKey, category string) (string, string, bool, error) {
	machine, spoolKey = strings.TrimSpace(machine), strings.TrimSpace(spoolKey)
	if !d.managerOnly() || machine == "" || spoolKey == "" {
		return "", "", false, nil
	}
	if category != SpoolDedupeKindNotify && category != SpoolDedupeKindHookEvent {
		return "", "", false, fmt.Errorf("invalid spool dedupe kind %q", category)
	}
	return machine, spoolKey, true, nil
}

// ListActiveNodeSpoolDedupe returns unexpired spool dedupe rows for machine, newest first (read-only; W5-1 Hook #9).
func (d *DB) ListActiveNodeSpoolDedupe(ctx context.Context, machine string, limit int) ([]NodeSpoolDedupeEntry, error) {
	if machine = strings.TrimSpace(machine); !d.managerOnly() || machine == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = defaultSpoolDedupeListLimit
	}
	rows, err := d.pool.Query(ctx, `SELECT machine_id, spool_id, kind, GREATEST(0::double precision, EXTRACT(EPOCH FROM (expires_at - (SELECT clock_timestamp())))), expires_at FROM node_spool_dedupe WHERE machine_id = $1 AND expires_at > (SELECT clock_timestamp()) ORDER BY created_at DESC, spool_id DESC LIMIT $2`, machine, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NodeSpoolDedupeEntry
	for rows.Next() {
		var e NodeSpoolDedupeEntry
		var secs float64
		if err := rows.Scan(&e.Machine, &e.SpoolKey, &e.Category, &secs, &e.ExpiresAt); err != nil {
			return nil, err
		}
		if rem := time.Duration(secs * float64(time.Second)); rem > 0 {
			e.Remaining = rem
			out = append(out, e)
		}
	}
	return out, rows.Err()
}

// HasActiveNodeSpoolDedupe reports whether (machine, spoolKey, category) has an unexpired row (read-only; W5-1 Hook #9).
func (d *DB) HasActiveNodeSpoolDedupe(ctx context.Context, machine, spoolKey, category string) (exists bool, err error) {
	m, k, ok, err := d.normSpoolDedupeKey(machine, spoolKey, category)
	if !ok || err != nil {
		return false, err
	}
	err = d.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM node_spool_dedupe WHERE machine_id = $1 AND spool_id = $2 AND kind = $3 AND expires_at > (SELECT clock_timestamp()))`, m, k, category).Scan(&exists)
	return exists, err
}

// RecordNodeSpoolDedupe atomically records (machine, spoolKey, category) via PG clock_timestamp().
// Returns alreadySeen=true if unexpired; expired rows are replaced and return alreadySeen=false.
func (d *DB) RecordNodeSpoolDedupe(ctx context.Context, machine, spoolKey, category string, ttl time.Duration) (alreadySeen bool, err error) {
	m, k, ok, err := d.normSpoolDedupeKey(machine, spoolKey, category)
	if !ok || err != nil {
		return false, err
	}
	if ttl <= 0 {
		ttl = DefaultNodeSpoolDedupeTTL
	}
	err = d.fencedWrite(ctx, "node_spool_dedupe", func(ctx context.Context, q writerFenceQuerier) error {
		var rec int
		qerr := q.QueryRow(ctx, `INSERT INTO node_spool_dedupe (machine_id, spool_id, kind, created_at, expires_at) VALUES ($1, $2, $3, clock_timestamp(), clock_timestamp() + make_interval(secs => $4)) ON CONFLICT (machine_id, spool_id, kind) DO UPDATE SET created_at = clock_timestamp(), expires_at = clock_timestamp() + make_interval(secs => $4) WHERE node_spool_dedupe.expires_at <= (SELECT clock_timestamp()) RETURNING 1`, m, k, category, ttl.Seconds()).Scan(&rec)
		if errors.Is(qerr, pgx.ErrNoRows) {
			alreadySeen = true
			return nil
		}
		return qerr
	})
	if err != nil {
		return false, err
	}
	if !alreadySeen && ctx.Err() == nil && d.shouldPrune(&d.spoolDedupePruneAt, spoolDedupePruneEvery) {
		_, _ = d.PruneExpiredNodeSpoolDedupe(ctx, spoolDedupePruneBatchSize)
	}
	return alreadySeen, nil
}

// PruneExpiredNodeSpoolDedupe deletes up to limit expired rows (default 256) using PG clock_timestamp().
func (d *DB) PruneExpiredNodeSpoolDedupe(ctx context.Context, limit int) (deleted int64, err error) {
	if !d.managerOnly() {
		return 0, nil
	}
	if limit <= 0 {
		limit = spoolDedupePruneBatchSize
	}
	err = d.fencedWrite(ctx, "node_spool_dedupe", func(ctx context.Context, q writerFenceQuerier) error {
		tag, qerr := q.Exec(ctx, `DELETE FROM node_spool_dedupe WHERE ctid IN (SELECT ctid FROM node_spool_dedupe WHERE expires_at <= (SELECT clock_timestamp()) LIMIT $1 FOR UPDATE SKIP LOCKED)`, limit)
		deleted = tag.RowsAffected()
		return qerr
	})
	return deleted, err
}
