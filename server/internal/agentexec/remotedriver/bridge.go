package remotedriver

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// PeerConn adapts a *rpc.Peer (the node-side runtime.sock connection) to Conn.
// The peer already implements Call and Done; only the hello Info is added.
type PeerConn struct {
	peer *rpc.Peer
	info Info
}

// NewPeerConn wraps one live JSON-RPC peer.
func NewPeerConn(peer *rpc.Peer, info Info) *PeerConn {
	return &PeerConn{peer: peer, info: info}
}

var _ Conn = (*PeerConn)(nil)

func (c *PeerConn) Call(ctx context.Context, method string, params, out any) error {
	return c.peer.Call(ctx, method, params, out)
}

func (c *PeerConn) Done() <-chan struct{} { return c.peer.Done() }
func (c *PeerConn) Info() Info            { return c.info }

// Hello is the neutral hello facts the Bridge needs. The node maps its
// runtimeHello onto this value; remotedriver never imports the node package.
// Build it with NewHello; the fields stay private so callers cannot assemble
// a mismatched identity/capability pair.
type Hello struct {
	runtimeID   string
	agent       string
	protocol    string
	caps        Capabilities
	descriptor  *proto.DriverDescriptorWire
	displayName string
}

// NewHello builds the neutral hello facts. An empty protocol defaults to
// agentexec.ProtocolCLI at attach time.
func NewHello(runtimeID, agent, protocol, displayName string, caps Capabilities, descriptor *proto.DriverDescriptorWire) Hello {
	return Hello{
		runtimeID:   runtimeID,
		agent:       agent,
		protocol:    protocol,
		caps:        caps,
		descriptor:  descriptor,
		displayName: displayName,
	}
}

// Bridge attaches hello'd remote Drivers to one process agentexec.Registry
// and revokes them by generation. AttachNode tracks each live registration by
// its rpc.Peer so the node's disconnect cleanup can revoke with the peer alone;
// the generation handles are the ultimate guard against a stale late leave.
type Bridge struct {
	registry *agentexec.Registry

	mu     sync.Mutex
	active map[*rpc.Peer]*Registration
}

// FeatureDriverSPI is the node hello feature that advertises support for the
// optional driver.* SPI namespace (docs/protocol/protocol.md). It mirrors the
// runtime SDK's FeatureDriverSPI literal; the server module does not import
// the separate SDK module.
const FeatureDriverSPI = "driver_spi"

// DriverSPIFeatures returns the hello features this bridge makes the node
// advertise on a local socket. It is nil-safe and empty when no registry is
// wired, so a RuntimeHost assembled without a driver bridge does not claim
// the namespace. The host appends this to its non-daemon feature list.
func (b *Bridge) DriverSPIFeatures() []string {
	if b == nil || b.registry == nil {
		return nil
	}
	return []string{FeatureDriverSPI}
}

// NewBridge binds a registry. A nil registry makes Attach fail closed.
func NewBridge(registry *agentexec.Registry) *Bridge {
	return &Bridge{registry: registry, active: map[*rpc.Peer]*Registration{}}
}

// NodeHello is the node-side projection of one runtime.hello the Bridge needs.
// Build it with NewNodeHello; the fields stay private and the wire-bool to
// capability mapping stays inside remotedriver, so the node keeps passing its
// parsed hello shape.
type NodeHello struct {
	peer        *rpc.Peer
	runtimeID   string
	agent       string
	displayName string
	start       bool
	send        bool
	interrupt   bool
	stop        bool
	driverSPI   bool
	descriptor  *proto.DriverDescriptorWire
}

// NewNodeHello builds the node hello projection.
func NewNodeHello(peer *rpc.Peer, runtimeID, agent, displayName string, start, send, interrupt, stop, driverSPI bool, descriptor *proto.DriverDescriptorWire) NodeHello {
	return NodeHello{
		peer:        peer,
		runtimeID:   runtimeID,
		agent:       agent,
		displayName: displayName,
		start:       start,
		send:        send,
		interrupt:   interrupt,
		stop:        stop,
		driverSPI:   driverSPI,
		descriptor:  descriptor,
	}
}

// AttachNode maps the node hello capability bits and attaches Peer, tracking the
// registration by peer so the node can revoke with the dying peer alone. A nil
// Bridge or peer is a no-op success for callers that wire the registry lazily.
func (b *Bridge) AttachNode(h NodeHello) (*Registration, error) {
	if b == nil || h.peer == nil {
		return nil, nil
	}
	caps := Capabilities{}.
		WithStart(h.start).
		WithSend(h.send).
		WithInterrupt(h.interrupt).
		WithStop(h.stop).
		WithDiscover(true).
		WithModelInvoke(h.driverSPI).
		WithUsage(h.driverSPI).
		WithCheckpoint(h.driverSPI).
		WithRestore(h.driverSPI)
	hello := NewHello(h.runtimeID, h.agent, "", h.displayName, caps, h.descriptor)
	reg, err := b.Attach(NewPeerConn(h.peer, NewInfo(h.runtimeID, "", h.agent)), hello)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	b.active[h.peer] = reg
	b.mu.Unlock()
	return reg, nil
}

// DetachPeer revokes the registration tracked for Peer, if any. The underlying
// table handles are generation-checked, so a late leave of a replaced peer never
// removes a newer reconnect's slot.
func (b *Bridge) DetachPeer(peer *rpc.Peer) {
	if b == nil || peer == nil {
		return
	}
	b.mu.Lock()
	reg := b.active[peer]
	delete(b.active, peer)
	b.mu.Unlock()
	if reg != nil {
		reg.Detach()
	}
}

// ObserveSessions feeds one runtime.sessions snapshot to the peer's Driver.
func (b *Bridge) ObserveSessions(peer *rpc.Peer, sessions []proto.Session) {
	if b == nil || peer == nil {
		return
	}
	b.mu.Lock()
	reg := b.active[peer]
	b.mu.Unlock()
	if reg != nil {
		reg.Driver().ObserveSessions(sessions)
	}
}

// Registration is one connection's set of dynamic table slots. Detach is
// generation-precise: a stale handle from an old connection never removes a
// newer reconnect's slot.
type Registration struct {
	driver  *Driver
	key     agentexec.AdapterKey
	revokes []func()
	skipped []string

	once sync.Once
}

// Driver is the registered capability implementation.
func (r *Registration) Driver() *Driver { return r.driver }

// Key is the AdapterKey the registration occupied.
func (r *Registration) Key() agentexec.AdapterKey { return r.key }

// SkippedTables names tables whose key was owned by a built-in and therefore
// stayed builtin-served. It is empty for a fresh external family.
func (r *Registration) SkippedTables() []string { return append([]string(nil), r.skipped...) }

// Detach revokes every slot this registration owns, exactly once.
func (r *Registration) Detach() {
	r.once.Do(func() {
		for _, revoke := range r.revokes {
			revoke()
		}
	})
}

// tableSlot is one capability table's dynamic registration binding.
type tableSlot struct {
	name    string
	enabled bool
	insert  func() (agentexec.Handle, error)
	revoke  func(agentexec.Handle)
}

// Attach registers conn's Driver and descriptor into the registry according to
// the advertised caps. Builtin-owned tables are skipped (built-in priority)
// rather than overwritten; the returned Registration still revokes the tables
// this call did own.
func (b *Bridge) Attach(conn Conn, hello Hello) (*Registration, error) {
	if b == nil || b.registry == nil {
		return nil, errors.New("remotedriver: bridge has no registry")
	}
	family := agentexec.Family(hello.runtimeID)
	protocol := agentexec.Protocol(hello.protocol)
	if protocol == "" {
		protocol = agentexec.ProtocolCLI
	}
	key := agentexec.AdapterKey{Family: family, Protocol: protocol}
	if strings.TrimSpace(string(key.Family)) == "" || strings.TrimSpace(string(key.Protocol)) == "" {
		return nil, errors.New("remotedriver: cannot attach driver with empty runtime identity")
	}

	desc := agentexec.DriverDescriptorFromWire(hello.descriptor)
	// The resolved runtime id is authoritative for routing; a self-declared
	// descriptor family cannot move the slot to a different key.
	desc.Identity.Family = family
	desc.Identity.Protocol = protocol
	desc.Identity.RuntimeID = agentexec.RuntimeID(hello.runtimeID)
	if desc.Presentation.DisplayName == "" {
		desc.Presentation.DisplayName = hello.displayName
	}
	if desc.Presentation.DisplayName == "" {
		desc.Presentation.DisplayName = hello.runtimeID
	}

	caps := hello.caps
	driver := New(conn, caps)
	reg := &Registration{driver: driver, key: key}

	slots := []tableSlot{
		{"descriptors", true,
			func() (agentexec.Handle, error) { return b.registry.Descriptors.RegisterDynamic(key, desc) },
			func(h agentexec.Handle) { _ = b.registry.Descriptors.Unregister(h) }},
		{"starters", caps.Has(CapStart),
			func() (agentexec.Handle, error) { return b.registry.Starters.RegisterDynamic(key, driver) },
			func(h agentexec.Handle) { _ = b.registry.Starters.Unregister(h) }},
		{"senders", caps.Has(CapSend),
			func() (agentexec.Handle, error) { return b.registry.Senders.RegisterDynamic(key, driver) },
			func(h agentexec.Handle) { _ = b.registry.Senders.Unregister(h) }},
		{"interrupters", caps.Has(CapInterrupt),
			func() (agentexec.Handle, error) { return b.registry.Interrupters.RegisterDynamic(key, driver) },
			func(h agentexec.Handle) { _ = b.registry.Interrupters.Unregister(h) }},
		{"stoppers", caps.Has(CapStop),
			func() (agentexec.Handle, error) { return b.registry.Stoppers.RegisterDynamic(key, driver) },
			func(h agentexec.Handle) { _ = b.registry.Stoppers.Unregister(h) }},
		{"discoverers", caps.Has(CapDiscover),
			func() (agentexec.Handle, error) { return b.registry.Discoverers.RegisterDynamic(key, driver) },
			func(h agentexec.Handle) { _ = b.registry.Discoverers.Unregister(h) }},
		{"model_invokers", caps.Has(CapModelInvoke),
			func() (agentexec.Handle, error) { return b.registry.ModelInvokers.RegisterDynamic(key, driver) },
			func(h agentexec.Handle) { _ = b.registry.ModelInvokers.Unregister(h) }},
		{"usage_readers", caps.Has(CapUsage),
			func() (agentexec.Handle, error) { return b.registry.UsageReaders.RegisterDynamic(key, driver) },
			func(h agentexec.Handle) { _ = b.registry.UsageReaders.Unregister(h) }},
		{"checkpointers", caps.Has(CapCheckpoint),
			func() (agentexec.Handle, error) { return b.registry.Checkpointers.RegisterDynamic(key, driver) },
			func(h agentexec.Handle) { _ = b.registry.Checkpointers.Unregister(h) }},
		{"restorers", caps.Has(CapRestore),
			func() (agentexec.Handle, error) { return b.registry.Restorers.RegisterDynamic(key, driver) },
			func(h agentexec.Handle) { _ = b.registry.Restorers.Unregister(h) }},
	}
	for _, slot := range slots {
		if !slot.enabled {
			continue
		}
		handle, err := slot.insert()
		if err != nil {
			if errors.Is(err, agentexec.ErrBuiltinKey) {
				// Built-in priority: leave the builtin slot and skip this table.
				reg.skipped = append(reg.skipped, slot.name)
				continue
			}
			// Validated keys make this unreachable; fail closed rather than
			// returning a half-registered connection.
			reg.Detach()
			return nil, err
		}
		reg.revokes = append(reg.revokes, func() { slot.revoke(handle) })
	}
	return reg, nil
}
