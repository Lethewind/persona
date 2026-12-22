package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// P1 #1 regression: verify page UI actions (create, complete, reopen, delete) all execute via doAction
// and never return "unknown action".
func TestPageActionsCreateCompleteReopenDelete(t *testing.T) {
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-page", "expires_in": 3600})
	}))
	defer oauthSrv.Close()

	var createCount, completeCount, reopenCount, deleteCount atomic.Int32
	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/users/@me/lists":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []taskList{{ID: "list-1", Title: "Inbox"}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/lists/list-1/tasks/t-1":
			_ = json.NewEncoder(w).Encode(task{ID: "t-1", Title: "Write tests", Status: "needsAction"})
		case r.Method == http.MethodGet && r.URL.Path == "/lists/list-1/tasks":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []task{{ID: "t-1", Title: "Write tests", Status: "needsAction"}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/lists/list-1/tasks":
			createCount.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = json.NewEncoder(w).Encode(task{ID: "t-created", Title: body["title"].(string), Status: "needsAction"})
		case r.Method == http.MethodPatch && r.URL.Path == "/lists/list-1/tasks/t-1":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["status"] == "completed" {
				completeCount.Add(1)
				_ = json.NewEncoder(w).Encode(task{ID: "t-1", Title: "Write tests", Status: "completed"})
			} else {
				reopenCount.Add(1)
				_ = json.NewEncoder(w).Encode(task{ID: "t-1", Title: "Write tests", Status: "needsAction"})
			}
		case r.Method == http.MethodDelete && r.URL.Path == "/lists/list-1/tasks/t-1":
			deleteCount.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer tasksSrv.Close()

	a, _ := newTestApp(t, oauthSrv.URL, tasksSrv.URL)
	ctx := context.Background()

	// 1. Page create flow: create -> submit-create -> confirm-create
	st := pageState{ListID: "list-1"}
	r1, err := a.action(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Action: "create", Locale: "en", TZ: "UTC", State: ext.EncodeState(st),
	}})
	if err != nil || r1.View == nil {
		t.Fatalf("page action create failed: %v", err)
	}
	r2, err := a.action(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Action: "submit-create", Locale: "en", TZ: "UTC", State: r1.View.State,
		Values: map[string]string{"title": "Ship fix", "due": "2026-12-02", "tasklist_id": "list-1"},
	}})
	if err != nil || r2.View == nil {
		t.Fatalf("page action submit-create failed: %v", err)
	}
	r3, err := a.action(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Action: "confirm-create", Locale: "en", TZ: "UTC", State: r2.View.State,
	}})
	if err != nil || !r3.Pop || !strings.Contains(r3.Toast, "t-created") || createCount.Load() != 1 {
		t.Fatalf("page action confirm-create failed: count=%d res=%+v err=%v", createCount.Load(), r3, err)
	}

	// 2. Page complete flow: open -> complete
	openRes, err := a.action(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Action: "detail", Locale: "en", TZ: "UTC", State: ext.EncodeState(st),
		Values: map[string]string{"id": "t-1", "list_id": "list-1"},
	}})
	if err != nil || openRes.View == nil {
		t.Fatalf("page action open failed: %v", err)
	}
	compRes, err := a.action(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Action: "complete", Locale: "en", TZ: "UTC", State: openRes.View.State,
	}})
	if err != nil || !compRes.Pop || !strings.Contains(compRes.Toast, "Completed") || completeCount.Load() != 1 {
		t.Fatalf("page action complete failed: count=%d res=%+v err=%v", completeCount.Load(), compRes, err)
	}

	// 3. Page reopen flow: open -> reopen
	openRes2, err := a.action(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Action: "detail", Locale: "en", TZ: "UTC", State: ext.EncodeState(st),
		Values: map[string]string{"id": "t-1", "list_id": "list-1"},
	}})
	if err != nil || openRes2.View == nil {
		t.Fatalf("page action open (reopen) failed: %v", err)
	}
	reopenRes, err := a.action(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Action: "reopen", Locale: "en", TZ: "UTC", State: openRes2.View.State,
	}})
	if err != nil || !reopenRes.Pop || !strings.Contains(reopenRes.Toast, "Reopened") || reopenCount.Load() != 1 {
		t.Fatalf("page action reopen failed: count=%d res=%+v err=%v", reopenCount.Load(), reopenRes, err)
	}

	// 4. Page delete flow: open -> ask-delete -> confirm-delete
	openRes3, err := a.action(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Action: "detail", Locale: "en", TZ: "UTC", State: ext.EncodeState(st),
		Values: map[string]string{"id": "t-1", "list_id": "list-1"},
	}})
	if err != nil || openRes3.View == nil {
		t.Fatalf("page action open (delete) failed: %v", err)
	}
	askDelRes, err := a.action(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Action: "ask-delete", Locale: "en", TZ: "UTC", State: openRes3.View.State,
	}})
	if err != nil || askDelRes.View == nil {
		t.Fatalf("page action ask-delete failed: %v", err)
	}
	delRes, err := a.action(ctx, &ext.UIRequest{UIParams: wire.UIParams{
		Action: "confirm-delete", Locale: "en", TZ: "UTC", State: askDelRes.View.State,
	}})
	if err != nil || !delRes.Pop || !strings.Contains(delRes.Toast, "Deleted") || deleteCount.Load() != 1 {
		t.Fatalf("page action confirm-delete failed: count=%d res=%+v err=%v", deleteCount.Load(), delRes, err)
	}
}

// P1 #2 regression: pasted OAuth client JSON must strictly restrict auth_uri, token_uri, and redirect_uris
// to Google official endpoints and loopback redirect URIs.
func TestOAuthClientJSONEndpointAndRedirectSecurity(t *testing.T) {
	goodCases := []struct {
		name string
		raw  string
	}{
		{
			"google_v1_auth_and_localhost",
			`{"installed":{"client_id":"cid.apps.googleusercontent.com","client_secret":"SYNTH_S","auth_uri":"https://accounts.google.com/o/oauth2/auth","token_uri":"https://oauth2.googleapis.com/token","redirect_uris":["http://localhost"]}}`,
		},
		{
			"google_v2_auth_and_ipv4_loopback_port",
			`{"installed":{"client_id":"cid.apps.googleusercontent.com","client_secret":"SYNTH_S","auth_uri":"https://accounts.google.com/o/oauth2/v2/auth","token_uri":"https://oauth2.googleapis.com/token","redirect_uris":["http://127.0.0.1:43210/callback"]}}`,
		},
		{
			"ipv6_loopback_redirect",
			`{"installed":{"client_id":"cid.apps.googleusercontent.com","client_secret":"SYNTH_S","redirect_uris":["http://[::1]:43210/cb"]}}`,
		},
	}
	for _, tc := range goodCases {
		t.Run("accept/"+tc.name, func(t *testing.T) {
			if _, err := parseGoogleClientJSON(tc.raw); err != nil {
				t.Fatalf("expected valid client JSON %s, got error: %v", tc.name, err)
			}
		})
	}

	badCases := []struct {
		name string
		raw  string
	}{
		{
			"evil_https_auth_uri",
			`{"installed":{"client_id":"cid","client_secret":"SYNTH_S","auth_uri":"https://evil.example.com/o/oauth2/auth"}}`,
		},
		{
			"auth_uri_userinfo_spoof",
			`{"installed":{"client_id":"cid","client_secret":"SYNTH_S","auth_uri":"https://accounts.google.com@evil.example.com/o/oauth2/auth"}}`,
		},
		{
			"auth_uri_port_override",
			`{"installed":{"client_id":"cid","client_secret":"SYNTH_S","auth_uri":"https://accounts.google.com:8443/o/oauth2/auth"}}`,
		},
		{
			"auth_uri_bad_path",
			`{"installed":{"client_id":"cid","client_secret":"SYNTH_S","auth_uri":"https://accounts.google.com/evil"}}`,
		},
		{
			"evil_https_token_uri",
			`{"installed":{"client_id":"cid","client_secret":"SYNTH_S","token_uri":"https://evil.example.com/token"}}`,
		},
		{
			"token_uri_userinfo_spoof",
			`{"installed":{"client_id":"cid","client_secret":"SYNTH_S","token_uri":"https://oauth2.googleapis.com@evil.example.com/token"}}`,
		},
		{
			"token_uri_bad_path",
			`{"installed":{"client_id":"cid","client_secret":"SYNTH_S","token_uri":"https://oauth2.googleapis.com/other"}}`,
		},
		{
			"external_https_redirect_uri",
			`{"web":{"client_id":"cid","client_secret":"SYNTH_S","redirect_uris":["https://example.com/oauth/callback"]}}`,
		},
		{
			"external_http_redirect_uri",
			`{"installed":{"client_id":"cid","client_secret":"SYNTH_S","redirect_uris":["http://evil.example.com/cb"]}}`,
		},
		{
			"https_loopback_redirect_uri",
			`{"installed":{"client_id":"cid","client_secret":"SYNTH_S","redirect_uris":["https://127.0.0.1/cb"]}}`,
		},
		{
			"redirect_uri_userinfo_spoof",
			`{"installed":{"client_id":"cid","client_secret":"SYNTH_S","redirect_uris":["http://user@localhost/cb"]}}`,
		},
	}
	for _, tc := range badCases {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			if creds, err := parseGoogleClientJSON(tc.raw); err == nil {
				t.Fatalf("expected %s to be rejected, got creds=%+v", tc.name, creds)
			}
		})
	}

	// Reloading tampered endpoints from oauth-client.enc must fall back to Google official defaults.
	dir := t.TempDir()
	cv := newClientVault(dir)
	if err := cv.save(oauthClientCreds{
		ClientID:     "cid.apps.googleusercontent.com",
		ClientSecret: "SYNTH_S",
		AuthURI:      "https://evil.example.com/auth",
		TokenURI:     "https://evil.example.com/token",
		RedirectURI:  "https://example.com/oauth/callback",
		ClientType:   "installed",
	}); err != nil {
		t.Fatalf("save tampered vault: %v", err)
	}
	ts := newTokenSource(oauthConfig{DataDir: dir}, nil)
	if ts.cfg.AuthURL != defaultAuthURL || ts.cfg.TokenURL != defaultTokenURL || ts.cfg.RedirectURI != defaultRedirectURI {
		t.Fatalf("tampered vault endpoints were not sanitized: auth=%q token=%q redirect=%q", ts.cfg.AuthURL, ts.cfg.TokenURL, ts.cfg.RedirectURI)
	}
}

// P1 #3 + P2 #1 regression: persistent write receipts block duplicate creation after failure/timeout
// and surface explicit partial-update outcome when patch succeeds and move fails.
func TestWriteActionsReceiptsIdempotencyAndPartialUpdate(t *testing.T) {
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-receipt", "expires_in": 3600})
	}))
	defer oauthSrv.Close()

	var createHits, patchHits, moveHits atomic.Int32
	var failCreate, failMove atomic.Bool
	failCreate.Store(true)
	failMove.Store(true)

	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/lists/list-a/tasks":
			createHits.Add(1)
			if failCreate.Load() {
				w.WriteHeader(http.StatusGatewayTimeout)
				return
			}
			_ = json.NewEncoder(w).Encode(task{ID: "t-new", Title: "Idempotent task"})
		case r.Method == http.MethodPatch && r.URL.Path == "/lists/list-a/tasks/t-1":
			patchHits.Add(1)
			_ = json.NewEncoder(w).Encode(task{ID: "t-1", Title: "Patched title"})
		case r.Method == http.MethodPost && r.URL.Path == "/lists/list-a/tasks/t-1/move":
			moveHits.Add(1)
			if failMove.Load() {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			_ = json.NewEncoder(w).Encode(task{ID: "t-1", Title: "Patched title"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer tasksSrv.Close()

	a, _ := newTestApp(t, oauthSrv.URL, tasksSrv.URL)
	ctx := context.Background()

	// 1. gtasks_create fails (simulating timeout) -> receipt stays pending -> retry with same request_id must NOT duplicate POST
	createRaw := json.RawMessage(`{"title":"Idempotent task","tasklist_id":"list-a"}`)
	if _, err := a.doAction(ctx, "req-timeout-1", "gtasks_create", createRaw); err == nil {
		t.Fatal("expected first create to fail on 504")
	}
	failCreate.Store(false)
	_, err := a.doAction(ctx, "req-timeout-1", "gtasks_create", createRaw)
	if err == nil || !strings.Contains(err.Error(), "unknown outcome") {
		t.Fatalf("expected unknown outcome block on pending receipt retry, got %v", err)
	}
	if createHits.Load() != 1 {
		t.Fatalf("expected 1 create POST (no duplicate on pending retry), got %d", createHits.Load())
	}

	// 2. gtasks_update where patch succeeds and move fails -> explicit partial-update error + pending receipt persisted across reload
	updRaw := json.RawMessage(`{"task_id":"t-1","tasklist_id":"list-a","title":"Patched title","destination_tasklist":"list-b"}`)
	_, err = a.doAction(ctx, "req-partial-1", "gtasks_update", updRaw)
	if err == nil || !strings.Contains(err.Error(), "partial update") || !strings.Contains(err.Error(), "Patched title") {
		t.Fatalf("expected explicit partial-update error, got %v", err)
	}
	if patchHits.Load() != 1 || moveHits.Load() != 1 {
		t.Fatalf("expected 1 patch + 1 move attempt, got %d/%d", patchHits.Load(), moveHits.Load())
	}

	// Reload writeStore from disk to confirm pending receipt survived restart and blocks blind retry
	reloaded, rerr := openWriteStore(filepath.Dir(a.receipts.path))
	if rerr != nil {
		t.Fatalf("reopen writeStore: %v", rerr)
	}
	a.receipts = reloaded
	failMove.Store(false)
	_, err = a.doAction(ctx, "req-partial-1", "gtasks_update", updRaw)
	if err == nil || !strings.Contains(err.Error(), "unknown outcome") {
		t.Fatalf("expected pending receipt after reload to block retry, got %v", err)
	}
	if patchHits.Load() != 1 || moveHits.Load() != 1 {
		t.Fatalf("retry after partial update must not re-execute patch/move, got %d/%d", patchHits.Load(), moveHits.Load())
	}
}

// P2 #3a regression: persist-before-emit prevents duplicate reminder window when state save fails.
func TestRemindersPersistBeforeEmitPreventsDuplicateWindow(t *testing.T) {
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-rem", "expires_in": 3600})
	}))
	defer oauthSrv.Close()

	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/users/@me/lists":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []taskList{{ID: "l1", Title: "Main"}}})
		case r.Method == http.MethodGet && r.URL.Path == "/lists/l1/tasks":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []task{{ID: "due-1", Title: "Pay rent", Status: "needsAction", Due: "2026-11-30T00:00:00.000Z"}},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer tasksSrv.Close()

	a, _ := newTestApp(t, oauthSrv.URL, tasksSrv.URL)
	fixedNow := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	a.now = func() time.Time { return fixedNow }
	a.timezone = "UTC"
	a.reminderCfg = defaultReminderConfig()
	a.reminderCfg.Quiet = quietWindow{}

	evHub := &fakeEventHub{}
	a.eventHub = evHub

	// Force saveLocked to fail by pointing reminderStore path into a non-directory file path.
	blockerFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blockerFile, []byte("x"), 0600); err != nil {
		t.Fatalf("write blocker file: %v", err)
	}
	a.reminders = newReminderStore(filepath.Join(blockerFile, "reminders-state.json"))

	outcome := a.pollRemindersOnce(context.Background())
	if outcome != pollSaveError {
		t.Fatalf("outcome = %q, want %q when pre-emit save fails", outcome, pollSaveError)
	}
	if len(evHub.events) != 0 {
		t.Fatalf("expected 0 emitted events when pre-emit save fails, got %d", len(evHub.events))
	}

	// Now with a writable store: emit succeeds and state is durably saved on disk before emit,
	// so reloading reminderStore from disk immediately prevents duplicate emit on restart.
	dir := t.TempDir()
	var rerr error
	a.reminders, rerr = openReminderStore(dir)
	if rerr != nil {
		t.Fatalf("openReminderStore: %v", rerr)
	}
	if got := a.pollRemindersOnce(context.Background()); got != pollEmitted {
		t.Fatalf("writable poll outcome = %q, want %q", got, pollEmitted)
	}
	if len(evHub.events) != 1 {
		t.Fatalf("expected 1 emitted event, got %d", len(evHub.events))
	}
	reloaded, err := openReminderStore(dir)
	if err != nil {
		t.Fatalf("reopen reminderStore: %v", err)
	}
	a.reminders = reloaded
	if got := a.pollRemindersOnce(context.Background()); got != pollNoop {
		t.Fatalf("post-restart poll outcome = %q, want %q (no duplicate reminder)", got, pollNoop)
	}
	if len(evHub.events) != 1 {
		t.Fatalf("expected still 1 emitted event after restart, got %d", len(evHub.events))
	}
}

// P2 #3b regression: 10-list or 2-page truncation must NOT prune previously known tasks.
func TestRemindersTruncatedScanPreservesKnownTasks(t *testing.T) {
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-trunc", "expires_in": 3600})
	}))
	defer oauthSrv.Close()

	t.Run("10_list_truncation", func(t *testing.T) {
		lists := make([]taskList, 0, maxTaskListsToScan+1)
		for i := 1; i <= maxTaskListsToScan+1; i++ {
			lists = append(lists, taskList{ID: fmt.Sprintf("list-%d", i), Title: fmt.Sprintf("L%d", i)})
		}
		tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/users/@me/lists" {
				_ = json.NewEncoder(w).Encode(map[string]any{"items": lists})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []task{}})
		}))
		defer tasksSrv.Close()

		a, _ := newTestApp(t, oauthSrv.URL, tasksSrv.URL)
		a.now = func() time.Time { return time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC) }
		a.timezone = "UTC"
		a.reminderCfg = defaultReminderConfig()
		a.reminderCfg.Quiet = quietWindow{}
		a.eventHub = &fakeEventHub{}
		a.reminders = newReminderStore(filepath.Join(t.TempDir(), "reminders-state.json"))

		hiddenKey := reminderTaskKey("list-11", "task-hidden")
		a.reminders.state.Initialized = true
		a.reminders.state.KnownTasks[hiddenKey] = knownTaskSnapshot{Due: "2026-12-05", SeenAt: a.now()}
		a.reminders.state.Tasks[hiddenKey] = taskReminderRec{LastRemindedDate: "2026-11-29", LastDue: "2026-12-05"}

		if got := a.pollRemindersOnce(context.Background()); got != pollNoop {
			t.Fatalf("outcome = %q, want noop", got)
		}
		if _, ok := a.reminders.state.KnownTasks[hiddenKey]; !ok {
			t.Fatalf("10-list truncation pruned un-scanned task %s from KnownTasks", hiddenKey)
		}
		if _, ok := a.reminders.state.Tasks[hiddenKey]; !ok {
			t.Fatalf("10-list truncation pruned un-scanned task %s from Tasks", hiddenKey)
		}
	})

	t.Run("2_page_truncation", func(t *testing.T) {
		tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/users/@me/lists" {
				_ = json.NewEncoder(w).Encode(map[string]any{"items": []taskList{{ID: "l1", Title: "Big"}}})
				return
			}
			pt := r.URL.Query().Get("pageToken")
			switch pt {
			case "":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items":         []task{{ID: "p1-t1", Title: "Page 1 task", Status: "needsAction"}},
					"nextPageToken": "tok-page-2",
				})
			case "tok-page-2":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items":         []task{{ID: "p2-t1", Title: "Page 2 task", Status: "needsAction"}},
					"nextPageToken": "tok-page-3",
				})
			default:
				t.Errorf("unexpected extra page fetch: %q", pt)
				w.WriteHeader(http.StatusInternalServerError)
			}
		}))
		defer tasksSrv.Close()

		a, _ := newTestApp(t, oauthSrv.URL, tasksSrv.URL)
		a.now = func() time.Time { return time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC) }
		a.timezone = "UTC"
		a.reminderCfg = defaultReminderConfig()
		a.reminderCfg.Quiet = quietWindow{}
		a.eventHub = &fakeEventHub{}
		a.reminders = newReminderStore(filepath.Join(t.TempDir(), "reminders-state.json"))

		page3Key := reminderTaskKey("l1", "p3-t1")
		a.reminders.state.Initialized = true
		a.reminders.state.KnownTasks[page3Key] = knownTaskSnapshot{Due: "2026-12-05", SeenAt: a.now()}
		a.reminders.state.Tasks[page3Key] = taskReminderRec{LastRemindedDate: "2026-11-29", LastDue: "2026-12-05"}

		if got := a.pollRemindersOnce(context.Background()); got != pollNoop {
			t.Fatalf("outcome = %q, want noop", got)
		}
		if _, ok := a.reminders.state.KnownTasks[page3Key]; !ok {
			t.Fatalf("2-page truncation pruned page-3 task %s from KnownTasks", page3Key)
		}
		if _, ok := a.reminders.state.Tasks[page3Key]; !ok {
			t.Fatalf("2-page truncation pruned page-3 task %s from Tasks", page3Key)
		}
	})
}

// P2-1 regression: assets/LICENSE must attribute Google Tasks (Simple Icons googletasks.svg) with zero Steam/Valve leftovers.
func TestAssetsLicenseAttributionMatchesGoogleTasks(t *testing.T) {
	data, err := os.ReadFile("assets/LICENSE")
	if err != nil {
		t.Fatalf("read assets/LICENSE: %v", err)
	}
	text := string(data)
	lower := strings.ToLower(text)
	for _, forbidden := range []string{"steam", "valve"} {
		if strings.Contains(lower, forbidden) {
			t.Fatalf("assets/LICENSE contains forbidden leftover %q", forbidden)
		}
	}
	for _, want := range []string{"googletasks.svg", "Google LLC (Google Tasks)", "#4285F4"} {
		if !strings.Contains(text, want) {
			t.Fatalf("assets/LICENSE missing expected attribution %q", want)
		}
	}
}

// P2-2 regression: writeStore rotates oldest done receipts past 256 writes, preserves all pending receipts,
// rejects only when all 256 receipts are pending, and persists 0600 consistently across reload.
func TestWriteStoreEvictsOldestDonePreservesPendingAndPersists0600(t *testing.T) {
	dir := t.TempDir()
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("openWriteStore: %v", err)
	}
	baseTime := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var tick int64
	s.now = func() time.Time {
		tick++
		return baseTime.Add(time.Duration(tick) * time.Second)
	}

	// 1. Seed 10 pending receipts (failed upstream calls) + 250 done receipts (>256 total = 260 writes).
	for i := 0; i < 10; i++ {
		id := fmt.Sprintf("pend-%02d", i)
		if _, err := s.commit(id, "k-"+id, func() (string, error) {
			return "", fmt.Errorf("upstream timeout %d", i)
		}); err == nil {
			t.Fatalf("expected pending error for %s", id)
		}
	}
	var calls atomic.Int32
	for i := 0; i < 250; i++ {
		id := fmt.Sprintf("done-%03d", i)
		txt, err := s.commit(id, "k-"+id, func() (string, error) {
			calls.Add(1)
			return "ok-" + id, nil
		})
		if err != nil || txt != "ok-"+id {
			t.Fatalf("commit %s failed: txt=%q err=%v", id, txt, err)
		}
	}
	if calls.Load() != 250 {
		t.Fatalf("expected 250 fn calls, got %d", calls.Load())
	}
	if len(s.entries) != maxWriteReceipts {
		t.Fatalf("entries len = %d, want %d", len(s.entries), maxWriteReceipts)
	}

	// All 10 pending receipts MUST still be present (never evicted) and oldest 4 done (done-000..done-003) evicted.
	for i := 0; i < 10; i++ {
		id := fmt.Sprintf("pend-%02d", i)
		rec, ok := s.entries[id]
		if !ok || rec.Status != "pending" {
			t.Fatalf("pending receipt %s was lost or corrupted: ok=%v rec=%+v", id, ok, rec)
		}
	}
	for i := 0; i < 4; i++ {
		id := fmt.Sprintf("done-%03d", i)
		if _, ok := s.entries[id]; ok {
			t.Fatalf("oldest done receipt %s should have been evicted", id)
		}
	}

	// Latest done receipt MUST remain idempotent without re-running fn.
	replayTxt, err := s.commit("done-249", "k-done-249", func() (string, error) {
		calls.Add(1)
		return "should-not-run", nil
	})
	if err != nil || replayTxt != "ok-done-249" || calls.Load() != 250 {
		t.Fatalf("idempotent replay failed: txt=%q err=%v calls=%d", replayTxt, err, calls.Load())
	}

	// Verify persisted file permissions (0600) and reload consistency.
	info, err := os.Stat(s.path)
	if err != nil {
		t.Fatalf("stat write-receipts.json: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0600 {
		t.Fatalf("write-receipts.json perm = %04o, want 0600", perm)
	}
	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("reopen writeStore: %v", err)
	}
	if len(reloaded.entries) != maxWriteReceipts {
		t.Fatalf("reloaded entries = %d, want %d", len(reloaded.entries), maxWriteReceipts)
	}
	if rec, ok := reloaded.entries["done-249"]; !ok || rec.Status != "done" || rec.Text != "ok-done-249" {
		t.Fatalf("reloaded done-249 mismatch: ok=%v rec=%+v", ok, rec)
	}
	for i := 0; i < 10; i++ {
		id := fmt.Sprintf("pend-%02d", i)
		if rec, ok := reloaded.entries[id]; !ok || rec.Status != "pending" {
			t.Fatalf("reloaded pending %s missing: ok=%v rec=%+v", id, ok, rec)
		}
	}

	// 2. When all 256 receipts are pending, new request_id MUST be rejected.
	allPendDir := t.TempDir()
	ps, err := openWriteStore(allPendDir)
	if err != nil {
		t.Fatalf("openWriteStore all-pending: %v", err)
	}
	ps.now = s.now
	for i := 0; i < maxWriteReceipts; i++ {
		id := fmt.Sprintf("p-%03d", i)
		_, _ = ps.commit(id, "k-"+id, func() (string, error) { return "", fmt.Errorf("fail") })
	}
	_, err = ps.commit("p-overflow", "k-p-overflow", func() (string, error) { return "nope", nil })
	if err == nil || !strings.Contains(err.Error(), "full of pending") {
		t.Fatalf("expected full-of-pending error, got %v", err)
	}
}
