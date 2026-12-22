//go:build !hub_shard || hub_push

package hub

import (
	"context"
	"crypto/tls"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/relayproto"
)

// The hub's relay client keeps one connection to the relay across pushes (#4800). On http.DefaultTransport an idle
// connection closed after 90 s, so most pushes paid a new TCP + TLS handshake (0.2-0.3 s through the relay's proxy).

// TestRelayPushesKeepOneConnection: pushes seconds, minutes and tens of minutes apart all go over the one TLS
// connection the first push opened. synctest's clock moves the gaps, so the transport's own idle timer and HTTP/2
// pings run as they would; before #4800 the push after 2 minutes opened a second connection.
func TestRelayPushesKeepOneConnection(t *testing.T) {
	cert, roots := testCert(t)
	synctest.Test(t, func(t *testing.T) {
		ln := newPipeListener()
		var opened, h2 atomic.Int32
		srv := &http.Server{
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.ProtoMajor == 2 {
					h2.Add(1)
				}
				okRelay(w, r)
			}),
			TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}},
			ConnState: func(_ net.Conn, s http.ConnState) {
				if s == http.StateNew {
					opened.Add(1)
				}
			},
		}
		go func() { _ = srv.ServeTLS(ln, "", "") }()
		p := newPusher(t.TempDir(), nil, t.Logf)
		tr := redirect(p.relay, ln.dial, roots)
		t.Cleanup(func() {
			tr.CloseIdleConnections()
			_ = srv.Close()
		})
		d := Device{Name: "phone", RelayURL: "https://relay.example.com", RelayGrant: "grant"}
		gaps := []time.Duration{0, 5 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute}
		for i, gap := range gaps {
			synctest.Sleep(gap)
			if _, status, err := p.postRelayOnce(d, relayproto.PushRequest{Type: "alert", Sealed: "x"}); err != nil || status != 200 {
				t.Fatalf("push %d after %v: %d %v", i+1, gap, status, err)
			}
			if n := opened.Load(); n != 1 {
				t.Fatalf("push %d after %v: %d connections opened so far, want 1", i+1, gap, n)
			}
		}
		if n := h2.Load(); n != int32(len(gaps)) {
			t.Fatalf("%d of %d pushes over HTTP/2", n, len(gaps))
		}
	})
}

// handshakeDelay stands in for the network round trips of a new TCP + TLS connection to the relay: curl measured
// 214-383 ms on a new connection and 43-81 ms on a reused one.
const handshakeDelay = 150 * time.Millisecond

// idleFor applies to tr what its own idle timer does over a quiet gap: connections idle longer than
// IdleConnTimeout are closed (TestRelayPushesKeepOneConnection runs the real timer on a fake clock; a benchmark
// cannot wait minutes).
func idleFor(tr *http.Transport, gap time.Duration) {
	if tr.IdleConnTimeout > 0 && tr.IdleConnTimeout < gap {
		tr.CloseIdleConnections()
	}
}

// BenchmarkRelayPush: one push through the hub's relay client to a loopback TLS relay whose handshake takes
// handshakeDelay longer, sent right after the previous push or after 2 minutes without one.
func BenchmarkRelayPush(b *testing.B) {
	cert, roots := testCert(b)
	ts := httptest.NewUnstartedServer(okRelay)
	ts.EnableHTTP2 = true
	ts.Config.ErrorLog = log.New(io.Discard, "", 0) // a stray local client's failed handshake would break a result line
	ts.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
		time.Sleep(handshakeDelay) // sleep-ok: simulated network latency of a new connection
		return nil, nil
	}}
	ts.StartTLS()
	defer ts.Close()
	addr := ts.Listener.Addr().String()
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	for _, gap := range []time.Duration{0, 2 * time.Minute} {
		name := "back-to-back"
		if gap > 0 {
			name = "after-" + gap.String() + "-idle"
		}
		b.Run(name, func(b *testing.B) {
			p := newPusher(b.TempDir(), nil, func(string, ...any) {})
			tr := redirect(p.relay, dial, roots)
			defer tr.CloseIdleConnections()
			d := Device{Name: "phone", RelayURL: "https://relay.example.com", RelayGrant: "grant"}
			req := relayproto.PushRequest{Type: "alert", Sealed: "x"}
			if _, _, err := p.postRelayOnce(d, req); err != nil { // the first connection is not what is measured
				b.Fatal(err)
			}
			for b.Loop() {
				b.StopTimer()
				idleFor(tr, gap)
				b.StartTimer()
				if _, status, err := p.postRelayOnce(d, req); err != nil || status != 200 {
					b.Fatalf("push: %d %v", status, err)
				}
			}
		})
	}
}
