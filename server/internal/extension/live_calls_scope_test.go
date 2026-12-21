package extension

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extwire"
)

// The voice extension reports its calls on a relayed manager with a token of every scope (hub_api, the old way) and
// the official voice package with its five scopes, both of which hold agents.control: the report routes need it,
// while listing the calls and ending one from another device stay full-credentials only. GET /api/v1/ws needs
// agents.read, as a scoped device's socket does.
func TestAssistantLiveCallsRoutesNeedAgentsControl(t *testing.T) {
	if !InEveryScope(ScopeAgentsControl) || !InEveryScope(ScopeAgentsRead) {
		t.Fatalf("%s and %s must be covered by the legacy full-hub grant", ScopeAgentsControl, ScopeAgentsRead)
	}
	for _, route := range []string{"PUT /api/v1/assistant/live-calls/{id}", "DELETE /api/v1/assistant/live-calls/{id}"} {
		if got := extwire.RouteScopes[route]; got != ScopeAgentsControl {
			t.Errorf("%s needs %q, want %s", route, got, ScopeAgentsControl)
		}
	}
	for _, route := range []string{"GET /api/v1/assistant/live-calls", "POST /api/v1/assistant/live-calls/{id}/end"} {
		if got, ok := extwire.RouteScopes[route]; ok {
			t.Errorf("%s is opened to extensions by %s", route, got)
		}
	}
	if got := extwire.RouteScopes["GET /api/v1/ws"]; got != ScopeAgentsRead {
		t.Errorf("GET /api/v1/ws needs %q, want %s", got, ScopeAgentsRead)
	}
	if _, ok := ScopeTitle("assistant.live_calls.report"); ok {
		t.Error("assistant.live_calls.report must not be a public scope")
	}
	if strings.Contains(strings.Join(HubScopes, ","), "live_calls") {
		t.Error("HubScopes must not list a live-calls scope")
	}
}
