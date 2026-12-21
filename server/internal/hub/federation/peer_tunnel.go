package federation

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/link"
)

// Raw-TLS Persona Link tunnel over the mesh (docs/server/mesh.md "Link tunnel through a member"):
// A computer using persona-link --proxy / --proxy-always connects to a reachable mesh member ("entry hub") and
// issues HTTP/1.1 CONNECT for the primary hub's synthetic identity (<primary_hub_id>.persona.invalid:<primary_tls_port>).
// The member refuses any other target, does not terminate the inner TLS, and pipes the opaque bytes into an
// Upgrade: persona-link-tunnel stream on the existing mesh link (which may have been dialed outbound by the primary
// hub from a private network). The primary hub terminates the inner TLS on an in-memory listener using its own pinned
// TLS certificate, enforces public ingress classification and rate limiting, and serves only Persona Link endpoints.

const (
	linkTunnelUpgrade = "persona-link-tunnel"

	linkTunnelOpenWait          = 15 * time.Second
	linkTunnelAcceptWait        = 5 * time.Second
	linkTunnelReadHeaderTimeout = 5 * time.Second
	// maxLinkTunnelsPerIP caps concurrent inbound CONNECT tunnels from one client IP (IPv4 /32 or IPv6 /64).
	// One computer holds 2 steady-state tunnels (/api/v1/link control + /api/v1/link/stream node stream), so 4 leaves
	// full overlap headroom during reconnect/stream replacement (or 2 steady-state computers behind one NAT IP) while
	// preventing a single client from consuming more than 4 of the member's 64 global tunnel slots.
	maxLinkTunnelsPerIP     = 4
	maxLinkTunnelsPerMember = 64
	maxLinkTunnelsTotal     = 256
)

type linkTunnelState struct {
	Mu        sync.Mutex
	Ln        *chanListener
	Srv       *http.Server
	Active    map[string]int // member hub_id -> open tunnels accepted on primary
	Total     int            // total open tunnels accepted on primary
	EntryByIP map[string]int // client source key (IPv4 /32 or IPv6 /64) -> open inbound CONNECT tunnels on member
	EntryN    int            // total open inbound CONNECT tunnels on member
	Graceful  atomic.Bool    // set by serveHTTP so graceful shutdown drains WebSockets before closing srv
	Handler   atomic.Pointer[http.Handler]
}

// linkTunnelHost returns the synthetic DNS name that identifies a hub on a mesh link tunnel.
// It matches the hub's managed TLS SAN (<hub_id>.persona.invalid, tlscert.go) and never triggers httpproxy's loopback bypass.
func linkTunnelHost(hubID string) string {
	return strings.ToLower(hubID) + ".persona.invalid"
}

func linkTunnelAuthority(hubID string, tlsPort int) string {
	if hubID == "" || tlsPort < 1 || tlsPort > 65535 {
		return ""
	}
	return net.JoinHostPort(linkTunnelHost(hubID), strconv.Itoa(tlsPort))
}

func (h *peer) linkTunnelURL() string {
	port, fp := h.tlsPin()
	if port < 1 || port > 65535 || fp == "" {
		return ""
	}
	auth := linkTunnelAuthority(h.hubID(), port)
	if auth == "" {
		return ""
	}
	return "https://" + auth
}

// hasMeshMembers reports whether this hub is the primary of a mesh with at
// least one paired or known member hub. The record/view join is a Host leaf.
func (h *peer) hasMeshMembers() bool {
	return h.Host.HasMeshMembers()
}

// startLinkTunnelServer starts the primary hub's in-memory TLS server for tunneled Persona Link connections.
// It opens no network listener; only streams hijacked from authenticated mesh peer links enter it.
func (h *peer) startLinkTunnelServer(ctx context.Context) {
	ts := h.Tunnel
	ts.Mu.Lock()
	if ts.Ln != nil {
		ts.Mu.Unlock()
		return
	}
	ln := &chanListener{ch: make(chan net.Conn), done: make(chan struct{})}
	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"http/1.1"},
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			cert := h.PublicCertificate()
			if cert == nil {
				return nil, errors.New("hub TLS identity is not configured")
			}
			return cert, nil
		},
	}
	srv := newHubHTTPServer("link-tunnel", h.linkTunnelHandler())
	// Do not let unauthenticated or non-upgraded requests (/api/v1/health, /api/v1/auth/tokens, 401/403/404)
	// hold a tunnel slot open on HTTP keep-alive; authenticated /api/v1/link and /api/v1/link/stream WebSocket
	// upgrades reply 101 Switching Protocols and hijack the connection, so long-lived links are unaffected.
	srv.ReadHeaderTimeout = linkTunnelReadHeaderTimeout
	srv.IdleTimeout = linkTunnelReadHeaderTimeout
	srv.SetKeepAlivesEnabled(false)
	srv.ErrorLog = log.New(&handshakeNoise{logf: h.logf}, "", 0)
	srv.BaseContext = func(net.Listener) context.Context { return context.WithoutCancel(ctx) }
	// Force sourcePublic on every tunneled connection. The marker key is
	// owned by the root ingress layer so sourceOf sees the same type.
	srv.ConnContext = func(cctx context.Context, _ net.Conn) context.Context {
		return h.Host.WithPublicProxy(cctx)
	}
	ts.Ln = ln
	ts.Srv = srv
	ts.Mu.Unlock()
	context.AfterFunc(ctx, func() {
		_ = ln.Close()
		if !ts.Graceful.Load() {
			_ = srv.Close()
		}
	})
	go func() { _ = srv.Serve(tls.NewListener(ln, tlsCfg)) }()
}

func (h *peer) closeLinkTunnelListener() {
	h.Tunnel.Mu.Lock()
	ln := h.Tunnel.Ln
	h.Tunnel.Mu.Unlock()
	if ln != nil {
		_ = ln.Close()
	}
}

func (h *peer) shutdownLinkTunnel(ctx context.Context) {
	h.Tunnel.Mu.Lock()
	ln, srv := h.Tunnel.Ln, h.Tunnel.Srv
	h.Tunnel.Mu.Unlock()
	if ln != nil {
		_ = ln.Close()
	}
	if srv != nil {
		if err := srv.Shutdown(ctx); err != nil {
			h.logf("shutdown link tunnel HTTP server: %v", err)
			_ = srv.Close()
		}
	}
}

// isLinkTunnelRequest restricts tunneled connections on the primary hub strictly to Persona Link endpoints.
func isLinkTunnelRequest(r *http.Request) bool {
	if r.URL.RawPath != "" {
		return false
	}
	switch r.URL.Path {
	case "/api/v1/health", link.Path, link.StreamPath:
		return r.Method == http.MethodGet
	case "/api/v1/auth/tokens":
		return r.Method == http.MethodPost
	default:
		return false
	}
}

func (h *peer) linkTunnelHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isLinkTunnelRequest(r) {
			http.NotFound(w, r)
			return
		}
		bp := h.Tunnel.Handler.Load()
		if bp == nil || *bp == nil {
			writeErr(w, http.StatusServiceUnavailable, errors.New("not serving yet"))
			return
		}
		(*bp).ServeHTTP(w, r)
	})
}

func (h *peer) acquirePrimaryTunnelSlot(member string) (func(), bool) {
	ts := h.Tunnel
	ts.Mu.Lock()
	defer ts.Mu.Unlock()
	if ts.Total >= maxLinkTunnelsTotal || ts.Active[member] >= maxLinkTunnelsPerMember {
		return nil, false
	}
	if ts.Active == nil {
		ts.Active = make(map[string]int)
	}
	ts.Active[member]++
	ts.Total++
	var once sync.Once
	return func() {
		once.Do(func() {
			ts.Mu.Lock()
			if ts.Active[member] > 1 {
				ts.Active[member]--
			} else {
				delete(ts.Active, member)
			}
			if ts.Total > 0 {
				ts.Total--
			}
			ts.Mu.Unlock()
		})
	}, true
}

func (h *peer) acquireEntryTunnelSlot(sourceKey string) (func(), int, bool) {
	ts := h.Tunnel
	ts.Mu.Lock()
	defer ts.Mu.Unlock()
	if ts.EntryByIP[sourceKey] >= maxLinkTunnelsPerIP {
		return nil, http.StatusTooManyRequests, false
	}
	if ts.EntryN >= maxLinkTunnelsPerMember {
		return nil, http.StatusServiceUnavailable, false
	}
	if ts.EntryByIP == nil {
		ts.EntryByIP = make(map[string]int)
	}
	ts.EntryByIP[sourceKey]++
	ts.EntryN++
	var once sync.Once
	return func() {
		once.Do(func() {
			ts.Mu.Lock()
			if ts.EntryByIP[sourceKey] > 1 {
				ts.EntryByIP[sourceKey]--
			} else {
				delete(ts.EntryByIP, sourceKey)
			}
			if ts.EntryN > 0 {
				ts.EntryN--
			}
			ts.Mu.Unlock()
		})
	}, 0, true
}

// tunnelConn wraps a hijacked mesh peer stream for the primary hub's in-memory TLS listener.
type tunnelConn struct {
	net.Conn
	buf        *bufio.Reader
	remoteAddr net.Addr
	release    func()
	closeOnce  sync.Once
}

func (c *tunnelConn) Read(p []byte) (int, error) {
	if c.buf != nil {
		if c.buf.Buffered() > 0 {
			return c.buf.Read(p)
		}
		c.buf = nil
	}
	return c.Conn.Read(p)
}

func (c *tunnelConn) RemoteAddr() net.Addr {
	if c.remoteAddr != nil {
		return c.remoteAddr
	}
	return c.Conn.RemoteAddr()
}

func (c *tunnelConn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		err = c.Conn.Close()
		if c.release != nil {
			c.release()
		}
	})
	return err
}

// serveTunnelOpen accepts an authenticated member's Upgrade: persona-link-tunnel stream on the primary hub
// and feeds the raw byte stream into the primary hub's in-memory TLS listener.
func (h *peer) serveTunnelOpen(w http.ResponseWriter, r *http.Request, from string) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), linkTunnelUpgrade) {
		writeErr(w, http.StatusBadRequest, errors.New("a link tunnel is an upgrade"))
		return
	}
	if !h.isCenter() || from == "" || from == h.hubID() {
		writeErr(w, http.StatusForbidden, errors.New("only the primary hub terminates link tunnels"))
		return
	}
	hasCert := h.PublicCertificate() != nil
	if !hasCert {
		writeErr(w, http.StatusServiceUnavailable, errors.New("primary hub TLS is not configured"))
		return
	}
	h.Tunnel.Mu.Lock()
	ln := h.Tunnel.Ln
	h.Tunnel.Mu.Unlock()
	if ln == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("link tunnel listener is not ready"))
		return
	}
	release, ok := h.acquirePrimaryTunnelSlot(from)
	if !ok {
		w.Header().Set("Retry-After", "1")
		writeErr(w, http.StatusTooManyRequests, errors.New("too many open link tunnels"))
		return
	}
	var remoteAddr net.Addr
	if rawIP := strings.TrimSpace(compat.Header(r.Header, hdrPeerClient)); rawIP != "" {
		if ip, err := netip.ParseAddr(rawIP); err == nil {
			remoteAddr = &net.TCPAddr{IP: ip.Unmap().AsSlice(), Port: 0}
		}
	}
	if remoteAddr == nil {
		remoteAddr = &net.TCPAddr{IP: net.IPv4zero, Port: 0}
	}
	conn, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		release()
		writeErr(w, http.StatusInternalServerError, errors.New("cannot take the connection over"))
		return
	}
	_ = conn.SetDeadline(time.Time{})
	if _, err := io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: "+linkTunnelUpgrade+"\r\n\r\n"); err != nil {
		release()
		_ = conn.Close()
		return
	}
	var br *bufio.Reader
	if buf != nil && buf.Reader.Buffered() > 0 {
		br = buf.Reader
	}
	tc := &tunnelConn{Conn: conn, buf: br, remoteAddr: remoteAddr, release: release}
	timer := time.NewTimer(linkTunnelAcceptWait)
	defer timer.Stop()
	select {
	case ln.ch <- tc:
	case <-ln.done:
		_ = tc.Close()
	case <-r.Context().Done():
		_ = tc.Close()
	case <-timer.C:
		_ = tc.Close()
	}
}

// linkTunnelDispatcher intercepts HTTP CONNECT requests before normal application routing.
func (h *peer) linkTunnelDispatcher(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			next.ServeHTTP(w, r)
			return
		}
		h.serveLinkTunnelConnect(w, r)
	})
}

// matchPrimaryTunnelTarget accepts only the current primary hub's synthetic tunnel authority
// (<primary_hub_id>.persona.invalid:<primary_tls_port>), refusing all other hosts, ports, and header mismatches.
func (h *peer) matchPrimaryTunnelTarget(r *http.Request) (string, bool) {
	if !h.isMember() {
		return "", false
	}
	if r.URL.Path != "" || r.URL.RawQuery != "" || r.URL.Fragment != "" || r.URL.User != nil {
		return "", false
	}
	reqTarget := r.URL.Host
	if reqTarget == "" {
		reqTarget = r.Host
	}
	if reqTarget == "" || (r.Host != "" && !strings.EqualFold(reqTarget, r.Host)) {
		return "", false
	}
	if strings.ContainsAny(reqTarget, " \t\r\n/@") {
		return "", false
	}
	host, portStr, err := net.SplitHostPort(reqTarget)
	if err != nil || host == "" || portStr == "" {
		return "", false
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != portStr {
		return "", false
	}
	center := h.centerID()
	if center == "" || center == h.hubID() {
		return "", false
	}
	rec := h.recordOf(center)
	if rec == nil || rec.HubID != center || rec.TLSPort < 1 || rec.TLSPort > 65535 || rec.FP == "" {
		return "", false
	}
	if !strings.EqualFold(strings.TrimSuffix(host, "."), linkTunnelHost(center)) || port != rec.TLSPort {
		return "", false
	}
	return center, true
}

// serveLinkTunnelConnect handles HTTP/1.1 CONNECT on a mesh member ("entry hub"), piping raw encrypted bytes
// into an Upgrade: persona-link-tunnel stream over the existing mesh link to the primary hub.
func (h *peer) serveLinkTunnelConnect(w http.ResponseWriter, r *http.Request) {
	if r.TLS == nil && !h.AllowPublicPlaintext() && h.SourceIsPublic(r) {
		h.securityError(w, r, http.StatusForbidden, "tls_required", 0)
		return
	}
	if r.ProtoMajor != 1 {
		writeErr(w, http.StatusMethodNotAllowed, errors.New("CONNECT requires HTTP/1.1"))
		return
	}
	if !h.isMember() {
		writeErr(w, http.StatusForbidden, errors.New("CONNECT tunnel is only available on a mesh member"))
		return
	}
	center, ok := h.matchPrimaryTunnelTarget(r)
	if !ok {
		writeErr(w, http.StatusForbidden, errors.New("CONNECT target is not the primary hub"))
		return
	}
	release, status, ok := h.acquireEntryTunnelSlot(h.authSourceKey(r))
	if !ok {
		w.Header().Set("Retry-After", "1")
		writeErr(w, status, errors.New("too many open link tunnels"))
		return
	}
	defer release()

	octx, ocancel := context.WithCancel(context.Background())
	defer ocancel()
	ms := h.Mesh
	ms.Mu.Lock()
	meshPut(&(*ms.Proxied), &ocancel, struct{}{})
	ms.Mu.Unlock()
	defer func() {
		ms.Mu.Lock()
		delete((*ms.Proxied), &ocancel)
		ms.Mu.Unlock()
	}()

	stopReq := context.AfterFunc(r.Context(), ocancel)
	openTimer := time.AfterFunc(linkTunnelOpenWait, ocancel)
	pipe, status, err := h.openLinkTunnel(octx, center, remoteIP(r))
	openTimer.Stop()
	reqCanceled := !stopReq()
	if err != nil {
		if !reqCanceled {
			if status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable {
				w.Header().Set("Retry-After", "1")
			}
			writeErr(w, status, err)
		}
		return
	}
	if reqCanceled {
		pipe.Close()
		return
	}
	defer pipe.Close()

	conn, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, errors.New("cannot take the connection over"))
		return
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Time{})
	stopClose := context.AfterFunc(octx, func() {
		pipe.Close()
		_ = conn.Close()
	})
	defer stopClose()

	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	joinTunnel(conn, buf, pipe)
}

func (h *peer) openLinkTunnel(ctx context.Context, center string, clientIP netip.Addr) (*nodePipe, int, error) {
	l := h.nextLink(center)
	if l == nil || l.Transport == nil {
		return nil, http.StatusServiceUnavailable, errors.New("primary hub is unreachable")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://peer/api/v1/peer/tunnel", nil)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", linkTunnelUpgrade)
	compat.SetHeader(req.Header, hdrPeerTunnel, center)
	compat.SetHeader(req.Header, hdrPeerFrom, h.hubID())
	compat.SetHeader(req.Header, hdrPeerTTL, itoa(meshTTL))
	if clientIP.IsValid() {
		compat.SetHeader(req.Header, hdrPeerClient, clientIP.Unmap().String())
	}
	client := &http.Client{
		Transport:     l.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, http.StatusBadGateway, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		status := resp.StatusCode
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		_ = resp.Body.Close()
		switch status {
		case http.StatusServiceUnavailable, http.StatusTooManyRequests, http.StatusForbidden:
			return nil, status, fmt.Errorf("primary hub refused link tunnel (%d)", status)
		default:
			return nil, http.StatusBadGateway, fmt.Errorf("primary hub refused link tunnel (%d)", status)
		}
	}
	rwc, ok := resp.Body.(io.ReadWriteCloser)
	if !ok {
		_ = resp.Body.Close()
		return nil, http.StatusBadGateway, errors.New("mesh tunnel stream is not writable")
	}
	var once sync.Once
	return &nodePipe{R: rwc, W: rwc, Close: func() { once.Do(func() { _ = rwc.Close() }) }}, http.StatusSwitchingProtocols, nil
}

// joinTunnel copies opaque bytes bidirectionally between the hijacked client connection and the mesh tunnel stream.
func joinTunnel(conn net.Conn, buf *bufio.ReadWriter, pipe *nodePipe) {
	done := make(chan struct{}, 2)
	go func() {
		var src io.Reader = conn
		if buf != nil && buf.Reader.Buffered() > 0 {
			src = io.MultiReader(io.LimitReader(buf.Reader, int64(buf.Reader.Buffered())), conn)
		}
		b := peerCopyBuffers.Get()
		_, _ = io.CopyBuffer(pipe.W, src, b)
		peerCopyBuffers.Put(b)
		done <- struct{}{}
	}()
	go func() {
		b := peerCopyBuffers.Get()
		_, _ = io.CopyBuffer(conn, pipe.R, b)
		peerCopyBuffers.Put(b)
		done <- struct{}{}
	}()
	<-done
	pipe.Close()
	_ = conn.Close()
	<-done
}
