package db

import (
	"context"
	"errors"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// EnvWriterFenceMode controls whether core-table writer_epoch fencing observes or enforces
// stale-lease rejections: "observe" (default) logs and counts; "enforce" fails closed with ErrWriterLeaseLost.
const EnvWriterFenceMode = "PERSONA_WRITER_FENCE_MODE"

const writerFenceLogEvery = time.Minute

// WriterFenceMode selects observe vs enforce behavior for fenced core-table writes.
type WriterFenceMode struct{ name string }

var (
	WriterFenceModeObserve = WriterFenceMode{name: "observe"}
	WriterFenceModeEnforce = WriterFenceMode{name: "enforce"}
)

func (m WriterFenceMode) String() string {
	if m.name == "" {
		return WriterFenceModeObserve.name
	}
	return m.name
}

func (m WriterFenceMode) IsEnforce() bool { return m.name == WriterFenceModeEnforce.name }
func (m WriterFenceMode) IsObserve() bool { return !m.IsEnforce() }

// ParseWriterFenceMode enables enforce only on explicit case-insensitive "enforce"; all else observes.
func ParseWriterFenceMode(raw string) WriterFenceMode {
	if strings.EqualFold(strings.TrimSpace(raw), WriterFenceModeEnforce.name) {
		return WriterFenceModeEnforce
	}
	return WriterFenceModeObserve
}

// WriterFenceModeFromEnv reads PERSONA_WRITER_FENCE_MODE, defaulting to WriterFenceModeObserve.
func WriterFenceModeFromEnv() WriterFenceMode {
	return ParseWriterFenceMode(os.Getenv(EnvWriterFenceMode))
}

// WriterFenceStats summarizes core-table writer_epoch fence checks, observations, and enforcements.
type WriterFenceStats struct {
	Mode               WriterFenceMode
	CheckedTotal       int64
	ObservedStaleTotal int64
	EnforcedStaleTotal int64
}

type writerFenceState struct {
	mu                 sync.Mutex
	modeOverride       WriterFenceMode
	hasModeOverride    bool
	logf               func(string, ...any)
	lastLogAt          time.Time
	checkHook          func(context.Context, pgx.Tx, *ManagerWriterLease) error // tests: inject non-lease-lost errors
	checkedTotal       atomic.Int64
	observedStaleTotal atomic.Int64
	enforcedStaleTotal atomic.Int64
}

// SetWriterFenceMode overrides PERSONA_WRITER_FENCE_MODE for this DB handle.
func (d *DB) SetWriterFenceMode(mode WriterFenceMode) {
	d.writerFence.mu.Lock()
	d.writerFence.modeOverride = mode
	d.writerFence.hasModeOverride = true
	d.writerFence.mu.Unlock()
}

// ClearWriterFenceMode clears any per-DB mode override so PERSONA_WRITER_FENCE_MODE applies.
func (d *DB) ClearWriterFenceMode() {
	d.writerFence.mu.Lock()
	d.writerFence.modeOverride = WriterFenceMode{}
	d.writerFence.hasModeOverride = false
	d.writerFence.mu.Unlock()
}

// WriterFenceMode returns the active core-table writer fence mode for this DB handle.
func (d *DB) WriterFenceMode() WriterFenceMode {
	d.writerFence.mu.Lock()
	override, has := d.writerFence.modeOverride, d.writerFence.hasModeOverride
	d.writerFence.mu.Unlock()
	if has {
		return override
	}
	return WriterFenceModeFromEnv()
}

// SetWriterFenceLogf sets the logger used for rate-limited observe-mode stale-write warnings.
func (d *DB) SetWriterFenceLogf(fn func(string, ...any)) {
	d.writerFence.mu.Lock()
	d.writerFence.logf = fn
	d.writerFence.mu.Unlock()
}

// WriterFenceStats returns a point-in-time snapshot of core-table writer_epoch fence counters.
func (d *DB) WriterFenceStats() WriterFenceStats {
	return WriterFenceStats{
		Mode:               d.WriterFenceMode(),
		CheckedTotal:       d.writerFence.checkedTotal.Load(),
		ObservedStaleTotal: d.writerFence.observedStaleTotal.Load(),
		EnforcedStaleTotal: d.writerFence.enforcedStaleTotal.Load(),
	}
}

func (d *DB) logObservedStaleWrite(tableName string, epoch int64) {
	now := time.Now()
	if d.nowFn != nil {
		now = d.nowFn()
	}
	d.writerFence.mu.Lock()
	if !d.writerFence.lastLogAt.IsZero() && now.Sub(d.writerFence.lastLogAt) < writerFenceLogEvery {
		d.writerFence.mu.Unlock()
		return
	}
	d.writerFence.lastLogAt = now
	logf := d.writerFence.logf
	d.writerFence.mu.Unlock()
	if logf == nil && d.pool != nil && d.pool.guard != nil {
		logf = d.pool.guard.logf
	}
	if logf == nil {
		logf = log.Printf
	}
	logf("db writer fence [observe]: stale writer lease (epoch %d) writing table %s (observed_stale_total=%d)",
		epoch, tableName, d.writerFence.observedStaleTotal.Load())
}

// writerFenceQuerier is the common Exec/Query/QueryRow surface implemented by *guardedPool and pgx.Tx.
type writerFenceQuerier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// fenceWriterTx enforces or observes the manager writer lease inside an open transaction.
// Deduplicates FOR KEY SHARE via writerTx.checked when valid; in observe mode softens ONLY
// errors.Is(err, ErrWriterLeaseLost) so all other errors (including future ErrWriterLeaseProbation)
// remain strictly fail-closed.
func (d *DB) fenceWriterTx(ctx context.Context, tx pgx.Tx, tableName string) error {
	if d == nil || d.sets == HubSet {
		return nil
	}
	var l *ManagerWriterLease
	w, isWTx := tx.(*writerTx)
	if isWTx {
		if w.checked {
			return nil
		}
		if w.observedStale && d.WriterFenceMode().IsObserve() {
			return nil
		}
		l = w.lease
	} else {
		l = d.writerLease.Load()
	}
	if l == nil {
		return nil
	}
	d.writerFence.checkedTotal.Add(1)
	d.writerFence.mu.Lock()
	hook := d.writerFence.checkHook
	d.writerFence.mu.Unlock()
	var err error
	if hook != nil {
		err = hook(ctx, tx, l)
	} else {
		err = d.checkWriterLeaseTx(ctx, tx, l)
	}
	if err == nil {
		return nil
	}
	// W5-1 Forward Hook #6: observe mode softens ONLY ErrWriterLeaseLost.
	// Any other error (e.g. ErrWriterLeaseProbation, context cancellation, pool saturation, SQL failure)
	// MUST remain 100% fail-closed.
	if !errors.Is(err, ErrWriterLeaseLost) {
		return err
	}
	if d.WriterFenceMode().IsEnforce() {
		d.writerFence.enforcedStaleTotal.Add(1)
		return err
	}
	d.writerFence.observedStaleTotal.Add(1)
	if isWTx {
		w.observedStale = true
	}
	d.logObservedStaleWrite(tableName, l.Epoch)
	return nil
}

// checkFencedWriterTx applies fenceWriterTx when tx is a *writerTx opened on a leased manager DB.
func checkFencedWriterTx(ctx context.Context, tx pgx.Tx, tableName string) error {
	w, ok := tx.(*writerTx)
	if !ok || w.db == nil {
		return nil
	}
	return w.db.fenceWriterTx(ctx, w, tableName)
}

// fencedWrite executes fn directly on d.pool with zero extra transaction/lock overhead when no writer
// lease is configured or on HubSet; otherwise delegates to fencedWriteTx so fn runs inside a transaction
// fenced by FOR KEY SHARE + set_config('persona.writer_epoch', epoch::text, true).
func (d *DB) fencedWrite(ctx context.Context, tableName string, fn func(ctx context.Context, q writerFenceQuerier) error) error {
	if d.sets == HubSet {
		return fn(ctx, d.pool)
	}
	if d.writerLease.Load() == nil {
		return fn(ctx, d.pool)
	}
	return d.fencedWriteTx(ctx, tableName, func(txCtx context.Context, tx pgx.Tx) error {
		return fn(txCtx, tx)
	})
}

// fencedWriteTx always runs fn in a transaction and fences it via fenceWriterTx when a manager
// writer lease is active (zero extra lock/query on HubSet or when unleased).
func (d *DB) fencedWriteTx(ctx context.Context, tableName string, fn func(ctx context.Context, tx pgx.Tx) error) error {
	if d.sets == HubSet {
		return d.pool.txFunc(ctx, pgx.TxOptions{}, fn)
	}
	l := d.writerLease.Load()
	if l == nil {
		return d.pool.txFunc(ctx, pgx.TxOptions{}, fn)
	}
	return d.pool.txFunc(ctx, pgx.TxOptions{}, func(txCtx context.Context, tx pgx.Tx) error {
		wtx := &writerTx{Tx: tx, db: d, lease: l}
		if err := d.fenceWriterTx(txCtx, wtx, tableName); err != nil {
			return err
		}
		return fn(txCtx, wtx)
	})
}
