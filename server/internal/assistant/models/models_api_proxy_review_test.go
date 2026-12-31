package models

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/netproxy"
	"github.com/nwverse/persona/server/internal/proto"
)

const reviewProxyPassword = "synthetic-proxy-password"

func TestReviewPersistedProxyRejectsUserinfoEverywhere(t *testing.T) {
	s, _, _ := modelService(t)
	secretURL := "http://user:" + reviewProxyPassword + "@proxy.example.com:8080"
	for _, api := range issue11075APIs {
		body, _ := json.Marshal(map[string]any{
			"name": "credentialed", "kind": "api", "api": api, "base_url": "http://gateway.example.com", "model": "m", "proxy": secretURL,
		})
		code, response := launcherCall(t, s.host.(*serviceHost), http.MethodPost, "/api/v1/launchers", string(body))
		if code != http.StatusBadRequest || !strings.Contains(response, ErrProxyCredentials.Error()) || strings.Contains(response, reviewProxyPassword) {
			t.Fatalf("launcher %s: %d %s", api, code, response)
		}
	}
	for _, channel := range []proto.ChannelConfig{
		{Name: "credentialed", BaseURL: "http://gateway.example.com", Proxy: secretURL, Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolOpenAIChat, API: true}}},
	} {
		if err := s.SaveChannel(context.Background(), channel, nil); err == nil || err.Error() != ErrProxyCredentials.Error() {
			t.Fatalf("channel save error=%v", err)
		}
	}
}

func TestReviewHistoricalProxyCredentialsAreHiddenAndRepairable(t *testing.T) {
	s, _, _ := modelService(t)
	ctx := context.Background()
	secretURL := "http://user:" + reviewProxyPassword + "@proxy.example.com:8080"
	key, err := s.SealKey("synthetic-key")
	if err != nil {
		t.Fatal(err)
	}
	legacy := StoredLauncher{KeySealed: key, ManagedLauncher: proto.ManagedLauncher{
		Name: "legacy", Kind: "api", API: "chat", BaseURL: "http://gateway.example.com", Model: "m", Proxy: secretURL,
	}}
	putLaunchers(t, s, legacy)
	view := s.launcherView(s.StoredLaunchers(ctx)[0])
	if strings.Contains(view.Proxy, reviewProxyPassword) || strings.Contains(view.Proxy, "user@") {
		t.Fatalf("launcher view exposed proxy userinfo: %q", view.Proxy)
	}

	channelView := (StoredChannel{Proxy: secretURL}).View(nil)
	if strings.Contains(channelView.Proxy, reviewProxyPassword) || strings.Contains(channelView.Proxy, "user@") {
		t.Fatalf("channel view exposed proxy userinfo: %q", channelView.Proxy)
	}

	folded := StoredLauncher{KeySealed: key, ManagedLauncher: proto.ManagedLauncher{
		Name: "folded", Kind: "api", API: "messages", BaseURL: "http://gateway.example.com", Model: "m", Proxy: secretURL,
	}}
	putLaunchers(t, s, legacy, folded)
	err = s.SaveChannel(ctx, proto.ChannelConfig{
		Name: "folded-channel", BaseURL: "http://gateway.example.com",
		Endpoints:   []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages, API: true}},
		ModelPolicy: &proto.ModelPolicy{Mode: proto.ModelPolicyPassthrough}, ReplaceLaunchers: []string{"folded"},
	}, nil)
	if err == nil || err.Error() != ErrProxyCredentials.Error() {
		t.Fatalf("folded channel inherited credentials: %v", err)
	}

	update := `{"kind":"api","api":"chat","base_url":"http://gateway.example.com","model":"m"}`
	code, response := launcherCall(t, s.host.(*serviceHost), http.MethodPut, "/api/v1/launchers/legacy", update)
	if code != http.StatusOK {
		t.Fatalf("omitted legacy proxy should preserve stored value: %d %s", code, response)
	}
	raw, err := s.ReadStoredLaunchers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stored := raw[0]
	if stored.Proxy != secretURL {
		t.Fatalf("omitted proxy changed stored value to %q", stored.Proxy)
	}
	update = `{"kind":"api","api":"chat","base_url":"http://gateway.example.com","model":"m",` +
		`"proxy":"http://proxy.example.com:8080","proxy_changed":false}`
	if code, response = launcherCall(t, s.host.(*serviceHost), http.MethodPut, "/api/v1/launchers/legacy", update); code != http.StatusOK {
		t.Fatalf("echo masked legacy proxy: %d %s", code, response)
	}
	raw, err = s.ReadStoredLaunchers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if raw[0].Proxy != secretURL {
		t.Fatalf("echoed mask changed stored value to %q", raw[0].Proxy)
	}
	update = `{"kind":"api","api":"chat","base_url":"http://gateway.example.com","model":"m","proxy":""}`
	if code, response = launcherCall(t, s.host.(*serviceHost), http.MethodPut, "/api/v1/launchers/legacy", update); code != http.StatusOK {
		t.Fatalf("clear legacy proxy: %d %s", code, response)
	}
}

func TestReviewFoldedLaunchersOnlyValidateChangedChannelProxy(t *testing.T) {
	secretURL := "http://user:" + reviewProxyPassword + "@proxy.example.com:8080"
	for _, tc := range []struct {
		name        string
		channelURL  string
		launcherURL string
		wantErr     error
	}{
		{name: "preserved credentialed channel proxy survives unrelated fold", channelURL: secretURL},
		{name: "folded launcher changing proxy is rejected", launcherURL: secretURL, wantErr: ErrProxyCredentials},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, h, _ := modelService(t)
			ctx := context.Background()
			key, err := s.SealKey("synthetic-key")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.PutSetting(ctx, ExecChannelsKey, []StoredChannel{{
				Name: "legacy", BaseURL: "http://gateway.example.com", Proxy: tc.channelURL, KeySealed: key,
				Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages, API: true}},
			}}); err != nil {
				t.Fatal(err)
			}
			putLaunchers(t, s, StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
				Name: "folded", Kind: "api", API: "messages", BaseURL: "http://gateway.example.com", Model: "m", Proxy: tc.launcherURL,
			}})
			body := `{"name":"legacy","base_url":"http://gateway.example.com","proxy_changed":false,` +
				`"endpoints":[{"protocol":"anthropic_messages","api":true}],"replace_launchers":["folded"]}`
			code, response := launcherCall(t, h, http.MethodPut, "/api/v1/execution/channels/legacy", body)
			if tc.wantErr != nil {
				if code != http.StatusBadRequest || !strings.Contains(response, tc.wantErr.Error()) {
					t.Fatalf("folded launcher proxy: %d %s", code, response)
				}
				return
			}
			if code != http.StatusOK {
				t.Fatalf("fold with preserved channel proxy: %d %s", code, response)
			}
			catalog, err := s.ReadChannelCatalog(ctx)
			if err != nil || len(catalog) != 1 || catalog[0].Proxy != secretURL {
				t.Fatalf("catalog=%+v err=%v", catalog, err)
			}
		})
	}
}

func TestReviewPreservedLegacyLauncherProxySkipsOnlyTransportShapeCheck(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, raw, mask string
	}{
		{name: "scheme-less", raw: "user:" + reviewProxyPassword + "@proxy.example.com:8080", mask: "proxy.example.com:8080"},
		{name: "protocol-relative", raw: "//user:" + reviewProxyPassword + "@proxy.example.com:8080", mask: "//proxy.example.com:8080"},
	} {
		for _, preserve := range []struct {
			name, fields string
		}{
			{name: "omitted", fields: ""},
			{name: "echoed mask", fields: `"proxy":` + strconv.Quote(tc.mask) + `,"proxy_changed":false,`},
		} {
			t.Run(tc.name+"/"+preserve.name, func(t *testing.T) {
				s, h, _ := modelService(t)
				key, err := s.SealKey("synthetic-key")
				if err != nil {
					t.Fatal(err)
				}
				putLaunchers(t, s, StoredLauncher{KeySealed: key, ManagedLauncher: proto.ManagedLauncher{
					Name: "legacy", Kind: "api", API: "chat", BaseURL: "http://gateway.example.com", Model: "m", Proxy: tc.raw,
				}})
				body := `{"display_name":"Unrelated edit","kind":"api","api":"chat",` + preserve.fields +
					`"base_url":"http://gateway.example.com","model":"m"}`
				if code, response := launcherCall(t, h, http.MethodPut, "/api/v1/launchers/legacy", body); code != http.StatusOK {
					t.Fatalf("preserve legacy proxy: %d %s", code, response)
				}
				stored := s.StoredLaunchers(ctx)
				if len(stored) != 1 || stored[0].Proxy != tc.raw {
					t.Fatalf("stored launchers=%+v, want proxy %q", stored, tc.raw)
				}

				newProxy := "proxy.example.com:8080"
				body = `{"kind":"api","api":"chat","base_url":"http://gateway.example.com","model":"m","proxy":` +
					strconv.Quote(newProxy) + `,"proxy_changed":true}`
				code, response := launcherCall(t, h, http.MethodPut, "/api/v1/launchers/legacy", body)
				if code != http.StatusBadRequest || !strings.Contains(response, ErrProxy.Error()) {
					t.Fatalf("new invalid proxy: %d %s", code, response)
				}
			})
		}
	}
}

func TestReviewProxyAuthorityAndPortValidatedBeforeBypass(t *testing.T) {
	for _, tc := range []struct{ name, raw string }{
		{name: "empty host", raw: "http://:8080"},
		{name: "missing host", raw: "http://"},
		{name: "port too large", raw: "http://proxy.example.com:99999"},
		{name: "zero port", raw: "http://proxy.example.com:0"},
		{name: "bad port", raw: "http://proxy.example.com:http"},
		{name: "unsupported scheme", raw: "ftp://proxy.example.com:21"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseRuntimeProxyURL(tc.raw); err == nil {
				t.Fatalf("parseRuntimeProxyURL(%q) accepted invalid authority", tc.raw)
			}
			transport, err := launcherProxyTransport(tc.raw, "*")
			if err == nil || transport != nil {
				t.Fatalf("launcherProxyTransport(%q, *) = %v, %v", tc.raw, transport, err)
			}
			s, _, _ := modelService(t)
			cfg := ai.Config{Proxy: tc.raw, NoProxy: "*"}
			if _, err := s.AiClient(cfg).Complete(context.Background(), "system", "hello", 8); err == nil {
				t.Fatal("invalid direct runtime proxy did not fail closed")
			}
		})
	}
}

func TestReviewProxy407SecretsRedactedFromProbeAndRuntime(t *testing.T) {
	userinfo := "user:" + reviewProxyPassword
	basic := base64.StdEncoding.EncodeToString([]byte(userinfo))
	for _, api := range issue11075APIs {
		t.Run(api, func(t *testing.T) {
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusProxyAuthRequired)
				_, _ = fmt.Fprintf(w, `{"error":{"message":"proxy saw %s and Basic %s"}}`, r.Header.Get("Proxy-Authorization"), basic)
			}))
			defer proxy.Close()
			s, _, _ := modelService(t)
			key, err := s.SealKey("synthetic-key")
			if err != nil {
				t.Fatal(err)
			}
			l := StoredLauncher{KeySealed: key, ManagedLauncher: proto.ManagedLauncher{
				Name: "proxy-407", Kind: "api", API: api, BaseURL: "http://gateway.example.com", Model: "m",
				Proxy: strings.Replace(proxy.URL, "http://", "http://"+userinfo+"@", 1),
			}}
			putLaunchers(t, s, l)
			out := s.ProviderTest(context.Background(), ProbeInput{Name: l.Name})
			message := fmt.Sprint(out["error"])
			for _, secret := range []string{reviewProxyPassword, basic, "Basic " + basic} {
				if strings.Contains(message, secret) {
					t.Fatalf("probe error contains %q: %s", secret, message)
				}
			}

			cfg, err := s.ApiConfig(context.Background(), assistantwire.ModelBinding{Provider: "launcher." + l.Name})
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.AiClient(cfg).Complete(context.Background(), "system", "hello", 8)
			if err == nil {
				t.Fatal("runtime request unexpectedly succeeded")
			}
			for _, secret := range []string{reviewProxyPassword, basic, "Basic " + basic} {
				if strings.Contains(err.Error(), secret) || strings.Contains(ai.GatewayErrorMessage(err), secret) {
					t.Fatalf("runtime error contains %q: err=%v summary=%q", secret, err, ai.GatewayErrorMessage(err))
				}
			}
		})
	}
}

func TestReviewExplicitProxyIgnoresLoopbackBypassForDiscoveryAndProbe(t *testing.T) {
	for _, api := range issue11075APIs {
		t.Run(api, func(t *testing.T) {
			f := newAPIProxyFixture(t, api)
			s, _, _ := modelService(t)
			protocol := map[string]proto.WireProtocol{"messages": proto.ProtocolAnthropicMessages, "responses": proto.ProtocolOpenAIResponses, "chat": proto.ProtocolOpenAIChat}[api]
			model := "m"
			err := s.SaveChannel(context.Background(), proto.ChannelConfig{
				Name: "discover-" + api, BaseURL: f.upstream.URL, APIKey: "synthetic", Proxy: f.proxy.URL,
				Endpoints:       []proto.ChannelEndpoint{{Protocol: protocol, API: true}},
				RuntimeSettings: []proto.ChannelRuntimeSettings{{API: api, Model: &model}},
				ModelPolicy:     &proto.ModelPolicy{Mode: proto.ModelPolicyPassthrough, Discover: &proto.ModelDiscover{Refresh: "save"}},
			}, nil)
			if err != nil {
				t.Fatalf("SaveChannel: %v", err)
			}
			if f.proxied.Load() == 0 || f.upstreamCalls.Load() != f.proxied.Load() {
				t.Fatalf("discovery did not use explicit proxy: proxy=%d upstream=%d", f.proxied.Load(), f.upstreamCalls.Load())
			}
			before := f.proxied.Load()
			alias := "discover-" + api + "-api-" + api
			out := s.ProviderTest(context.Background(), ProbeInput{Name: alias})
			if out["error"] != nil {
				t.Fatalf("alias probe: %v", out)
			}
			if f.proxied.Load() != before+1 || f.upstreamCalls.Load() != f.proxied.Load() {
				t.Fatalf("alias probe route: proxy before=%d after=%d upstream=%d", before, f.proxied.Load(), f.upstreamCalls.Load())
			}
		})
	}
}

func TestReviewProbeFollowsChangedGatewayNoProxyHost(t *testing.T) {
	oldBase := "http://old.example.com"
	nextBase := "http://new.example.com/v1"
	got := followGatewayHostChange("old.example.com", nextBase, oldBase, true)
	if got != "new.example.com" {
		t.Fatalf("followed no_proxy=%q", got)
	}
	for _, noProxy := range []string{"", "*", "old.example.com,other.example"} {
		if got := followGatewayHostChange(noProxy, nextBase, oldBase, true); got != noProxy {
			t.Fatalf("broad/explicit list %q changed to %q", noProxy, got)
		}
	}
}

func TestReviewProbeTargetAppliesGatewayHostChange(t *testing.T) {
	s, _, _ := modelService(t)
	key, err := s.SealKey("synthetic-key")
	if err != nil {
		t.Fatal(err)
	}
	putLaunchers(t, s, StoredLauncher{KeySealed: key, ManagedLauncher: proto.ManagedLauncher{
		Name: "moved", Kind: "api", API: "messages", BaseURL: "http://old.example.com", Model: "m", NoProxy: "old.example.com",
	}})
	target, err := s.ProbeTarget(context.Background(), ProbeInput{Name: "moved", APIKey: fakeKey, BaseURL: "http://new.example.com/v1"})
	if err != nil {
		t.Fatal(err)
	}
	if target.noProxy != "new.example.com" {
		t.Fatalf("probe no_proxy=%q, want new gateway host", target.noProxy)
	}
	target, err = s.ProbeTarget(context.Background(), ProbeInput{Name: "moved", APIKey: fakeKey, BaseURL: "http://new.example.com/v1", NoProxy: ptr("")})
	if err != nil {
		t.Fatal(err)
	}
	if target.noProxy != "" {
		t.Fatalf("explicit probe clear produced no_proxy=%q", target.noProxy)
	}
}

func TestReviewSchemeLessProxyUserinfoHidden(t *testing.T) {
	for _, tc := range []struct {
		name, raw, want string
	}{
		{name: "scheme", raw: "http://user:" + reviewProxyPassword + "@proxy.example.com:8080", want: "http://proxy.example.com:8080"},
		{name: "https", raw: "https://user:" + reviewProxyPassword + "@proxy.example.com:8080", want: "https://proxy.example.com:8080"},
		{name: "socks5", raw: "socks5://user:" + reviewProxyPassword + "@proxy.example.com:1080", want: "socks5://proxy.example.com:1080"},
		{name: "scheme less", raw: "user:" + reviewProxyPassword + "@proxy.example.com:8080", want: "proxy.example.com:8080"},
		{name: "protocol relative", raw: "//user:" + reviewProxyPassword + "@proxy.example.com:8080", want: "//proxy.example.com:8080"},
		{name: "path", raw: "user:" + reviewProxyPassword + "@proxy.example.com:8080/path", want: "proxy.example.com:8080/path"},
		{name: "protocol relative path", raw: "//user:" + reviewProxyPassword + "@proxy.example.com:8080/path?x=1#f", want: "//proxy.example.com:8080/path?x=1#f"},
		{name: "scheme inside query", raw: "//user:" + reviewProxyPassword + "@proxy.example.com:8080/path?next=https://example.test", want: "//proxy.example.com:8080/path?next=https://example.test"},
		{name: "extra leading slashes", raw: "///user:" + reviewProxyPassword + "@proxy.example.com:8080", want: "///proxy.example.com:8080"},
		{name: "numeric malformed scheme", raw: "1http://user:" + reviewProxyPassword + "@proxy.example.com:8080", want: "1http://proxy.example.com:8080"},
		{name: "underscore malformed scheme", raw: "http_bad://user:" + reviewProxyPassword + "@proxy.example.com:8080", want: "http_bad://proxy.example.com:8080"},
		{name: "empty malformed scheme", raw: "://user:" + reviewProxyPassword + "@proxy.example.com:8080", want: "://proxy.example.com:8080"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := safeProxyForView(tc.raw); got != tc.want || strings.Contains(got, reviewProxyPassword) || strings.Contains(got, "user@") {
				t.Fatalf("safeProxyForView(%q)=%q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestReviewChannelProxyOmissionMatchesAndroidFullPut(t *testing.T) {
	ctx := context.Background()
	secretURL := "http://user:" + reviewProxyPassword + "@proxy.example.com:8080"
	maskedURL := "http://proxy.example.com:8080"
	for _, tc := range []struct {
		name     string
		oldProxy string
		fields   string
		want     string
	}{
		{name: "old Android omission clears credentialed proxy", oldProxy: secretURL, fields: "", want: ""},
		{name: "old Android omission clears ordinary proxy", oldProxy: maskedURL, fields: "", want: ""},
		{name: "explicit false with omitted proxy preserves", oldProxy: secretURL, fields: `"proxy_changed":false,`, want: secretURL},
		{name: "legacy mask echo without changed flag preserves", oldProxy: secretURL, fields: `"proxy":` + strconv.Quote(maskedURL) + `,`, want: secretURL},
		{name: "current unchanged mask with false preserves", oldProxy: secretURL, fields: `"proxy":` + strconv.Quote(maskedURL) + `,"proxy_changed":false,`, want: secretURL},
		{name: "false marker does not discard a different value", oldProxy: secretURL, fields: `"proxy":"http://new-proxy.example.com:8080","proxy_changed":false,`, want: "http://new-proxy.example.com:8080"},
		{name: "explicit empty clears without changed flag", oldProxy: secretURL, fields: `"proxy":"",`, want: ""},
		{name: "explicit edit to mask removes userinfo", oldProxy: secretURL, fields: `"proxy":` + strconv.Quote(maskedURL) + `,"proxy_changed":true,`, want: maskedURL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, h, _ := modelService(t)
			key, err := s.SealKey("synthetic-key")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.PutSetting(ctx, ExecChannelsKey, []StoredChannel{{
				Name: "legacy", BaseURL: "http://gateway.example.com", Proxy: tc.oldProxy, KeySealed: key,
				Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages, API: true}},
			}}); err != nil {
				t.Fatal(err)
			}
			body := `{"name":"legacy","display_name":"Renamed","base_url":"http://gateway.example.com",` +
				tc.fields + `"endpoints":[{"protocol":"anthropic_messages","api":true}]}`
			if code, response := launcherCall(t, h, http.MethodPut, "/api/v1/execution/channels/legacy", body); code != http.StatusOK {
				t.Fatalf("save: %d %s", code, response)
			}
			catalog, err := s.ReadChannelCatalog(ctx)
			if err != nil || len(catalog) != 1 {
				t.Fatalf("catalog=%+v err=%v", catalog, err)
			}
			if catalog[0].Proxy != tc.want {
				t.Fatalf("stored proxy=%q, want %q", catalog[0].Proxy, tc.want)
			}
		})
	}
}

func TestReviewChannelEditPreservesMaskedHistoricalProxy(t *testing.T) {
	s, h, _ := modelService(t)
	ctx := context.Background()
	secretURL := "http://user:" + reviewProxyPassword + "@proxy.example.com:8080"
	key, err := s.SealKey("synthetic-key")
	if err != nil {
		t.Fatal(err)
	}
	ch := StoredChannel{Name: "legacy", DisplayName: "Old", BaseURL: "http://gateway.example.com", Proxy: secretURL,
		KeySealed: key,
		Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages, API: true}}}
	if err := s.PutSetting(ctx, ExecChannelsKey, []StoredChannel{ch}); err != nil {
		t.Fatal(err)
	}

	// The settings view masks userinfo; the editor sends that host-only value back on an unrelated name edit.
	body := `{"name":"legacy","display_name":"New","base_url":"http://gateway.example.com","proxy":"http://proxy.example.com:8080",` +
		`"proxy_changed":false,"endpoints":[{"protocol":"anthropic_messages","api":true}]}`
	if code, response := launcherCall(t, h, http.MethodPut, "/api/v1/execution/channels/legacy", body); code != http.StatusOK {
		t.Fatalf("edit unrelated field: %d %s", code, response)
	}
	catalog, err := s.ReadChannelCatalog(ctx)
	if err != nil || len(catalog) != 1 {
		t.Fatalf("catalog=%+v err=%v", catalog, err)
	}
	if catalog[0].Proxy != secretURL {
		t.Fatalf("stored proxy changed to %q, want preserved %q", catalog[0].Proxy, secretURL)
	}

	// Old clients can echo a protocol-relative mask. It is recognized before proxy validation and preserves the
	// stored value even when the mask itself is not a supported proxy URL spelling.
	relative := "//user:" + reviewProxyPassword + "@proxy.example.com:8080"
	relativeView := "//proxy.example.com:8080"
	if err := s.PutSetting(ctx, ExecChannelsKey, []StoredChannel{
		{Name: "legacy", BaseURL: "http://gateway.example.com", Proxy: secretURL, KeySealed: key,
			Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages, API: true}}},
		{Name: "relative", BaseURL: "http://gateway.example.com", Proxy: relative, KeySealed: key,
			Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages, API: true}}},
	}); err != nil {
		t.Fatal(err)
	}
	body = `{"name":"relative","display_name":"Relative","base_url":"http://gateway.example.com","proxy":"` + relativeView + `",` +
		`"endpoints":[{"protocol":"anthropic_messages","api":true}]}`
	if code, response := launcherCall(t, h, http.MethodPut, "/api/v1/execution/channels/relative", body); code != http.StatusOK {
		t.Fatalf("echo protocol-relative mask: %d %s", code, response)
	}
	catalog, _ = s.ReadChannelCatalog(ctx)
	var relativeChannel *StoredChannel
	for i := range catalog {
		if catalog[i].Name == "relative" {
			relativeChannel = &catalog[i]
		}
	}
	if relativeChannel == nil || relativeChannel.Proxy != relative {
		t.Fatalf("relative stored proxy=%#v, want %q", relativeChannel, relative)
	}

	// An old client's explicit empty string clears the proxy even without proxy_changed.
	body = `{"name":"relative","display_name":"Relative","base_url":"http://gateway.example.com","proxy":"",` +
		`"endpoints":[{"protocol":"anthropic_messages","api":true}]}`
	if code, response := launcherCall(t, h, http.MethodPut, "/api/v1/execution/channels/relative", body); code != http.StatusOK {
		t.Fatalf("old client explicit clear: %d %s", code, response)
	}
	catalog, _ = s.ReadChannelCatalog(ctx)
	for _, c := range catalog {
		if c.Name == "relative" && c.Proxy != "" {
			t.Fatalf("old client clear left proxy=%q", c.Proxy)
		}
	}

	// An explicit edit to the same host-only spelling removes userinfo rather than preserving the credential.
	body = `{"name":"legacy","display_name":"New","base_url":"http://gateway.example.com","proxy":"http://proxy.example.com:8080",` +
		`"proxy_changed":true,"endpoints":[{"protocol":"anthropic_messages","api":true}]}`
	if code, response := launcherCall(t, h, http.MethodPut, "/api/v1/execution/channels/legacy", body); code != http.StatusOK {
		t.Fatalf("explicit host-only proxy edit: %d %s", code, response)
	}
	catalog, _ = s.ReadChannelCatalog(ctx)
	if catalog[0].Proxy != "http://proxy.example.com:8080" {
		t.Fatalf("proxy=%q after explicit host-only edit", catalog[0].Proxy)
	}
	// Restore the historical credentialed value for the explicit-clear case below.
	if err := s.PutSetting(ctx, ExecChannelsKey, []StoredChannel{{Name: "legacy", BaseURL: "http://gateway.example.com", Proxy: secretURL,
		KeySealed: key,
		Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages, API: true}}}}); err != nil {
		t.Fatal(err)
	}

	// An explicit empty proxy clears the historical credentials.
	body = `{"name":"legacy","display_name":"New","base_url":"http://gateway.example.com","proxy":"",` +
		`"proxy_changed":true,"endpoints":[{"protocol":"anthropic_messages","api":true}]}`
	if code, response := launcherCall(t, h, http.MethodPut, "/api/v1/execution/channels/legacy", body); code != http.StatusOK {
		t.Fatalf("clear proxy: %d %s", code, response)
	}
	catalog, _ = s.ReadChannelCatalog(ctx)
	if catalog[0].Proxy != "" {
		t.Fatalf("proxy=%q after explicit clear", catalog[0].Proxy)
	}

	// An explicit new host-only value is accepted and stored.
	body = `{"name":"legacy","display_name":"New","base_url":"http://gateway.example.com","proxy":"http://new-proxy.example:8080",` +
		`"proxy_changed":true,"endpoints":[{"protocol":"anthropic_messages","api":true}]}`
	if code, response := launcherCall(t, h, http.MethodPut, "/api/v1/execution/channels/legacy", body); code != http.StatusOK {
		t.Fatalf("replace proxy: %d %s", code, response)
	}
	catalog, _ = s.ReadChannelCatalog(ctx)
	if catalog[0].Proxy != "http://new-proxy.example:8080" {
		t.Fatalf("proxy=%q after replacement", catalog[0].Proxy)
	}
}

func TestReviewProbe407RedactsBeforeClipping(t *testing.T) {
	password := "credential-prefix-that-must-not-survive"
	target := probeTarget{proxy: "http://user:" + password + "@proxy.example.com:8080"}
	raw := fmt.Sprintf(`{"error":{"message":"%s%s"}}`, strings.Repeat("padding ", 40), password)
	res := &http.Response{StatusCode: http.StatusProxyAuthRequired, Body: io.NopCloser(strings.NewReader(raw))}
	message, _ := target.failure(context.Background(), res, nil)
	if strings.Contains(message, password) || strings.Contains(message, "credential-prefix") {
		t.Fatalf("407 leaked clipped credential: %s", message)
	}
}

func TestReviewJSONEscapedAndEnvironmentProxySecrets(t *testing.T) {
	password := `synthetic&<>password`
	rawProxy := "http://user:" + url.QueryEscape(password) + "@proxy.example.com:8080"
	secrets := netproxy.ProxySecrets(rawProxy)
	joined := strings.Join(secrets, "\n")
	for _, want := range []string{`synthetic\u0026\u003c\u003epassword`, "Basic " + base64.StdEncoding.EncodeToString([]byte("user:"+password))} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing redaction variant %q in %#v", want, secrets)
		}
	}
	for _, key := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy"} {
		t.Setenv(key, rawProxy)
	}
	if got := strings.Join(netproxy.ProxySecrets(""), "\n"); !strings.Contains(got, password) {
		// url.Parse decodes userinfo, so the decoded password must be present as a redaction secret.
		t.Fatalf("inherited environment proxy secrets missing: %#v", got)
	}
}

func TestReviewRollbackNeverRestoresProxyUserinfo(t *testing.T) {
	secret := "http://user:" + reviewProxyPassword + "@proxy.example.com:8080"
	r := execChannelRecords{
		state:    execChannelState{Points: []execChannelPoint{{Revision: 1, Names: []string{"legacy"}}}},
		ledger:   []ledgerChannel{{Point: 1, StoredChannel: StoredChannel{Name: "legacy", Proxy: secret}}},
		launched: []ledgerLauncher{{Point: 1, StoredLauncher: StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "legacy-launcher", Proxy: secret}}}},
	}
	now := time.Now().UTC()
	r.point(now, "save", "next", []StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{Name: "removed", Proxy: secret}}}, nil)
	for _, c := range r.ledger {
		if c.Point != 0 {
			continue // the pre-existing historical point is scrubbed if and when it is restored
		}
		if strings.Contains(c.Proxy, reviewProxyPassword) || strings.Contains(c.Proxy, "user@") {
			t.Fatalf("rollback point retained proxy credentials: %q", c.Proxy)
		}
	}
	catalog, owned, _, _ := r.restore(0, now, nil)
	if len(catalog) != 1 || catalog[0].Proxy != "http://proxy.example.com:8080" {
		t.Fatalf("restored channels=%+v", catalog)
	}
	for _, l := range owned {
		if strings.Contains(l.Proxy, reviewProxyPassword) || strings.Contains(l.Proxy, "user@") {
			t.Fatalf("restored launcher retained proxy credentials: %q", l.Proxy)
		}
	}
}
