package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

var testInfoToken = "einfo_" + strings.Repeat("A", 43)

const (
	testSpaceID   = "spc_00000000000000000000000000000001"
	testSessionID = "ses_00000000000000000000000000000001"
	testMessageID = "msg_00000000000000000000000000000001"
	testTime      = "2026-12-07T19:30:00.000Z"
)

type recordedRequest struct {
	Method        string
	Path          string
	RawQuery      string
	Authorization string
	Cookie        string
	Origin        string
}

type requestLog struct {
	mu    sync.Mutex
	items []recordedRequest
}

func (l *requestLog) add(r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.items = append(l.items, recordedRequest{
		Method:        r.Method,
		Path:          r.URL.Path,
		RawQuery:      r.URL.RawQuery,
		Authorization: r.Header.Get("Authorization"),
		Cookie:        r.Header.Get("Cookie"),
		Origin:        r.Header.Get("Origin"),
	})
}

func (l *requestLog) snapshot() []recordedRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]recordedRequest(nil), l.items...)
}

func (l *requestLog) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.items)
}

func newRequestLog() *requestLog { return &requestLog{} }

func newFakeServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv
}

func newTestApp(t *testing.T, baseURL, token string) *app {
	t.Helper()
	a := newApp()
	cfg, err := json.Marshal(map[string]string{"instance_url": baseURL})
	if err != nil {
		t.Fatal(err)
	}
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  cfg,
		Secrets: map[string]string{"info_token": token},
	}}
	if _, err := a.init(t.Context(), in, nil); err != nil {
		t.Fatalf("init: %v", err)
	}
	return a
}

func callTool(t *testing.T, a *app, name, args string) (string, error) {
	t.Helper()
	if args == "" {
		args = "{}"
	}
	raw, err := json.Marshal(map[string]any{
		"contribution": connectorID,
		"name":         name,
		"args":         json.RawMessage(args),
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := a.connector(t.Context(), "tools.call", raw)
	if err != nil {
		return "", err
	}
	body, ok := result.(map[string]any)
	if !ok {
		t.Fatalf("tools.call result = %T, want map", result)
	}
	text, _ := body["text"].(string)
	return text, nil
}

func callStatus(t *testing.T, a *app) map[string]any {
	t.Helper()
	result, err := a.connector(t.Context(), "status", nil)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	out, ok := result.(map[string]any)
	if !ok {
		t.Fatalf("status result = %T, want map", result)
	}
	return out
}

func writeData(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": data})
}

func writeAPIError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"success": false,
		"error": map[string]any{
			"code":      code,
			"message":   message,
			"status":    status,
			"timestamp": testTime,
		},
	})
}

func emptySpaces() map[string]any {
	return map[string]any{"items": []any{}, "next_cursor": nil}
}

func emptySessions() map[string]any {
	return map[string]any{"items": []any{}, "next_cursor": nil}
}

func emptyMessages(sessionID string) map[string]any {
	return map[string]any{
		"session_id":  sessionID,
		"items":       []any{},
		"has_more":    false,
		"next_before": nil,
	}
}

func samplePingData() map[string]any {
	return map[string]any{
		"ok":          true,
		"api_version": "1",
		"scope":       "info:read",
		"token_id":    "itk_000000000000000000000001",
		"expires_at":  nil,
		"space_scope": "all",
		"server_time": testTime,
	}
}

func TestManifestHasOnlyStatusAndToolsCapabilities(t *testing.T) {
	raw, err := os.ReadFile("persona-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m["id"] != "enkeep-info" || m["version"] != "0.2.0" {
		t.Fatalf("identity = %v %v", m["id"], m["version"])
	}
	for _, key := range []string{"memory_sources", "prompts", "skills"} {
		if _, exists := m[key]; exists {
			t.Fatalf("top-level %s must be omitted", key)
		}
	}
	contrib, ok := m["contributes"].(map[string]any)
	if !ok {
		t.Fatal("contributes is missing")
	}
	if len(contrib) != 1 {
		t.Fatalf("contributes keys = %v, want connectors only", reflect.ValueOf(contrib).MapKeys())
	}
	connectors, ok := contrib["connectors"].([]any)
	if !ok || len(connectors) != 1 {
		t.Fatalf("connectors = %#v", contrib["connectors"])
	}
	connector := connectors[0].(map[string]any)
	if connector["id"] != "enkeepinfo" {
		t.Fatalf("connector id = %v", connector["id"])
	}
	if got := connector["capabilities"]; !reflect.DeepEqual(got, []any{"status", "tools"}) {
		t.Fatalf("capabilities = %#v", got)
	}
	for _, key := range []string{"confirm_always", "write_policies", "actions"} {
		if _, exists := connector[key]; exists {
			t.Fatalf("connector must omit %s", key)
		}
	}
	wantTools := []any{toolSpaces, toolSessions, toolMessages, toolSearch}
	if got := connector["agent_tools"]; !reflect.DeepEqual(got, wantTools) {
		t.Fatalf("agent_tools = %#v, want %#v", got, wantTools)
	}
	prefix := connector["id"].(string) + "_"
	for _, tool := range wantTools {
		if name := tool.(string); !strings.HasPrefix(name, prefix) {
			t.Fatalf("tool %q must start with connector ID prefix %q or Hub's owned() filter hides it", name, prefix)
		}
	}

	config := m["configuration"].(map[string]any)
	props := config["properties"].(map[string]any)
	if _, exists := props["space_ids"]; exists {
		t.Fatal("space_ids must be omitted: the token's server-side allowlist is the security boundary")
	}
	if _, exists := props["instance_url"]; !exists {
		t.Fatal("instance_url is required")
	}
	secrets := m["secrets"].([]any)
	if len(secrets) != 1 || secrets[0].(map[string]any)["name"] != "info_token" {
		t.Fatalf("secrets = %#v", secrets)
	}
	permissions := m["permissions"].(map[string]any)
	if _, exists := permissions["hub"]; exists {
		t.Fatalf("hub permissions must be omitted: %#v", permissions)
	}
	network := permissions["network"].([]any)
	if got, want := network, []any{"config:instance_url"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("network allowlist = %#v, want exactly %#v", got, want)
	}
}

func TestAgentToolsMatchRegisteredReadOnlyTools(t *testing.T) {
	if len(readTools) != 4 {
		t.Fatalf("readTools has %d entries, want 4", len(readTools))
	}
	raw, err := os.ReadFile("persona-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Contributes struct {
			Connectors []struct {
				AgentTools []string `json:"agent_tools"`
			} `json:"connectors"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	declared := m.Contributes.Connectors[0].AgentTools
	registered := make([]string, 0, len(readTools))
	for _, item := range readTools {
		registered = append(registered, item.Name)
		if item.Description == "" {
			t.Fatalf("%s has no description", item.Name)
		}
		schema := item.InputSchema
		if schema["type"] != "object" {
			t.Fatalf("%s schema type = %v", item.Name, schema["type"])
		}
	}
	if !reflect.DeepEqual(declared, registered) {
		t.Fatalf("declared tools %v != registered %v", declared, registered)
	}
}

func TestToolsListExcludesActionsAndWrites(t *testing.T) {
	a := newApp()
	result, err := a.connector(t.Context(), "tools.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(result)
	var listed struct {
		Tools []tool `json:"tools"`
	}
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Tools) != 4 {
		t.Fatalf("tools.list returned %d tools", len(listed.Tools))
	}
	for _, method := range []string{"actions.list", "actions.describe", "actions.do", "session.start", "runtime.hello"} {
		if _, err := a.connector(t.Context(), method, nil); err == nil {
			t.Fatalf("connector accepted unsupported method %q", method)
		}
	}
}

func TestSpacesMapsOnlyAllowlistedFields(t *testing.T) {
	log := newRequestLog()
	srv := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		log.add(r)
		if r.URL.Path != infoSpacesPath {
			http.NotFound(w, r)
			return
		}
		if got := r.URL.Query().Get("limit"); got != "50" {
			t.Errorf("limit = %q, want 50", got)
		}
		writeData(w, http.StatusOK, map[string]any{
			"items": []any{map[string]any{
				"id":               testSpaceID,
				"name":             "Synthetic Space",
				"archived":         false,
				"created_at":       "2026-11-01T08:00:00.000Z",
				"updated_at":       "2026-12-01T08:00:00.000Z",
				"last_activity_at": testTime,
				"secret":           "SPACE_SECRET_MARKER",
				"owner_email":      "owner@example.test",
				"executionMode":    "private-runtime-field",
			}},
			"next_cursor": "cursor_1",
		})
	})
	a := newTestApp(t, srv.URL, testInfoToken)
	text, err := callTool(t, a, toolSpaces, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{testSpaceID, "Synthetic Space", "archived: false", testTime, "Next cursor: cursor_1", untrustedNotice[:40]} {
		if !strings.Contains(text, want) {
			t.Fatalf("spaces output missing %q:\n%s", want, text)
		}
	}
	for _, forbidden := range []string{"SPACE_SECRET_MARKER", "owner@example.test", "private-runtime-field", "executionMode"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("spaces output leaked %q:\n%s", forbidden, text)
		}
	}
}

func TestSessionsForwardsSpaceAndPagination(t *testing.T) {
	log := newRequestLog()
	srv := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		log.add(r)
		if r.URL.Path != infoSessionsPath {
			http.NotFound(w, r)
			return
		}
		query := r.URL.Query()
		checks := map[string]string{
			"space_id":      testSpaceID,
			"updated_since": "2026-12-01T00:00:00Z",
			"limit":         "10",
			"cursor":        "cursor_2",
		}
		for key, want := range checks {
			if got := query.Get(key); got != want {
				t.Errorf("%s = %q, want %q", key, got, want)
			}
		}
		title := "Synthetic Session"
		writeData(w, http.StatusOK, map[string]any{
			"items": []any{map[string]any{
				"id":                testSessionID,
				"space_id":          testSpaceID,
				"title":             title,
				"channel":           "web",
				"created_at":        "2026-12-01T08:00:00.000Z",
				"updated_at":        "2026-12-07T19:00:00.000Z",
				"last_activity_at":  testTime,
				"summary":           "SUMMARY_MARKER_MUST_NOT_APPEAR",
				"last_text":         "LAST_TEXT_MARKER_MUST_NOT_APPEAR",
				"currentGeneration": 99,
				"cwd":               "/private/synthetic/path",
			}},
			"next_cursor": "cursor_3",
		})
	})
	a := newTestApp(t, srv.URL, testInfoToken)
	args := fmt.Sprintf(`{"space_id":%q,"updated_since":"2026-12-01T08:00:00+08:00","limit":10,"cursor":"cursor_2"}`, testSpaceID)
	text, err := callTool(t, a, toolSessions, args)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{testSessionID, testSpaceID, "Synthetic Session", "channel: web", testTime, "Next cursor: cursor_3"} {
		if !strings.Contains(text, want) {
			t.Fatalf("sessions output missing %q:\n%s", want, text)
		}
	}
	for _, forbidden := range []string{"SUMMARY_MARKER", "LAST_TEXT_MARKER", "currentGeneration", "/private/synthetic/path"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("sessions output leaked %q:\n%s", forbidden, text)
		}
	}
	if len(log.snapshot()) != 1 {
		t.Fatalf("requests = %d, want 1", log.count())
	}
}

func TestSessionMessagesStripsToolsThinkingAndAttachments(t *testing.T) {
	log := newRequestLog()
	srv := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		log.add(r)
		wantPath := infoSessionsPath + "/" + testSessionID + "/messages"
		if r.URL.Path != wantPath {
			t.Errorf("path = %q, want %q", r.URL.Path, wantPath)
		}
		query := r.URL.Query()
		if query.Get("limit") != "5" || query.Get("before") != "before_1" {
			t.Errorf("query = %v", query)
		}
		writeData(w, http.StatusOK, map[string]any{
			"session_id": testSessionID,
			"items": []any{
				map[string]any{
					"id": testMessageID, "role": "user", "text": "Visible user text",
					"truncated": false, "attachment_count": 1, "created_at": testTime,
					"attachments": []any{map[string]any{"displayName": "ATTACHMENT_NAME_MARKER", "downloadUrl": "https://example.test/attachment", "data": "BINARY_MARKER"}},
				},
				map[string]any{
					"id": "msg_00000000000000000000000000000002", "role": "assistant", "text": "Visible assistant text",
					"truncated": true, "attachment_count": 0, "created_at": testTime,
					"thinking":   "THINKING_MARKER_MUST_NOT_APPEAR",
					"tool_calls": []any{map[string]any{"name": "secret_tool", "arguments": "TOOL_ARGUMENT_MARKER"}},
					"metadata":   map[string]any{"secret": "METADATA_MARKER"},
				},
				map[string]any{"id": "msg_00000000000000000000000000000003", "role": "system", "text": "SYSTEM_ROLE_MARKER", "attachment_count": 0},
				map[string]any{"id": "msg_00000000000000000000000000000004", "role": "tool", "text": "TOOL_ROLE_MARKER", "attachment_count": 0},
			},
			"has_more":    true,
			"next_before": "before_2",
		})
	})
	a := newTestApp(t, srv.URL, testInfoToken)
	args := fmt.Sprintf(`{"session_id":%q,"limit":5,"before":"before_1"}`, testSessionID)
	text, err := callTool(t, a, toolMessages, args)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Visible user text", "Visible assistant text", "attachments: 1", "truncated: true", "Next before cursor: before_2"} {
		if !strings.Contains(text, want) {
			t.Fatalf("messages output missing %q:\n%s", want, text)
		}
	}
	for _, forbidden := range []string{
		"THINKING_MARKER", "TOOL_ARGUMENT_MARKER", "METADATA_MARKER", "ATTACHMENT_NAME_MARKER",
		"BINARY_MARKER", "SYSTEM_ROLE_MARKER", "TOOL_ROLE_MARKER", "downloadUrl",
	} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("messages output leaked %q:\n%s", forbidden, text)
		}
	}

	t.Run("empty page with has_more keeps the older cursor", func(t *testing.T) {
		srv := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
			writeData(w, http.StatusOK, map[string]any{
				"session_id":  testSessionID,
				"items":       []any{},
				"has_more":    true,
				"next_before": "before_3",
			})
		})
		a := newTestApp(t, srv.URL, testInfoToken)
		text, err := callTool(t, a, toolMessages, fmt.Sprintf(`{"session_id":%q}`, testSessionID))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, "No visible messages") || !strings.Contains(text, "Next before cursor: before_3") {
			t.Fatalf("empty page lost pagination:\n%s", text)
		}
	})
}

func TestUnknownJSONFieldsAreRejected(t *testing.T) {
	log := newRequestLog()
	srv := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		log.add(r)
		writeData(w, http.StatusOK, emptySpaces())
	})
	a := newTestApp(t, srv.URL, testInfoToken)
	cases := []struct {
		tool string
		args string
	}{
		{toolSpaces, `{"unknown_field":1}`},
		{toolSpaces, fmt.Sprintf(`{"session_id":%q}`, testSessionID)},
		{toolSessions, `{"summary":true}`},
		{toolSessions, `{"limit":"10"}`},
		{toolMessages, fmt.Sprintf(`{"session_id":%q,"space_id":%q}`, testSessionID, testSpaceID)},
		{toolSpaces, `{"limit":1}{}`},
		{toolSpaces, `{"limit":`},
	}
	for _, tc := range cases {
		if _, err := a.callTool(t.Context(), tc.tool, json.RawMessage(tc.args)); err == nil {
			t.Fatalf("%s accepted %s", tc.tool, tc.args)
		}
	}
	if got := log.count(); got != 0 {
		t.Fatalf("rejected arguments triggered %d HTTP requests", got)
	}
}

func TestInvalidOpaqueIDsAreRejected(t *testing.T) {
	log := newRequestLog()
	srv := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		log.add(r)
		switch r.URL.Path {
		case infoSessionsPath:
			writeData(w, http.StatusOK, emptySessions())
		default:
			sessionID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, infoSessionsPath+"/"), "/messages")
			writeData(w, http.StatusOK, emptyMessages(sessionID))
		}
	})
	a := newTestApp(t, srv.URL, testInfoToken)
	badIDs := []string{
		"", "../etc/passwd", "https://example.test/id", "id with space", "id\n",
		"/absolute", "a/b", `a\b`, "a?b", "a#b", "a%2e%2e", "dot.id", "colon:id",
		strings.Repeat("a", maxIDChars+1),
	}
	for _, id := range badIDs {
		args, _ := json.Marshal(map[string]string{"space_id": id})
		if _, err := callTool(t, a, toolSessions, string(args)); err == nil {
			t.Fatalf("sessions accepted invalid space_id %q", id)
		}
		args, _ = json.Marshal(map[string]string{"session_id": id})
		if _, err := callTool(t, a, toolMessages, string(args)); err == nil {
			t.Fatalf("messages accepted invalid session_id %q", id)
		}
	}
	for _, cursor := range []string{"", "bad.cursor", "has space", strings.Repeat("a", maxCursorChars+1)} {
		args, _ := json.Marshal(map[string]string{"cursor": cursor})
		if _, err := callTool(t, a, toolSpaces, string(args)); err == nil {
			t.Fatalf("spaces accepted invalid cursor %q", cursor)
		}
	}
	for _, since := range []string{"", "not-a-time", "2026-12-01T00:00:00", "2026-12-01T00:00:00+08:00:bad"} {
		args, _ := json.Marshal(map[string]string{"updated_since": since})
		if _, err := callTool(t, a, toolSessions, string(args)); err == nil {
			t.Fatalf("sessions accepted invalid updated_since %q", since)
		}
	}
	beforeArgs, _ := json.Marshal(map[string]string{"session_id": testSessionID, "before": ""})
	if _, err := callTool(t, a, toolMessages, string(beforeArgs)); err == nil {
		t.Fatal("messages accepted an explicitly empty before cursor")
	}
	if got := log.count(); got != 0 {
		t.Fatalf("invalid arguments triggered %d HTTP requests", got)
	}

	valid := []string{testSpaceID, "spc_valid_1", "ses_ABC-def_123"}
	for _, id := range valid {
		if strings.HasPrefix(id, "spc_") {
			args, _ := json.Marshal(map[string]string{"space_id": id})
			if _, err := callTool(t, a, toolSessions, string(args)); err != nil {
				t.Fatalf("valid space id %q rejected: %v", id, err)
			}
		} else {
			args, _ := json.Marshal(map[string]string{"session_id": id})
			if _, err := callTool(t, a, toolMessages, string(args)); err != nil {
				t.Fatalf("valid session id %q rejected: %v", id, err)
			}
		}
	}
	if got := log.count(); got != len(valid) {
		t.Fatalf("valid IDs made %d requests, want %d", got, len(valid))
	}
}

func TestBearerTokenSentOnlyToConfiguredOrigin(t *testing.T) {
	log := newRequestLog()
	srv := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		log.add(r)
		switch r.URL.Path {
		case infoPingPath:
			writeData(w, http.StatusOK, samplePingData())
		case infoSpacesPath:
			writeData(w, http.StatusOK, emptySpaces())
		default:
			http.NotFound(w, r)
		}
	})
	a := newTestApp(t, srv.URL, testInfoToken)
	_ = callStatus(t, a)
	if _, err := callTool(t, a, toolSpaces, `{}`); err != nil {
		t.Fatal(err)
	}
	requests := log.snapshot()
	if len(requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(requests))
	}
	for _, req := range requests {
		if req.Method != http.MethodGet {
			t.Fatalf("method = %s, want GET", req.Method)
		}
		if req.Authorization != "Bearer "+testInfoToken {
			t.Fatalf("Authorization = %q", req.Authorization)
		}
		if req.Cookie != "" || req.Origin != "" {
			t.Fatalf("browser headers sent: cookie=%q origin=%q", req.Cookie, req.Origin)
		}
		if strings.Contains(req.RawQuery, testInfoToken) || strings.Contains(req.RawQuery, "token=") {
			t.Fatalf("credential leaked into query %q", req.RawQuery)
		}
	}

	validURLs := []string{
		"https://enkeep.example.test",
		"https://enkeep.example.test/base/",
		"http://127.0.0.1:18080",
		"http://localhost:18080",
	}
	for _, raw := range validURLs {
		if _, err := instanceURL(raw); err != nil {
			t.Fatalf("instanceURL(%q): %v", raw, err)
		}
	}
	invalidURLs := []string{
		"http://enkeep.example.test",
		"ftp://enkeep.example.test",
		"https://user:pass@enkeep.example.test",
		"https://enkeep.example.test?token=x",
		"https://enkeep.example.test#fragment",
		"https://enkeep.example.test/../private",
		"https://enkeep.example.test/a b",
		"",
	}
	for _, raw := range invalidURLs {
		if _, err := instanceURL(raw); err == nil {
			t.Fatalf("instanceURL accepted %q", raw)
		}
	}
}

func TestRedirectsDoNotForwardAuthorization(t *testing.T) {
	targetLog := newRequestLog()
	target := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		targetLog.add(r)
		writeData(w, http.StatusOK, emptySpaces())
	})
	redirectLog := newRequestLog()
	redirect := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		redirectLog.add(r)
		w.Header().Set("Location", target.URL+infoSpacesPath)
		w.WriteHeader(http.StatusFound)
	})
	a := newTestApp(t, redirect.URL, testInfoToken)
	_, err := callTool(t, a, toolSpaces, `{}`)
	if err == nil || errorKind(err) != kindRedirect {
		t.Fatalf("redirect error = %v (%s), want %s", err, errorKind(err), kindRedirect)
	}
	if targetLog.count() != 0 {
		t.Fatalf("redirect target received %d requests", targetLog.count())
	}
	if redirectLog.count() != 1 {
		t.Fatalf("origin received %d requests", redirectLog.count())
	}
	if strings.Contains(err.Error(), testInfoToken) || strings.Contains(err.Error(), target.URL) {
		t.Fatalf("redirect error leaked details: %v", err)
	}
}

func TestHTTPErrorStatusMapping(t *testing.T) {
	var statusCode int
	var retryAfter string
	srv := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		if retryAfter != "" && statusCode == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", retryAfter)
		}
		writeAPIError(w, statusCode, "TEST_ERROR", "RAW_ERROR_MARKER "+testInfoToken)
	})
	a := newTestApp(t, srv.URL, testInfoToken)
	cases := []struct {
		status int
		kind   string
	}{
		{http.StatusBadRequest, kindRejected},
		{http.StatusUnauthorized, kindUnauthorized},
		{http.StatusForbidden, kindForbidden},
		{http.StatusNotFound, kindNotFound},
		{http.StatusRequestTimeout, kindTimeout},
		{http.StatusTooManyRequests, kindRateLimited},
		{http.StatusInternalServerError, kindUpstream},
		{http.StatusBadGateway, kindUpstream},
	}
	for _, tc := range cases {
		statusCode = tc.status
		retryAfter = ""
		_, err := a.client.spaces(t.Context(), 50, "")
		if err == nil || errorKind(err) != tc.kind {
			t.Fatalf("status %d: err=%v kind=%q, want %q", tc.status, err, errorKind(err), tc.kind)
		}
		if strings.Contains(err.Error(), "RAW_ERROR_MARKER") || strings.Contains(err.Error(), testInfoToken) {
			t.Fatalf("status %d leaked upstream body: %v", tc.status, err)
		}
	}
	statusCode = http.StatusTooManyRequests
	retryAfter = "7"
	_, err := a.client.spaces(t.Context(), 50, "")
	if err == nil || !strings.Contains(err.Error(), "7 seconds") {
		t.Fatalf("Retry-After was not preserved: %v", err)
	}
}

func TestResponseBodyAndItemCountCaps(t *testing.T) {
	t.Run("response body", func(t *testing.T) {
		srv := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(bytes.Repeat([]byte("x"), maxResponseBytes+1))
		})
		a := newTestApp(t, srv.URL, testInfoToken)
		_, err := a.client.spaces(t.Context(), 50, "")
		if errorKind(err) != kindResponseLarge {
			t.Fatalf("err = %v kind=%s, want %s", err, errorKind(err), kindResponseLarge)
		}
	})

	t.Run("item count", func(t *testing.T) {
		srv := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
			items := make([]any, maxPageItems+1)
			for i := range items {
				items[i] = map[string]any{"id": fmt.Sprintf("spc_%03d", i), "name": "Synthetic"}
			}
			writeData(w, http.StatusOK, map[string]any{"items": items, "next_cursor": nil})
		})
		a := newTestApp(t, srv.URL, testInfoToken)
		_, err := a.client.spaces(t.Context(), 50, "")
		if errorKind(err) != kindTooManyItems {
			t.Fatalf("err = %v kind=%s, want %s", err, errorKind(err), kindTooManyItems)
		}
	})

	t.Run("invalid next cursor", func(t *testing.T) {
		srv := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
			writeData(w, http.StatusOK, map[string]any{
				"items":       []any{},
				"next_cursor": strings.Repeat("a", maxCursorChars+1),
			})
		})
		a := newTestApp(t, srv.URL, testInfoToken)
		_, err := a.client.spaces(t.Context(), 50, "")
		if errorKind(err) != kindInvalidResponse {
			t.Fatalf("err = %v, want invalid_response", err)
		}
	})

	t.Run("tool text", func(t *testing.T) {
		srv := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
			items := make([]any, 20)
			for i := range items {
				items[i] = map[string]any{
					"id":               fmt.Sprintf("msg_%03d", i),
					"role":             "assistant",
					"text":             strings.Repeat("y", 5000),
					"truncated":        false,
					"attachment_count": 0,
					"created_at":       testTime,
				}
			}
			writeData(w, http.StatusOK, map[string]any{
				"session_id": testSessionID, "items": items, "has_more": false, "next_before": nil,
			})
		})
		a := newTestApp(t, srv.URL, testInfoToken)
		text, err := callTool(t, a, toolMessages, fmt.Sprintf(`{"session_id":%q}`, testSessionID))
		if err != nil {
			t.Fatal(err)
		}
		if got := utf8.RuneCountInString(text); got != maxToolTextChars {
			t.Fatalf("tool text length = %d, want %d", got, maxToolTextChars)
		}
		if !strings.HasSuffix(text, "…") {
			t.Fatal("long tool text has no truncation marker")
		}
	})
}

func TestTimeoutAndCanceledContext(t *testing.T) {
	srv := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	a := newTestApp(t, srv.URL, testInfoToken)
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
	defer cancel()
	_, err := a.client.spaces(ctx, 50, "")
	if errorKind(err) != kindTimeout {
		t.Fatalf("timeout err = %v kind=%s", err, errorKind(err))
	}

	canceled, stop := context.WithCancel(t.Context())
	stop()
	_, err = a.client.spaces(canceled, 50, "")
	if errorKind(err) != kindCanceled {
		t.Fatalf("canceled err = %v kind=%s", err, errorKind(err))
	}
}

func TestSecretAbsentFromStatusErrorsAndLogs(t *testing.T) {
	srv := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		writeAPIError(w, http.StatusUnauthorized, "UNAUTHORIZED",
			"RAW_STATUS_MARKER Sensitive Space Title "+testInfoToken)
	})
	a := newTestApp(t, srv.URL, testInfoToken)
	var logs bytes.Buffer
	oldLogOutput := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(oldLogOutput)

	status := callStatus(t, a)
	encoded, _ := json.Marshal(status)
	for _, forbidden := range []string{testInfoToken, "RAW_STATUS_MARKER", "Sensitive Space Title"} {
		if bytes.Contains(encoded, []byte(forbidden)) {
			t.Fatalf("status leaked %q: %s", forbidden, encoded)
		}
	}
	if status["configured"] != true || status["ok"] != false || status["last_error_kind"] != kindUnauthorized {
		t.Fatalf("status = %#v", status)
	}
	if status["state"] != "not_signed_in" {
		t.Fatalf("state = %v", status["state"])
	}
	_, err := callTool(t, a, toolSpaces, `{}`)
	if err == nil || strings.Contains(err.Error(), testInfoToken) || strings.Contains(err.Error(), "RAW_STATUS_MARKER") {
		t.Fatalf("tool error leaked details: %v", err)
	}
	if strings.Contains(logs.String(), testInfoToken) || strings.Contains(logs.String(), "RAW_STATUS_MARKER") {
		t.Fatalf("logs leaked secrets: %s", logs.String())
	}
}

func TestNoCrossSpaceDataWhenServerReturns404(t *testing.T) {
	srv := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		writeAPIError(w, http.StatusNotFound, "NOT_FOUND", "Not found")
	})
	a := newTestApp(t, srv.URL, testInfoToken)
	argsOne := fmt.Sprintf(`{"space_id":%q}`, testSpaceID)
	_, errOne := callTool(t, a, toolSessions, argsOne)
	argsTwo := fmt.Sprintf(`{"space_id":%q}`, "spc_00000000000000000000000000000002")
	_, errTwo := callTool(t, a, toolSessions, argsTwo)
	if errorKind(errOne) != kindNotFound || errorKind(errTwo) != kindNotFound {
		t.Fatalf("errors = %v / %v", errOne, errTwo)
	}
	if errOne.Error() != errTwo.Error() {
		t.Fatalf("404 messages differ by resource: %q vs %q", errOne, errTwo)
	}
	_, errMessages := callTool(t, a, toolMessages, fmt.Sprintf(`{"session_id":%q}`, testSessionID))
	if errorKind(errMessages) != kindNotFound {
		t.Fatalf("messages error = %v", errMessages)
	}
	if strings.Contains(errMessages.Error(), testSpaceID) || strings.Contains(errMessages.Error(), testSessionID) {
		t.Fatalf("error echoed an opaque ID: %v", errMessages)
	}
}

func TestUnconfiguredStatus(t *testing.T) {
	a := newApp()
	status := callStatus(t, a)
	if status["configured"] != false || status["ok"] != false || status["last_error_kind"] != kindNotConfigured {
		t.Fatalf("status = %#v", status)
	}
	if status["state"] != "not_configured" {
		t.Fatalf("state = %v", status["state"])
	}
}

func TestStatusPingAcceptsNullExpiryAndOmitsTokenMetadata(t *testing.T) {
	srv := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		writeData(w, http.StatusOK, samplePingData())
	})
	a := newTestApp(t, srv.URL, testInfoToken)
	status := callStatus(t, a)
	if status["ok"] != true || status["configured"] != true || status["last_error_kind"] != "" {
		t.Fatalf("status = %#v", status)
	}
	encoded, _ := json.Marshal(status)
	for _, key := range []string{"token_id", "expires_at", "space_scope", "server_time"} {
		if bytes.Contains(encoded, []byte(key)) {
			t.Fatalf("status exposed ping field %q: %s", key, encoded)
		}
	}
	var decoded pingData
	if err := json.Unmarshal([]byte(`{"ok":true,"api_version":"1","scope":"info:read","expires_at":null}`), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.ExpiresAt != nil {
		t.Fatalf("null expires_at = %v, want nil", *decoded.ExpiresAt)
	}
	if err := json.Unmarshal([]byte(`{"expires_at":"2027-06-05T20:00:00.000Z"}`), &decoded); err != nil || decoded.ExpiresAt == nil {
		t.Fatalf("string expires_at not accepted: %v %#v", err, decoded.ExpiresAt)
	}
}

func TestSearchMapsOnlyFixedResultFieldsAndTrimsQuery(t *testing.T) {
	log := newRequestLog()
	srv := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		log.add(r)
		if r.URL.Path != infoSearchPath {
			t.Errorf("path = %q, want %q", r.URL.Path, infoSearchPath)
			http.NotFound(w, r)
			return
		}
		query := r.URL.Query()
		if got := query.Get("q"); got != "项目 plan OR *:" {
			t.Errorf("q = %q, want trimmed literal query", got)
		}
		if got := query.Get("limit"); got != "20" {
			t.Errorf("limit = %q, want default 20", got)
		}
		if _, ok := query["space_id"]; ok {
			t.Error("space_id must be omitted when not supplied")
		}
		if _, ok := query["session_id"]; ok {
			t.Error("session_id must be omitted when not supplied")
		}
		if len(query) != 2 {
			t.Errorf("query has unexpected parameters: %v", query)
		}
		writeData(w, http.StatusOK, map[string]any{
			"items": []any{
				map[string]any{
					"message_id":    testMessageID,
					"session_id":    testSessionID,
					"space_id":      testSpaceID,
					"space_name":    "Synthetic Space",
					"session_title": "Synthetic Session",
					"role":          "user",
					"created_at":    testTime,
					"snippet":       "Visible match around 项目 plan",
					"content":       "FULL_CONTENT_MARKER_MUST_NOT_APPEAR",
					"thinking":      "THINKING_MARKER_MUST_NOT_APPEAR",
					"score":         99.5,
				},
				map[string]any{
					"message_id":    "msg_00000000000000000000000000000002",
					"session_id":    testSessionID,
					"space_id":      testSpaceID,
					"space_name":    "Synthetic Space",
					"session_title": nil,
					"role":          "assistant",
					"created_at":    testTime,
					"snippet":       "Second visible match",
					"metadata":      "METADATA_MARKER_MUST_NOT_APPEAR",
				},
				map[string]any{
					"message_id":    "msg_00000000000000000000000000000003",
					"session_id":    testSessionID,
					"space_id":      testSpaceID,
					"space_name":    "Synthetic Space",
					"session_title": "Ignored Role",
					"role":          "system",
					"created_at":    testTime,
					"snippet":       "SYSTEM_SEARCH_MARKER_MUST_NOT_APPEAR",
				},
			},
		})
	})
	a := newTestApp(t, srv.URL, testInfoToken)
	text, err := callTool(t, a, toolSearch, `{"q":"  项目 plan OR *:  "}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"message_id: " + testMessageID,
		"session_id: " + testSessionID,
		"space_id: " + testSpaceID,
		"space_name: Synthetic Space",
		"session_title: Synthetic Session",
		"role: user",
		"created_at: " + testTime,
		"Visible match around 项目 plan",
		"Second visible match",
		"session_title: (untitled)",
		untrustedNotice[:40],
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("search output missing %q:\n%s", want, text)
		}
	}
	for _, forbidden := range []string{
		"FULL_CONTENT_MARKER", "THINKING_MARKER", "METADATA_MARKER",
		"SYSTEM_SEARCH_MARKER", "Ignored Role", "score",
	} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("search output leaked %q:\n%s", forbidden, text)
		}
	}
	requests := log.snapshot()
	if len(requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(requests))
	}
	req := requests[0]
	if req.Method != http.MethodGet || req.Authorization != "Bearer "+testInfoToken ||
		req.Cookie != "" || req.Origin != "" {
		t.Fatalf("search request transport invariants changed: %#v", req)
	}
	if strings.Contains(req.RawQuery, testInfoToken) {
		t.Fatalf("token leaked into search query %q", req.RawQuery)
	}
}

func TestSearchForwardsShortLiteralLimitAndFilters(t *testing.T) {
	log := newRequestLog()
	srv := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		log.add(r)
		query := r.URL.Query()
		checks := map[string]string{
			"q":          "ab",
			"limit":      "7",
			"space_id":   testSpaceID,
			"session_id": testSessionID,
		}
		for key, want := range checks {
			if got := query.Get(key); got != want {
				t.Errorf("%s = %q, want %q", key, got, want)
			}
		}
		if len(query) != len(checks) {
			t.Errorf("query = %v, want exactly %v", query, checks)
		}
		writeData(w, http.StatusOK, map[string]any{"items": []any{}})
	})
	a := newTestApp(t, srv.URL, testInfoToken)
	args := fmt.Sprintf(`{"q":"ab","limit":7,"space_id":%q,"session_id":%q}`, testSpaceID, testSessionID)
	text, err := callTool(t, a, toolSearch, args)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "No visible messages matched this search") {
		t.Fatalf("empty search output = %q", text)
	}
	if log.count() != 1 {
		t.Fatalf("requests = %d, want 1", log.count())
	}
}

func TestSearchValidatesQueryLimitAndFiltersBeforeRequest(t *testing.T) {
	log := newRequestLog()
	srv := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		log.add(r)
		writeData(w, http.StatusOK, map[string]any{"items": []any{}})
	})
	a := newTestApp(t, srv.URL, testInfoToken)
	invalid := []struct {
		name string
		args map[string]any
	}{
		{"missing q", map[string]any{}},
		{"null q", map[string]any{"q": nil}},
		{"empty q", map[string]any{"q": ""}},
		{"whitespace q", map[string]any{"q": " \t\n "}},
		{"NUL q", map[string]any{"q": "ab\x00cd"}},
		{"too many runes", map[string]any{"q": strings.Repeat("界", maxSearchQueryRunes+1)}},
		{"zero limit", map[string]any{"q": "ab", "limit": 0}},
		{"negative limit", map[string]any{"q": "ab", "limit": -1}},
		{"limit above maximum", map[string]any{"q": "ab", "limit": 51}},
		{"fractional limit", map[string]any{"q": "ab", "limit": 1.5}},
		{"string limit", map[string]any{"q": "ab", "limit": "20"}},
		{"invalid space", map[string]any{"q": "ab", "space_id": "../private"}},
		{"overlong space", map[string]any{"q": "ab", "space_id": strings.Repeat("a", maxIDChars+1)}},
		{"empty session", map[string]any{"q": "ab", "session_id": ""}},
		{"invalid session path", map[string]any{"q": "ab", "session_id": "a/b"}},
		{"overlong session", map[string]any{"q": "ab", "session_id": strings.Repeat("a", maxIDChars+1)}},
		{"unknown field", map[string]any{"q": "ab", "cursor": "cursor_1"}},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.args)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := callTool(t, a, toolSearch, string(raw)); err == nil {
				t.Fatalf("accepted invalid search arguments %s", raw)
			}
		})
	}
	if got := log.count(); got != 0 {
		t.Fatalf("invalid arguments triggered %d HTTP requests", got)
	}

	valid := []map[string]any{
		{"q": strings.Repeat("界", maxSearchQueryRunes)},
		{"q": "  ok  ", "limit": 1, "space_id": testSpaceID},
		{"q": "ab", "limit": 50, "session_id": testSessionID},
	}
	for _, args := range valid {
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := callTool(t, a, toolSearch, string(raw)); err != nil {
			t.Fatalf("valid search arguments %s rejected: %v", raw, err)
		}
	}
	if got := log.count(); got != len(valid) {
		t.Fatalf("valid arguments made %d requests, want %d", got, len(valid))
	}
}

func TestSearchErrorMappingAndIndexDegradation(t *testing.T) {
	statusCode := http.StatusServiceUnavailable
	errorCode := "INFO_SEARCH_UNAVAILABLE"
	srv := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == infoSpacesPath {
			writeData(w, http.StatusOK, emptySpaces())
			return
		}
		writeAPIError(w, statusCode, errorCode, "RAW_SEARCH_ERROR_MARKER "+testInfoToken)
	})
	a := newTestApp(t, srv.URL, testInfoToken)
	cases := []struct {
		status int
		code   string
		kind   string
	}{
		{http.StatusBadRequest, "VALIDATION_ERROR", kindValidation},
		{http.StatusBadRequest, "TEST_ERROR", kindRejected},
		{http.StatusUnauthorized, "UNAUTHORIZED", kindUnauthorized},
		{http.StatusForbidden, "FORBIDDEN", kindForbidden},
		{http.StatusNotFound, "NOT_FOUND", kindNotFound},
		{http.StatusTooManyRequests, "RATE_LIMITED", kindRateLimited},
		{http.StatusServiceUnavailable, "INFO_SEARCH_UNAVAILABLE", kindSearchUnavailable},
		{http.StatusServiceUnavailable, "INTERNAL_ERROR", kindUpstream},
	}
	for _, tc := range cases {
		statusCode = tc.status
		errorCode = tc.code
		_, err := callTool(t, a, toolSearch, `{"q":"QMARKER7"}`)
		if err == nil || errorKind(err) != tc.kind {
			t.Fatalf("status %d code %s: err=%v kind=%q, want %q",
				tc.status, tc.code, err, errorKind(err), tc.kind)
		}
		if strings.Contains(err.Error(), "RAW_SEARCH_ERROR_MARKER") ||
			strings.Contains(err.Error(), testInfoToken) || strings.Contains(err.Error(), "QMARKER7") {
			t.Fatalf("search error echoed untrusted details: %v", err)
		}
		if tc.code == "INFO_SEARCH_UNAVAILABLE" {
			if !strings.Contains(err.Error(), "search index is temporarily unavailable") ||
				!strings.Contains(err.Error(), "other Enkeep info tools remain available") {
				t.Fatalf("503 degradation message is not explicit: %v", err)
			}
		}
	}

	statusCode = http.StatusServiceUnavailable
	errorCode = "INFO_SEARCH_UNAVAILABLE"
	if _, err := callTool(t, a, toolSearch, `{"q":"QMARKER7"}`); errorKind(err) != kindSearchUnavailable {
		t.Fatalf("search 503 err = %v", err)
	}
	if _, err := callTool(t, a, toolSpaces, `{}`); err != nil {
		t.Fatalf("spaces must remain usable after search index degradation: %v", err)
	}
}

func TestValidationErrorClassificationIsScopedToSearch(t *testing.T) {
	srv := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION_ERROR", "RAW_VALIDATION_MARKER")
	})
	a := newTestApp(t, srv.URL, testInfoToken)
	if _, err := a.client.spaces(t.Context(), 50, ""); errorKind(err) != kindRejected {
		t.Fatalf("existing spaces 400 classification changed: err=%v kind=%q", err, errorKind(err))
	}
	if _, err := callTool(t, a, toolSearch, `{"q":"QMARKER7"}`); errorKind(err) != kindValidation {
		t.Fatalf("search 400 err=%v kind=%q, want %q", err, errorKind(err), kindValidation)
	}
}

func TestSearchRedirectIsNotFollowed(t *testing.T) {
	targetLog := newRequestLog()
	target := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		targetLog.add(r)
		writeData(w, http.StatusOK, map[string]any{"items": []any{}})
	})
	redirectLog := newRequestLog()
	redirect := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		redirectLog.add(r)
		w.Header().Set("Location", target.URL+infoSearchPath)
		w.WriteHeader(http.StatusFound)
	})
	a := newTestApp(t, redirect.URL, testInfoToken)
	_, err := callTool(t, a, toolSearch, `{"q":"QMARKER7"}`)
	if errorKind(err) != kindRedirect {
		t.Fatalf("search redirect err = %v kind=%q, want %q", err, errorKind(err), kindRedirect)
	}
	if targetLog.count() != 0 {
		t.Fatalf("redirect target received %d search requests", targetLog.count())
	}
	if redirectLog.count() != 1 {
		t.Fatalf("configured origin received %d requests, want 1", redirectLog.count())
	}
}

func TestSearchRejectsOversizedPageAndInvalidResultIDs(t *testing.T) {
	t.Run("too many items", func(t *testing.T) {
		srv := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
			items := make([]any, maxPageItems+1)
			for i := range items {
				items[i] = map[string]any{}
			}
			writeData(w, http.StatusOK, map[string]any{"items": items})
		})
		a := newTestApp(t, srv.URL, testInfoToken)
		_, err := callTool(t, a, toolSearch, `{"q":"QMARKER7"}`)
		if errorKind(err) != kindTooManyItems {
			t.Fatalf("err = %v kind=%q, want %q", err, errorKind(err), kindTooManyItems)
		}
	})

	t.Run("invalid result ID", func(t *testing.T) {
		srv := newFakeServer(t, func(w http.ResponseWriter, r *http.Request) {
			writeData(w, http.StatusOK, map[string]any{"items": []any{map[string]any{
				"message_id": "../not-an-id",
				"session_id": testSessionID,
				"space_id":   testSpaceID,
				"role":       "user",
				"snippet":    "Visible text",
			}}})
		})
		a := newTestApp(t, srv.URL, testInfoToken)
		_, err := callTool(t, a, toolSearch, `{"q":"QMARKER7"}`)
		if errorKind(err) != kindInvalidResponse {
			t.Fatalf("err = %v kind=%q, want %q", err, errorKind(err), kindInvalidResponse)
		}
	})
}
