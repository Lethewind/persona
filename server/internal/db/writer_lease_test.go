package db

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestSettingsRevisionAndCompareSettingRevision(t *testing.T) {
	d := open(t)
	other := connectTestDB(t)
	ctx := t.Context()

	// Missing key starts at revision 0.
	var initial []string
	rev, ok, err := d.SettingWithRevision(ctx, "assistant.tasks.test", &initial)
	if err != nil || ok || rev != 0 {
		t.Fatalf("missing key: rev=%d ok=%v err=%v", rev, ok, err)
	}

	// CAS create (expectedRev=0) works for JSON arrays without altering the stored JSON shape.
	rev1, saved, err := d.CompareSettingRevision(ctx, "assistant.tasks.test", 0, []string{"task-a"})
	if err != nil || !saved || rev1 != 1 {
		t.Fatalf("create CAS: rev=%d saved=%v err=%v", rev1, saved, err)
	}
	// Stale create (expectedRev=0) is rejected.
	if r, saved, err := other.CompareSettingRevision(ctx, "assistant.tasks.test", 0, []string{"stale"}); err != nil || saved || r != 0 {
		t.Fatalf("stale create CAS: rev=%d saved=%v err=%v", r, saved, err)
	}

	// Concurrent CAS across independent pools: exactly one writer wins.
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for i := range 8 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			pool := d
			if i%2 == 1 {
				pool = other
			}
			_, ok, err := pool.CompareSettingRevision(ctx, "assistant.tasks.test", rev1, []string{"winner"})
			if err != nil {
				t.Errorf("concurrent CAS: %v", err)
				return
			}
			if ok {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("concurrent CAS winners = %d, want 1", wins)
	}

	// Raw UPDATE (simulating a rolled-back older binary) still advances revision via trigger.
	if _, err := other.pool.Exec(ctx, `UPDATE settings SET value = '["older-binary"]'::jsonb, updated_at = now() WHERE key = $1`, "assistant.tasks.test"); err != nil {
		t.Fatal(err)
	}
	var afterOlder []string
	revAfterOlder, ok, err := d.SettingWithRevision(ctx, "assistant.tasks.test", &afterOlder)
	if err != nil || !ok || revAfterOlder != 3 || len(afterOlder) != 1 || afterOlder[0] != "older-binary" {
		t.Fatalf("after older binary update: rev=%d ok=%v val=%v err=%v", revAfterOlder, ok, afterOlder, err)
	}

	// CompareSettingsRevisions rolls back the whole batch if any checked key has a stale revision.
	if revs, saved, err := d.CompareSettingsRevisions(ctx,
		map[string]int64{"assistant.tasks.test": revAfterOlder - 1, "assistant.runs.test": 0},
		map[string]any{"assistant.tasks.test": []string{"bad"}, "assistant.runs.test": []string{"run-bad"}}); err != nil || saved || revs != nil {
		t.Fatalf("stale batch CAS should fail cleanly: revs=%v saved=%v err=%v", revs, saved, err)
	}
	var runsCheck []string
	if _, found, err := d.SettingWithRevision(ctx, "assistant.runs.test", &runsCheck); err != nil || found {
		t.Fatalf("failed batch CAS must not write companion key: found=%v val=%v err=%v", found, runsCheck, err)
	}

	// Matching batch CAS commits both keys atomically and returns their new revisions.
	revs, saved, err := d.CompareSettingsRevisions(ctx,
		map[string]int64{"assistant.tasks.test": revAfterOlder, "assistant.runs.test": 0},
		map[string]any{"assistant.tasks.test": []string{"good"}, "assistant.runs.test": []string{"run-good"}})
	if err != nil || !saved || revs["assistant.tasks.test"] != revAfterOlder+1 || revs["assistant.runs.test"] != 1 {
		t.Fatalf("batch CAS: revs=%v saved=%v err=%v", revs, saved, err)
	}
}

func TestManagerWriterLeaseEpochAndFencing(t *testing.T) {
	p1 := open(t)
	p2 := connectTestDB(t)
	ctx := t.Context()

	// Pool 1 acquires epoch 1.
	l1, err := p1.AcquireManagerWriterLease(ctx, "mgr-1", 5*time.Second)
	if err != nil || l1 == nil || l1.Epoch != 1 {
		t.Fatalf("p1 acquire: lease=%+v err=%v", l1, err)
	}
	p1.SetWriterLease(l1)

	// Pool 2 cannot steal a live lease via non-preemptive Acquire.
	if got, err := p2.AcquireManagerWriterLease(ctx, "mgr-2", 5*time.Second); err != nil || got != nil {
		t.Fatalf("expected p2 acquire blocked while l1 live, got %+v %v", got, err)
	}

	// Pool 1 renews and writes cleanly.
	if err := p1.RenewManagerWriterLease(ctx, l1, 5*time.Second); err != nil {
		t.Fatalf("p1 renew: %v", err)
	}
	if err := p1.PutSetting(ctx, "assistant.tasks.lease", []string{"from-p1"}); err != nil {
		t.Fatalf("p1 PutSetting under live lease: %v", err)
	}

	// Pool 1 releases cleanly; Pool 2 acquires epoch 2 (epoch strictly increases across release).
	if err := p1.ReleaseManagerWriterLease(ctx, l1); err != nil {
		t.Fatalf("p1 release: %v", err)
	}
	if err := p1.ReclaimManagerWriterLease(ctx, l1, 5*time.Second); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("released p1 reclaim err = %v, want ErrWriterLeaseLost", err)
	}
	l2, err := p2.AcquireManagerWriterLease(ctx, "mgr-2", 5*time.Second)
	if err != nil || l2 == nil || l2.Epoch != 2 {
		t.Fatalf("p2 acquire after release: lease=%+v err=%v", l2, err)
	}
	p2.SetWriterLease(l2)
	if err := p2.PutSetting(ctx, "assistant.tasks.lease", []string{"from-p2"}); err != nil {
		t.Fatalf("p2 PutSetting under epoch 2: %v", err)
	}

	// Stale Pool 1 (still bound to epoch 1) is atomically fenced on every setting write path.
	if err := p1.PutSetting(ctx, "assistant.tasks.lease", []string{"stale-put"}); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("stale PutSetting err = %v, want ErrWriterLeaseLost", err)
	}
	if err := p1.PutSettings(ctx, map[string]any{"assistant.tasks.lease": []string{"stale-batch"}}); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("stale PutSettings err = %v, want ErrWriterLeaseLost", err)
	}
	if _, err := p1.UpdateSetting(ctx, "assistant.tasks.lease", func(raw json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`["stale-update"]`), nil
	}); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("stale UpdateSetting err = %v, want ErrWriterLeaseLost", err)
	}
	if _, err := p1.CompareSetting(ctx, "assistant.obj.lease", 0, map[string]int{"revision": 1}); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("stale CompareSetting err = %v, want ErrWriterLeaseLost", err)
	}
	rev2, _, err := p2.SettingWithRevision(ctx, "assistant.tasks.lease", &[]string{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := p1.CompareSettingRevision(ctx, "assistant.tasks.lease", rev2, []string{"stale-cas"}); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("stale CompareSettingRevision err = %v, want ErrWriterLeaseLost", err)
	}
	if _, _, err := p1.CompareSettingsRevisions(ctx, map[string]int64{"assistant.tasks.lease": rev2}, map[string]any{"assistant.tasks.lease": []string{"stale-batch-cas"}}); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("stale CompareSettingsRevisions err = %v, want ErrWriterLeaseLost", err)
	}
	if _, _, err := p1.CommitTodoAnswer(ctx, "todo-1", []TodoDecisionRow{{
		ID: "dec-1", TodoID: "todo-1", Question: "Q", Choice: "A", Source: DecisionManual, CreatedAt: time.Now().UTC(),
	}}, map[string]any{"assistant.tasks.lease": []string{"stale-commit"}}, time.Now().UTC()); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("stale CommitTodoAnswer err = %v, want ErrWriterLeaseLost", err)
	}
	if err := p1.RenewManagerWriterLease(ctx, l1, 5*time.Second); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("stale RenewManagerWriterLease err = %v, want ErrWriterLeaseLost", err)
	}

	// Pool 2's value stayed untouched.
	var stored []string
	if ok, err := p2.Setting(ctx, "assistant.tasks.lease", &stored); err != nil || !ok || len(stored) != 1 || stored[0] != "from-p2" {
		t.Fatalf("p2 data corrupted: ok=%v stored=%v err=%v", ok, stored, err)
	}

	// Takeover advances epoch to 3 and immediately fences Pool 2.
	l3, err := p1.TakeoverManagerWriterLease(ctx, "mgr-1-takeover", 80*time.Millisecond)
	if err != nil || l3 == nil || l3.Epoch != 3 {
		t.Fatalf("p1 takeover: lease=%+v err=%v", l3, err)
	}
	p1.SetWriterLease(l3)
	if err := p2.PutSetting(ctx, "assistant.tasks.lease", []string{"stale-p2"}); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("fenced p2 PutSetting err = %v, want ErrWriterLeaseLost", err)
	}
	if err := p2.RenewManagerWriterLease(ctx, l2, 5*time.Second); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("fenced p2 Renew err = %v, want ErrWriterLeaseLost", err)
	}
	if err := p2.ReclaimManagerWriterLease(ctx, l2, 5*time.Second); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("p2 reclaim after takeover err = %v, want ErrWriterLeaseLost", err)
	}

	// Once l3 expires (80ms TTL), Pool 2 can acquire epoch 4 via normal non-preemptive Acquire.
	ticker := time.NewTicker(15 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	var l4 *ManagerWriterLease
	for l4 == nil {
		got, err := p2.AcquireManagerWriterLease(ctx, "mgr-2-after-expiry", 5*time.Second)
		if err != nil {
			t.Fatalf("p2 acquire after expiry: %v", err)
		}
		if got != nil {
			l4 = got
			break
		}
		select {
		case <-ticker.C:
		case <-deadline.C:
			t.Fatal("p2 did not acquire lease after short TTL expired")
		}
	}
	if l4.Epoch != 4 {
		t.Fatalf("expected epoch 4 after expiry takeover, got %d", l4.Epoch)
	}
	if err := p1.ReclaimManagerWriterLease(ctx, l3, 5*time.Second); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("p1 reclaim after p2 acquired expired lease err = %v, want ErrWriterLeaseLost", err)
	}
	if err := p1.PutSetting(ctx, "assistant.tasks.lease", []string{"expired-p1"}); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("expired p1 PutSetting err = %v, want ErrWriterLeaseLost", err)
	}
}

func TestManagerWriterLeaseReclaimsUnclaimedExpiry(t *testing.T) {
	d := open(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	l, err := d.AcquireManagerWriterLease(ctx, "mgr-1", 200*time.Millisecond)
	if err != nil || l == nil {
		t.Fatalf("acquire: lease=%+v err=%v", l, err)
	}
	before := *l
	d.SetWriterLease(l)
	waitForWriterLeaseExpiry(t, ctx, d, before.ExpiresAt)

	if err := d.RenewManagerWriterLease(ctx, l, 5*time.Second); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("renew after expiry err = %v, want ErrWriterLeaseLost", err)
	}
	const key = "assistant.tasks.lease"
	if err := d.PutSetting(ctx, key, []string{"expired"}); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("write before reclaim err = %v, want ErrWriterLeaseLost", err)
	}
	if err := d.ReclaimManagerWriterLease(ctx, l, 5*time.Second); err != nil {
		t.Fatalf("reclaim expired lease: %v", err)
	}
	if l.Epoch != before.Epoch || l.Token != before.Token || l.Holder != before.Holder || !l.ExpiresAt.After(before.ExpiresAt) {
		t.Fatalf("reclaim should only extend expiry: before=%+v after=%+v", before, l)
	}
	if err := d.PutSetting(ctx, key, []string{"reclaimed"}); err != nil {
		t.Fatalf("write after reclaim: %v", err)
	}

	reclaimedExpiry := l.ExpiresAt
	if err := d.ReclaimManagerWriterLease(ctx, l, 200*time.Millisecond); err != nil {
		t.Fatalf("reclaim already extended lease: %v", err)
	}
	if l.ExpiresAt.Before(reclaimedExpiry) {
		t.Fatalf("delayed reclaim shortened expiry from %v to %v", reclaimedExpiry, l.ExpiresAt)
	}
}

func TestManagerWriterLeaseReclaimRejectsStaleLeaseForSameHolder(t *testing.T) {
	p1 := open(t)
	p2 := connectTestDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	const holder = "mgr-1"
	l1, err := p1.AcquireManagerWriterLease(ctx, holder, 200*time.Millisecond)
	if err != nil || l1 == nil {
		t.Fatalf("initial acquire: lease=%+v err=%v", l1, err)
	}
	p1.SetWriterLease(l1)
	waitForWriterLeaseExpiry(t, ctx, p1, l1.ExpiresAt)

	l2, err := p2.AcquireManagerWriterLease(ctx, holder, 5*time.Second)
	if err != nil || l2 == nil {
		t.Fatalf("same-holder acquire after expiry: lease=%+v err=%v", l2, err)
	}
	if l2.Epoch != l1.Epoch+1 {
		t.Fatalf("new lease epoch = %d, want %d", l2.Epoch, l1.Epoch+1)
	}
	if l2.Token == l1.Token {
		t.Fatal("same-holder acquire reused the old token")
	}
	p2.SetWriterLease(l2)

	if err := p1.ReclaimManagerWriterLease(ctx, l1, 5*time.Second); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("stale reclaim after same-holder acquire err = %v, want ErrWriterLeaseLost", err)
	}
	const key = "assistant.tasks.lease"
	if err := p1.PutSetting(ctx, key, "stale"); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("write under stale lease err = %v, want ErrWriterLeaseLost", err)
	}
	if err := p2.PutSetting(ctx, key, "current"); err != nil {
		t.Fatalf("write under current lease: %v", err)
	}
	if err := p2.ReclaimManagerWriterLease(ctx, l2, 5*time.Second); err != nil {
		t.Fatalf("reclaim current lease: %v", err)
	}
}

func TestManagerWriterLeaseAcquireRacesReclaim(t *testing.T) {
	owner := open(t)
	contender := connectTestDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	lease, err := owner.AcquireManagerWriterLease(ctx, "mgr-1", 200*time.Millisecond)
	if err != nil || lease == nil {
		t.Fatalf("acquire: lease=%+v err=%v", lease, err)
	}
	owner.SetWriterLease(lease)
	waitForWriterLeaseExpiry(t, ctx, owner, lease.ExpiresAt)

	start := make(chan struct{})
	var race sync.WaitGroup
	var next *ManagerWriterLease
	var acquireErr, reclaimErr error
	race.Go(func() {
		<-start
		next, acquireErr = contender.AcquireManagerWriterLease(ctx, "mgr-2", 5*time.Second)
	})
	race.Go(func() {
		<-start
		reclaimErr = owner.ReclaimManagerWriterLease(ctx, lease, 5*time.Second)
	})
	close(start)
	race.Wait()

	if acquireErr != nil {
		t.Fatalf("competing acquire: %v", acquireErr)
	}
	const key = "assistant.tasks.lease"
	if next == nil {
		if reclaimErr != nil {
			t.Fatalf("acquire was blocked but reclaim failed: %v", reclaimErr)
		}
		if err := owner.PutSetting(ctx, key, "reclaimed"); err != nil {
			t.Fatalf("reclaimed writer could not write: %v", err)
		}
		return
	}
	if !errors.Is(reclaimErr, ErrWriterLeaseLost) {
		t.Fatalf("acquire won and reclaim returned %v, want ErrWriterLeaseLost", reclaimErr)
	}
	if err := owner.PutSetting(ctx, key, "expired"); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("write by old owner returned %v, want ErrWriterLeaseLost", err)
	}
	contender.SetWriterLease(next)
	if err := contender.PutSetting(ctx, key, "acquired"); err != nil {
		t.Fatalf("new owner could not write: %v", err)
	}
}

func TestManagerWriterLeasePhaseDiagnostics(t *testing.T) {
	_ = open(t)
	ctx := t.Context()
	d, _ := guardedTestDB(t, ManagerSet,
		WithPoolRole(PoolForeground), WithMaxConns(1), WithRolePool(PoolControl, 1),
		WithDefaultAcquireWait(75*time.Millisecond), WithSessionTimeouts(5*time.Second, 100*time.Millisecond))
	const ttl = 30 * time.Second
	var timing WriterLeaseTiming
	lease, err := d.AcquireManagerWriterLease(WithWriterLeaseTiming(Background(ctx), &timing), "mgr-diag", ttl)
	if err != nil || lease == nil || timing.PoolRole != PoolControl || timing.AcquireDur <= 0 || timing.ExecDur <= 0 {
		t.Fatalf("acquire: lease=%+v timing=%+v err=%v", lease, timing, err)
	}

	checkFailure := func(t *testing.T, err error, phase string, cause error) {
		t.Helper()
		var got *WriterLeaseError
		if !errors.As(err, &got) || got.Op != "renew" || got.Phase != phase || got.PoolRole != PoolControl {
			t.Fatalf("renew error = %v, want phase=%s pool=ctl", err, phase)
		}
		if cause != nil && !errors.Is(err, cause) {
			t.Fatalf("renew error = %v, want cause %v", err, cause)
		}
		if timing != (WriterLeaseTiming{PoolRole: got.PoolRole, AcquireDur: got.AcquireDur, ExecDur: got.ExecDur}) {
			t.Fatalf("renew timing = %+v, want timings from %v", timing, got)
		}
		if (phase == WriterLeasePhasePoolAcquire && got.ExecDur != 0) || (phase == WriterLeasePhaseSQLExec && got.ExecDur <= 0) {
			t.Fatalf("unexpected SQL duration %s for phase %s", got.ExecDur, phase)
		}
	}
	ctx = WithWriterLeaseTiming(ctx, &timing)
	t.Run("pool saturation", func(t *testing.T) {
		conn, err := d.pool.Acquire(Control(ctx))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		deadlineCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		checkFailure(t, d.RenewManagerWriterLease(deadlineCtx, lease, ttl), WriterLeasePhasePoolAcquire, context.DeadlineExceeded)
		checkFailure(t, d.RenewManagerWriterLease(ctx, lease, ttl), WriterLeasePhasePoolAcquire, ErrPoolSaturated)
	})
	t.Run("SQL lock timeout", func(t *testing.T) {
		tx, err := d.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		var one int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM `+managerWriterLeasesTable+` WHERE lease_key = $1 FOR UPDATE`, ManagerWriterLeaseKey).Scan(&one); err != nil {
			t.Fatal(err)
		}
		err = d.RenewManagerWriterLease(ctx, lease, ttl)
		checkFailure(t, err, WriterLeasePhaseSQLExec, nil)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
			t.Fatalf("renew lock error = %v, want SQLSTATE 55P03", err)
		}
	})
	t.Run("superseded lease", func(t *testing.T) {
		if _, err := d.TakeoverManagerWriterLease(ctx, "mgr-takeover", ttl); err != nil {
			t.Fatal(err)
		}
		checkFailure(t, d.RenewManagerWriterLease(ctx, lease, ttl), WriterLeasePhaseSQLExec, ErrWriterLeaseLost)
	})
}

func TestManagerWriterLeaseFallbackWithoutControlPool(t *testing.T) {
	_ = open(t)
	d, _ := guardedTestDB(t, ManagerSet, WithPoolRole(PoolForeground), WithMaxConns(1))
	var timing WriterLeaseTiming
	ctx := WithWriterLeaseTiming(Background(t.Context()), &timing)
	const ttl = 30 * time.Second
	lease, err := d.AcquireManagerWriterLease(ctx, "mgr-fallback", ttl)
	if err != nil || lease == nil || timing.PoolRole != PoolForeground || timing.ExecDur <= 0 {
		t.Fatalf("fallback acquire: lease=%+v timing=%+v err=%v", lease, timing, err)
	}
	timing = WriterLeaseTiming{}
	if err := d.RenewManagerWriterLease(ctx, lease, ttl); err != nil || timing.PoolRole != PoolForeground {
		t.Fatalf("fallback renew: timing=%+v err=%v", timing, err)
	}
	timing = WriterLeaseTiming{}
	if err := d.ReleaseManagerWriterLease(ctx, lease); err != nil || timing.PoolRole != PoolForeground {
		t.Fatalf("fallback release: timing=%+v err=%v", timing, err)
	}
}

func waitForWriterLeaseExpiry(t *testing.T, ctx context.Context, d *DB, expiry time.Time) {
	t.Helper()
	ticker := time.NewTicker(15 * time.Millisecond)
	defer ticker.Stop()
	for {
		var expired bool
		if err := d.pool.QueryRow(ctx, `SELECT clock_timestamp() >= $1::timestamptz`, expiry).Scan(&expired); err != nil {
			t.Fatalf("check lease expiry: %v", err)
		}
		if expired {
			return
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("lease did not expire")
		}
	}
}

func TestManagerWriterLeaseMigratesFromLegacySettings(t *testing.T) {
	d := open(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	// Simulate an N-1 manager holding a live lease in the legacy settings table while
	// manager_writer_leases has no row yet.
	if _, err := d.pool.Exec(ctx, `DELETE FROM `+managerWriterLeasesTable+` WHERE lease_key = $1`, ManagerWriterLeaseKey); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO settings (key, value, updated_at)
		VALUES ($1, jsonb_build_object(
			'epoch', 7,
			'holder', 'legacy-mgr',
			'token', 'legacy-tok',
			'acquired_at', to_jsonb(clock_timestamp()),
			'expires_at', to_jsonb(clock_timestamp() + interval '30 seconds'),
			'released', false
		), now())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`, ManagerWriterLeaseKey); err != nil {
		t.Fatal(err)
	}

	// Non-force Acquire must respect the live legacy holder.
	if got, err := d.AcquireManagerWriterLease(ctx, "new-mgr", 5*time.Second); err != nil || got != nil {
		t.Fatalf("acquire while legacy live = %+v, %v; want nil, nil", got, err)
	}

	// Once the legacy holder releases, Acquire continues strictly monotonically at epoch 8 in the dedicated table.
	if _, err := d.pool.Exec(ctx, `UPDATE settings SET value = jsonb_set(value, '{released}', 'true'::jsonb), updated_at = now() WHERE key = $1`, ManagerWriterLeaseKey); err != nil {
		t.Fatal(err)
	}
	l8, err := d.AcquireManagerWriterLease(ctx, "new-mgr", 5*time.Second)
	if err != nil || l8 == nil || l8.Epoch != 8 {
		t.Fatalf("acquire after legacy release = %+v, %v; want epoch 8", l8, err)
	}
	d.SetWriterLease(l8)

	// Confirm the active lease lives in manager_writer_leases and a fail-closed sentinel mirror is written to settings.
	var tableEpoch int64
	if err := d.pool.QueryRow(ctx, `SELECT epoch FROM `+managerWriterLeasesTable+` WHERE lease_key = $1`, ManagerWriterLeaseKey).Scan(&tableEpoch); err != nil || tableEpoch != 8 {
		t.Fatalf("dedicated table epoch = %d, %v; want 8", tableEpoch, err)
	}
	var legacyEpoch int64
	var legacyExpires string
	var legacyReleased, legacyMirror bool
	if err := d.pool.QueryRow(ctx, `SELECT
		(value->>'epoch')::bigint,
		value->>'expires_at',
		(value->>'released')::boolean,
		(value->>'mirror')::boolean
		FROM settings WHERE key = $1`, ManagerWriterLeaseKey).Scan(&legacyEpoch, &legacyExpires, &legacyReleased, &legacyMirror); err != nil {
		t.Fatalf("read legacy mirror: %v", err)
	}
	if legacyEpoch != 8 || legacyExpires != "infinity" || legacyReleased || !legacyMirror {
		t.Fatalf("legacy mirror = epoch=%d expires=%q released=%v mirror=%v; want epoch=8 expires=infinity released=false mirror=true",
			legacyEpoch, legacyExpires, legacyReleased, legacyMirror)
	}

	// Subsequent non-force acquire from a second contender must still be blocked by live epoch 8.
	if got, err := d.AcquireManagerWriterLease(ctx, "contender", 5*time.Second); err != nil || got != nil {
		t.Fatalf("contender acquire while epoch 8 live = %+v, %v; want nil, nil", got, err)
	}
}

func TestManagerWriterLeaseN1RollbackAndCoexistence(t *testing.T) {
	d := open(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	// Exact N-1 legacy acquire/release SQL operating solely on settings.
	n1Acquire := func(holder, token string, ttl time.Duration) (int64, bool) {
		t.Helper()
		var epoch int64
		err := d.pool.QueryRow(ctx, `INSERT INTO settings AS s (key, value, updated_at)
		VALUES ($1, jsonb_build_object(
			'epoch', 1,
			'holder', $2::text,
			'token', $3::text,
			'acquired_at', to_jsonb(clock_timestamp()),
			'expires_at', to_jsonb(clock_timestamp() + make_interval(secs => $4)),
			'released', false
		), now())
		ON CONFLICT (key) DO UPDATE SET
			value = jsonb_build_object(
				'epoch', COALESCE((s.value->>'epoch')::bigint, 0) + 1,
				'holder', $2::text,
				'token', $3::text,
				'acquired_at', to_jsonb(clock_timestamp()),
				'expires_at', to_jsonb(clock_timestamp() + make_interval(secs => $4)),
				'released', false
			),
			updated_at = now()
		WHERE COALESCE((s.value->>'released')::boolean, false) = true
			OR (s.value->>'expires_at')::timestamptz <= clock_timestamp()
			OR s.value->>'holder' = $2::text
		RETURNING (value->>'epoch')::bigint`,
			ManagerWriterLeaseKey, holder, token, ttl.Seconds()).Scan(&epoch)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false
		}
		if err != nil {
			t.Fatalf("n-1 acquire: %v", err)
		}
		return epoch, true
	}
	n1Release := func(holder, token string, epoch int64) {
		t.Helper()
		if _, err := d.pool.Exec(ctx, `UPDATE settings
		SET value = jsonb_set(value, '{released}', 'true'::jsonb), updated_at = now()
		WHERE key = $1 AND value->>'holder' = $2 AND value->>'token' = $3 AND (value->>'epoch')::bigint = $4`,
			ManagerWriterLeaseKey, holder, token, epoch); err != nil {
			t.Fatalf("n-1 release: %v", err)
		}
	}

	// 1. N acquires epoch 1; N-1 must be blocked (fail-closed mirror prevents split-brain).
	lN1, err := d.AcquireManagerWriterLease(ctx, "mgr-n-1", 120*time.Millisecond)
	if err != nil || lN1 == nil || lN1.Epoch != 1 {
		t.Fatalf("N acquire = %+v, %v; want epoch 1", lN1, err)
	}
	if ep, ok := n1Acquire("mgr-old", "tok-old-1", 5*time.Second); ok {
		t.Fatalf("N-1 acquired epoch %d while N holds epoch %d (split-brain!)", ep, lN1.Epoch)
	}

	// 2. N crashes (expires without releasing): another N instance MUST recover after TTL
	// (not locked out by N's own infinity mirror), while N-1 still fails closed.
	waitForWriterLeaseExpiry(t, ctx, d, lN1.ExpiresAt)
	if ep, ok := n1Acquire("mgr-old", "tok-old-2", 5*time.Second); ok {
		t.Fatalf("N-1 auto-acquired epoch %d across unreleased N mirror", ep)
	}
	lN2, err := d.AcquireManagerWriterLease(ctx, "mgr-n-2", 5*time.Second)
	if err != nil || lN2 == nil || lN2.Epoch != 2 {
		t.Fatalf("N recovery acquire after crash = %+v, %v; want epoch 2", lN2, err)
	}

	// 3. After N cleanly releases epoch 2, N-1 rollback acquires epoch 3 strictly monotonically.
	if err := d.ReleaseManagerWriterLease(ctx, lN2); err != nil {
		t.Fatalf("N release: %v", err)
	}
	epOld, ok := n1Acquire("mgr-old", "tok-old-3", 5*time.Second)
	if !ok || epOld != 3 {
		t.Fatalf("N-1 acquire after N release = (%d, %v), want (3, true)", epOld, ok)
	}

	// 4. While N-1 holds epoch 3 in settings, N non-force acquire MUST fail.
	if got, err := d.AcquireManagerWriterLease(ctx, "mgr-n-3", 5*time.Second); err != nil || got != nil {
		t.Fatalf("N acquire while N-1 holds epoch 3 = %+v, %v; want nil, nil", got, err)
	}

	// 5. After N-1 releases epoch 3, N takes over cleanly at epoch 4 and re-arms the mirror.
	n1Release("mgr-old", "tok-old-3", epOld)
	lN4, err := d.AcquireManagerWriterLease(ctx, "mgr-n-3", 5*time.Second)
	if err != nil || lN4 == nil || lN4.Epoch != 4 {
		t.Fatalf("N acquire after N-1 release = %+v, %v; want epoch 4", lN4, err)
	}
	if ep, ok := n1Acquire("mgr-old", "tok-old-4", 5*time.Second); ok {
		t.Fatalf("N-1 acquired epoch %d while N holds epoch 4", ep)
	}
}

func TestManagerWriterLeaseMigrationBackfillsLegacySettings(t *testing.T) {
	d := open(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	sqlBytes, err := migrations.ReadFile("migrations/manager/20261218061808_manager_writer_leases.sql")
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	sqlText := string(sqlBytes)
	t.Cleanup(func() {
		handoverSQL, err := migrations.ReadFile("migrations/manager/20261220220557_manager_writer_lease_handover.sql")
		if err != nil {
			t.Errorf("read handover migration: %v", err)
			return
		}
		if _, err := d.pool.Exec(context.Background(), string(handoverSQL)); err != nil {
			t.Errorf("restore handover columns after backfill test: %v", err)
		}
	})

	// Case 1: Existing valid legacy row in settings before the table exists.
	if _, err := d.pool.Exec(ctx, `DROP TABLE IF EXISTS `+managerWriterLeasesTable); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO settings (key, value, updated_at)
		VALUES ($1, jsonb_build_object(
			'epoch', 19,
			'holder', 'pre-upgrade-mgr',
			'token', 'pre-upgrade-tok',
			'acquired_at', '2026-12-18T01:02:03Z',
			'expires_at', '2026-12-18T01:02:18Z',
			'released', true
		), now())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`, ManagerWriterLeaseKey); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, sqlText); err != nil {
		t.Fatalf("run migration on legacy settings: %v", err)
	}
	// Re-running the migration must be idempotent.
	if _, err := d.pool.Exec(ctx, sqlText); err != nil {
		t.Fatalf("re-run migration: %v", err)
	}
	var epoch int64
	var holder, token string
	var released bool
	var acquiredAt, expiresAt time.Time
	if err := d.pool.QueryRow(ctx, `SELECT epoch, holder, token, acquired_at, expires_at, released
		FROM `+managerWriterLeasesTable+` WHERE lease_key = $1`, ManagerWriterLeaseKey).
		Scan(&epoch, &holder, &token, &acquiredAt, &expiresAt, &released); err != nil {
		t.Fatalf("select backfilled row: %v", err)
	}
	if epoch != 19 || holder != "pre-upgrade-mgr" || token != "pre-upgrade-tok" || !released {
		t.Fatalf("backfilled row = epoch=%d holder=%q token=%q released=%v", epoch, holder, token, released)
	}
	if !expiresAt.Equal(time.Date(2026, 12, 18, 1, 2, 18, 0, time.UTC)) {
		t.Fatalf("backfilled expires_at = %v, want 2026-12-18T01:02:18Z", expiresAt)
	}

	// Case 2: Malformed timestamp in legacy settings must not fail the migration.
	if _, err := d.pool.Exec(ctx, `DROP TABLE IF EXISTS `+managerWriterLeasesTable); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO settings (key, value, updated_at)
		VALUES ($1, '{"epoch": 20, "holder": "bad", "token": "bad", "acquired_at": "2026-13-45T99:99:99Z", "expires_at": "2026-13-45T99:99:99Z", "released": false}'::jsonb, now())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`, ManagerWriterLeaseKey); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, sqlText); err != nil {
		t.Fatalf("migration failed on malformed legacy timestamp: %v", err)
	}
	var count int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM `+managerWriterLeasesTable+` WHERE lease_key = $1`, ManagerWriterLeaseKey).Scan(&count); err != nil || count != 0 {
		t.Fatalf("malformed legacy row count = %d, %v; want 0", count, err)
	}
}

func TestManagerWriterLeaseRenewDecoupledFromWriteFenceAndSettingsLocks(t *testing.T) {
	_ = open(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	d, _ := guardedTestDB(t, ManagerSet,
		WithPoolRole(PoolForeground), WithMaxConns(3),
		WithRolePool(PoolBackground, 2),
		WithRolePool(PoolControl, 2),
		WithSessionTimeouts(5*time.Second, 150*time.Millisecond),
	)
	other := connectTestDB(t)

	lease, err := d.AcquireManagerWriterLease(ctx, "mgr-lock-iso", 5*time.Second)
	if err != nil || lease == nil {
		t.Fatalf("acquire: %+v %v", lease, err)
	}
	d.SetWriterLease(lease)

	t.Run("same-holder renew succeeds while write tx holds lease fence, takeover and release still serialize", func(t *testing.T) {
		writeTx, err := d.pool.Begin(Background(ctx))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = writeTx.Rollback(context.Background()) }()

		if err := d.checkWriterLeaseTx(ctx, writeTx, lease); err != nil {
			t.Fatalf("checkWriterLeaseTx: %v", err)
		}

		// Renewal updates only expires_at/updated_at (FOR NO KEY UPDATE), so it must not block on
		// the in-flight write transaction's FOR KEY SHARE lock.
		before := lease.ExpiresAt
		if err := d.RenewManagerWriterLease(ctx, lease, 10*time.Second); err != nil {
			t.Fatalf("renew blocked by same-holder write fence: %v", err)
		}
		if !lease.ExpiresAt.After(before) {
			t.Fatalf("renew did not extend expiry: before=%v after=%v", before, lease.ExpiresAt)
		}

		// Even after the concurrent renew committed a new tuple version, Takeover and Release modify
		// unique-indexed fence columns (epoch/released) and must still serialize against writeTx.
		_, err = d.TakeoverManagerWriterLease(ctx, "mgr-takeover", 5*time.Second)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
			t.Fatalf("takeover while writeTx open = %v, want SQLSTATE 55P03", err)
		}
		err = d.ReleaseManagerWriterLease(ctx, lease)
		pgErr = nil
		if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
			t.Fatalf("release while writeTx open = %v, want SQLSTATE 55P03", err)
		}

		if err := writeTx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		// Once writeTx commits, Takeover succeeds immediately and advances epoch.
		next, err := d.TakeoverManagerWriterLease(ctx, "mgr-takeover", 5*time.Second)
		if err != nil || next == nil || next.Epoch != lease.Epoch+1 {
			t.Fatalf("takeover after writeTx commit = %+v, %v; want epoch %d", next, err, lease.Epoch+1)
		}
		lease = next
		d.SetWriterLease(lease)
	})

	t.Run("settings ACCESS EXCLUSIVE lock does not block renew, reclaim, or write fence", func(t *testing.T) {
		lockTx, err := other.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = lockTx.Rollback(context.Background()) }()
		if _, err := lockTx.Exec(ctx, `LOCK TABLE settings IN ACCESS EXCLUSIVE MODE`); err != nil {
			t.Fatal(err)
		}

		if err := d.RenewManagerWriterLease(ctx, lease, 10*time.Second); err != nil {
			t.Fatalf("renew blocked by settings table lock: %v", err)
		}
		if err := d.ReclaimManagerWriterLease(ctx, lease, 10*time.Second); err != nil {
			t.Fatalf("reclaim blocked by settings table lock: %v", err)
		}
		if err := d.Transaction(ctx, func(tx pgx.Tx) error {
			return checkProjectionWriter(ctx, tx)
		}); err != nil {
			t.Fatalf("write fence blocked by settings table lock: %v", err)
		}
		if err := lockTx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if err := d.ReleaseManagerWriterLease(ctx, lease); err != nil {
			t.Fatalf("release after settings unlock: %v", err)
		}
		var mirrorReleased bool
		if err := d.pool.QueryRow(ctx, `SELECT (value->>'released')::boolean FROM settings WHERE key = $1`, ManagerWriterLeaseKey).Scan(&mirrorReleased); err != nil || !mirrorReleased {
			t.Fatalf("mirror released = %v, %v; want true", mirrorReleased, err)
		}
	})
}
