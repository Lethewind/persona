package db

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestParseWriterFenceMode(t *testing.T) {
	if got := ParseWriterFenceMode(""); !got.IsObserve() || got.String() != "observe" {
		t.Fatalf("empty mode = %v, want observe", got)
	}
	if got := ParseWriterFenceMode("invalid"); !got.IsObserve() {
		t.Fatalf("invalid mode = %v, want observe", got)
	}
	if got := ParseWriterFenceMode("ENFORCE"); !got.IsEnforce() || got.String() != "enforce" {
		t.Fatalf("ENFORCE mode = %v, want enforce", got)
	}
	t.Setenv(EnvWriterFenceMode, "enforce")
	if got := WriterFenceModeFromEnv(); !got.IsEnforce() {
		t.Fatalf("env enforce mode = %v, want enforce", got)
	}
	t.Setenv(EnvWriterFenceMode, "")
	if got := WriterFenceModeFromEnv(); !got.IsObserve() {
		t.Fatalf("default env mode = %v, want observe", got)
	}
}

func TestWriterFenceAllSixTablesObserveAndEnforce(t *testing.T) {
	d1 := open(t)
	d2 := connectTestDB(t)
	ctx := t.Context()

	l1, err := d1.AcquireManagerWriterLease(ctx, "mgr-1", 10*time.Second)
	if err != nil || l1 == nil {
		t.Fatalf("acquire l1: lease=%+v err=%v", l1, err)
	}
	d1.SetWriterLease(l1)

	// Verify single-roundtrip checkWriterLeaseTx sets transaction-local persona.writer_epoch
	// and deduplicates FOR KEY SHARE via writerTx.checked inside a single transaction.
	var gucVal string
	err = d1.fencedWriteTx(ctx, "manager_outbox", func(txCtx context.Context, tx pgx.Tx) error {
		before := d1.WriterFenceStats().CheckedTotal
		if err := checkFencedWriterTx(txCtx, tx, "inbox_items"); err != nil {
			return err
		}
		if got := d1.WriterFenceStats().CheckedTotal; got != before {
			t.Fatalf("duplicate fence check ran in same tx: before=%d after=%d", before, got)
		}
		return tx.QueryRow(txCtx, `SELECT current_setting('persona.writer_epoch', true)`).Scan(&gucVal)
	})
	if err != nil {
		t.Fatalf("fencedWriteTx live lease: %v", err)
	}
	if gucVal != "1" {
		t.Fatalf("persona.writer_epoch = %q, want %q", gucVal, "1")
	}

	// Takeover by d2 makes d1's lease stale (epoch 1 < epoch 2).
	l2, err := d2.TakeoverManagerWriterLease(ctx, "mgr-2", 10*time.Second)
	if err != nil || l2 == nil || l2.Epoch <= l1.Epoch {
		t.Fatalf("takeover l2: lease=%+v err=%v", l2, err)
	}
	d2.SetWriterLease(l2)

	now := time.Now().UTC().Truncate(time.Microsecond)
	sixTableWrites := []struct {
		name string
		run  func(prefix string) error
	}{
		{
			name: "manager_outbox",
			run: func(prefix string) error {
				return d1.OutboxAdd(ctx, OutboxItem{
					ID: prefix + "-outbox", Kind: "push", Body: []byte(`{"ok":true}`), CreatedAt: now,
				}, 100, now.Add(-time.Hour))
			},
		},
		{
			name: "prepared_approvals",
			run: func(prefix string) error {
				return d1.ReservePreparedApprovalComposing(ctx, PreparedApprovalLifecycle{
					InteractionID:    prefix + "-pa",
					CreatedAt:        now,
					ExpiresAt:        now.Add(time.Hour),
					Family:           "assistant.message_send",
					ToolName:         "send",
					MachineID:        "m1",
					SessionID:        "s1",
					IdempotencyToken: prefix + "-tok",
					Envelope:         []byte(`{"x":1}`),
				})
			},
		},
		{
			name: "sent_messages",
			run: func(prefix string) error {
				_, err := d1.ClaimSend(ctx, prefix+"-msg", "m1", "s1")
				return err
			},
		},
		{
			name: "interactions",
			run: func(prefix string) error {
				return d1.InsertInteraction(ctx, proto.Interaction{
					ID:        prefix + "-ix",
					MachineID: "m1",
					SessionID: "s1",
					Kind:      "permission",
					CreatedAt: now,
				})
			},
		},
		{
			name: "inbox_items",
			run: func(prefix string) error {
				return d1.PutInboxItem(ctx, prefix+"-inbox", []byte(`{"id":"1"}`), now, nil)
			},
		},
		{
			name: "logical_conversations",
			run: func(prefix string) error {
				return d1.AdoptConversation(ctx, "m1", prefix+"-sess", prefix+"-seg", "claude", "h1")
			},
		},
	}

	// 1) Observe mode (default): counts ObservedStaleTotal, logs rate-limited once per minute, allows writes.
	d1.SetWriterFenceMode(WriterFenceModeObserve)
	var logMu sync.Mutex
	var logLines int
	d1.SetWriterFenceLogf(func(string, ...any) {
		logMu.Lock()
		logLines++
		logMu.Unlock()
	})
	for _, tc := range sixTableWrites {
		if err := tc.run("obs"); err != nil {
			t.Fatalf("[observe] %s write failed: %v", tc.name, err)
		}
	}
	stats := d1.WriterFenceStats()
	if stats.ObservedStaleTotal != int64(len(sixTableWrites)) {
		t.Fatalf("[observe] ObservedStaleTotal = %d, want %d", stats.ObservedStaleTotal, len(sixTableWrites))
	}
	logMu.Lock()
	gotLogs := logLines
	logMu.Unlock()
	if gotLogs != 1 {
		t.Fatalf("[observe] rate-limited log lines = %d, want 1", gotLogs)
	}

	// 2) Enforce mode: ALL 6 tables reject stale writer with ErrWriterLeaseLost and roll back.
	d1.SetWriterFenceMode(WriterFenceModeEnforce)
	for _, tc := range sixTableWrites {
		err := tc.run("enf")
		if !errors.Is(err, ErrWriterLeaseLost) {
			t.Fatalf("[enforce] %s write err = %v, want ErrWriterLeaseLost", tc.name, err)
		}
	}
	stats = d1.WriterFenceStats()
	if stats.EnforcedStaleTotal != int64(len(sixTableWrites)) {
		t.Fatalf("[enforce] EnforcedStaleTotal = %d, want %d", stats.EnforcedStaleTotal, len(sixTableWrites))
	}

	// Confirm enforced writes were rolled back (none of the "enf-*" rows exist).
	if st, err := d2.SendState(ctx, "enf-msg"); err != nil || st != "" {
		t.Fatalf("enforced sent_messages row leaked: state=%q err=%v", st, err)
	}
	if rec, err := d2.InteractionRecord(ctx, "enf-ix"); err != nil || rec != nil {
		t.Fatalf("enforced interactions row leaked: rec=%+v err=%v", rec, err)
	}

	// 3) W5-1 Forward Hook #6: observe mode MUST remain 100% fail-closed on any error other than ErrWriterLeaseLost
	// (simulating future ErrWriterLeaseProbation).
	errSimulatedProbation := errors.New("manager writer lease in probation")
	d1.SetWriterFenceMode(WriterFenceModeObserve)
	d1.writerFence.mu.Lock()
	d1.writerFence.checkHook = func(context.Context, pgx.Tx, *ManagerWriterLease) error {
		return errSimulatedProbation
	}
	d1.writerFence.mu.Unlock()
	t.Cleanup(func() {
		d1.writerFence.mu.Lock()
		d1.writerFence.checkHook = nil
		d1.writerFence.mu.Unlock()
	})
	if err := d1.OutboxAdd(ctx, OutboxItem{
		ID: "probation-outbox", Kind: "push", Body: []byte(`{"ok":true}`), CreatedAt: now,
	}, 100, now.Add(-time.Hour)); !errors.Is(err, errSimulatedProbation) {
		t.Fatalf("observe mode softened non-ErrWriterLeaseLost error: got %v, want %v", err, errSimulatedProbation)
	}
	d1.writerFence.mu.Lock()
	d1.writerFence.checkHook = nil
	d1.writerFence.mu.Unlock()

	// 4) HubSet auto-allows sent_messages writes with zero writer-lease check.
	hubDB := connectTestDB(t)
	hubDB.sets = HubSet
	hubDB.SetWriterLease(l1) // stale lease ignored on HubSet
	hubDB.SetWriterFenceMode(WriterFenceModeEnforce)
	if _, err := hubDB.ClaimSend(ctx, "hub-msg", "m1", "s1"); err != nil {
		t.Fatalf("HubSet ClaimSend should auto-allow: %v", err)
	}
	if got := hubDB.WriterFenceStats().CheckedTotal; got != 0 {
		t.Fatalf("HubSet CheckedTotal = %d, want 0", got)
	}
}

func TestWriterFenceForKeyShareBlocksTakeoverUntilCommit(t *testing.T) {
	d1 := open(t)
	d2 := connectTestDB(t)
	ctx := t.Context()

	l1, err := d1.AcquireManagerWriterLease(ctx, "mgr-1", 10*time.Second)
	if err != nil || l1 == nil {
		t.Fatalf("acquire l1: lease=%+v err=%v", l1, err)
	}
	d1.SetWriterLease(l1)

	inTx := make(chan struct{})
	releaseTx := make(chan struct{})
	txDone := make(chan error, 1)
	go func() {
		txDone <- d1.fencedWriteTx(ctx, "manager_outbox", func(txCtx context.Context, tx pgx.Tx) error {
			close(inTx)
			<-releaseTx
			return nil
		})
	}()

	select {
	case <-inTx:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for fencedWriteTx to acquire FOR KEY SHARE")
	}

	// While d1 holds FOR KEY SHARE on manager_writer_leases, d2's TakeoverManagerWriterLease (FOR UPDATE) must block.
	takeoverDone := make(chan error, 1)
	go func() {
		_, err := d2.TakeoverManagerWriterLease(ctx, "mgr-2", 10*time.Second)
		takeoverDone <- err
	}()

	waitBlocked := time.NewTimer(100 * time.Millisecond)
	defer waitBlocked.Stop()
	select {
	case err := <-takeoverDone:
		close(releaseTx)
		t.Fatalf("takeover completed while FOR KEY SHARE was still held (err=%v)", err)
	case <-waitBlocked.C:
	}

	// Releasing d1's fencedWriteTx unblocks d2's takeover immediately.
	close(releaseTx)
	if err := <-txDone; err != nil {
		t.Fatalf("fencedWriteTx err = %v", err)
	}
	select {
	case err := <-takeoverDone:
		if err != nil {
			t.Fatalf("takeover after FOR KEY SHARE release err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for takeover after FOR KEY SHARE release")
	}
}

func TestFinishSettingInteractionRejectsWriterLeaseKeyAndSavepointPropagatesWriterTx(t *testing.T) {
	d := open(t)
	ctx := t.Context()

	l1, err := d.AcquireManagerWriterLease(ctx, "mgr-1", 10*time.Second)
	if err != nil || l1 == nil {
		t.Fatalf("acquire l1: lease=%+v err=%v", l1, err)
	}
	d.SetWriterLease(l1)

	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := d.InsertInteraction(ctx, proto.Interaction{
		ID:        "ix-lease-key",
		MachineID: "m1",
		SessionID: "s1",
		Kind:      "permission",
		CreatedAt: now,
		ExpiresAt: now.Add(time.Hour),
	}); err != nil {
		t.Fatalf("InsertInteraction: %v", err)
	}
	if _, err := d.FinishSettingInteraction(ctx, "ix-lease-key", "approved", proto.Resolution{Action: "allow"}, &ApprovedSetting{
		Key:    ManagerWriterLeaseKey,
		Value:  map[string]any{"epoch": 999},
		Before: "",
	}); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("FinishSettingInteraction on ManagerWriterLeaseKey err = %v, want ErrWriterLeaseLost", err)
	}

	// Verify *writerTx.Begin preserves *writerTx type and checked state across savepoints,
	// without leaking unchecked savepoint checks back to the parent on rollback.
	err = d.pool.txFunc(ctx, pgx.TxOptions{}, func(txCtx context.Context, rawTx pgx.Tx) error {
		parent := &writerTx{Tx: rawTx, db: d, lease: l1}
		sub, err := parent.Begin(txCtx)
		if err != nil {
			return err
		}
		subWTx, ok := sub.(*writerTx)
		if !ok {
			t.Fatalf("sub tx type = %T, want *writerTx", sub)
		}
		if err := d.checkWriterLeaseTx(txCtx, subWTx, l1); err != nil {
			return err
		}
		if !subWTx.checked {
			t.Fatal("subWTx.checked should be true after checkWriterLeaseTx")
		}
		if err := subWTx.Rollback(txCtx); err != nil {
			return err
		}
		if parent.checked {
			t.Fatal("parent.checked must remain false after rolled-back savepoint")
		}
		// Now check parent and verify child inherits checked=true (zero duplicate roundtrip).
		if err := d.checkWriterLeaseTx(txCtx, parent, l1); err != nil {
			return err
		}
		sub2, err := parent.Begin(txCtx)
		if err != nil {
			return err
		}
		defer func() { _ = sub2.Rollback(txCtx) }()
		if sub2WTx, ok := sub2.(*writerTx); !ok || !sub2WTx.checked {
			t.Fatalf("sub2 = %T (checked=%v), want *writerTx checked=true", sub2, ok && sub2WTx.checked)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("savepoint writerTx test: %v", err)
	}
}
