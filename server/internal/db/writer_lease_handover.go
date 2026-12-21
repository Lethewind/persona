package db

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nwverse/persona/server/internal/db/settingmap"
)

const (
	defaultWriterLeaseHandoverTTL = 30 * time.Second
	maxOverlayRevisionBumps       = 1024
)

func clampWriterLeaseHandoverTTL(ttl time.Duration) time.Duration {
	if ttl <= 0 {
		return defaultWriterLeaseHandoverTTL
	}
	return clampWriterLeaseTTL(ttl)
}

// SettingOverlayOp describes one buffered Stage-A settings mutation flushed atomically by ConfirmManagerWriterLease.
type SettingOverlayOp struct {
	Key         string
	Value       []byte
	Delete      bool
	MinRevision int64
	ExtraBumps  int64
}

// HandoverManagerWriterLease atomically transitions l into a bounded handover window addressed to handoverTo
// with rollback secret takebackToken. Taking FOR UPDATE on manager_writer_leases serializes against every
// in-flight FOR KEY SHARE write transaction; once committed, checkWriterLeaseTx and Renew/Reclaim immediately
// reject l and plain Acquire refuses the row until handover_until expires. Extending expires_at to at least
// handover_until prevents an N-1 binary from stealing the lease mid-handover.
func (d *DB) HandoverManagerWriterLease(ctx context.Context, l *ManagerWriterLease, handoverTo, takebackToken string, ttl time.Duration) error {
	if d.sets == HubSet {
		return errors.New("writer lease requires a manager database")
	}
	if l == nil {
		return ErrWriterLeaseLost
	}
	if strings.TrimSpace(handoverTo) == "" {
		return errors.New("writer lease handover target token is required")
	}
	if strings.TrimSpace(takebackToken) == "" {
		return errors.New("writer lease takeback token is required")
	}
	ttl = clampWriterLeaseHandoverTTL(ttl)
	return d.withWriterLeaseConn(ctx, "handover", func(ctx context.Context, conn *pgxpool.Conn) error {
		return pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			var probation bool
			var hasHandover bool
			err := tx.QueryRow(ctx, `SELECT probation, (handover_until IS NOT NULL AND handover_until > acquired_at)
				FROM `+managerWriterLeasesTable+`
				WHERE lease_key = $1
				  AND holder = $2
				  AND token = $3
				  AND epoch = $4
				  AND released = false
				  AND expires_at > clock_timestamp()
				FOR UPDATE`,
				ManagerWriterLeaseKey, l.Holder, l.Token, l.Epoch).Scan(&probation, &hasHandover)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrWriterLeaseLost
			}
			if err != nil {
				return err
			}
			if probation {
				return ErrWriterLeaseProbation
			}
			if hasHandover {
				return ErrWriterLeaseLost
			}
			_, err = tx.Exec(ctx, `UPDATE `+managerWriterLeasesTable+`
				SET handover_to = $2,
				    takeback_token = $3,
				    handover_until = GREATEST(t.now_ts, acquired_at) + make_interval(secs => $4),
				    expires_at = GREATEST(expires_at, GREATEST(t.now_ts, acquired_at) + make_interval(secs => $4)),
				    updated_at = now()
				FROM (SELECT clock_timestamp() AS now_ts) t
				WHERE lease_key = $1`,
				ManagerWriterLeaseKey, handoverTo, takebackToken, ttl.Seconds())
			return err
		})
	})
}

// AdoptManagerWriterLease atomically adopts an active unexpired handover window matching handoverToken,
// advancing epoch (e -> e+1) under holder with probation = true while preserving takeback_token and recording
// handover_to = holder so TakeBack can distinguish this probation child from an N-1 takeover after crash.
// Follows global 3-layer lock order: Layer 1 settings['assistant.writer_lease'] -> Layer 2 manager_writer_leases.
func (d *DB) AdoptManagerWriterLease(ctx context.Context, holder, handoverToken string, ttl time.Duration) (*ManagerWriterLease, error) {
	if d.sets == HubSet {
		return nil, errors.New("writer lease requires a manager database")
	}
	if strings.TrimSpace(holder) == "" {
		return nil, errors.New("writer lease holder is required")
	}
	if strings.TrimSpace(handoverToken) == "" {
		return nil, ErrWriterLeaseLost
	}
	ttl = clampWriterLeaseTTL(ttl)
	token := leaseRandom()
	out := &ManagerWriterLease{Holder: holder, Token: token, Probation: true}
	err := d.withWriterLeaseConn(ctx, "adopt", func(ctx context.Context, conn *pgxpool.Conn) error {
		return pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			legacyEpoch, err := d.lockLegacyWriterLeaseEpochTx(ctx, tx)
			if err != nil {
				return err
			}
			var curEpoch int64
			err = tx.QueryRow(ctx, `SELECT epoch
				FROM `+managerWriterLeasesTable+`
				WHERE lease_key = $1
				  AND released = false
				  AND handover_to <> ''
				  AND handover_to = $2
				  AND handover_until IS NOT NULL
				  AND handover_until > acquired_at
				  AND handover_until > clock_timestamp()
				FOR UPDATE`,
				ManagerWriterLeaseKey, handoverToken).Scan(&curEpoch)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrWriterLeaseLost
			}
			if err != nil {
				return err
			}
			var acquiredAt time.Time
			if err := tx.QueryRow(ctx, `UPDATE `+managerWriterLeasesTable+`
				SET epoch = GREATEST(epoch, $2::bigint) + 1,
				    holder = $3::text,
				    token = $4::text,
				    acquired_at = clock_timestamp(),
				    expires_at = clock_timestamp() + make_interval(secs => $5),
				    released = false,
				    probation = true,
				    handover_to = $3::text,
				    handover_until = NULL,
				    updated_at = now()
				WHERE lease_key = $1
				RETURNING epoch, acquired_at, expires_at`,
				ManagerWriterLeaseKey, max(curEpoch, legacyEpoch), holder, token, ttl.Seconds(),
			).Scan(&out.Epoch, &acquiredAt, &out.ExpiresAt); err != nil {
				return err
			}
			if !settingmap.WritesEnabled() {
				if err := settingmap.Restore(ctx, tx); err != nil {
					return err
				}
			}
			return d.upsertWriterLeaseMirrorTx(ctx, tx, out.Epoch, holder, token, acquiredAt)
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ConfirmManagerWriterLease atomically verifies l holds the active unexpired probation lease, clears probation
// and handover/takeback tokens, flushes overlay (or d's active probation overlay when overlay == nil) into
// settings in strict lexicographical key order, and updates the N-1 sentinel mirror in one transaction.
//
// Strictly follows the repo-wide 3-layer global lock order (dr.go) to prevent 40P01 deadlocks:
// Layer 1: settings['assistant.writer_lease'] FOR UPDATE -> Layer 2: manager_writer_leases FOR UPDATE ->
// Layer 3: settings[other keys, lexicographically sorted].
//
// When overlay == nil, the active overlay is sealed before opening the transaction so concurrent whitelisted
// writes fall through to Postgres and serialize behind Layer 2 instead of being silently dropped on commit.
func (d *DB) ConfirmManagerWriterLease(ctx context.Context, l *ManagerWriterLease, overlay []SettingOverlayOp) error {
	if d.sets == HubSet {
		return errors.New("writer lease requires a manager database")
	}
	if l == nil {
		return ErrWriterLeaseLost
	}
	fromActive := overlay == nil
	sealed := false
	if fromActive {
		var sealErr error
		overlay, sealed, sealErr = d.probationOverlay.beginSeal()
		if sealErr != nil {
			return sealErr
		}
	}
	ops, err := prepareOverlayFlush(overlay)
	if err != nil {
		if sealed {
			d.probationOverlay.abortSeal()
		}
		return err
	}
	var expiresAt time.Time
	err = d.withWriterLeaseConn(ctx, "confirm", func(ctx context.Context, conn *pgxpool.Conn) error {
		return pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			// Layer 1: lock ONLY settings['assistant.writer_lease'] FOR UPDATE.
			if _, err := d.lockLegacyWriterLeaseEpochTx(ctx, tx); err != nil {
				return err
			}
			// Layer 2: lock and transition manager_writer_leases FOR UPDATE.
			var acquiredAt time.Time
			err := tx.QueryRow(ctx, `SELECT acquired_at
				FROM `+managerWriterLeasesTable+`
				WHERE lease_key = $1
				  AND holder = $2
				  AND token = $3
				  AND epoch = $4
				  AND released = false
				  AND probation = true
				  AND expires_at > clock_timestamp()
				FOR UPDATE`,
				ManagerWriterLeaseKey, l.Holder, l.Token, l.Epoch).Scan(&acquiredAt)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrWriterLeaseLost
			}
			if err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `UPDATE `+managerWriterLeasesTable+`
				SET probation = false,
				    handover_to = '',
				    takeback_token = '',
				    handover_until = NULL,
				    updated_at = now()
				WHERE lease_key = $1
				RETURNING expires_at`,
				ManagerWriterLeaseKey).Scan(&expiresAt); err != nil {
				return err
			}
			// Layer 3: flush overlay ops in strict lexicographical key order (all keys != ManagerWriterLeaseKey).
			table := d.settingsTable()
			for _, op := range ops {
				if op.Delete {
					if _, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE key = $1`, op.Key); err != nil {
						return err
					}
					continue
				}
				var curRev int64
				if settingmap.Split(table, op.Key) {
					if curRev, _, err = settingmap.Put(ctx, tx, op.Key, op.Value, -1); err != nil {
						return err
					}
				} else {
					insertRev := max(op.MinRevision, 1)
					if err := tx.QueryRow(ctx, `INSERT INTO `+table+` (key, value, revision, updated_at)
						VALUES ($1, $2, $3::bigint, now())
						ON CONFLICT (key) DO UPDATE SET value = $2, updated_at = now()
						RETURNING revision`, op.Key, op.Value, insertRev).Scan(&curRev); err != nil {
						return err
					}
				}
				// Ensure post-Confirm PG revision never regresses below any revision observed during Stage A.
				targetRev := op.MinRevision
				if targetRev == 0 && op.ExtraBumps > 0 {
					targetRev = curRev + op.ExtraBumps
				}
				if targetRev-curRev > maxOverlayRevisionBumps {
					return fmt.Errorf("confirm writer lease overlay: revision bump delta for %s exceeds %d", op.Key, maxOverlayRevisionBumps)
				}
				for curRev < targetRev {
					if err := tx.QueryRow(ctx, `UPDATE `+table+` SET updated_at = now() WHERE key = $1 RETURNING revision`, op.Key).Scan(&curRev); err != nil {
						return err
					}
				}
			}
			// Update Layer-1 sentinel mirror (row lock already held).
			return d.upsertWriterLeaseMirrorTx(ctx, tx, l.Epoch, l.Holder, l.Token, acquiredAt)
		})
	})
	if err != nil {
		if sealed {
			d.probationOverlay.abortSeal()
		}
		return err
	}
	l.Probation = false
	for {
		cur := d.writerLease.Load()
		if cur == nil || cur.Epoch != l.Epoch || cur.Token != l.Token || cur.Holder != l.Holder {
			break
		}
		next := *cur
		next.Probation = false
		if expiresAt.After(next.ExpiresAt) {
			next.ExpiresAt = expiresAt
		}
		if d.writerLease.CompareAndSwap(cur, &next) {
			break
		}
	}
	if sealed {
		d.probationOverlay.finishSeal()
	}
	return nil
}

// TakeBackManagerWriterLease atomically reclaims the writer lease using takebackToken (whether before Adopt
// or while the adopted child is still in probation), advancing epoch (e+1 -> e+2) under holder with
// probation = false, clearing all handover/takeback tokens, and updating the N-1 sentinel mirror.
// Guarded against hijacking a live N-1 binary that took over after an expired handover or crashed probation child.
// Follows global 3-layer lock order: Layer 1 settings['assistant.writer_lease'] -> Layer 2 manager_writer_leases.
func (d *DB) TakeBackManagerWriterLease(ctx context.Context, holder, takebackToken string, ttl time.Duration) (*ManagerWriterLease, error) {
	if d.sets == HubSet {
		return nil, errors.New("writer lease requires a manager database")
	}
	if strings.TrimSpace(holder) == "" {
		return nil, errors.New("writer lease holder is required")
	}
	if strings.TrimSpace(takebackToken) == "" {
		return nil, ErrWriterLeaseLost
	}
	ttl = clampWriterLeaseTTL(ttl)
	token := leaseRandom()
	out := &ManagerWriterLease{Holder: holder, Token: token, Probation: false}
	err := d.withWriterLeaseConn(ctx, "takeback", func(ctx context.Context, conn *pgxpool.Conn) error {
		return pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			legacyEpoch, err := d.lockLegacyWriterLeaseEpochTx(ctx, tx)
			if err != nil {
				return err
			}
			var curEpoch int64
			err = tx.QueryRow(ctx, `SELECT epoch
				FROM `+managerWriterLeasesTable+`
				WHERE lease_key = $1
				  AND released = false
				  AND takeback_token <> ''
				  AND takeback_token = $2
				  AND (
				      (probation = true AND holder = handover_to)
				      OR (probation = false AND handover_until IS NOT NULL AND handover_until > acquired_at)
				  )
				FOR UPDATE`,
				ManagerWriterLeaseKey, takebackToken).Scan(&curEpoch)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrWriterLeaseLost
			}
			if err != nil {
				return err
			}
			var acquiredAt time.Time
			if err := tx.QueryRow(ctx, `UPDATE `+managerWriterLeasesTable+`
				SET epoch = GREATEST(epoch, $2::bigint) + 1,
				    holder = $3::text,
				    token = $4::text,
				    acquired_at = clock_timestamp(),
				    expires_at = clock_timestamp() + make_interval(secs => $5),
				    released = false,
				    probation = false,
				    handover_to = '',
				    takeback_token = '',
				    handover_until = NULL,
				    updated_at = now()
				WHERE lease_key = $1
				RETURNING epoch, acquired_at, expires_at`,
				ManagerWriterLeaseKey, max(curEpoch, legacyEpoch), holder, token, ttl.Seconds(),
			).Scan(&out.Epoch, &acquiredAt, &out.ExpiresAt); err != nil {
				return err
			}
			if !settingmap.WritesEnabled() {
				if err := settingmap.Restore(ctx, tx); err != nil {
					return err
				}
			}
			return d.upsertWriterLeaseMirrorTx(ctx, tx, out.Epoch, holder, token, acquiredAt)
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (d *DB) lockLegacyWriterLeaseEpochTx(ctx context.Context, tx pgx.Tx) (int64, error) {
	var legacyEpoch int64
	err := tx.QueryRow(ctx, `SELECT COALESCE(CASE WHEN jsonb_typeof(value) = 'object' AND COALESCE(value->>'epoch', '') ~ '^[1-9][0-9]{0,17}$'
		THEN (value->>'epoch')::bigint END, 0)
		FROM `+d.settingsTable()+`
		WHERE key = $1
		FOR UPDATE`, ManagerWriterLeaseKey).Scan(&legacyEpoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return legacyEpoch, err
}

func (d *DB) upsertWriterLeaseMirrorTx(ctx context.Context, tx pgx.Tx, epoch int64, holder, token string, acquiredAt time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO `+d.settingsTable()+` (key, value, updated_at)
		VALUES ($1, jsonb_build_object(
			'epoch', $2::bigint,
			'holder', $3::text,
			'token', $4::text,
			'acquired_at', to_jsonb($5::timestamptz),
			'expires_at', to_jsonb('infinity'::timestamptz),
			'released', false,
			'mirror', true
		), now())
		ON CONFLICT (key) DO UPDATE SET
			value = EXCLUDED.value,
			updated_at = now()`,
		ManagerWriterLeaseKey, epoch, holder, token, acquiredAt)
	return err
}

func prepareOverlayFlush(in []SettingOverlayOp) ([]SettingOverlayOp, error) {
	byKey := make(map[string]SettingOverlayOp, len(in))
	for _, op := range in {
		if op.Key == "" {
			continue
		}
		if op.Key == ManagerWriterLeaseKey {
			return nil, ErrWriterLeaseLost
		}
		if isHubKey(op.Key) {
			return nil, fmt.Errorf("confirm writer lease overlay: %s is a hub key", op.Key)
		}
		if op.MinRevision < 0 || op.ExtraBumps < 0 || op.ExtraBumps > maxOverlayRevisionBumps {
			return nil, fmt.Errorf("confirm writer lease overlay: invalid revision bounds for %s", op.Key)
		}
		clean := SettingOverlayOp{Key: op.Key, Delete: op.Delete, MinRevision: op.MinRevision, ExtraBumps: op.ExtraBumps}
		if !op.Delete {
			raw, err := sanitizeSettingJSONB(op.Key, op.Value)
			if err != nil {
				return nil, err
			}
			clean.Value = raw
		}
		byKey[op.Key] = clean
	}
	ops := make([]SettingOverlayOp, 0, len(byKey))
	for _, op := range byKey {
		ops = append(ops, op)
	}
	slices.SortFunc(ops, func(a, b SettingOverlayOp) int { return cmp.Compare(a.Key, b.Key) })
	return ops, nil
}
