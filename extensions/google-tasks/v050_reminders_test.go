package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type fakeEventHub struct {
	mu     sync.Mutex
	events []wire.AssistantEventParams
	errFn  func(wire.AssistantEventParams) error
}

func (f *fakeEventHub) AssistantEvent(_ context.Context, p wire.AssistantEventParams) (wire.AssistantEventResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.errFn != nil {
		if err := f.errFn(p); err != nil {
			return wire.AssistantEventResult{}, err
		}
	}
	f.events = append(f.events, p)
	return wire.AssistantEventResult{Delivery: wire.AssistantEventDeliveryDelivered}, nil
}

func (f *fakeEventHub) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.events)
}

func (f *fakeEventHub) all() []wire.AssistantEventParams {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]wire.AssistantEventParams, len(f.events))
	copy(out, f.events)
	return out
}

func TestQuietHoursAndReminderConfigValidation(t *testing.T) {
	q, err := parseQuietHours("22:00-08:30")
	if err != nil || !q.enabled {
		t.Fatalf("parseQuietHours default failed: %+v %v", q, err)
	}
	loc, _ := time.LoadLocation("Asia/Shanghai")
	for _, tc := range []struct {
		hour, min int
		want      bool
	}{
		{21, 59, false},
		{22, 0, true},
		{23, 59, true},
		{0, 0, true},
		{8, 29, true},
		{8, 30, false},
		{14, 0, false},
	} {
		ts := time.Date(2026, 11, 29, tc.hour, tc.min, 0, 0, loc)
		if got := q.contains(ts); got != tc.want {
			t.Errorf("22:00-08:30 contains(%02d:%02d) = %v, want %v", tc.hour, tc.min, got, tc.want)
		}
	}

	// Same-day window
	qDay, err := parseQuietHours("13:00-14:30")
	if err != nil || !qDay.enabled {
		t.Fatalf("same-day quiet hours failed: %v", err)
	}
	if qDay.contains(time.Date(2026, 11, 29, 12, 59, 0, 0, loc)) || !qDay.contains(time.Date(2026, 11, 29, 13, 0, 0, 0, loc)) || qDay.contains(time.Date(2026, 11, 29, 14, 30, 0, 0, loc)) {
		t.Fatalf("unexpected same-day quiet boundary behavior")
	}

	// Empty disables quiet hours
	qEmpty, err := parseQuietHours("")
	if err != nil || qEmpty.enabled {
		t.Fatalf("empty quiet_hours should disable cleanly: %+v %v", qEmpty, err)
	}

	// Invalid formats rejected
	for _, bad := range []string{"25:00-08:00", "22:60-08:00", "22:00", "bad", "22:00-8:30"} {
		if _, err := parseQuietHours(bad); err == nil {
			t.Errorf("expected error for invalid quiet_hours %q", bad)
		}
	}

	// Config defaults and clamping
	def := parseReminderConfig(nil, nil, nil)
	if !def.Enabled || def.Interval != 15*time.Minute || def.QuietRaw != "22:00-08:30" {
		t.Fatalf("unexpected defaults: %+v", def)
	}
	low, high := 1, 999
	disabled := false
	emptyQ := ""
	cLow := parseReminderConfig(&disabled, &low, &emptyQ)
	if cLow.Enabled || cLow.Interval != 5*time.Minute || cLow.Quiet.enabled {
		t.Fatalf("unexpected low clamp: %+v", cLow)
	}
	cHigh := parseReminderConfig(nil, &high, nil)
	if !cHigh.Enabled || cHigh.Interval != 120*time.Minute {
		t.Fatalf("unexpected high clamp: %+v", cHigh)
	}
}

func TestRemindersDedupDailyOnceAndDownshiftToThreeDays(t *testing.T) {
	var tasksMu sync.Mutex
	currentTasks := []task{
		{ID: "t-due", Title: "Submit report", Status: "needsAction", Due: "2026-11-29T00:00:00.000Z"},
	}
	var writeMethods atomic.Int32

	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"SYNTH_AT_REM","expires_in":3600}`))
	}))
	defer oauthSrv.Close()

	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeMethods.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/users/@me/lists" {
			_, _ = w.Write([]byte(`{"items":[{"id":"@default","title":"My Tasks"}]}`))
			return
		}
		tasksMu.Lock()
		items := append([]task(nil), currentTasks...)
		tasksMu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
	}))
	defer tasksSrv.Close()

	dir := t.TempDir()
	ts := newTestTokenSource(t, dir, "cid.apps.googleusercontent.com", "SYNTH_CS", "SYNTH_RT", "", oauthSrv.URL)
	ts.http = oauthSrv.Client()
	remStore, err := openReminderStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	evHub := &fakeEventHub{}
	loc, _ := time.LoadLocation("Asia/Shanghai")
	clock := time.Date(2026, 11, 29, 10, 0, 0, 0, loc)

	a := &app{
		client:          newClient(tasksSrv.URL, ts),
		eventHub:        evHub,
		receipts:        newWriteStore(""),
		reminders:       remStore,
		reminderCfg:     defaultReminderConfig(),
		defaultTaskList: "@default",
		timezone:        "Asia/Shanghai",
		now:             func() time.Time { return clock },
	}
	a.client.http = tasksSrv.Client()

	ctx := context.Background()

	// Day 1 (2026-11-29 10:00): due today -> emits 1st reminder.
	if out := a.pollRemindersOnce(ctx); out != pollEmitted {
		t.Fatalf("Day 1 first poll = %s, want emitted", out)
	}
	if evHub.count() != 1 {
		t.Fatalf("expected 1 event on Day 1, got %d", evHub.count())
	}

	// Day 1 (2026-11-29 15:00): same task same day -> max once per day, suppressed (0 events).
	clock = time.Date(2026, 11, 29, 15, 0, 0, 0, loc)
	if out := a.pollRemindersOnce(ctx); out != pollNoop {
		t.Fatalf("Day 1 second poll = %s, want noop", out)
	}
	if evHub.count() != 1 {
		t.Fatalf("same-day duplicate reminder emitted: %d", evHub.count())
	}

	// Day 2 (2026-11-30 10:00): overdue 1d, consecutive count was 1 -> emits 2nd reminder (warning).
	clock = time.Date(2026, 11, 30, 10, 0, 0, 0, loc)
	if out := a.pollRemindersOnce(ctx); out != pollEmitted {
		t.Fatalf("Day 2 poll = %s, want emitted", out)
	}
	if evHub.count() != 2 || evHub.all()[1].Severity != wire.AssistantEventSeverityWarning {
		t.Fatalf("expected 2nd event with warning severity, got %+v", evHub.all())
	}

	// Day 3 (2026-12-01) & Day 4 (2026-12-02): after 2 consecutive reminders, downshifted to every 3 days!
	clock = time.Date(2026, 12, 1, 10, 0, 0, 0, loc)
	if out := a.pollRemindersOnce(ctx); out != pollNoop {
		t.Fatalf("Day 3 poll = %s, want noop (downshifted to 3d)", out)
	}
	clock = time.Date(2026, 12, 2, 10, 0, 0, 0, loc)
	if out := a.pollRemindersOnce(ctx); out != pollNoop {
		t.Fatalf("Day 4 poll = %s, want noop (downshifted to 3d)", out)
	}
	if evHub.count() != 2 {
		t.Fatalf("expected still 2 events during 3-day cooldown, got %d", evHub.count())
	}

	// Reload store from disk to verify persistence across process restarts!
	reloaded, err := openReminderStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a.reminders = reloaded

	// Day 5 (2026-12-03, 3 days after Day 2): emits 3rd reminder!
	clock = time.Date(2026, 12, 3, 10, 0, 0, 0, loc)
	if out := a.pollRemindersOnce(ctx); out != pollEmitted {
		t.Fatalf("Day 5 poll after reload = %s, want emitted", out)
	}
	if evHub.count() != 3 {
		t.Fatalf("expected 3rd event on Day 5, got %d", evHub.count())
	}

	// Also verify a task already overdue >7 days downshifts immediately to once every 3 days.
	tasksMu.Lock()
	currentTasks = []task{
		{ID: "t-old", Title: "Ancient overdue task", Status: "needsAction", Due: "2026-11-20T00:00:00.000Z"},
	}
	tasksMu.Unlock()

	// Day 5 (13d overdue > 7d): first reminder fires once.
	if out := a.pollRemindersOnce(ctx); out != pollEmitted {
		t.Fatalf("overdue>7d first poll = %s, want emitted", out)
	}
	// Day 6 (+1d) & Day 7 (+2d): suppressed!
	clock = time.Date(2026, 12, 4, 10, 0, 0, 0, loc)
	if out := a.pollRemindersOnce(ctx); out != pollNoop {
		t.Fatalf("overdue>7d +1d = %s, want noop", out)
	}
	clock = time.Date(2026, 12, 5, 10, 0, 0, 0, loc)
	if out := a.pollRemindersOnce(ctx); out != pollNoop {
		t.Fatalf("overdue>7d +2d = %s, want noop", out)
	}
	// Day 8 (+3d): fires again!
	clock = time.Date(2026, 12, 6, 10, 0, 0, 0, loc)
	if out := a.pollRemindersOnce(ctx); out != pollEmitted {
		t.Fatalf("overdue>7d +3d = %s, want emitted", out)
	}
	if writeMethods.Load() != 0 {
		t.Fatalf("reminder poller must never mutate Google Tasks, got %d non-GET requests", writeMethods.Load())
	}
}

func TestRemindersExternalNewImminentQuietHoursBackoffAndZeroCredTouch(t *testing.T) {
	var tasksMu sync.Mutex
	currentTasks := []task{
		{ID: "t-existing-tomorrow", Title: "Pre-existing tomorrow", Status: "needsAction", Due: "2026-11-30T00:00:00.000Z"},
	}
	var apiCalls atomic.Int32
	var writeMethods atomic.Int32

	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"SYNTH_AT_REM2","expires_in":3600}`))
	}))
	defer oauthSrv.Close()

	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiCalls.Add(1)
		if r.Method != http.MethodGet {
			writeMethods.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/users/@me/lists" {
			_, _ = w.Write([]byte(`{"items":[{"id":"@default","title":"My Tasks"}]}`))
			return
		}
		tasksMu.Lock()
		items := append([]task(nil), currentTasks...)
		tasksMu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
	}))
	defer tasksSrv.Close()

	dir := t.TempDir()
	ts := newTestTokenSource(t, dir, "cid.apps.googleusercontent.com", "SYNTH_CS_CRED", "SYNTH_RT_CRED", "", oauthSrv.URL)
	ts.http = oauthSrv.Client()
	// Save Personal JSON + refresh token so all three credential files exist on disk.
	if err := ts.savePersonalClientJSON(oauthClientCreds{
		ClientID:     "cid.apps.googleusercontent.com",
		ClientSecret: "SYNTH_CS_CRED",
		ProjectID:    "cred-guard-proj",
	}); err != nil {
		t.Fatal(err)
	}
	if err := ts.vault.save("SYNTH_RT_CRED"); err != nil {
		t.Fatal(err)
	}
	ts.cfg.RefreshToken = "SYNTH_RT_CRED"

	// Snapshot exact hash + modtime + mode of all 3 credential files BEFORE reminder polling.
	type fileSnap struct {
		sha  string
		mode os.FileMode
		mod  time.Time
	}
	credFiles := []string{".oauth-client.key", "oauth-client.enc", "oauth-token.enc"}
	before := map[string]fileSnap{}
	for _, name := range credFiles {
		p := filepath.Join(dir, name)
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("missing credential file %s: %v", name, err)
		}
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		before[name] = fileSnap{sha: hex.EncodeToString(sum[:]), mode: info.Mode().Perm(), mod: info.ModTime()}
	}

	remStore, err := openReminderStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	evHub := &fakeEventHub{}
	loc, _ := time.LoadLocation("Asia/Shanghai")
	clock := time.Date(2026, 11, 29, 10, 0, 0, 0, loc)

	a := &app{
		client:          newClient(tasksSrv.URL, ts),
		eventHub:        evHub,
		receipts:        newWriteStore(""),
		reminders:       remStore,
		reminderCfg:     defaultReminderConfig(),
		defaultTaskList: "@default",
		timezone:        "Asia/Shanghai",
		now:             func() time.Time { return clock },
	}
	a.client.http = tasksSrv.Client()
	ctx := context.Background()

	// 1. First poll initializes baseline (tomorrow task is pre-existing -> 0 events, 0 model tokens).
	if out := a.pollRemindersOnce(ctx); out != pollNoop {
		t.Fatalf("baseline poll = %s, want noop", out)
	}
	if evHub.count() != 0 {
		t.Fatalf("expected 0 events on baseline poll, got %d", evHub.count())
	}

	// 2. Locally created imminent task recorded via noteLocallyCreatedTask must NOT trigger external-new alert.
	a.noteLocallyCreatedTask(task{ID: "t-local-new", TaskListID: "@default", Due: "2026-11-30T00:00:00.000Z"})
	tasksMu.Lock()
	currentTasks = append(currentTasks, task{ID: "t-local-new", Title: "Created in Persona", Status: "needsAction", Due: "2026-11-30T00:00:00.000Z"})
	tasksMu.Unlock()
	if out := a.pollRemindersOnce(ctx); out != pollNoop || evHub.count() != 0 {
		t.Fatalf("locally created tomorrow task should not trigger external-new alert: out=%s count=%d", out, evHub.count())
	}

	// 3. Quiet hours (23:15 local) suppresses API polling and events completely.
	clock = time.Date(2026, 11, 29, 23, 15, 0, 0, loc)
	tasksMu.Lock()
	currentTasks = append(currentTasks, task{ID: "t-ext-new", Title: "Flight check-in", Status: "needsAction", Due: "2026-11-30T00:00:00.000Z"})
	tasksMu.Unlock()
	callsBeforeQuiet := apiCalls.Load()
	if out := a.pollRemindersOnce(ctx); out != pollQuietHours {
		t.Fatalf("quiet hours poll = %s, want quiet_hours", out)
	}
	if apiCalls.Load() != callsBeforeQuiet || evHub.count() != 0 {
		t.Fatalf("quiet hours must make 0 API calls and 0 events")
	}

	// 4. Morning after quiet hours (08:30 local): rate_limited triggers backoff without losing task!
	clock = time.Date(2026, 11, 30, 8, 30, 0, 0, loc)
	evHub.errFn = func(wire.AssistantEventParams) error {
		return &ext.Error{Code: wire.AssistantErrorCodeRateLimited, Message: "slow down", Data: json.RawMessage(`{"retry_after":120}`)}
	}
	if out := a.pollRemindersOnce(ctx); out != pollEmitBackedOff {
		t.Fatalf("rate_limited poll = %s, want emit_backed_off", out)
	}
	// Within 120s backoff -> skipped with 0 API calls.
	clock = clock.Add(60 * time.Second)
	callsDuringBackoff := apiCalls.Load()
	if out := a.pollRemindersOnce(ctx); out != pollBackedOff || apiCalls.Load() != callsDuringBackoff {
		t.Fatalf("expected backed_off within retry_after window, got %s", out)
	}

	// 5. After retry_after expires -> test no_main_conversation backoff (6h).
	clock = clock.Add(61 * time.Second)
	evHub.errFn = func(wire.AssistantEventParams) error {
		return &ext.Error{Code: wire.AssistantErrorCodeNoMainConversation, Message: "no main conversation"}
	}
	if out := a.pollRemindersOnce(ctx); out != pollEmitBackedOff {
		t.Fatalf("no_main_conversation poll = %s, want emit_backed_off", out)
	}
	clock = clock.Add(1 * time.Hour)
	if out := a.pollRemindersOnce(ctx); out != pollBackedOff {
		t.Fatalf("expected backed_off during 6h no_main_conversation window, got %s", out)
	}

	// 6. After 6h backoff expires -> test assistant_offline backoff (15m).
	clock = clock.Add(5*time.Hour + time.Minute)
	evHub.errFn = func(wire.AssistantEventParams) error {
		return &ext.Error{Code: wire.AssistantErrorCodeAssistantOffline, Message: "offline"}
	}
	if out := a.pollRemindersOnce(ctx); out != pollEmitBackedOff {
		t.Fatalf("assistant_offline poll = %s, want emit_backed_off", out)
	}
	clock = clock.Add(5 * time.Minute)
	if out := a.pollRemindersOnce(ctx); out != pollBackedOff {
		t.Fatalf("expected backed_off during assistant_offline cooldown, got %s", out)
	}

	// 7. After assistant_offline backoff expires -> succeeds and emits external-new + due events!
	clock = clock.Add(11 * time.Minute)
	evHub.errFn = nil
	if out := a.pollRemindersOnce(ctx); out != pollEmitted {
		t.Fatalf("recovery poll = %s, want emitted", out)
	}
	evs := evHub.all()
	if len(evs) == 0 {
		t.Fatal("expected emitted event after backoff recovery")
	}
	foundExtNew := false
	for _, ev := range evs {
		if strings.Contains(ev.Title, "Flight check-in") || strings.Contains(ev.Body, "Flight check-in") {
			foundExtNew = true
		}
		if ev.Key == "" || ev.Title == "" || ev.ActionHint == "" {
			t.Errorf("incomplete AssistantEventParams: %+v", ev)
		}
	}
	if !foundExtNew {
		t.Fatalf("expected Flight check-in in emitted events, got %+v", evs)
	}

	// 8. Verify reminder-state.json exists (0600) AND all 3 credential files are 100% untouched!
	remInfo, err := os.Stat(filepath.Join(dir, reminderStateFileName))
	if err != nil {
		t.Fatalf("expected reminder-state.json to exist: %v", err)
	}
	if remInfo.Mode().Perm() != 0600 {
		t.Fatalf("reminder-state.json mode = %o, want 0600", remInfo.Mode().Perm())
	}
	for _, name := range credFiles {
		p := filepath.Join(dir, name)
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("credential file %s missing after reminder polls: %v", name, err)
		}
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		gotSHA := hex.EncodeToString(sum[:])
		if gotSHA != before[name].sha || info.Mode().Perm() != before[name].mode || !info.ModTime().Equal(before[name].mod) {
			t.Fatalf("credential file %s was touched! before=%+v after={sha:%s mode:%o mod:%v}", name, before[name], gotSHA, info.Mode().Perm(), info.ModTime())
		}
	}
	if writeMethods.Load() != 0 {
		t.Fatalf("reminder poller must never mutate Google Tasks, got %d non-GET requests", writeMethods.Load())
	}
}

func TestReminderBackgroundGoroutineLoopDeterministic(t *testing.T) {
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"SYNTH_AT_LOOP","expires_in":3600}`))
	}))
	defer oauthSrv.Close()

	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/users/@me/lists" {
			_, _ = w.Write([]byte(`{"items":[{"id":"@default","title":"My Tasks"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[{"id":"t1","title":"Loop due task","status":"needsAction","due":"2026-11-29T00:00:00.000Z"}]}`))
	}))
	defer tasksSrv.Close()

	ts := newTestTokenSource(t, t.TempDir(), "cid.apps.googleusercontent.com", "SYNTH_CS", "SYNTH_RT", "", oauthSrv.URL)
	ts.http = oauthSrv.Client()
	evHub := &fakeEventHub{}
	loc, _ := time.LoadLocation("Asia/Shanghai")
	clock := time.Date(2026, 11, 29, 10, 0, 0, 0, loc)

	a := &app{
		client:          newClient(tasksSrv.URL, ts),
		eventHub:        evHub,
		receipts:        newWriteStore(""),
		reminders:       newReminderStore(""),
		reminderCfg:     defaultReminderConfig(),
		defaultTaskList: "@default",
		timezone:        "Asia/Shanghai",
		now:             func() time.Time { return clock },
	}
	a.client.http = tasksSrv.Client()

	ticks := make(chan time.Time)
	doneTick := make(chan pollOutcome, 2)
	a.startReminderLoopWithChannel(context.Background(), ticks, func(out pollOutcome) {
		doneTick <- out
	})
	defer a.stopReminderLoop()

	ticks <- clock
	if out := <-doneTick; out != pollEmitted {
		t.Fatalf("first tick = %s, want emitted", out)
	}
	ticks <- clock
	if out := <-doneTick; out != pollNoop {
		t.Fatalf("second same-day tick = %s, want noop", out)
	}
	if evHub.count() != 1 {
		t.Fatalf("expected 1 event across 2 same-day ticks, got %d", evHub.count())
	}
}

func TestRemindersLocalCreateMoveAndReopenWithRealDefaultListID(t *testing.T) {
	const (
		primaryID = "MDk4NzY1NDMyMQ"
		workID    = "bGlzdC13b3Jr"
	)
	var mu sync.Mutex
	listsData := map[string][]task{
		primaryID: {
			{
				ID:        "t-done",
				Title:     "Previously finished task",
				Status:    "completed",
				Completed: "2026-11-29T01:00:00.000Z",
				Due:       "2026-11-30T00:00:00.000Z",
			},
		},
		workID: {},
	}
	resolveList := func(raw string) string {
		if raw == "" || raw == "@default" {
			return primaryID
		}
		return raw
	}

	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"SYNTH_AT_DEF","expires_in":3600}`))
	}))
	defer oauthSrv.Close()

	var tasksSrvURL string
	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/users/@me/lists" {
			_, _ = w.Write([]byte(`{"items":[{"id":"MDk4NzY1NDMyMQ","title":"My Tasks"},{"id":"bGlzdC13b3Jr","title":"Work"}]}`))
			return
		}
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) < 3 || parts[0] != "lists" || parts[2] != "tasks" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		lid := resolveList(parts[1])

		mu.Lock()
		defer mu.Unlock()

		switch {
		case r.Method == http.MethodGet && len(parts) == 3:
			showCompleted := r.URL.Query().Get("showCompleted") == "true"
			var items []task
			for _, it := range listsData[lid] {
				if !showCompleted && it.Status == "completed" {
					continue
				}
				items = append(items, it)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})

		case r.Method == http.MethodPost && len(parts) == 3:
			var body struct {
				Title string `json:"title"`
				Due   string `json:"due"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			created := task{
				ID:     "t-created",
				Title:  body.Title,
				Status: "needsAction",
				Due:    body.Due,
			}
			listsData[lid] = append(listsData[lid], created)
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":       created.ID,
				"title":    created.Title,
				"status":   created.Status,
				"due":      created.Due,
				"selfLink": tasksSrvURL + "/lists/" + lid + "/tasks/" + created.ID,
			})

		case r.Method == http.MethodPost && len(parts) == 5 && parts[4] == "move":
			tid := parts[3]
			dest := resolveList(r.URL.Query().Get("destinationTasklist"))
			var moved task
			found := false
			kept := listsData[lid][:0]
			for _, it := range listsData[lid] {
				if it.ID == tid {
					moved = it
					found = true
					continue
				}
				kept = append(kept, it)
			}
			listsData[lid] = kept
			if !found {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			listsData[dest] = append(listsData[dest], moved)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":       moved.ID,
				"title":    moved.Title,
				"status":   moved.Status,
				"due":      moved.Due,
				"selfLink": tasksSrvURL + "/lists/" + dest + "/tasks/" + moved.ID,
			})

		case r.Method == http.MethodPatch && len(parts) == 4:
			tid := parts[3]
			var patch map[string]any
			_ = json.NewDecoder(r.Body).Decode(&patch)
			for i, it := range listsData[lid] {
				if it.ID == tid {
					if st, ok := patch["status"].(string); ok {
						it.Status = st
					}
					if _, hasComp := patch["completed"]; hasComp && patch["completed"] == nil {
						it.Completed = ""
					}
					listsData[lid][i] = it
					_ = json.NewEncoder(w).Encode(map[string]any{
						"id":       it.ID,
						"title":    it.Title,
						"status":   it.Status,
						"due":      it.Due,
						"selfLink": tasksSrvURL + "/lists/" + lid + "/tasks/" + it.ID,
					})
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer tasksSrv.Close()
	tasksSrvURL = tasksSrv.URL

	dir := t.TempDir()
	ts := newTestTokenSource(t, dir, "cid.apps.googleusercontent.com", "SYNTH_CS", "SYNTH_RT", "", oauthSrv.URL)
	ts.http = oauthSrv.Client()
	remStore, err := openReminderStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	evHub := &fakeEventHub{}
	loc, _ := time.LoadLocation("Asia/Shanghai")
	clock := time.Date(2026, 11, 29, 10, 0, 0, 0, loc)

	a := &app{
		client:          newClient(tasksSrv.URL, ts),
		eventHub:        evHub,
		receipts:        newWriteStore(""),
		reminders:       remStore,
		reminderCfg:     defaultReminderConfig(),
		defaultTaskList: "@default",
		timezone:        "Asia/Shanghai",
		now:             func() time.Time { return clock },
	}
	a.client.http = tasksSrv.Client()
	ctx := context.Background()

	// Baseline poll initializes KnownTasks against real list IDs.
	if out := a.pollRemindersOnce(ctx); out != pollNoop || evHub.count() != 0 {
		t.Fatalf("baseline poll = %s, events = %d", out, evHub.count())
	}

	// 1. Create an imminent task on @default via gtasks_create -> must NOT fire external-new alert.
	if _, err := a.doAction(ctx, "req-create-1", "gtasks_create", json.RawMessage(`{"title":"Local default task","due":"2026-11-30"}`)); err != nil {
		t.Fatalf("gtasks_create failed: %v", err)
	}
	if out := a.pollRemindersOnce(ctx); out != pollNoop || evHub.count() != 0 {
		t.Fatalf("locally created @default task triggered false reminder: out=%s events=%+v", out, evHub.all())
	}

	// 2. Move the imminent task to another list via gtasks_update -> must NOT fire external-new alert.
	if _, err := a.doAction(ctx, "req-move-1", "gtasks_update", json.RawMessage(`{"task_id":"t-created","destination_tasklist":"bGlzdC13b3Jr"}`)); err != nil {
		t.Fatalf("gtasks_update move failed: %v", err)
	}
	if out := a.pollRemindersOnce(ctx); out != pollNoop || evHub.count() != 0 {
		t.Fatalf("locally moved task triggered false reminder: out=%s events=%+v", out, evHub.all())
	}

	// 3. Reopen a completed imminent task via gtasks_complete(completed=false) -> must NOT fire external-new alert.
	if _, err := a.doAction(ctx, "req-reopen-1", "gtasks_complete", json.RawMessage(`{"task_id":"t-done","completed":false}`)); err != nil {
		t.Fatalf("gtasks_complete reopen failed: %v", err)
	}
	if out := a.pollRemindersOnce(ctx); out != pollNoop || evHub.count() != 0 {
		t.Fatalf("locally reopened task triggered false reminder: out=%s events=%+v", out, evHub.all())
	}
}
