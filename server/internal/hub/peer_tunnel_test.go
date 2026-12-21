package hub

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/tunneltest"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/proto"
)

type realTunnelHub struct {
	h          *Hub
	plainAddr  string
	tlsAddr    string
	l4Addr     string
	dir        string
	cancel     context.CancelFunc
	serveDone  chan error
	certs      tunneltest.Certs
	stopL4     func()
	byteTap    *syncBuffer
	adminToken string
	opts       realTunnelHubOpts
}

type realTunnelHubOpts struct {
	id            string
	name          string
	store         Store
	certs         *tunneltest.Certs // non-nil: use CA-signed cert + L4 PROXY v2 forwarder
	sharingOrigin string
	unreachable   bool // primary in private network: advertise unreachable endpoint so entry cannot dial it
	tapL4Bytes    bool
	// dir, listen and tlsListen bring a stopped hub back where it was (restartRealTunnelHub); empty: new ones.
	dir, listen, tlsListen string
}

func startRealTunnelHub(t *testing.T, opts realTunnelHubOpts) *realTunnelHub {
	t.Helper()
	dir := opts.dir
	if dir == "" {
		dir = t.TempDir()
	}
	cfg := defaultConfig()
	cfg.dir = dir
	cfg.Name = opts.name
	cfg.Machines = []MachineConfig{}
	cfg.Token = "tok-" + randomHex(12)
	cfg.Listen = "127.0.0.1:0"
	cfg.Public.TLSListen = cmp.Or(opts.tlsListen, "127.0.0.1:0")
	off := false
	cfg.Mesh.Discovery = &off
	cfg.Mesh.PathSwitchSeconds = 1
	if opts.certs != nil {
		cfg.Public.CertFile = opts.certs.CertFile
		cfg.Public.KeyFile = opts.certs.KeyFile
		cfg.Security.ProxyProtocol = &ProxyProtocolConfig{
			From:      []string{"127.0.0.1/32"},
			Listeners: []string{"tls"},
			Public:    true,
		}
	}
	if opts.sharingOrigin != "" {
		cfg.Sharing = &SharingConfig{PublicOrigin: opts.sharingOrigin}
		shareDir := filepath.Join(dir, "web", "public-share")
		if err := os.MkdirAll(shareDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(shareDir, "index.html"), []byte("<!doctype html><html><body>share-viewer</body></html>"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Write hub.json so admin machine additions/deletions work cleanly on disk.
	rawCfg, err := json.Marshal(map[string]any{
		"token":    cfg.Token,
		"name":     cfg.Name,
		"machines": []any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hub.json"), rawCfg, 0o600); err != nil {
		t.Fatal(err)
	}

	plainLn, err := net.Listen("tcp", cmp.Or(opts.listen, "127.0.0.1:0"))
	if err != nil {
		t.Fatal(err)
	}
	plainAddr := plainLn.Addr().String()
	cfg.Listen = plainAddr
	cfg.PublicURL = "http://" + plainAddr

	logger := log.New(io.Discard, "", 0)
	if meshLogs {
		logger = log.New(os.Stderr, "["+opts.name+"] ", log.Lmicroseconds)
	}
	h := &Hub{
		cfg:     cfg,
		version: "test",
		logger:  logger,
		byID:    map[string]*Machine{},
		clients: map[*client]struct{}{},
		calls:   map[string]chan proto.ToolResult{},
		push:    newPusher(dir, nil, func(string, ...any) {}),
		store:   opts.store,
	}
	h.live = newLiveActivities(h)
	h.push.hubID = h.hubID
	h.public.id = opts.id
	h.public.testPlaintext = plainLn
	h.public.addresses = func() ([]localAddress, error) { return nil, nil }
	h.linkPing = [2]time.Duration{300 * time.Millisecond, 2 * time.Second}

	ctx, cancel := context.WithCancel(context.Background())
	if err := h.startPublic(ctx); err != nil {
		cancel()
		_ = plainLn.Close()
		t.Fatalf("startPublic(%s): %v", opts.name, err)
	}
	tlsAddr := h.public.listener.Addr().String()
	rh := &realTunnelHub{
		h:          h,
		plainAddr:  plainAddr,
		tlsAddr:    tlsAddr,
		dir:        dir,
		cancel:     cancel,
		serveDone:  make(chan error, 1),
		adminToken: cfg.Token,
		opts:       opts,
	}
	if opts.certs != nil {
		rh.certs = *opts.certs
		var obs io.Writer
		if opts.tapL4Bytes {
			rh.byteTap = &syncBuffer{}
			obs = rh.byteTap
		}
		rh.l4Addr, rh.stopL4 = tunneltest.ProxyV2Forwarder(t, tlsAddr, netip.MustParseAddr("203.0.113.42"), obs)
		_, l4PortStr, _ := net.SplitHostPort(rh.l4Addr)
		l4Port, _ := strconv.Atoi(l4PortStr)
		h.cfg.Public.Advertise = []string{"https://" + rh.l4Addr}
		h.public.mu.Lock()
		h.public.endpoints = []Endpoint{{URL: "https://" + rh.l4Addr, Kind: "ipv4", Port: l4Port, Scheme: "https"}}
		h.public.mu.Unlock()
	} else if opts.unreachable {
		// Simulate a primary hub inside a private network that cannot be dialed by the entry hub.
		h.cfg.Public.Advertise = []string{"https://127.0.0.1:1"}
		h.public.mu.Lock()
		h.public.endpoints = []Endpoint{{URL: "https://127.0.0.1:1", Kind: "lan", Port: 1, Scheme: "https"}}
		h.public.mu.Unlock()
	} else {
		port, _ := h.tlsPin()
		h.cfg.Public.Advertise = []string{"https://" + tlsAddr}
		h.public.mu.Lock()
		h.public.endpoints = []Endpoint{{URL: "https://" + tlsAddr, Kind: "lan", Port: port, Scheme: "https"}}
		h.public.mu.Unlock()
	}

	h.initMesh(ctx)
	h.mesh.mu.Lock()
	h.mesh.ping = [2]time.Duration{300 * time.Millisecond, 2 * time.Second}
	h.mesh.mu.Unlock()
	h.startMesh(ctx)
	h.startDevices(ctx)

	go func() {
		rh.serveDone <- h.serveHTTP(ctx)
	}()

	// Wait until plaintext listener responds to /api/v1/health.
	eventually(t, 10*time.Second, opts.name+" HTTP ready", func() bool {
		resp, err := http.Get("http://" + plainAddr + "/api/v1/health")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})

	t.Cleanup(func() {
		h.stopPeerLinks()
		cancel()
		select {
		case <-rh.serveDone:
		case <-time.After(10 * time.Second):
			t.Errorf("%s serveHTTP did not exit", opts.name)
		}
	})
	return rh
}

// pairPrimaryToEntry pairs primary and entry so that primary dials outbound to entry (through entry's L4 PROXY v2 forwarder)
// and becomes the primary hub of the mesh group.
func pairPrimaryToEntry(t *testing.T, primary, entry *realTunnelHub) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	code, err := entry.h.newPeerCode(ctx)
	if err != nil {
		t.Fatalf("entry newPeerCode: %v", err)
	}
	if _, err := primary.h.joinPeer(ctx, code.Code); err != nil {
		t.Fatalf("primary joinPeer: %v", err)
	}
	eventually(t, 15*time.Second, "primary-dialed mesh link and mesh view established", func() bool {
		pl := primary.h.peerLinkTo(entry.h.hubID())
		el := entry.h.peerLinkTo(primary.h.hubID())
		return pl != nil && el != nil && primary.h.meshView().reachable(entry.h.hubID())
	})
	if _, err := primary.h.setCenter(ctx, primary.h.hubID(), false); err != nil {
		t.Fatalf("primary setCenter: %v", err)
	}
	eventually(t, 15*time.Second, "entry recognizes primary as center and has primary record", func() bool {
		if !entry.h.isMember() || entry.h.centerID() != primary.h.hubID() {
			return false
		}
		rec := entry.h.recordOf(primary.h.hubID())
		return rec != nil && rec.TLSPort > 0 && rec.FP != "" && entry.h.meshView().reachable(primary.h.hubID())
	})
	pl := primary.h.peerLinkTo(entry.h.hubID())
	el := entry.h.peerLinkTo(primary.h.hubID())
	if pl == nil || el == nil || pl.Dialer != primary.h.hubID() || el.Dialer != primary.h.hubID() {
		t.Fatalf("mesh link must be dialed outbound by primary: primary=%v entry=%v", pl, el)
	}
}

// startPostgresDevicesManager attaches a real Postgres-backed devices.Devices manager to primary over /api/v1/bus.
func startPostgresDevicesManager(t *testing.T, primary *realTunnelHub, pg *db.DB) {
	t.Helper()
	var mu sync.Mutex
	over := false
	logf := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		if !over {
			t.Logf("pg-manager: "+format, args...)
		}
	}
	t.Cleanup(func() { mu.Lock(); over = true; mu.Unlock() })
	host := &busHost{}
	var tok string
	httpClient := &http.Client{Timeout: 15 * time.Second}
	var svc atomic.Pointer[assistant.Service]
	d := devices.New(devices.Options{
		Hub:   host,
		Logf:  logf,
		Store: pg,
		Answer: func(ctx context.Context, machine, method string, params json.RawMessage) (any, bool, error) {
			s := svc.Load()
			if s == nil {
				return nil, false, nil
			}
			if out, ok, err := s.NodeAnswer(ctx, machine, method, params); ok {
				return out, ok, err
			}
			return s.NodeRequest(ctx, machine, method, params)
		},
		Event: func(machine, event string, params json.RawMessage) bool {
			if s := svc.Load(); s != nil {
				return s.NodeEvent(machine, event, params)
			}
			return true
		},
		Detached: func(machine string) {
			if s := svc.Load(); s != nil {
				s.NodeDetached(machine)
			}
		},
		DialRelay: func(ctx context.Context, query string) (devices.Relay, error) {
			return bus.DialAt(ctx, "http://"+primary.plainAddr, tok, httpClient, devicewire.RelayPath, query)
		},
		Connected: func() bool { c := host.client(); return c != nil && c.Peer() != nil },
	})
	a := dialAssistantWithStore(t, primary.h, "http://"+primary.plainAddr, false, pg, func(o *assistant.BusOptions) {
		o.Devices = d
		o.HTTPClient = httpClient
		o.Logf = logf
	})
	tok = a.token
	svc.Store(a.svc)
	host.bh.Store(a.bh)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = d.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		a.stop()
		<-a.done
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("pg-manager did not stop")
		}
	})
	eventually(t, 10*time.Second, "sharing-capable manager connected on primary", func() bool {
		conn, cap := primary.h.shareManagerState(devicesOwner)
		return conn && cap
	})
}

// Test 4 + h2 ALPN / PROXY v2 check: CONNECT to any target other than the primary hub is refused,
// while CONNECT to <primary_hub_id>.persona.invalid:<primary_tls_port> succeeds even on an h2-ALPN TLS listener.
func TestMeshLinkTunnelConnectTargetRefused(t *testing.T) {
	entryCerts := tunneltest.NewCerts(t, "entry.example.test")
	restoreRoots := link.UseRootsForTesting(entryCerts.RootPool)
	defer restoreRoots()

	primary := startRealTunnelHub(t, realTunnelHubOpts{
		id:          hubB,
		name:        "Primary",
		store:       newMeshStore(),
		unreachable: true,
	})
	entry := startRealTunnelHub(t, realTunnelHubOpts{
		id:    hubA,
		name:  "Entry",
		store: newMeshStore(),
		certs: &entryCerts,
	})
	pairPrimaryToEntry(t, primary, entry)

	// Confirm the entry hub's TLS listener negotiates HTTP/2 via ALPN for standard clients (matching production).
	h2Client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			ForceAttemptHTTP2: true,
			TLSClientConfig:   &tls.Config{RootCAs: entryCerts.RootPool, ServerName: "127.0.0.1"},
		},
	}
	resp, err := h2Client.Get("https://" + entry.l4Addr + "/api/v1/health")
	if err != nil {
		t.Fatalf("h2 health via entry: %v", err)
	}
	_ = resp.Body.Close()
	if resp.ProtoMajor != 2 {
		t.Fatalf("expected entry hub TLS listener to negotiate h2 via ALPN, got HTTP/%d.%d", resp.ProtoMajor, resp.ProtoMinor)
	}

	primaryPort, primaryFP := primary.h.tlsPin()
	entryPort, _ := entry.h.tlsPin()
	validTarget := fmt.Sprintf("%s.persona.invalid:%d", hubB, primaryPort)
	wrongPortTarget := fmt.Sprintf("%s.persona.invalid:%d", hubB, primaryPort+1)
	entryTarget := fmt.Sprintf("%s.persona.invalid:%d", hubA, entryPort)

	// No ALPN (matches persona-link proxyDial).
	proxyTLS := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: entryCerts.RootPool, ServerName: "127.0.0.1"}

	refused := []struct {
		name    string
		reqLine string
		host    string
	}{
		{"arbitrary external host", "example.com:443", "example.com:443"},
		{"entry hub synthetic target", entryTarget, entryTarget},
		{"entry hub loopback", entry.tlsAddr, entry.tlsAddr},
		{"primary hub literal IP", primary.tlsAddr, primary.tlsAddr},
		{"primary hub wrong port", wrongPortTarget, wrongPortTarget},
		{"unknown hub synthetic host", fmt.Sprintf("00000000-0000-4000-8000-000000000099.persona.invalid:%d", primaryPort), fmt.Sprintf("00000000-0000-4000-8000-000000000099.persona.invalid:%d", primaryPort)},
		{"host header smuggling", "example.com:443", validTarget},
		{"ipv6 loopback target", fmt.Sprintf("[::1]:%d", primaryPort), fmt.Sprintf("[::1]:%d", primaryPort)},
		{"leading zero port", fmt.Sprintf("%s.persona.invalid:0%d", hubB, primaryPort), fmt.Sprintf("%s.persona.invalid:0%d", hubB, primaryPort)},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			status, conn, _ := tunneltest.Connect(t, entry.l4Addr, proxyTLS, tc.reqLine, tc.host)
			_ = conn.Close()
			if status != http.StatusForbidden {
				t.Fatalf("CONNECT %s (Host: %s) = %d, want 403", tc.reqLine, tc.host, status)
			}
		})
	}

	// CONNECT sent directly to the primary hub (not a member) is refused.
	t.Run("connect on primary hub refused", func(t *testing.T) {
		status, conn, _ := tunneltest.Connect(t, primary.tlsAddr, &tls.Config{InsecureSkipVerify: true}, validTarget, validTarget)
		_ = conn.Close()
		if status != http.StatusForbidden {
			t.Fatalf("CONNECT on primary hub = %d, want 403", status)
		}
	})

	// Plaintext CONNECT to entry hub from a public source is refused.
	t.Run("plaintext connect from public source refused", func(t *testing.T) {
		r := &http.Request{
			Method:     http.MethodConnect,
			Host:       validTarget,
			URL:        &url.URL{Host: validTarget},
			ProtoMajor: 1,
			ProtoMinor: 1,
			RemoteAddr: "203.0.113.55:44444",
			Header:     http.Header{},
		}
		w := newSimpleRecorder()
		entry.h.routes().ServeHTTP(w, r)
		if w.code != http.StatusForbidden {
			t.Fatalf("plaintext public CONNECT = %d, want 403", w.code)
		}
	})

	// Tunneled connections on the primary hub always classify as sourcePublic even if a compromised member
	// supplies a loopback client IP in X-Persona-Peer-Client (master token must be refused on /api/v1/auth/tokens).
	t.Run("compromised member cannot spoof loopback source on tunnel", func(t *testing.T) {
		pipe, status, err := entry.h.openLinkTunnel(context.Background(), hubB, netip.MustParseAddr("127.0.0.1"))
		if err != nil || status != http.StatusSwitchingProtocols {
			t.Fatalf("openLinkTunnel with loopback client IP: status=%d err=%v", status, err)
		}
		defer pipe.Close()
		inner := tls.Client(&pipeNetConn{pipe: pipe}, &tls.Config{
			MinVersion:         tls.VersionTLS12,
			NextProtos:         []string{"http/1.1"},
			ServerName:         hubB + ".persona.invalid",
			InsecureSkipVerify: true,
		})
		if err := inner.Handshake(); err != nil {
			t.Fatalf("inner handshake: %v", err)
		}
		body := `{"name":"spoof","kind":"phone"}`
		reqStr := fmt.Sprintf("POST /api/v1/auth/tokens HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s",
			validTarget, primary.adminToken, len(body), body)
		if _, err := io.WriteString(inner, reqStr); err != nil {
			t.Fatalf("write spoofed auth request: %v", err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(inner), &http.Request{Method: http.MethodPost})
		if err != nil {
			t.Fatalf("read spoofed auth response: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
			t.Fatalf("master token over tunnel with spoofed loopback IP = %d, want 401/403", resp.StatusCode)
		}
	})

	// Valid primary target establishes raw inner TLS tunnel.
	t.Run("connect valid primary target establishes raw inner TLS tunnel", func(t *testing.T) {
		status, conn, br := tunneltest.Connect(t, entry.l4Addr, proxyTLS, validTarget, validTarget)
		defer conn.Close()
		if status != http.StatusOK {
			t.Fatalf("CONNECT %s = %d, want 200", validTarget, status)
		}
		if br.Buffered() != 0 {
			t.Fatalf("proxy sent %d unexpected bytes before inner TLS ClientHello", br.Buffered())
		}
		inner := tls.Client(conn, &tls.Config{
			MinVersion:         tls.VersionTLS12,
			NextProtos:         []string{"http/1.1"},
			ServerName:         hubB + ".persona.invalid",
			InsecureSkipVerify: true,
		})
		if err := inner.Handshake(); err != nil {
			t.Fatalf("inner TLS handshake through mesh tunnel failed: %v", err)
		}
		cs := inner.ConnectionState()
		if len(cs.PeerCertificates) == 0 || link.Pin(cs.PeerCertificates[0]) != primaryFP {
			t.Fatalf("inner TLS presented wrong certificate pin")
		}
		// Inside the tunnel, only link endpoints are exposed; admin and unrelated routes return 404.
		_, _ = io.WriteString(inner, "GET /api/v1/admin/state HTTP/1.1\r\nHost: "+validTarget+"\r\n\r\n")
		resp, err := http.ReadResponse(bufio.NewReader(inner), &http.Request{Method: http.MethodGet})
		if err != nil {
			t.Fatalf("read inner response: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("non-link route /api/v1/admin/state inside tunnel = %d, want 404", resp.StatusCode)
		}
	})
}

// Tests 1 & 3:
// 1) A tampered or substituted certificate on the entry-hub path causes persona-link to fail with pin_mismatch and not connect.
// 3) The entry hub relays only opaque TLS ciphertext and never sees inner plaintext.
func TestMeshLinkTunnelPinMismatchAndOpaqueRelay(t *testing.T) {
	entryCerts := tunneltest.NewCerts(t, "entry.example.test")
	mitmCerts := tunneltest.NewCerts(t, "mitm.example.test")
	restoreRoots := link.UseRootsForTesting(entryCerts.RootPool)
	defer restoreRoots()

	primaryStore := newMeshStore()
	primary := startRealTunnelHub(t, realTunnelHubOpts{
		id:          hubB,
		name:        "Primary",
		store:       primaryStore,
		unreachable: true,
	})
	entry := startRealTunnelHub(t, realTunnelHubOpts{
		id:         hubA,
		name:       "Entry",
		store:      newMeshStore(),
		certs:      &entryCerts,
		tapL4Bytes: true,
	})
	pairPrimaryToEntry(t, primary, entry)

	// Register a link computer on primary and generate a pairing link.
	primary.h.cfg.Machines = []MachineConfig{{ID: "mac-sec", Name: "Mac Sec", Kind: kindLink}}
	primary.h.addMachineLive(primary.h.cfg.Machines[0])
	pairCode, err := primary.h.newPairCode(context.Background(), "mac-sec")
	if err != nil {
		t.Fatalf("newPairCode: %v", err)
	}
	primaryPort, _ := primary.h.tlsPin()
	wantAlt := fmt.Sprintf("https://%s.persona.invalid:%d", hubB, primaryPort)
	if !slices.Contains(pairCode.Alt, wantAlt) {
		t.Fatalf("primary computer pair code missing tunnel alt %q: alt=%v", wantAlt, pairCode.Alt)
	}

	// Subtest 1: Tampered / MITM entry hub that terminates inner TLS with a substituted certificate fails with pin_mismatch.
	t.Run("tampered entry hub cert triggers pin_mismatch and does not connect", func(t *testing.T) {
		var mitmSawHTTP atomic.Bool
		mitmSrv := &http.Server{
			TLSConfig: &tls.Config{
				MinVersion:   tls.VersionTLS12,
				Certificates: []tls.Certificate{entryCerts.Cert},
			},
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodConnect {
					http.Error(w, "method", http.StatusMethodNotAllowed)
					return
				}
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					return
				}
				defer conn.Close()
				_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
				// Malicious entry hub attempts to terminate inner TLS using a substituted certificate.
				inner := tls.Server(conn, &tls.Config{
					MinVersion:   tls.VersionTLS12,
					NextProtos:   []string{"http/1.1"},
					Certificates: []tls.Certificate{mitmCerts.Cert},
				})
				if err := inner.Handshake(); err != nil {
					return
				}
				var buf [64]byte
				if n, _ := inner.Read(buf[:]); n > 0 {
					mitmSawHTTP.Store(true)
				}
			}),
		}
		mitmLn, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() { _ = mitmSrv.ServeTLS(mitmLn, "", "") }()
		t.Cleanup(func() { _ = mitmSrv.Close() })

		linkPath := filepath.Join(t.TempDir(), "link.json")
		if err := link.SetProxy(linkPath, "https://"+mitmLn.Addr().String()); err != nil {
			t.Fatal(err)
		}
		if err := link.SetProxyAlways(linkPath, true); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, err = link.Pair(ctx, pairCode.PairURL, "", "", linkPath)
		if err == nil {
			t.Fatal("pairing succeeded against MITM entry hub with substituted certificate")
		}
		wantPinMsg := i18n.T(i18n.Default, "link-errors.pin_mismatch")
		if got := err.Error(); !strings.Contains(got, wantPinMsg) {
			t.Fatalf("expected pin_mismatch (%q), got: %q", wantPinMsg, got)
		}
		if mitmSawHTTP.Load() {
			t.Fatal("persona-link sent plaintext HTTP data to MITM entry hub after pin mismatch")
		}
		// Pairing token must still be unredeemed on primary hub.
		pt, err := primaryStore.PairTokenByHash(context.Background(), hashToken(pairCode.Token))
		if err != nil || pt == nil || pt.UsedAt != nil {
			t.Fatalf("pair token should remain unused after MITM refusal: pt=%+v err=%v", pt, err)
		}

		// Also verify an already-paired persona-link daemon fails with pin_mismatch and never connects against the MITM entry hub.
		runLinkPath := filepath.Join(t.TempDir(), "link.json")
		_, primaryFP := primary.h.tlsPin()
		pairedCfg := link.Config{
			Hub:         hubB,
			Machine:     "mac-sec",
			FP:          primaryFP,
			Token:       "jd_synthetic_unused_token",
			Endpoints:   []link.Endpoint{{URL: wantAlt, Kind: "name"}},
			Proxy:       "https://" + mitmLn.Addr().String(),
			ProxyAlways: true,
		}
		rawPaired, err := json.Marshal(pairedCfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(runLinkPath, rawPaired, 0o600); err != nil {
			t.Fatal(err)
		}
		runCtx, runCancel := context.WithCancel(context.Background())
		runDone := make(chan struct{})
		var gotPinStatus atomic.Bool
		var gotConnected atomic.Bool
		go func() {
			defer close(runDone)
			_ = link.Run(runCtx, link.Options{
				Path:        runLinkPath,
				Target:      filepath.Join(t.TempDir(), "unused.sock"),
				Version:     "test",
				PingEvery:   300 * time.Millisecond,
				PingTimeout: 2 * time.Second,
				Status: func(s link.Status) {
					if s.State == "connected" {
						gotConnected.Store(true)
					}
					if strings.Contains(s.Error, wantPinMsg) {
						gotPinStatus.Store(true)
					}
				},
			})
		}()
		eventually(t, 10*time.Second, "persona-link reports pin_mismatch against tampered entry hub", gotPinStatus.Load)
		runCancel()
		<-runDone
		if gotConnected.Load() {
			t.Fatal("persona-link connected despite tampered entry-hub certificate")
		}
		if mitmSawHTTP.Load() {
			t.Fatal("persona-link sent link token to MITM entry hub after pin mismatch")
		}
	})

	// Subtest 2: Real entry hub relays only opaque ciphertext; plaintext tokens and payloads never appear on the entry-hub tunnel.
	t.Run("entry hub relays only opaque TLS ciphertext and never sees plaintext", func(t *testing.T) {
		const secretSentinel = "SYNTHETIC_TUNNEL_SECRET_PLAINTEXT_MARKER_94821"
		// Tap raw bytes flowing over the entry hub's peer link (in addition to L4 tap).
		linkPath := filepath.Join(t.TempDir(), "link.json")
		if err := link.SetProxy(linkPath, "https://"+entry.l4Addr); err != nil {
			t.Fatal(err)
		}
		if err := link.SetProxyAlways(linkPath, true); err != nil {
			t.Fatal(err)
		}

		// Record raw bytes sent from entry hub's CONNECT handler to primary hub via an HTTP-level tunnel observer:
		// we inspect the entry hub's peerLink stream bytes through a dedicated probe + full pair flow.
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cfg, err := link.Pair(ctx, pairCode.PairURL, "", "", linkPath)
		if err != nil {
			t.Fatalf("link.Pair through entry hub failed: %v", err)
		}
		if cfg.Token == "" || cfg.Machine != "mac-sec" {
			t.Fatalf("unexpected paired config: %+v", cfg)
		}

		// Verify raw bytes observed on the entry hub's outer L4 path never contain inner plaintext tokens or paths.
		outerBytes := entry.byteTap.String()
		for _, secret := range []string{pairCode.Token, cfg.Token, "/api/v1/auth/tokens", secretSentinel} {
			if strings.Contains(outerBytes, secret) {
				t.Fatalf("secret %q appeared in plaintext on outer entry-hub wire", secret)
			}
		}

		// Also verify directly at the entry-hub CONNECT -> mesh Upgrade boundary that bytes entering the primary-dialed
		// mesh stream are strictly TLS records (0x16 0x03 ... ClientHello) and contain zero HTTP/token plaintext.
		proxyTLS := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: entryCerts.RootPool, ServerName: "127.0.0.1"}
		validTarget := fmt.Sprintf("%s.persona.invalid:%d", hubB, primaryPort)
		status, rawTunnel, _ := tunneltest.Connect(t, entry.l4Addr, proxyTLS, validTarget, validTarget)
		defer rawTunnel.Close()
		if status != http.StatusOK {
			t.Fatalf("CONNECT %s = %d, want 200", validTarget, status)
		}
		var c2sBuf, s2cBuf bytes.Buffer
		tapped := &tapConn{Conn: rawTunnel, writeTap: &c2sBuf, readTap: &s2cBuf}
		inner := tls.Client(tapped, &tls.Config{
			MinVersion:         tls.VersionTLS12,
			NextProtos:         []string{"http/1.1"},
			ServerName:         hubB + ".persona.invalid",
			InsecureSkipVerify: true,
		})
		if err := inner.Handshake(); err != nil {
			t.Fatalf("inner TLS handshake: %v", err)
		}
		reqStr := "GET /api/v1/health?probe=" + secretSentinel + " HTTP/1.1\r\nHost: " + validTarget + "\r\nAuthorization: Bearer " + cfg.Token + "\r\n\r\n"
		if _, err := io.WriteString(inner, reqStr); err != nil {
			t.Fatalf("write inner health: %v", err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(inner), &http.Request{Method: http.MethodGet})
		if err != nil {
			t.Fatalf("read inner health: %v", err)
		}
		respBody, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !bytes.Contains(respBody, []byte(`"ok":true`)) {
			t.Fatalf("inner /api/v1/health = %d %s, want 200 ok", resp.StatusCode, respBody)
		}
		relayedUp := c2sBuf.Bytes()
		relayedDown := s2cBuf.Bytes()
		if len(relayedUp) < 5 || relayedUp[0] != 0x16 || relayedUp[1] != 0x03 {
			t.Fatalf("expected TLS ClientHello record header (0x16 0x03) on entry-hub tunnel, got %x", relayedUp[:min(len(relayedUp), 8)])
		}
		if len(relayedDown) < 5 || relayedDown[0] != 0x16 || relayedDown[1] != 0x03 {
			t.Fatalf("expected TLS ServerHello record header (0x16 0x03) from primary hub, got %x", relayedDown[:min(len(relayedDown), 8)])
		}
		for _, forbidden := range []string{secretSentinel, cfg.Token, "/api/v1/health", "Authorization", "HTTP/1.1 200", `"ok":true`} {
			if bytes.Contains(relayedUp, []byte(forbidden)) || bytes.Contains(relayedDown, []byte(forbidden)) {
				t.Fatalf("inner plaintext %q leaked into entry-hub tunnel bytes", forbidden)
			}
		}
	})
}

type tapConn struct {
	net.Conn
	writeTap *bytes.Buffer
	readTap  *bytes.Buffer
	mu       sync.Mutex
}

func (c *tapConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 && c.readTap != nil {
		c.mu.Lock()
		c.readTap.Write(p[:n])
		c.mu.Unlock()
	}
	return n, err
}

func (c *tapConn) Write(p []byte) (int, error) {
	if c.writeTap != nil {
		c.mu.Lock()
		c.writeTap.Write(p)
		c.mu.Unlock()
	}
	return c.Conn.Write(p)
}

type simpleRecorder struct {
	hdr  http.Header
	code int
	buf  bytes.Buffer
}

func newSimpleRecorder() *simpleRecorder {
	return &simpleRecorder{hdr: make(http.Header), code: http.StatusOK}
}

func (r *simpleRecorder) Header() http.Header         { return r.hdr }
func (r *simpleRecorder) WriteHeader(code int)        { r.code = code }
func (r *simpleRecorder) Write(p []byte) (int, error) { return r.buf.Write(p) }

type pipeNetConn struct{ pipe *nodePipe }

func (p *pipeNetConn) Read(b []byte) (int, error)       { return p.pipe.R.Read(b) }
func (p *pipeNetConn) Write(b []byte) (int, error)      { return p.pipe.W.Write(b) }
func (p *pipeNetConn) Close() error                     { p.pipe.Close(); return nil }
func (p *pipeNetConn) LocalAddr() net.Addr              { return pipeAddr{} }
func (p *pipeNetConn) RemoteAddr() net.Addr             { return pipeAddr{} }
func (p *pipeNetConn) SetDeadline(time.Time) error      { return nil }
func (p *pipeNetConn) SetReadDeadline(time.Time) error  { return nil }
func (p *pipeNetConn) SetWriteDeadline(time.Time) error { return nil }

// Tests 2 & 5 (Real Postgres 18):
// End-to-end: Mac paired through entry hub (CA ECDSA TLS + h2 ALPN + L4 PROXY v2) over primary-dialed mesh link
// becomes a direct known computer on primary, gets ShareAuthority, admin claim + catalog + preview + create + public page work,
// existing via= phone relay still works, and deleting the computer on primary invalidates old public share links (404).
func TestMeshLinkTunnelEndToEndSharingAndDeletionPostgres(t *testing.T) {
	pg := setupTestDB(t)
	entryCerts := tunneltest.NewCerts(t, "entry.example.test")
	restoreRoots := link.UseRootsForTesting(entryCerts.RootPool)
	defer restoreRoots()

	const shareOrigin = "http://share.example.test:18081"
	primary := startRealTunnelHub(t, realTunnelHubOpts{
		id:            hubB,
		name:          "Primary",
		store:         pg,
		sharingOrigin: shareOrigin,
		unreachable:   true,
	})
	entry := startRealTunnelHub(t, realTunnelHubOpts{
		id:    hubA,
		name:  "Entry",
		store: newMeshStore(),
		certs: &entryCerts,
	})
	startPostgresDevicesManager(t, primary, pg)
	pairPrimaryToEntry(t, primary, entry)

	// Set up an admin session on primary hub (loopback).
	adminHTTP := &http.Client{Timeout: 15 * time.Second}
	var adminCookie *http.Cookie
	var adminCSRF string
	adminReq := func(method, path, body string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequest(method, "http://"+primary.plainAddr+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://"+primary.plainAddr)
		if adminCookie != nil {
			req.AddCookie(adminCookie)
		}
		if adminCSRF != "" && method != http.MethodGet && method != http.MethodHead {
			req.Header.Set("X-Persona-CSRF", adminCSRF)
		}
		resp, err := adminHTTP.Do(req)
		if err != nil {
			t.Fatalf("admin %s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		for _, ck := range resp.Cookies() {
			if strings.Contains(ck.Name, "admin") {
				adminCookie = ck
			}
		}
		b, _ := io.ReadAll(resp.Body)
		if csrf := resp.Header.Get("X-Persona-CSRF"); csrf != "" {
			adminCSRF = csrf
		}
		return resp.StatusCode, b
	}
	setupCodeReq, err := http.NewRequest(http.MethodPost, "http://"+primary.plainAddr+"/api/v1/admin/setup-code", nil)
	if err != nil {
		t.Fatal(err)
	}
	setupCodeReq.Header = http.Header{"Authorization": {"Bearer " + primary.adminToken}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
	setupCodeResp, err := adminHTTP.Do(setupCodeReq)
	if err != nil {
		t.Fatalf("admin setup-code: %v", err)
	}
	setupCodeRaw, _ := io.ReadAll(setupCodeResp.Body)
	_ = setupCodeResp.Body.Close()
	if setupCodeResp.StatusCode != http.StatusOK {
		t.Fatalf("admin setup-code: %d %s", setupCodeResp.StatusCode, setupCodeRaw)
	}
	var setupCode struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(setupCodeRaw, &setupCode); err != nil || setupCode.Code == "" {
		t.Fatalf("decode setup-code: %v %s", err, setupCodeRaw)
	}
	if code, b := adminReq(http.MethodPost, "/api/v1/admin/setup", fmt.Sprintf(`{"password":"synthetic-admin-password-123","setup_code":%q}`, setupCode.Code)); code != http.StatusOK {
		t.Fatalf("admin setup: %d %s", code, b)
	}
	if code, b := adminReq(http.MethodGet, "/api/v1/admin/state", ""); code != http.StatusOK {
		t.Fatalf("admin state: %d %s", code, b)
	} else {
		var st struct {
			CSRF string `json:"csrf"`
		}
		_ = json.Unmarshal(b, &st)
		if st.CSRF != "" {
			adminCSRF = st.CSRF
		}
	}

	// 1. Add the Mac on the primary hub (kind=link) and generate its pairing link.
	const machineID = "mac-tunnel"
	const sessionID = "agy-e1000000-0000-4000-8000-000000000001"
	if code, b := adminReq(http.MethodPost, "/api/v1/admin/machines", `{"id":"`+machineID+`","name":"Tunnel Mac","kind":"link"}`); code != http.StatusOK {
		t.Fatalf("admin add machine: %d %s", code, b)
	}
	code, pairRaw := adminReq(http.MethodPost, "/api/v1/admin/machines/"+machineID+"/link-pair", "")
	if code != http.StatusOK {
		t.Fatalf("admin link-pair: %d %s", code, pairRaw)
	}
	var pc pairCode
	if err := json.Unmarshal(pairRaw, &pc); err != nil || pc.PairURL == "" {
		t.Fatalf("decode pairCode: %v (%s)", err, pairRaw)
	}
	if len(pc.Via) != 0 {
		t.Fatalf("computer pair code must not include via: %v", pc.Via)
	}

	// 2. Start fake resident node on the Mac and pair + run unmodified persona-link with --proxy + --proxy-always.
	nodeSock, _ := tunneltest.ResidentNode(t, "uid-mac-tunnel", sessionID, "Tunnel Antigravity Session", []string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:00:00Z","content":"<USER_REQUEST>\nDirect question\n</USER_REQUEST>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","content":"Synthetic tunnel share reply"}`,
	})
	linkPath := filepath.Join(t.TempDir(), "link.json")
	if err := link.SetProxy(linkPath, "https://"+entry.l4Addr); err != nil {
		t.Fatal(err)
	}
	if err := link.SetProxyAlways(linkPath, true); err != nil {
		t.Fatal(err)
	}
	pairCtx, pairCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer pairCancel()
	if _, err := link.Pair(pairCtx, pc.PairURL, "", "", linkPath); err != nil {
		t.Fatalf("link.Pair via entry hub tunnel failed: %v", err)
	}
	linkCtx, linkCancel := context.WithCancel(context.Background())
	linkDone := make(chan struct{})
	var lastStatus atomic.Value
	go func() {
		defer close(linkDone)
		_ = link.Run(linkCtx, link.Options{
			Path:        linkPath,
			Target:      nodeSock,
			Version:     "test",
			PingEvery:   300 * time.Millisecond,
			PingTimeout: 2 * time.Second,
			Status:      func(s link.Status) { lastStatus.Store(s) },
		})
	}()
	t.Cleanup(func() {
		linkCancel()
		<-linkDone
	})

	// 3. Create an owner subject and enroll a phone credential on primary hub.
	code, subRaw := adminReq(http.MethodPost, "/api/v1/admin/owner-subjects", `{"label":"Owner","reason":"E1 e2e test"}`)
	if code != http.StatusCreated {
		t.Fatalf("create owner subject: %d %s", code, subRaw)
	}
	var sub struct {
		OwnerSubject string `json:"owner_subject"`
	}
	if err := json.Unmarshal(subRaw, &sub); err != nil || sub.OwnerSubject == "" {
		t.Fatalf("decode owner subject: %v %s", err, subRaw)
	}
	phoneToken := "jd_" + randomHex(24)
	phoneCredID := "dev_" + randomHex(6)
	if err := pg.CreateDeviceToken(context.Background(), db.DeviceToken{
		ID: phoneCredID, Name: "Phone", Kind: "phone", Role: roleFull,
	}, hashToken(phoneToken)); err != nil {
		t.Fatalf("create phone token: %v", err)
	}
	if code, b := adminReq(http.MethodPut, "/api/v1/admin/devices/"+phoneCredID+"/owner",
		fmt.Sprintf(`{"owner_subject":%q,"expected_revision":0,"reason":"Enroll phone"}`, sub.OwnerSubject)); code != http.StatusOK {
		t.Fatalf("enroll phone owner: %d %s", code, b)
	}

	// Wait until mac-tunnel is online as a direct known computer on primary and its session is listed.
	phoneViaEntry := &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			ForceAttemptHTTP2: true,
			TLSClientConfig:   &tls.Config{RootCAs: entryCerts.RootPool, ServerName: "127.0.0.1"},
		},
	}
	phoneDo := func(baseURL string, client *http.Client, method, path, body string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequest(method, baseURL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header = http.Header{"Authorization": {"Bearer " + phoneToken}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
		req.Header.Set(ManagerHeader, devicesOwner)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("phone %s %s%s: %v", method, baseURL, path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}

	eventually(t, 20*time.Second, "mac-tunnel online directly on primary with session", func() bool {
		code, b := phoneDo("http://"+primary.plainAddr, adminHTTP, http.MethodGet, "/api/v1/machines", "")
		if code != http.StatusOK {
			return false
		}
		var out struct {
			Machines []proto.Machine `json:"machines"`
		}
		if json.Unmarshal(b, &out) != nil {
			return false
		}
		var found *proto.Machine
		for i := range out.Machines {
			if out.Machines[i].ID == machineID {
				found = &out.Machines[i]
				break
			}
		}
		if found == nil || !found.Online || found.HubID != hubB || found.Route == nil || found.Route.Via != kindLink {
			return false
		}
		code, sb := phoneDo("http://"+primary.plainAddr, adminHTTP, http.MethodGet, "/api/v1/sessions", "")
		return code == http.StatusOK && strings.Contains(string(sb), sessionID)
	})

	// Confirm ShareAuthority was issued on primary for mac-tunnel.
	route, err := pg.ShareRouting(context.Background(), hubB, machineID, devicesOwner)
	if err != nil || route.Authority.Machine != machineID || route.Authority.Generation == "" {
		t.Fatalf("expected valid ShareAuthority on primary for %s: route=%+v err=%v", machineID, route, err)
	}

	// 4. Admin claim on primary hub (list sessions -> inspect -> attribute owner).
	code, adminSessRaw := adminReq(http.MethodGet, "/api/v1/admin/sessions?machine_id="+machineID, "")
	if code != http.StatusOK || !strings.Contains(string(adminSessRaw), sessionID) {
		t.Fatalf("admin list sessions: %d %s", code, adminSessRaw)
	}
	code, inspRaw := adminReq(http.MethodGet, "/api/v1/admin/sessions/"+machineID+"/"+sessionID+"/ownership-inspection", "")
	if code != http.StatusOK {
		t.Fatalf("admin ownership-inspection: %d %s", code, inspRaw)
	}
	var insp struct {
		VerificationID      string                          `json:"verification_id"`
		VerificationVersion string                          `json:"verification_version"`
		Complete            bool                            `json:"complete"`
		MessageCount        int                             `json:"message_count"`
		Preview             []devicewire.PublicShareMessage `json:"preview"`
	}
	if err := json.Unmarshal(inspRaw, &insp); err != nil || !insp.Complete || insp.MessageCount != 2 || len(insp.Preview) != 2 {
		t.Fatalf("unexpected inspection: %v %s", err, inspRaw)
	}
	if insp.Preview[0].Role != devicewire.PublicShareRoleUser || insp.Preview[0].Text != "Direct question" ||
		insp.Preview[1].Role != devicewire.PublicShareRoleAssistant || insp.Preview[1].Text != "Synthetic tunnel share reply" {
		t.Fatalf("unexpected inspection preview order/content: %+v", insp.Preview)
	}
	if insp.Preview[0].ID == "" || insp.Preview[1].ID == "" || insp.Preview[0].ID == insp.Preview[1].ID {
		t.Fatalf("expected distinct non-empty inspection preview message_ids, got %+v", insp.Preview)
	}
	claimBody := fmt.Sprintf(`{"verification_id":%q,"verification_version":%q,"owner_subject":%q,"expected_owner_revision":0,"confirmed":true,"reason":"Claim tunnel Mac session"}`,
		insp.VerificationID, insp.VerificationVersion, sub.OwnerSubject)
	if code, b := adminReq(http.MethodPost, "/api/v1/admin/sessions/"+machineID+"/"+sessionID+"/owner", claimBody); code != http.StatusOK {
		t.Fatalf("admin claim session: %d %s", code, b)
	}

	// 5. Phone uses via= relay through the entry hub (same L4 PROXY v2 + h2 TLS + primary-dialed mesh link!)
	//    to verify existing via= phone relay still works AND drives catalog / preview / create.
	entryBase := "https://" + entry.l4Addr
	if code, b := phoneDo(entryBase, phoneViaEntry, http.MethodGet, "/api/v1/machines", ""); code != http.StatusOK || !strings.Contains(string(b), machineID) {
		t.Fatalf("via= phone GET /api/v1/machines: %d %s", code, b)
	}
	code, catRaw := phoneDo(entryBase, phoneViaEntry, http.MethodGet, "/api/v1/sessions/"+machineID+"/"+sessionID+"/share-catalog?limit=100", "")
	if code != http.StatusOK {
		t.Fatalf("share-catalog via entry hub: %d %s", code, catRaw)
	}
	var cat struct {
		CanShare        bool   `json:"can_share"`
		SnapshotID      string `json:"snapshot_id"`
		SnapshotVersion string `json:"snapshot_version"`
		TotalMessages   int    `json:"total_messages"`
	}
	if err := json.Unmarshal(catRaw, &cat); err != nil || !cat.CanShare || cat.TotalMessages != 2 {
		t.Fatalf("unexpected share-catalog: %v %s", err, catRaw)
	}

	previewBody := fmt.Sprintf(`{"operation":"create","snapshot_id":%q,"snapshot_version":%q,"selection":{"mode":"all"},"include_future":false,"show_tools":false,"expires_in_days":3}`,
		cat.SnapshotID, cat.SnapshotVersion)
	code, prevRaw := phoneDo(entryBase, phoneViaEntry, http.MethodPost, "/api/v1/sessions/"+machineID+"/"+sessionID+"/share-preview", previewBody)
	if code != http.StatusOK {
		t.Fatalf("share-preview: %d %s", code, prevRaw)
	}
	var prev struct {
		PreviewID                    string `json:"preview_id"`
		SelectedCount                int    `json:"selected_count"`
		RequiresInsecureTransportAck bool   `json:"requires_insecure_transport_ack"`
	}
	if err := json.Unmarshal(prevRaw, &prev); err != nil || prev.PreviewID == "" || prev.SelectedCount != 2 {
		t.Fatalf("decode share-preview: %v %s", err, prevRaw)
	}

	createBody := fmt.Sprintf(`{"client_request_id":"11111111-1111-4111-8111-111111111111","machine":%q,"session_id":%q,"snapshot_id":%q,"snapshot_version":%q,"selection":{"mode":"all"},"include_future":false,"show_tools":false,"expires_in_days":3,"acknowledgement":{"sensitive_content":true,"policy_version":1,"preview_id":%q,"insecure_transport":%t}}`,
		machineID, sessionID, cat.SnapshotID, cat.SnapshotVersion, prev.PreviewID, prev.RequiresInsecureTransportAck)
	code, createRaw := phoneDo(entryBase, phoneViaEntry, http.MethodPost, "/api/v1/agent-shares", createBody)
	if code != http.StatusCreated {
		t.Fatalf("create agent-share: %d %s", code, createRaw)
	}
	var created struct {
		PublicURL string `json:"public_url"`
	}
	if err := json.Unmarshal(createRaw, &created); err != nil || created.PublicURL == "" {
		t.Fatalf("decode created share: %v %s", err, createRaw)
	}
	pubURL, err := url.Parse(created.PublicURL)
	if err != nil {
		t.Fatalf("parse public_url %q: %v", created.PublicURL, err)
	}
	shareToken := strings.TrimPrefix(pubURL.Path, "/share/")
	if shareToken == "" || shareToken == pubURL.Path {
		t.Fatalf("unexpected public_url path: %s", created.PublicURL)
	}

	// 6. Public page and public API are readable on primary's sharing.public_origin.
	fetchPublic := func(path string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, "http://"+primary.plainAddr+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = pubURL.Host
		resp, err := adminHTTP.Do(req)
		if err != nil {
			t.Fatalf("public GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}
	if code, b := fetchPublic("/share/" + shareToken); code != http.StatusOK || !strings.Contains(string(b), "share-viewer") {
		t.Fatalf("public share page: %d %s", code, b)
	}
	if code, b := fetchPublic("/api/public/agent-shares/" + shareToken); code != http.StatusOK ||
		!strings.Contains(string(b), "Direct question") || !strings.Contains(string(b), "Synthetic tunnel share reply") {
		t.Fatalf("public share API: %d %s", code, b)
	}

	// 7. Test 2: Deleting the computer on the primary hub makes its old public share link stop working (404)
	//    and revokes its live Persona Link connection.
	if code, b := adminReq(http.MethodDelete, "/api/v1/admin/machines/"+machineID, ""); code != http.StatusOK {
		t.Fatalf("delete machine on primary: %d %s", code, b)
	}
	if code, b := fetchPublic("/api/public/agent-shares/" + shareToken); code != http.StatusNotFound {
		t.Fatalf("public share API after deleting computer = %d (%s), want 404", code, b)
	}
	eventually(t, 10*time.Second, "persona-link disconnected after computer deletion", func() bool {
		s, ok := lastStatus.Load().(link.Status)
		return ok && s.State != "connected"
	})
}

func startMeshDevicesManager(t *testing.T, primary *realTunnelHub, store *meshStore) {
	t.Helper()
	if primary.h.busStore() == nil {
		primary.h.bus.idents = &memIdents{}
	}
	var mu sync.Mutex
	over := false
	logf := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		if !over {
			t.Logf("mesh-manager: "+format, args...)
		}
	}
	t.Cleanup(func() { mu.Lock(); over = true; mu.Unlock() })
	host := &busHost{}
	var tok string
	httpClient := &http.Client{Timeout: 15 * time.Second}
	var svc atomic.Pointer[assistant.Service]
	d := devices.New(devices.Options{
		Hub:   host,
		Logf:  logf,
		Store: store,
		Answer: func(ctx context.Context, machine, method string, params json.RawMessage) (any, bool, error) {
			s := svc.Load()
			if s == nil {
				return nil, false, nil
			}
			if out, ok, err := s.NodeAnswer(ctx, machine, method, params); ok {
				return out, ok, err
			}
			return s.NodeRequest(ctx, machine, method, params)
		},
		Event: func(machine, event string, params json.RawMessage) bool {
			if s := svc.Load(); s != nil {
				return s.NodeEvent(machine, event, params)
			}
			return true
		},
		Detached: func(machine string) {
			if s := svc.Load(); s != nil {
				s.NodeDetached(machine)
			}
		},
		DialRelay: func(ctx context.Context, query string) (devices.Relay, error) {
			return bus.DialAt(ctx, "http://"+primary.plainAddr, tok, httpClient, devicewire.RelayPath, query)
		},
		Connected: func() bool { c := host.client(); return c != nil && c.Peer() != nil },
	})
	a := dialAssistant(t, primary.h, "http://"+primary.plainAddr, false, func(o *assistant.BusOptions) {
		o.Devices = d
		o.HTTPClient = httpClient
		o.Logf = logf
	})
	tok = a.token
	svc.Store(a.svc)
	host.bh.Store(a.bh)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = d.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		a.stop()
		<-a.done
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("mesh-manager did not stop")
		}
	})
	eventually(t, 10*time.Second, "devices manager connected on primary", func() bool {
		return primary.h.busConnOf(devicesOwner) != nil
	})
}

func tunnelSlotCounts(h *Hub) (entryN, entryIPs, primaryTotal int) {
	h.tunnel.Mu.Lock()
	defer h.tunnel.Mu.Unlock()
	return h.tunnel.EntryN, len(h.tunnel.EntryByIP), h.tunnel.Total
}

func TestAcquireEntryTunnelSlotCaps(t *testing.T) {
	h := &Hub{}
	var releases []func()
	// Fill the member's global cap (64) across 16 distinct client source keys (4 each).
	numClients := maxLinkTunnelsPerMember / maxLinkTunnelsPerIP
	for i := range numClients {
		key := fmt.Sprintf("203.0.113.%d", i+1)
		for j := range maxLinkTunnelsPerIP {
			rel, status, ok := h.acquireEntryTunnelSlot(key)
			if !ok || status != 0 || rel == nil {
				t.Fatalf("client %s slot %d/%d failed: status=%d ok=%v", key, j+1, maxLinkTunnelsPerIP, status, ok)
			}
			releases = append(releases, rel)
		}
		// One extra slot from the same client hits the per-IP cap (429).
		if _, status, ok := h.acquireEntryTunnelSlot(key); ok || status != http.StatusTooManyRequests {
			t.Fatalf("client %s over per-IP cap: status=%d ok=%v, want 429 false", key, status, ok)
		}
	}
	// A fresh distinct client hits the global member cap (503).
	if _, status, ok := h.acquireEntryTunnelSlot("198.51.100.1"); ok || status != http.StatusServiceUnavailable {
		t.Fatalf("fresh client over global cap: status=%d ok=%v, want 503 false", status, ok)
	}
	// Releasing one slot frees room for a new client; double release is a no-op.
	releases[0]()
	releases[0]()
	relNew, status, ok := h.acquireEntryTunnelSlot("198.51.100.1")
	if !ok || status != 0 {
		t.Fatalf("fresh client after 1 release: status=%d ok=%v, want ok", status, ok)
	}
	releases = append(releases[1:], relNew)
	for _, rel := range releases {
		rel()
	}
	en, ips, _ := tunnelSlotCounts(h)
	if en != 0 || ips != 0 {
		t.Fatalf("after releasing all slots: entryN=%d entryIPs=%d, want 0 0", en, ips)
	}
}

// Availability hardening tests:
// 1) Entry hub enforces a per-client-IP cap (after PROXY protocol v2) so one IP filling its cap cannot starve another IP.
// 2) Primary hub's in-memory tunnel server does not allow unauthenticated or non-long-lived requests to hold a slot idle.
// 3) An already-paired computer's link + node stream stay connected past the short pre-auth timeout even while another IP saturates its cap.
func TestMeshLinkTunnelAvailabilityHardening(t *testing.T) {
	entryCerts := tunneltest.NewCerts(t, "entry.example.test")
	restoreRoots := link.UseRootsForTesting(entryCerts.RootPool)
	defer restoreRoots()

	primaryStore := newMeshStore()
	primary := startRealTunnelHub(t, realTunnelHubOpts{
		id:          hubB,
		name:        "Primary",
		store:       primaryStore,
		unreachable: true,
	})
	entry := startRealTunnelHub(t, realTunnelHubOpts{
		id:    hubA,
		name:  "Entry",
		store: newMeshStore(),
		certs: &entryCerts,
	})
	startMeshDevicesManager(t, primary, primaryStore)
	pairPrimaryToEntry(t, primary, entry)

	primaryPort, primaryFP := primary.h.tlsPin()
	validTarget := fmt.Sprintf("%s.persona.invalid:%d", hubB, primaryPort)
	proxyTLS := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: entryCerts.RootPool, ServerName: "127.0.0.1"}

	// Separate L4 PROXY protocol v2 forwarders carrying distinct client IPs to the same entry hub TLS listener.
	attackerV4Addr, _ := tunneltest.ProxyV2Forwarder(t, entry.tlsAddr, netip.MustParseAddr("203.0.113.10"), nil)
	otherV4Addr, _ := tunneltest.ProxyV2Forwarder(t, entry.tlsAddr, netip.MustParseAddr("203.0.113.11"), nil)
	attackerV6AAddr, _ := tunneltest.ProxyV2Forwarder(t, entry.tlsAddr, netip.MustParseAddr("2001:db8:1::1"), nil)
	attackerV6BAddr, _ := tunneltest.ProxyV2Forwarder(t, entry.tlsAddr, netip.MustParseAddr("2001:db8:1::2"), nil)
	otherV6Addr, _ := tunneltest.ProxyV2Forwarder(t, entry.tlsAddr, netip.MustParseAddr("2001:db8:2::1"), nil)

	checkInnerHealth := func(t *testing.T, addr string) {
		t.Helper()
		status, _, conn, _ := tunneltest.ConnectResp(t, addr, proxyTLS, validTarget, validTarget)
		defer conn.Close()
		if status != http.StatusOK {
			t.Fatalf("CONNECT via %s = %d, want 200", addr, status)
		}
		inner := tls.Client(conn, &tls.Config{
			MinVersion:         tls.VersionTLS12,
			NextProtos:         []string{"http/1.1"},
			ServerName:         hubB + ".persona.invalid",
			InsecureSkipVerify: true,
		})
		if err := inner.Handshake(); err != nil {
			t.Fatalf("inner TLS handshake via %s: %v", addr, err)
		}
		if cs := inner.ConnectionState(); len(cs.PeerCertificates) == 0 || link.Pin(cs.PeerCertificates[0]) != primaryFP {
			t.Fatalf("wrong primary pin")
		}
		if _, err := io.WriteString(inner, "GET /api/v1/health HTTP/1.1\r\nHost: "+validTarget+"\r\n\r\n"); err != nil {
			t.Fatalf("write health via %s: %v", addr, err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(inner), &http.Request{Method: http.MethodGet})
		if err != nil {
			t.Fatalf("read health via %s: %v", addr, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("inner /api/v1/health via %s = %d, want 200", addr, resp.StatusCode)
		}
	}

	t.Run("per-client IP cap via PROXY protocol v2 isolates one IP from another", func(t *testing.T) {
		var held []net.Conn
		closeHeld := func() {
			for _, c := range held {
				_ = c.Close()
			}
			held = nil
		}
		defer closeHeld()

		// Fill attacker IPv4's per-IP cap.
		for i := range maxLinkTunnelsPerIP {
			status, _, conn, _ := tunneltest.ConnectResp(t, attackerV4Addr, proxyTLS, validTarget, validTarget)
			if status != http.StatusOK {
				_ = conn.Close()
				t.Fatalf("attacker IPv4 tunnel %d/%d = %d, want 200", i+1, maxLinkTunnelsPerIP, status)
			}
			held = append(held, conn)
		}
		if entryN, entryIPs, _ := tunnelSlotCounts(entry.h); entryN != maxLinkTunnelsPerIP || entryIPs != 1 {
			t.Fatalf("entry active tunnels = %d (%d IPs), want %d (1 IP)", entryN, entryIPs, maxLinkTunnelsPerIP)
		}

		// 5th concurrent tunnel from the same IPv4 must be refused with 429 + Retry-After.
		status, hdr, conn, _ := tunneltest.ConnectResp(t, attackerV4Addr, proxyTLS, validTarget, validTarget)
		_ = conn.Close()
		if status != http.StatusTooManyRequests {
			t.Fatalf("over-cap CONNECT from same IPv4 = %d, want 429", status)
		}
		if retry := strings.TrimSpace(hdr.Get("Retry-After")); retry == "" {
			t.Fatalf("over-cap CONNECT (%d) missing Retry-After header", status)
		}

		// A different IPv4 is completely unaffected while attacker IPv4 holds its cap.
		checkInnerHealth(t, otherV4Addr)

		// IPv6 clients are grouped by /64: filling via ::1 refuses ::2 in the same /64, while another /64 succeeds.
		for i := range maxLinkTunnelsPerIP {
			status, _, conn, _ := tunneltest.ConnectResp(t, attackerV6AAddr, proxyTLS, validTarget, validTarget)
			if status != http.StatusOK {
				_ = conn.Close()
				t.Fatalf("attacker IPv6 tunnel %d/%d = %d, want 200", i+1, maxLinkTunnelsPerIP, status)
			}
			held = append(held, conn)
		}
		status, hdr, conn, _ = tunneltest.ConnectResp(t, attackerV6BAddr, proxyTLS, validTarget, validTarget)
		_ = conn.Close()
		if status != http.StatusTooManyRequests {
			t.Fatalf("over-cap CONNECT from same IPv6 /64 = %d, want 429", status)
		}
		if retry := strings.TrimSpace(hdr.Get("Retry-After")); retry == "" {
			t.Fatalf("over-cap IPv6 /64 CONNECT (%d) missing Retry-After header", status)
		}
		checkInnerHealth(t, otherV6Addr)

		// Releasing attacker tunnels frees all slots and lets attacker IPv4 connect again.
		closeHeld()
		eventually(t, 3*time.Second, "entry and primary tunnel slots released after closing held tunnels", func() bool {
			en, ips, _ := tunnelSlotCounts(entry.h)
			_, _, pt := tunnelSlotCounts(primary.h)
			return en == 0 && ips == 0 && pt == 0
		})
		checkInnerHealth(t, attackerV4Addr)
		eventually(t, 3*time.Second, "slots released after recovery health check", func() bool {
			en, ips, _ := tunnelSlotCounts(entry.h)
			_, _, pt := tunnelSlotCounts(primary.h)
			return en == 0 && ips == 0 && pt == 0
		})
	})

	t.Run("unauthenticated idle tunneled connections close and release slots quickly", func(t *testing.T) {
		// Case 1: GET /api/v1/health with Connection: keep-alive must NOT idle for 120s.
		status, _, conn, _ := tunneltest.ConnectResp(t, otherV4Addr, proxyTLS, validTarget, validTarget)
		if status != http.StatusOK {
			_ = conn.Close()
			t.Fatalf("CONNECT for keep-alive health = %d, want 200", status)
		}
		defer conn.Close()
		inner := tls.Client(conn, &tls.Config{
			MinVersion:         tls.VersionTLS12,
			NextProtos:         []string{"http/1.1"},
			ServerName:         hubB + ".persona.invalid",
			InsecureSkipVerify: true,
		})
		if err := inner.Handshake(); err != nil {
			t.Fatalf("inner TLS handshake: %v", err)
		}
		if _, err := io.WriteString(inner, "GET /api/v1/health HTTP/1.1\r\nHost: "+validTarget+"\r\nConnection: keep-alive\r\n\r\n"); err != nil {
			t.Fatalf("write health: %v", err)
		}
		br := bufio.NewReader(inner)
		resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
		if err != nil {
			t.Fatalf("read health: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("health status = %d, want 200", resp.StatusCode)
		}
		if !resp.Close {
			t.Fatalf("expected primary tunnel server to send Connection: close on non-upgrade health response")
		}
		_ = inner.SetReadDeadline(time.Now().Add(2 * time.Second))
		var one [1]byte
		if n, err := br.Read(one[:]); err == nil || n > 0 {
			t.Fatalf("expected server to close tunneled health connection immediately, read n=%d err=%v", n, err)
		}
		eventually(t, 2*time.Second, "slots released immediately after /api/v1/health response", func() bool {
			en, ips, _ := tunnelSlotCounts(entry.h)
			_, _, pt := tunnelSlotCounts(primary.h)
			return en == 0 && ips == 0 && pt == 0
		})

		// Case 2: unauthenticated GET /api/v1/link (401) with Connection: keep-alive also closes immediately.
		status, _, conn401, _ := tunneltest.ConnectResp(t, otherV4Addr, proxyTLS, validTarget, validTarget)
		if status != http.StatusOK {
			_ = conn401.Close()
			t.Fatalf("CONNECT for unauth link = %d, want 200", status)
		}
		defer conn401.Close()
		inner401 := tls.Client(conn401, &tls.Config{
			MinVersion:         tls.VersionTLS12,
			NextProtos:         []string{"http/1.1"},
			ServerName:         hubB + ".persona.invalid",
			InsecureSkipVerify: true,
		})
		if err := inner401.Handshake(); err != nil {
			t.Fatalf("inner401 TLS handshake: %v", err)
		}
		if _, err := io.WriteString(inner401, "GET "+link.Path+" HTTP/1.1\r\nHost: "+validTarget+"\r\nConnection: keep-alive\r\n\r\n"); err != nil {
			t.Fatalf("write unauth link: %v", err)
		}
		br401 := bufio.NewReader(inner401)
		resp401, err := http.ReadResponse(br401, &http.Request{Method: http.MethodGet})
		if err != nil {
			t.Fatalf("read unauth link: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp401.Body)
		_ = resp401.Body.Close()
		if resp401.StatusCode != http.StatusUnauthorized || !resp401.Close {
			t.Fatalf("unauth /api/v1/link = %d close=%v, want 401 close=true", resp401.StatusCode, resp401.Close)
		}
		eventually(t, 2*time.Second, "slots released immediately after 401 /api/v1/link", func() bool {
			en, ips, _ := tunnelSlotCounts(entry.h)
			_, _, pt := tunnelSlotCounts(primary.h)
			return en == 0 && ips == 0 && pt == 0
		})

		// Case 3 & 4 (concurrent): idle after inner TLS before sending HTTP headers, and idle right after CONNECT before TLS.
		// Both must be closed by primary within the short pre-auth timeout (< 7s; old server waited 10s).
		status, _, connPreHdr, _ := tunneltest.ConnectResp(t, otherV4Addr, proxyTLS, validTarget, validTarget)
		if status != http.StatusOK {
			_ = connPreHdr.Close()
			t.Fatalf("CONNECT for pre-header idle = %d, want 200", status)
		}
		defer connPreHdr.Close()
		innerPreHdr := tls.Client(connPreHdr, &tls.Config{
			MinVersion:         tls.VersionTLS12,
			NextProtos:         []string{"http/1.1"},
			ServerName:         hubB + ".persona.invalid",
			InsecureSkipVerify: true,
		})
		if err := innerPreHdr.Handshake(); err != nil {
			t.Fatalf("pre-header inner TLS handshake: %v", err)
		}

		status, _, connPreTLS, _ := tunneltest.ConnectResp(t, otherV4Addr, proxyTLS, validTarget, validTarget)
		if status != http.StatusOK {
			_ = connPreTLS.Close()
			t.Fatalf("CONNECT for pre-TLS idle = %d, want 200", status)
		}
		defer connPreTLS.Close()

		// Confirm both slots are currently held, then verify primary closes both and releases slots within 7s.
		if en, _, _ := tunnelSlotCounts(entry.h); en != 2 {
			t.Fatalf("expected 2 held pre-auth idle tunnels on entry, got %d", en)
		}
		eventually(t, 7*time.Second, "pre-TLS and pre-header idle tunnels closed and slots released", func() bool {
			en, ips, _ := tunnelSlotCounts(entry.h)
			_, _, pt := tunnelSlotCounts(primary.h)
			return en == 0 && ips == 0 && pt == 0
		})
	})

	t.Run("paired computer link stays connected past short timeout while another IP fills its cap", func(t *testing.T) {
		const machineID = "mac-hardened"
		const sessionID = "sess-hardened-01"
		primary.h.cfg.Machines = []MachineConfig{{ID: machineID, Name: "Mac Hardened", Kind: kindLink}}
		primary.h.addMachineLive(primary.h.cfg.Machines[0])
		pairCode, err := primary.h.newPairCode(context.Background(), machineID)
		if err != nil {
			t.Fatalf("newPairCode: %v", err)
		}

		macProxyAddr, _ := tunneltest.ProxyV2Forwarder(t, entry.tlsAddr, netip.MustParseAddr("203.0.113.20"), nil)
		linkPath := filepath.Join(t.TempDir(), "link.json")
		if err := link.SetProxy(linkPath, "https://"+macProxyAddr); err != nil {
			t.Fatalf("set proxy: %v", err)
		}
		if err := link.SetProxyAlways(linkPath, true); err != nil {
			t.Fatalf("set proxy always: %v", err)
		}
		if _, err := link.Pair(context.Background(), pairCode.PairURL, machineID, "Mac Hardened", linkPath); err != nil {
			t.Fatalf("link.Pair via tunnel: %v", err)
		}

		sockPath, gotSent := tunneltest.ResidentNode(t, "11111111-2222-4333-8444-555555555555", sessionID, "Hardened Session", []string{
			`{"type":"user","timestamp":"2026-12-06T00:00:00Z","message":{"role":"user","content":"hello"}}`,
		})
		linkCtx, linkCancel := context.WithCancel(context.Background())
		linkDone := make(chan struct{})
		var lastStatus atomic.Value
		go func() {
			defer close(linkDone)
			_ = link.Run(linkCtx, link.Options{
				Path:        linkPath,
				Target:      sockPath,
				Version:     "test",
				PingEvery:   300 * time.Millisecond,
				PingTimeout: 2 * time.Second,
				Logf:        func(string, ...any) {},
				Status:      func(s link.Status) { lastStatus.Store(s) },
			})
		}()
		t.Cleanup(func() {
			linkCancel()
			<-linkDone
		})

		apiHTTP := &http.Client{Timeout: 10 * time.Second}
		callPrimary := func(method, path, body string) (int, []byte) {
			t.Helper()
			req, err := http.NewRequest(method, "http://"+primary.plainAddr+path, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header = http.Header{"Authorization": {"Bearer " + primary.adminToken}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}, "Content-Type": {"application/json"}}
			req.Header.Set(ManagerHeader, devicesOwner)
			resp, err := apiHTTP.Do(req)
			if err != nil {
				t.Fatalf("primary %s %s: %v", method, path, err)
			}
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			return resp.StatusCode, b
		}

		eventually(t, 15*time.Second, "paired computer online via tunnel with live session", func() bool {
			s, ok := lastStatus.Load().(link.Status)
			if !ok || s.State != "connected" {
				return false
			}
			code, b := callPrimary(http.MethodGet, "/api/v1/sessions", "")
			return code == http.StatusOK && strings.Contains(string(b), sessionID)
		})
		initialStatus := lastStatus.Load().(link.Status)

		// Open an unauthenticated pre-header idle witness tunnel after the paired computer is connected and wait
		// for the primary's pre-auth timeout to close it. Once that witness closes, the paired computer has
		// demonstrably outlived the pre-auth timeout without any fixed sleep.
		witnessStatus, _, witnessConn, _ := tunneltest.ConnectResp(t, otherV4Addr, proxyTLS, validTarget, validTarget)
		if witnessStatus != http.StatusOK {
			_ = witnessConn.Close()
			t.Fatalf("witness CONNECT = %d, want 200", witnessStatus)
		}
		defer witnessConn.Close()
		witnessTLS := tls.Client(witnessConn, &tls.Config{
			MinVersion:         tls.VersionTLS12,
			NextProtos:         []string{"http/1.1"},
			ServerName:         hubB + ".persona.invalid",
			InsecureSkipVerify: true,
		})
		if err := witnessTLS.Handshake(); err != nil {
			t.Fatalf("witness inner TLS handshake: %v", err)
		}
		_ = witnessTLS.SetReadDeadline(time.Now().Add(7 * time.Second))
		var witnessBuf [1]byte
		if n, err := witnessTLS.Read(witnessBuf[:]); err == nil || n > 0 {
			t.Fatalf("expected unauthenticated witness tunnel to close on pre-auth timeout, got n=%d err=%v", n, err)
		} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
			t.Fatalf("unauthenticated witness tunnel did not close within 7s pre-auth limit: %v", err)
		}

		// Simultaneously let attacker IPv4 saturate its per-IP cap.
		var attackerHeld []net.Conn
		defer func() {
			for _, c := range attackerHeld {
				_ = c.Close()
			}
		}()
		for i := range maxLinkTunnelsPerIP {
			status, _, conn, _ := tunneltest.ConnectResp(t, attackerV4Addr, proxyTLS, validTarget, validTarget)
			if status != http.StatusOK {
				_ = conn.Close()
				t.Fatalf("attacker fill %d/%d = %d, want 200", i+1, maxLinkTunnelsPerIP, status)
			}
			attackerHeld = append(attackerHeld, conn)
		}
		status, hdr, overConn, _ := tunneltest.ConnectResp(t, attackerV4Addr, proxyTLS, validTarget, validTarget)
		_ = overConn.Close()
		if status != http.StatusTooManyRequests {
			t.Fatalf("attacker 5th CONNECT = %d, want 429", status)
		}
		if strings.TrimSpace(hdr.Get("Retry-After")) == "" {
			t.Fatalf("attacker 5th CONNECT missing Retry-After")
		}

		// Paired computer must still be connected on the exact same connection generation and answer live RPCs.
		afterStatus := lastStatus.Load().(link.Status)
		if afterStatus.State != "connected" || afterStatus.Conn != initialStatus.Conn {
			t.Fatalf("paired computer link interrupted: before=%+v after=%+v", initialStatus, afterStatus)
		}
		if code, b := callPrimary(http.MethodGet, "/api/v1/sessions", ""); code != http.StatusOK || !strings.Contains(string(b), sessionID) {
			t.Fatalf("GET /api/v1/sessions after timeout + attacker cap = %d %s", code, b)
		}
		if code, b := callPrimary(http.MethodPost, "/api/v1/sessions/"+machineID+"/"+sessionID+"/messages", `{"text":"ping-through-hardened-tunnel"}`); code != http.StatusOK {
			t.Fatalf("POST message through hardened tunnel = %d %s", code, b)
		}
		if sent := gotSent(); !slices.Contains(sent, "ping-through-hardened-tunnel") {
			t.Fatalf("resident node did not receive live message through tunnel: got %v", sent)
		}
	})
}

// The entry hub's public name in these tests, as the center names it to computers.
const entryHubName = "entry.example.test"

// entryHubGroup is a center (behind an address its computers cannot reach unless centerReachable) and an entry hub
// under its public name in one group, the devices manager on pg when there is one, and a computer's network.
func entryHubGroup(t *testing.T, pg *db.DB, centerReachable bool) (center, entry *realTunnelHub, entryURL string, n *tunneltest.Network) {
	t.Helper()
	var store Store = newMeshStore()
	if pg != nil {
		store = pg
	}
	center = startRealTunnelHub(t, realTunnelHubOpts{id: hubB, name: "Primary", store: store, unreachable: true})
	entry = startRealTunnelHub(t, realTunnelHubOpts{id: hubA, name: "Entry", store: newMeshStore()})
	if pg != nil {
		startPostgresDevicesManager(t, center, pg)
	}
	// The center dials the mesh link, the entry hub being unable to reach it; then it says its own address, for the
	// computer, when the computer reaches it.
	pairPrimaryToEntry(t, center, entry)
	if centerReachable {
		port, _ := center.h.tlsPin()
		center.h.public.mu.Lock()
		center.h.public.endpoints = []Endpoint{{URL: "https://" + center.tlsAddr, Kind: "lan", Port: port, Scheme: "https"}}
		center.h.public.mu.Unlock()
	}
	entryURL = advertiseEntryName(t, center, entry, entryHubName)
	_, port, _ := net.SplitHostPort(entry.tlsAddr)
	n = tunneltest.NewNetwork(t, net.JoinHostPort(entryHubName, port), entry.tlsAddr, center.plainAddr, center.tlsAddr, "127.0.0.1:1")
	n.CenterOpen.Store(centerReachable)
	return center, entry, entryURL, n
}

// advertiseEntryName gives the entry hub a public name, as a member on the internet has, next to its loopback address
// (never named to a computer, not being public; the center redials it), and waits until the center has it.
func advertiseEntryName(t *testing.T, center, entry *realTunnelHub, name string) string {
	t.Helper()
	port, _ := entry.h.tlsPin()
	entryURL := "https://" + net.JoinHostPort(name, strconv.Itoa(port))
	setEntryEndpoints(entry, Endpoint{URL: entryURL, Kind: "name", Port: port, Scheme: "https"},
		Endpoint{URL: "https://" + entry.tlsAddr, Kind: "lan", Port: port, Scheme: "https"})
	eventually(t, 15*time.Second, "the center has the entry hub's "+name, func() bool {
		vh := center.h.meshView().hubs[entry.h.hubID()]
		return vh != nil && vh.reachable && vh.rec != nil && slices.Contains(vh.rec.Endpoints, entryURL)
	})
	return entryURL
}

func setEntryEndpoints(entry *realTunnelHub, eps ...Endpoint) {
	entry.h.public.mu.Lock()
	entry.h.public.endpoints = eps
	entry.h.public.mu.Unlock()
	entry.h.meshPublish(true)
}

// restartRealTunnelHub stops rh and starts it again on its addresses, directory (its TLS key) and store.
func restartRealTunnelHub(t *testing.T, rh *realTunnelHub) *realTunnelHub {
	t.Helper()
	rh.h.stopPeerLinks()
	rh.cancel()
	err := <-rh.serveDone
	rh.serveDone <- err // for its cleanup
	opts := rh.opts
	opts.dir, opts.listen, opts.tlsListen = rh.dir, rh.plainAddr, rh.tlsAddr
	return startRealTunnelHub(t, opts)
}

// linkComputer adds a computer to center and returns its pairing code; pairLink pairs persona-link with it alone.
func linkComputer(t *testing.T, center *realTunnelHub, id string) *pairCode {
	t.Helper()
	requireNoError(t, center.h.addMachine(&MachineConfig{ID: id, Name: id, Kind: kindLink}, "admin"))
	pc, err := center.h.newPairCode(context.Background(), id)
	requireNoError(t, err)
	return pc
}

func pairLink(t *testing.T, pc *pairCode) (string, error) {
	path := filepath.Join(t.TempDir(), "link.json")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := link.Pair(ctx, pc.PairURL, "", "", path)
	return path, err
}

// onlineWithSession: a signed-in phone sees the computer online as the center's own link computer, and its session
// (which the center reads from the computer's node over a stream through the link).
func onlineWithSession(t *testing.T, pg *db.DB, center *realTunnelHub, machineID, sessionID string) func() bool {
	token, client := "jd_"+randomHex(24), &http.Client{Timeout: 15 * time.Second}
	requireNoError(t, pg.CreateDeviceToken(context.Background(), db.DeviceToken{ID: "dev_" + randomHex(6), Name: "Phone", Kind: "phone",
		Role: roleFull}, hashToken(token)))
	get := func(path string) []byte {
		req, _ := http.NewRequest(http.MethodGet, "http://"+center.plainAddr+path, nil)
		req.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		req.Header.Set(ManagerHeader, devicesOwner)
		resp, err := client.Do(req)
		if err != nil {
			return nil
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return b
	}
	return func() bool {
		var out struct {
			Machines []proto.Machine `json:"machines"`
		}
		if json.Unmarshal(get("/api/v1/machines"), &out) != nil {
			return false
		}
		i := slices.IndexFunc(out.Machines, func(m proto.Machine) bool { return m.ID == machineID })
		return i >= 0 && out.Machines[i].Online && out.Machines[i].HubID == hubB && out.Machines[i].Route != nil &&
			out.Machines[i].Route.Via == kindLink && bytes.Contains(get("/api/v1/sessions"), []byte(sessionID))
	}
}

// A computer whose network cannot reach the center joins it with nothing but the pairing link the center issued:
// it pairs, links and serves its sessions through the entry hub the link names, and comes back through it after the
// entry hub restarts. The entry hub only relays: the computer is the center's own link computer.
func TestComputerJoinsThroughTheEntryHubFromItsPairingLinkPostgres(t *testing.T) {
	pg := setupTestDB(t)
	center, entry, entryURL, network := entryHubGroup(t, pg, false)
	_, entryPin := entry.h.tlsPin()
	const machineID, sessionID = "mac-entry", "agy-e2000000-0000-4000-8000-000000000002"
	pc := linkComputer(t, center, machineID)
	u, err := url.Parse(pc.PairURL)
	if err != nil || !slices.Equal(pc.Via, []string{entryURL}) || !slices.Equal(pc.ViaFP, []string{entryPin}) ||
		!slices.Equal(u.Query()["via"], pc.Via) || !slices.Contains(u.Query()["alt"], center.h.linkTunnelURL()) {
		t.Fatalf("the computer's pairing link %s (%v)", pc.PairURL, err)
	}
	node, _ := tunneltest.ResidentNode(t, "uid-mac-entry", sessionID, "Entry Session", nil)
	path, err := pairLink(t, pc)
	if saved, _ := link.Load(path); err != nil || saved.Proxy != "" || !slices.Equal(saved.Via, []link.Entry{{URL: entryURL, FP: entryPin}}) ||
		network.CenterDials.Load() == 0 || network.EntryDials.Load() == 0 {
		t.Fatalf("pairing with the pairing link alone: %v, link.json %+v (center dials %d, entry dials %d)", err, saved,
			network.CenterDials.Load(), network.EntryDials.Load())
	}
	statuses, _ := tunneltest.RunLink(t, path, node)
	first := tunneltest.WaitStatus(t, statuses, "linked through the entry hub", tunneltest.LinkedToNode)
	if first.Kind != link.KindEntry || first.Address != entryURL || first.Proxy != "" {
		t.Fatalf("linked %+v", first)
	}
	online := onlineWithSession(t, pg, center, machineID, sessionID)
	eventually(t, 30*time.Second, "the computer online on the center with its session", online)

	// The entry hub restarts. The computer comes back through it, still with no direct route to the center.
	entry = restartRealTunnelHub(t, entry)
	advertiseEntryName(t, center, entry, entryHubName)
	back := tunneltest.WaitStatus(t, statuses, "back through the restarted entry hub", func(s link.Status) bool {
		return tunneltest.LinkedToNode(s) && s.Conn != first.Conn
	})
	if back.Kind != link.KindEntry || back.Address != entryURL {
		t.Fatalf("after the restart %+v", back)
	}
	eventually(t, 30*time.Second, "the computer online again with its session", online)
}

// A center the computer reaches directly is used directly, though its pairing link names an entry hub; the
// endpoints updates then remove, change and add the entry hub in link.json without pairing again.
func TestReachableCenterUsesNoTunnelAndEndpointsFollowTheEntryHubPostgres(t *testing.T) {
	pg := setupTestDB(t)
	center, entry, entryURL, network := entryHubGroup(t, pg, true)
	_, entryPin := entry.h.tlsPin()
	node, _ := tunneltest.ResidentNode(t, "uid-mac-direct", "agy-e3000000-0000-4000-8000-000000000003", "Direct Session", nil)
	path, err := pairLink(t, linkComputer(t, center, "mac-direct"))
	requireNoError(t, err)
	statuses, last := tunneltest.RunLink(t, path, node)
	st := tunneltest.WaitStatus(t, statuses, "linked", tunneltest.LinkedToNode)
	if st.Kind == link.KindEntry || network.EntryDials.Load() != 0 {
		t.Fatalf("a reachable center through the entry hub: %+v (entry dials %d)", st, network.EntryDials.Load())
	}
	viaIs := func(want ...link.Entry) func() bool {
		return func() bool { c, err := link.Load(path); return err == nil && slices.Equal(c.Via, want) }
	}
	eventually(t, 15*time.Second, "link.json names the entry hub", viaIs(link.Entry{URL: entryURL, FP: entryPin}))
	// No public address any more: the update removes it. Back under another name: the update adds it as it is now.
	port, _ := entry.h.tlsPin()
	setEntryEndpoints(entry, Endpoint{URL: "https://" + entry.tlsAddr, Kind: "lan", Port: port, Scheme: "https"})
	eventually(t, 15*time.Second, "the entry hub removed from link.json", viaIs())
	other := advertiseEntryName(t, center, entry, "entry2.example.test")
	eventually(t, 15*time.Second, "the entry hub's new name in link.json", viaIs(link.Entry{URL: other, FP: entryPin}))
	if now := last(); network.EntryDials.Load() != 0 || !tunneltest.LinkedToNode(now) || now.Conn != st.Conn {
		t.Fatalf("the link moved: %+v (entry dials %d)", now, network.EntryDials.Load())
	}
}

// Through an entry hub that is offline, refuses (its per-address tunnel limit, as before: 4, then 429) or cannot
// reach the center, pairing fails saying which hop failed.
func TestEntryHubFailuresSayWhichHopFailed(t *testing.T) {
	center, entry, entryURL, network := entryHubGroup(t, nil, false)
	fails := func(pc *pairCode, key string, args i18n.Args) {
		t.Helper()
		_, err := pairLink(t, pc)
		if text, want := link.ErrorText(i18n.Default, err), entryURL+": "+i18n.T(i18n.Default, key, args); err == nil || !strings.Contains(text, want) {
			t.Fatalf("%q does not say %q", text, want)
		}
	}
	cut, busy := linkComputer(t, center, "mac-cut"), linkComputer(t, center, "mac-busy") // name the linked entry hub
	network.EntryDown.Store(true)
	fails(linkComputer(t, center, "mac-offline"), "link-errors.entry_unreachable", nil)
	network.EntryDown.Store(false)

	port, _ := center.h.tlsPin()
	target, raw := linkTunnelAuthority(center.h.hubID(), port), &tls.Config{InsecureSkipVerify: true} // Link pins it
	var held []net.Conn
	for i := range maxLinkTunnelsPerIP + 1 {
		status, conn, _ := tunneltest.Connect(t, entry.tlsAddr, raw, target, target)
		held = append(held, conn)
		if want := cmp.Or(http.StatusTooManyRequests*min(1, i/maxLinkTunnelsPerIP), http.StatusOK); status != want {
			t.Fatalf("tunnel %d: %d, want %d", i+1, status, want)
		}
	}
	fails(busy, "link-errors.entry_busy", i18n.Args{"status": http.StatusTooManyRequests})
	for _, c := range held {
		_ = c.Close()
	}

	center.h.stopPeerLinks()
	eventually(t, 15*time.Second, "the entry hub lost the center", func() bool { return entry.h.peerLinkTo(center.h.hubID()) == nil })
	fails(cut, "link-errors.entry_no_hub", i18n.Args{"status": http.StatusServiceUnavailable})
}
