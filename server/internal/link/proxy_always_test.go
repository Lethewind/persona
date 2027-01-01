package link

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/i18n"
)

// Proxy-only mode (Config.ProxyAlways, #12299): active mode goes only through the outbound proxy. These tests keep the
// hub's direct address reachable and count every TLS dial to it, so "only through the proxy" is measured.

// proxyOnlySetup is a hub reachable directly (counted by direct) and through proxy, and a link.json at path paired
// with it, the proxy saved and proxy-only mode as on says.
func proxyOnlySetup(t *testing.T, on bool) (hub *sshTestHub, direct *gatedDirectListener, proxy *connectProxy, ep Endpoint, path string) {
	t.Helper()
	hub = newSSHTestHub(t, "")
	direct = newGatedDirectListener(t, hub.target, true)
	proxy = newConnectProxy(t, hub.target, nil)
	ep, path = proxyOnlyConfig(t, on, hub, direct, proxy)
	return
}

// memoryProxyOnlySetup is proxyOnlySetup on a memoryNetwork, for a test in a synctest bubble.
func memoryProxyOnlySetup(t *testing.T, on bool) (hub *sshTestHub, direct *gatedDirectListener, proxy *connectProxy, ep Endpoint, path string) {
	t.Helper()
	network := newMemoryNetwork(t)
	hub = network.testHub("")
	direct = network.gate(proxyableLocalhost(t)+":18663", hub.target, true)
	proxy = network.connectProxy("192.0.2.30:3128", hub.target)
	ep, path = proxyOnlyConfig(t, on, hub, direct, proxy)
	return
}

func proxyOnlyConfig(t *testing.T, on bool, hub *sshTestHub, direct *gatedDirectListener, proxy *connectProxy) (ep Endpoint, path string) {
	t.Helper()
	ep = Endpoint{URL: "https://" + proxyableLocalhost(t) + ":" + portOf(direct.url), Kind: "name"}
	path = newConfigPath(t)
	saveTestConfig(t, path, Config{Hub: "h1", Machine: "laptop", FP: hub.pin, Token: "jd_ssh", Proxy: proxy.url, ProxyAlways: on, Endpoints: []Endpoint{ep}})
	return
}

func TestRouteOrderProxyOnly(t *testing.T) {
	eps := []Endpoint{{URL: "https://hub.example.com", Kind: "name"}}
	ssh := &SSH{Server: "user@example.com"}
	only := &Config{Endpoints: eps, ProxyAlways: true}
	for _, last := range []string{"", "name", KindProxy, KindSSH} {
		for _, available := range []bool{true, false} {
			checkSlice(t, routeOrder(only, available, last), []string{KindProxy})
		}
	}
	for _, tc := range []struct {
		name   string
		config Config
		proxy  bool
		last   string
		want   []string
	}{
		{"optional SSH", Config{Endpoints: eps, SSH: ssh, ProxyAlways: true}, true, KindSSH, []string{KindProxy}},
		{"no candidates", Config{SSH: ssh, ProxyAlways: true}, false, "", []string{KindProxy}},
		{"both exclusive", Config{Endpoints: eps, SSH: &SSH{Server: ssh.Server, Always: true}, ProxyAlways: true}, true, KindProxy, []string{KindSSH}},
		{"all available", Config{Endpoints: eps, SSH: ssh}, true, "", []string{"", KindProxy, KindSSH}},
	} {
		t.Run(tc.name, func(t *testing.T) { checkSlice(t, routeOrder(&tc.config, tc.proxy, tc.last), tc.want) })
	}
}

// The first dial, a stream on the link, and a reconnect after the hub restarts all go through the proxy, with the
// hub's direct address answering and never dialed.
func TestProxyOnlyCarriesTheLinkStreamsAndReconnects(t *testing.T) {
	hub, direct, proxy, ep, path := proxyOnlySetup(t, true)
	node := newFakeNode(t)
	ch, _ := runLink(t, Options{Path: path, Target: node.path, PairCheck: 30 * time.Millisecond, DirectRetryEvery: time.Hour})

	st := waitFor(t, ch, inState("connected"))
	requireThat(t, st.Kind == KindProxy && st.Address == ep.URL && st.Proxy == RedactedProxy(proxy.url), "status %+v", st)
	first := <-hub.links
	checkProxyStream(t, hub, first.conn)
	requireEqual(t, proxy.connects.Load(), 2)

	_ = first.conn.Close(websocket.StatusGoingAway, "restart")
	again := waitFor(t, ch, func(s Status) bool { return s.State == "connected" && s.Kind == KindProxy && s.Conn > st.Conn })
	<-hub.links
	requireEqual(t, proxy.connects.Load(), 3)

	// A new proxy URL saved while connected moves the link to the new proxy, still never dialing direct: serve
	// follows the proxy setting on a link through the proxy, not only on a fallback one.
	other := newConnectProxy(t, hub.target, nil)
	requireNoError(t, SetProxy(path, other.url))
	moved := waitFor(t, ch, func(s Status) bool { return s.State == "connected" && s.Conn > again.Conn })
	requireThat(t, moved.Kind == KindProxy && moved.Address == ep.URL && moved.Proxy == RedactedProxy(other.url), "after a new proxy URL: %+v", moved)
	<-hub.links
	if n := other.connects.Load(); n == 0 {
		t.Fatal("the link did not go through the new proxy")
	}
	requireEqual(t, direct.attempts.Load(), 0)
}

// On a proxy-only link neither the periodic direct retry nor a network change dials the hub directly.
func TestProxyOnlyNeverProbesDirect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub, direct, _, _, path := memoryProxyOnlySetup(t, true)
		check := make(chan struct{}, 1)
		ch, _ := runLink(t, Options{Path: path, Check: check, PairCheck: 30 * time.Millisecond, DirectRetryEvery: 50 * time.Millisecond})
		st := waitFor(t, ch, inState("connected"))
		requireThat(t, st.Kind == KindProxy, "status %+v", st)
		over := <-hub.links
		// The network changed, three times: Check holds one, so the fourth send returns once the loop has taken three.
		for range 4 {
			check <- struct{}{}
		}
		time.Sleep(500 * time.Millisecond) // sleep-ok: no event marks a direct dial that never happens; ten retry periods
		synctest.Wait()
		n := direct.attempts.Load()
		requireThat(t, n == 0, "proxy-only probed the hub directly %d times", n)
		requireOpen(t, over.ended, "the link through the proxy was dropped")
	})
}

// The backoff probe looks only through the proxy: a direct address that answers does not count, and without a proxy
// for the candidates there is no probe.
func TestHubProbeProxyOnly(t *testing.T) {
	hub, direct, proxy, ep, _ := proxyOnlySetup(t, true)
	c := &Config{FP: hub.pin, Proxy: proxy.url, ProxyAlways: true, Endpoints: []Endpoint{ep}}
	probe := hubProbe(c)
	requireThat(t, probe != nil, "no probe through the proxy")
	if !probe(t.Context()) || len(proxy.asked()) == 0 {
		t.Fatalf("hub health did not answer through the proxy (asked %v)", proxy.asked())
	}
	proxy.refuse.Store(http.StatusBadGateway)
	requireThat(t, !probe(t.Context()), "the direct address counted while the proxy refused")
	n := direct.attempts.Load()
	requireThat(t, n == 0, "the probe dialed the hub directly %d times", n)
	// With the switch off the same configuration probes direct too (today's probe).
	off := *c
	off.ProxyAlways = false
	if probe := hubProbe(&off); probe == nil || !probe(t.Context()) || direct.attempts.Load() == 0 {
		t.Fatalf("off: no direct probe (attempts %d)", direct.attempts.Load())
	}
	t.Setenv("NO_PROXY", strings.Split(strings.TrimPrefix(ep.URL, "https://"), ":")[0])
	requireThat(t, hubProbe(c) == nil, "a probe without a proxy for the candidates")
}

// Without a usable proxy at run time (a hand-edited "off", NO_PROXY covering every candidate, or loopback-only
// candidates) proxy-only mode says so and never dials direct.
func TestProxyOnlyWithoutAProxy(t *testing.T) {
	hub, direct, proxy, ep, path := proxyOnlySetup(t, true)
	host := strings.Split(strings.TrimPrefix(ep.URL, "https://"), ":")[0]
	c := &Config{Hub: "h1", Machine: "laptop", FP: hub.pin, Token: "jd_ssh", Proxy: proxy.url, ProxyAlways: true, Endpoints: []Endpoint{ep}}
	try := func(name string, c *Config) {
		t.Helper()
		l, err := dialActive(context.Background(), c, "", "", nil)
		if err == nil {
			l.closeNow()
			t.Fatalf("%s: connected (%s)", name, l.ep.Kind)
		}
		requireThat(t, errors.Is(err, errProxyOnlyNone) && strings.Contains(err.Error(), defaultText("link-errors.proxy_only_none")), "%s: %v", name, err)
	}
	off := *c
	off.Proxy = ProxyOff
	t.Setenv("HTTPS_PROXY", proxy.url) // off means not even the environment's
	try("off", &off)
	t.Setenv("HTTPS_PROXY", "")
	loopback := *c
	loopback.Endpoints = []Endpoint{{URL: direct.url, Kind: "lan"}}
	try("loopback", &loopback)
	t.Setenv("NO_PROXY", host)
	try("NO_PROXY", c)

	// Running: the clear error in the status (in other languages too), and still no direct dial.
	ch, _ := runLink(t, Options{Path: path, PairCheck: 30 * time.Millisecond, DirectRetryEvery: 50 * time.Millisecond})
	st := waitFor(t, ch, func(s Status) bool { return s.State == "waiting" && s.Error != "" })
	if !strings.Contains(st.Error, defaultText("link-errors.proxy_only_none")) ||
		!strings.Contains(StatusErrorText(i18n.En, st.Error), i18n.T(i18n.En, "link-errors.proxy_only_none")) {
		t.Fatalf("status error %q (en %q)", st.Error, StatusErrorText(i18n.En, st.Error))
	}
	if direct.attempts.Load() != 0 || proxy.connects.Load() != 0 {
		t.Fatalf("direct %d, CONNECTs %d", direct.attempts.Load(), proxy.connects.Load())
	}
}

// Turning the switch on while connected directly moves the link to the proxy, which then stays; turning it off
// reconnects, and direct candidates take over again as before.
func TestProxyOnlyTurnedOnAndOffWhileConnected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub, direct, proxy, ep, path := memoryProxyOnlySetup(t, false)
		ch, _ := runLink(t, Options{Path: path, PairCheck: 30 * time.Millisecond, DirectRetryEvery: 50 * time.Millisecond})
		st := waitFor(t, ch, inState("connected"))
		if st.Kind != "name" || st.Address != ep.URL || proxy.connects.Load() != 0 {
			t.Fatalf("off, direct first: %+v (CONNECTs %d)", st, proxy.connects.Load())
		}
		directLink := <-hub.links

		attempts := direct.attempts.Load()
		requireNoError(t, SetProxyAlways(path, true))
		on := waitFor(t, ch, func(s Status) bool { return s.State == "connected" && s.Conn > st.Conn })
		requireThat(t, on.Kind == KindProxy, "on: %+v", on)
		<-hub.links
		receiveWithin(t, directLink.ended, 5*time.Second, "the direct link stayed open")
		time.Sleep(500 * time.Millisecond) // sleep-ok: no event marks a direct dial that never happens; ten retry periods
		synctest.Wait()
		got := direct.attempts.Load()
		requireThat(t, got == attempts, "proxy-only dialed direct: %d -> %d", attempts, got)

		requireNoError(t, SetProxyAlways(path, false))
		back := waitFor(t, ch, func(s Status) bool { return s.State == "connected" && s.Kind != KindProxy })
		requireThat(t, back.Kind == "name" && back.Address == ep.URL && back.Proxy == "", "back direct: %+v", back)
	})
}

// Turned off while the hub's direct address is down, proxy-only mode leaves the link on the proxy as an ordinary
// fallback: the periodic direct retry runs again, and moves the link back once the direct address answers.
func TestProxyOnlyTurnedOffFallsBackThenReturnsDirect(t *testing.T) {
	hub, direct, proxy, ep, path := proxyOnlySetup(t, true)
	ch, _ := runLink(t, Options{Path: path, PairCheck: 30 * time.Millisecond, DirectRetryEvery: 50 * time.Millisecond})
	st := waitFor(t, ch, inState("connected"))
	requireThat(t, st.Kind == KindProxy, "on: %+v", st)
	<-hub.links

	direct.allowed.Store(false)
	requireNoError(t, SetProxyAlways(path, false))
	fallback := waitFor(t, ch, func(s Status) bool { return s.State == "connected" && s.Conn > st.Conn })
	requireThat(t, fallback.Kind == KindProxy && fallback.Proxy == RedactedProxy(proxy.url), "off, direct down: %+v", fallback)
	overProxy := <-hub.links
	// The direct retry is back: it dials the hub directly, is refused, and the link stays on the proxy.
	tried := direct.attempts.Load()
	eventually(t, func() bool { return direct.attempts.Load() >= tried+2 })
	requireOpen(t, overProxy.ended, "a refused direct retry dropped the link through the proxy")

	direct.allowed.Store(true)
	back := waitFor(t, ch, func(s Status) bool { return s.State == "connected" && s.Kind != KindProxy })
	requireThat(t, back.Kind == "name" && back.Address == ep.URL && back.Proxy == "", "back direct: %+v", back)
	<-hub.links
	receiveWithin(t, overProxy.ended, 5*time.Second, "the link through the proxy stayed open")
}

// Proxy-only mode turned on just before the hub replaces the link (4001) cuts replaceWait short: after the link
// ends, a proxy_always that differs from the one it ran with counts as a change written while it was up, so the next
// look at link.json comes back at once, through the proxy.
func TestProxyOnlyTurnedOnBeforeAReplacedLinkComesBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hub, _, _, _, path := memoryProxyOnlySetup(t, false)
		// PairCheck paces both the connected link's look at link.json and the wait's: a second leaves the write below
		// to the wait after the link nearly always.
		ch, _ := runLink(t, Options{Path: path, PairCheck: time.Second, DirectRetryEvery: time.Hour})
		st := waitFor(t, ch, inState("connected"))
		requireThat(t, st.Kind == "name", "off, direct first: %+v", st)
		first := <-hub.links
		requireNoError(t, SetProxyAlways(path, true))
		_ = first.conn.Close(CloseReplaced, "replaced")
		back := waitForSSHReady(t, ch, func(s Status) bool { return s.State == "connected" && s.Conn > st.Conn })
		requireThat(t, back.Kind == KindProxy, "after the replaced link: %+v", back)
		// The client announces the new socket before the test hub finishes its initial messages.
		receiveWithin(t, hub.links, 5*time.Second, "the hub did not finish starting the replacement link")
	})
}

func TestRepairedFollowsProxyAlways(t *testing.T) {
	path := newConfigPath(t)
	ep := Endpoint{URL: unroutable, Kind: "ipv4"}
	c := &Config{Hub: "h1", Machine: "laptop", FP: "pin", Token: "jd_x", Proxy: "http://proxy.example:8080", Endpoints: []Endpoint{ep}}
	saveTestConfig(t, path, *c)
	requireThat(t, !repaired(path, c, false) && directHandoffConfig(path, c, ep) != nil, "an unchanged link.json")
	requireNoError(t, SetProxyAlways(path, true))
	// Turned on: every link moves, a direct one included; a direct candidate found on a fallback route is not taken.
	requireThat(t, repaired(path, c, false) && repaired(path, c, true), "turning proxy-only mode on did not move the link")
	requireThat(t, directHandoffConfig(path, c, ep) == nil, "a direct handoff under proxy-only mode")
	// On, and on the proxy: a new proxy URL is followed.
	on := *c
	on.ProxyAlways = true
	requireThat(t, !repaired(path, &on, true), "an unchanged proxy-only link.json")
	requireNoError(t, SetProxy(path, "http://other.example:3128"))
	requireThat(t, repaired(path, &on, true), "a proxy-only link kept the old proxy")
	// Turned off: the link moves, and direct candidates are back.
	requireNoError(t, SetProxyAlways(path, false))
	on.Proxy = "http://other.example:3128"
	requireThat(t, repaired(path, &on, true), "turning proxy-only mode off did not move the link")
}

// Pairing with proxy-only mode on goes only through the proxy, the hub's direct address answering, and keeps the mode.
func TestPairProxyOnly(t *testing.T) {
	host := proxyableLocalhost(t)
	hub := newSSHTestHub(t, "")
	direct := newGatedDirectListener(t, hub.target, true)
	proxy := newConnectProxy(t, hub.target, nil)
	path := newConfigPath(t)
	requireNoError(t, SetProxy(path, proxy.url))
	requireNoError(t, SetProxyAlways(path, true))
	rawLink := "persona://link?" + url.Values{
		"url": {"http://" + host + ":1"}, "tls": {portOf(direct.url)}, "fp": {hub.pin}, "hub": {"h1"}, "token": {"jp_pair"}, "machine": {"laptop"},
	}.Encode()
	// Always use SSH cannot come with it.
	if _, err := PairWithSSH(context.Background(), rawLink, "", "", path, &SSH{Server: "user@example.com", Always: true}); !errors.Is(err, ErrSSHAlwaysProxyAlways) {
		t.Fatalf("pair with Always use SSH: %v", err)
	}
	c, err := Pair(context.Background(), rawLink, "", "", path)
	requireThat(t, err == nil, "pair: %v", err)
	if c.Token != "jd_ssh" || direct.attempts.Load() != 0 || proxy.connects.Load() != 1 {
		t.Fatalf("paired %+v (direct %d, CONNECTs %d)", c, direct.attempts.Load(), proxy.connects.Load())
	}
	if f, err := Load(path); err != nil || f.Proxy != proxy.url || !f.ProxyAlways || f.Token != "jd_ssh" {
		t.Fatalf("link.json after pairing: %+v %v", f, err)
	}
}

func TestSetProxyAlways(t *testing.T) {
	path := newConfigPath(t)
	read := func() *Config {
		t.Helper()
		c, err := Read(path)
		requireNoError(t, err)
		return c
	}
	// A URL saved in link.json first: not set, off, or only in the environment are refused.
	t.Setenv("HTTPS_PROXY", "http://proxy.example:3128")
	if err := SetProxyAlways(path, true); !errors.Is(err, ErrProxyAlwaysNeedsURL) {
		t.Fatalf("no proxy saved: %v", err)
	}
	requireNoError(t, SetProxy(path, ProxyOff))
	if err := SetProxyAlways(path, true); !errors.Is(err, ErrProxyAlwaysNeedsURL) || read().ProxyAlways {
		t.Fatalf("proxy off: %v", err)
	}
	requireNoError(t, SetProxy(path, "http://proxy.example:8080"))
	if err := SetProxyAlways(path, true); err != nil || !read().ProxyAlways {
		t.Fatalf("on: %v", err)
	}
	// A new URL keeps it; --off and --env turn it off.
	if err := SetProxy(path, "http://other.example:8080"); err != nil || !read().ProxyAlways {
		t.Fatalf("a new URL: %v", err)
	}
	for _, raw := range []string{ProxyOff, ""} {
		requireNoError(t, SetProxy(path, "http://proxy.example:8080"))
		requireNoError(t, SetProxyAlways(path, true))
		if err := SetProxy(path, raw); err != nil || read().ProxyAlways {
			t.Fatalf("SetProxy(%q) kept proxy-only mode: %v", raw, err)
		}
	}
	// Always use SSH and proxy-only mode exclude each other; an SSH tunnel it need not use does not.
	requireNoError(t, SetProxy(path, "http://proxy.example:8080"))
	requireNoError(t, SetProxyAlways(path, true))
	if _, err := SetSSH(path, &SSH{Server: "user@example.com", Target: "127.0.0.1:18663", Always: true}); !errors.Is(err, ErrSSHAlwaysProxyAlways) {
		t.Fatalf("SetSSH Always under proxy-only mode: %v", err)
	}
	if c := read(); c.SSH != nil {
		t.Fatalf("a refused SetSSH saved %+v", c.SSH)
	}
	if _, err := SetSSH(path, &SSH{Server: "user@example.com", Target: "127.0.0.1:18663"}); err != nil {
		t.Fatalf("SetSSH without Always: %v", err)
	}
	if err := SetProxyAlways(path, false); err != nil || read().ProxyAlways {
		t.Fatalf("off: %v", err)
	}
	if _, err := SetSSH(path, &SSH{Server: "user@example.com", Target: "127.0.0.1:18663", Always: true}); err != nil {
		t.Fatal(err)
	}
	if err := SetProxyAlways(path, true); !errors.Is(err, ErrProxyAlwaysSSHAlways) || read().ProxyAlways {
		t.Fatalf("proxy-only under Always use SSH: %v", err)
	}
	// Turning it off is always allowed.
	requireNoError(t, SetProxyAlways(path, false))
	// The refusals say what to do, in every language.
	for _, err := range []error{ErrProxyAlwaysNeedsURL, ErrProxyAlwaysSSHAlways, ErrSSHAlwaysProxyAlways} {
		for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			txt := ErrorText(l, err)
			checkThat(t, strings.Contains(txt, "persona-link"), "%s: %q", l, txt)
		}
	}
}

// The switch is part of the route fingerprint, so a hint saved with it on does not order routes once it is off;
// while off the fingerprint is the one saved before the switch existed.
func TestRouteFingerprintFollowsProxyAlways(t *testing.T) {
	c := &Config{Hub: "h1", Machine: "laptop", Token: "jd_x", FP: "pin", Proxy: "http://proxy.example:8080"}
	proxy, noProxy := proxySettings(c)
	before := routeFingerprint(struct {
		Hub, Machine, Token, FP, Trust, ConfigProxy, Proxy, NoProxy string
		SSH                                                         *SSH
	}{Hub: c.Hub, Machine: c.Machine, Token: c.Token, FP: c.FP, Trust: c.Trust, ConfigProxy: c.Proxy, Proxy: proxy, NoProxy: noProxy, SSH: c.SSH})
	got := pairingFingerprint(c)
	requireThat(t, got == before, "off: the fingerprint changed from the one saved before proxy-only mode")
	on := *c
	on.ProxyAlways = true
	requireThat(t, pairingFingerprint(&on) != before, "on: the fingerprint did not change")
}
