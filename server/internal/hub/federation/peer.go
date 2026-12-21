package federation

import (
	"sync"
)

// Peer is the stateful peer subsystem component. It embeds the root Host
// (so every host collaboration method promotes unchanged) and the live Mesh
// handle bound to the root meshState maps/lock. The tunnel island state lives
// here too. Root constructs one Peer per Hub via NewPeer and keeps thin
// delegating wrappers so the existing call sites compile unchanged.
type peer struct {
	Host
	// Mesh is a stable pointer to the shared live mesh handle. Using a pointer
	// (rather than a value copy) keeps scalar transitions and any map-header
	// replacement visible to every critical section and to the root.
	Mesh *Mesh

	// Tunnel is the live root tunnel state (Hub.tunnel), shared by pointer so
	// the root's public.go/http.go crossings and the moved tunnel core mutate
	// the same slot books/listener.
	Tunnel *TunnelState

	// decodeCfg normalizes a remote machine cfg through the root's concrete
	// MachineConfig type so it is never retained as map[string]any.
	decodeCfg MachineCfgDecoder
}

// NewPeer binds a Host, its live mesh handle, the root tunnel state and the
// root-owned machine cfg decoder.
func NewPeer(host Host, mesh *Mesh, tunnel *TunnelState, decodeCfg MachineCfgDecoder) *peer {
	return &peer{Host: host, Mesh: mesh, Tunnel: tunnel, decodeCfg: decodeCfg}
}

// TunnelStateView returns the shared tunnel state for root field access.

// Link is the exported alias for the unexported link concrete type. The alias
// is skipped by app-exported-record; root keeps a lowercase alias.
type Link = peerLink

// Dialer is the exported alias for the dial loop handle.
type Dialer = peerDialer

// DialState is the per-hub dial result shown by the admin page.
type DialState = peerDialState

// TunnelState is the island lock guarding tunnel listener/slot state.
type TunnelState = linkTunnelState

// TunnelConn wraps a hijacked tunnel connection.
type TunnelConn = tunnelConn

// Hello is the first link call.
type Hello = peerHello

// StreamOpen asks the peer to open one multiplexed stream.
type StreamOpen = peerStreamOpen

// Info is the pairing advertisement.
type Info = peerInfo

// Code is the pairing code shown to the operator.
type Code = peerCode

// ParsedCode is the validated code grammar.
type ParsedCode = parsedPeerCode

// RelayReq is the hop-by-hop relay envelope.
type RelayReq = meshRelayReq

// HTTPError maps a peer HTTP status to a sentinel error.
type HTTPError = peerHTTPError

// Transport carries the pinned TLS dial transport.
type Transport = peerTransport

// Backoff is the exponential reconnect backoff.
type Backoff = peerBackoff

// OutRecord is the immutable record queued onto a link.
type OutRecord = *Record

// Ensure sync is referenced for future state additions without churn.
var _ = sync.Mutex{}

// meshGroup keeps the historical internal spelling.
type meshGroup = Group

// Peer is the exported alias for the unexported stateful component.
type Peer = peer
