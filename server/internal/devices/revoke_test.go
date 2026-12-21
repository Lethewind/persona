package devices

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

type revokeNoopHost struct {
	onCall func(ctx context.Context, method string, params, out any) error
}

func (h revokeNoopHost) Call(ctx context.Context, method string, params, out any) error {
	if h.onCall != nil {
		return h.onCall(ctx, method, params, out)
	}
	return nil
}
func (revokeNoopHost) Notify(string, any) error { return nil }

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if cond() {
			return
		}
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", msg)
		case <-tick.C:
		}
	}
}

func wsPair(t *testing.T) (serverSide, clientSide *websocket.Conn) {
	t.Helper()
	srvCh := make(chan *websocket.Conn, 1)
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		srvCh <- c
		<-done
	}))
	t.Cleanup(func() {
		close(done)
		srv.Close()
	})
	url := "ws" + strings.TrimPrefix(srv.URL, "http")
	clientSide, _, err := websocket.Dial(t.Context(), url, nil)
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	t.Cleanup(func() { _ = clientSide.CloseNow() })
	serverSide = <-srvCh
	t.Cleanup(func() { _ = serverSide.CloseNow() })
	return serverSide, clientSide
}

func TestRevokeMachineKillsActiveNodeConnAndNodeResumeV1Immediately(t *testing.T) {
	n := &residentNode{release: make(chan struct{}), slowSeen: make(chan struct{})}
	var dials atomic.Int32
	d := New(Options{
		Hub:  revokeNoopHost{},
		Logf: func(string, ...any) {},
		DialNode: func(machine string) func(context.Context) (net.Conn, error) {
			return func(ctx context.Context) (net.Conn, error) {
				dials.Add(1)
				return n.dial(ctx)
			}
		},
	})
	ctx, cancel := context.WithCancel(t.Context())
	runDone := make(chan error, 1)
	go func() { runDone <- d.Run(ctx) }()
	defer func() {
		cancel()
		<-runDone
	}()

	d.Configure(devicewire.Config{
		HubID:      "hub-1",
		HubVersion: "test",
		Machines:   []json.RawMessage{json.RawMessage(`{"id":"box","name":"Box","kind":"ssh"}`)},
	})

	waitUntil(t, 5*time.Second, func() bool {
		m := d.machineByID("box")
		return m != nil && m.nodeConnected(nil)
	}, "box connected with node_resume_v1")

	m := d.machineByID("box")
	m.mu.Lock()
	peer := m.peer
	m.mu.Unlock()
	if peer == nil || !peer.Resumable() {
		t.Fatalf("expected active resumable peer, got peer=%v resumable=%v", peer, peer != nil && peer.Resumable())
	}

	dialsBefore := dials.Load()
	start := time.Now()
	out, handled, err := d.Request(t.Context(), devicewire.MethodRevokeMachine, json.RawMessage(`{"machine_id":"box","reason":"compromised"}`))
	if err != nil || !handled {
		t.Fatalf("Request(RevokeMachine) = %+v handled=%v err=%v", out, handled, err)
	}
	reply, ok := out.(devicewire.RevokeMachineReply)
	if !ok || !reply.Disconnected {
		t.Fatalf("expected Disconnected=true, got %+v", out)
	}

	// Must abort 30s node_resume_v1 retry loop IMMEDIATELY and park as "revoked".
	waitUntil(t, 2*time.Second, func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return !m.online && m.peer == nil && m.parked == "revoked"
	}, "machine disconnected and parked as revoked")

	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("revocation took %s (node_resume_v1 retry loop was not killed immediately)", elapsed)
	}
	if why := d.parkReason(m); why != "revoked" {
		t.Fatalf("parkReason = %q, want \"revoked\"", why)
	}
	if dials.Load() != dialsBefore {
		t.Fatalf("node_resume_v1 dialed again after revocation: before=%d after=%d", dialsBefore, dials.Load())
	}

	// Unrevoke via config clears parkReason (still requires re-pair for link/service).
	d.Configure(devicewire.Config{
		HubID:      "hub-1",
		HubVersion: "test",
		Machines:   []json.RawMessage{json.RawMessage(`{"id":"box","name":"Box","kind":"ssh"}`)},
	})
	if why := d.parkReason(m); why != "" {
		t.Fatalf("parkReason after unrevoke = %q, want empty", why)
	}
}

func TestRevokeMachineByUIDRejectsNewMachineIDAtHandshake(t *testing.T) {
	const revokedUID = "hw-uid-compromised-99"
	d := New(Options{
		Hub:  revokeNoopHost{},
		Logf: func(string, ...any) {},
		DialNode: func(machine string) func(context.Context) (net.Conn, error) {
			return func(context.Context) (net.Conn, error) {
				a, b := net.Pipe()
				p := rpc.New("n", b)
				p.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
					if method == "node.info" {
						return proto.NodeInfo{
							Hostname:     "rogue-box",
							OS:           "linux",
							Arch:         "arm64",
							Version:      "test",
							MachineUID:   revokedUID,
							Protocol:     nodeproto.Version,
							ProtocolMin:  nodeproto.MinManagerVersion,
							Capabilities: nodeproto.Required,
						}, nil
					}
					return map[string]any{"ok": true}, nil
				}
				go func() {
					_ = p.Serve(context.Background(), b)
					_ = b.Close()
				}()
				return a, nil
			}
		},
	})
	ctx, cancel := context.WithCancel(t.Context())
	runDone := make(chan error, 1)
	go func() { runDone <- d.Run(ctx) }()
	defer func() {
		cancel()
		<-runDone
	}()

	// Different machine ID ("alias-box"), but UID is in RevokedNodeUIDs!
	d.Configure(devicewire.Config{
		HubID:           "hub-1",
		HubVersion:      "test",
		RevokedNodeUIDs: []devicewire.NodeUID{revokedUID},
		Machines:        []json.RawMessage{json.RawMessage(`{"id":"alias-box","name":"Alias","kind":"ssh"}`)},
	})

	waitUntil(t, 5*time.Second, func() bool {
		m := d.machineByID("alias-box")
		if m == nil {
			return false
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		return !m.online && m.parked == "revoked" && m.uid == revokedUID
	}, "alias-box rejected by UID at handshake and parked as revoked")
}

func TestManagerRejectsRevokedLinkLinkStreamAcceptNodeAndService(t *testing.T) {
	d := New(Options{Hub: revokeNoopHost{}, Logf: func(string, ...any) {}})
	d.Configure(devicewire.Config{
		HubID:           "hub-1",
		HubVersion:      "test",
		RevokedMachines: []wireids.MachineID{"rev-link", "rev-svc"},
		Machines: []json.RawMessage{
			json.RawMessage(`{"id":"rev-link","name":"RevLink","kind":"link"}`),
			json.RawMessage(`{"id":"rev-svc","name":"RevSvc","kind":"service","address":"127.0.0.1:9443"}`),
		},
	})

	// 1. acceptLink returns WS CloseRevoked (4002).
	srv1, cli1 := wsPair(t)
	go d.acceptLink(srv1, devicewire.Accept{Kind: devicewire.AcceptLink, MachineID: "rev-link", TokenID: "tok-1"})
	_, _, err := cli1.Read(t.Context())
	if code := websocket.CloseStatus(err); code != link.CloseRevoked {
		t.Fatalf("acceptLink close status = %v (err=%v), want %v", code, err, link.CloseRevoked)
	}

	// 2. acceptLinkStream returns WS CloseRevoked (4002).
	srv2, cli2 := wsPair(t)
	go d.acceptLinkStream(srv2, devicewire.Accept{Kind: devicewire.AcceptLinkStream, MachineID: "rev-link", TokenID: "tok-1", StreamID: "s1"})
	_, _, err = cli2.Read(t.Context())
	if code := websocket.CloseStatus(err); code != link.CloseRevoked {
		t.Fatalf("acceptLinkStream close status = %v (err=%v), want %v", code, err, link.CloseRevoked)
	}

	// 3. AcceptNode (serveNodeForCenter) returns WS CloseRevoked (4002).
	srv3, cli3 := wsPair(t)
	go d.serveNodeForCenter(srv3, "rev-link")
	_, _, err = cli3.Read(t.Context())
	if code := websocket.CloseStatus(err); code != link.CloseRevoked {
		t.Fatalf("serveNodeForCenter close status = %v (err=%v), want %v", code, err, link.CloseRevoked)
	}

	// 4. Service dial and PairConnector refuse revoked machine.
	mSvc := newMachine(d, MachineConfig{ID: "rev-svc", Kind: kindService, Address: "127.0.0.1:9443"})
	if _, err := mSvc.dialService(t.Context()); !errors.Is(err, errMachineRevoked) {
		t.Fatalf("dialService err = %v, want errMachineRevoked", err)
	}
	if _, _, err := d.PairConnector(t.Context(), devicewire.PairConnector{MachineID: "rev-svc", Link: "persona://connector?a=127.0.0.1:1&fp=abc&code=123"}); !errors.Is(err, errMachineRevoked) {
		t.Fatalf("PairConnector err = %v, want errMachineRevoked", err)
	}
}

func TestEventCredentialRevokedClosesActiveLink(t *testing.T) {
	d := New(Options{Hub: revokeNoopHost{}, Logf: func(string, ...any) {}})
	d.ctx = t.Context()
	d.Configure(devicewire.Config{
		HubID:      "hub-1",
		HubVersion: "test",
		Machines:   []json.RawMessage{json.RawMessage(`{"id":"mac-link","name":"Mac","kind":"link"}`)},
	})
	m := d.cfgMachine("mac-link")
	if m == nil {
		t.Fatal("expected mac-link machine")
	}

	srv, cli := wsPair(t)
	go d.acceptLink(srv, devicewire.Accept{Kind: devicewire.AcceptLink, MachineID: "mac-link", TokenID: "dev-link-99"})
	hello, _ := json.Marshal(link.Message{Type: "hello", Machine: "mac-link", Version: "test"})
	if err := cli.Write(t.Context(), websocket.MessageText, hello); err != nil {
		t.Fatalf("write hello: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool { return m.currentLink() != nil }, "mgrLink registered")

	// Emit bus.EventCredentialRevoked for dev-link-99 -> active mgrLink must close with CloseRevoked (4002).
	revRaw, err := json.Marshal(bus.DeviceCredential{ID: "dev-link-99"})
	if err != nil {
		t.Fatalf("marshal credential revoked event: %v", err)
	}
	if !d.Event(bus.EventCredentialRevoked, revRaw) {
		t.Fatal("expected EventCredentialRevoked handled")
	}
	var gotCode websocket.StatusCode
	for {
		_, _, err := cli.Read(t.Context())
		if err != nil {
			gotCode = websocket.CloseStatus(err)
			break
		}
	}
	if gotCode != link.CloseRevoked {
		t.Fatalf("mgrLink close status after EventCredentialRevoked = %v, want %v", gotCode, link.CloseRevoked)
	}
}

func TestRevokeMachineReturnsQuicklyWithBlackholedPipe(t *testing.T) {
	d := New(Options{Hub: revokeNoopHost{}, Logf: func(string, ...any) {}})
	d.ctx = t.Context()
	d.Configure(devicewire.Config{
		HubID:      "hub-1",
		HubVersion: "test",
		Machines:   []json.RawMessage{json.RawMessage(`{"id":"blackhole","name":"BH","kind":"ssh"}`)},
	})
	m := d.cfgMachine("blackhole")
	if m == nil {
		t.Fatal("expected blackhole machine")
	}

	unblock := make(chan struct{})
	t.Cleanup(func() { close(unblock) })
	pr, pw := net.Pipe()
	t.Cleanup(func() { _ = pr.Close(); _ = pw.Close() })
	cctx, ccancel := context.WithCancel(t.Context())
	t.Cleanup(ccancel)
	c := &nodeConn{ctx: cctx, peer: rpc.New("h", pw), cancel: ccancel}
	c.pipeNow.Store(&nodePipe{
		r: pr,
		w: pw,
		close: func() {
			<-unblock // simulates a blackholed socket/subprocess close hanging for 5–12s
		},
	})
	m.trackConn(c)

	start := time.Now()
	reply := d.RevokeMachine(devicewire.RevokeMachineRequest{MachineID: "blackhole", Reason: "blackhole"})
	elapsed := time.Since(start)
	if !reply.Disconnected {
		t.Fatalf("expected Disconnected=true, got %+v", reply)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("RevokeMachine blocked on blackholed pipe.close for %v (want < 500ms)", elapsed)
	}
	if !c.revoked.Load() {
		t.Fatal("expected nodeConn flagged revoked immediately")
	}
}

func TestServiceCredentialInvalidatedOnRevokeAndHubHello(t *testing.T) {
	var fetches atomic.Int32
	host := revokeNoopHost{
		onCall: func(_ context.Context, method string, _ any, out any) error {
			if method == devicewire.ConnectorCredMethod.Name {
				n := fetches.Add(1)
				if dst, ok := out.(*devicewire.ConnectorCred); ok {
					dst.MachineID = "svc-1"
					dst.FP = "fp-1"
					if n == 1 {
						dst.Token = "tok-old"
					} else {
						dst.Token = "" // revoked on hub while manager was disconnected
					}
				}
			}
			return nil
		},
	}
	d := New(Options{Hub: host, Logf: func(string, ...any) {}})
	d.ctx = t.Context()
	d.Configure(devicewire.Config{
		HubID:      "hub-1",
		HubVersion: "test",
		Machines:   []json.RawMessage{json.RawMessage(`{"id":"svc-1","name":"Svc","kind":"service","address":"127.0.0.1:9443"}`)},
	})
	m := d.cfgMachine("svc-1")
	if m == nil {
		t.Fatal("expected svc-1")
	}
	// Populate cached service credential.
	cred, gen1, err := m.connectorCred(t.Context())
	if err != nil || cred == nil || cred.token != "tok-old" {
		t.Fatalf("initial connectorCred = %+v err=%v", cred, err)
	}

	// Revoke must clear cached credential, advance pairGen, and refuse connectorCred().
	d.RevokeMachine(devicewire.RevokeMachineRequest{MachineID: "svc-1", Reason: "stolen"})
	m.mu.Lock()
	gen2, cached := m.svc.pairGen, m.svc.cred
	m.mu.Unlock()
	if cached != nil || gen2 <= gen1 {
		t.Fatalf("expected svc.cred=nil and pairGen bumped: cred=%v gen1=%d gen2=%d", cached, gen1, gen2)
	}
	if _, _, err := m.connectorCred(t.Context()); !errors.Is(err, errMachineRevoked) {
		t.Fatalf("connectorCred while revoked = %v, want errMachineRevoked", err)
	}

	// Simulate manager re-populating a cached cred before disconnect, then receiving fresh Hub Hello
	// (after revoke+unrevoke happened while offline): Hello must drop cached svc.cred so old token cannot be reused!
	d.applyRevokedConfig(nil, nil)
	m.mu.Lock()
	m.svc.cred = &connectorCred{fp: "fp-1", token: "tok-stale"}
	m.mu.Unlock()

	helloRaw, _ := json.Marshal(struct {
		Devices devicewire.Config `json:"devices"`
	}{
		Devices: devicewire.Config{
			HubID:      "hub-1",
			HubVersion: "test",
			Machines:   []json.RawMessage{json.RawMessage(`{"id":"svc-1","name":"Svc","kind":"service","address":"127.0.0.1:9443"}`)},
		},
	})
	d.Hello(helloRaw)
	if _, _, err := m.connectorCred(t.Context()); err == nil {
		t.Fatal("expected stale service credential invalidated on Hello and re-fetch refused when hub has empty token")
	}
	if fetches.Load() < 2 {
		t.Fatalf("expected fresh ConnectorCredMethod fetch after Hello, fetches=%d", fetches.Load())
	}
}

func TestRevokedUIDUnderNewAliasKillsLinkAndReportsAliasToHub(t *testing.T) {
	reported := make(chan devicewire.RevokeAliasRequest, 1)
	host := revokeNoopHost{
		onCall: func(_ context.Context, method string, params, _ any) error {
			if method == devicewire.MethodRevokeAlias {
				if req, ok := params.(devicewire.RevokeAliasRequest); ok {
					select {
					case reported <- req:
					default:
					}
				}
			}
			return nil
		},
	}
	allowDial := make(chan struct{})
	d := New(Options{
		Hub:  host,
		Logf: func(string, ...any) {},
		DialNode: func(string) func(context.Context) (net.Conn, error) {
			return func(ctx context.Context) (net.Conn, error) {
				select {
				case <-allowDial:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				a, b := net.Pipe()
				go func() {
					p := rpc.New("n", b)
					p.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
						if method == "node.info" {
							return proto.NodeInfo{MachineUID: "uid-compromised", Version: "test"}, nil
						}
						return map[string]any{}, nil
					}
					_ = p.Serve(ctx, b)
					_ = b.Close()
				}()
				return a, nil
			}
		},
	})
	d.ctx = t.Context()
	d.Configure(devicewire.Config{
		HubID:           "hub-1",
		HubVersion:      "test",
		Machines:        []json.RawMessage{json.RawMessage(`{"id":"alias-box","name":"Alias","kind":"link"}`)},
		RevokedNodeUIDs: []devicewire.NodeUID{"uid-compromised"},
	})
	m := d.cfgMachine("alias-box")
	if m == nil {
		t.Fatal("expected alias-box")
	}
	// Attach an open Persona Link WS on alias-box BEFORE node.info reveals its revoked UID.
	srv, cli := wsPair(t)
	linkDone := make(chan struct{})
	go func() {
		defer close(linkDone)
		d.acceptLink(srv, devicewire.Accept{Kind: devicewire.AcceptLink, MachineID: "alias-box", TokenID: "tok-alias"})
	}()
	t.Cleanup(func() {
		_ = cli.CloseNow()
		_ = srv.CloseNow()
		<-linkDone
	})
	hello, _ := json.Marshal(link.Message{Type: "hello", Machine: "alias-box", Version: "test"})
	if err := cli.Write(t.Context(), websocket.MessageText, hello); err != nil {
		t.Fatalf("write hello: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool { return m.currentLink() != nil }, "alias mgrLink registered")

	// Unblock DialNode: the machine's live connect loop completes node.info, detects the revoked UID,
	// immediately closes alias-box's Persona Link WS with CloseRevoked (4002), reports RevokeAliasMethod
	// to Hub, and parks the machine with parkReason "revoked".
	close(allowDial)
	// Persona Link WS must close with CloseRevoked (4002).
	var gotCode websocket.StatusCode
	for {
		_, _, err := cli.Read(t.Context())
		if err != nil {
			gotCode = websocket.CloseStatus(err)
			break
		}
	}
	if gotCode != link.CloseRevoked {
		t.Fatalf("alias mgrLink close status = %v, want %v", gotCode, link.CloseRevoked)
	}
	// Hub must receive RevokeAliasMethod for alias-box + uid-compromised.
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case req := <-reported:
		if req.MachineID != "alias-box" || req.MachineUID != "uid-compromised" {
			t.Fatalf("unexpected RevokeAliasRequest: %+v", req)
		}
	case <-timer.C:
		t.Fatal("timed out waiting for RevokeAliasMethod call to Hub")
	}
	waitUntil(t, 2*time.Second, func() bool { return d.parkReason(m) == "revoked" }, "alias-box parked as revoked")
}
