package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type fakeNotifier struct {
	invalidated []string
	authChanged int
}

func (f *fakeNotifier) Invalidate(id string) error {
	f.invalidated = append(f.invalidated, id)
	return nil
}

func (f *fakeNotifier) AuthChanged() error {
	f.authChanged++
	return nil
}

func newTestTokenSource(t *testing.T, dataDir, clientID, clientSecret, refreshToken, redirectURI, tokenURL string) *tokenSource {
	t.Helper()
	if dataDir == "" {
		dataDir = t.TempDir()
	}
	ts := newTokenSource(oauthConfig{
		TokenURL: tokenURL,
		DataDir:  dataDir,
	}, nil)
	if clientID != "" && clientSecret != "" {
		if err := ts.savePersonalClientJSON(oauthClientCreds{
			ClientID:     clientID,
			ClientSecret: clientSecret,
			RedirectURI:  redirectURI,
			AuthURI:      defaultAuthURL,
			TokenURI:     defaultTokenURL,
			ClientType:   "installed",
		}); err != nil {
			t.Fatalf("savePersonalClientJSON: %v", err)
		}
	}
	if refreshToken != "" {
		if err := ts.vault.save(refreshToken); err != nil {
			t.Fatalf("vault.save: %v", err)
		}
		ts = newTokenSource(oauthConfig{
			TokenURL: tokenURL,
			DataDir:  dataDir,
		}, nil)
	}
	return ts
}

func newTestApp(t *testing.T, tokenURL, tasksBase string) (*app, *fakeNotifier) {
	t.Helper()
	ts := newTestTokenSource(t, "", "test-client-id.apps.googleusercontent.com", "SYNTH_SECRET_VALUE_999", "SYNTH_REFRESH_TOKEN_888", "", tokenURL)
	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatalf("openWriteStore: %v", err)
	}
	notifier := &fakeNotifier{}
	return &app{
		client:          newClient(tasksBase, ts),
		hub:             notifier,
		receipts:        store,
		defaultTaskList: "@default",
		timezone:        "UTC",
	}, notifier
}

func TestOAuthCacheRefreshAnd401Retry(t *testing.T) {
	var tokenCalls atomic.Int32
	var apiCalls atomic.Int32

	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := tokenCalls.Add(1)
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		if r.Form.Get("grant_type") != "refresh_token" {
			t.Errorf("unexpected grant_type: %s", r.Form.Get("grant_type"))
		}
		tok := "SYNTH_ACCESS_TOKEN_1"
		if n >= 2 {
			tok = "SYNTH_ACCESS_TOKEN_2"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": tok,
			"expires_in":   3600,
			"token_type":   "Bearer",
		})
	}))
	defer oauthSrv.Close()

	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := apiCalls.Add(1)
		auth := r.Header.Get("Authorization")
		if n == 2 && auth == "Bearer SYNTH_ACCESS_TOKEN_1" {
			// Simulate token revocation/expiry on second API call -> triggers 401 retry
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":401,"message":"Invalid Credentials SYNTH_ACCESS_TOKEN_1"}}`))
			return
		}
		if n >= 3 && auth != "Bearer SYNTH_ACCESS_TOKEN_2" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items": []taskList{{ID: "list-1", Title: "My Tasks"}},
		})
	}))
	defer tasksSrv.Close()

	a, _ := newTestApp(t, oauthSrv.URL, tasksSrv.URL)

	// First call fetches token #1
	lists, err := a.client.listTaskLists(context.Background())
	if err != nil || len(lists) != 1 {
		t.Fatalf("call 1 failed: lists=%v err=%v", lists, err)
	}
	if got := tokenCalls.Load(); got != 1 {
		t.Fatalf("expected 1 token call, got %d", got)
	}

	// Second call gets 401 with cached token #1, invalidates, refreshes to token #2, retries and succeeds
	lists, err = a.client.listTaskLists(context.Background())
	if err != nil || len(lists) != 1 {
		t.Fatalf("call 2 (401 retry) failed: lists=%v err=%v", lists, err)
	}
	if got := tokenCalls.Load(); got != 2 {
		t.Fatalf("expected 2 token calls after 401 refresh, got %d", got)
	}

	// Third call uses cached token #2 (no extra token call)
	lists, err = a.client.listTaskLists(context.Background())
	if err != nil || len(lists) != 1 {
		t.Fatalf("call 3 (cached) failed: lists=%v err=%v", lists, err)
	}
	if got := tokenCalls.Load(); got != 2 {
		t.Fatalf("expected token cache hit (still 2 calls), got %d", got)
	}
}

func TestSecretAndTokenRedaction(t *testing.T) {
	const (
		secretVal  = "SYNTH_SUPER_SECRET_42"
		refreshVal = "SYNTH_REFRESH_SECRET_77"
		accessVal  = "SYNTH_ACCESS_SECRET_99"
	)

	// 1. OAuth error echoing secrets in body
	oauthErrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","detail":"` + secretVal + ` ` + refreshVal + `"}`))
	}))
	defer oauthErrSrv.Close()

	ts := newTestTokenSource(t, "", "cid", secretVal, refreshVal, "", oauthErrSrv.URL)
	a := &app{client: newClient("http://127.0.0.1:1", ts), receipts: newWriteStore("")}
	_, err := a.client.listTaskLists(context.Background())
	a.record(err)
	if err == nil {
		t.Fatal("expected error from failing OAuth server")
	}
	for _, sensitive := range []string{secretVal, refreshVal, accessVal} {
		if strings.Contains(err.Error(), sensitive) {
			t.Fatalf("OAuth error leaked sensitive value %q: %v", sensitive, err)
		}
	}
	stJSON, _ := json.Marshal(a.status())
	for _, sensitive := range []string{secretVal, refreshVal, accessVal} {
		if strings.Contains(string(stJSON), sensitive) {
			t.Fatalf("status() leaked sensitive value %q: %s", sensitive, stJSON)
		}
	}

	// 2. Tasks API persistent 401 echoing access token
	oauthOKSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": accessVal, "expires_in": 3600})
	}))
	defer oauthOKSrv.Close()

	tasksErrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"rejected ` + accessVal + ` ` + secretVal + `"}`))
	}))
	defer tasksErrSrv.Close()

	ts2 := newTestTokenSource(t, "", "cid", secretVal, refreshVal, "", oauthOKSrv.URL)
	c2 := newClient(tasksErrSrv.URL, ts2)
	_, err = c2.listTaskLists(context.Background())
	if err == nil {
		t.Fatal("expected error from persistent 401")
	}
	for _, sensitive := range []string{secretVal, refreshVal, accessVal} {
		if strings.Contains(err.Error(), sensitive) {
			t.Fatalf("Tasks API error leaked sensitive value %q: %v", sensitive, err)
		}
	}
}

func TestFilterTasksDateBoundaries(t *testing.T) {
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	items := []task{
		{ID: "t1", Title: "Overdue item", Status: "needsAction", Due: "2026-11-27T00:00:00.000Z"},
		{ID: "t2", Title: "Today item", Status: "needsAction", Due: "2026-11-28T00:00:00.000Z"},
		{ID: "t3", Title: "Upcoming +5d", Status: "needsAction", Due: "2026-12-03T00:00:00.000Z"},
		{ID: "t4", Title: "Far future +10d", Status: "needsAction", Due: "2026-12-08T00:00:00.000Z"},
		{ID: "t5", Title: "No due date", Status: "needsAction"},
		{ID: "t6", Title: "Done overdue", Status: "completed", Due: "2026-11-20T00:00:00.000Z"},
	}

	if got := filterTasks(items, "today", "open", "", now); len(got) != 1 || got[0].ID != "t2" {
		t.Fatalf("today filter mismatch: %+v", got)
	}
	if got := filterTasks(items, "overdue", "open", "", now); len(got) != 1 || got[0].ID != "t1" {
		t.Fatalf("overdue filter mismatch: %+v", got)
	}
	if got := filterTasks(items, "upcoming", "open", "", now); len(got) != 2 || got[0].ID != "t2" || got[1].ID != "t3" {
		t.Fatalf("upcoming filter mismatch: %+v", got)
	}
	if got := filterTasks(items, "all", "completed", "", now); len(got) != 1 || got[0].ID != "t6" {
		t.Fatalf("completed filter mismatch: %+v", got)
	}
	if got := filterTasks(items, "all", "open", "future", now); len(got) != 1 || got[0].ID != "t4" {
		t.Fatalf("query filter mismatch: %+v", got)
	}
}

func TestAllFiveToolsAndIdempotency(t *testing.T) {
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-1", "expires_in": 3600})
	}))
	defer oauthSrv.Close()

	var createCount, patchCount, moveCount, deleteCount atomic.Int32
	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/users/@me/lists":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []taskList{
					{ID: "list-a", Title: "Personal"},
					{ID: "list-b", Title: "Work"},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/lists/list-a/tasks":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []task{{ID: "task-1", Title: "Buy milk", Status: "needsAction", Due: "2026-11-28T00:00:00.000Z"}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/lists/list-b/tasks":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []task{{ID: "task-2", Title: "Ship PR", Status: "needsAction"}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/lists/list-a/tasks":
			createCount.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = json.NewEncoder(w).Encode(task{ID: "task-new", Title: body["title"].(string), Status: "needsAction"})
		case r.Method == http.MethodPatch && r.URL.Path == "/lists/list-a/tasks/task-1":
			patchCount.Add(1)
			_ = json.NewEncoder(w).Encode(task{ID: "task-1", Title: "Buy oat milk", Status: "completed"})
		case r.Method == http.MethodPost && r.URL.Path == "/lists/list-a/tasks/task-1/move":
			moveCount.Add(1)
			_ = json.NewEncoder(w).Encode(task{ID: "task-1", Title: "Buy oat milk", Status: "needsAction"})
		case r.Method == http.MethodDelete && r.URL.Path == "/lists/list-a/tasks/task-1":
			deleteCount.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer tasksSrv.Close()

	a, notifier := newTestApp(t, oauthSrv.URL, tasksSrv.URL)
	ctx := context.Background()

	// 1. gtasks_list (both + all lists)
	out, err := a.callTool(ctx, &ext.UIRequest{UIParams: wire.UIParams{TZ: "UTC"}}, "gtasks_list", json.RawMessage(`{"mode":"both","tasklist_id":"*"}`))
	if err != nil {
		t.Fatalf("gtasks_list: %v", err)
	}
	if !strings.Contains(out, "Personal") || !strings.Contains(out, "Buy milk") || !strings.Contains(out, "Ship PR") {
		t.Fatalf("unexpected gtasks_list output:\n%s", out)
	}

	callToolReq := func(name string, args json.RawMessage) (map[string]any, error) {
		raw, _ := json.Marshal(map[string]any{"name": name, "args": args})
		got, err := a.connector(ctx, "tools.call", raw)
		if err != nil {
			return nil, err
		}
		return got.(map[string]any), nil
	}

	// 2. gtasks_create MUST be rejected via tools.call and succeed via actions.describe + actions.do with idempotency
	createArgsRaw := json.RawMessage(`{"title":"Read paper","due":"2026-12-01","tasklist_id":"list-a"}`)
	if _, err := callToolReq("gtasks_create", createArgsRaw); err == nil {
		t.Fatal("expected gtasks_create to be rejected via tools.call")
	}
	if _, err := a.describe("gtasks_create", createArgsRaw); err != nil {
		t.Fatalf("describe create: %v", err)
	}
	res1, err := a.doAction(ctx, "req-create-1", "gtasks_create", createArgsRaw)
	if err != nil || !strings.Contains(res1["text"].(string), "task-new") || createCount.Load() != 1 {
		t.Fatalf("create via actions.do failed: count=%d res=%v err=%v", createCount.Load(), res1, err)
	}
	res1Replay, err := a.doAction(ctx, "req-create-1", "gtasks_create", createArgsRaw)
	if err != nil || res1Replay["text"] != res1["text"] || createCount.Load() != 1 {
		t.Fatalf("idempotent create replay failed: count=%d res=%v err=%v", createCount.Load(), res1Replay, err)
	}

	// 3. gtasks_update (patch + move) via actions.describe + actions.do
	updRaw := json.RawMessage(`{"task_id":"task-1","tasklist_id":"list-a","title":"Buy oat milk","destination_tasklist":"list-b"}`)
	if _, err := callToolReq("gtasks_update", updRaw); err == nil {
		t.Fatal("expected gtasks_update to be rejected via tools.call")
	}
	if _, err := a.describe("gtasks_update", updRaw); err != nil {
		t.Fatalf("describe update: %v", err)
	}
	if _, err := a.doAction(ctx, "req-upd-1", "gtasks_update", updRaw); err != nil {
		t.Fatalf("gtasks_update via actions.do: %v", err)
	}
	if patchCount.Load() != 1 || moveCount.Load() != 1 {
		t.Fatalf("expected 1 patch + 1 move, got %d/%d", patchCount.Load(), moveCount.Load())
	}

	// 4. gtasks_complete via actions.describe + actions.do
	compRaw := json.RawMessage(`{"task_id":"task-1","tasklist_id":"list-a","completed":true}`)
	if _, err := callToolReq("gtasks_complete", compRaw); err == nil {
		t.Fatal("expected gtasks_complete to be rejected via tools.call")
	}
	if _, err := a.describe("gtasks_complete", compRaw); err != nil {
		t.Fatalf("describe complete: %v", err)
	}
	if _, err := a.doAction(ctx, "req-comp-1", "gtasks_complete", compRaw); err != nil {
		t.Fatalf("gtasks_complete via actions.do: %v", err)
	}
	if patchCount.Load() != 2 {
		t.Fatalf("expected 2 patches total, got %d", patchCount.Load())
	}

	// 5. gtasks_delete MUST be rejected via tools.call and succeed via actions.describe + actions.do with idempotency
	delArgsRaw := json.RawMessage(`{"task_id":"task-1","tasklist_id":"list-a"}`)
	if _, err := callToolReq("gtasks_delete", delArgsRaw); err == nil {
		t.Fatal("expected gtasks_delete to be rejected via tools.call")
	}
	if _, err := a.describe("gtasks_delete", delArgsRaw); err != nil {
		t.Fatalf("describe delete: %v", err)
	}
	delRes1, err := a.doAction(ctx, "req-del-1", "gtasks_delete", delArgsRaw)
	if err != nil {
		t.Fatalf("gtasks_delete: %v", err)
	}
	if deleteCount.Load() != 1 {
		t.Fatalf("expected 1 delete, got %d", deleteCount.Load())
	}
	// Replay with same request_id must NOT call delete API again
	delRes2, err := a.doAction(ctx, "req-del-1", "gtasks_delete", delArgsRaw)
	if err != nil || delRes2["text"] != delRes1["text"] || deleteCount.Load() != 1 {
		t.Fatalf("idempotent delete replay failed: count=%d res2=%v err=%v", deleteCount.Load(), delRes2, err)
	}
	// Conflict with same request_id but different payload must fail
	if _, err := a.doAction(ctx, "req-del-1", "gtasks_delete", json.RawMessage(`{"task_id":"task-2","tasklist_id":"list-a"}`)); err == nil {
		t.Fatal("expected error on request_id payload conflict")
	}
	if len(notifier.invalidated) == 0 {
		t.Fatal("expected UI invalidation after writes")
	}

	// Validation rejection checks
	if _, err := a.doAction(ctx, "req-bad-due", "gtasks_create", json.RawMessage(`{"title":"Bad","due":"2026-11-28T15:00:00Z"}`)); err == nil {
		t.Fatal("expected date-only due validation failure")
	}
}

func TestManifestSecurityAndContextBudget(t *testing.T) {
	var m struct {
		ID          string `json:"id"`
		Permissions struct {
			Network []string `json:"network"`
		} `json:"permissions"`
		Contributes struct {
			Connectors []struct {
				ConfirmAlways []string `json:"confirm_always"`
			} `json:"connectors"`
		} `json:"contributes"`
		Secrets []struct {
			Name string `json:"name"`
		} `json:"secrets"`
	}
	if err := json.Unmarshal(authorManifest, &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if m.ID != "google-tasks" {
		t.Fatalf("unexpected id %q", m.ID)
	}
	// Minimal network allowlist
	if len(m.Permissions.Network) != 2 || m.Permissions.Network[0] != "tasks.googleapis.com" || m.Permissions.Network[1] != "oauth2.googleapis.com" {
		t.Fatalf("unexpected network permissions: %v", m.Permissions.Network)
	}
	// Strictly 5 tools total (1 read-only tools.list + 4 gated write actions.list)
	if len(readTools) != 1 || readTools[0].Name != "gtasks_list" || len(actionTools) != 4 {
		t.Fatalf("expected 1 tools.list (gtasks_list) + 4 actions.list, got %d + %d", len(readTools), len(actionTools))
	}
	// v0.5.1: only irreversible deletion (gtasks_delete) stays in confirm_always;
	// routine reversible writes (gtasks_create, gtasks_update, gtasks_complete) are excluded.
	if len(m.Contributes.Connectors) != 1 {
		t.Fatalf("expected 1 connector")
	}
	confirmList := m.Contributes.Connectors[0].ConfirmAlways
	if len(confirmList) != 1 || confirmList[0] != "gtasks_delete" {
		t.Fatalf("expected confirm_always=[gtasks_delete], got %v", confirmList)
	}
	// v0.4.0 pure Personal Mode: NO legacy secrets (client_secret, refresh_token)
	if len(m.Secrets) != 0 {
		t.Fatalf("expected zero legacy secrets in manifest, got %v", m.Secrets)
	}
}

func TestNavPageUIUnconfiguredAndConfigured(t *testing.T) {
	// Unconfigured onboarding empty state
	unconf := newApp()
	v, err := unconf.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-CN"}})
	if err != nil {
		t.Fatalf("render unconfigured: %v", err)
	}
	if len(v.Sections) < 2 || len(v.Sections[0].Items) < 2 || v.Sections[0].Items[1].Type != wire.ComponentLink || v.Sections[0].Items[1].URL != googlePersonalSetupURL {
		t.Fatalf("expected Personal Mode onboarding link, got %+v", v)
	}

	// Configured page render
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-ui", "expires_in": 3600})
	}))
	defer oauthSrv.Close()

	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/users/@me/lists":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []taskList{{ID: "l1", Title: "Default"}}})
		case "/lists/l1/tasks":
			today := time.Now().UTC().Format("2006-01-02") + "T00:00:00.000Z"
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []task{{ID: "t1", Title: "Check UI", Status: "needsAction", Due: today}}})
		case "/lists/l1/tasks/t1":
			_ = json.NewEncoder(w).Encode(task{ID: "t1", Title: "Check UI", Status: "needsAction"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer tasksSrv.Close()

	a, _ := newTestApp(t, oauthSrv.URL, tasksSrv.URL)
	v2, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-CN", TZ: "UTC"}})
	if err != nil {
		t.Fatalf("render configured: %v", err)
	}
	raw, _ := json.Marshal(v2)
	if !strings.Contains(string(raw), "Check UI") || !strings.Contains(string(raw), "YYYY-MM-DD") {
		t.Fatalf("expected task and date-only hint in view, got %s", raw)
	}
}
