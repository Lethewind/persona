package hub

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proxyproto"
)

// ProxyProtocolConfig selects trusted upstreams and the listeners that require their PROXY headers.
type ProxyProtocolConfig struct {
	// From lists upstream addresses or CIDRs whose connections must begin with a header.
	From []string `json:"from,omitempty"`
	// Listeners defaults to TLS. HTTP must remain available to headerless loopback tools.
	Listeners []string `json:"listeners,omitempty"`
	// Public applies public ingress rules to every relayed client, regardless of its address.
	Public bool `json:"public,omitempty"`
}

const (
	proxyOnTLS  = "tls"
	proxyOnHTTP = "http"
)

// proxyPolicy is security.proxy_protocol checked; nil when it is not set.
type proxyPolicy struct {
	from      []netip.Prefix
	tls, http bool
	public    bool
}

func (c *ProxyProtocolConfig) policy() (*proxyPolicy, error) {
	if c == nil {
		return nil, nil
	}
	from, err := parseCIDRs(c.From)
	if err != nil {
		return nil, fmt.Errorf("security.proxy_protocol.from: %w", err)
	}
	if len(from) == 0 {
		return nil, errors.New("security.proxy_protocol.from is empty: list the addresses the proxy connects to the hub from, e.g. 127.0.0.1/32")
	}
	p := &proxyPolicy{from: from, public: c.Public}
	for _, prefix := range from {
		if prefix.Bits() == 0 {
			return nil, fmt.Errorf("security.proxy_protocol.from: %s would let anyone name any address, loopback included: list the proxy's own address", prefix)
		}
	}
	listeners := c.Listeners
	if len(listeners) == 0 {
		listeners = []string{proxyOnTLS}
	}
	for _, l := range listeners {
		switch strings.ToLower(strings.TrimSpace(l)) {
		case proxyOnTLS:
			p.tls = true
		case proxyOnHTTP:
			p.http = true
		default:
			return nil, fmt.Errorf("security.proxy_protocol.listeners: %q is not tls or http", l)
		}
	}
	if p.http && p.coversLoopback() {
		return nil, errors.New(`security.proxy_protocol: "http" in listeners with a loopback address in from would refuse the hub's own tools (hub pair, hub admin, plugins call the HTTP port over loopback, without a header): the proxy belongs in front of the TLS port`)
	}
	return p, nil
}

func (p *proxyPolicy) coversLoopback() bool {
	loopback := netip.MustParsePrefix("127.0.0.0/8")
	return slices.ContainsFunc(p.from, func(prefix netip.Prefix) bool {
		return prefix.Overlaps(loopback) || prefix.Contains(netip.IPv6Loopback())
	})
}

func (p *proxyPolicy) String() string {
	var on []string
	if p.tls {
		on = append(on, "the TLS listener")
	}
	if p.http {
		on = append(on, "the HTTP listener")
	}
	from := make([]string, len(p.from))
	for i, prefix := range p.from {
		from[i] = prefix.String()
	}
	return fmt.Sprintf("on %s, from %s", strings.Join(on, " and "), strings.Join(from, ", "))
}

// proxyListener wraps both inherited and freshly opened listeners according to the configured policy.
func (h *Hub) proxyListener(ln net.Listener, on func(*proxyPolicy) bool) net.Listener {
	p := h.public.proxy
	if p == nil || !on(p) {
		return ln
	}
	return &proxyproto.Listener{Listener: ln, Trusted: p.from, RejectLocal: p.public, Report: h.proxyReport}
}

type publicProxyKey struct{}

// publicProxyConnContext identifies the wrapper without reading a header on the accept loop.
func publicProxyConnContext(ctx context.Context, conn net.Conn) context.Context {
	if tlsConn, ok := conn.(*tls.Conn); ok {
		conn = tlsConn.NetConn()
	}
	if _, ok := conn.(*proxyproto.Conn); ok {
		return context.WithValue(ctx, publicProxyKey{}, true)
	}
	return ctx
}

func fromPublicProxy(r *http.Request) bool {
	public, _ := r.Context().Value(publicProxyKey{}).(bool)
	return public
}

// proxyLog aggregates repeated header failures per minute and reports a loopback origin once.
type proxyLog struct {
	everyMinute
	suppressed int
	loopback   bool
}

func (h *Hub) proxyReport(peer netip.AddrPort, header proxyproto.Header, err error) {
	l := &h.public.proxyLog
	l.Lock()
	defer l.Unlock()
	if err != nil {
		since := l.Next().Add(-time.Minute)
		if !l.AllowLocked(time.Now()) {
			l.suppressed++
			return
		}
		more := ""
		if l.suppressed > 0 {
			more = fmt.Sprintf(" (and %d more since %s)", l.suppressed, since.Format(time.TimeOnly))
		}
		l.suppressed = 0
		h.logf("proxy protocol: refused a connection from %s: %v; every connection from security.proxy_protocol.from must start with a PROXY header%s", peer.Addr(), err, more)
		return
	}
	if !header.Local && header.Source.Addr().Unmap().IsLoopback() && !l.loopback {
		// A loopback origin can mean an earlier proxy discarded the public address.
		l.loopback = true
		h.logf("proxy protocol: %s passed on a connection from loopback (%s); if it came from the internet, a proxy or tunnel before it does not pass the client's address on (docs/operations/network.md「PROXY protocol」)", peer.Addr(), header.Source.Addr())
	}
}
