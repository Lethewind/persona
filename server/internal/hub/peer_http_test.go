package hub

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/streams"
)

func BenchmarkPeerMemberForward(b *testing.B) {
	h := &Hub{cfg: &Config{}, store: newMeshStore()}
	h.public.id = "member"
	h.mesh.running = true
	h.mesh.group.Center = "center"
	l := &peerLink{H: h, HubID: "center", Ctx: context.Background()}
	h.setupPeerHTTP(l)
	h.mesh.links = map[string]*peerLink{"center": l}
	h.mesh.view.Store(&meshView{self: "member", hubs: map[string]*viewHub{"center": {next: "center", reachable: true}}})
	l.Proxy.Transport = registrationTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("ready"))}, nil
	})
	handler := h.memberForward(http.NotFoundHandler())
	req := httptest.NewRequest(http.MethodGet, "/api/v1/example", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Authorization", "Bearer example")
	for b.Loop() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != http.StatusOK || response.Body.String() != "ready" {
			b.Fatal("request did not reach the primary")
		}
	}
}

func TestPeerForwardHonorsIncomingNeighbor(t *testing.T) {
	h := historyHub("member", newMeshStore())
	out := historyLink(h, "neighbor", "member", "current")
	h.setupPeerHTTP(out)
	out.Proxy.Transport = registrationTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("forwarded back toward the incoming neighbor")
		return nil, nil
	})
	h.mesh.links["neighbor"] = out
	h.mesh.view.Store(&meshView{self: "member", hubs: map[string]*viewHub{"primary": {next: "neighbor", reachable: true}}})
	h.mesh.group.Center = "primary"
	old := historyLink(h, "neighbor", "neighbor", "current")
	for _, upgrade := range []bool{false, true} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/example", nil)
		if upgrade {
			r.Header.Set("Upgrade", "websocket")
			r.Header.Set("Connection", "upgrade")
		}
		r = r.WithContext(context.WithValue(r.Context(), incomingPeerKey{}, old))
		w := httptest.NewRecorder()
		if !h.meshForwardTo(w, r, "primary") || w.Code != http.StatusLoopDetected {
			t.Fatalf("loop status %d, upgrade %v", w.Code, upgrade)
		}
	}
	if _, err := h.meshRelay(t.Context(), old, meshRelayReq{To: "primary", TTL: meshTTL}); !errors.Is(err, errHubUnreachable) {
		t.Fatalf("RPC back edge: %v", err)
	}
	for _, ttl := range []string{"0", "9", "999999999999999999999"} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/example", nil)
		compat.SetHeader(r.Header, hdrPeerTTL, ttl)
		w := httptest.NewRecorder()
		h.servePeerHTTP(w, r)
		meshEqual(t, "invalid hop status", w.Code, http.StatusLoopDetected)
	}
}

// R02: the peer's request owns the real TLS handshake even after net/http
// detaches its dial context. The quiet listener observes EOF on cancellation.
func TestPeerTLSRequestClosesPendingHandshake(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	meshNoError(t, err)
	defer ln.Close()
	hello := make(chan struct{})
	closed := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			closed <- err
			return
		}
		defer c.Close()
		var first [1]byte
		if _, err = io.ReadFull(c, first[:]); err != nil {
			closed <- err
			return
		}
		close(hello)
		_, err = io.Copy(io.Discard, c)
		closed <- err
	}()
	h := historyHub("self", newMeshStore())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+ln.Addr().String(), nil)
	meshNoError(t, err)
	client := h.peerClient("example")
	defer client.CloseIdleConnections()
	request := make(chan error, 1)
	go func() {
		resp, err := client.Do(req)
		if resp != nil {
			resp.Body.Close()
		}
		request <- err
	}()
	select {
	case <-hello:
	case err := <-closed:
		t.Fatalf("no handshake: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("handshake did not start")
	}
	cancel()
	select {
	case err := <-closed:
		meshNoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("TLS socket survived request cancellation")
	}
	if err := <-request; !errors.Is(err, context.Canceled) {
		t.Fatalf("request returned %v", err)
	}
}

type historyHandoverStore struct {
	*meshStore
	attempts int
}

func (s *historyHandoverStore) AppTokens(context.Context) ([]db.ExportedToken, error) {
	s.attempts++
	return nil, errors.New("offline")
}

func TestMeshWorkersStopWithTheirGeneration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &historyHandoverStore{meshStore: newMeshStore()}
		h := historyHub("a", s)
		h.mesh.ctx = t.Context()
		h.mesh.group.Center = "other"
		h.mesh.view.Store(&meshView{self: "a", hubs: map[string]*viewHub{"other": {reachable: true, next: "other"}}})
		h.handOverCredentials()
		synctest.Wait()
		if s.attempts != 1 || h.mesh.handoverRetry == nil {
			t.Fatal("failed handover did not schedule one retry")
		}
		h.stopPeerLinks()
		synctest.Sleep(2 * credsHandoverRetryEvery)
		if s.attempts != 1 || h.mesh.handoverRetry != nil {
			t.Fatal("handover retried after shutdown")
		}
		h = historyHub("a", newMeshStore())
		h.mesh.ctx = t.Context()
		winner := historyLink(h, "other", "a", "current")
		h.mesh.links["other"] = winner
		h.startPairedDialer(h.mesh.peers["other"])
		old := h.mesh.dialers["other"]
		first := h.mesh.peers["other"]
		h.mesh.mu.Lock()
		p := h.mesh.peers["other"]
		p.CredentialID = "replacement"
		h.mesh.peers["other"] = p
		h.mesh.mu.Unlock()
		h.startPairedDialer(h.mesh.peers["other"])
		current := h.mesh.dialers["other"]
		h.startPairedDialer(first) // an earlier committed readback arrived late
		<-old.Done
		if current == old || h.mesh.dialers["other"] != current {
			t.Fatal("old dialer removed its successor")
		}
		h.mesh.mu.Lock()
		delete(h.mesh.peers, "other")
		h.mesh.mu.Unlock()
		winner.Cancel(nil)
		<-current.Done
		meshEqual(t, "dialer slots after exit", len(h.mesh.dialers), 0)
	})
}

func TestPeerFallbackRespondsAcrossPrimaryChange(t *testing.T) {
	for _, path := range []string{"/api/v1/extensions", "/api/v1/extensions/voice/info"} {
		t.Run(path, func(t *testing.T) {
			h := historyMember(historyHub("primary", newMeshStore()))
			l := h.mesh.links["primary"]
			entered, release := make(chan struct{}), make(chan struct{})
			l.RPC, _ = testRPCPair(t, nil, func(context.Context, string, json.RawMessage) (any, error) {
				close(entered)
				<-release
				return nil, errors.New("stream ended")
			}, nil)
			defer close(release)
			l.Mux = streams.New(l.RPC.Notify)
			w := httptest.NewRecorder()
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				r := httptest.NewRequest(http.MethodGet, path, nil)
				h.memberForward(http.NotFoundHandler()).ServeHTTP(w, r)
			}()
			receiveWithin(t, entered, time.Second, "forward to primary")
			h.dropProxiedApps()
			receiveWithin(t, ended, time.Second, "fallback for connected client")
			requireThat(t, w.Code >= 400 && json.Valid(w.Body.Bytes()), "fallback returned %d %q", w.Code, w.Body)
		})
	}
}

func TestPeerRaceKeepsPriorCancellationCause(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	cause := errors.New("mesh stopped")
	cancel(cause)
	_, _, err := raceEndpoints(ctx, []string{"https://peer.example.test"}, func(context.Context, string) (int, error) {
		t.Fatal("started an already-cancelled dial")
		return 0, nil
	}, func(int) {})
	requireErrorIs(t, err, cause)
}
