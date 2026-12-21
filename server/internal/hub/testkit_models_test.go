package hub

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/startplan/startplantest"
	"github.com/nwverse/persona/server/internal/rpc"
)

// modelsNode is a machine whose node answers launchers.models and session.start with fn.
func modelsNode(t *testing.T, h *Hub, cfg MachineConfig, fn func(method string, params map[string]any) (any, error)) {
	t.Helper()
	m := newMachine(h, cfg)
	registerMachine(h, m)
	hubIn, nodeOut := io.Pipe()
	nodeIn, hubOut := io.Pipe()
	hubPeer, nodePeer := rpc.New("h", hubOut), rpc.New("n", nodeOut)
	nodePeer.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		return fn(method, p)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		hubPeer.Close(io.EOF)
		nodePeer.Close(io.EOF)
		_ = hubIn.Close()
		_ = nodeIn.Close()
	})
	go func() { _ = hubPeer.Serve(ctx, hubIn) }()
	go func() { _ = nodePeer.Serve(ctx, nodeIn) }()
	m.mu.Lock()
	m.peer, m.online = hubPeer, true
	m.mu.Unlock()
}

func modelsRequest(h *Hub, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "https://example.com"+path, strings.NewReader(body))
	r.RemoteAddr = netip.AddrFrom4([4]byte{127, 0, 0, 1}).String() + ":1234"
	r.Header = http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	w := httptest.NewRecorder()
	h.routes().ServeHTTP(w, r)
	return w
}

func sessionPost(h *Hub) startplantest.Post {
	return func(body string) *httptest.ResponseRecorder {
		return modelsRequest(h, http.MethodPost, "/api/v1/sessions", body)
	}
}

func startWithModelsNode(t *testing.T, handle func(string, map[string]any) (any, error)) startplantest.Post {
	t.Helper()
	h := newTestHub(t)
	connectAssistant(t, h)
	modelsNode(t, h, MachineConfig{ID: "box"}, handle)
	return sessionPost(h)
}

func attachStartNode(t *testing.T, peer *rpc.Peer, launchers []assistantwire.ConfiguredLauncher, home string) func() startplantest.Post {
	t.Helper()
	h := newTestHub(t)
	m := newMachine(h, MachineConfig{ID: "box", Launchers: launchers})
	registerMachine(h, m)
	peer.OnRequest = func(ctx context.Context, method string, p json.RawMessage) (any, error) {
		if method == "state.load" {
			return map[string]any{"sessions": map[string]any{}}, nil
		}
		if method == "state.put" {
			return map[string]any{}, nil
		}
		return m.onRequest(ctx, method, p)
	}
	peer.OnEvent = m.onEvent
	m.mu.Lock()
	m.peer, m.online, m.info.Home = peer, true, home
	m.mu.Unlock()
	return func() startplantest.Post {
		connectAssistant(t, h)
		return sessionPost(h)
	}
}
