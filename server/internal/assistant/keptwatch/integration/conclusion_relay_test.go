package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func seedConclusionLaterAndCarry(t *testing.T, st *instrumentedLaterStore, conv, text, onceID, clientMsgID string) {
	t.Helper()
	now := time.Now().UTC()
	item := map[string]any{
		"from":       scheduledrun.CardRoutineDone,
		"tool":       scheduledrun.CardRoutineDone,
		"from_title": "Check",
		"text":       text,
		"once_id":    onceID,
		"at":         now,
		"queued_at":  now,
	}
	payload, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("marshal conclusion payload: %v", err)
	}
	if _, err := st.AppendRelayLater(context.Background(), db.RelayLaterRow{
		ConversationID: conv,
		QueuedAt:       now,
		Payload:        payload,
	}, nil); err != nil {
		t.Fatalf("AppendRelayLater: %v", err)
	}
	if clientMsgID == "" {
		return
	}
	carryPayload, err := json.Marshal(map[string]any{
		"text":  text,
		"at":    now,
		"items": []map[string]any{item},
	})
	if err != nil {
		t.Fatalf("marshal carry payload: %v", err)
	}
	key := keptwatch.CarryKey(conv, keptwatch.OwnerOnce(clientMsgID))
	if err := st.PutRelayLaterSend(context.Background(), db.RelayLaterSendRow{
		CarryKey:       key,
		ConversationID: conv,
		OwnerScoped:    true,
		ReservedAt:     now,
		ExpiresAt:      now.Add(time.Hour),
		Payload:        carryPayload,
	}); err != nil {
		t.Fatalf("PutRelayLaterSend: %v", err)
	}
}

func initScheduleComponent(t *testing.T, svc *assistant.Service) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/tasks", nil)
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/assistant/tasks = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestRelayLaterOwnerOutcomeMarksConclusionRelayedAndPersistsConsumedFallback(t *testing.T) {
	ctx := context.Background()
	st := newInstrumentedLaterStore()
	if err := st.PutSetting(ctx, "assistant.settings", map[string]any{"main": "conv1"}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	if err := st.PutSetting(ctx, schedule.RunsKey, []schedule.ScheduleRun{{
		ID: "run-owner-consume", RefID: "t1", Title: "Check", Status: schedule.RunOK,
		Phase: assistantwire.ScheduleSucceeded, SessionID: "side-1",
	}}); err != nil {
		t.Fatalf("seed runs: %v", err)
	}
	seedConclusionLaterAndCarry(t, st, "conv1", "Routine finished.", scheduledrun.CardRoutineDone+":conclusion:run-owner-consume", "owner-consume-1")

	mainSess := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"}
	svc, _ := newTestService(st, mainSess)
	initScheduleComponent(t, svc)

	// 1. R12: owner delivery confirmation durably marks ConclusionRelayed=true on ScheduleRun and clears Later.
	svc.ConversationSent(ctx, assistant.ConversationSent{
		MachineID: "server", SessionID: "conv1", ClientMsgID: "owner-consume-1",
		Outcome: assistantwire.ConversationDelivered,
	})
	var persisted []schedule.ScheduleRun
	if _, err := st.Setting(ctx, schedule.RunsKey, &persisted); err != nil {
		t.Fatalf("read persisted runs: %v", err)
	}
	if len(persisted) != 1 || !persisted[0].ConclusionRelayed {
		t.Fatalf("R12: relayLaterOwnerOutcome did not durably mark ConclusionRelayed=true: %+v", persisted)
	}
	if got := st.itemsForConv("conv1"); len(got) != 0 {
		t.Fatalf("R12: expected Later[conv1] settled after delivery, got %d items", len(got))
	}

	// 2. P2-01: when schedule marker persistence fails (run missing), durable ConsumedConclusions
	// is persisted in assistant.relay before removing the item from Later.
	once2 := scheduledrun.CardRoutineDone + ":conclusion:run-unpersisted"
	seedConclusionLaterAndCarry(t, st, "conv1", "Second routine.", once2, "owner-consume-2")
	svc2, _ := newTestService(st, mainSess)
	initScheduleComponent(t, svc2)
	svc2.ConversationSent(ctx, assistant.ConversationSent{
		MachineID: "server", SessionID: "conv1", ClientMsgID: "owner-consume-2",
		Outcome: assistantwire.ConversationDelivered,
	})
	var relayDoc struct {
		ConsumedConclusions map[string]time.Time `json:"consumed_conclusions"`
	}
	if _, err := st.Setting(ctx, testRelaySettingKey, &relayDoc); err != nil {
		t.Fatalf("read assistant.relay: %v", err)
	}
	if _, ok := relayDoc.ConsumedConclusions[once2]; !ok {
		t.Fatalf("P2-01: expected ConsumedConclusions[%q] in assistant.relay, got %+v", once2, relayDoc.ConsumedConclusions)
	}
	if got := st.itemsForConv("conv1"); len(got) != 0 {
		t.Fatalf("P2-01: expected Later[conv1] settled after fallback write, got %d items", len(got))
	}

	// 3. P2-01: if BOTH schedule marker persistence and assistant.relay write fail, retain the Later item
	// rather than deleting the last durable evidence of the conclusion.
	onceFail := scheduledrun.CardRoutineDone + ":conclusion:run-both-fail"
	seedConclusionLaterAndCarry(t, st, "conv1", "Unpersisted routine.", onceFail, "owner-consume-fail")
	st.mu.Lock()
	st.failSettingKey = map[string]error{testRelaySettingKey: errors.New("relay store unavailable")}
	st.mu.Unlock()
	svcFail, _ := newTestService(st, mainSess)
	initScheduleComponent(t, svcFail)
	svcFail.ConversationSent(ctx, assistant.ConversationSent{
		MachineID: "server", SessionID: "conv1", ClientMsgID: "owner-consume-fail",
		Outcome: assistantwire.ConversationDelivered,
	})
	st.mu.Lock()
	st.failSettingKey = nil
	st.mu.Unlock()
	if got := st.itemsForConv("conv1"); len(got) != 1 {
		t.Fatalf("P2-01: expected Later[conv1] item retained when both durable writes fail, got %d", len(got))
	}
	// Clear retained row before testing Deliver.
	if err := st.DeleteRelayLaterItems(ctx, []int64{st.itemsForConv("conv1")[0].ID}, []string{keptwatch.CarryKey("conv1", keptwatch.OwnerOnce("owner-consume-fail"))}); err != nil {
		t.Fatalf("cleanup retained row: %v", err)
	}

	// 4. P2-01 / Carbon P2-1: explicit Deliver atomically writes ConsumedConclusions inside PromoteRelayLater.
	once3 := scheduledrun.CardRoutineDone + ":conclusion:run-delivered-atomic"
	seedConclusionLaterAndCarry(t, st, "conv1", "Third routine.", once3, "")
	svc3, _ := newTestService(st, mainSess)
	if res := deliverRequest(svc3, "conv1", "full"); res.Code != http.StatusOK {
		t.Fatalf("deliverRequest = %d: %s", res.Code, res.Body.String())
	}
	relayDoc.ConsumedConclusions = nil
	if _, err := st.Setting(ctx, testRelaySettingKey, &relayDoc); err != nil {
		t.Fatalf("read assistant.relay after deliver: %v", err)
	}
	if _, ok := relayDoc.ConsumedConclusions[once3]; !ok {
		t.Fatalf("P2-01: expected ConsumedConclusions[%q] after PromoteRelayLater, got %+v", once3, relayDoc.ConsumedConclusions)
	}

	// M04: if ConsumedConclusions already committed before a crash left the Later row on disk, a restart
	// prunes the already-consumed conclusion instead of re-delivering it.
	onceCrash := scheduledrun.CardRoutineDone + ":conclusion:run-crash-reconcile"
	seedConclusionLaterAndCarry(t, st, "conv1", "Already delivered before crash.", onceCrash, "owner-consume-crash")
	st.mu.Lock()
	st.failSettle = errors.New("simulated crash after ConsumedConclusions save")
	st.mu.Unlock()
	svcCrash, _ := newTestService(st, mainSess)
	initScheduleComponent(t, svcCrash)
	svcCrash.ConversationSent(ctx, assistant.ConversationSent{
		MachineID: "server", SessionID: "conv1", ClientMsgID: "owner-consume-crash",
		Outcome: assistantwire.ConversationDelivered,
	})
	st.mu.Lock()
	st.failSettle = nil
	st.mu.Unlock()
	// Row is still on disk due to simulated crash, but ConsumedConclusions has committed it; Deliver after restart prunes it (0 delivered).
	svcAfterCrash, _ := newTestService(st, mainSess)
	if res := deliverRequest(svcAfterCrash, "conv1", "full"); res.Code != http.StatusOK {
		t.Fatalf("M04: deliverRequest after crash = %d: %s", res.Code, res.Body.String())
	}
	var deliverOut struct {
		Delivered int `json:"delivered"`
	}
	_ = json.Unmarshal(resBody(t, deliverRequest(svcAfterCrash, "conv1", "full")), &deliverOut)
	if got := st.itemsForConv("conv1"); len(got) != 0 {
		t.Fatalf("M04: consumed conclusion survived restart prune: %d rows", len(got))
	}

	// R9-14 + Carbon P2-1: even when MarkConclusionRelayed succeeds (or for schedule_failed conclusions),
	// ConsumedConclusions is recorded before SettleRelayLater so a failed settle still prunes on restart.
	if err := st.PutSetting(ctx, schedule.RunsKey, []schedule.ScheduleRun{{
		ID: "run-failed-crash", RefID: "t1", Title: "Check", Status: schedule.RunFailed,
		Phase: assistantwire.ScheduleFailed, SessionID: "side-2",
	}}); err != nil {
		t.Fatalf("seed failed run: %v", err)
	}
	onceFailed := scheduledrun.CardScheduleFailed + ":conclusion:run-failed-crash"
	seedConclusionLaterAndCarryWithTool(t, st, "conv1", scheduledrun.CardScheduleFailed, "Failure already delivered.", onceFailed, "owner-consume-fail-crash")
	st.mu.Lock()
	st.failSettle = errors.New("simulated settle failure after marker succeeded")
	st.mu.Unlock()
	svcFailCrash, _ := newTestService(st, mainSess)
	initScheduleComponent(t, svcFailCrash)
	svcFailCrash.ConversationSent(ctx, assistant.ConversationSent{
		MachineID: "server", SessionID: "conv1", ClientMsgID: "owner-consume-fail-crash",
		Outcome: assistantwire.ConversationDelivered,
	})
	st.mu.Lock()
	st.failSettle = nil
	st.mu.Unlock()
	var persistedFailed []schedule.ScheduleRun
	if _, err := st.Setting(ctx, schedule.RunsKey, &persistedFailed); err != nil {
		t.Fatalf("read persisted failed runs: %v", err)
	}
	if len(persistedFailed) != 1 || !persistedFailed[0].ConclusionRelayed {
		t.Fatalf("Carbon P2-1: expected schedule_failed conclusion to mark ConclusionRelayed=true: %+v", persistedFailed)
	}
	relayDoc.ConsumedConclusions = nil
	if _, err := st.Setting(ctx, testRelaySettingKey, &relayDoc); err != nil {
		t.Fatalf("read assistant.relay for R9-14: %v", err)
	}
	if _, ok := relayDoc.ConsumedConclusions[onceFailed]; !ok {
		t.Fatalf("R9-14: expected ConsumedConclusions[%q] even after MarkConclusionRelayed succeeded, got %+v", onceFailed, relayDoc.ConsumedConclusions)
	}
	svcAfterFailCrash, _ := newTestService(st, mainSess)
	if res := deliverRequest(svcAfterFailCrash, "conv1", "full"); res.Code != http.StatusOK {
		t.Fatalf("R9-14: deliverRequest after crash = %d: %s", res.Code, res.Body.String())
	}
	if got := st.itemsForConv("conv1"); len(got) != 0 {
		t.Fatalf("R9-14 / Carbon P2-1: consumed schedule_failed conclusion survived restart prune: %d rows", len(got))
	}
}

func seedConclusionLaterAndCarryWithTool(t *testing.T, st *instrumentedLaterStore, conv, tool, text, onceID, clientMsgID string) {
	t.Helper()
	now := time.Now().UTC()
	item := map[string]any{
		"from":       tool,
		"tool":       tool,
		"from_title": "Schedule",
		"text":       text,
		"once_id":    onceID,
		"at":         now,
		"queued_at":  now,
	}
	payload, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("marshal conclusion payload (%s): %v", tool, err)
	}
	if _, err := st.AppendRelayLater(context.Background(), db.RelayLaterRow{
		ConversationID: conv,
		QueuedAt:       now,
		Payload:        payload,
	}, nil); err != nil {
		t.Fatalf("AppendRelayLater(%s): %v", tool, err)
	}
	if clientMsgID == "" {
		return
	}
	carryPayload, err := json.Marshal(map[string]any{
		"text":  text,
		"at":    now,
		"items": []map[string]any{item},
	})
	if err != nil {
		t.Fatalf("marshal carry payload (%s): %v", tool, err)
	}
	key := keptwatch.CarryKey(conv, keptwatch.OwnerOnce(clientMsgID))
	if err := st.PutRelayLaterSend(context.Background(), db.RelayLaterSendRow{
		CarryKey:       key,
		ConversationID: conv,
		OwnerScoped:    true,
		ReservedAt:     now,
		ExpiresAt:      now.Add(time.Hour),
		Payload:        carryPayload,
	}); err != nil {
		t.Fatalf("PutRelayLaterSend(%s): %v", tool, err)
	}
}

func resBody(t *testing.T, rec *httptest.ResponseRecorder) []byte {
	t.Helper()
	return rec.Body.Bytes()
}
