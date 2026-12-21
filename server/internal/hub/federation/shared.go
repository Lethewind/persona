package federation

import (
	"context"
	"io"
	"net"
	"net/http"
	"sync"
	"time"
)

// Hop budget and topology retention shared with the root mesh.
const (
	meshTTL        = 8
	meshRecordKeep = 7 * 24 * time.Hour
)

// Peer wire header names (same literals the root proxy/forwarding uses).
const (
	hdrPeerTTL    = "X-Persona-Peer-Ttl"
	hdrPeerSource = "X-Persona-Peer-Source"
	hdrPeerNode   = "X-Persona-Peer-Node"
	hdrPeerTunnel = "X-Persona-Peer-Tunnel"
	hdrPeerClient = "X-Persona-Peer-Client"
	hdrPeerFrom   = "X-Persona-Peer-From"
)

// Artifact mesh method names.
const (
	meshMethodArtifactsBus          = "artifacts.bus"
	meshMethodArtifactsCardRaise    = "artifacts.card.raise"
	meshMethodArtifactsCardResolve  = "artifacts.card.resolve"
	meshMethodArtifactsDraftSettled = "artifacts.draft.settled"
	meshMethodArtifactsStateSettled = "artifacts.state.settled"
)

// chanListener is the in-memory listener the peer HTTP server and the tunnel
// server accept hijacked streams from.
type chanListener struct {
	ch   chan net.Conn
	done chan struct{}
	once sync.Once
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *chanListener) Addr() net.Addr { return pipeAddr{} }

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "peer" }

// nodePipe is a bidirectional byte stream with a one-shot close.
type nodePipe struct {
	R     io.Reader
	W     io.Writer
	Close func()
}

// peerCopyBuffers is the 32 KiB copy pool used by tunnel/stream splicing.
type peerCopyPool struct{ pool sync.Pool }

var peerCopyBuffers = peerCopyPool{pool: sync.Pool{New: func() any { return new([32 << 10]byte) }}}

func (p *peerCopyPool) Get() []byte  { return p.pool.Get().(*[32 << 10]byte)[:] }
func (p *peerCopyPool) Put(b []byte) { p.pool.Put((*[32 << 10]byte)(b)) }

// handshakeNoise adapts the hub logger to net/http error logging.
type handshakeNoise struct{ logf func(string, ...any) }

func (n *handshakeNoise) Write(p []byte) (int, error) {
	n.logf("%s", string(p))
	return len(p), nil
}

// meshPut lazily initializes a map under the caller's lock.
func meshPut[K comparable, V any](m *map[K]V, key K, value V) {
	if *m == nil {
		*m = make(map[K]V)
	}
	(*m)[key] = value
}

// meshWake signals a coalesced worker without blocking.
func meshWake(ch chan<- struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// contextWithoutCancel is a small helper mirroring context.WithoutCancel for
// call sites that need an uncancellable background context.
func contextWithoutCancel(ctx context.Context) context.Context {
	return context.WithoutCancel(ctx)
}

// newHubHTTPServer mirrors the root server defaults for the tunnel listener.
func newHubHTTPServer(_ string, handler http.Handler) *http.Server {
	return &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second, MaxHeaderBytes: 64 << 10}
}

type publicProxyKey struct{}
