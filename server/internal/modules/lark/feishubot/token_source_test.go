package feishubot

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// sentinelTenant is the tenant token the fake extension supplies: it may go only into Authorization headers.
const sentinelTenant = "synthetic-tenant-token-5be0"

// fakeTokens is an extension supplying the app's tokens; it counts its calls.
type fakeTokens struct {
	tenants, endpoints atomic.Int32
	lifetime           time.Duration
	url                string
	ping               time.Duration
	err                error
	noToken            bool
}

func (f *fakeTokens) TenantToken(context.Context) (string, time.Duration, error) {
	f.tenants.Add(1)
	if f.err != nil {
		return "", 0, f.err
	}
	if f.noToken {
		return "", time.Hour, nil
	}
	return sentinelTenant, f.lifetime, nil
}

func (f *fakeTokens) Endpoint(context.Context) (string, time.Duration, error) {
	f.endpoints.Add(1)
	if f.err != nil {
		return "", 0, f.err
	}
	return f.url, f.ping, nil
}

// platformWithoutSecrets serves bot info for the sentinel token and fails the test on the secret token exchange, the
// secret long-connection endpoint, or anything carrying a secret or Basic authentication. A Persona node on the machine
// running the tests probes every local port (GET / with User-Agent persona-ports, node/ports.go): that probe is answered
// 404, as configureSrv answers it, and is not a client call.
func platformWithoutSecrets(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" { // a local node's port probe (node/ports.go), not a client call
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		for _, bad := range []string{"app_secret", "client_secret", "AppSecret"} {
			if strings.Contains(string(body), bad) {
				t.Errorf("%s %s carries %s", r.Method, r.URL.Path, bad)
			}
		}
		if _, _, ok := r.BasicAuth(); ok {
			t.Errorf("%s %s uses Basic authentication", r.Method, r.URL.Path)
		}
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal", "/callback/ws/endpoint":
			t.Errorf("%s was called with tokens from an extension", r.URL.Path)
			http.Error(w, "no", http.StatusBadRequest)
		case "/open-apis/bot/v3/info":
			if got := r.Header.Get("Authorization"); got != "Bearer "+sentinelTenant {
				t.Errorf("bot info authorization = %q", got)
			}
			okJSON(w, map[string]any{"code": 0, "bot": map[string]any{"app_name": "Test bot", "open_id": "ou_bot"}})
		default:
			t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// The local node's port probe (GET /, node/ports.go) reaches the fake platform whenever a node runs on the machine: it
// is answered 404 and fails nothing. It made TestTenantTokenFromTokenSourceFailureIsFinal fail now and then (its
// backoff keeps the fake open long enough for a probe to land).
func TestPlatformWithoutSecretsIgnoresPortProbes(t *testing.T) {
	srv := platformWithoutSecrets(t)
	req, err := http.NewRequest(http.MethodGet, srv.URL+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("User-Agent", "persona-ports") // node.portProbeAgent
	req.Header.Set("Accept", "text/html")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("a port probe: HTTP %d, want 404", res.StatusCode)
	}
}

// The tenant token comes from the extension, once, and is kept for its lifetime like one exchanged with the secret;
// a forced refresh asks it again.
func TestTenantTokenFromTokenSourceIsKept(t *testing.T) {
	srv := platformWithoutSecrets(t)
	src := &fakeTokens{lifetime: 2 * time.Hour}
	c := NewWithTokens("cli_test", src, srv.URL)
	for range 3 {
		info, err := c.BotInfo(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if info.Name != "Test bot" {
			t.Fatalf("info = %+v", info)
		}
	}
	if n := src.tenants.Load(); n != 1 {
		t.Fatalf("token source asked %d times for three calls, want 1 (the token is kept)", n)
	}
	if _, err := c.tenantToken(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if n := src.tenants.Load(); n != 2 {
		t.Fatalf("a forced refresh asked %d times in all, want 2", n)
	}
}

// A short lifetime is not trusted past itself: the next call asks again (at least a minute is kept).
func TestTenantTokenFromTokenSourceShortLifetime(t *testing.T) {
	src := &fakeTokens{lifetime: time.Second}
	c := NewWithTokens("cli_test", src, "https://open.example.invalid")
	_, expires, err := c.fetchTenantToken(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Until(expires); d > 61*time.Second || d < 59*time.Second {
		t.Fatalf("kept for %s, want a minute", d)
	}
}

// The extension's failure is the call's: there is no secret to fall back to and no exchange is attempted.
func TestTenantTokenFromTokenSourceFailureIsFinal(t *testing.T) {
	noBackoff(t)
	srv := platformWithoutSecrets(t)
	boom := errors.New("provider says no")
	src := &fakeTokens{err: boom}
	c := NewWithTokens("cli_test", src, srv.URL)
	if _, err := c.BotInfo(t.Context()); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the provider's", err)
	}
	empty := NewWithTokens("cli_test", &fakeTokens{noToken: true}, srv.URL)
	if _, err := empty.BotInfo(t.Context()); err == nil {
		t.Fatal("an empty token was accepted")
	}
}

// The cloud of each open platform is read from its constant (the platform's host without "open."), never spelled
// again in pieces; any other domain, a private deployment's, has none.
func TestPlatformCloud(t *testing.T) {
	for domain, want := range map[string]string{
		DomainFeishu: "feishu.cn", DomainLark: "larksuite.com",
		"https://open.example.invalid": "", "": "", "feishu": "", "lark": "",
	} {
		if got := platformCloud(domain); got != want {
			t.Fatalf("platformCloud(%q) = %q, want %q", domain, got, want)
		}
	}
}

// The long connection's address comes from the extension on every connect, with its ping interval; callbacks count
// as official only on the two clouds, and only from a host of the app's own cloud.
func TestEndpointFromTokenSource(t *testing.T) {
	src := &fakeTokens{ping: 90 * time.Second}
	larkHost := "wss://msg-frontier.larksuite.com/ws?service_id=7"
	cases := []struct {
		domain, url string
		official    bool
	}{
		{DomainFeishu, "wss://msg-frontier.feishu.cn/ws?service_id=7", true},
		{DomainFeishu, "wss://FEISHU.CN/ws", true},
		{DomainLark, larkHost, true},
		{DomainLark, "wss://LARKSUITE.COM/ws", true},
		{DomainFeishu, larkHost, false},                                          // another cloud's host
		{DomainLark, "wss://msg-frontier.feishu.cn/ws", false},                   // another cloud's host
		{DomainFeishu, "wss://events.example.invalid/ws", false},                 // not the cloud's
		{DomainFeishu, "wss://feishu.cn.example.invalid/ws", false},              // a look-alike
		{DomainFeishu, "wss://notfeishu.cn/ws", false},                           // a look-alike
		{DomainLark, "wss://larksuite.com.example.invalid/ws", false},            // a look-alike
		{DomainLark, "wss://notlarksuite.com/ws", false},                         // a look-alike
		{"https://open.example.invalid", "wss://open.example.invalid/ws", false}, // a private deployment
	}
	for _, tc := range cases {
		src.url = tc.url
		conn := NewConn(NewWithTokens("cli_test", src, tc.domain), nil, nil)
		raw, cfg, official, err := conn.endpoint(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if raw != tc.url || cfg == nil || cfg.PingInterval != 90 || official != tc.official {
			t.Fatalf("%s %s: endpoint = %q %+v official %v", tc.domain, tc.url, raw, cfg, official)
		}
	}
	if n := src.endpoints.Load(); n != int32(len(cases)) {
		t.Fatalf("asked %d times, want once per connect", n)
	}
	failing := NewConn(NewWithTokens("cli_test", &fakeTokens{err: errors.New("down")}, DomainFeishu), nil, nil)
	if _, _, _, err := failing.endpoint(t.Context()); err == nil {
		t.Fatal("a failing source gave an address")
	}
	noAddress := NewConn(NewWithTokens("cli_test", &fakeTokens{}, DomainFeishu), nil, nil)
	if _, _, _, err := noAddress.endpoint(t.Context()); err == nil {
		t.Fatal("an empty address was accepted")
	}
}

// finalForTest is a token source's failure that asking again cannot fix.
type finalForTest struct{}

func (finalForTest) Error() string    { return "no provider for this app" }
func (finalForTest) FinalToken() bool { return true }

// A final failure of the token source stops the call at once; any other is retried as a token failure always was.
func TestTokenSourceFinalFailureIsNotRetried(t *testing.T) {
	srv := platformWithoutSecrets(t)
	prev := callSleep
	callSleep = func(context.Context, time.Duration) error { return nil }
	t.Cleanup(func() { callSleep = prev })

	final := &fakeTokens{err: finalForTest{}}
	if _, err := NewWithTokens("cli_test", final, srv.URL).BotInfo(t.Context()); !errors.Is(err, finalForTest{}) {
		t.Fatalf("err = %v", err)
	}
	if n := final.tenants.Load(); n != 1 {
		t.Fatalf("a final failure was asked %d times, want 1", n)
	}
	passing := &fakeTokens{err: errors.New("provider timed out")}
	if _, err := NewWithTokens("cli_test", passing, srv.URL).BotInfo(t.Context()); err == nil {
		t.Fatal("a failing source gave a token")
	}
	if n := passing.tenants.Load(); n != callMaxAttempts {
		t.Fatalf("a passing failure was asked %d times, want %d", n, callMaxAttempts)
	}
}
