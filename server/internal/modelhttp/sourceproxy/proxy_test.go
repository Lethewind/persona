package sourceproxy_test

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/modelhttp/sourceproxy"
)

type rewriteHostTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (rt rewriteHostTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	clone.URL.Scheme = rt.target.Scheme
	clone.URL.Host = rt.target.Host
	return rt.base.RoundTrip(clone)
}

func TestProxyFailClosedAndNonAllowlistZeroIntervention(t *testing.T) {
	p, err := sourceproxy.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()

	// Empty allowlist: fail-closed, zero mutation.
	t.Setenv(modelhttp.SourceHostsEnv, "")
	envMap := map[string]string{
		"GOOGLE_GEMINI_BASE_URL": "https://gw.example.com/v1",
		"GEMINI_API_KEY":         "example-key",
	}
	gotMap, scope, ok := sourceproxy.ApplyMap(p, envMap, modelhttp.Source{Role: "task_agent", Todo: "todo_1"})
	if ok || scope != "" || gotMap["GOOGLE_GEMINI_BASE_URL"] != "https://gw.example.com/v1" {
		t.Fatalf("empty allowlist mutated map: ok=%v scope=%q map=%v", ok, scope, gotMap)
	}

	// Official destination not in allowlist: fail-closed, zero mutation.
	t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")
	officialEnv := []string{"GOOGLE_GEMINI_BASE_URL=https://generativelanguage.googleapis.com", "GEMINI_API_KEY=example-key"}
	gotEnv, scope, ok := sourceproxy.ApplyEnv(p, officialEnv, modelhttp.Source{Role: "task_agent", Todo: "todo_1"})
	if ok || scope != "" || len(gotEnv) != len(officialEnv) || gotEnv[0] != officialEnv[0] {
		t.Fatalf("non-allowlisted env mutated: ok=%v scope=%q env=%v", ok, scope, gotEnv)
	}

	// Empty GOOGLE_GEMINI_BASE_URL (native Google sign-in): untouched.
	nativeMap := map[string]string{"ANTIGRAVITY_CLI_CONFIG_DIR": "/tmp/example"}
	gotNative, scope, ok := sourceproxy.ApplyMap(p, nativeMap, modelhttp.Source{Role: "main"})
	if ok || scope != "" || gotNative["NO_PROXY"] != "" {
		t.Fatalf("native sign-in map mutated: ok=%v scope=%q map=%v", ok, scope, gotNative)
	}
}

func TestProxyInjectsHeadersStreamsSSEAndReusesLease(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")

	var mu sync.Mutex
	var gotPath, gotQuery, gotKey string
	var gotHeaders http.Header
	chunkGate := make(chan struct{})

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotKey = r.Header.Get("x-goog-api-key")
		gotHeaders = r.Header.Clone()
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = fmt.Fprint(w, "data: chunk-1\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		<-chunkGate
		_, _ = fmt.Fprint(w, "data: chunk-2\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer upstream.Close()
	upstreamURL, _ := url.Parse(upstream.URL)

	p, err := sourceproxy.NewWithTransport(rewriteHostTransport{target: upstreamURL, base: http.DefaultTransport})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	defer http.DefaultClient.CloseIdleConnections() // first: a spare connection it never used holds Close up for its whole timeout

	srcA := modelhttp.Source{Role: "task_agent", Todo: "todo_alpha", Routine: "routine_1", Session: "sess_1", Purpose: "custom.run"}
	srcB := modelhttp.Source{Role: "background", Purpose: "launcher.check"}

	baseA1, scopeA1, ok := p.Acquire("https://gw.example.com/prefix", srcA)
	if !ok || !strings.HasPrefix(baseA1, "http://127.0.0.1:") || !strings.Contains(baseA1, "/p/") || !strings.HasPrefix(scopeA1, "src:") {
		t.Fatalf("Acquire(srcA) = (%q, %q, %v)", baseA1, scopeA1, ok)
	}
	baseA2, scopeA2, ok := p.Acquire("https://gw.example.com/prefix", srcA)
	if !ok || baseA2 != baseA1 || scopeA2 != scopeA1 {
		t.Fatalf("expected lease reuse for identical (upstream, source): (%q,%q) vs (%q,%q)", baseA2, scopeA2, baseA1, scopeA1)
	}
	baseB, scopeB, ok := p.Acquire("https://gw.example.com/prefix", srcB)
	if !ok || baseB == baseA1 || scopeB == scopeA1 {
		t.Fatalf("expected distinct lease for distinct source: (%q,%q) vs (%q,%q)", baseB, scopeB, baseA1, scopeA1)
	}

	// Wrong token must fail closed with 404 and never hit upstream.
	proxyOrigin := strings.Split(baseA1, "/p/")[0]
	badResp, err := http.Get(proxyOrigin + "/p/0000000000000000000000000000000000000000/v1beta/models")
	if err != nil {
		t.Fatal(err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusNotFound {
		t.Fatalf("wrong token status = %d, want 404", badResp.StatusCode)
	}

	// Valid SSE request streams chunk-1 BEFORE chunk-2 is released and injects all X-Persona-* headers.
	req, err := http.NewRequest(http.MethodPost, baseA1+"/v1beta/models/gemini-4-neon:streamGenerateContent?alt=sse", strings.NewReader(`{"contents":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("x-goog-api-key", "example-gemini-key")
	req.Header.Set("X-Persona-Role", "spoofed")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()

	reader := bufio.NewReader(resp.Body)
	firstLine, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read first SSE chunk: %v", err)
	}
	if firstLine != "data: chunk-1\n" {
		t.Fatalf("first SSE line = %q, want data: chunk-1\\n", firstLine)
	}
	close(chunkGate)
	rest, _ := io.ReadAll(reader)
	if !strings.Contains(string(rest), "data: chunk-2") {
		t.Fatalf("missing second SSE chunk: %q", string(rest))
	}

	mu.Lock()
	defer mu.Unlock()
	if gotPath != "/prefix/v1beta/models/gemini-4-neon:streamGenerateContent" || gotQuery != "alt=sse" || gotKey != "example-gemini-key" {
		t.Fatalf("upstream request mismatch: path=%q query=%q key=%q", gotPath, gotQuery, gotKey)
	}
	if gotHeaders.Get(modelhttp.RoleHeader) != "task_agent" ||
		gotHeaders.Get(modelhttp.TodoHeader) != "todo_alpha" ||
		gotHeaders.Get(modelhttp.RoutineHeader) != "routine_1" ||
		gotHeaders.Get(modelhttp.SessionHeader) != "sess_1" ||
		gotHeaders.Get(modelhttp.PurposeHeader) != "custom.run" {
		t.Fatalf("upstream attribution headers = %v", gotHeaders)
	}
}

func TestProxyModifyResponseBlocksCrossOriginRedirect(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/cross":
			w.Header().Set("Location", "https://other.example.net/steal")
			w.WriteHeader(http.StatusFound)
		case "/v1/userinfo":
			w.Header().Set("Location", "https://user:pass@gw.example.com/v1/ok")
			w.WriteHeader(http.StatusFound)
		case "/v1/same":
			w.Header().Set("Location", "https://gw.example.com/v1/next")
			w.WriteHeader(http.StatusFound)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer upstream.Close()
	upstreamURL, _ := url.Parse(upstream.URL)

	p, err := sourceproxy.NewWithTransport(rewriteHostTransport{target: upstreamURL, base: http.DefaultTransport})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	defer http.DefaultClient.CloseIdleConnections() // first: a spare connection it never used holds Close up for its whole timeout

	base, _, ok := p.Acquire("https://gw.example.com/v1", modelhttp.Source{Role: "task_agent", Todo: "todo_redir"})
	if !ok {
		t.Fatal("Acquire failed")
	}

	noFollow := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// Cross-origin 302 is blocked by ModifyResponse -> 502 Bad Gateway without Location.
	resp, err := noFollow.Get(base + "/cross")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("cross-origin 302 status = %d, want 502", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "" {
		t.Fatalf("cross-origin 302 leaked Location header %q", loc)
	}

	// Redirect with embedded userinfo is also blocked.
	respUser, err := noFollow.Get(base + "/userinfo")
	if err != nil {
		t.Fatal(err)
	}
	_ = respUser.Body.Close()
	if respUser.StatusCode != http.StatusBadGateway {
		t.Fatalf("userinfo 302 status = %d, want 502", respUser.StatusCode)
	}

	// Same-origin 302 passes cleanly.
	respSame, err := noFollow.Get(base + "/same")
	if err != nil {
		t.Fatal(err)
	}
	_ = respSame.Body.Close()
	if respSame.StatusCode != http.StatusFound || respSame.Header.Get("Location") != "https://gw.example.com/v1/next" {
		t.Fatalf("same-origin 302 = (%d, %q), want (302, https://gw.example.com/v1/next)", respSame.StatusCode, respSame.Header.Get("Location"))
	}
}

func TestProxyRejectsPathTraversalWith400(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")

	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(r.URL.Path))
	}))
	defer upstream.Close()
	upstreamURL, _ := url.Parse(upstream.URL)

	p, err := sourceproxy.NewWithTransport(rewriteHostTransport{target: upstreamURL, base: http.DefaultTransport})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	defer http.DefaultClient.CloseIdleConnections() // first: a spare connection it never used holds Close up for its whole timeout

	base, _, ok := p.Acquire("https://gw.example.com/api/v1", modelhttp.Source{Role: "task_agent", Todo: "todo_trav"})
	if !ok {
		t.Fatal("Acquire failed")
	}
	parsedBase, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	prefix := parsedBase.Path

	badTargets := []string{
		prefix + "/../admin",
		prefix + "/v1beta/../../admin",
		prefix + "/%2e%2e/admin",
		prefix + "/%2E%2e/admin",
		prefix + "/.%2e/admin",
		prefix + "/%2e./admin",
		prefix + "/a%2f..%2fadmin",
		prefix + "/a%5cb",
		prefix + `/a\b`,
	}
	for _, rawTarget := range badTargets {
		conn, err := net.Dial("tcp", p.Addr())
		if err != nil {
			t.Fatalf("dial %s: %v", p.Addr(), err)
		}
		_, err = fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", rawTarget, p.Addr())
		if err != nil {
			_ = conn.Close()
			t.Fatalf("write raw request %q: %v", rawTarget, err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodGet})
		_ = conn.Close()
		if err != nil {
			t.Fatalf("read response for %q: %v", rawTarget, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("raw target %q status = %d, want 400", rawTarget, resp.StatusCode)
		}
	}
	if hits := upstreamHits.Load(); hits != 0 {
		t.Fatalf("traversal requests reached upstream %d times, want 0", hits)
	}

	// Normal subpath still works and stays under /api/v1.
	resp, err := http.Get(base + "/models/gemini:streamGenerateContent")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "/api/v1/models/gemini:streamGenerateContent" {
		t.Fatalf("normal request = (%d, %q)", resp.StatusCode, string(body))
	}
}

func TestProxyConcurrentAcquireServeRebindReleaseClose(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(r.Header.Get(modelhttp.SessionHeader)))
	}))
	defer upstream.Close()
	upstreamURL, _ := url.Parse(upstream.URL)

	p, err := sourceproxy.NewWithTransport(rewriteHostTransport{target: upstreamURL, base: http.DefaultTransport})
	if err != nil {
		t.Fatal(err)
	}

	client := &http.Client{}
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := range 10 {
				sid := fmt.Sprintf("sess_%d_%d", idx, j)
				src := modelhttp.Source{Role: "task_agent", Todo: fmt.Sprintf("todo_%d", idx), Session: sid}
				base, scope, ok := p.Acquire("https://gw.example.com/v1", src)
				if !ok {
					return
				}
				if j%2 == 0 {
					p.RebindSession(scope, sid+"_rebound")
				}
				resp, err := client.Get(base + "/ping")
				if err == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
				}
				if j%3 == 0 {
					p.ReleaseSession(sid + "_rebound")
				}
			}
		}(i)
	}

	// Concurrently close the proxy midway to verify no races or panics.
	doneClose := make(chan struct{})
	go func() {
		defer close(doneClose)
		_ = p.Close()
	}()
	wg.Wait()
	<-doneClose
	if err := p.Close(); err != nil {
		t.Fatalf("second Close returned %v", err)
	}
}

func TestProxyApplyMapPreservesHostNoProxyAndSharesTransport(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")
	t.Setenv("NO_PROXY", "corp.internal,10.0.0.0/8")
	t.Setenv("no_proxy", "extra.internal")

	p, err := sourceproxy.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()

	env := map[string]string{
		"GOOGLE_GEMINI_BASE_URL": "https://gw.example.com/v1",
		"GEMINI_API_KEY":         "example-key",
	}
	out1, _, ok := sourceproxy.ApplyMap(p, env, modelhttp.Source{Role: "task_agent", Todo: "todo_1"})
	if !ok {
		t.Fatal("ApplyMap 1 failed")
	}
	for _, want := range []string{"corp.internal", "10.0.0.0/8", "extra.internal", "127.0.0.1", "localhost", "::1"} {
		if !strings.Contains(out1["NO_PROXY"], want) || !strings.Contains(out1["no_proxy"], want) {
			t.Fatalf("ApplyMap lost NO_PROXY entry %q: NO_PROXY=%q no_proxy=%q", want, out1["NO_PROXY"], out1["no_proxy"])
		}
	}

	// Acquiring 20 distinct sources with the same proxy env must share a single *http.Transport.
	for i := range 20 {
		if _, _, ok := sourceproxy.ApplyMap(p, env, modelhttp.Source{Role: "task_agent", Todo: fmt.Sprintf("todo_%d", i)}); !ok {
			t.Fatalf("ApplyMap %d failed", i)
		}
	}
	if trCount := p.TransportCount(); trCount != 1 {
		t.Fatalf("TransportCount() = %d, want 1 shared transport", trCount)
	}
}

func TestProxyRebindSessionAndReleaseSession(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")

	var mu sync.Mutex
	var gotSession string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotSession = r.Header.Get(modelhttp.SessionHeader)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	upstreamURL, _ := url.Parse(upstream.URL)

	p, err := sourceproxy.NewWithTransport(rewriteHostTransport{target: upstreamURL, base: http.DefaultTransport})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	defer http.DefaultClient.CloseIdleConnections() // first: a spare connection it never used holds Close up for its whole timeout

	base1, scope1, ok := p.Acquire("https://gw.example.com/v1", modelhttp.Source{Role: "task_agent", Todo: "todo_1", Session: "provisional-1"})
	if !ok {
		t.Fatal("Acquire failed")
	}
	if !p.RebindSession(scope1, "agy-final-1") {
		t.Fatal("RebindSession returned false")
	}

	// Follow-up Acquire with the final Session ID must reuse the exact same URL and scope.
	base2, scope2, ok := p.Acquire("https://gw.example.com/v1", modelhttp.Source{Role: "task_agent", Todo: "todo_1", Session: "agy-final-1"})
	if !ok || base2 != base1 || scope2 != scope1 {
		t.Fatalf("post-rebind Acquire = (%q, %q, %v), want (%q, %q, true)", base2, scope2, ok, base1, scope1)
	}

	resp, err := http.Get(base1 + "/v1beta/models")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	mu.Lock()
	sess := gotSession
	mu.Unlock()
	if sess != "agy-final-1" {
		t.Fatalf("upstream X-Persona-Session = %q, want agy-final-1", sess)
	}

	// Releasing the session revokes the token (404).
	p.ReleaseSession("agy-final-1")
	respAfter, err := http.Get(base1 + "/v1beta/models")
	if err != nil {
		t.Fatal(err)
	}
	_ = respAfter.Body.Close()
	if respAfter.StatusCode != http.StatusNotFound {
		t.Fatalf("post-release status = %d, want 404", respAfter.StatusCode)
	}
}

func TestProxyMergeNoProxyIdempotent(t *testing.T) {
	merged := sourceproxy.MergeNoProxy("internal.example,localhost,internal.example")
	for _, want := range []string{"internal.example", "localhost", "127.0.0.1", "::1"} {
		if !strings.Contains(merged, want) {
			t.Fatalf("MergeNoProxy missing %q in %q", want, merged)
		}
	}
	if strings.Count(merged, "internal.example") != 1 {
		t.Fatalf("MergeNoProxy did not deduplicate: %q", merged)
	}
	if again := sourceproxy.MergeNoProxy(merged); again != merged {
		t.Fatalf("MergeNoProxy not idempotent: %q vs %q", again, merged)
	}
}

func TestPaneCommandEnvShellGuards(t *testing.T) {
	quote := func(s string) string { return "'" + s + "'" }
	localEnv := func(k, v, cmd string) string { return k + "=" + quote(v) + " " + cmd }
	psLocalEnv := func(k, v, cmd string) string {
		return "[Environment]::SetEnvironmentVariable('" + k + "', '" + v + "', 'Process'); " + cmd
	}
	raw := `{"role":"task_agent"}`

	supported := []struct {
		name     string
		cmd      string
		localEnv func(string, string, string) string
		shells   []string
		want     string
	}{
		{
			name:     "fish path",
			cmd:      "HERDR_AGENT=agy agy",
			localEnv: localEnv,
			shells:   []string{"/opt/homebrew/bin/fish"},
			want:     `PERSONA_MODEL_SOURCE='{"role":"task_agent"}' HERDR_AGENT=agy agy`,
		},
		{
			name:     "fish login form",
			cmd:      "agy",
			localEnv: localEnv,
			shells:   []string{"-fish"},
			want:     `PERSONA_MODEL_SOURCE='{"role":"task_agent"}' agy`,
		},
		{
			name:     "zsh path",
			cmd:      "agy",
			localEnv: localEnv,
			shells:   []string{"/bin/zsh"},
			want:     `PERSONA_MODEL_SOURCE='{"role":"task_agent"}' agy`,
		},
		{
			name:     "zsh login form",
			cmd:      "agy",
			localEnv: localEnv,
			shells:   []string{"-zsh"},
			want:     `PERSONA_MODEL_SOURCE='{"role":"task_agent"}' agy`,
		},
		{
			name:     "posix sh",
			cmd:      "agy",
			localEnv: localEnv,
			shells:   []string{"/bin/sh"},
			want:     `PERSONA_MODEL_SOURCE='{"role":"task_agent"}' agy`,
		},
		{
			name:     "bash",
			cmd:      "agy",
			localEnv: localEnv,
			shells:   []string{"/bin/bash"},
			want:     `PERSONA_MODEL_SOURCE='{"role":"task_agent"}' agy`,
		},
		{
			name:     "dash ksh mksh",
			cmd:      "agy",
			localEnv: localEnv,
			shells:   []string{"dash", "ksh", "mksh"},
			want:     `PERSONA_MODEL_SOURCE='{"role":"task_agent"}' agy`,
		},
		{
			name:     "mixed supported zsh and fish",
			cmd:      "agy",
			localEnv: localEnv,
			shells:   []string{"/bin/zsh", "/opt/homebrew/bin/fish"},
			want:     `PERSONA_MODEL_SOURCE='{"role":"task_agent"}' agy`,
		},
		{
			name:     "windows powershell sentinel",
			cmd:      "agy",
			localEnv: psLocalEnv,
			shells:   []string{"windows-powershell"},
			want:     `[Environment]::SetEnvironmentVariable('PERSONA_MODEL_SOURCE', '{"role":"task_agent"}', 'Process'); agy`,
		},
	}
	for _, tc := range supported {
		t.Run(tc.name, func(t *testing.T) {
			if got := sourceproxy.PaneCommandEnv(tc.cmd, raw, quote, tc.localEnv, tc.shells...); got != tc.want {
				t.Fatalf("PaneCommandEnv(%v) = %q, want %q", tc.shells, got, tc.want)
			}
		})
	}

	unsupported := []struct {
		name   string
		shells []string
	}{
		{name: "empty shells", shells: nil},
		{name: "blank shell", shells: []string{""}},
		{name: "tcsh", shells: []string{"/bin/tcsh"}},
		{name: "tcsh login", shells: []string{"-tcsh"}},
		{name: "csh", shells: []string{"csh"}},
		{name: "nu", shells: []string{"/usr/local/bin/nu"}},
		{name: "nushell", shells: []string{"nushell"}},
		{name: "pwsh without sentinel", shells: []string{"pwsh"}},
		{name: "powershell without sentinel", shells: []string{"powershell"}},
		{name: "unknown shell", shells: []string{"unknown-shell"}},
		{name: "mixed zsh and tcsh", shells: []string{"/bin/zsh", "/bin/tcsh"}},
		{name: "mixed fish and tcsh", shells: []string{"/opt/homebrew/bin/fish", "/bin/tcsh"}},
		{name: "mixed bash and nushell", shells: []string{"/bin/bash", "nushell"}},
		{name: "mixed bash and unknown", shells: []string{"/bin/bash", "unknown"}},
		{name: "mixed bash and blank", shells: []string{"/bin/bash", ""}},
		{name: "mixed powershell sentinel and bash", shells: []string{"windows-powershell", "/bin/bash"}},
	}
	for _, tc := range unsupported {
		t.Run("skip_"+tc.name, func(t *testing.T) {
			const cmd = "agy --model gemini-pro"
			if got := sourceproxy.PaneCommandEnv(cmd, raw, quote, localEnv, tc.shells...); got != cmd {
				t.Fatalf("PaneCommandEnv(%v) = %q, want untouched %q", tc.shells, got, cmd)
			}
		})
	}
}

func TestSafeIfSetPreservesZeroSource(t *testing.T) {
	if got := sourceproxy.SafeIfSet(modelhttp.Source{}); got != (modelhttp.Source{}) {
		t.Fatalf("SafeIfSet(zero) = %+v, want zero", got)
	}
	if got := sourceproxy.SafeIfSet(modelhttp.Source{Role: "task_agent", Todo: "todo_1"}); got.Role != "task_agent" || got.Todo != "todo_1" {
		t.Fatalf("SafeIfSet(task_agent) = %+v", got)
	}
}

func TestRunChildLifecycleStripsSourceEnvAndSignalExitCode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell test script uses POSIX sh")
	}
	t.Setenv(modelhttp.SourceHostsEnv, "127.0.0.1")

	var mu sync.Mutex
	var gotRole, gotTodo, gotPurpose string
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotRole = r.Header.Get(modelhttp.RoleHeader)
		gotTodo = r.Header.Get(modelhttp.TodoHeader)
		gotPurpose = r.Header.Get(modelhttp.PurposeHeader)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer gw.Close()

	// Non-allowlisted upstream returns handled=false without launching child.
	t.Setenv(modelhttp.SourceHostsEnv, "gw.example.com")
	_, handled, err := sourceproxy.RunChild(context.Background(), "/nonexistent", []string{"/nonexistent"}, []string{"GOOGLE_GEMINI_BASE_URL=" + gw.URL}, modelhttp.Source{Role: "task_agent", Todo: "todo_9"})
	if handled || err != nil {
		t.Fatalf("non-allowlisted RunChild = (handled=%v, err=%v), want (false, nil)", handled, err)
	}

	// Allowlisted upstream runs child against in-process loopback proxy, strips PERSONA_MODEL_SOURCE, and propagates exit code.
	t.Setenv(modelhttp.SourceHostsEnv, "127.0.0.1")
	helperBin, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not found")
	}
	pyBin, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not found")
	}
	scriptPath := filepath.Join(t.TempDir(), "fake-agy.sh")
	script := fmt.Sprintf(`#!/bin/sh
set -e
if [ -n "${PERSONA_MODEL_SOURCE:-}" ]; then
  echo "PERSONA_MODEL_SOURCE was not stripped" >&2
  exit 99
fi
%s -I -c "import os, urllib.request; u = os.environ['GOOGLE_GEMINI_BASE_URL']; assert u.startswith('http://127.0.0.1:'), u; assert '127.0.0.1' in os.environ.get('NO_PROXY', ''); urllib.request.urlopen(u + '/v1beta/models:streamGenerateContent').read()"
if [ "${FAKE_SIGNAL:-}" = "TERM" ]; then
  kill -TERM $$
fi
exit "$FAKE_EXIT_CODE"
`, pyBin)
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	env := append(os.Environ(),
		"GOOGLE_GEMINI_BASE_URL="+gw.URL,
		sourceproxy.ModelSourceEnv+`={"role":"task_agent","todo":"todo_child_1"}`,
		"FAKE_EXIT_CODE=0",
	)
	code, handled, err := sourceproxy.RunChild(context.Background(), helperBin, []string{helperBin, scriptPath}, env, modelhttp.Source{
		Role:    "task_agent",
		Todo:    "todo_child_1",
		Purpose: "pane.run",
	})
	if err != nil || !handled || code != 0 {
		t.Fatalf("RunChild(exit 0) = (code=%d, handled=%v, err=%v)", code, handled, err)
	}
	mu.Lock()
	if gotRole != "task_agent" || gotTodo != "todo_child_1" || gotPurpose != "pane.run" {
		mu.Unlock()
		t.Fatalf("child headers = (%q, %q, %q)", gotRole, gotTodo, gotPurpose)
	}
	mu.Unlock()

	envNonZero := append(os.Environ(), "GOOGLE_GEMINI_BASE_URL="+gw.URL, "FAKE_EXIT_CODE=7")
	code, handled, err = sourceproxy.RunChild(context.Background(), helperBin, []string{helperBin, scriptPath}, envNonZero, modelhttp.Source{Role: "background", Purpose: "launcher.check"})
	if err != nil || !handled || code != 7 {
		t.Fatalf("RunChild(exit 7) = (code=%d, handled=%v, err=%v)", code, handled, err)
	}

	// Signal termination reports 128 + SIGTERM (143).
	envSig := append(os.Environ(), "GOOGLE_GEMINI_BASE_URL="+gw.URL, "FAKE_EXIT_CODE=0", "FAKE_SIGNAL=TERM")
	code, handled, err = sourceproxy.RunChild(context.Background(), helperBin, []string{helperBin, scriptPath}, envSig, modelhttp.Source{Role: "background", Purpose: "launcher.check"})
	if err != nil || !handled || code != 143 {
		t.Fatalf("RunChild(SIGTERM) = (code=%d, handled=%v, err=%v), want (143, true, nil)", code, handled, err)
	}
}
