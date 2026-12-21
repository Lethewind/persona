package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime/debug"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant/externalsourcestore"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// poolFreeIOBoundaryHub wraps a *fakeHub and runs `SELECT 1` against a MaxConns=1 *db.DB
// immediately before every outbound DeviceCall (#18578). If any caller holds an open DB
// transaction, connection, or pgx.Rows across the I/O boundary, the single-connection probe
// deterministically fails with ErrPoolSaturated / context.DeadlineExceeded.
type poolFreeIOBoundaryHub struct {
	Hub      Hub
	db       *db.DB
	probes   atomic.Int64
	failures atomic.Int64
	onCall   func(ctx context.Context, p DeviceCall) (json.RawMessage, bool, error)
}

func (h *poolFreeIOBoundaryHub) assertPoolFree(ctx context.Context, op string) error {
	h.probes.Add(1)
	probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 400*time.Millisecond)
	defer cancel()
	var one int
	if err := h.db.QueryRow(probeCtx, `SELECT 1`).Scan(&one); err != nil || one != 1 {
		h.failures.Add(1)
		return fmt.Errorf("pool NOT free at outbound DeviceCall(%s) boundary (SELECT 1 failed: one=%d err=%v)\n%s",
			op, one, err, debug.Stack())
	}
	return nil
}

func (h *poolFreeIOBoundaryHub) deviceCall(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
	if err := h.assertPoolFree(ctx, p.Method); err != nil {
		return nil, err
	}
	if h.onCall != nil {
		if out, handled, err := h.onCall(ctx, p); handled {
			return out, err
		}
	}
	return h.Hub.DeviceCall(ctx, p)
}

// TestPoolFreeAtIOBoundary verifies both halves of the I/O-boundary fixture (#18578):
//  1. Negative self-check (RED): holding a DB transaction across DeviceCall deterministically
//     triggers a pool-not-free failure on MaxConns=1.
//  2. Positive check (GREEN): real logical-conversation send/control RPCs pass SELECT 1 on
//     MaxConns=1 + WithStrictReentrant() at every outbound DeviceCall boundary.
func TestPoolFreeAtIOBoundary(t *testing.T) {
	database, obs, _ := openObservedTestDB(t, db.WithMaxConns(1), db.WithDefaultAcquireWait(350*time.Millisecond))
	ctx := t.Context()

	fh := newFakeHub().withMachine()
	fh.setSessions("server", proto.Session{SessionID: "s-phys-1", MachineID: "server", Assistant: true, Agent: "claude", Status: proto.StatusIdle, Rev: 100})

	ioHub := &poolFreeIOBoundaryHub{
		Hub: fh,
		db:  database,
		onCall: func(_ context.Context, p DeviceCall) (json.RawMessage, bool, error) {
			if p.Method == DeviceAssistantSend {
				return json.RawMessage(`{"ok":true}`), true, nil
			}
			return nil, false, nil
		},
	}

	// 1. Negative self-check: calling DeviceCall while holding a transaction MUST fail deterministically.
	var negErr error
	_ = database.Transaction(ctx, func(_ pgx.Tx) error {
		_, negErr = ioHub.deviceCall(ctx, DeviceCall{Device: "server", Method: "planted.io_under_tx"})
		return nil
	})
	if negErr == nil {
		t.Fatal("expected poolFreeIOBoundaryHub to reject outbound DeviceCall while a transaction is held")
	}
	if ioHub.failures.Load() != 1 {
		t.Fatalf("expected 1 boundary failure on planted tx, got %d", ioHub.failures.Load())
	}

	// 2. Positive check: real logical conversation send path must hold 0 DB connections at DeviceCall.
	ioHub.probes.Store(0)
	ioHub.failures.Store(0)
	if err := database.AdoptConversation(ctx, "server", "s-phys-1", "seg-1", "claude", "h1"); err != nil {
		t.Fatal(err)
	}
	s := withSettings(t, fh, New(Options{
		Hub:   &hubOver{Hub: fh, deviceCall: ioHub.deviceCall},
		Store: func() Store { return database },
		Logf:  t.Logf,
	}))
	res, handled, err := s.logicalCall(ctx, "server", DeviceAssistantSend, json.RawMessage(`{"session_id":"s-phys-1","text":"hello boundary"}`))
	if err != nil || !handled {
		t.Fatalf("logicalCall under MaxConns=1 + IO boundary check failed: handled=%v err=%v", handled, err)
	}
	if len(res) == 0 {
		t.Fatal("empty logicalCall response")
	}
	if ioHub.probes.Load() == 0 {
		t.Fatal("expected at least one outbound DeviceCall boundary probe")
	}
	if ioHub.failures.Load() != 0 {
		t.Fatalf("unexpected IO boundary failures: %d", ioHub.failures.Load())
	}
	if n := countIdleInTx(t, ctx, obs, database.BackendPIDs()); n != 0 {
		t.Fatalf("idle in transaction count = %d, want 0", n)
	}
	if n := database.PoolStats().ReentrantAcquireTotal; n != 0 {
		t.Fatalf("ReentrantAcquireTotal = %d, want 0", n)
	}
}

type pr3RecoveryDelivery struct {
	db     *db.DB
	called atomic.Int32
}

func (d *pr3RecoveryDelivery) RecoveryTarget(ctx context.Context, rec db.TodoRecoveryState) (proto.Session, bool, error) {
	// Exercise a DB read during sweep (would deadlock under old WithTodoRecoverySweep on MaxConns=1).
	var one int
	if err := d.db.QueryRow(ctx, `SELECT 1`).Scan(&one); err != nil {
		return proto.Session{}, false, err
	}
	return proto.Session{
		MachineID: rec.MachineID,
		SessionID: rec.SessionID,
		Status:    proto.StatusInterrupted,
		UpdatedAt: time.Now().UTC().Add(-time.Minute),
	}, true, nil
}

func (*pr3RecoveryDelivery) RecoveryReceipt(context.Context, db.TodoRecoveryState) (bool, error) {
	return false, nil
}

func (d *pr3RecoveryDelivery) ResumeRecovery(ctx context.Context, _ db.TodoRecoveryState, _ proto.Session, _, _ int) (bool, error) {
	d.called.Add(1)
	// Confirm pool is free during outbound node RPC.
	var one int
	if err := d.db.QueryRow(ctx, `SELECT 1`).Scan(&one); err != nil {
		return false, err
	}
	return true, nil
}

func (*pr3RecoveryDelivery) ReportRecovery(context.Context, db.TodoRecoveryState) error { return nil }

// TestTodoRecoverySweepAndExternalInboxLeaseUnderMaxConns1 proves that removing
// WithTodoRecoverySweep and WithExternalInboxSweep eliminates same-pool re-entry deadlocks
// under MaxConns=1 + WithStrictReentrant() (#18578).
func TestTodoRecoverySweepAndExternalInboxLeaseUnderMaxConns1(t *testing.T) {
	database, obs, _ := openObservedTestDB(t, db.WithMaxConns(1), db.WithDefaultAcquireWait(3*time.Second))
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)

	// 1. Todo recovery sweep under MaxConns=1.
	todoID := "todo_pr3_rec_1"
	if err := database.CreateTodo(ctx, db.TodoRow{ID: todoID, Title: "Recovery MaxConns=1", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := database.RecordTodoActiveCheckpoint(ctx, db.TodoRecoveryState{
		TodoID: todoID, MachineID: "m1", SessionID: "s1", LastActiveBootEpoch: "boot-old",
	}); err != nil {
		t.Fatal(err)
	}
	delivery := &pr3RecoveryDelivery{db: database}
	if err := todoruntime.SweepRecovery(ctx, database, delivery, todoruntime.AutoResume(), "boot-new", now); err != nil {
		t.Fatalf("SweepRecovery under MaxConns=1 failed: %v", err)
	}
	if delivery.called.Load() != 1 {
		t.Fatalf("ResumeRecovery called %d times, want 1", delivery.called.Load())
	}

	// 2. External inbox sweep lease under MaxConns=1: acquire lease, query pool, renew, release.
	extStore := externalsourcestore.New(database)
	lease, err := extStore.AcquireExternalInboxSweepLease(ctx, "mgr-pr3", 2*time.Minute)
	if err != nil || lease == nil {
		t.Fatalf("AcquireExternalInboxSweepLease: lease=%v err=%v", lease, err)
	}
	if _, err := extStore.ReadyExternalInboxEvents(ctx, now, 8); err != nil {
		t.Fatalf("ReadyExternalInboxEvents while holding lease under MaxConns=1: %v", err)
	}
	if err := extStore.RenewExternalInboxSweepLease(ctx, lease, 2*time.Minute); err != nil {
		t.Fatalf("RenewExternalInboxSweepLease: %v", err)
	}
	if err := extStore.ReleaseExternalInboxSweepLease(ctx, lease); err != nil {
		t.Fatalf("ReleaseExternalInboxSweepLease: %v", err)
	}

	// 3. AutoDoneTodo & ReviewTodo with *logicalDevices and cold logicalIndex cache under MaxConns=1.
	if err := database.AdoptConversation(ctx, "m1", "s-auto", "seg-auto", "claude", "h-auto"); err != nil {
		t.Fatal(err)
	}
	autoTodo := "todo_pr3_autodone"
	if err := database.CreateTodo(ctx, db.TodoRow{ID: autoTodo, Title: "AutoDone MaxConns=1", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Hub: newFakeHub(), Store: func() Store { return database }, Logf: t.Logf})
	if err := s.ensureTodosLoaded(ctx); err != nil {
		t.Fatal(err)
	}
	_ = s.loadTaskActivity(ctx)
	// Force logical cache cold and call AutoDoneTodo / ReviewTodo with a guard that exercises
	// taskCloseSnapshotError and ownerResultDelivery.current inside the DB transaction.
	s.logicalChanged()
	s.logicalHistory().RefreshLogicalIndex()
	row, closed, err := database.AutoDoneTodo(ctx, autoTodo, "done", now.Add(time.Second), now, func() error {
		if tItem, ok := s.todoNow(autoTodo); ok {
			tItem.Agents = []TodoAgent{{MachineID: "m1", SessionID: "s-auto"}}
			return s.taskCloseSnapshotError(tItem, now.Add(time.Second))
		}
		return nil
	})
	if err != nil || !closed || row == nil {
		t.Fatalf("AutoDoneTodo under MaxConns=1: row=%v closed=%v err=%v", row, closed, err)
	}

	revTodo := "todo_pr3_review"
	if err := database.CreateTodo(ctx, db.TodoRow{ID: revTodo, Title: "Review MaxConns=1", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		t.Fatal(err)
	}
	s.logicalChanged()
	s.logicalHistory().RefreshLogicalIndex()
	revRow, revClosed, err := database.ReviewTodo(ctx, revTodo, "accepted", true, now.Add(2*time.Second), nil, nil, db.TodoReviewGuard{}, func() error {
		if tItem, ok := s.todoNow(revTodo); ok {
			tItem.Agents = []TodoAgent{{MachineID: "m1", SessionID: "s-auto"}}
			if err := s.taskCloseSnapshotErrorExcept(tItem, now.Add(2*time.Second), taskCloseExempt{}); err != nil {
				return err
			}
			// Also verify ownerResultDelivery.current never queries DB when logical cache is stale.
			d := &ownerResultDelivery{
				replyID: "msg-1",
				task:    tItem,
				agents:  []turnLook{{Machine: "m1", Session: "s-auto"}},
			}
			_ = d.current(s, tItem)
		}
		return nil
	})
	if err != nil || !revClosed || revRow == nil {
		t.Fatalf("ReviewTodo under MaxConns=1: row=%v closed=%v err=%v", revRow, revClosed, err)
	}

	// Ensure unused import guard for assistantwire stays clean if expanded later.
	_ = errors.Is
	_ = assistantwire.AssistantID

	if n := countIdleInTx(t, ctx, obs, database.BackendPIDs()); n != 0 {
		t.Fatalf("idle in transaction count = %d, want 0", n)
	}
	if n := database.PoolStats().ReentrantAcquireTotal; n != 0 {
		t.Fatalf("ReentrantAcquireTotal = %d, want 0", n)
	}
}
