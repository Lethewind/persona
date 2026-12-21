//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyCacheWarmRuntimeEnvironmentAndOptIn(t *testing.T) {
	withShellLaunchers(t)
	n, hub := runtimeNode(t)
	assistantHub(hub)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["agent"], hello["launcher"] = "agy", "agy", "agy"
	hello["caps"].(map[string]any)["assistant_environment"] = true
	host := dialRuntime(t, n, hello)
	host.answer = func(string, json.RawMessage) (any, error) { return map[string]any{"ok": true}, nil }
	h := n.assistantRuntime("agy")
	if h == nil {
		t.Fatal("missing agy runtime")
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1internal:loadCodeAssist" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	defer upstream.Close()
	t.Setenv("CLOUD_CODE_URL", upstream.URL)
	t.Setenv("NO_PROXY", "example.com")
	t.Setenv("no_proxy", "example.org")
	policy := &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24}
	e := modelExecution{CacheKeepalive: policy, IsMain: true}
	ctx := context.WithValue(t.Context(), runtimeCacheExecutionKey{}, e)
	base := map[string]string{"EXAMPLE": "kept"}
	actual, release, bind, restart := n.agyCacheWarmEnvironment(ctx, h, "", "agy", nil, base, false)
	release()
	bind("")
	if actual["CLOUD_CODE_URL"] != "" || restart {
		t.Fatal("legacy Claude policy enabled agy")
	}
	policy.CloudCode.Enabled = true
	actual, release, bind, restart = n.agyCacheWarmEnvironment(ctx, h, "", "agy", nil, base, false)
	defer release()
	url := actual["CLOUD_CODE_URL"]
	if !strings.HasPrefix(url, "http://127.0.0.1:") || len(strings.Split(url, "/")[3]) != 48 {
		t.Fatal("missing protected loopback endpoint")
	}
	if actual["EXAMPLE"] != "kept" || base["CLOUD_CODE_URL"] != "" || restart {
		t.Fatal("environment mutated or new session restarted")
	}
	for _, key := range []string{"NO_PROXY", "no_proxy"} {
		for _, host := range []string{"127.0.0.1", "localhost"} {
			if !strings.Contains(actual[key], host) {
				t.Fatal("missing loopback exemption")
			}
		}
	}
	if !strings.Contains(actual["NO_PROXY"], "example.com") || !strings.Contains(actual["no_proxy"], "example.org") {
		t.Fatal("existing exemptions lost")
	}
	resp, err := http.Post(url+"/v1internal:loadCodeAssist", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	bind("agy-example")
	b := n.cacheWarmPool()
	defer b.close()
	b.mu.Lock()
	entry := b.entries["agy-example"]
	b.mu.Unlock()
	if entry == nil {
		t.Fatal("new runtime id was not bound")
	}
	again, release2, _, restart := n.agyCacheWarmEnvironment(ctx, h, "agy-example", "agy", nil, base, false)
	release2()
	if again["CLOUD_CODE_URL"] != url || restart {
		t.Fatal("existing session did not reuse its proxy")
	}
	upstream.Close()
	for i := 0; i < 2; i++ {
		resp, err := http.Post(url+"/v1internal:streamGenerateContent", "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if entry.proxy.Tripped() != (i == 1) {
			t.Fatal("transport breaker count changed")
		}
	}
	direct, _, retire, restart := n.agyCacheWarmEnvironment(ctx, h, "agy-example", "agy", nil, base, false)
	if !restart || direct["CLOUD_CODE_URL"] != "" {
		t.Fatal("tripped proxy did not bypass on next send")
	}
	retire("agy-example")
	_, _, _, restart = n.agyCacheWarmEnvironment(ctx, h, "agy-example", "agy", nil, base, false)
	if restart {
		t.Fatal("restarted direct worker twice")
	}
	for _, excluded := range []bool{true, false} {
		if !excluded {
			policy.CloudCode.Enabled = false
		}
		got, release3, _, _ := n.agyCacheWarmEnvironment(ctx, h, "agy-example", "agy", nil, base, excluded)
		release3()
		if got["CLOUD_CODE_URL"] != "" {
			t.Fatal("disabled/excluded runtime received proxy")
		}
	}
}

func TestAgyCacheWarmDoesNotTargetRemoteOrAPIKeyRuntime(t *testing.T) {
	withShellLaunchers(t)
	n, _ := runtimeNode(t)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["agent"], hello["launcher"] = "agy", "agy", "agy"
	hello["caps"].(map[string]any)["assistant_environment"] = true
	dialRuntime(t, n, hello)
	h := n.assistantRuntime("agy")
	policy := &assistantwire.CacheKeepalive{Enabled: true, IntervalMinutes: 55, MaxRequests: 24, CloudCode: assistantwire.CloudCodeKeepalive{Enabled: true}}
	e := modelExecution{CacheKeepalive: policy}
	h.mu.Lock()
	h.hello.Caps.RemoteAgent = true
	h.mu.Unlock()
	if _, _, _, ok := n.agyCacheWarmResources(h, "agy", assistantCompaction{endpointKnown: true}, e, false); ok {
		t.Fatal("remote runtime can reach local proxy")
	}
	h.mu.Lock()
	h.hello.Caps.RemoteAgent = false
	h.mu.Unlock()
	t.Setenv("GEMINI_API_KEY", "example-key")
	if _, _, _, ok := n.agyCacheWarmResources(h, "agy", assistantCompaction{endpointKnown: true}, e, false); ok {
		t.Fatal("API-key runtime received OAuth proxy")
	}
}

func TestAgyCacheWarmAssistantSendInjectsWorkerEnvironment(t *testing.T) {
	withShellLaunchers(t)
	n, hub := runtimeNode(t)
	assistantHub(hub)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["agent"], hello["launcher"] = "agy", "agy", "agy"
	hello["caps"].(map[string]any)["assistant_environment"] = true
	host := dialRuntime(t, n, hello)
	cwd := filepath.Join(n.home, ".persona", "assistant")
	host.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": proto.Session{SessionID: "agy-cache-test", Cwd: cwd, Status: proto.StatusIdle}}, nil
		}
		return map[string]bool{"ok": true}, nil
	}
	policy := map[string]any{"enabled": true, "interval_minutes": 55, "max_requests": 24, "cloud_code": map[string]any{"enabled": true}}
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{"launcher": "agy", "cwd": cwd, "text": "example request", "cache_keepalive": policy}); err != nil {
		t.Fatal(err)
	}
	defer n.cacheWarmPool().close()
	for _, method := range []string{"session.start", "session.send"} {
		calls := host.got(method)
		if len(calls) != 1 {
			t.Fatalf("%s calls=%d", method, len(calls))
		}
		var params struct{ Env map[string]string }
		if err := json.Unmarshal(calls[0], &params); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(params.Env["CLOUD_CODE_URL"], "http://127.0.0.1:") || !strings.Contains(params.Env["NO_PROXY"], "localhost") {
			t.Fatalf("%s missing worker proxy", method)
		}
	}
	n.cacheWarmPool().mu.Lock()
	_, bound := n.cacheWarmPool().entries["agy-cache-test"]
	n.cacheWarmPool().mu.Unlock()
	if !bound {
		t.Fatal("runtime session was not registered for idle ticks")
	}
}
