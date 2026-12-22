package db

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nwverse/persona/server/internal/db/settingmap"
)

// ManagerWriterLeaseKey is the lease key identifying the active single-writer lease and monotonic epoch.
const ManagerWriterLeaseKey = "assistant.writer_lease"

// managerWriterLeasesTable holds single-writer leases in a dedicated lightweight table so renewals and
// write fences are isolated from large JSONB settings rows, settings TOAST autovacuum truncations, and
// settings table-level absence fences.
const managerWriterLeasesTable = "manager_writer_leases"

// ErrWriterLeaseLost reports that this manager's writer lease was superseded by a newer epoch, expired, or released.
var ErrWriterLeaseLost = errors.New("manager writer lease lost")

// ErrWriterLeaseProbation reports that this manager's writer lease is in handover probation (Stage A),
// so database writes are refused fail-closed in both observe and enforce modes until ConfirmManagerWriterLease.
var ErrWriterLeaseProbation = errors.New("manager writer lease is in probation")

// Writer-lease error phases distinguish connection pool acquisition from SQL execution.
const (
	WriterLeasePhasePoolAcquire = "pool_acquire"
	WriterLeasePhaseSQLExec     = "sql_exec"
)

// WriterLeaseError reports the failing phase, selected pool and elapsed times while preserving the underlying error.
type WriterLeaseError struct {
	Op         string
	Phase      string
	PoolRole   PoolRole
	AcquireDur time.Duration
	ExecDur    time.Duration
	Err        error
}

func (e *WriterLeaseError) Error() string {
	pool := e.PoolRole.String()
	if pool == "" {
		pool = "primary"
	}
	return fmt.Sprintf("writer lease %s (%s, pool=%s, acquire=%s, sql_exec=%s): %v",
		e.Op, e.Phase, pool, e.AcquireDur.Round(time.Millisecond), e.ExecDur.Round(time.Millisecond), e.Err)
}

func (e *WriterLeaseError) Unwrap() error { return e.Err }

// WriterLeaseTiming records the selected pool and phase durations from one writer-lease DB call.
type WriterLeaseTiming struct {
	PoolRole   PoolRole
	AcquireDur time.Duration
	ExecDur    time.Duration
}

type writerLeaseTimingKey struct{}

// WithWriterLeaseTiming attaches a timing recorder. Callers provide a separate recorder for concurrent calls.
func WithWriterLeaseTiming(ctx context.Context, out *WriterLeaseTiming) context.Context {
	if out == nil {
		return ctx
	}
	return context.WithValue(ctx, writerLeaseTimingKey{}, out)
}

// WriterLeaseTimingFromContext returns the attached recorder, or nil.
func WriterLeaseTimingFromContext(ctx context.Context) *WriterLeaseTiming {
	if ctx == nil {
		return nil
	}
	out, _ := ctx.Value(writerLeaseTimingKey{}).(*WriterLeaseTiming)
	return out
}

// withWriterLeaseConn measures the dedicated lease pool acquisition separately from the statement and scan.
func (d *DB) withWriterLeaseConn(ctx context.Context, op string, run func(context.Context, *pgxpool.Conn) error) error {
	ctx = WithRole(ctx, PoolLease)
	start := time.Now()
	conn, role, err := d.pool.acquireWithRole(ctx)
	timing := WriterLeaseTiming{PoolRole: role, AcquireDur: time.Since(start)}
	phase := WriterLeasePhasePoolAcquire
	if err == nil {
		defer conn.Release()
		phase = WriterLeasePhaseSQLExec
		start = time.Now()
		err = run(ctx, conn)
		timing.ExecDur = time.Since(start)
	}
	if out := WriterLeaseTimingFromContext(ctx); out != nil {
		*out = timing
	}
	if err != nil {
		return &WriterLeaseError{Op: op, Phase: phase, PoolRole: role, AcquireDur: timing.AcquireDur, ExecDur: timing.ExecDur, Err: err}
	}
	return nil
}

// ManagerWriterLease identifies the active single-writer lease a manager holds over its database.
// Epoch increases strictly monotonically across acquisitions, handovers, and takeovers (the row is kept on release).
type ManagerWriterLease struct {
	Holder    string
	Token     string
	Epoch     int64
	ExpiresAt time.Time
	Probation bool
}

const (
	defaultWriterLeaseTTL = 15 * time.Second
	minWriterLeaseTTL     = 50 * time.Millisecond
	maxWriterLeaseTTL     = 10 * time.Minute
)

func clampWriterLeaseTTL(ttl time.Duration) time.Duration {
	if ttl <= 0 {
		return defaultWriterLeaseTTL
	}
	if ttl < minWriterLeaseTTL {
		return minWriterLeaseTTL
	}
	if ttl > maxWriterLeaseTTL {
		return maxWriterLeaseTTL
	}
	return ttl
}

// SetWriterLease binds (or clears when nil) the active single-writer lease fenced on this pool's setting writes.
func (d *DB) SetWriterLease(l *ManagerWriterLease) {
	if l == nil {
		d.writerLease.Store(nil)
		return
	}
	cp := *l
	d.writerLease.Store(&cp)
}

// WriterLease returns a copy of the active single-writer lease bound to this pool, or nil.
func (d *DB) WriterLease() *ManagerWriterLease {
	l := d.writerLease.Load()
	if l == nil {
		return nil
	}
	cp := *l
	return &cp
}

// AcquireManagerWriterLease grants the single-writer lease to holder when no other live holder owns it
// (absent, released, expired, or already owned by holder), strictly incrementing epoch.
// Returns (nil, nil) when another live manager currently holds the lease.
func (d *DB) AcquireManagerWriterLease(ctx context.Context, holder string, ttl time.Duration) (*ManagerWriterLease, error) {
	return d.acquireManagerWriterLease(ctx, holder, ttl, false)
}

// TakeoverManagerWriterLease unconditionally acquires the single-writer lease for holder and advances epoch,
// immediately fencing any previous holder's subsequent writes and renewals.
func (d *DB) TakeoverManagerWriterLease(ctx context.Context, holder string, ttl time.Duration) (*ManagerWriterLease, error) {
	return d.acquireManagerWriterLease(ctx, holder, ttl, true)
}

func (d *DB) acquireManagerWriterLease(ctx context.Context, holder string, ttl time.Duration, force bool) (*ManagerWriterLease, error) {
	if d.sets == HubSet {
		return nil, errors.New("writer lease requires a manager database")
	}
	if holder == "" {
		return nil, errors.New("writer lease holder is required")
	}
	ttl = clampWriterLeaseTTL(ttl)
	token := leaseRandom()
	op := "acquire"
	where := `WHERE (
		l.released = true
		OR l.expires_at <= clock_timestamp()
		OR (l.handover_until IS NOT NULL AND l.handover_until > l.acquired_at AND l.handover_until <= clock_timestamp())
		OR l.holder = $2::text
		OR ($6::boolean AND l.epoch <= $5::bigint)
	)
	AND (l.released = true OR l.handover_until IS NULL OR l.handover_until <= l.acquired_at OR l.handover_until <= clock_timestamp())`
	if force {
		op = "takeover"
		where = ""
	}
	l := &ManagerWriterLease{Holder: holder, Token: token}
	err := d.withWriterLeaseConn(ctx, op, func(ctx context.Context, conn *pgxpool.Conn) error {
		// Serialize acquire/takeover atomically across both settings and manager_writer_leases
		// in a single transaction (always locking settings first, matching CompareSettingsRevisions
		// lock order to prevent deadlocks). Mirror-writing a fail-closed sentinel row
		// (expires_at = 'infinity', released = false, mirror = true) into settings prevents an N-1
		// binary from acquiring a second active lease during rollback or coexistence, while
		// steady-state renewals, reclaims, and write fences never touch settings.
		// Note: acquire/takeover/release touch settings and therefore still respect any
		// ACCESS EXCLUSIVE lock on settings (acceptable for rare lifecycle transitions).
		var errMirrorRace = errors.New("concurrent legacy lease insert")
		txErr := pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			var legacyEpoch int64
			var legacyHolder string
			var legacyReleased bool
			var legacyLive bool
			var legacyMirror bool
			legacyErr := tx.QueryRow(ctx, `SELECT
				COALESCE(CASE WHEN jsonb_typeof(value) = 'object' AND COALESCE(value->>'epoch', '') ~ '^[1-9][0-9]{0,17}$'
					THEN (value->>'epoch')::bigint END, 0),
				CASE WHEN jsonb_typeof(value) = 'object' THEN COALESCE(value->>'holder', '') ELSE '' END,
				CASE WHEN jsonb_typeof(value) = 'object' AND lower(COALESCE(value->>'released', '')) IN ('true', 'false')
					THEN (value->>'released')::boolean ELSE false END,
				CASE WHEN jsonb_typeof(value) = 'object'
				          AND value ? 'expires_at'
				          AND pg_input_is_valid(value->>'expires_at', 'timestamptz')
					THEN (value->>'expires_at')::timestamptz > clock_timestamp() ELSE false END,
				CASE WHEN jsonb_typeof(value) = 'object' AND lower(COALESCE(value->>'mirror', '')) IN ('true', 'false')
					THEN (value->>'mirror')::boolean ELSE false END
				FROM `+d.settingsTable()+`
				WHERE key = $1
				FOR UPDATE`, ManagerWriterLeaseKey).Scan(&legacyEpoch, &legacyHolder, &legacyReleased, &legacyLive, &legacyMirror)
			if legacyErr != nil && !errors.Is(legacyErr, pgx.ErrNoRows) {
				return legacyErr
			}
			hadLegacyRow := legacyErr == nil

			legacyYieldedCur := false
			if hadLegacyRow && legacyEpoch > 0 {
				var curEpoch int64
				curErr := tx.QueryRow(ctx, `SELECT epoch FROM `+managerWriterLeasesTable+` WHERE lease_key = $1 FOR UPDATE`,
					ManagerWriterLeaseKey).Scan(&curEpoch)
				if curErr != nil && !errors.Is(curErr, pgx.ErrNoRows) {
					return curErr
				}
				// An N-owned mirror row carries expires_at = 'infinity' and mirror = true so N-1 fails
				// closed during coexistence, while another N instance still uses manager_writer_leases'
				// real TTL for crash recovery when legacyEpoch <= curEpoch. Any non-mirror row (written
				// by N-1) with legacyEpoch >= curEpoch is authoritative for N-1 liveness.
				legacyAuthoritative := !legacyMirror || legacyEpoch > curEpoch
				if !force && legacyAuthoritative && legacyEpoch >= curEpoch && !legacyReleased && legacyLive && legacyHolder != holder {
					l = nil
					return nil
				}
				legacyYieldedCur = legacyAuthoritative && (legacyReleased || !legacyLive) && legacyEpoch >= curEpoch
			}

			args := []any{ManagerWriterLeaseKey, holder, token, ttl.Seconds(), legacyEpoch}
			if !force {
				args = append(args, legacyYieldedCur)
			}
			var acquiredAt time.Time
			err := tx.QueryRow(ctx, `INSERT INTO `+managerWriterLeasesTable+` AS l (
				lease_key, epoch, holder, token, acquired_at, expires_at, released, updated_at
			)
			VALUES (
				$1,
				GREATEST($5::bigint, 0) + 1,
				$2::text,
				$3::text,
				clock_timestamp(),
				clock_timestamp() + make_interval(secs => $4),
				false,
				now()
			)
			ON CONFLICT (lease_key) DO UPDATE SET
				epoch = GREATEST(l.epoch, $5::bigint) + 1,
				holder = $2::text,
				token = $3::text,
				acquired_at = clock_timestamp(),
				expires_at = clock_timestamp() + make_interval(secs => $4),
				released = false,
				handover_to = '',
				takeback_token = '',
				handover_until = NULL,
				probation = false,
				updated_at = now()
			`+where+`
			RETURNING epoch, acquired_at, expires_at`,
				args...).Scan(&l.Epoch, &acquiredAt, &l.ExpiresAt)
			if errors.Is(err, pgx.ErrNoRows) {
				l = nil
				return nil
			}
			if err != nil {
				return err
			}

			// A crashed writer may have left split headers. A compatibility-mode
			// takeover must restore those before publishing the new epoch.
			if !settingmap.WritesEnabled() {
				if err := settingmap.Restore(ctx, tx); err != nil {
					return err
				}
			}
			mirrorSQL := `INSERT INTO ` + d.settingsTable() + ` (key, value, updated_at)
			VALUES ($1, jsonb_build_object(
				'epoch', $2::bigint,
				'holder', $3::text,
				'token', $4::text,
				'acquired_at', to_jsonb($5::timestamptz),
				'expires_at', to_jsonb('infinity'::timestamptz),
				'released', false,
				'mirror', true
			), now())`
			if hadLegacyRow || force {
				mirrorSQL += `
				ON CONFLICT (key) DO UPDATE SET
					value = EXCLUDED.value,
					updated_at = now()`
				_, err = tx.Exec(ctx, mirrorSQL, ManagerWriterLeaseKey, l.Epoch, holder, token, acquiredAt)
				return err
			}
			// On a brand-new database where settings had no row when we ran SELECT FOR UPDATE,
			// fail closed if a concurrent N-1 writer inserted the key first so both tables roll back.
			mirrorSQL += ` ON CONFLICT (key) DO NOTHING RETURNING 1`
			var inserted int
			if err := tx.QueryRow(ctx, mirrorSQL, ManagerWriterLeaseKey, l.Epoch, holder, token, acquiredAt).Scan(&inserted); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return errMirrorRace
				}
				return err
			}
			return nil
		})
		if errors.Is(txErr, errMirrorRace) {
			l = nil
			return nil
		}
		return txErr
	})
	if err != nil {
		return nil, err
	}
	return l, nil
}

// RenewManagerWriterLease extends l's expiry while it is still the active, un-released epoch.
// Returns ErrWriterLeaseLost once another holder took over, or the lease expired or was released.
func (d *DB) RenewManagerWriterLease(ctx context.Context, l *ManagerWriterLease, ttl time.Duration) error {
	return d.extendManagerWriterLease(ctx, l, ttl, false)
}

// ReclaimManagerWriterLease extends l even after expiry if it still matches the unreleased lease row.
// The UPDATE serializes with acquisition on the lease row. Every acquisition changes the token and epoch,
// so a match proves no other writer acquired the lease during the gap.
func (d *DB) ReclaimManagerWriterLease(ctx context.Context, l *ManagerWriterLease, ttl time.Duration) error {
	return d.extendManagerWriterLease(ctx, l, ttl, true)
}

func (d *DB) extendManagerWriterLease(ctx context.Context, l *ManagerWriterLease, ttl time.Duration, allowExpired bool) error {
	if d.sets == HubSet {
		return errors.New("writer lease requires a manager database")
	}
	if l == nil {
		return ErrWriterLeaseLost
	}
	ttl = clampWriterLeaseTTL(ttl)
	op := "renew"
	if allowExpired {
		op = "reclaim"
	}
	var expiresAt time.Time
	var probation bool
	// A write can report expiry after the renewal loop has already extended the lease.
	// Updating only expires_at and updated_at (neither part of any unique index) takes FOR NO KEY UPDATE,
	// so renewals do not block on same-holder write transactions holding FOR KEY SHARE while still
	// serializing against Acquire, Takeover, and Release (which update unique-indexed columns and take FOR UPDATE).
	err := d.withWriterLeaseConn(ctx, op, func(ctx context.Context, conn *pgxpool.Conn) error {
		err := conn.QueryRow(ctx, `UPDATE `+managerWriterLeasesTable+`
		SET expires_at = GREATEST(
			clock_timestamp() + make_interval(secs => $5),
			CASE WHEN $6::boolean OR probation THEN expires_at END
		),
		    updated_at = now()
		WHERE lease_key = $1
		  AND holder = $2
		  AND token = $3
		  AND epoch = $4
		  AND released = false
		  AND (handover_until IS NULL OR handover_until <= acquired_at)
		  AND ($6::boolean OR expires_at > clock_timestamp())
		RETURNING expires_at, probation`,
			ManagerWriterLeaseKey, l.Holder, l.Token, l.Epoch, ttl.Seconds(), allowExpired).Scan(&expiresAt, &probation)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrWriterLeaseLost
		}
		return err
	})
	if err != nil {
		return err
	}
	l.ExpiresAt = expiresAt
	for {
		cur := d.writerLease.Load()
		if cur == nil || cur.Epoch != l.Epoch || cur.Token != l.Token || cur.Holder != l.Holder {
			break
		}
		next := *cur
		if expiresAt.After(next.ExpiresAt) {
			next.ExpiresAt = expiresAt
		}
		// Probation transitions monotonically true -> false; an in-flight Renew must never flip it back to true.
		next.Probation = cur.Probation && probation
		if d.writerLease.CompareAndSwap(cur, &next) {
			break
		}
	}
	return nil
}

// ReleaseManagerWriterLease marks l as released in both manager_writer_leases and the legacy settings mirror
// while keeping the row so epoch remains monotonic for the next holder (including an N-1 rollback binary).
// A lease already superseded by a newer epoch is left untouched.
func (d *DB) ReleaseManagerWriterLease(ctx context.Context, l *ManagerWriterLease) error {
	if d.sets == HubSet || l == nil {
		return nil
	}
	return d.withWriterLeaseConn(ctx, "release", func(ctx context.Context, conn *pgxpool.Conn) error {
		return pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			// Lock the legacy settings mirror row first to keep global lock order (settings -> manager_writer_leases).
			var present int
			if err := tx.QueryRow(ctx, `SELECT 1 FROM `+d.settingsTable()+` WHERE key = $1 FOR UPDATE`, ManagerWriterLeaseKey).Scan(&present); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			tag, err := tx.Exec(ctx, `UPDATE `+managerWriterLeasesTable+`
			SET released = true,
			    handover_to = '',
			    takeback_token = '',
			    handover_until = NULL,
			    probation = false,
			    updated_at = now()
			WHERE lease_key = $1
			  AND holder = $2
			  AND token = $3
			  AND epoch = $4
			  AND released = false`,
				ManagerWriterLeaseKey, l.Holder, l.Token, l.Epoch)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			if err := settingmap.Restore(ctx, tx); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `UPDATE `+d.settingsTable()+`
			SET value = jsonb_set(value, '{released}', 'true'::jsonb),
			    updated_at = now()
			WHERE key = $1
			  AND jsonb_typeof(value) = 'object'
			  AND value->>'holder' = $2
			  AND value->>'token' = $3
			  AND COALESCE(value->>'epoch', '') ~ '^[1-9][0-9]{0,17}$'
			  AND (value->>'epoch')::bigint = $4
			  AND COALESCE(CASE WHEN lower(COALESCE(value->>'released', '')) IN ('true', 'false')
			      THEN (value->>'released')::boolean END, false) = false`,
				ManagerWriterLeaseKey, l.Holder, l.Token, l.Epoch)
			return err
		})
	})
}

// checkWriterLeaseTx atomically verifies inside tx that l is still the live, active writer epoch
// and stamps the transaction-local persona.writer_epoch GUC in a single roundtrip.
// Locking the lease row FOR KEY SHARE allows concurrent writes and non-key expiry renewals (FOR NO KEY UPDATE)
// from the same holder while still serializing against Acquire, Takeover, and Release (which modify
// unique-indexed epoch/released columns and therefore take FOR UPDATE), closing any window between lease
// check and commit.
func (d *DB) checkWriterLeaseTx(ctx context.Context, tx pgx.Tx, l *ManagerWriterLease) error {
	if l == nil || d.sets == HubSet {
		return nil
	}
	if w, ok := tx.(*writerTx); ok && w.checked {
		return nil
	}
	var epochStr string
	var probation bool
	var handedOver bool
	err := tx.QueryRow(ctx, `SELECT
		CASE WHEN NOT probation AND (handover_until IS NULL OR handover_until <= acquired_at)
			THEN set_config('persona.writer_epoch', epoch::text, true)
			ELSE ''
		END,
		probation,
		(handover_until IS NOT NULL AND handover_until > acquired_at)
		FROM `+managerWriterLeasesTable+`
		WHERE lease_key = $1
		  AND holder = $2
		  AND token = $3
		  AND epoch = $4
		  AND released = false
		  AND expires_at > clock_timestamp()
		FOR KEY SHARE`,
		ManagerWriterLeaseKey, l.Holder, l.Token, l.Epoch).Scan(&epochStr, &probation, &handedOver)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrWriterLeaseLost
	}
	if err != nil {
		return err
	}
	if probation {
		return ErrWriterLeaseProbation
	}
	if handedOver {
		return ErrWriterLeaseLost
	}
	if w, ok := tx.(*writerTx); ok {
		w.checked = true // FOR KEY SHARE holds the lease row through commit.
	}
	return nil
}

// writerTx carries the epoch captured before acquiring a connection. This lets
// a task projection or core-table write fence a caller-owned transaction (split,
// inbox import, delegation) without a second pool acquire or locking unrelated reads.
type writerTx struct {
	pgx.Tx
	db            *DB
	lease         *ManagerWriterLease
	checked       bool
	observedStale bool
}

// Begin creates a savepoint child wrapped in its own *writerTx so checked/observedStale state
// established by the outer transaction propagates down while savepoint-local checks cannot leak
// back into the parent on savepoint rollback.
func (w *writerTx) Begin(ctx context.Context) (pgx.Tx, error) {
	sub, err := w.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &writerTx{
		Tx:            sub,
		db:            w.db,
		lease:         w.lease,
		checked:       w.checked,
		observedStale: w.observedStale,
	}, nil
}

func checkProjectionWriter(ctx context.Context, tx pgx.Tx) error {
	w, ok := tx.(*writerTx)
	if !ok || w.checked {
		return nil
	}
	return w.db.checkWriterLeaseTx(ctx, w, w.lease)
}
