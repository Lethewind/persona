package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestManifestV050SchemaAndRedlines(t *testing.T) {
	// 1. Validate both author manifest and packaged manifest against upstream manifest.schema.json.
	if err := wire.ValidateJSON("Manifest", authorManifest); err != nil {
		t.Fatalf("authorManifest fails Manifest schema validation: %v", err)
	}
	if err := wire.ValidateJSON("Manifest", manifest); err != nil {
		t.Fatalf("packaged manifest fails Manifest schema validation: %v", err)
	}

	var m wire.Manifest
	if err := json.Unmarshal(authorManifest, &m); err != nil {
		t.Fatalf("unmarshal authorManifest: %v", err)
	}
	if m.ID != "google-tasks" || m.Version != "0.5.4" {
		t.Fatalf("unexpected id/version: %s %s", m.ID, m.Version)
	}
	// UI & Icon baseline: strictly plugin_page (NEVER nav_page), with attributed market icon assets/icon.png.
	if m.Icon != "assets/icon.png" {
		t.Fatalf("manifest icon = %q, want assets/icon.png", m.Icon)
	}
	if _, err := os.Stat("assets/icon.png"); err != nil {
		t.Fatalf("assets/icon.png must exist in source tree: %v", err)
	}
	if m.Contributes == nil || len(m.Contributes.UI) != 1 {
		t.Fatalf("expected exactly 1 ui contribution, got %+v", m.Contributes)
	}
	ui := m.Contributes.UI[0]
	if ui.ID != pageUI || ui.Placement != wire.PlacementPluginPage {
		t.Fatalf("ui contribution must keep placement=plugin_page, got %+v", ui)
	}
	if ui.Icon != "" || ui.IconColor != "" {
		t.Fatalf("plugin_page must not set nav_page-only icon/icon_color (rejected by Hub points.go): %+v", ui)
	}

	// Auth flows: ["steps", "loopback_oauth"]
	if m.Auth == nil || !slices.Equal(m.Auth.Flows, []wire.AuthMode{wire.AuthModeSteps, wire.AuthModeLoopbackOauth}) {
		t.Fatalf("auth.flows = %+v, want [steps loopback_oauth]", m.Auth)
	}

	// Routine facts declaration
	if m.Permissions == nil || !m.Permissions.RoutineFacts {
		t.Fatalf("permissions.routine_facts must be true: %+v", m.Permissions)
	}
	if len(m.Contributes.RoutineFacts) != 1 || m.Contributes.RoutineFacts[0].ID != "tasks" || m.Contributes.RoutineFacts[0].Title != "Google Tasks" {
		t.Fatalf("contributes.routine_facts mismatch: %+v", m.Contributes.RoutineFacts)
	}

	// Hub assistant.events permission + minimal 2-domain network allowlist
	if !slices.Equal(m.Permissions.Hub, []string{"assistant.events"}) {
		t.Fatalf("permissions.hub = %v, want [assistant.events]", m.Permissions.Hub)
	}
	if !slices.Equal(m.Permissions.Network, []string{"tasks.googleapis.com", "oauth2.googleapis.com"}) {
		t.Fatalf("permissions.network = %v, want [tasks.googleapis.com oauth2.googleapis.com]", m.Permissions.Network)
	}

	// Configuration properties
	var cfgDoc struct {
		Configuration struct {
			Properties map[string]struct {
				Type    string `json:"type"`
				Default any    `json:"default"`
				Minimum *int   `json:"minimum"`
				Maximum *int   `json:"maximum"`
			} `json:"properties"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(authorManifest, &cfgDoc); err != nil {
		t.Fatal(err)
	}
	pr, ok := cfgDoc.Configuration.Properties["proactive_reminders"]
	if !ok || pr.Type != "boolean" || pr.Default != true {
		t.Fatalf("proactive_reminders spec mismatch: %+v", pr)
	}
	pi, ok := cfgDoc.Configuration.Properties["poll_interval_minutes"]
	if !ok || pi.Type != "integer" || pi.Default != float64(15) || pi.Minimum == nil || *pi.Minimum != 5 || pi.Maximum == nil || *pi.Maximum != 120 {
		t.Fatalf("poll_interval_minutes spec mismatch: %+v", pi)
	}
	qh, ok := cfgDoc.Configuration.Properties["quiet_hours"]
	if !ok || qh.Type != "string" || qh.Default != "22:00-08:30" {
		t.Fatalf("quiet_hours spec mismatch: %+v", qh)
	}

	// Trilingual l10n files must cover all 4 configuration keys.
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		raw, err := os.ReadFile(filepath.Join("l10n", lang+".json"))
		if err != nil {
			t.Fatalf("missing l10n/%s.json: %v", lang, err)
		}
		var tr struct {
			Name          string `json:"name"`
			Description   string `json:"description"`
			Configuration map[string]struct {
				Title       string `json:"title"`
				Description string `json:"description"`
			} `json:"configuration"`
			UI map[string]string `json:"ui"`
		}
		if err := json.Unmarshal(raw, &tr); err != nil {
			t.Fatalf("invalid l10n/%s.json: %v", lang, err)
		}
		for _, key := range []string{"default_tasklist", "proactive_reminders", "poll_interval_minutes", "quiet_hours"} {
			if tr.Configuration[key].Title == "" || tr.Configuration[key].Description == "" {
				t.Errorf("l10n/%s.json missing title/description for %s", lang, key)
			}
		}
		if tr.UI[pageUI] == "" {
			t.Errorf("l10n/%s.json missing ui.%s", lang, pageUI)
		}
	}
}

func TestExtTestConformanceCheck(t *testing.T) {
	a := newApp()
	res := exttest.Check(t, manifest, exttest.Serve(t, program(a)))
	if res.ID != "google-tasks" || res.Version != "0.5.4" {
		t.Fatalf("exttest.Check initialize result = %+v", res)
	}
}

func TestExtTestEndToEndSandboxLoopbackRoutineAndAssistantEvent(t *testing.T) {
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := r.ParseForm(); err == nil && r.FormValue("grant_type") == "authorization_code" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "SYNTH_E2E_AT",
				"refresh_token": "SYNTH_E2E_RT",
				"expires_in":    3600,
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "SYNTH_E2E_AT",
			"expires_in":   3600,
		})
	}))
	defer oauthSrv.Close()

	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/users/@me/lists" {
			_, _ = w.Write([]byte(`{"items":[{"id":"@default","title":"My Tasks"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[
			{"id":"e2e-overdue","title":"Renew passport","status":"needsAction","due":"2026-11-27T00:00:00.000Z"},
			{"id":"e2e-today","title":"Send invoice","status":"needsAction","due":"2026-11-29T00:00:00.000Z"}
		]}`))
	}))
	defer tasksSrv.Close()

	a := newApp()
	loc, _ := time.LoadLocation("Asia/Shanghai")
	clock := time.Date(2026, 11, 29, 10, 0, 0, 0, loc)
	a.now = func() time.Time { return clock }

	cfgJSON := json.RawMessage(`{"default_tasklist":"@default","proactive_reminders":true,"poll_interval_minutes":15,"quiet_hours":"22:00-08:30"}`)
	h := exttest.StartWith(t, manifest, exttest.Serve(t, program(a)), func(p *wire.InitializeParams) {
		p.Config = cfgJSON
		p.Hub.Timezone = "Asia/Shanghai"
	})
	t.Cleanup(a.stopReminderLoop)

	// Point initialized app's HTTP clients at our local mock Google endpoints (preserving DataDir + real *ext.Hub).
	a.mu.Lock()
	dataDir := a.client.auth.cfg.DataDir
	ts := newTokenSource(oauthConfig{TokenURL: oauthSrv.URL, AuthURL: defaultAuthURL, DataDir: dataDir}, oauthSrv.Client())
	a.client = newClient(tasksSrv.URL, ts)
	a.client.http = tasksSrv.Client()
	a.mu.Unlock()

	// 1. End-to-end loopback_oauth over real RPC pipe.
	cb := "http://127.0.0.1:44123/callback"
	var pSave wire.AuthPrompt
	clientJSON := `{"installed":{"client_id":"cid-e2e.apps.googleusercontent.com","client_secret":"SYNTH_E2E_CS","project_id":"e2e-proj-01","redirect_uris":["http://localhost"]}}`
	if err := h.Call("auth.step", wire.AuthStepParams{
		Step:        authStepClientJSON,
		Values:      map[string]string{"client_json": clientJSON},
		CallbackURL: cb,
	}, &pSave); err != nil {
		t.Fatalf("auth.step client_json over RPC: %v", err)
	}
	if pSave.Kind != wire.AuthPromptKindLoopbackOauth || pSave.State == "" || !strings.Contains(pSave.URL, "127.0.0.1%3A44123") {
		t.Fatalf("unexpected loopback prompt over RPC: %+v", pSave)
	}

	var pDone wire.AuthPrompt
	if err := h.Call("auth.step", wire.AuthStepParams{
		Step:   authStepAuthorize,
		Values: map[string]string{"code": "e2e-code", "state": string(pSave.State)},
	}, &pDone); err != nil {
		t.Fatalf("auth.step callback over RPC: %v", err)
	}
	if !pDone.Done {
		t.Fatalf("expected Done=true over RPC, got %+v", pDone)
	}

	// 2. End-to-end routine_facts.collect over real RPC pipe (en / zh-Hans / ja).
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		var rf wire.RoutineFactsResult
		if err := h.Call("routine_facts.collect", wire.RoutineFactsParams{
			Contribution: routineFactsID,
			Date:         "2026-11-29",
			Language:     lang,
		}, &rf); err != nil {
			t.Fatalf("routine_facts.collect(%s) over RPC: %v", lang, err)
		}
		if len(rf.Facts) == 0 || len(rf.Sections) != 1 {
			t.Fatalf("routine_facts.collect(%s) unexpectedly empty: %+v", lang, rf)
		}
	}

	// 3. End-to-end hub.AssistantEvent over real exttest pipe (schema-validated by exttest!).
	var mu sync.Mutex
	var gotEvents []wire.AssistantEventParams
	h.Answer("assistant.event", func(raw json.RawMessage) (any, error) {
		var p wire.AssistantEventParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		mu.Lock()
		gotEvents = append(gotEvents, p)
		mu.Unlock()
		return wire.AssistantEventResult{Delivery: wire.AssistantEventDeliveryDelivered}, nil
	})

	if out := a.pollRemindersOnce(context.Background()); out != pollEmitted {
		t.Fatalf("e2e pollRemindersOnce = %s, want emitted", out)
	}
	mu.Lock()
	evCount := len(gotEvents)
	var firstEv wire.AssistantEventParams
	if evCount > 0 {
		firstEv = gotEvents[0]
	}
	mu.Unlock()
	if evCount != 1 {
		t.Fatalf("expected 1 assistant.event over exttest RPC, got %d", evCount)
	}
	if firstEv.Key == "" || firstEv.Severity != wire.AssistantEventSeverityWarning || firstEv.Title == "" || firstEv.Body == "" || firstEv.ActionHint == "" {
		t.Fatalf("incomplete assistant.event payload: %+v", firstEv)
	}

	// Second poll same day must produce 0 additional events (0 model tokens).
	if out := a.pollRemindersOnce(context.Background()); out != pollNoop {
		t.Fatalf("second same-day e2e poll = %s, want noop", out)
	}
	mu.Lock()
	if len(gotEvents) != 1 {
		t.Fatalf("expected still 1 event after same-day noop, got %d", len(gotEvents))
	}
	mu.Unlock()

	// 4. Connector status & tools sanity check over RPC.
	var st map[string]any
	if err := h.Call("connector.status", map[string]any{"contribution": connectorID}, &st); err != nil {
		t.Fatalf("connector.status: %v", err)
	}
	if st["state"] != "ok" {
		t.Fatalf("expected connector state ok, got %+v", st)
	}
}

func TestExtTestAssistantEventPermissionDeniedBacksOff(t *testing.T) {
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"SYNTH_AT_DENY","expires_in":3600}`))
	}))
	defer oauthSrv.Close()
	tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/users/@me/lists" {
			_, _ = w.Write([]byte(`{"items":[{"id":"@default","title":"My Tasks"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[{"id":"t1","title":"Due now","status":"needsAction","due":"2026-11-29T00:00:00.000Z"}]}`))
	}))
	defer tasksSrv.Close()

	a := newApp()
	loc, _ := time.LoadLocation("Asia/Shanghai")
	clock := time.Date(2026, 11, 29, 10, 0, 0, 0, loc)
	a.now = func() time.Time { return clock }

	// Start with assistant.events scope NOT granted -> exttest fake hub returns permission_denied.
	exttest.StartWith(t, manifest, exttest.Serve(t, program(a)), func(p *wire.InitializeParams) {
		p.Hub.Timezone = "Asia/Shanghai"
		p.Granted.Hub = nil
	})
	t.Cleanup(a.stopReminderLoop)

	a.mu.Lock()
	dataDir := a.client.auth.cfg.DataDir
	ts := newTestTokenSource(t, dataDir, "cid.apps.googleusercontent.com", "SYNTH_CS", "SYNTH_RT", "", oauthSrv.URL)
	ts.http = oauthSrv.Client()
	a.client = newClient(tasksSrv.URL, ts)
	a.client.http = tasksSrv.Client()
	a.mu.Unlock()

	if out := a.pollRemindersOnce(context.Background()); out != pollEmitBackedOff {
		t.Fatalf("expected emit_backed_off when assistant.events scope not granted, got %s", out)
	}
	// Verify ext.Hub directly reports permission_denied as well.
	var extErr *ext.Error
	_, err := a.eventHub.AssistantEvent(context.Background(), wire.AssistantEventParams{Key: "k", Title: "t"})
	if !errors.As(err, &extErr) || extErr.Code != wire.ErrorCodePermissionDenied {
		t.Fatalf("expected permission_denied from exttest hub, got %v", err)
	}
}

func TestV051ConfirmAlwaysPolicy(t *testing.T) {
	checkManifest := func(label string, raw []byte) {
		t.Helper()
		var m struct {
			Version     string `json:"version"`
			Contributes struct {
				Connectors []struct {
					ID            string   `json:"id"`
					ConfirmAlways []string `json:"confirm_always"`
				} `json:"connectors"`
			} `json:"contributes"`
		}
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("%s: unmarshal: %v", label, err)
		}
		if m.Version != "0.5.4" {
			t.Fatalf("%s: version = %q, want 0.5.2", label, m.Version)
		}
		if len(m.Contributes.Connectors) != 1 {
			t.Fatalf("%s: connectors = %+v", label, m.Contributes.Connectors)
		}
		got := m.Contributes.Connectors[0].ConfirmAlways
		if len(got) != 1 || got[0] != "gtasks_delete" {
			t.Fatalf("%s: confirm_always = %v, want [gtasks_delete]", label, got)
		}
		for _, routine := range []string{"gtasks_create", "gtasks_update", "gtasks_complete"} {
			for _, c := range got {
				if c == routine {
					t.Fatalf("%s: routine write %q must not be in confirm_always", label, routine)
				}
			}
		}
	}
	checkManifest("authorManifest", authorManifest)
	checkManifest("packagedManifest", manifest)

	skillBytes, err := os.ReadFile("skills/google-tasks/SKILL.md")
	if err != nil {
		t.Fatalf("read SKILL.md: %v", err)
	}
	skill := string(skillBytes)
	for _, want := range []string{"gtasks_create", "gtasks_update", "gtasks_complete", "gtasks_delete", "confirm_always", "actions.list", "绝不私自自动修改任务"} {
		if !strings.Contains(skill, want) {
			t.Fatalf("SKILL.md missing expected guidance %q", want)
		}
	}
}

func TestV052RoutingAndConfirmContract(t *testing.T) {
	a := newApp()
	ctx := context.Background()

	// 1. tools.list must be strictly read-only: ONLY gtasks_list
	tlRaw, err := a.connector(ctx, "tools.list", nil)
	if err != nil {
		t.Fatalf("tools.list: %v", err)
	}
	tlDefs := tlRaw.(map[string]any)["tools"].([]toolDef)
	gotTools := make([]string, 0, len(tlDefs))
	toolSet := make(map[string]bool, len(tlDefs))
	for _, d := range tlDefs {
		gotTools = append(gotTools, d.Name)
		toolSet[d.Name] = true
	}
	wantTools := []string{"gtasks_list"}
	if strings.Join(gotTools, ",") != strings.Join(wantTools, ",") {
		t.Fatalf("tools.list = %v, want %v", gotTools, wantTools)
	}

	// 2. actions.list must contain all 4 write actions: create, update, complete, delete
	alRaw, err := a.connector(ctx, "actions.list", nil)
	if err != nil {
		t.Fatalf("actions.list: %v", err)
	}
	alDefs := alRaw.(map[string]any)["tools"].([]toolDef)
	gotActions := make([]string, 0, len(alDefs))
	actionSet := make(map[string]bool, len(alDefs))
	for _, d := range alDefs {
		gotActions = append(gotActions, d.Name)
		actionSet[d.Name] = true
	}
	wantActions := []string{"gtasks_create", "gtasks_update", "gtasks_complete", "gtasks_delete"}
	if strings.Join(gotActions, ",") != strings.Join(wantActions, ",") {
		t.Fatalf("actions.list = %v, want %v", gotActions, wantActions)
	}

	// 3. tools.call must explicitly reject ALL write actions (anti-bypass)
	for _, name := range wantActions {
		callRaw, _ := json.Marshal(map[string]any{"name": name, "args": map[string]any{"title": "x", "task_id": "t-1"}})
		if _, err := a.connector(ctx, "tools.call", callRaw); err == nil {
			t.Fatalf("tools.call must reject write action %s", name)
		}
	}

	// 4. actions.describe must accept all 4 write actions
	describePayloads := map[string]map[string]any{
		"gtasks_create":   {"title": "Draft spec", "due": "2026-12-01"},
		"gtasks_update":   {"task_id": "t-1", "title": "Updated spec"},
		"gtasks_complete": {"task_id": "t-1", "completed": true},
		"gtasks_delete":   {"task_id": "t-1"},
	}
	for name, args := range describePayloads {
		descReq, _ := json.Marshal(map[string]any{"name": name, "args": args})
		if _, err := a.connector(ctx, "actions.describe", descReq); err != nil {
			t.Fatalf("actions.describe(%s) failed: %v", name, err)
		}
	}

	// 5. manifest agent_tools and confirm_always must strictly match runtime tools.list / actions.list
	for _, raw := range [][]byte{authorManifest, manifest} {
		var m struct {
			Version     string `json:"version"`
			Contributes struct {
				Connectors []struct {
					AgentTools    []string `json:"agent_tools"`
					ConfirmAlways []string `json:"confirm_always"`
				} `json:"connectors"`
			} `json:"contributes"`
		}
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("unmarshal manifest: %v", err)
		}
		if m.Version != "0.5.4" {
			t.Fatalf("version = %q, want 0.5.2", m.Version)
		}
		c := m.Contributes.Connectors[0]
		if strings.Join(c.AgentTools, ",") != "gtasks_list" {
			t.Fatalf("agent_tools = %v, want [gtasks_list]", c.AgentTools)
		}
		for _, name := range c.AgentTools {
			if !toolSet[name] {
				t.Fatalf("manifest agent_tools references unknown runtime tool %q", name)
			}
		}
		if strings.Join(c.ConfirmAlways, ",") != "gtasks_delete" {
			t.Fatalf("confirm_always = %v, want [gtasks_delete]", c.ConfirmAlways)
		}
		for _, name := range c.ConfirmAlways {
			if !actionSet[name] {
				t.Fatalf("manifest confirm_always references unknown runtime action %q", name)
			}
		}
	}
}
