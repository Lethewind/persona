// Package extsockettest exercises the hub's extension socket end to end through the Hub integration tests.
//
//persona:layer testkit
package extsockettest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/extwire"
)

// Issue makes an extension token for id with scopes, as the manager makes one when it starts its program.
type Issue[F any] func(f F, id, name string, scopes []string) string

var (
	reportScope func(*testing.T)
	agentsRead  func(*testing.T)
)

// Use binds the hub integration test's fixture helpers once for the extension socket tests.
func Use[H any, F any](newHub func(*testing.T) H, newServer func(*testing.T, H) *httptest.Server,
	do func(*testing.T, string, string, string, string, string, map[string]string) (int, string),
	tokens func(*testing.T, H) F, issue Issue[F]) {
	reportScope = func(t *testing.T) { liveCallsReportScope(t, newHub, newServer, do, tokens, issue) }
	agentsRead = func(t *testing.T) { eventSocketNeedsAgentsRead(t, newHub, newServer, tokens, issue) }
}

// ReportScope: the hub opens PUT/DELETE /api/v1/assistant/live-calls/{id} only to an extension token holding
// agents.control, and the manager's live-calls registry takes its report.
func ReportScope(t *testing.T) {
	t.Helper()
	if reportScope == nil {
		t.Fatal("extsockettest.Use was not called")
	}
	reportScope(t)
}

// AgentsRead: an extension's token opens GET /api/v1/ws only with agents.read, as a scoped device does; the hello
// it gets is an extension's (no event log or owner hello fields), not an app's.
func AgentsRead(t *testing.T) {
	t.Helper()
	if agentsRead == nil {
		t.Fatal("extsockettest.Use was not called")
	}
	agentsRead(t)
}

func liveCallsReportScope[H any, F any](t *testing.T, newHub func(*testing.T) H,
	newServer func(*testing.T, H) *httptest.Server,
	do func(*testing.T, string, string, string, string, string, map[string]string) (int, string),
	tokens func(*testing.T, H) F, issue Issue[F]) {
	h := newHub(t)
	f := tokens(t, h)
	srv := newServer(t, h)
	reporting := issue(f, "voice", "Voice", []string{extwire.ScopeAgentsControl})
	other := issue(f, "notes", "Notes", []string{extwire.ScopeKBRead})
	const report = `{"device_id":"dev_phone","machine_id":"mac","session_id":"conv","started_at":"2026-12-03T09:00:00Z"}`
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		body := ""
		if method == http.MethodPut {
			body = report
		}
		code, out := do(t, other, srv.URL, method, "/api/v1/assistant/live-calls/voice-1", body, nil)
		if code != http.StatusForbidden || !strings.Contains(out, `"scope":"`+extwire.ScopeAgentsControl+`"`) {
			t.Fatalf("%s without the scope: %d %s", method, code, out)
		}
	}
	if code, out := do(t, reporting, srv.URL, http.MethodPut, "/api/v1/assistant/live-calls/voice-1", report, nil); code != http.StatusOK {
		t.Fatalf("report: %d %s", code, out)
	}
	if code, out := do(t, reporting, srv.URL, http.MethodDelete, "/api/v1/assistant/live-calls/voice-1", "", nil); code != http.StatusNoContent {
		t.Fatalf("end the report: %d %s", code, out)
	}
}

func eventSocketNeedsAgentsRead[H any, F any](t *testing.T, newHub func(*testing.T) H,
	newServer func(*testing.T, H) *httptest.Server, tokens func(*testing.T, H) F, issue Issue[F]) {
	h := newHub(t)
	f := tokens(t, h)
	srv := newServer(t, h)
	agents := issue(f, "voice", "Voice", []string{extwire.ScopeAgentsRead})
	other := issue(f, "notes", "Notes", []string{extwire.ScopeKBRead})
	dial := func(tok string) (*websocket.Conn, *http.Response, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/v1/ws", &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer " + tok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}})
	}
	conn, resp, err := dial(agents)
	if err != nil {
		t.Fatalf("agents.read did not open the socket: %v (response %v)", err, resp)
	}
	defer conn.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("hello: %v", err)
	}
	var hello map[string]any
	if json.Unmarshal(data, &hello) != nil || hello["type"] != "hello" {
		t.Fatalf("first frame %s, want hello", data)
	}
	if _, ok := hello["event_stream"]; ok {
		t.Fatalf("an extension's socket must not replay the owner's event log: %s", data)
	}
	if _, ok := hello["endpoints"]; ok {
		t.Fatalf("an extension's hello carries the owner's hello fields: %s", data)
	}
	if _, ok := hello["locale"]; !ok {
		t.Fatalf("an extension's hello lost its locale: %s", data)
	}
	if _, resp, err := dial(other); err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("a token without agents.read opened the socket: %v %v", err, resp)
	}
}
