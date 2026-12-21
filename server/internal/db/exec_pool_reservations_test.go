package db

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestExecutionPoolReservationsLifecycleAndReadOnlyRestore(t *testing.T) {
	d := open(t)
	ctx := t.Context()

	l1, err := d.AcquireManagerWriterLease(ctx, "mgr-alpha", 10*time.Second)
	if err != nil || l1 == nil {
		t.Fatalf("acquire lease: %v %v", l1, err)
	}
	d.SetWriterLease(l1)

	if err := d.PutExecutionPoolReservation(ctx, "res-1", "gpu-pool", "pool:gpu-pool", 2*time.Minute); err != nil {
		t.Fatalf("put res-1: %v", err)
	}
	if err := d.PutExecutionPoolReservation(ctx, "res-2", "gpu-pool", "pool:gpu-pool", 2*time.Minute); err != nil {
		t.Fatalf("put res-2: %v", err)
	}

	active, err := d.ListActiveExecutionPoolReservations(ctx)
	if err != nil {
		t.Fatalf("ListActiveExecutionPoolReservations: %v", err)
	}
	if len(active) != 2 {
		t.Fatalf("active len = %d, want 2: %+v", len(active), active)
	}
	for _, r := range active {
		if r.Holder != "mgr-alpha" || r.WriterEpoch != l1.Epoch || r.PoolKey != "gpu-pool" || r.GroupName != "pool:gpu-pool" {
			t.Fatalf("unexpected row metadata: %+v", r)
		}
		if r.Remaining <= 0 || r.Remaining > 2*time.Minute+time.Second {
			t.Fatalf("unexpected PG-computed remaining: %v", r.Remaining)
		}
	}

	// Expire res-2 in Postgres via clock_timestamp().
	if _, err := d.pool.Exec(ctx, `UPDATE execution_pool_reservations SET expires_at = clock_timestamp() - interval '1 second'
		WHERE reservation_id = $1`, "res-2"); err != nil {
		t.Fatalf("expire res-2: %v", err)
	}

	// W5-1 Hook #9: ListExecutionPoolReservations MUST be strictly read-only AND close pgx.Rows before invoking callback.
	var seenKeys []string
	if err := d.ListExecutionPoolReservations(ctx, func(reservationKey, poolKey, groupName, holder string, writerEpoch int64, remaining time.Duration) {
		seenKeys = append(seenKeys, reservationKey)
		// Issuing a query on d inside callback proves pgx.Rows is already closed (no nested open rows).
		var n int
		if qerr := d.pool.QueryRow(ctx, `SELECT count(*) FROM execution_pool_reservations`).Scan(&n); qerr != nil {
			t.Errorf("query inside callback failed: %v", qerr)
		}
	}); err != nil {
		t.Fatalf("ListExecutionPoolReservations: %v", err)
	}
	if len(seenKeys) != 1 || seenKeys[0] != "res-1" {
		t.Fatalf("callback saw %v, want [res-1]", seenKeys)
	}
	// Expired res-2 must STILL exist because read-only restore never deletes.
	var totalRows int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM execution_pool_reservations`).Scan(&totalRows); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if totalRows != 2 {
		t.Fatalf("read-only List modified table (totalRows=%d, want 2)", totalRows)
	}

	// Delete res-1 (idempotent).
	if err := d.DeleteExecutionPoolReservation(ctx, "res-1"); err != nil {
		t.Fatalf("delete res-1: %v", err)
	}
	if err := d.DeleteExecutionPoolReservation(ctx, "res-1"); err != nil {
		t.Fatalf("repeat delete res-1: %v", err)
	}
	active, err = d.ListActiveExecutionPoolReservations(ctx)
	if err != nil || len(active) != 0 {
		t.Fatalf("active after delete = (%+v, %v), want empty", active, err)
	}
}

func TestExecutionPoolReservationsBoundedPruneAndPiggyback(t *testing.T) {
	d := open(t)
	ctx := t.Context()

	if err := d.PutExecutionPoolReservation(ctx, "live-1", "p1", "pool:p1", 2*time.Minute); err != nil {
		t.Fatalf("put live-1: %v", err)
	}
	for i := range 8 {
		if _, err := d.pool.Exec(ctx, `INSERT INTO execution_pool_reservations
			(reservation_id, pool_id, group_name, holder, writer_epoch, created_at, expires_at)
			VALUES ($1, 'p1', 'pool:p1', 'mgr-old', 1, clock_timestamp() - interval '10 minutes', clock_timestamp() - interval '1 second')`,
			fmt.Sprintf("exp-%d", i)); err != nil {
			t.Fatalf("seed expired %d: %v", i, err)
		}
	}
	deleted, err := d.PruneExpiredExecutionPoolReservations(ctx, 3)
	if err != nil || deleted != 3 {
		t.Fatalf("PruneExpiredExecutionPoolReservations(3) = (%d, %v), want (3, nil)", deleted, err)
	}
	// Reset throttle so next Put piggybacks cleanup of remaining 5 expired rows.
	d.poolResPruneAt.Store(0)
	if err := d.PutExecutionPoolReservation(ctx, "live-2", "p1", "pool:p1", 2*time.Minute); err != nil {
		t.Fatalf("put live-2: %v", err)
	}
	var expiredLeft, liveLeft int
	if err := d.pool.QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE expires_at <= clock_timestamp()),
		count(*) FILTER (WHERE expires_at > clock_timestamp())
		FROM execution_pool_reservations`).Scan(&expiredLeft, &liveLeft); err != nil {
		t.Fatalf("count post-prune: %v", err)
	}
	if expiredLeft != 0 || liveLeft != 2 {
		t.Fatalf("post-prune counts: expired=%d live=%d, want 0 and 2", expiredLeft, liveLeft)
	}
}

func TestExecutionPoolReservationsWriterFenceObserveEnforceAndProbation(t *testing.T) {
	d1 := open(t)
	d2 := connectTestDB(t)
	ctx := t.Context()

	l1, err := d1.AcquireManagerWriterLease(ctx, "mgr-1", 10*time.Second)
	if err != nil || l1 == nil {
		t.Fatalf("acquire l1: %v %v", l1, err)
	}
	d1.SetWriterLease(l1)
	l2, err := d2.TakeoverManagerWriterLease(ctx, "mgr-2", 10*time.Second)
	if err != nil || l2 == nil {
		t.Fatalf("takeover l2: %v %v", l2, err)
	}
	d2.SetWriterLease(l2)

	// Observe mode logs/counts and allows writes.
	d1.SetWriterFenceMode(WriterFenceModeObserve)
	d1.SetWriterFenceLogf(func(string, ...any) {})
	if err := d1.PutExecutionPoolReservation(ctx, "res-obs", "p1", "pool:p1", time.Minute); err != nil {
		t.Fatalf("[observe] Put: %v", err)
	}
	if err := d1.DeleteExecutionPoolReservation(ctx, "res-missing"); err != nil {
		t.Fatalf("[observe] Delete: %v", err)
	}
	if _, err := d1.PruneExpiredExecutionPoolReservations(ctx, 10); err != nil {
		t.Fatalf("[observe] Prune: %v", err)
	}
	// 1 primary Put + 1 decoupled piggyback Prune (fenced independently) + 1 Delete + 1 explicit Prune.
	if got := d1.WriterFenceStats().ObservedStaleTotal; got != 4 {
		t.Fatalf("[observe] ObservedStaleTotal = %d, want 4", got)
	}

	// Enforce mode rejects stale writes with ErrWriterLeaseLost and rolls back.
	d1.SetWriterFenceMode(WriterFenceModeEnforce)
	if err := d1.PutExecutionPoolReservation(ctx, "res-enf", "p1", "pool:p1", time.Minute); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("[enforce] Put err = %v, want ErrWriterLeaseLost", err)
	}
	if err := d1.DeleteExecutionPoolReservation(ctx, "res-obs"); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("[enforce] Delete err = %v, want ErrWriterLeaseLost", err)
	}
	if _, err := d1.PruneExpiredExecutionPoolReservations(ctx, 10); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("[enforce] Prune err = %v, want ErrWriterLeaseLost", err)
	}
	if got := d1.WriterFenceStats().EnforcedStaleTotal; got != 3 {
		t.Fatalf("[enforce] EnforcedStaleTotal = %d, want 3", got)
	}
	active, err := d2.ListActiveExecutionPoolReservations(ctx)
	if err != nil || len(active) != 1 || active[0].ReservationKey != "res-obs" {
		t.Fatalf("enforced writes leaked or deleted res-obs: active=%+v err=%v", active, err)
	}

	// W5-1 Hooks #6 & #9: simulated probation error fails closed even in observe mode, while read-only List succeeds.
	errProbation := errors.New("manager writer lease in probation")
	d1.SetWriterFenceMode(WriterFenceModeObserve)
	d1.writerFence.mu.Lock()
	d1.writerFence.checkHook = func(context.Context, pgx.Tx, *ManagerWriterLease) error { return errProbation }
	d1.writerFence.mu.Unlock()
	t.Cleanup(func() {
		d1.writerFence.mu.Lock()
		d1.writerFence.checkHook = nil
		d1.writerFence.mu.Unlock()
	})
	if err := d1.PutExecutionPoolReservation(ctx, "res-prob", "p1", "pool:p1", time.Minute); !errors.Is(err, errProbation) {
		t.Fatalf("probation Put err = %v, want %v", err, errProbation)
	}
	beforeChecks := d1.WriterFenceStats().CheckedTotal
	if got, err := d1.ListActiveExecutionPoolReservations(ctx); err != nil || len(got) != 1 || got[0].ReservationKey != "res-obs" {
		t.Fatalf("read-only List under probation = (%+v, %v), want [res-obs], nil", got, err)
	}
	if after := d1.WriterFenceStats().CheckedTotal; after != beforeChecks {
		t.Fatalf("read-only List invoked writer fence: before=%d after=%d", beforeChecks, after)
	}
}

func TestExecutionPoolReservationsPiggybackIsolationConditionalDeleteAndIndexPlan(t *testing.T) {
	d := open(t)
	ctx := t.Context()

	l1, err := d.AcquireManagerWriterLease(ctx, "mgr-iso", 10*time.Second)
	if err != nil || l1 == nil {
		t.Fatalf("acquire lease: %v %v", l1, err)
	}
	d.SetWriterLease(l1)

	// Fix 1: piggybacked prune failure AFTER primary PutExecutionPoolReservation never rolls back or returns error.
	d.poolResPruneAt.Store(0)
	var fenceCalls int
	d.writerFence.mu.Lock()
	d.writerFence.checkHook = func(txCtx context.Context, tx pgx.Tx, l *ManagerWriterLease) error {
		fenceCalls++
		if fenceCalls == 2 {
			return errors.New("injected piggyback prune failure")
		}
		return d.checkWriterLeaseTx(txCtx, tx, l)
	}
	d.writerFence.mu.Unlock()
	t.Cleanup(func() {
		d.writerFence.mu.Lock()
		d.writerFence.checkHook = nil
		d.writerFence.mu.Unlock()
	})
	if err := d.PutExecutionPoolReservation(ctx, "res-iso", "p1", "pool:p1", 2*time.Minute); err != nil {
		t.Fatalf("Put with failing piggyback err = %v, want nil", err)
	}
	if fenceCalls != 2 {
		t.Fatalf("expected primary + piggyback fence calls = 2, got %d", fenceCalls)
	}
	d.writerFence.mu.Lock()
	d.writerFence.checkHook = nil
	d.writerFence.mu.Unlock()

	// Fix 9: DeleteExpiredExecutionPoolReservation MUST NOT delete a live active row, and DOES delete an expired row.
	if err := d.DeleteExpiredExecutionPoolReservation(ctx, "res-iso"); err != nil {
		t.Fatalf("DeleteExpired on live row: %v", err)
	}
	active, err := d.ListActiveExecutionPoolReservations(ctx)
	if err != nil || len(active) != 1 || active[0].ReservationKey != "res-iso" || active[0].Holder != "mgr-iso" || active[0].WriterEpoch != l1.Epoch {
		t.Fatalf("live row after DeleteExpired = (%+v, %v), want [res-iso]", active, err)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE execution_pool_reservations SET expires_at = clock_timestamp() - interval '1 second'
		WHERE reservation_id = 'res-iso'`); err != nil {
		t.Fatalf("expire res-iso: %v", err)
	}
	if err := d.DeleteExpiredExecutionPoolReservation(ctx, "res-iso"); err != nil {
		t.Fatalf("DeleteExpired on expired row: %v", err)
	}
	var remainingRows int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM execution_pool_reservations WHERE reservation_id = 'res-iso'`).Scan(&remainingRows); err != nil || remainingRows != 0 {
		t.Fatalf("expired row survived DeleteExpired: count=%d err=%v", remainingRows, err)
	}

	// Fix 7: scalar InitPlan (SELECT clock_timestamp()) allows PG 18.6 to use idx_execution_pool_reservations_expires_at.
	var planLines string
	if err := d.Transaction(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `EXPLAIN (FORMAT TEXT) SELECT reservation_id FROM execution_pool_reservations WHERE expires_at > (SELECT clock_timestamp())`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				return err
			}
			planLines += line + "\n"
		}
		return rows.Err()
	}); err != nil {
		t.Fatalf("EXPLAIN execution_pool_reservations: %v", err)
	}
	if !containsSubstring(planLines, "idx_execution_pool_reservations_expires_at") {
		t.Fatalf("expected idx_execution_pool_reservations_expires_at in plan, got:\n%s", planLines)
	}
}
