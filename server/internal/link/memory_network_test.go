package link

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"syscall"
	"testing"
)

// memoryNetwork carries Link's connections in memory, so a test in a synctest bubble waits out production's own
// intervals on virtual time. An address nothing serves refuses, as a port without a listener does.
type memoryNetwork struct {
	t     *testing.T
	mu    sync.Mutex
	hosts map[string]func(context.Context) (net.Conn, error)
}

func newMemoryNetwork(t *testing.T) *memoryNetwork {
	n := &memoryNetwork{t: t, hosts: map[string]func(context.Context) (net.Conn, error){}}
	t.Cleanup(UseDialerForTesting(func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := n.dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return loopbackConn{c}, nil
	}))
	return n
}

// loopbackConn leaves from an address this computer keeps: Link drops a connection whose own address is gone.
type loopbackConn struct{ net.Conn }

func (loopbackConn) LocalAddr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

func (n *memoryNetwork) handle(addr string, dial func(context.Context) (net.Conn, error)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.hosts[addr] = dial
}

func (n *memoryNetwork) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	n.mu.Lock()
	dial := n.hosts[addr]
	n.mu.Unlock()
	if dial == nil {
		return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
	}
	return dial(ctx)
}

// serve serves handler without TLS at addr.
func (n *memoryNetwork) serve(addr string, handler http.Handler) {
	dial := httptest.NewTestServer(n.t, handler).Client().Transport.(*http.Transport).DialContext
	n.handle(addr, func(ctx context.Context) (net.Conn, error) { return dial(ctx, "tcp", addr) })
}

// serveTLS serves handler over TLS at addr, with certs instead of httptest's own when given; the server's URL names
// addr and pinOf gives its pin.
func (n *memoryNetwork) serveTLS(addr string, handler http.Handler, certs ...tls.Certificate) *httptest.Server {
	srv := httptest.NewTestServer(n.t, handler)
	if len(certs) > 0 {
		srv.TLS = &tls.Config{Certificates: certs}
	}
	dial := srv.Client().Transport.(*http.Transport).DialTLSContext
	srv.URL = "https://" + addr
	n.handle(addr, func(ctx context.Context) (net.Conn, error) {
		c, err := dial(ctx, "tcp", addr)
		if err != nil {
			return nil, err
		}
		return c.(*tls.Conn).NetConn(), nil // Link runs its own handshake over the bare connection
	})
	return srv
}

const memoryHub = "192.0.2.10:18662"

// blackhole makes addr swallow connection attempts, as a filtered or unroutable address does.
func (n *memoryNetwork) blackhole(addr string) {
	n.handle(addr, func(ctx context.Context) (net.Conn, error) { <-ctx.Done(); return nil, ctx.Err() })
}

func (n *memoryNetwork) noSuchHost(addr string) {
	host, _, _ := net.SplitHostPort(addr)
	n.handle(addr, func(context.Context) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}}
	})
}

// silentHub takes connections at addr and reads them without ever answering: a hub, or whatever a tunnel reaches,
// whose TLS never starts. closed is closed once the other side closes a connection.
func (n *memoryNetwork) silentHub(addr string) (closed <-chan struct{}) {
	ch := make(chan struct{})
	end := sync.OnceFunc(func() { close(ch) })
	n.handle(addr, func(context.Context) (net.Conn, error) {
		c, peer := net.Pipe()
		go func() {
			_, _ = io.Copy(io.Discard, peer) // reads the ClientHello, answers nothing, until the other side closes
			end()
			_ = peer.Close()
		}()
		return c, nil
	})
	return ch
}

// testHub is newSSHTestHub's hub, served at memoryHub.
func (n *memoryNetwork) testHub(prefix string) *sshTestHub {
	h := newSSHHubState()
	h.srv = n.serveTLS(memoryHub, h.handler(prefix))
	h.target, h.pin = memoryHub, pinOf(h.srv)
	_, h.port, _ = net.SplitHostPort(memoryHub)
	return h
}

// gate is newGatedDirectListener at addr.
func (n *memoryNetwork) gate(addr, target string, startAllowed bool) *gatedDirectListener {
	g := &gatedDirectListener{url: "https://" + addr}
	g.allowed.Store(startAllowed)
	n.handle(addr, func(context.Context) (net.Conn, error) {
		c, peer := net.Pipe()
		go g.serve(peer, func(c net.Conn) { forwardConn(c, false, func() (net.Conn, error) { return n.reach(target) }) })
		return c, nil
	})
	return g
}

// reach connects one server on the network to another.
func (n *memoryNetwork) reach(addr string) (net.Conn, error) {
	return n.dial(context.Background(), "tcp", addr)
}

// connectProxy is newConnectProxy without TLS, at addr.
func (n *memoryNetwork) connectProxy(addr, upstream string) *connectProxy {
	p := &connectProxy{dial: n.reach}
	p.upstream.Store(upstream)
	n.serve(addr, http.HandlerFunc(p.serve))
	n.t.Cleanup(p.drop)
	p.at("http://" + addr)
	return p
}

// entry is newFakeEntry at addr.
func (n *memoryNetwork) entry(addr, target, upstream string) *fakeEntry {
	e := &fakeEntry{target: target, addr: addr, dial: n.reach}
	e.upstream.Store(upstream)
	cert, _ := selfSigned(n.t, entryHost)
	srv := n.serveTLS(addr, http.HandlerFunc(e.serve), cert)
	n.t.Cleanup(e.drop)
	e.url, e.pin = srv.URL, pinOf(srv)
	answer := n.hosts[addr]
	n.handle(addr, func(ctx context.Context) (net.Conn, error) {
		e.dials.Add(1)
		if e.down.Load() {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
		}
		return answer(ctx)
	})
	return e
}

// memoryServer serves handler over TLS on a network of its own.
func memoryServer(t *testing.T, handler http.Handler) *httptest.Server {
	return newMemoryNetwork(t).serveTLS(memoryHub, handler)
}
