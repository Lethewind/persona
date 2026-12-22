package notifylog

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestOutboxSettlementArrivingBeforeRecordIsMerged(t *testing.T) {
	log := newTestLog(t)
	ctx := context.Background()
	log.SettleOutbox(ctx, []assistantwire.OutboxNotificationResult{{ID: "ntf_early", Result: assistantwire.NotifyResult{OK: true, Held: true, Reason: "quiet"}}})
	log.Record(ctx, assistantwire.NotificationRecord{ID: "ntf_early", Title: "Queued notice", At: time.Now()}, false)
	got := listNotificationsForTest(t, log)["ntf_early"]
	if !got.Held || got.HeldReason != "quiet" {
		t.Fatalf("early replay outcome was lost: %+v", got)
	}
}

func TestOutboxSettlementUpdatesExistingRecordOnce(t *testing.T) {
	log := newTestLog(t)
	ctx := context.Background()
	log.Record(ctx, assistantwire.NotificationRecord{ID: "ntf_1", Title: "Queued notice", Body: "Keep this text", At: time.Now()}, false)
	ackNotificationForTest(t, log, "ntf_1", "handled")
	before := listNotificationsForTest(t, log)["ntf_1"]
	changedBefore := log.h.changed

	held := assistantwire.OutboxNotificationResult{ID: "ntf_1", Result: assistantwire.NotifyResult{OK: true, Held: true, Reason: "quiet"}}
	log.SettleOutbox(ctx, []assistantwire.OutboxNotificationResult{held})
	got := listNotificationsForTest(t, log)["ntf_1"]
	if !got.Held || got.HeldReason != "quiet" || got.Body != before.Body || got.Ack != before.Ack {
		t.Fatalf("settled record = %+v, before %+v", got, before)
	}
	if log.h.changed != changedBefore+1 {
		t.Fatalf("change notifications = %d, want one new notification", log.h.changed-changedBefore)
	}
	log.SettleOutbox(ctx, []assistantwire.OutboxNotificationResult{held})
	if log.h.changed != changedBefore+1 {
		t.Fatal("idempotent settlement broadcast another change")
	}

	log.SettleOutbox(ctx, []assistantwire.OutboxNotificationResult{{ID: "ntf_1", Result: assistantwire.NotifyResult{OK: true}}})
	got = listNotificationsForTest(t, log)["ntf_1"]
	if got.Held || got.HeldReason != "" {
		t.Fatalf("allowed replay did not clear the queued hold: %+v", got)
	}
}

func TestOutboxReceiptKeepsADeliveryDropReason(t *testing.T) {
	log := newTestLog(t)
	id := assistantwire.NotificationID("ntf_muted")
	log.Record(t.Context(), assistantwire.NotificationRecord{ID: id, Title: "Notice"}, false)
	err := log.SettleOutbox(t.Context(), []assistantwire.OutboxNotificationResult{{ID: id, Result: assistantwire.NotifyResult{OK: true, Reason: "muted"}}})
	got := listNotificationsForTest(t, log)[string(id)]
	if err != nil || got.Held || got.HeldReason != "muted" {
		t.Fatalf("delivery drop not recorded: %+v, %v", got, err)
	}
}

func TestOutboxReceiptSurvivesAnUnchangedRetryAfterWriteFailure(t *testing.T) {
	log := newTestLog(t)
	ctx := t.Context()
	log.Record(ctx, assistantwire.NotificationRecord{ID: "ntf_write", Title: "Notice", At: time.Now()}, false)
	store := log.h.MemStore()
	receipt := []assistantwire.OutboxNotificationResult{{ID: "ntf_write", Result: assistantwire.NotifyResult{OK: true, Held: true, Reason: "quiet"}}}
	store.FailPuts(errors.New("store unavailable"))
	log.SettleOutbox(ctx, receipt)
	store.FailPuts(nil)
	log.SettleOutbox(ctx, receipt)
	var persisted persistedNotifications
	if _, err := store.Setting(ctx, notificationsKey, &persisted); err != nil || len(persisted.Items) != 1 || !persisted.Items[0].Held {
		t.Fatalf("receipt never reached storage: %+v, %v", persisted, err)
	}
}

func TestPendingOutboxRefreshDoesNotEvictAnotherReceipt(t *testing.T) {
	log := newTestLog(t)
	now := time.Now()
	hold := assistantwire.NotifyResult{OK: true, Held: true, Reason: "quiet"}
	log.rememberPendingOutboxLocked("oldest", hold, now.Add(-time.Second))
	for i := 1; i < maxNotificationRecords; i++ {
		log.rememberPendingOutboxLocked(fmt.Sprint(i), hold, now)
	}
	log.rememberPendingOutboxLocked("1", hold, now.Add(time.Second))
	if len(log.pendingOutbox) != maxNotificationRecords || !log.pendingOutbox["oldest"].result.Held {
		t.Fatalf("refresh evicted an unrelated entry: %d receipts", len(log.pendingOutbox))
	}
}

func TestPendingOutboxReceiptExpiresBeforeALateRecord(t *testing.T) {
	log := newTestLog(t)
	log.rememberPendingOutboxLocked("ntf_old", assistantwire.NotifyResult{OK: true, Held: true, Reason: "quiet"},
		time.Now().Add(-pendingOutboxResultMaxAge-time.Second))
	log.Record(t.Context(), assistantwire.NotificationRecord{ID: "ntf_old", Title: "Notice"}, false)
	got := listNotificationsForTest(t, log)["ntf_old"]
	if got.Held || got.HeldReason != "" || len(log.pendingOutbox) != 0 {
		t.Fatalf("expired receipt changed the late record: %+v", got)
	}
}

func TestOutboxReceiptAndRecordCanArriveTogether(t *testing.T) {
	log := newTestLog(t)
	var wg sync.WaitGroup
	for i := range 64 {
		id := assistantwire.NotificationID(fmt.Sprintf("ntf_%d", i))
		wg.Go(func() {
			log.Record(t.Context(), assistantwire.NotificationRecord{ID: id, Title: "Notice"}, false)
		})
		wg.Go(func() {
			log.SettleOutbox(t.Context(), []assistantwire.OutboxNotificationResult{{ID: id, Result: assistantwire.NotifyResult{OK: true, Held: true, Reason: "quiet"}}})
		})
	}
	wg.Wait()
	got := listNotificationsForTest(t, log)
	if len(got) != 64 || len(log.pendingOutbox) != 0 {
		t.Fatalf("recorded %d, pending %d", len(got), len(log.pendingOutbox))
	}
	for _, record := range got {
		if !record.Held || record.HeldReason != "quiet" {
			t.Fatalf("lost receipt for %s: %+v", record.ID, record)
		}
	}
}

func TestOutboxSettlementFailsClosedWithoutKnownOutcome(t *testing.T) {
	log := newTestLog(t)
	ctx := context.Background()
	log.Record(ctx, assistantwire.NotificationRecord{ID: "ntf_1", Title: "Queued notice", Held: true, HeldReason: "quiet"}, false)
	before := listNotificationsForTest(t, log)["ntf_1"]
	changedBefore := log.h.changed
	log.SettleOutbox(ctx, nil) // an older hub returned no outcomes
	log.SettleOutbox(ctx, []assistantwire.OutboxNotificationResult{
		{ID: "ntf_1", Result: assistantwire.NotifyResult{OK: true, Unknown: true}},
		{ID: "ntf_1"},
		{ID: "ntf_missing", Result: assistantwire.NotifyResult{OK: true}},
	})
	got := listNotificationsForTest(t, log)
	if len(got) != 1 || got["ntf_1"].Held != before.Held || got["ntf_1"].HeldReason != before.HeldReason {
		t.Fatalf("unknown outcomes changed the book: %+v", got)
	}
	if log.h.changed != changedBefore {
		t.Fatal("unknown outcomes broadcast a change")
	}
}
