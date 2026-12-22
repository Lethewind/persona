package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestSetupGuideManifest(t *testing.T) {
	for name, raw := range map[string][]byte{"author": authorManifest, "packaged": manifest} {
		var m wire.Manifest
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		if about.Version != "0.2.0" || !m.SettingsCheck {
			t.Fatalf("%s: version %s, settings_check %v", name, about.Version, m.SettingsCheck)
		}
		g := m.SetupGuide
		if g == nil || strings.TrimSpace(g.Title) == "" || utf8.RuneCountInString(g.Title) > 120 || utf8.RuneCountInString(g.Summary) > 500 {
			t.Fatalf("%s: setup_guide %+v", name, g)
		}
		if len(g.Steps) != 4 {
			t.Fatalf("%s: %d steps", name, len(g.Steps))
		}
		var links []string
		for i, s := range g.Steps {
			if strings.TrimSpace(s.Title) == "" || utf8.RuneCountInString(s.Title) > 120 || strings.TrimSpace(s.Description) == "" || utf8.RuneCountInString(s.Description) > 1000 || utf8.RuneCountInString(s.LinkLabel) > 80 {
				t.Fatalf("%s: step %d %+v", name, i+1, s)
			}
			if (s.URL == "") != (s.LinkLabel == "") {
				t.Fatalf("%s: step %d has a link without its label or the other way round", name, i+1)
			}
			if s.URL == "" {
				continue
			}
			u, err := url.Parse(s.URL)
			if err != nil || u.Scheme != "https" || u.Host != "cursor.com" || u.User != nil || strings.ContainsAny(s.URL, " \\") {
				t.Fatalf("%s: step %d url %q", name, i+1, s.URL)
			}
			links = append(links, s.URL)
		}
		if strings.Join(links, " ") != dashboardURL+" "+dashboardURL+" "+docsURL {
			t.Fatalf("%s: links %v", name, links)
		}
		if !strings.Contains(g.Summary, "v1") || !strings.Contains(g.Steps[0].Description, "Fine-grained") || !strings.Contains(g.Steps[0].Description, "Service Account") {
			t.Fatalf("%s: the guide must name API v1 and the key kinds: %+v", name, g)
		}
		if !strings.Contains(g.Steps[2].Description, "GET /v1/me") || !strings.Contains(g.Steps[2].Title, "Cursor API Key") || strings.Contains(string(raw), "/v0/") {
			t.Fatalf("step 3 must say where to paste the key and that saving checks it: %+v", g.Steps[2])
		}
		sec := m.Secrets[0]
		if sec.Section != "connection" || string(sec.Hint) != `"last4"` || !strings.Contains(sec.Description, "GET /v1/me") {
			t.Fatalf("%s: secret %+v", name, sec)
		}
	}
	var src struct {
		Engines       map[string]any `json:"engines"`
		Configuration struct {
			Properties map[string]struct {
				Section string `json:"section"`
			} `json:"properties"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(authorManifest, &src); err != nil {
		t.Fatal(err)
	}
	if src.Configuration.Properties["proxy"].Section != "advanced" {
		t.Fatal("proxy belongs in the advanced section")
	}
	// setup_guide and secret sections arrived in nwverse/persona#18435; older hubs refuse the manifest without a floor.
	if p, _ := src.Engines["persona"].(string); p < ">=202611291340" {
		t.Fatalf("engines.persona %q is below the setup guide's hub", p)
	}
}

func check(t *testing.T, a *app, params map[string]any) wire.SettingsCheckResult {
	t.Helper()
	raw, _ := json.Marshal(params)
	h := program(a).Namespaces["settings"]
	if h == nil {
		t.Fatal("no settings namespace")
	}
	out, err := h(t.Context(), "check", raw)
	if err != nil {
		t.Fatal(err)
	}
	res, ok := out.(wire.SettingsCheckResult)
	if !ok {
		t.Fatalf("%T", out)
	}
	data, _ := json.Marshal(res)
	if err := wire.ValidateJSON("SettingsCheckResult", data); err != nil {
		t.Fatal(err)
	}
	return res
}

// noLeak fails when text carries the key, its Bearer header, its Basic token, a 6-character prefix or suffix of any,
// or a secret.
func noLeak(t *testing.T, text, key string, more ...string) {
	t.Helper()
	for _, s := range append([]string{key, "Bearer " + key, basicToken(key)}, more...) {
		parts := []string{s}
		if len(s) >= 6 {
			parts = append(parts, s[:6], s[len(s)-6:])
		}
		for _, p := range parts {
			if p != "" && strings.Contains(text, p) {
				t.Fatalf("leaked %q in %q", p, text)
			}
		}
	}
}

func TestSettingsCheck(t *testing.T) {
	f := newFakeCursor(t)
	a := f.app("")
	cfg := map[string]any{"default_model": "", "default_ref": "", "default_auto_create_pr": true, "proxy": ""}

	if res := check(t, a, map[string]any{"config": cfg, "secrets": map[string]string{"api_key": testKey}}); !res.Ok {
		t.Fatalf("good key: %+v", res)
	}
	reqs := f.reqs()
	if len(reqs) != 1 || reqs[0].Method != "GET" || reqs[0].Path != "/v1/me" || reqs[0].Auth != "Bearer "+testKey {
		t.Fatalf("a check is one GET /v1/me with the candidate key: %+v", reqs)
	}
	if c, _ := a.api(); c.key != "" {
		t.Fatal("a check must not replace the running key")
	}

	wrong := "key_wrong_synthetic_value_42"
	res := check(t, a, map[string]any{"config": cfg, "secrets": map[string]string{"api_key": wrong}})
	if res.Ok || !strings.Contains(res.Error, "401/403") || !strings.Contains(res.Error, "无效或已撤销") {
		t.Fatalf("401: %+v", res)
	}
	noLeak(t, res.Error, wrong)
	f.set("GET /v1/me", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"message":"key ` + testKey + ` lacks access"}}`))
	})
	res = check(t, a, map[string]any{"config": cfg, "secrets": map[string]string{"api_key": testKey}})
	if res.Ok || !strings.Contains(res.Error, "401/403") || !strings.Contains(res.Error, "Fine-grained API Key 需要勾选 Cloud Agents API 权限") {
		t.Fatalf("403: %+v", res)
	}
	noLeak(t, res.Error, testKey)
	f.set("GET /v1/me", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"feature_unavailable","message":"Bearer ` + testKey + ` not allowed"}}`))
	})
	res = check(t, a, map[string]any{"config": cfg, "secrets": map[string]string{"api_key": testKey}})
	if res.Ok || !strings.Contains(res.Error, "403 feature_unavailable") {
		t.Fatalf("403 code: %+v", res)
	}
	noLeak(t, res.Error, testKey)
	f.set("GET /v1/me", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"echo ` + testKey + `"}}`))
	})
	res = check(t, a, map[string]any{"config": cfg, "secrets": map[string]string{"api_key": testKey}})
	if res.Ok || !strings.Contains(res.Error, "HTTP 500") {
		t.Fatalf("500: %+v", res)
	}
	noLeak(t, res.Error, testKey)
	f.set("GET /v1/me", nil)

	before := len(f.reqs())
	for _, bad := range []string{"key_synthetic 0123", "key_synthetic\n0123", "key_synthetic\t0123", "key_synthetic\x7f0123"} {
		res := check(t, a, map[string]any{"config": cfg, "secrets": map[string]string{"api_key": bad}})
		if res.Ok || !strings.Contains(res.Error, "空格") {
			t.Fatalf("%q: %+v", bad, res)
		}
		noLeak(t, res.Error, bad)
	}
	if len(f.reqs()) != before {
		t.Fatal("a key with whitespace was sent")
	}

	// Empty key: nothing to try, the page and status ask for one.
	if res := check(t, a, map[string]any{"config": cfg, "secrets": map[string]string{}}); !res.Ok {
		t.Fatalf("no key: %+v", res)
	}
	if res := check(t, a, map[string]any{"config": cfg, "secrets": map[string]string{"api_key": "   "}}); !res.Ok {
		t.Fatalf("blank key: %+v", res)
	}
	if len(f.reqs()) != before {
		t.Fatal("an empty key was sent")
	}

	// Malformed settings never reach the network and never echo the proxy's credentials.
	for _, proxy := range []string{"socks5://user:s3cretpw@proxy.example.com:1080", "http://user:s3cretpw@proxy.example.com/path", "proxy.example.com:3128"} {
		c := map[string]any{"proxy": proxy}
		res := check(t, a, map[string]any{"config": c, "secrets": map[string]string{"api_key": testKey}})
		if res.Ok || !strings.Contains(res.Error, "代理格式不对") {
			t.Fatalf("%s: %+v", proxy, res)
		}
		noLeak(t, res.Error, testKey, "s3cretpw", "user:")
	}
	if res := check(t, a, map[string]any{"config": map[string]any{"default_ref": "main..x"}, "secrets": map[string]string{}}); res.Ok {
		t.Fatal("bad default_ref accepted")
	}
	if res := check(t, a, map[string]any{"config": map[string]any{"default_model": "bad model"}, "secrets": map[string]string{"api_key": testKey}}); res.Ok || !strings.Contains(res.Error, "默认模型") {
		t.Fatalf("bad default_model accepted: %+v", res)
	}
	if len(f.reqs()) != before {
		t.Fatal("a malformed setting reached the network")
	}
}

func TestSettingsCheckProxyFailuresAreRedacted(t *testing.T) {
	f := newFakeCursor(t)
	a := f.app("")
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	dead.Close()
	proxy := strings.Replace(dead.URL, "http://", "http://proxyuser:s3cretpw@", 1)
	res := check(t, a, map[string]any{"config": map[string]any{"proxy": proxy}, "secrets": map[string]string{"api_key": testKey}})
	if res.Ok || !strings.Contains(res.Error, "经代理连不上") {
		t.Fatalf("dead proxy: %+v", res)
	}
	noLeak(t, res.Error, testKey, "s3cretpw", "proxyuser:s3cretpw")
	if len(f.reqs()) != 0 {
		t.Fatal("a dead proxy fell back to a direct connection")
	}
}

func TestSettingsCheckTimeout(t *testing.T) {
	old := checkBudget
	checkBudget = 200 * time.Millisecond
	t.Cleanup(func() { checkBudget = old })
	release := make(chan struct{})
	f := newFakeCursor(t)
	t.Cleanup(func() { close(release) })
	f.set("GET /v1/me", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	a := f.app("")
	start := time.Now()
	res := check(t, a, map[string]any{"config": map[string]any{}, "secrets": map[string]string{"api_key": testKey}})
	if res.Ok || !strings.Contains(res.Error, "8 秒内没连上") || time.Since(start) > 5*time.Second {
		t.Fatalf("timeout: %+v after %v", res, time.Since(start))
	}
	noLeak(t, res.Error, testKey)
}

func TestSettingsCheckOnlyConfigChange(t *testing.T) {
	f := newFakeCursor(t)
	a := f.app(testKey)
	f.srv.Close() // Cursor unreachable: a change of the ordinary settings alone still saves.
	// The hub sends the saved key with every check, also when only the configuration changes.
	for _, cfg := range []map[string]any{
		{"default_model": "composer-2"},
		{"default_ref": "develop", "default_auto_create_pr": false},
		{"default_model": "", "default_ref": "", "default_auto_create_pr": true, "proxy": ""},
	} {
		if res := check(t, a, map[string]any{"config": cfg, "secrets": map[string]string{"api_key": testKey}}); !res.Ok {
			t.Fatalf("%v: %+v", cfg, res)
		}
	}
	// A new proxy changes how the saved key reaches Cursor: it is tried.
	res := check(t, a, map[string]any{"config": map[string]any{"proxy": "http://127.0.0.1:1"}, "secrets": map[string]string{"api_key": testKey}})
	if res.Ok {
		t.Fatal("an unreachable new proxy was saved untried")
	}
	noLeak(t, res.Error, testKey)

	if _, err := program(a).Namespaces["settings"](t.Context(), "other", nil); err == nil {
		t.Fatal("settings.other answered")
	}
	if _, err := program(a).Namespaces["settings"](t.Context(), "check", json.RawMessage(`{"config":`)); err == nil {
		t.Fatal("bad parameters answered")
	}
}

func TestStatusGuide(t *testing.T) {
	f := newFakeCursor(t)
	for _, tc := range []struct {
		key, state string
		guide      bool
	}{{"", "not_configured", true}, {"key_wrong_synthetic_value", "not_signed_in", true}, {testKey, "ok", false}} {
		a := f.app(tc.key)
		if tc.key != "" {
			_, _ = call(t, a, "cursorcloud_me", nil)
		}
		out, err := a.connector(t.Context(), "status", nil)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(out)
		var st wire.ConnectorStatus
		if err := json.Unmarshal(data, &st); err != nil || wire.ValidateJSON("ConnectorStatus", data) != nil {
			t.Fatalf("%s: %v %s", tc.state, err, data)
		}
		if st.State != tc.state || (len(st.Guide) > 0) != tc.guide {
			t.Fatalf("%s: %s", tc.state, data)
		}
		if tc.guide {
			text := strings.Join(st.Guide, "\n")
			if len(st.Guide) < 3 || !strings.Contains(text, "设置 › 扩展 › Cursor Cloud Agents") || !strings.Contains(text, "API Key") || st.GuideURL != dashboardURL {
				t.Fatalf("%s guide: %s", tc.state, data)
			}
			noLeak(t, string(data), tc.key)
		}
	}
}

func TestNotConfiguredViewsGuide(t *testing.T) {
	f := newFakeCursor(t)
	a := f.app("")
	for _, locale := range []string{"en", "zh-Hans"} {
		tx := textsFor(locale)
		if len(tx.setupStep) != 4 || tx.setupTitle == "" || tx.openDashboard == "" || tx.openDocs == "" || tx.setupSteps == "" || tx.setupDetail == "" {
			t.Fatalf("%s: setup texts incomplete", locale)
		}
		for _, contribution := range []string{pageUI, cardUI} {
			v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: contribution, Locale: locale}})
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatal(err)
			}
			links := map[string]string{}
			var text []string
			for _, s := range v.Sections {
				for _, it := range s.Items {
					if it.Type == wire.ComponentLink {
						links[it.URL] = it.Title
					}
					text = append(text, it.Title, it.Detail, it.Text)
				}
			}
			if links[dashboardURL] != tx.openDashboard || links[docsURL] != tx.openDocs {
				t.Fatalf("%s %s links: %v", locale, contribution, links)
			}
			all := strings.Join(text, "\n")
			if !strings.Contains(all, tx.setupTitle) {
				t.Fatalf("%s %s: %s", locale, contribution, all)
			}
			if contribution == pageUI {
				for _, step := range tx.setupStep {
					if !strings.Contains(all, step) {
						t.Fatalf("%s page misses step %q", locale, step)
					}
				}
			}
		}
	}
	if len(f.reqs()) != 0 {
		t.Fatal("the setup views sent a request")
	}
	zh := strings.Join(textsFor("zh-Hans").setupStep, "")
	if !strings.Contains(zh, "设置 › 扩展 › Cursor Cloud Agents") || !strings.Contains(zh, "GET /v1/me") {
		t.Fatal("zh steps must name the settings and the check")
	}
}

// The hub keeps only a connector's tools named <connector id>_… (nwverse/persona server/internal/connector/registry.go
// owned()); any other name is dropped silently, so every tool, agent_tools glob and confirm_always entry must carry it.
func TestToolNamesCarryTheConnectorPrefix(t *testing.T) {
	var m struct {
		Contributes struct {
			Connectors []struct {
				ID            string   `json:"id"`
				AgentTools    []string `json:"agent_tools"`
				ConfirmAlways []string `json:"confirm_always"`
			} `json:"connectors"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(authorManifest, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Contributes.Connectors) != 1 || m.Contributes.Connectors[0].ID != connectorID {
		t.Fatalf("connectors: %+v", m.Contributes.Connectors)
	}
	conn := m.Contributes.Connectors[0]
	prefix := conn.ID + "_"
	var names []string
	for _, tool := range readTools {
		names = append(names, tool.Name)
	}
	for _, tool := range actionTools {
		names = append(names, tool.Name)
	}
	if len(names) != 12 {
		t.Fatalf("%d tools: %v", len(names), names)
	}
	seen := map[string]bool{}
	for _, n := range append(append(names, conn.ConfirmAlways...), conn.AgentTools...) {
		if !strings.HasPrefix(n, prefix) || len(n) == len(prefix) {
			t.Fatalf("%q does not start with %q: the hub would drop it", n, prefix)
		}
	}
	for _, n := range names {
		if seen[n] {
			t.Fatalf("duplicate tool %s", n)
		}
		seen[n] = true
	}
	if len(conn.AgentTools) != 1 || conn.AgentTools[0] != prefix+"*" {
		t.Fatalf("agent_tools: %v", conn.AgentTools)
	}
	for _, n := range conn.ConfirmAlways {
		if !seen[n] {
			t.Fatalf("confirm_always names an unknown tool %s", n)
		}
	}
}
