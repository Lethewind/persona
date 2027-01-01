package link

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// entryHost is the public name the tests' entry hubs go by, as a hub names its members; the entry dialer connects it
// to the fake's local listener.
const entryHost = "entry.example.test"

// fakeEntry is a mesh member as an entry hub: over TLS of its own, it takes a CONNECT only for the hub's tunnel name
// and relays the bytes to the hub without reading them.
type fakeEntry struct {
	url      string // https://entry.example.test:<port>
	pin      string
	addr     string
	target   string                 // the one CONNECT target it takes
	upstream atomic.Value           // string: where its tunnels go (the hub)
	refuse   atomic.Int32           // a status to answer CONNECT with instead
	busyFor  atomic.Int32           // the Retry-After of its 429, in seconds; 1 (an entry hub's) when unset
	down     atomic.Bool            // not running: connections to it are refused
	also     atomic.Pointer[string] // one more host:port it answers at: a URL without a port reaches it on 443
	dials    atomic.Int32           // TCP connections Link opened to it
	connects atomic.Int32           // tunnels it opened
	mu       sync.Mutex
	conns    []net.Conn
	dial     func(addr string) (net.Conn, error)
}

func newFakeEntry(t *testing.T, target, upstream string) *fakeEntry {
	t.Helper()
	e := &fakeEntry{target: target, dial: func(addr string) (net.Conn, error) { return net.Dial("tcp", addr) }}
	e.upstream.Store(upstream)
	cert, _ := selfSigned(t, entryHost)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(e.serve))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	t.Cleanup(func() {
		srv.Close()
		e.drop()
	})
	e.addr = srv.Listener.Addr().String()
	_, port, _ := net.SplitHostPort(e.addr)
	e.url = "https://" + net.JoinHostPort(entryHost, port)
	sum := sha256.Sum256(cert.Leaf.RawSubjectPublicKeyInfo)
	e.pin = base64.RawURLEncoding.EncodeToString(sum[:])
	restore := UseDialerForTesting(func(ctx context.Context, network, addr string) (net.Conn, error) {
		if also := e.also.Load(); addr != net.JoinHostPort(entryHost, port) && (also == nil || addr != *also) {
			return (&net.Dialer{Timeout: dialTimeout}).DialContext(ctx, network, addr)
		}
		e.dials.Add(1)
		if e.down.Load() {
			return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
		}
		return (&net.Dialer{}).DialContext(ctx, network, e.addr)
	})
	t.Cleanup(restore)
	return e
}

func (e *fakeEntry) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect || r.Host != e.target {
		http.Error(w, "CONNECT target is not the primary hub", http.StatusForbidden)
		return
	}
	if code := e.refuse.Load(); code != 0 {
		if code == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", strconv.Itoa(int(cmp.Or(e.busyFor.Load(), 1))))
		}
		http.Error(w, "refused", int(code))
		return
	}
	up, err := e.dial(e.upstream.Load().(string))
	if err != nil {
		http.Error(w, "primary hub is unreachable", http.StatusServiceUnavailable)
		return
	}
	down, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		_ = up.Close()
		return
	}
	e.connects.Add(1)
	e.mu.Lock()
	e.conns = append(e.conns, up, down)
	e.mu.Unlock()
	_, _ = io.WriteString(down, "HTTP/1.1 200 Connection Established\r\n\r\n")
	go func() { _, _ = io.Copy(up, down); _ = up.Close() }()
	go func() { _, _ = io.Copy(down, up); _ = down.Close() }()
}

// drop ends every tunnel, as a restart of the entry hub does.
func (e *fakeEntry) drop() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, c := range e.conns {
		_ = c.Close()
	}
	e.conns = nil
}

// entryTestConfig is a pairing with hub only behind blocked (its direct address) and the hub's tunnel address on
// that port, with entry as its entry hub.
func entryTestConfig(hub *sshTestHub, blocked *gatedDirectListener, entry *fakeEntry) Config {
	port := portOf(blocked.url)
	return Config{Hub: "h1", Machine: "laptop", FP: hub.pin, Token: "jd_ssh",
		Endpoints: []Endpoint{{URL: blocked.url, Kind: "lan"}, {URL: "https://h1.persona.invalid:" + port, Kind: "name"}},
		Via:       []Entry{{URL: entry.url, FP: entry.pin}}}
}

func tunnelTarget(blocked *gatedDirectListener) string {
	return "h1.persona.invalid:" + portOf(blocked.url)
}

func TestPairLinkCarriesTheEntryHubs(t *testing.T) {
	raw := "persona://link?" + url.Values{
		"url": {"http://192.0.2.10:18660"}, "tls": {"18662"}, "fp": {"hubpin"}, "hub": {"H1"}, "token": {"jp_1"}, "machine": {"laptop"},
		"alt": {"https://h1.persona.invalid:18662"},
		"via": {"https://Entry.Example.com", "https://203.0.113.7:8443/", "http://plain.example.com", "https://user:pw@x.example.com",
			"https://entry.example.com", "https://h2.persona.invalid:443", "https://a.example.com", "https://b.example.com"},
		"via_fp": {"", "pin7"},
	}.Encode()
	_, c, err := parsePairLink(raw)
	requireNoError(t, err)
	want := []Entry{{URL: "https://entry.example.com"}, {URL: "https://203.0.113.7:8443", FP: "pin7"},
		{URL: "https://a.example.com"}, {URL: "https://b.example.com"}}
	requireThat(t, slices.Equal(c.Via, want), "via %+v", c.Via)
	requireEqual(t, entryTarget(&c), "https://h1.persona.invalid:18662")
	requireThat(t, slices.Equal(c.EntryHubs(), want), "usable %+v", c.EntryHubs())

	// A link from a hub without members names none; a hub without its own TLS has no tunnel address to reach.
	_, plain, err := parsePairLink("persona://link?" + url.Values{"url": {"http://192.0.2.10:18660"}, "tls": {"18662"}, "fp": {"hubpin"},
		"hub": {"h1"}, "token": {"jp_1"}}.Encode())
	requireNoError(t, err)
	requireThat(t, plain.Via == nil && plain.EntryHubs() == nil, "no via: %+v", plain.Via)
	unpinned := c
	unpinned.FP, unpinned.Trust = "", TrustSystem
	requireThat(t, unpinned.EntryHubs() == nil, "a hub checked by system CAs has no tunnel address: %+v", unpinned.EntryHubs())
	other := c
	other.Endpoints = []Endpoint{{URL: "https://h2.persona.invalid:18662"}}
	requireThat(t, other.EntryHubs() == nil, "another hub's tunnel address is not this hub's")
}

func TestEntryHubsComeAfterTheComputersOwnRoutes(t *testing.T) {
	entries := []Entry{{URL: "https://entry.example.com"}}
	tunnel := []Endpoint{{URL: "https://192.0.2.10:18662"}, {URL: "https://h1.persona.invalid:18662"}}
	for _, tc := range []struct {
		name   string
		config Config
		proxy  bool
		last   string
		want   []string
	}{
		{"direct first", Config{}, false, "", []string{"", KindEntry}},
		{"the last route first", Config{}, false, KindEntry, []string{KindEntry, ""}},
		{"after an environment proxy", Config{}, true, "", []string{"", KindProxy, KindEntry}},
		{"ahead of an environment proxy when it worked last", Config{}, true, KindEntry, []string{KindEntry, "", KindProxy}},
		{"never ahead of a proxy set here", Config{Proxy: "http://proxy.example:8080"}, true, KindEntry, []string{"", KindProxy, KindEntry}},
		{"before SSH", Config{SSH: &SSH{Server: "s"}}, false, "", []string{"", KindEntry, KindSSH}},
		{"proxy first", Config{Proxy: "http://proxy.example:8080", ProxyFirst: true}, true, KindEntry, []string{KindProxy, "", KindEntry}},
		{"proxy only", Config{Proxy: "http://proxy.example:8080", ProxyAlways: true}, true, KindEntry, []string{KindProxy}},
		{"SSH only", Config{SSH: &SSH{Server: "s", Always: true}}, false, KindEntry, []string{KindSSH}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.config
			c.Hub, c.FP, c.Endpoints, c.Via = "h1", "pin", tunnel, entries
			got := routeOrder(&c, tc.proxy, tc.last)
			requireThat(t, slices.Equal(got, tc.want), "got %q, want %q", got, tc.want)
			c.Via = nil
			requireThat(t, !slices.Contains(routeOrder(&c, tc.proxy, tc.last), KindEntry), "an entry route without entry hubs")
		})
	}
}

// Given only its pairing link, a computer that cannot reach the hub pairs and links through the entry hub the link
// names, streams included, the hub's pin checked inside; a reconnect goes there at once.
func TestPairAndLinkThroughAnEntryHub(t *testing.T) {
	node := newFakeNode(t)
	synctest.Test(t, func(t *testing.T) {
		network := newMemoryNetwork(t)
		hub := network.testHub("")
		blocked := network.gate("127.0.0.1:18663", hub.target, false)
		network.noSuchHost(tunnelTarget(blocked))
		entry := network.entry(entryHost+":18664", tunnelTarget(blocked), hub.target)
		path := newConfigPath(t)
		rawLink := "persona://link?" + url.Values{
			"url": {"http://127.0.0.1:1"}, "tls": {portOf(blocked.url)}, "fp": {hub.pin}, "hub": {"h1"}, "token": {"jp_pair"},
			"machine": {"laptop"}, "alt": {"https://" + tunnelTarget(blocked)}, "via": {entry.url}, "via_fp": {entry.pin},
		}.Encode()
		c, err := Pair(context.Background(), rawLink, "", "", path)
		requireThat(t, err == nil, "pair: %v", err)
		requireThat(t, c.Token == "jd_ssh" && entry.connects.Load() == 1 && blocked.attempts.Load() > 0,
			"paired %+v (entry tunnels %d, direct attempts %d)", c, entry.connects.Load(), blocked.attempts.Load())
		saved, err := Load(path)
		requireNoError(t, err)
		requireThat(t, slices.Equal(saved.Via, []Entry{{URL: entry.url, FP: entry.pin}}) && saved.Proxy == "", "link.json %+v", saved)

		ch, _ := runLink(t, Options{Path: path, Target: node.path, PairCheck: 30 * time.Millisecond, DirectRetryEvery: time.Hour})
		st := waitFor(t, ch, inState("connected"))
		requireThat(t, st.Kind == KindEntry && st.Address == entry.url && st.Proxy == "", "status %+v", st)
		first := <-hub.links
		requireEqual(t, first.hello.Address, "https://"+tunnelTarget(blocked))
		checkProxyStream(t, hub, first.conn)
		requireThat(t, entry.connects.Load() == 3, "tunnels for pairing, the link and its stream: %d", entry.connects.Load())

		// The entry hub restarts: while it is away, the link says that is what fails; then it comes back through it.
		entry.down.Store(true)
		entry.drop()
		waitFor(t, ch, func(s Status) bool {
			return s.State == "waiting" && strings.Contains(s.Error, defaultText("link-errors.entry_unreachable"))
		})
		entry.down.Store(false)
		back := waitFor(t, ch, func(s Status) bool { return s.State == "connected" && s.Conn > st.Conn })
		requireThat(t, back.Kind == KindEntry && back.Address == entry.url, "after the restart: %+v", back)
		<-hub.links

		// What worked is remembered: the next dial goes to the entry hub first, the blocked direct address untried.
		saved, err = Load(path)
		requireNoError(t, err)
		memory := routeMemory{path: path, addresses: net.InterfaceAddrs, network: systemDirectNetwork}
		last := memory.beforeDial(saved)
		if hint := readRouteHint(path); hint.Kind != "" {
			requireEqual(t, last, KindEntry)
		} else {
			last = KindEntry // no usable local address here to bind a hint to: the run keeps it in memory only
		}
		attempts := blocked.attempts.Load()
		l, err := dialActive(context.Background(), saved, "", last, &memory)
		requireNoError(t, err)
		l.closeNow()
		requireThat(t, l.ep.Kind == KindEntry && blocked.attempts.Load() == attempts, "after an entry link: %+v (direct %d -> %d)",
			l.ep, attempts, blocked.attempts.Load())
	})
}

// While on an entry hub, Link keeps trying the hub directly; once it answers, the tunnel is left.
func TestEntryRouteSwitchesBackToDirect(t *testing.T) {
	hub := newSSHTestHub(t, "")
	blocked := newGatedDirectListener(t, hub.target, false)
	entry := newFakeEntry(t, tunnelTarget(blocked), hub.target)
	path := newConfigPath(t)
	saveTestConfig(t, path, entryTestConfig(hub, blocked, entry))
	ch, _ := runLink(t, Options{Path: path, PairCheck: 30 * time.Millisecond, DirectRetryEvery: 100 * time.Millisecond})
	st := waitFor(t, ch, inState("connected"))
	requireThat(t, st.Kind == KindEntry, "status %+v", st)
	overEntry := <-hub.links
	blocked.allowed.Store(true)
	back := waitFor(t, ch, func(s Status) bool { return s.State == "connected" && s.Kind != KindEntry })
	requireThat(t, back.Kind == "lan" && back.Address == blocked.url, "back direct: %+v", back)
	<-hub.links
	receiveWithin(t, overEntry.ended, 5*time.Second, "the link through the entry hub stayed open")
	_, err := os.Stat(RouteHintPath(path))
	requireThat(t, errors.Is(err, os.ErrNotExist), "the entry route is still remembered: %v", err)
}

// A hub that answers directly is reached directly: its entry hubs are never dialed.
func TestReachableHubNeedsNoEntryHub(t *testing.T) {
	hub := newSSHTestHub(t, "")
	direct := newGatedDirectListener(t, hub.target, true)
	entry := newFakeEntry(t, tunnelTarget(direct), hub.target)
	path := newConfigPath(t)
	rawLink := "persona://link?" + url.Values{
		"url": {"http://127.0.0.1:1"}, "tls": {portOf(direct.url)}, "fp": {hub.pin}, "hub": {"h1"}, "token": {"jp_pair"},
		"machine": {"laptop"}, "alt": {"https://" + tunnelTarget(direct)}, "via": {entry.url}, "via_fp": {entry.pin},
	}.Encode()
	_, err := Pair(context.Background(), rawLink, "", "", path)
	requireNoError(t, err)
	ch, _ := runLink(t, Options{Path: path, PairCheck: 30 * time.Millisecond, DirectRetryEvery: time.Hour})
	st := waitFor(t, ch, inState("connected"))
	requireThat(t, st.Kind == "lan" && st.Address == direct.url, "status %+v", st)
	<-hub.links
	requireThat(t, entry.dials.Load() == 0, "the entry hub was dialed %d times", entry.dials.Load())
}

// A proxy set on this computer keeps working as it did and wins: with proxy-only mode the entry hubs are never tried.
func TestExplicitProxyWinsOverEntryHubs(t *testing.T) {
	hub := newSSHTestHub(t, "")
	blocked := newGatedDirectListener(t, hub.target, false)
	entry := newFakeEntry(t, tunnelTarget(blocked), hub.target)
	proxy := newConnectProxy(t, hub.target, nil)
	cfg := entryTestConfig(hub, blocked, entry)
	cfg.Proxy, cfg.ProxyAlways = proxy.url, true
	l, err := dialActive(context.Background(), &cfg, "", KindEntry, nil)
	requireNoError(t, err)
	l.closeNow()
	requireThat(t, l.ep.Kind == KindProxy && entry.dials.Load() == 0 && proxy.connects.Load() == 1,
		"proxy only: %+v (entry dials %d, CONNECTs %d)", l.ep, entry.dials.Load(), proxy.connects.Load())

	// Without proxy-only mode the computer's proxy still goes before the entry hubs, even after one worked.
	cfg.ProxyAlways = false
	l, err = dialActive(context.Background(), &cfg, "", KindEntry, nil)
	requireNoError(t, err)
	l.closeNow()
	requireThat(t, l.ep.Kind == KindProxy && entry.dials.Load() == 0, "proxy before entry: %+v (entry dials %d)", l.ep, entry.dials.Load())

	// When the proxy fails, the entry hub is the next route.
	proxy.refuse.Store(http.StatusForbidden)
	l, err = dialActive(context.Background(), &cfg, "", "", nil)
	requireNoError(t, err)
	l.closeNow()
	requireThat(t, l.ep.Kind == KindEntry && entry.connects.Load() == 1, "entry after the proxy: %+v", l.ep)
}

// Each hop that fails is named in plain words: the entry hub itself, its limit, or the hub beyond it.
func TestEntryFailuresSayWhichHopFailed(t *testing.T) {
	hub := newSSHTestHub(t, "")
	blocked := newGatedDirectListener(t, hub.target, false)
	entry := newFakeEntry(t, tunnelTarget(blocked), hub.target)
	cfg := entryTestConfig(hub, blocked, entry)
	try := func(c Config) (string, error) {
		t.Helper()
		l, err := dialEntry(context.Background(), &c)
		requireThat(t, err != nil, "dialed %+v", l)
		requireThat(t, !errors.Is(err, errPin) && !errors.Is(err, errCredentialRefused), "a hop failure blames the hub: %v", err)
		text := summaryText(i18n.En, err)
		requireThat(t, strings.HasPrefix(text, i18n.T(i18n.En, "link-errors.kind_entry")+" "+entryHost+":"), "summary %q", text)
		return text, err
	}
	for _, tc := range []struct {
		name  string
		setup func(*Config)
		key   string
		args  i18n.Args
	}{
		{"offline", func(*Config) { entry.down.Store(true) }, "link-errors.entry_unreachable", nil},
		{"per-network limit", func(*Config) { entry.refuse.Store(http.StatusTooManyRequests) }, "link-errors.entry_busy", i18n.Args{"status": 429}},
		{"hub unreachable from it", func(*Config) { entry.refuse.Store(http.StatusServiceUnavailable) }, "link-errors.entry_no_hub", i18n.Args{"status": 503}},
		{"refused", func(*Config) { entry.refuse.Store(http.StatusForbidden) }, "link-errors.entry_rejected", i18n.Args{"status": 403}},
		{"another key", func(c *Config) { c.Via = []Entry{{URL: entry.url, FP: hub.pin}} }, "link-errors.entry_tls_failed", nil},
		{"untrusted without a pin", func(c *Config) { c.Via = []Entry{{URL: entry.url}} }, "link-errors.entry_tls_failed", nil},
		{"the hub is silent behind it", func(*Config) { entry.upstream.Store(strings.TrimPrefix(blocked.url, "https://")) },
			"link-errors.entry_hub_silent", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry.down.Store(false)
			entry.refuse.Store(0)
			entry.upstream.Store(hub.target)
			c := cfg
			tc.setup(&c)
			text, err := try(c)
			want := i18n.T(i18n.En, tc.key, tc.args)
			requireThat(t, strings.HasSuffix(text, want), "%q does not end with %q", text, want)
			// The status file keeps the canonical wording; another language reads it back the same as it says it.
			requireEqual(t, StatusErrorText(i18n.Ja, summary(err)), summaryText(i18n.Ja, err))
		})
	}

	// A wrong hub behind a willing entry hub is the hub's pin, as directly.
	other := newSSHTestHub(t, "")
	entry.down.Store(false)
	entry.refuse.Store(0)
	entry.upstream.Store(other.target)
	_, err := dialEntry(context.Background(), &cfg)
	requireThat(t, errors.Is(err, errPin), "a wrong hub through the entry hub: %v", err)
}

// The hub's endpoints updates add, change and remove entry hubs without pairing again; an older hub or manager
// that says nothing of them leaves them as they are, and the entry hub a link runs through stays while it does.
func TestEndpointsUpdateTheEntryHubs(t *testing.T) {
	path := newConfigPath(t)
	saveTestConfig(t, path, Config{Hub: "h1", Machine: "laptop", FP: "pin", Token: "jd_x",
		Endpoints: []Endpoint{{URL: "https://192.0.2.10:18662", Kind: "lan"}, {URL: "https://h1.persona.invalid:18662", Kind: "name"}}})
	c, err := Load(path)
	requireNoError(t, err)
	l := &link{again: make(chan struct{}, 1)}
	rep := &reporter{}
	o := Options{Path: path, Logf: func(string, ...any) {}}
	push := func(raw string) []Entry {
		t.Helper()
		var m Message
		requireNoError(t, json.Unmarshal([]byte(raw), &m))
		l.endpoints(m, c, o, rep)
		saved, err := Load(path)
		requireNoError(t, err)
		requireThat(t, slices.Equal(saved.Via, c.Via), "link.json %+v, running %+v", saved.Via, c.Via)
		return saved.Via
	}
	a, b := Entry{URL: "https://a.example.com", FP: "pa"}, Entry{URL: "https://b.example.com"}
	requireThat(t, slices.Equal(push(`{"type":"endpoints","via":[{"url":"https://a.example.com","fp":"pa"}]}`), []Entry{a}), "added")
	requireThat(t, slices.Equal(push(`{"type":"endpoints","endpoints":[{"url":"https://192.0.2.10:18662","kind":"lan"}]}`), []Entry{a}),
		"a list without via keeps them")
	requireThat(t, slices.Equal(push(`{"type":"endpoints","via":[{"url":"https://b.example.com"}]}`), []Entry{b}), "changed")
	requireThat(t, len(push(`{"type":"endpoints","via":[]}`)) == 0, "removed")

	// Connected through b, a list without b keeps it last until the link runs another way.
	push(`{"type":"endpoints","via":[{"url":"https://b.example.com"}]}`)
	l.entry = b.URL
	requireThat(t, slices.Equal(push(`{"type":"endpoints","via":[{"url":"https://a.example.com","fp":"pa"}]}`), []Entry{a, b}), "kept in use")
	l.entry = ""
	requireThat(t, slices.Equal(push(`{"type":"endpoints","via":[]}`), []Entry(nil)), "removed once off it")
}

// A hub names an entry hub on 443 without the port (https://entry.example.com, https://[2001:db8::1]), as it names
// every public address. What the status file keeps about a failure there reads back in each language the same as the
// link says it, and a saved line whose host is no address stays as it is.
func TestPortlessEntryHubFailuresReadBackInEveryLanguage(t *testing.T) {
	hub := newSSHTestHub(t, "")
	blocked := newGatedDirectListener(t, hub.target, false)
	entry := newFakeEntry(t, tunnelTarget(blocked), hub.target)
	for _, host := range []string{entryHost, "[2001:db8::1]"} {
		at := net.JoinHostPort(strings.Trim(host, "[]"), "443")
		entry.also.Store(&at)
		for _, tc := range []struct {
			name  string
			setup func(*Config)
		}{
			{"offline", func(*Config) { entry.down.Store(true) }},
			{"per-network limit", func(*Config) { entry.refuse.Store(http.StatusTooManyRequests) }},
			{"hub unreachable from it", func(*Config) { entry.refuse.Store(http.StatusServiceUnavailable) }},
			{"refused", func(*Config) { entry.refuse.Store(http.StatusForbidden) }},
			{"another key", func(c *Config) { c.Via[0].FP = hub.pin }},
		} {
			t.Run(host+"/"+tc.name, func(t *testing.T) {
				entry.down.Store(false)
				entry.refuse.Store(0)
				c := entryTestConfig(hub, blocked, entry)
				c.Via = []Entry{{URL: "https://" + host, FP: entry.pin}}
				tc.setup(&c)
				_, err := dialEntry(context.Background(), &c)
				requireThat(t, err != nil, "dialed through %s", host)
				saved := summary(err)
				requireThat(t, strings.HasPrefix(saved, attemptOn(i18n.Default, host, "")), "saved %q", saved)
				for _, lang := range []i18n.Lang{i18n.En, i18n.Ja, i18n.ZhHans} {
					requireEqual(t, StatusErrorText(lang, saved), summaryText(lang, err))
				}
				requireThat(t, strings.HasPrefix(StatusErrorText(i18n.En, saved), attemptOn(i18n.En, host, "")), "read back %q", StatusErrorText(i18n.En, saved))
			})
		}
	}

	reason := i18n.T(i18n.Default, "link-errors.entry_unreachable")
	for _, host := range []string{"user@entry.example.com", "entry example.com", "entry.example.com?x", "\tentry.example.com", "entry"} {
		saved := attemptOn(i18n.Default, host, reason)
		requireEqual(t, StatusErrorText(i18n.En, saved), saved)
	}
	// Only an entry hub goes without its port; any other address has one.
	other := i18n.T(i18n.Default, "link-errors.attempt", i18n.Args{"kind": kindText(i18n.Default, "name"), "host": "hub.example.com", "error": reason})
	requireEqual(t, StatusErrorText(i18n.En, other), other)
}

// attemptOn is how a failure through the entry hub at host reads in l.
func attemptOn(l i18n.Lang, host, reason string) string {
	return i18n.T(l, "link-errors.attempt", i18n.Args{"kind": kindText(l, KindEntry), "host": host, "error": reason})
}

// Pairing through an entry hub the system does not trust (the hub gave no pin for it) says so in the entry hub's
// own words in every language, without the request around them. A wrong hub behind a willing entry hub is still the
// hub's pin, as directly.
func TestPairingThroughAnUntrustedEntryHubSaysWhichHopFailed(t *testing.T) {
	hub := newSSHTestHub(t, "")
	blocked := newGatedDirectListener(t, hub.target, false)
	entry := newFakeEntry(t, tunnelTarget(blocked), hub.target)
	pairLink := func(pin string) string {
		return "persona://link?" + url.Values{
			"url": {"http://127.0.0.1:1"}, "tls": {portOf(blocked.url)}, "fp": {hub.pin}, "hub": {"h1"}, "token": {"jp_pair"},
			"machine": {"laptop"}, "alt": {"https://" + tunnelTarget(blocked)}, "via": {entry.url}, "via_fp": {pin},
		}.Encode()
	}
	_, err := Pair(context.Background(), pairLink(""), "", "", newConfigPath(t))
	requireThat(t, err != nil && entry.connects.Load() == 0, "paired through an untrusted entry hub (tunnels %d): %v", entry.connects.Load(), err)
	requireThat(t, !errors.Is(err, errPin) && !errors.Is(err, errCredentialRefused), "an entry hub's certificate blames the hub: %v", err)
	for _, lang := range []i18n.Lang{i18n.En, i18n.Ja} {
		// The entry hub's own line, among the direct addresses' (theirs carry the request, as they always have).
		text := ErrorText(lang, err)
		line := text[max(0, strings.Index(text, entry.url+": ")):]
		line, _, _ = strings.Cut(line, "\n")
		requireEqual(t, line, entry.url+": "+i18n.T(lang, "link-errors.entry_tls_failed"))
	}

	other := newSSHTestHub(t, "")
	entry.upstream.Store(other.target)
	_, err = Pair(context.Background(), pairLink(entry.pin), "", "", newConfigPath(t))
	requireThat(t, errors.Is(err, errPin), "a wrong hub through the entry hub: %v", err)
}

// Only well-formed addresses count: an entry hub's https URL with a port when it has one, and the hub's tunnel
// address with a name before .persona.invalid and a port a TCP connection can use.
func TestMalformedEntryAddressesAreIgnored(t *testing.T) {
	want := []Entry{{URL: "https://entry.example.com"}}
	requireThat(t, slices.Equal(cleanEntries([]Entry{{URL: "https://entry.example.com:"}, {URL: "https:entry.example.com"},
		{URL: "https://entry.example.com"}}), want), "entries %+v", cleanEntries([]Entry{{URL: "https://entry.example.com:"}}))

	target := func(hub, endpoint string) string {
		return entryTarget(&Config{Hub: hub, FP: "pin", Endpoints: []Endpoint{{URL: endpoint, Kind: "name"}}, Via: want})
	}
	for _, tc := range []struct{ hub, endpoint string }{
		{"", "https://.persona.invalid:18662"},
		{"h1", "https://h1.persona.invalid:99999"},
		{"", "https://h1.persona.invalid:99999"},
		{"h1", "https://h1.persona.invalid:0"},
	} {
		requireEqual(t, target(tc.hub, tc.endpoint), "")
	}
	requireEqual(t, target("", "https://h1.persona.invalid:18662"), "https://h1.persona.invalid:18662")
	requireEqual(t, target("H1", "https://h1.persona.invalid.:18662"), "https://h1.persona.invalid:18662")
}

// An entry hub at its per-network tunnel limit (429) pauses the link as the hub's own 429 does: its Retry-After
// counts and no recovery probe opens more tunnels through it meanwhile. An outbound proxy's refusal is unchanged.
func TestABusyEntryHubPausesTheRecoveryProbes(t *testing.T) {
	hub := newSSHTestHub(t, "")
	blocked := newGatedDirectListener(t, hub.target, false)
	entry := newFakeEntry(t, tunnelTarget(blocked), hub.target)
	entry.refuse.Store(http.StatusTooManyRequests)
	c := entryTestConfig(hub, blocked, entry)
	_, err := dialActive(context.Background(), &c, "", "", nil)
	requireThat(t, err != nil && blocked.attempts.Load() > 0, "dialed (direct attempts %d)", blocked.attempts.Load())
	wait, probe := retryWait(err, 0)
	requireThat(t, wait == time.Second && !probe, "retry after %s, probing %v: %v", wait, probe, err)
	wait, probe = retryWait(err, 5*time.Second)
	requireThat(t, wait == 5*time.Second && !probe, "retry after %s, probing %v", wait, probe)

	// A relay holds the link no longer than the longest backoff, whatever it asks.
	entry.busyFor.Store(86400)
	_, err = dialActive(context.Background(), &c, "", "", nil)
	wait, probe = retryWait(err, 0)
	requireThat(t, wait == time.Minute && !probe, "retry after %s, probing %v: %v", wait, probe, err)

	_, probe = retryWait(&attemptError{ep: Endpoint{Kind: KindProxy}, err: refusedError(false, http.StatusTooManyRequests)}, 5*time.Second)
	requireThat(t, probe, "a proxy's 429 stops the probes")
}
