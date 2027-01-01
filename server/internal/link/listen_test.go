package link

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	appidentity "github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/netaddr"
	"github.com/nwverse/persona/server/internal/osproc"
)

// The tests here play the hub as plan-hub-center.md section 4 has it: pin the connector's key from the pairing link,
// trade the code for a credential, and open streams with that credential to a fake resident node. Everything listens
// on 127.0.0.1 and a port the system picks, in temporary directories.

// fakeNode is a resident node: it echoes what a stream sends, after a greeting of its own.
type fakeNode struct {
	path    string
	attachs atomic.Int32
}

const nodeHello = "node says hello\n"

func newFakeNode(t *testing.T) *fakeNode {
	t.Helper()
	dir, err := os.MkdirTemp("", "jl") // short: a unix socket path has a length limit
	requireNoError(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	n := &fakeNode{path: filepath.Join(dir, "node.sock")}
	ln, err := net.Listen("unix", n.path)
	requireNoError(t, err)
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			n.attachs.Add(1)
			go func() {
				defer c.Close()
				if _, err := c.Write([]byte(nodeHello)); err != nil {
					return
				}
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	return n
}

// connector runs persona-link (Run) on a link.json of its own in passive mode, listening on 127.0.0.1.
type connector struct {
	path   string
	addr   string // host:port it listens on
	status chan Status
	last   atomic.Pointer[Status]
}

func startConnector(t *testing.T, target string, o Options) *connector {
	t.Helper()
	c := &connector{path: newConfigPath(t), status: make(chan Status, 1024)}
	setTestMode(t, c.path, ModePassive, "127.0.0.1:0")
	c.run(t, target, o)
	s := c.waitFor(t, func(s Status) bool { return s.Mode == ModePassive && s.State == "unpaired" && s.Listen != "" })
	c.addr = s.Listen
	return c
}

func (c *connector) run(t *testing.T, target string, o Options) {
	o.Path, o.Target, o.Version = c.path, target, "test-version"
	o.Status = func(s Status) {
		c.last.Store(&s)
		trySend(c.status, s)
	}
	cancel, done := startTestRun(o)
	t.Cleanup(func() { cancel(); <-done })
}

func (c *connector) waitFor(t *testing.T, ok func(Status) bool) Status {
	t.Helper()
	if s := c.last.Load(); s != nil && ok(*s) {
		return *s
	}
	timeout := time.After(10 * time.Second)
	for {
		select {
		case s := <-c.status:
			if ok(s) {
				return s
			}
		case <-timeout:
			last := c.last.Load()
			t.Fatalf("no such status; the last was %+v", last)
		}
	}
}

// invite is `persona-link pair --listen --addr <where it listens>`.
func (c *connector) invite(t *testing.T) (fp, code string) {
	t.Helper()
	inv, err := PairListen(c.path, "", []string{c.addr}, time.Now())
	requireNoError(t, err)
	addrs, fp, code, err := ParseConnectorLink(inv.Link)
	if err != nil || len(addrs) != 1 || addrs[0] != c.addr || fp != inv.FP {
		t.Fatalf("link %s: %v %v", inv.Link, addrs, err)
	}
	return fp, code
}

// hubSide is the hub's side: a client pinned to the connector's key.
type hubSide struct {
	t      *testing.T
	base   string
	client *http.Client
}

func hubFor(t *testing.T, addr, fp string) *hubSide {
	h := &hubSide{t: t, base: "https://" + addr, client: Pinned(fp)}
	t.Cleanup(h.client.CloseIdleConnections)
	return h
}

type reply struct {
	status int
	body   map[string]string
	header http.Header
}

func (h *hubSide) do(method, path, token string, body any) reply {
	h.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, h.base+path, rd)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := h.client.Do(req)
	requireThat(h.t, err == nil, "%s %s: %v", method, path, err)
	defer resp.Body.Close()
	out := reply{status: resp.StatusCode, header: resp.Header}
	_ = json.NewDecoder(resp.Body).Decode(&out.body)
	return out
}

func (h *hubSide) pair(code, token string) reply {
	return h.do(http.MethodPost, ConnectorPairPath, "", map[string]string{"code": code, "token": token, "machine": "example-workstation",
		"hub_id": "0f1e2d3c-0000-4000-8000-000000000000", "hub_name": "家里"})
}

func (h *hubSide) stream(token string) (*websocket.Conn, *http.Response, error) {
	return h.streamWith(bearer(token))
}

// streamWith opens a stream with header: the credential, and what else the hub says.
func (h *hubSide) streamWith(header http.Header) (*websocket.Conn, *http.Response, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return websocket.Dial(ctx, "wss"+strings.TrimPrefix(h.base, "https")+ConnectorStreamPath, &websocket.DialOptions{
		HTTPClient: h.client, HTTPHeader: header, CompressionMode: websocket.CompressionContextTakeover})
}

var tokenA = "jd_" + strings.Repeat("a", 40)
var tokenB = "jd_" + strings.Repeat("b", 40)

func TestPassivePairsAndStreamsToTheNode(t *testing.T) {
	node := newFakeNode(t)
	c := startConnector(t, node.path, Options{})
	fp, code := c.invite(t)
	if want, _ := Identity(TLSDir(c.path)); fp != want {
		t.Fatalf("link pin %s, identity %s", fp, want)
	}
	// A hub that pinned another key does not get to talk to it.
	if resp, err := Pinned("another-key").Get("https://" + c.addr + ConnectorInfoPath); err == nil || !errors.Is(err, errPin) {
		if resp != nil {
			resp.Body.Close()
		}
		t.Fatalf("another pin: %v", err)
	}
	h := hubFor(t, c.addr, fp)
	c.waitFor(t, func(s Status) bool { return s.State == "unpaired" && s.CodeExpires != nil })

	if r := h.pair("jc_wrong", tokenA); r.status != http.StatusUnauthorized || r.body["error"] != "bad_code" {
		t.Fatalf("wrong code: %+v", r)
	}
	for _, bad := range []map[string]string{{"code": code, "token": "short", "machine": "example-workstation"}, {"code": code, "token": tokenA}, {"token": tokenA, "machine": "example-workstation"}} {
		r := h.do(http.MethodPost, ConnectorPairPath, "", bad)
		requireThat(t, r.status == http.StatusBadRequest, "pairing with %v: %+v", bad, r)
	}
	if r := h.pair(code, tokenA); r.status != http.StatusOK || r.body["version"] != "test-version" {
		t.Fatalf("pair: %+v", r)
	}
	if r := h.pair(code, tokenB); r.status != http.StatusUnauthorized {
		t.Fatalf("the code twice: %+v", r)
	}
	s := c.waitFor(t, inState("listening"))
	if s.Machine != "example-workstation" || s.HubName != "家里" || s.CodeExpires != nil || s.From != "127.0.0.1" || s.LastSeen == nil {
		t.Fatalf("status %+v", s)
	}

	// link.json keeps the credential's hash only, 0600; the identity is 0700 / 0600.
	raw, _ := os.ReadFile(c.path)
	cfg, _ := Read(c.path)
	if strings.Contains(string(raw), tokenA) || cfg.Passive.TokenSHA256 != hashHex(tokenA) || cfg.Passive.HubID == "" || cfg.Passive.Code != nil ||
		cfg.Mode != ModePassive {
		t.Fatalf("link.json %s", raw)
	}
	// The permission bits mean something only where osproc.PosixFileMode holds: Windows makes them up (0666, 0777) and
	// the profile's access list keeps these files private there (#32715). Each must exist with its type everywhere.
	for p, want := range map[string]os.FileMode{c.path: 0o600, TLSDir(c.path): 0o700 | os.ModeDir,
		filepath.Join(TLSDir(c.path), "link.key"): 0o600, filepath.Join(TLSDir(c.path), "link.crt"): 0o600} {
		fi, err := os.Stat(p)
		switch {
		case err != nil:
			t.Errorf("%s: %v", p, err)
		case fi.Mode().Type() != want.Type(), osproc.PosixFileMode && fi.Mode() != want:
			t.Errorf("%s: %v, want %v", p, fi.Mode(), want)
		}
	}

	if r := h.do(http.MethodGet, ConnectorInfoPath, "", nil); r.status != http.StatusUnauthorized {
		t.Fatalf("info without a credential: %+v", r)
	}
	if r := h.do(http.MethodGet, ConnectorInfoPath, tokenB, nil); r.status != http.StatusUnauthorized {
		t.Fatalf("info with another credential: %+v", r)
	}
	if r := h.do(http.MethodGet, ConnectorInfoPath, tokenA, nil); r.status != http.StatusOK || r.body["machine"] != "example-workstation" || r.body["version"] != "test-version" {
		t.Fatalf("info: %+v", r)
	}
	// Nothing else is there, with a credential or without.
	for _, req := range [][2]string{{"GET", "/"}, {"GET", "/api/v1/connector"}, {"GET", ConnectorInfoPath + "/"}, {"POST", ConnectorInfoPath},
		{"GET", ConnectorPairPath}, {"PUT", ConnectorStreamPath}, {"GET", "/api/v1/link"}, {"GET", "/../etc/passwd"}} {
		checkEqual(t, h.do(req[0], req[1], tokenA, nil).status, http.StatusNotFound)
	}
	requireEqual(t, h.do(http.MethodGet, ConnectorStreamPath, tokenA, nil).status, http.StatusBadRequest)

	// The stream: the node's bytes, both ways, as they are.
	ws, resp, err := h.stream(tokenA)
	requireThat(t, err == nil, "stream: %v %v", err, resp)
	nc := websocket.NetConn(context.Background(), ws, websocket.MessageBinary)
	defer nc.Close()
	expectBytes(t, nc, []byte(nodeHello))
	s = c.waitFor(t, inState("connected"))
	requireThat(t, s.Address == "127.0.0.1" && s.Node == "online" && s.Since != nil, "connected status %+v", s)
	payload := make([]byte, 300<<10) // every byte value, past any buffer size
	_, _ = rand.Read(payload)
	go func() { _, _ = nc.Write(payload) }()
	expectBytes(t, nc, payload)
	// The hub ends the stream: the node sees EOF and goes, and the connector is back to listening.
	nc.Close()
	c.waitFor(t, inState("listening"))
	requireEqual(t, node.attachs.Load(), 1)
}

func TestPassiveRateLimitsFailedAuthentication(t *testing.T) {
	node := newFakeNode(t)
	lim := newAuthLimiter()
	lim.failures, lim.block = 3, time.Minute
	c := startConnector(t, node.path, Options{limiter: lim})
	fp, code := c.invite(t)
	h := hubFor(t, c.addr, fp)
	requireEqual(t, h.pair(code, tokenA).status, http.StatusOK)
	for i := range 3 {
		if r := h.do(http.MethodGet, ConnectorInfoPath, tokenB, nil); r.status != http.StatusUnauthorized {
			t.Fatalf("failure %d: %+v", i+1, r)
		}
	}
	// Blocked now: even the right credential waits, and says how long.
	for _, token := range []string{tokenB, tokenA} {
		r := h.do(http.MethodGet, ConnectorInfoPath, token, nil)
		retry, _ := strconv.Atoi(r.header.Get("Retry-After"))
		requireThat(t, r.status == http.StatusTooManyRequests && r.body["error"] == "rate_limited" && !(retry < 1) && !(retry > 60), "blocked: %+v", r)
	}
	_, resp, err := h.stream(tokenA)
	requireThat(t, err != nil && resp != nil && resp.StatusCode == http.StatusTooManyRequests, "stream while blocked: %v %v", err, resp)
	// Wrong pairing codes count the same way.
	lim2 := newAuthLimiter()
	lim2.failures = 2
	c2 := startConnector(t, node.path, Options{limiter: lim2})
	fp2, code2 := c2.invite(t)
	h2 := hubFor(t, c2.addr, fp2)
	h2.pair("jc_x", tokenA)
	h2.pair("jc_y", tokenA)
	requireEqual(t, h2.pair(code2, tokenA).status, http.StatusTooManyRequests)
}

func TestPassiveCodeRunsOut(t *testing.T) {
	c := startConnector(t, newFakeNode(t).path, Options{})
	fp, code := c.invite(t)
	requireNoError(t, Update(c.path, func(cfg *Config) error {
		cfg.Passive.Code.Expires = time.Now().Add(-time.Second)
		return nil
	}))
	r := hubFor(t, c.addr, fp).pair(code, tokenA)
	requireThat(t, r.status == http.StatusUnauthorized && r.body["error"] == "bad_code", "expired code: %+v", r)
	if cfg, _ := Read(c.path); cfg.Passive.Paired() {
		t.Fatal("paired with an expired code")
	}
}

func TestPassivePairingAgainEndsTheOldCredential(t *testing.T) {
	node := newFakeNode(t)
	c := startConnector(t, node.path, Options{})
	fp, code := c.invite(t)
	h := hubFor(t, c.addr, fp)
	requireEqual(t, h.pair(code, tokenA).status, http.StatusOK)
	ws, _, err := h.stream(tokenA)
	requireNoError(t, err)
	ended := make(chan error, 1)
	go func() {
		for {
			if _, _, err := ws.Read(context.Background()); err != nil {
				ended <- err
				return
			}
		}
	}()
	c.waitFor(t, inState("connected"))
	// Another hub pairs (the center changed): the first one's stream ends with 4002 and its credential is no good.
	_, code2 := c.invite(t)
	requireEqual(t, h.pair(code2, tokenB).status, http.StatusOK)
	select {
	case err := <-ended:
		requireThat(t, websocket.CloseStatus(err) == CloseRevoked, "old stream ended with %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("old stream still open")
	}
	if r := h.do(http.MethodGet, ConnectorInfoPath, tokenA, nil); r.status != http.StatusUnauthorized {
		t.Fatalf("old credential: %+v", r)
	}
	if _, resp, err := h.stream(tokenA); err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old credential's stream: %v", err)
	}
	requireEqual(t, h.do(http.MethodGet, ConnectorInfoPath, tokenB, nil).status, http.StatusOK)
}

func TestPassiveWithoutTheNode(t *testing.T) {
	target := filepath.Join(t.TempDir(), "no-node.sock")
	c := startConnector(t, target, Options{})
	fp, code := c.invite(t)
	h := hubFor(t, c.addr, fp)
	h.pair(code, tokenA)
	_, resp, err := h.stream(tokenA)
	requireThat(t, err != nil && resp != nil && resp.StatusCode == http.StatusServiceUnavailable, "%v %v", err, resp)
	// The same advice as active mode: how this OS runs the node, not the bare command (#3723). The hub shows the
	// answer's message on the machine's page; the menu bar shows node_error.
	want := nodeMissing(runtime.GOOS, target).Error()
	var body struct{ Error, Message string }
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body.Error != "node_unavailable" || body.Message != want {
		t.Fatalf("answer %+v (%v), want message %q", body, err, want)
	}
	s := c.waitFor(t, func(s Status) bool { return s.Node == "offline" })
	requireThat(t, s.State == "listening" && s.NodeError == want, "status %+v, want node_error %q", s, want)
}

// A stream follows the heartbeat the hub says in PingHeader (hub.json link), either way; without one, or with one that
// is not two numbers, the connector keeps its own.
func TestPassiveStreamFollowsTheHubsHeartbeat(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T, o Options, ping string) *connector {
		t.Helper()
		node := newFakeNode(t)
		c := startConnector(t, node.path, o)
		fp, code := c.invite(t)
		h := hubFor(t, c.addr, fp)
		h.pair(code, tokenA)
		header := bearer(tokenA)
		if ping != "" {
			header.Set(PingHeader, ping)
		}
		ws, _, err := h.streamWith(header) // and never read again: no pongs
		requireNoError(t, err)
		t.Cleanup(func() { ws.CloseNow() })
		c.waitFor(t, inState("connected"))
		return c
	}
	for _, tc := range []struct {
		name, ping string
		o          Options
	}{
		{"shorter", PingHeaderValue(50*time.Millisecond, 50*time.Millisecond), Options{}}, // 10 s and 5 s: 15 s
		{"none", "", Options{PingEvery: 50 * time.Millisecond, PingTimeout: 50 * time.Millisecond}},
		{"not numbers", "soon later", Options{PingEvery: 50 * time.Millisecond, PingTimeout: 50 * time.Millisecond}},
		{"half", "60000", Options{PingEvery: 50 * time.Millisecond, PingTimeout: 50 * time.Millisecond}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := open(t, tc.o, tc.ping)
			// The latest status, not the queue: it holds statuses from before the stream.
			eventually(t, func() bool { return c.last.Load().State == "listening" }) // within 5 s
		})
	}
	t.Run("longer", func(t *testing.T) {
		t.Parallel()
		c := open(t, Options{PingEvery: 50 * time.Millisecond, PingTimeout: 50 * time.Millisecond},
			PingHeaderValue(time.Minute, time.Minute))
		for until := time.Now().Add(time.Second); time.Now().Before(until); time.Sleep(10 * time.Millisecond) {
			s := c.last.Load()
			requireThat(t, s.State == "connected", "dropped despite the hub's longer heartbeat: %+v", s)
		}
	})
}

// A request whose body stalls is closed after passiveReadTimeout, whatever the path (pairing reads the body before any
// code is checked; net/http drains a small unread body before it answers), while a stream outlives that deadline.
func TestPassiveClosesARequestWhoseBodyStalls(t *testing.T) {
	was := passiveReadTimeout
	passiveReadTimeout = 300 * time.Millisecond
	t.Cleanup(func() { passiveReadTimeout = was }) // after the connector's cleanup has stopped it
	node := newFakeNode(t)
	c := startConnector(t, node.path, Options{})

	// The stream is opened first: the stalled requests below each take passiveReadTimeout to be closed, so once they
	// are, the stream's own request deadline has passed too.
	fp, code := c.invite(t)
	h := hubFor(t, c.addr, fp)
	r := h.pair(code, tokenA)
	requireThat(t, r.status == http.StatusOK, "pair: %+v", r)
	ws, resp, err := h.stream(tokenA)
	requireThat(t, err == nil, "stream: %v %v", err, resp)
	nc := websocket.NetConn(context.Background(), ws, websocket.MessageBinary)
	defer nc.Close()
	hello := make([]byte, len(nodeHello))
	if _, err := io.ReadFull(nc, hello); err != nil {
		t.Fatalf("node hello: %v", err)
	}

	for _, head := range []string{"POST " + ConnectorPairPath, "GET /elsewhere"} {
		conn, err := tls.Dial("tcp", c.addr, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}})
		requireNoError(t, err)
		_, _ = io.WriteString(conn, head+" HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: 4000\r\n\r\n{\"code\":")
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		got, err := io.ReadAll(conn)
		conn.Close()
		var ne net.Error
		requireThat(t, !errors.As(err, &ne) || !ne.Timeout(), "%s: the listener kept the connection of a stalled body open (read %q)", head, got)
		if len(got) > 0 && !strings.HasPrefix(string(got), "HTTP/1.1 4") { // 400 from pairing, 404 elsewhere, or just closed
			t.Fatalf("%s: %q", head, got)
		}
	}

	if _, err := nc.Write([]byte("still here")); err != nil {
		t.Fatalf("write after the deadline: %v", err)
	}
	back := make([]byte, len("still here"))
	if _, err := io.ReadFull(nc, back); err != nil || string(back) != "still here" {
		t.Fatalf("echo after the deadline: %q %v", back, err)
	}
}

func TestModeSwitchesBothWays(t *testing.T) {
	t.Parallel()
	node := newFakeNode(t)
	c := &connector{path: newConfigPath(t), status: make(chan Status, 1024)}
	c.run(t, node.path, Options{})
	c.waitFor(t, func(s Status) bool { return s.Mode == ModeActive && s.State == "unpaired" })
	setTestMode(t, c.path, ModePassive, "127.0.0.1:0")
	s := c.waitFor(t, func(s Status) bool { return s.Mode == ModePassive && s.Listen != "" })
	addr := s.Listen
	if conn, err := net.Dial("tcp", addr); err != nil {
		t.Fatalf("not listening: %v", err)
	} else {
		conn.Close()
	}
	setTestMode(t, c.path, ModeActive, "")
	c.waitFor(t, func(s Status) bool { return s.Mode == ModeActive && s.State == "unpaired" })
	eventually(t, func() bool {
		conn, err := net.Dial("tcp", addr)
		if err == nil {
			conn.Close()
		}
		return err != nil
	})
	cfg, _ := Read(c.path)
	requireThat(t, cfg.Passive != nil && cfg.Passive.Listen == "127.0.0.1:0", "passive mode's settings stay for switching back: %+v", cfg)
}

func TestPassiveListenFailsWhenThePortIsTaken(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	requireNoError(t, err)
	defer taken.Close()
	c := &connector{path: newConfigPath(t), status: make(chan Status, 1024)}
	setTestMode(t, c.path, ModePassive, taken.Addr().String())
	c.run(t, filepath.Join(t.TempDir(), "x.sock"), Options{})
	s := c.waitFor(t, inState("waiting"))
	requireThat(t, strings.Contains(s.Error, "端口被占用") && s.Retry != nil, "status %+v", s)
}

func TestActivePairingKeepsPassiveMode(t *testing.T) {
	path := newConfigPath(t)
	requireNoError(t, Update(path, func(c *Config) error {
		c.Mode, c.Passive = ModePassive, &Passive{Listen: ":18663", TokenSHA256: hashHex(tokenA), Machine: "example-workstation"}
		return nil
	}))
	if _, err := Load(path); !errors.Is(err, ErrUnpaired) || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("only passive: %v", err)
	}
	hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"token": "jd_link", "role": "link"})
	}))
	defer hub.Close()
	u, _ := netip.ParseAddrPort(strings.TrimPrefix(hub.URL, "https://"))
	link := fmt.Sprintf("persona://link?url=http%%3A%%2F%%2F127.0.0.1%%3A1&tls=%d&token=jp_x&hub=h1&fp=%s&machine=laptop", u.Port(), pinOf(hub))
	if _, err := Pair(context.Background(), link, "", "", path); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil || c.CurrentMode() != ModeActive || c.Token != "jd_link" || c.Passive == nil || c.Passive.TokenSHA256 != hashHex(tokenA) {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestIdentityKeepsItsKey(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "link-tls")
	now := time.Now()
	id, err := loadIdentity(dir, now)
	requireNoError(t, err)
	first := id.crt.Leaf
	if len(first.DNSNames) != 1 || first.DNSNames[0] != tlsName || len(first.IPAddresses) != 0 || first.NotAfter.Before(now.Add(300*24*time.Hour)) {
		t.Fatalf("certificate %v %v %v", first.DNSNames, first.IPAddresses, first.NotAfter)
	}
	again, _ := loadIdentity(dir, now)
	requireThat(t, again.fp == id.fp && bytes.Equal(again.crt.Leaf.Raw, first.Raw), "loading again changed the identity")
	// Near its end the certificate is renewed with the same key: the pin stays.
	later := first.NotAfter.Add(-time.Hour)
	crt, err := again.certificate(later)
	if err != nil || bytes.Equal(crt.Leaf.Raw, first.Raw) || Pin(crt.Leaf) != id.fp || !crt.Leaf.NotAfter.After(later.Add(300*24*time.Hour)) {
		t.Fatalf("renewed %v", err)
	}
}

func TestListenAddresses(t *testing.T) {
	for raw, want := range map[string]string{"": ":18663", "18663": ":18663", ":1": ":1", net.JoinHostPort(netip.IPv4Unspecified().String(), "18663"): net.JoinHostPort(netip.IPv4Unspecified().String(), "18663"),
		"[::]:18663": "[::]:18663", "127.0.0.1:0": "127.0.0.1:0", "[fd00::1]:9": "[fd00::1]:9"} {
		got, err := NormalizeListen(raw)
		checkThat(t, err == nil && got == want, "NormalizeListen(%q) = %q %v, want %q", raw, got, err, want)
	}
	for _, bad := range []string{"host.example.com:1", ":99999", "x", "[fe80::1%en0]:1"} {
		_, err := NormalizeListen(bad)
		checkThat(t, err != nil, "NormalizeListen(%q) passed", bad)
	}
	for raw, want := range map[string]string{"hub.example.com": "hub.example.com:18663", "2001:db8::5": "[2001:db8::5]:18663",
		"[2001:db8::5]:1": "[2001:db8::5]:1", "192.0.2.10:443": "192.0.2.10:443"} {
		got, err := normalizeAddr(raw, ":18663")
		checkThat(t, err == nil && got == want, "normalizeAddr(%q) = %q %v, want %q", raw, got, err, want)
	}
	if _, err := normalizeAddr("hub.example.com", "127.0.0.1:0"); err == nil {
		t.Error("no port to take")
	}
}

func TestListenCandidatesFollowActiveModesOrder(t *testing.T) {
	up := net.FlagUp
	stable := func(ip string) netaddr.Addr {
		return netaddr.Addr{IP: netip.MustParseAddr(ip), Interface: "eth0", InterfaceFlags: up, FlagsKnown: true, ScopeKnown: true,
			Flags: netaddr.FlagPermanent}
	}
	addrs := []netaddr.Addr{
		{IP: netip.MustParseAddr("8.8.4.4"), Interface: "eth0", InterfaceFlags: up},
		stable("2400:cb00::10"),
		{IP: netip.MustParseAddr("2400:cb00::99"), Interface: "eth0", InterfaceFlags: up, FlagsKnown: true, ScopeKnown: true, Flags: netaddr.FlagTemporary},
		{IP: netip.MustParseAddr("fd00::10"), Interface: "eth0", InterfaceFlags: up},
		{IP: netip.MustParseAddr("127.0.0.1"), Interface: "lo", InterfaceFlags: up | net.FlagLoopback},
		{IP: netip.MustParseAddr("fe80::1"), Interface: "eth0", InterfaceFlags: up},
		{IP: netip.MustParseAddr("fd00::20"), Interface: "docker0", InterfaceFlags: up, Virtual: true},
		{IP: netip.MustParseAddr("fd00::30"), Interface: "eth1"},                       // down
		{IP: netip.MustParseAddr("192.0.2.10"), Interface: "eth0", InterfaceFlags: up}, // documentation
	}
	old := localAddrs
	localAddrs = func() ([]netaddr.Addr, error) { return addrs, nil }
	defer func() { localAddrs = old }()
	got, err := ListenCandidates(":18663")
	requireThat(t, err == nil && strings.Join(got, " ") == "[fd00::10]:18663 [2400:cb00::10]:18663 8.8.4.4:18663", "%v %v", got, err)
	if got, _ := ListenCandidates(net.JoinHostPort(netip.IPv4Unspecified().String(), "18663")); strings.Join(got, " ") != "8.8.4.4:18663" {
		t.Fatalf("IPv4 only: %v", got)
	}
	if got, _ := ListenCandidates("[fd00::10]:7"); strings.Join(got, " ") != "[fd00::10]:7" {
		t.Fatalf("one address: %v", got)
	}
	// pair --listen without --addr puts them in the link, in that order.
	path := newConfigPath(t)
	inv, err := PairListen(path, "", nil, time.Now())
	if err != nil || !strings.HasPrefix(inv.Link, "persona://connector?addr=%5Bfd00%3A%3A10%5D%3A18663&addr=%5B2400%3Acb00%3A%3A10%5D%3A18663&addr=8.8.4.4%3A18663&fp=") {
		t.Fatalf("%+v %v", inv, err)
	}
	localAddrs = func() ([]netaddr.Addr, error) { return addrs[4:6], nil }
	if _, err := PairListen(path, "", nil, time.Now()); !errors.Is(err, ErrNoAddress) || !strings.Contains(err.Error(), "--addr") {
		t.Fatalf("nothing usable: %v", err)
	}
	// Every interface virtual (a container's eth0): those count then, tunnels and bridges still not.
	localAddrs = func() ([]netaddr.Addr, error) {
		return []netaddr.Addr{
			{IP: netip.MustParseAddr("fd00::42"), Interface: "eth0", InterfaceFlags: up, Virtual: true},
			{IP: netip.MustParseAddr("fd00::43"), Interface: "docker0", InterfaceFlags: up, Virtual: true},
			{IP: netip.MustParseAddr("fd00::44"), Interface: "utun3", InterfaceFlags: up, Virtual: true},
		}, nil
	}
	if got, _ := ListenCandidates(":18663"); strings.Join(got, " ") != "[fd00::42]:18663" {
		t.Fatalf("all virtual: %v", got)
	}
}

func TestConnectorLinks(t *testing.T) {
	link := ConnectorLink([]string{"[fd00::10]:18663", "hub.example.com:18663"}, "pin_-x", "jc_abc")
	addrs, fp, code, err := ParseConnectorLink(" " + link + "\n")
	requireThat(t, err == nil && strings.Join(addrs, ",") == "[fd00::10]:18663,hub.example.com:18663" && fp == "pin_-x" && code == "jc_abc", "%v %v %v %v", addrs, fp, code, err)
	for _, bad := range []string{"persona://link?addr=a:1&fp=x&code=y", "persona://connector?fp=x&code=y", "persona://connector?addr=a:1&code=y",
		"persona://connector?addr=nohost&fp=x&code=y"} {
		_, _, _, err := ParseConnectorLink(bad)
		checkThat(t, err != nil, "%q parsed", bad)
	}
}

func TestAuthLimiterKeepsSourceBudgetsAtCapacity(t *testing.T) {
	l := newAuthLimiter()
	now := time.Unix(1, 0)
	l.now = func() time.Time { return now }
	blocked := netip.AddrFrom4([4]byte{192, 0, 2, 1})
	fail := func(time.Time) bool { return false }
	for range l.failures {
		l.check(blocked, fail)
	}
	key := blocked.Next()
	for range l.max * 2 {
		l.check(key, fail)
		key = key.Next()
	}
	requireEqual(t, len(l.buckets), l.max)
	requireThat(t, l.buckets[key] == nil, "fresh source already tracked")
	wait, ok := l.check(key, func(time.Time) bool { return true })
	requireThat(t, wait == 0 && ok && l.buckets[key] == nil, "valid source consumed a slot or inherited a block")
	for range l.failures {
		wait, ok = l.check(key, fail)
		requireThat(t, wait == 0 && !ok, "another source consumed this source's budget")
	}
	now = now.Add(l.window)
	for _, ip := range []netip.Addr{blocked, key} {
		wait, _ = l.check(ip, func(time.Time) bool { t.Fatal("compared a blocked source"); return true })
		requireEqual(t, wait, l.block-l.window)
	}
	now = now.Add(l.block - l.window)
	wait, ok = l.check(blocked, func(time.Time) bool { return true })
	requireThat(t, wait == 0 && ok, "expired block refused a valid source")
}

func TestPairedPeerDuringAuthOverflow(t *testing.T) {
	lim := newAuthLimiter()
	now := time.Now()
	lim.now = func() time.Time { return now }
	c := startConnector(t, "", Options{limiter: lim})
	key := netip.IPv4Unspecified().Next()
	failSources := func(n int) {
		for range n {
			lim.check(key, func(time.Time) bool { return false })
			key = key.Next()
		}
	}
	failSources(lim.max + lim.failures)
	fp, code := c.invite(t)
	h := hubFor(t, c.addr, fp)
	requireEqual(t, h.pair(code, tokenA).status, http.StatusOK)
	for round := range 20 {
		failSources(500)
		if got := h.do(http.MethodGet, ConnectorInfoPath, tokenA, nil).status; got != http.StatusOK {
			t.Fatalf("round %d: authenticated info returned %d", round+1, got)
		}
	}
	requireEqual(t, len(lim.buckets), authMaxSources)
	requireEqual(t, h.do(http.MethodGet, ConnectorInfoPath, tokenB, nil).status, http.StatusUnauthorized)
	_, fresh := c.invite(t)
	requireEqual(t, h.pair(fresh, tokenB).status, http.StatusOK)
	requireEqual(t, h.pair(fresh, tokenA).status, http.StatusUnauthorized)
	requireEqual(t, h.do(http.MethodGet, ConnectorInfoPath, tokenB, nil).status, http.StatusOK)
	t.Logf("20/20 pinned HTTPS info requests returned 200 across 10,000 invalid sources (%d tracked buckets)", len(lim.buckets))
}

func TestBlockedPeerDoesNotWaitForStatus(t *testing.T) {
	s := newTestPassive("")
	s.lim.failures = 2
	var line string
	s.o.Logf = func(format string, args ...any) { line = fmt.Sprintf(format, args...) }
	for _, suffix := range []string{"(blocked false)", "(blocked true)"} {
		s.logged = time.Time{} // sample each transition
		requireHTTP(t, peerA.info(s, ""), http.StatusUnauthorized)
		requireThat(t, strings.HasSuffix(line, suffix), "refusal log %q", line)
	}
	s.cfg.TokenSHA256 = hashHex(tokenA)
	held, release := make(chan struct{}), make(chan struct{})
	s.rep.out = func(Status) { close(held); <-release }
	done := make(chan struct{})
	go func() { s.setConfig(s.cfg); close(done) }()
	<-held
	defer func() { close(release); <-done }()
	reply := make(chan *httptest.ResponseRecorder, 1)
	go func() { reply <- peerA.info(s, "") }()
	r := receiveWithin(t, reply, time.Second, "blocked peer waited for status publication")
	requireHTTP(t, r, http.StatusTooManyRequests)
	requireThat(t, r.Header().Get("Retry-After") != "", "missing Retry-After")
}

func TestAuthLimiterMakesRoom(t *testing.T) {
	l := newAuthLimiter()
	l.failures, l.max = 2, 2
	now := time.Now()
	l.now = func() time.Time { return now }
	a, b, c := netip.IPv4Unspecified(), netip.IPv4Unspecified().Next(), netip.IPv4Unspecified().Next().Next()
	for _, key := range []netip.Addr{a, a, b, c} {
		l.check(key, func(time.Time) bool { return false })
	}
	if wait, _ := l.check(a, nil); wait == 0 || len(l.buckets) != 2 {
		t.Fatalf("%v", l.buckets)
	}
	now = now.Add(authBlock)
	if wait, _ := l.check(a, nil); wait != 0 {
		t.Fatal("still blocked after the block")
	}

	if sourceKey(netip.MustParseAddr("2400:cb00::1")) != sourceKey(netip.MustParseAddr("2400:cb00::ffff")) ||
		sourceKey(netip.MustParseAddr("::ffff:203.0.113.5")) != netip.MustParseAddr("203.0.113.5") {
		t.Fatal("sources")
	}
}

func TestWritePrivateLongName(t *testing.T) {
	path := filepath.Join(t.TempDir(), strings.Repeat("a", 254))
	requireNoError(t, WritePrivate(path, []byte("first"), false))
	requireThat(t, errors.Is(WritePrivate(path, []byte("second"), false), os.ErrExist), "second writer replaced the first")
	got, err := os.ReadFile(path)
	requireNoError(t, err)
	requireEqual(t, string(got), "first")
	requireNoError(t, WritePrivate(path, []byte("replacement"), true))
	got, err = os.ReadFile(path)
	requireNoError(t, err)
	requireEqual(t, string(got), "replacement")
}

func TestCredentialStageUsesProtectedDestinationName(t *testing.T) {
	for _, file := range []string{"link.json", "link.key", "link.crt"} {
		path := filepath.Join(t.TempDir(), file)
		requireNoError(t, os.Mkdir(path, 0o700)) // make the final rename return the actual stage path
		err := publishPrivate(path, []byte("fixture"), true, file != "link.json")
		move, ok := errors.AsType[*os.LinkError](err)
		requireThat(t, ok && move.Op == "rename", "expected a failed publication, got %v", err)
		name := filepath.Base(move.Old)
		requireThat(t, strings.HasPrefix(name, file+".tmp.") && appidentity.DataSecretName(name),
			"stage %q is outside the protection for %q", name, file)
	}
}

func TestPurgeWaitsForConfigWriterBeforeDiscoveringStages(t *testing.T) {
	path := newConfigPath(t)
	run, err := LockRun(path)
	requireNoError(t, err)
	_, err = Purge(path)
	run()
	requireThat(t, errors.Is(err, ErrRunning), "purge under running daemon: %v", err)

	entered, resume := make(chan struct{}), make(chan struct{})
	resumeWriter := sync.OnceFunc(func() { close(resume) })
	defer resumeWriter()
	written := make(chan error, 1)
	stage := filepath.Join(filepath.Dir(path), stagePrefix(path)+"123")
	go func() {
		written <- Update(path, func(c *Config) error {
			close(entered)
			<-resume
			c.Token = "fixture"
			return os.WriteFile(stage, []byte("interrupted edit"), 0o600)
		})
	}()
	<-entered
	done := make(chan error, 1)
	go func() { _, err := Purge(path); done <- err }()
	// The writer has yet to create either file. Purge must already exclude startup.
	waitCondition(t, time.Second, "purge to acquire the run lock", func() bool { return Running(path) })
	resumeWriter()
	requireNoError(t, <-written)
	requireNoError(t, receiveWithin(t, done, time.Second, "purge waited after publication"))
	for _, name := range []string{path, stage} {
		_, err := os.Stat(name)
		requireThat(t, errors.Is(err, os.ErrNotExist), "purge left %s: %v", name, err)
	}
}

func TestStatusPreservesStagesAndPurgePreservesBackups(t *testing.T) {
	path := newConfigPath(t)
	dir := filepath.Dir(path)
	keep := []string{".link.json-20261205", ".link.json-1234567890", "link.json.tmp.20261205", stagePrefix(path) + "notes", "other.json.tmp.link-7"}
	var stages []string
	for _, target := range []string{path, StatusPath(path), RouteHintPath(path)} {
		stages = append(stages, stagePrefix(target)+"123", filepath.Base(target)+".tmp")
	}
	for _, name := range append(stages, keep...) {
		requireNoError(t, os.WriteFile(filepath.Join(dir, name), []byte("fixture"), 0o600))
	}
	unlock, err := LockFile(path+".lock", true)
	requireNoError(t, err)
	edit := sync.OnceFunc(unlock)
	defer edit()
	checked := make(chan bool, 1)
	go func() { checked <- Running(path) }()
	requireThat(t, !receiveWithin(t, checked, time.Second, "status waited for a writer"), "false running status")
	_, err = os.Stat(path + ".run")
	requireThat(t, errors.Is(err, os.ErrNotExist), "status created a run lock")
	for _, name := range stages {
		_, err := os.Stat(filepath.Join(dir, name))
		requireNoError(t, err)
	}
	edit()

	_, err = Purge(path)
	requireNoError(t, err)
	for _, name := range keep {
		_, err := os.Stat(filepath.Join(dir, name))
		requireNoError(t, err)
	}
	for _, name := range stages {
		_, err := os.Stat(filepath.Join(dir, name))
		requireThat(t, errors.Is(err, os.ErrNotExist), "purge left %s: %v", name, err)
	}

	requireNoError(t, os.Mkdir(path+".tmp", 0o700))
	requireNoError(t, os.WriteFile(filepath.Join(path+".tmp", "keep"), nil, 0o600))
	_, err = Purge(path)
	requireThat(t, err != nil && strings.Contains(err.Error(), path+".tmp"), "missing removal error: %v", err)
}

func TestPurgeReportsUnreadableStageDirectory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "link.json")
	requireNoError(t, os.WriteFile(path, []byte("{}"), 0o600))
	requireNoError(t, os.Chmod(dir, 0o300))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, err := os.ReadDir(dir); !errors.Is(err, os.ErrPermission) {
		t.Skip("this filesystem permits listing the directory")
	}
	_, err := Purge(path)
	requireThat(t, errors.Is(err, os.ErrPermission), "stage discovery failure: %v", err)
	_, err = os.Stat(path)
	requireNoError(t, err)
}

// setConfig takes in passive mode's part of link.json as it is now: streams that came with a credential that is no
// longer the one end.
func (s *passive) setConfig(p Passive) {
	s.mu.Lock()
	s.setConfigLocked(p)
	s.reportLocked()
	s.mu.Unlock()
}

func newTestPassive(path string) *passive {
	return &passive{o: Options{Path: path, Version: "test-version", Logf: func(string, ...any) {}},
		rep: &reporter{}, lim: newAuthLimiter(), streams: map[*pstream]struct{}{}, stopped: make(chan struct{})}
}

func testPassivePath(t *testing.T) string {
	t.Helper()
	path := newConfigPath(t)
	setTestMode(t, path, ModePassive, "127.0.0.1:0")
	return path
}

func passiveInviteCode(path string) (string, error) {
	invite, err := PairListen(path, "", []string{"127.0.0.1:18663"}, time.Now())
	if err != nil {
		return "", err
	}
	_, _, code, err := ParseConnectorLink(invite.Link)
	return code, err
}

func testPassiveCode(t *testing.T, path string) string {
	t.Helper()
	code, err := passiveInviteCode(path)
	requireNoError(t, err)
	return code
}

type passiveTestHub struct{ id, addr, token string }

var (
	peerA = passiveTestHub{"a", "127.0.0.1:43210", tokenA}
	peerB = passiveTestHub{"b", "127.0.0.2:43211", tokenB}
	peerC = passiveTestHub{"c", "127.0.0.3:43212", "hub-c-credential-at-least-32-chars-0123456789"}
)

func (h passiveTestHub) pair(s *passive, code string) *httptest.ResponseRecorder {
	body := map[string]string{"code": code, "token": h.token, "machine": "workstation-" + h.id,
		"hub_id": "hub-" + h.id, "hub_name": "Hub " + strings.ToUpper(h.id)}
	return s.testRequest(http.MethodPost, ConnectorPairPath, h.addr, "", nil, body)
}

func (h passiveTestHub) info(s *passive, name string) *httptest.ResponseRecorder {
	var header http.Header
	if name != "" {
		header = http.Header{MachineNameHeader: {url.QueryEscape(name)}}
	}
	return s.testRequest(http.MethodGet, ConnectorInfoPath, h.addr, h.token, header, nil)
}

func (s *passive) testRequest(method, target, addr, token string, hdr http.Header, body any) *httptest.ResponseRecorder {
	rd, raw := body.(io.Reader)
	if body != nil && !raw {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, target, rd)
	req.RemoteAddr = addr
	if hdr != nil {
		req.Header = hdr.Clone()
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func requireHTTP(t *testing.T, r *httptest.ResponseRecorder, want int) {
	t.Helper()
	requireEqual(t, r.Code, want)
}

func checkHTTP(t *testing.T, r *httptest.ResponseRecorder, want int) bool {
	t.Helper()
	checkEqual(t, r.Code, want)
	return r.Code == want
}

// Re-pairing with a new hub while an old hub's GET /info is updating MachineName must never revert
// in-memory credentials back to the revoked hub or leak the new hub's attention state.
func TestPassiveKeepMachineNameDoesNotRevertConcurrentRepair(t *testing.T) {
	path := testPassivePath(t)
	codeA := testPassiveCode(t, path)
	s := newTestPassive(path)

	// Pair Hub A first.
	requireHTTP(t, peerA.pair(s, codeA), http.StatusOK)
	// Issue a new invite so Hub B can pair concurrently while Hub A's /info is in flight.
	codeB := testPassiveCode(t, path)
	cfgWithCodeB, err := Read(path)
	requireThat(t, err == nil && cfgWithCodeB.Passive != nil, "read after invite B: %+v %v", cfgWithCodeB, err)
	s.setConfig(*cfgWithCodeB.Passive)

	hookRan := false
	s.testAfterKeepNameUpdate = func() {
		hookRan = true
		checkHTTP(t, peerB.pair(s, codeB), http.StatusOK)
		// Hub B posts an attention summary right after pairing.
		checkHTTP(t, s.testRequest(http.MethodPost, ConnectorAttentionPath, peerB.addr, peerB.token, nil, map[string]any{"rev": "rev-hub-b", "count": 1}), http.StatusNoContent)
	}

	// Hub A calls GET /info with a changed machine name, hitting the post-Update / pre-lock window.
	recA := peerA.info(s, "RenamedByA")
	requireThat(t, hookRan, "test hook did not run")
	requireHTTP(t, recA, http.StatusUnauthorized)

	// In-memory and on-disk config must still hold Hub B's credential, never rolled back to revoked Hub A,
	// and Hub B's last-seen source must not be overwritten by stale Hub A.
	if got := s.config(); got.TokenSHA256 != hashHex(tokenB) || got.HubID != "hub-b" || got.MachineName != "" {
		t.Fatalf("in-memory passive config reverted after keepMachineName: %+v", got)
	}
	diskCfg, err := Read(path)
	requireThat(t, err == nil && diskCfg.Passive != nil, "Read(path): %+v %v", diskCfg, err)
	if diskCfg.Passive.TokenSHA256 != hashHex(tokenB) || diskCfg.Passive.HubID != "hub-b" || diskCfg.Passive.MachineName != "" {
		t.Fatalf("on-disk passive config corrupted after keepMachineName: %+v", diskCfg.Passive)
	}
	gotFrom := s.from
	requireThat(t, gotFrom == "127.0.0.2", "stale Hub A overwrote Hub B last-seen source: got %q, want 127.0.0.2", gotFrom)
	// Hub B must still be authorized with its attention rev intact, and revoked Hub A must be rejected.
	recB := peerB.info(s, "")
	requireHTTP(t, recB, http.StatusOK)
	var infoB ConnectorInfo
	if err := json.Unmarshal(recB.Body.Bytes(), &infoB); err != nil {
		t.Fatalf("decode Hub B info: %v", err)
	}
	requireEqual(t, infoB.AttentionRev, "rev-hub-b")
	requireHTTP(t, peerA.info(s, ""), http.StatusUnauthorized)

	// Subcase: Hub B unpaired concurrently between keepMachineName Update and s.mu re-check.
	s.testAfterKeepNameUpdate = func() {
		s.setConfig(Passive{Listen: "127.0.0.1:0"})
	}
	recUnpaired := peerB.info(s, "RenamedBeforeUnpair")
	requireHTTP(t, recUnpaired, http.StatusUnauthorized)
	if got := s.config(); got.Paired() || got.MachineName != "" {
		t.Fatalf("unpaired passive config reverted after keepMachineName: %+v", got)
	}

	// Subcase: link.json is replaced on disk before the listener reloads s.cfg; keepMachineName
	// returns errPairedAgain and /info must reject immediately with 401 without updating lastSeen.
	s.testAfterKeepNameUpdate = nil
	s.setConfig(Passive{Listen: "127.0.0.1:0", TokenSHA256: hashHex(tokenA), Machine: "workstation-a", HubID: "hub-a"})
	s.from = "127.0.0.9"
	recDiskStale := peerA.info(s, "StaleOnDisk")
	requireHTTP(t, recDiskStale, http.StatusUnauthorized)
	gotFromAfterDiskStale := s.from
	requireThat(t, gotFromAfterDiskStale == "127.0.0.9", "stale on-disk /info updated s.from to %q, want 127.0.0.9", gotFromAfterDiskStale)
}

// Updating MachineName while the same hub remains paired must not clobber a pairing code
// concurrently loaded into s.cfg via setConfig.
func TestPassiveKeepMachineNamePreservesConcurrentPairingCode(t *testing.T) {
	path := testPassivePath(t)
	codeA := testPassiveCode(t, path)
	s := newTestPassive(path)
	requireHTTP(t, peerA.pair(s, codeA), http.StatusOK)

	var wantCodeSHA string
	s.testAfterKeepNameUpdate = func() {
		codeNext, err := passiveInviteCode(path)
		if err != nil {
			t.Errorf("ParseConnectorLink: %v", err)
			return
		}
		wantCodeSHA = hashHex(codeNext)
		cfg, err := Read(path)
		if err != nil || cfg.Passive == nil {
			t.Errorf("Read: %+v %v", cfg, err)
			return
		}
		// Simulate the listener loading the new pairing code before MachineName reached s.cfg.
		p := *cfg.Passive
		p.MachineName = ""
		s.setConfig(p)
	}

	requireHTTP(t, peerA.info(s, "RenamedByA"), http.StatusOK)

	got := s.config()
	requireEqual(t, got.MachineName, "RenamedByA")
	if got.Code == nil || got.Code.SHA256 != wantCodeSHA {
		t.Fatalf("concurrently loaded pairing code was clobbered: %+v (want %s)", got.Code, wantCodeSHA)
	}
	repStatus := s.rep.st
	requireThat(t, repStatus.MachineName == "RenamedByA" && repStatus.LastSeen != nil, "reported Status missing updated MachineName/LastSeen: %+v", repStatus)
}

type hookReader struct {
	before func()
	once   bool
	r      io.Reader
}

func (h *hookReader) Read(p []byte) (int, error) {
	if !h.once {
		h.once = true
		if h.before != nil {
			h.before()
		}
	}
	return h.r.Read(p)
}

// A stale hub's POST /attention that loses a concurrent re-pair race while its body is read
// must receive 401 without overwriting the new hub's lastSeen/from or Status.
func TestPassiveTakeAttentionStaleHubDoesNotClobberSeen(t *testing.T) {
	path := testPassivePath(t)
	var reports atomic.Int32
	s := newTestPassive(path)
	s.cfg = Passive{Listen: "127.0.0.1:0", TokenSHA256: hashHex(tokenA), Machine: "workstation-a", HubID: "hub-a"}
	s.rep.out = func(Status) { reports.Add(1) }
	hubBTime := time.Now().Add(-10 * time.Second)
	var reportsAfterHubB int32
	body := &hookReader{
		before: func() {
			s.setConfig(Passive{Listen: "127.0.0.1:0", TokenSHA256: hashHex(tokenB), Machine: "workstation-b", HubID: "hub-b"})
			s.from = "127.0.0.2"
			s.lastSeen = hubBTime
			s.attention = &Attention{Rev: "rev-hub-b", NeedsYou: 2}
			s.reportLocked()
			reportsAfterHubB = reports.Load()
		},
		r: strings.NewReader(`{"rev":"rev-hub-a","needs_you":9}`),
	}
	rec := s.testRequest(http.MethodPost, ConnectorAttentionPath, peerA.addr, tokenA, nil, body)

	requireHTTP(t, rec, http.StatusUnauthorized)
	gotFrom, gotSeen, gotAttn := s.from, s.lastSeen, s.attention
	requireThat(t, gotFrom == "127.0.0.2" && gotSeen.Equal(hubBTime), "stale Hub A clobbered Hub B seen metadata: from=%q lastSeen=%v (want 127.0.0.2 / %v)", gotFrom, gotSeen, hubBTime)
	requireThat(t, gotAttn != nil && gotAttn.Rev == "rev-hub-b", "Hub B attention corrupted: %+v", gotAttn)
	st := s.rep.st
	requireThat(t, st.From == "127.0.0.2" && st.LastSeen != nil && st.LastSeen.Equal(hubBTime), "reported Status clobbered by stale Hub A: %+v", st)
	gotReports := reports.Load()
	requireEqual(t, gotReports, reportsAfterHubB)
}

// A stale hub's GET /stream whose resident-node dial fails after another hub pairs must return
// 401 without clobbering the new hub's node/from state or leaking the local socket path.
func TestPassiveStreamDialErrorStaleHubReturns401WithoutClobberingNode(t *testing.T) {
	path := testPassivePath(t)
	secretTarget := filepath.Join(t.TempDir(), "private-resident-node.sock")
	s := newTestPassive(path)
	s.cfg = Passive{Listen: "127.0.0.1:0", TokenSHA256: hashHex(tokenA), Machine: "workstation-a", HubID: "hub-a"}
	s.o.Target = secretTarget
	hubBTime := time.Now().Add(-10 * time.Second)
	s.testDialNode = func() (net.Conn, error) {
		s.setConfig(Passive{Listen: "127.0.0.1:0", TokenSHA256: hashHex(tokenB), Machine: "workstation-b", HubID: "hub-b"})
		s.from = "127.0.0.2"
		s.lastSeen = hubBTime
		s.node, s.nodeErr = "online", ""
		s.reportLocked()
		return nil, errors.New("dial failed")
	}

	upgrade := http.Header{"Connection": {"Upgrade"}, "Upgrade": {"websocket"}}

	rec := s.testRequest(http.MethodGet, ConnectorStreamPath, peerA.addr, tokenA, upgrade, nil)

	requireHTTP(t, rec, http.StatusUnauthorized)
	if strings.Contains(rec.Body.String(), secretTarget) {
		t.Fatalf("stale Hub A /stream response leaked local socket path: %s", rec.Body.String())
	}
	gotNode, gotNodeErr, gotFrom, gotSeen := s.node, s.nodeErr, s.from, s.lastSeen
	requireThat(t, gotNode == "online" && gotNodeErr == "", "stale Hub A clobbered Hub B node status: node=%q err=%q", gotNode, gotNodeErr)
	requireThat(t, gotFrom == "127.0.0.2" && gotSeen.Equal(hubBTime), "stale Hub A clobbered Hub B seen metadata: from=%q lastSeen=%v", gotFrom, gotSeen)
}

func TestCanceledPassiveStreamPreservesNodeStatus(t *testing.T) {
	s := newTestPassive("")
	s.cfg.TokenSHA256 = hashHex(tokenA)
	last := time.Unix(42, 0)
	s.node, s.from, s.lastSeen = "online", "previous peer", last
	s.o.Target = newFakeNode(t).path
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, ConnectorStreamPath, nil)
	req.Header = bearer(tokenA)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	s.rep.out = func(Status) { t.Error("canceled upgrade published status") }
	s.ServeHTTP(httptest.NewRecorder(), req)
	requireEqual(t, s.node, "online")
	requireEqual(t, s.from, "previous peer")
	requireEqual(t, s.lastSeen, last)
}

// A lagging POST /pair from Hub A must not roll back s.cfg, close Hub B's streams, clear Hub B's
// attention, or clobber Hub B's lastSeen/from if Hub B paired after Hub A's Update released link.json.
func TestPassivePairDoesNotRevertConcurrentRepairOrClobberState(t *testing.T) {
	path := testPassivePath(t)
	codeA := testPassiveCode(t, path)

	var reports atomic.Int32
	s := newTestPassive(path)
	s.rep = &reporter{out: func(Status) { reports.Add(1) }}

	var hubBStreamClosed atomic.Bool
	var hubBSeen time.Time
	var reportsAfterHubB int32
	var hookRan atomic.Bool
	s.testAfterPairUpdate = func() {
		if !hookRan.CompareAndSwap(false, true) {
			return
		}
		codeB, err := passiveInviteCode(path)
		if err != nil {
			t.Errorf("ParseConnectorLink B: %v", err)
			return
		}
		if !checkHTTP(t, peerB.pair(s, codeB), http.StatusOK) {
			return
		}
		if !checkHTTP(t, s.testRequest(http.MethodPost, ConnectorAttentionPath, peerB.addr, peerB.token, nil, map[string]any{"rev": "rev-hub-b", "needs_you": 1}), http.StatusNoContent) {
			return
		}
		s.streams[&pstream{
			token: hashHex(tokenB),
			since: time.Now(),
			from:  "127.0.0.2",
			end:   func(websocket.StatusCode, string) { hubBStreamClosed.Store(true) },
		}] = struct{}{}
		hubBSeen = s.lastSeen
		reportsAfterHubB = reports.Load()
	}

	requireHTTP(t, peerA.pair(s, codeA), http.StatusOK)
	requireThat(t, hookRan.Load(), "testAfterPairUpdate hook did not run")

	got := s.config()
	requireThat(t, got.TokenSHA256 == hashHex(tokenB) && got.HubID == "hub-b", "lagging Hub A pair rolled back s.cfg: %+v", got)
	requireThat(t, !hubBStreamClosed.Load(), "lagging Hub A pair closed Hub B's active stream")
	gotFrom, gotSeen, gotAttn := s.from, s.lastSeen, s.attention
	requireThat(t, gotFrom == "127.0.0.2" && gotSeen.Equal(hubBSeen), "lagging Hub A pair clobbered Hub B seen metadata: from=%q seen=%v (want 127.0.0.2 / %v)", gotFrom, gotSeen, hubBSeen)
	requireThat(t, gotAttn != nil && gotAttn.Rev == "rev-hub-b", "lagging Hub A pair wiped Hub B attention: %+v", gotAttn)
	gotReports := reports.Load()
	requireEqual(t, gotReports, reportsAfterHubB)

	recB := peerB.info(s, "")
	requireHTTP(t, recB, http.StatusOK)
	var infoB ConnectorInfo
	if err := json.Unmarshal(recB.Body.Bytes(), &infoB); err != nil || infoB.AttentionRev != "rev-hub-b" {
		t.Fatalf("Hub B /info = %+v (err=%v), want attention_rev=rev-hub-b", infoB, err)
	}
	requireHTTP(t, peerA.info(s, ""), http.StatusUnauthorized)
}

// A lagging POST /pair must preserve a concurrently issued invite code and must not undo a
// concurrent unpair or switch to active mode.
func TestPassivePairPreservesConcurrentInviteUnpairAndModeSwitch(t *testing.T) {
	setup := func(t *testing.T) (string, string, *passive) {
		t.Helper()
		path := testPassivePath(t)
		codeA := testPassiveCode(t, path)
		s := newTestPassive(path)
		return path, codeA, s
	}

	t.Run("preserves_concurrent_invite_code", func(t *testing.T) {
		path, codeA, s := setup(t)
		var wantCodeSHA string
		s.testAfterPairUpdate = func() {
			codeNext, err := passiveInviteCode(path)
			if err != nil {
				t.Errorf("ParseConnectorLink next: %v", err)
				return
			}
			wantCodeSHA = hashHex(codeNext)
		}
		requireHTTP(t, peerA.pair(s, codeA), http.StatusOK)
		got := s.config()
		requireThat(t, got.Paired() && got.TokenSHA256 == hashHex(tokenA), "Hub A not paired: %+v", got)
		if got.Code == nil || got.Code.SHA256 != wantCodeSHA {
			t.Fatalf("concurrent invite code was clobbered by pair(): %+v (want %s)", got.Code, wantCodeSHA)
		}
		gotFrom := s.from
		requireThat(t, gotFrom == "127.0.0.1", "Hub A last-seen source = %q, want 127.0.0.1", gotFrom)
	})

	t.Run("does_not_undo_concurrent_unpair", func(t *testing.T) {
		path, codeA, s := setup(t)
		s.from = "127.0.0.9"
		s.testAfterPairUpdate = func() {
			err := Update(path, func(c *Config) error {
				if c.Passive != nil {
					c.Passive.TokenSHA256, c.Passive.HubID, c.Passive.HubName, c.Passive.PairedAt = "", "", "", nil
				}
				return nil
			})
			checkThat(t, err == nil, "unpair update: %v", err)
		}
		requireHTTP(t, peerA.pair(s, codeA), http.StatusOK)
		got := s.config()
		requireThat(t, !got.Paired(), "lagging pair() undid concurrent unpair: %+v", got)
		gotFrom := s.from
		requireThat(t, gotFrom == "127.0.0.9", "lagging pair() overwrote s.from after concurrent unpair: got %q, want 127.0.0.9", gotFrom)
		rec := peerA.info(s, "")
		requireHTTP(t, rec, http.StatusUnauthorized)
	})

	for _, tc := range []struct {
		name   string
		change func(string) error
	}{
		{"does_not_reauthorize_after_mode_switch", func(path string) error { _, err := SetMode(path, ModeActive, ""); return err }},
		{"does_not_reauthorize_after_config_deleted", os.Remove},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, code, s := setup(t)
			var reports atomic.Int32
			s.rep.out = func(Status) { reports.Add(1) }
			s.cfg = Passive{Listen: "127.0.0.1:0", HubID: "hub-prev", Machine: "workstation-prev", TokenSHA256: hashHex(tokenB)}
			s.attention = &Attention{Rev: "rev-prev", NeedsYou: 1}
			s.testAfterPairUpdate = func() { checkThat(t, tc.change(path) == nil, "concurrent config change failed") }
			requireHTTP(t, peerA.pair(s, code), http.StatusOK)
			requireThat(t, samePassive(s.config(), Passive{}), "lagging pair left a credential")
			requireThat(t, s.attention == nil, "lagging pair left attention")
			requireThat(t, reports.Load() != 0, "clearing the credential missed a status report")
			for _, token := range []string{tokenA, tokenB} {
				requireHTTP(t, s.testRequest(http.MethodGet, ConnectorInfoPath, peerA.addr, token, nil, nil), http.StatusUnauthorized)
			}
		})
	}
}

// A transient non-ErrNotExist Read error during syncFromDisk after pair()'s Update must still
// revoke the previous hub and activate the new pairing when s.cfg still holds the pre-pair state,
// while never rolling back a concurrent newer pairing that already updated s.cfg in memory.
func TestPassivePairTransientReadErrorFallback(t *testing.T) {

	newServer := func(t *testing.T) (string, *passive, *diagnosticLines) {
		t.Helper()
		path := testPassivePath(t)
		s, logs := newTestPassive(path), &diagnosticLines{}
		s.o.Logf = logs.logf
		return path, s, logs
	}
	transientRead := func(string) (*Config, error) { return nil, errors.New("transient read failure") }

	t.Run("revokes_previous_hub_and_activates_new_hub", func(t *testing.T) {
		path, s, logs := newServer(t)
		codeA := testPassiveCode(t, path)
		requireHTTP(t, peerA.pair(s, codeA), http.StatusOK)
		requireHTTP(t, s.testRequest(http.MethodPost, ConnectorAttentionPath, peerA.addr, peerA.token, nil, map[string]any{"rev": "rev-hub-a", "needs_you": 2}), http.StatusNoContent)
		var closedCode atomic.Int32
		s.streams[&pstream{
			token: hashHex(tokenA),
			since: time.Now(),
			from:  "127.0.0.1",
			end:   func(code websocket.StatusCode, _ string) { closedCode.Store(int32(code)) },
		}] = struct{}{}

		codeB := testPassiveCode(t, path)
		s.testAfterPairUpdate = func() { s.testReadConfig = transientRead }
		requireHTTP(t, peerB.pair(s, codeB), http.StatusOK)

		requireDiagnostic(t, logs, "passive: reload after pair: transient read failure")
		requireEqual(t, websocket.StatusCode(closedCode.Load()), closeCredential)
		if got := s.config(); got.TokenSHA256 != hashHex(tokenB) || got.HubID != "hub-b" {
			t.Fatalf("s.cfg = %+v, want Hub B", got)
		}
		gotFrom, gotAttn := s.from, s.attention
		requireThat(t, gotFrom == "127.0.0.2" && gotAttn == nil, "after fallback: from=%q attn=%+v, want 127.0.0.2 / nil", gotFrom, gotAttn)
		requireHTTP(t, peerB.info(s, ""), http.StatusOK)
		requireHTTP(t, peerA.info(s, ""), http.StatusUnauthorized)
	})

	t.Run("activates_first_pairing_from_unpaired", func(t *testing.T) {
		path, s, logs := newServer(t)
		codeA := testPassiveCode(t, path)
		s.testAfterPairUpdate = func() { s.testReadConfig = transientRead }
		requireHTTP(t, peerA.pair(s, codeA), http.StatusOK)
		requireDiagnostic(t, logs, "passive: reload after pair: transient read failure")
		got := s.config()
		requireThat(t, got.Paired() && got.TokenSHA256 == hashHex(tokenA), "s.cfg = %+v, want Hub A", got)
		requireHTTP(t, peerA.info(s, ""), http.StatusOK)
	})

	t.Run("does_not_roll_back_concurrent_hub_c", func(t *testing.T) {
		path, s, logs := newServer(t)
		codeA := testPassiveCode(t, path)
		requireHTTP(t, peerA.pair(s, codeA), http.StatusOK)

		codeB := testPassiveCode(t, path)
		var hubCStreamClosed atomic.Bool
		var hookRan atomic.Bool
		s.testAfterPairUpdate = func() {
			if !hookRan.CompareAndSwap(false, true) {
				return
			}
			// Hub C pairs cleanly while Hub B's pair is between Update and syncFromDisk.
			codeC := testPassiveCode(t, path)
			if !checkHTTP(t, peerC.pair(s, codeC), http.StatusOK) {
				return
			}
			if !checkHTTP(t, s.testRequest(http.MethodPost, ConnectorAttentionPath, peerC.addr, peerC.token, nil, map[string]any{"rev": "rev-hub-c", "needs_you": 1}), http.StatusNoContent) {
				return
			}
			s.streams[&pstream{
				token: hashHex(peerC.token),
				since: time.Now(),
				from:  "127.0.0.3",
				end:   func(websocket.StatusCode, string) { hubCStreamClosed.Store(true) },
			}] = struct{}{}
			// Now Hub B's syncFromDisk hits a transient disk read failure.
			s.testReadConfig = transientRead
		}

		requireHTTP(t, peerB.pair(s, codeB), http.StatusOK)
		requireThat(t, hookRan.Load(), "testAfterPairUpdate hook did not run")
		requireDiagnostic(t, logs, "passive: reload after pair: transient read failure")
		got := s.config()
		requireThat(t, got.TokenSHA256 == hashHex(peerC.token) && got.HubID == "hub-c", "Hub B transient-read fallback rolled back Hub C: %+v", got)
		requireThat(t, !hubCStreamClosed.Load(), "Hub B transient-read fallback closed Hub C's active stream")
		gotFrom, gotAttn := s.from, s.attention
		requireThat(t, gotFrom == "127.0.0.3" && gotAttn != nil && gotAttn.Rev == "rev-hub-c", "Hub C state clobbered: from=%q attn=%+v", gotFrom, gotAttn)
		requireHTTP(t, peerC.info(s, ""), http.StatusOK)
		requireHTTP(t, peerB.info(s, ""), http.StatusUnauthorized)
		requireHTTP(t, peerA.info(s, ""), http.StatusUnauthorized)
	})
}

// When serve() calls syncFromDisk with a non-empty expectedListen, switching out of passive mode,
// deleting link.json, or changing the listen address must leave s.cfg and active streams untouched
// so serve() exits and ends streams with closeStopping (1001) instead of closeCredential (4002).
func TestPassivePairSyncFromDiskExpectedListenLeavesStreamsForStopping(t *testing.T) {
	const listen = "127.0.0.1:18663"
	const moved = "127.0.0.1:18664"
	for _, tc := range []struct {
		name, mode, listen string
		modeOK             bool
		wantErr            error
	}{
		{"mode_switched_to_active", ModeActive, "", false, nil},
		{"config_deleted", "", "", false, os.ErrNotExist},
		{"listen_addr_moved", ModePassive, moved, true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := newConfigPath(t)
			setTestMode(t, path, ModePassive, listen)
			s := newTestPassive(path)
			s.cfg = Passive{Listen: listen, HubID: "hub-a", Machine: "workstation-a", TokenSHA256: hashHex(tokenA)}
			s.attention = &Attention{Rev: "rev-a", NeedsYou: 1}
			var ended atomic.Bool
			s.streams[&pstream{token: hashHex(tokenA), since: time.Now(), from: "127.0.0.1",
				end: func(websocket.StatusCode, string) { ended.Store(true) }}] = struct{}{}
			if tc.mode == "" {
				requireNoError(t, os.Remove(path))
			} else {
				setTestMode(t, path, tc.mode, tc.listen)
			}
			ok, addr, err := s.syncFromDisk(nil, listen)
			requireThat(t, errors.Is(err, tc.wantErr), "unexpected reload error: %v", err)
			requireEqual(t, ok, tc.modeOK)
			requireEqual(t, addr, tc.listen)
			requireThat(t, !ended.Load(), "reload closed the active stream")
			got := s.config()
			requireThat(t, got.TokenSHA256 == hashHex(tokenA) && got.HubID == "hub-a", "reload changed pairing: %+v", got)
			requireThat(t, s.attention != nil && s.attention.Rev == "rev-a", "reload cleared attention")
		})
	}
}
