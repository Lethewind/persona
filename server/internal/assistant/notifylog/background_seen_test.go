package notifylog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type failingPutStore struct {
	*platformtest.MemStore
	onPut func() error
}

func (s *failingPutStore) PutSetting(ctx context.Context, key string, v any) error {
	if s.onPut != nil {
		if err := s.onPut(); err != nil {
			return err
		}
	}
	return s.MemStore.PutSetting(ctx, key, v)
}

func TestMarkBackgroundSeenMonotonicAndPersisted(t *testing.T) {
	tl := newTestLog(t)
	now := time.Now().UTC().Truncate(time.Second)
	t1 := now.Add(-10 * time.Minute)
	t0 := now.Add(-25 * time.Minute)

	postSeen := func(body string, user bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/notifications/seen", bytes.NewBufferString(body))
		if !user {
			req.Header.Set(assistantwire.RoleHeader, "answer")
		}
		return tl.serve(req)
	}

	// Non-owner callers are refused.
	if rr := postSeen(`{"surface":"main","session_id":"main-a","observed_at":"`+t1.Format(time.RFC3339)+`"}`, false); rr.Code != http.StatusForbidden {
		t.Fatalf("non-owner status = %d, want 403", rr.Code)
	}

	// Invalid surface returns 400.
	if rr := postSeen(`{"surface":"unknown","observed_at":"`+t1.Format(time.RFC3339)+`"}`, true); rr.Code != http.StatusBadRequest {
		t.Fatalf("invalid surface status = %d, want 400", rr.Code)
	}

	// Any future timestamp returns 400.
	if rr := postSeen(`{"surface":"main","session_id":"main-a","observed_at":"`+now.Add(30*time.Second).Format(time.RFC3339)+`"}`, true); rr.Code != http.StatusBadRequest {
		t.Fatalf("near-future status = %d, want 400", rr.Code)
	}

	// First advance succeeds and broadcasts NotificationsChanged.
	rr := postSeen(`{"surface":"routines","observed_at":"`+t1.Format(time.RFC3339)+`"}`, true)
	if rr.Code != http.StatusOK {
		t.Fatalf("advance status = %d, body = %s", rr.Code, rr.Body.String())
	}
	var resp assistantwire.BackgroundSeenResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !resp.Changed || !resp.BackgroundSeen.RoutinesSeenAt.Equal(t1) || !resp.BackgroundSeen.MainSeenAt.IsZero() {
		t.Fatalf("unexpected response: %+v", resp)
	}

	// Per-conversation main watermark advances independently without marking other conversations seen.
	rrMain := postSeen(`{"surface":"main","session_id":"main-a","observed_at":"`+t1.Format(time.RFC3339Nano)+`"}`, true)
	if rrMain.Code != http.StatusOK {
		t.Fatalf("main advance status = %d, body = %s", rrMain.Code, rrMain.Body.String())
	}
	var respMain assistantwire.BackgroundSeenResponse
	if err := json.Unmarshal(rrMain.Body.Bytes(), &respMain); err != nil {
		t.Fatalf("decode main response: %v", err)
	}
	if !respMain.Changed || !respMain.BackgroundSeen.MainSeenBySession["main-a"].Equal(t1) {
		t.Fatalf("unexpected per-session response: %+v", respMain)
	}
	if _, other := respMain.BackgroundSeen.MainSeenBySession["main-b"]; other {
		t.Fatalf("main-b should remain unseen: %+v", respMain.BackgroundSeen.MainSeenBySession)
	}

	// Stale receipt does not regress watermark.
	rr2 := postSeen(`{"surface":"routines","observed_at":"`+t0.Format(time.RFC3339)+`"}`, true)
	if rr2.Code != http.StatusOK {
		t.Fatalf("stale status = %d", rr2.Code)
	}
	var resp2 assistantwire.BackgroundSeenResponse
	if err := json.Unmarshal(rr2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("decode stale response: %v", err)
	}
	if resp2.Changed || !resp2.BackgroundSeen.RoutinesSeenAt.Equal(t1) {
		t.Fatalf("stale receipt altered watermark: %+v", resp2)
	}

	// GET /api/v1/assistant/notifications echoes persisted background_seen, explicit unhandled_routine_count=0,
	// and BackgroundSeen() reads committed state back.
	getReq := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications", nil)
	getReq.Header.Set("X-Persona-User", "owner")
	getRR := httptest.NewRecorder()
	tl.mux.ServeHTTP(getRR, getReq)
	if getRR.Code != http.StatusOK {
		t.Fatalf("GET notifications status = %d", getRR.Code)
	}
	var listResp assistantwire.NotificationsResponse
	if err := json.Unmarshal(getRR.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode list response: %v", err)
	}
	if listResp.BackgroundSeen == nil || !listResp.BackgroundSeen.RoutinesSeenAt.Equal(t1) || !listResp.BackgroundSeen.MainSeenBySession["main-a"].Equal(t1) {
		t.Fatalf("list background_seen = %+v, want %v", listResp.BackgroundSeen, t1)
	}
	if listResp.UnhandledRoutineCount == nil || *listResp.UnhandledRoutineCount != 0 || listResp.ScheduleIncomplete {
		t.Fatalf("unexpected routine completeness fields: %+v", listResp)
	}
	if got := tl.BackgroundSeen(context.Background()); got == nil || !got.RoutinesSeenAt.Equal(t1) || !got.MainSeenBySession["main-a"].Equal(t1) {
		t.Fatalf("Component.BackgroundSeen = %+v, want %v", got, t1)
	}
}

func TestMarkBackgroundSeenDoesNotPublishUncommittedWatermarkOnWriteFailure(t *testing.T) {
	tl := newTestLog(t)
	now := time.Now().UTC().Truncate(time.Second)
	t1 := now.Add(-5 * time.Minute)
	var observedDuringWrite *assistantwire.BackgroundSeen
	store := &failingPutStore{
		MemStore: &platformtest.MemStore{},
		onPut: func() error {
			// Concurrent lock-free reader (GET /api/v1/assistant) runs while PutSetting is in flight.
			observedDuringWrite = tl.BackgroundSeen(context.Background())
			return errors.New("db write failed")
		},
	}
	tl.h.SetStore(store)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/notifications/seen",
		bytes.NewBufferString(`{"surface":"routines","observed_at":"`+t1.Format(time.RFC3339)+`"}`))
	rr := tl.serve(req)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("failed write status = %d, want 503", rr.Code)
	}
	if observedDuringWrite != nil && !observedDuringWrite.Empty() {
		t.Fatalf("uncommitted watermark leaked to concurrent lock-free reader: %+v", observedDuringWrite)
	}
	if after := tl.BackgroundSeen(context.Background()); after != nil && !after.Empty() {
		t.Fatalf("failed write retained watermark: %+v", after)
	}
}

func TestListNotificationsReportsRoutineUnhandledSeparatelyAndMarksScheduleIncomplete(t *testing.T) {
	tl := newTestLog(t)
	// Add a non-routine unhandled notify_user: UnhandledCount=1, UnhandledRoutineCount=0.
	*tl.items = append(*tl.items, assistantwire.NotificationRecord{
		ID:    "n-chat-1",
		Kind:  assistantwire.NotificationKindNotifyUser,
		Title: "Ordinary chat alert",
		At:    time.Now().UTC().Add(-time.Minute),
		Ack:   assistantwire.UnhandledNotificationAck(),
	})
	tl.loaded = true
	tl.publishViewLocked()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications?limit=1", nil)
	rr := tl.serve(req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET notifications status = %d", rr.Code)
	}
	var resp assistantwire.NotificationsResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.UnhandledCount != 1 || resp.UnhandledRoutineCount == nil || *resp.UnhandledRoutineCount != 0 || resp.ScheduleIncomplete {
		t.Fatalf("unexpected counts for non-routine alert: %+v", resp)
	}

	// When schedule cannot be read, ScheduleIncomplete must be true so clients never claim "All quiet".
	tl.h.sched = nil
	rr2 := tl.serve(httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications?limit=10", nil))
	if rr2.Code != http.StatusOK {
		t.Fatalf("GET notifications (no schedule) status = %d", rr2.Code)
	}
	var resp2 assistantwire.NotificationsResponse
	if err := json.Unmarshal(rr2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("decode 2: %v", err)
	}
	if !resp2.ScheduleIncomplete {
		t.Fatalf("expected ScheduleIncomplete=true when schedule unavailable, got %+v", resp2)
	}
}

func TestRunToNotificationUsesSummaryAndCompletedAt(t *testing.T) {
	started := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	finished := started.Add(4 * time.Minute)
	run := schedule.ScheduleRun{
		ID:          "run_summary_1",
		RefID:       "task_patrol",
		Title:       "Daily patrol",
		Status:      schedule.RunOK,
		Summary:     "All 4 checks passed with one minor note.",
		At:          started,
		CompletedAt: finished,
		MachineID:   "box",
		SessionID:   "sess-1",
	}
	rec := runToNotification(run, nil, nil, true)
	if rec.Body != "All 4 checks passed with one minor note." {
		t.Fatalf("Body = %q, want run summary", rec.Body)
	}
	if !rec.At.Equal(finished) {
		t.Fatalf("At = %v, want CompletedAt %v", rec.At, finished)
	}
	if !rec.Ack.Handled() {
		t.Fatalf("OK non-failed run should start handled, got %+v", rec.Ack)
	}
	// Ordinary consumers (useCompletedAt=false) preserve run.At verbatim.
	recDefault := runToNotification(run, nil, nil, false)
	if !recDefault.At.Equal(started) {
		t.Fatalf("default At = %v, want run.At %v", recDefault.At, started)
	}

	// Failed run prefers Error over Summary and starts unhandled.
	failed := run
	failed.Status = schedule.RunFailed
	failed.Error = "upstream timeout"
	recFail := runToNotification(failed, nil, nil, true)
	if recFail.Body != "upstream timeout" || recFail.Ack.Handled() {
		t.Fatalf("failed run = (%q, %+v), want error body & unhandled", recFail.Body, recFail.Ack)
	}
}

func TestListNotificationsPreservesUnhandledRoutineAcrossTruncationAndReconcilesRunAck(t *testing.T) {
	tl := newTestLog(t)
	now := time.Now().UTC().Truncate(time.Second)
	// Seed 1 older unhandled routine failure and 3 newer handled notifications.
	*tl.items = append(*tl.items,
		assistantwire.NotificationRecord{
			ID: "n-fail-old", Kind: assistantwire.NotificationKindRoutinePush, Source: "schedule_failed",
			TaskID: "t1", RunID: "run-fail-old", RunStatus: assistantwire.NotificationRunStatus(schedule.RunFailed),
			Title: "Old failure", Body: "disk full",
			At: now.Add(-10 * time.Minute), Ack: assistantwire.UnhandledNotificationAck(),
		},
		assistantwire.NotificationRecord{
			ID: "n-h1", Kind: assistantwire.NotificationKindNotifyUser,
			Title: "Handled 1", At: now.Add(-3 * time.Minute), Ack: assistantwire.HandledNotificationAck(now),
		},
		assistantwire.NotificationRecord{
			ID: "n-h2", Kind: assistantwire.NotificationKindNotifyUser,
			Title: "Handled 2", At: now.Add(-2 * time.Minute), Ack: assistantwire.HandledNotificationAck(now),
		},
		assistantwire.NotificationRecord{
			ID: "n-h3", Kind: assistantwire.NotificationKindNotifyUser,
			Title: "Handled 3", At: now.Add(-1 * time.Minute), Ack: assistantwire.HandledNotificationAck(now),
		},
	)
	tl.h.sched = &schedule.Schedule{
		Runs: []schedule.ScheduleRun{{
			ID: "run-fail-old", RefID: "t1", Title: "Old failure", Status: schedule.RunFailed,
			Phase: assistantwire.ScheduleFailed, Error: "disk full", At: now.Add(-10 * time.Minute),
		}},
	}
	tl.loaded = true
	tl.publishViewLocked()

	// Ordinary consumers without surface=routines keep exact newest-first ordering (R11).
	rrDefault := tl.serve(httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications?limit=2", nil))
	if rrDefault.Code != http.StatusOK {
		t.Fatalf("GET default status = %d", rrDefault.Code)
	}
	var respDefault assistantwire.NotificationsResponse
	if err := json.Unmarshal(rrDefault.Body.Bytes(), &respDefault); err != nil {
		t.Fatalf("decode default: %v", err)
	}
	if len(respDefault.Notifications) != 2 || respDefault.Notifications[0].ID != "n-h3" || respDefault.Notifications[1].ID != "n-h2" {
		t.Fatalf("ordinary limit=2 displaced newest notifications: %+v", respDefault.Notifications)
	}

	// With surface=routines and limit=2, the older unhandled routine failure MUST be returned with its real ID.
	rr := tl.serve(httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications?limit=2&surface=routines", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET status = %d", rr.Code)
	}
	var resp assistantwire.NotificationsResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	foundReal := false
	for _, rec := range resp.Notifications {
		if rec.ID == "n-fail-old" {
			foundReal = true
		}
	}
	if !foundReal {
		t.Fatalf("unhandled routine notification truncated out of surface=routines limit=2 response: %+v", resp.Notifications)
	}

	// Acknowledging synthetic run:<id> must also mark the underlying recorded notification handled atomically.
	ackReq := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/notifications/run:run-fail-old/ack",
		bytes.NewBufferString(`{"state":"handled"}`))
	ackRR := tl.serve(ackReq)
	if ackRR.Code != http.StatusOK {
		t.Fatalf("ack run:<id> status = %d body=%s", ackRR.Code, ackRR.Body.String())
	}
	rrAfter := tl.serve(httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications?limit=10", nil))
	var after assistantwire.NotificationsResponse
	if err := json.Unmarshal(rrAfter.Body.Bytes(), &after); err != nil {
		t.Fatalf("decode after: %v", err)
	}
	if after.UnhandledRoutineCount == nil || *after.UnhandledRoutineCount != 0 {
		t.Fatalf("unhandled_routine_count after run:<id> ack = %+v, want 0", after.UnhandledRoutineCount)
	}

	// Sessionless main seen receipt resolves authoritatively to host main conversation (or 400 when unknown).
	tSeen := now.Add(-time.Minute)
	tl.h.main = "main-resolved"
	rrSeen := tl.serve(httptest.NewRequest(http.MethodPost, "/api/v1/assistant/notifications/seen",
		bytes.NewBufferString(`{"surface":"main","observed_at":"`+tSeen.Format(time.RFC3339)+`"}`)))
	if rrSeen.Code != http.StatusOK {
		t.Fatalf("sessionless main seen with known main = %d body=%s", rrSeen.Code, rrSeen.Body.String())
	}
	var seenResp assistantwire.BackgroundSeenResponse
	if err := json.Unmarshal(rrSeen.Body.Bytes(), &seenResp); err != nil {
		t.Fatalf("decode seen: %v", err)
	}
	if !seenResp.BackgroundSeen.MainSeenBySession["main-resolved"].Equal(tSeen) || !seenResp.BackgroundSeen.MainSeenAt.IsZero() {
		t.Fatalf("expected server-resolved main session watermark, got %+v", seenResp.BackgroundSeen)
	}
	tl.h.main = ""
	rrBad := tl.serve(httptest.NewRequest(http.MethodPost, "/api/v1/assistant/notifications/seen",
		bytes.NewBufferString(`{"surface":"main","observed_at":"`+tSeen.Format(time.RFC3339)+`"}`)))
	if rrBad.Code != http.StatusBadRequest {
		t.Fatalf("sessionless main seen without known main = %d, want 400", rrBad.Code)
	}
}

func TestHandledProgressAlertDoesNotHideSubsequentFailedRunAndAckFailureIsAtomic(t *testing.T) {
	tl := newTestLog(t)
	now := time.Now().UTC().Truncate(time.Second)
	// Seed an expired item (which pruning drops during Save), a handled progress alert for run-prog-fail,
	// and a subsequent terminal failure on run-prog-fail (R09 + R10).
	*tl.items = append(*tl.items,
		assistantwire.NotificationRecord{
			ID: "n-expired", Kind: assistantwire.NotificationKindNotifyUser,
			Title: "Ancient", At: now.Add(-maxNotificationAge - time.Hour), Ack: assistantwire.HandledNotificationAck(now),
		},
		assistantwire.NotificationRecord{
			ID: "n-progress", Kind: assistantwire.NotificationKindNotifyUser, Source: "notify_user",
			TaskID: "t-prog", RunID: "run-prog-fail", Title: "Halfway progress",
			At: now.Add(-5 * time.Minute), Ack: assistantwire.HandledNotificationAck(now.Add(-4 * time.Minute)),
		},
	)
	tl.h.sched = &schedule.Schedule{
		Runs: []schedule.ScheduleRun{{
			ID: "run-prog-fail", RefID: "t-prog", Title: "Deploy check", Status: schedule.RunFailed,
			Phase: assistantwire.ScheduleFailed, Error: "crash after progress", At: now.Add(-6 * time.Minute),
		}},
	}
	tl.loaded = true
	tl.publishViewLocked()

	// R10: handled progress alert must NOT hide the terminal failure; synthetic run:<id> is synthesized as unhandled.
	rr := tl.serve(httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications?limit=10&surface=routines", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET status = %d", rr.Code)
	}
	var resp assistantwire.NotificationsResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.UnhandledRoutineCount == nil || *resp.UnhandledRoutineCount != 1 {
		t.Fatalf("unhandled_routine_count = %+v, want 1 (handled progress alert must not hide failed run)", resp.UnhandledRoutineCount)
	}
	foundSynth := false
	for _, rec := range resp.Notifications {
		if rec.ID == "run:run-prog-fail" && !rec.Ack.Handled() {
			foundSynth = true
		}
	}
	if !foundSynth {
		t.Fatalf("expected unhandled synthetic run:run-prog-fail, got %+v", resp.Notifications)
	}

	// R09: failed PutSetting during run:<id>/ack with expired items must NOT panic, must release mutex,
	// and must leave in-memory items and lock-free snapshot untouched.
	var failWrite bool
	failWrite = true
	fs := &failingPutStore{
		MemStore: &platformtest.MemStore{},
		onPut: func() error {
			if failWrite {
				return errors.New("disk full")
			}
			return nil
		},
	}
	tl.h.SetStore(fs)
	rrFail := tl.serve(httptest.NewRequest(http.MethodPost, "/api/v1/assistant/notifications/run:run-prog-fail/ack",
		bytes.NewBufferString(`{"state":"handled"}`)))
	if rrFail.Code != http.StatusServiceUnavailable {
		t.Fatalf("failed ack status = %d, want 503", rrFail.Code)
	}
	failWrite = false
	// Verify mutex was released and failed run is still unhandled.
	rrCheck := tl.serve(httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications?limit=10&surface=routines", nil))
	if rrCheck.Code != http.StatusOK {
		t.Fatalf("GET after failed ack = %d", rrCheck.Code)
	}
	var afterFail assistantwire.NotificationsResponse
	if err := json.Unmarshal(rrCheck.Body.Bytes(), &afterFail); err != nil {
		t.Fatalf("decode after fail: %v", err)
	}
	if afterFail.UnhandledRoutineCount == nil || *afterFail.UnhandledRoutineCount != 1 {
		t.Fatalf("failed ack mutated unhandled_routine_count to %+v, want 1", afterFail.UnhandledRoutineCount)
	}

	// B04: ordinary consumer (without surface=routines) keeps merge-base coverage behavior (no extra synthetic row).
	rrPlain := tl.serve(httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications?limit=10", nil))
	if rrPlain.Code != http.StatusOK {
		t.Fatalf("plain GET status = %d", rrPlain.Code)
	}
	var plain assistantwire.NotificationsResponse
	if err := json.Unmarshal(rrPlain.Body.Bytes(), &plain); err != nil {
		t.Fatalf("decode plain: %v", err)
	}
	for _, rec := range plain.Notifications {
		if rec.ID == "run:run-prog-fail" {
			t.Fatalf("B04: ordinary consumer synthesized extra failure row covered by recorded item: %+v", plain.Notifications)
		}
	}

	// Carbon P2-1: acknowledging a recorded failure notification mirrors into ackedRuns so eviction after 200
	// newer notifications never resurrects run:<id> as unhandled.
	tl2 := newTestLog(t)
	tl2.h.SetStore(&platformtest.MemStore{})
	tl2.h.sched = &schedule.Schedule{
		Runs: []schedule.ScheduleRun{{
			ID: "run-evict-fail", RefID: "t-evict", Title: "Nightly backup", Status: schedule.RunFailed,
			Phase: assistantwire.ScheduleFailed, Error: "timeout", At: now.Add(-10 * time.Minute),
		}},
	}
	*tl2.items = append(*tl2.items, assistantwire.NotificationRecord{
		ID: "ntf-fail-1", Kind: assistantwire.NotificationKindRoutinePush, Source: "schedule_failed",
		TaskID: "t-evict", RunID: "run-evict-fail", RunStatus: assistantwire.NotificationRunStatus(schedule.RunFailed),
		Title: "Nightly backup failed", At: now.Add(-9 * time.Minute), Ack: assistantwire.UnhandledNotificationAck(),
	})
	tl2.loaded = true
	tl2.publishViewLocked()

	ackNtf := tl2.serve(httptest.NewRequest(http.MethodPost, "/api/v1/assistant/notifications/ntf-fail-1/ack",
		bytes.NewBufferString(`{"state":"handled"}`)))
	if ackNtf.Code != http.StatusOK {
		t.Fatalf("ack recorded failure status = %d body=%s", ackNtf.Code, ackNtf.Body.String())
	}
	// Evict ntf-fail-1 from *tl2.items by replacing with 200 newer handled ordinary notices.
	tl2.mu.Lock()
	evicted := make([]assistantwire.NotificationRecord, 0, maxNotificationRecords)
	for i := 0; i < maxNotificationRecords; i++ {
		evicted = append(evicted, assistantwire.NotificationRecord{
			ID: assistantwire.NotificationID("n-newer-" + strconv.Itoa(i)), Kind: assistantwire.NotificationKindNotifyUser,
			Title: "Info", At: now.Add(time.Duration(i) * time.Millisecond), Ack: assistantwire.HandledNotificationAck(now),
		})
	}
	*tl2.items = evicted
	tl2.publishViewLocked()
	tl2.mu.Unlock()

	rrAfterEvict := tl2.serve(httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications?limit=200&surface=routines", nil))
	var afterEvict assistantwire.NotificationsResponse
	if err := json.Unmarshal(rrAfterEvict.Body.Bytes(), &afterEvict); err != nil {
		t.Fatalf("decode afterEvict: %v", err)
	}
	if afterEvict.UnhandledRoutineCount == nil || *afterEvict.UnhandledRoutineCount != 0 {
		t.Fatalf("Carbon P2-1: evicted handled failure resurrected with unhandled_routine_count=%+v", afterEvict.UnhandledRoutineCount)
	}

	// R13: when 201 unhandled notifications truncate the 200-item window, HandledRunIDs names omitted
	// already-handled failed runs so RoutinesAttentionSection never synthesizes stale fallback cards.
	tl3 := newTestLog(t)
	tl3.h.SetStore(&platformtest.MemStore{})
	tl3.h.sched = &schedule.Schedule{
		Runs: []schedule.ScheduleRun{{
			ID: "run-handled-old", RefID: "t-old", Title: "Handled failure", Status: schedule.RunFailed,
			Phase: assistantwire.ScheduleFailed, Error: "old err", At: now.Add(-30 * time.Minute),
		}},
	}
	tl3.ackedRuns = map[string]time.Time{"run-handled-old": now.Add(-25 * time.Minute)}
	unhandledMany := make([]assistantwire.NotificationRecord, 0, maxNotificationRecords+1)
	for i := 0; i < maxNotificationRecords+1; i++ {
		unhandledMany = append(unhandledMany, assistantwire.NotificationRecord{
			ID: assistantwire.NotificationID("n-unhandled-" + strconv.Itoa(i)), Kind: assistantwire.NotificationKindRoutinePush,
			TaskID: "t-flood", Title: "Flood notice", At: now.Add(time.Duration(i) * time.Millisecond),
			Ack: assistantwire.UnhandledNotificationAck(),
		})
	}
	*tl3.items = unhandledMany
	tl3.loaded = true
	tl3.publishViewLocked()
	rrTrunc := tl3.serve(httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications?limit=200&surface=routines", nil))
	var truncResp assistantwire.NotificationsResponse
	if err := json.Unmarshal(rrTrunc.Body.Bytes(), &truncResp); err != nil {
		t.Fatalf("decode truncResp: %v", err)
	}
	if truncResp.UnhandledRoutineCount == nil || *truncResp.UnhandledRoutineCount != maxNotificationRecords+1 {
		t.Fatalf("R13: unexpected unhandled_routine_count=%+v", truncResp.UnhandledRoutineCount)
	}
	if !slices.Contains(truncResp.HandledRunIDs, assistantwire.ScheduleRunID("run-handled-old")) {
		t.Fatalf("R13: expected HandledRunIDs to include run-handled-old, got %+v", truncResp.HandledRunIDs)
	}

	// R14: acknowledging synthetic run:<id> BEFORE the delayed real failure notification is recorded
	// must keep the delayed real failure notification handled instead of reopening it.
	tl4 := newTestLog(t)
	tl4.h.SetStore(&platformtest.MemStore{})
	tl4.h.sched = &schedule.Schedule{
		Runs: []schedule.ScheduleRun{{
			ID: "run-delayed-real", RefID: "t-delay", Title: "Delayed push", Status: schedule.RunFailed,
			Phase: assistantwire.ScheduleFailed, Error: "err", At: now.Add(-5 * time.Minute),
		}},
	}
	tl4.loaded = true
	ackSynth := tl4.serve(httptest.NewRequest(http.MethodPost, "/api/v1/assistant/notifications/run:run-delayed-real/ack",
		bytes.NewBufferString(`{"state":"handled"}`)))
	if ackSynth.Code != http.StatusOK {
		t.Fatalf("R14: ack synthetic run status = %d", ackSynth.Code)
	}
	tl4.Record(context.Background(), assistantwire.NotificationRecord{
		ID: "ntf-delayed-real", Kind: assistantwire.NotificationKindRoutinePush, Source: "schedule_failed",
		TaskID: "t-delay", RunID: "run-delayed-real", RunStatus: assistantwire.NotificationRunStatus(schedule.RunFailed),
		Title: "Delayed push failed", At: now.Add(-4 * time.Minute),
	}, true)
	rrDelayed := tl4.serve(httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications?limit=20&surface=routines", nil))
	var delayedResp assistantwire.NotificationsResponse
	if err := json.Unmarshal(rrDelayed.Body.Bytes(), &delayedResp); err != nil {
		t.Fatalf("decode delayedResp: %v", err)
	}
	if delayedResp.UnhandledRoutineCount == nil || *delayedResp.UnhandledRoutineCount != 0 {
		t.Fatalf("R14: delayed real failure reopened acknowledged synthetic failure: %+v", delayedResp)
	}

	// P1-02: fresh notify_user alert in the task conversation within correlation window of an acknowledged
	// failed run must ALWAYS start unhandled, and run:<id> ack must never flip notify_user alerts.
	tl5 := newTestLog(t)
	tl5.h.SetStore(&platformtest.MemStore{})
	tl5.h.sched = &schedule.Schedule{
		Tasks: []schedule.Task{{ID: "t-p102", Title: "Deploy", RunMachineID: "mac", RunSessionID: "chat-p102"}},
		Runs: []schedule.ScheduleRun{{
			ID: "run-failed-a", RefID: "t-p102", Title: "Deploy", Status: schedule.RunFailed,
			Phase: assistantwire.ScheduleFailed, MachineID: "mac", SessionID: "chat-p102",
			Error: "build failed", At: now.Add(-3 * time.Minute),
		}},
	}
	tl5.loaded = true
	if rr := tl5.serve(httptest.NewRequest(http.MethodPost, "/api/v1/assistant/notifications/run:run-failed-a/ack",
		bytes.NewBufferString(`{"state":"handled"}`))); rr.Code != http.StatusOK {
		t.Fatalf("P1-02: ack failed run status = %d", rr.Code)
	}
	tl5.Record(context.Background(), assistantwire.NotificationRecord{
		ID: "ntf-fresh-alert", Kind: assistantwire.NotificationKindNotifyUser, Source: "notify_user",
		MachineID: "mac", SessionID: "chat-p102", Title: "Need approval", Body: "Please confirm deploy",
		At: now.Add(-2 * time.Minute),
	}, true)
	rrP102 := tl5.serve(httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications?limit=20&surface=routines", nil))
	var p102Resp assistantwire.NotificationsResponse
	if err := json.Unmarshal(rrP102.Body.Bytes(), &p102Resp); err != nil {
		t.Fatalf("decode p102Resp: %v", err)
	}
	idxAlert := slices.IndexFunc(p102Resp.Notifications, func(r assistantwire.NotificationRecord) bool { return r.ID == "ntf-fresh-alert" })
	if idxAlert < 0 || p102Resp.Notifications[idxAlert].Ack.Handled() {
		t.Fatalf("P1-02: fresh notify_user inherited prior run failure acknowledgment: %+v", p102Resp.Notifications)
	}

	// P2-04: degraded schedule read (schedule_incomplete=true) still emits durable HandledRunIDs from ackedRuns.
	savedSched := tl5.h.sched
	tl5.h.sched = nil
	rrDegraded := tl5.serve(httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications?limit=20&surface=routines", nil))
	var degResp assistantwire.NotificationsResponse
	if err := json.Unmarshal(rrDegraded.Body.Bytes(), &degResp); err != nil {
		t.Fatalf("decode degResp: %v", err)
	}
	if !degResp.ScheduleIncomplete || !slices.Contains(degResp.HandledRunIDs, assistantwire.ScheduleRunID("run-failed-a")) {
		t.Fatalf("P2-04: degraded response missing schedule_incomplete or HandledRunIDs: %+v", degResp)
	}
	tl5.h.sched = savedSched

	// P2-05: an unconfirmed watch notice (source=schedule_failed, empty run_status) starting handled must NOT
	// cover a subsequent reconciled confirmed failure of the same run.
	tl6 := newTestLog(t)
	tl6.h.SetStore(&platformtest.MemStore{})
	tl6.h.sched = &schedule.Schedule{
		Runs: []schedule.ScheduleRun{{
			ID: "run-reconciled-fail", RefID: "t-p205", Title: "Patrol", Status: schedule.RunFailed,
			Phase: assistantwire.ScheduleFailed, Error: "confirmed timeout", At: now.Add(-5 * time.Minute),
		}},
	}
	tl6.loaded = true
	tl6.Record(context.Background(), assistantwire.NotificationRecord{
		ID: "ntf-unconfirmed-watch", Kind: assistantwire.NotificationKindRoutinePush, Source: "schedule_failed",
		TaskID: "t-p205", RunID: "run-reconciled-fail", RunStatus: "", Title: "Patrol unconfirmed",
		At: now.Add(-4 * time.Minute),
	}, false)
	rrP205 := tl6.serve(httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications?limit=20&surface=routines", nil))
	var p205Resp assistantwire.NotificationsResponse
	if err := json.Unmarshal(rrP205.Body.Bytes(), &p205Resp); err != nil {
		t.Fatalf("decode p205Resp: %v", err)
	}
	if p205Resp.UnhandledRoutineCount == nil || *p205Resp.UnhandledRoutineCount != 1 {
		t.Fatalf("P2-05: unconfirmed watch notice masked reconciled failure: %+v", p205Resp)
	}

	// P2-13: failed Mark seen write must NOT prune items or ackedRuns from live memory.
	tl7 := newTestLog(t)
	failSt := &failingPutStore{MemStore: &platformtest.MemStore{}, onPut: func() error { return errors.New("write failed") }}
	tl7.h.SetStore(failSt)
	oldAt := now.Add(-maxNotificationAge - time.Hour)
	*tl7.items = []assistantwire.NotificationRecord{{ID: "old-item", Kind: assistantwire.NotificationKindRoutinePush, Title: "Old", At: oldAt}}
	tl7.ackedRuns = map[string]time.Time{"run-old-ack": oldAt}
	tl7.loaded = true
	rrFailSeen := tl7.serve(httptest.NewRequest(http.MethodPost, "/api/v1/assistant/notifications/seen",
		bytes.NewBufferString(`{"surface":"routines","observed_at":"`+now.Format(time.RFC3339)+`"}`)))
	if rrFailSeen.Code != http.StatusServiceUnavailable {
		t.Fatalf("P2-13: expected 503 on failed seen write, got %d", rrFailSeen.Code)
	}
	if len(*tl7.items) != 1 || tl7.ackedRuns["run-old-ack"].IsZero() {
		t.Fatalf("P2-13: failed Mark seen pruned live memory: items=%d acked=%+v", len(*tl7.items), tl7.ackedRuns)
	}

	// M06 + M02: brief_fallback failure notice covers its failed run without creating a duplicate synthetic row,
	// and surface=routines with complete schedule read emits HandledRunIDsComplete=true.
	tl8 := newTestLog(t)
	tl8.h.SetStore(&platformtest.MemStore{})
	tl8.h.sched = &schedule.Schedule{
		Runs: []schedule.ScheduleRun{{
			ID: "run-brief-fail", RefID: "t-brief", Title: "Morning brief", Status: schedule.RunFailed,
			Phase: assistantwire.ScheduleFailed, Error: "briefing failed", At: now.Add(-2 * time.Minute),
		}},
	}
	tl8.loaded = true
	tl8.Record(context.Background(), assistantwire.NotificationRecord{
		ID: "ntf_brief_fallback_1", Kind: assistantwire.NotificationKindRoutinePush, Source: "brief_fallback",
		TaskID: "t-brief", RunID: "run-brief-fail", RunStatus: assistantwire.NotificationRunStatusFailed,
		Title: "Morning brief", Body: "fallback", At: now.Add(-time.Minute),
	}, false)
	rrBrief := tl8.serve(httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications?limit=20&surface=routines", nil))
	var briefResp assistantwire.NotificationsResponse
	if err := json.Unmarshal(rrBrief.Body.Bytes(), &briefResp); err != nil {
		t.Fatalf("decode briefResp: %v", err)
	}
	if !briefResp.HandledRunIDsComplete || briefResp.UnhandledRoutineCount == nil || *briefResp.UnhandledRoutineCount != 1 || len(briefResp.Notifications) != 1 {
		t.Fatalf("M06/M02: expected single covered brief_fallback notification and HandledRunIDsComplete=true, got %+v", briefResp)
	}

	// Carbon P1-2 + R9-13: non-truncated surface=routines response (len(out) <= limit) still emits HandledRunIDs
	// for correlation-covered handled failures (empty RunID on record) and evicted ackedRuns.
	tl9 := newTestLog(t)
	tl9.h.SetStore(&platformtest.MemStore{})
	tl9.h.sched = &schedule.Schedule{
		Runs: []schedule.ScheduleRun{{
			ID: "run-corr-handled", RefID: "t-corr", Title: "Patrol", Status: schedule.RunFailed,
			Phase: assistantwire.ScheduleFailed, Error: "offline", MachineID: "m1", SessionID: "s-corr",
			At: now.Add(-3 * time.Minute),
		}},
	}
	tl9.ackedRuns = map[string]time.Time{"run-evicted-handled": now.Add(-5 * time.Minute)}
	tl9.loaded = true
	tl9.Record(context.Background(), assistantwire.NotificationRecord{
		ID: "ntf_corr_1", Kind: assistantwire.NotificationKindRoutinePush, Source: "schedule_failed",
		MachineID: "m1", SessionID: "s-corr", RunStatus: assistantwire.NotificationRunStatusFailed,
		Title: "Patrol failed", Body: "offline", At: now.Add(-2 * time.Minute),
	}, false)
	ackReq := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/notifications/ntf_corr_1/ack", bytes.NewBufferString(`{"state":"handled"}`))
	if rrAck := tl9.serve(ackReq); rrAck.Code != http.StatusOK {
		t.Fatalf("ack ntf_corr_1: status %d body %s", rrAck.Code, rrAck.Body.String())
	}
	rrHandled := tl9.serve(httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications?limit=200&surface=routines", nil))
	var handledResp assistantwire.NotificationsResponse
	if err := json.Unmarshal(rrHandled.Body.Bytes(), &handledResp); err != nil {
		t.Fatalf("decode handledResp: %v", err)
	}
	if !handledResp.HandledRunIDsComplete {
		t.Fatalf("Carbon P1-2: expected HandledRunIDsComplete=true, got %+v", handledResp)
	}
	hasCorr, hasEvicted := false, false
	for _, rid := range handledResp.HandledRunIDs {
		if rid == "run-corr-handled" {
			hasCorr = true
		}
		if rid == "run-evicted-handled" {
			hasEvicted = true
		}
	}
	if !hasCorr || !hasEvicted {
		t.Fatalf("Carbon P1-2 / R9-13: expected both correlation-covered and evicted handled run IDs in non-truncated response, got %+v", handledResp.HandledRunIDs)
	}
}
