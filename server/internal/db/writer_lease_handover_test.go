package db

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func waitPGHandoverExpired(t *testing.T, d *DB, ctx context.Context) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var expired bool
		if err := d.pool.QueryRow(ctx, `SELECT handover_until IS NULL OR handover_until <= clock_timestamp() FROM manager_writer_leases WHERE lease_key = $1`, ManagerWriterLeaseKey).Scan(&expired); err != nil {
			t.Fatal(err)
		}
		if expired {
			return
		}
		if _, err := d.pool.Exec(ctx, `SELECT pg_sleep(0.02)`); err != nil {
			t.Fatal(err)
		}
	}
	t.Fatal("handover_until did not expire within deadline")
}

func TestManagerWriterLeaseHandoverAdoptConfirmAndOverlay(t *testing.T) {
	p1 := open(t)
	p2 := connectTestDB(t)
	p3 := connectTestDB(t)
	ctx := t.Context()

	// Seed keys before handover so update/delete overlay behavior against persisted PG rows is verified.
	l1, err := p1.AcquireManagerWriterLease(ctx, "mgr-1", 10*time.Second)
	if err != nil || l1 == nil || l1.Epoch != 1 || l1.Probation {
		t.Fatalf("p1 acquire: lease=%+v err=%v", l1, err)
	}
	p1.SetWriterLease(l1)
	if err := p1.PutSetting(ctx, "stagea.existing", "old-val"); err != nil {
		t.Fatal(err)
	}
	if err := p1.PutSetting(ctx, "stagea.to_delete", "gone-soon"); err != nil {
		t.Fatal(err)
	}
	if err := p1.PutSetting(ctx, "stagea.untouched", "stay"); err != nil {
		t.Fatal(err)
	}

	// Step 1: HandoverManagerWriterLease fences old holder immediately and blocks third-party plain Acquire.
	if err := p1.HandoverManagerWriterLease(ctx, l1, "succ-tok-1", "tb-tok-1", 30*time.Second); err != nil {
		t.Fatalf("HandoverManagerWriterLease: %v", err)
	}
	if err := p1.PutSetting(ctx, "stagea.untouched", "stale-after-handover"); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("old holder PutSetting after handover = %v, want ErrWriterLeaseLost", err)
	}
	if err := p1.RenewManagerWriterLease(ctx, l1, 10*time.Second); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("old holder Renew after handover = %v, want ErrWriterLeaseLost", err)
	}
	if err := p1.ReclaimManagerWriterLease(ctx, l1, 10*time.Second); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("old holder Reclaim after handover = %v, want ErrWriterLeaseLost", err)
	}
	if got, err := p3.AcquireManagerWriterLease(ctx, "mgr-3", 10*time.Second); err != nil || got != nil {
		t.Fatalf("third-party plain Acquire during active handover = (%+v, %v), want (nil, nil)", got, err)
	}
	if got, err := p2.AdoptManagerWriterLease(ctx, "mgr-2", "wrong-token", 10*time.Second); !errors.Is(err, ErrWriterLeaseLost) || got != nil {
		t.Fatalf("Adopt with wrong token = (%+v, %v), want ErrWriterLeaseLost", got, err)
	}

	// Step 2: AdoptManagerWriterLease advances epoch (1 -> 2) with probation = true while preserving takeback_token.
	l2, err := p2.AdoptManagerWriterLease(ctx, "mgr-2", "succ-tok-1", 10*time.Second)
	if err != nil || l2 == nil || l2.Epoch != 2 || !l2.Probation {
		t.Fatalf("AdoptManagerWriterLease: lease=%+v err=%v", l2, err)
	}
	p2.SetWriterLease(l2)

	// Re-adopting the same token must fail (handover_to was cleared).
	if got, err := p3.AdoptManagerWriterLease(ctx, "mgr-3", "succ-tok-1", 10*time.Second); !errors.Is(err, ErrWriterLeaseLost) || got != nil {
		t.Fatalf("duplicate Adopt = (%+v, %v), want ErrWriterLeaseLost", got, err)
	}

	// Renew works during Stage A probation without clearing probation or takeback_token.
	if err := p2.RenewManagerWriterLease(ctx, l2, 10*time.Second); err != nil {
		t.Fatalf("Renew during probation: %v", err)
	}

	// Step 3: Probation fails closed with ErrWriterLeaseProbation in BOTH observe and enforce modes!
	for _, mode := range []WriterFenceMode{WriterFenceModeObserve, WriterFenceModeEnforce} {
		p2.SetWriterFenceMode(mode)
		if err := p2.PutSetting(ctx, "stagea.non_whitelisted", "nope"); !errors.Is(err, ErrWriterLeaseProbation) {
			t.Fatalf("[%s] non-whitelisted PutSetting = %v, want ErrWriterLeaseProbation", mode, err)
		}
		if err := p2.DeleteSetting(ctx, "stagea.non_whitelisted"); !errors.Is(err, ErrWriterLeaseProbation) {
			t.Fatalf("[%s] non-whitelisted DeleteSetting = %v, want ErrWriterLeaseProbation", mode, err)
		}
		if _, err := p2.UpdateSetting(ctx, "stagea.non_whitelisted", func(r json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`"x"`), nil
		}); !errors.Is(err, ErrWriterLeaseProbation) {
			t.Fatalf("[%s] non-whitelisted UpdateSetting = %v, want ErrWriterLeaseProbation", mode, err)
		}
		if _, err := p2.CompareSetting(ctx, "stagea.non_whitelisted", 0, map[string]int{"revision": 1}); !errors.Is(err, ErrWriterLeaseProbation) {
			t.Fatalf("[%s] non-whitelisted CompareSetting = %v, want ErrWriterLeaseProbation", mode, err)
		}
		if _, _, err := p2.CompareSettingRevision(ctx, "stagea.non_whitelisted", 0, "x"); !errors.Is(err, ErrWriterLeaseProbation) {
			t.Fatalf("[%s] non-whitelisted CompareSettingRevision = %v, want ErrWriterLeaseProbation", mode, err)
		}
		if err := p2.PutSettingIfUnset(ctx, "stagea.non_whitelisted", "x"); !errors.Is(err, ErrWriterLeaseProbation) {
			t.Fatalf("[%s] non-whitelisted PutSettingIfUnset = %v, want ErrWriterLeaseProbation", mode, err)
		}
		var taken string
		if _, err := p2.TakeSetting(ctx, "stagea.untouched", &taken); !errors.Is(err, ErrWriterLeaseProbation) {
			t.Fatalf("[%s] non-whitelisted TakeSetting = %v, want ErrWriterLeaseProbation", mode, err)
		}
		// Core-table write via fenceWriterTx MUST ALSO fail closed with ErrWriterLeaseProbation even in observe mode (Hook #6)!
		if _, err := p2.RecordNodeSpoolDedupe(ctx, "m-prob", "s-prob", SpoolDedupeKindNotify, time.Minute); !errors.Is(err, ErrWriterLeaseProbation) {
			t.Fatalf("[%s] core-table fenced write during probation = %v, want ErrWriterLeaseProbation", mode, err)
		}
	}

	// Step 4: Enable Stage-A probation overlay for whitelisted keys only.
	p2.EnableProbationOverlay("stagea.existing", "stagea.new_key", "stagea.to_delete", "stagea.cas_key", ManagerWriterLeaseKey)
	if !p2.ProbationOverlayEnabled() {
		t.Fatal("expected probation overlay enabled")
	}
	if err := p2.PutSetting(ctx, "stagea.new_key", "buffered-1"); err != nil {
		t.Fatalf("whitelisted PutSetting: %v", err)
	}
	if _, err := p2.UpdateSetting(ctx, "stagea.existing", func(cur json.RawMessage) (json.RawMessage, error) {
		if string(cur) != `"old-val"` {
			t.Fatalf("overlay UpdateSetting saw %s, want \"old-val\"", string(cur))
		}
		return json.RawMessage(`"updated-in-overlay"`), nil
	}); err != nil {
		t.Fatalf("whitelisted UpdateSetting: %v", err)
	}
	if rev, ok, err := p2.CompareSettingRevision(ctx, "stagea.cas_key", 0, "cas-v1"); err != nil || !ok || rev != 1 {
		t.Fatalf("whitelisted CompareSettingRevision create: rev=%d ok=%v err=%v", rev, ok, err)
	}
	if rev, ok, err := p2.CompareSettingRevision(ctx, "stagea.cas_key", 0, "stale"); err != nil || ok || rev != 0 {
		t.Fatalf("whitelisted stale CompareSettingRevision: rev=%d ok=%v err=%v", rev, ok, err)
	}
	if err := p2.DeleteSetting(ctx, "stagea.to_delete"); err != nil {
		t.Fatalf("whitelisted DeleteSetting: %v", err)
	}
	// Non-whitelisted key (and ManagerWriterLeaseKey even though passed to EnableProbationOverlay) MUST still fail closed!
	if err := p2.PutSetting(ctx, "stagea.blocked", "nope"); !errors.Is(err, ErrWriterLeaseProbation) {
		t.Fatalf("non-whitelisted write with overlay active = %v, want ErrWriterLeaseProbation", err)
	}
	if err := p2.PutSetting(ctx, ManagerWriterLeaseKey, "nope"); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("ManagerWriterLeaseKey write with overlay active = %v, want ErrWriterLeaseLost", err)
	}

	// Reads on p2 see overlay values, while raw Postgres (read via p3) is 100% untouched!
	var v string
	if ok, err := p2.Setting(ctx, "stagea.new_key", &v); err != nil || !ok || v != "buffered-1" {
		t.Fatalf("p2 overlay Setting(new_key) = (%v, %q, %v)", ok, v, err)
	}
	if ok, err := p2.Setting(ctx, "stagea.to_delete", &v); err != nil || ok {
		t.Fatalf("p2 overlay deleted key still visible: ok=%v v=%q err=%v", ok, v, err)
	}
	if pref, err := p2.SettingsPrefix(ctx, "stagea."); err != nil || string(pref["stagea.existing"]) != `"updated-in-overlay"` || string(pref["stagea.new_key"]) != `"buffered-1"` || pref["stagea.to_delete"] != nil {
		t.Fatalf("p2 SettingsPrefix mismatch: %v err=%v", pref, err)
	}
	if ok, err := p3.Setting(ctx, "stagea.new_key", &v); err != nil || ok {
		t.Fatalf("Postgres leaked buffered key before Confirm: ok=%v v=%q err=%v", ok, v, err)
	}
	if ok, err := p3.Setting(ctx, "stagea.to_delete", &v); err != nil || !ok || v != "gone-soon" {
		t.Fatalf("Postgres leaked buffered delete before Confirm: ok=%v v=%q err=%v", ok, v, err)
	}

	// Step 5: ConfirmManagerWriterLease atomically flushes overlay + clears probation in ONE transaction!
	if err := p2.ConfirmManagerWriterLease(ctx, l2, nil); err != nil {
		t.Fatalf("ConfirmManagerWriterLease: %v", err)
	}
	if l2.Probation || p2.ProbationOverlayEnabled() {
		t.Fatalf("after Confirm: l2.Probation=%v overlay=%v, want false/false", l2.Probation, p2.ProbationOverlayEnabled())
	}
	// Verify Postgres committed every overlay mutation atomically!
	if ok, err := p3.Setting(ctx, "stagea.new_key", &v); err != nil || !ok || v != "buffered-1" {
		t.Fatalf("PG after Confirm new_key = (%v, %q, %v)", ok, v, err)
	}
	if ok, err := p3.Setting(ctx, "stagea.existing", &v); err != nil || !ok || v != "updated-in-overlay" {
		t.Fatalf("PG after Confirm existing = (%v, %q, %v)", ok, v, err)
	}
	if ok, err := p3.Setting(ctx, "stagea.cas_key", &v); err != nil || !ok || v != "cas-v1" {
		t.Fatalf("PG after Confirm cas_key = (%v, %q, %v)", ok, v, err)
	}
	if ok, err := p3.Setting(ctx, "stagea.to_delete", &v); err != nil || ok {
		t.Fatalf("PG after Confirm to_delete = (%v, %q, %v), want absent", ok, v, err)
	}
	// Non-whitelisted writes now succeed on p2!
	if err := p2.PutSetting(ctx, "stagea.after_confirm", "live"); err != nil {
		t.Fatalf("PutSetting after Confirm: %v", err)
	}
	// Late TakeBack after Confirm MUST fail with ErrWriterLeaseLost!
	if got, err := p1.TakeBackManagerWriterLease(ctx, "mgr-1", "tb-tok-1", 10*time.Second); !errors.Is(err, ErrWriterLeaseLost) || got != nil {
		t.Fatalf("TakeBack after Confirm = (%+v, %v), want ErrWriterLeaseLost", got, err)
	}
}

func TestManagerWriterLeaseTakeBackRollbackAndExpiry(t *testing.T) {
	p1 := open(t)
	p2 := connectTestDB(t)
	p3 := connectTestDB(t)
	ctx := t.Context()

	// Lifecycle 1: Acquire (e=1) -> Handover -> Adopt (e=2, probation) -> TakeBack (e=3, probation=false).
	l1, err := p1.AcquireManagerWriterLease(ctx, "mgr-1", 10*time.Second)
	if err != nil || l1 == nil || l1.Epoch != 1 {
		t.Fatalf("p1 acquire: %+v %v", l1, err)
	}
	p1.SetWriterLease(l1)
	if err := p1.HandoverManagerWriterLease(ctx, l1, "succ-rb", "tb-rb", 30*time.Second); err != nil {
		t.Fatal(err)
	}
	l2, err := p2.AdoptManagerWriterLease(ctx, "mgr-2", "succ-rb", 10*time.Second)
	if err != nil || l2.Epoch != 2 || !l2.Probation {
		t.Fatalf("p2 adopt: %+v %v", l2, err)
	}
	p2.SetWriterLease(l2)
	p2.EnableProbationOverlay("stagea.rollback_key")
	if err := p2.PutSetting(ctx, "stagea.rollback_key", "must-not-persist"); err != nil {
		t.Fatal(err)
	}

	// Wrong takeback token fails.
	if got, err := p1.TakeBackManagerWriterLease(ctx, "mgr-1", "wrong-tb", 10*time.Second); !errors.Is(err, ErrWriterLeaseLost) || got != nil {
		t.Fatalf("TakeBack wrong token = (%+v, %v), want ErrWriterLeaseLost", got, err)
	}
	// Valid TakeBack advances epoch 2 -> 3 and permanently fences failed child l2.
	l3, err := p1.TakeBackManagerWriterLease(ctx, "mgr-1", "tb-rb", 10*time.Second)
	if err != nil || l3 == nil || l3.Epoch != 3 || l3.Probation {
		t.Fatalf("TakeBack: %+v %v", l3, err)
	}
	p1.SetWriterLease(l3)
	p2.DisableProbationOverlay()

	if err := p2.ConfirmManagerWriterLease(ctx, l2, nil); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("failed child Confirm after TakeBack = %v, want ErrWriterLeaseLost", err)
	}
	if err := p2.PutSetting(ctx, "stagea.rollback_key", "zombie"); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("failed child PutSetting after TakeBack = %v, want ErrWriterLeaseLost", err)
	}
	if err := p2.RenewManagerWriterLease(ctx, l2, 10*time.Second); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("failed child Renew after TakeBack = %v, want ErrWriterLeaseLost", err)
	}
	var leaked string
	if ok, err := p1.Setting(ctx, "stagea.rollback_key", &leaked); err != nil || ok {
		t.Fatalf("discarded overlay leaked into Postgres: ok=%v val=%q err=%v", ok, leaked, err)
	}
	if err := p1.PutSetting(ctx, "stagea.parent_resumed", "ok"); err != nil {
		t.Fatalf("parent PutSetting after TakeBack: %v", err)
	}

	// Lifecycle 2: Handover expires before Adopt -> Adopt rejected, TakeBack still works if nobody else acquired.
	if err := p1.HandoverManagerWriterLease(ctx, l3, "succ-exp", "tb-exp", 60*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	waitPGHandoverExpired(t, p1, ctx)
	if got, err := p2.AdoptManagerWriterLease(ctx, "mgr-2", "succ-exp", 10*time.Second); !errors.Is(err, ErrWriterLeaseLost) || got != nil {
		t.Fatalf("Adopt after handover_until expired = (%+v, %v), want ErrWriterLeaseLost", got, err)
	}
	l4, err := p1.TakeBackManagerWriterLease(ctx, "mgr-1", "tb-exp", 10*time.Second)
	if err != nil || l4 == nil || l4.Epoch != 4 || l4.Probation {
		t.Fatalf("TakeBack after pre-adopt expiry = (%+v, %v)", l4, err)
	}
	p1.SetWriterLease(l4)

	// Lifecycle 3: Handover expires before Adopt -> plain Acquire by a new process recovers and clears handover columns.
	if err := p1.HandoverManagerWriterLease(ctx, l4, "succ-exp2", "tb-exp2", 60*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	waitPGHandoverExpired(t, p1, ctx)
	l5, err := p3.AcquireManagerWriterLease(ctx, "mgr-3", 10*time.Second)
	if err != nil || l5 == nil || l5.Epoch != 5 || l5.Probation {
		t.Fatalf("plain Acquire after handover expiry = (%+v, %v)", l5, err)
	}
	p3.SetWriterLease(l5)
	if err := p3.PutSetting(ctx, "stagea.recovered", "yes"); err != nil {
		t.Fatalf("PutSetting after plain Acquire recovery: %v", err)
	}
}

func TestManagerWriterLeaseHandoverConcurrencyNoDeadlock(t *testing.T) {
	p1 := open(t)
	p2 := connectTestDB(t)
	p3 := connectTestDB(t)
	ctx := t.Context()

	l1, err := p1.AcquireManagerWriterLease(ctx, "mgr-1", 10*time.Second)
	if err != nil || l1 == nil {
		t.Fatalf("acquire: %v", err)
	}
	p1.SetWriterLease(l1)

	// Run repeated handover -> racing Adopt (2 contenders) -> racing Confirm vs TakeBack + concurrent settings writes.
	cur := l1
	for round := range 6 {
		succTok := "succ-race-" + string(rune('a'+round))
		tbTok := "tb-race-" + string(rune('a'+round))
		if err := p1.HandoverManagerWriterLease(ctx, cur, succTok, tbTok, 10*time.Second); err != nil {
			t.Fatalf("round %d handover: %v", round, err)
		}

		// Race two contenders trying to Adopt the same handover token: strictly ONE wins!
		var adoptWins atomic.Int32
		var adopted atomic.Pointer[ManagerWriterLease]
		var wg sync.WaitGroup
		for _, contender := range []struct {
			db     *DB
			holder string
		}{{p2, "child-a"}, {p3, "child-b"}} {
			wg.Add(1)
			go func(d *DB, h string) {
				defer wg.Done()
				l, err := d.AdoptManagerWriterLease(ctx, h, succTok, 10*time.Second)
				if err == nil && l != nil {
					adoptWins.Add(1)
					adopted.Store(l)
				} else if err != nil && !errors.Is(err, ErrWriterLeaseLost) {
					t.Errorf("round %d adopt unexpected err: %v", round, err)
				}
			}(contender.db, contender.holder)
		}
		wg.Wait()
		if adoptWins.Load() != 1 {
			t.Fatalf("round %d adopt winners = %d, want 1", round, adoptWins.Load())
		}
		child := adopted.Load()
		if child.Epoch <= cur.Epoch {
			t.Fatalf("round %d epoch did not advance: %d <= %d", round, child.Epoch, cur.Epoch)
		}

		// Race Confirm (flushing keys < "assistant.writer_lease" AND > "assistant.writer_lease" in 3-layer lock order)
		// vs TakeBack vs concurrent setting writes!
		var confirmWon, takeBackWon atomic.Bool
		var rwg sync.WaitGroup
		overlay := []SettingOverlayOp{
			{Key: "assistant.acceptance", Value: []byte(`"acc"`)},
			{Key: "assistant.tasks", Value: []byte(`[]`)},
			{Key: "assistant.todo_stages", Value: []byte(`{}`)},
			{Key: "race.z_key", Value: []byte(`"z"`)},
			{Key: "race.a_key", Value: []byte(`"a"`)},
		}
		rwg.Add(3)
		go func() {
			defer rwg.Done()
			err := p2.ConfirmManagerWriterLease(ctx, child, overlay)
			if err == nil {
				confirmWon.Store(true)
			} else if !errors.Is(err, ErrWriterLeaseLost) {
				var pe *pgconn.PgError
				if errors.As(err, &pe) && pe.Code == "40P01" {
					t.Errorf("round %d DEADLOCK in Confirm: %v", round, err)
				} else {
					t.Errorf("round %d unexpected Confirm err: %v", round, err)
				}
			}
		}()
		go func() {
			defer rwg.Done()
			tb, err := p1.TakeBackManagerWriterLease(ctx, "mgr-1", tbTok, 10*time.Second)
			if err == nil && tb != nil {
				takeBackWon.Store(true)
				cur = tb
			} else if err != nil && !errors.Is(err, ErrWriterLeaseLost) {
				var pe *pgconn.PgError
				if errors.As(err, &pe) && pe.Code == "40P01" {
					t.Errorf("round %d DEADLOCK in TakeBack: %v", round, err)
				} else {
					t.Errorf("round %d unexpected TakeBack err: %v", round, err)
				}
			}
		}()
		go func() {
			defer rwg.Done()
			// Concurrent PutSettings on overlapping keys (< and > assistant.writer_lease).
			p3.SetWriterLease(child)
			err := p3.PutSettings(ctx, map[string]any{"assistant.acceptance": "x", "race.a_key": "x", "race.z_key": "y"})
			if err != nil && !errors.Is(err, ErrWriterLeaseLost) && !errors.Is(err, ErrWriterLeaseProbation) {
				var pe *pgconn.PgError
				if errors.As(err, &pe) && pe.Code == "40P01" {
					t.Errorf("round %d DEADLOCK in concurrent PutSettings: %v", round, err)
				}
			}
		}()
		rwg.Wait()

		// Strictly ONE of Confirm or TakeBack MUST win (never both, never neither).
		if confirmWon.Load() == takeBackWon.Load() {
			t.Fatalf("round %d invalid race result: confirmWon=%v takeBackWon=%v", round, confirmWon.Load(), takeBackWon.Load())
		}
		if confirmWon.Load() {
			cur = child
		}
		p1.SetWriterLease(cur)
	}
}

func TestManagerWriterLeaseN1RollingUpgradeAndDRPromote(t *testing.T) {
	p1 := open(t)
	p2 := connectTestDB(t)
	p3 := connectTestDB(t)
	ctx := t.Context()

	// Case 1: Handover extends expires_at to at least handover_until so N-1 cannot steal mid-handover.
	l1, err := p1.AcquireManagerWriterLease(ctx, "mgr-n-1", 100*time.Millisecond)
	if err != nil || l1 == nil {
		t.Fatalf("acquire: %v", err)
	}
	if err := p1.HandoverManagerWriterLease(ctx, l1, "succ-n1", "tb-n1", 5*time.Second); err != nil {
		t.Fatalf("handover: %v", err)
	}
	var expiresCoversHandover bool
	if err := p1.pool.QueryRow(ctx, `SELECT expires_at >= handover_until FROM manager_writer_leases WHERE lease_key = $1`, ManagerWriterLeaseKey).Scan(&expiresCoversHandover); err != nil || !expiresCoversHandover {
		t.Fatalf("expected expires_at >= handover_until after Handover, got %v, err=%v", expiresCoversHandover, err)
	}

	// Case 2: DR PromoteManagerDBTx during active handover clears all 4 handover columns and lets Acquire succeed immediately.
	if _, err := p3.PromoteManagerDBTx(ctx, "prom-w51a", "op", "dr-failover", time.Now()); err != nil {
		t.Fatalf("PromoteManagerDBTx: %v", err)
	}
	var hoTo, tbTok string
	var hoUntil *time.Time
	var prob, rel bool
	if err := p1.pool.QueryRow(ctx, `SELECT handover_to, takeback_token, handover_until, probation, released FROM manager_writer_leases WHERE lease_key = $1`, ManagerWriterLeaseKey).Scan(&hoTo, &tbTok, &hoUntil, &prob, &rel); err != nil {
		t.Fatal(err)
	}
	if hoTo != "" || tbTok != "" || hoUntil != nil || prob || !rel {
		t.Fatalf("post-Promote columns not cleared: hoTo=%q tbTok=%q hoUntil=%v prob=%v rel=%v", hoTo, tbTok, hoUntil, prob, rel)
	}
	lAfterProm, err := p1.AcquireManagerWriterLease(ctx, "mgr-after-prom", 10*time.Second)
	if err != nil || lAfterProm == nil {
		t.Fatalf("Acquire after Promote = (%+v, %v)", lAfterProm, err)
	}

	// Case 3: Simulated N-1 binary Acquire after crashed probation child expires updates holder/epoch/acquired_at
	// without clearing probation/takeback_token -> TakeBack MUST NOT hijack the live N-1 binary!
	if err := p1.HandoverManagerWriterLease(ctx, lAfterProm, "succ-n1-prob", "tb-n1-prob", 10*time.Second); err != nil {
		t.Fatal(err)
	}
	lChild, err := p2.AdoptManagerWriterLease(ctx, "mgr-child-crash", "succ-n1-prob", 100*time.Millisecond)
	if err != nil || lChild == nil || !lChild.Probation {
		t.Fatalf("adopt: %+v %v", lChild, err)
	}
	// Simulate N-1 Acquire overwriting epoch/holder/token/acquired_at/expires_at without touching the 4 new columns.
	if _, err := p3.pool.Exec(ctx, `UPDATE manager_writer_leases
		SET epoch = epoch + 1, holder = 'mgr-n-minus-1', token = 'n1-tok',
		    acquired_at = clock_timestamp(), expires_at = clock_timestamp() + interval '30 seconds',
		    released = false, updated_at = now()
		WHERE lease_key = $1`, ManagerWriterLeaseKey); err != nil {
		t.Fatal(err)
	}
	if got, err := p1.TakeBackManagerWriterLease(ctx, "mgr-after-prom", "tb-n1-prob", 10*time.Second); !errors.Is(err, ErrWriterLeaseLost) || got != nil {
		t.Fatalf("TakeBack hijacked live N-1 binary after crashed probation child: got=%+v err=%v", got, err)
	}

	// Case 4: Simulated N-1 Acquire after pre-adopt handover expiry -> handover_until <= acquired_at -> TakeBack MUST fail!
	lFresh, err := p1.TakeoverManagerWriterLease(ctx, "mgr-n-fresh", 10*time.Second)
	if err != nil || lFresh == nil {
		t.Fatal(err)
	}
	if err := p1.HandoverManagerWriterLease(ctx, lFresh, "succ-n1-pre", "tb-n1-pre", 60*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	waitPGHandoverExpired(t, p1, ctx)
	if _, err := p3.pool.Exec(ctx, `UPDATE manager_writer_leases
		SET epoch = epoch + 1, holder = 'mgr-n-minus-1-pre', token = 'n1-tok2',
		    acquired_at = clock_timestamp(), expires_at = clock_timestamp() + interval '30 seconds',
		    released = false, updated_at = now()
		WHERE lease_key = $1`, ManagerWriterLeaseKey); err != nil {
		t.Fatal(err)
	}
	if got, err := p1.TakeBackManagerWriterLease(ctx, "mgr-n-fresh", "tb-n1-pre", 10*time.Second); !errors.Is(err, ErrWriterLeaseLost) || got != nil {
		t.Fatalf("TakeBack hijacked live N-1 binary after pre-adopt expiry: got=%+v err=%v", got, err)
	}
}

func TestManagerWriterLeaseOverlayAtomicityRevisionsSealingAndRenewRace(t *testing.T) {
	p1 := open(t)
	p2 := connectTestDB(t)
	ctx := t.Context()

	l1, err := p1.AcquireManagerWriterLease(ctx, "mgr-1", 15*time.Second)
	if err != nil || l1 == nil {
		t.Fatal(err)
	}
	p1.SetWriterLease(l1)
	if err := p1.PutSetting(ctx, "ov.rev_key", "v0"); err != nil {
		t.Fatal(err)
	}
	if err := p1.PutSetting(ctx, "ov.take_once", "secret-once"); err != nil {
		t.Fatal(err)
	}
	if err := p1.PutSetting(ctx, "ov.protected", "keep"); err != nil {
		t.Fatal(err)
	}
	baseRev, ok, err := p1.SettingWithRevision(ctx, "ov.rev_key", new(string))
	if err != nil || !ok || baseRev < 1 {
		t.Fatalf("base rev = %d, ok=%v, err=%v", baseRev, ok, err)
	}

	if err := p1.HandoverManagerWriterLease(ctx, l1, "succ-ov", "tb-ov", 30*time.Second); err != nil {
		t.Fatal(err)
	}
	l2, err := p2.AdoptManagerWriterLease(ctx, "mgr-2", "succ-ov", 15*time.Second)
	if err != nil || l2 == nil || !l2.Probation {
		t.Fatalf("adopt: %+v %v", l2, err)
	}
	// [A-P0-3] TakeSetting DB fence check works even when in-memory Probation bit is forged false,
	// and ManagerWriterLeaseKey is always rejected.
	forged := *l2
	forged.Probation = false
	p2.SetWriterLease(&forged)
	var dummy string
	if _, err := p2.TakeSetting(ctx, ManagerWriterLeaseKey, &dummy); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("TakeSetting(ManagerWriterLeaseKey) = %v, want ErrWriterLeaseLost", err)
	}
	if _, err := p2.TakeSetting(ctx, "ov.protected", &dummy); !errors.Is(err, ErrWriterLeaseProbation) {
		t.Fatalf("TakeSetting DB probation check with forged in-mem Probation=false = %v, want ErrWriterLeaseProbation", err)
	}
	p2.SetWriterLease(l2)

	p2.EnableProbationOverlay("ov.rev_key", "ov.take_once", "ov.unset_once", "ov.cas_a", "ov.cas_b", "ov.seal_race", "ov.err_upd", "sessions.archived")

	// [A-P1-2] Repeated PutSetting monotonically advances Stage-A revisions (base+1, base+2, base+3).
	if err := p2.PutSetting(ctx, "ov.rev_key", "v1"); err != nil {
		t.Fatal(err)
	}
	rev1, ok, err := p2.SettingWithRevision(ctx, "ov.rev_key", new(string))
	if err != nil || !ok || rev1 != baseRev+1 {
		t.Fatalf("after 1st PutSetting rev=%d want %d (err=%v)", rev1, baseRev+1, err)
	}
	if err := p2.PutSetting(ctx, "ov.rev_key", "v2"); err != nil {
		t.Fatal(err)
	}
	rev2, ok, err := p2.SettingWithRevision(ctx, "ov.rev_key", new(string))
	if err != nil || !ok || rev2 != baseRev+2 {
		t.Fatalf("after 2nd PutSetting rev=%d want %d (err=%v)", rev2, baseRev+2, err)
	}
	rev3, casOK, err := p2.CompareSettingRevision(ctx, "ov.rev_key", rev2, "v3")
	if err != nil || !casOK || rev3 != baseRev+3 {
		t.Fatalf("CompareSettingRevision(rev2) = (%d, %v, %v), want (%d, true, nil)", rev3, casOK, err, baseRev+3)
	}

	// [A-P0-3] Concurrent overlay TakeSetting: strictly 1 of 8 goroutines wins!
	var takeWins atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var v string
			found, err := p2.TakeSetting(ctx, "ov.take_once", &v)
			if err != nil {
				t.Errorf("concurrent TakeSetting err: %v", err)
				return
			}
			if found {
				if v != "secret-once" {
					t.Errorf("taken value = %q", v)
				}
				takeWins.Add(1)
			}
		}()
	}
	wg.Wait()
	if takeWins.Load() != 1 {
		t.Fatalf("concurrent overlay TakeSetting winners = %d, want 1", takeWins.Load())
	}

	// [A-P1-1] Concurrent PutSettingIfUnset exclusivity + atomic multi-key CompareSettingsRevisions (zero partial write).
	for i := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			if err := p2.PutSettingIfUnset(ctx, "ov.unset_once", id); err != nil {
				t.Errorf("PutSettingIfUnset err: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if revs, ok, err := p2.CompareSettingsRevisions(ctx, map[string]int64{"ov.cas_a": 0, "ov.cas_b": 99}, map[string]any{"ov.cas_a": "must-not-write", "ov.cas_b": "nope"}); err != nil || ok || revs != nil {
		t.Fatalf("multi-key CAS with mismatched ov.cas_b = (%v, %v, %v), want conflict", revs, ok, err)
	}
	if ok, err := p2.Setting(ctx, "ov.cas_a", new(string)); err != nil || ok {
		t.Fatalf("multi-key CAS leaked partial write to ov.cas_a: ok=%v err=%v", ok, err)
	}

	// [A-P2-1] overlayUpdateSetting returns (nil, err) on edit error; [A-P2-3] CompareSetting rejects split key.
	editErr := errors.New("boom")
	if got, err := p2.UpdateSetting(ctx, "ov.err_upd", func(json.RawMessage) (json.RawMessage, error) {
		return nil, editErr
	}); !errors.Is(err, editErr) || got != nil {
		t.Fatalf("overlayUpdateSetting err = (%s, %v), want (nil, boom)", string(got), err)
	}
	if _, err := p2.CompareSetting(ctx, "sessions.archived", 0, map[string]any{}); err == nil {
		t.Fatal("expected CompareSetting on split key sessions.archived to fail")
	}
	// [A-P1-4] archiveClose delta on sessions.archived bypasses overlay even when sessions.archived is whitelisted!
	if err := p2.PutSetting(ctx, "sessions.archived", testArchiveClose{}); !errors.Is(err, ErrWriterLeaseProbation) {
		t.Fatalf("PutSetting(sessions.archived, archiveClose) with overlay = %v, want ErrWriterLeaseProbation", err)
	}

	// [A-P0-4] Explicit non-nil overlay slice does NOT disable active overlay when Confirm fails or succeeds;
	// failed Confirm with nil overlay unseals overlay so subsequent writes still buffer.
	bogus := &ManagerWriterLease{Holder: "wrong", Token: "wrong", Epoch: 999, Probation: true}
	if err := p2.ConfirmManagerWriterLease(ctx, bogus, nil); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("failed Confirm = %v, want ErrWriterLeaseLost", err)
	}
	if err := p2.PutSetting(ctx, "ov.seal_race", "before-confirm"); err != nil {
		t.Fatalf("PutSetting after failed Confirm (unsealed) failed: %v", err)
	}

	// [A-P0-4] + [A-P1-3] Concurrent ConfirmManagerWriterLease + RenewManagerWriterLease (same *ManagerWriterLease!)
	// + concurrent whitelisted PutSetting during Confirm sealing window: zero lost acknowledged writes & Probation stays false!
	var postWriteAck atomic.Bool
	wg.Add(3)
	go func() {
		defer wg.Done()
		if err := p2.ConfirmManagerWriterLease(ctx, l2, nil); err != nil {
			t.Errorf("ConfirmManagerWriterLease: %v", err)
		}
	}()
	go func() {
		defer wg.Done()
		if err := p2.RenewManagerWriterLease(ctx, l2, 15*time.Second); err != nil {
			t.Errorf("concurrent Renew during Confirm: %v", err)
		}
	}()
	go func() {
		defer wg.Done()
		for range 12 {
			err := p2.PutSetting(ctx, "ov.seal_race", "final-val")
			if err == nil {
				postWriteAck.Store(true)
			} else if !errors.Is(err, ErrWriterLeaseProbation) {
				t.Errorf("unexpected PutSetting err during Confirm: %v", err)
			}
		}
	}()
	wg.Wait()

	if bound := p2.WriterLease(); bound == nil || bound.Probation {
		t.Fatalf("after Confirm+Renew race, bound.Probation = %+v, want false", bound)
	}
	// [A-P1-2] Post-Confirm PG revision for ov.rev_key MUST be >= rev3 (never regressed!).
	postRev, ok, err := p1.SettingWithRevision(ctx, "ov.rev_key", new(string))
	if err != nil || !ok || postRev < rev3 {
		t.Fatalf("post-Confirm PG rev = %d, want >= %d (ok=%v err=%v)", postRev, rev3, ok, err)
	}
	var gotSeal string
	if ok, err := p1.Setting(ctx, "ov.seal_race", &gotSeal); err != nil || !ok || (gotSeal != "before-confirm" && gotSeal != "final-val") {
		t.Fatalf("ov.seal_race after Confirm = (%v, %q, %v)", ok, gotSeal, err)
	}
	if postWriteAck.Load() {
		if err := p2.PutSetting(ctx, "ov.seal_race", "final-val"); err != nil {
			t.Fatal(err)
		}
	}
}

type testArchiveClose struct{}

func (testArchiveClose) ArchiveClose() (string, time.Time, time.Time) {
	now := time.Now().UTC()
	return "m1/s1", now, now
}

func TestManagerWriterLeasePass2ConfirmSealDoubleBumpAndDeletePut(t *testing.T) {
	p1 := open(t)
	p2 := connectTestDB(t)
	ctx := t.Context()

	l1, err := p1.AcquireManagerWriterLease(ctx, "mgr-p2-1", 15*time.Second)
	if err != nil || l1 == nil {
		t.Fatal(err)
	}
	p1.SetWriterLease(l1)

	// Seed existing key at rev = 5 (for P1-2 DeleteSetting -> PutSetting) and another at rev = 3 (for P1-1 existing key).
	for i := range 5 {
		if err := p1.PutSetting(ctx, "p2.del_put", i); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 3 {
		if err := p1.PutSetting(ctx, "p2.existing_n2", i); err != nil {
			t.Fatal(err)
		}
	}
	delBaseRev, ok, err := p1.SettingWithRevision(ctx, "p2.del_put", new(int))
	if err != nil || !ok || delBaseRev != 5 {
		t.Fatalf("p2.del_put base rev = %d (ok=%v err=%v), want 5", delBaseRev, ok, err)
	}
	existBaseRev, ok, err := p1.SettingWithRevision(ctx, "p2.existing_n2", new(int))
	if err != nil || !ok || existBaseRev != 3 {
		t.Fatalf("p2.existing_n2 base rev = %d (ok=%v err=%v), want 3", existBaseRev, ok, err)
	}

	if err := p1.HandoverManagerWriterLease(ctx, l1, "succ-p2", "tb-p2", 30*time.Second); err != nil {
		t.Fatal(err)
	}
	l2, err := p2.AdoptManagerWriterLease(ctx, "mgr-p2-2", "succ-p2", 15*time.Second)
	if err != nil || l2 == nil || !l2.Probation {
		t.Fatalf("adopt: %+v %v", l2, err)
	}
	p2.SetWriterLease(l2)
	p2.EnableProbationOverlay("p2.new_n2", "p2.existing_n2", "p2.del_put", "p2.seal_keep")

	// [P1-1] New key written N=2 times via PutSetting -> Stage A rev == 2; after Confirm PG rev MUST be 2 (not 3!).
	if err := p2.PutSetting(ctx, "p2.new_n2", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := p2.PutSetting(ctx, "p2.new_n2", "v2"); err != nil {
		t.Fatal(err)
	}
	if rev, ok, err := p2.SettingWithRevision(ctx, "p2.new_n2", new(string)); err != nil || !ok || rev != 2 {
		t.Fatalf("Stage A new_n2 rev = %d (ok=%v err=%v), want 2", rev, ok, err)
	}

	// [P1-1] Existing key (baseRev=3) written N=2 times -> Stage A rev == 5; after Confirm PG rev MUST be 5!
	if err := p2.PutSetting(ctx, "p2.existing_n2", 10); err != nil {
		t.Fatal(err)
	}
	if err := p2.PutSetting(ctx, "p2.existing_n2", 11); err != nil {
		t.Fatal(err)
	}
	if rev, ok, err := p2.SettingWithRevision(ctx, "p2.existing_n2", new(int)); err != nil || !ok || rev != existBaseRev+2 {
		t.Fatalf("Stage A existing_n2 rev = %d (ok=%v err=%v), want %d", rev, ok, err, existBaseRev+2)
	}

	// [P1-2] PG key at rev=5 -> DeleteSetting -> PutSetting -> CompareSettingRevision: rev MUST stay > 5 (never regress to 2/3)!
	if err := p2.DeleteSetting(ctx, "p2.del_put"); err != nil {
		t.Fatal(err)
	}
	if err := p2.PutSetting(ctx, "p2.del_put", 100); err != nil {
		t.Fatal(err)
	}
	dpRev, ok, err := p2.SettingWithRevision(ctx, "p2.del_put", new(int))
	if err != nil || !ok || dpRev <= delBaseRev {
		t.Fatalf("Stage A after Delete->Put rev = %d (ok=%v err=%v), want > %d", dpRev, ok, err, delBaseRev)
	}
	dpRev2, casOK, err := p2.CompareSettingRevision(ctx, "p2.del_put", dpRev, 101)
	if err != nil || !casOK || dpRev2 != dpRev+1 {
		t.Fatalf("Stage A CompareSettingRevision after Delete->Put = (%d, %v, %v), want (%d, true, nil)", dpRev2, casOK, err, dpRev+1)
	}
	if err := p2.PutSetting(ctx, "p2.seal_keep", "must-flush"); err != nil {
		t.Fatal(err)
	}

	// [P2-2] Excessively large ExtraBumps or negative MinRevision rejected cleanly.
	if err := p2.ConfirmManagerWriterLease(ctx, l2, []SettingOverlayOp{{Key: "p2.bad", Value: []byte(`"x"`), ExtraBumps: maxOverlayRevisionBumps + 1}}); err == nil {
		t.Fatal("expected oversized ExtraBumps to be rejected")
	}
	if err := p2.ConfirmManagerWriterLease(ctx, l2, []SettingOverlayOp{{Key: "p2.bad", Value: []byte(`"x"`), MinRevision: -1}}); err == nil {
		t.Fatal("expected negative MinRevision to be rejected")
	}

	// [P0] While overlay is already sealed, a concurrent ConfirmManagerWriterLease(ctx, l2, nil) MUST fail with
	// errProbationOverlaySealing and NEVER commit with an empty overlay!
	opsSnap, sealed, sealErr := p2.probationOverlay.beginSeal()
	if sealErr != nil || !sealed || len(opsSnap) == 0 {
		t.Fatalf("beginSeal = (len=%d, sealed=%v, err=%v)", len(opsSnap), sealed, sealErr)
	}
	if err := p2.ConfirmManagerWriterLease(ctx, l2, nil); !errors.Is(err, errProbationOverlaySealing) {
		t.Fatalf("Confirm while already sealed = %v, want errProbationOverlaySealing", err)
	}
	p2.probationOverlay.abortSeal()

	// [P0] Race 4 concurrent ConfirmManagerWriterLease(ctx, l2, nil) goroutines: strictly ONE succeeds, ALL others
	// fail with errProbationOverlaySealing or ErrWriterLeaseLost, ALL buffered writes flush, and overlay closes!
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := p2.ConfirmManagerWriterLease(ctx, l2, nil)
			if err == nil {
				wins.Add(1)
			} else if !errors.Is(err, errProbationOverlaySealing) && !errors.Is(err, ErrWriterLeaseLost) {
				t.Errorf("concurrent Confirm unexpected err: %v", err)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("concurrent Confirm winners = %d, want 1", wins.Load())
	}
	if p2.ProbationOverlayEnabled() {
		t.Fatal("expected probation overlay disabled after Confirm")
	}

	// Verify ALL flushed keys & EXACT revisions in Postgres after Confirm!
	var sealVal string
	if ok, err := p1.Setting(ctx, "p2.seal_keep", &sealVal); err != nil || !ok || sealVal != "must-flush" {
		t.Fatalf("p2.seal_keep after concurrent Confirm = (%v, %q, %v), want must-flush", ok, sealVal, err)
	}
	if rev, ok, err := p1.SettingWithRevision(ctx, "p2.new_n2", new(string)); err != nil || !ok || rev != 2 {
		t.Fatalf("PG new_n2 rev after Confirm = %d (ok=%v err=%v), want 2 (no double-bump!)", rev, ok, err)
	}
	if rev, casOK, err := p2.CompareSettingRevision(ctx, "p2.new_n2", 2, "v3"); err != nil || !casOK || rev != 3 {
		t.Fatalf("Stage B CompareSettingRevision(2) on new_n2 = (%d, %v, %v), want (3, true, nil)", rev, casOK, err)
	}
	if rev, ok, err := p1.SettingWithRevision(ctx, "p2.existing_n2", new(int)); err != nil || !ok || rev != existBaseRev+2 {
		t.Fatalf("PG existing_n2 rev after Confirm = %d (ok=%v err=%v), want %d", rev, ok, err, existBaseRev+2)
	}
	if rev, ok, err := p1.SettingWithRevision(ctx, "p2.del_put", new(int)); err != nil || !ok || rev != dpRev2 {
		t.Fatalf("PG del_put rev after Confirm = %d (ok=%v err=%v), want %d", rev, ok, err, dpRev2)
	}

	// [P1-1] Case 3: Explicit MinRevision=M (ExtraBumps=0) on both a new key and an existing key.
	if err := p2.HandoverManagerWriterLease(ctx, l2, "succ-p2-exp", "tb-p2-exp", 30*time.Second); err != nil {
		t.Fatal(err)
	}
	l3, err := p1.AdoptManagerWriterLease(ctx, "mgr-p2-3", "succ-p2-exp", 15*time.Second)
	if err != nil || l3 == nil {
		t.Fatal(err)
	}
	p1.SetWriterLease(l3)
	if err := p1.ConfirmManagerWriterLease(ctx, l3, []SettingOverlayOp{
		{Key: "p2.explicit_new", Value: []byte(`"m"`), MinRevision: 7},
		{Key: "p2.existing_n2", Value: []byte(`99`), MinRevision: 9},
	}); err != nil {
		t.Fatalf("explicit MinRevision Confirm: %v", err)
	}
	if rev, ok, err := p1.SettingWithRevision(ctx, "p2.explicit_new", new(string)); err != nil || !ok || rev != 7 {
		t.Fatalf("explicit_new rev = %d, want 7 (ok=%v err=%v)", rev, ok, err)
	}
	if rev, ok, err := p1.SettingWithRevision(ctx, "p2.existing_n2", new(int)); err != nil || !ok || rev != 9 {
		t.Fatalf("explicit existing_n2 rev = %d, want 9 (ok=%v err=%v)", rev, ok, err)
	}
}

func TestRenewManagerWriterLeasePreservesProbationTTL(t *testing.T) {
	p1 := open(t)
	p2 := connectTestDB(t)
	ctx := t.Context()

	l1, err := p1.AcquireManagerWriterLease(ctx, "mgr-ttl-1", 15*time.Second)
	if err != nil || l1 == nil {
		t.Fatal(err)
	}
	if err := p1.HandoverManagerWriterLease(ctx, l1, "succ-ttl", "tb-ttl", 30*time.Second); err != nil {
		t.Fatal(err)
	}
	l2, err := p2.AdoptManagerWriterLease(ctx, "mgr-ttl-2", "succ-ttl", 25*time.Second)
	if err != nil || l2 == nil || !l2.Probation {
		t.Fatalf("adopt: %+v %v", l2, err)
	}
	p2.SetWriterLease(l2)

	// A shorter regular renewal during probation MUST NOT shrink Postgres expires_at.
	probe := *l2
	if err := p2.RenewManagerWriterLease(ctx, &probe, 5*time.Second); err != nil {
		t.Fatalf("probation RenewManagerWriterLease(5s): %v", err)
	}
	if rem := time.Until(probe.ExpiresAt); rem < 20*time.Second {
		t.Fatalf("probation RenewManagerWriterLease(5s) shrank Postgres expires_at: remaining=%s, want >= 20s", rem)
	}

	// After Confirm clears probation, normal renewals use the requested TTL normally.
	if err := p2.ConfirmManagerWriterLease(ctx, l2, nil); err != nil {
		t.Fatalf("ConfirmManagerWriterLease: %v", err)
	}
	confirmed := *l2
	if err := p2.RenewManagerWriterLease(ctx, &confirmed, 5*time.Second); err != nil {
		t.Fatalf("post-confirm RenewManagerWriterLease(5s): %v", err)
	}
	if rem := time.Until(confirmed.ExpiresAt); rem <= 0 || rem > 10*time.Second {
		t.Fatalf("post-confirm RenewManagerWriterLease(5s) remaining=%s, want within (0, 10s]", rem)
	}
}
