package egress

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type trackedConn struct {
	net.Conn
	once   sync.Once
	closed chan struct{}
	onEnd  func()
}

func (c *trackedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() {
		if c.onEnd != nil {
			c.onEnd()
		}
		close(c.closed)
	})
	return err
}

func TestDoHClosesIdleTransportConnectionsAfterLookup(t *testing.T) {
	cases := []struct {
		name    string
		wantErr bool
		bodyFor func(qtype string) string
	}{
		{
			name: "success",
			bodyFor: func(qtype string) string {
				if qtype == "1" {
					return `{"Status":0,"Answer":[{"type":1,"data":"203.0.113.42"}]}`
				}
				return `{"Status":0,"Answer":[]}`
			},
		},
		{
			name:    "dns_error_response",
			wantErr: true,
			bodyFor: func(string) string {
				return `{"Status":3,"Answer":[]}`
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body := tc.bodyFor(r.URL.Query().Get("type"))
				w.Header().Set("Content-Type", "application/dns-json")
				w.Header().Set("Content-Length", strconv.Itoa(len(body)))
				_, _ = w.Write([]byte(body))
			}))
			t.Cleanup(upSrv.Close)

			up, err := url.Parse(upSrv.URL)
			if err != nil {
				t.Fatal(err)
			}

			var (
				mu     sync.Mutex
				conns  []*trackedConn
				active atomic.Int32
			)
			p := &Proxy{
				Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
					var d net.Dialer
					raw, err := d.DialContext(ctx, network, addr)
					if err != nil {
						return nil, err
					}
					active.Add(1)
					tcConn := &trackedConn{
						Conn:   raw,
						closed: make(chan struct{}),
						onEnd:  func() { active.Add(-1) },
					}
					mu.Lock()
					conns = append(conns, tcConn)
					mu.Unlock()
					return tcConn, nil
				},
			}

			ips, err := p.resolveViaDoH(context.Background(), "api.example.com", "http://doh.example.test/resolve", up)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected DoH error, got ips=%v", ips)
				}
			} else {
				if err != nil {
					t.Fatalf("resolveViaDoH failed: %v", err)
				}
				if len(ips) != 1 || ips[0].String() != "203.0.113.42" {
					t.Fatalf("unexpected resolved IPs: %v", ips)
				}
			}

			mu.Lock()
			dialed := append([]*trackedConn(nil), conns...)
			mu.Unlock()
			if len(dialed) != 1 {
				t.Fatalf("expected A and AAAA queries to reuse 1 keep-alive connection, got %d dials", len(dialed))
			}

			// The per-lookup transport is unreachable once resolveViaDoH returns; its idle
			// connection must be closed promptly instead of leaking a socket FD and goroutines.
			timer := time.NewTimer(250 * time.Millisecond)
			defer timer.Stop()
			for _, tcConn := range dialed {
				select {
				case <-tcConn.closed:
				case <-timer.C:
					t.Fatalf("DoH transport leaked %d open idle connection(s) after resolveViaDoH returned", active.Load())
				}
			}
			if got := active.Load(); got != 0 {
				t.Fatalf("expected 0 active DoH transport connections after lookup, got %d", got)
			}
		})
	}
}
