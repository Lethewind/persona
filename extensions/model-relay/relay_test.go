package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// testUpstream records what the relay actually sent upstream.
type testUpstream struct {
	mu      sync.Mutex
	hits    int
	paths   []string
	headers []http.Header
	bodies  [][]byte
	handler http.HandlerFunc
}

func newTestUpstream(t *testing.T, fn func(w http.ResponseWriter, r *http.Request, rec *testUpstream)) (*testUpstream, *httptest.Server) {
	t.Helper()
	u := &testUpstream{}
	u.handler = func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.hits++
		u.paths = append(u.paths, r.URL.Path)
		u.headers = append(u.headers, r.Header.Clone())
		u.bodies = append(u.bodies, body)
		u.mu.Unlock()
		fn(w, r, u)
	}
	srv := httptest.NewServer(http.HandlerFunc(u.handler))
	t.Cleanup(srv.Close)
	return u, srv
}

func (u *testUpstream) snapshot() (int, []string, []http.Header, [][]byte) {
	u.mu.Lock()
	defer u.mu.Unlock()
	paths := append([]string(nil), u.paths...)
	headers := append([]http.Header(nil), u.headers...)
	bodies := append([][]byte(nil), u.bodies...)
	return u.hits, paths, headers, bodies
}

// newTestRelay builds a relay pointed at the synthetic upstream.
func newTestRelay(t *testing.T, cfg Config, key string, upstreamURL string) (*relay, *counters) {
	t.Helper()
	if cfg.UpstreamBaseURL == "" {
		cfg.UpstreamBaseURL = upstreamURL
	}
	snap := buildSnapshot(cfg, key)
	if !snap.ready {
		t.Fatalf("snapshot not ready: %s", snap.reason)
	}
	counts := &counters{}
	rl := newRelay(func() *snapshot { return snap }, counts, "https://hub.example")
	// Direct transport wrapped in the production filtering RoundTripper so
	// ambient proxy variables cannot intercept 127.0.0.1 while both header
	// boundaries stay under test.
	rl.upstreamTransport = &upstreamRoundTripper{snap: snap, base: &http.Transport{}}
	return rl, counts
}

func testRequest(method, target, body string, headers map[string]string) *http.Request {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, reader)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req
}

func fullHeaders() map[string]string {
	return map[string]string{
		HeaderRole:   "full",
		HeaderDevice: "device-1",
	}
}

func serveRecorder(rl *relay, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	rl.ServeHTTP(rec, req)
	return rec
}

const anthropicBody = `{"model":"test-model","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`

func TestMessagesStreamingSSE(t *testing.T) {
	var releaseSecond atomic.Bool
	releaseSecond.Store(false)
	up, srv := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request, _ *testUpstream) {
		if r.URL.Path != "/v1/messages" {
			t.Errorf("upstream path = %q, want /v1/messages", r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\"}\n\n")
		fl.Flush()
		deadline := time.Now().Add(5 * time.Second)
		for !releaseSecond.Load() && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		fl.Flush()
	})
	rl, _ := newTestRelay(t, Config{AuthMode: "x-api-key", AllowedDevices: "device-1"}, "sk-upstream-secret", srv.URL)

	ts := httptest.NewServer(rl)
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL+extensionPrefix+"/v1/messages", strings.NewReader(anthropicBody))
	req.Header.Set(HeaderRole, "full")
	req.Header.Set(HeaderDevice, "device-1")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", "sk-inbound-should-be-stripped")
	req.Header.Set("Authorization", "Bearer inbound-token")
	req.Header.Set("Cookie", "session=should-not-leak")
	req.Header.Set("Anthropic-Version", "2023-06-01")

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content-type = %q, want text/event-stream", ct)
	}

	// Read the first event before releasing the second: proves chunks are not
	// buffered until the whole upstream response completes.
	buf := make([]byte, 4096)
	var first string
	readDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(readDeadline) {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			first += string(buf[:n])
			if strings.Contains(first, "message_start") {
				break
			}
		}
		if err != nil {
			break
		}
	}
	if !strings.Contains(first, "message_start") {
		t.Fatalf("first SSE chunk did not arrive before upstream release: %q", first)
	}
	releaseSecond.Store(true)

	rest, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	all := first + string(rest)
	if !strings.Contains(all, "message_start") || !strings.Contains(all, "message_stop") {
		t.Fatalf("missing SSE events in stream: %q", all)
	}

	hits, paths, headers, bodies := up.snapshot()
	if hits != 1 {
		t.Fatalf("upstream hits = %d, want 1", hits)
	}
	if paths[0] != "/v1/messages" {
		t.Fatalf("upstream path = %q", paths[0])
	}
	uh := headers[0]
	if got := uh.Get("X-Api-Key"); got != "sk-upstream-secret" {
		t.Fatalf("upstream x-api-key = %q, want sealed key", got)
	}
	if got := uh.Get("Authorization"); got != "" {
		t.Fatalf("upstream Authorization = %q, want stripped", got)
	}
	if got := uh.Get("Cookie"); got != "" {
		t.Fatalf("upstream Cookie leaked: %q", got)
	}
	for _, forbidden := range []string{HeaderRole, HeaderDevice, "X-Forwarded-For", "X-Forwarded-Proto", "X-Persona-Device"} {
		if got := uh.Get(forbidden); got != "" {
			t.Fatalf("upstream header %s = %q, want empty", forbidden, got)
		}
	}
	if got := uh.Get("Anthropic-Version"); got != "2023-06-01" {
		t.Fatalf("safe header Anthropic-Version = %q, want forwarded", got)
	}
	if got := uh.Get("Accept-Encoding"); got != "identity" {
		t.Fatalf("Accept-Encoding = %q, want identity", got)
	}
	if !bytes.Contains(bodies[0], []byte("max_tokens")) {
		t.Fatalf("upstream body not forwarded: %q", bodies[0])
	}
}

func TestBearerModeInjectsBearerAndStripsInbound(t *testing.T) {
	up, srv := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request, _ *testUpstream) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	rl, _ := newTestRelay(t, Config{AuthMode: "bearer"}, "sk-bearer-secret", srv.URL)

	req := testRequest(http.MethodPost, extensionPrefix+"/v1/messages", anthropicBody, map[string]string{
		HeaderRole:      "full",
		"Authorization": "Bearer inbound",
	})
	rec := serveRecorder(rl, req)
	if rec.Code != 200 {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	_, _, headers, _ := up.snapshot()
	if got := headers[0].Get("Authorization"); got != "Bearer sk-bearer-secret" {
		t.Fatalf("Authorization = %q, want Bearer sealed key", got)
	}
	if got := headers[0].Get("X-Api-Key"); got != "" {
		t.Fatalf("x-api-key in bearer mode = %q, want empty", got)
	}
}

func TestCountTokens(t *testing.T) {
	up, srv := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request, _ *testUpstream) {
		if r.URL.Path != "/v1/messages/count_tokens" {
			t.Errorf("path = %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"input_tokens":42}`))
	})
	rl, _ := newTestRelay(t, Config{}, "k", srv.URL)
	req := testRequest(http.MethodPost, pluginPrefix+"/v1/messages/count_tokens", `{"model":"m"}`, fullHeaders())
	rec := serveRecorder(rl, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "42") {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	if hits, _, _, _ := up.snapshot(); hits != 1 {
		t.Fatalf("hits=%d", hits)
	}
}

func TestModelsGetAndBodyRejection(t *testing.T) {
	up, srv := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request, _ *testUpstream) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[]}`))
	})
	rl, counts := newTestRelay(t, Config{}, "k", srv.URL)

	// Clean GET without body.
	req := testRequest(http.MethodGet, "/v1/models", "", fullHeaders())
	rec := serveRecorder(rl, req)
	if rec.Code != 200 {
		t.Fatalf("GET /v1/models code=%d body=%s", rec.Code, rec.Body.String())
	}

	// GET with a body is rejected before upstream.
	bad := testRequest(http.MethodGet, "/v1/models", `{"x":1}`, fullHeaders())
	rec = serveRecorder(rl, bad)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("GET with body code=%d, want 400", rec.Code)
	}

	// A chunked GET with one byte and no Content-Length is a body too.
	chunked := httptest.NewRequest(http.MethodGet, "/v1/models", strings.NewReader("x"))
	chunked.Header.Set(HeaderRole, "full")
	chunked.ContentLength = -1
	rec = serveRecorder(rl, chunked)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("chunked GET with body code=%d, want 400", rec.Code)
	}
	if hits, _, _, _ := up.snapshot(); hits != 1 {
		t.Fatalf("upstream hits=%d, want only the clean GET", hits)
	}
	if _, denied, _ := counts.snapshot(); denied != 2 {
		t.Fatalf("denied counter = %d, want 2 (body-bearing GETs)", denied)
	}
}

func TestBaseURLV1Normalization(t *testing.T) {
	cases := []struct {
		name    string
		base    string
		apiPath string
		want    string
	}{
		{"no v1 suffix", "https://api.example.com", "/v1/messages", "https://api.example.com/v1/messages"},
		{"v1 suffix", "https://api.example.com/v1", "/v1/messages", "https://api.example.com/v1/messages"},
		{"trailing slash", "https://api.example.com/v1/", "/v1/messages", "https://api.example.com/v1/messages"},
		{"base path prefix", "https://gw.example.com/relay/v1", "/v1/models", "https://gw.example.com/relay/v1/models"},
		{"no v1 with base path", "https://gw.example.com/relay", "/v1/messages", "https://gw.example.com/relay/v1/messages"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u, err := url.Parse(tc.base)
			if err != nil {
				t.Fatal(err)
			}
			got := joinUpstreamPath(u, tc.apiPath).String()
			if got != tc.want {
				t.Fatalf("join=%q want %q", got, tc.want)
			}
			if strings.Contains(got, "/v1/v1") {
				t.Fatalf("double /v1 in %q", got)
			}
		})
	}

	// End-to-end: base ending in /v1 must hit the upstream at /v1/messages.
	up, srv := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request, _ *testUpstream) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	rl, _ := newTestRelay(t, Config{UpstreamBaseURL: srv.URL + "/v1"}, "k", srv.URL)
	req := testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders())
	rec := serveRecorder(rl, req)
	if rec.Code != 200 {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	_, paths, _, _ := up.snapshot()
	if paths[0] != "/v1/messages" {
		t.Fatalf("upstream path=%q want /v1/messages", paths[0])
	}
}

func TestOpenAIRoutesSwitch(t *testing.T) {
	up, srv := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request, _ *testUpstream) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	// Disabled by default: 404 and no upstream call.
	rlOff, _ := newTestRelay(t, Config{EnableOpenAIRoutes: false}, "k", srv.URL)
	for _, p := range []string{"/v1/chat/completions", "/v1/responses"} {
		rec := serveRecorder(rlOff, testRequest(http.MethodPost, p, `{}`, fullHeaders()))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("off %s code=%d want 404", p, rec.Code)
		}
	}
	if hits, _, _, _ := up.snapshot(); hits != 0 {
		t.Fatalf("upstream hits=%d with routes off", hits)
	}

	// Enabled: both routes reach upstream.
	rlOn, _ := newTestRelay(t, Config{EnableOpenAIRoutes: true}, "k", srv.URL)
	for _, p := range []string{"/v1/chat/completions", "/v1/responses"} {
		rec := serveRecorder(rlOn, testRequest(http.MethodPost, p, `{}`, fullHeaders()))
		if rec.Code != 200 {
			t.Fatalf("on %s code=%d body=%s", p, rec.Code, rec.Body.String())
		}
	}
	if hits, paths, _, _ := up.snapshot(); hits != 2 {
		t.Fatalf("hits=%d paths=%v want 2", hits, paths)
	}
}

func TestRoleAndDeviceAccessControl(t *testing.T) {
	_, srv := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request, _ *testUpstream) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	t.Run("role must be exactly one full value", func(t *testing.T) {
		rl, _ := newTestRelay(t, Config{}, "k", srv.URL)

		cases := []struct {
			name   string
			values []string // values for X-Persona-Role; nil means absent
		}{
			{"absent", nil},
			{"extension", []string{"extension"}},
			{"answer", []string{"answer"}},
			{"whitespace", []string{" full "}},
			{"duplicate", []string{"full", "full"}},
			{"comma joined", []string{"full, extension"}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				req := testRequest(http.MethodPost, "/v1/messages", anthropicBody, nil)
				for _, v := range tc.values {
					req.Header.Add(HeaderRole, v)
				}
				rec := serveRecorder(rl, req)
				if rec.Code != http.StatusForbidden {
					t.Fatalf("role %v code=%d want 403", tc.values, rec.Code)
				}
			})
		}

		// A single canonical full role passes.
		req := testRequest(http.MethodPost, "/v1/messages", anthropicBody, map[string]string{HeaderRole: "full"})
		if rec := serveRecorder(rl, req); rec.Code != 200 {
			t.Fatalf("canonical full role code=%d", rec.Code)
		}
	})

	t.Run("allowlist allow and deny with zero upstream calls", func(t *testing.T) {
		allowUp, allowSrv := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request, _ *testUpstream) {
			_, _ = w.Write([]byte(`{"ok":true}`))
		})
		rl, counts := newTestRelay(t, Config{AllowedDevices: "device-1,\ndevice-2"}, "k", allowSrv.URL)
		for _, dev := range []string{"device-1", "device-2"} {
			req := testRequest(http.MethodPost, "/v1/messages", anthropicBody, map[string]string{
				HeaderRole: "full", HeaderDevice: dev,
			})
			if rec := serveRecorder(rl, req); rec.Code != 200 {
				t.Fatalf("device %s code=%d", dev, rec.Code)
			}
		}
		for _, dev := range []string{"device-3", "DEVICE-1"} {
			req := testRequest(http.MethodPost, "/v1/messages", anthropicBody, map[string]string{
				HeaderRole: "full", HeaderDevice: dev,
			})
			if rec := serveRecorder(rl, req); rec.Code != 403 {
				t.Fatalf("device %s code=%d want 403", dev, rec.Code)
			}
		}
		if hits, _, _, _ := allowUp.snapshot(); hits != 2 {
			t.Fatalf("upstream hits=%d want 2 (denied calls must not reach upstream)", hits)
		}
		if _, denied, _ := counts.snapshot(); denied != 2 {
			t.Fatalf("denied=%d want 2 (the two disallowed devices)", denied)
		}
	})

	t.Run("master token mapping", func(t *testing.T) {
		rl, _ := newTestRelay(t, Config{AllowedDevices: "master"}, "k", srv.URL)
		// Empty device maps to master and is allowed when master is listed.
		req := testRequest(http.MethodPost, "/v1/messages", anthropicBody, map[string]string{HeaderRole: "full"})
		if rec := serveRecorder(rl, req); rec.Code != 200 {
			t.Fatalf("master-listed empty device code=%d body=%s", rec.Code, rec.Body.String())
		}

		rl2, _ := newTestRelay(t, Config{AllowedDevices: "device-1"}, "k", srv.URL)
		req = testRequest(http.MethodPost, "/v1/messages", anthropicBody, map[string]string{HeaderRole: "full"})
		if rec := serveRecorder(rl2, req); rec.Code != 403 {
			t.Fatalf("master not listed code=%d want 403", rec.Code)
		}
	})

	t.Run("empty allowlist permits all full callers", func(t *testing.T) {
		rl, _ := newTestRelay(t, Config{AllowedDevices: ""}, "k", srv.URL)
		req := testRequest(http.MethodPost, "/v1/messages", anthropicBody, map[string]string{
			HeaderRole: "full", HeaderDevice: "anyone",
		})
		if rec := serveRecorder(rl, req); rec.Code != 200 {
			t.Fatalf("code=%d", rec.Code)
		}
	})
}

func TestUpstreamRedirectRejected(t *testing.T) {
	_, srv := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request, _ *testUpstream) {
		w.Header().Set("Location", "https://evil.example/steal")
		w.Header().Set("Set-Cookie", "a=b; Path=/")
		w.WriteHeader(http.StatusFound)
	})
	rl, counts := newTestRelay(t, Config{}, "k", srv.URL)
	req := testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders())
	rec := serveRecorder(rl, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("redirect code=%d want 502", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "" {
		t.Fatalf("Location passed through: %q", loc)
	}
	if sc := rec.Header().Values("Set-Cookie"); len(sc) != 0 {
		t.Fatalf("Set-Cookie passed through: %v", sc)
	}
	if _, _, ue := counts.snapshot(); ue < 1 {
		t.Fatalf("upstream error counter=%d want >=1", ue)
	}
}

func TestPathAllowlistAndTraversal(t *testing.T) {
	up, srv := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request, _ *testUpstream) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	rl, _ := newTestRelay(t, Config{}, "k", srv.URL)

	notFound := []string{
		"/v1/foo",
		"/v1/messages/extra",
		"/admin",
		"/v1/chat/completions", // OpenAI routes off
		extensionPrefix,        // exact prefix alone is not an API path
	}
	for _, p := range notFound {
		req := testRequest(http.MethodPost, p, `{}`, fullHeaders())
		if rec := serveRecorder(rl, req); rec.Code != http.StatusNotFound {
			t.Fatalf("POST %s code=%d want 404", p, rec.Code)
		}
	}

	bad := []string{
		"/v1/../etc/passwd",
		"/v1/%2e%2e/%2e%2e/etc",
		"/v1/messages%2f..%2fsecret",
		"/v1/messages\\..\\secret",
		"/v1/%2fetc",
	}
	for _, p := range bad {
		req := testRequest(http.MethodPost, p, `{}`, fullHeaders())
		if rec := serveRecorder(rl, req); rec.Code != http.StatusBadRequest {
			t.Fatalf("traversal %s code=%d want 400", p, rec.Code)
		}
	}

	// Wrong method on an allowed path -> 405 with Allow header.
	req := testRequest(http.MethodDelete, "/v1/messages", `{}`, fullHeaders())
	rec := serveRecorder(rl, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE /v1/messages code=%d want 405", rec.Code)
	}
	if allow := rec.Header().Get("Allow"); !strings.Contains(allow, http.MethodPost) {
		t.Fatalf("Allow header=%q", allow)
	}

	if hits, _, _, _ := up.snapshot(); hits != 0 {
		t.Fatalf("upstream hits=%d for rejected paths", hits)
	}
}

func TestUnconfiguredReturns503(t *testing.T) {
	snap := buildSnapshot(Config{UpstreamBaseURL: "", AuthMode: "x-api-key"}, "")
	counts := &counters{}
	rl := newRelay(func() *snapshot { return snap }, counts, "")
	req := testRequest(http.MethodPost, "/v1/messages", anthropicBody, fullHeaders())
	rec := serveRecorder(rl, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code=%d want 503", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["error"] == nil {
		t.Fatalf("error body missing: %s", rec.Body.String())
	}

	// Authentication runs before configuration state: a non-full caller gets
	// 403 even when the relay is not configured, so config state cannot be
	// probed anonymously.
	bad := testRequest(http.MethodPost, "/v1/messages", anthropicBody, map[string]string{HeaderRole: "extension"})
	rec = serveRecorder(rl, bad)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("unconfigured non-full caller code=%d want 403", rec.Code)
	}
}

func TestInvalidUpstreamBaseRejected(t *testing.T) {
	for _, raw := range []string{"ftp://example.com", "not-a-url", "https:///path-only", "https://user:pass@example.com"} {
		snap := buildSnapshot(Config{UpstreamBaseURL: raw}, "k")
		if snap.ready {
			t.Fatalf("base %q accepted but should be invalid", raw)
		}
	}
}

func TestCounterSnapshots(t *testing.T) {
	c := &counters{}
	c.requestsTotal.Add(3)
	c.requestsDenied.Add(1)
	c.requestsUpstreamErr.Add(2)
	total, denied, ue := c.snapshot()
	if total != 3 || denied != 1 || ue != 2 {
		t.Fatalf("counters=%d,%d,%d", total, denied, ue)
	}
}
