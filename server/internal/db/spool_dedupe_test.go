package db

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestNodeSpoolDedupeLifecycleReadOnlyAndExpiry(t *testing.T) {
	d := open(t)
	ctx := t.Context()

	seen, err := d.RecordNodeSpoolDedupe(ctx, "box-1", "s1", SpoolDedupeKindNotify, time.Minute)
	if err != nil || seen {
		t.Fatalf("first notify record: seen=%v err=%v, want false, nil", seen, err)
	}
	seen, err = d.RecordNodeSpoolDedupe(ctx, "box-1", "s1", SpoolDedupeKindNotify, time.Minute)
	if err != nil || !seen {
		t.Fatalf("duplicate notify record: seen=%v err=%v, want true, nil", seen, err)
	}
	// Kind isolation: hook_event with same (machine, spool_id) is distinct.
	seen, err = d.RecordNodeSpoolDedupe(ctx, "box-1", "s1", SpoolDedupeKindHookEvent, time.Minute)
	if err != nil || seen {
		t.Fatalf("hook_event distinct kind: seen=%v err=%v, want false, nil", seen, err)
	}
	// Machine isolation: another machine with same (spool_id, kind) is distinct.
	seen, err = d.RecordNodeSpoolDedupe(ctx, "box-2", "s1", SpoolDedupeKindNotify, time.Minute)
	if err != nil || seen {
		t.Fatalf("box-2 distinct machine: seen=%v err=%v, want false, nil", seen, err)
	}
	// Invalid kind rejected.
	if _, err := d.RecordNodeSpoolDedupe(ctx, "box-1", "bad", "unknown", time.Minute); err == nil {
		t.Fatal("invalid kind should return error")
	}

	// Expire (box-1, s1, notify) in Postgres via clock_timestamp().
	if _, err := d.pool.Exec(ctx, `UPDATE node_spool_dedupe SET expires_at = clock_timestamp() - interval '1 second'
		WHERE machine_id = $1 AND spool_id = $2 AND kind = $3`, "box-1", "s1", SpoolDedupeKindNotify); err != nil {
		t.Fatalf("expire row: %v", err)
	}

	// W5-1 Forward Hook #9: ListActiveNodeSpoolDedupe MUST be strictly read-only (SELECT only, zero DELETEs).
	entries, err := d.ListActiveNodeSpoolDedupe(ctx, "box-1", 10)
	if err != nil {
		t.Fatalf("ListActiveNodeSpoolDedupe: %v", err)
	}
	if len(entries) != 1 || entries[0].SpoolKey != "s1" || entries[0].Category != SpoolDedupeKindHookEvent || entries[0].Remaining <= 0 {
		t.Fatalf("active entries = %+v, want only hook_event s1 with Remaining > 0", entries)
	}
	var totalBox1 int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM node_spool_dedupe WHERE machine_id = $1`, "box-1").Scan(&totalBox1); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if totalBox1 != 2 {
		t.Fatalf("ListActiveNodeSpoolDedupe modified table (rows=%d, want 2 including expired row)", totalBox1)
	}

	// Re-recording the expired (box-1, s1, notify) replaces it atomically and returns alreadySeen=false.
	seen, err = d.RecordNodeSpoolDedupe(ctx, "box-1", "s1", SpoolDedupeKindNotify, time.Minute)
	if err != nil || seen {
		t.Fatalf("re-record expired notify: seen=%v err=%v, want false, nil", seen, err)
	}
	seen, err = d.RecordNodeSpoolDedupe(ctx, "box-1", "s1", SpoolDedupeKindNotify, time.Minute)
	if err != nil || !seen {
		t.Fatalf("repeat after re-record: seen=%v err=%v, want true, nil", seen, err)
	}
}

func TestNodeSpoolDedupeConcurrentRace(t *testing.T) {
	d := open(t)
	ctx := t.Context()

	const workers = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstCount, dupCount int
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			seen, err := d.RecordNodeSpoolDedupe(ctx, "box-race", "s-race", SpoolDedupeKindHookEvent, time.Minute)
			if err != nil {
				t.Errorf("RecordNodeSpoolDedupe: %v", err)
				return
			}
			mu.Lock()
			if seen {
				dupCount++
			} else {
				firstCount++
			}
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()
	if firstCount != 1 || dupCount != workers-1 {
		t.Fatalf("concurrent race: first=%d dup=%d, want 1 and %d", firstCount, dupCount, workers-1)
	}
}

func TestNodeSpoolDedupeBoundedPruneAndPiggyback(t *testing.T) {
	d := open(t)
	ctx := t.Context()

	for i := range 10 {
		if _, err := d.pool.Exec(ctx, `INSERT INTO node_spool_dedupe (machine_id, spool_id, kind, created_at, expires_at)
			VALUES ($1, $2, $3, clock_timestamp() - interval '10 minutes', clock_timestamp() - interval '1 second')`,
			"box-prune", fmt.Sprintf("exp-%d", i), SpoolDedupeKindNotify); err != nil {
			t.Fatalf("seed expired %d: %v", i, err)
		}
	}
	for i := range 2 {
		if _, err := d.RecordNodeSpoolDedupe(ctx, "box-prune", fmt.Sprintf("live-%d", i), SpoolDedupeKindHookEvent, time.Minute); err != nil {
			t.Fatalf("seed live %d: %v", i, err)
		}
	}
	// First live write triggered piggybacked prune of all 10 expired rows; re-seed 10 expired rows to test explicit limit.
	for i := range 10 {
		if _, err := d.pool.Exec(ctx, `INSERT INTO node_spool_dedupe (machine_id, spool_id, kind, created_at, expires_at)
			VALUES ($1, $2, $3, clock_timestamp() - interval '10 minutes', clock_timestamp() - interval '1 second')`,
			"box-prune", fmt.Sprintf("batch-%d", i), SpoolDedupeKindNotify); err != nil {
			t.Fatalf("reseed expired %d: %v", i, err)
		}
	}
	deleted, err := d.PruneExpiredNodeSpoolDedupe(ctx, 4)
	if err != nil || deleted != 4 {
		t.Fatalf("PruneExpiredNodeSpoolDedupe(4) = (%d, %v), want (4, nil)", deleted, err)
	}
	// Reset throttle so next write piggybacks cleanup of remaining 6 expired rows.
	d.spoolDedupePruneAt.Store(0)
	if seen, err := d.RecordNodeSpoolDedupe(ctx, "box-prune", "live-2", SpoolDedupeKindHookEvent, time.Minute); err != nil || seen {
		t.Fatalf("piggyback write: seen=%v err=%v", seen, err)
	}
	var expiredLeft, liveLeft int
	if err := d.pool.QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE expires_at <= clock_timestamp()),
		count(*) FILTER (WHERE expires_at > clock_timestamp())
		FROM node_spool_dedupe WHERE machine_id = $1`, "box-prune").Scan(&expiredLeft, &liveLeft); err != nil {
		t.Fatalf("count post-prune: %v", err)
	}
	if expiredLeft != 0 || liveLeft != 3 {
		t.Fatalf("post-prune counts: expired=%d live=%d, want 0 and 3", expiredLeft, liveLeft)
	}
}

func TestNodeSpoolDedupeWriterFenceObserveEnforceAndProbation(t *testing.T) {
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

	// Observe mode softens ErrWriterLeaseLost and increments ObservedStaleTotal.
	d1.SetWriterFenceMode(WriterFenceModeObserve)
	d1.SetWriterFenceLogf(func(string, ...any) {})
	if _, err := d1.RecordNodeSpoolDedupe(ctx, "m1", "obs-1", SpoolDedupeKindNotify, time.Minute); err != nil {
		t.Fatalf("[observe] RecordNodeSpoolDedupe: %v", err)
	}
	if _, err := d1.PruneExpiredNodeSpoolDedupe(ctx, 10); err != nil {
		t.Fatalf("[observe] PruneExpiredNodeSpoolDedupe: %v", err)
	}
	// 1 primary Record + 1 decoupled piggyback Prune (fenced independently) + 1 explicit Prune.
	if got := d1.WriterFenceStats().ObservedStaleTotal; got != 3 {
		t.Fatalf("[observe] ObservedStaleTotal = %d, want 3", got)
	}

	// Enforce mode fails closed with ErrWriterLeaseLost and rolls back writes.
	d1.SetWriterFenceMode(WriterFenceModeEnforce)
	if _, err := d1.RecordNodeSpoolDedupe(ctx, "m1", "enf-1", SpoolDedupeKindNotify, time.Minute); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("[enforce] RecordNodeSpoolDedupe err = %v, want ErrWriterLeaseLost", err)
	}
	if _, err := d1.PruneExpiredNodeSpoolDedupe(ctx, 10); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("[enforce] PruneExpiredNodeSpoolDedupe err = %v, want ErrWriterLeaseLost", err)
	}
	if got := d1.WriterFenceStats().EnforcedStaleTotal; got != 2 {
		t.Fatalf("[enforce] EnforcedStaleTotal = %d, want 2", got)
	}
	// Verify rollback: enf-1 was not written.
	entries, err := d2.ListActiveNodeSpoolDedupe(ctx, "m1", 10)
	if err != nil {
		t.Fatalf("list via d2: %v", err)
	}
	for _, e := range entries {
		if e.SpoolKey == "enf-1" {
			t.Fatalf("enforced row enf-1 leaked into DB")
		}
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
	if _, err := d1.RecordNodeSpoolDedupe(ctx, "m1", "prob-1", SpoolDedupeKindNotify, time.Minute); !errors.Is(err, errProbation) {
		t.Fatalf("probation write err = %v, want %v", err, errProbation)
	}
	beforeChecks := d1.WriterFenceStats().CheckedTotal
	if got, err := d1.ListActiveNodeSpoolDedupe(ctx, "m1", 10); err != nil || len(got) != 1 || got[0].SpoolKey != "obs-1" {
		t.Fatalf("read-only List under probation = (%+v, %v), want [obs-1], nil", got, err)
	}
	if after := d1.WriterFenceStats().CheckedTotal; after != beforeChecks {
		t.Fatalf("read-only List invoked writer fence: before=%d after=%d", beforeChecks, after)
	}
}

func TestNodeSpoolDedupeHasActivePiggybackIsolationAndIndexPlan(t *testing.T) {
	d := open(t)
	ctx := t.Context()

	// HasActiveNodeSpoolDedupe: live=true, expired=false (strictly read-only), invalid kind=error.
	if seen, err := d.RecordNodeSpoolDedupe(ctx, "m-idx", "k1", SpoolDedupeKindNotify, time.Minute); err != nil || seen {
		t.Fatalf("record k1: seen=%v err=%v", seen, err)
	}
	if ok, err := d.HasActiveNodeSpoolDedupe(ctx, "m-idx", "k1", SpoolDedupeKindNotify); err != nil || !ok {
		t.Fatalf("HasActive live = (%v, %v), want true, nil", ok, err)
	}
	if ok, err := d.HasActiveNodeSpoolDedupe(ctx, "m-idx", "k1", SpoolDedupeKindHookEvent); err != nil || ok {
		t.Fatalf("HasActive other kind = (%v, %v), want false, nil", ok, err)
	}
	if _, err := d.HasActiveNodeSpoolDedupe(ctx, "m-idx", "k1", "bad"); err == nil {
		t.Fatal("HasActive invalid kind should error")
	}
	if _, err := d.pool.Exec(ctx, `UPDATE node_spool_dedupe SET expires_at = clock_timestamp() - interval '1 second'
		WHERE machine_id = 'm-idx' AND spool_id = 'k1'`); err != nil {
		t.Fatalf("expire k1: %v", err)
	}
	if ok, err := d.HasActiveNodeSpoolDedupe(ctx, "m-idx", "k1", SpoolDedupeKindNotify); err != nil || ok {
		t.Fatalf("HasActive expired = (%v, %v), want false, nil", ok, err)
	}
	var countAfterHas int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM node_spool_dedupe WHERE machine_id = 'm-idx'`).Scan(&countAfterHas); err != nil || countAfterHas != 1 {
		t.Fatalf("HasActive modified table: count=%d err=%v, want 1", countAfterHas, err)
	}

	// Fix 1: piggybacked prune runs AFTER primary fencedWrite commits, so prune failure never rolls back primary INSERT.
	l1, err := d.AcquireManagerWriterLease(ctx, "mgr-prune-iso", 10*time.Second)
	if err != nil || l1 == nil {
		t.Fatalf("acquire lease: %v %v", l1, err)
	}
	d.SetWriterLease(l1)
	d.spoolDedupePruneAt.Store(0)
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
	if seen, err := d.RecordNodeSpoolDedupe(ctx, "m-idx", "k2", SpoolDedupeKindNotify, time.Minute); err != nil || seen {
		t.Fatalf("RecordNodeSpoolDedupe with failing piggyback = (%v, %v), want false, nil", seen, err)
	}
	if fenceCalls != 2 {
		t.Fatalf("expected primary + piggyback fence calls = 2, got %d", fenceCalls)
	}
	if ok, err := d.HasActiveNodeSpoolDedupe(ctx, "m-idx", "k2", SpoolDedupeKindNotify); err != nil || !ok {
		t.Fatalf("primary INSERT k2 did not survive piggyback failure: ok=%v err=%v", ok, err)
	}

	// Fix 7: scalar InitPlan (SELECT clock_timestamp()) allows PG 18.6 to use idx_node_spool_dedupe_expires_at.
	var planLines string
	if err := d.Transaction(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `EXPLAIN (FORMAT TEXT) SELECT ctid FROM node_spool_dedupe WHERE expires_at <= (SELECT clock_timestamp()) LIMIT 256`)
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
		t.Fatalf("EXPLAIN spool_dedupe: %v", err)
	}
	if !containsSubstring(planLines, "idx_node_spool_dedupe_expires_at") {
		t.Fatalf("expected idx_node_spool_dedupe_expires_at in plan, got:\n%s", planLines)
	}
}

func containsSubstring(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
