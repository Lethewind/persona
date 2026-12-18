//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestNotificationsLogRecordsNotifyUserAndAcks(t *testing.T) {
	hub := newFakeHub()
	hub.sessions = map[string][]proto.Session{
		"mac": {{MachineID: "mac", SessionID: "chat-1", Title: "Release notes", Assistant: true}},
	}
	s := newTestService(t, hub)
	ctx := context.Background()

	// Record a notify_user tool call.
	res := s.Tool(ctx, ToolCall{
		Name:      "notify_user",
		Arguments: json.RawMessage(`{"title":"Build green","body":"Canary deployment finished"}`),
		MachineID: "mac",
		SessionID: "chat-1",
	})
	if res.IsError {
		t.Fatalf("notify_user failed: %+v", res)
	}

	// Extension tokens must be denied access.
	extReq := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications", nil)
	extReq.Header.Set(RoleHeader, roleExtension)
	extRec := httptest.NewRecorder()
	s.ServeHTTP(extRec, extReq)
	if extRec.Code != http.StatusForbidden {
		t.Fatalf("extension GET status = %d, want 403", extRec.Code)
	}

	// Full-access client reads the persisted notification.
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET notifications status = %d body=%s", rec.Code, rec.Body.String())
	}
	var list assistantwire.NotificationsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(list.Notifications) != 1 {
		t.Fatalf("got %d notifications, want 1: %+v", len(list.Notifications), list.Notifications)
	}
	got := list.Notifications[0]
	if got.Kind != assistantwire.NotificationKindNotifyUser || got.Title != "Build green" || got.Body != "Canary deployment finished" {
		t.Fatalf("unexpected notification: %+v", got)
	}
	if string(got.MachineID) != "mac" || string(got.SessionID) != "chat-1" || got.ConversationTitle != "Release notes" {
		t.Fatalf("unexpected link metadata: %+v", got)
	}
	if got.Ack.State != assistantwire.NotificationAckUnhandled || !got.Ack.At.IsZero() {
		t.Fatalf("new notification should start unhandled, got ack=%+v", got.Ack)
	}

	// Reject invalid ack state with 400 Bad Request.
	badAckRec := httptest.NewRecorder()
	s.ServeHTTP(badAckRec, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/notifications/"+string(got.ID)+"/ack", strings.NewReader(`{"state":"bogus"}`)))
	if badAckRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid ack state status = %d, want 400 body=%s", badAckRec.Code, badAckRec.Body.String())
	}

	// Acknowledge it (omitted body defaults to state=handled), verify persistence across a fresh in-memory cache reload.
	ackRec := httptest.NewRecorder()
	s.ServeHTTP(ackRec, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/notifications/"+string(got.ID)+"/ack", nil))
	if ackRec.Code != http.StatusOK {
		t.Fatalf("POST ack status = %d body=%s", ackRec.Code, ackRec.Body.String())
	}
	var ackResp assistantwire.NotificationAckResponse
	if err := json.Unmarshal(ackRec.Body.Bytes(), &ackResp); err != nil {
		t.Fatalf("decode ack: %v", err)
	}
	if ackResp.Notification.Ack.State != assistantwire.NotificationAckHandled || ackResp.Notification.Ack.At.IsZero() {
		t.Fatalf("expected ack state=handled with timestamp after ack, got %+v", ackResp.Notification.Ack)
	}

	// Clear in-memory cache to prove state is loaded from the persistent store.
	s.notifs.mu.Lock()
	s.notifyLog().UnloadLocked()
	s.notifs.mu.Unlock()

	rec2 := httptest.NewRecorder()
	s.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("GET after reload status = %d", rec2.Code)
	}
	var list2 assistantwire.NotificationsResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &list2); err != nil {
		t.Fatalf("decode reloaded list: %v", err)
	}
	if len(list2.Notifications) != 1 || list2.Notifications[0].Ack.State != assistantwire.NotificationAckHandled || list2.Notifications[0].Ack.At.IsZero() {
		t.Fatalf("persisted ack lost after reload: %+v", list2.Notifications)
	}

	// Reopen (state=unhandled) clears handled state and timestamp.
	unackRec := httptest.NewRecorder()
	s.ServeHTTP(unackRec, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/notifications/"+string(got.ID)+"/ack", strings.NewReader(`{"state":"unhandled"}`)))
	if unackRec.Code != http.StatusOK {
		t.Fatalf("POST unack status = %d body=%s", unackRec.Code, unackRec.Body.String())
	}
	var unackResp assistantwire.NotificationAckResponse
	if err := json.Unmarshal(unackRec.Body.Bytes(), &unackResp); err != nil {
		t.Fatalf("decode unack: %v", err)
	}
	if unackResp.Notification.Ack.State != assistantwire.NotificationAckUnhandled || !unackResp.Notification.Ack.At.IsZero() {
		t.Fatalf("expected unhandled ack after state=unhandled, got %+v", unackResp.Notification.Ack)
	}
}

func TestNotificationsLogDeduplicatesLongRoutineRuns(t *testing.T) {
	ft := newFleetTest(t)
	s := ft.s
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	// Seed the node's reply before testing the single completion below.
	ft.d.setSessions("mac", []proto.Session{{
		MachineID: "mac",
		SessionID: "sess-long",
		Title:     "Deep audit",
		Assistant: true,
		Status:    proto.StatusDone,
		LastText:  "Deep audit completed with 0 regressions",
		UpdatedAt: now,
	}})

	longTask := schedule.Task{ID: "job-long", Title: "Deep audit", RunMachineID: "mac", RunSessionID: "sess-long"}
	legacyTask := schedule.Task{ID: "job-legacy", Title: "Legacy check", RunMachineID: "mac", RunSessionID: "sess-legacy"}
	s.fleetTakeSnapshot(Snapshot{Tasks: []assistantwire.TaskView{
		{ID: longTask.ID, Label: longTask.Title, RunMachineID: longTask.RunMachineID, RunSessionID: longTask.RunSessionID},
		{ID: legacyTask.ID, Label: legacyTask.Title, RunMachineID: legacyTask.RunMachineID, RunSessionID: legacyTask.RunSessionID},
	}})

	sc, err := s.schedule().LockedSchedule(ctx)
	if err != nil {
		t.Fatalf("lockedSchedule: %v", err)
	}
	sc.Tasks = []schedule.Task{longTask, legacyTask}
	sc.Runs = []schedule.ScheduleRun{
		// 20-minute routine run whose finish arrives via notifyFinishedNow well past the old 10m window.
		{
			ID:        "r-long",
			Kind:      "routine",
			RefID:     "job-long",
			Title:     "Deep audit",
			At:        now.Add(-20 * time.Minute),
			Status:    schedule.RunOK,
			MachineID: "mac",
			SessionID: "sess-long",
		},
		// Legacy routine run (no run_id on its persisted finish record) that finished 18m after start.
		{
			ID:        "r-legacy-1",
			Kind:      "routine",
			RefID:     "job-legacy",
			Title:     "Legacy check",
			At:        now.Add(-25 * time.Minute),
			Status:    schedule.RunOK,
			MachineID: "mac",
			SessionID: "sess-legacy",
		},
		// Subsequent run in the same session 2m after r-legacy-1 finished, with no notification of its own.
		{
			ID:        "r-legacy-2",
			Kind:      "routine",
			RefID:     "job-legacy",
			Title:     "Legacy check",
			At:        now.Add(-5 * time.Minute),
			Status:    schedule.RunOK,
			MachineID: "mac",
			SessionID: "sess-legacy",
		},
	}
	sc.Mu.Unlock()

	// Seed a legacy persisted routine_done record (empty RunID) 18m after r-legacy-1 started.
	s.notifs.mu.Lock()
	if err := s.notifyLog().LoadLocked(ctx); err != nil {
		s.notifs.mu.Unlock()
		t.Fatalf("LoadLocked: %v", err)
	}
	s.notifs.items = append(s.notifs.items, assistantwire.NotificationRecord{
		ID:        "ntf_legacy_long",
		Kind:      assistantwire.NotificationKindRoutinePush,
		Source:    "routine_done",
		Title:     "Legacy check",
		Body:      "Completed after 18 minutes",
		At:        now.Add(-7 * time.Minute),
		MachineID: "mac",
		SessionID: "sess-legacy",
		TaskID:    "job-legacy",
		TaskTitle: "Legacy check",
		Ack:       assistantwire.UnhandledNotificationAck(),
	})
	if err := s.notifyLog().SaveLocked(ctx, now); err != nil {
		s.notifs.mu.Unlock()
		t.Fatalf("SaveLocked: %v", err)
	}
	s.notifs.mu.Unlock()

	// Simulate the 20-minute turn for r-long starting right after r-long.At and finishing now.
	tb := s.turnsBook()
	tb.Working("mac/sess-long", now.Add(-20*time.Minute+5*time.Second))
	gen := tb.Ended("mac/sess-long", now.Add(-time.Minute), false)
	s.notifyFinishedNow("mac", "sess-long", gen, s.notifyTimings(), supervisionEnd{})
	// The routine's record is written once the hub has answered its push (off the caller's way).
	waitFor(t, "the routine's notification", func() bool {
		s.notifs.mu.Lock()
		defer s.notifs.mu.Unlock()
		for _, it := range s.notifs.items {
			if it.Source == "routine_done" && string(it.SessionID) == "sess-long" {
				return true
			}
		}
		return false
	})

	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET notifications status = %d body=%s", rec.Code, rec.Body.String())
	}
	var list assistantwire.NotificationsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode: %v", err)
	}

	// Expect exactly 3 entries:
	// 1. routine_done for r-long (linked by RunID, no duplicate run:r-long)
	// 2. run:r-legacy-2 (uncovered subsequent run, not masked by r-legacy-1's finish record)
	// 3. ntf_legacy_long (legacy record covering r-legacy-1 at +18m, no duplicate run:r-legacy-1)
	if len(list.Notifications) != 3 {
		t.Fatalf("got %d notifications, want 3: %+v", len(list.Notifications), list.Notifications)
	}
	var sawLongDone, sawLegacyDone, sawLegacy2 bool
	for _, it := range list.Notifications {
		switch {
		case it.Source == "routine_done" && string(it.SessionID) == "sess-long":
			sawLongDone = true
			if string(it.RunID) != "r-long" || string(it.TaskID) != "job-long" || it.RunStatus != assistantwire.NotificationRunStatusOK {
				t.Fatalf("routine_done for long run missing run linkage: %+v", it)
			}
		case string(it.ID) == "run:r-long":
			t.Fatalf("long routine run duplicated as fallback run:r-long: %+v", list.Notifications)
		case string(it.ID) == "run:r-legacy-1":
			t.Fatalf("legacy long routine run duplicated as fallback run:r-legacy-1: %+v", list.Notifications)
		case string(it.ID) == "ntf_legacy_long":
			sawLegacyDone = true
		case string(it.ID) == "run:r-legacy-2":
			sawLegacy2 = true
		}
	}
	if !sawLongDone || !sawLegacyDone || !sawLegacy2 {
		t.Fatalf("unexpected notification set (long=%v legacy=%v legacy2=%v): %+v", sawLongDone, sawLegacyDone, sawLegacy2, list.Notifications)
	}
}
