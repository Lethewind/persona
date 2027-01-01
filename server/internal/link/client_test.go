package link

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/testkit"
)

func pinOf(srv *httptest.Server) string {
	sum := sha256.Sum256(srv.Certificate().RawSubjectPublicKeyInfo)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func TestRankedTriesTheLANFirst(t *testing.T) {
	got := Ranked([]Endpoint{
		{URL: "https://hub.example.com:18662", Kind: "name"},
		{URL: "https://[2001:db8::1]:18662", Kind: "ipv6"},
		{URL: "https://203.0.113.5:18662", Kind: "ipv4"},
		{URL: "https://192.0.2.10:18662", Kind: "lan"},
		{URL: "https://own.example.com:18662", Kind: "name", Manual: true},
		{URL: "https://192.0.2.10:18662", Kind: "lan"},
	})
	var order []string
	for _, e := range got {
		order = append(order, e.URL)
	}
	want := []string{"https://192.0.2.10:18662", "https://[2001:db8::1]:18662", "https://own.example.com:18662",
		"https://hub.example.com:18662", "https://203.0.113.5:18662"}
	requireThat(t, strings.Join(order, " ") == strings.Join(want, " "), "order %v", order)
	for raw, kind := range map[string]string{"https://[fd00::2]:1": "lan", "https://[fe80::1]:1": "lan", "https://[2400::1]:1": "ipv6",
		"https://8.8.8.8:1": "ipv4", "https://nas.example.com:1": "name", "https://127.0.0.1:1": "lan"} {
		got := KindOf(raw)
		checkThat(t, got == kind, "KindOf(%s) = %s, want %s", raw, got, kind)
	}
}

func TestParsePairLink(t *testing.T) {
	q := url.Values{"url": {"http://[fd00::10]:18660"}, "token": {"jp_x"}, "hub": {"h1"}, "fp": {"pin"}, "tls": {"18662"},
		"alt": {"https://[2400::1]:18662", "https://hub.example.com:18662"}, "machine": {"laptop"}}
	token, c, err := parsePairLink("persona://link?" + q.Encode())
	requireThat(t, err == nil && token == "jp_x" && c.Machine == "laptop" && c.Hub == "h1" && c.FP == "pin", "%v %+v", err, c)
	var urls []string
	for _, e := range c.Endpoints {
		urls = append(urls, e.Kind+" "+e.URL)
	}
	requireThat(t, strings.Join(urls, ", ") == "lan https://[fd00::10]:18662, ipv6 https://[2400::1]:18662, name https://hub.example.com:18662", "candidates %v", urls)
	// The apps' link works too; the machine then comes from the command line.
	q.Del("machine")
	if _, c, err = parsePairLink(" persona://pair?" + q.Encode() + "\n"); err != nil || c.Machine != "" {
		t.Fatalf("%v %+v", err, c)
	}
	q.Del("tls")
	if _, _, err = parsePairLink("persona://pair?" + q.Encode()); err == nil || !strings.Contains(err.Error(), "TLS") {
		t.Fatalf("without TLS: %v", err)
	}
	for _, bad := range []string{"https://example.com", "persona://open?x=1", "not a link"} {
		_, _, err := parsePairLink(bad)
		checkThat(t, err != nil, "%q parsed", bad)
	}
}

func TestAddresses(t *testing.T) {
	path := newConfigPath(t)
	if _, err := AddAddress(path, "hub.example.com"); err == nil {
		t.Fatal("added before pairing")
	}
	saveTestConfig(t, path, Config{Machine: "laptop", FP: "pin", Token: "jd_x", Endpoints: []Endpoint{{URL: "https://192.0.2.10:18662", Kind: "lan"}}})
	e, err := AddAddress(path, "hub.example.com")
	requireThat(t, err == nil && e.URL == "https://hub.example.com:18662" && e.Kind == "name" && e.Manual, "%v %+v", err, e)
	for _, bad := range []string{"http://hub.example.com:18660", "ftp://x", "https://hub.example.com:99999"} {
		_, err := AddAddress(path, bad)
		checkThat(t, err != nil, "%q added", bad)
	}
	requireNoError(t, RemoveAddress(path, "https://hub.example.com:18662"))
	c, _ := Load(path)
	if len(c.Endpoints) != 1 || c.Endpoints[0].Manual {
		t.Fatalf("after remove %+v", c.Endpoints)
	}
}

func TestBackoffStaysWithinItsBounds(t *testing.T) {
	var b backoff
	for i, ceiling := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second,
		32 * time.Second, time.Minute, time.Minute, time.Minute} {
		if d := b.next(); d < ceiling/2 || d > ceiling {
			t.Fatalf("attempt %d waits %s, want within [%s, %s]", i, d, ceiling/2, ceiling)
		}
	}
}

func TestRaceStartsInTurnAndKeepsTheFirstThatWorks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		eps := []Endpoint{{URL: "https://a", Kind: "lan"}, {URL: "https://b", Kind: "ipv6"}, {URL: "https://c", Kind: "name"}}
		start := time.Now()
		got, ep, err := race(context.Background(), eps, func(ctx context.Context, ep Endpoint) (string, error) {
			if ep.URL == "https://a" { // the LAN address of a network this laptop is not on: hangs
				<-ctx.Done()
				return "", ctx.Err()
			}
			return ep.URL, nil
		}, func(string) {})
		requireThat(t, err == nil && got == "https://b" && ep.URL == "https://b", "%v %s %+v", err, got, ep)
		took := time.Since(start)
		requireThat(t, took == stagger, "took %s: b starts one stagger after a, and a hanging does not hold it up", took)
		// The LAN answers last but answers: the winner is kept, the latecomer closed.
		var dropped atomic.Int32
		got, _, _ = race(context.Background(), eps[:2], func(ctx context.Context, ep Endpoint) (string, error) {
			if ep.URL == "https://a" {
				time.Sleep(stagger + 100*time.Millisecond)
			}
			return ep.URL, nil
		}, func(string) { dropped.Add(1) })
		requireThat(t, got == "https://b", "winner %s", got)
		eventually(t, func() bool { return dropped.Load() == 1 })
		_, _, err = race(context.Background(), eps[:2], func(ctx context.Context, ep Endpoint) (string, error) {
			return "", &httpError{status: http.StatusUnauthorized}
		}, func(string) {})
		var he *httpError
		if !errors.As(err, &he) || he.status != http.StatusUnauthorized || !strings.Contains(summary(err), "\u5185\u7f51 a\uff1aPersona \u670d\u52a1\u5668\u56de\u4e86 HTTP 401") {
			t.Fatalf("joined error %v / %q", err, summary(err))
		}
	})
}

func eventually(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		requireThat(t, !time.Now().After(deadline), "timed out")
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPinnedRefusesAnotherHub(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	resp, err := Pinned("not-its-pin").Get(srv.URL)
	if err == nil {
		resp.Body.Close()
		t.Fatal("talked to a hub with another key")
	}
	requireThat(t, errors.Is(err, errPin), "error %v", err)
	requireEqual(t, describe(err), errPin.Error())
	resp, err = Pinned(pinOf(srv)).Get(srv.URL)
	requireNoError(t, err)
	resp.Body.Close()
}

// fakeHub accepts links; serve runs each one after its hello.
func fakeHub(t *testing.T, serve func(*websocket.Conn)) (*httptest.Server, *atomic.Int32) {
	return fakeHubHello(t, func(c *websocket.Conn, _ Message) { serve(c) })
}

// fakeHubHello is fakeHub whose serve gets the hello too.
func fakeHubHello(t *testing.T, serve func(*websocket.Conn, Message)) (*httptest.Server, *atomic.Int32) {
	handler, n := fakeHubHandler(serve)
	srv := httptest.NewTLSServer(handler)
	t.Cleanup(srv.Close)
	return srv, n
}

// memoryFakeHub is fakeHub on a memoryNetwork, for a test in a synctest bubble.
func memoryFakeHub(t *testing.T, serve func(*websocket.Conn)) (*httptest.Server, *atomic.Int32) {
	handler, n := fakeHubHandler(func(c *websocket.Conn, _ Message) { serve(c) })
	return memoryServer(t, handler), n
}

func fakeHubHandler(serve func(*websocket.Conn, Message)) (http.Handler, *atomic.Int32) {
	var n atomic.Int32
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != Path || r.Header.Get("Authorization") != "Bearer jd_x" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		var hello Message
		if _, b, err := c.Read(r.Context()); err != nil || json.Unmarshal(b, &hello) != nil || hello.Type != "hello" || hello.Machine != "laptop" {
			return
		}
		n.Add(1)
		serve(c, hello)
	}), &n
}

func runAgainst(t *testing.T, srv *httptest.Server, token string, o Options) chan Status {
	t.Helper()
	if o.Path == "" {
		o.Path = newConfigPath(t)
	}
	_ = Update(o.Path, func(c *Config) error {
		*c = Config{Machine: "laptop", FP: pinOf(srv), Token: token, Endpoints: []Endpoint{{URL: srv.URL, Kind: "lan"}}}
		return nil
	})
	ch, _ := runLink(t, o)
	return ch
}

func waitFor(t *testing.T, ch chan Status, ok func(Status) bool) Status {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case s := <-ch:
			if ok(s) {
				return s
			}
		case <-timeout:
			t.Fatal("no such status")
		}
	}
}

func TestLinkNoticesAHubThatStoppedAnswering(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv, _ := memoryFakeHub(t, func(*websocket.Conn) { <-t.Context().Done() }) // never reads again: no pongs
		ch := runAgainst(t, srv, "jd_x", Options{PingEvery: 50 * time.Millisecond, PingTimeout: 50 * time.Millisecond})
		waitFor(t, ch, func(s Status) bool { return s.State == "connected" && s.Kind == "lan" && s.Address == srv.URL })
		s := waitFor(t, ch, inState("waiting"))
		requireThat(t, strings.Contains(s.Error, "\u5fc3\u8df3") && s.Retry != nil, "status %+v", s)
	})
}

// A heartbeat a hub sets is brought into range; half of one, or nonsense, is none (the caller keeps its own).
func TestPingTimesKeepsAHubsHeartbeatInRange(t *testing.T) {
	for _, tc := range []struct {
		every, timeout int64
		want           [2]time.Duration
		ok             bool
	}{
		{30000, 90000, [2]time.Duration{30 * time.Second, 90 * time.Second}, true},
		{1, 1, [2]time.Duration{MinPing, MinPing}, true},
		{3600000, math.MaxInt64, [2]time.Duration{MaxPing, MaxPing}, true},
		{0, 5000, [2]time.Duration{}, false},
		{10000, -1, [2]time.Duration{}, false},
		{-10_000_000_000_000, 5000, [2]time.Duration{}, false}, // would wrap round to a positive Duration
		{10000, math.MinInt64, [2]time.Duration{}, false},
	} {
		every, timeout, ok := PingTimesMS(tc.every, tc.timeout)
		if ok != tc.ok || (ok && [2]time.Duration{every, timeout} != tc.want) {
			t.Errorf("%d / %d ms: %s, %s, %v", tc.every, tc.timeout, every, timeout, ok)
		}
	}
	o := Options{PingEvery: time.Hour, PingTimeout: time.Minute}
	for _, m := range []Message{{}, {PingMS: 30000}, {PingMS: -1, PingTimeoutMS: 5000}} {
		got := o.heartbeatOf(m)
		checkThat(t, got == (heartbeat{time.Hour, time.Minute, false}) && got.check() == checkPing, "%+v: %+v, want Options'", m, got)
	}
	got := o.heartbeatOf(Message{PingMS: 20000, PingTimeoutMS: 60000})
	if got != (heartbeat{20 * time.Second, time.Minute, true}) || got.check() != time.Minute {
		t.Errorf("the hub's: %+v, a check waits %s", got, got.check())
	}
	// A network change is still noticed quickly when the hub's pongs may come sooner than checkPing.
	checkEqual(t, o.heartbeatOf(Message{PingMS: 1000, PingTimeoutMS: 1000}).check(), checkPing)
}

// The hub's heartbeat (endpoints) replaces this side's on the link, either way, without reconnecting.
func TestLinkFollowsTheHubsHeartbeat(t *testing.T) {
	t.Run("shorter", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv, _ := memoryFakeHub(t, func(c *websocket.Conn) {
				_ = c.Write(context.Background(), websocket.MessageText, []byte(`{"type":"endpoints","ping_ms":50,"ping_timeout_ms":50}`))
				<-t.Context().Done() // never reads again: no pongs
			})
			ch := runAgainst(t, srv, "jd_x", Options{}) // 10 s and 5 s: the link would stay 15 s
			waitFor(t, ch, inState("connected"))
			start := time.Now()
			s := waitFor(t, ch, inState("waiting"))
			if !strings.Contains(s.Error, "\u5fc3\u8df3") || time.Since(start) > 5*time.Second {
				t.Fatalf("after %s: %+v", time.Since(start), s)
			}
		})
	})
	t.Run("longer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			srv, _ := memoryFakeHub(t, func(c *websocket.Conn) {
				_ = c.Write(context.Background(), websocket.MessageText, []byte(`{"type":"endpoints","ping_ms":60000,"ping_timeout_ms":60000}`))
				<-t.Context().Done() // no pongs: a slow link's, as far as this side can tell
			})
			// Options' first ping would be due after a second and give up 50 ms later; the hub's is a minute away.
			ch := runAgainst(t, srv, "jd_x", Options{PingEvery: time.Second, PingTimeout: 50 * time.Millisecond})
			waitFor(t, ch, inState("connected"))
			hold := time.After(2500 * time.Millisecond)
			for {
				select {
				case s := <-ch:
					requireThat(t, s.State == "connected", "dropped despite the hub's longer heartbeat: %+v", s)
				case <-hold:
					return
				}
			}
		})
	})
}

func TestLinkReportsARefusedCredential(t *testing.T) {
	srv, _ := fakeHub(t, func(*websocket.Conn) {})
	ch := runAgainst(t, srv, "jd_other", Options{})
	s := waitFor(t, ch, func(s Status) bool { return s.State != "connecting" })
	requireThat(t, s.State == "refused" && strings.Contains(s.Error, "重新配对"), "status %+v", s)
}

// A new credential written while the hub refuses the old one (persona-link pair, the tray's or the App's pairing) is
// tried at the wait's first poll, not after refusedWait: the change counts from when the attempt read link.json.
func TestRefusedLinkRetriesWhenLinkJSONChangedMeanwhile(t *testing.T) {
	for _, tc := range []struct {
		name   string
		refuse func(w http.ResponseWriter, r *http.Request)
	}{
		{"401", func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", http.StatusUnauthorized) }},
		{"4002", func(w http.ResponseWriter, r *http.Request) {
			if c, err := websocket.Accept(w, r, nil); err == nil {
				_ = c.Close(CloseRevoked, "revoked")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				path := newConfigPath(t)
				var mu sync.Mutex
				var tokens []string
				srv := memoryServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					tokens = append(tokens, r.Header.Get("Authorization"))
					first := len(tokens) == 1
					mu.Unlock()
					if !first {
						http.Error(w, "no", http.StatusUnauthorized)
						return
					}
					// Paired again while this attempt is under way: the old credential is the one refused.
					if err := Update(path, func(c *Config) error { c.Token = "jd_new"; return nil }); err != nil {
						t.Error(err)
					}
					tc.refuse(w, r)
				}))
				ch := runAgainst(t, srv, "jd_x", Options{Path: path})
				waitFor(t, ch, inState("refused"))
				eventually(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(tokens) >= 2 })
				mu.Lock()
				defer mu.Unlock()
				requireThat(t, tokens[0] == "Bearer jd_x" && tokens[1] == "Bearer jd_new", "attempts carried %q", tokens)
			})
		})
	}
}

func TestRedialConnectsAgainAtOnce(t *testing.T) {
	srv, n := fakeHub(t, func(c *websocket.Conn) { drainTestLink(context.Background(), c) })
	redial := make(chan struct{}, 1)
	ch := runAgainst(t, srv, "jd_x", Options{Redial: redial})
	waitFor(t, ch, inState("connected"))
	asked := time.Now()
	redial <- struct{}{}
	waitFor(t, ch, inState("connected"))
	eventually(t, func() bool { return n.Load() == 2 })
	took := time.Since(asked)
	requireThat(t, took <= 500*time.Millisecond, "connected again %s after asking", took)
}

// A ping that is out (a slow link's heartbeat may wait a long time for its pong) does not hold up "Reconnect now".
func TestRedialDoesNotWaitForAPingThatIsOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv, n := memoryFakeHub(t, func(c *websocket.Conn) {
			_ = c.Write(context.Background(), websocket.MessageText, []byte(`{"type":"endpoints","ping_ms":50,"ping_timeout_ms":60000}`))
			<-t.Context().Done() // never reads: the ping stays out
		})
		redial := make(chan struct{}, 1)
		ch := runAgainst(t, srv, "jd_x", Options{Redial: redial})
		waitFor(t, ch, inState("connected"))
		time.Sleep(300 * time.Millisecond) // the hub's first ping went 50 ms after its endpoints
		asked := time.Now()
		redial <- struct{}{}
		eventually(t, func() bool { return n.Load() == 2 })
		took := time.Since(asked)
		requireThat(t, took <= 2*time.Second, "connected again %s after asking", took)
	})
}

func sendJSON(t *testing.T, c *websocket.Conn, raw string) {
	t.Helper()
	if err := c.Write(context.Background(), websocket.MessageText, []byte(raw)); err != nil {
		t.Error(err)
	}
}

// A pairing written while the link is up (persona-link pair, the tray's, the App's) is taken up at once: the link ends
// as Reconnect now ends it and comes back with the new credential. An endpoints message, which rewrites link.json with
// the same pairing, leaves the link alone.
func TestLinkFollowsANewPairingWhileConnected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		type linkSeen struct {
			auth  string
			ended chan struct{}
		}
		links := make(chan linkSeen, 8)
		var srv *httptest.Server
		srv = memoryServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			auth := r.Header.Get("Authorization")
			if r.URL.Path != Path || (auth != "Bearer jd_x" && auth != "Bearer jd_new") {
				http.Error(w, "no", http.StatusUnauthorized)
				return
			}
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow()
			if _, _, err := c.Read(r.Context()); err != nil { // the hello
				return
			}
			seen := linkSeen{auth, make(chan struct{})}
			links <- seen
			sendJSON(t, c, `{"type":"endpoints","endpoints":[{"url":"`+srv.URL+`","kind":"lan"}],"hub_name":"home"}`)
			for {
				if _, _, err := c.Read(context.Background()); err != nil {
					close(seen.ended)
					return
				}
			}
		}))
		path := newConfigPath(t)
		ch := runAgainst(t, srv, "jd_x", Options{Path: path})
		next := func(within time.Duration) linkSeen {
			t.Helper()
			select {
			case l := <-links:
				return l
			case <-time.After(within):
				t.Fatalf("no new link within %s", within)
				return linkSeen{}
			}
		}
		first := next(10 * time.Second)
		requireEqual(t, first.auth, "Bearer jd_x")
		waitFor(t, ch, func(s Status) bool { return s.State == "connected" && s.HubName == "home" })
		if c, err := Read(path); err != nil || c.HubName != "home" {
			t.Fatalf("link.json %+v %v", c, err)
		}
		// link.json was rewritten with the same pairing: looking at it (every pairCheck) must not end the link.
		select {
		case l := <-links:
			t.Fatalf("reconnected (%q) after an endpoints message", l.auth)
		case <-time.After(pairCheck + time.Second):
		}
		paired := time.Now()
		requireNoError(t, Update(path, func(c *Config) error { c.Token = "jd_new"; return nil }))
		second := next(5 * time.Second)
		requireEqual(t, second.auth, "Bearer jd_new")
		took := time.Since(paired)
		requireThat(t, took <= pairCheck+2*time.Second, "moved to the new pairing %s after it was written", took)
		select { // the hub sees it end as it does after Reconnect now
		case <-first.ended:
		case <-time.After(5 * time.Second):
			t.Fatal("the old link is still up")
		}
		waitFor(t, ch, inState("connected"))
	})
}

func TestLinkKeepsWhatTheHubSaysItIs(t *testing.T) {
	next := make(chan string, 4)
	srv, _ := fakeHub(t, func(c *websocket.Conn) {
		go func() {
			for raw := range next {
				sendJSON(t, c, raw)
			}
		}()
		drainTestLink(context.Background(), c)
	})
	path := newConfigPath(t)
	redial := make(chan struct{}, 1)
	ch := runAgainst(t, srv, "jd_x", Options{Path: path, Redial: redial})
	waitFor(t, ch, inState("connected"))
	// A name with control characters in it comes out as one plain line.
	next <- `{"type":"endpoints","endpoints":[{"url":"` + srv.URL + `","kind":"lan"}],"hub_name":"  家里\u001b[2J\n ","mesh_hubs":3}`
	s := waitFor(t, ch, func(s Status) bool { return s.MeshHubs == 3 })
	requireThat(t, s.HubName == "家里 [2J" && s.State == "connected", "status %+v", s)
	// Only the name changed: the candidates stay, the mesh size too.
	next <- `{"type":"endpoints","hub_name":"书房"}`
	s = waitFor(t, ch, func(s Status) bool { return s.HubName == "书房" })
	requireThat(t, s.MeshHubs == 3 && len(s.Endpoints) == 1, "status %+v", s)
	c, err := Load(path)
	requireThat(t, err == nil && c.HubName == "书房" && len(c.Endpoints) == 1 && c.Endpoints[0].URL == srv.URL, "link.json %+v %v", c, err)
	// Reconnecting, the name is known before the hub says it again; the mesh size is not.
	redial <- struct{}{}
	s = waitFor(t, ch, inState("connecting"))
	requireThat(t, s.HubName == "书房" && s.MeshHubs == 0, "status %+v", s)
}

func TestLinkWithAHubThatSaysNothingAboutItself(t *testing.T) {
	srv, _ := fakeHub(t, func(c *websocket.Conn) {
		sendJSON(t, c, `{"type":"endpoints","endpoints":[{"url":"https://hub.example.com:18662","kind":"name"}]}`)
		sendJSON(t, c, `{"type":"node","online":true}`)
		drainTestLink(context.Background(), c)
	})
	path := newConfigPath(t)
	ch := runAgainst(t, srv, "jd_x", Options{Path: path})
	s := waitFor(t, ch, func(s Status) bool { return s.State == "connected" && s.Node == "online" && len(s.Endpoints) == 1 })
	requireThat(t, s.HubName == "" && s.MeshHubs == 0 && s.Endpoints[0].URL == "https://hub.example.com:18662" && s.Attention == nil, "status %+v", s)
	if c, err := Load(path); err != nil || c.HubName != "" {
		t.Fatalf("link.json %+v %v", c, err)
	}
}

func TestRunLockAndSavedStatus(t *testing.T) {
	path := newConfigPath(t)
	requireThat(t, !Running(path), "running before anything ran")
	release, err := LockRun(path)
	requireNoError(t, err)
	requireThat(t, Running(path), "not running while locked")
	if _, err := LockRun(path); !errors.Is(err, ErrRunning) {
		t.Fatalf("a second one: %v", err)
	}
	release()
	requireThat(t, !Running(path), "running after release")
	now := time.Now().UTC().Truncate(time.Second)
	requireNoError(t, WriteStatus(path, SavedStatus{Status: Status{State: "connected", HubName: "家里", MeshHubs: 2}, PID: 7, Updated: now}))
	st, err := ReadStatus(path)
	requireThat(t, err == nil && st.State == "connected" && st.HubName == "家里" && st.MeshHubs == 2 && st.PID == 7 && st.Updated.Equal(now), "%+v %v", st, err)
	requireEqual(t, StatusPath(path), filepath.Join(filepath.Dir(path), "link.status.json"))
}

func TestRaceCalledOffIsAnError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, _, err := race(ctx, []Endpoint{{URL: "https://a", Kind: "lan"}, {URL: "https://b", Kind: "name"}},
		func(ctx context.Context, ep Endpoint) (*int, error) { return nil, ctx.Err() }, func(*int) {})
	requireThat(t, got == nil && errors.Is(err, context.Canceled), "%v %v: a race that was called off must not look like a win", got, err)
}

func TestParsePairLinkWithoutAPinIsAReverseProxy(t *testing.T) {
	q := url.Values{"url": {"https://Hub.Example.com/prefix/"}, "token": {"jp_x"}, "hub": {"h1"}, "machine": {"laptop"},
		"alt": {"https://hub.example.com:443/prefix"}}
	token, c, err := parsePairLink("persona://link?" + q.Encode())
	requireThat(t, err == nil && token == "jp_x" && c.FP == "" && c.Trust == TrustSystem && c.SystemTrust(), "%v %+v", err, c)
	// The path stays, the port is spelled out as in the hub's list (the alt is the same address).
	eps := Ranked(c.Endpoints)
	requireThat(t, len(eps) == 1 && eps[0].URL == "https://hub.example.com:443/prefix" && eps[0].Kind == "name" && !eps[0].Manual, "candidates %+v", eps)
	got := wsURL(c.Endpoints[0].URL, StreamPath+"?id=s1")
	requireThat(t, got == "wss://hub.example.com:443/prefix/api/v1/link/stream?id=s1", "stream URL %s", got)
	q.Set("url", "https://hub.example.com:8443")
	if _, c, err = parsePairLink("persona://link?" + q.Encode()); err != nil || c.Endpoints[0].URL != "https://hub.example.com:8443" {
		t.Fatalf("%v %+v", err, c)
	}
	// No pin and no https: there is nothing the link may use.
	for _, bad := range []string{"http://hub.example.com/prefix", "", "https://user@hub.example.com/prefix", "https://hub.example.com/p?x=1"} {
		q.Set("url", bad)
		_, _, err := parsePairLink("persona://link?" + q.Encode())
		checkThat(t, err != nil && strings.Contains(err.Error(), "HTTPS"), "%q: %v", bad, err)
	}
	// With a pin the hub's own TLS port is used, never the proxy's path, and the trust stays the pin.
	q.Set("url", "https://hub.example.com/prefix")
	q.Set("fp", "pin")
	q.Set("tls", "18662")
	q.Del("alt")
	if _, c, err = parsePairLink("persona://link?" + q.Encode()); err != nil || c.Trust != "" || c.SystemTrust() ||
		len(c.Endpoints) != 1 || c.Endpoints[0].URL != "https://hub.example.com:18662" {
		t.Fatalf("%v %+v", err, c)
	}
}

func TestLoadTakesASystemTrustPairing(t *testing.T) {
	path := newConfigPath(t)
	saveTestConfig(t, path, Config{Machine: "laptop", Token: "jd_x", Endpoints: []Endpoint{{URL: "https://hub.example.com:443/prefix", Kind: "name"}}})
	if _, err := Load(path); err == nil {
		t.Fatal("neither a pin nor system trust loaded")
	}
	_ = Update(path, func(c *Config) error { c.Trust = TrustSystem; return nil })
	if c, err := Load(path); err != nil || !c.SystemTrust() {
		t.Fatalf("%+v %v", c, err)
	}
}

// testCA is an httptest TLS server's certificate as the only "system" CA.
func testCA(t *testing.T, srv *httptest.Server) {
	t.Helper()
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	t.Cleanup(UseRootsForTesting(pool))
}

func TestSystemTrustChecksTheCAAndTheHostName(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	get := func(raw string) error {
		resp, err := hubClient(&Config{Trust: TrustSystem}, nil, nil).Get(raw)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	// Not in the (system) pool: refused.
	t.Cleanup(UseRootsForTesting(x509.NewCertPool()))
	if err := get(srv.URL); err == nil || describe(err) != "证书不受系统信任（系统证书校验）" {
		t.Fatalf("an unknown CA: %v (%s)", err, describe(err))
	}
	testCA(t, srv)
	requireNoError(t, get(srv.URL))
	// The certificate names 127.0.0.1 and example.com: the same server under another name is refused.
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	if err := get("https://localhost:" + strconv.Itoa(port)); err == nil || describe(err) != "证书上的域名对不上（系统证书校验）" {
		t.Fatalf("another host name: %v (%s)", err, describe(err))
	}
}

func TestAPinNeverFallsBackToSystemTrust(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	testCA(t, srv) // the system would trust it...
	resp, err := hubClient(&Config{FP: "not-its-pin", Trust: TrustSystem}, nil, nil).Get(srv.URL)
	if err == nil {
		resp.Body.Close()
		t.Fatal("a pinned pairing talked to a hub the system trusts but the pin does not")
	}
	requireThat(t, errors.Is(err, errPin), "error %v", err)
}

// A hub behind a reverse proxy at /prefix: the link and its streams go under the prefix, checked with the system's CAs.
func TestLinkUnderAProxyPath(t *testing.T) {
	var paths sync.Map
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths.Store(r.URL.Path, true)
		if r.URL.Path != "/prefix"+Path || r.Header.Get("Authorization") != "Bearer jd_x" {
			http.Error(w, "no", http.StatusNotFound)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		drainTestLink(r.Context(), c)
	}))
	t.Cleanup(srv.Close)
	testCA(t, srv)
	path := newConfigPath(t)
	saveTestConfig(t, path, Config{Machine: "laptop", Trust: TrustSystem, Token: "jd_x", Endpoints: []Endpoint{{URL: srv.URL + "/prefix", Kind: "lan"}}})
	ch := make(chan Status, 64)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = Run(ctx, Options{Path: path, Status: func(s Status) {
			trySend(ch, s)
		}})
	}()
	t.Cleanup(func() { cancel(); <-done })
	s := waitFor(t, ch, inState("connected"))
	requireThat(t, s.Trust == TrustSystem && s.Address == srv.URL+"/prefix", "status %+v", s)
	_, ok := paths.Load("/prefix" + Path)
	requireThat(t, ok, "the link did not go under the prefix")
}

// Statuses reach Options.Status in the order they were made: one handed over while another caller changes the status
// is not overtaken, so persona-link keeps the latest (the App's line, link.status.json).
func TestReporterDeliversInOrder(t *testing.T) {
	var got []string
	entered, release := make(chan struct{}), make(chan struct{})
	r := &reporter{out: func(s Status) {
		got = append(got, s.State)
		if len(got) == 1 {
			close(entered)
			<-release
		}
	}}
	first := make(chan struct{})
	go func() { defer close(first); r.set(func(s *Status) { s.State = "connected" }) }()
	<-entered
	if r.mu.TryLock() { // the first delivery is still out: a second set must wait for it
		r.mu.Unlock()
		t.Fatal("the status was handed over without the reporter's lock")
	}
	second := make(chan struct{})
	go func() { defer close(second); r.set(func(s *Status) { s.State = "waiting" }) }()
	close(release)
	<-first
	<-second
	requireThat(t, len(got) == 2 && got[0] == "connected" && got[1] == "waiting", "delivered %v", got)
}

// A stream the hub opens just as the link drops is called off with the link: that is no news about the node, so no
// status says the node is offline with "context canceled".
func TestLinkDroppedWhileOpeningAStreamLeavesTheNodeAlone(t *testing.T) {
	node := newFakeNode(t)
	synctest.Test(t, func(t *testing.T) {
		asked := make(chan struct{}, 1)
		var links atomic.Int32
		srv := memoryServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer jd_x" {
				http.Error(w, "no", http.StatusUnauthorized)
				return
			}
			if r.URL.Path == StreamPath { // never answers: the link drops while the stream waits
				asked <- struct{}{}
				<-r.Context().Done()
				return
			}
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow()
			if _, _, err := c.Read(r.Context()); err != nil { // hello
				return
			}
			if links.Add(1) == 1 {
				sendJSON(t, c, `{"type":"open","id":"s1"}`)
				<-asked
				return // drops the link
			}
			drainTestLink(context.Background(), c)
		}))
		ch := runAgainst(t, srv, "jd_x", Options{Target: node.path})
		connected := 0
		waitFor(t, ch, func(s Status) bool {
			checkThat(t, s.Node != "offline" && s.NodeError == "", "status %+v", s)
			if s.State == "connected" {
				connected++
			}
			return connected == 2 // linked again: the first link's stream was long called off
		})
	})
}

// Statuses from many callers at once reach Options.Status one by one in the order they were made, so the last one
// handed over is the reporter's final status (#3226: persona-link kept an older one until the next change).
func TestReporterHandsOverTheLastStatusLast(t *testing.T) {
	var mu sync.Mutex
	var got []int
	r := &reporter{out: func(s Status) {
		runtime.Gosched() // a status handed over after unlocking would be overtaken here
		mu.Lock()
		got = append(got, s.MeshHubs)
		mu.Unlock()
	}}
	const callers, each = 8, 1000
	made := 0 // counts the statuses made, under the reporter's lock
	var wg sync.WaitGroup
	for range callers {
		wg.Go(func() {
			for range each {
				r.set(func(s *Status) { made++; s.MeshHubs = made })
			}
		})
	}
	wg.Wait()
	requireEqual(t, len(got), callers*each)
	for i, n := range got {
		requireEqual(t, n, i+1)
	}
	requireEqual(t, got[len(got)-1], r.st.MeshHubs)
}

// hubLink is one link a pairingHub took: with which credential and computer, and when the link ended.
type hubLink struct {
	auth, machine string
	conn          *websocket.Conn
	ended         chan struct{}
}

// pairingHub takes links with jd_x or jd_new from any computer and hands each to the test on links after sending it
// greet's message (none when greet is nil); dialing, when set, runs before the n-th link is accepted. It serves on a
// memoryNetwork: call it in a synctest bubble.
func pairingHub(t *testing.T, greet func(srv *httptest.Server) string, dialing func(n int)) (*httptest.Server, chan hubLink) {
	links := make(chan hubLink, 8)
	var n atomic.Int32
	var srv *httptest.Server
	srv = memoryServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if r.URL.Path != Path || (auth != "Bearer jd_x" && auth != "Bearer jd_new") {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		if dialing != nil {
			dialing(int(n.Add(1)))
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		var hello Message
		if _, b, err := c.Read(r.Context()); err != nil || json.Unmarshal(b, &hello) != nil {
			return
		}
		if greet != nil {
			sendJSON(t, c, greet(srv))
		}
		l := hubLink{auth, hello.Machine, c, make(chan struct{})}
		links <- l
		for {
			if _, _, err := c.Read(context.Background()); err != nil {
				close(l.ended)
				return
			}
		}
	}))
	return srv, links
}

func endpointsOf(srv *httptest.Server) string {
	return `{"type":"endpoints","endpoints":[{"url":"` + srv.URL + `","kind":"lan"}],"hub_name":"home"}`
}

func nextLink(t *testing.T, links chan hubLink, within time.Duration) hubLink {
	t.Helper()
	return receiveWithin(t, links, within, "hub did not receive a new link")
}

func linkEnds(t *testing.T, l hubLink, within time.Duration) {
	t.Helper()
	receiveWithin(t, l.ended, within, "link stayed connected")
}

// A link that finds another pairing in link.json while writing to it (the hub's endpoints, a rename's new name) moves
// to it at once, not only at the pairing check's next look (an hour away here).
func TestLinkMovesToAPairingItFindsWhileWritingLinkJSON(t *testing.T) {
	for _, tc := range []struct{ name, msg string }{
		{"endpoints", `{"type":"endpoints","endpoints":[{"url":"https://192.0.2.7:18660","kind":"lan"}]}`},
		{"renamed", `{"type":"renamed","id":"r1","machine_name":"desk"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				srv, links := pairingHub(t, endpointsOf, nil)
				path := newConfigPath(t)
				ch := runAgainst(t, srv, "jd_x", Options{Path: path, PairCheck: time.Hour})
				first := nextLink(t, links, 10*time.Second)
				waitFor(t, ch, func(s Status) bool { return s.State == "connected" && s.HubName == "home" })
				requireNoError(t, Update(path, func(c *Config) error { c.Token = "jd_new"; return nil }))
				sendJSON(t, first.conn, tc.msg)
				requireEqual(t, nextLink(t, links, pairCheck+3*time.Second).auth, "Bearer jd_new")
				linkEnds(t, first, 5*time.Second)
			})
		})
	}
}

// A new pairing that keeps the token (another computer id, pin or trust) is followed as well.
func TestLinkFollowsANewPairingWithTheSameToken(t *testing.T) {
	testkit.Slow(t, "waits out the 2 s pairing check for each of three changes")
	for _, tc := range []struct {
		name   string
		change func(*Config)
	}{
		{"machine", func(c *Config) { c.Machine = "desk" }},
		{"pin", func(c *Config) { c.FP = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA" }},
		{"trust", func(c *Config) { c.Trust = TrustSystem }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				srv, links := pairingHub(t, endpointsOf, nil)
				path := newConfigPath(t)
				ch := runAgainst(t, srv, "jd_x", Options{Path: path})
				first := nextLink(t, links, 10*time.Second)
				waitFor(t, ch, func(s Status) bool { return s.State == "connected" && s.HubName == "home" })
				requireNoError(t, Update(path, func(c *Config) error { tc.change(c); return nil }))
				linkEnds(t, first, pairCheck+3*time.Second)
				if tc.name == "machine" {
					requireEqual(t, nextLink(t, links, 5*time.Second).machine, "desk")
				}
			})
		})
	}
}

// A pairing written while the link was being dialed counts: the link's first look at link.json compares it.
func TestLinkFollowsAPairingWrittenWhileItDialed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := newConfigPath(t)
		srv, links := pairingHub(t, nil, func(n int) {
			if n == 1 {
				if err := Update(path, func(c *Config) error { c.Token = "jd_new"; return nil }); err != nil {
					t.Error(err)
				}
			}
		})
		_ = runAgainst(t, srv, "jd_x", Options{Path: path})
		requireEqual(t, nextLink(t, links, 10*time.Second).auth, "Bearer jd_x")
		requireEqual(t, nextLink(t, links, pairCheck+3*time.Second).auth, "Bearer jd_new")
	})
}

// The link's own writes to link.json (the hub's addresses and names) are no reason to come back early: a link that
// wrote them and was then replaced (4001) waits replaceWait, not just until the next look at link.json.
func TestLinkThatWroteLinkJSONKeepsItsWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv, links := pairingHub(t, endpointsOf, nil)
		ch := runAgainst(t, srv, "jd_x", Options{})
		first := nextLink(t, links, 10*time.Second)
		waitFor(t, ch, func(s Status) bool { return s.State == "connected" && s.HubName == "home" })
		_ = first.conn.Close(CloseReplaced, "replaced")
		select {
		case l := <-links:
			t.Fatalf("came back (%q) before replaceWait", l.auth)
		case <-time.After(replaceWait - time.Second):
		}
	})
}

func newConfigPath(t *testing.T) string { return filepath.Join(t.TempDir(), "link.json") }

func saveTestConfig(t *testing.T, path string, config Config) {
	t.Helper()
	requireNoError(t, Update(path, func(c *Config) error { *c = config; return nil }))
}

func setTestMode(t *testing.T, path, mode, listen string) {
	t.Helper()
	_, err := SetMode(path, mode, listen)
	requireNoError(t, err)
}

func inState(state string) func(Status) bool {
	return func(s Status) bool { return s.State == state }
}

func connectedVia(kind string) func(Status) bool {
	return func(s Status) bool { return s.State == "connected" && s.Kind == kind }
}

func drainTestLink(ctx context.Context, c *websocket.Conn) {
	for {
		if _, _, err := c.Read(ctx); err != nil {
			return
		}
	}
}
