package notifylog

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// fakeHost is the log's Host in its tests: the platform's fake, a schedule the test fills (none loaded when sched is
// nil), the owner's main conversation, and the follow-ups the log asked for. No to-do is open.
type fakeHost struct {
	*platformtest.FakeBase
	mu        sync.Mutex
	sched     *schedule.Schedule
	main      string
	followUps []assistantwire.NotificationID
	changed   int
}

var _ Host = (*fakeHost)(nil)

func (h *fakeHost) NotificationsChanged(context.Context) {
	h.mu.Lock()
	h.changed++
	h.mu.Unlock()
}

func (h *fakeHost) DeliveryFollowUp(_ context.Context, id assistantwire.NotificationID) {
	h.mu.Lock()
	h.followUps = append(h.followUps, id)
	h.mu.Unlock()
}

func (h *fakeHost) DeliveryFollowUpSoon(ctx context.Context, id assistantwire.NotificationID) {
	h.DeliveryFollowUp(ctx, id)
}

func (*fakeHost) SessionTodo(context.Context, string, string) (string, bool) { return "", false }

func (h *fakeHost) MainConversation(context.Context) string { return h.main }

func (h *fakeHost) LockedSchedule(context.Context) (*schedule.Schedule, error) {
	if h.sched == nil {
		return nil, schedule.ErrScheduleUnavailable
	}
	h.sched.Mu.Lock()
	return h.sched, nil
}

// testLog is the log on a fake Host with an empty schedule, its routes served on a mux as the Service serves them.
type testLog struct {
	*Component
	h     *fakeHost
	mux   *http.ServeMux
	lock  *sync.Mutex
	items *[]assistantwire.NotificationRecord
}

func newTestLog(t *testing.T) *testLog {
	t.Helper()
	h := &fakeHost{FakeBase: platformtest.NewBase(t), sched: &schedule.Schedule{Loaded: true}}
	var mu sync.Mutex
	var items []assistantwire.NotificationRecord
	l := &testLog{Component: New(h, &mu, &items), h: h, mux: http.NewServeMux(), lock: &mu, items: &items}
	l.Routes()
	for _, p := range h.Patterns() {
		l.mux.HandleFunc(p, h.Route(p))
	}
	return l
}

func (l *testLog) serve(r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	l.mux.ServeHTTP(rec, r)
	return rec
}

// listNotificationsForTest reads GET /api/v1/assistant/notifications into id → record.
func listNotificationsForTest(t *testing.T, l *testLog) map[string]assistantwire.NotificationRecord {
	t.Helper()
	rec := l.serve(httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET notifications status = %d body=%s", rec.Code, rec.Body.String())
	}
	var list assistantwire.NotificationsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	out := make(map[string]assistantwire.NotificationRecord, len(list.Notifications))
	for _, n := range list.Notifications {
		out[string(n.ID)] = n
	}
	return out
}

func ackNotificationForTest(t *testing.T, l *testLog, id, state string) {
	t.Helper()
	rec := l.serve(httptest.NewRequest(http.MethodPost, "/api/v1/assistant/notifications/"+id+"/ack", strings.NewReader(`{"state":"`+state+`"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("ack %s %s status = %d body=%s", id, state, rec.Code, rec.Body.String())
	}
}

func TestNewTakesNoService(t *testing.T) {
	l := newTestLog(t)
	want := []string{"GET /api/v1/assistant/notifications", "POST /api/v1/assistant/notifications/{id}/ack", "POST /api/v1/assistant/notifications/seen"}
	if got := l.h.Patterns(); !slices.Equal(got, want) {
		t.Fatalf("routes = %v, want %v", got, want)
	}
	if _, ok := l.View(); ok {
		t.Fatal("a log never read has a view")
	}
}

func TestNotificationsLogMergesAndDeduplicatesScheduledRuns(t *testing.T) {
	l := newTestLog(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	sc, err := l.h.LockedSchedule(ctx)
	if err != nil {
		t.Fatalf("lockedSchedule: %v", err)
	}
	sc.Tasks = []schedule.Task{
		{ID: "job-1", Title: "Morning digest", RunMachineID: "mac", RunSessionID: "sess-job-1"},
		{ID: "job-2", Title: "Nightly check", RunMachineID: "mac", RunSessionID: "sess-job-2"},
		{ID: "page-job", Title: "Dashboard refresh", PageID: "page-1", RunMachineID: "mac", RunSessionID: "sess-page"},
	}
	sc.Runs = []schedule.ScheduleRun{
		// Covered by a notify_user sent 40 minutes into the run (#33234).
		{ID: "r1", Kind: "routine", RefID: "job-1", Title: "Morning digest", At: now.Add(-41 * time.Minute), Status: schedule.RunOK, MachineID: "mac", SessionID: "sess-job-1", WatchExtendedUntil: now},
		// A short failed run remains visible even if its session sends a separate notification an hour later.
		{ID: "r2", Kind: "routine", RefID: "job-2", Title: "Nightly check", At: now.Add(-62 * time.Minute), Status: schedule.RunFailed, Error: "upstream timeout", MachineID: "mac", SessionID: "sess-job-2"},
		// Dashboard routine run: never pushes, must be excluded.
		{ID: "r3", Kind: "routine", RefID: "page-job", Title: "Dashboard refresh", At: now.Add(-5 * time.Minute), Status: schedule.RunOK, MachineID: "mac", SessionID: "sess-page"},
		// Owner-skipped run: must be excluded.
		{ID: "r4", Kind: "routine", RefID: "job-2", Title: "Nightly check", At: now.Add(-20 * time.Minute), Status: schedule.RunSkipped, OwnerSkipped: true, MachineID: "mac", SessionID: "sess-job-2"},
	}
	sc.Mu.Unlock()

	l.Record(ctx, assistantwire.NotificationRecord{
		ID:        "ntf_morning",
		Kind:      assistantwire.NotificationKindNotifyUser,
		Source:    "notify_user",
		Title:     "Morning digest ready",
		Body:      "3 items need review",
		At:        now.Add(-1 * time.Minute),
		MachineID: "mac",
		SessionID: "sess-job-1",
	}, false)
	l.Record(ctx, assistantwire.NotificationRecord{
		ID:        "ntf_unrelated",
		Kind:      assistantwire.NotificationKindNotifyUser,
		Source:    "notify_user",
		Title:     "A separate update",
		At:        now.Add(-2 * time.Minute),
		MachineID: "mac",
		SessionID: "sess-job-2",
	}, false)

	rec := l.serve(httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET notifications status = %d body=%s", rec.Code, rec.Body.String())
	}
	var list assistantwire.NotificationsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(list.Notifications) != 3 {
		t.Fatalf("got %d notifications, want 3 (deduped r1, excluded r3/r4): %+v", len(list.Notifications), list.Notifications)
	}
	if list.Notifications[0].ID != "ntf_morning" || list.Notifications[0].RunID != "r1" || list.Notifications[0].TaskID != "job-1" || list.Notifications[0].TaskTitle != "Morning digest" {
		t.Fatalf("first item should be newest notify_user enriched with task metadata: %+v", list.Notifications[0])
	}
	if got := list.Notifications[1]; got.ID != "ntf_unrelated" || got.RunID != "" {
		t.Fatalf("the later notification inherited a short failed run: %+v", got)
	}
	if got := list.Notifications[2]; got.ID != "run:r2" || got.Kind != assistantwire.NotificationKindRoutinePush || got.RunStatus != assistantwire.NotificationRunStatusFailed || got.Body != "upstream timeout" {
		t.Fatalf("short failure should still appear as run:r2: %+v", got)
	}

	// Acking a fallback run notification persists and reflects on subsequent reads.
	ackRec := l.serve(httptest.NewRequest(http.MethodPost, "/api/v1/assistant/notifications/run:r2/ack", strings.NewReader(`{"state":"handled"}`)))
	if ackRec.Code != http.StatusOK {
		t.Fatalf("ack run:r2 status = %d body=%s", ackRec.Code, ackRec.Body.String())
	}
	rec2 := l.serve(httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications", nil))
	var list2 assistantwire.NotificationsResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &list2); err != nil {
		t.Fatalf("decode2: %v", err)
	}
	if len(list2.Notifications) != 3 {
		t.Fatalf("got %d notifications after ack, want 3: %+v", len(list2.Notifications), list2.Notifications)
	}
	if got := list2.Notifications[2]; got.ID != "run:r2" || got.Ack.State != assistantwire.NotificationAckHandled || got.Ack.At.IsZero() {
		t.Fatalf("expected run:r2 to stay acked: %+v", got)
	}
}

// A waiting-skip notice pushed with the skipped run's own id/status must keep that linkage: RunForSession excludes
// RunSkipped runs, so an empty run id infers the latest eligible run in the session (the earlier failed/successful
// run, which can later fail and show stale status). A deterministic per-run id also collapses repeated tells of the
// same occurrence to one record while preserving the owner's ack state.
func TestWaitingSkipRecordKeepsSkippedRunAndDedups(t *testing.T) {
	l := newTestLog(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	sc, err := l.h.LockedSchedule(ctx)
	if err != nil {
		t.Fatalf("LockedSchedule: %v", err)
	}
	sc.Tasks = []schedule.Task{
		{ID: "job-skip", Title: "Skipped routine", RunMachineID: "mac", RunSessionID: "sess-skip"},
	}
	sc.Runs = []schedule.ScheduleRun{
		// The earlier run the old empty-runID inference would bind to; in production it later became failed.
		{ID: "run-prev", Kind: "routine", RefID: "job-skip", Title: "Skipped routine", At: now.Add(-3 * time.Minute),
			Status: schedule.RunFailed, Error: "later upstream failure", MachineID: "mac", SessionID: "sess-skip"},
		// The occurrence the notice is about: ineligible for RunForSession inference.
		{ID: "run-skip-1", Kind: "routine", RefID: "job-skip", Title: "Skipped routine", At: now.Add(-time.Minute),
			Status: schedule.RunSkipped, Error: "task busy", MachineID: "mac", SessionID: "sess-skip"},
	}
	sc.Mu.Unlock()

	skipID := "ntf_skip_runskip1" // schedule.waitingSkipNotifID is the production shape; the log only sees the id.
	skipRecord := func(body string) assistantwire.NotificationRecord {
		return assistantwire.NotificationRecord{
			ID: assistantwire.NotificationID(skipID), Kind: assistantwire.NotificationKindRoutinePush, Source: "schedule_skipped",
			Title: "早报 等你处理后跳过", Body: body, At: now,
			MachineID: "mac", SessionID: "sess-skip", TaskID: "job-skip", TaskTitle: "Skipped routine",
			RunID: "run-skip-1", RunStatus: assistantwire.NotificationRunStatusSkipped,
		}
	}
	l.Record(ctx, skipRecord("first tell"), false)

	got := listNotificationsForTest(t, l)
	skip, ok := got[skipID]
	if !ok {
		t.Fatalf("skip notice missing from log: %+v", got)
	}
	if string(skip.RunID) != "run-skip-1" || skip.RunStatus != assistantwire.NotificationRunStatusSkipped {
		t.Fatalf("skip record attached to %q/%q, want run-skip-1/skipped (must not infer run-prev)", skip.RunID, skip.RunStatus)
	}
	if skip.Ack.State != assistantwire.NotificationAckHandled {
		t.Fatalf("new skipped routine notice starts handled, got %q", skip.Ack.State)
	}

	// The pre-fix write shape (empty run id) reproduces the production bug: inference lands on the previous failed run.
	l.Record(ctx, assistantwire.NotificationRecord{
		ID: "ntf_old_empty_run", Kind: assistantwire.NotificationKindRoutinePush, Source: "schedule_skipped",
		Title: "old shape", Body: "no run id", At: now,
		MachineID: "mac", SessionID: "sess-skip", TaskID: "job-skip",
	}, false)
	old := listNotificationsForTest(t, l)["ntf_old_empty_run"]
	if string(old.RunID) != "run-prev" || old.RunStatus != assistantwire.NotificationRunStatusFailed {
		t.Fatalf("empty-runID record inferred %q/%q, want run-prev/failed (the stale attachment the fix avoids)", old.RunID, old.RunStatus)
	}

	// The owner reopens the skip notice; a repeated tell for the same skipped run (same deterministic id) must update
	// the one record and keep that ack instead of resetting it or appending a duplicate.
	ackNotificationForTest(t, l, skipID, string(assistantwire.NotificationAckUnhandled))
	l.Record(ctx, skipRecord("redelivered tell"), false)
	again := listNotificationsForTest(t, l)
	if len(again) != 2 {
		t.Fatalf("repeated skip tell produced %d records, want 2 (skip + old-shape contrast)", len(again))
	}
	skip2 := again[skipID]
	if skip2.Body != "redelivered tell" {
		t.Fatalf("same-id record was not updated: body=%q", skip2.Body)
	}
	if skip2.Ack.State != assistantwire.NotificationAckUnhandled {
		t.Fatalf("repeated tell reset ack to %q, want the owner's unhandled state kept", skip2.Ack.State)
	}
	if string(skip2.RunID) != "run-skip-1" || skip2.RunStatus != assistantwire.NotificationRunStatusSkipped {
		t.Fatalf("repeated tell lost skip linkage: %q/%q", skip2.RunID, skip2.RunStatus)
	}
}

// A busy skip (RunSkipped, not owner- or condition-skipped) is a run that never happened: the list must not synthesize
// a warning-sounding row for it, because nobody was ever told about it (only a skip that waits on the owner is pushed,
// and that push records a schedule_skipped row with the run's id, which this list shows instead).
func TestBusySkipRunsStayOutOfTheNotificationList(t *testing.T) {
	l := newTestLog(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	sc, err := l.h.LockedSchedule(ctx)
	if err != nil {
		t.Fatalf("LockedSchedule: %v", err)
	}
	sc.Tasks = []schedule.Task{
		{ID: "job-busy", Title: "Busy routine", RunMachineID: "mac", RunSessionID: "sess-busy"},
	}
	sc.Runs = []schedule.ScheduleRun{
		{ID: "run-busy-1", Kind: "routine", RefID: "job-busy", Title: "Busy routine", At: now.Add(-2 * time.Minute),
			Status: schedule.RunSkipped, Error: "busy_skipped", MachineID: "mac", SessionID: "sess-busy"},
		{ID: "run-failed-1", Kind: "routine", RefID: "job-busy", Title: "Busy routine", At: now.Add(-10 * time.Minute),
			Status: schedule.RunFailed, Error: "upstream timeout", MachineID: "mac", SessionID: "sess-busy"},
	}
	sc.Mu.Unlock()

	got := listNotificationsForTest(t, l)
	if _, ok := got["run:run-busy-1"]; ok {
		t.Fatalf("a busy skip with no notice became a notification row: %+v", got["run:run-busy-1"])
	}
	if _, ok := got["run:run-failed-1"]; !ok {
		t.Fatalf("the failed run is missing from the list: %+v", got)
	}

	// The skip that waits on the owner IS told: its recorded notice carries the skipped run's id and is shown as such.
	l.Record(ctx, assistantwire.NotificationRecord{
		ID: "ntf_skip_busy_1", Kind: assistantwire.NotificationKindRoutinePush, Source: "schedule_skipped",
		Title: "Busy routine waits on you", Body: "waiting_skipped_body", At: now.Add(-time.Minute),
		MachineID: "mac", SessionID: "sess-busy", TaskID: "job-busy", TaskTitle: "Busy routine",
		RunID: "run-busy-1", RunStatus: assistantwire.NotificationRunStatusSkipped,
	}, false)
	got = listNotificationsForTest(t, l)
	notice, ok := got["ntf_skip_busy_1"]
	if !ok || string(notice.RunID) != "run-busy-1" || notice.RunStatus != assistantwire.NotificationRunStatusSkipped {
		t.Fatalf("the waiting-skip notice is missing or lost its run: %+v", notice)
	}
	if _, ok := got["run:run-busy-1"]; ok {
		t.Fatal("the waiting-skip notice and no synthetic row: the run is shown once")
	}
}

func TestNotificationsLogFailedLoadDoesNotOverwritePersistedLog(t *testing.T) {
	l := newTestLog(t)
	st := l.h.MemStore()
	ctx := context.Background()

	priorAt := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Second)
	ackedAt := priorAt.Add(2 * time.Minute)
	prior := persistedNotifications{
		Items: []assistantwire.NotificationRecord{
			{
				ID:    "ntf_existing",
				Kind:  assistantwire.NotificationKindNotifyUser,
				Title: "Prior alert",
				Body:  "Must not be dropped",
				At:    priorAt,
				Ack:   assistantwire.HandledNotificationAck(ackedAt),
			},
		},
		AckedRuns: map[string]time.Time{"run-old": ackedAt},
	}
	if err := st.PutSetting(ctx, notificationsKey, prior); err != nil {
		t.Fatalf("seed persisted notifications: %v", err)
	}
	seeded := st.Puts()

	// Simulate a transient store read failure while writes would still succeed.
	st.FailKey(notificationsKey, errors.New("transient notifications read failure"))
	l.Record(ctx, assistantwire.NotificationRecord{
		ID:    "ntf_during_outage",
		Kind:  assistantwire.NotificationKindNotifyUser,
		Title: "Transient outage alert",
		At:    time.Now().UTC(),
	}, false)

	if got := st.Puts() - seeded; got != 0 {
		t.Fatalf("PutSetting called %d time(s) after failed load, want 0", got)
	}
	l.lock.Lock()
	loaded := l.loaded
	memLen := len(*l.items)
	saveErr := l.SaveLocked(ctx, time.Now().UTC())
	l.lock.Unlock()
	if loaded || memLen != 0 {
		t.Fatalf("expected unloaded empty cache after failed load, got loaded=%v len=%d", loaded, memLen)
	}
	if !errors.Is(saveErr, errNotificationsUnavailable) {
		t.Fatalf("SaveLocked while unloaded err = %v, want %v", saveErr, errNotificationsUnavailable)
	}

	// Once the read succeeds again, prior history and ack state remain intact and new records append.
	st.FailKey(notificationsKey, nil)
	l.Record(ctx, assistantwire.NotificationRecord{
		ID:    "ntf_after_recovery",
		Kind:  assistantwire.NotificationKindNotifyUser,
		Title: "Recovered alert",
		At:    time.Now().UTC(),
	}, false)

	rec := l.serve(httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET notifications after recovery status = %d body=%s", rec.Code, rec.Body.String())
	}
	var list assistantwire.NotificationsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(list.Notifications) != 2 {
		t.Fatalf("got %d notifications after recovery, want 2: %+v", len(list.Notifications), list.Notifications)
	}
	if list.Notifications[0].ID != "ntf_after_recovery" || list.Notifications[1].ID != "ntf_existing" || !list.Notifications[1].Ack.Handled() {
		t.Fatalf("prior notification or ack state lost after recovery: %+v", list.Notifications)
	}
}

// TestNotificationsLogNamesConversationsForTheOwner: the main conversation is called by that name in the reader's
// language (also on records written before, which carry the node's title), and a conversation not named yet gives no
// title rather than the directory's name.
func TestNotificationsLogNamesConversationsForTheOwner(t *testing.T) {
	l := newTestLog(t)
	l.h.SetSessions("mac",
		proto.Session{MachineID: "mac", SessionID: "conv-main", Title: "assistant", Cwd: "/home/me/.persona/assistant", Assistant: true},
		proto.Session{MachineID: "mac", SessionID: "conv-new", Title: "assistant", Cwd: "/home/me/.persona/assistant", Assistant: true},
		proto.Session{MachineID: "mac", SessionID: "conv-trip", Title: "Trip to Osaka", Cwd: "/home/me/.persona/assistant", Assistant: true},
	)
	l.h.main = "conv-main"
	ctx := context.Background()
	at := time.Now().UTC().Add(-time.Hour)

	l.Record(ctx, assistantwire.NotificationRecord{ID: "ntf_main", Kind: assistantwire.NotificationKindNotifyUser, Title: "Leave now", MachineID: "mac", SessionID: "conv-main", At: at}, false)
	l.Record(ctx, assistantwire.NotificationRecord{ID: "ntf_new", Kind: assistantwire.NotificationKindNotifyUser, Title: "Draft ready", MachineID: "mac", SessionID: "conv-new", At: at}, false)
	l.Record(ctx, assistantwire.NotificationRecord{ID: "ntf_trip", Kind: assistantwire.NotificationKindNotifyUser, Title: "Hotel booked", MachineID: "mac", SessionID: "conv-trip", At: at}, false)
	// A record written before this rule kept the node's title.
	l.Record(ctx, assistantwire.NotificationRecord{ID: "ntf_old", Kind: assistantwire.NotificationKindNotifyUser, Title: "Flight check-in", MachineID: "mac", SessionID: "conv-main", ConversationTitle: "assistant", At: at}, false)

	rec := l.serve(httptest.NewRequest(http.MethodGet, "/api/v1/assistant/notifications", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET notifications status = %d body=%s", rec.Code, rec.Body.String())
	}
	var list assistantwire.NotificationsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	titles := map[string]string{}
	for _, n := range list.Notifications {
		titles[string(n.ID)] = n.ConversationTitle
	}
	mainName := i18n.T(l.h.Lang(ctx), "assistant-feishu_cards.main_chat")
	want := map[string]string{"ntf_main": mainName, "ntf_old": mainName, "ntf_new": "", "ntf_trip": "Trip to Osaka"}
	for id, w := range want {
		if got, ok := titles[id]; !ok || got != w {
			t.Errorf("%s conversation_title = %q (listed %v), want %q", id, got, ok, w)
		}
	}
}

// TestNotificationsLogScheduledRunsStartHandledUnlessTheyNeedTheOwner (#22038): a scheduled run that went as planned is
// history, listed handled; a failed one starts unhandled; the owner can reopen a handled run and it stays reopened.
func TestNotificationsLogScheduledRunsStartHandledUnlessTheyNeedTheOwner(t *testing.T) {
	l := newTestLog(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	sc, err := l.h.LockedSchedule(ctx)
	if err != nil {
		t.Fatalf("lockedSchedule: %v", err)
	}
	sc.Tasks = []schedule.Task{{ID: "job-1", Title: "Evening review", RunMachineID: "mac", RunSessionID: "sess-1"},
		{ID: "job-2", Title: "Weekly report", RunMachineID: "mac", RunSessionID: "sess-2"}}
	sc.Runs = []schedule.ScheduleRun{
		{ID: "ok1", Kind: "routine", RefID: "job-1", Title: "Evening review", At: now.Add(-3 * time.Hour), Status: schedule.RunOK, MachineID: "mac", SessionID: "sess-1"},
		{ID: "bad1", Kind: "routine", RefID: "job-2", Title: "Weekly report", At: now.Add(-2 * time.Hour), Status: schedule.RunFailed, Error: "calendar sign-in expired", MachineID: "mac", SessionID: "sess-2"},
	}
	sc.Mu.Unlock()

	got := listNotificationsForTest(t, l)
	if ack := got["run:ok1"].Ack; !ack.Handled() || !ack.At.Equal(now.Add(-3*time.Hour)) {
		t.Fatalf("a run that went as planned should start handled at its time, got %+v", ack)
	}
	if ack := got["run:bad1"].Ack; ack.Handled() {
		t.Fatalf("a failed run should start unhandled, got %+v", ack)
	}

	ackNotificationForTest(t, l, "run:ok1", "unhandled")
	if ack := listNotificationsForTest(t, l)["run:ok1"].Ack; ack.Handled() {
		t.Fatalf("a reopened run should stay unhandled, got %+v", ack)
	}
	// The reopen outlives a restart of the manager (it is in the persisted book).
	l.lock.Lock()
	l.loaded, *l.items, l.ackedRuns, l.reopenedRuns = false, nil, nil, nil
	l.lock.Unlock()
	if ack := listNotificationsForTest(t, l)["run:ok1"].Ack; ack.Handled() {
		t.Fatalf("a reopened run should stay unhandled after a reload, got %+v", ack)
	}
	ackNotificationForTest(t, l, "run:ok1", "handled")
	if ack := listNotificationsForTest(t, l)["run:ok1"].Ack; !ack.Handled() {
		t.Fatalf("a run handled again should be handled, got %+v", ack)
	}
}

// TestNotificationsLogRoutinePushesStartHandledUnlessTheyNeedTheOwner (#22038): a scheduled task's pushed result
// starts handled; a question or cut-off turn, a failed run and an undelivered push start (or turn) unhandled;
// notify_user alerts always start unhandled.
func TestNotificationsLogRoutinePushesStartHandledUnlessTheyNeedTheOwner(t *testing.T) {
	l := newTestLog(t)
	ctx := context.Background()
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	routine := func(id assistantwire.NotificationID) assistantwire.NotificationRecord {
		return assistantwire.NotificationRecord{ID: id, Kind: assistantwire.NotificationKindRoutinePush, Source: "routine_done", Title: "3 things done",
			MachineID: "mac", SessionID: "sess-1", TaskID: "job-1", TaskTitle: "Evening review", RunStatus: assistantwire.NotificationRunStatusOK, At: at}
	}
	l.Record(ctx, routine("ntf_done"), false)
	l.Record(ctx, routine("ntf_asks"), true)
	failed := routine("ntf_failed")
	failed.RunStatus = assistantwire.NotificationRunStatusFailed
	l.Record(ctx, failed, false)
	undelivered := routine("ntf_undelivered")
	undelivered.DeliveryFailed, undelivered.DeliveryReason = true, "hub unreachable"
	l.Record(ctx, undelivered, false)
	l.Record(ctx, routine("ntf_later_failed"), false)
	l.Record(ctx, assistantwire.NotificationRecord{ID: "ntf_alert", Kind: assistantwire.NotificationKindNotifyUser, Title: "Leave now", At: at}, false)

	got := listNotificationsForTest(t, l)
	if ack := got["ntf_done"].Ack; !ack.Handled() || !ack.At.Equal(at) {
		t.Fatalf("a pushed result that asks nothing should start handled at its time, got %+v", ack)
	}
	for _, id := range []string{"ntf_asks", "ntf_failed", "ntf_undelivered", "ntf_alert"} {
		if got[id].Ack.Handled() {
			t.Errorf("%s should start unhandled, got %+v", id, got[id].Ack)
		}
	}

	// The hub reports later that no device took the push: nobody was told, so it needs the owner now.
	l.PushDeliveryFailed(ctx, assistantwire.PushDeliveryFailed{NotificationID: "ntf_later_failed", Outcome: assistantwire.PushDeliveryOutcomeRefused})
	if ack := listNotificationsForTest(t, l)["ntf_later_failed"].Ack; ack.Handled() {
		t.Fatalf("a routine push no device took should turn unhandled, got %+v", ack)
	}

	// Written again (the same id), a record the owner reopened keeps the owner's state.
	ackNotificationForTest(t, l, "ntf_done", "unhandled")
	l.Record(ctx, routine("ntf_done"), false)
	if ack := listNotificationsForTest(t, l)["ntf_done"].Ack; ack.Handled() {
		t.Fatalf("a rewrite should keep the owner's reopen, got %+v", ack)
	}
}

func TestClaimOnceCoversMemoryAndDurableRecord(t *testing.T) {
	ctx := t.Context()
	l := newTestLog(t)
	if !l.ClaimOnce(ctx, "ntf_receipt") || l.ClaimOnce(ctx, "ntf_receipt") {
		t.Fatal("same process claimed a receipt twice")
	}
	l.Record(ctx, assistantwire.NotificationRecord{ID: "ntf_receipt", Kind: assistantwire.NotificationKindNotifyUser,
		Source: "external_receipt", Title: "Message sent", At: time.Now()}, false)
	l.claims = nil // a new process has no in-memory claim, but the durable record remains
	if l.ClaimOnce(ctx, "ntf_receipt") {
		t.Fatal("durable notification record did not suppress a duplicate receipt")
	}
}
