package volcvideo

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	testKey    = "ark-test-key-abcdef0123456789"
	tasksPath  = "/api/v3/contents/generations/tasks"
	modelsPath = "/api/v3/models"
)

func manifestBytes(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "persona-extension.json"))
	if err != nil {
		t.Fatal(err)
	}
	return pluginkit.PackagedManifest(raw)
}

// fakeArk answers the Ark endpoints the extension calls and records what it was asked.
type fakeArk struct {
	mu         sync.Mutex
	creates    int
	gets       int
	models     int
	createRaw  []byte
	auth       []string
	createCode int
	createBody string
	modelCode  int
	modelBody  string
	getBodies  []string // one per GET, the last repeating
}

func (f *fakeArk) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	switch {
	case r.Method == http.MethodPost && r.URL.Path == tasksPath:
		f.creates++
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r.Body)
		f.createRaw = buf.Bytes()
		if f.createCode != 0 {
			w.WriteHeader(f.createCode)
			_, _ = w.Write([]byte(f.createBody))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"cgt-1","status":"queued"}`))
	case r.Method == http.MethodGet && r.URL.Path == modelsPath:
		f.models++
		if f.modelCode != 0 {
			w.WriteHeader(f.modelCode)
			_, _ = w.Write([]byte(f.modelBody))
			return
		}
		_, _ = w.Write([]byte(`{"items":[],"total":0}`))
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, tasksPath+"/"):
		f.gets++
		body := `{"id":"cgt-1","status":"running"}`
		if len(f.getBodies) > 0 {
			body = f.getBodies[min(f.gets-1, len(f.getBodies)-1)]
		}
		_, _ = w.Write([]byte(body))
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeArk) setGets(bodies ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getBodies = bodies
}

func (f *fakeArk) counts() (creates, gets, models int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.creates, f.gets, f.models
}

// seen is what the service was sent, for the test's assertions (under the same lock the handler uses).
func (f *fakeArk) seen() (auth []string, createRaw []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.auth...), append([]byte(nil), f.createRaw...)
}

type harness struct {
	host   *exttest.Host
	plugin *Plugin
	ark    *fakeArk
	logs   *bytes.Buffer
}

func newHarness(t *testing.T, cfg map[string]any, secret string) *harness {
	t.Helper()
	f := &fakeArk{}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	t.Setenv(EnvService, srv.URL)
	var raw json.RawMessage
	if cfg != nil {
		b, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		raw = b
	}
	logs := &bytes.Buffer{}
	pl := New(log.New(logs, "", 0))
	manifest := manifestBytes(t)
	h := exttest.StartWith(t, manifest, exttest.Serve(t, Program("0.1.1", manifest, pl)), func(p *wire.InitializeParams) {
		p.Config = raw
		p.Hub.Locale = "en"
		if secret != "" {
			p.Secrets = map[string]string{SecretKey: secret}
		}
	})
	return &harness{host: h, plugin: pl, ark: f, logs: logs}
}

func fastPoll(t *testing.T) {
	t.Helper()
	old := pollInterval
	pollInterval = time.Millisecond
	t.Cleanup(func() { pollInterval = old })
}

func callText(t *testing.T, h *harness, method string, params any) (string, error) {
	t.Helper()
	var res wire.MCPToolCallResult
	err := h.host.Call(method, params, &res)
	return res.Text, err
}

func doGenerate(t *testing.T, h *harness, args map[string]any) (string, error) {
	t.Helper()
	return callText(t, h, "mcp_tools.do", map[string]any{
		"contribution": ToolGenerate, "args": args, "request_id": "req-1",
	})
}

func callCheck(t *testing.T, h *harness, args map[string]any) (string, error) {
	t.Helper()
	return callText(t, h, "mcp_tools.call", map[string]any{"contribution": ToolCheck, "args": args})
}

func codeOf(err error) string {
	var e *ext.Error
	if errors.As(err, &e) {
		return e.Code
	}
	if err == nil {
		return ""
	}
	return err.Error()
}

func renderPage(t *testing.T, h *harness, action string) *wire.View {
	t.Helper()
	params := map[string]any{
		"contribution": StatusPage, "placement": wire.PlacementExtensionPage,
		"size": wire.SizeFull, "ui_version": 14, "locale": "en",
	}
	method := "ui.render"
	if action != "" {
		method = "ui.action"
		params["action"] = action
	}
	if method == "ui.render" {
		var v wire.View
		if err := h.host.Call(method, params, &v); err != nil {
			t.Fatal(err)
		}
		return &v
	}
	var res wire.ActionResult
	if err := h.host.Call(method, params, &res); err != nil {
		t.Fatal(err)
	}
	if res.View == nil {
		t.Fatal("the action drew no page")
	}
	return res.View
}

func viewJSON(t *testing.T, v *wire.View) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestManifestMatchesTheCode(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "persona-extension.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifest := pluginkit.PackagedManifest(raw)
	if err := wire.ValidateJSON("Manifest", manifest); err != nil {
		t.Fatal(err)
	}
	var m wire.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	if m.ID != ExtensionID || m.Version != "0.1.1" {
		t.Fatalf("id %q version %q", m.ID, m.Version)
	}
	if !m.SettingsCheck {
		t.Fatal("settings_check is off")
	}
	if len(m.Secrets) != 1 || m.Secrets[0].Name != SecretKey || !m.Secrets[0].Required || string(m.Secrets[0].Hint) != `"last4"` {
		t.Fatalf("secrets %+v", m.Secrets)
	}
	if m.Permissions == nil || !slices.Contains(m.Permissions.Network, "ark.cn-beijing.volces.com") ||
		!slices.Contains(m.Permissions.Network, "config:service_url") {
		t.Fatalf("network %v", m.Permissions)
	}
	tools := m.Contributes.McpTools
	if len(tools) != 2 {
		t.Fatalf("mcp_tools %+v", tools)
	}
	want := map[wire.MCPToolName]string{ToolGenerate: wire.MCPToolAccessWrite, ToolCheck: wire.MCPToolAccessRead}
	for _, tool := range tools {
		access, ok := want[tool.ID]
		if !ok {
			t.Fatalf("unexpected tool %q", tool.ID)
		}
		if !strings.HasPrefix(string(tool.ID), "volcvideo_") || !strings.HasPrefix(string(tool.ID), strings.ReplaceAll(ExtensionID, "-", "")+"_") {
			t.Errorf("tool %q does not start with the extension's prefix", tool.ID)
		}
		if tool.Access != access {
			t.Errorf("%s access %q, want %q", tool.ID, tool.Access, access)
		}
		if strings.TrimSpace(tool.Description) == "" {
			t.Errorf("%s has no description", tool.ID)
		}
		var schema map[string]any
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil || schema["type"] != "object" {
			t.Errorf("%s input_schema is not a JSON Schema object: %v", tool.ID, err)
		}
		if schema["additionalProperties"] != false {
			t.Errorf("%s input_schema does not refuse unknown fields", tool.ID)
		}
	}
	if len(m.Contributes.UI) != 1 || m.Contributes.UI[0].ID != StatusPage || m.Contributes.UI[0].Placement != wire.PlacementExtensionPage {
		t.Fatalf("ui %+v", m.Contributes.UI)
	}
	if m.Configuration == nil {
		t.Fatal("no configuration")
	}
	var form struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(m.Configuration, &form); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"model", "resolution", "ratio", "duration", "generate_audio", "service_url", "wait_seconds"} {
		if _, ok := form.Properties[key]; !ok {
			t.Errorf("configuration has no %q", key)
		}
	}

	// The l10n translations carry the same keys in every language.
	read := func(lang string) map[string]any {
		raw, err := os.ReadFile(filepath.Join("..", "..", "l10n", lang+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	base := read("en")
	for _, lang := range []string{"zh-Hans", "ja"} {
		other := read(lang)
		if missing, extra := keyDiff(base, other), keyDiff(other, base); len(missing) > 0 || len(extra) > 0 {
			t.Errorf("l10n/%s.json: missing %v, extra %v", lang, missing, extra)
		}
	}
	if base["name"] == "" || base["description"] == "" {
		t.Fatal("l10n/en.json has no name or description")
	}
}

func keyDiff(a, b map[string]any) []string {
	var out []string
	for k, av := range a {
		bv, ok := b[k]
		if !ok {
			out = append(out, k)
			continue
		}
		am, aok := av.(map[string]any)
		bm, bok := bv.(map[string]any)
		if aok && bok {
			for _, kk := range keyDiff(am, bm) {
				out = append(out, k+"."+kk)
			}
		}
	}
	return out
}

func TestConformance(t *testing.T) {
	manifest := manifestBytes(t)
	exttest.Check(t, manifest, exttest.Serve(t, Program("0.1.1", manifest, New(log.New(os.Stderr, "", 0)))))
	exttest.CheckMCPTools(t, manifest, exttest.Serve(t, Program("0.1.1", manifest, New(log.New(os.Stderr, "", 0)))))
}

func TestGenerateSucceeds(t *testing.T) {
	fastPoll(t)
	h := newHarness(t, map[string]any{"duration": 5, "wait_seconds": 2}, testKey)
	h.ark.setGets(
		`{"id":"cgt-1","model":"doubao-seedance-2-5-260628","status":"running"}`,
		`{"id":"cgt-1","model":"doubao-seedance-2-5-260628","status":"succeeded","content":{"video_url":"https://tos.example/out.mp4?X-Tos-Signature=sig"}}`,
	)
	text, err := doGenerate(t, h, map[string]any{"prompt": "a red kite over a grey sea", "fps": 24, "generate_audio": true, "seed": 3})
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if !strings.Contains(text, "https://tos.example/out.mp4?X-Tos-Signature=sig") || !strings.Contains(text, "cgt-1") {
		t.Fatalf("text %q", text)
	}
	creates, gets, _ := h.ark.counts()
	if creates != 1 || gets < 2 {
		t.Fatalf("creates %d, gets %d", creates, gets)
	}
	auth, createRaw := h.ark.seen()
	if len(auth) == 0 || auth[0] != "Bearer "+testKey {
		t.Fatalf("Authorization %v", auth)
	}
	var body map[string]any
	if err := json.Unmarshal(createRaw, &body); err != nil {
		t.Fatal(err)
	}
	if body["model"] != "doubao-seedance-2-5-260628" || body["duration"] != float64(5) || body["resolution"] != "720p" || body["ratio"] != "16:9" {
		t.Fatalf("create body %#v", body)
	}
	if _, ok := body["fps"]; ok {
		t.Fatal("fps is not an Ark request field but was sent")
	}
	if body["generate_audio"] != true || body["seed"] != float64(3) {
		t.Fatalf("create body %#v", body)
	}
	content := body["content"].([]any)[0].(map[string]any)
	if content["text"] != "a red kite over a grey sea" {
		t.Fatalf("content %#v", content)
	}
	page := viewJSON(t, renderPage(t, h, ""))
	if !strings.Contains(page, "a red kite over a grey sea") || !strings.Contains(page, "https://tos.example/out.mp4") {
		t.Fatalf("page %s", page)
	}
	if strings.Contains(h.logs.String(), testKey) {
		t.Fatal("the key is in the log")
	}
}

func TestGenerateFailedIsRedacted(t *testing.T) {
	fastPoll(t)
	h := newHarness(t, map[string]any{"wait_seconds": 2}, testKey)
	h.ark.setGets(`{"id":"cgt-1","status":"failed","error":{"code":"BadShot","message":"refused ` + testKey + ` for https://tos.example/v.mp4?X-Tos-Signature=SECRET"}}`)
	_, err := doGenerate(t, h, map[string]any{"prompt": "x"})
	if code := codeOf(err); code != "task_failed" {
		t.Fatalf("code %q (%v)", code, err)
	}
	if strings.Contains(err.Error(), testKey) || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("the tool error leaks: %q", err.Error())
	}
	page := viewJSON(t, renderPage(t, h, ""))
	if strings.Contains(page, testKey) || strings.Contains(page, "SECRET") {
		t.Fatalf("the page leaks: %s", page)
	}
	if !strings.Contains(page, "BadShot") && !strings.Contains(page, "failed") {
		t.Fatalf("the page does not show the failure: %s", page)
	}
}

func TestGenerateServiceFailures(t *testing.T) {
	cases := []struct {
		status int
		body   string
		code   string
	}{
		{http.StatusUnauthorized, `{"error":{"code":"AuthenticationError","message":"bad ` + testKey + ` https://x/y?s=1"}}`, "key_rejected"},
		{http.StatusTooManyRequests, `{"error":{"code":"RateLimit","message":"slow down"}}`, "rate_limited"},
		{http.StatusInternalServerError, `{"error":{"code":"Internal","message":"boom"}}`, "service_unavailable"},
		{http.StatusBadRequest, `{"error":{"code":"InvalidParameter","message":"bad duration"}}`, "request_refused"},
	}
	for _, tc := range cases {
		t.Run(http.StatusText(tc.status)+tc.code, func(t *testing.T) {
			h := newHarness(t, map[string]any{"wait_seconds": 0}, testKey)
			h.ark.mu.Lock()
			h.ark.createCode = tc.status
			h.ark.createBody = tc.body
			h.ark.mu.Unlock()
			_, err := doGenerate(t, h, map[string]any{"prompt": "x"})
			if code := codeOf(err); code != tc.code {
				t.Fatalf("code %q (%v), want %q", code, err, tc.code)
			}
			if strings.Contains(err.Error(), testKey) || strings.Contains(err.Error(), "?s=1") {
				t.Fatalf("the error leaks: %q", err.Error())
			}
		})
	}
}

func TestMalformedAnswerIsBadResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html>` + testKey + `</html>`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv(EnvService, srv.URL)
	manifest := manifestBytes(t)
	logs := &bytes.Buffer{}
	pl := New(log.New(logs, "", 0))
	h := exttest.StartWith(t, manifest, exttest.Serve(t, Program("0.1.1", manifest, pl)), func(p *wire.InitializeParams) {
		p.Config = json.RawMessage(`{"wait_seconds":0}`)
		p.Hub.Locale = "en"
		p.Secrets = map[string]string{SecretKey: testKey}
	})
	var res wire.MCPToolCallResult
	err := h.Call("mcp_tools.do", map[string]any{
		"contribution": ToolGenerate, "args": map[string]any{"prompt": "x"}, "request_id": "r",
	}, &res)
	if code := codeOf(err); code != "bad_response" {
		t.Fatalf("code %q (%v)", code, err)
	}
	if strings.Contains(err.Error(), testKey) {
		t.Fatalf("the error leaks the key: %q", err.Error())
	}
}

func TestGenerateRejectsInvalidArgumentsOffline(t *testing.T) {
	h := newHarness(t, map[string]any{"wait_seconds": 0}, testKey)
	cases := map[string]map[string]any{
		"unknown field":     {"prompt": "x", "bogus": 1},
		"empty prompt":      {"prompt": "   "},
		"long prompt":       {"prompt": strings.Repeat("字", 2001)},
		"unknown model":     {"prompt": "x", "model": "doubao-seedance-9-9"},
		"bad resolution":    {"prompt": "x", "resolution": "4k"},
		"bad ratio":         {"prompt": "x", "ratio": "2:1"},
		"duration too long": {"prompt": "x", "duration": 99},
		"duration zero":     {"prompt": "x", "duration": 0},
		"fps 30":            {"prompt": "x", "fps": 30},
		"seed negative":     {"prompt": "x", "seed": -1},
		"2.0 at 1080p":      {"prompt": "x", "model": "doubao-seedance-2-0-260128", "resolution": "1080p"},
		"audio on 1.0":      {"prompt": "x", "model": "doubao-seedance-1-0-pro-fast-251015", "generate_audio": true},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := doGenerate(t, h, args)
			if code := codeOf(err); code != "invalid_params" {
				t.Fatalf("code %q (%v)", code, err)
			}
			if creates, gets, models := h.ark.counts(); creates != 0 || gets != 0 || models != 0 {
				t.Fatalf("invalid arguments reached the service: creates %d gets %d models %d", creates, gets, models)
			}
		})
	}
}

func TestNotConfigured(t *testing.T) {
	h := newHarness(t, map[string]any{"wait_seconds": 0}, "")
	if _, err := doGenerate(t, h, map[string]any{"prompt": "x"}); codeOf(err) != "not_configured" {
		t.Fatalf("generate: %v", err)
	}
	if _, err := callCheck(t, h, map[string]any{"id": "cgt-1"}); codeOf(err) != "not_configured" {
		t.Fatalf("check: %v", err)
	}
	page := viewJSON(t, renderPage(t, h, ""))
	if !strings.Contains(page, "No API key yet") || !strings.Contains(page, "https://console.volcengine.com/ark") {
		t.Fatalf("page %s", page)
	}
}

func TestCheckTask(t *testing.T) {
	h := newHarness(t, map[string]any{"wait_seconds": 0}, testKey)
	h.ark.setGets(
		`{"id":"cgt-1","model":"doubao-seedance-2-5-260628","status":"running"}`,
		`{"id":"cgt-1","model":"doubao-seedance-2-5-260628","status":"succeeded","content":{"video_url":"https://cdn.example/v.mp4?token=1"}}`,
	)
	text, err := callCheck(t, h, map[string]any{"id": "cgt-1"})
	if err != nil || !strings.Contains(text, "still running") {
		t.Fatalf("first check %q, %v", text, err)
	}
	text, err = callCheck(t, h, map[string]any{"id": "cgt-1"})
	if err != nil || !strings.Contains(text, "https://cdn.example/v.mp4?token=1") {
		t.Fatalf("second check %q, %v", text, err)
	}
	gets := 0
	h.ark.mu.Lock()
	gets = h.ark.gets
	h.ark.mu.Unlock()
	if _, err := callCheck(t, h, map[string]any{"id": "bad/id"}); codeOf(err) != "invalid_params" {
		t.Fatalf("a bad id: %v", err)
	}
	if _, err := callCheck(t, h, map[string]any{}); codeOf(err) != "invalid_params" {
		t.Fatalf("an empty id: %v", err)
	}
	h.ark.mu.Lock()
	defer h.ark.mu.Unlock()
	if h.ark.gets != gets {
		t.Fatalf("a bad id reached the service: %d reads, was %d", h.ark.gets, gets)
	}
}

func TestSettingsCheck(t *testing.T) {
	t.Run("good key", func(t *testing.T) {
		h := newHarness(t, nil, testKey)
		var res wire.SettingsCheckResult
		if err := h.host.Call("settings.check", map[string]any{"config": map[string]any{}, "secrets": map[string]string{SecretKey: testKey}}, &res); err != nil {
			t.Fatal(err)
		}
		if !res.Ok {
			t.Fatalf("refused: %+v", res)
		}
		if _, _, models := h.ark.counts(); models != 1 {
			t.Fatalf("model reads %d", models)
		}
	})
	t.Run("refused key", func(t *testing.T) {
		h := newHarness(t, nil, testKey)
		h.ark.mu.Lock()
		h.ark.modelCode = http.StatusUnauthorized
		h.ark.modelBody = `{"error":{"code":"AuthenticationError","message":"bad ` + testKey + ` see https://x/y?s=1"}}`
		h.ark.mu.Unlock()
		var res wire.SettingsCheckResult
		if err := h.host.Call("settings.check", map[string]any{"config": map[string]any{}, "secrets": map[string]string{SecretKey: testKey}}, &res); err != nil {
			t.Fatal(err)
		}
		if res.Ok || !strings.Contains(res.Error, "API key") || strings.Contains(res.Error, testKey) {
			t.Fatalf("result %+v", res)
		}
	})
	t.Run("invalid configuration", func(t *testing.T) {
		h := newHarness(t, nil, testKey)
		var res wire.SettingsCheckResult
		if err := h.host.Call("settings.check", map[string]any{
			"config":  map[string]any{"model": "doubao-seedance-2-0-260128", "resolution": "1080p", "duration": 5},
			"secrets": map[string]string{SecretKey: testKey},
		}, &res); err != nil {
			t.Fatal(err)
		}
		if res.Ok || !strings.Contains(res.Error, "settings are invalid") {
			t.Fatalf("result %+v", res)
		}
		if _, _, models := h.ark.counts(); models != 0 {
			t.Fatal("an invalid configuration was sent to the service")
		}
	})
	t.Run("no key", func(t *testing.T) {
		h := newHarness(t, nil, testKey)
		var res wire.SettingsCheckResult
		if err := h.host.Call("settings.check", map[string]any{"config": map[string]any{}, "secrets": map[string]string{}}, &res); err != nil {
			t.Fatal(err)
		}
		if !res.Ok {
			t.Fatalf("result %+v", res)
		}
		if _, _, models := h.ark.counts(); models != 0 {
			t.Fatal("an empty key was checked")
		}
	})
}

func TestToolRoutes(t *testing.T) {
	h := newHarness(t, nil, testKey)
	var described wire.MCPToolDescribeResult
	if err := h.host.Call("mcp_tools.describe", map[string]any{
		"contribution": ToolGenerate, "args": map[string]any{"prompt": "a kite", "duration": 6},
	}, &described); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(described.Summary, "a kite") || !strings.Contains(described.Summary, "6") {
		t.Fatalf("summary %q", described.Summary)
	}
	if _, err := callText(t, h, "mcp_tools.describe", map[string]any{"contribution": ToolCheck}); codeOf(err) != "unsupported" {
		t.Fatalf("describe of a read tool: %v", err)
	}
	if _, err := callText(t, h, "mcp_tools.call", map[string]any{"contribution": ToolGenerate}); codeOf(err) != "unsupported" {
		t.Fatalf("call of a write tool: %v", err)
	}
	if _, err := callText(t, h, "mcp_tools.call", map[string]any{"contribution": "no_such_tool"}); codeOf(err) != wire.ErrorCodeNoContribution {
		t.Fatalf("an unknown tool: %v", err)
	}
	if _, err := callText(t, h, "mcp_tools.do", map[string]any{"contribution": "no_such_tool", "request_id": "r"}); codeOf(err) != wire.ErrorCodeNoContribution {
		t.Fatalf("do of an unknown tool: %v", err)
	}
}

func TestWaitZeroAnswersQueued(t *testing.T) {
	h := newHarness(t, map[string]any{"wait_seconds": 0}, testKey)
	text, err := doGenerate(t, h, map[string]any{"prompt": "x"})
	if err != nil || !strings.Contains(text, "queued") {
		t.Fatalf("text %q, %v", text, err)
	}
	if _, gets, _ := h.ark.counts(); gets != 0 {
		t.Fatalf("a no-wait call read the task %d times", gets)
	}
}

func TestWaitTimeoutAnswersRunning(t *testing.T) {
	fastPoll(t)
	h := newHarness(t, map[string]any{"wait_seconds": 1}, testKey)
	h.ark.setGets(`{"id":"cgt-1","model":"doubao-seedance-2-5-260628","status":"running"}`)
	began := time.Now()
	text, err := doGenerate(t, h, map[string]any{"prompt": "x"})
	if err != nil || !strings.Contains(text, "still running") {
		t.Fatalf("text %q, %v", text, err)
	}
	if took := time.Since(began); took > 4*time.Second {
		t.Fatalf("waited %s", took)
	}
	page := viewJSON(t, renderPage(t, h, ""))
	if !strings.Contains(page, "running") {
		t.Fatalf("page %s", page)
	}
}

func TestPageCheckLogsAreRedacted(t *testing.T) {
	h := newHarness(t, nil, testKey)
	h.ark.mu.Lock()
	h.ark.modelCode = http.StatusUnauthorized
	h.ark.modelBody = `{"error":{"code":"AuthenticationError","message":"bad ` + testKey + ` https://tos.example/v?X-Tos-Signature=SECRET"}}`
	h.ark.mu.Unlock()
	renderPage(t, h, "check")
	logs := h.logs.String()
	if !strings.Contains(logs, "key check failed") {
		t.Fatalf("the check failure was not logged: %q", logs)
	}
	if strings.Contains(logs, testKey) || strings.Contains(logs, "SECRET") {
		t.Fatalf("the log leaks: %q", logs)
	}
}

func TestPageRefreshUpdatesTasks(t *testing.T) {
	h := newHarness(t, map[string]any{"wait_seconds": 0}, testKey)
	if _, err := doGenerate(t, h, map[string]any{"prompt": "a kite"}); err != nil {
		t.Fatal(err)
	}
	if page := viewJSON(t, renderPage(t, h, "")); !strings.Contains(page, "queued") {
		t.Fatalf("page %s", page)
	}
	h.ark.setGets(`{"id":"cgt-1","model":"doubao-seedance-2-5-260628","status":"succeeded","content":{"video_url":"https://cdn.example/v.mp4?token=2"}}`)
	page := viewJSON(t, renderPage(t, h, "refresh"))
	if !strings.Contains(page, "https://cdn.example/v.mp4?token=2") || !strings.Contains(page, "succeeded") {
		t.Fatalf("page %s", page)
	}
}

func TestBadConfigRefusesWithItsReason(t *testing.T) {
	h := newHarness(t, map[string]any{"model": "doubao-seedance-2-0-260128", "resolution": "1080p", "wait_seconds": 0}, testKey)
	if _, err := doGenerate(t, h, map[string]any{"prompt": "x"}); codeOf(err) != "invalid_config" {
		t.Fatalf("code %q (%v)", codeOf(err), err)
	}
	if creates, _, _ := h.ark.counts(); creates != 0 {
		t.Fatal("an invalid saved configuration reached the service")
	}
	page := viewJSON(t, renderPage(t, h, ""))
	if !strings.Contains(page, "settings are invalid") {
		t.Fatalf("page %s", page)
	}
}
