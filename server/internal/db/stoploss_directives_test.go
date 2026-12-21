package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/stoploss"
)

func TestStopLossDirectivesPersistenceRestartMonotonicRevisionAndExpiry(t *testing.T) {
	d, ctx := open(t), context.Background()

	// Controller 1 activates a durable drain directive and a short-lived cancel directive.
	ctrl1 := stoploss.NewController(d)
	dDrain, snap1, err := ctrl1.Activate(ctx, proto.StopLossDirective{
		ID:        "sl-persist-1",
		Scope:     proto.StopLossScopeWorkflow,
		Target:    "todo:wf-1",
		Action:    proto.StopLossActionDrain,
		Reason:    "operator drain",
		CreatedBy: "owner",
	}, 0)
	if err != nil {
		t.Fatalf("activate drain: %v", err)
	}
	if dDrain.Revision <= 0 || snap1.Revision != dDrain.Revision || len(snap1.Directives) != 1 {
		t.Fatalf("unexpected drain result: d=%+v snap=%+v", dDrain, snap1)
	}

	// Simulate Manager restart: brand-new Controller hydrates from Postgres and enforces immediately.
	ctrl2 := stoploss.NewController(d)
	hydrated, err := ctrl2.Hydrate(ctx)
	if err != nil {
		t.Fatalf("hydrate after restart: %v", err)
	}
	if hydrated.Revision != dDrain.Revision || len(hydrated.Directives) != 1 || hydrated.Directives[0].ID != "sl-persist-1" {
		t.Fatalf("hydrated snapshot mismatch: %+v", hydrated)
	}
	if err := ctrl2.CheckNewStart(stoploss.NewTarget().WithWorkflow("todo:wf-1")); !stoploss.IsBlocked(err) {
		t.Fatalf("expected hydrated controller to block workflow start, got %v", err)
	}

	// Clear must monotonically advance revision in Postgres and remove from active snapshot.
	cleared, snapClear, found, err := ctrl2.Clear(ctx, "sl-persist-1", "owner")
	if err != nil || !found {
		t.Fatalf("clear directive: found=%v err=%v", found, err)
	}
	if cleared.State != proto.StopLossStateCleared || cleared.Revision <= dDrain.Revision || snapClear.Revision != cleared.Revision {
		t.Fatalf("clear revision must advance: activate=%d clear=%d snap=%d state=%s",
			dDrain.Revision, cleared.Revision, snapClear.Revision, cleared.State)
	}
	if len(snapClear.Directives) != 0 {
		t.Fatalf("active snapshot after clear must be empty, got %+v", snapClear.Directives)
	}
	all, listRev, err := ctrl2.List(ctx, true, 50)
	if err != nil || listRev != cleared.Revision || len(all) != 1 || all[0].State != proto.StopLossStateCleared {
		t.Fatalf("List(includeAll=true): items=%+v rev=%d err=%v", all, listRev, err)
	}

	// Re-activate same ID -> revision strictly advances again.
	reactivated, _, err := ctrl2.Activate(ctx, proto.StopLossDirective{
		ID:        "sl-persist-1",
		Scope:     proto.StopLossScopeWorkflow,
		Target:    "todo:wf-1",
		Action:    proto.StopLossActionCancel,
		Reason:    "escalated to cancel",
		CreatedBy: "owner",
	}, 0)
	if err != nil {
		t.Fatalf("reactivate: %v", err)
	}
	if reactivated.Revision <= cleared.Revision || reactivated.Action != proto.StopLossActionCancel {
		t.Fatalf("reactivate must advance revision: cleared=%d reactivated=%+v", cleared.Revision, reactivated)
	}
	if _, _, _, err := ctrl2.Clear(ctx, "sl-persist-1", "owner"); err != nil {
		t.Fatalf("cleanup clear: %v", err)
	}

	// TTL expiry uses PostgreSQL clock_timestamp() (not transaction-frozen now()).
	dExp, _, err := ctrl2.Activate(ctx, proto.StopLossDirective{
		ID:        "sl-ttl-exp",
		Scope:     proto.StopLossScopeMachine,
		Target:    "box-ttl",
		Action:    proto.StopLossActionCancel,
		Reason:    "short ttl",
		CreatedBy: "owner",
	}, 150*time.Millisecond)
	if err != nil {
		t.Fatalf("activate ttl directive: %v", err)
	}
	if dExp.ExpiresAt.IsZero() {
		t.Fatalf("expected non-zero ExpiresAt from PG clock_timestamp(): %+v", dExp)
	}
	timer := time.NewTimer(260 * time.Millisecond)
	defer timer.Stop()
	<-timer.C

	// ActiveStopLossSnapshot filters expired rows immediately via clock_timestamp().
	snapAfterTTL, err := d.ActiveStopLossSnapshot(ctx)
	if err != nil {
		t.Fatalf("ActiveStopLossSnapshot after TTL: %v", err)
	}
	for _, item := range snapAfterTTL.Directives {
		if item.ID == "sl-ttl-exp" {
			t.Fatalf("expired directive leaked into active snapshot: %+v", item)
		}
	}

	// ExpireStopLossDirectives transitions expired rows to 'expired' with monotonic revision.
	expiredCount, err := d.ExpireStopLossDirectives(ctx)
	if err != nil {
		t.Fatalf("ExpireStopLossDirectives: %v", err)
	}
	if expiredCount != 1 {
		t.Fatalf("expiredCount = %d, want 1", expiredCount)
	}
	rows, revAfterExp, err := d.ListStopLossDirectives(ctx, true, 50)
	if err != nil {
		t.Fatalf("ListStopLossDirectives after expire: %v", err)
	}
	if revAfterExp <= dExp.Revision {
		t.Fatalf("expiry must advance revision: before=%d after=%d", dExp.Revision, revAfterExp)
	}
	foundExp := false
	for _, r := range rows {
		if r.ID == "sl-ttl-exp" {
			foundExp = true
			if r.State != proto.StopLossStateExpired {
				t.Fatalf("expected state expired, got %s", r.State)
			}
		}
	}
	if !foundExp {
		t.Fatalf("sl-ttl-exp missing from full directive list: %+v", rows)
	}

	// Writer-lease fencing rejects writes when manager holds a superseded lease epoch.
	leaseA, err := d.AcquireManagerWriterLease(ctx, "stoploss-a", 10*time.Second)
	if err != nil || leaseA == nil {
		t.Fatalf("AcquireManagerWriterLease: %+v err=%v", leaseA, err)
	}
	leaseB, err := d.TakeoverManagerWriterLease(ctx, "stoploss-b", 10*time.Second)
	if err != nil || leaseB == nil {
		t.Fatalf("TakeoverManagerWriterLease: %+v err=%v", leaseB, err)
	}
	d.SetWriterLease(leaseA)
	t.Cleanup(func() { d.SetWriterLease(nil) })
	if _, err := d.ActivateStopLossDirective(ctx, proto.StopLossDirective{
		ID: "sl-fenced", Scope: proto.StopLossScopeMachine, Target: "box-x", Action: proto.StopLossActionDrain,
	}, 0); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("expected ErrWriterLeaseLost under stale writer lease, got %v", err)
	}
}

func TestStopLossDirectivesConcurrentNoTornSnapshotsIdempotentClearAndNoIDTruncation(t *testing.T) {
	d, ctx := open(t), context.Background()

	// 1. Clearing an already-cleared or already-expired row must preserve audit history and NOT bump revision.
	d1, err := d.ActivateStopLossDirective(ctx, proto.StopLossDirective{
		ID: "sl-idem-1", Scope: proto.StopLossScopeMachine, Target: "box-idem", Action: proto.StopLossActionDrain, CreatedBy: "owner",
	}, 0)
	if err != nil {
		t.Fatalf("activate sl-idem-1: %v", err)
	}
	c1, found, err := d.ClearStopLossDirective(ctx, d1.ID, "alice")
	if err != nil || !found || c1.State != proto.StopLossStateCleared || c1.ClearedBy != "alice" || c1.Revision <= d1.Revision {
		t.Fatalf("first clear: c=%+v found=%v err=%v", c1, found, err)
	}
	c2, found2, err := d.ClearStopLossDirective(ctx, d1.ID, "bob")
	if err != nil || !found2 || c2.State != proto.StopLossStateCleared || c2.ClearedBy != "alice" || c2.Revision != c1.Revision || !c2.ClearedAt.Equal(c1.ClearedAt) {
		t.Fatalf("second clear mutated cleared row: first=%+v second=%+v err=%v", c1, c2, err)
	}
	// Already-expired row must NOT be overwritten to cleared.
	dExp, err := d.ActivateStopLossDirective(ctx, proto.StopLossDirective{
		ID: "sl-idem-exp", Scope: proto.StopLossScopeMachine, Target: "box-exp", Action: proto.StopLossActionDrain, CreatedBy: "owner",
	}, 100)
	if err != nil {
		t.Fatalf("activate sl-idem-exp: %v", err)
	}
	waitExp := time.NewTimer(180 * time.Millisecond)
	<-waitExp.C
	cExp, foundExp, err := d.ClearStopLossDirective(ctx, dExp.ID, "carol")
	if err != nil || !foundExp || cExp.State != proto.StopLossStateExpired || cExp.Revision != dExp.Revision || cExp.ClearedBy != "" {
		t.Fatalf("clearing expired row must preserve expired state & revision: got=%+v found=%v err=%v", cExp, foundExp, err)
	}

	// 2. Overlong >128-rune ID must NEVER truncate into an existing 128-char directive ID.
	exact128 := proto.StopLossDirectiveID(strings.Repeat("x", 128))
	if _, err := d.ActivateStopLossDirective(ctx, proto.StopLossDirective{
		ID: exact128, Scope: proto.StopLossScopeMachine, Target: "box-128", Action: proto.StopLossActionDrain, CreatedBy: "owner",
	}, 0); err != nil {
		t.Fatalf("activate 128-char id: %v", err)
	}
	if _, foundLong, err := d.ClearStopLossDirective(ctx, proto.StopLossDirectiveID(string(exact128)+"-extra"), "owner"); err != nil || foundLong {
		t.Fatalf("overlong id must return found=false without truncating: found=%v err=%v", foundLong, err)
	}
	snap128, err := d.ActiveStopLossSnapshot(ctx)
	if err != nil {
		t.Fatalf("ActiveStopLossSnapshot: %v", err)
	}
	stillActive := false
	for _, item := range snap128.Directives {
		if item.ID == exact128 {
			stillActive = true
		}
	}
	if !stillActive {
		t.Fatal("overlong ClearStopLossDirective truncated and cleared the 128-char directive!")
	}
	_, _, _ = d.ClearStopLossDirective(ctx, exact128, "owner")

	// 3. Concurrent Activate/Clear + ActiveStopLossSnapshot: advisory xact lock + REPEATABLE READ
	//    must guarantee every snapshot's revision >= every directive inside it, and final state never loses an active directive.
	const workers = 6
	var wg sync.WaitGroup
	errCh := make(chan error, workers*4)
	for w := range workers {
		wg.Go(func() {
			id := proto.StopLossDirectiveID(fmt.Sprintf("sl-conc-%d", w))
			for iter := range 4 {
				act, err := d.ActivateStopLossDirective(ctx, proto.StopLossDirective{
					ID: id, Scope: proto.StopLossScopeMachine, Target: fmt.Sprintf("box-%d", w),
					Action: proto.StopLossActionDrain, Reason: fmt.Sprintf("iter-%d", iter), CreatedBy: "owner",
				}, 0)
				if err != nil {
					errCh <- err
					return
				}
				snap, err := d.ActiveStopLossSnapshot(ctx)
				if err != nil {
					errCh <- err
					return
				}
				for _, item := range snap.Directives {
					if item.Revision > snap.Revision {
						errCh <- fmt.Errorf("torn snapshot: item.Revision=%d > snap.Revision=%d", item.Revision, snap.Revision)
						return
					}
				}
				if iter < 3 {
					if _, _, err := d.ClearStopLossDirective(ctx, act.ID, "owner"); err != nil {
						errCh <- err
						return
					}
				}
			}
		})
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	finalSnap, err := d.ActiveStopLossSnapshot(ctx)
	if err != nil {
		t.Fatalf("final ActiveStopLossSnapshot: %v", err)
	}
	activeIDs := map[proto.StopLossDirectiveID]bool{}
	for _, item := range finalSnap.Directives {
		activeIDs[item.ID] = true
	}
	for w := range workers {
		want := proto.StopLossDirectiveID(fmt.Sprintf("sl-conc-%d", w))
		if !activeIDs[want] {
			t.Fatalf("concurrent run lost active directive %s; finalSnap=%+v", want, finalSnap)
		}
	}
}
