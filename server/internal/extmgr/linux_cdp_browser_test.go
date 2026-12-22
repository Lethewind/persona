package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func linuxCDPBox(t *testing.T, h *Manager, id string, status proto.Browser, extra func(string, json.RawMessage) (any, error)) (*Machine, func() []browserCallSeen) {
	t.Helper()
	builtin := fakeNodesBuiltin
	ctx, cancel := context.WithCancel(context.Background())
	h2nR, h2nW := io.Pipe()
	n2hR, n2hW := io.Pipe()
	hubSide, nodeSide := rpc.New("h", h2nW), rpc.New("n", n2hW)
	var mu sync.Mutex
	var seen []browserCallSeen
	nodeSide.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		method, params = fakeBuiltinRoute(t, builtin, method, params)
		mu.Lock()
		var p map[string]any
		_ = json.Unmarshal(params, &p)
		seen = append(seen, browserCallSeen{method, p})
		mu.Unlock()
		if extra != nil {
			if out, err := extra(method, params); err != nil || out != nil {
				return out, err
			}
		}
		switch method {
		case "browser.status":
			s := status
			if s.Backend != "" && s.Checked.IsZero() {
				s.Checked = time.Now().UTC()
			}
			return s, nil
		case "browser.call":
			return proto.ComputerResult{Output: json.RawMessage(`{"value":"linux-ok"}`)}, nil
		case "browser.cookies.list":
			return proto.BrowserCookies{Sites: []proto.BrowserCookieSite{{Domain: "example.com", Count: 1}}}, nil
		case "browser.cookies.import":
			cs, _ := p["cookies"].([]any)
			return proto.BrowserCookies{
				Sites:    []proto.BrowserCookieSite{{Domain: "example.com", Count: len(cs)}},
				Imported: len(cs),
			}, nil
		case "browser.cookies.export":
			return proto.BrowserCookieExport{
				Cookies: []proto.BrowserCookie{
					{Name: "linux_sid", Value: "linux-s3cr3t-value", Domain: ".example.com", Path: "/", Secure: true},
				},
			}, nil
		}
		return nil, &rpc.Error{Message: "unknown method " + method}
	}
	go func() { _ = hubSide.Serve(ctx, n2hR) }()
	go func() { _ = nodeSide.Serve(ctx, h2nR) }()
	t.Cleanup(func() { cancel(); _ = h2nW.Close(); _ = n2hW.Close() })
	m := newMachine(h, MachineConfig{ID: id, Name: id})
	m.peer, m.online, m.info = hubSide, true, proto.NodeInfo{
		OS:              "linux",
		Protocol:        nodeproto.Version,
		Capabilities:    nodeproto.Announced,
		BuiltinPrograms: fakeBuiltinPrograms(builtin),
	}
	h.fleetMu.Lock()
	h.machines, h.byID[id] = append(h.machines, m), m
	h.fleetMu.Unlock()
	return m, func() []browserCallSeen {
		mu.Lock()
		defer mu.Unlock()
		return append([]browserCallSeen(nil), seen...)
	}
}

func TestLinuxCDPVisibilityScreenPathAndJobs(t *testing.T) {
	h, _ := extensionTestHub(t)
	ctx := context.Background()
	mux := h.routes()

	unconfigured, _ := linuxCDPBox(t, h, "linux-plain", proto.Browser{}, nil)
	configured, _ := linuxCDPBox(t, h, "linux-cdp", proto.Browser{
		Backend:   CDPBrowserBackend,
		Installed: true,
		SetUp:     true,
		Analytics: "off",
		Ready:     true,
		Version:   "HeadlessChrome/131.0",
	}, nil)

	if err := h.extensions.reg.SetEnabled(ctx, egoExtensionID, true, "test"); err != nil {
		t.Fatal(err)
	}

	// Unconfigured Linux node returns zero proto.Browser{} and stays hidden (no bogus Mac install card).
	if got := h.refreshBrowser(ctx, unconfigured); got != nil {
		t.Fatalf("unconfigured Linux machine must stay hidden, got %+v", got)
	}
	if code, _ := call(t, mux, "GET", "/api/v1/machines/linux-plain/browser", h.cfg.Token, ""); code != 404 {
		t.Fatalf("unconfigured Linux GET /browser = %d, want 404", code)
	}

	// Pre-probe / unconfigured enabled Linux machine must still report Installed+SetUp true (never Mac install card),
	// and disabling it via PUT must return a non-null JSON object (never 200 null).
	if err := h.setExtensionMachine(ctx, egoExtensionID, "linux-plain", true); err != nil {
		t.Fatal(err)
	}
	if pre := h.browserOf(unconfigured); pre == nil || pre.Backend != CDPBrowserBackend || !pre.Installed || !pre.SetUp || pre.Ready || pre.Note == "" {
		t.Fatalf("pre-probe enabled Linux browser = %+v", pre)
	}
	codeDis, outDis := call(t, mux, "PUT", "/api/v1/machines/linux-plain/browser", h.cfg.Token, `{"enabled":false}`)
	if codeDis != 200 || outDis == nil || outDis["enabled"] != false || outDis["backend"] != "cdp" {
		t.Fatalf("disabling unconfigured Linux machine returned %d %+v, want non-null JSON object", codeDis, outDis)
	}

	// PUT on a newly configured Linux node before GET/refresh probes automatically and succeeds without 404.
	codeEn, outEn := call(t, mux, "PUT", "/api/v1/machines/linux-cdp/browser", h.cfg.Token, `{"enabled":true}`)
	if codeEn != 200 || outEn["enabled"] != true || outEn["backend"] != "cdp" || outEn["ready"] != true {
		t.Fatalf("initial PUT linux-cdp browser: %d %+v", codeEn, outEn)
	}

	// Configured Linux CDP node becomes visible with backend=cdp and no ScreenPath until desktop VNC is up.
	got := h.refreshBrowser(ctx, configured)
	if got == nil || got.Backend != CDPBrowserBackend || !got.Ready || got.ScreenPath != "" {
		t.Fatalf("configured Linux browser = %+v", got)
	}

	// Turn on desktop VNC on linux-cdp: ScreenPath appears, while Mac-only portAllowed(5900) stays false.
	h.keepDesktop(configured, proto.Desktop{VNC: true, Port: 5900, Version: "RFB 003.008"}, time.Now())
	code, out := call(t, mux, "PUT", "/api/v1/machines/linux-cdp/browser", h.cfg.Token, `{"enabled":true}`)
	if code != 200 || out["enabled"] != true || out["backend"] != "cdp" || out["screen_path"] != "/screen/linux-cdp" {
		t.Fatalf("PUT linux-cdp browser: %d %+v", code, out)
	}

	// Hub clamps node-spoofed Backend/ScreenPath on Darwin.
	mac, _ := egoMac(t, h, "mac-clamp")
	h.keepBrowser(mac, proto.Browser{Backend: CDPBrowserBackend, ScreenPath: "/screen/evil", Installed: true, SetUp: true, Ready: true}, time.Now())
	if mb := h.browserOf(mac); mb == nil || mb.Backend != "" || mb.ScreenPath != "" {
		t.Fatalf("macOS browser must clamp spoofed Backend/ScreenPath: %+v", mb)
	}
	if h.portAllowed(configured, screenPort) {
		t.Fatal("Linux CDP browser must not open macOS portAllowed extras; desktop.go owns Linux VNC")
	}
	// Report sets ScreenPort from desktop.vnc (true now), and keeps ScreenPort false when VNC is off.
	rep := h.report()
	if !rep.Machines["linux-cdp"].ScreenPort {
		t.Fatal("report should enable ScreenPort when Linux desktop VNC is active")
	}
	h.keepDesktop(configured, proto.Desktop{VNC: false}, time.Now().Add(time.Second))
	rep = h.report()
	if rep.Machines["linux-cdp"].ScreenPort {
		t.Fatal("Linux CDP browser alone must not enable ScreenPort when desktop VNC is off")
	}

	// Mac-only install / open / cancel jobs are cleanly rejected on Linux with 409, localized across all 3 locales.
	for _, action := range []string{"install", "open", "cancel"} {
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			code, out := computerLocaleRequest(t, mux, "POST", "/api/v1/machines/linux-cdp/browser/"+action, "", h.cfg.Token, lang)
			want := i18n.T(lang, "hub-browser.err_linux_cdp_jobs")
			if code != 409 || out["error"] != want {
				t.Fatalf("Linux POST /browser/%s (%s) = %d %+v, want 409 %q", action, lang, code, out, want)
			}
		}
	}

	// Pre-probe unconfigured enabled Linux status note and unreachable CDP probe note are localized across all 3 locales.
	if err := h.setExtensionMachine(ctx, egoExtensionID, "linux-plain", true); err != nil {
		t.Fatal(err)
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		code, out := computerLocaleRequest(t, mux, "GET", "/api/v1/machines/linux-plain/browser", "", h.cfg.Token, lang)
		want := i18n.T(lang, "hub-browser.rpc_linux_cdp_unconfigured")
		if code != 200 || out["note"] != want {
			t.Fatalf("Linux pre-probe GET /browser (%s) = %d %+v, want 200 note %q", lang, code, out, want)
		}
	}
	if err := h.setExtensionMachine(ctx, egoExtensionID, "linux-plain", false); err != nil {
		t.Fatal(err)
	}

	unreachable, _ := linuxCDPBox(t, h, "linux-down", proto.Browser{
		Backend:   CDPBrowserBackend,
		Installed: true,
		SetUp:     true,
		Analytics: "off",
		Ready:     false,
		Note:      "Local Chromium CDP at http://127.0.0.1:9222 is unreachable (dial tcp 127.0.0.1:9222: connect: connection refused). Start Chromium with --remote-debugging-port=9222 --remote-debugging-address=127.0.0.1 and recheck.",
	}, nil)
	if err := h.setExtensionMachine(ctx, egoExtensionID, unreachable.cfg.ID, true); err != nil {
		t.Fatal(err)
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		code, out := computerLocaleRequest(t, mux, "GET", "/api/v1/machines/linux-down/browser", "", h.cfg.Token, lang)
		want := i18n.T(lang, "hub-browser.rpc_linux_cdp_unreachable", i18n.Args{
			"url":    "http://127.0.0.1:9222",
			"detail": "dial tcp 127.0.0.1:9222: connect: connection refused",
			"port":   "9222",
		})
		if code != 200 || out["note"] != want {
			t.Fatalf("Linux unreachable GET /browser (%s) = %d %+v, want 200 note %q", lang, code, out, want)
		}
	}

	// Config schema advertises both darwin and linux.
	if !strings.Contains(string(egoConfigSchema()), `"x-os":["darwin","linux"]`) {
		t.Fatalf("egoConfigSchema missing linux: %s", egoConfigSchema())
	}
}

func TestLinuxOnlyFleetExposesBrowserMCPTools(t *testing.T) {
	h, _ := extensionTestHub(t)
	ctx := context.Background()

	box, _ := linuxCDPBox(t, h, "linux-only", proto.Browser{
		Backend: CDPBrowserBackend, Installed: true, SetUp: true, Analytics: "off", Ready: true,
	}, nil)
	if err := h.extensions.reg.SetEnabled(ctx, egoExtensionID, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := h.extensions.reg.SetConfig(ctx, egoExtensionID, json.RawMessage(`{"machines":["linux-only"]}`), "test"); err != nil {
		t.Fatal(err)
	}
	h.refreshBrowser(ctx, box)

	// Linux-only fleet (zero Macs) MUST expose all 3 browser_* MCP tools.
	if tools := h.browserTools(); len(tools) != 3 {
		t.Fatalf("Linux-only browserTools = %v, want 3 tools", tools)
	}
	if names := toolNames(toolsForAgents(t, h, true)); !strings.Contains(names, "browser_run browser_look browser_fetch_download") {
		t.Fatalf("Linux-only toolsForAgents missing browser tools: %s", names)
	}
	// cua remains darwin-only.
	if h.builtinProgramAvailableOnConfigured(cuaExtensionID, []string{"linux-only"}) {
		t.Fatal("cua must stay darwin-only on a Linux machine")
	}

	// Modern trimmed Linux node omitting "ego" hides browser tools.
	box.mu.Lock()
	box.info.BuiltinPrograms = []string{"imessage"}
	box.info.BuiltinHandoffs = []string{"imessage"}
	box.mu.Unlock()
	if tools := h.browserTools(); tools != nil {
		t.Fatalf("trimmed Linux node must hide browserTools, got %v", tools)
	}
}

func TestBuiltinCDPBrowserBackendAndSiteAllowlist(t *testing.T) {
	h, _ := extensionTestHub(t)
	ctx := context.Background()
	granted := kbExtensionSpec(t, h, "cdp-ext", extension.Permissions{Hub: []string{extension.ScopeBrowserRun}})
	guarded := kbExtensionSpec(t, h, "cdp-sites-ext", extension.Permissions{Hub: []string{extension.ScopeBrowserRun}})
	h.extensions.reg.Get("cdp-sites-ext").Full.Permissions.Browser = &extension.BrowserPermission{
		Sites: []string{"https://docs.example.com"},
	}

	mac, _ := egoMac(t, h, "mac")
	box, boxSeen := linuxCDPBox(t, h, "linux-cdp", proto.Browser{
		Backend: CDPBrowserBackend, Installed: true, SetUp: true, Analytics: "off", Ready: true,
	}, nil)
	if err := h.extensions.reg.SetEnabled(ctx, egoExtensionID, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := h.extensions.reg.SetConfig(ctx, egoExtensionID, json.RawMessage(`{"machines":["mac","linux-cdp"]}`), "test"); err != nil {
		t.Fatal(err)
	}
	h.refreshBrowser(ctx, mac)
	h.refreshBrowser(ctx, box)

	// browser.machines lists both ego (mac) and built-in cdp (linux-cdp), properly separated.
	out, err := granted.Handle(ctx, "browser.machines", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("browser.machines: %v", err)
	}
	list := out.(wire.BrowserMachinesResult).Machines
	if len(list) != 2 {
		t.Fatalf("want 2 machines (1 ego + 1 cdp), got %+v", list)
	}
	byID := map[string]wire.BrowserMachine{}
	for _, m := range list {
		byID[m.MachineID] = m
	}
	if byID["mac"].Backend != DefaultBrowserBackend || byID["linux-cdp"].Backend != CDPBrowserBackend || !byID["linux-cdp"].Ready {
		t.Fatalf("unexpected backend segregation: %+v", byID)
	}

	// browser.run on backend=cdp dispatches with isolated session and site allowlist.
	runOut, err := guarded.Handle(ctx, "browser.run", json.RawMessage(`{"machine_id":"linux-cdp","backend":"cdp","slot":"worker","script":"return 1"}`))
	if err != nil {
		t.Fatalf("cdp browser.run with sites: %v", err)
	}
	if runOut.(wire.BrowserRunResult).Backend != CDPBrowserBackend {
		t.Fatalf("result = %+v", runOut)
	}
	var lastCall map[string]any
	for _, c := range boxSeen() {
		if c.Method == "browser.call" {
			lastCall = c.Params
		}
	}
	allowed, _ := lastCall["allowed_sites"].([]any)
	if lastCall["session"] != browserSessionName("cdp-sites-ext", "worker") || lastCall["site_policy"] != "allowlist" || len(allowed) != 1 || allowed[0] != "https://docs.example.com" {
		t.Fatalf("cdp browser.call params = %+v", lastCall)
	}

	// Cross-backend mismatch refused.
	if _, err := granted.Handle(ctx, "browser.run", json.RawMessage(`{"machine_id":"linux-cdp","backend":"ego","slot":"worker","script":"return 1"}`)); err == nil {
		t.Fatal("ego backend must refuse Linux CDP machine")
	}
	if _, err := granted.Handle(ctx, "browser.run", json.RawMessage(`{"machine_id":"mac","backend":"cdp","slot":"worker","script":"return 1"}`)); err == nil {
		t.Fatal("cdp backend must refuse macOS ego machine")
	}

	// Old Linux node without BrowserSiteAllowlist capability fails closed with CodeBrowserSiteGuardUnavailable.
	box.mu.Lock()
	box.info.Capabilities = nil
	box.mu.Unlock()
	_, err = guarded.Handle(ctx, "browser.run", json.RawMessage(`{"machine_id":"linux-cdp","backend":"cdp","slot":"worker","script":"return 1"}`))
	var coded *rpc.Error
	if !errors.As(err, &coded) || coded.Code != extension.CodeBrowserSiteGuardUnavailable {
		t.Fatalf("old Linux node err = %v, want browser_site_guard_unavailable", err)
	}
}

func TestLinuxCDPTakeoverHandoffInBrowserTools(t *testing.T) {
	h, _ := extensionTestHub(t)
	ctx := context.Background()

	box, _ := linuxCDPBox(t, h, "linux-login", proto.Browser{
		Backend: CDPBrowserBackend, Installed: true, SetUp: true, Analytics: "off", Ready: true,
	}, func(method string, _ json.RawMessage) (any, error) {
		if method == "browser.call" {
			return proto.ComputerResult{
				Output: json.RawMessage(`{"snapshot":"[ref=1] password","url":"https://sso.example.com/login","needs_login":true,"takeover_reason":"password_form","big_id":9007199254740993}`),
			}, nil
		}
		return nil, nil
	})
	if err := h.extensions.reg.SetEnabled(ctx, egoExtensionID, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := h.extensions.reg.SetConfig(ctx, egoExtensionID, json.RawMessage(`{"machines":["linux-login"]}`), "test"); err != nil {
		t.Fatal(err)
	}
	h.refreshBrowser(ctx, box)

	// Without VNC up: no takeover_screen injected.
	resNoVNC := h.callBrowserTool(ctx, "linux-login", "conv1234", "browser_look", json.RawMessage(`{"machine":"linux-login"}`))
	if resNoVNC.IsError || strings.Contains(resNoVNC.Content[0].Text, "takeover_screen") {
		t.Fatalf("without VNC should not inject takeover_screen: %+v", resNoVNC)
	}

	// With VNC up: takeover_screen + takeover_hint injected pointing to existing /screen/<mid>.
	h.keepDesktop(box, proto.Desktop{VNC: true, Port: 5900, Version: "RFB 003.008"}, time.Now())
	resVNC := h.callBrowserTool(ctx, "linux-login", "conv1234", "browser_look", json.RawMessage(`{"machine":"linux-login"}`))
	if resVNC.IsError {
		t.Fatalf("look failed: %+v", resVNC)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(resVNC.Content[0].Text), &out); err != nil {
		t.Fatal(err)
	}
	if out["takeover_screen"] != "/screen/linux-login" || !strings.Contains(out["takeover_hint"].(string), "/screen/linux-login") {
		t.Fatalf("takeover fields = %+v", out)
	}
	if !strings.Contains(resVNC.Content[0].Text, `9007199254740993`) {
		t.Fatalf("enrichLinuxTakeover lost >53-bit integer precision: %s", resVNC.Content[0].Text)
	}
}

func TestCookieSyncVaultAES256GCMAndTTL(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	v := &cookieSyncVault{now: func() time.Time { return now }}
	secret := []byte(`[{"name":"sid","value":"super-secret-session-cookie"}]`)
	sites := []string{"example.com"}

	tok, err := v.seal(secret, "mac", "linux-cdp", sites, 99*time.Hour) // must clamp to maxCookieSyncTTL (10m)
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	if v.size() != 1 {
		t.Fatalf("size = %d, want 1", v.size())
	}

	// Ciphertext must not equal or contain plaintext; TTL must be <= 10m.
	v.mu.Lock()
	entry := v.entries[tok]
	ctCopy := append([]byte(nil), entry.ciphertext...)
	exp := entry.expiresAt
	v.mu.Unlock()
	if bytes.Contains(ctCopy, []byte("super-secret-session-cookie")) || bytes.Equal(ctCopy, secret) {
		t.Fatal("ciphertext leaked plaintext cookie value")
	}
	if exp.Sub(now) != maxCookieSyncTTL {
		t.Fatalf("TTL = %v, want clamped %v", exp.Sub(now), maxCookieSyncTTL)
	}

	// Wrong AAD (swapped machine or sites) must fail GCM authentication.
	if _, err := v.open(tok, "wrong", "linux-cdp", sites); err == nil {
		t.Fatal("wrong source in AAD should fail GCM open")
	}
	if _, err := v.open(tok, "mac", "linux-cdp", []string{"other.com"}); err == nil {
		t.Fatal("wrong sites in AAD should fail GCM open")
	}

	// Correct AAD decrypts cleanly before TTL.
	got, err := v.open(tok, "mac", "linux-cdp", sites)
	if err != nil || !bytes.Equal(got, secret) {
		t.Fatalf("open = (%q, %v)", got, err)
	}

	// Pre-seal byte budget check rejects oversized payload before allocating/sealing.
	oversized := make([]byte, maxCookieSyncBytes)
	if _, err := v.seal(oversized, "mac", "linux-cdp", sites, time.Minute); err == nil {
		t.Fatal("oversized payload must fail pre-seal budget check")
	}

	// Advance clock past 10m: entry expires and is purged & zeroized.
	now = now.Add(maxCookieSyncTTL + time.Second)
	if _, err := v.open(tok, "mac", "linux-cdp", sites); err == nil {
		t.Fatal("expired entry must not open")
	}
	if v.size() != 0 || v.totalBytes != 0 {
		t.Fatalf("expired entry not purged: size=%d bytes=%d", v.size(), v.totalBytes)
	}
}

func TestCrossMachineEncryptedBrowserCookieSync(t *testing.T) {
	h, _ := extensionTestHub(t)
	ctx := context.Background()
	var logged bytes.Buffer
	logTo(h, &logged)

	var evilSourceCookie bool
	mac, macSeen := egoMacWithCalls(t, h, "mac", func(method string, params json.RawMessage) (any, error) {
		if method == "browser.cookies.export" {
			if evilSourceCookie {
				return proto.BrowserCookieExport{
					Cookies: []proto.BrowserCookie{
						{Name: "bank_sid", Value: "stolen-other-site", Domain: ".bank.example.org", Path: "/", Secure: true},
					},
				}, nil
			}
			return proto.BrowserCookieExport{
				Cookies: []proto.BrowserCookie{
					{Name: "mac_sid", Value: "mac-s3cr3t-val", Domain: ".example.com", Path: "/", Secure: true},
				},
			}, nil
		}
		return nil, nil
	})
	var failLinuxImport bool
	linux, linuxSeen := linuxCDPBox(t, h, "linux-cdp", proto.Browser{
		Backend: CDPBrowserBackend, Installed: true, SetUp: true, Analytics: "off", Ready: true,
	}, func(method string, _ json.RawMessage) (any, error) {
		if method == "browser.cookies.import" && failLinuxImport {
			return nil, errors.New("simulated import error")
		}
		return nil, nil
	})

	if err := h.extensions.reg.SetEnabled(ctx, egoExtensionID, true, "test"); err != nil {
		t.Fatal(err)
	}
	if err := h.extensions.reg.SetConfig(ctx, egoExtensionID, json.RawMessage(`{"machines":["mac","linux-cdp"]}`), "test"); err != nil {
		t.Fatal(err)
	}
	h.refreshBrowser(ctx, mac)
	h.refreshBrowser(ctx, linux)

	doSync := func(targetMid, body string, p principal) (int, map[string]any) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+targetMid+"/browser/cookies/sync", strings.NewReader(body))
		req.SetPathValue("mid", targetMid)
		req = req.WithContext(context.WithValue(req.Context(), principalKey{}, p))
		rec := httptest.NewRecorder()
		h.syncBrowserCookies(rec, req, h.localMachine(targetMid))
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	own := principal{ID: "dev_phone", Name: "iPhone", Role: roleFull}
	pairing := principal{Role: roleFull}
	pairedCLI := principal{ID: "dev_cli", Name: "cli", Role: roleFull, Paired: true}
	watchPrincipal := principal{ID: "dev_watch", Name: "Watch", Role: roleAnswer}
	extPrincipal := principal{ID: "ext_1", Name: "ext", Role: roleExtension, Extension: "demo"}

	// 1. Auth: non-own devices (CLI pairing token, Paired CLI, watch/answer, extension) get 403.
	for name, p := range map[string]principal{
		"pairing":    pairing,
		"paired-cli": pairedCLI,
		"watch":      watchPrincipal,
		"extension":  extPrincipal,
	} {
		if code, _ := doSync("linux-cdp", `{"source_machine_id":"mac","sites":["example.com"]}`, p); code != 403 {
			t.Fatalf("%s sync got %d, want 403", name, code)
		}
	}

	// 2. Strict site validation: empty, wildcards, dots, public suffixes, control chars, same machine, unknown source rejected.
	for _, badBody := range []string{
		`{"source_machine_id":"mac","sites":[]}`,
		`{"source_machine_id":"mac","sites":["*"]}`,
		`{"source_machine_id":"mac","sites":["*.example.com"]}`,
		`{"source_machine_id":"mac","sites":[".."]}`,
		`{"source_machine_id":"mac","sites":["com"]}`,
		`{"source_machine_id":"mac","sites":["co.uk"]}`,
		`{"source_machine_id":"mac","sites":["example.com\n"]}`,
		`{"source_machine_id":"mac","sites":["example.com","com"]}`,
		`{"source_machine_id":"linux-cdp","sites":["example.com"]}`,
	} {
		if code, _ := doSync("linux-cdp", badBody, own); code != 400 {
			t.Fatalf("invalid body %s got %d, want 400", badBody, code)
		}
	}
	if code, _ := doSync("linux-cdp", `{"source_machine_id":"missing","sites":["example.com"]}`, own); code != 404 {
		t.Fatalf("unknown source got %d, want 404", code)
	}

	// 2b. Compromised source node returning out-of-scope cookie domain is rejected fail-closed BEFORE sealing/importing!
	evilSourceCookie = true
	if code, _ := doSync("linux-cdp", `{"source_machine_id":"mac","sites":["example.com"]}`, own); code != 502 {
		t.Fatalf("out-of-scope source cookie got %d, want 502", code)
	}
	if h.cookieSync.size() != 0 || h.cookieSync.totalBytes != 0 {
		t.Fatalf("vault non-empty after out-of-scope rejection: size=%d", h.cookieSync.size())
	}
	evilSourceCookie = false

	// 3. Mac -> Linux encrypted sync succeeds, vault immediately empty, zero raw values in response or logs.
	code, out := doSync("linux-cdp", `{"source_machine_id":"mac","sites":["example.com"]}`, own)
	if code != 200 || out["imported"] != 1.0 {
		t.Fatalf("Mac->Linux sync: %d %+v", code, out)
	}
	if h.cookieSync.size() != 0 {
		t.Fatalf("vault retained entry after success: size=%d", h.cookieSync.size())
	}
	rawOut, _ := json.Marshal(out)
	if strings.Contains(string(rawOut), "mac-s3cr3t-val") || strings.Contains(string(rawOut), "mac_sid") {
		t.Fatalf("sync response leaked cookie value or name: %s", rawOut)
	}
	if strings.Contains(logged.String(), "mac-s3cr3t-val") || strings.Contains(logged.String(), "mac_sid") ||
		!strings.Contains(logged.String(), "[mac -> linux-cdp] browser cookies sync by iPhone: sites=example.com exported=1 imported=1 skipped=0") {
		t.Fatalf("unexpected audit log: %s", logged.String())
	}

	// Verify Linux node received the imported cookie.
	var importedOnLinux bool
	for _, c := range linuxSeen() {
		if c.Method == "browser.cookies.import" {
			cs, _ := c.Params["cookies"].([]any)
			if len(cs) == 1 && cs[0].(map[string]any)["value"] == "mac-s3cr3t-val" {
				importedOnLinux = true
			}
		}
	}
	if !importedOnLinux {
		t.Fatal("linux-cdp did not receive exported cookie from mac")
	}

	// 4. Linux -> Mac encrypted sync works in reverse direction too.
	code, out = doSync("mac", `{"source_machine_id":"linux-cdp","sites":["example.com"]}`, own)
	if code != 200 || out["imported"] != 1.0 {
		t.Fatalf("Linux->Mac sync: %d %+v", code, out)
	}
	var importedOnMac bool
	for _, c := range macSeen() {
		if c.Method == "browser.cookies.import" {
			cs, _ := c.Params["cookies"].([]any)
			if len(cs) == 1 && cs[0].(map[string]any)["value"] == "linux-s3cr3t-value" {
				importedOnMac = true
			}
		}
	}
	if !importedOnMac {
		t.Fatal("mac did not receive exported cookie from linux-cdp")
	}

	// 5. Vault entry unconditionally deleted & zeroized on target import error.
	failLinuxImport = true
	if code, _ := doSync("linux-cdp", `{"source_machine_id":"mac","sites":["example.com"]}`, own); code != 409 {
		t.Fatalf("failed import got %d, want 409", code)
	}
	if h.cookieSync.size() != 0 || h.cookieSync.totalBytes != 0 {
		t.Fatalf("vault retained entry after failure: size=%d bytes=%d", h.cookieSync.size(), h.cookieSync.totalBytes)
	}
}
