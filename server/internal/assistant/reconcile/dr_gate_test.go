package reconcile

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

type stubDRReader struct {
	q   db.DRQuarantine
	err error
}

func (s *stubDRReader) GetManagerDRQuarantine(_ context.Context) (db.DRQuarantine, error) {
	return s.q, s.err
}

func TestDRGateFailClosedAndHotUnquarantine(t *testing.T) {
	var gate DRGate

	// 1. Read error fails closed.
	st := &stubDRReader{err: errors.New("db unreachable")}
	if !gate.LoadLocal(t.Context(), st, nil) || !gate.Active() {
		t.Fatal("LoadLocal error must fail closed into quarantine")
	}

	// 2. Active DB row stays quarantined even if hub says DRQuarantine=false.
	st.err = nil
	st.q = db.DRQuarantine{Active: true, Cause: db.DRQuarantineCausePromote, PromoteRef: "dr-1"}
	gate.LoadLocal(t.Context(), st, nil)
	if !gate.Active() {
		t.Fatal("expected active quarantine from DB row")
	}
	gate.SyncFromHub(t.Context(), st, false, nil)
	if !gate.Active() {
		t.Fatal("manager must stay quarantined while manager_dr_quarantine is still active")
	}

	// 3. Once DB is cleared and hub notifies DRQuarantine=false, gate hot-clears.
	st.q.Active = false
	if !gate.SyncFromHub(t.Context(), st, false, nil) || gate.Active() {
		t.Fatal("expected hot-resume once both DB and hub cleared quarantine")
	}

	// 4. Hub STONITH self-fence pushes DRQuarantine=true dynamically even when local DB is inactive.
	if !gate.SyncFromHub(t.Context(), st, true, nil) || !gate.Active() {
		t.Fatal("expected hub-signaled quarantine to activate immediately")
	}
}

func TestCheckDeletedBroadcastAndSelectOutboxBatch(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	items := []db.OutboxItem{
		{Seq: 1, ID: "stale-push", Kind: "push", Body: []byte(`{"id":"stale-push"}`), CreatedAt: now.Add(-48 * time.Hour)},
		{Seq: 2, ID: "fresh-push", Kind: "push", Body: []byte(`{"id":"fresh-push"}`), CreatedAt: now.Add(-time.Minute)},
		{Seq: 3, ID: "del-bc", Kind: "broadcast", Body: []byte(`{"type":"delta","conversation":"c-del"}`), CreatedAt: now.Add(-time.Minute)},
		{Seq: 4, ID: "ok-bc", Kind: "broadcast", Body: []byte(`{"type":"delta","conversation":"c-ok"}`), CreatedAt: now.Add(-time.Minute)},
	}
	send, stale, after, syncErr, err := SelectOutboxBatch(
		items, now, 24*time.Hour, 10*time.Minute, 1<<20, "push", "broadcast", nil,
		func() (map[string]bool, error) { return map[string]bool{}, nil },
		func(n assistantwire.Notification) (assistantwire.Notification, bool) {
			return n, true
		},
		func(body []byte) (bool, error) {
			return CheckDeletedBroadcast(body, func(ev string) bool { return ev == "delta" }, func(conv string) error {
				if conv == "c-del" {
					return &rpc.Error{Code: "conversation_deleted"}
				}
				return nil
			})
		},
	)
	if err != nil || syncErr != nil {
		t.Fatalf("unexpected error: err=%v syncErr=%v", err, syncErr)
	}
	if after != 4 || len(stale) != 2 || len(send) != 2 {
		t.Fatalf("unexpected batch result: after=%d stale=%v send=%d", after, stale, len(send))
	}

	// Regression: invalid JSON sync-notice push is dropped as stale BEFORE calling activeSync(),
	// and prevSyncErr is preserved across pages without re-calling activeSync().
	syncCalls := 0
	badSyncItems := []db.OutboxItem{
		{Seq: 10, ID: connectorwire.SyncNoticePrefix + "corrupt", Kind: "push", Body: []byte(`{not-json`), CreatedAt: now.Add(-time.Minute)},
	}
	_, stale2, _, syncErr2, err := SelectOutboxBatch(
		badSyncItems, now, 24*time.Hour, 10*time.Minute, 1<<20, "push", "broadcast", nil,
		func() (map[string]bool, error) { syncCalls++; return nil, errors.New("should not run") },
		func(n assistantwire.Notification) (assistantwire.Notification, bool) { return n, true },
		func([]byte) (bool, error) { return false, nil },
	)
	if err != nil || syncErr2 != nil || syncCalls != 0 || len(stale2) != 1 {
		t.Fatalf("corrupt push must drop before activeSync: err=%v syncErr=%v syncCalls=%d stale=%v", err, syncErr2, syncCalls, stale2)
	}
	prevErr := errors.New("sync store offline")
	validSyncItems := []db.OutboxItem{
		{Seq: 11, ID: connectorwire.SyncNoticePrefix + "ok", Kind: "push", Body: []byte(`{"id":"sync"}`), CreatedAt: now.Add(-time.Minute)},
	}
	send3, stale3, _, syncErr3, err := SelectOutboxBatch(
		validSyncItems, now, 24*time.Hour, 10*time.Minute, 1<<20, "push", "broadcast", prevErr,
		func() (map[string]bool, error) { syncCalls++; return nil, nil },
		func(n assistantwire.Notification) (assistantwire.Notification, bool) { return n, true },
		func([]byte) (bool, error) { return false, nil },
	)
	if err != nil || !errors.Is(syncErr3, prevErr) || syncCalls != 0 || len(send3) != 0 || len(stale3) != 0 {
		t.Fatalf("prevSyncErr must be preserved across pages: err=%v syncErr=%v syncCalls=%d send=%d stale=%v", err, syncErr3, syncCalls, len(send3), len(stale3))
	}
}
