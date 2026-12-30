package hub

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
)

// flakyIdents is memIdents whose lookups fail while down is set (Postgres restarting).
type flakyIdents struct {
	memIdents
	down atomic.Bool
}

func (f *flakyIdents) BusIdentityByHash(ctx context.Context, hash string) (*db.BusIdentity, error) {
	if f.down.Load() {
		return nil, errors.New("connection refused")
	}
	return f.memIdents.BusIdentityByHash(ctx, hash)
}

// Transient lookup failures retry. Only explicit revocation stops the manager.
func TestBusStoreErrorIsNotARevokedToken(t *testing.T) {
	h := newTestHub(t)
	idents := &flakyIdents{}
	h.bus.idents = idents
	mux := http.NewServeMux()
	h.busRoutes(mux)
	var dials atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r)
		if r.URL.Path == bus.Path {
			dials.Add(1)
		}
	}))
	defer srv.Close()
	tok := busToken(t, h, "m-abc123", "工作")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	idents.down.Store(true)
	req, _ := http.NewRequest("GET", srv.URL+bus.Path, nil)
	req.Header = http.Header{"Authorization": {"Bearer " + tok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
	resp, err := http.DefaultClient.Do(req)
	requireNoError(t, err)
	var body struct{ Code string }
	_ = json.NewDecoder(resp.Body).Decode(&body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || body.Code != bus.CodeStoreUnavailable {
		t.Fatalf("store down: %d %q", resp.StatusCode, body.Code)
	}
	if _, err := bus.Dial(ctx, srv.URL, tok, nil); err == nil || errors.Is(err, bus.ErrRejected) {
		t.Fatalf("a dial while the store is down: %v", err)
	}

	c := &bus.Client{Hub: srv.URL, Token: tok, HelloMethod: busHello, StopWhenRevoked: true,
		HelloParams: func() any { return map[string]any{"id": "m-abc123"} },
		Backoff:     10 * time.Millisecond, MaxBackoff: 50 * time.Millisecond}
	beforeDials := dials.Load()
	ran := make(chan error, 1)
	go func() { ran <- c.Run(ctx) }()
	eventually(t, 5*time.Second, "several refused dials while store is down", func() bool {
		return dials.Load() >= beforeDials+3
	})
	select {
	case err := <-ran:
		t.Fatalf("the client stopped while the store was down: %v", err)
	default:
	}
	idents.down.Store(false)
	requireNoError(t, c.Wait(ctx))

	// Revoked: hung up with 4002, then 401 token_revoked: the client stops.
	requireNoError(t, resultError(h.revokeBusToken(ctx, "m-abc123")))
	select {
	case err := <-ran:
		requireThat(t, errors.Is(err, bus.ErrRevoked), "Run after the revoke: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the client went on after its token was revoked")
	}
	wantDialError(t, ctx, srv.URL, tok, bus.ErrRevoked)
	if _, err := bus.Dial(ctx, srv.URL, "not-a-bus-token", nil); !errors.Is(err, bus.ErrRejected) || errors.Is(err, bus.ErrRevoked) {
		t.Fatalf("another shape of token: %v", err)
	}
}

// A store outage charges no authentication failures and bounds lookups and logging.
func TestBusStoreErrorIsThrottled(t *testing.T) {
	h := newTestHub(t)
	idents := &countingIdents{}
	idents.down.Store(true)
	h.bus.idents = idents
	h.cfg.Security.AuthFailures = 3
	var lines atomic.Int32
	h.logger = log.New(writerFunc(func(p []byte) (int, error) {
		if strings.Contains(string(p), "connection refused") { // flakyIdents' error
			lines.Add(1)
		}
		return len(p), nil
	}), "", 0)
	mux := http.NewServeMux()
	h.busRoutes(mux)
	for i := range 20 { // two managers, ten dials each, from one address
		w := securityRequest(mux, "GET", bus.Path, "jb_000"+string(rune('a'+i%2)), "", "198.51.100.1:1", true)
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("dial %d: %d %s", i, w.Code, w.Body.String())
		}
	}
	requireEqual(t, idents.lookups.Load(), 1, "identity store lookups")
	requireEqual(t, lines.Load(), 1, "store-outage log lines")
	r := httptest.NewRequest("GET", bus.Path, nil)
	r.RemoteAddr = "198.51.100.1:1"
	if retry := h.devtok.failures.retry(authSourceKey(r), time.Now(), h.cfg.Security); retry > 0 {
		t.Fatalf("the address is locked out of the apps' API for %s", retry)
	}
}

// countingIdents is flakyIdents counting its lookups.
type countingIdents struct {
	flakyIdents
	lookups atomic.Int32
}

func (c *countingIdents) BusIdentityByHash(ctx context.Context, hash string) (*db.BusIdentity, error) {
	c.lookups.Add(1)
	return c.flakyIdents.BusIdentityByHash(ctx, hash)
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// slowIdents is memIdents whose lookups block on a test gate and give up when their context ends, as pgx does.
type slowIdents struct {
	memIdents
	started   chan struct{}
	release   chan struct{}
	cancelled atomic.Int32
}

func (s *slowIdents) BusIdentityByHash(ctx context.Context, hash string) (*db.BusIdentity, error) {
	s.started <- struct{}{}
	select {
	case <-s.release:
		return s.memIdents.BusIdentityByHash(ctx, hash)
	case <-ctx.Done():
		s.cancelled.Add(1)
		return nil, ctx.Err()
	}
}

// A disconnected caller must not cancel or poison the shared lookup.
func TestBusHangUpMidLookupIsNotAStoreError(t *testing.T) {
	h := newTestHub(t)
	const attempts = 5
	idents := &slowIdents{
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	h.bus.idents = idents
	mux := http.NewServeMux()
	h.busRoutes(mux)
	// Capture the request's cancellation while its lookup is still blocked.
	// Wait for the whole handler, including any store-down accounting.
	requests := make(chan context.Context, 1)
	handled := make(chan struct{}, attempts)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.Context()
		mux.ServeHTTP(w, r)
		handled <- struct{}{}
	}))
	defer srv.Close()
	release := sync.OnceFunc(func() { close(idents.release) })
	defer release()
	tok := busToken(t, h, "m-abc123", "工作")
	addr := strings.TrimPrefix(srv.URL, "http://")
	for range attempts {
		conn, err := net.Dial("tcp", addr)
		requireNoError(t, err)
		defer conn.Close()
		_, err = conn.Write([]byte("GET " + bus.Path + " HTTP/1.1\r\nHost: " + addr + "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
			"Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nAuthorization: Bearer " + tok + "\r\n\r\n"))
		requireNoError(t, err)
		req := receiveWithin(t, requests, 5*time.Second, "bus request to arrive")
		receiveWithin(t, idents.started, 5*time.Second, "identity lookup to begin")
		_ = conn.(*net.TCPConn).SetLinger(0)
		_ = conn.Close()
		receiveWithin(t, req.Done(), 5*time.Second, "request context to observe client hang-up")
	}
	release()
	for range attempts {
		receiveWithin(t, handled, 5*time.Second, "bus handler to finish")
	}
	requireEqual(t, idents.cancelled.Load(), 0, "canceled identity lookups")
	requireThat(t, h.bus.storeDown.Load() == 0, "a hang-up set the store-down answer")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws, err := bus.Dial(ctx, srv.URL, tok, nil)
	requireThat(t, err == nil, "a manager's dial right after: %v", err)
	_ = ws.CloseNow()
}
