package link

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/testkit"
)

// proxyEnv is every variable proxied reads; TestMain clears them for the package, tests set what they need.
var proxyEnv = []string{"HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy"}

const (
	proxyUser   = "proxy-user"
	proxySecret = "proxy-secret"
)

// connectProxy is a minimal HTTP CONNECT proxy: every tunnel goes to upstream whatever it asks for (the hub
// addresses in these tests are not reachable directly), after the credentials proxyUser / proxySecret.
type connectProxy struct {
	url      string // with the credentials
	upstream atomic.Value
	dial     func(addr string) (net.Conn, error)
	refuse   atomic.Int32 // a status to answer CONNECT with instead
	reset    atomic.Bool  // answer 200, then reset the connection
	connects atomic.Int32
	mu       sync.Mutex
	targets  []string
	conns    []net.Conn
}

func newConnectProxy(t testing.TB, upstream string, cert *tls.Certificate) *connectProxy {
	t.Helper()
	p := &connectProxy{dial: func(addr string) (net.Conn, error) { return net.DialTimeout("tcp", addr, 3*time.Second) }}
	p.upstream.Store(upstream)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(p.serve))
	if cert != nil {
		srv.TLS = &tls.Config{Certificates: []tls.Certificate{*cert}}
		srv.StartTLS()
	} else {
		srv.Start()
	}
	t.Cleanup(func() {
		srv.Close()
		p.drop()
	})
	p.at(srv.URL)
	return p
}

func (p *connectProxy) at(raw string) {
	u, _ := url.Parse(raw)
	u.User = url.UserPassword(proxyUser, proxySecret)
	p.url = u.String()
}

func (p *connectProxy) drop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		_ = c.Close()
	}
}

func (p *connectProxy) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
		return
	}
	if r.Header.Get("Proxy-Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte(proxyUser+":"+proxySecret)) {
		w.Header().Set("Proxy-Authenticate", `Basic realm="test"`)
		http.Error(w, "credentials", http.StatusProxyAuthRequired)
		return
	}
	p.mu.Lock()
	p.targets = append(p.targets, r.Host)
	p.mu.Unlock()
	if code := p.refuse.Load(); code != 0 {
		http.Error(w, "refused", int(code))
		return
	}
	up, err := p.dial(p.upstream.Load().(string))
	if err != nil {
		http.Error(w, "upstream", http.StatusBadGateway)
		return
	}
	down, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		_ = up.Close()
		return
	}
	p.connects.Add(1)
	p.mu.Lock()
	p.conns = append(p.conns, up, down)
	p.mu.Unlock()
	_, _ = io.WriteString(down, "HTTP/1.1 200 Connection established\r\n\r\n")
	if p.reset.Load() {
		_, _ = io.ReadFull(down, make([]byte, 1)) // the hub's TLS has begun
		if tc, ok := down.(*net.TCPConn); ok {
			_ = tc.SetLinger(0)
		}
		_ = down.Close()
		_ = up.Close()
		return
	}
	go func() { _, _ = io.Copy(up, down); _ = up.Close() }()
	go func() { _, _ = io.Copy(down, up); _ = down.Close() }()
}

func (p *connectProxy) asked() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.targets)
}

// selfSigned is a certificate of its own for hosts (not httptest's, which every test server shares), with a pool that
// trusts it.
func selfSigned(t *testing.T, hosts ...string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	requireNoError(t, err)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: hosts[0]},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA: true, BasicConstraintsValid: true}
	for _, h := range hosts {
		if ip := net.ParseIP(h); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, h)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	requireNoError(t, err)
	cert, err := x509.ParseCertificate(der)
	requireNoError(t, err)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: cert}, pool
}

// unroutable is a hub address the tests never reach directly: only a proxy, which sends every tunnel to its hub.
const unroutable = "https://192.0.2.1:443"

const proxyableTestHost = "hub.localhost"

// proxyableLocalhost is a host name for this computer that a proxy is used for: Go's NO_PROXY rules never send
// "localhost" or a loopback address through one, so the tests that also dial directly use a name under .localhost
// (RFC 6761). TestMain maps it to 127.0.0.1 via UseDialerForTesting so tests never depend on external DNS.
func proxyableLocalhost(t *testing.T) string {
	t.Helper()
	return proxyableTestHost
}

// dialProxy is the proxy route alone: c's candidates through its proxy (proxied).
func dialProxy(ctx context.Context, c *Config) (*link, error) {
	p, eps, err := proxied(c)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, errors.New("no proxy for these candidates")
	}
	return dialVia(ctx, c, eps, p)
}

// runLink runs o until the test ends, or stop; its statuses come on the channel.
func runLink(t *testing.T, o Options) (chan Status, func()) {
	t.Helper()
	ch, cancel, done := startReportingRun(o, 256)
	stop := sync.OnceFunc(func() { cancel(); <-done })
	t.Cleanup(stop)
	return ch, stop
}

func startReportingRun(o Options, capacity int) (chan Status, context.CancelFunc, <-chan struct{}) {
	ch, observe := make(chan Status, capacity), o.Status
	o.Status = func(s Status) {
		trySend(ch, s)
		if observe != nil {
			observe(s)
		}
	}
	cancel, done := startTestRun(o)
	return ch, cancel, done
}

func startTestRun(o Options) (context.CancelFunc, <-chan struct{}) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = Run(ctx, o) }()
	return cancel, done
}

func checkProxyStream(t *testing.T, hub *sshTestHub, control *websocket.Conn) {
	t.Helper()
	sendJSON(t, control, `{"type":"open","id":"s1"}`)
	stream := receiveWithin(t, hub.streams, 10*time.Second, "the stream did not reach the hub")
	rctx, rcancel := context.WithTimeout(context.Background(), 5*time.Second)
	_, b, err := stream.Read(rctx)
	rcancel()
	requireThat(t, err == nil && string(b) == nodeHello, "stream: %q %v", b, err)
	_ = stream.CloseNow()
}

func portOf(raw string) string {
	u, _ := url.Parse(raw)
	return u.Port()
}

func TestParseProxy(t *testing.T) {
	for raw, want := range map[string]string{
		"http://proxy.example:8080":       "http://proxy.example:8080",
		"https://u:p@proxy.example":       "https://u:p@proxy.example",
		"proxy.example:3128":              "http://proxy.example:3128", // as Go's net/http reads HTTPS_PROXY
		"user:pw@proxy.example:3128":      "http://user:pw@proxy.example:3128",
		" http://[::1]:3128/ ":            "http://[::1]:3128",
		"http://user%40corp:p%3Aw@p:8080": "http://user%40corp:p%3Aw@p:8080",
	} {
		got, err := ParseProxy(raw)
		checkThat(t, err == nil && got.String() == want, "ParseProxy(%q) = %v, %v; want %s", raw, got, err, want)
	}
	for _, raw := range []string{"", "socks5://user:pw-secret@p:1080", "ftp://p", "http://p:8080/path", "http://p:99999",
		"http://user:pw-secret@", "http://p?x=1", "http://p#x", "https:user:pw-secret@p:443"} {
		_, err := ParseProxy(raw)
		if err == nil {
			t.Errorf("ParseProxy(%q) accepted", raw)
			continue
		}
		for _, l := range []i18n.Lang{i18n.Default, i18n.En, i18n.Ja} {
			text := ErrorText(l, err)
			checkThat(t, !strings.Contains(text, "secret") && !strings.Contains(text, "user") && text == i18n.T(l, "link-errors.proxy_invalid"), "ParseProxy(%q): %s", raw, text)
		}
	}
	requireEqual(t, RedactedProxy("http://user:pw-secret@proxy.example:8080"), "http://proxy.example:8080")
	requireEqual(t, RedactedProxy("user:pw-secret@proxy.example:8080"), "http://proxy.example:8080")
	requireEqual(t, RedactedProxy("socks5://user:pw-secret@p"), "")
}

func TestProxiedFollowsTheSettingAndTheEnvironment(t *testing.T) {
	const lan, hub = "https://192.0.2.2:18662", "https://hub.example.com:18662"
	eps := []Endpoint{{URL: lan, Kind: "lan"}, {URL: hub, Kind: "name", Manual: true},
		{URL: "https://127.0.0.1:18662", Kind: "lan"}, {URL: "https://localhost:18662", Kind: "name"}}
	const all, upper, lower = "http://all.example:1", "upper.example:2", "http://lower.example:3"
	const explicit, socks = "http://u:pw@set.example:4", "socks5://user:pw-secret@127.0.0.1:1080"
	routes := []string{hub, lan}
	for _, tc := range []struct {
		name, config, all, upper, lower, bypassUpper, bypassLower string
		wantProxy                                                 string
		urls                                                      []string
		invalid                                                   bool
	}{
		{name: "unset"},
		{name: "ALL_PROXY", all: all, wantProxy: all, urls: routes},
		{name: "HTTPS_PROXY before ALL_PROXY", all: all, upper: upper, wantProxy: "http://" + upper, urls: routes},
		{name: "lowercase first, LAN last", all: all, upper: upper, lower: lower, wantProxy: lower, urls: routes},
		{name: "saved URL before environment", config: explicit, all: all, upper: upper, lower: lower, wantProxy: explicit, urls: routes},
		{name: "all candidates exempt", config: explicit, all: all, upper: upper, lower: lower, bypassUpper: ".example.com,192.0.2.0/24"},
		{name: "domain exempt", config: explicit, all: all, upper: upper, lower: lower, bypassLower: "hub.example.com", wantProxy: explicit, urls: []string{lan}},
		{name: "off", config: ProxyOff, all: all, upper: upper, lower: lower, bypassLower: "hub.example.com"},
		{name: "unsupported environment scheme", all: all, upper: upper, lower: socks},
		{name: "unsupported saved scheme", config: socks, all: all, upper: upper, lower: socks, invalid: true},
		{name: "unsupported exempt proxy", config: socks, all: all, upper: upper, lower: socks, bypassUpper: "*"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, key := range proxyEnv {
				t.Setenv(key, "")
			}
			for _, env := range [][2]string{{"ALL_PROXY", tc.all}, {"HTTPS_PROXY", tc.upper}, {"https_proxy", tc.lower},
				{"NO_PROXY", tc.bypassUpper}, {"no_proxy", tc.bypassLower}} {
				if env[1] != "" {
					t.Setenv(env[0], env[1])
				}
			}
			p, got, err := proxied(&Config{Endpoints: eps, Proxy: tc.config})
			if tc.invalid {
				requireThat(t, err != nil && !strings.Contains(err.Error(), "secret"), "invalid proxy: %v", err)
				return
			}
			requireNoError(t, err)
			var urls []string
			for _, ep := range got {
				requireEqual(t, ep.Kind, KindProxy)
				urls = append(urls, ep.URL)
			}
			requireEqual(t, got == nil, tc.urls == nil)
			requireSlice(t, urls, tc.urls)
			requireEqual(t, p == nil, tc.wantProxy == "")
			if p != nil {
				requireEqual(t, p.String(), tc.wantProxy)
			}
		})
	}
}

func TestSetProxy(t *testing.T) {
	path := newConfigPath(t)
	requireNoError(t, SetProxy(path, "user:pw@proxy.example:3128"))
	c, err := Read(path)
	requireThat(t, err == nil && c.Proxy == "http://user:pw@proxy.example:3128", "%+v %v", c, err)
	if _, err := Load(path); !errors.Is(err, ErrUnpaired) {
		t.Fatalf("a proxy alone is not a pairing: %v", err)
	}
	if err := SetProxy(path, "socks5://user:pw-secret@p"); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("invalid: %v", err)
	}
	if c, _ := Read(path); c.Proxy != "http://user:pw@proxy.example:3128" {
		t.Fatalf("an invalid URL replaced the setting: %q", c.Proxy)
	}
	for _, raw := range []string{ProxyOff, ""} {
		requireNoError(t, SetProxy(path, raw))
		if c, _ := Read(path); c.Proxy != raw {
			t.Fatalf("SetProxy(%q) = %q", raw, c.Proxy)
		}
	}
}

// The hub's own check runs inside the proxy's tunnel: its pin (or the system's CAs and its name) decides, with the
// same words as directly, and an HTTPS proxy is checked on its own with the system's CAs and its own name.
func TestProxyKeepsTheHubsCheck(t *testing.T) {
	hub, _ := fakeHub(t, func(c *websocket.Conn) { _, _, _ = c.Read(context.Background()) })
	hubAddr := hub.Listener.Addr().String()
	proxy := newConnectProxy(t, hubAddr, nil)
	ctx := context.Background()
	cfg := &Config{Machine: "laptop", FP: pinOf(hub), Token: "jd_x", Proxy: proxy.url, Endpoints: []Endpoint{{URL: unroutable, Kind: "ipv4"}}}
	l, err := dialProxy(ctx, cfg)
	requireNoError(t, err)
	if l.ep != (Endpoint{URL: unroutable, Kind: KindProxy}) || l.proxy != RedactedProxy(proxy.url) || strings.Contains(l.proxy, proxySecret) {
		t.Fatalf("link %+v via %q", l.ep, l.proxy)
	}
	l.closeNow()
	got := proxy.asked()
	requireThat(t, slices.Equal(got, []string{"192.0.2.1:443"}), "CONNECT asked for %v", got)

	// Another key through the proxy: refused, in the words a direct connection uses.
	wrong := *cfg
	wrong.FP = "not-its-pin"
	_, viaErr := dialProxy(ctx, &wrong)
	direct := Config{Machine: "laptop", FP: "not-its-pin", Token: "jd_x", Endpoints: []Endpoint{{URL: hub.URL, Kind: "ipv4"}}}
	_, directErr := dialVia(ctx, &direct, direct.Endpoints, nil)
	if !errors.Is(viaErr, errPin) || !errors.Is(directErr, errPin) || describe(viaErr) != describe(directErr) || describe(viaErr) != defaultText("link-errors.pin_mismatch") {
		t.Fatalf("pin through the proxy: %v (%s); direct: %v (%s)", viaErr, describe(viaErr), directErr, describe(directErr))
	}
	s := summary(viaErr)
	requireThat(t, strings.HasPrefix(s, kindText(i18n.Default, KindProxy)+" 192.0.2.1:443"), "summary does not say it went through the proxy: %s", s)

	// A proxy sending the tunnel to an impostor, whose certificate the system even trusts: refused by the pin.
	impostorCert, impostorPool := selfSigned(t, "127.0.0.1", "hub.example.com")
	impostor := httptest.NewUnstartedServer(hub.Config.Handler)
	impostor.TLS = &tls.Config{Certificates: []tls.Certificate{impostorCert}}
	impostor.StartTLS()
	t.Cleanup(impostor.Close)
	restore := UseRootsForTesting(impostorPool)
	proxy.upstream.Store(impostor.Listener.Addr().String())
	if _, err := dialProxy(ctx, cfg); !errors.Is(err, errPin) {
		t.Fatalf("an impostor behind the proxy: %v", err)
	}
	// A pairing without a pin (a hub behind a reverse proxy): the system's CAs and the hub's name decide, inside the tunnel.
	system := &Config{Machine: "laptop", Trust: TrustSystem, Token: "jd_x", Proxy: proxy.url,
		Endpoints: []Endpoint{{URL: "https://hub.example.com:443", Kind: "name"}}}
	if l, err := dialProxy(ctx, system); err != nil {
		t.Fatalf("system trust through the proxy: %v", err)
	} else {
		l.closeNow()
	}
	system.Endpoints[0].URL = "https://other.example.com:443"
	if _, err := dialProxy(ctx, system); describe(err) != defaultText("link-errors.hostname_mismatch") {
		t.Fatalf("another name through the proxy: %v (%s)", err, describe(err))
	}
	restore()
	system.Endpoints[0].URL = "https://hub.example.com:443"
	if _, err := dialProxy(ctx, system); describe(err) != defaultText("link-errors.certificate_untrusted") {
		t.Fatalf("an untrusted hub through the proxy: %v (%s)", err, describe(err))
	}
	proxy.upstream.Store(hubAddr)

	// An HTTPS proxy: its certificate is checked with the system's CAs and its own name, the hub's pin after it.
	proxyCert, proxyPool := selfSigned(t, "127.0.0.1")
	secure := newConnectProxy(t, hubAddr, &proxyCert)
	viaTLS := *cfg
	viaTLS.Proxy = secure.url
	if _, err := dialProxy(ctx, &viaTLS); describe(err) != defaultText("link-errors.proxy_tls_failed") || secure.connects.Load() != 0 {
		t.Fatalf("an untrusted HTTPS proxy: %v (%s)", err, describe(err))
	}
	t.Cleanup(UseRootsForTesting(proxyPool))
	if l, err := dialProxy(ctx, &viaTLS); err != nil {
		t.Fatalf("a trusted HTTPS proxy: %v", err)
	} else {
		l.closeNow()
	}
	byName := viaTLS
	byName.Proxy = strings.Replace(secure.url, "127.0.0.1", "localhost", 1) // the certificate names 127.0.0.1 alone
	if _, err := dialProxy(ctx, &byName); describe(err) != defaultText("link-errors.proxy_tls_failed") {
		t.Fatalf("an HTTPS proxy under another name: %v (%s)", err, describe(err))
	}
	viaTLS.FP = "not-its-pin"
	if _, err := dialProxy(ctx, &viaTLS); !errors.Is(err, errPin) {
		t.Fatalf("the hub's pin behind a trusted HTTPS proxy: %v", err)
	}
}

// Whatever went wrong with the proxy says so in plain words, in every language, without the proxy's address or its
// credentials.
func TestProxyFailuresNameNeitherTheProxyNorItsCredentials(t *testing.T) {
	hub, _ := fakeHub(t, func(c *websocket.Conn) { _, _, _ = c.Read(context.Background()) })
	proxy := newConnectProxy(t, hub.Listener.Addr().String(), nil)
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	requireNoError(t, err)
	closedAddr := closed.Addr().String()
	closed.Close()
	badCredentials := strings.Replace(proxy.url, proxySecret, "wrong-secret", 1)
	for name, tc := range map[string]struct {
		proxy, key string
		refuse     int32
		status     int
	}{
		"credentials": {badCredentials, "link-errors.proxy_rejected", 0, http.StatusProxyAuthRequired},
		"refused":     {proxy.url, "link-errors.proxy_rejected", http.StatusForbidden, http.StatusForbidden},
		"unreachable": {"http://" + proxyUser + ":" + proxySecret + "@" + closedAddr, "link-errors.proxy_unreachable", 0, 0},
		// Not a certificate problem: the proxy does not speak TLS.
		"not https": {strings.Replace(proxy.url, "http://", "https://", 1), "link-errors.proxy_tls_handshake", 0, 0},
	} {
		proxy.refuse.Store(tc.refuse)
		c := &Config{Machine: "laptop", FP: pinOf(hub), Token: "jd_x", Proxy: tc.proxy, Endpoints: []Endpoint{{URL: unroutable, Kind: "ipv4"}}}
		_, err := dialProxy(context.Background(), c)
		var pe *proxyError
		requireThat(t, errors.As(err, &pe) && pe.key == tc.key && pe.status == tc.status, "%s: %v", name, err)
		_, port, _ := net.SplitHostPort(closedAddr)
		for _, text := range []string{err.Error(), summary(err), ErrorText(i18n.En, err), ErrorText(i18n.Ja, err),
			StatusErrorText(i18n.En, summary(err)), fmt.Sprintf("%+v", err)} {
			for _, secret := range []string{proxyUser, proxySecret, "wrong-secret", portOf(proxy.url), port} {
				requireThat(t, !strings.Contains(text, secret), "%s: %q in %q", name, secret, text)
			}
		}
		if got, want := StatusErrorText(i18n.En, summary(err)), kindText(i18n.En, KindProxy)+" 192.0.2.1:443: "+pe.Text(i18n.En); got != want {
			t.Fatalf("%s: saved status in English = %q, want %q", name, got, want)
		}
	}
	proxy.refuse.Store(0)

	// A tunnel the proxy breaks after opening it fails as the hub's handshake does, still without the proxy's address.
	proxy.reset.Store(true)
	c := &Config{Machine: "laptop", FP: pinOf(hub), Token: "jd_x", Proxy: proxy.url, Endpoints: []Endpoint{{URL: unroutable, Kind: "ipv4"}}}
	_, err = dialProxy(context.Background(), c)
	requireThat(t, err != nil, "a reset tunnel connected")
	for _, text := range []string{err.Error(), summary(err), fmt.Sprintf("%+v", err)} {
		requireThat(t, !strings.Contains(text, portOf(proxy.url)), "the proxy's address in %q", text)
	}
}

// A proxy that opens the tunnel and then says nothing does not hold the hub's handshake forever: tlsClient gives up
// after dialTimeout and closes the connection, also once the request itself was given up.
func TestProxyStallingInsideTheTunnelIsClosed(t *testing.T) {
	testkit.Slow(t, "waits out the 8 s dialTimeout")
	synctest.Test(t, func(t *testing.T) {
		network := newMemoryNetwork(t)
		closed := network.silentHub(memoryHub)
		proxy := network.connectProxy("192.0.2.30:3128", memoryHub)
		c := &Config{Machine: "laptop", FP: "any", Token: "jd_x", Proxy: proxy.url, Endpoints: []Endpoint{{URL: unroutable, Kind: "ipv4"}}}
		requireStalledHandshakeClosed(t, closed, func(ctx context.Context) error { _, err := dialProxy(ctx, c); return err })
	})
}

// A direct candidate whose hub takes the connection and never answers the TLS hello is closed the same way (#11028):
// the handshake is tlsClient's own DialTLSContext, which the transport's TLSHandshakeTimeout does not cover, and the
// transport dials under a context a given-up request does not end.
func TestDirectStalledHandshakeIsClosed(t *testing.T) {
	testkit.Slow(t, "waits out the 8 s dialTimeout")
	synctest.Test(t, func(t *testing.T) {
		closed := newMemoryNetwork(t).silentHub(memoryHub)
		c := &Config{Machine: "laptop", FP: "any", Token: "jd_x", Endpoints: []Endpoint{{URL: "https://" + memoryHub, Kind: "lan"}}}
		requireStalledHandshakeClosed(t, closed, func(ctx context.Context) error { _, err := dialVia(ctx, c, c.Endpoints, nil); return err })
	})
}

// requireStalledHandshakeClosed gives try a second, which a silent hub uses up, and then wants the stalled connection
// closed within dialTimeout (plus slack for a loaded machine): the handshake outlives the given-up request, never
// the deadline.
func requireStalledHandshakeClosed(t *testing.T, closed <-chan struct{}, try func(context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := try(ctx)
	requireThat(t, err != nil, "a silent hub connected")
	receiveWithin(t, closed, dialTimeout+5*time.Second, "the stalled handshake's connection is still open")
}

// dialActive's order: direct candidates, then the proxy, then (with one) the SSH tunnel; the route that worked last first.
func TestDialActiveTriesTheProxyAfterDirect(t *testing.T) {
	host := proxyableLocalhost(t)
	hub := newSSHTestHub(t, "")
	direct := newGatedDirectListener(t, hub.target, true)
	proxy := newConnectProxy(t, hub.target, nil)
	ep := Endpoint{URL: "https://" + host + ":" + portOf(direct.url), Kind: "name"}
	cfg := &Config{Hub: "h1", Machine: "laptop", FP: hub.pin, Token: "jd_ssh", Proxy: proxy.url, Endpoints: []Endpoint{ep}}
	ctx := context.Background()
	try := func(c *Config, last string) (*link, error) {
		t.Helper()
		l, err := dialActive(ctx, c, "", last, nil)
		if err == nil {
			l.closeNow()
		}
		return l, err
	}
	if l, err := try(cfg, ""); err != nil || l.ep != ep || proxy.connects.Load() != 0 {
		t.Fatalf("direct first: %+v %v (CONNECTs %d)", l, err, proxy.connects.Load())
	}
	// After a direct link, last is its address kind: direct candidates still go first.
	if l, err := try(cfg, ep.Kind); err != nil || l.ep != ep || proxy.connects.Load() != 0 {
		t.Fatalf("direct first after a direct link: %+v %v (CONNECTs %d)", l, err, proxy.connects.Load())
	}
	// The route that worked last goes first: through the proxy, direct candidates untried.
	before := direct.attempts.Load()
	if l, err := try(cfg, KindProxy); err != nil || l.ep.Kind != KindProxy || direct.attempts.Load() != before || proxy.connects.Load() != 1 {
		t.Fatalf("proxy last: %+v %v (direct %d → %d)", l, err, before, direct.attempts.Load())
	}

	direct.allowed.Store(false)
	before = direct.attempts.Load()
	if l, err := try(cfg, ""); err != nil || l.ep.Kind != KindProxy || direct.attempts.Load() == before || proxy.connects.Load() != 2 {
		t.Fatalf("proxy after direct: %+v %v", l, err)
	}
	// NO_PROXY and off are respected: no CONNECT, and the direct failure is what is said.
	t.Setenv("NO_PROXY", host)
	if _, err := try(cfg, KindProxy); err == nil || proxy.connects.Load() != 2 {
		t.Fatalf("NO_PROXY: %v (CONNECTs %d)", err, proxy.connects.Load())
	}
	t.Setenv("NO_PROXY", "")
	off := *cfg
	off.Proxy = ProxyOff
	t.Setenv("HTTPS_PROXY", proxy.url)
	if _, err := try(&off, KindProxy); err == nil || proxy.connects.Load() != 2 {
		t.Fatalf("off: %v (CONNECTs %d)", err, proxy.connects.Load())
	}
	// The environment's proxy when link.json has none.
	env := *cfg
	env.Proxy = ""
	if l, err := try(&env, ""); err != nil || l.ep.Kind != KindProxy || proxy.connects.Load() != 3 {
		t.Fatalf("HTTPS_PROXY: %+v %v", l, err)
	}

	// An environment proxy Persona cannot use is left alone: no proxy route, no error about it.
	t.Setenv("HTTPS_PROXY", "socks5://127.0.0.1:1080")
	if _, err := try(&env, ""); err == nil || strings.Contains(err.Error(), defaultText("link-errors.proxy_invalid")) {
		t.Fatalf("a SOCKS HTTPS_PROXY: %v", err)
	}
	t.Setenv("HTTPS_PROXY", "")
	// One in link.json fails its own route only: direct candidates still work, and are still tried.
	unusable := *cfg
	unusable.Proxy = "socks5://127.0.0.1:1080"
	direct.allowed.Store(true)
	if l, err := try(&unusable, KindProxy); err != nil || l.ep != ep {
		t.Fatalf("an unusable proxy kept direct candidates from working: %+v %v", l, err)
	}
	direct.allowed.Store(false)
	if _, err := try(&unusable, ""); err == nil || !strings.Contains(err.Error(), defaultText("link-errors.proxy_invalid")) {
		t.Fatalf("an unusable proxy is not said: %v", err)
	}

	// A pinned hub that refused the credential directly is not asked again through the proxy.
	refused := *cfg
	refused.Token = "jd_old"
	direct.allowed.Store(true)
	var he *httpError
	if _, err := try(&refused, ""); !errors.As(err, &he) || he.status != http.StatusUnauthorized || proxy.connects.Load() != 3 {
		t.Fatalf("refused directly: %v (CONNECTs %d)", err, proxy.connects.Load())
	}
}

// Over the proxy the link and every stream on it take the proxy, and a reconnect takes it straight away.
func TestProxyRouteCarriesTheLinkAndItsStreams(t *testing.T) {
	host := proxyableLocalhost(t)
	hub := newSSHTestHub(t, "")
	direct := newGatedDirectListener(t, hub.target, false)
	proxy := newConnectProxy(t, hub.target, nil)
	node := newFakeNode(t)
	ep := Endpoint{URL: "https://" + host + ":" + portOf(direct.url), Kind: "name"}
	path := newConfigPath(t)
	saveTestConfig(t, path, Config{Hub: "h1", Machine: "laptop", FP: hub.pin, Token: "jd_ssh", Proxy: proxy.url, Endpoints: []Endpoint{ep}})
	var logMu sync.Mutex
	var logs strings.Builder
	ch, stop := runLink(t, Options{Path: path, Target: node.path, PairCheck: 30 * time.Millisecond, DirectRetryEvery: time.Hour,
		Logf: func(f string, a ...any) { logMu.Lock(); fmt.Fprintf(&logs, f+"\n", a...); logMu.Unlock() }})

	st := waitFor(t, ch, inState("connected"))
	if st.Kind != KindProxy || st.Address != ep.URL || st.Proxy != RedactedProxy(proxy.url) || direct.attempts.Load() == 0 {
		t.Fatalf("status %+v (direct attempts %d)", st, direct.attempts.Load())
	}
	first := <-hub.links
	requireEqual(t, first.hello.Address, ep.URL)
	// A stream the hub opens goes through the proxy as well, and carries the node's bytes.
	checkProxyStream(t, hub, first.conn)
	n := proxy.connects.Load()
	requireThat(t, n == 2, "CONNECTs for the link and its stream: %d", n)

	// The hub restarts: the next link goes through the proxy at once, without trying direct candidates first.
	attempts := direct.attempts.Load()
	_ = first.conn.Close(websocket.StatusGoingAway, "restart")
	waitFor(t, ch, func(s Status) bool { return s.State == "connected" && s.Kind == KindProxy && s.Conn > st.Conn })
	<-hub.links
	got := direct.attempts.Load()
	requireThat(t, got == attempts, "a reconnect after a working proxy tried direct first: %d → %d", attempts, got)

	// Turning the proxy off while connected through it moves the link off it: direct only, which fails here.
	requireNoError(t, SetProxy(path, ProxyOff))
	off := waitFor(t, ch, func(s Status) bool {
		return s.State == "waiting" && s.Error != "" && !strings.Contains(s.Error, defaultText("link-errors.repaired"))
	})
	if proxy.connects.Load() != 3 || strings.Contains(off.Error, kindText(i18n.Default, KindProxy)) {
		t.Fatalf("off: %+v (CONNECTs %d)", off, proxy.connects.Load())
	}
	stop()
	logMu.Lock()
	defer logMu.Unlock()
	for _, secret := range []string{proxyUser, proxySecret, portOf(proxy.url)} {
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("the log names the proxy (%q):\n%s", secret, logs.String())
		}
	}
	if !strings.Contains(logs.String(), "("+KindProxy+")") {
		t.Fatalf("the log does not say the link went through a proxy:\n%s", logs.String())
	}
}

// Connected through the proxy, a direct candidate that answers again takes over, the way it does from SSH.
func TestProxyRouteSwitchesBackToDirect(t *testing.T) {
	host := proxyableLocalhost(t)
	hub := newSSHTestHub(t, "")
	direct := newGatedDirectListener(t, hub.target, false)
	proxy := newConnectProxy(t, hub.target, nil)
	ep := Endpoint{URL: "https://" + host + ":" + portOf(direct.url), Kind: "name"}
	path := newConfigPath(t)
	saveTestConfig(t, path, Config{Hub: "h1", Machine: "laptop", FP: hub.pin, Token: "jd_ssh", Endpoints: []Endpoint{ep}})
	t.Setenv("HTTPS_PROXY", proxy.url)
	ch, _ := runLink(t, Options{Path: path, PairCheck: 30 * time.Millisecond, DirectRetryEvery: 200 * time.Millisecond})
	st := waitFor(t, ch, inState("connected"))
	requireThat(t, st.Kind == KindProxy && st.Proxy == RedactedProxy(proxy.url), "status %+v", st)
	overProxy := <-hub.links
	direct.allowed.Store(true)
	back := waitFor(t, ch, func(s Status) bool { return s.State == "connected" && s.Kind != KindProxy })
	requireThat(t, back.Kind == "name" && back.Address == ep.URL && back.Proxy == "", "back direct: %+v", back)
	<-hub.links
	receiveWithin(t, overProxy.ended, 5*time.Second, "the link through the proxy stayed open")
}

// Pairing goes through the proxy set before it, when the hub's addresses do not answer directly, and keeps it.
func TestPairThroughTheProxy(t *testing.T) {
	host := proxyableLocalhost(t)
	hub := newSSHTestHub(t, "")
	direct := newGatedDirectListener(t, hub.target, false)
	proxy := newConnectProxy(t, hub.target, nil)
	path := newConfigPath(t)
	requireNoError(t, SetProxy(path, proxy.url))
	rawLink := "persona://link?" + url.Values{
		"url": {"http://" + host + ":1"}, "tls": {portOf(direct.url)}, "fp": {hub.pin}, "hub": {"h1"}, "token": {"jp_pair"}, "machine": {"laptop"},
	}.Encode()
	c, err := Pair(context.Background(), rawLink, "", "", path)
	requireThat(t, err == nil, "pair: %v", err)
	if c.Token != "jd_ssh" || direct.attempts.Load() == 0 || proxy.connects.Load() != 1 {
		t.Fatalf("paired %+v (direct %d, CONNECTs %d)", c, direct.attempts.Load(), proxy.connects.Load())
	}
	if f, err := Load(path); err != nil || f.Proxy != proxy.url || f.Token != "jd_ssh" {
		t.Fatalf("link.json after pairing: %+v %v", f, err)
	}
	// A hub that refuses the pairing through the proxy says so.
	bad := strings.Replace(rawLink, "jp_pair", "jp_spent", 1)
	if _, err := Pair(context.Background(), bad, "", "", path); err == nil || !pairAnswered(err) {
		t.Fatalf("refused pairing: %v", err)
	}
}

func TestRepairedFollowsTheProxyOnAFallbackRoute(t *testing.T) {
	path := newConfigPath(t)
	c := &Config{Hub: "h1", Machine: "laptop", FP: "pin", Token: "jd_x", Endpoints: []Endpoint{{URL: unroutable, Kind: "ipv4"}}}
	saveTestConfig(t, path, *c)
	requireNoError(t, SetProxy(path, "http://proxy.example:8080"))
	requireThat(t, !repaired(path, c, false), "a direct link reconnects for a new proxy setting")
	requireThat(t, repaired(path, c, true), "a link on a fallback route keeps the old proxy setting")
}
