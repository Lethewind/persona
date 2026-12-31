package main

import (
	"context"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func captureQuickRequest(mode, operation, text string, role string) *ext.ShortcutRequest {
	q := &wire.QuickRequest{Mode: mode, OperationID: wire.QuickOperationID(operation),
		Caller: &wire.QuickCaller{DeviceID: "phone-1", Role: role, Source: wire.QuickSourceShortcut,
			Installation: "installation-a", Owner: "owner-a"}}
	if text != "" {
		q.Input = &wire.QuickInput{Text: text}
	}
	return &ext.ShortcutRequest{ShortcutRunParams: wire.ShortcutRunParams{Quick: q}}
}

func TestCaptureQuickSaveReplayConflictAndReceiptRestart(t *testing.T) {
	store := newFixtureStore()
	service := newTestService(t, store)
	ctx := context.Background()
	first, err := service.quickSave(ctx, captureQuickRequest("execute", "operation-capture-0001", "remember this", "full"))
	if err != nil {
		t.Fatal(err)
	}
	receipt := first.Quick.Receipt
	if receipt == nil || receipt.Status != "committed" || receipt.Duplicate || receipt.ConfirmedAt.IsZero() {
		t.Fatalf("first receipt: %+v", receipt)
	}

	replay, err := service.quickSave(ctx, captureQuickRequest("execute", "operation-capture-0001", "remember this", "full"))
	if err != nil || !replay.Quick.Receipt.Duplicate || replay.Quick.Receipt.ReceiptID != receipt.ReceiptID {
		t.Fatalf("replay receipt=%+v err=%v", replay, err)
	}
	if _, err := service.quickSave(ctx, captureQuickRequest("execute", "operation-capture-0001", "changed text", "full")); err == nil {
		t.Fatal("same operation with different text accepted")
	}

	restarted := newTestService(t, store)
	got, err := restarted.quickSave(ctx, captureQuickRequest("receipt", "operation-capture-0001", "", "full"))
	if err != nil || got.Quick.Receipt.ReceiptID != receipt.ReceiptID || !got.Quick.Receipt.Duplicate {
		t.Fatalf("restart receipt=%+v err=%v", got, err)
	}
	if _, err := service.quickSave(ctx, captureQuickRequest("execute", "operation-capture-0002", "no watch", "answer")); err == nil {
		t.Fatal("answer device reached the full-only capture action")
	}
}

func TestCaptureQuickSnapshotHasCountsAndNoSensitiveText(t *testing.T) {
	store := newFixtureStore()
	service := newTestService(t, store)
	if _, err := service.Create(context.Background(), validCreate("operation-capture-0003", "sensitive body")); err != nil {
		t.Fatal(err)
	}
	res, err := service.quickSummary(context.Background(), &ext.ShortcutRequest{ShortcutRunParams: wire.ShortcutRunParams{
		Quick: &wire.QuickRequest{Mode: "snapshot", Caller: &wire.QuickCaller{DeviceID: "phone-1", Role: "full",
			Source: "shortcut", Installation: "installation-a", Owner: "owner-a"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	snapshot := res.Quick.Snapshot
	if snapshot == nil || len(snapshot.Metrics) != 4 || len(snapshot.Options) != 0 {
		t.Fatalf("snapshot: %+v", snapshot)
	}
	raw := ""
	for _, metric := range snapshot.Metrics {
		raw += metric.ID
	}
	if raw == "sensitive body" || len(raw) > 128 {
		t.Fatalf("snapshot leaked content: %q", raw)
	}
}

func TestCaptureQuickPrepareConflictKeepsTheOriginalAndExecuteRechecks(t *testing.T) {
	store := newFixtureStore()
	service := newTestService(t, store)
	ctx := context.Background()

	// Prepare before the first execute is a dry run and creates nothing.
	prepared, err := service.quickSave(ctx, captureQuickRequest("prepare", "operation-quick-conflict", "same text", "full"))
	if err != nil || prepared.Quick.Receipt != nil {
		t.Fatalf("prepare first = %+v err=%v", prepared, err)
	}
	if store.count(testScope) != 0 {
		t.Fatalf("prepare created rows: %d", store.count(testScope))
	}

	executed, err := service.quickSave(ctx, captureQuickRequest("execute", "operation-quick-conflict", "same text", "full"))
	if err != nil || executed.Quick.Receipt == nil || executed.Quick.Receipt.Duplicate {
		t.Fatalf("execute = %+v err=%v", executed, err)
	}
	// Once the row exists, prepare and execute with changed content both conflict, preserving content validation.
	if _, err := service.quickSave(ctx, captureQuickRequest("prepare", "operation-quick-conflict", "changed text", "full")); err == nil {
		t.Fatal("prepare accepted different content for one operation")
	}
	if _, err := service.quickSave(ctx, captureQuickRequest("execute", "operation-quick-conflict", "other text", "full")); err == nil {
		t.Fatal("execute accepted changed content after commit")
	}
	if store.count(testScope) != 1 {
		t.Fatalf("replays must keep one row: %d", store.count(testScope))
	}
}
