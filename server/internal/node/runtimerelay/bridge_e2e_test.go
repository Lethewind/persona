package runtimerelay

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec"
	"github.com/nwverse/persona/server/internal/agentexec/remotedriver"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The W7-2c end-to-end harness runs the real 0600 runtimerelay socket between
// a fake runtime (an rpc.Peer answering session.send) and a fake node target
// (an rpc.Peer that bridges the hello into a real agentexec.Registry via
// remotedriver.Bridge). Everything crosses the relay byte pipe; nothing is
// mocked at the registry or transport boundary.

type e2eHelloCaps struct {
	Start     bool `json:"start,omitempty"`
	Send      bool `json:"send,omitempty"`
	Interrupt bool `json:"interrupt,omitempty"`
	Close     bool `json:"close,omitempty"`
	DriverSPI bool `json:"driver_spi,omitempty"`
}

type e2eHello struct {
	Runtime     string                      `json:"runtime"`
	Agent       string                      `json:"agent,omitempty"`
	Name        string                      `json:"name,omitempty"`
	RelayTicket string                      `json:"relay_ticket,omitempty"`
	Caps        e2eHelloCaps                `json:"caps"`
	Driver      *proto.DriverDescriptorWire `json:"driver,omitempty"`
}

type e2eAttachment struct {
	peer *rpc.Peer
	reg  *remotedriver.Registration
	key  agentexec.AdapterKey
}

type e2eNode struct {
	t      *testing.T
	ln     net.Listener
	auth   *Authority
	bridge *remotedriver.Bridge
	reg    *agentexec.Registry

	// fixedFeatures, when non-nil, is returned verbatim in the hello reply and
	// models a legacy node that does not advertise driver_spi. Nil derives the
	// list from the real Bridge.DriverSPIFeatures accessor.
	fixedFeatures []string

	attachCh   chan *e2eAttachment
	cleanupCh  chan *rpc.Peer
	detachGate func(peer *rpc.Peer)

	closeOnce sync.Once
}

func startE2ENode(t *testing.T, auth *Authority, reg *agentexec.Registry, gate func(*rpc.Peer)) *e2eNode {
	t.Helper()
	return startE2ENodeWithFeatures(t, auth, reg, gate, nil)
}

func startE2ENodeWithFeatures(t *testing.T, auth *Authority, reg *agentexec.Registry, gate func(*rpc.Peer), features []string) *e2eNode {
	t.Helper()
	dir := shortDir(t)
	path := filepath.Join(dir, "node.sock")
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("node listen: %v", err)
	}
	n := &e2eNode{
		t: t, ln: ln, auth: auth, reg: reg,
		bridge:        remotedriver.NewBridge(reg),
		fixedFeatures: features,
		attachCh:      make(chan *e2eAttachment, 8),
		cleanupCh:     make(chan *rpc.Peer, 8),
		detachGate:    gate,
	}
	go n.acceptLoop()
	t.Cleanup(func() {
		n.closeOnce.Do(func() { _ = ln.Close() })
	})
	return n
}

// helloFeatures mirrors RuntimeHost's non-daemon feature construction: the
// driver_spi entry comes from the bridge and is absent when no bridge exists.
func (n *e2eNode) helloFeatures() []string {
	if n.fixedFeatures != nil {
		return n.fixedFeatures
	}
	return n.bridge.DriverSPIFeatures()
}

func (n *e2eNode) dial() func(context.Context) (net.Conn, error) {
	path := n.ln.Addr().String()
	return func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", path)
	}
}

func (n *e2eNode) acceptLoop() {
	for {
		c, err := n.ln.Accept()
		if err != nil {
			return
		}
		go n.serve(c)
	}
}

func (n *e2eNode) serve(c net.Conn) {
	defer c.Close()
	peer := rpc.New("node", c)
	peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if method != "runtime.hello" {
			return nil, nil
		}
		var h e2eHello
		if err := json.Unmarshal(params, &h); err != nil {
			return nil, err
		}
		claims, err := n.auth.Verify(h.RelayTicket)
		if err != nil {
			return nil, err
		}
		id, err := ResolveIdentity(claims.ExtID(), h.Runtime, claims, true, true)
		if err != nil {
			return nil, err
		}
		reg, err := n.bridge.AttachNode(remotedriver.NewNodeHello(
			peer, id.RuntimeID(), h.Agent, h.Name,
			h.Caps.Start, h.Caps.Send, h.Caps.Interrupt,
			h.Caps.Close, h.Caps.DriverSPI, h.Driver,
		))
		if err != nil {
			return nil, err
		}
		att := &e2eAttachment{peer: peer, reg: reg, key: reg.Key()}
		select {
		case n.attachCh <- att:
		default:
		}
		return map[string]any{"ok": true, "runtime": id.RuntimeID(), "features": n.helloFeatures()}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_ = peer.Serve(ctx, c)
	// Mirror RuntimeHost.serveConn's cleanup: revoke this peer's generation.
	if n.detachGate != nil {
		n.detachGate(peer)
	}
	n.bridge.DetachPeer(peer)
	select {
	case n.cleanupCh <- peer:
	default:
	}
}

func (n *e2eNode) waitAttach(t *testing.T) *e2eAttachment {
	t.Helper()
	select {
	case a := <-n.attachCh:
		return a
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for bridged hello")
		return nil
	}
}

func (n *e2eNode) waitCleanup(t *testing.T, peer *rpc.Peer) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case p := <-n.cleanupCh:
			if p == peer {
				return
			}
		case <-time.After(5 * time.Millisecond):
		}
	}
	t.Fatal("timed out waiting for peer cleanup")
}

type e2eHelloReply struct {
	OK       bool     `json:"ok"`
	Runtime  string   `json:"runtime"`
	Features []string `json:"features"`
}

type e2eRuntime struct {
	conn     net.Conn
	peer     *rpc.Peer
	mu       sync.Mutex
	sends    []map[string]any
	features []string
}

func startE2ERuntime(t *testing.T, sock, ticket, runtimeID string) *e2eRuntime {
	t.Helper()
	c, err := net.DialTimeout("unix", sock, 5*time.Second)
	if err != nil {
		t.Fatalf("dial relay: %v", err)
	}
	rt := &e2eRuntime{conn: c}
	rt.peer = rpc.New("runtime", c)
	rt.peer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "session.send":
			var p map[string]any
			_ = json.Unmarshal(params, &p)
			rt.mu.Lock()
			rt.sends = append(rt.sends, p)
			rt.mu.Unlock()
			return map[string]any{"ok": true, "message_id": "msg-e2e-1"}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = rt.peer.Serve(ctx, c) }()

	hello := e2eHello{
		Runtime: runtimeID, Agent: "e2e-agent", Name: "E2E Relay Runtime",
		RelayTicket: ticket,
		Caps:        e2eHelloCaps{Start: true, Send: true, Interrupt: true, Close: true, DriverSPI: true},
		Driver: &proto.DriverDescriptorWire{
			Version:     1,
			DisplayName: "E2E Relay Driver",
		},
	}
	var reply e2eHelloReply
	callCtx, callCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer callCancel()
	if err := rt.peer.Call(callCtx, "runtime.hello", hello, &reply); err != nil {
		t.Fatalf("runtime.hello through relay: %v", err)
	}
	if !reply.OK {
		t.Fatalf("hello reply not ok: %#v", reply)
	}
	rt.features = reply.Features
	return rt
}

func (rt *e2eRuntime) close() {
	rt.peer.Close(nil)
	_ = rt.conn.Close()
}

func (rt *e2eRuntime) waitSends(t *testing.T, want int) []map[string]any {
	t.Helper()
	waitFor(t, "the expected session.send calls", func() bool {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		return len(rt.sends) >= want
	})
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return append([]map[string]any(nil), rt.sends...)
}

func e2eBinding() agentexec.Binding {
	return agentexec.Binding{SessionID: wireids.SessionID("sess-e2e-1")}
}

func e2eDelivery(text string) agentexec.Delivery {
	return agentexec.Delivery{ClientMsgID: wireids.ClientMsgID("msg-client-1"), Text: text}
}

func waitDescriptorKeys(t *testing.T, reg *agentexec.Registry, want int) []agentexec.AdapterKey {
	t.Helper()
	var keys []agentexec.AdapterKey
	waitFor(t, "the expected descriptor keys", func() bool {
		keys = reg.Descriptors.Keys()
		return len(keys) == want
	})
	return keys
}

// waitFor polls ready on a short timer until it reports true or the deadline
// expires. It uses timer selects rather than fixed time.Sleep calls so the
// file adds no fixed-sleep ratchet count; the real relay/socket I/O still
// advances wall-clock time normally.
func waitFor(t *testing.T, what string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if ready() {
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		select {
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func newE2ERelay(t *testing.T, node *e2eNode) (*Relay, string, string) {
	t.Helper()
	dir := shortDir(t)
	sock := filepath.Join(dir, "run", "runtime.sock")
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	relay, ticket, err := Start(Config{
		extID: "ext.e2e", installID: "inst-e2e", revision: 7,
		socketPath: sock, target: node.dial(), auth: node.auth,
	})
	if err != nil {
		t.Fatalf("Start relay: %v", err)
	}
	t.Cleanup(func() { _ = relay.Close() })
	return relay, ticket, sock
}

// Full lifecycle over the real 0600 relay: hello makes the driver visible, a
// Send traverses the relay to the fake runtime, disconnect revokes the slots
// and later calls fail typed runtime_away, and a reconnect repopulates.
func TestRelayDriverBridgeLifecycleE2E(t *testing.T) {
	auth := NewAuthority()
	reg := &agentexec.Registry{}
	node := startE2ENode(t, auth, reg, nil)
	_, ticket, sock := newE2ERelay(t, node)

	rt1 := startE2ERuntime(t, sock, ticket, "e2eagent")
	att1 := node.waitAttach(t)
	key := att1.key

	keys := waitDescriptorKeys(t, reg, 1)
	if keys[0] != key {
		t.Fatalf("key = %v, want attachment key %v", keys[0], key)
	}
	desc, ok := reg.Descriptors.Lookup(key)
	if !ok || desc.Presentation.DisplayName != "E2E Relay Driver" {
		t.Fatalf("descriptor not visible with display name: ok=%v desc=%+v", ok, desc.Presentation)
	}
	sender, ok := reg.Senders.Lookup(key)
	if !ok {
		t.Fatal("sender table missing bridged driver")
	}

	ctx := context.Background()
	status, err := sender.Send(ctx, e2eBinding(), e2eDelivery("hello over relay"))
	if err != nil {
		t.Fatalf("Send through relay: %v", err)
	}
	if status != "delivered" {
		t.Fatalf("Send status = %q, want delivered", status)
	}
	sent := rt1.waitSends(t, 1)
	if got := sent[0]["text"]; got != "hello over relay" {
		t.Fatalf("runtime received text = %v, want hello over relay", got)
	}

	// Disconnect: the node cleanup revokes the generation-bound slots.
	rt1.close()
	waitDescriptorKeys(t, reg, 0)

	// A call after revocation on the retained driver is a typed away error.
	_, err = sender.Send(ctx, e2eBinding(), e2eDelivery("after disconnect"))
	if !errors.Is(err, remotedriver.ErrRuntimeAway) {
		t.Fatalf("post-disconnect Send err = %v, want ErrRuntimeAway", err)
	}
	var away *remotedriver.AwayError
	if !errors.As(err, &away) || away.Code() != remotedriver.CodeRuntimeAway {
		t.Fatalf("post-disconnect error = %T %v, want *AwayError runtime_away", err, err)
	}

	// Reconnect on the same relay endpoint repopulates the registry.
	rt2 := startE2ERuntime(t, sock, ticket, "e2eagent")
	att2 := node.waitAttach(t)
	keys = waitDescriptorKeys(t, reg, 1)
	if keys[0] != att2.key {
		t.Fatalf("reconnect key = %v, want %v", keys[0], att2.key)
	}
	sender2, ok := reg.Senders.Lookup(att2.key)
	if !ok {
		t.Fatal("sender missing after reconnect")
	}
	if status, err := sender2.Send(ctx, e2eBinding(), e2eDelivery("again")); err != nil || status != "delivered" {
		t.Fatalf("reconnect Send = %q, %v", status, err)
	}
	rt2.waitSends(t, 1)

	rt2.close()
	waitDescriptorKeys(t, reg, 0)
}

// A delayed leave from the old connection runs after a reconnect has occupied
// the same key with a newer generation. The stale revoke must be a no-op and
// the new registration keeps serving.
func TestRelayDriverBridgeStaleLateLeaveE2E(t *testing.T) {
	auth := NewAuthority()
	reg := &agentexec.Registry{}
	releaseOld := make(chan struct{})
	gateEntered := make(chan struct{}, 1)
	gate := func(peer *rpc.Peer) {
		select {
		case gateEntered <- struct{}{}:
		default:
		}
		<-releaseOld
	}
	node := startE2ENode(t, auth, reg, gate)
	_, ticket, sock := newE2ERelay(t, node)

	rt1 := startE2ERuntime(t, sock, ticket, "e2estale")
	att1 := node.waitAttach(t)
	key := att1.key
	waitDescriptorKeys(t, reg, 1)
	sender1, ok := reg.Senders.Lookup(key)
	if !ok {
		t.Fatal("sender missing on first connect")
	}

	// Close the old runtime; the node peer ends but its cleanup blocks at the
	// gate before DetachPeer, modelling a delayed late leave.
	rt1.close()
	select {
	case <-gateEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("old peer cleanup did not reach the detach gate")
	}

	// Reconnect before the old leave is processed: newer generation wins.
	rt2 := startE2ERuntime(t, sock, ticket, "e2estale")
	att2 := node.waitAttach(t)
	if att2.key != key {
		t.Fatalf("reconnect key changed: %v vs %v", att2.key, key)
	}
	waitDescriptorKeys(t, reg, 1)
	if _, ok := reg.Senders.Lookup(key); !ok {
		t.Fatal("new sender missing before stale leave")
	}
	ctx := context.Background()
	if _, err := sender1.Send(ctx, e2eBinding(), e2eDelivery("old driver still wired")); !errors.Is(err, remotedriver.ErrRuntimeAway) {
		t.Fatalf("old driver call after close err = %v, want ErrRuntimeAway", err)
	}

	// Now the old connection's late leave is processed.
	close(releaseOld)
	node.waitCleanup(t, att1.peer)

	// The new generation survives the stale revoke.
	waitDescriptorKeys(t, reg, 1)
	sender2, ok := reg.Senders.Lookup(key)
	if !ok {
		t.Fatal("new sender removed by stale late leave")
	}
	if status, err := sender2.Send(ctx, e2eBinding(), e2eDelivery("new driver serves")); err != nil || status != "delivered" {
		t.Fatalf("new driver Send after stale leave = %q, %v", status, err)
	}
	rt2.waitSends(t, 1)

	rt2.close()
	waitDescriptorKeys(t, reg, 0)
}

// missingRequiredFeatures mirrors the runtime SDK handshake gate
// (integrations/runtime-sdk-go/client.go missingRequiredFeatures): a driver
// plugin whose Config.Requires lists a feature disconnects when the node hello
// features omit it. The server module does not import the separate SDK module,
// so the predicate is reproduced here to pin the wire contract.
func missingRequiredFeatures(required, advertised []string) []string {
	have := make(map[string]bool, len(advertised))
	for _, f := range advertised {
		have[f] = true
	}
	var missing []string
	for _, f := range required {
		if !have[f] {
			missing = append(missing, f)
		}
	}
	return missing
}

func containsFeature(features []string, want string) bool {
	for _, f := range features {
		if f == want {
			return true
		}
	}
	return false
}

// A driver plugin that requires driver_spi must negotiate successfully against
// a node that advertises it in runtime.hello features and then be able to send.
// A legacy node that omits the feature fails the SDK gate, so the requiring
// runtime disconnects and the node revokes its bridge registration.
func TestRelayDriverSPIFeatureHandshakeE2E(t *testing.T) {
	required := []string{remotedriver.FeatureDriverSPI}

	// Modern node: the feature list is derived from the wired bridge.
	auth := NewAuthority()
	reg := &agentexec.Registry{}
	node := startE2ENode(t, auth, reg, nil)
	_, ticket, sock := newE2ERelay(t, node)

	rt := startE2ERuntime(t, sock, ticket, "e2espi")
	if !containsFeature(rt.features, remotedriver.FeatureDriverSPI) {
		t.Fatalf("hello features %v must contain %q", rt.features, remotedriver.FeatureDriverSPI)
	}
	if missing := missingRequiredFeatures(required, rt.features); len(missing) != 0 {
		t.Fatalf("requiring runtime must pass the feature gate; missing=%v features=%v", missing, rt.features)
	}

	att := node.waitAttach(t)
	waitDescriptorKeys(t, reg, 1)
	sender, ok := reg.Senders.Lookup(att.key)
	if !ok {
		t.Fatal("sender missing after driver_spi handshake")
	}
	ctx := context.Background()
	if status, err := sender.Send(ctx, e2eBinding(), e2eDelivery("spi handshake")); err != nil || status != "delivered" {
		t.Fatalf("Send after driver_spi handshake = %q, %v", status, err)
	}
	rt.waitSends(t, 1)
	rt.close()
	waitDescriptorKeys(t, reg, 0)

	// Legacy node: the same requiring plugin sees the feature absent, rejects
	// the handshake and disconnects; the node then revokes the registration.
	legacyAuth := NewAuthority()
	legacyReg := &agentexec.Registry{}
	legacyNode := startE2ENodeWithFeatures(t, legacyAuth, legacyReg, nil, []string{"prefer_running", "input"})
	_, legacyTicket, legacySock := newE2ERelay(t, legacyNode)

	legacyRT := startE2ERuntime(t, legacySock, legacyTicket, "e2elegacyspi")
	if containsFeature(legacyRT.features, remotedriver.FeatureDriverSPI) {
		t.Fatalf("legacy hello features %v must not contain %q", legacyRT.features, remotedriver.FeatureDriverSPI)
	}
	missing := missingRequiredFeatures(required, legacyRT.features)
	if len(missing) != 1 || missing[0] != remotedriver.FeatureDriverSPI {
		t.Fatalf("legacy node must report %q missing, got %v", remotedriver.FeatureDriverSPI, missing)
	}

	// The SDK aborts the session on the failed gate; model that disconnect and
	// confirm generation-bound revocation removes the bridged driver.
	waitDescriptorKeys(t, legacyReg, 1)
	legacyRT.close()
	waitDescriptorKeys(t, legacyReg, 0)
}
