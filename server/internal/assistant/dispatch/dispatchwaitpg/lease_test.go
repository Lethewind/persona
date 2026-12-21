package dispatchwaitpg

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchwait"
	"github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchwaitwire"
)

// seedHitOutbox inserts one committed hit + outbox row directly, bypassing the service, so relay
// ownership can be tested in isolation.
func seedHitOutbox(t *testing.T, e *pgEnv, eventID string) {
	t.Helper()
	ctx := context.Background()
	if err := e.db.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO dispatch_wait_records
			(key, wait_id, todo_id, generation, condition, deadline, outcome, wake_event_id, wake_at,
			 registered_at, updated_at, consumed_events, body)
			VALUES ($1,$1,'todo-lease',1,'{"kind":"background_task","reference":"job-lease"}'::jsonb,
			 now()+interval '1h','hit',$2,now(),now(),now(),'[]'::jsonb,'{}'::jsonb)
			ON CONFLICT (key) DO NOTHING`, "dw1_lease_"+eventID, eventID)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO dispatch_wait_wake_outbox
			(event_id, key, wait_id, todo_id, generation, outcome, wake_at, body)
			VALUES ($1,$2,$2,'todo-lease',1,'hit',now(),'{}'::jsonb)
			ON CONFLICT (event_id) DO NOTHING`, eventID, "dw1_lease_"+eventID)
		return err
	}); err != nil {
		t.Fatalf("seed outbox: %v", err)
	}
}

// TestLeaseBlocksSecondConsumerDuringDelivery is the regression for the pre-fix race: after
// consumer A claims but before it marks delivered, consumer B must not claim the same row even
// though delivered_at is still NULL.
func TestLeaseBlocksSecondConsumerDuringDelivery(t *testing.T) {
	e := openPG(t)
	ctx := context.Background()
	seedHitOutbox(t, e, "evt-lease-block")

	a, err := NewStoreWithOwner(e.db, "consumer-a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewStoreWithOwner(e.db, "consumer-b")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := a.ClaimBatch(ctx, 16)
	if err != nil || len(rows) != 1 {
		t.Fatalf("A claim rows=%d err=%v want 1", len(rows), err)
	}
	// A is mid-delivery (has not called MarkDelivered). B must see zero claimable rows.
	rowsB, err := b.ClaimBatch(ctx, 16)
	if err != nil || len(rowsB) != 0 {
		t.Fatalf("B claim while A lease held rows=%d err=%v want 0", len(rowsB), err)
	}
	ok, err := a.MarkDelivered(ctx, "evt-lease-block")
	if err != nil || !ok {
		t.Fatalf("A mark delivered ok=%v err=%v", ok, err)
	}
	rowsC, err := b.ClaimBatch(ctx, 16)
	if err != nil || len(rowsC) != 0 {
		t.Fatalf("B claim after delivery rows=%d err=%v want 0", len(rowsC), err)
	}
}

// TestLeaseExpiryRedeliversAfterCrash proves a crashed claim owner (never marks delivered) loses
// the row after the lease expires and another consumer redelivers it. The sink is expected to
// dedupe on event_id; here we assert the row is reclaimed and delivered.
func TestLeaseExpiryRedeliversAfterCrash(t *testing.T) {
	e := openPG(t)
	ctx := context.Background()
	seedHitOutbox(t, e, "evt-crash-redeliver")

	a, _ := NewStoreWithOwner(e.db, "crash-owner")
	b, _ := NewStoreWithOwner(e.db, "recovery-owner")

	rows, err := a.ClaimBatch(ctx, 16)
	if err != nil || len(rows) != 1 {
		t.Fatalf("A claim rows=%d err=%v", len(rows), err)
	}
	// While A's lease is valid B cannot claim it.
	if blocked, err := b.ClaimBatch(ctx, 16); err != nil || len(blocked) != 0 {
		t.Fatalf("B claim during A lease rows=%d err=%v want 0", len(blocked), err)
	}
	// A crashes: it never marks delivered. Expire its lease deterministically by moving the
	// deadline into the past (no wall-clock sleep), then B may reclaim the row.
	if err := expireLease(t, e, "evt-crash-redeliver"); err != nil {
		t.Fatal(err)
	}
	var deliveries int
	n, err := b.DeliverPending(ctx, WakeSinkFunc(func(context.Context, dispatchwaitwire.Wake) error {
		deliveries++
		return nil
	}), 16)
	if err != nil || n != 1 || deliveries != 1 {
		t.Fatalf("B redelivery after lease expiry n=%d sink=%d err=%v", n, deliveries, err)
	}
}

// TestAttemptCapThenResetRecoverability proves an exhausted poison row stops being claimed but is
// recoverable via ResetOutboxForRetry, after which the same stable event can be delivered (the
// sink dedupes logical duplicates).
func TestAttemptCapThenResetRecoverability(t *testing.T) {
	e := openPG(t)
	ctx := context.Background()
	seedHitOutbox(t, e, "evt-poison-cap")
	if err := e.db.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE dispatch_wait_wake_outbox SET attempts=$1 WHERE event_id=$2`,
			MaxClaimAttempts, "evt-poison-cap")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	exhausted, err := e.store.ExhaustedOutboxCount(ctx)
	if err != nil || exhausted != 1 {
		t.Fatalf("exhausted=%d err=%v want 1", exhausted, err)
	}
	rows, err := e.store.ClaimBatch(ctx, 16)
	if err != nil || len(rows) != 0 {
		t.Fatalf("capped row claimed rows=%d err=%v want 0", len(rows), err)
	}
	ok, err := e.store.ResetOutboxForRetry(ctx, "evt-poison-cap")
	if err != nil || !ok {
		t.Fatalf("reset ok=%v err=%v", ok, err)
	}
	var delivered int
	n, err := e.store.DeliverPending(ctx, WakeSinkFunc(func(context.Context, dispatchwaitwire.Wake) error {
		delivered++
		return nil
	}), 16)
	if err != nil || n != 1 || delivered != 1 {
		t.Fatalf("after reset n=%d delivered=%d err=%v", n, delivered, err)
	}
}

// TestFailedSinkRetriesAfterLease verifies a failing sink records the error, keeps the row pending,
// and a later successful delivery after lease expiry completes it.
func TestFailedSinkRetriesAfterLease(t *testing.T) {
	e := openPG(t)
	ctx := context.Background()
	seedHitOutbox(t, e, "evt-sink-fail")
	s, _ := NewStoreWithOwner(e.db, "flaky")

	shouldFail := true
	var mu sync.Mutex
	sink := WakeSinkFunc(func(context.Context, dispatchwaitwire.Wake) error {
		mu.Lock()
		defer mu.Unlock()
		if shouldFail {
			return errors.New("sink unavailable")
		}
		return nil
	})
	if n, err := s.DeliverPending(ctx, sink, 16); err != nil || n != 0 {
		t.Fatalf("failing delivery n=%d err=%v want 0 delivered", n, err)
	}
	pending, _ := s.PendingOutboxCount(ctx)
	if pending != 1 {
		t.Fatalf("pending after fail=%d want 1", pending)
	}
	// Deterministically expire the failed claim's lease instead of sleeping.
	if err := expireLease(t, e, "evt-sink-fail"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	shouldFail = false
	mu.Unlock()
	n, err := s.DeliverPending(ctx, sink, 16)
	if err != nil || n != 1 {
		t.Fatalf("retry delivery n=%d err=%v want 1", n, err)
	}
}

// expireLease forces one outbox row's claim lease into the past so reclaim is deterministic.
func expireLease(t *testing.T, e *pgEnv, eventID string) error {
	t.Helper()
	return e.db.Transaction(context.Background(), func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(),
			`UPDATE dispatch_wait_wake_outbox SET lease_until=now()-interval '1 second' WHERE event_id=$1`,
			eventID)
		return err
	})
}

// TestStopNewRegistrationsStillProcessesExisting is the operational guarantee: once the hub stops
// accepting NEW waits (switch off / registration path closed), already-registered open waits still
// receive completion callbacks and their outbox wakes are delivered. Processing must not be gated
// on the registration switch.
func TestStopNewRegistrationsStillProcessesExisting(t *testing.T) {
	e := openPG(t)
	ctx := context.Background()
	svc, _, err := NewService(e.db, nil)
	if err != nil {
		t.Fatal(err)
	}
	const taskID = "job-stop-register"
	req := pgReq("stopreg", dispatchwait.TriggerMatch, "completed")
	req.Condition = dispatchwait.Condition{Kind: dispatchwait.KindBackground, Reference: taskID, Trigger: dispatchwait.TriggerMatch, Target: "completed"}
	if _, err := svc.Register(ctx, req); err != nil {
		t.Fatal(err)
	}

	// Simulate the switch being turned off: the hub simply never calls Register again. The
	// callback/relay path remains fully functional.
	res, err := HandleBackgroundCompletion(ctx, svc, e.store, dispatchwait.BackgroundCompletion{
		TaskID: dispatchwait.TaskID(taskID), TodoID: req.TodoID, Generation: 1,
		SourceEventID: dispatchwait.EventID("stopreg-1"), State: "completed",
	})
	if err != nil || !res.Woke {
		t.Fatalf("existing wait callback after registration stop: %+v err=%v", res, err)
	}
	var wakes int
	if _, err := e.store.DeliverPending(ctx, WakeSinkFunc(func(context.Context, dispatchwaitwire.Wake) error {
		wakes++
		return nil
	}), 16); err != nil || wakes != 1 {
		t.Fatalf("outbox after stop-register relay wakes=%d err=%v want 1", wakes, err)
	}
}
