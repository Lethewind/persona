package sourceproxy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modelhttp"
)

func TestResolveProxyEnvHostFallbackCIDRAndIPv6(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://host-proxy.example:8443")
	t.Setenv("HTTP_PROXY", "http://host-http.example:8080")
	t.Setenv("NO_PROXY", "10.0.0.0/8,fd00::/8,::1,.corp.local")
	t.Setenv("no_proxy", "")

	// Overlay map only overrides NO_PROXY; HTTPS_PROXY/HTTP_PROXY must fall back to host env.
	resolved := resolveProxyEnv(map[string]string{
		"NO_PROXY": "extra.local",
	})
	fn := resolved.proxyFunc()

	mustProxy := func(rawURL, want string) {
		t.Helper()
		u, err := url.Parse(rawURL)
		if err != nil {
			t.Fatal(err)
		}
		got, err := fn(&http.Request{URL: u})
		if err != nil {
			t.Fatalf("proxyFunc(%s) err = %v", rawURL, err)
		}
		gotStr := ""
		if got != nil {
			gotStr = got.String()
		}
		if gotStr != want {
			t.Fatalf("proxyFunc(%s) = %q, want %q", rawURL, gotStr, want)
		}
	}

	mustProxy("https://gw.example.com/v1", "http://host-proxy.example:8443")
	mustProxy("http://gw.example.com/v1", "http://host-http.example:8080")
	mustProxy("https://10.12.34.56/v1", "")    // IPv4 CIDR bypass
	mustProxy("https://[fd12::1]/v1", "")      // IPv6 CIDR bypass
	mustProxy("http://[::1]:9000/v1", "")      // IPv6 loopback bypass
	mustProxy("https://api.corp.local/v1", "") // Host NO_PROXY domain suffix
	mustProxy("https://extra.local/v1", "")    // Overlay NO_PROXY domain
}

func TestProxyLRUCapacityAndIdleTTLEviction(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")

	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	p, err := newWithOptions(proxyOptions{
		maxLeases: 2,
		leaseTTL:  10 * time.Minute,
		now:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	defer http.DefaultClient.CloseIdleConnections() // first: a spare connection it never used holds Close up for its whole timeout

	urlA, _, ok := p.Acquire("https://gw.example.com/v1", modelhttp.Source{Role: "task_agent", Todo: "todo_a"})
	if !ok {
		t.Fatal("Acquire A failed")
	}
	urlB, _, ok := p.Acquire("https://gw.example.com/v1", modelhttp.Source{Role: "task_agent", Todo: "todo_b"})
	if !ok {
		t.Fatal("Acquire B failed")
	}
	// Touch A so B becomes the LRU entry.
	urlA2, _, ok := p.Acquire("https://gw.example.com/v1", modelhttp.Source{Role: "task_agent", Todo: "todo_a"})
	if !ok || urlA2 != urlA {
		t.Fatal("Acquire A reuse failed")
	}
	// Adding C evicts B (capacity = 2), keeping A and C.
	urlC, _, ok := p.Acquire("https://gw.example.com/v1", modelhttp.Source{Role: "task_agent", Todo: "todo_c"})
	if !ok {
		t.Fatal("Acquire C failed")
	}
	if p.LeaseCount() != 2 {
		t.Fatalf("LeaseCount = %d, want 2", p.LeaseCount())
	}

	// B was evicted -> 404.
	respB, err := http.Get(urlB + "/v1")
	if err != nil {
		t.Fatal(err)
	}
	_ = respB.Body.Close()
	if respB.StatusCode != http.StatusNotFound {
		t.Fatalf("evicted lease B status = %d, want 404", respB.StatusCode)
	}

	// Advance clock past TTL -> A and C expire on next access.
	now = now.Add(11 * time.Minute)
	respC, err := http.Get(urlC + "/v1")
	if err != nil {
		t.Fatal(err)
	}
	_ = respC.Body.Close()
	if respC.StatusCode != http.StatusNotFound {
		t.Fatalf("expired lease C status = %d, want 404", respC.StatusCode)
	}
	if _, _, ok := p.Acquire("https://gw.example.com/v1", modelhttp.Source{Role: "task_agent", Todo: "todo_d"}); !ok {
		t.Fatal("Acquire D after TTL sweep failed")
	}
	if p.LeaseCount() != 1 {
		t.Fatalf("LeaseCount after TTL sweep = %d, want 1", p.LeaseCount())
	}
}

func TestRunChildDegradesCleanlyOnBindError(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")
	code, handled, err := runChildWith(
		context.Background(),
		"/nonexistent",
		[]string{"/nonexistent"},
		[]string{"GOOGLE_GEMINI_BASE_URL=https://gw.example.com/v1"},
		modelhttp.Source{Role: "task_agent", Todo: "todo_1"},
		func() (*Proxy, error) { return nil, errors.New("bind failed") },
	)
	if code != 0 || handled || err != nil {
		t.Fatalf("runChildWith(bind err) = (%d, %v, %v), want (0, false, nil)", code, handled, err)
	}
}

func TestRebindSessionRejectsInvalidSessionIDWithoutUnbinding(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")

	p, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()

	_, scope, ok := p.Acquire("https://gw.example.com/v1", modelhttp.Source{
		Role:    "task_agent",
		Session: "sess_valid_1",
	})
	if !ok {
		t.Fatal("Acquire failed")
	}

	if p.RebindSession(scope, "bad session/id") {
		t.Fatal("RebindSession accepted invalid session ID containing space/slash")
	}

	p.mu.Lock()
	l := p.byScope[scope]
	gotSession := ""
	if l != nil {
		gotSession = l.source.Load().Session
	}
	p.mu.Unlock()
	if gotSession != "sess_valid_1" {
		t.Fatalf("lease session after rejected RebindSession = %q, want %q", gotSession, "sess_valid_1")
	}

	p.ReleaseSession("sess_valid_1")
	if p.LeaseCount() != 0 {
		t.Fatalf("LeaseCount after ReleaseSession = %d, want 0", p.LeaseCount())
	}
}

func TestTransportCacheReapsIdleTransportsAtCap(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")

	p, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()

	for i := 0; i < maxCachedTransports; i++ {
		_, scope, ok := p.AcquireWithProxyEnv(
			"https://gw.example.com/v1",
			modelhttp.Source{Role: "task_agent", Todo: fmt.Sprintf("t_%d", i)},
			map[string]string{"HTTPS_PROXY": fmt.Sprintf("http://proxy-%d.example:8080", i)},
		)
		if !ok {
			t.Fatalf("Acquire %d failed", i)
		}
		p.ReleaseScope(scope)
	}
	// All 64 cached transports are now unreferenced (idle). Acquiring a 65th distinct proxy
	// config must reap idle unreferenced transports rather than growing above maxCachedTransports.
	_, scope, ok := p.AcquireWithProxyEnv(
		"https://gw.example.com/v1",
		modelhttp.Source{Role: "task_agent", Todo: "t_next"},
		map[string]string{"HTTPS_PROXY": "http://proxy-next.example:8080"},
	)
	if !ok {
		t.Fatal("Acquire 65th proxy failed")
	}
	defer p.ReleaseScope(scope)
	if got := p.TransportCount(); got > maxCachedTransports {
		t.Fatalf("TransportCount = %d, exceeds maxCachedTransports=%d despite idle transports", got, maxCachedTransports)
	}
}

func TestProxyPreservesEscapedUpstreamBasePath(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "127.0.0.1")

	var gotPaths []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPaths = append(gotPaths, r.URL.EscapedPath())
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	p, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	defer http.DefaultClient.CloseIdleConnections() // first: a spare connection it never used holds Close up for its whole timeout

	proxyURL, _, ok := p.Acquire(upstream.URL+"/tenant%2Fprod/v1", modelhttp.Source{Role: "task_agent"})
	if !ok {
		t.Fatal("Acquire failed")
	}
	for _, suffix := range []string{"/models", "/models/a%20b"} {
		resp, err := http.Get(proxyURL + suffix)
		if err != nil {
			t.Fatalf("GET %s: %v", suffix, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", suffix, resp.StatusCode)
		}
	}
	want := []string{"/tenant%2Fprod/v1/models", "/tenant%2Fprod/v1/models/a%20b"}
	if len(gotPaths) != len(want) || gotPaths[0] != want[0] || gotPaths[1] != want[1] {
		t.Fatalf("upstream EscapedPaths = %v, want %v", gotPaths, want)
	}
}

func TestProxyPreservesEscapedBasePathTrailingEncodedSlash(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "127.0.0.1")

	var gotPaths []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPaths = append(gotPaths, r.URL.EscapedPath())
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	p, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	defer http.DefaultClient.CloseIdleConnections() // first: a spare connection it never used holds Close up for its whole timeout

	for _, tc := range []struct {
		base   string
		suffix string
		want   string
	}{
		{base: "/tenant%2F", suffix: "", want: "/tenant%2F"},
		{base: "/tenant%2F", suffix: "/models", want: "/tenant%2F/models"},
		{base: "/tenant%2F", suffix: "/models/a%20b", want: "/tenant%2F/models/a%20b"},
		{base: "/tenant%2F", suffix: "/models/a%2Bb", want: "/tenant%2F/models/a%2Bb"},
		{base: "/tenant%2F/", suffix: "/models", want: "/tenant%2F/models"},
	} {
		gotPaths = nil
		proxyURL, scope, ok := p.Acquire(upstream.URL+tc.base, modelhttp.Source{Role: "task_agent"})
		if !ok {
			t.Fatalf("Acquire(%q) failed", tc.base)
		}
		resp, err := http.Get(proxyURL + tc.suffix)
		if err != nil {
			p.ReleaseScope(scope)
			t.Fatalf("GET %s%s: %v", tc.base, tc.suffix, err)
		}
		_ = resp.Body.Close()
		p.ReleaseScope(scope)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s%s status = %d, want 200", tc.base, tc.suffix, resp.StatusCode)
		}
		if len(gotPaths) != 1 || gotPaths[0] != tc.want {
			t.Fatalf("base=%q suffix=%q: upstream EscapedPath = %v, want [%q]", tc.base, tc.suffix, gotPaths, tc.want)
		}
	}
}

func TestTransportCacheEvictionDeletesZeroRefBookkeeping(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")

	p, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()

	p.mu.Lock()
	for i := 0; i < maxCachedTransports; i++ {
		key := fmt.Sprintf("stale-proxy-%d", i)
		p.transports[key] = &http.Transport{}
		p.transportRefs[key] = 0
	}
	_, evicted := p.roundTripperLocked("fresh-proxy", resolvedProxy{})
	refsLeft := len(p.transportRefs)
	transportsLeft := len(p.transports)
	p.mu.Unlock()
	closeIdleTransports(evicted)

	if len(evicted) == 0 {
		t.Fatal("expected at least one idle transport to be evicted at capacity")
	}
	if transportsLeft > maxCachedTransports {
		t.Fatalf("len(transports) = %d, exceeds maxCachedTransports=%d", transportsLeft, maxCachedTransports)
	}
	if refsLeft > maxCachedTransports-len(evicted) {
		t.Fatalf("len(transportRefs) = %d after evicting %d idle transport(s), want <= %d", refsLeft, len(evicted), maxCachedTransports-len(evicted))
	}
}
