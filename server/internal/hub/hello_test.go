package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestHealthSourceDisclosure(t *testing.T) {
	h := newPublicTestHub(t)
	h.public.port, h.public.fp = 19443, "test-pin"
	h.public.endpoints = []Endpoint{{URL: "https://example.com:19443", Kind: "name"}}
	for _, from := range []source{sourceLoopback, sourceLAN, sourcePublic} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/api/v1/health", nil)
		h.healthWithSource(rec, req, func(*http.Request) source { return from })
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusOK || body["ok"] != true || body["hub_id"] != h.hubID() || body["hub_name"] != h.hubName() ||
			body["tls_port"] != float64(19443) || body["fp"] != "test-pin" {
			t.Fatalf("health identity fields: %v", body)
		}
		if _, ok := body["endpoints"]; ok {
			t.Fatal("health leaked candidate addresses")
		}
		if from == sourcePublic {
			if len(body) != 5 {
				t.Fatalf("public health leaked metadata: %v", body)
			}
		} else if len(body) != 14 || body["version"] != h.version || body["features"] == nil || body["protocol"] != float64(proto.Protocol) ||
			body["min_app_build"] != float64(proto.MinAppBuild) || body["min_client_protocol"] != float64(proto.MinClientProtocol) || body["update"] == nil || body["commit"] == nil {
			t.Fatalf("LAN health lost legacy fields: %v", body)
		}
	}
	// Exercise the actual route with the current sourceOf implementation, which is replaced by hub-auth.
	rec := httptest.NewRecorder()
	h.routes().ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/health", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatal("health is no longer public")
	}
}

func TestHealthReportsCenterOnlyForMeshMember(t *testing.T) {
	const (
		selfID   = "aaaaaaaa-0000-4000-8000-000000000011"
		centerID = "bbbbbbbb-0000-4000-8000-000000000022"
	)
	for _, tc := range []struct {
		name        string
		meshRunning bool
		groupCenter string
		wantCenter  string
	}{
		{name: "standalone", meshRunning: false, groupCenter: "", wantCenter: ""},
		{name: "mesh center", meshRunning: true, groupCenter: selfID, wantCenter: ""},
		{name: "mesh member", meshRunning: true, groupCenter: centerID, wantCenter: centerID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newPublicTestHub(t)
			h.public.id = selfID
			h.public.port, h.public.fp = 19443, "test-pin"
			h.mesh.running = tc.meshRunning
			if tc.groupCenter != "" {
				h.mesh.group = meshGroup{Center: tc.groupCenter, Term: 1}
			}
			for _, from := range []source{sourceLoopback, sourceLAN, sourcePublic} {
				rec := httptest.NewRecorder()
				req := httptest.NewRequest("GET", "/api/v1/health", nil)
				h.healthWithSource(rec, req, func(*http.Request) source { return from })
				if rec.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200", rec.Code)
				}
				var body map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
					t.Fatal(err)
				}
				rawCenter, hasCenter := body["center"]
				if tc.wantCenter == "" {
					if hasCenter {
						t.Fatalf("source %v: unexpected center field: %v", from, rawCenter)
					}
					wantKeys := 14
					if from == sourcePublic {
						wantKeys = 5
					}
					if len(body) != wantKeys {
						t.Fatalf("source %v: key count = %d, want %d (%v)", from, len(body), wantKeys, body)
					}
					continue
				}
				if !hasCenter {
					t.Fatalf("source %v: missing center field: %v", from, body)
				}
				cm, ok := rawCenter.(map[string]any)
				if !ok || len(cm) != 1 || cm["hub_id"] != tc.wantCenter {
					t.Fatalf("source %v: center = %#v, want {hub_id:%q}", from, rawCenter, tc.wantCenter)
				}
				wantKeys := 15
				if from == sourcePublic {
					wantKeys = 6
				}
				if len(body) != wantKeys {
					t.Fatalf("source %v: key count = %d, want %d (%v)", from, len(body), wantKeys, body)
				}
			}
		})
	}
}

// iosEnvelopeKeys are the keys the iOS app's socket Envelope (apple/Shared/LiveConnection.swift) already types: a new
// top-level hello key must not be one of them.
var iosEnvelopeKeys = strings.Fields("type machine_id session_id machines sessions items backlog has_more more_after history from_seq to_seq text status interaction id call_id name args event message last_assistant_message error revs feed_ids fleet features epoch seq full cols rows data unsupported state")

func TestHelloCompatibility(t *testing.T) {
	h := newPublicTestHub(t)
	h.public.port, h.public.fp = 19443, "test-pin"
	h.public.endpoints = []Endpoint{{URL: "https://example.com:19443", Kind: "name", Port: 19443, Scheme: "https", SeenAt: time.Now().UTC()}}
	hello := h.hello()
	if hello.Type != "hello" || hello.ServerVersion != h.version || len(hello.ClientID) != 12 {
		t.Fatal("legacy hello fields changed")
	}
	features := hello.Features
	if !slices.Contains(features, "tls") || !slices.Contains(features, "endpoints") || !slices.Contains(features, proto.FeatureMessageSendState) {
		t.Fatal("new capabilities were not declared")
	}
	if hello.MessageSendState != proto.MessageSendStateVersion {
		t.Fatal("hello did not carry the hub-authored receipt version")
	}
	if hello.HubID != h.hubID() || hello.TLSPort != 19443 || hello.FP != "test-pin" || len(hello.Endpoints) != 1 {
		t.Fatal("missing public connection metadata")
	}
	if hello.PublicURL != "http://example.com:18660" {
		t.Fatalf("public_url = %v", hello.PublicURL)
	}
	h.cfg.PublicURL = " https://hub.example.com:18660/ "
	if got, mgr := h.hello().PublicURL, (assistantLink{h}).helloBase().PublicURL; got != "https://hub.example.com:18660" || mgr != got {
		t.Fatalf("public_url = %q, to the managers %q: their links start with the same one (#36081)", got, mgr)
	}
	h.cfg.PublicURL = "http://127.0.0.1:18660/"
	if got := h.hello().PublicURL; got != "http://127.0.0.1:18660" {
		t.Fatalf("loopback public_url = %q, want http://127.0.0.1:18660", got)
	}
	lanCfg := *h.cfg
	lanCfg.Listen = ":18660"
	if eps := collectEndpoints(&lanCfg, 0, []localAddress{testLocalAddress("lan4")}, time.Now().UTC()); len(eps) != 1 || eps[0].Kind != "lan" {
		t.Fatalf("loopback public_url leaked into dialable endpoints: %+v", eps)
	}
	h.cfg.PublicURL = ""
	if got, mgr := h.hello().PublicURL, (assistantLink{h}).helloBase().PublicURL; got != "" || mgr != "" {
		t.Fatalf("public_url without one configured: %q, to the managers %q", got, mgr)
	}
	// The existing iOS Envelope must not see a new value under an already typed key.
	for _, key := range []string{"hub_id", "endpoints", "tls_port", "fp", "public_url", "push_grading", "read_only", "expires_at", proto.FeatureMessageSendState} {
		if slices.Contains(iosEnvelopeKeys, key) {
			t.Fatalf("new hello field collides with iOS Envelope: %s", key)
		}
	}
	b, err := json.Marshal(hello)
	if err != nil {
		t.Fatal(err)
	}
	var legacy struct {
		Type          string   `json:"type"`
		ServerVersion string   `json:"server_version"`
		ClientID      string   `json:"client_id"`
		Features      []string `json:"features"`
	}
	if err := json.Unmarshal(b, &legacy); err != nil || legacy.Type != "hello" || legacy.ServerVersion != h.version || len(legacy.ClientID) != 12 || !slices.Equal(legacy.Features, features) {
		t.Fatalf("legacy hello decoding failed: %v", err)
	}
}

func TestPublicDisabledKeepsPlaintextAndLegacyWebSocket(t *testing.T) {
	h := newPublicTestHub(t)
	h.cfg.Public.CertFile, h.cfg.Public.KeyFile = "unused.crt", "unused.key"
	h.public.addresses = func() ([]localAddress, error) { return nil, nil }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := h.startPublic(ctx); err != nil {
		t.Fatal(err)
	}
	if port, fp := h.tlsPin(); port != 0 || fp != "" || h.public.server != nil || h.public.listener != nil {
		t.Fatal("TLS was enabled without configuration")
	}
	if _, err := os.Stat(filepath.Join(h.cfg.dir, "tls")); !os.IsNotExist(err) {
		t.Fatal("disabled TLS created identity files")
	}
	server := httptest.NewServer(h.routes())
	defer server.Close()
	resp, err := server.Client().Get(server.URL + "/api/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	var health map[string]any
	err = json.NewDecoder(resp.Body).Decode(&health)
	resp.Body.Close()
	if err != nil || health["ok"] != true || health["version"] != h.version || health["tls_port"] != float64(0) || health["fp"] != "" {
		t.Fatalf("legacy plaintext health changed: %v, %v", health, err)
	}
	wctx, wcancel := context.WithTimeout(ctx, 5*time.Second)
	defer wcancel()
	conn, _, err := websocket.Dial(wctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/api/v1/ws?token=test-token", &websocket.DialOptions{HTTPHeader: http.Header{"X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	_, data, err := conn.Read(wctx)
	if err != nil {
		t.Fatal(err)
	}
	var hello struct {
		Type             string     `json:"type"`
		Features         []string   `json:"features"`
		HubID            string     `json:"hub_id"`
		Endpoints        []Endpoint `json:"endpoints"`
		Port             int        `json:"tls_port"`
		Pin              string     `json:"fp"`
		ServerVersion    string     `json:"server_version"`
		MessageSendState int        `json:"message_send_state"`
	}
	if err := json.Unmarshal(data, &hello); err != nil || hello.Type != "hello" || hello.Port != 0 || hello.Pin != "" || hello.HubID != h.hubID() || hello.ServerVersion != h.version {
		t.Fatalf("legacy WebSocket hello: %s, %v", data, err)
	}
	if !slices.Contains(hello.Features, proto.FeatureMessageSendState) || hello.MessageSendState != proto.MessageSendStateVersion {
		t.Fatal("authenticated socket hello did not declare hub-owned receipts")
	}
	if hello.Endpoints == nil || len(hello.Endpoints) != 1 || hello.Endpoints[0].URL != h.cfg.PublicURL {
		t.Fatal("old public_url was not preserved as a single plaintext candidate")
	}
}
