package db

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPreparedApprovalsAtMostOnceClaimAndLifecycle(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, migratedDatabase(t, ManagerSet), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)

	created := time.Now().UTC().Truncate(time.Microsecond)
	expires := created.Add(24 * time.Hour)
	envelope := []byte(`{"version":1,"family":"extmgr.connector","tool_name":"mail_send","canonical_args":{"subject":"Hi"}}`)

	if err := d.SavePreparedApproval(ctx, "ix_claim_once", created, expires, "extmgr.connector", "mail_send", "mac", "s1", "tok-1", envelope); err != nil {
		t.Fatalf("SavePreparedApproval: %v", err)
	}

	// Concurrent claims must allow at most one winner.
	var winners atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			claimed, _, err := d.ClaimPreparedApprovalExecution(ctx, "ix_claim_once", created, created.Add(time.Minute))
			if err != nil {
				t.Errorf("ClaimPreparedApprovalExecution: %v", err)
				return
			}
			if claimed {
				winners.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := winners.Load(); got != 1 {
		t.Fatalf("concurrent claim winners = %d, want 1", got)
	}

	// Executing row shows up in startup interrupted-execution scan.
	var executingIDs []string
	if err := d.ScanPreparedApprovalsByState(ctx, PreparedApprovalExecuting, func(id string, _, _ time.Time, _ []byte) error {
		executingIDs = append(executingIDs, id)
		return nil
	}); err != nil {
		t.Fatalf("ScanPreparedApprovalsByState: %v", err)
	}
	if len(executingIDs) != 1 || executingIDs[0] != "ix_claim_once" {
		t.Fatalf("executing scan = %v, want [ix_claim_once]", executingIDs)
	}

	// Second claim sees executing and fails closed.
	claimed, state, err := d.ClaimPreparedApprovalExecution(ctx, "ix_claim_once", created, created.Add(2*time.Minute))
	if err != nil || claimed || state != PreparedApprovalExecuting {
		t.Fatalf("second claim = (claimed=%v, state=%q, err=%v), want (false, executing, nil)", claimed, state, err)
	}

	// Transition to failed (uncertain) is terminal; subsequent finishes do not overwrite it.
	if err := d.FinishPreparedApproval(ctx, "ix_claim_once", created, PreparedApprovalFailed); err != nil {
		t.Fatalf("FinishPreparedApproval(failed): %v", err)
	}
	if err := d.FinishPreparedApproval(ctx, "ix_claim_once", created, PreparedApprovalCompleted); err != nil {
		t.Fatalf("FinishPreparedApproval(completed): %v", err)
	}
	gotState, _, _, _, found, err := d.GetPreparedApproval(ctx, "ix_claim_once")
	if err != nil || !found || gotState != PreparedApprovalFailed {
		t.Fatalf("state after terminal finish = (%q, found=%v, err=%v), want failed", gotState, found, err)
	}

	// Expired pending row cannot be claimed (expiry evaluated against Postgres clock_timestamp()).
	expCreated := created.Add(-2 * time.Minute)
	expDeadline := created.Add(-time.Minute)
	if err := d.SavePreparedApproval(ctx, "ix_expired", expCreated, expDeadline, "assistant.setting", "persona_settings", "mac", "s1", "tok-2", envelope); err != nil {
		t.Fatalf("SavePreparedApproval(expired): %v", err)
	}
	claimed, state, err = d.ClaimPreparedApprovalExecution(ctx, "ix_expired", expCreated, created)
	if err != nil || claimed || state != PreparedApprovalPending {
		t.Fatalf("expired claim = (claimed=%v, state=%q, err=%v), want (false, pending, nil)", claimed, state, err)
	}

	// Expiry extension persists updated deadline (anchored to Postgres clock_timestamp()) and envelope.
	newDeadline := expCreated.Add(24 * time.Hour)
	if err := d.UpdatePreparedApprovalExpiry(ctx, "ix_expired", expCreated, newDeadline, envelope); err != nil {
		t.Fatalf("UpdatePreparedApprovalExpiry: %v", err)
	}
	_, _, gotExpires, _, found, err := d.GetPreparedApproval(ctx, "ix_expired")
	if err != nil || !found || gotExpires.Sub(newDeadline).Abs() > 5*time.Second {
		t.Fatalf("updated expires = (%v, found=%v, err=%v), want within 5s of %v", gotExpires, found, err, newDeadline)
	}
	if lc, ok, err := d.GetPreparedApprovalLifecycle(ctx, "ix_expired"); err != nil || !ok || !lc.ExpiresAt.After(lc.DBNow) {
		t.Fatalf("extended row not unexpired on Postgres clock: lc=%+v ok=%v err=%v", lc, ok, err)
	}
}

func TestPreparedApprovalsComposingPromoteWithdrawCASAndCoalescing(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, migratedDatabase(t, ManagerSet), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)

	now := time.Now().UTC().Truncate(time.Microsecond)
	expires := now.Add(24 * time.Hour)

	// 1. Reserve composing -> Promote preserves pre-compose draft_payload_hash and tracking fields.
	rec1 := PreparedApprovalLifecycle{
		InteractionID:    "ix_compose_promote",
		CreatedAt:        now,
		ExpiresAt:        expires,
		Family:           "assistant.message_send",
		ToolName:         "message_send",
		MachineID:        "mac",
		SessionID:        "seg1",
		LogicalMachine:   "mac",
		LogicalSession:   "conv1",
		TargetKey:        `["larkcli","oc_group","",false,""]`,
		DraftPayloadHash: "hash-pre-compose-1",
		OutboundEventID:  "obe_0123456789abcdef0123456789abcdef",
		SendID:           "outbound:k1",
		IdempotencyToken: "outbound:k1:ix_compose_promote",
	}
	if err := d.ReservePreparedApprovalComposing(ctx, rec1); err != nil {
		t.Fatalf("ReservePreparedApprovalComposing: %v", err)
	}
	promotedEnv := []byte(`{"version":1,"family":"assistant.message_send","tool_name":"message_send","meta":{"draft_payload_hash":"hash-after-compose"}}`)
	promoted, state, err := d.PromotePreparedApprovalFromComposing(ctx, rec1.InteractionID, now, expires.Add(time.Hour), promotedEnv)
	if err != nil || !promoted || state != PreparedApprovalPending {
		t.Fatalf("PromotePreparedApprovalFromComposing = (promoted=%v, state=%q, err=%v), want (true, pending, nil)", promoted, state, err)
	}
	got, found, err := d.GetPreparedApprovalLifecycle(ctx, rec1.InteractionID)
	if err != nil || !found {
		t.Fatalf("GetPreparedApprovalLifecycle = (%+v, found=%v, err=%v)", got, found, err)
	}
	if got.State != PreparedApprovalPending || got.DraftPayloadHash != "hash-pre-compose-1" || got.LogicalSession != "conv1" || got.OutboundEventID != rec1.OutboundEventID {
		t.Fatalf("promoted row lost pre-compose tracking fields: %+v", got)
	}

	// 2. Composing anti-resurrection: withdraw composing row blocks late promotion and FinishPreparedApproval.
	rec2 := rec1
	rec2.InteractionID = "ix_compose_withdraw"
	rec2.CreatedAt = now.Add(time.Second)
	rec2.DraftPayloadHash = "hash-pre-compose-2"
	rec2.SendID = "outbound:k2"
	rec2.IdempotencyToken = "outbound:k2:ix_compose_withdraw"
	if err := d.ReservePreparedApprovalComposing(ctx, rec2); err != nil {
		t.Fatalf("ReservePreparedApprovalComposing(2): %v", err)
	}
	won, wRow, found, err := d.WithdrawPreparedApproval(ctx, rec2.InteractionID, "superseded before publish", now.Add(2*time.Second))
	if err != nil || !won || !found || wRow.State != PreparedApprovalWithdrawn || wRow.WithdrawReason != "superseded before publish" {
		t.Fatalf("WithdrawPreparedApproval(composing) = (won=%v, found=%v, state=%q, reason=%q, err=%v)", won, found, wRow.State, wRow.WithdrawReason, err)
	}
	promoted, state, err = d.PromotePreparedApprovalFromComposing(ctx, rec2.InteractionID, rec2.CreatedAt, expires, promotedEnv)
	if err != nil || promoted || state != PreparedApprovalWithdrawn {
		t.Fatalf("late promote after withdraw = (promoted=%v, state=%q, err=%v), want (false, withdrawn, nil)", promoted, state, err)
	}
	if err := d.FinishPreparedApproval(ctx, rec2.InteractionID, rec2.CreatedAt, PreparedApprovalCancelled); err != nil {
		t.Fatalf("FinishPreparedApproval on withdrawn: %v", err)
	}
	got2, found, err := d.GetPreparedApprovalLifecycle(ctx, rec2.InteractionID)
	if err != nil || !found || got2.State != PreparedApprovalWithdrawn || got2.WithdrawReason != "superseded before publish" {
		t.Fatalf("withdrawn row mutated by FinishPreparedApproval: %+v", got2)
	}

	// Idempotent repeat withdraw returns won=false with original state & reason.
	won2, wRow2, found2, err := d.WithdrawPreparedApproval(ctx, rec2.InteractionID, "second reason", now.Add(3*time.Second))
	if err != nil || won2 || !found2 || wRow2.State != PreparedApprovalWithdrawn || wRow2.WithdrawReason != "superseded before publish" {
		t.Fatalf("repeat WithdrawPreparedApproval = (won=%v, found=%v, state=%q, reason=%q, err=%v)", won2, found2, wRow2.State, wRow2.WithdrawReason, err)
	}

	// 3. Concurrent Withdraw vs Claim on the same pending row: strictly at most one winner across 20 races.
	for i := range 20 {
		id := "ix_race_" + string(rune('a'+i))
		raceCreated := now.Add(time.Duration(10+i) * time.Second)
		if err := d.SavePreparedApprovalTracked(ctx, PreparedApprovalLifecycle{
			InteractionID:    id,
			CreatedAt:        raceCreated,
			ExpiresAt:        raceCreated.Add(time.Hour),
			Family:           "assistant.message_send",
			ToolName:         "message_send",
			MachineID:        "mac",
			SessionID:        "conv1",
			LogicalMachine:   "mac",
			LogicalSession:   "conv1",
			TargetKey:        rec1.TargetKey,
			DraftPayloadHash: "hash-race-" + id,
			SendID:           "outbound:race:" + id,
			IdempotencyToken: "outbound:race:" + id + ":" + id,
			Envelope:         promotedEnv,
		}); err != nil {
			t.Fatalf("SavePreparedApprovalTracked(%s): %v", id, err)
		}
		var claimWon, withdrawWon atomic.Int32
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			ok, _, err := d.ClaimPreparedApprovalExecution(ctx, id, raceCreated, raceCreated.Add(time.Minute))
			if err != nil {
				t.Errorf("Claim(%s): %v", id, err)
			}
			if ok {
				claimWon.Add(1)
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			ok, _, _, err := d.WithdrawPreparedApproval(ctx, id, "obsolete", raceCreated.Add(time.Minute))
			if err != nil {
				t.Errorf("Withdraw(%s): %v", id, err)
			}
			if ok {
				withdrawWon.Add(1)
			}
		}()
		close(start)
		wg.Wait()
		if total := claimWon.Load() + withdrawWon.Load(); total != 1 {
			t.Fatalf("race %s: claimWon=%d withdrawWon=%d, want sum==1", id, claimWon.Load(), withdrawWon.Load())
		}
	}

	// 4. Expired pending row cannot be withdrawn (expiry evaluated against Postgres clock_timestamp()).
	expRec := rec1
	expRec.InteractionID = "ix_exp_withdraw"
	expRec.CreatedAt = now.Add(-2 * time.Minute)
	expRec.ExpiresAt = now.Add(-time.Minute)
	expRec.DraftPayloadHash = "hash-exp"
	expRec.SendID = "outbound:exp"
	expRec.IdempotencyToken = "outbound:exp:ix_exp_withdraw"
	expRec.Envelope = promotedEnv
	if err := d.SavePreparedApprovalTracked(ctx, expRec); err != nil {
		t.Fatalf("SavePreparedApprovalTracked(exp): %v", err)
	}
	wonExp, expRow, foundExp, err := d.WithdrawPreparedApproval(ctx, expRec.InteractionID, "too late", now)
	if err != nil || wonExp || !foundExp || expRow.State != PreparedApprovalPending {
		t.Fatalf("WithdrawPreparedApproval(expired) = (won=%v, found=%v, state=%q, err=%v)", wonExp, foundExp, expRow.State, err)
	}

	// 5. FindActiveMessageSendByOrigin & ListActiveMessageSendApprovalsForOrigin: same-origin active only, with alias parity.
	checkNow := now.Add(5 * time.Second)
	bySend, byHash, err := d.FindActiveMessageSendByOrigin(ctx, []string{"mac-alias", "mac"}, "conv1", rec1.TargetKey, "hash-pre-compose-1", "outbound:k1", checkNow)
	if err != nil || bySend == nil || bySend.InteractionID != rec1.InteractionID || byHash == nil || byHash.InteractionID != rec1.InteractionID {
		t.Fatalf("FindActiveMessageSendByOrigin(same origin) = (bySend=%+v, byHash=%+v, err=%v)", bySend, byHash, err)
	}
	// New idempotency key with same hash still coalesces via byHash.
	bySendNew, byHashNew, err := d.FindActiveMessageSendByOrigin(ctx, []string{"mac"}, "conv1", rec1.TargetKey, "hash-pre-compose-1", "outbound:new-key", checkNow)
	if err != nil || bySendNew != nil || byHashNew == nil || byHashNew.InteractionID != rec1.InteractionID {
		t.Fatalf("FindActiveMessageSendByOrigin(new key same hash) = (bySend=%+v, byHash=%+v, err=%v)", bySendNew, byHashNew, err)
	}
	// Cross-origin never matches.
	bySendOther, byHashOther, err := d.FindActiveMessageSendByOrigin(ctx, []string{"mac"}, "conv2", rec1.TargetKey, "hash-pre-compose-1", "outbound:k1", checkNow)
	if err != nil || bySendOther != nil || byHashOther != nil {
		t.Fatalf("FindActiveMessageSendByOrigin(cross origin) = (bySend=%+v, byHash=%+v, err=%v)", bySendOther, byHashOther, err)
	}
	// Withdrawn row never matches byHash, and SavePreparedApprovalTracked with newer created_at CANNOT resurrect it (P1-5).
	_, byHashWithdrawn, err := d.FindActiveMessageSendByOrigin(ctx, []string{"mac"}, "conv1", rec2.TargetKey, "hash-pre-compose-2", "outbound:k2-retry", checkNow)
	if err != nil || byHashWithdrawn != nil {
		t.Fatalf("FindActiveMessageSendByOrigin(withdrawn hash) = (%+v, err=%v), want nil", byHashWithdrawn, err)
	}
	resurrect := rec2
	resurrect.CreatedAt = rec2.CreatedAt.Add(time.Minute)
	resurrect.ExpiresAt = resurrect.CreatedAt.Add(time.Hour)
	resurrect.Envelope = promotedEnv
	if err := d.SavePreparedApprovalTracked(ctx, resurrect); err == nil {
		t.Fatal("SavePreparedApprovalTracked resurrected a withdrawn row with newer created_at")
	}
	if rowAfter, found, err := d.GetPreparedApprovalLifecycle(ctx, rec2.InteractionID); err != nil || !found || rowAfter.State != PreparedApprovalWithdrawn {
		t.Fatalf("withdrawn row mutated after SavePreparedApprovalTracked: found=%v state=%q err=%v", found, rowAfter.State, err)
	}
	// CancelComposingPreparedApproval cancels composing rows ONLY and never touches an already-promoted pending row (P1-4).
	if cancelled, err := d.CancelComposingPreparedApproval(ctx, rec1.InteractionID, rec1.CreatedAt); err != nil || cancelled {
		t.Fatalf("CancelComposingPreparedApproval(pending rec1) = (%v, %v), want (false, nil)", cancelled, err)
	}
	compOnly := rec1
	compOnly.InteractionID = "ix_comp_cancel_only"
	compOnly.CreatedAt = now.Add(3 * time.Minute)
	compOnly.ExpiresAt = compOnly.CreatedAt.Add(time.Hour)
	compOnly.DraftPayloadHash = "hash-comp-cancel"
	compOnly.SendID = "outbound:comp-cancel"
	compOnly.IdempotencyToken = "outbound:comp-cancel:ix_comp_cancel_only"
	if err := d.ReservePreparedApprovalComposing(ctx, compOnly); err != nil {
		t.Fatalf("ReservePreparedApprovalComposing(compOnly): %v", err)
	}
	if cancelled, err := d.CancelComposingPreparedApproval(ctx, compOnly.InteractionID, compOnly.CreatedAt); err != nil || !cancelled {
		t.Fatalf("CancelComposingPreparedApproval(composing) = (%v, %v), want (true, nil)", cancelled, err)
	}
	// Completed row never matches byHash, AND a newer expired pending row under the same send_id does NOT shadow completed (P2-5).
	if claimed, _, err := d.ClaimPreparedApprovalExecution(ctx, rec1.InteractionID, rec1.CreatedAt, checkNow); err != nil || !claimed {
		t.Fatalf("Claim(rec1) = (%v, %v)", claimed, err)
	}
	if err := d.FinishPreparedApproval(ctx, rec1.InteractionID, rec1.CreatedAt, PreparedApprovalCompleted); err != nil {
		t.Fatalf("Finish(rec1 completed): %v", err)
	}
	expiredShadow := expRec
	expiredShadow.InteractionID = "ix_exp_shadow_k1"
	expiredShadow.CreatedAt = rec1.CreatedAt.Add(2 * time.Minute)
	expiredShadow.ExpiresAt = now.Add(-time.Minute)
	expiredShadow.SendID = "outbound:k1"
	expiredShadow.IdempotencyToken = "outbound:k1:ix_exp_shadow_k1"
	if err := d.SavePreparedApprovalTracked(ctx, expiredShadow); err != nil {
		t.Fatalf("SavePreparedApprovalTracked(expiredShadow): %v", err)
	}
	bySendDone, byHashDone, err := d.FindActiveMessageSendByOrigin(ctx, []string{"mac"}, "conv1", rec1.TargetKey, "hash-pre-compose-1", "outbound:k1", now)
	if err != nil || bySendDone == nil || bySendDone.InteractionID != rec1.InteractionID || bySendDone.State != PreparedApprovalCompleted || byHashDone != nil {
		t.Fatalf("FindActiveMessageSendByOrigin(completed vs expired shadow) = (bySend=%+v, byHash=%+v, err=%v)", bySendDone, byHashDone, err)
	}
	// ListActiveMessageSendApprovalsForOrigin excludes expired, withdrawn, and completed rows.
	activeList, err := d.ListActiveMessageSendApprovalsForOrigin(ctx, []string{"mac-alias", "mac"}, "conv1", now, 5)
	if err != nil {
		t.Fatalf("ListActiveMessageSendApprovalsForOrigin: %v", err)
	}
	for _, row := range activeList {
		if row.InteractionID == rec1.InteractionID || row.InteractionID == rec2.InteractionID || row.InteractionID == expRec.InteractionID {
			t.Fatalf("ListActiveMessageSendApprovalsForOrigin returned inactive row %s (%s)", row.InteractionID, row.State)
		}
	}
	// Empty origin returns nil safely.
	if list, err := d.ListActiveMessageSendApprovalsForOrigin(ctx, nil, "conv1", checkNow, 5); err != nil || len(list) != 0 {
		t.Fatalf("empty origin list = (%+v, %v), want empty", list, err)
	}

	// 6. Concurrent ReservePreparedApprovalComposingChecked on real Postgres (pg_advisory_xact_lock): strictly 1 winner! (P1-6)
	const concN = 10
	concStart := make(chan struct{})
	var concWG sync.WaitGroup
	var wonCount atomic.Int32
	winnerIDs := make(chan string, concN)
	seenCoalesced := make(chan string, concN)
	concNow := now.Add(10 * time.Minute)
	for i := range concN {
		concWG.Add(1)
		go func(idx int) {
			defer concWG.Done()
			<-concStart
			id := fmt.Sprintf("ix_conc_d2_%02d", idx)
			_, byH, reserved, rErr := d.ReservePreparedApprovalComposingChecked(ctx, PreparedApprovalLifecycle{
				InteractionID:    id,
				CreatedAt:        concNow,
				ExpiresAt:        concNow.Add(time.Hour),
				Family:           "assistant.message_send",
				ToolName:         "message_send",
				MachineID:        "mac",
				SessionID:        "conv-conc",
				LogicalMachine:   "mac",
				LogicalSession:   "conv-conc",
				TargetKey:        `["larkcli","oc_group_conc","",false,""]`,
				DraftPayloadHash: "hash-conc-same",
				SendID:           fmt.Sprintf("outbound:conc:%02d", idx),
				IdempotencyToken: fmt.Sprintf("outbound:conc:%02d:%s", idx, id),
			}, []string{"mac"}, "", concNow)
			if rErr != nil {
				t.Errorf("ReservePreparedApprovalComposingChecked(%s): %v", id, rErr)
				return
			}
			if reserved {
				wonCount.Add(1)
				winnerIDs <- id
			} else if byH != nil {
				seenCoalesced <- byH.InteractionID
			} else {
				t.Errorf("ReservePreparedApprovalComposingChecked(%s): not reserved and nil byHash", id)
			}
		}(i)
	}
	close(concStart)
	concWG.Wait()
	close(winnerIDs)
	close(seenCoalesced)
	if wonCount.Load() != 1 {
		t.Fatalf("concurrent ReservePreparedApprovalComposingChecked winners = %d, want 1", wonCount.Load())
	}
	winID := <-winnerIDs
	coalescedCount := 0
	for cid := range seenCoalesced {
		if cid != winID {
			t.Fatalf("coalesced ID = %q, want winner %q", cid, winID)
		}
		coalescedCount++
	}
	if coalescedCount != concN-1 {
		t.Fatalf("coalesced count = %d, want %d", coalescedCount, concN-1)
	}
}

func TestPreparedApprovalsUsesPostgresClockTimestampUnderSkewedGoClock(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, migratedDatabase(t, ManagerSet), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)

	now := time.Now().UTC().Truncate(time.Microsecond)
	fastGoClock := now.Add(10 * time.Minute)  // simulates manager host +10m ahead of Postgres
	slowGoClock := now.Add(-10 * time.Minute) // simulates manager host -10m behind Postgres
	env := []byte(`{"version":1,"family":"assistant.message_send","tool_name":"message_send"}`)

	// 1. Live row (expires in +5m) must stay active/claimable/withdrawable even when Go clock is +10m fast.
	liveA := PreparedApprovalLifecycle{
		InteractionID:    "ix_skew_live_claim",
		CreatedAt:        now,
		ExpiresAt:        now.Add(5 * time.Minute),
		Family:           "assistant.message_send",
		ToolName:         "message_send",
		MachineID:        "mac",
		SessionID:        "conv-skew-live",
		LogicalMachine:   "mac",
		LogicalSession:   "conv-skew-live",
		TargetKey:        `["larkcli","oc_skew_live","",false,""]`,
		DraftPayloadHash: "hash-skew-live",
		SendID:           "outbound:skew-live",
		IdempotencyToken: "outbound:skew-live:ix_skew_live_claim",
		Envelope:         env,
	}
	if err := d.SavePreparedApprovalTracked(ctx, liveA); err != nil {
		t.Fatalf("SavePreparedApprovalTracked(liveA): %v", err)
	}
	if _, byHash, err := d.FindActiveMessageSendByOrigin(ctx, []string{"mac"}, liveA.LogicalSession, liveA.TargetKey, liveA.DraftPayloadHash, "outbound:other", fastGoClock); err != nil || byHash == nil || byHash.InteractionID != liveA.InteractionID || byHash.DBNow.IsZero() || !byHash.ExpiresAt.After(byHash.DBNow) {
		t.Fatalf("FindActiveMessageSendByOrigin(+10m skewed Go clock) = (byHash=%+v, err=%v)", byHash, err)
	}
	if active, err := d.ListActiveMessageSendApprovalsForOrigin(ctx, []string{"mac"}, liveA.LogicalSession, fastGoClock, 10); err != nil || len(active) != 1 || active[0].InteractionID != liveA.InteractionID || active[0].DBNow.IsZero() {
		t.Fatalf("ListActiveMessageSendApprovalsForOrigin(+10m skewed Go clock) = (%+v, err=%v)", active, err)
	}
	dupLive := liveA
	dupLive.InteractionID = "ix_skew_live_dup"
	dupLive.SendID = "outbound:skew-live-2"
	dupLive.IdempotencyToken = "outbound:skew-live-2:ix_skew_live_dup"
	if _, byHash, reserved, err := d.ReservePreparedApprovalComposingChecked(ctx, dupLive, []string{"mac"}, "", fastGoClock); err != nil || reserved || byHash == nil || byHash.InteractionID != liveA.InteractionID || byHash.DBNow.IsZero() || !byHash.ExpiresAt.After(byHash.DBNow) {
		t.Fatalf("ReservePreparedApprovalComposingChecked(+10m skewed Go clock) = (reserved=%v, byHash=%+v, err=%v)", reserved, byHash, err)
	}
	if got, found, err := d.GetPreparedApprovalLifecycle(ctx, liveA.InteractionID); err != nil || !found || got.DBNow.IsZero() || !got.ExpiresAt.After(got.DBNow) {
		t.Fatalf("GetPreparedApprovalLifecycle(liveA) = (found=%v, dbNow=%v, err=%v)", found, got.DBNow, err)
	}
	if claimed, state, err := d.ClaimPreparedApprovalExecution(ctx, liveA.InteractionID, liveA.CreatedAt, fastGoClock); err != nil || !claimed || state != PreparedApprovalExecuting {
		t.Fatalf("ClaimPreparedApprovalExecution(+10m skewed Go clock) = (claimed=%v, state=%q, err=%v)", claimed, state, err)
	}

	liveWithdraw := liveA
	liveWithdraw.InteractionID = "ix_skew_live_withdraw"
	liveWithdraw.SendID = "outbound:skew-live-withdraw"
	liveWithdraw.IdempotencyToken = "outbound:skew-live-withdraw:ix_skew_live_withdraw"
	if err := d.SavePreparedApprovalTracked(ctx, liveWithdraw); err != nil {
		t.Fatalf("SavePreparedApprovalTracked(liveWithdraw): %v", err)
	}
	if won, row, found, err := d.WithdrawPreparedApproval(ctx, liveWithdraw.InteractionID, "superseded", fastGoClock); err != nil || !won || !found || row.State != PreparedApprovalWithdrawn {
		t.Fatalf("WithdrawPreparedApproval(+10m skewed Go clock) = (won=%v, found=%v, state=%q, err=%v)", won, found, row.State, err)
	}

	// 2. Truly expired row (expired -5m ago) must be rejected even when Go clock is -10m slow.
	expired := PreparedApprovalLifecycle{
		InteractionID:    "ix_skew_expired",
		CreatedAt:        now.Add(-10 * time.Minute),
		ExpiresAt:        now.Add(-5 * time.Minute),
		Family:           "assistant.message_send",
		ToolName:         "message_send",
		MachineID:        "mac",
		SessionID:        "conv-skew-exp",
		LogicalMachine:   "mac",
		LogicalSession:   "conv-skew-exp",
		TargetKey:        `["larkcli","oc_skew_exp","",false,""]`,
		DraftPayloadHash: "hash-skew-exp",
		SendID:           "outbound:skew-exp",
		IdempotencyToken: "outbound:skew-exp:ix_skew_expired",
		Envelope:         env,
	}
	if err := d.SavePreparedApprovalTracked(ctx, expired); err != nil {
		t.Fatalf("SavePreparedApprovalTracked(expired): %v", err)
	}
	if claimed, state, err := d.ClaimPreparedApprovalExecution(ctx, expired.InteractionID, expired.CreatedAt, slowGoClock); err != nil || claimed || state != PreparedApprovalPending {
		t.Fatalf("ClaimPreparedApprovalExecution(-10m skewed Go clock) = (claimed=%v, state=%q, err=%v), want false", claimed, state, err)
	}
	if won, row, found, err := d.WithdrawPreparedApproval(ctx, expired.InteractionID, "too late", slowGoClock); err != nil || won || !found || row.State != PreparedApprovalPending || row.DBNow.IsZero() || row.ExpiresAt.After(row.DBNow) {
		t.Fatalf("WithdrawPreparedApproval(-10m skewed Go clock) = (won=%v, found=%v, state=%q, dbNow=%v, err=%v), want false with expired DBNow", won, found, row.State, row.DBNow, err)
	}
	if _, byHash, err := d.FindActiveMessageSendByOrigin(ctx, []string{"mac"}, expired.LogicalSession, expired.TargetKey, expired.DraftPayloadHash, "outbound:other", slowGoClock); err != nil || byHash != nil {
		t.Fatalf("FindActiveMessageSendByOrigin(-10m skewed Go clock) = (byHash=%+v, err=%v), want nil", byHash, err)
	}
	if active, err := d.ListActiveMessageSendApprovalsForOrigin(ctx, []string{"mac"}, expired.LogicalSession, slowGoClock, 10); err != nil || len(active) != 0 {
		t.Fatalf("ListActiveMessageSendApprovalsForOrigin(-10m skewed Go clock) = (%+v, err=%v), want empty", active, err)
	}
	freshAfterExp := expired
	freshAfterExp.InteractionID = "ix_skew_after_exp"
	freshAfterExp.CreatedAt = now
	freshAfterExp.ExpiresAt = now.Add(5 * time.Minute)
	freshAfterExp.SendID = "outbound:skew-exp-fresh"
	freshAfterExp.IdempotencyToken = "outbound:skew-exp-fresh:ix_skew_after_exp"
	if _, _, reserved, err := d.ReservePreparedApprovalComposingChecked(ctx, freshAfterExp, []string{"mac"}, "", slowGoClock); err != nil || !reserved {
		t.Fatalf("ReservePreparedApprovalComposingChecked(-10m skewed Go clock after expired) = (reserved=%v, err=%v), want true", reserved, err)
	}
}

func TestPreparedApprovalsSinglePostgresClockUnder20mManagerSkew(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, migratedDatabase(t, ManagerSet), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)

	env := []byte(`{"version":1,"family":"assistant.message_send","tool_name":"message_send"}`)
	assertTTLApprox := func(t *testing.T, id string, want time.Duration) PreparedApprovalLifecycle {
		t.Helper()
		got, found, err := d.GetPreparedApprovalLifecycle(ctx, id)
		if err != nil || !found || got.DBNow.IsZero() {
			t.Fatalf("GetPreparedApprovalLifecycle(%s) = (found=%v, dbNow=%v, err=%v)", id, found, got.DBNow, err)
		}
		rem := got.ExpiresAt.Sub(got.DBNow)
		if diff := (rem - want).Abs(); diff > 10*time.Second {
			t.Fatalf("%s Postgres TTL = %v (expires_at=%v db_now=%v), want ~%v", id, rem, got.ExpiresAt, got.DBNow, want)
		}
		return got
	}

	// Manager Go clock lags Postgres by 20 minutes: a newly created 15-minute card has a Go-clock
	// expiresAt that is 5 minutes IN THE PAST relative to Postgres wall clock, yet Postgres must
	// anchor expires_at to clock_timestamp() + 15m across every write path.
	t.Run("manager-lagging-20m", func(t *testing.T) {
		d.nowFn = func() time.Time { return time.Now().Add(-20 * time.Minute) }
		t.Cleanup(func() { d.nowFn = nil })

		skewedGoNow := d.nowFn().UTC().Truncate(time.Microsecond)
		ttl15m := 15 * time.Minute
		expires15m := skewedGoNow.Add(ttl15m)

		// 1. SavePreparedApproval: ~15m ahead of PG clock_timestamp() and immediately claimable.
		if err := d.SavePreparedApproval(ctx, "ix_skew20_save", skewedGoNow, expires15m, "extmgr.connector", "mail_send", "mac", "s1", "tok-skew20-save", env); err != nil {
			t.Fatalf("SavePreparedApproval: %v", err)
		}
		assertTTLApprox(t, "ix_skew20_save", ttl15m)
		if claimed, state, err := d.ClaimPreparedApprovalExecution(ctx, "ix_skew20_save", skewedGoNow, skewedGoNow); err != nil || !claimed || state != PreparedApprovalExecuting {
			t.Fatalf("ClaimPreparedApprovalExecution(SavePreparedApproval, -20m skew) = (%v, %q, %v)", claimed, state, err)
		}

		// 2. SavePreparedApprovalTracked: visible to active queries and withdrawable.
		tracked := PreparedApprovalLifecycle{
			InteractionID:    "ix_skew20_tracked",
			CreatedAt:        skewedGoNow,
			ExpiresAt:        expires15m,
			Family:           "assistant.message_send",
			ToolName:         "message_send",
			MachineID:        "mac",
			SessionID:        "conv-skew20-tracked",
			LogicalMachine:   "mac",
			LogicalSession:   "conv-skew20-tracked",
			TargetKey:        `["larkcli","oc_skew20_tracked","",false,""]`,
			DraftPayloadHash: "hash-skew20-tracked",
			SendID:           "outbound:skew20-tracked",
			IdempotencyToken: "outbound:skew20-tracked:ix_skew20_tracked",
			Envelope:         env,
		}
		if err := d.SavePreparedApprovalTracked(ctx, tracked); err != nil {
			t.Fatalf("SavePreparedApprovalTracked: %v", err)
		}
		assertTTLApprox(t, tracked.InteractionID, ttl15m)
		if bySend, byHash, err := d.FindActiveMessageSendByOrigin(ctx, []string{"mac"}, tracked.LogicalSession, tracked.TargetKey, tracked.DraftPayloadHash, tracked.SendID, skewedGoNow); err != nil || bySend == nil || byHash == nil || byHash.InteractionID != tracked.InteractionID {
			t.Fatalf("FindActiveMessageSendByOrigin(-20m skew) = (bySend=%+v, byHash=%+v, err=%v)", bySend, byHash, err)
		}
		if active, err := d.ListActiveMessageSendApprovalsForOrigin(ctx, []string{"mac"}, tracked.LogicalSession, skewedGoNow, 10); err != nil || len(active) != 1 || active[0].InteractionID != tracked.InteractionID {
			t.Fatalf("ListActiveMessageSendApprovalsForOrigin(-20m skew) = (%+v, err=%v)", active, err)
		}
		if won, row, found, err := d.WithdrawPreparedApproval(ctx, tracked.InteractionID, "superseded", skewedGoNow); err != nil || !won || !found || row.State != PreparedApprovalWithdrawn {
			t.Fatalf("WithdrawPreparedApproval(-20m skew) = (won=%v, found=%v, state=%q, err=%v)", won, found, row.State, err)
		}

		// 3. ReservePreparedApprovalComposingChecked -> PromotePreparedApprovalFromComposing:
		// composing reservation and promoted pending row both stay ~15m ahead of PG clock_timestamp().
		compRec := PreparedApprovalLifecycle{
			InteractionID:    "ix_skew20_compose",
			CreatedAt:        skewedGoNow,
			ExpiresAt:        expires15m,
			Family:           "assistant.message_send",
			ToolName:         "message_send",
			MachineID:        "mac",
			SessionID:        "conv-skew20-comp",
			LogicalMachine:   "mac",
			LogicalSession:   "conv-skew20-comp",
			TargetKey:        `["larkcli","oc_skew20_comp","",false,""]`,
			DraftPayloadHash: "hash-skew20-comp",
			SendID:           "outbound:skew20-comp",
			IdempotencyToken: "outbound:skew20-comp:ix_skew20_compose",
		}
		if _, _, reserved, err := d.ReservePreparedApprovalComposingChecked(ctx, compRec, []string{"mac"}, "", skewedGoNow); err != nil || !reserved {
			t.Fatalf("ReservePreparedApprovalComposingChecked(-20m skew) = (reserved=%v, err=%v)", reserved, err)
		}
		assertTTLApprox(t, compRec.InteractionID, ttl15m)
		promoted, state, err := d.PromotePreparedApprovalFromComposing(ctx, compRec.InteractionID, compRec.CreatedAt, expires15m, env)
		if err != nil || !promoted || state != PreparedApprovalPending {
			t.Fatalf("PromotePreparedApprovalFromComposing(-20m skew) = (%v, %q, %v)", promoted, state, err)
		}
		assertTTLApprox(t, compRec.InteractionID, ttl15m)
		if _, byHash, err := d.FindActiveMessageSendByOrigin(ctx, []string{"mac"}, compRec.LogicalSession, compRec.TargetKey, compRec.DraftPayloadHash, "outbound:other", skewedGoNow); err != nil || byHash == nil || byHash.InteractionID != compRec.InteractionID {
			t.Fatalf("FindActiveMessageSendByOrigin(promoted -20m skew) = (byHash=%+v, err=%v)", byHash, err)
		}
		if active, err := d.ListActiveMessageSendApprovalsForOrigin(ctx, []string{"mac"}, compRec.LogicalSession, skewedGoNow, 10); err != nil || len(active) != 1 || active[0].InteractionID != compRec.InteractionID {
			t.Fatalf("ListActiveMessageSendApprovalsForOrigin(promoted -20m skew) = (%+v, err=%v)", active, err)
		}
		if claimed, state, err := d.ClaimPreparedApprovalExecution(ctx, compRec.InteractionID, compRec.CreatedAt, skewedGoNow); err != nil || !claimed || state != PreparedApprovalExecuting {
			t.Fatalf("ClaimPreparedApprovalExecution(promoted -20m skew) = (%v, %q, %v)", claimed, state, err)
		}

		// 4. Past-relative-to-Go-clock expiry (-1s) stores expired in Postgres (all active queries/claims/withdrawals reject),
		// and UpdatePreparedApprovalExpiry(skewedGoNow + 15m) re-anchors it to PG clock_timestamp() + 15m.
		expRec := PreparedApprovalLifecycle{
			InteractionID:    "ix_skew20_exp_and_extend",
			CreatedAt:        skewedGoNow.Add(-time.Minute),
			ExpiresAt:        skewedGoNow.Add(-time.Second),
			Family:           "assistant.message_send",
			ToolName:         "message_send",
			MachineID:        "mac",
			SessionID:        "conv-skew20-exp",
			LogicalMachine:   "mac",
			LogicalSession:   "conv-skew20-exp",
			TargetKey:        `["larkcli","oc_skew20_exp","",false,""]`,
			DraftPayloadHash: "hash-skew20-exp",
			SendID:           "outbound:skew20-exp",
			IdempotencyToken: "outbound:skew20-exp:ix_skew20_exp_and_extend",
			Envelope:         env,
		}
		if err := d.SavePreparedApprovalTracked(ctx, expRec); err != nil {
			t.Fatalf("SavePreparedApprovalTracked(expired -20m skew): %v", err)
		}
		gotExp := assertTTLApprox(t, expRec.InteractionID, -time.Second)
		if gotExp.ExpiresAt.After(gotExp.DBNow) {
			t.Fatalf("past-Go-clock approval stored unexpired in Postgres: expires_at=%v db_now=%v", gotExp.ExpiresAt, gotExp.DBNow)
		}
		if claimed, state, err := d.ClaimPreparedApprovalExecution(ctx, expRec.InteractionID, expRec.CreatedAt, skewedGoNow); err != nil || claimed || state != PreparedApprovalPending {
			t.Fatalf("Claim(expired -20m skew) = (%v, %q, %v), want (false, pending, nil)", claimed, state, err)
		}
		if won, row, found, err := d.WithdrawPreparedApproval(ctx, expRec.InteractionID, "too late", skewedGoNow); err != nil || won || !found || row.State != PreparedApprovalPending {
			t.Fatalf("Withdraw(expired -20m skew) = (%v, %v, %q, %v), want false", won, found, row.State, err)
		}
		if _, byHash, err := d.FindActiveMessageSendByOrigin(ctx, []string{"mac"}, expRec.LogicalSession, expRec.TargetKey, expRec.DraftPayloadHash, "outbound:other", skewedGoNow); err != nil || byHash != nil {
			t.Fatalf("FindActiveMessageSendByOrigin(expired -20m skew) = (%+v, %v), want nil", byHash, err)
		}
		if active, err := d.ListActiveMessageSendApprovalsForOrigin(ctx, []string{"mac"}, expRec.LogicalSession, skewedGoNow, 10); err != nil || len(active) != 0 {
			t.Fatalf("ListActiveMessageSendApprovalsForOrigin(expired -20m skew) = (%+v, %v), want empty", active, err)
		}

		// Extend via UpdatePreparedApprovalExpiry using the lagging Manager Go clock (+15m).
		if err := d.UpdatePreparedApprovalExpiry(ctx, expRec.InteractionID, expRec.CreatedAt, expires15m, env); err != nil {
			t.Fatalf("UpdatePreparedApprovalExpiry(-20m skew): %v", err)
		}
		assertTTLApprox(t, expRec.InteractionID, ttl15m)
		if _, byHash, err := d.FindActiveMessageSendByOrigin(ctx, []string{"mac"}, expRec.LogicalSession, expRec.TargetKey, expRec.DraftPayloadHash, "outbound:other", skewedGoNow); err != nil || byHash == nil || byHash.InteractionID != expRec.InteractionID {
			t.Fatalf("FindActiveMessageSendByOrigin(extended -20m skew) = (%+v, %v)", byHash, err)
		}
		if active, err := d.ListActiveMessageSendApprovalsForOrigin(ctx, []string{"mac"}, expRec.LogicalSession, skewedGoNow, 10); err != nil || len(active) != 1 || active[0].InteractionID != expRec.InteractionID {
			t.Fatalf("ListActiveMessageSendApprovalsForOrigin(extended -20m skew) = (%+v, %v)", active, err)
		}
		if claimed, state, err := d.ClaimPreparedApprovalExecution(ctx, expRec.InteractionID, expRec.CreatedAt, skewedGoNow); err != nil || !claimed || state != PreparedApprovalExecuting {
			t.Fatalf("Claim(extended -20m skew) = (%v, %q, %v)", claimed, state, err)
		}

		// 5. Standalone ReservePreparedApprovalComposing under -20m skew stores ~15m ahead of PG clock_timestamp().
		standaloneComp := PreparedApprovalLifecycle{
			InteractionID:    "ix_skew20_standalone_comp",
			CreatedAt:        skewedGoNow,
			ExpiresAt:        expires15m,
			Family:           "assistant.message_send",
			ToolName:         "message_send",
			MachineID:        "mac",
			SessionID:        "conv-skew20-standalone",
			LogicalMachine:   "mac",
			LogicalSession:   "conv-skew20-standalone",
			TargetKey:        `["larkcli","oc_skew20_standalone","",false,""]`,
			DraftPayloadHash: "hash-skew20-standalone",
			SendID:           "outbound:skew20-standalone",
			IdempotencyToken: "outbound:skew20-standalone:ix_skew20_standalone_comp",
		}
		if err := d.ReservePreparedApprovalComposing(ctx, standaloneComp); err != nil {
			t.Fatalf("ReservePreparedApprovalComposing(-20m skew): %v", err)
		}
		assertTTLApprox(t, standaloneComp.InteractionID, ttl15m)
		if _, byHash, err := d.FindActiveMessageSendByOrigin(ctx, []string{"mac"}, standaloneComp.LogicalSession, standaloneComp.TargetKey, standaloneComp.DraftPayloadHash, "outbound:other", skewedGoNow); err != nil || byHash == nil || byHash.InteractionID != standaloneComp.InteractionID {
			t.Fatalf("FindActiveMessageSendByOrigin(standalone composing -20m skew) = (%+v, %v)", byHash, err)
		}
		if active, err := d.ListActiveMessageSendApprovalsForOrigin(ctx, []string{"mac"}, standaloneComp.LogicalSession, skewedGoNow, 10); err != nil || len(active) != 1 || active[0].InteractionID != standaloneComp.InteractionID {
			t.Fatalf("ListActiveMessageSendApprovalsForOrigin(standalone composing -20m skew) = (%+v, %v)", active, err)
		}
		if promoted, state, err := d.PromotePreparedApprovalFromComposing(ctx, standaloneComp.InteractionID, standaloneComp.CreatedAt, expires15m, env); err != nil || !promoted || state != PreparedApprovalPending {
			t.Fatalf("PromotePreparedApprovalFromComposing(standalone -20m skew) = (%v, %q, %v)", promoted, state, err)
		}
		assertTTLApprox(t, standaloneComp.InteractionID, ttl15m)
		if claimed, state, err := d.ClaimPreparedApprovalExecution(ctx, standaloneComp.InteractionID, standaloneComp.CreatedAt, skewedGoNow); err != nil || !claimed || state != PreparedApprovalExecuting {
			t.Fatalf("Claim(standalone promoted -20m skew) = (%v, %q, %v)", claimed, state, err)
		}
	})

	// Zero expiresAt must round-trip with ExpiresAt.IsZero() == true across every write path
	// (never saturating to ~1734 via time.Duration overflow) while remaining expired to PG predicates.
	t.Run("zero-expires-at-round-trip", func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Microsecond)

		if err := d.SavePreparedApproval(ctx, "ix_zero_save", now, time.Time{}, "extmgr.connector", "mail_send", "mac", "s1", "tok-zero-save", env); err != nil {
			t.Fatalf("SavePreparedApproval(zero expiresAt): %v", err)
		}
		gotSave, found, err := d.GetPreparedApprovalLifecycle(ctx, "ix_zero_save")
		if err != nil || !found || !gotSave.ExpiresAt.IsZero() {
			t.Fatalf("SavePreparedApproval(zero) read-back = (found=%v, expiresAt=%v, isZero=%v, err=%v), want IsZero()==true", found, gotSave.ExpiresAt, gotSave.ExpiresAt.IsZero(), err)
		}
		if claimed, state, err := d.ClaimPreparedApprovalExecution(ctx, "ix_zero_save", now, now); err != nil || claimed || state != PreparedApprovalPending {
			t.Fatalf("Claim(zero expiresAt) = (%v, %q, %v), want (false, pending, nil)", claimed, state, err)
		}
		if err := d.UpdatePreparedApprovalExpiry(ctx, "ix_zero_save", now, time.Time{}, env); err != nil {
			t.Fatalf("UpdatePreparedApprovalExpiry(zero): %v", err)
		}
		_, _, gotUpdExp, _, found, err := d.GetPreparedApproval(ctx, "ix_zero_save")
		if err != nil || !found || !gotUpdExp.IsZero() {
			t.Fatalf("UpdatePreparedApprovalExpiry(zero) read-back = (found=%v, expiresAt=%v, isZero=%v, err=%v), want IsZero()==true", found, gotUpdExp, gotUpdExp.IsZero(), err)
		}

		zeroComp := PreparedApprovalLifecycle{
			InteractionID:    "ix_zero_comp",
			CreatedAt:        now,
			ExpiresAt:        time.Time{},
			Family:           "assistant.message_send",
			ToolName:         "message_send",
			MachineID:        "mac",
			SessionID:        "conv-zero-comp",
			LogicalMachine:   "mac",
			LogicalSession:   "conv-zero-comp",
			TargetKey:        `["larkcli","oc_zero_comp","",false,""]`,
			DraftPayloadHash: "hash-zero-comp",
			SendID:           "outbound:zero-comp",
			IdempotencyToken: "outbound:zero-comp:ix_zero_comp",
		}
		if err := d.ReservePreparedApprovalComposing(ctx, zeroComp); err != nil {
			t.Fatalf("ReservePreparedApprovalComposing(zero): %v", err)
		}
		gotComp, found, err := d.GetPreparedApprovalLifecycle(ctx, zeroComp.InteractionID)
		if err != nil || !found || !gotComp.ExpiresAt.IsZero() {
			t.Fatalf("ReservePreparedApprovalComposing(zero) read-back = (found=%v, expiresAt=%v, isZero=%v, err=%v), want IsZero()==true", found, gotComp.ExpiresAt, gotComp.ExpiresAt.IsZero(), err)
		}
		if promoted, state, err := d.PromotePreparedApprovalFromComposing(ctx, zeroComp.InteractionID, zeroComp.CreatedAt, time.Time{}, env); err != nil || !promoted || state != PreparedApprovalPending {
			t.Fatalf("PromotePreparedApprovalFromComposing(zero) = (%v, %q, %v)", promoted, state, err)
		}
		gotProm, found, err := d.GetPreparedApprovalLifecycle(ctx, zeroComp.InteractionID)
		if err != nil || !found || !gotProm.ExpiresAt.IsZero() {
			t.Fatalf("PromotePreparedApprovalFromComposing(zero) read-back = (found=%v, expiresAt=%v, isZero=%v, err=%v), want IsZero()==true", found, gotProm.ExpiresAt, gotProm.ExpiresAt.IsZero(), err)
		}
		if won, _, found, err := d.WithdrawPreparedApproval(ctx, zeroComp.InteractionID, "expired zero", now); err != nil || won || !found {
			t.Fatalf("WithdrawPreparedApproval(zero promoted) = (%v, %v, %v), want false", won, found, err)
		}
	})

	// Manager Go clock ahead of Postgres by +20m: an already-expired Go deadline (-1s) must NOT
	// be stored +19m59s in the future in Postgres, and a 15m TTL must stay ~15m (not ~35m).
	t.Run("manager-ahead-20m", func(t *testing.T) {
		d.nowFn = func() time.Time { return time.Now().Add(20 * time.Minute) }
		t.Cleanup(func() { d.nowFn = nil })

		skewedFastNow := d.nowFn().UTC().Truncate(time.Microsecond)
		if err := d.SavePreparedApproval(ctx, "ix_skew_plus20_live", skewedFastNow, skewedFastNow.Add(15*time.Minute), "extmgr.connector", "mail_send", "mac", "s1", "tok-plus20-live", env); err != nil {
			t.Fatalf("SavePreparedApproval(+20m live): %v", err)
		}
		assertTTLApprox(t, "ix_skew_plus20_live", 15*time.Minute)

		expFast := PreparedApprovalLifecycle{
			InteractionID:    "ix_skew_plus20_exp",
			CreatedAt:        skewedFastNow.Add(-time.Minute),
			ExpiresAt:        skewedFastNow.Add(-time.Second),
			Family:           "assistant.message_send",
			ToolName:         "message_send",
			MachineID:        "mac",
			SessionID:        "conv-skew-plus20-exp",
			LogicalMachine:   "mac",
			LogicalSession:   "conv-skew-plus20-exp",
			TargetKey:        `["larkcli","oc_skew_plus20","",false,""]`,
			DraftPayloadHash: "hash-skew-plus20-exp",
			SendID:           "outbound:skew-plus20-exp",
			IdempotencyToken: "outbound:skew-plus20-exp:ix_skew_plus20_exp",
			Envelope:         env,
		}
		if err := d.SavePreparedApprovalTracked(ctx, expFast); err != nil {
			t.Fatalf("SavePreparedApprovalTracked(+20m exp): %v", err)
		}
		gotExp := assertTTLApprox(t, expFast.InteractionID, -time.Second)
		if gotExp.ExpiresAt.After(gotExp.DBNow) {
			t.Fatalf("expired +20m-fast row stored unexpired in Postgres: expires_at=%v db_now=%v", gotExp.ExpiresAt, gotExp.DBNow)
		}
		if claimed, state, err := d.ClaimPreparedApprovalExecution(ctx, expFast.InteractionID, expFast.CreatedAt, skewedFastNow); err != nil || claimed || state != PreparedApprovalPending {
			t.Fatalf("Claim(expired +20m skew) = (%v, %q, %v), want false", claimed, state, err)
		}
		if won, _, found, err := d.WithdrawPreparedApproval(ctx, expFast.InteractionID, "too late", skewedFastNow); err != nil || won || !found {
			t.Fatalf("Withdraw(expired +20m skew) = (%v, %v, %v), want false", won, found, err)
		}
		if _, byHash, err := d.FindActiveMessageSendByOrigin(ctx, []string{"mac"}, expFast.LogicalSession, expFast.TargetKey, expFast.DraftPayloadHash, "outbound:other", skewedFastNow); err != nil || byHash != nil {
			t.Fatalf("FindActiveMessageSendByOrigin(expired +20m skew) = (%+v, %v), want nil", byHash, err)
		}
		if active, err := d.ListActiveMessageSendApprovalsForOrigin(ctx, []string{"mac"}, expFast.LogicalSession, skewedFastNow, 10); err != nil || len(active) != 0 {
			t.Fatalf("ListActiveMessageSendApprovalsForOrigin(expired +20m skew) = (%+v, %v), want empty", active, err)
		}
	})
}
