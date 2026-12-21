package hub

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestComponentDeclarations(t *testing.T) {
	h := newTestHub(t)
	mux := h.routes()
	ctx := context.Background()
	peer := &busConn{ident: db.BusIdentity{ID: "reports-peer", Role: bus.RoleComponent}, helloed: make(chan struct{})}
	other := &busConn{ident: db.BusIdentity{ID: "other-peer", Role: bus.RoleComponent}, helloed: make(chan struct{})}
	hello := func(c *busConn, info componentInfo) error {
		t.Helper()
		raw, err := json.Marshal(info)
		requireNoError(t, err)
		_, err = h.busRequest(ctx, c, busHello, raw)
		return err
	}
	for _, route := range readList(t, "hub_routes_allowed.txt") {
		_, path, ok := strings.Cut(route, "/api/v1/")
		if !ok {
			continue
		}
		prefix, _, _ := strings.Cut(path, "/")
		if prefix != "" && !h.componentPrefixReserved(prefix) {
			t.Errorf("Hub route %q leaves prefix %q open to components", route, prefix)
		}
	}
	const prefix = "reports"
	h.keepExtReport(assistantwire.AssistantID, &extwire.Report{APIs: []extwire.APIPrefix{{Prefix: "extension-reports"}}})
	for _, bad := range [][]string{{"health"}, {"bus"}, {"machines"}, {"components"}, {"extension-reports"}, {"../auth"}, {prefix, prefix}} {
		requireEqual(t, rpcCode(hello(peer, componentInfo{ID: extwire.ComponentID(peer.ident.ID), Prefixes: bad})), bus.CodeInvalidParams, "refused component prefix")
	}
	info := componentInfo{ID: extwire.ComponentID(peer.ident.ID), Prefixes: []string{prefix}, WSEvents: []string{"reports.updated", "notify"}}
	requireNoError(t, hello(peer, info))
	requireEqual(t, h.componentOwner(prefix), peer.ident.ID, "accepted prefix owner")
	requireEqual(t, rpcCode(hello(other, componentInfo{ID: extwire.ComponentID(other.ident.ID), Prefixes: []string{"unclaimed", prefix}})), bus.CodeInvalidParams, "prefix collision")
	requireEqual(t, h.componentOwner("unclaimed"), "", "rejected hello was atomic")
	requireEqual(t, h.managerMaySend(peer.ident.ID, "reports.updated"), true, "declared event")
	requireEqual(t, h.managerMaySend(peer.ident.ID, "notify"), false, "Hub event")
	requireEqual(t, h.managerMaySend(peer.ident.ID, "inbox"), false, "undeclared manager event")
	code, _ := call(t, mux, http.MethodGet, "/api/v1/components", "", "")
	requireEqual(t, code, http.StatusUnauthorized, "registry without credentials")
	code, body := call(t, mux, http.MethodGet, "/api/v1/components", h.cfg.Token, "")
	requireEqual(t, code, http.StatusOK, "authenticated registry")
	requireEqual(t, len(body["components"].([]any)), 1, "online components")
	h.busEnded(peer)
	requireEqual(t, rpcCode(hello(other, componentInfo{ID: extwire.ComponentID(other.ident.ID), Prefixes: []string{prefix}})), bus.CodeInvalidParams, "sticky claim blocks takeover after disconnect")
	h.releaseComponentPrefixes(peer.ident.ID)
	requireNoError(t, hello(other, componentInfo{ID: extwire.ComponentID(other.ident.ID), Prefixes: []string{prefix}}))
	requireEqual(t, h.componentOwner(prefix), other.ident.ID, "claim released on revoke")
}

func TestComponentBus(t *testing.T) {
	h := newTestHub(t)
	idents := &memIdents{}
	h.bus.idents = idents
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	seed := func(id string) string {
		t.Helper()
		tok := busTokenPrefix + "test-" + id
		requireNoError(t, idents.SaveBusIdentity(ctx, db.BusIdentity{ID: id, Role: bus.RoleComponent, Name: id}, hashToken(tok)))
		return tok
	}
	const id, prefix = "reports-peer", "reports"
	const event = "reports.updated"
	const route = "/api/v1/" + prefix
	const origin = "http://hub.example"
	tok := seed(id)
	mux := h.routes()
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = "127.0.0.1:12345"
		mux.ServeHTTP(w, r)
	})}
	transport := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		go func() { _ = srv.Serve(newOneConnListener(server)) }()
		return client, nil
	}}
	defer srv.Close()
	defer transport.CloseIdleConnections()
	httpClient := &http.Client{Transport: transport}
	streams := newRelayStreams()
	x := &relayingExt{serve: streams, dial: func(ctx context.Context, query string) (*websocket.Conn, error) {
		return bus.DialAt(ctx, origin, tok, httpClient, devicewire.RelayPath, query)
	}}
	conn, err := bus.Dial(ctx, origin, tok, httpClient)
	requireNoError(t, err)
	defer conn.CloseNow()
	lineConn := bus.NewConn(ctx, conn)
	peer := &rawBus{ws: conn, peer: rpc.New("s", lineConn)}
	peer.peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if method == extwire.MethodAccept {
			res, _, err := x.Request(ctx, method, params)
			return res, err
		}
		return echoService(ctx, method, params)
	}
	go func() { _ = peer.peer.Serve(ctx, lineConn) }()
	requireEqual(t, rpcCode(peer.call("test.echo", nil, nil)), bus.CodeStaleConnection, "component RPC before hello")
	info := componentInfo{ID: id, Prefixes: []string{prefix}, WSEvents: []string{event, "notify"}, Capabilities: []string{"export"},
		UIEntries: []extwire.ComponentUIEntry{{ID: "reports", Title: "Reports", Path: "/reports", Icon: "chart", Order: 5}}}
	var hello map[string]any
	requireNoError(t, peer.call(busHello, info, &hello))
	requireEqual(t, hello["role"], bus.RoleComponent, "hello role")
	requireEqual(t, len(hello), 3, "component hello fields")
	requireEqual(t, rpcCode(peer.call("test.echo", nil, nil)), bus.CodeUnknownMethod, "manager RPC from component")
	requireNoError(t, peer.call("ping", nil, nil))
	requireEqual(t, h.knownManager(ctx, id), false, "component in manager roster")
	requireEqual(t, len(h.busManagers(ctx)), 0, "component in bus manager list")
	checkRegistry := func(want ...componentInfo) {
		t.Helper()
		code, body := call(t, mux, http.MethodGet, "/api/v1/components", h.cfg.Token, "")
		requireEqual(t, code, http.StatusOK, "authenticated discovery")
		gotJSON, err := json.Marshal(body["components"])
		requireNoError(t, err)
		var got []componentInfo
		requireNoError(t, json.Unmarshal(gotJSON, &got))
		if got == nil || len(got) != len(want) {
			t.Fatalf("online registry: got %+v, want %+v", got, want)
		}
		for i := range want {
			if !reflect.DeepEqual(got[i], want[i]) {
				t.Errorf("component metadata: got %+v, want %+v", got[i], want[i])
			}
		}
	}
	checkRegistry(info)
	code, _ := call(t, mux, http.MethodGet, route+"/echo", "", "")
	requireEqual(t, code, http.StatusUnauthorized, "unauthenticated relay")
	code, who := call(t, mux, http.MethodGet, route+"/echo", h.cfg.Token, "")
	requireEqual(t, code, http.StatusOK, "HTTP relay")
	requireEqual(t, who[extwire.HeaderRole], roleFull, "authenticated caller on relay")

	headers := http.Header{"Authorization": {"Bearer " + h.cfg.Token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+route+"/events", nil)
	requireNoError(t, err)
	req.Header = headers.Clone()
	res, err := httpClient.Do(req)
	requireNoError(t, err)
	defer res.Body.Close()
	requireEqual(t, res.Header.Get("Content-Type"), "text/event-stream", "SSE relay content type")
	line, err := bufio.NewReader(res.Body).ReadString('\n')
	requireNoError(t, err)
	requireEqual(t, line, "data: 0\n", "SSE frame before end of stream")
	close(streams.more)

	socket, _, err := websocket.Dial(ctx, "ws://hub.example"+route+"/ws", &websocket.DialOptions{HTTPHeader: headers, HTTPClient: httpClient})
	requireNoError(t, err)
	defer socket.CloseNow()
	_, _, err = socket.Read(ctx) // caller frame
	requireNoError(t, err)
	requireNoError(t, socket.Write(ctx, websocket.MessageText, []byte("echo")))
	_, echoed, err := socket.Read(ctx)
	requireNoError(t, err)
	requireEqual(t, string(echoed), "echo", "WebSocket relay")

	c := &client{role: roleFull, out: make(chan []byte, 8)}
	addTestClient(h, c)
	defer removeTestClient(h, c)
	for _, typ := range []string{"notify", "inbox", "undeclared", event} {
		requireNoError(t, peer.peer.Notify(assistantwire.EventBroadcast, map[string]any{"message": map[string]string{"type": typ}}))
	}
	var message map[string]any
	requireNoError(t, json.Unmarshal(receiveWithin(t, c.out, 3*time.Second, "no component event"), &message))
	requireEqual(t, message["type"], event, "only the declared and unreserved event was delivered")
	requireEqual(t, message[ManagerQuery], id, "component event sender")

	requireNoError(t, socket.CloseNow())
	requireNoError(t, peer.ws.CloseNow())
	eventually(t, 3*time.Second, "component left the roster", func() bool { return h.busConnOf(id) == nil })
	checkRegistry()
	code, _ = call(t, mux, http.MethodGet, route+"/echo", h.cfg.Token, "")
	requireEqual(t, code, http.StatusNotFound, "disconnected component route")

	// A different component identity cannot hijack a prefix after the original owner disconnects.
	otherID := "other-component"
	otherConn := &busConn{ident: db.BusIdentity{ID: otherID, Role: bus.RoleComponent}, helloed: make(chan struct{})}
	otherHello, err := json.Marshal(componentInfo{ID: extwire.ComponentID(otherID), Prefixes: []string{prefix}})
	requireNoError(t, err)
	if _, err := h.componentHello(ctx, otherConn, otherHello); err == nil {
		t.Fatal("other component hijacked prefix after owner disconnected")
	}
}

func TestComponentSecurityGuards(t *testing.T) {
	h := newTestHub(t)
	ctx := context.Background()
	id := "sec-comp"
	c := &busConn{ident: db.BusIdentity{ID: id, Role: bus.RoleComponent}, helloed: make(chan struct{})}
	rawHello, err := json.Marshal(componentInfo{
		ID:       extwire.ComponentID(id),
		Prefixes: []string{"sec-probe"},
		WSEvents: []string{"navigation", "inbox", "notify", "cap.sec.ok"},
	})
	requireNoError(t, err)
	_, err = h.componentHello(ctx, c, rawHello)
	requireNoError(t, err)

	// Built-in manager and hub events must never be broadcast by a component even if declared.
	for _, blocked := range []string{"navigation", "inbox", "notify"} {
		if h.componentMaySend(c, blocked) {
			t.Fatalf("componentMaySend unexpectedly allowed reserved event %q", blocked)
		}
	}
	if !h.componentMaySend(c, "cap.sec.ok") {
		t.Fatal("componentMaySend rejected custom declared event")
	}

	// OAuth loopback callback dispatcher must exclude component peers.
	for _, cand := range h.loopbackCallbackManagers(ctx) {
		if cand.ident.ID == id || cand.ident.Role != bus.RoleManager {
			t.Fatalf("loopbackCallbackManagers included non-manager peer %q (%s)", cand.ident.ID, cand.ident.Role)
		}
	}

	// Component HTTP responses must strip Set-Cookie/Location and sandbox active content.
	res := &http.Response{
		StatusCode: http.StatusFound,
		Header: http.Header{
			"Set-Cookie":   {"persona_web_shell=evil"},
			"Location":     {"https://evil.example/"},
			"Content-Type": {"text/html; charset=utf-8"},
		},
	}
	sanitizeComponentResponse(res)
	requireEqual(t, res.Header.Get("Set-Cookie"), "", "Set-Cookie stripped")
	requireEqual(t, res.Header.Get("Location"), "", "redirect Location stripped")
	requireEqual(t, res.Header.Get("Content-Disposition"), "attachment", "HTML forced attachment")
	requireEqual(t, res.Header.Get("X-Content-Type-Options"), "nosniff", "nosniff set")
	if !strings.Contains(res.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("missing sandbox CSP: %q", res.Header.Get("Content-Security-Policy"))
	}
}
