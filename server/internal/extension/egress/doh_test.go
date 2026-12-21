package egress

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func dohJSONResponse(w http.ResponseWriter, r *http.Request, a, aaaa []string) {
	w.Header().Set("Content-Type", "application/dns-json")
	typ := r.URL.Query().Get("type")
	type ans struct {
		Type int    `json:"type"`
		Data string `json:"data"`
	}
	var answers []ans
	if typ == "1" {
		for _, ip := range a {
			answers = append(answers, ans{Type: 1, Data: ip})
		}
	}
	if typ == "28" {
		for _, ip := range aaaa {
			answers = append(answers, ans{Type: 28, Data: ip})
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"Status": 0, "Answer": answers})
}

func TestDoHThroughUpstreamProxyForConfiguredAndManifest(t *testing.T) {
	for _, tc := range []struct {
		name string
		dial func(p *Proxy, ctx context.Context) (net.Conn, error)
	}{
		{"configured", func(p *Proxy, ctx context.Context) (net.Conn, error) {
			return p.dialConfigured(ctx, "api.example.com", "443")
		}},
		{"manifest", func(p *Proxy, ctx context.Context) (net.Conn, error) {
			return p.dialOut(ctx, "api.example.com", "443", Rule{Hosts: []string{"api.example.com"}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var (
				mu             sync.Mutex
				connectTargets []string
				dohHits        atomic.Int32
				localHits      atomic.Int32
			)
			upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodConnect {
					mu.Lock()
					connectTargets = append(connectTargets, r.RequestURI)
					mu.Unlock()
					c, s := net.Pipe()
					go func() {
						defer s.Close()
						_, _ = io.Copy(io.Discard, s)
					}()
					hj, ok := w.(http.Hijacker)
					if !ok {
						http.Error(w, "no hijack", http.StatusInternalServerError)
						return
					}
					near, _, err := hj.Hijack()
					if err != nil {
						c.Close()
						return
					}
					_, _ = near.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
					go func() {
						defer near.Close()
						defer c.Close()
						_, _ = io.Copy(c, near)
					}()
					return
				}
				if r.URL.Host == "doh.example.test" && r.URL.Path == "/resolve" {
					dohHits.Add(1)
					dohJSONResponse(w, r, []string{"203.0.113.42"}, nil)
					return
				}
				t.Errorf("unexpected upstream request: %s %s", r.Method, r.URL.String())
				http.Error(w, "unexpected", http.StatusBadRequest)
			}))
			t.Cleanup(upSrv.Close)
			up, err := url.Parse(upSrv.URL)
			if err != nil {
				t.Fatal(err)
			}

			p := &Proxy{
				Upstream: func(*url.URL) (*url.URL, error) { return up, nil },
				DoH:      func() string { return "http://doh.example.test/resolve" },
				Resolve: func(context.Context, string) ([]net.IP, error) {
					localHits.Add(1)
					return []net.IP{net.ParseIP("198.51.100.1")}, nil
				},
			}
			c, err := tc.dial(p, context.Background())
			if err != nil {
				t.Fatalf("dial failed: %v", err)
			}
			_ = c.Close()

			if got := localHits.Load(); got != 0 {
				t.Fatalf("expected 0 local DNS lookups, got %d", got)
			}
			if got := dohHits.Load(); got != 2 { // A + AAAA
				t.Fatalf("expected 2 DoH queries (A+AAAA), got %d", got)
			}
			mu.Lock()
			gotTargets := append([]string(nil), connectTargets...)
			mu.Unlock()
			if len(gotTargets) != 1 || gotTargets[0] != "203.0.113.42:443" {
				t.Fatalf("expected upstream CONNECT to checked DoH IP 203.0.113.42:443, got %v", gotTargets)
			}

			// Second call should reuse the DoH cache (still 2 DoH hits).
			c2, err := tc.dial(p, context.Background())
			if err != nil {
				t.Fatalf("second dial failed: %v", err)
			}
			_ = c2.Close()
			if got := dohHits.Load(); got != 2 {
				t.Fatalf("expected cached DoH answer (2 hits), got %d", got)
			}
		})
	}
}

func TestDoHRefusesLoopbackAndMetadataIPs(t *testing.T) {
	for _, badIP := range []string{"127.0.0.1", "100.100.100.200"} {
		t.Run(badIP, func(t *testing.T) {
			upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodConnect {
					t.Errorf("upstream CONNECT should never be dialed for refused IP %s", r.RequestURI)
					http.Error(w, "refused", http.StatusForbidden)
					return
				}
				dohJSONResponse(w, r, []string{badIP}, nil)
			}))
			t.Cleanup(upSrv.Close)
			up, _ := url.Parse(upSrv.URL)
			p := &Proxy{
				HubAddr:  "127.0.0.1:18660",
				Upstream: func(*url.URL) (*url.URL, error) { return up, nil },
				DoH:      func() string { return "http://doh.example.test/resolve" },
			}
			if _, err := p.dialConfigured(context.Background(), "evil.example.com", "443"); err == nil {
				t.Fatalf("expected dialConfigured to refuse %s", badIP)
			}
			if _, err := p.dialOut(context.Background(), "evil.example.com", "443", Rule{Hosts: []string{"evil.example.com"}}); err == nil {
				t.Fatalf("expected dialOut to refuse %s", badIP)
			}
		})
	}
}

func TestDoHSkipsRecursionForOwnHost(t *testing.T) {
	var localHits atomic.Int32
	up, _ := url.Parse("http://127.0.0.1:1")
	p := &Proxy{
		Upstream: func(*url.URL) (*url.URL, error) { return up, nil },
		DoH:      func() string { return "https://doh.example.test/resolve" },
		Resolve: func(context.Context, string) ([]net.IP, error) {
			localHits.Add(1)
			return []net.IP{net.ParseIP("203.0.113.10")}, nil
		},
	}
	ips, err := p.resolveForRoute(context.Background(), "doh.example.test", up)
	if err != nil {
		t.Fatal(err)
	}
	if localHits.Load() != 1 || len(ips) != 1 || ips[0].String() != "203.0.113.10" {
		t.Fatalf("expected fallback to local Resolve, got hits=%d ips=%v", localHits.Load(), ips)
	}
}

func TestDoHFailsClosedWithoutCallingLocalResolver(t *testing.T) {
	var localHits atomic.Int32
	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusBadGateway)
	}))
	t.Cleanup(upSrv.Close)
	up, _ := url.Parse(upSrv.URL)
	p := &Proxy{
		Upstream: func(*url.URL) (*url.URL, error) { return up, nil },
		DoH:      func() string { return "http://doh.example.test/resolve" },
		Resolve: func(context.Context, string) ([]net.IP, error) {
			localHits.Add(1)
			return nil, errors.New("local resolver should not be called")
		},
	}
	_, err := p.dialConfigured(context.Background(), "api.example.com", "443")
	if err == nil || !strings.Contains(err.Error(), "DNS-over-HTTPS") {
		t.Fatalf("expected DoH error, got %v", err)
	}
	if localHits.Load() != 0 {
		t.Fatalf("expected 0 local DNS calls when DoH fails, got %d", localHits.Load())
	}
}
