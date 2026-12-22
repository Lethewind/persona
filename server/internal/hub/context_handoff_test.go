package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/startops"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/clientop/clientoptest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestContinueInNewChat(t *testing.T) {
	clientoptest.CheckHandoff(t, func(t *testing.T, isAssistant bool, space, capability string, answer rpc.Handler) (http.Handler, string) {
		h, _ := newGroupReceiptHub(t)
		m := newMachine(h, MachineConfig{ID: "box"})
		m.managed, m.peer = true, &busNode{h: h, id: "box", done: make(chan struct{})}
		m.sessions = []proto.Session{{SessionID: "old", MachineID: "box", Assistant: isAssistant, Space: space, Cwd: "/project", Launcher: "custom",
			Agent: "claude", SpaceKind: "herdr", Title: "Topic"}, {SessionID: "fresh", MachineID: "box"}}
		registerMachine(h, m)
		h.devices.upOpen = map[string]bool{devicesOwner: true}
		poolTestManager(t, h, assistantwire.AssistantID, answer, capability)
		return h.routes(), h.cfg.Token
	})
}

func TestContinueInNewChatAdmission(t *testing.T) {
	h := newTestHub(t)
	m := newMachine(h, MachineConfig{ID: "box"})
	registerMachine(h, m)
	m.sessions = []proto.Session{{SessionID: "side", Assistant: true}, {SessionID: "pane:1"}, {SessionID: "main"}, {SessionID: "archived", Archived: true},
		{SessionID: "child", IsSubagent: true}, {SessionID: "readonly", ReadOnlyReason: "shared"}, {SessionID: "moving", Manager: "other"},
		{SessionID: "busy", Compaction: &proto.Compaction{State: "running"}}}
	h.assistant.profile = &assistantwire.Profile{MachineID: "box", Main: "main"}
	deny := func(sid, role string, status int) {
		r := httptest.NewRequest("POST", "/", nil)
		r.SetPathValue("sid", sid)
		w := httptest.NewRecorder()
		h.continueInNewChat(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{Role: role})), m)
		checkEqual(t, w.Code, status, sid)
	}
	deny("side", roleAnswer, 403)
	deny("unknown", roleFull, 404)
	deny("pane:1", roleFull, 404)
	for _, sid := range []string{"main", "archived", "child", "readonly", "busy", "moving"} {
		deny(sid, roleFull, 409)
	}
	deny("side", roleFull, 409) // no manager to say it may be carried into a new chat (forks)
	h.setLeaving("box", true)
	deny("side", roleFull, 409)
}

type handoffDevices struct {
	assistant.Devices
	reads, sends atomic.Int32
}

func (d *handoffDevices) CallNode(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error) {
	switch method {
	case assistantwire.DeviceAssistantHandoff:
		d.reads.Add(1)
		return json.RawMessage(`{"summary":"carry me"}`), nil
	case assistantwire.DeviceAssistantPrepare:
		return json.RawMessage(`{"cwd":"/home/u/.persona/assistant"}`), nil
	case assistantwire.DeviceAssistantSend:
		d.sends.Add(1)
		if !strings.Contains(string(raw), "carry me") || strings.Contains(string(raw), "forged") {
			return nil, context.Canceled
		}
		return json.RawMessage(`{"session_id":"fresh"}`), nil
	}
	return d.Devices.CallNode(ctx, machine, method, raw)
}

func TestSessionHandoffVersionMatrix(t *testing.T) {
	for _, manager := range []string{"old", "new"} {
		t.Run(manager+" manager", func(t *testing.T) {
			h, _ := newGroupReceiptHub(t)
			node := grouptest.Inventory("box", "old")
			m := newMachine(h, MachineConfig{ID: "box"})
			m.sessions, m.info.Home, m.online = node.Rows, "/home/u", true
			registerMachine(h, m)
			d := &handoffDevices{Devices: node.Fleet()}
			if manager == "new" {
				h.bus.idents = &memIdents{}
				mux := http.NewServeMux()
				h.busRoutes(mux)
				srv := httptest.NewServer(mux)
				t.Cleanup(srv.Close)
				store := struct {
					*platformtest.MemStore
					startops.Store
				}{&platformtest.MemStore{}, startops.NewMemStore(nil, 0)}
				dialAssistantWithStore(t, h, srv.URL, false, store, func(o *assistant.BusOptions) { o.Devices = d })
				requireThat(t, h.managerCan(assistantwire.AssistantID, assistantwire.CapabilitySessionHandoff), "missing session handoff capability")
			} else {
				m.managed, m.peer = true, &busNode{h: h, id: "box", done: make(chan struct{})}
				h.devices.upOpen = map[string]bool{devicesOwner: true}
				poolTestManager(t, h, assistantwire.AssistantID, func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
					if method == devicewire.MethodCall {
						return d.CallNode(ctx, "box", assistantwire.DeviceAssistantHandoff, raw)
					}
					var req assistantwire.HTTPRequest
					var p assistantwire.ConversationInput
					if json.Unmarshal(raw, &req) != nil || req.SessionHandoff != nil || json.Unmarshal(req.Body, &p) != nil || p.Via != "handoff" || !strings.Contains(p.Prompt, "carry me") {
						return nil, context.Canceled
					}
					d.sends.Add(1)
					return startedSession("fresh"), nil
				})
			}
			t.Run("old hub", func(t *testing.T) {
				var out assistantwire.HTTPResponse
				req := assistantwire.HTTPRequest{Method: http.MethodPost, Path: "/api/v1/assistant/conversations", Body: []byte(`{"machine_id":"box","prompt":"carry me","via":"handoff"}`)}
				requireNoError(t, h.callHTTP(t.Context(), assistantwire.AssistantID, req, &out))
				requireThat(t, out.Status == 200 && strings.Contains(string(out.Body), "fresh"), "legacy reply: %d %s", out.Status, out.Body)
				checkEqual(t, d.reads.Load(), 0, "extra context reads")
				checkEqual(t, d.sends.Swap(0), 1, "legacy starts")
			})
			t.Run("new hub", func(t *testing.T) {
				clientoptest.CheckHandoffReplay(t, h.routes(), h.cfg.Token, 200)
				checkEqual(t, d.reads.Load(), 1, "context reads")
				checkEqual(t, d.sends.Load(), 1, "starts")
			})
		})
	}
}
