package swarmhttptest_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type stubAssistantHub struct {
	assistant.Hub
	machineID string
	sessions  []proto.Session
	calls     []assistant.DeviceCall
	onSwarm   func(call assistant.DeviceCall) (proto.SwarmBoard, error)
}

func (h *stubAssistantHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{
		Assistant: assistant.Placement{MachineID: h.machineID, Machines: []string{h.machineID}},
	}, nil
}
func (h *stubAssistantHub) Devices(context.Context) ([]assistant.Device, error) {
	return []assistant.Device{{ID: h.machineID, Name: h.machineID, Online: true}}, nil
}
func (h *stubAssistantHub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	h.calls = append(h.calls, call)
	switch call.Method {
	case assistantwire.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": h.sessions})
	case assistant.DeviceSessionGet:
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &p)
		for _, s := range h.sessions {
			if s.SessionID == p.SessionID {
				return json.Marshal(map[string]any{"ok": true, "session": s})
			}
		}
		return json.Marshal(map[string]any{"ok": false})
	case proto.MethodSessionSwarm:
		if h.onSwarm != nil {
			b, err := h.onSwarm(call)
			if err != nil {
				return nil, err
			}
			return json.Marshal(b)
		}
		return json.Marshal(proto.EmptySwarmBoard(""))
	default:
		return json.RawMessage(`{}`), nil
	}
}
func (*stubAssistantHub) AppCall(context.Context, assistant.AppCall) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (*stubAssistantHub) Broadcast(context.Context, assistant.Broadcast) {}
func (*stubAssistantHub) Tell(string, any) error                         { return nil }
func (*stubAssistantHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}
func (*stubAssistantHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*stubAssistantHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (*stubAssistantHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}

func TestSwarmRouteAuthAndWireRegistration(t *testing.T) {
	if !slices.Contains(assistantwire.Routes, assistantwire.RouteConversationSwarm) {
		t.Fatalf("assistantwire.Routes missing %q", assistantwire.RouteConversationSwarm)
	}
	if got := httpauth.DeviceScope("GET /api/v1/sessions/{mid}/{sid}/swarm"); got != extwire.ScopeAgentsRead {
		t.Fatalf("session swarm scope = %q, want %q", got, extwire.ScopeAgentsRead)
	}
	if got := httpauth.DeviceScope(assistantwire.RouteConversationSwarm); got != extwire.ScopeAssistantAsk {
		t.Fatalf("assistant swarm scope = %q, want %q", got, extwire.ScopeAssistantAsk)
	}

	mux := http.NewServeMux()
	noop := func(http.ResponseWriter, *http.Request) {}
	mux.HandleFunc("GET /api/v1/sessions/{mid}/{sid}/swarm", noop)
	mux.HandleFunc(assistantwire.RouteConversationSwarm, noop)
	for _, path := range []string{
		"/api/v1/sessions/m1/agy2-123/swarm",
		"/api/v1/assistant/conversations/asst-1/swarm",
	} {
		allowed, missing := httpauth.ReadOnlyAccess(mux, httptest.NewRequest(http.MethodGet, path, nil), nil)
		if !allowed || missing != "" {
			t.Fatalf("ReadOnlyAccess(%s) = (%v, %q), want (true, \"\")", path, allowed, missing)
		}
	}
}

func TestAssistantServiceSwarmEndpointEndToEnd(t *testing.T) {
	hub := &stubAssistantHub{
		machineID: "dev-box",
		sessions: []proto.Session{
			{MachineID: "dev-box", SessionID: "agy2-asst-coord", Agent: "agy", Assistant: true},
			{MachineID: "dev-box", SessionID: "agy2-coding-only", Agent: "agy", Assistant: false},
		},
		onSwarm: func(call assistant.DeviceCall) (proto.SwarmBoard, error) {
			var req proto.SwarmRequest
			if err := json.Unmarshal(call.Params, &req); err != nil {
				return proto.SwarmBoard{}, err
			}
			return proto.SwarmBoard{
				Present:   true,
				Active:    true,
				SessionID: req.SessionID,
				LatestSeq: 7,
				Members: []proto.SwarmMember{
					{Name: "coordinator", Role: "coordinator", State: "waiting", SessionID: req.SessionID},
					{Name: "worker-1", Role: "worker", State: "working", SessionID: wireids.SessionID("agy2-w1")},
				},
				Messages: []proto.SwarmMessage{{Seq: 7, Agent: "worker-1", Text: "progress"}},
			}, nil
		},
	}

	svc := assistant.New(assistant.Options{Hub: hub})

	// 1. Assistant conversation backed by agy2 returns 200 with stamped machine_id and no-store.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/conversations/agy2-asst-coord/swarm?since_seq=2&limit=10", nil)
	req.Header.Set(assistantwire.RoleHeader, "full")
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("assistant swarm status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
	}
	var board proto.SwarmBoard
	if err := json.Unmarshal(rec.Body.Bytes(), &board); err != nil {
		t.Fatal(err)
	}
	if !board.Present || !board.Active || board.MachineID != "dev-box" || board.SessionID != "agy2-asst-coord" ||
		len(board.Members) != 2 || board.Members[1].MachineID != "dev-box" {
		t.Fatalf("unexpected assistant swarm board: %+v", board)
	}

	// 2. Non-assistant Coding Agent session on the same machine MUST be refused with 404 (not leaked!).
	callsBefore := len(hub.calls)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/assistant/conversations/agy2-coding-only/swarm", nil)
	req.Header.Set(assistantwire.RoleHeader, "full")
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("coding agent via assistant route: status=%d, want 404; body=%s", rec.Code, rec.Body.String())
	}
	for _, c := range hub.calls[callsBefore:] {
		if c.Method == proto.MethodSessionSwarm {
			t.Fatalf("coding agent session must not invoke session.swarm via assistant route")
		}
	}

	// 3. Read-only / extension role can read a non-private assistant conversation.
	for _, role := range []string{"readonly", "extension"} {
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodGet, "/api/v1/assistant/conversations/agy2-asst-coord/swarm?summary=1", nil)
		req.Header.Set(assistantwire.RoleHeader, role)
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("role=%s status=%d, want 200; body=%s", role, rec.Code, rec.Body.String())
		}
	}

	// 4. Unknown conversation returns 404.
	rec = httptest.NewRecorder()
	svc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/conversations/no-such-conv/swarm", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown conv status=%d, want 404", rec.Code)
	}
}
